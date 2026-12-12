package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	handshakeTimeout = 15 * time.Second
	closeGrace       = 5 * time.Second
)

// Relay accepts connections and forwards them to the upstream server while
// recording the traffic in both directions. On the ports in TLSPorts it
// decrypts TLS connections. Connections from the addresses in LocalClients are
// answered by the relay itself and never reach the upstream.
type Relay struct {
	Store            *Store
	Dial             func(ctx context.Context, port int) (net.Conn, error)
	DialTLS          func(ctx context.Context, port int, sni string) (net.Conn, error)
	TLS              *tls.Config
	TLSPorts         map[int]bool
	LocalClients     map[string]bool
	Location         *time.Location
	MaxConns         int
	IdleTimeout      time.Duration
	StoreCredentials bool

	once   sync.Once
	ctx    context.Context
	cancel context.CancelFunc
	lmu    sync.RWMutex
	local  map[string]bool
	sem    chan struct{}
	mu     sync.Mutex
	conns  map[net.Conn]struct{}
	active sync.WaitGroup
}

func (r *Relay) init() {
	r.once.Do(func() {
		if r.MaxConns <= 0 {
			r.MaxConns = 128
		}
		if r.IdleTimeout <= 0 {
			r.IdleTimeout = 10 * time.Minute
		}
		if r.Location == nil {
			r.Location = time.UTC
		}
		r.sem = make(chan struct{}, r.MaxConns)
		r.conns = map[net.Conn]struct{}{}
		r.local = map[string]bool{}
		for ip, on := range r.LocalClients {
			if on {
				r.local[ip] = true
			}
		}
		r.ctx, r.cancel = context.WithCancel(context.Background())
	})
}

// UpstreamDialer returns a Dial function that connects to host on the same
// port the client used.
func UpstreamDialer(host string, timeout time.Duration) func(context.Context, int) (net.Conn, error) {
	return func(ctx context.Context, port int) (net.Conn, error) {
		d := net.Dialer{Timeout: timeout}
		return d.DialContext(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	}
}

// UpstreamTLSDialer returns a DialTLS function that connects to host on the
// same port the client used. The chain is not verified because the cloud
// uses a private weak CA; pin, when not nil, checks the leaf certificate.
func UpstreamTLSDialer(host string, timeout time.Duration, pin func(leaf []byte) error) func(context.Context, int, string) (net.Conn, error) {
	return func(ctx context.Context, port int, sni string) (net.Conn, error) {
		d := &tls.Dialer{
			NetDialer: &net.Dialer{Timeout: timeout},
			Config: &tls.Config{
				ServerName:         sni,
				InsecureSkipVerify: true,
				MinVersion:         tls.VersionTLS10,
				VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
					if pin == nil {
						return nil
					}
					if len(raw) == 0 {
						return errors.New("upstream sent no certificate")
					}
					return pin(raw[0])
				},
			},
		}
		return d.DialContext(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	}
}

func (r *Relay) track(c net.Conn, add bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if add {
		r.conns[c] = struct{}{}
	} else {
		delete(r.conns, c)
	}
}

// IsLocal reports whether connections from src are answered locally.
func (r *Relay) IsLocal(src string) bool {
	r.init()
	r.lmu.RLock()
	defer r.lmu.RUnlock()
	return r.local[src]
}

// SetLocal switches src between local answers and forwarding, stores the
// choice, and closes the open connections of src so it reconnects in the new
// mode.
func (r *Relay) SetLocal(src string, on bool) error {
	r.init()
	if err := r.Store.SetLocalClient(src, on); err != nil {
		return err
	}
	r.lmu.Lock()
	if on {
		r.local[src] = true
	} else {
		delete(r.local, src)
	}
	r.lmu.Unlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	for c := range r.conns {
		if host, _, err := net.SplitHostPort(c.RemoteAddr().String()); err == nil && host == src {
			c.Close()
		}
	}
	return nil
}

// LoadLocal reads the stored local set.
func (r *Relay) LoadLocal() error {
	r.init()
	list, err := r.Store.LocalClients()
	if err != nil {
		return err
	}
	r.lmu.Lock()
	defer r.lmu.Unlock()
	for _, ip := range list {
		r.local[ip] = true
	}
	return nil
}

// Shutdown closes every open connection and waits up to timeout for the
// handlers to finish.
func (r *Relay) Shutdown(timeout time.Duration) {
	r.init()
	r.cancel()
	r.mu.Lock()
	for c := range r.conns {
		c.Close()
	}
	r.mu.Unlock()
	done := make(chan struct{})
	go func() {
		r.active.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(timeout):
	}
}

// Serve accepts connections on l until ctx ends. The listener port selects
// the upstream port.
func (r *Relay) Serve(ctx context.Context, l net.Listener) {
	r.init()
	port := l.Addr().(*net.TCPAddr).Port
	go func() {
		<-ctx.Done()
		l.Close()
	}()
	delay := 50 * time.Millisecond
	for {
		c, err := l.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			log.Printf("accept port %d: %v", port, err)
			select {
			case <-ctx.Done():
				return
			case <-time.After(delay):
			}
			delay = min(delay*2, time.Second)
			continue
		}
		delay = 50 * time.Millisecond
		select {
		case r.sem <- struct{}{}:
		default:
			log.Printf("port %d: too many connections, dropping %s", port, c.RemoteAddr())
			c.Close()
			continue
		}
		r.track(c, true)
		r.active.Add(1)
		go func() {
			defer func() {
				r.track(c, false)
				<-r.sem
				r.active.Done()
			}()
			r.handle(c, port)
		}()
	}
}

type session struct {
	store           *Store
	keepCredentials bool
	id              int64
	mu              sync.Mutex
	kind            string
	up              Decoder
	down            Decoder
	bytesU          atomic.Int64
	bytesD          atomic.Int64
}

func (s *session) note(dir, summary, sni string) {
	if sni != "" {
		if err := s.store.SetSNI(s.id, sni); err != nil {
			log.Printf("store sni: %v", err)
		}
	}
	if err := s.store.AddFrame(s.id, dir, Frame{Summary: summary}); err != nil {
		log.Printf("store note: %v", err)
	}
}

func (s *session) record(dir string, b []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if dir == "up" && s.kind == "" {
		s.kind = detectKind(b)
		s.up = newDecoder(s.kind)
		s.down = newDecoder(s.kind)
		if md, ok := s.up.(*mqttDecoder); ok {
			md.keepCredentials = s.keepCredentials
		}
		if err := s.store.SetKind(s.id, s.kind); err != nil {
			log.Printf("store kind: %v", err)
		}
	}
	d := s.up
	if dir == "down" {
		d = s.down
	}
	if d == nil {
		d = rawDecoder{}
	}
	for _, f := range d.Feed(b) {
		if f.SNI != "" {
			if err := s.store.SetSNI(s.id, f.SNI); err != nil {
				log.Printf("store sni: %v", err)
			}
		}
		if err := s.store.AddFrame(s.id, dir, f); err != nil {
			log.Printf("store frame: %v", err)
		}
	}
}

type idleConn struct {
	net.Conn
	d   time.Duration
	act *atomic.Int64
}

func (c *idleConn) touch() {
	c.act.Store(time.Now().UnixNano())
}

func (c *idleConn) Read(p []byte) (int, error) {
	for {
		if c.d > 0 {
			c.Conn.SetReadDeadline(time.Unix(0, c.act.Load()).Add(c.d))
		}
		n, err := c.Conn.Read(p)
		if n > 0 {
			c.touch()
		}
		var ne net.Error
		if err != nil && n == 0 && c.d > 0 && errors.As(err, &ne) && ne.Timeout() &&
			time.Since(time.Unix(0, c.act.Load())) < c.d {
			continue
		}
		return n, err
	}
}

func (c *idleConn) Write(p []byte) (int, error) {
	if c.d > 0 {
		c.Conn.SetWriteDeadline(time.Now().Add(c.d))
	}
	n, err := c.Conn.Write(p)
	if n > 0 {
		c.touch()
	}
	return n, err
}

func (c *idleConn) CloseWrite() error {
	if cw, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return nil
}

type bufConn struct {
	net.Conn
	r *bufio.Reader
}

func (b *bufConn) Read(p []byte) (int, error) {
	return b.r.Read(p)
}

func (b *bufConn) CloseWrite() error {
	if cw, ok := b.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return nil
}

func peekTLS(c net.Conn) (*bufConn, bool, error) {
	pc := &bufConn{Conn: c, r: bufio.NewReader(c)}
	c.SetReadDeadline(time.Now().Add(handshakeTimeout))
	first, err := pc.r.Peek(1)
	c.SetReadDeadline(time.Time{})
	if err != nil {
		return nil, false, err
	}
	return pc, first[0] == 0x16, nil
}

func helloSummary(h *tls.ClientHelloInfo) string {
	var vers, suites []string
	for _, v := range h.SupportedVersions {
		vers = append(vers, tls.VersionName(v))
	}
	for _, c := range h.CipherSuites {
		suites = append(suites, tls.CipherSuiteName(c))
	}
	return fmt.Sprintf("ClientHello sni=%q versions=[%s] ciphers=[%s] alpn=%v",
		h.ServerName, strings.Join(vers, " "), strings.Join(suites, " "), h.SupportedProtos)
}

func (r *Relay) terminate(s *session, c net.Conn) (*tls.Conn, string, error) {
	cfg := r.TLS.Clone()
	var sni string
	cfg.GetConfigForClient = func(h *tls.ClientHelloInfo) (*tls.Config, error) {
		sni = h.ServerName
		s.note("up", helloSummary(h), h.ServerName)
		return nil, nil
	}
	tc := tls.Server(c, cfg)
	tc.SetDeadline(time.Now().Add(handshakeTimeout))
	if err := tc.Handshake(); err != nil {
		return nil, sni, err
	}
	tc.SetDeadline(time.Time{})
	return tc, sni, nil
}

func (r *Relay) finish(id, up, down int64, ok bool) {
	if err := r.Store.EndConn(id, up, down, ok); err != nil {
		log.Printf("store end: %v", err)
	}
}

func (r *Relay) handle(c net.Conn, port int) {
	defer c.Close()
	src, _, _ := net.SplitHostPort(c.RemoteAddr().String())
	id, err := r.Store.NewConn(src, port)
	if err != nil {
		log.Printf("store conn: %v", err)
		return
	}
	s := &session{store: r.Store, id: id, keepCredentials: r.StoreCredentials}

	act := &atomic.Int64{}
	idle := &idleConn{Conn: c, act: act}
	idle.touch()
	var client net.Conn = idle
	mode := "passthrough"
	sni := ""
	if r.TLS != nil && r.TLSPorts[port] {
		pc, isTLS, err := peekTLS(idle)
		if err != nil {
			log.Printf("conn %d %s:%d peek: %v", id, src, port, err)
			r.finish(id, 0, 0, false)
			return
		}
		client = pc
		if isTLS {
			tc, name, err := r.terminate(s, pc)
			if err != nil {
				log.Printf("conn %d %s:%d handshake: %v", id, src, port, err)
				s.note("up", "handshake failed: "+err.Error(), "")
				r.finish(id, 0, 0, false)
				return
			}
			defer tc.Close()
			client, mode, sni = tc, "decrypted", name
		}
	}
	idle.d = r.IdleTimeout
	local := r.IsLocal(src)
	if local {
		mode = "local"
	}
	if err := r.Store.SetMode(id, mode); err != nil {
		log.Printf("store mode: %v", err)
	}

	if local {
		log.Printf("conn %d %s -> :%d local", id, src, port)
		r.serveLocal(client, s)
		r.finish(id, s.bytesU.Load(), s.bytesD.Load(), true)
		log.Printf("conn %d closed up=%dB down=%dB", id, s.bytesU.Load(), s.bytesD.Load())
		return
	}

	var raw net.Conn
	if mode == "decrypted" {
		raw, err = r.DialTLS(r.ctx, port, sni)
	} else {
		raw, err = r.Dial(r.ctx, port)
	}
	if err != nil {
		log.Printf("conn %d %s:%d upstream: %v", id, src, port, err)
		s.note("down", "upstream failed: "+err.Error(), "")
		r.finish(id, 0, 0, false)
		return
	}
	upstream := &idleConn{Conn: raw, d: r.IdleTimeout, act: act}
	r.track(upstream, true)
	defer func() {
		r.track(upstream, false)
		upstream.Close()
	}()
	log.Printf("conn %d %s -> :%d %s", id, src, port, mode)

	done := make(chan struct{}, 2)
	go func() {
		pipe(upstream, client, "up", s, &s.bytesU)
		done <- struct{}{}
	}()
	go func() {
		pipe(client, upstream, "down", s, &s.bytesD)
		done <- struct{}{}
	}()
	<-done
	select {
	case <-done:
	case <-time.After(closeGrace):
		client.Close()
		upstream.Close()
		<-done
	}
	r.finish(id, s.bytesU.Load(), s.bytesD.Load(), true)
	log.Printf("conn %d closed up=%dB down=%dB", id, s.bytesU.Load(), s.bytesD.Load())
}

func (r *Relay) serveLocal(client net.Conn, s *session) {
	dec := &mqttDecoder{}
	buf := make([]byte, 4096)
	first := true
	for {
		n, err := client.Read(buf)
		if n > 0 {
			s.bytesU.Add(int64(n))
			s.record("up", buf[:n])
			for _, f := range dec.Feed(buf[:n]) {
				if dec.raw {
					return
				}
				if first != (len(f.Data) > 0 && f.Data[0]>>4 == 1) {
					return
				}
				first = false
				replies, closeConn := localReplies(f.Data, time.Now(), r.Location)
				for _, reply := range replies {
					if _, werr := client.Write(reply); werr != nil {
						return
					}
					s.bytesD.Add(int64(len(reply)))
					s.record("down", reply)
				}
				if closeConn {
					return
				}
			}
		}
		if err != nil {
			return
		}
	}
}

func pipe(dst, src net.Conn, dir string, s *session, total *atomic.Int64) {
	buf := make([]byte, 32*1024)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			w, werr := dst.Write(buf[:n])
			total.Add(int64(w))
			if werr != nil {
				err = werr
			}
			s.record(dir, buf[:n])
		}
		if err != nil {
			if cw, ok := dst.(interface{ CloseWrite() error }); ok && errors.Is(err, io.EOF) {
				cw.CloseWrite()
			} else {
				dst.Close()
				src.Close()
			}
			return
		}
	}
}

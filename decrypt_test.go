package main

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fixture struct {
	store *Store
	relay string
	cloud <-chan []byte
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	dir := t.TempDir()
	store, err := OpenStore(filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	cert, err := LoadOrCreateCert(dir)
	if err != nil {
		t.Fatal(err)
	}

	cloud, err := tls.Listen("tcp", "127.0.0.1:0", ServerTLSConfig(cert))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cloud.Close() })
	got := make(chan []byte, 1)
	go func() {
		c, err := cloud.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		want := len(mqttConnect()) + len(mqttPublish())
		buf := make([]byte, want)
		if _, err := io.ReadFull(c, buf); err != nil {
			return
		}
		got <- buf
		c.Write([]byte{0x20, 0x02, 0x00, 0x00})
		io.Copy(io.Discard, c)
	}()

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	port := l.Addr().(*net.TCPAddr).Port
	relay := &Relay{
		Store: store,
		Dial:  func(context.Context, int) (net.Conn, error) { return net.Dial("tcp", cloud.Addr().String()) },
		DialTLS: func(context.Context, int, string) (net.Conn, error) {
			return tls.Dial("tcp", cloud.Addr().String(), &tls.Config{InsecureSkipVerify: true})
		},
		TLS:      ServerTLSConfig(cert),
		TLSPorts: map[int]bool{port: true},
	}
	go relay.Serve(ctx, l)
	return fixture{store: store, relay: l.Addr().String(), cloud: got}
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timeout waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestDecryptsTLSAndExposesPayload(t *testing.T) {
	f := newFixture(t)
	c, err := tls.Dial("tcp", f.relay, &tls.Config{InsecureSkipVerify: true, ServerName: "mqtt001.solaxcloud.com"})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.Write(append(mqttConnect(), mqttPublish()...)); err != nil {
		t.Fatal(err)
	}
	reply := make([]byte, 4)
	c.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := io.ReadFull(c, reply); err != nil || reply[0] != 0x20 {
		t.Fatalf("reply %x err %v", reply, err)
	}
	select {
	case got := <-f.cloud:
		if string(got) != string(append(mqttConnect(), mqttPublish()...)) {
			t.Fatalf("cloud got %x", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("cloud received nothing")
	}

	waitFor(t, "publish frame", func() bool {
		fr, _ := f.store.Frames(0, 0, 20, true)
		return len(fr) == 1
	})
	fr, _ := f.store.Frames(0, 0, 20, true)
	if fr[0].Topic != "a/b" || string(fr[0].Payload) != "hello" || fr[0].Dir != "up" {
		t.Fatalf("publish row %+v", fr[0])
	}
	conns, _ := f.store.Conns(5)
	if len(conns) != 1 || conns[0].Mode != "decrypted" || conns[0].Kind != "mqtt" || conns[0].SNI != "mqtt001.solaxcloud.com" {
		t.Fatalf("conn row %+v", conns)
	}
	all, _ := f.store.Frames(0, 0, 20, false)
	var hello bool
	for _, x := range all {
		if strings.HasPrefix(x.Summary, "ClientHello sni=") && strings.Contains(x.Summary, "ciphers=[") {
			hello = true
		}
	}
	if !hello {
		t.Fatalf("no ClientHello note in %+v", all)
	}
}

func TestHandshakeRefusalIsRecorded(t *testing.T) {
	f := newFixture(t)
	_, err := tls.Dial("tcp", f.relay, &tls.Config{ServerName: "mqtt001.solaxcloud.com"})
	if err == nil {
		t.Fatal("verifying client accepted a self-signed certificate")
	}
	waitFor(t, "failure row", func() bool {
		fr, _ := f.store.Frames(0, 0, 20, false)
		for _, x := range fr {
			if strings.HasPrefix(x.Summary, "handshake failed:") {
				return true
			}
		}
		return false
	})
	conns, _ := f.store.Conns(5)
	if len(conns) != 1 || conns[0].State != StateFailed {
		t.Fatalf("conn row %+v", conns)
	}
}

func TestPlainMQTTOnTLSPortPassesThrough(t *testing.T) {
	f := newFixture(t)
	c, err := net.Dial("tcp", f.relay)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.Write(mqttConnect()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "passthrough row", func() bool {
		conns, _ := f.store.Conns(5)
		return len(conns) == 1 && conns[0].Mode == "passthrough" && conns[0].Kind == "mqtt"
	})
}

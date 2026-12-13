package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

func loopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil || host == "" {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// LoopbackHostOnly rejects requests whose Host header is not a loopback name,
// so a web page cannot reach a loopback-only dashboard through DNS rebinding.
func LoopbackHostOnly(h http.Handler) http.Handler {
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		host := r.Host
		if hh, _, err := net.SplitHostPort(r.Host); err == nil {
			host = hh
		}
		host = strings.Trim(host, "[]")
		if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
			http.Error(rw, "forbidden host", http.StatusForbidden)
			return
		}
		h.ServeHTTP(rw, r)
	})
}

func parsePorts(s string) ([]int, error) {
	var out []int
	for _, p := range strings.Split(s, ",") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		n, err := strconv.Atoi(p)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, nil
}

func parseNames(s string) map[string]string {
	out := map[string]string{}
	for _, kv := range strings.Split(s, ",") {
		ip, name, ok := strings.Cut(strings.TrimSpace(kv), "=")
		if ok {
			out[ip] = name
		}
	}
	return out
}

func main() {
	ports := flag.String("ports", "1883,8883,443", "comma-separated listen ports, forwarded to the same upstream port")
	upstream := flag.String("upstream", "47.254.152.103", "upstream server address")
	dbPath := flag.String("db", "solax-relay.db", "SQLite database path")
	webAddr := flag.String("web", "127.0.0.1:8080", "dashboard listen address; a non-loopback address needs -web-auth-file")
	tlsPorts := flag.String("tls-ports", "8883", "comma-separated listen ports where TLS is decrypted; empty disables decryption")
	certDir := flag.String("cert-dir", "", "directory of cert.pem, key.pem and upstream.pin (default: directory of -db)")
	names := flag.String("names", "", "comma-separated ip=label pairs shown in the dashboard")
	localClients := flag.String("local-clients", "", "comma-separated source addresses answered locally from the start; the dashboard switch changes this at run time")
	mqttURL := flag.String("mqtt", "", "MQTT broker URL, for example tcp://10.0.4.25:1883; publishes every live frame with Home Assistant discovery")
	mqttAuth := flag.String("mqtt-auth-file", "", "file with the MQTT user:password")
	mqttPrefix := flag.String("mqtt-prefix", "solax-relay", "MQTT topic prefix for the state and status topics")
	mqttDiscovery := flag.String("mqtt-discovery-prefix", "homeassistant", "Home Assistant discovery prefix")
	webAuth := flag.String("web-auth-file", "", "file with user:password; when set the dashboard and API require HTTP basic auth")
	storeCreds := flag.Bool("store-credentials", false, "store the MQTT user name and password of the inverters as sent; by default they are masked before storage")
	tz := flag.String("tz", "Local", "time zone name sent to inverters and used by the dashboard (Local = host zone)")
	retainOther := flag.Duration("retain", 14*24*time.Hour, "keep non-telemetry frames this long")
	retainTelemetry := flag.Duration("retain-telemetry", 365*24*time.Hour, "keep live telemetry frames this long")
	flag.Parse()

	loc, err := time.LoadLocation(*tz)
	if err != nil {
		log.Fatalf("tz: %v", err)
	}

	list, err := parsePorts(*ports)
	if err != nil {
		log.Fatalf("ports: %v", err)
	}
	store, err := OpenStore(*dbPath)
	if err != nil {
		log.Fatalf("store: %v", err)
	}
	defer store.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pinDir := *certDir
	if pinDir == "" {
		pinDir = filepath.Dir(*dbPath)
	}
	relay := &Relay{
		Store:            store,
		Dial:             UpstreamDialer(*upstream, 10*time.Second),
		DialTLS:          UpstreamTLSDialer(*upstream, 10*time.Second, PinFile(filepath.Join(pinDir, "upstream.pin"))),
		Location:         loc,
		LocalClients:     map[string]bool{},
		StoreCredentials: *storeCreds,
	}
	for _, ip := range strings.Split(*localClients, ",") {
		if ip = strings.TrimSpace(ip); ip != "" {
			relay.LocalClients[ip] = true
		}
	}
	if err := relay.LoadLocal(); err != nil {
		log.Fatalf("local clients: %v", err)
	}
	decrypt, err := parsePorts(*tlsPorts)
	if err != nil {
		log.Fatalf("tls-ports: %v", err)
	}
	if len(decrypt) > 0 {
		cert, err := LoadOrCreateCert(pinDir)
		if err != nil {
			log.Fatalf("certificate: %v", err)
		}
		relay.TLS = ServerTLSConfig(cert)
		relay.TLSPorts = map[int]bool{}
		for _, p := range decrypt {
			relay.TLSPorts[p] = true
		}
		log.Printf("decrypting TLS on ports %v", decrypt)
	}
	var wg sync.WaitGroup
	listening := 0
	for _, p := range list {
		l, err := net.Listen("tcp", ":"+strconv.Itoa(p))
		if err != nil {
			log.Printf("listen %d: %v", p, err)
			continue
		}
		listening++
		log.Printf("relay :%d -> %s:%d", p, *upstream, p)
		wg.Add(1)
		go func() {
			defer wg.Done()
			relay.Serve(ctx, l)
		}()
	}
	if listening == 0 {
		log.Fatal("no listener started")
	}

	go func() {
		tick := time.NewTicker(time.Hour)
		defer tick.Stop()
		for {
			if n, err := store.Prune(time.Now(), *retainOther, *retainTelemetry); err != nil {
				log.Printf("prune: %v", err)
			} else if n > 0 {
				log.Printf("pruned %d rows", n)
			}
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()

	web, err := NewWeb(store, parseNames(*names), loc, relay)
	if err != nil {
		log.Fatalf("web: %v", err)
	}
	var handler http.Handler = web
	exports := NewExports(ctx, store, web)
	web.SetExports(exports)
	if *mqttURL != "" {
		cfg := MQTTConfig{Broker: *mqttURL, Prefix: strings.Trim(*mqttPrefix, "/"), DiscoveryPrefix: strings.Trim(*mqttDiscovery, "/")}
		if *mqttAuth != "" {
			if cfg.User, cfg.Password, err = readAuthFile(*mqttAuth); err != nil {
				log.Fatalf("mqtt-auth-file: %v", err)
			}
		}
		if err := exports.LockMQTT(cfg, "the -mqtt flag"); err != nil {
			log.Fatalf("mqtt: %v", err)
		}
		log.Printf("publishing to MQTT broker %s after every live frame", cfg.Broker)
	}
	if OTLPEnabled() {
		if err := exports.LockOTLP("the OTEL_EXPORTER_OTLP_ENDPOINT variable"); err != nil {
			log.Fatalf("otlp: %v", err)
		}
		log.Print("exporting metrics over OTLP after every live frame")
	}
	if err := exports.Load(); err != nil {
		log.Fatalf("saved export settings: %v", err)
	}
	defer exports.Shutdown()
	if *webAuth == "" && !loopbackAddr(*webAddr) {
		log.Fatalf("web: %s is not a loopback address; set -web-auth-file or listen on 127.0.0.1", *webAddr)
	}
	if *webAuth == "" {
		handler = LoopbackHostOnly(handler)
	}
	if *webAuth != "" {
		user, pass, err := readAuthFile(*webAuth)
		if err != nil {
			log.Fatalf("web-auth-file: %v", err)
		}
		handler = BasicAuth(handler, user, pass)
	}
	srv := &http.Server{Addr: *webAddr, Handler: http.NewCrossOriginProtection().Handler(handler), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute}
	webDone := make(chan struct{})
	go func() {
		defer close(webDone)
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(shutdown)
	}()
	log.Printf("dashboard %s", *webAddr)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatalf("web: %v", err)
	}
	<-webDone
	wg.Wait()
	relay.Shutdown(5 * time.Second)
}

func readAuthFile(path string) (user, pass string, err error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", "", err
	}
	user, pass, ok := strings.Cut(strings.TrimSpace(string(raw)), ":")
	if !ok || user == "" || pass == "" {
		return "", "", fmt.Errorf("expected user:password")
	}
	return user, pass, nil
}

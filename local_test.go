package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"path/filepath"
	"testing"
	"time"
)

func TestLocalRepliesSyncTime(t *testing.T) {
	loc := time.UTC
	now := time.Unix(1797090751, 0)
	topic := "reqsynctime/SX0000TEST001A"
	body := append([]byte{0, byte(len(topic))}, topic...)
	body = append(body, 0, 7)
	body = append(body, `{"wifisn":"SX0000TEST001A"}`...)
	pkt := append([]byte{0x32, byte(len(body))}, body...)
	replies, closed := localReplies(pkt, now, loc)
	if closed || len(replies) != 2 {
		t.Fatalf("replies=%d closed=%v", len(replies), closed)
	}
	if !bytes.Equal(replies[0], []byte{0x40, 0x02, 0, 7}) {
		t.Errorf("puback %x", replies[0])
	}
	dec := &mqttDecoder{}
	frames := dec.Feed(replies[1])
	if len(frames) != 1 || frames[0].Topic != "respsynctime/SX0000TEST001A" {
		t.Fatalf("frames %+v", frames)
	}
	var got map[string]string
	if err := json.Unmarshal(frames[0].Payload, &got); err != nil {
		t.Fatal(err)
	}
	if got["hour"] != "15" || got["minute"] != "52" || got["second"] != "31" || got["utc"] != "1797090751" || got["offset"] != "197" || len(got["taskId"]) != 32 {
		t.Errorf("payload %v", got)
	}
}

func TestLocalRepliesBasics(t *testing.T) {
	now := time.Now()
	cases := []struct {
		name string
		pkt  []byte
		want []byte
		end  bool
	}{
		{"connect", mqttConnect(), []byte{0x20, 0x02, 0, 0}, false},
		{"ping", []byte{0xC0, 0}, []byte{0xD0, 0}, false},
		{"subscribe", []byte{0x82, 9, 0, 5, 0, 4, 'a', '/', 'b', 'c', 1}, []byte{0x90, 3, 0, 5, 1}, false},
		{"subscribe qos2", []byte{0x82, 9, 0, 5, 0, 4, 'a', '/', 'b', 'c', 2}, []byte{0x90, 3, 0, 5, 1}, false},
		{"disconnect", []byte{0xE0, 0}, nil, true},
	}
	for _, c := range cases {
		r, end := localReplies(c.pkt, now, time.UTC)
		if end != c.end {
			t.Errorf("%s: close=%v", c.name, end)
		}
		if c.want == nil {
			continue
		}
		if len(r) != 1 || !bytes.Equal(r[0], c.want) {
			t.Errorf("%s: got %x want %x", c.name, r, c.want)
		}
	}
}

func TestRelayLocalMode(t *testing.T) {
	dir := t.TempDir()
	store, err := OpenStore(filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	cert, err := LoadOrCreateCert(dir)
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	r := &Relay{
		Store:        store,
		Dial:         func(context.Context, int) (net.Conn, error) { t.Error("dial"); return nil, io.EOF },
		DialTLS:      func(context.Context, int, string) (net.Conn, error) { t.Error("dialtls"); return nil, io.EOF },
		TLS:          ServerTLSConfig(cert),
		TLSPorts:     map[int]bool{port: true},
		LocalClients: map[string]bool{"127.0.0.1": true},
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go r.Serve(ctx, l)

	c, err := tls.Dial("tcp", l.Addr().String(), &tls.Config{InsecureSkipVerify: true})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.Write(mqttConnect())
	ack := make([]byte, 4)
	c.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := io.ReadFull(c, ack); err != nil || !bytes.Equal(ack, []byte{0x20, 2, 0, 0}) {
		t.Fatalf("connack %x err %v", ack, err)
	}
	c.Close()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		conns, _ := store.Conns(5)
		if len(conns) == 1 && conns[0].State == StateClosed {
			if conns[0].Mode != "local" {
				t.Errorf("mode %q", conns[0].Mode)
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("connection not closed in local mode")
}

func TestPrune(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	id, _ := store.NewConn("192.0.2.1", 8883)
	store.AddFrame(id, "up", Frame{Summary: "x"})
	store.AddFrame(id, "up", Frame{Data: []byte{1}, Topic: "loc/tsp/A", Payload: []byte{1}})
	store.EndConn(id, 0, 0, true)
	n, err := store.Prune(time.Now().Add(48*time.Hour), 24*time.Hour, 72*time.Hour)
	if err != nil || n != 1 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	f, _ := store.Frames(0, 0, 10, false)
	if len(f) != 1 || f[0].Topic != "loc/tsp/A" {
		t.Fatalf("frames %+v", f)
	}
	n, _ = store.Prune(time.Now().Add(200*time.Hour), 24*time.Hour, 72*time.Hour)
	conns, _ := store.Conns(5)
	if n != 2 || len(conns) != 0 {
		t.Errorf("n=%d conns=%d", n, len(conns))
	}
}

func TestLatestTelemetryPerSerial(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for _, sn := range []string{"SX0000TEST001A", "SX0000TEST001B"} {
		id, _ := store.NewConn("192.0.2.1", 8883)
		store.SetMode(id, "local")
		p := sampleTelemetry(sn)
		topic := "loc/tsp/" + sn
		body := append([]byte{0, byte(len(topic))}, topic...)
		body = append(body, p...)
		pkt := append([]byte{0x30, byte(len(body)&0x7f | 0x80), byte(len(body) >> 7)}, body...)
		store.AddFrame(id, "up", Frame{Data: pkt, Topic: topic, Payload: p})
	}
	list, err := store.LatestTelemetry()
	if err != nil || len(list) != 2 || list[0].Mode != "local" {
		t.Fatalf("list=%+v err=%v", list, err)
	}
	since, err := store.TelemetrySince(time.Now().Add(-time.Hour))
	if err != nil || len(since) != 2 {
		t.Fatalf("since=%d err=%v", len(since), err)
	}
}

func sampleTelemetry(string) []byte {
	b, _ := hex.DecodeString(sampleFrame)
	return b
}

func sampleTelemetryBytes() []byte { return sampleTelemetry("") }

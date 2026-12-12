package main

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type fakeCtl struct {
	set map[string]bool
}

func (f *fakeCtl) IsLocal(ip string) bool { return f.set[ip] }
func (f *fakeCtl) SetLocal(ip string, on bool) error {
	f.set[ip] = on
	return nil
}

func TestCloudCutEndpoint(t *testing.T) {
	store := newStore(t)
	id, _ := store.NewConn("192.0.2.9", 8883)
	p := sampleTelemetryBytes()
	store.AddFrame(id, "up", Frame{Data: p, Topic: "loc/tsp/SX0000TEST001A", Payload: p})
	ctl := &fakeCtl{set: map[string]bool{}}
	h, err := NewWeb(store, nil, time.UTC, ctl)
	if err != nil {
		t.Fatal(err)
	}
	post := func(path, ctype, body string) int {
		req := httptest.NewRequest("POST", path, strings.NewReader(body))
		if ctype != "" {
			req.Header.Set("Content-Type", ctype)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	const path = "/api/inverters/192.0.2.9/cloud-cut"
	if c := post(path, "text/plain", `{"cut":true}`); c != 415 {
		t.Errorf("content type: %d", c)
	}
	if c := post(path, "application/json", `{}`); c != 400 {
		t.Errorf("missing body field: %d", c)
	}
	if c := post("/api/inverters/192.0.2.99/cloud-cut", "application/json", `{"cut":true}`); c != 404 {
		t.Errorf("unknown inverter: %d", c)
	}
	if c := post(path, "application/json", `{"cut":true}`); c != 200 || !ctl.set["192.0.2.9"] {
		t.Errorf("cut: %d %v", c, ctl.set)
	}
	if c := post(path, "application/json", `{"cut":false}`); c != 200 || ctl.set["192.0.2.9"] {
		t.Errorf("restore: %d %v", c, ctl.set)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/fragment", nil))
	if !strings.Contains(rec.Body.String(), `data-cut="192.0.2.9"`) {
		t.Error("card has no switch")
	}
}

func TestSetLocalSwitchesAndKicksConnection(t *testing.T) {
	store := newStore(t)
	cloud, _ := net.Listen("tcp", "127.0.0.1:0")
	defer cloud.Close()
	dials := make(chan struct{}, 4)
	go func() {
		for {
			c, err := cloud.Accept()
			if err != nil {
				return
			}
			go io.Copy(io.Discard, c)
		}
	}()
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	r := &Relay{
		Store: store,
		Dial: func(context.Context, int) (net.Conn, error) {
			dials <- struct{}{}
			return net.Dial("tcp", cloud.Addr().String())
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go r.Serve(ctx, l)

	c1, _ := net.Dial("tcp", l.Addr().String())
	defer c1.Close()
	c1.Write(mqttConnect())
	select {
	case <-dials:
	case <-time.After(3 * time.Second):
		t.Fatal("forwarding did not dial")
	}

	if err := r.SetLocal("127.0.0.1", true); err != nil {
		t.Fatal(err)
	}
	c1.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := c1.Read(make([]byte, 1)); err == nil {
		t.Fatal("open connection was not closed")
	}

	c2, _ := net.Dial("tcp", l.Addr().String())
	defer c2.Close()
	c2.Write(mqttConnect())
	ack := make([]byte, 4)
	c2.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := io.ReadFull(c2, ack); err != nil || !bytes.Equal(ack, []byte{0x20, 2, 0, 0}) {
		t.Fatalf("local connack %x err %v", ack, err)
	}
	select {
	case <-dials:
		t.Fatal("local connection dialed the cloud")
	default:
	}

	list, _ := store.LocalClients()
	if len(list) != 1 || list[0] != "127.0.0.1" {
		t.Errorf("stored %v", list)
	}
	r2 := &Relay{Store: store}
	if err := r2.LoadLocal(); err != nil || !r2.IsLocal("127.0.0.1") {
		t.Errorf("not restored: %v", err)
	}
	if err := r.SetLocal("127.0.0.1", false); err != nil || r.IsLocal("127.0.0.1") {
		t.Errorf("not restored to forwarding: %v", err)
	}
}

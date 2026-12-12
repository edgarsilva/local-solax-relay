package main

import (
	"bytes"
	"context"
	"io"
	"net"
	"path/filepath"
	"testing"
	"time"
)

func newStore(t *testing.T) *Store {
	t.Helper()
	s, err := OpenStore(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestLocalClientNeverDialsOnPlainPort(t *testing.T) {
	store := newStore(t)
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	dialed := make(chan struct{}, 2)
	r := &Relay{
		Store:        store,
		Dial:         func(context.Context, int) (net.Conn, error) { dialed <- struct{}{}; return nil, io.EOF },
		LocalClients: map[string]bool{"127.0.0.1": true},
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go r.Serve(ctx, l)
	c, err := net.Dial("tcp", l.Addr().String())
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
	select {
	case <-dialed:
		t.Fatal("local client reached the upstream")
	default:
	}
}

func TestIdleTimeoutSharedAcrossDirections(t *testing.T) {
	store := newStore(t)
	cloud, _ := net.Listen("tcp", "127.0.0.1:0")
	defer cloud.Close()
	go func() {
		c, err := cloud.Accept()
		if err == nil {
			io.Copy(io.Discard, c)
		}
	}()
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	r := &Relay{
		Store:       store,
		Dial:        func(context.Context, int) (net.Conn, error) { return net.Dial("tcp", cloud.Addr().String()) },
		IdleTimeout: 400 * time.Millisecond,
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go r.Serve(ctx, l)
	c, _ := net.Dial("tcp", l.Addr().String())
	defer c.Close()
	for i := 0; i < 12; i++ {
		if _, err := c.Write([]byte("x")); err != nil {
			t.Fatalf("cut after %d writes: %v", i, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func TestIdleTimeoutClosesSilentConnection(t *testing.T) {
	store := newStore(t)
	cloud, _ := net.Listen("tcp", "127.0.0.1:0")
	defer cloud.Close()
	go func() {
		c, err := cloud.Accept()
		if err == nil {
			io.Copy(io.Discard, c)
		}
	}()
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	r := &Relay{
		Store:       store,
		Dial:        func(context.Context, int) (net.Conn, error) { return net.Dial("tcp", cloud.Addr().String()) },
		IdleTimeout: 300 * time.Millisecond,
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go r.Serve(ctx, l)
	c, _ := net.Dial("tcp", l.Addr().String())
	defer c.Close()
	c.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := c.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("expected close, got %v", err)
	}
}

func TestLocalRejectsBrokenPackets(t *testing.T) {
	now := time.Now()
	for name, pkt := range map[string][]byte{
		"qos3 publish":    {0x36, 5, 0, 1, 'a', 0, 1},
		"empty subscribe": {0x82, 2, 0, 1},
		"bad sub qos":     {0x82, 6, 0, 1, 0, 1, 'a', 3},
		"bad sub flags":   {0x80, 6, 0, 1, 0, 1, 'a', 0},
		"truncated":       {0x30},
		"reserved type":   {0x00, 0},
		"auth type":       {0xF0, 0},
		"connect flags":   {0x11, 2, 0, 0},
	} {
		if _, closed := localReplies(pkt, now, time.UTC); !closed {
			t.Errorf("%s: not closed", name)
		}
	}
	bad := []byte{0x10, 12, 0, 4, 'M', 'Q', 'T', 'T', 5, 2, 0, 60, 0, 0}
	r, closed := localReplies(bad, now, time.UTC)
	if !closed || len(r) != 1 || !bytes.Equal(r[0], []byte{0x20, 2, 0, 1}) {
		t.Errorf("mqtt5 connect: %x closed=%v", r, closed)
	}
	if r, closed := localReplies([]byte{0xA2, 5, 0, 9, 0, 1, 'a'}, now, time.UTC); closed || !bytes.Equal(r[0], []byte{0xB0, 2, 0, 9}) {
		t.Errorf("unsubscribe: %x", r)
	}
	if r, closed := localReplies([]byte{0x62, 2, 0, 3}, now, time.UTC); closed || !bytes.Equal(r[0], []byte{0x70, 2, 0, 3}) {
		t.Errorf("pubrel: %x", r)
	}
}

func TestTotalsIgnoreStaleInverters(t *testing.T) {
	store := newStore(t)
	h, _ := NewWeb(store, nil, time.UTC, nil)
	_ = h
	w := &Web{loc: time.UTC}
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	list := []Telemetry{
		{ACPowerW: 1000, EnergyTodayKWh: 2, AgeSec: 30, Time: now.Add(-time.Minute)},
		{ACPowerW: 900, EnergyTodayKWh: 4, AgeSec: 5000, Time: now.Add(-24 * time.Hour)},
	}
	watts, kwh, fresh := w.totals(list, now)
	if watts != 1000 || kwh != 2 || fresh != 1 {
		t.Errorf("watts=%d kwh=%v fresh=%d", watts, kwh, fresh)
	}
}

func TestChartCarriesMissingInverter(t *testing.T) {
	store := newStore(t)
	w := &Web{store: store, loc: time.UTC}
	now := time.Now().UTC()
	day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	for i, sn := range []string{"A", "B"} {
		id, _ := store.NewConn("192.0.2."+string(rune('1'+i)), 8883)
		for k := 0; k < 4; k++ {
			if sn == "B" && k > 1 {
				continue
			}
			p := append([]byte(nil), sampleTelemetryBytes()...)
			topic := "loc/tsp/" + sn
			store.AddFrameAt(id, "up", Frame{Data: p, Topic: topic, Payload: p}, day.Add(8*time.Hour+time.Duration(k)*5*time.Minute))
		}
	}
	c, err := w.buildChart(day.Add(9 * time.Hour))
	if err != nil || !c.Has || c.Line == "" {
		t.Fatalf("chart %+v err %v", c, err)
	}
}

func TestMigrationBackfillsPayloadLen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	s, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	p := sampleTelemetryBytes()
	id, _ := s.NewConn("192.0.2.1", 8883)
	s.db.Exec(`INSERT INTO frames(conn_id, ts_ms, dir, size, summary, data, topic, payload, payload_len) VALUES(?,?,?,?,?,?,?,?,0)`,
		id, time.Now().UnixMilli(), "up", 195, "x", p, "loc/tsp/A", p)
	s.Close()
	s, err = OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	list, err := s.LatestTelemetry()
	if err != nil || len(list) != 1 {
		t.Fatalf("list %d err %v", len(list), err)
	}
}

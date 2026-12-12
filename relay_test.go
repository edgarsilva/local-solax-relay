package main

import (
	"context"
	"io"
	"net"
	"path/filepath"
	"testing"
	"time"
)

func TestRelayForwardsAndRecords(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	cloud, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer cloud.Close()
	received := make(chan []byte, 1)
	go func() {
		c, err := cloud.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		buf := make([]byte, len(mqttConnect()))
		if _, err := io.ReadFull(c, buf); err != nil {
			return
		}
		received <- buf
		c.Write([]byte{0x20, 0x02, 0x00, 0x00})
	}()

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	relay := &Relay{Store: store, Dial: func(context.Context, int) (net.Conn, error) { return net.Dial("tcp", cloud.Addr().String()) }}
	go relay.Serve(ctx, l)

	c, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.Write(mqttConnect()); err != nil {
		t.Fatal(err)
	}
	reply := make([]byte, 4)
	c.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := io.ReadFull(c, reply); err != nil {
		t.Fatalf("client read: %v", err)
	}
	if reply[0] != 0x20 {
		t.Fatalf("reply %x", reply)
	}
	select {
	case got := <-received:
		if string(got) != string(mqttConnect()) {
			t.Fatalf("upstream got %x", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("upstream received nothing")
	}
	c.Close()

	deadline := time.Now().Add(3 * time.Second)
	for {
		frames, err := store.Frames(0, 0, 10, false)
		if err != nil {
			t.Fatal(err)
		}
		conns, err := store.Conns(10)
		if err != nil {
			t.Fatal(err)
		}
		if len(frames) == 2 && len(conns) == 1 && conns[0].State == StateClosed {
			if conns[0].Kind != "mqtt" || conns[0].BytesUp != int64(len(mqttConnect())) || conns[0].BytesDown != 4 {
				t.Fatalf("conn row %+v", conns[0])
			}
			dirs := map[string]string{}
			for _, f := range frames {
				dirs[f.Dir] = f.Summary
			}
			if dirs["down"] != "CONNACK" {
				t.Fatalf("down summary %q", dirs["down"])
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("frames=%d conns=%+v", len(frames), conns)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestRelayRecordsUpstreamFailure(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	relay := &Relay{Store: store, Dial: func(context.Context, int) (net.Conn, error) { return nil, io.ErrClosedPipe }}
	go relay.Serve(ctx, l)
	c, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	deadline := time.Now().Add(3 * time.Second)
	for {
		conns, _ := store.Conns(10)
		if len(conns) == 1 && conns[0].State == StateFailed {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("conns=%+v", conns)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

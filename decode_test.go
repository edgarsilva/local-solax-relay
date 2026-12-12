package main

import (
	"encoding/binary"
	"strings"
	"testing"
)

func mqttConnect() []byte {
	body := []byte{0, 4, 'M', 'Q', 'T', 'T', 4, 2, 0, 60, 0, 3, 'a', 'b', 'c'}
	return append([]byte{0x10, byte(len(body))}, body...)
}

func mqttPublish() []byte {
	body := append([]byte{0, 3, 'a', '/', 'b'}, []byte("hello")...)
	return append([]byte{0x30, byte(len(body))}, body...)
}

func clientHello(host string) []byte {
	name := append([]byte{0, byte(len(host) + 3), 0, 0, byte(len(host))}, []byte(host)...)
	ext := append([]byte{0, 0, 0, byte(len(name))}, name...)
	var hs []byte
	hs = append(hs, 3, 3)
	hs = append(hs, make([]byte, 32)...)
	hs = append(hs, 0)
	hs = append(hs, 0, 2, 0x13, 0x01)
	hs = append(hs, 1, 0)
	hs = append(hs, byte(len(ext)>>8), byte(len(ext)))
	hs = append(hs, ext...)
	msg := []byte{1, 0, byte(len(hs) >> 8), byte(len(hs))}
	msg = append(msg, hs...)
	rec := []byte{22, 3, 1, 0, 0}
	binary.BigEndian.PutUint16(rec[3:], uint16(len(msg)))
	return append(rec, msg...)
}

func TestDetectKind(t *testing.T) {
	cases := map[string]struct {
		in   []byte
		want string
	}{
		"mqtt": {mqttConnect(), "mqtt"},
		"tls":  {clientHello("x.example"), "tls"},
		"raw":  {[]byte("GET / HTTP/1.1"), "raw"},
	}
	for name, c := range cases {
		if got := detectKind(c.in); got != c.want {
			t.Errorf("%s: got %s want %s", name, got, c.want)
		}
	}
}

func TestMQTTSplitAcrossChunks(t *testing.T) {
	d := newDecoder("mqtt")
	all := append(mqttConnect(), mqttPublish()...)
	if got := d.Feed(all[:7]); len(got) != 0 {
		t.Fatalf("partial chunk produced %d frames", len(got))
	}
	got := d.Feed(all[7:])
	if len(got) != 2 {
		t.Fatalf("got %d frames want 2", len(got))
	}
	if !strings.Contains(got[0].Summary, `client="abc"`) || !strings.Contains(got[0].Summary, "keepalive=60s") {
		t.Errorf("connect summary: %s", got[0].Summary)
	}
	if got[1].Summary != `PUBLISH topic="a/b" qos=0 payload=5B` {
		t.Errorf("publish summary: %s", got[1].Summary)
	}
	if string(got[0].Data) != string(mqttConnect()) {
		t.Errorf("connect data altered")
	}
}

func TestMQTTGarbageFallsBackToRaw(t *testing.T) {
	d := newDecoder("mqtt")
	got := d.Feed([]byte{0x00, 0x01, 0x02})
	if len(got) != 1 || !strings.HasPrefix(got[0].Summary, "raw ") {
		t.Fatalf("got %+v", got)
	}
	if got := d.Feed([]byte("more")); len(got) != 1 || !strings.HasPrefix(got[0].Summary, "raw ") {
		t.Fatalf("after fallback got %+v", got)
	}
}

func TestTLSClientHelloSNI(t *testing.T) {
	got := newDecoder("tls").Feed(clientHello("mqtt001.solaxcloud.com"))
	if len(got) != 1 {
		t.Fatalf("got %d frames", len(got))
	}
	if got[0].SNI != "mqtt001.solaxcloud.com" {
		t.Errorf("sni: %q", got[0].SNI)
	}
	if !strings.Contains(got[0].Summary, "ClientHello sni=mqtt001.solaxcloud.com") {
		t.Errorf("summary: %s", got[0].Summary)
	}
}

func TestTLSTruncatedHelloDoesNotPanic(t *testing.T) {
	full := clientHello("mqtt001.solaxcloud.com")
	for n := 0; n < len(full); n++ {
		newDecoder("tls").Feed(full[:n])
	}
}

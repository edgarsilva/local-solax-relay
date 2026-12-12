package main

import (
	"encoding/binary"
	"fmt"
	"strings"
)

// Frame is one decoded unit of traffic with a one-line summary.
type Frame struct {
	Data    []byte
	Summary string
	SNI     string
	Topic   string
	Payload []byte
}

// Decoder turns a stream of bytes in one direction into frames.
type Decoder interface {
	Feed(b []byte) []Frame
}

func detectKind(b []byte) string {
	if len(b) >= 3 && b[0] == 0x16 && b[1] == 0x03 {
		return "tls"
	}
	if len(b) >= 1 && b[0] == 0x10 {
		return "mqtt"
	}
	return "raw"
}

func newDecoder(kind string) Decoder {
	switch kind {
	case "tls":
		return &tlsDecoder{}
	case "mqtt":
		return &mqttDecoder{}
	}
	return rawDecoder{}
}

func clone(b []byte) []byte {
	return append([]byte(nil), b...)
}

type rawDecoder struct{}

func (rawDecoder) Feed(b []byte) []Frame {
	n := min(len(b), 60)
	var sb strings.Builder
	for _, c := range b[:n] {
		if c >= 32 && c < 127 {
			sb.WriteByte(c)
		} else {
			sb.WriteByte('.')
		}
	}
	return []Frame{{Data: clone(b), Summary: fmt.Sprintf("raw %dB %s", len(b), sb.String())}}
}

type reader struct {
	b   []byte
	bad bool
}

func (r *reader) take(n int) []byte {
	if r.bad || n < 0 || len(r.b) < n {
		r.bad = true
		return nil
	}
	v := r.b[:n]
	r.b = r.b[n:]
	return v
}

func (r *reader) u8() int {
	v := r.take(1)
	if v == nil {
		return 0
	}
	return int(v[0])
}

func (r *reader) u16() int {
	v := r.take(2)
	if v == nil {
		return 0
	}
	return int(binary.BigEndian.Uint16(v))
}

type tlsDecoder struct {
	pending []byte
}

func (t *tlsDecoder) Feed(b []byte) []Frame {
	t.pending = append(t.pending, b...)
	var parts []string
	var sni string
	off := 0
	for off+5 <= len(t.pending) {
		typ := t.pending[off]
		if typ < 20 || typ > 23 {
			off = len(t.pending)
			parts = append(parts, "unknown")
			break
		}
		n := int(binary.BigEndian.Uint16(t.pending[off+3 : off+5]))
		end := off + 5 + n
		if end > len(t.pending) {
			break
		}
		body := t.pending[off+5 : end]
		switch typ {
		case 20:
			parts = append(parts, "change_cipher_spec")
		case 21:
			parts = append(parts, "alert")
		case 22:
			name, host := handshakeName(body)
			parts = append(parts, name)
			if host != "" {
				sni = host
			}
		case 23:
			parts = append(parts, fmt.Sprintf("application_data %dB", n))
		}
		off = end
	}
	if len(parts) == 0 {
		if len(t.pending) > mqttMaxPacket {
			t.pending = nil
		}
		return nil
	}
	data := clone(t.pending[:off])
	t.pending = append([]byte(nil), t.pending[off:]...)
	return []Frame{{Data: data, Summary: "TLS " + strings.Join(parts, ", "), SNI: sni}}
}

func handshakeName(body []byte) (name, sni string) {
	if len(body) == 0 {
		return "handshake", ""
	}
	switch body[0] {
	case 1:
		if host := sniFrom(body); host != "" {
			return "ClientHello sni=" + host, host
		}
		return "ClientHello", ""
	case 2:
		return "ServerHello", ""
	case 11:
		return "Certificate", ""
	case 14:
		return "ServerHelloDone", ""
	case 16:
		return "ClientKeyExchange", ""
	}
	return "handshake", ""
}

func sniFrom(h []byte) string {
	if len(h) < 4 {
		return ""
	}
	r := reader{b: h[4:]}
	r.take(34)
	r.take(r.u8())
	r.take(r.u16())
	r.take(r.u8())
	ext := reader{b: r.take(r.u16())}
	for !ext.bad && len(ext.b) > 0 {
		t := ext.u16()
		body := ext.take(ext.u16())
		if ext.bad || t != 0 {
			continue
		}
		l := reader{b: body}
		l.take(2)
		l.take(1)
		name := l.take(l.u16())
		if !l.bad {
			return string(name)
		}
	}
	return ""
}

const (
	lenOK = iota
	lenIncomplete
	lenInvalid
)

func remainingLength(b []byte) (value, used, status int) {
	mult := 1
	for i := 0; i < len(b) && i < 4; i++ {
		value += int(b[i]&0x7f) * mult
		if b[i]&0x80 == 0 {
			return value, i + 1, lenOK
		}
		mult *= 128
	}
	if len(b) >= 4 {
		return 0, 0, lenInvalid
	}
	return 0, 0, lenIncomplete
}

const mqttMaxPacket = 1 << 16

type mqttDecoder struct {
	buf             []byte
	raw             bool
	keepCredentials bool
}

func (d *mqttDecoder) Feed(b []byte) []Frame {
	if d.raw {
		return rawDecoder{}.Feed(b)
	}
	d.buf = append(d.buf, b...)
	var out []Frame
	for len(d.buf) > 0 {
		typ := d.buf[0] >> 4
		if typ == 0 {
			return d.fallback(out)
		}
		n, used, st := remainingLength(d.buf[1:])
		if st == lenInvalid {
			return d.fallback(out)
		}
		if st == lenIncomplete {
			break
		}
		total := 1 + used + n
		if total > mqttMaxPacket {
			return d.fallback(out)
		}
		if len(d.buf) < total {
			break
		}
		out = append(out, mqttFrame(d.buf[:total], d.buf[0], d.buf[1+used:total], d.keepCredentials))
		d.buf = d.buf[total:]
	}
	return out
}

func (d *mqttDecoder) fallback(out []Frame) []Frame {
	d.raw = true
	rest := d.buf
	d.buf = nil
	return append(out, rawDecoder{}.Feed(rest)...)
}

var mqttNames = map[byte]string{
	1: "CONNECT", 2: "CONNACK", 3: "PUBLISH", 4: "PUBACK", 5: "PUBREC",
	6: "PUBREL", 7: "PUBCOMP", 8: "SUBSCRIBE", 9: "SUBACK", 10: "UNSUBSCRIBE",
	11: "UNSUBACK", 12: "PINGREQ", 13: "PINGRESP", 14: "DISCONNECT", 15: "AUTH",
}

// redactCredentials overwrites the MQTT user name and password of a CONNECT
// packet with asterisks. off is the offset of r.b inside data. When the
// position of the credentials cannot be found, everything after the client
// id is overwritten.
func redactCredentials(data []byte, off, level, flags int, r reader) {
	star := func(from, to int) {
		for i := from; i < to && i < len(data); i++ {
			data[i] = '*'
		}
	}
	if level != 3 && level != 4 {
		star(off, len(data))
		return
	}
	pos := off
	skip := func() (int, int, bool) {
		n := r.u16()
		start := pos + 2
		r.take(n)
		if r.bad {
			return 0, 0, false
		}
		pos = start + n
		return start, pos, true
	}
	if flags&0x04 != 0 {
		if _, _, ok := skip(); !ok {
			star(off, len(data))
			return
		}
		if _, _, ok := skip(); !ok {
			star(off, len(data))
			return
		}
	}
	for _, bit := range []byte{0x80, 0x40} {
		if flags&int(bit) == 0 {
			continue
		}
		a, b, ok := skip()
		if !ok {
			star(pos, len(data))
			return
		}
		star(a, b)
	}
}

func mqttFrame(pkt []byte, h byte, body []byte, keepCredentials bool) Frame {
	f := Frame{Data: clone(pkt)}
	name := mqttNames[h>>4]
	switch h >> 4 {
	case 1:
		r := reader{b: body}
		proto := string(r.take(r.u16()))
		level := r.u8()
		flags := r.u8()
		keepalive := r.u16()
		if level == 5 {
			n, used, st := remainingLength(r.b)
			if st == lenOK {
				r.take(used + n)
			}
		}
		client := string(r.take(r.u16()))
		if !r.bad && flags&0xC0 != 0 && !keepCredentials {
			redactCredentials(f.Data, len(pkt)-len(r.b), level, flags, r)
		}
		if r.bad {
			f.Summary = name
		} else {
			f.Summary = fmt.Sprintf("CONNECT proto=%s v%d client=%q keepalive=%ds", proto, level, client, keepalive)
		}
		return f
	case 3:
		qos := (h >> 1) & 3
		r := reader{b: body}
		topic := string(r.take(r.u16()))
		if qos > 0 {
			r.u16()
		}
		if r.bad {
			f.Summary = name
			return f
		}
		f.Topic = topic
		f.Payload = clone(r.b)
		f.Summary = fmt.Sprintf("PUBLISH topic=%q qos=%d payload=%dB", topic, qos, len(r.b))
		return f
	}
	if name == "" {
		name = fmt.Sprintf("type%d", h>>4)
	}
	f.Summary = name
	return f
}

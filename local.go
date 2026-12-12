package main

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"time"
)

const syncTimePrefix = "reqsynctime/"

func mqttVarInt(n int) []byte {
	var out []byte
	for {
		b := byte(n % 128)
		n /= 128
		if n > 0 {
			b |= 0x80
		}
		out = append(out, b)
		if n == 0 {
			return out
		}
	}
}

func mqttPublishPacket(topic string, payload []byte) []byte {
	body := append([]byte{byte(len(topic) >> 8), byte(len(topic))}, topic...)
	body = append(body, payload...)
	pkt := append([]byte{0x30}, mqttVarInt(len(body))...)
	return append(pkt, body...)
}

func syncTimePayload(now time.Time, loc *time.Location) []byte {
	id := make([]byte, 16)
	rand.Read(id)
	l := now.In(loc)
	return []byte(fmt.Sprintf(
		`{"st":"0","month":"%d","hour":"%d","offset":"197","year":"%d","utc":"%d","index":"16","day":"%d","taskId":"%s","minute":"%d","second":"%d"}`,
		int(l.Month()), l.Hour(), l.Year(), now.Unix(), l.Day(), hex.EncodeToString(id), l.Minute(), l.Second()))
}

// localReplies returns the packets a cloud broker would send for one packet
// from an inverter. closeConn is set for DISCONNECT and for any packet that
// breaks MQTT 3.1.1.
func localReplies(pkt []byte, now time.Time, loc *time.Location) (replies [][]byte, closeConn bool) {
	if len(pkt) < 2 {
		return nil, true
	}
	typ, flags := pkt[0]>>4, pkt[0]&0x0f
	_, used, st := remainingLength(pkt[1:])
	if st != lenOK {
		return nil, true
	}
	body := pkt[1+used:]
	r := reader{b: body}
	switch typ {
	case 1:
		if flags != 0 {
			return nil, true
		}
		if string(r.take(r.u16())) != "MQTT" || r.u8() != 4 {
			return [][]byte{{0x20, 0x02, 0x00, 0x01}}, true
		}
		return [][]byte{{0x20, 0x02, 0x00, 0x00}}, r.bad
	case 3:
		qos := (flags >> 1) & 3
		if qos == 3 {
			return nil, true
		}
		topic := string(r.take(r.u16()))
		var id []byte
		if qos > 0 {
			id = r.take(2)
		}
		if r.bad {
			return nil, true
		}
		switch qos {
		case 1:
			replies = append(replies, []byte{0x40, 0x02, id[0], id[1]})
		case 2:
			replies = append(replies, []byte{0x50, 0x02, id[0], id[1]})
		}
		if strings.HasPrefix(topic, syncTimePrefix) {
			replies = append(replies, mqttPublishPacket("respsynctime/"+strings.TrimPrefix(topic, syncTimePrefix), syncTimePayload(now, loc)))
		}
		return replies, false
	case 4, 5, 7:
		if r.take(2); r.bad {
			return nil, true
		}
		return nil, false
	case 6:
		id := r.take(2)
		if flags != 2 || r.bad {
			return nil, true
		}
		return [][]byte{{0x70, 0x02, id[0], id[1]}}, false
	case 8:
		id := r.take(2)
		if flags != 2 || r.bad || len(r.b) == 0 {
			return nil, true
		}
		granted := []byte{}
		for len(r.b) > 0 {
			r.take(r.u16())
			q := r.u8()
			if r.bad || q > 2 {
				return nil, true
			}
			granted = append(granted, byte(min(q, 1)))
		}
		ack := append([]byte{0x90}, mqttVarInt(2+len(granted))...)
		ack = append(ack, id...)
		return [][]byte{append(ack, granted...)}, false
	case 10:
		id := r.take(2)
		if flags != 2 || r.bad || len(r.b) == 0 {
			return nil, true
		}
		return [][]byte{{0xB0, 0x02, id[0], id[1]}}, false
	case 12:
		return [][]byte{{0xD0, 0x00}}, false
	case 14:
		return nil, true
	}
	return nil, true
}

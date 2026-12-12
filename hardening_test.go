package main

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestBasicAuth(t *testing.T) {
	h := BasicAuth(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) { rw.Write([]byte("ok")) }), "u", "p")
	for _, c := range []struct {
		user, pass string
		set        bool
		want       int
	}{{"", "", false, 401}, {"u", "x", true, 401}, {"x", "p", true, 401}, {"u", "p", true, 200}} {
		req := httptest.NewRequest("GET", "/", nil)
		if c.set {
			req.SetBasicAuth(c.user, c.pass)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != c.want {
			t.Errorf("%+v: %d", c, rec.Code)
		}
	}
}

func TestPinFile(t *testing.T) {
	pin := PinFile(filepath.Join(t.TempDir(), "pin"))
	if err := pin([]byte("a")); err != nil {
		t.Fatal(err)
	}
	if err := pin([]byte("a")); err != nil {
		t.Errorf("same cert refused: %v", err)
	}
	if err := pin([]byte("b")); err == nil || !strings.Contains(err.Error(), "changed") {
		t.Errorf("changed cert accepted: %v", err)
	}
}

func TestTLSDecoderSplitRecords(t *testing.T) {
	rec := append([]byte{23, 3, 3, 0, 5}, 1, 2, 3, 4, 5)
	d := &tlsDecoder{}
	if f := d.Feed(rec[:7]); len(f) != 0 {
		t.Fatalf("partial record produced %d frames", len(f))
	}
	f := d.Feed(append(rec[7:], rec...))
	if len(f) != 1 || !strings.Contains(f[0].Summary, "application_data 5B, application_data 5B") || len(f[0].Data) != 20 {
		t.Fatalf("frames %+v", f)
	}
}

func TestShapesPage(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	id, _ := store.NewConn("192.0.2.1", 8883)
	for i := 0; i < 3; i++ {
		store.AddFrame(id, "up", Frame{Data: []byte{1, 2}, Summary: `PUBLISH topic="loc/sup/SX0000TEST001A" qos=0 payload=11B`, Topic: "loc/sup/SX0000TEST001A", Payload: []byte("hello mqtt!")})
	}
	store.AddFrame(id, "down", Frame{Data: []byte{0x20, 2, 0, 0}, Summary: "CONNACK"})
	h, err := NewWeb(store, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/shapes", nil))
	body := rec.Body.String()
	if rec.Code != 200 || !strings.Contains(body, "loc/sup") || !strings.Contains(body, "CONNACK") || !strings.Contains(body, "<td>3</td>") {
		t.Errorf("code %d body %.600s", rec.Code, body)
	}
}

func connectWithCredentials(will bool) []byte {
	flags := byte(0xC2)
	body := []byte{0, 4, 'M', 'Q', 'T', 'T', 4, flags, 0, 120, 0, 3, 'c', 'i', 'd'}
	if will {
		body[7] |= 0x04
		body = append(body, 0, 2, 'w', 't', 0, 2, 'w', 'm')
	}
	body = append(body, 0, 6, 'u', 's', 'e', 'r', '0', '1', 0, 6, 's', 'e', 'c', 'r', 'e', 't')
	return append([]byte{0x10, byte(len(body))}, body...)
}

func TestConnectCredentialsAreRedacted(t *testing.T) {
	for _, will := range []bool{false, true} {
		pkt := connectWithCredentials(will)
		orig := append([]byte(nil), pkt...)
		fr := (&mqttDecoder{}).Feed(pkt)
		if len(fr) != 1 {
			t.Fatalf("frames %d", len(fr))
		}
		if bytes.Contains(fr[0].Data, []byte("user01")) || bytes.Contains(fr[0].Data, []byte("secret")) {
			t.Errorf("will=%v: credentials stored: %q", will, fr[0].Data)
		}
		if !bytes.Contains(fr[0].Data, []byte("cid")) || len(fr[0].Data) != len(orig) {
			t.Errorf("will=%v: packet shape changed: %q", will, fr[0].Data)
		}
		if !bytes.Equal(pkt, orig) {
			t.Error("input bytes were modified")
		}
	}
}

func TestStoredConnectsAreRedactedOnOpen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	s, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := s.NewConn("192.0.2.101", 8883)
	s.AddFrame(id, "up", Frame{Data: connectWithCredentials(false), Summary: `CONNECT proto=MQTT v4 client="cid" keepalive=120s`})
	s.db.Exec(`DELETE FROM meta`)
	s.Close()
	s, err = OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	f, _ := s.Frame(1)
	if bytes.Contains(f.Data, []byte("secret")) {
		t.Errorf("stored credentials remain: %q", f.Data)
	}
}

func TestLoopbackAddr(t *testing.T) {
	for addr, want := range map[string]bool{"127.0.0.1:8080": true, "localhost:80": true, "[::1]:80": true, ":8080": false, "0.0.0.0:80": false, "192.0.2.5:80": false, "bad": false} {
		if got := loopbackAddr(addr); got != want {
			t.Errorf("%s: %v", addr, got)
		}
	}
}

func TestShortTopic(t *testing.T) {
	for in, want := range map[string]string{"loc/tsp/SX0000TEST001A": "loc/tsp", "loc/sup/SX0000TEST001A": "loc/sup", "a/b": "a/b", "base/up/lowercase1": "base/up/lowercase1"} {
		if got := shortTopic(in); got != want {
			t.Errorf("%s: %s", in, got)
		}
	}
}

func TestFontsServed(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	h, _ := NewWeb(store, nil, nil, nil)
	for _, p := range []string{"/fonts/fonts.css", "/fonts/manrope-normal-400.woff2"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", p, nil))
		if rec.Code != 200 || rec.Body.Len() < 100 {
			t.Errorf("%s: %d", p, rec.Code)
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if strings.Contains(rec.Body.String(), "googleapis") || strings.Contains(rec.Body.String(), "gstatic") {
		t.Error("page loads a third-party font")
	}
}

func TestKeepCredentialsFlag(t *testing.T) {
	fr := (&mqttDecoder{keepCredentials: true}).Feed(connectWithCredentials(false))
	if len(fr) != 1 || !bytes.Contains(fr[0].Data, []byte("secret")) {
		t.Errorf("credentials were masked: %q", fr[0].Data)
	}
}

func TestRecentWindow(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	old, _ := store.NewConn("192.0.2.1", 8883)
	store.db.Exec(`UPDATE conns SET started_ms = ?, ended_ms = ? WHERE id = ?`, time.Now().Add(-48*time.Hour).UnixMilli(), time.Now().Add(-47*time.Hour).UnixMilli(), old)
	store.AddFrameAt(old, "up", Frame{Summary: "old", Topic: "a/b", Data: []byte{1}}, time.Now().Add(-48*time.Hour))
	cur, _ := store.NewConn("192.0.2.2", 8883)
	store.AddFrame(cur, "up", Frame{Summary: "new", Topic: "a/b", Data: []byte{1}})
	since := time.Now().Add(-24 * time.Hour)
	conns, _ := store.ConnsSince(30, since)
	frames, _ := store.FramesSince(0, 0, 60, true, since)
	if len(conns) != 1 || conns[0].ID != cur || len(frames) != 1 || frames[0].Summary != "new" {
		t.Errorf("conns=%d frames=%d", len(conns), len(frames))
	}
	if all, _ := store.Frames(0, 0, 60, true); len(all) != 2 {
		t.Errorf("unfiltered frames: %d", len(all))
	}
}

func TestPrivacyMode(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	id, _ := store.NewConn("192.0.2.101", 8883)
	p := sampleTelemetryBytes()
	store.AddFrame(id, "up", Frame{Data: p, Summary: `PUBLISH topic="loc/tsp/SX0000TEST001A" qos=0 payload=168B`, Topic: "loc/tsp/SX0000TEST001A", Payload: p})
	store.AddFrame(id, "up", Frame{Data: []byte("x"), Summary: `CONNECT proto=MQTT v4 client="SX0000TEST001A" keepalive=120s`})
	h, _ := NewWeb(store, map[string]string{"192.0.2.101": "Roof-East"}, nil, &fakeCtl{set: map[string]bool{}})

	get := func(path string, private bool) string {
		req := httptest.NewRequest("GET", path, nil)
		if private {
			req.AddCookie(&http.Cookie{Name: "privacy", Value: "1"})
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Body.String()
	}
	plain := get("/?f=all", false)
	if !strings.Contains(plain, "SX0000TEST001A") || !strings.Contains(plain, "Roof-East") {
		t.Fatal("fixture does not show identifiers when not private")
	}
	for _, path := range []string{"/?f=all", "/fragment?f=all", "/conn/1", "/frame/1", "/frame/2"} {
		body := strings.NewReplacer(`data-cut="192.0.2.101"`, "", `data-inv="192.0.2.101"`, "").Replace(get(path, true))
		for _, secret := range []string{"SX0000TEST001A", "192.0.2.101", "Roof-East"} {
			if strings.Contains(body, secret) {
				t.Errorf("%s leaks %s", path, secret)
			}
		}
	}
	if !strings.Contains(get("/fragment", true), `data-cut="192.0.2.101"`) {
		t.Error("switch lost its address")
	}
	if strings.Contains(get("/frame/1", true), "Whole packet") {
		t.Error("packet dump shown in privacy mode")
	}
	if !strings.Contains(get("/?privacy=1", false), "SX0…01A") {
		t.Error("query switch does not mask")
	}
}

func TestInverterDetailPage(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	id, _ := store.NewConn("192.0.2.101", 8883)
	p := sampleTelemetryBytes()
	store.AddFrame(id, "up", Frame{Data: p, Summary: "x", Topic: "loc/tsp/SX0000TEST001A", Payload: p})
	h, _ := NewWeb(store, map[string]string{"192.0.2.101": "Roof-East"}, nil, &fakeCtl{set: map[string]bool{}})
	get := func(path string, cookie bool) (int, string) {
		req := httptest.NewRequest("GET", path, nil)
		if cookie {
			req.AddCookie(&http.Cookie{Name: "privacy", Value: "1"})
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	code, body := get("/inverter/192.0.2.101", false)
	if code != 200 || !strings.Contains(body, "41.6 V") || !strings.Contains(body, "294 W") || !strings.Contains(body, "Roof-East") {
		t.Errorf("detail: %d %s", code, body)
	}
	if code, _ := get("/inverter/192.0.2.250", false); code != 404 {
		t.Errorf("unknown inverter: %d", code)
	}
	_, private := get("/inverter/192.0.2.101", true)
	if strings.Contains(private, "Roof-East") || strings.Contains(private, "SX0000TEST001A") {
		t.Error("detail leaks in privacy mode")
	}
	if code, icon := get("/favicon.svg", false); code != 200 || !strings.Contains(icon, "<svg") {
		t.Errorf("favicon: %d", code)
	}
	_, page := get("/?privacy=1", false)
	if !strings.Contains(page, `data-inv="192.0.2.101"`) {
		t.Error("details button lost its address in privacy mode")
	}
}

func TestHistoryPages(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	var first int64
	for i := 0; i < 3; i++ {
		id, _ := store.NewConn("192.0.2.101", 8883)
		if i == 0 {
			first = id
		}
	}
	for i := 0; i < 120; i++ {
		p := []byte(fmt.Sprintf("n%03d", i))
		store.AddFrame(first, "up", Frame{Data: p, Summary: "m", Topic: "loc/sup", Payload: p})
	}
	h, _ := NewWeb(store, map[string]string{"192.0.2.101": "Roof-East"}, nil, &fakeCtl{set: map[string]bool{}})
	get := func(path string) (int, string) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		return rec.Code, rec.Body.String()
	}
	seen := map[string]bool{}
	path := "/messages"
	pages := 0
	for path != "" {
		code, body := get(path)
		if code != 200 {
			t.Fatalf("%s: %d", path, code)
		}
		pages++
		for _, m := range regexp.MustCompile(`n\d{3}`).FindAllString(body, -1) {
			if seen[m] {
				t.Fatalf("%s seen twice", m)
			}
			seen[m] = true
		}
		next := regexp.MustCompile(`<a href="([^"]+)">Older</a>`).FindStringSubmatch(body)
		path = ""
		if next != nil {
			path = strings.ReplaceAll(next[1], "&amp;", "&")
		}
	}
	if len(seen) != 120 || pages != 3 {
		t.Errorf("messages: %d seen over %d pages", len(seen), pages)
	}
	_, all := get("/messages?f=all")
	if !strings.Contains(all, "All frames") {
		t.Error("all frames page has no title")
	}
	_, conns := get("/connections")
	if strings.Count(conns, `href="/conn/`) != 3 || strings.Contains(conns, ">Older<") {
		t.Errorf("connections page: %d rows", strings.Count(conns, `href="/conn/`))
	}
	_, private := get("/messages?privacy=1")
	if strings.Contains(private, "Roof-East") || strings.Contains(private, "192.0.2.101") {
		t.Error("message history leaks in privacy mode")
	}
	if !strings.Contains(private, "privacy=1") {
		t.Error("privacy mode lost in the older link")
	}
	_, home := get("/?privacy=1")
	if !strings.Contains(home, `href="/messages?privacy=1"`) || !strings.Contains(home, `href="/connections?privacy=1"`) {
		t.Error("dashboard history links lose privacy mode")
	}
	if code, _ := get("/messages?before=abc"); code != 200 {
		t.Errorf("bad before value: %d", code)
	}
}

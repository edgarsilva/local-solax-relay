package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestWebPages(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	id, _ := store.NewConn("192.0.2.101", 1883)
	store.SetKind(id, "mqtt")
	msg := append([]byte{0, 3, 'a', '/', 'b'}, []byte(`{"p":1}`)...)
	store.AddFrame(id, "up", Frame{Data: append([]byte{0x30, byte(len(msg))}, msg...), Summary: `PUBLISH topic="a/b" qos=0 payload=7B`, Topic: "a/b", Payload: []byte(`{"p":1}`)})
	store.EndConn(id, 12, 0, true)

	h, err := NewWeb(store, map[string]string{"192.0.2.101": "Roof-East"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	defer srv.Close()

	get := func(path string) (int, string) {
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var sb strings.Builder
		buf := make([]byte, 4096)
		for {
			n, err := resp.Body.Read(buf)
			sb.Write(buf[:n])
			if err != nil {
				break
			}
		}
		return resp.StatusCode, sb.String()
	}

	for _, p := range []string{"/", "/fragment", "/conn/1", "/fragment?conn=1"} {
		code, body := get(p)
		if code != 200 || !strings.Contains(body, "Roof-East") || !strings.Contains(body, "a/b") || !strings.Contains(body, `data-frame="1"`) {
			t.Errorf("%s: code=%d body=%.300s", p, code, body)
		}
	}
	if code, _ := get("/conn/x"); code != 404 {
		t.Errorf("bad conn id: %d", code)
	}

	code, body := get("/api/frames?after=0")
	if code != 200 {
		t.Fatalf("api code %d", code)
	}
	var out []map[string]any
	if err := json.Unmarshal([]byte(body), &out); err != nil || len(out) != 1 || out[0]["name"] != "Roof-East" {
		t.Fatalf("api body %s err %v", body, err)
	}
	pl, _ := out[0]["payload"].(map[string]any)
	if out[0]["topic"] != "a/b" || pl["text"] != `{"p":1}` || pl["hex"] != "7b2270223a317d" || pl["json"] == nil {
		t.Errorf("payload fields: %v", out[0])
	}
	if code, body := get("/api/frames?publish=1"); code != 200 || !strings.Contains(body, `"topic":"a/b"`) {
		t.Errorf("publish filter: %d %s", code, body)
	}
	if code, body := get("/frame/1"); code != 200 || !strings.Contains(body, `&#34;p&#34;: 1`) {
		t.Errorf("frame detail: %d %.200s", code, body)
	}
	if code, body := get("/api/frames?after=1"); code != 200 || strings.TrimSpace(body) != "[]" {
		t.Errorf("after filter: %d %s", code, body)
	}
}

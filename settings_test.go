package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newSettingsFixture(t *testing.T) (*Web, *Exports, *Store) {
	t.Helper()
	store, err := OpenStore(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	w, err := NewWeb(store, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	e := NewExports(ctx, store, w)
	w.SetExports(e)
	t.Cleanup(func() {
		e.Shutdown()
		cancel()
	})
	return w, e, store
}

func post(h http.Handler, path string, form url.Values) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func getBody(h http.Handler, path string) string {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
	return rec.Body.String()
}

func TestSettingsMQTTSaveKeepsPasswordSecret(t *testing.T) {
	w, e, store := newSettingsFixture(t)
	rec := post(w, "/settings/mqtt", url.Values{"enabled": {"1"}, "broker": {"tcp://127.0.0.1:1"}, "user": {"relay"}, "password": {"s3cretpw"}})
	if rec.Code != http.StatusSeeOther || !strings.Contains(rec.Header().Get("Location"), "saved=mqtt") {
		t.Fatalf("save: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	var saved MQTTSettings
	store.loadSetting(settingMQTT, &saved)
	if saved.Password != "s3cretpw" || saved.User != "relay" {
		t.Fatalf("saved: %+v", saved)
	}
	page := getBody(w, "/settings")
	if strings.Contains(page, "s3cretpw") {
		t.Error("password shown on the page")
	}
	if !strings.Contains(page, "tcp://127.0.0.1:1") || !strings.Contains(page, "leave empty to keep it") {
		t.Error("broker or keep hint missing")
	}
	post(w, "/settings/mqtt", url.Values{"enabled": {"1"}, "broker": {"tcp://127.0.0.1:2"}, "user": {"relay"}})
	store.loadSetting(settingMQTT, &saved)
	if saved.Password != "s3cretpw" || saved.Broker != "tcp://127.0.0.1:2" {
		t.Errorf("empty password did not keep the old one: %+v", saved)
	}
	post(w, "/settings/mqtt", url.Values{"enabled": {"1"}, "broker": {"tcp://127.0.0.1:2"}, "user": {"relay"}, "clear_password": {"1"}})
	store.loadSetting(settingMQTT, &saved)
	if saved.Password != "" {
		t.Error("password not cleared")
	}
	e.mu.Lock()
	running := e.mqtt != nil
	e.mu.Unlock()
	if !running {
		t.Error("publisher not running after save")
	}
	post(w, "/settings/mqtt", url.Values{"broker": {"tcp://127.0.0.1:2"}})
	e.mu.Lock()
	running = e.mqtt != nil
	e.mu.Unlock()
	if running {
		t.Error("publisher still running after it was turned off")
	}
}

func TestSettingsRejectBadValues(t *testing.T) {
	w, _, store := newSettingsFixture(t)
	for _, form := range []url.Values{
		{"enabled": {"1"}, "broker": {"http://x:1"}},
		{"enabled": {"1"}, "broker": {"nothing"}},
		{"enabled": {"1"}, "broker": {"tcp://h:1"}, "prefix": {"a/#"}},
		{"enabled": {"1"}, "broker": {"tcp://h:1"}, "password": {"p"}},
	} {
		rec := post(w, "/settings/mqtt", form)
		if !strings.Contains(rec.Header().Get("Location"), "error=") {
			t.Errorf("accepted %v", form)
		}
	}
	rec := post(w, "/settings/otlp", url.Values{"enabled": {"1"}, "endpoint": {"tcp://h:4318"}})
	if !strings.Contains(rec.Header().Get("Location"), "error=") {
		t.Error("otlp accepted a tcp address")
	}
	rec = post(w, "/settings/otlp", url.Values{"enabled": {"1"}, "endpoint": {"http://h:4318"}, "headers": {"broken"}})
	if !strings.Contains(rec.Header().Get("Location"), "error=") {
		t.Error("otlp accepted bad headers")
	}
	var m MQTTSettings
	if ok, _ := store.loadSetting(settingMQTT, &m); ok {
		t.Error("invalid settings were saved")
	}
}

func TestSettingsOTLPHeadersSecret(t *testing.T) {
	w, e, _ := newSettingsFixture(t)
	post(w, "/settings/otlp", url.Values{"enabled": {"1"}, "endpoint": {"http://127.0.0.1:1"}, "headers": {"Authorization=Bearer topsecret"}})
	page := getBody(w, "/settings")
	if strings.Contains(page, "topsecret") {
		t.Error("headers shown on the page")
	}
	if !strings.Contains(page, "http://127.0.0.1:1") {
		t.Error("endpoint missing")
	}
	e.mu.Lock()
	running := e.otlp != nil
	e.mu.Unlock()
	if !running {
		t.Error("exporter not running after save")
	}
}

func TestSettingsLockedByFlag(t *testing.T) {
	w, e, _ := newSettingsFixture(t)
	if err := e.LockMQTT(MQTTConfig{Broker: "tcp://127.0.0.1:1", User: "u", Password: "flagpw", Prefix: "solax-relay", DiscoveryPrefix: "homeassistant"}, "the -mqtt flag"); err != nil {
		t.Fatal(err)
	}
	rec := post(w, "/settings/mqtt", url.Values{"enabled": {"1"}, "broker": {"tcp://other:1"}})
	if !strings.Contains(rec.Header().Get("Location"), "error=") {
		t.Error("locked MQTT accepted a change")
	}
	page := getBody(w, "/settings")
	if !strings.Contains(page, "Set by the -mqtt flag") || strings.Contains(page, "flagpw") || strings.Contains(page, `name="broker"`) {
		t.Error("locked section wrong")
	}
}

func TestExportsSwapStopsOldInstance(t *testing.T) {
	w, e, _ := newSettingsFixture(t)
	post(w, "/settings/mqtt", url.Values{"enabled": {"1"}, "broker": {"tcp://127.0.0.1:1"}})
	e.mu.Lock()
	first := e.mqtt
	e.mu.Unlock()
	post(w, "/settings/mqtt", url.Values{"enabled": {"1"}, "broker": {"tcp://127.0.0.1:2"}})
	e.mu.Lock()
	second := e.mqtt
	e.mu.Unlock()
	if first == nil || second == nil || first == second {
		t.Fatal("publisher was not replaced")
	}
	select {
	case <-first.done:
	case <-time.After(5 * time.Second):
		t.Fatal("old publisher still running")
	}
	for len(first.notify) > 0 {
		<-first.notify
	}
	e.frameStored()
	if len(first.notify) != 0 {
		t.Error("old publisher still notified")
	}
}

func TestSettingsPageAndCog(t *testing.T) {
	w, _, _ := newSettingsFixture(t)
	for _, path := range []string{"/", "/messages", "/connections", "/shapes"} {
		if !strings.Contains(getBody(w, path), `href="/settings`) {
			t.Errorf("%s has no settings button", path)
		}
	}
	if !strings.Contains(getBody(w, "/?privacy=1"), `href="/settings?privacy=1"`) {
		t.Error("settings button lost privacy")
	}
	page := getBody(w, "/settings")
	for _, want := range []string{"MQTT and Home Assistant", "OpenTelemetry and Grafana", "/metrics", "/api/inverters"} {
		if !strings.Contains(page, want) {
			t.Errorf("settings page misses %q", want)
		}
	}
}

type slowSender struct{ fakeSender }

func (s *slowSender) Publish(topic string, retain bool, payload []byte) error {
	time.Sleep(2 * time.Second)
	return nil
}

func TestApplyDoesNotBlockFrameHook(t *testing.T) {
	w, e, _ := newSettingsFixture(t)
	done := make(chan struct{})
	close(done)
	e.mu.Lock()
	e.mqtt = &MQTTPublisher{cfg: mqttTestConfig, send: &slowSender{}, notify: make(chan struct{}, 1), done: done, cancel: func() {}}
	e.mu.Unlock()
	finished := make(chan struct{})
	go func() {
		post(w, "/settings/mqtt", url.Values{})
		close(finished)
	}()
	time.Sleep(300 * time.Millisecond)
	start := time.Now()
	e.frameStored()
	if d := time.Since(start); d > 100*time.Millisecond {
		t.Errorf("frame hook blocked %v while settings were applied", d)
	}
	select {
	case <-finished:
	case <-time.After(10 * time.Second):
		t.Fatal("apply did not finish")
	}
}

func TestOTLPMetricsURL(t *testing.T) {
	for in, want := range map[string]string{
		"http://10.0.10.10:4318":             "http://10.0.10.10:4318/v1/metrics",
		"http://10.0.10.10:4318/":            "http://10.0.10.10:4318/v1/metrics",
		"https://c.example.com/otlp/metrics": "https://c.example.com/otlp/metrics",
	} {
		if got := otlpMetricsURL(in); got != want {
			t.Errorf("%s -> %s, want %s", in, got, want)
		}
	}
}

func TestSettingsOTLPPostsToMetricsPath(t *testing.T) {
	paths := make(chan string, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		select {
		case paths <- r.URL.Path + "|" + r.Header.Get("Authorization"):
		default:
		}
		rw.Header().Set("Content-Type", "application/x-protobuf")
	}))
	defer srv.Close()
	w, e, _ := newSettingsFixture(t)
	post(w, "/settings/otlp", url.Values{"enabled": {"1"}, "endpoint": {srv.URL}, "headers": {"Authorization=Basic dGVzdA=="}})
	e.frameStored()
	select {
	case got := <-paths:
		if got != "/v1/metrics|Basic dGVzdA==" {
			t.Errorf("collector got %q", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("collector got no export")
	}
}

func TestSettingsRejectUserinfoWithoutEcho(t *testing.T) {
	w, _, _ := newSettingsFixture(t)
	for _, path := range []string{"/settings/mqtt", "/settings/otlp"} {
		form := url.Values{"enabled": {"1"}, "broker": {"tcp://u:hunter2@h:1"}, "endpoint": {"http://u:hunter2@h:4318"}}
		loc := post(w, path, form).Header().Get("Location")
		if !strings.Contains(loc, "error=") || strings.Contains(loc, "hunter2") {
			t.Errorf("%s: %s", path, loc)
		}
	}
}

func TestLoopbackHostOnly(t *testing.T) {
	h := LoopbackHostOnly(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {}))
	for host, want := range map[string]int{"127.0.0.1:8080": 200, "localhost:8080": 200, "[::1]:8080": 200, "localhost": 200, "evil.example.com:8080": 403, "10.0.40.250:8080": 403} {
		req := httptest.NewRequest("GET", "/", nil)
		req.Host = host
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("%s: %d, want %d", host, rec.Code, want)
		}
	}
}

func TestPublishAllContinuesAfterOneInverterFails(t *testing.T) {
	a, b := mqttTestInverter(), mqttTestInverter()
	b.Serial = "SX0000TEST001B"
	send := &failOnSender{bad: "SX0000TEST001A"}
	p := &MQTTPublisher{cfg: mqttTestConfig, send: send, source: func() ([]Telemetry, error) { return []Telemetry{a, b}, nil }}
	p.reset()
	if err := p.publishAll(); err == nil {
		t.Error("error not returned")
	}
	if send.last("solax-relay/SX0000TEST001B/state") == nil {
		t.Error("second inverter was not published")
	}
}

type failOnSender struct {
	fakeSender
	bad string
}

func (f *failOnSender) Publish(topic string, retain bool, payload []byte) error {
	if strings.Contains(topic, f.bad) {
		return errors.New("rejected")
	}
	return f.fakeSender.Publish(topic, retain, payload)
}

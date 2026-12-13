package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
)

const (
	settingMQTT = "setting.mqtt"
	settingOTLP = "setting.otlp"
)

// MQTTSettings is the saved MQTT export configuration.
type MQTTSettings struct {
	Enabled         bool   `json:"enabled"`
	Broker          string `json:"broker"`
	User            string `json:"user"`
	Password        string `json:"password"`
	Prefix          string `json:"prefix"`
	DiscoveryPrefix string `json:"discovery_prefix"`
}

// OTLPSettings is the saved OpenTelemetry export configuration.
type OTLPSettings struct {
	Enabled  bool   `json:"enabled"`
	Endpoint string `json:"endpoint"`
	Headers  string `json:"headers"`
}

func (s *Store) loadSetting(key string, into any) (bool, error) {
	var raw string
	err := s.db.QueryRow(`SELECT value FROM meta WHERE key = ?`, key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal([]byte(raw), into)
}

func (s *Store) saveSetting(key string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO meta(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, string(raw))
	return err
}

func (m MQTTSettings) config() MQTTConfig {
	c := MQTTConfig{Broker: m.Broker, User: m.User, Password: m.Password,
		Prefix: strings.Trim(m.Prefix, "/"), DiscoveryPrefix: strings.Trim(m.DiscoveryPrefix, "/")}
	if c.Prefix == "" {
		c.Prefix = "solax-relay"
	}
	if c.DiscoveryPrefix == "" {
		c.DiscoveryPrefix = "homeassistant"
	}
	return c
}

func validURL(raw string, schemes ...string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return errors.New("the address is not valid")
	}
	if u.User != nil {
		return errors.New("do not put a user or password in the address; use the user and password fields")
	}
	for _, s := range schemes {
		if u.Scheme == s {
			return nil
		}
	}
	return fmt.Errorf("the address must start with %s://", strings.Join(schemes, "://, "))
}

func validTopicPrefix(p string) error {
	if strings.ContainsAny(p, "+#\x00") || strings.Contains(p, "//") {
		return errors.New("the topic prefix is not valid")
	}
	return nil
}

// Validate checks the fields of enabled MQTT settings.
func (m MQTTSettings) Validate() error {
	if !m.Enabled {
		return nil
	}
	if err := validURL(m.Broker, "tcp", "ssl", "ws", "wss"); err != nil {
		return err
	}
	if m.Password != "" && m.User == "" {
		return errors.New("a password needs a user")
	}
	for _, p := range []string{m.Prefix, m.DiscoveryPrefix} {
		if err := validTopicPrefix(p); err != nil {
			return err
		}
	}
	return nil
}

func parseHeaders(raw string) (map[string]string, error) {
	out := map[string]string{}
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		k, v, ok := strings.Cut(part, "=")
		if !ok || strings.TrimSpace(k) == "" {
			return nil, errors.New("headers must look like name=value,name2=value2")
		}
		out[strings.TrimSpace(k)] = strings.TrimSpace(v)
	}
	return out, nil
}

// Validate checks the fields of enabled OpenTelemetry settings.
func (o OTLPSettings) Validate() error {
	if !o.Enabled {
		return nil
	}
	if err := validURL(o.Endpoint, "http", "https"); err != nil {
		return err
	}
	_, err := parseHeaders(o.Headers)
	return err
}

// Exports owns the running export mechanisms and swaps them when the
// settings change.
type Exports struct {
	ctx     context.Context
	store   *Store
	web     *Web
	applyMu sync.Mutex
	mu      sync.Mutex
	mqtt    *MQTTPublisher
	otlp    *OTLPExporter
	mqttBy  string
	otlpBy  string
}

// NewExports registers the single live-frame listener of the exports.
func NewExports(ctx context.Context, store *Store, web *Web) *Exports {
	e := &Exports{ctx: ctx, store: store, web: web}
	store.OnLiveFrame(e.frameStored)
	return e
}

func (e *Exports) frameStored() {
	e.mu.Lock()
	m, o := e.mqtt, e.otlp
	e.mu.Unlock()
	if m != nil {
		m.FrameStored()
	}
	if o != nil {
		o.FrameStored()
	}
}

// LockMQTT starts MQTT from a flag and makes the settings page read-only for it.
func (e *Exports) LockMQTT(cfg MQTTConfig, by string) error {
	e.applyMu.Lock()
	defer e.applyMu.Unlock()
	p, err := StartMQTT(e.ctx, cfg, e.web.Inverters)
	if err != nil {
		return err
	}
	e.mu.Lock()
	e.mqtt, e.mqttBy = p, by
	e.mu.Unlock()
	return nil
}

// LockOTLP starts OpenTelemetry from the standard environment variables and
// makes the settings page read-only for it.
func (e *Exports) LockOTLP(by string) error {
	e.applyMu.Lock()
	defer e.applyMu.Unlock()
	x, err := StartOTLP(e.ctx, e.web.MetricPoints)
	if err != nil {
		return err
	}
	e.mu.Lock()
	e.otlp, e.otlpBy = x, by
	e.mu.Unlock()
	return nil
}

// Load starts the saved settings that no flag or variable controls.
func (e *Exports) Load() error {
	var m MQTTSettings
	var o OTLPSettings
	if _, err := e.store.loadSetting(settingMQTT, &m); err != nil {
		return err
	}
	if _, err := e.store.loadSetting(settingOTLP, &o); err != nil {
		return err
	}
	e.mu.Lock()
	mqttFree, otlpFree := e.mqttBy == "", e.otlpBy == ""
	e.mu.Unlock()
	if mqttFree && m.Enabled && m.Validate() == nil {
		if err := e.ApplyMQTT(m); err != nil {
			return err
		}
	}
	if otlpFree && o.Enabled && o.Validate() == nil {
		return e.ApplyOTLP(o)
	}
	return nil
}

// otlpMetricsURL adds the metrics path to a collector address that has none.
func otlpMetricsURL(endpoint string) string {
	u, err := url.Parse(endpoint)
	if err != nil || (u.Path != "" && u.Path != "/") {
		return endpoint
	}
	u.Path = "/v1/metrics"
	return u.String()
}

// ApplyMQTT saves the settings and restarts the MQTT publisher with them. The
// old publisher stops before the new one starts.
func (e *Exports) ApplyMQTT(m MQTTSettings) error {
	e.applyMu.Lock()
	defer e.applyMu.Unlock()
	return e.applyMQTT(m)
}

// UpdateMQTT builds the next settings from the saved ones and applies them in
// one step.
func (e *Exports) UpdateMQTT(next func(cur MQTTSettings) MQTTSettings) error {
	e.applyMu.Lock()
	defer e.applyMu.Unlock()
	var cur MQTTSettings
	if _, err := e.store.loadSetting(settingMQTT, &cur); err != nil {
		return err
	}
	return e.applyMQTT(next(cur))
}

func (e *Exports) applyMQTT(m MQTTSettings) error {
	e.mu.Lock()
	by, old := e.mqttBy, e.mqtt
	e.mu.Unlock()
	if by != "" {
		return fmt.Errorf("MQTT is set by %s", by)
	}
	if err := m.Validate(); err != nil {
		return err
	}
	if err := e.store.saveSetting(settingMQTT, m); err != nil {
		return err
	}
	e.mu.Lock()
	e.mqtt = nil
	e.mu.Unlock()
	if old != nil {
		old.Shutdown()
	}
	if !m.Enabled {
		return nil
	}
	p, err := StartMQTT(e.ctx, m.config(), e.web.Inverters)
	if err != nil {
		return err
	}
	e.mu.Lock()
	e.mqtt = p
	e.mu.Unlock()
	return nil
}

func stopOTLP(x *OTLPExporter) {
	flush, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	x.Shutdown(flush)
}

// ApplyOTLP saves the settings and restarts the OpenTelemetry exporter with them.
func (e *Exports) ApplyOTLP(o OTLPSettings) error {
	e.applyMu.Lock()
	defer e.applyMu.Unlock()
	return e.applyOTLP(o)
}

// UpdateOTLP builds the next settings from the saved ones and applies them in
// one step.
func (e *Exports) UpdateOTLP(next func(cur OTLPSettings) OTLPSettings) error {
	e.applyMu.Lock()
	defer e.applyMu.Unlock()
	var cur OTLPSettings
	if _, err := e.store.loadSetting(settingOTLP, &cur); err != nil {
		return err
	}
	return e.applyOTLP(next(cur))
}

func (e *Exports) applyOTLP(o OTLPSettings) error {
	e.mu.Lock()
	by, old := e.otlpBy, e.otlp
	e.mu.Unlock()
	if by != "" {
		return fmt.Errorf("OpenTelemetry is set by %s", by)
	}
	if err := o.Validate(); err != nil {
		return err
	}
	if err := e.store.saveSetting(settingOTLP, o); err != nil {
		return err
	}
	e.mu.Lock()
	e.otlp = nil
	e.mu.Unlock()
	if old != nil {
		stopOTLP(old)
	}
	if !o.Enabled {
		return nil
	}
	opts := []otlpmetrichttp.Option{otlpmetrichttp.WithEndpointURL(otlpMetricsURL(o.Endpoint))}
	if h, _ := parseHeaders(o.Headers); len(h) > 0 {
		opts = append(opts, otlpmetrichttp.WithHeaders(h))
	}
	x, err := StartOTLP(e.ctx, e.web.MetricPoints, opts...)
	if err != nil {
		return err
	}
	e.mu.Lock()
	e.otlp = x
	e.mu.Unlock()
	return nil
}

// Shutdown stops every running export.
func (e *Exports) Shutdown() {
	e.applyMu.Lock()
	defer e.applyMu.Unlock()
	e.mu.Lock()
	m, o := e.mqtt, e.otlp
	e.mqtt, e.otlp = nil, nil
	e.mu.Unlock()
	if m != nil {
		m.Shutdown()
	}
	if o != nil {
		stopOTLP(o)
	}
}

// ExportsView is what the settings page shows. It never holds a secret.
type ExportsView struct {
	MQTT       MQTTSettings
	MQTTBroker string
	MQTTBy     string
	MQTTState  string
	HasMQTTPw  bool
	OTLP       OTLPSettings
	OTLPBy     string
	OTLPState  string
	HasOTLPHdr bool
}

// View returns the current settings and the state of each export, without
// passwords or headers.
func (e *Exports) View() (ExportsView, error) {
	var m MQTTSettings
	var o OTLPSettings
	if _, err := e.store.loadSetting(settingMQTT, &m); err != nil {
		return ExportsView{}, err
	}
	if _, err := e.store.loadSetting(settingOTLP, &o); err != nil {
		return ExportsView{}, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	v := ExportsView{MQTTBy: e.mqttBy, OTLPBy: e.otlpBy, HasMQTTPw: m.Password != "", HasOTLPHdr: o.Headers != ""}
	m.Password, o.Headers = "", ""
	if e.mqtt != nil {
		v.MQTTState = e.mqtt.Status(e.web.loc)
		v.MQTTBroker = e.mqtt.cfg.Broker
		if e.mqttBy != "" {
			m = MQTTSettings{Enabled: true, Broker: e.mqtt.cfg.Broker, User: e.mqtt.cfg.User, Prefix: e.mqtt.cfg.Prefix, DiscoveryPrefix: e.mqtt.cfg.DiscoveryPrefix}
			v.HasMQTTPw = e.mqtt.cfg.Password != ""
		}
	}
	if e.otlp != nil {
		v.OTLPState = e.otlp.Status(e.web.loc)
	}
	if e.otlpBy != "" && e.otlp != nil {
		o.Enabled = true
	}
	v.MQTT, v.OTLP = m, o
	return v, nil
}

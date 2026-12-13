package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	paho "github.com/eclipse/paho.mqtt.golang"
)

const (
	mqttPayloadOnline  = "online"
	mqttPayloadOffline = "offline"
	mqttPublishTimeout = 5 * time.Second
	mqttRetryEvery     = 10 * time.Second
)

// MQTTConfig describes the broker and the topic layout.
type MQTTConfig struct {
	Broker          string
	User            string
	Password        string
	Prefix          string
	DiscoveryPrefix string
}

type mqttSender interface {
	Publish(topic string, retain bool, payload []byte) error
	Disconnect()
}

type mqttMessage struct {
	Topic   string
	Payload []byte
}

type mqttSensor struct {
	Key        string
	Name       string
	Unit       string
	Class      string
	StateClass string
	Template   string
	Live       bool
}

var inverterSensors = []mqttSensor{
	{"ac_power", "AC power", "W", "power", "measurement", "ac_power_w", true},
	{"grid_voltage", "Grid voltage", "V", "voltage", "measurement", "grid_voltage_v", true},
	{"ac_current", "AC current", "A", "current", "measurement", "ac_current_a", true},
	{"frequency", "Grid frequency", "Hz", "frequency", "measurement", "frequency_hz", true},
	{"energy_today", "Energy today", "kWh", "energy", "total_increasing", "energy_today_kwh", false},
	{"energy_total", "Energy total", "kWh", "energy", "total_increasing", "energy_total_kwh", false},
}

var inputSensors = []mqttSensor{
	{"power", "power", "W", "power", "measurement", "power_w", true},
	{"voltage", "voltage", "V", "voltage", "measurement", "voltage_v", true},
	{"current", "current", "A", "current", "measurement", "current_a", true},
	{"energy_today", "energy today", "kWh", "energy", "total_increasing", "energy_today_kwh", false},
	{"energy_total", "energy total", "kWh", "energy", "total_increasing", "energy_total_kwh", false},
}

type mqttChannel struct {
	VoltageV       float64 `json:"voltage_v"`
	CurrentA       float64 `json:"current_a"`
	PowerW         int     `json:"power_w"`
	EnergyTodayKWh float64 `json:"energy_today_kwh"`
	EnergyTotalKWh float64 `json:"energy_total_kwh"`
}

type mqttState struct {
	Time           string                 `json:"time"`
	DataAgeS       int                    `json:"data_age_s"`
	ACPowerW       int                    `json:"ac_power_w"`
	GridV          float64                `json:"grid_voltage_v"`
	ACCurrentA     float64                `json:"ac_current_a"`
	FreqHz         float64                `json:"frequency_hz"`
	EnergyTodayKWh float64                `json:"energy_today_kwh"`
	EnergyTotalKWh float64                `json:"energy_total_kwh"`
	TemperatureC   []int                  `json:"temperature_c"`
	RatedPowerW    int                    `json:"rated_power_w"`
	MDSPVersion    string                 `json:"mdsp_version"`
	CommVersion    string                 `json:"communication_version"`
	CloudCut       bool                   `json:"cloud_cut"`
	Channels       map[string]mqttChannel `json:"channels"`
}

func newMQTTState(t Telemetry) mqttState {
	s := mqttState{
		Time: t.Time.UTC().Format(time.RFC3339), DataAgeS: t.AgeSec, ACPowerW: t.ACPowerW, GridV: t.GridV, ACCurrentA: t.ACCurrentA,
		FreqHz: t.FreqHz, EnergyTodayKWh: t.EnergyTodayKWh, EnergyTotalKWh: t.EnergyTotalKWh, TemperatureC: t.TempC,
		RatedPowerW: t.RatedPowerW, MDSPVersion: t.MDSPVersion, CommVersion: t.CommVersion, CloudCut: t.CloudCut,
		Channels: map[string]mqttChannel{},
	}
	for _, c := range t.Channels {
		s.Channels[strconv.Itoa(c.N)] = mqttChannel{c.VoltageV, c.CurrentA, int(c.PowerW), c.EnergyTodayKWh, c.EnergyTotalKWh}
	}
	return s
}

func (c MQTTConfig) statusTopic() string { return c.Prefix + "/status" }

func (c MQTTConfig) stateTopic(serial string) string { return c.Prefix + "/" + serial + "/state" }

func (c MQTTConfig) configTopic(kind, serial, key string) string {
	return c.DiscoveryPrefix + "/" + kind + "/solax_" + serial + "_" + key + "/config"
}

func deviceBlock(t Telemetry) map[string]any {
	name := t.Name
	if name == "" {
		name = t.Serial
	}
	return map[string]any{
		"identifiers":   []string{"solax_" + t.Serial},
		"name":          name,
		"manufacturer":  "SolaX",
		"model":         fmt.Sprintf("Micro inverter %.1f kW", float64(t.RatedPowerW)/1000),
		"sw_version":    t.MDSPVersion,
		"serial_number": t.Serial,
	}
}

func (c MQTTConfig) entity(t Telemetry, key, name string, extra map[string]any) map[string]any {
	e := map[string]any{
		"name":                  name,
		"unique_id":             "solax_" + t.Serial + "_" + key,
		"has_entity_name":       true,
		"state_topic":           c.stateTopic(t.Serial),
		"availability_topic":    c.statusTopic(),
		"payload_available":     mqttPayloadOnline,
		"payload_not_available": mqttPayloadOffline,
		"device":                deviceBlock(t),
		"origin":                map[string]string{"name": "local-solax-relay", "url": "https://github.com/edgarsilva/local-solax-relay"},
	}
	for k, v := range extra {
		e[k] = v
	}
	return e
}

func (c MQTTConfig) sensorConfig(t Telemetry, key, name, template string, s mqttSensor) map[string]any {
	extra := map[string]any{
		"value_template":      "{{ value_json." + template + " }}",
		"unit_of_measurement": s.Unit,
		"device_class":        s.Class,
		"state_class":         s.StateClass,
	}
	if s.Live {
		extra["expire_after"] = freshSeconds
	}
	return c.entity(t, key, name, extra)
}

// discovery returns the Home Assistant discovery messages of one inverter.
func (c MQTTConfig) discovery(t Telemetry) ([]mqttMessage, error) {
	var out []mqttMessage
	add := func(kind, key string, cfg map[string]any) error {
		b, err := json.Marshal(cfg)
		if err != nil {
			return err
		}
		out = append(out, mqttMessage{c.configTopic(kind, t.Serial, key), b})
		return nil
	}
	for _, s := range inverterSensors {
		if err := add("sensor", s.Key, c.sensorConfig(t, s.Key, s.Name, s.Template, s)); err != nil {
			return nil, err
		}
	}
	for i := range t.TempC {
		key := "temperature_" + strconv.Itoa(i+1)
		s := mqttSensor{Key: key, Unit: "°C", Class: "temperature", StateClass: "measurement", Live: true}
		if err := add("sensor", key, c.sensorConfig(t, key, "Temperature "+strconv.Itoa(i+1), "temperature_c["+strconv.Itoa(i)+"]", s)); err != nil {
			return nil, err
		}
	}
	for _, ch := range t.Channels {
		n := strconv.Itoa(ch.N)
		for _, s := range inputSensors {
			key := "input" + n + "_" + s.Key
			tmpl := "channels['" + n + "']." + s.Template
			if err := add("sensor", key, c.sensorConfig(t, key, "Input "+n+" "+s.Name, tmpl, s)); err != nil {
				return nil, err
			}
		}
	}
	cut := c.entity(t, "cloud_cut", "Cloud cut", map[string]any{
		"value_template":  "{{ 'ON' if value_json.cloud_cut else 'OFF' }}",
		"payload_on":      "ON",
		"payload_off":     "OFF",
		"entity_category": "diagnostic",
	})
	if err := add("binary_sensor", "cloud_cut", cut); err != nil {
		return nil, err
	}
	return out, nil
}

// MQTTPublisher publishes the inverter values to an MQTT broker with Home
// Assistant discovery.
type MQTTPublisher struct {
	cfg    MQTTConfig
	send   mqttSender
	source func() ([]Telemetry, error)
	notify chan struct{}
	done   chan struct{}
	cancel context.CancelFunc

	mu         sync.Mutex
	discovered map[string]bool
	lastFrame  map[string]int64
	failing    bool
	status     string
	statusAt   time.Time
}

// FrameStored asks for a publish soon. It never blocks.
func (p *MQTTPublisher) FrameStored() {
	select {
	case p.notify <- struct{}{}:
	default:
	}
}

// Status describes the broker connection and the last publish result.
func (p *MQTTPublisher) Status(loc *time.Location) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.status + " (" + p.statusAt.In(loc).Format("15:04:05") + ")"
}

func (p *MQTTPublisher) setStatus(s string) {
	p.mu.Lock()
	p.status, p.statusAt = s, time.Now()
	p.mu.Unlock()
}

func (p *MQTTPublisher) reset() {
	p.mu.Lock()
	p.discovered = map[string]bool{}
	p.lastFrame = map[string]int64{}
	p.mu.Unlock()
}

func (p *MQTTPublisher) loop(ctx context.Context) {
	defer close(p.done)
	for {
		select {
		case <-ctx.Done():
			return
		case <-p.notify:
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(flushDelay):
		}
		select {
		case <-p.notify:
		default:
		}
		err := p.publishAll()
		p.mu.Lock()
		changed := (err != nil) != p.failing
		p.failing = err != nil
		if err != nil {
			p.status, p.statusAt = "publish failed: "+err.Error(), time.Now()
		} else {
			p.status, p.statusAt = "connected, last publish", time.Now()
		}
		p.mu.Unlock()
		if err != nil && changed {
			log.Printf("mqtt publish: %v", err)
		}
		if err == nil && changed {
			log.Print("mqtt publish: recovered")
		}
	}
}

func (p *MQTTPublisher) publishAll() error {
	list, err := p.source()
	if err != nil {
		return err
	}
	var first error
	for _, t := range list {
		if err := p.publishOne(t); err != nil && first == nil {
			first = err
		}
	}
	return first
}

func (p *MQTTPublisher) publishOne(t Telemetry) error {
	p.mu.Lock()
	needDiscovery := !p.discovered[t.Serial]
	seen := p.lastFrame[t.Serial] == t.FrameID
	p.mu.Unlock()
	if needDiscovery {
		msgs, err := p.cfg.discovery(t)
		if err != nil {
			return err
		}
		for _, m := range msgs {
			if err := p.send.Publish(m.Topic, true, m.Payload); err != nil {
				return err
			}
		}
		p.mu.Lock()
		p.discovered[t.Serial] = true
		p.mu.Unlock()
	}
	if seen || t.AgeSec > freshSeconds {
		return nil
	}
	b, err := json.Marshal(newMQTTState(t))
	if err != nil {
		return err
	}
	if err := p.send.Publish(p.cfg.stateTopic(t.Serial), true, b); err != nil {
		return err
	}
	p.mu.Lock()
	p.lastFrame[t.Serial] = t.FrameID
	p.mu.Unlock()
	return nil
}

// Shutdown marks the relay offline and disconnects.
func (p *MQTTPublisher) Shutdown() {
	p.cancel()
	<-p.done
	p.send.Publish(p.cfg.statusTopic(), true, []byte(mqttPayloadOffline))
	p.send.Disconnect()
}

type pahoSender struct {
	client paho.Client
	closed atomic.Bool
}

func (s *pahoSender) Publish(topic string, retain bool, payload []byte) error {
	tok := s.client.Publish(topic, 1, retain, payload)
	if !tok.WaitTimeout(mqttPublishTimeout) {
		return fmt.Errorf("publish %s: timeout", topic)
	}
	return tok.Error()
}

func (s *pahoSender) Disconnect() {
	s.closed.Store(true)
	s.client.Disconnect(250)
}

func newPahoSender(cfg MQTTConfig, onConnect func(), onStatus func(string)) (*pahoSender, error) {
	sender := &pahoSender{}
	host, _ := os.Hostname()
	opts := paho.NewClientOptions().
		AddBroker(cfg.Broker).
		SetClientID("solax-relay-"+host).
		SetUsername(cfg.User).
		SetPassword(cfg.Password).
		SetCleanSession(true).
		SetAutoReconnect(true).
		SetConnectTimeout(10*time.Second).
		SetKeepAlive(60*time.Second).
		SetWill(cfg.statusTopic(), mqttPayloadOffline, 1, true)
	opts.SetOnConnectHandler(func(c paho.Client) {
		if sender.closed.Load() {
			c.Disconnect(0)
			return
		}
		log.Printf("mqtt connected to %s", cfg.Broker)
		onStatus("connected")
		c.Publish(cfg.statusTopic(), 1, true, mqttPayloadOnline)
		onConnect()
	})
	opts.SetConnectionLostHandler(func(_ paho.Client, err error) {
		log.Printf("mqtt connection lost: %v", err)
		onStatus("connection lost: " + err.Error())
	})
	sender.client = paho.NewClient(opts)
	return sender, nil
}

// StartMQTT connects to the broker in the background and publishes the
// inverter values after every live frame. source returns the latest values.
func StartMQTT(ctx context.Context, cfg MQTTConfig, source func() ([]Telemetry, error)) (*MQTTPublisher, error) {
	p := &MQTTPublisher{cfg: cfg, source: source, notify: make(chan struct{}, 1), done: make(chan struct{})}
	p.reset()
	p.status, p.statusAt = "connecting", time.Now()
	sender, err := newPahoSender(cfg, func() {
		p.reset()
		p.FrameStored()
	}, p.setStatus)
	if err != nil {
		return nil, err
	}
	p.send = sender
	loopCtx, cancel := context.WithCancel(ctx)
	p.cancel = cancel
	go p.loop(loopCtx)
	go connectUntilUp(loopCtx, sender.client, p.setStatus)
	return p, nil
}

func connectUntilUp(ctx context.Context, c paho.Client, onStatus func(string)) {
	last := ""
	for {
		tok := c.Connect()
		if !tok.WaitTimeout(2 * mqttPublishTimeout) {
			tok.Wait()
		}
		err := tok.Error()
		if err == nil {
			return
		}
		if err.Error() != last {
			last = err.Error()
			onStatus("cannot connect: " + last)
			log.Printf("mqtt connect: %v (retrying every %s)", err, mqttRetryEvery)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(mqttRetryEvery):
		}
	}
}

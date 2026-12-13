package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeSender struct {
	mu   sync.Mutex
	msgs []mqttMessage
	fail bool
}

func (f *fakeSender) Publish(topic string, retain bool, payload []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return errors.New("broker down")
	}
	f.msgs = append(f.msgs, mqttMessage{topic, payload})
	return nil
}

func (f *fakeSender) Disconnect() {}

func (f *fakeSender) topics() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, m := range f.msgs {
		out = append(out, m.Topic)
	}
	return out
}

func (f *fakeSender) last(topic string) []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.msgs) - 1; i >= 0; i-- {
		if f.msgs[i].Topic == topic {
			return f.msgs[i].Payload
		}
	}
	return nil
}

var mqttTestConfig = MQTTConfig{Prefix: "solax-relay", DiscoveryPrefix: "homeassistant"}

func mqttTestInverter() Telemetry {
	return Telemetry{
		Serial: "SX0000TEST001A", Name: "Roof", Time: time.Now(), AgeSec: 5, FrameID: 7, ACPowerW: 640, GridV: 247.1, ACCurrentA: 2.6, FreqHz: 59.98,
		EnergyTodayKWh: 3.2, EnergyTotalKWh: 50.5, TempC: []int{44, 45}, RatedPowerW: 2500, MDSPVersion: "009.00",
		Channels: []Channel{{N: 1, VoltageV: 40.1, CurrentA: 4.2, PowerW: 168, EnergyTodayKWh: 1.6, EnergyTotalKWh: 25}, {N: 4, PowerW: 160}},
	}
}

func TestMQTTDiscovery(t *testing.T) {
	msgs, err := mqttTestConfig.discovery(mqttTestInverter())
	if err != nil {
		t.Fatal(err)
	}
	byTopic := map[string]map[string]any{}
	for _, m := range msgs {
		var cfg map[string]any
		if err := json.Unmarshal(m.Payload, &cfg); err != nil {
			t.Fatalf("%s: %v", m.Topic, err)
		}
		byTopic[m.Topic] = cfg
		if cfg["unique_id"] == nil || cfg["state_topic"] != "solax-relay/SX0000TEST001A/state" || cfg["availability_topic"] != "solax-relay/status" {
			t.Errorf("%s: bad topics or id: %v", m.Topic, cfg)
		}
	}
	power := byTopic["homeassistant/sensor/solax_SX0000TEST001A_ac_power/config"]
	if power == nil || power["device_class"] != "power" || power["state_class"] != "measurement" || power["unit_of_measurement"] != "W" ||
		power["value_template"] != "{{ value_json.ac_power_w }}" || power["expire_after"] != float64(freshSeconds) {
		t.Errorf("ac power config: %v", power)
	}
	total := byTopic["homeassistant/sensor/solax_SX0000TEST001A_energy_total/config"]
	if total == nil || total["device_class"] != "energy" || total["state_class"] != "total_increasing" || total["expire_after"] != nil {
		t.Errorf("energy total config: %v", total)
	}
	in4 := byTopic["homeassistant/sensor/solax_SX0000TEST001A_input4_power/config"]
	if in4 == nil || in4["name"] != "Input 4 power" || in4["value_template"] != "{{ value_json.channels['4'].power_w }}" {
		t.Errorf("input 4 config: %v", in4)
	}
	if byTopic["homeassistant/sensor/solax_SX0000TEST001A_temperature_2/config"]["value_template"] != "{{ value_json.temperature_c[1] }}" {
		t.Error("temperature 2 template")
	}
	if byTopic["homeassistant/binary_sensor/solax_SX0000TEST001A_cloud_cut/config"]["entity_category"] != "diagnostic" {
		t.Error("cloud cut sensor missing")
	}
	dev := power["device"].(map[string]any)
	if dev["name"] != "Roof" || dev["manufacturer"] != "SolaX" || dev["model"] != "Micro inverter 2.5 kW" || dev["sw_version"] != "009.00" {
		t.Errorf("device: %v", dev)
	}
	if len(msgs) != 6+2+10+1 {
		t.Errorf("%d discovery messages", len(msgs))
	}
}

func TestMQTTPublishAll(t *testing.T) {
	fresh := mqttTestInverter()
	stale := mqttTestInverter()
	stale.Serial, stale.AgeSec, stale.FrameID = "SX0000TEST001B", freshSeconds+1, 3
	list := []Telemetry{fresh, stale}
	send := &fakeSender{}
	p := &MQTTPublisher{cfg: mqttTestConfig, send: send, source: func() ([]Telemetry, error) { return list, nil }}
	p.reset()
	if err := p.publishAll(); err != nil {
		t.Fatal(err)
	}
	var state mqttState
	if err := json.Unmarshal(send.last("solax-relay/SX0000TEST001A/state"), &state); err != nil {
		t.Fatal(err)
	}
	if state.ACPowerW != 640 || state.Channels["4"].PowerW != 160 || state.TemperatureC[1] != 45 || state.EnergyTotalKWh != 50.5 {
		t.Errorf("state: %+v", state)
	}
	staleConfig, staleState := 0, 0
	for _, topic := range send.topics() {
		if strings.Contains(topic, "SX0000TEST001B") {
			if strings.HasSuffix(topic, "/state") {
				staleState++
			} else {
				staleConfig++
			}
		}
	}
	if staleState != 0 || staleConfig != 6+2+10+1 {
		t.Errorf("stale inverter: %d state messages, %d discovery messages", staleState, staleConfig)
	}
	n := len(send.topics())
	p.publishAll()
	if len(send.topics()) != n {
		t.Error("same frame published twice")
	}
	list[0].FrameID = 8
	list[0].ACPowerW = 700
	p.publishAll()
	if len(send.topics()) != n+1 {
		t.Errorf("new frame published %d messages, want 1", len(send.topics())-n)
	}
	p.reset()
	p.publishAll()
	if len(send.topics()) != n+1+n {
		t.Errorf("reconnect published %d messages, want %d", len(send.topics())-n-1, n)
	}
	send.fail = true
	list[0].FrameID = 9
	if err := p.publishAll(); err == nil {
		t.Error("broker error not returned")
	}
	send.fail = false
	if err := p.publishAll(); err != nil || !strings.Contains(string(send.last("solax-relay/SX0000TEST001A/state")), `"ac_power_w":700`) {
		t.Errorf("did not recover: %v", err)
	}
}

func TestMQTTPublisherLoop(t *testing.T) {
	send := &fakeSender{}
	list := []Telemetry{mqttTestInverter()}
	p := &MQTTPublisher{cfg: mqttTestConfig, send: send, source: func() ([]Telemetry, error) { return list, nil }, notify: make(chan struct{}, 1), done: make(chan struct{})}
	p.reset()
	ctx, cancel := context.WithCancel(context.Background())
	p.cancel = cancel
	go p.loop(ctx)
	p.FrameStored()
	deadline := time.Now().Add(10 * time.Second)
	for send.last("solax-relay/SX0000TEST001A/state") == nil && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if send.last("solax-relay/SX0000TEST001A/state") == nil {
		t.Fatal("nothing published after a frame")
	}
	p.Shutdown()
	if string(send.last("solax-relay/status")) != mqttPayloadOffline {
		t.Error("offline status not published at shutdown")
	}
}

func TestReadAuthFile(t *testing.T) {
	dir := t.TempDir()
	write := func(s string) string {
		p := filepath.Join(dir, "auth")
		os.WriteFile(p, []byte(s), 0o600)
		return p
	}
	if u, pw, err := readAuthFile(write("alice:s3:cret\n")); err != nil || u != "alice" || pw != "s3:cret" {
		t.Errorf("got %q %q %v", u, pw, err)
	}
	for _, bad := range []string{"", "nocolon", ":pw", "user:"} {
		if _, _, err := readAuthFile(write(bad)); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if _, _, err := readAuthFile(filepath.Join(dir, "missing")); err == nil {
		t.Error("missing file accepted")
	}
}

package main

import (
	"bytes"
	"encoding/binary"
	"strings"
	"time"
)

const (
	telemetryTopicPrefix = "loc/tsp/"
	telemetryLen         = 168
	telemetryDataStart   = 87
)

// Telemetry is the decoded live data frame of one micro-inverter.
type Telemetry struct {
	Serial         string    `json:"serial"`
	Name           string    `json:"name,omitempty"`
	Time           time.Time `json:"time"`
	AgeSec         int       `json:"age_s"`
	Mode           string    `json:"mode,omitempty"`
	ACPowerW       int       `json:"ac_power_w"`
	GridV          float64   `json:"grid_voltage_v"`
	FreqHz         float64   `json:"frequency_hz"`
	EnergyTodayKWh float64   `json:"energy_today_kwh"`
	EnergyCounter  float64   `json:"energy_counter_kwh"`
	TempC          []int     `json:"temperature_c"`
	PVVoltageV     []float64 `json:"pv_voltage_v"`
	PVCurrentA     []float64 `json:"pv_current_a"`
	Words          []int     `json:"words"`
	SourceIP       string    `json:"source"`
	CloudCut       bool      `json:"cloud_cut"`
	FrameID        int64     `json:"frame_id"`
}

// ParseTelemetry decodes a loc/tsp payload. It reports false when the payload
// is not a 168-byte live data frame.
func ParseTelemetry(payload []byte) (Telemetry, bool) {
	var t Telemetry
	if len(payload) != telemetryLen || !bytes.HasPrefix(payload, []byte{0x24, 0x24}) {
		return t, false
	}
	if int(binary.LittleEndian.Uint16(payload[2:4])) != telemetryLen {
		return t, false
	}
	t.Serial = strings.TrimRight(string(payload[8:22]), "\x00")
	data := payload[telemetryDataStart : len(payload)-2]
	for i := 0; i+1 < len(data); i += 2 {
		t.Words = append(t.Words, int(binary.BigEndian.Uint16(data[i:])))
	}
	w := t.Words
	if len(w) < 23 {
		return t, false
	}
	t.GridV = float64(w[2]) / 10
	t.ACPowerW = w[4]
	t.FreqHz = float64(w[5]) / 100
	for i := 6; i < 10; i++ {
		t.PVVoltageV = append(t.PVVoltageV, float64(w[i])/10)
		t.PVCurrentA = append(t.PVCurrentA, float64(w[i+4])/10)
	}
	t.EnergyCounter = float64(w[18]) / 10
	t.EnergyTodayKWh = float64(w[20]) / 10
	t.TempC = []int{w[21], w[22]}
	return t, true
}

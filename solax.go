package main

import (
	"bytes"
	"encoding/binary"
	"math"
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
	Channels       []Channel `json:"channels"`
	Words          []int     `json:"words"`
	SourceIP       string    `json:"source"`
	CloudCut       bool      `json:"cloud_cut"`
	FrameID        int64     `json:"frame_id"`
}

// Channel holds the values of one panel input. VoltageV, CurrentA and PowerW
// are nil when the inverter does not report them for that input.
type Channel struct {
	N              int      `json:"n"`
	VoltageV       *float64 `json:"voltage_v,omitempty"`
	CurrentA       *float64 `json:"current_a,omitempty"`
	PowerW         *float64 `json:"power_w,omitempty"`
	EnergyTodayKWh float64  `json:"energy_today_kwh"`
	EnergyTotalKWh float64  `json:"energy_total_kwh"`
}

const unusedInput = 256

func parseChannels(w []int) []Channel {
	if len(w) < 38 {
		return nil
	}
	standard := w[6] != unusedInput
	out := make([]Channel, 4)
	for i := range out {
		c := Channel{
			N:              i + 1,
			EnergyTodayKWh: float64(w[27+i]) / 10,
			EnergyTotalKWh: float64(w[31+2*i]) / 10,
		}
		if standard {
			v := float64(w[6+i]) / 10
			c.VoltageV = &v
			if i < 3 {
				a := float64(w[10+i]) / 10
				p := math.Round(v*a*10) / 10
				c.CurrentA, c.PowerW = &a, &p
			}
		}
		out[i] = c
	}
	return out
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
	t.Channels = parseChannels(w)
	t.EnergyCounter = float64(w[18]) / 10
	t.EnergyTodayKWh = float64(w[20]) / 10
	t.TempC = []int{w[21], w[22]}
	return t, true
}

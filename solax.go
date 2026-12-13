package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"strings"
	"time"
)

const (
	telemetryTopicPrefix = "loc/tsp/"
	telemetryLen         = 168
	telemetryDataStart   = 88
	headerRatedPower     = 58
	headerMDSP           = 60
	versionLen           = 46
	versionStart         = 38
	versionEnd           = 44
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
	ACCurrentA     float64   `json:"ac_current_a"`
	FreqHz         float64   `json:"frequency_hz"`
	EnergyTodayKWh float64   `json:"energy_today_kwh"`
	EnergyTotalKWh float64   `json:"energy_total_kwh"`
	TempC          []int     `json:"temperature_c"`
	RatedPowerW    int       `json:"rated_power_w"`
	MDSPVersion    string    `json:"mdsp_version"`
	CommVersion    string    `json:"communication_version,omitempty"`
	Channels       []Channel `json:"channels"`
	Words          []int     `json:"words"`
	SourceIP       string    `json:"source"`
	CloudCut       bool      `json:"cloud_cut"`
	FrameID        int64     `json:"frame_id"`
}

// Channel holds the values of one panel input.
type Channel struct {
	N              int     `json:"n"`
	VoltageV       float64 `json:"voltage_v"`
	CurrentA       float64 `json:"current_a"`
	PowerW         float64 `json:"power_w"`
	EnergyTodayKWh float64 `json:"energy_today_kwh"`
	EnergyTotalKWh float64 `json:"energy_total_kwh"`
}

const (
	wGridV       = 1
	wGridA       = 2
	wACPower     = 3
	wFreq        = 4
	wPVVoltage   = 5
	wPVCurrent   = 9
	wPVPower     = 13
	wTotalLow    = 18
	wTotalHigh   = 19
	wEnergyToday = 20
	wTemp        = 21
	wChanEnergy  = 27
	wChanTotal   = 31
	wordCount    = 39
)

func parseChannels(w []int) []Channel {
	var out []Channel
	for i := 0; i < 4; i++ {
		c := Channel{
			N:              i + 1,
			VoltageV:       float64(w[wPVVoltage+i]) / 10,
			CurrentA:       float64(w[wPVCurrent+i]) / 10,
			PowerW:         float64(w[wPVPower+i]),
			EnergyTodayKWh: float64(w[wChanEnergy+i]) / 10,
			EnergyTotalKWh: float64(w[wChanTotal+2*i]+w[wChanTotal+2*i+1]<<16) / 10,
		}
		if c.VoltageV != 0 || c.CurrentA != 0 || c.PowerW != 0 || c.EnergyTodayKWh != 0 {
			out = append(out, c)
		}
	}
	return out
}

// ParseTelemetry decodes a loc/tsp payload. It reports false when the payload
// is not a 168-byte live data frame. The data section holds little-endian
// 16-bit words that start at byte 88.
func ParseTelemetry(payload []byte) (Telemetry, bool) {
	var t Telemetry
	if len(payload) != telemetryLen || !bytes.HasPrefix(payload, []byte{0x24, 0x24}) {
		return t, false
	}
	if int(binary.LittleEndian.Uint16(payload[2:4])) != telemetryLen {
		return t, false
	}
	t.Serial = strings.TrimRight(string(payload[8:22]), "\x00")
	if !validSerial(t.Serial) {
		return t, false
	}
	data := payload[telemetryDataStart : len(payload)-2]
	for i := 0; i+1 < len(data); i += 2 {
		t.Words = append(t.Words, int(binary.LittleEndian.Uint16(data[i:])))
	}
	w := t.Words
	if len(w) < wordCount {
		return t, false
	}
	t.GridV = float64(w[wGridV]) / 10
	t.ACCurrentA = float64(w[wGridA]) / 10
	t.ACPowerW = w[wACPower]
	t.FreqHz = float64(w[wFreq]) / 100
	t.Channels = parseChannels(w)
	t.EnergyTotalKWh = float64(w[wTotalLow]+w[wTotalHigh]<<16) / 10
	t.EnergyTodayKWh = float64(w[wEnergyToday]) / 10
	t.TempC = []int{w[wTemp], w[wTemp+1]}
	t.RatedPowerW = int(binary.LittleEndian.Uint16(payload[headerRatedPower:]))
	t.MDSPVersion = fmt.Sprintf("%03d.%02d", payload[headerMDSP], payload[headerMDSP+1])
	return t, true
}

// ParseVersionFrame decodes the 46-byte loc/tsp frame an inverter sends after it
// connects. It returns the serial number and the communication module version.
func ParseVersionFrame(payload []byte) (serial, version string, ok bool) {
	if len(payload) != versionLen || !bytes.HasPrefix(payload, []byte{0x24, 0x24}) {
		return "", "", false
	}
	if int(binary.LittleEndian.Uint16(payload[2:4])) != versionLen {
		return "", "", false
	}
	serial = strings.TrimRight(string(payload[8:22]), "\x00")
	return serial, string(payload[versionStart:versionEnd]), true
}

// FrameChecksumOK reports whether the last two bytes of a binary inverter frame
// hold the CRC-16 (polynomial 0x8005, initial value 0, no reflection, big endian)
// of all bytes before them.
func FrameChecksumOK(frame []byte) bool {
	if len(frame) < 3 {
		return false
	}
	var crc uint16
	for _, b := range frame[:len(frame)-2] {
		crc ^= uint16(b) << 8
		for i := 0; i < 8; i++ {
			if crc&0x8000 != 0 {
				crc = crc<<1 ^ 0x8005
			} else {
				crc <<= 1
			}
		}
	}
	return crc == binary.BigEndian.Uint16(frame[len(frame)-2:])
}

func validSerial(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z') {
			return false
		}
	}
	return true
}

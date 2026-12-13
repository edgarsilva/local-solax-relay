package main

import (
	"encoding/hex"
	"math"
	"testing"
)

const sampleFrame = "2424a800080101305358303030305445535430303141000000000000000116850002023200535830303030544553543030314100000000000000c409090001000153583030303054455354303031410000000000000001014c00eb092d006e0471179001a001940193015500460045003f00580126011701ff000200750400000c002f002f000f000000000060000400030003000200520100003901000017010000d300000088bc"

func TestParseTelemetry(t *testing.T) {
	b, err := hex.DecodeString(sampleFrame)
	if err != nil {
		t.Fatal(err)
	}
	if len(b) != 168 {
		t.Fatalf("sample length %d", len(b))
	}
	got, ok := ParseTelemetry(b)
	if !ok {
		t.Fatal("not parsed")
	}
	if got.Serial != "SX0000TEST001A" || got.ACPowerW != 1134 || got.GridV != 253.9 || got.ACCurrentA != 4.5 || got.FreqHz != 60.01 {
		t.Errorf("got %+v", got)
	}
	if got.EnergyTodayKWh != 1.2 || got.EnergyTotalKWh != 114.1 {
		t.Errorf("energy today %v total %v", got.EnergyTodayKWh, got.EnergyTotalKWh)
	}
	var today, total float64
	for _, c := range got.Channels {
		today += c.EnergyTodayKWh
		total += c.EnergyTotalKWh
	}
	if len(got.Channels) != 4 || math.Abs(today-got.EnergyTodayKWh) > 0.05 || math.Abs(total-got.EnergyTotalKWh) > 0.05 {
		t.Errorf("channel energy: today %.1f total %.1f of %+v", today, total, got.Channels)
	}
}

const twoPanelFrame = "2424a80008010130535830303030544553543030314e000000000000000116850002023200535830303030544553543030314e00000000000000c4090900010001535830303030544553543030314e0000000000000001014c00a509070090006a17990100000000870112000000000015004d000000000055000200620200002c002b002b000f0000000000600016000000000016003301000000000000000000002f010000e26e"

func TestParseTelemetryMatchesCloudScreen(t *testing.T) {
	b, err := hex.DecodeString(twoPanelFrame)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := ParseTelemetry(b)
	if !ok {
		t.Fatal("not parsed")
	}
	if got.GridV != 246.9 || got.ACCurrentA != 0.7 || got.ACPowerW != 144 || got.EnergyTodayKWh != 4.4 || got.EnergyTotalKWh != 61 {
		t.Errorf("got %+v", got)
	}
	if len(got.Channels) != 2 {
		t.Fatalf("channels: %+v", got.Channels)
	}
	one, four := got.Channels[0], got.Channels[1]
	if one.N != 1 || one.VoltageV != 40.9 || one.CurrentA != 1.8 || one.PowerW != 77 {
		t.Errorf("input 1: %+v", one)
	}
	if four.N != 4 || four.VoltageV != 39.1 || four.CurrentA != 2.1 || four.PowerW != 85 {
		t.Errorf("input 4: %+v", four)
	}
}

const fourPanelFrame = "2424a80008010130535830303030544553543030314a000000000000000116850002023200535830303030544553543030314a00000000000000c4090900010001535830303030544553543030314a0000000000000001014c00f0093f004c066e17920197019601a401760070006e004100de01cb01c20114010200c60400005d00330033000f000000000060001a00180017001400680100004e0100002b010000e5000000d86f"

func TestParseTelemetryFourInputsMatchCloudScreen(t *testing.T) {
	b, err := hex.DecodeString(fourPanelFrame)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := ParseTelemetry(b)
	if !ok {
		t.Fatal("not parsed")
	}
	if got.GridV != 254.4 || got.ACCurrentA != 6.3 || got.ACPowerW != 1612 || got.EnergyTodayKWh != 9.3 || got.EnergyTotalKWh != 122.2 {
		t.Errorf("got %+v", got)
	}
	want := [][3]float64{{40.2, 11.8, 478}, {40.7, 11.2, 459}, {40.6, 11, 450}, {42, 6.5, 276}}
	if len(got.Channels) != 4 {
		t.Fatalf("channels: %+v", got.Channels)
	}
	for i, c := range got.Channels {
		if c.N != i+1 || c.VoltageV != want[i][0] || c.CurrentA != want[i][1] || c.PowerW != want[i][2] {
			t.Errorf("input %d: %+v", i+1, c)
		}
	}
}

const versionFrame = "24242e000801021653583030303054455354303031410000000000000001160b0001020700163030352e3030d9c9"

func TestParseVersionFrame(t *testing.T) {
	b, err := hex.DecodeString(versionFrame)
	if err != nil {
		t.Fatal(err)
	}
	serial, v, ok := ParseVersionFrame(b)
	if !ok || serial != "SX0000TEST001A" || v != "005.00" {
		t.Errorf("got %q %q %v", serial, v, ok)
	}
	if _, _, ok := ParseVersionFrame(b[:45]); ok {
		t.Error("short frame accepted")
	}
}

func TestParseTelemetryDeviceInfo(t *testing.T) {
	b, _ := hex.DecodeString(fourPanelFrame)
	got, ok := ParseTelemetry(b)
	if !ok || got.RatedPowerW != 2500 || got.MDSPVersion != "009.00" {
		t.Errorf("got %d %q", got.RatedPowerW, got.MDSPVersion)
	}
}

func TestFrameChecksum(t *testing.T) {
	cases := []struct {
		frame string
		crc   []byte
	}{{fourPanelFrame, []byte{0xdc, 0xbe}}, {versionFrame, []byte{0xf1, 0xb9}}}
	for _, c := range cases {
		b, _ := hex.DecodeString(c.frame)
		if FrameChecksumOK(b) {
			t.Errorf("frame with the wrong checksum accepted (%d bytes)", len(b))
		}
		copy(b[len(b)-2:], c.crc)
		if !FrameChecksumOK(b) {
			t.Errorf("frame with the right checksum rejected (%d bytes)", len(b))
		}
		b[10] ^= 0xff
		if FrameChecksumOK(b) {
			t.Errorf("changed frame accepted (%d bytes)", len(b))
		}
	}
	if FrameChecksumOK(nil) {
		t.Error("empty frame accepted")
	}
}

func TestParseTelemetryRejectsOthers(t *testing.T) {
	for name, in := range map[string][]byte{
		"empty":  nil,
		"short":  []byte("$$....."),
		"hello":  []byte("hello mqtt!"),
		"badhdr": append([]byte{0x25, 0x25}, make([]byte, 166)...),
	} {
		if _, ok := ParseTelemetry(in); ok {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestParseTelemetryRejectsOddSerial(t *testing.T) {
	for _, s := range []string{"+", "a/b", "#", "ab cd"} {
		f, _ := hex.DecodeString(fourPanelFrame)
		copy(f[8:22], make([]byte, 14))
		copy(f[8:], s)
		if _, ok := ParseTelemetry(f); ok {
			t.Errorf("serial %q accepted", s)
		}
	}
}

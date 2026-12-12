package main

import (
	"encoding/hex"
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
	if got.Serial != "SX0000TEST001A" || got.ACPowerW != 1137 || got.GridV != 234.9 || got.FreqHz != 60.32 {
		t.Errorf("got %+v", got)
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

func TestParseChannels(t *testing.T) {
	b, _ := hex.DecodeString(sampleFrame)
	got, ok := ParseTelemetry(b)
	if !ok || len(got.Channels) != 4 {
		t.Fatalf("channels: %+v", got.Channels)
	}
	c := got.Channels[0]
	if c.VoltageV == nil || *c.VoltageV != 41.6 || c.CurrentA == nil || *c.CurrentA != 7 || c.PowerW == nil || *c.PowerW != 291.2 {
		t.Errorf("channel 1: %+v", c)
	}
	last := got.Channels[3]
	if last.VoltageV == nil || *last.VoltageV != 34.1 || last.CurrentA != nil || last.PowerW != nil {
		t.Errorf("channel 4: %+v", last)
	}
	var sum float64
	for _, c := range got.Channels {
		sum += c.EnergyTodayKWh
	}
	if sum != got.EnergyTodayKWh {
		t.Errorf("channel energy %.1f, total %.1f", sum, got.EnergyTodayKWh)
	}
}

func TestParseChannelsTwoPanelLayout(t *testing.T) {
	w := make([]int, 40)
	w[6], w[9] = unusedInput, 380
	w[27], w[30] = 30, 20
	w[31], w[37] = 500, 460
	ch := parseChannels(w)
	if ch[0].VoltageV != nil || ch[3].VoltageV != nil || ch[3].EnergyTodayKWh != 2 || ch[3].EnergyTotalKWh != 46 {
		t.Errorf("%+v", ch)
	}
}

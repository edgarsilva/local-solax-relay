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

package main

import (
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMetrics(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	id, _ := store.NewConn("192.0.2.101", 8883)
	p := sampleTelemetryBytes()
	store.AddFrame(id, "up", Frame{Data: p, Summary: "x", Topic: "loc/tsp/SX0000TEST001A", Payload: p})
	h, _ := NewWeb(store, map[string]string{"192.0.2.101": `Roof "East"`}, nil, &fakeCtl{set: map[string]bool{}})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	body := rec.Body.String()
	if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain; version=0.0.4") {
		t.Fatalf("metrics: %d %s", rec.Code, rec.Header().Get("Content-Type"))
	}
	for _, want := range []string{
		`solax_ac_power_watts{serial="SX0000TEST001A",name="Roof \"East\""} 1134`,
		`solax_grid_voltage_volts{serial="SX0000TEST001A",name="Roof \"East\""} 253.9`,
		`solax_input_power_watts{serial="SX0000TEST001A",name="Roof \"East\"",input="2"} 294`,
		`solax_energy_produced_kwh_total{serial="SX0000TEST001A",name="Roof \"East\""} 114.1`,
		`solax_cloud_cut{serial="SX0000TEST001A",name="Roof \"East\""} 0`,
		`solax_relay_stored_connections 1`,
		"# TYPE solax_energy_produced_kwh_total counter",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in\n%s", want, body)
		}
	}
	types := map[string]int{}
	for _, l := range strings.Split(body, "\n") {
		if strings.HasPrefix(l, "# TYPE ") {
			types[strings.Fields(l)[2]]++
		}
	}
	for n, c := range types {
		if c != 1 {
			t.Errorf("%s has %d TYPE lines", n, c)
		}
	}
}

func TestMetricsEnergyTodayResetsAtMidnight(t *testing.T) {
	midnight := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	list := []Telemetry{
		{Serial: "SX0000TEST001A", Time: midnight.Add(-3 * time.Hour), AgeSec: 100, EnergyTodayKWh: 9.5, EnergyTotalKWh: 50, Channels: []Channel{{N: 1, EnergyTodayKWh: 4}}},
		{Serial: "SX0000TEST001B", Time: midnight.Add(time.Hour), AgeSec: 100, EnergyTodayKWh: 1.5},
	}
	out := string(renderMetrics(collectMetrics(list, Stats{}, midnight)))
	for _, want := range []string{
		`solax_energy_today_kwh{serial="SX0000TEST001A",name=""} 0`,
		`solax_input_energy_today_kwh{serial="SX0000TEST001A",name="",input="1"} 0`,
		`solax_energy_today_kwh{serial="SX0000TEST001B",name=""} 1.5`,
		`solax_energy_produced_kwh_total{serial="SX0000TEST001A",name=""} 50`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
}

func TestMetricsOmitsStaleLiveValues(t *testing.T) {
	list := []Telemetry{{Serial: "SX0000TEST001A", AgeSec: freshSeconds + 1, ACPowerW: 500, EnergyTodayKWh: 3, Channels: []Channel{{N: 1, PowerW: 250}}}}
	out := string(renderMetrics(collectMetrics(list, Stats{}, time.Time{})))
	if strings.Contains(out, "solax_ac_power_watts") || strings.Contains(out, "solax_input_power_watts") {
		t.Error("stale live values exported")
	}
	if !strings.Contains(out, "solax_energy_today_kwh") || !strings.Contains(out, "solax_data_age_seconds") {
		t.Error("always-on values missing")
	}
}

package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	colmetrics "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	"google.golang.org/protobuf/proto"
)

func TestOTLPEnabled(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	t.Setenv("OTEL_EXPORTER_OTLP_METRICS_ENDPOINT", "")
	if OTLPEnabled() {
		t.Error("enabled without an endpoint")
	}
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://lgtm:4318")
	if !OTLPEnabled() {
		t.Error("disabled with an endpoint")
	}
}

func TestStoreCallsLiveFrameHook(t *testing.T) {
	store, err := OpenStore(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	calls := 0
	store.OnLiveFrame(func() { calls++ })
	id, _ := store.NewConn("192.0.2.101", 8883)
	p := sampleTelemetryBytes()
	store.AddFrame(id, "up", Frame{Data: p, Summary: "x", Topic: "loc/tsp/SX0000TEST001A", Payload: p})
	store.AddFrame(id, "up", Frame{Data: []byte("hello mqtt!"), Summary: "x", Topic: "loc/sup", Payload: []byte("hello mqtt!")})
	store.AddFrame(id, "down", Frame{Data: p, Summary: "x", Topic: "loc/tsp/SX0000TEST001A", Payload: p})
	if calls != 1 {
		t.Errorf("hook called %d times, want 1", calls)
	}
}

func TestStartOTLPExportsMetrics(t *testing.T) {
	got := make(chan *colmetrics.ExportMetricsServiceRequest, 4)
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		req := &colmetrics.ExportMetricsServiceRequest{}
		if r.URL.Path == "/v1/metrics" && proto.Unmarshal(body, req) == nil {
			auth = r.Header.Get("Authorization")
			select {
			case got <- req:
			default:
			}
		}
		rw.Header().Set("Content-Type", "application/x-protobuf")
	}))
	defer srv.Close()
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", srv.URL)
	t.Setenv("OTEL_EXPORTER_OTLP_HEADERS", "Authorization=Basic dGVzdA==")
	list := []Telemetry{{Serial: "SX0000TEST001A", Name: "Roof", AgeSec: 3, ACPowerW: 640, EnergyTotalKWh: 12.5, Channels: []Channel{{N: 2, PowerW: 320}}}}
	exporter, err := StartOTLP(context.Background(), func() ([]metricPoint, error) { return collectMetrics(list, Stats{Conns: 7}, time.Time{}), nil })
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-got:
		t.Fatal("exported before any frame arrived")
	case <-time.After(500 * time.Millisecond):
	}
	exporter.FrameStored()
	var req *colmetrics.ExportMetricsServiceRequest
	select {
	case req = <-got:
	case <-time.After(10 * time.Second):
		t.Fatal("no export after a live frame")
	}
	if err := exporter.Shutdown(context.Background()); err != nil {
		t.Logf("shutdown: %v", err)
	}
	if auth != "Basic dGVzdA==" {
		t.Errorf("header = %q", auth)
	}
	names := map[string]bool{}
	service := ""
	for _, rm := range req.ResourceMetrics {
		for _, a := range rm.Resource.Attributes {
			if a.Key == "service.name" {
				service = a.Value.GetStringValue()
			}
		}
		for _, sm := range rm.ScopeMetrics {
			for _, m := range sm.Metrics {
				names[m.Name] = true
			}
		}
	}
	if service != "solax-relay" {
		t.Errorf("service.name = %q", service)
	}
	for _, want := range []string{"solax_ac_power_watts", "solax_energy_produced_kwh", "solax_input_power_watts", "solax_relay_stored_connections"} {
		if !names[want] {
			t.Errorf("missing %s in %v", want, strings.Join(keys(names), ","))
		}
	}
}

func keys(m map[string]bool) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

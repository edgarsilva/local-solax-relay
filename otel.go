package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	semconv "go.opentelemetry.io/otel/semconv/v1.40.0"
)

const snapshotMaxAge = 5 * time.Second

// OTLPEnabled reports whether the standard OpenTelemetry endpoint variables
// ask for metrics to be exported.
func OTLPEnabled() bool {
	return os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") != "" || os.Getenv("OTEL_EXPORTER_OTLP_METRICS_ENDPOINT") != ""
}

type snapshot struct {
	source func() ([]metricPoint, error)
	mu     sync.Mutex
	at     time.Time
	points []metricPoint
}

func (s *snapshot) invalidate() {
	s.mu.Lock()
	s.at = time.Time{}
	s.mu.Unlock()
}

func (s *snapshot) get() ([]metricPoint, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if time.Since(s.at) < snapshotMaxAge {
		return s.points, nil
	}
	pts, err := s.source()
	if err != nil {
		return nil, err
	}
	s.points, s.at = pts, time.Now()
	return pts, nil
}

const (
	flushDelay        = 2 * time.Second
	heartbeatInterval = 5 * time.Minute
)

// OTLPExporter sends the relay metrics over OTLP/HTTP.
type OTLPExporter struct {
	provider *sdkmetric.MeterProvider
	snap     *snapshot
	notify   chan struct{}
	done     chan struct{}
	cancel   context.CancelFunc
	mu       sync.Mutex
	status   string
	statusAt time.Time
}

// FrameStored asks for an export soon. It never blocks.
func (e *OTLPExporter) FrameStored() {
	select {
	case e.notify <- struct{}{}:
	default:
	}
}

// Status describes the result of the last export.
func (e *OTLPExporter) Status(loc *time.Location) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.status + " (" + e.statusAt.In(loc).Format("15:04:05") + ")"
}

func (e *OTLPExporter) setStatus(s string) {
	e.mu.Lock()
	e.status, e.statusAt = s, time.Now()
	e.mu.Unlock()
}

func (e *OTLPExporter) loop(ctx context.Context) {
	defer close(e.done)
	for {
		select {
		case <-ctx.Done():
			return
		case <-e.notify:
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(flushDelay):
		}
		select {
		case <-e.notify:
		default:
		}
		e.snap.invalidate()
		flush, cancel := context.WithTimeout(ctx, 10*time.Second)
		if err := e.provider.ForceFlush(flush); err != nil {
			log.Printf("otlp export: %v", err)
			e.setStatus("export failed: " + err.Error())
		} else {
			e.setStatus("last export ok")
		}
		cancel()
	}
}

// Shutdown flushes the last metrics and stops the export.
func (e *OTLPExporter) Shutdown(ctx context.Context) error {
	e.cancel()
	<-e.done
	e.snap.invalidate()
	return e.provider.Shutdown(ctx)
}

// StartOTLP exports the relay metrics over OTLP/HTTP each time a live frame is
// stored, and every few minutes as a heartbeat. The endpoint, headers and
// service name come from the standard OTEL_* environment variables.
// OTEL_METRIC_EXPORT_INTERVAL (milliseconds) changes the heartbeat.
func StartOTLP(ctx context.Context, source func() ([]metricPoint, error), opts ...otlpmetrichttp.Option) (*OTLPExporter, error) {
	exporter, err := otlpmetrichttp.New(ctx, opts...)
	if err != nil {
		return nil, fmt.Errorf("otlp exporter: %w", err)
	}
	res, err := resource.New(ctx,
		resource.WithAttributes(semconv.ServiceName("solax-relay")),
		resource.WithFromEnv(),
	)
	if err != nil {
		return nil, fmt.Errorf("otlp resource: %w", err)
	}
	var readerOpts []sdkmetric.PeriodicReaderOption
	if os.Getenv("OTEL_METRIC_EXPORT_INTERVAL") == "" {
		readerOpts = append(readerOpts, sdkmetric.WithInterval(heartbeatInterval))
	}
	provider := sdkmetric.NewMeterProvider(
		sdkmetric.WithResource(res),
		sdkmetric.WithReader(sdkmetric.NewPeriodicReader(exporter, readerOpts...)),
	)
	meter := provider.Meter("solax-relay")
	snap := &snapshot{source: source}
	instruments := map[string]metric.Float64Observable{}
	var list []metric.Observable
	for _, s := range metricSpecs {
		var inst metric.Float64Observable
		if s.Kind == "counter" {
			inst, err = meter.Float64ObservableCounter(strings.TrimSuffix(s.Name, "_total"), metric.WithDescription(s.Help))
		} else {
			inst, err = meter.Float64ObservableGauge(s.Name, metric.WithDescription(s.Help))
		}
		if err != nil {
			return nil, fmt.Errorf("otlp instrument %s: %w", s.Name, err)
		}
		instruments[s.Name] = inst
		list = append(list, inst)
	}
	_, err = meter.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		pts, err := snap.get()
		if err != nil {
			return err
		}
		for _, p := range pts {
			attrs := make([]attribute.KeyValue, len(p.Labels))
			for i, l := range p.Labels {
				attrs[i] = attribute.String(l.Key, l.Value)
			}
			o.ObserveFloat64(instruments[p.Name], p.Value, metric.WithAttributes(attrs...))
		}
		return nil
	}, list...)
	if err != nil {
		return nil, fmt.Errorf("otlp callback: %w", err)
	}
	loopCtx, cancel := context.WithCancel(ctx)
	e := &OTLPExporter{provider: provider, snap: snap, notify: make(chan struct{}, 1), done: make(chan struct{}), cancel: cancel, status: "waiting for the next frame", statusAt: time.Now()}
	go e.loop(loopCtx)
	return e, nil
}

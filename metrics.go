package main

import (
	"bytes"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type metricLabel struct{ Key, Value string }

type metricPoint struct {
	Name   string
	Kind   string
	Help   string
	Labels []metricLabel
	Value  float64
}

var metricLabelEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)

type metricSpec struct{ Name, Kind, Help string }

var metricSpecs = []metricSpec{
	{"solax_data_age_seconds", "gauge", "Seconds since the last live frame of the inverter."},
	{"solax_cloud_cut", "gauge", "1 when the relay answers the inverter itself and sends nothing to the SolaX cloud."},
	{"solax_rated_power_watts", "gauge", "Rated power of the inverter."},
	{"solax_info", "gauge", "Firmware versions of the inverter. The value is always 1."},
	{"solax_energy_today_kwh", "gauge", "Energy produced today."},
	{"solax_energy_produced_kwh_total", "counter", "Energy produced since the inverter was installed."},
	{"solax_input_energy_today_kwh", "gauge", "Energy produced today by one panel input."},
	{"solax_input_energy_produced_kwh_total", "counter", "Energy produced by one panel input since installation."},
	{"solax_ac_power_watts", "gauge", "AC output power."},
	{"solax_grid_voltage_volts", "gauge", "Grid voltage."},
	{"solax_ac_current_amps", "gauge", "AC output current."},
	{"solax_grid_frequency_hertz", "gauge", "Grid frequency."},
	{"solax_temperature_celsius", "gauge", "Temperature as reported by the inverter."},
	{"solax_input_voltage_volts", "gauge", "Voltage of one panel input."},
	{"solax_input_current_amps", "gauge", "Current of one panel input."},
	{"solax_input_power_watts", "gauge", "Power of one panel input."},
	{"solax_relay_stored_connections", "gauge", "Connections stored in the database."},
	{"solax_relay_stored_frames", "gauge", "Frames stored in the database."},
}

var metricSpecByName = func() map[string]metricSpec {
	out := map[string]metricSpec{}
	for _, s := range metricSpecs {
		out[s.Name] = s
	}
	return out
}()

func lbl(pairs ...string) []metricLabel {
	out := make([]metricLabel, 0, len(pairs)/2)
	for i := 0; i+1 < len(pairs); i += 2 {
		out = append(out, metricLabel{pairs[i], pairs[i+1]})
	}
	return out
}

func collectMetrics(list []Telemetry, st Stats, midnight time.Time) []metricPoint {
	var pts []metricPoint
	add := func(name string, labels []metricLabel, v float64) {
		s := metricSpecByName[name]
		pts = append(pts, metricPoint{s.Name, s.Kind, s.Help, labels, v})
	}
	for _, t := range list {
		id := lbl("serial", t.Serial, "name", t.Name)
		add("solax_data_age_seconds", id, float64(t.AgeSec))
		add("solax_cloud_cut", id, b2f(t.CloudCut))
		add("solax_rated_power_watts", id, float64(t.RatedPowerW))
		add("solax_info", lbl("serial", t.Serial, "name", t.Name, "mdsp_version", t.MDSPVersion, "communication_version", t.CommVersion), 1)
		today := !t.Time.Before(midnight)
		add("solax_energy_today_kwh", id, todayOnly(today, t.EnergyTodayKWh))
		add("solax_energy_produced_kwh_total", id, t.EnergyTotalKWh)
		for _, c := range t.Channels {
			in := lbl("serial", t.Serial, "name", t.Name, "input", strconv.Itoa(c.N))
			add("solax_input_energy_today_kwh", in, todayOnly(today, c.EnergyTodayKWh))
			add("solax_input_energy_produced_kwh_total", in, c.EnergyTotalKWh)
		}
		if t.AgeSec > freshSeconds {
			continue
		}
		add("solax_ac_power_watts", id, float64(t.ACPowerW))
		add("solax_grid_voltage_volts", id, t.GridV)
		add("solax_ac_current_amps", id, t.ACCurrentA)
		add("solax_grid_frequency_hertz", id, t.FreqHz)
		for i, c := range t.TempC {
			add("solax_temperature_celsius", lbl("serial", t.Serial, "name", t.Name, "sensor", strconv.Itoa(i+1)), float64(c))
		}
		for _, c := range t.Channels {
			in := lbl("serial", t.Serial, "name", t.Name, "input", strconv.Itoa(c.N))
			add("solax_input_voltage_volts", in, c.VoltageV)
			add("solax_input_current_amps", in, c.CurrentA)
			add("solax_input_power_watts", in, float64(c.PowerW))
		}
	}
	add("solax_relay_stored_connections", nil, float64(st.Conns))
	add("solax_relay_stored_frames", nil, float64(st.Frames))
	return pts
}

func renderMetrics(pts []metricPoint) []byte {
	var buf bytes.Buffer
	seen := map[string]bool{}
	for _, p := range pts {
		if !seen[p.Name] {
			seen[p.Name] = true
			fmt.Fprintf(&buf, "# HELP %s %s\n# TYPE %s %s\n", p.Name, p.Help, p.Name, p.Kind)
		}
		buf.WriteString(p.Name)
		if len(p.Labels) > 0 {
			buf.WriteByte('{')
			for i, l := range p.Labels {
				if i > 0 {
					buf.WriteByte(',')
				}
				buf.WriteString(l.Key + `="` + metricLabelEscaper.Replace(l.Value) + `"`)
			}
			buf.WriteByte('}')
		}
		buf.WriteByte(' ')
		buf.WriteString(strconv.FormatFloat(p.Value, 'g', -1, 64))
		buf.WriteByte('\n')
	}
	return buf.Bytes()
}

func todayOnly(today bool, v float64) float64 {
	if today {
		return v
	}
	return 0
}

func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

// MetricPoints returns the current metric values of every inverter and of the
// relay.
func (w *Web) MetricPoints() ([]metricPoint, error) {
	list, err := w.inverters()
	if err != nil {
		return nil, err
	}
	st, err := w.cachedStats()
	if err != nil {
		return nil, err
	}
	return collectMetrics(list, st, w.midnight(time.Now())), nil
}

func (w *Web) metrics(rw http.ResponseWriter, r *http.Request) {
	pts, err := w.MetricPoints()
	if err != nil {
		log.Printf("metrics: %v", err)
		http.Error(rw, "internal error", http.StatusInternalServerError)
		return
	}
	rw.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	rw.Write(renderMetrics(pts))
}

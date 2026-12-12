package main

import (
	"bytes"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
)

var metricLabelEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)

type metricWriter struct {
	buf  bytes.Buffer
	seen map[string]bool
}

func (m *metricWriter) add(name, kind, help string, labels string, v float64) {
	if !m.seen[name] {
		m.seen[name] = true
		fmt.Fprintf(&m.buf, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, kind)
	}
	if labels != "" {
		labels = "{" + labels + "}"
	}
	fmt.Fprintf(&m.buf, "%s%s %s\n", name, labels, strconv.FormatFloat(v, 'g', -1, 64))
}

func label(pairs ...string) string {
	parts := make([]string, 0, len(pairs)/2)
	for i := 0; i+1 < len(pairs); i += 2 {
		parts = append(parts, pairs[i]+`="`+metricLabelEscaper.Replace(pairs[i+1])+`"`)
	}
	return strings.Join(parts, ",")
}

func renderMetrics(list []Telemetry, st Stats) []byte {
	m := &metricWriter{seen: map[string]bool{}}
	for _, t := range list {
		id := label("serial", t.Serial, "name", t.Name)
		m.add("solax_data_age_seconds", "gauge", "Seconds since the last live frame of the inverter.", id, float64(t.AgeSec))
		m.add("solax_cloud_cut", "gauge", "1 when the relay answers the inverter itself and sends nothing to the SolaX cloud.", id, b2f(t.CloudCut))
		m.add("solax_rated_power_watts", "gauge", "Rated power of the inverter.", id, float64(t.RatedPowerW))
		m.add("solax_info", "gauge", "Firmware versions of the inverter. The value is always 1.", label("serial", t.Serial, "name", t.Name, "mdsp_version", t.MDSPVersion, "communication_version", t.CommVersion), 1)
		m.add("solax_energy_today_kwh", "gauge", "Energy produced today.", id, t.EnergyTodayKWh)
		m.add("solax_energy_produced_kwh_total", "counter", "Energy produced since the inverter was installed.", id, t.EnergyTotalKWh)
		for _, c := range t.Channels {
			in := label("serial", t.Serial, "name", t.Name, "input", strconv.Itoa(c.N))
			m.add("solax_input_energy_today_kwh", "gauge", "Energy produced today by one panel input.", in, c.EnergyTodayKWh)
			m.add("solax_input_energy_produced_kwh_total", "counter", "Energy produced by one panel input since installation.", in, c.EnergyTotalKWh)
		}
		if t.AgeSec > freshSeconds {
			continue
		}
		m.add("solax_ac_power_watts", "gauge", "AC output power.", id, float64(t.ACPowerW))
		m.add("solax_grid_voltage_volts", "gauge", "Grid voltage.", id, t.GridV)
		m.add("solax_ac_current_amps", "gauge", "AC output current.", id, t.ACCurrentA)
		m.add("solax_grid_frequency_hertz", "gauge", "Grid frequency.", id, t.FreqHz)
		for i, c := range t.TempC {
			m.add("solax_temperature_celsius", "gauge", "Temperature as reported by the inverter.", label("serial", t.Serial, "name", t.Name, "sensor", strconv.Itoa(i+1)), float64(c))
		}
		for _, c := range t.Channels {
			in := label("serial", t.Serial, "name", t.Name, "input", strconv.Itoa(c.N))
			m.add("solax_input_voltage_volts", "gauge", "Voltage of one panel input.", in, c.VoltageV)
			m.add("solax_input_current_amps", "gauge", "Current of one panel input.", in, c.CurrentA)
			m.add("solax_input_power_watts", "gauge", "Power of one panel input.", in, float64(c.PowerW))
		}
	}
	m.add("solax_relay_stored_connections", "gauge", "Connections stored in the database.", "", float64(st.Conns))
	m.add("solax_relay_stored_frames", "gauge", "Frames stored in the database.", "", float64(st.Frames))
	return m.buf.Bytes()
}

func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

func (w *Web) metrics(rw http.ResponseWriter, r *http.Request) {
	list, err := w.inverters()
	if err == nil {
		var st Stats
		if st, err = w.cachedStats(); err == nil {
			rw.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
			rw.Write(renderMetrics(list, st))
			return
		}
	}
	log.Printf("metrics: %v", err)
	http.Error(rw, "internal error", http.StatusInternalServerError)
}

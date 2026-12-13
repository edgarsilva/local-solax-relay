package main

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html/template"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

//go:embed web/*.html web/*.svg web/fonts
var webFS embed.FS

const (
	freshSeconds   = 660
	maxHexBytes    = 4096
	maxAPIFrames   = 200
	statsCacheTime = 30 * time.Second
	recentWindow   = 24 * time.Hour
	recentRows     = 20
	connPageRows   = 60
	listPageRows   = 50
	chartStartHour = 6
	chartEndHour   = 19
	chartW         = 640
	chartH         = 150
)

// Web serves the dashboard and the JSON API.
type Web struct {
	store *Store
	names map[string]string
	loc   *time.Location
	tpl   *template.Template
	ctl   CloudControl
	mux   http.Handler
	exp   *Exports

	mu       sync.Mutex
	serials  []string
	serialAt time.Time
	stats    Stats
	statsAt  time.Time
	statsErr error
}

// CloudControl switches inverters between forwarding to the cloud and local
// answers.
type CloudControl interface {
	IsLocal(src string) bool
	SetLocal(src string, on bool) error
}

// NewWeb builds the dashboard handler. names maps source addresses to labels.
// ctl may be nil, which hides the cloud switch.
func NewWeb(store *Store, names map[string]string, loc *time.Location, ctl CloudControl) (*Web, error) {
	if loc == nil {
		loc = time.UTC
	}
	w := &Web{store: store, names: names, loc: loc, ctl: ctl}
	tpl, err := template.New("").Funcs(template.FuncMap{
		"name":   w.name,
		"clock":  func(t time.Time) string { return t.In(loc).Format("15:04:05") },
		"date":   func(t time.Time) string { return t.In(loc).Format("2006-01-02 15:04:05") },
		"ago":    ago,
		"kb":     func(n int64) string { return fmt.Sprintf("%.1f KB", float64(n)/1024) },
		"text":   payloadText,
		"short":  shortTopic,
		"mode":   modeLabel,
		"fresh":  func(t Telemetry) bool { return t.AgeSec <= freshSeconds },
		"f1":     func(v float64) string { return fmt.Sprintf("%.1f", v) },
		"f2":     func(v float64) string { return fmt.Sprintf("%.2f", v) },
		"kw":     func(n int) string { return fmt.Sprintf("%.2f", float64(n)/1000) },
		"modecl": modeClass,
	}).ParseFS(webFS, "web/*.html")
	if err != nil {
		return nil, err
	}
	w.tpl = tpl
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", w.index)
	mux.HandleFunc("GET /conn/{id}", w.conn)
	mux.HandleFunc("GET /fragment", w.fragment)
	mux.HandleFunc("GET /frame/{id}", w.frame)
	mux.HandleFunc("GET /api/frames", w.apiFrames)
	mux.HandleFunc("GET /api/inverters", w.apiInverters)
	mux.HandleFunc("GET /inverter/{ip}", w.inverterDetail)
	mux.HandleFunc("GET /api/series", w.apiSeries)
	mux.HandleFunc("GET /metrics", w.metrics)
	mux.HandleFunc("GET /shapes", w.shapes)
	mux.HandleFunc("GET /messages", w.messages)
	mux.HandleFunc("GET /connections", w.connections)
	mux.HandleFunc("GET /settings", w.settings)
	mux.HandleFunc("POST /settings/mqtt", w.saveMQTT)
	mux.HandleFunc("POST /settings/otlp", w.saveOTLP)
	assets, _ := fs.Sub(webFS, "web")
	mux.Handle("GET /favicon.svg", w.cached(http.FileServerFS(assets)))
	fonts, _ := fs.Sub(webFS, "web/fonts")
	mux.Handle("GET /fonts/", http.StripPrefix("/fonts/", w.cached(http.FileServerFS(fonts))))
	mux.HandleFunc("POST /api/inverters/{ip}/cloud-cut", w.cloudCut)
	w.mux = mux
	return w, nil
}

// ServeHTTP serves the dashboard and the API.
func (w *Web) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	w.mux.ServeHTTP(rw, r)
}

func (w *Web) private(r *http.Request) bool {
	if r.URL.Query().Get("privacy") == "1" {
		return true
	}
	c, err := r.Cookie("privacy")
	return err == nil && c.Value == "1"
}

var ipPattern = regexp.MustCompile(`(data-(?:cut|inv)=")?\b\d{1,3}(?:\.\d{1,3}){3}\b`)

func shortSerial(s string) string {
	if len(s) <= 6 {
		return "…"
	}
	return s[:3] + "…" + s[len(s)-3:]
}

func (w *Web) knownSerials() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if time.Since(w.serialAt) > time.Minute {
		if list, err := w.store.Serials(); err == nil {
			w.serials, w.serialAt = list, time.Now()
		}
	}
	return w.serials
}

func (w *Web) mask(page string) string {
	var pairs []string
	ips := make([]string, 0, len(w.names))
	for ip := range w.names {
		ips = append(ips, ip)
	}
	sort.Strings(ips)
	for i, ip := range ips {
		pairs = append(pairs, w.names[ip], "Inverter "+string(rune('A'+i%26)))
	}
	for _, sn := range w.knownSerials() {
		pairs = append(pairs, sn, shortSerial(sn))
	}
	if len(pairs) > 0 {
		page = strings.NewReplacer(pairs...).Replace(page)
	}
	return ipPattern.ReplaceAllStringFunc(page, func(m string) string {
		if strings.HasPrefix(m, "data-") {
			return m
		}
		return "x.x.x.x"
	})
}

func (w *Web) cached(h http.Handler) http.Handler {
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		rw.Header().Set("Cache-Control", "private, max-age=604800")
		h.ServeHTTP(rw, r)
	})
}

func (w *Web) name(src string) string {
	if n, ok := w.names[src]; ok {
		return n
	}
	return src
}

func (w *Web) inverterName(t Telemetry) string {
	if n, ok := w.names[t.SourceIP]; ok {
		return n
	}
	return t.Serial
}

func (w *Web) cloudCut(rw http.ResponseWriter, r *http.Request) {
	if w.ctl == nil {
		http.NotFound(rw, r)
		return
	}
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		http.Error(rw, "content type must be application/json", http.StatusUnsupportedMediaType)
		return
	}
	ip := r.PathValue("ip")
	var body struct {
		Cut *bool `json:"cut"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(rw, r.Body, 1024)).Decode(&body); err != nil || body.Cut == nil {
		http.Error(rw, "body must be {\"cut\": true|false}", http.StatusBadRequest)
		return
	}
	list, err := w.store.LatestTelemetry()
	if err != nil {
		log.Printf("cloud-cut: %v", err)
		http.Error(rw, "internal error", http.StatusInternalServerError)
		return
	}
	known := false
	for _, t := range list {
		known = known || t.SourceIP == ip
	}
	if !known {
		http.Error(rw, "unknown inverter", http.StatusNotFound)
		return
	}
	if err := w.ctl.SetLocal(ip, *body.Cut); err != nil {
		log.Printf("cloud-cut: %v", err)
		http.Error(rw, "internal error", http.StatusInternalServerError)
		return
	}
	log.Printf("cloud cut for %s set to %v", ip, *body.Cut)
	rw.Header().Set("Content-Type", "application/json")
	json.NewEncoder(rw).Encode(map[string]any{"ip": ip, "cut": *body.Cut})
}

func modeLabel(m string) string {
	switch m {
	case "local":
		return "local only"
	case "decrypted":
		return "decrypted, cloud on"
	}
	return "passthrough"
}

func modeClass(m string) string {
	switch m {
	case "local":
		return "good"
	case "decrypted":
		return "accent"
	}
	return ""
}

func shortTopic(t string) string {
	i := strings.LastIndex(t, "/")
	if i <= 0 {
		return t
	}
	last := t[i+1:]
	digit, ok := false, len(last) >= 8
	for _, c := range last {
		switch {
		case c >= '0' && c <= '9':
			digit = true
		case c >= 'A' && c <= 'Z':
		default:
			ok = false
		}
	}
	if ok && digit {
		return t[:i]
	}
	return t
}

func ago(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	d := time.Since(t).Round(time.Second)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds ago", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	}
	return fmt.Sprintf("%dh ago", int(d.Hours()))
}

func payloadText(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	if !isText(b) {
		return fmt.Sprintf("binary, %d bytes", len(b))
	}
	const limit = 90
	var sb strings.Builder
	for i, c := range b {
		if i >= limit {
			sb.WriteString("...")
			break
		}
		switch {
		case c >= 32 && c < 127:
			sb.WriteByte(c)
		case c == '\n' || c == '\t':
			sb.WriteByte(' ')
		default:
			fmt.Fprintf(&sb, "\\x%02x", c)
		}
	}
	return sb.String()
}

func dump(b []byte) string {
	if len(b) > maxHexBytes {
		return hex.Dump(b[:maxHexBytes]) + fmt.Sprintf("... %d more bytes\n", len(b)-maxHexBytes)
	}
	return hex.Dump(b)
}

func isText(b []byte) bool {
	return utf8.Valid(b) && !bytes.ContainsFunc(b, func(r rune) bool { return r < 32 && r != '\n' && r != '\t' && r != '\r' })
}

type chart struct {
	Has   bool
	Line  string
	Area  string
	MaxW  int
	Ticks []chartTick
	Width int
	High  int
}

type chartTick struct {
	X     int
	Label string
}

type view struct {
	Inverters []Telemetry
	TotalW    int
	TodayKWh  float64
	FreshN    int
	Forward   int
	Local     int
	ForwardW  int
	LocalW    int
	CanCut    bool
	Private   bool
	Chart     chart
	Stats     Stats
	Conns     []ConnRow
	Frames    []FrameRow
	ConnID    int64
	Filter    string
	Now       time.Time
}

// Inverters returns the latest live values of every inverter, with names and
// the cloud switch state.
func (w *Web) Inverters() ([]Telemetry, error) {
	return w.inverters()
}

func (w *Web) inverters() ([]Telemetry, error) {
	list, err := w.store.LatestTelemetry()
	if err != nil {
		return nil, err
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Serial < list[j].Serial })
	for i := range list {
		list[i].Name = w.inverterName(list[i])
		if w.ctl != nil {
			list[i].CloudCut = w.ctl.IsLocal(list[i].SourceIP)
		}
	}
	return list, nil
}

func (w *Web) totals(list []Telemetry, now time.Time) (watts int, kwh float64, fresh int) {
	day := w.midnight(now)
	for _, t := range list {
		if t.AgeSec <= freshSeconds {
			watts += t.ACPowerW
			fresh++
		}
		if !t.Time.Before(day) {
			kwh += t.EnergyTodayKWh
		}
	}
	return
}

func (w *Web) cachedStats() (Stats, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if time.Since(w.statsAt) > statsCacheTime {
		w.stats, w.statsErr = w.store.Stats()
		w.statsAt = time.Now()
	}
	return w.stats, w.statsErr
}

func (w *Web) midnight(now time.Time) time.Time {
	n := now.In(w.loc)
	return time.Date(n.Year(), n.Month(), n.Day(), 0, 0, 0, 0, w.loc)
}

func (w *Web) buildChart(now time.Time) (chart, error) {
	series, err := w.store.TelemetrySince(w.midnight(now))
	if err != nil {
		return chart{}, err
	}
	const bucket = 300
	const staleBuckets = 3
	type point struct {
		bucket int64
		watts  int
	}
	bySerial := map[string][]point{}
	var first, last int64
	for _, t := range series {
		b := t.Time.Unix() / bucket
		p := bySerial[t.Serial]
		if n := len(p); n > 0 && p[n-1].bucket == b {
			p[n-1].watts = t.ACPowerW
		} else {
			p = append(p, point{b, t.ACPowerW})
		}
		bySerial[t.Serial] = p
		if first == 0 || b < first {
			first = b
		}
		last = max(last, b)
	}
	c := chart{Width: chartW, High: chartH}
	if last-first < 1 {
		return c, nil
	}
	totals := make([]int, last-first+1)
	for _, p := range bySerial {
		i := 0
		for b := first; b <= last; b++ {
			for i+1 < len(p) && p[i+1].bucket <= b {
				i++
			}
			if p[i].bucket <= b && b-p[i].bucket <= staleBuckets {
				totals[b-first] += p[i].watts
			}
		}
	}
	maxW := 0
	for _, v := range totals {
		maxW = max(maxW, v)
	}
	c.MaxW = max(500, (maxW+499)/500*500)
	x0 := w.midnight(now).Add(chartStartHour * time.Hour)
	span := float64((chartEndHour - chartStartHour) * 3600)
	var line strings.Builder
	var firstX, lastX int
	started := false
	for i, v := range totals {
		t := time.Unix((first+int64(i))*bucket, 0)
		off := t.Sub(x0).Seconds()
		if off < 0 || off > span {
			continue
		}
		x := int(float64(chartW) * off / span)
		y := chartH - int(float64(chartH-10)*float64(v)/float64(c.MaxW))
		if !started {
			firstX = x
			fmt.Fprintf(&line, "M%d,%d", x, y)
			started = true
		} else {
			fmt.Fprintf(&line, " L%d,%d", x, y)
		}
		lastX = x
	}
	if !started {
		return c, nil
	}
	c.Line = line.String()
	c.Area = fmt.Sprintf("%s L%d,%d L%d,%d Z", c.Line, lastX, chartH, firstX, chartH)
	c.Has = true
	for h := chartStartHour; h <= chartEndHour; h += 3 {
		c.Ticks = append(c.Ticks, chartTick{X: chartW * (h - chartStartHour) / (chartEndHour - chartStartHour), Label: fmt.Sprintf("%02d:00", h)})
	}
	return c, nil
}

func rowLimit(connID int64) int {
	if connID > 0 {
		return connPageRows
	}
	return recentRows
}

func (w *Web) load(connID int64, filter string, private bool) (view, error) {
	now := time.Now()
	v := view{ConnID: connID, Filter: filter, Now: now, CanCut: w.ctl != nil, Private: private}
	var err error
	if v.Stats, err = w.cachedStats(); err != nil {
		return v, err
	}
	if v.Inverters, err = w.inverters(); err != nil {
		return v, err
	}
	v.TotalW, v.TodayKWh, v.FreshN = w.totals(v.Inverters, now)
	for _, t := range v.Inverters {
		fresh := t.AgeSec <= freshSeconds
		if t.Mode == "local" {
			v.Local++
			if fresh {
				v.LocalW += t.ACPowerW
			}
		} else {
			v.Forward++
			if fresh {
				v.ForwardW += t.ACPowerW
			}
		}
	}
	if v.Chart, err = w.buildChart(now); err != nil {
		return v, err
	}
	since := now.Add(-recentWindow)
	if connID > 0 {
		since = time.Time{}
	}
	if v.Conns, err = w.store.ConnsSince(recentRows, since); err != nil {
		return v, err
	}
	v.Frames, err = w.store.FramesSince(connID, 0, rowLimit(connID), filter != "all", since)
	return v, err
}

func (w *Web) render(rw http.ResponseWriter, r *http.Request, tpl string, data any, err error) {
	if err != nil {
		log.Printf("web: %v", err)
		http.Error(rw, "internal error", http.StatusInternalServerError)
		return
	}
	var buf bytes.Buffer
	if err := w.tpl.ExecuteTemplate(&buf, tpl, data); err != nil {
		log.Printf("web template: %v", err)
		http.Error(rw, "internal error", http.StatusInternalServerError)
		return
	}
	rw.Header().Set("Content-Type", "text/html; charset=utf-8")
	if w.private(r) {
		rw.Write([]byte(w.mask(buf.String())))
		return
	}
	rw.Write(buf.Bytes())
}

func filterOf(r *http.Request) string {
	if r.URL.Query().Get("f") == "all" {
		return "all"
	}
	return "messages"
}

func (w *Web) index(rw http.ResponseWriter, r *http.Request) {
	v, err := w.load(0, filterOf(r), w.private(r))
	w.render(rw, r, "index.html", v, err)
}

func (w *Web) conn(rw http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(rw, r)
		return
	}
	v, err := w.load(id, "all", w.private(r))
	w.render(rw, r, "index.html", v, err)
}

type listView struct {
	Title       string
	Lede        string
	Kind        string
	Filter      string
	ConnID      int64
	Private     bool
	Frames      []FrameRow
	Conns       []ConnRow
	Before      int64
	NextBefore  int64
	MessagesURL string
	AllURL      string
	FirstURL    string
	NextURL     string
}

func listURL(path, filter string, connID, before int64, private bool) string {
	q := url.Values{}
	if filter == "all" {
		q.Set("f", "all")
	}
	if connID > 0 {
		q.Set("conn", strconv.FormatInt(connID, 10))
	}
	if before > 0 {
		q.Set("before", strconv.FormatInt(before, 10))
	}
	if private {
		q.Set("privacy", "1")
	}
	if len(q) == 0 {
		return path
	}
	return path + "?" + q.Encode()
}

func beforeOf(r *http.Request) int64 {
	n, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
	if n < 0 {
		return 0
	}
	return n
}

func (w *Web) messages(rw http.ResponseWriter, r *http.Request) {
	filter := filterOf(r)
	connID, _ := strconv.ParseInt(r.URL.Query().Get("conn"), 10, 64)
	before := beforeOf(r)
	private := w.private(r)
	frames, err := w.store.FramesBefore(connID, before, listPageRows+1, filter != "all")
	v := listView{Title: "All messages", Kind: "messages", Filter: filter, ConnID: connID, Private: private, Before: before,
		Lede:        "Every stored MQTT message, newest first. The relay keeps non-telemetry messages for the retention period set with the retain flag.",
		MessagesURL: listURL("/messages", "messages", connID, 0, private), AllURL: listURL("/messages", "all", connID, 0, private),
		FirstURL: listURL("/messages", filter, connID, 0, private)}
	if filter == "all" {
		v.Title = "All frames"
		v.Lede = "Every stored frame, including packets that are not MQTT messages, newest first."
	}
	if len(frames) > listPageRows {
		frames = frames[:listPageRows]
		v.NextBefore = frames[len(frames)-1].ID
		v.NextURL = listURL("/messages", filter, connID, v.NextBefore, private)
	}
	v.Frames = frames
	w.render(rw, r, "list.html", v, err)
}

func (w *Web) connections(rw http.ResponseWriter, r *http.Request) {
	before := beforeOf(r)
	private := w.private(r)
	conns, err := w.store.ConnsBefore(before, listPageRows+1)
	v := listView{Title: "All connections", Kind: "connections", Private: private, Before: before,
		Lede:     "Every stored connection, newest first. Open one to see its frames.",
		FirstURL: listURL("/connections", "", 0, 0, private)}
	if len(conns) > listPageRows {
		conns = conns[:listPageRows]
		v.NextBefore = conns[len(conns)-1].ID
		v.NextURL = listURL("/connections", "", 0, v.NextBefore, private)
	}
	v.Conns = conns
	w.render(rw, r, "list.html", v, err)
}

func (w *Web) fragment(rw http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.URL.Query().Get("conn"), 10, 64)
	v, err := w.load(id, filterOf(r), w.private(r))
	w.render(rw, r, "live", v, err)
}

type detail struct {
	Frame     FrameRow
	Name      string
	Telemetry *Telemetry
	JSON      string
	Text      string
	PayloadHx string
	Dump      string
	HasPay    bool
	Private   bool
}

type channelsView struct {
	Inverter Telemetry
	Private  bool
}

func (w *Web) inverterDetail(rw http.ResponseWriter, r *http.Request) {
	list, err := w.store.LatestTelemetry()
	if err != nil {
		http.Error(rw, "database error", http.StatusInternalServerError)
		return
	}
	ip := r.PathValue("ip")
	for _, t := range list {
		if t.SourceIP == ip {
			t.Name = w.name(t.SourceIP)
			w.render(rw, r, "channels", channelsView{Inverter: t, Private: w.private(r)}, nil)
			return
		}
	}
	http.NotFound(rw, r)
}

func (w *Web) frame(rw http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(rw, r)
		return
	}
	f, err := w.store.Frame(id)
	if err != nil {
		http.NotFound(rw, r)
		return
	}
	d := detail{Frame: f, Name: w.name(f.Src), Dump: dump(f.Data), Private: w.private(r)}
	if len(f.Payload) > 0 {
		d.HasPay = true
		d.PayloadHx = hex.EncodeToString(f.Payload[:min(len(f.Payload), maxHexBytes)])
		if d.Private {
			d.PayloadHx, d.Dump = "", ""
		}
		if isText(f.Payload) {
			d.Text = string(f.Payload)
			var out bytes.Buffer
			if json.Indent(&out, f.Payload, "", "  ") == nil {
				d.JSON = out.String()
			}
		}
		if t, ok := ParseTelemetry(f.Payload); ok {
			t.Name = d.Name
			d.Telemetry = &t
		}
	}
	w.render(rw, r, "detail", d, nil)
}

type shapeRow struct {
	Dir      string
	Kind     string
	Topic    string
	Sizes    string
	Count    int64
	First    time.Time
	Last     time.Time
	Example  int64
	Cloud    bool
	Variants int
}

func (w *Web) shapes(rw http.ResponseWriter, r *http.Request) {
	list, err := w.store.Shapes()
	if err != nil {
		w.render(rw, r, "shapes.html", nil, err)
		return
	}
	merged := map[string]*shapeRow{}
	sizes := map[string]map[int]bool{}
	for _, x := range list {
		topic := shortTopic(x.Topic)
		key := x.Dir + "|" + x.Kind + "|" + topic
		m := merged[key]
		if m == nil {
			m = &shapeRow{Dir: x.Dir, Kind: x.Kind, Topic: topic, First: x.First, Last: x.Last, Example: x.ExampleID}
			merged[key] = m
			sizes[key] = map[int]bool{}
		}
		m.Count += x.Count
		if x.First.Before(m.First) {
			m.First = x.First
		}
		if x.Last.After(m.Last) {
			m.Last = x.Last
		}
		if x.ExampleID > m.Example {
			m.Example = x.ExampleID
		}
		sz := x.Size
		if x.PayloadSz > 0 {
			sz = x.PayloadSz
		}
		sizes[key][sz] = true
	}
	var rows []shapeRow
	for k, m := range merged {
		var ss []int
		for n := range sizes[k] {
			ss = append(ss, n)
		}
		sort.Ints(ss)
		parts := make([]string, len(ss))
		for i, n := range ss {
			parts[i] = strconv.Itoa(n)
		}
		m.Variants = len(ss)
		m.Sizes = strings.Join(parts, ", ")
		rows = append(rows, *m)
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Dir != rows[j].Dir {
			return rows[i].Dir > rows[j].Dir
		}
		if rows[i].Kind != rows[j].Kind {
			return rows[i].Kind < rows[j].Kind
		}
		return rows[i].Topic < rows[j].Topic
	})
	w.render(rw, r, "shapes.html", struct{ Rows []shapeRow }{rows}, nil)
}

// BasicAuth wraps h with HTTP basic authentication.
func BasicAuth(h http.Handler, user, pass string) http.Handler {
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		u, p, ok := r.BasicAuth()
		gu, gp := sha256.Sum256([]byte(u)), sha256.Sum256([]byte(p))
		wu, wp := sha256.Sum256([]byte(user)), sha256.Sum256([]byte(pass))
		okU := subtle.ConstantTimeCompare(gu[:], wu[:]) == 1
		okP := subtle.ConstantTimeCompare(gp[:], wp[:]) == 1
		if !ok || !okU || !okP {
			rw.Header().Set("WWW-Authenticate", `Basic realm="solax-relay"`)
			http.Error(rw, "unauthorized", http.StatusUnauthorized)
			return
		}
		h.ServeHTTP(rw, r)
	})
}

type payload struct {
	Size int             `json:"size"`
	Hex  string          `json:"hex"`
	Text string          `json:"text,omitempty"`
	JSON json.RawMessage `json:"json,omitempty"`
}

func describePayload(b []byte) *payload {
	p := &payload{Size: len(b), Hex: hex.EncodeToString(b[:min(len(b), maxHexBytes)])}
	if isText(b) {
		p.Text = string(b[:min(len(b), maxHexBytes)])
		if len(b) <= maxHexBytes && json.Valid(b) {
			p.JSON = json.RawMessage(b)
		}
	}
	return p
}

func (w *Web) apiFrames(rw http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	after, _ := strconv.ParseInt(q.Get("after"), 10, 64)
	conn, _ := strconv.ParseInt(q.Get("conn"), 10, 64)
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 || limit > maxAPIFrames {
		limit = 100
	}
	frames, err := w.store.Frames(conn, after, limit, q.Get("publish") == "1")
	if err != nil {
		log.Printf("api: %v", err)
		http.Error(rw, "internal error", http.StatusInternalServerError)
		return
	}
	type item struct {
		ID      int64     `json:"id"`
		ConnID  int64     `json:"conn_id"`
		Time    time.Time `json:"time"`
		Source  string    `json:"source"`
		Name    string    `json:"name"`
		Port    int       `json:"port"`
		Mode    string    `json:"mode"`
		Dir     string    `json:"dir"`
		Size    int       `json:"size"`
		Summary string    `json:"summary"`
		Hex     string    `json:"hex"`
		Topic   string    `json:"topic,omitempty"`
		Payload *payload  `json:"payload,omitempty"`
	}
	out := make([]item, 0, len(frames))
	for _, f := range frames {
		it := item{ID: f.ID, ConnID: f.ConnID, Time: f.Time, Source: f.Src, Name: w.name(f.Src), Port: f.Port, Mode: f.Mode,
			Dir: f.Dir, Size: f.Size, Summary: f.Summary, Hex: hex.EncodeToString(f.Data[:min(len(f.Data), maxHexBytes)]), Topic: f.Topic}
		if f.Topic != "" {
			it.Payload = describePayload(f.Payload)
		}
		out = append(out, it)
	}
	rw.Header().Set("Content-Type", "application/json")
	json.NewEncoder(rw).Encode(out)
}

func (w *Web) apiInverters(rw http.ResponseWriter, r *http.Request) {
	list, err := w.inverters()
	if err != nil {
		log.Printf("api: %v", err)
		http.Error(rw, "internal error", http.StatusInternalServerError)
		return
	}
	total, today, _ := w.totals(list, time.Now())
	rw.Header().Set("Content-Type", "application/json")
	json.NewEncoder(rw).Encode(struct {
		TotalACPowerW  int         `json:"total_ac_power_w"`
		EnergyTodayKWh float64     `json:"energy_today_kwh"`
		Inverters      []Telemetry `json:"inverters"`
	}{total, today, list})
}

func (w *Web) apiSeries(rw http.ResponseWriter, r *http.Request) {
	since := w.midnight(time.Now())
	if d, err := strconv.Atoi(r.URL.Query().Get("days")); err == nil && d > 0 && d <= 31 {
		since = since.AddDate(0, 0, -(d - 1))
	}
	series, err := w.store.TelemetrySince(since)
	if err != nil {
		log.Printf("api: %v", err)
		http.Error(rw, "internal error", http.StatusInternalServerError)
		return
	}
	type point struct {
		Time           time.Time `json:"time"`
		Serial         string    `json:"serial"`
		Name           string    `json:"name"`
		ACPowerW       int       `json:"ac_power_w"`
		EnergyTodayKWh float64   `json:"energy_today_kwh"`
		TempC          []int     `json:"temperature_c"`
	}
	out := make([]point, 0, len(series))
	for _, t := range series {
		out = append(out, point{t.Time, t.Serial, w.name(t.SourceIP), t.ACPowerW, t.EnergyTodayKWh, t.TempC})
	}
	rw.Header().Set("Content-Type", "application/json")
	json.NewEncoder(rw).Encode(out)
}

// SetExports lets the settings page change the exports.
func (w *Web) SetExports(e *Exports) { w.exp = e }

type settingsView struct {
	Exports ExportsView
	Private bool
	Saved   string
	Error   string
	Host    string
}

func (w *Web) settings(rw http.ResponseWriter, r *http.Request) {
	if w.exp == nil {
		http.NotFound(rw, r)
		return
	}
	ev, err := w.exp.View()
	v := settingsView{Exports: ev, Private: w.private(r), Saved: r.URL.Query().Get("saved"), Error: r.URL.Query().Get("error"), Host: r.Host}
	w.render(rw, r, "settings.html", v, err)
}

func (w *Web) settingsRedirect(rw http.ResponseWriter, r *http.Request, section string, err error) {
	q := url.Values{}
	if err != nil {
		q.Set("error", err.Error())
	} else {
		q.Set("saved", section)
	}
	if w.private(r) {
		q.Set("privacy", "1")
	}
	http.Redirect(rw, r, "/settings?"+q.Encode()+"#"+section, http.StatusSeeOther)
}

func keepIfEmpty(r *http.Request, field, clear, current string) string {
	if r.PostForm.Get(clear) == "1" {
		return ""
	}
	if v := r.PostForm.Get(field); v != "" {
		return v
	}
	return current
}

func (w *Web) saveMQTT(rw http.ResponseWriter, r *http.Request) {
	if w.exp == nil {
		http.NotFound(rw, r)
		return
	}
	r.Body = http.MaxBytesReader(rw, r.Body, 8192)
	if err := r.ParseForm(); err != nil {
		http.Error(rw, "bad form", http.StatusBadRequest)
		return
	}
	var cur MQTTSettings
	if _, err := w.store.loadSetting(settingMQTT, &cur); err != nil {
		log.Printf("settings: %v", err)
		http.Error(rw, "internal error", http.StatusInternalServerError)
		return
	}
	next := MQTTSettings{
		Enabled:         r.PostForm.Get("enabled") == "1",
		Broker:          strings.TrimSpace(r.PostForm.Get("broker")),
		User:            strings.TrimSpace(r.PostForm.Get("user")),
		Password:        keepIfEmpty(r, "password", "clear_password", cur.Password),
		Prefix:          strings.TrimSpace(r.PostForm.Get("prefix")),
		DiscoveryPrefix: strings.TrimSpace(r.PostForm.Get("discovery_prefix")),
	}
	w.settingsRedirect(rw, r, "mqtt", w.exp.ApplyMQTT(next))
}

func (w *Web) saveOTLP(rw http.ResponseWriter, r *http.Request) {
	if w.exp == nil {
		http.NotFound(rw, r)
		return
	}
	r.Body = http.MaxBytesReader(rw, r.Body, 8192)
	if err := r.ParseForm(); err != nil {
		http.Error(rw, "bad form", http.StatusBadRequest)
		return
	}
	var cur OTLPSettings
	if _, err := w.store.loadSetting(settingOTLP, &cur); err != nil {
		log.Printf("settings: %v", err)
		http.Error(rw, "internal error", http.StatusInternalServerError)
		return
	}
	next := OTLPSettings{
		Enabled:  r.PostForm.Get("enabled") == "1",
		Endpoint: strings.TrimSpace(r.PostForm.Get("endpoint")),
		Headers:  keepIfEmpty(r, "headers", "clear_headers", cur.Headers),
	}
	w.settingsRedirect(rw, r, "otlp", w.exp.ApplyOTLP(next))
}

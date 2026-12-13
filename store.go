package main

import (
	"bytes"
	"database/sql"
	"math"
	"strings"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite"
)

const maxStoredFrame = 64 * 1024

// Store persists connections and frames in SQLite. Writes use one connection;
// reads use a separate pool so the dashboard never blocks forwarding.
type Store struct {
	db     *sql.DB
	rdb    *sql.DB
	onLive atomic.Pointer[[]func()]
}

// OnLiveFrame adds a function called after every live telemetry frame is
// stored. It must return quickly. Call it before frames arrive.
func (s *Store) OnLiveFrame(fn func()) {
	var next []func()
	if cur := s.onLive.Load(); cur != nil {
		next = append(next, *cur...)
	}
	next = append(next, fn)
	s.onLive.Store(&next)
}

// Connection states.
const (
	StateOpen        = "open"
	StateClosed      = "closed"
	StateFailed      = "failed"
	StateInterrupted = "interrupted"
)

// ConnRow is one proxied connection.
type ConnRow struct {
	ID        int64
	Started   time.Time
	Ended     time.Time
	Src       string
	Port      int
	Kind      string
	SNI       string
	BytesUp   int64
	BytesDown int64
	State     string
	Mode      string
}

// FrameRow is one stored frame.
type FrameRow struct {
	ID      int64
	ConnID  int64
	Time    time.Time
	Dir     string
	Size    int
	Summary string
	Data    []byte
	Src     string
	Port    int
	Topic   string
	Payload []byte
	Mode    string
}

// Stats summarises the stored traffic.
type Stats struct {
	Conns     int64
	Frames    int64
	BytesUp   int64
	BytesDown int64
	Sources   []SourceStat
}

// SourceStat is the traffic summary of one source address.
type SourceStat struct {
	Src      string
	Conns    int64
	Frames   int64
	LastSeen time.Time
}

const schema = `
CREATE TABLE IF NOT EXISTS conns (
	id INTEGER PRIMARY KEY,
	started_ms INTEGER NOT NULL,
	ended_ms INTEGER NOT NULL DEFAULT 0,
	src TEXT NOT NULL,
	port INTEGER NOT NULL,
	kind TEXT NOT NULL DEFAULT '',
	sni TEXT NOT NULL DEFAULT '',
	bytes_up INTEGER NOT NULL DEFAULT 0,
	bytes_down INTEGER NOT NULL DEFAULT 0,
	upstream_ok INTEGER NOT NULL DEFAULT 0,
	mode TEXT NOT NULL DEFAULT 'passthrough'
);
CREATE TABLE IF NOT EXISTS frames (
	id INTEGER PRIMARY KEY,
	conn_id INTEGER NOT NULL,
	ts_ms INTEGER NOT NULL,
	dir TEXT NOT NULL,
	size INTEGER NOT NULL,
	summary TEXT NOT NULL,
	data BLOB NOT NULL,
	topic TEXT NOT NULL DEFAULT '',
	payload BLOB,
	payload_len INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS frames_conn ON frames(conn_id, id);
CREATE INDEX IF NOT EXISTS frames_ts ON frames(ts_ms);
CREATE INDEX IF NOT EXISTS conns_started ON conns(started_ms);
CREATE TABLE IF NOT EXISTS local_clients (src TEXT PRIMARY KEY);
CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
`

// OpenStore opens or creates the database at path.
func OpenStore(path string) (*Store, error) {
	dsn := "file:" + path + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	closeOnErr := func(err error) (*Store, error) {
		db.Close()
		return nil, err
	}
	if _, err := db.Exec(schema); err != nil {
		return closeOnErr(err)
	}
	for _, m := range []struct{ table, col, def string }{
		{"conns", "mode", "TEXT NOT NULL DEFAULT 'passthrough'"},
		{"frames", "topic", "TEXT NOT NULL DEFAULT ''"},
		{"frames", "payload", "BLOB"},
		{"frames", "payload_len", "INTEGER NOT NULL DEFAULT 0"},
	} {
		if err := addColumn(db, m.table, m.col, m.def); err != nil {
			return closeOnErr(err)
		}
	}
	if _, err := db.Exec(`UPDATE frames SET payload_len = length(payload) WHERE payload_len = 0 AND topic <> '' AND payload IS NOT NULL`); err != nil {
		return closeOnErr(err)
	}
	if _, err := db.Exec(`CREATE INDEX IF NOT EXISTS frames_version ON frames(topic, id) WHERE dir = 'up' AND payload_len = 46`); err != nil {
		return closeOnErr(err)
	}
	if _, err := db.Exec(`CREATE INDEX IF NOT EXISTS frames_tsp ON frames(topic, id) WHERE dir = 'up' AND payload_len = 168`); err != nil {
		return closeOnErr(err)
	}
	if err := redactStoredConnects(db); err != nil {
		return closeOnErr(err)
	}
	if _, err := db.Exec(`UPDATE conns SET ended_ms = started_ms, upstream_ok = 2 WHERE ended_ms = 0`); err != nil {
		return closeOnErr(err)
	}
	rdb, err := sql.Open("sqlite", dsn+"&_pragma=query_only(1)")
	if err != nil {
		return closeOnErr(err)
	}
	rdb.SetMaxOpenConns(4)
	return &Store{db: db, rdb: rdb}, nil
}

func addColumn(db *sql.DB, table, col, def string) error {
	rows, err := db.Query(`SELECT name FROM pragma_table_info(?)`, table)
	if err != nil {
		return err
	}
	found := false
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			rows.Close()
			return err
		}
		if n == col {
			found = true
		}
	}
	rows.Close()
	if found {
		return nil
	}
	_, err = db.Exec("ALTER TABLE " + table + " ADD COLUMN " + col + " " + def)
	return err
}

// Close closes the database.
func (s *Store) Close() error {
	s.rdb.Close()
	return s.db.Close()
}

func ms(t time.Time) int64 {
	return t.UnixMilli()
}

// NewConn records a new connection and returns its id.
func (s *Store) NewConn(src string, port int) (int64, error) {
	res, err := s.db.Exec(`INSERT INTO conns(started_ms, src, port) VALUES(?,?,?)`, ms(time.Now()), src, port)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// SetKind records the detected protocol of a connection.
func (s *Store) SetKind(id int64, kind string) error {
	_, err := s.db.Exec(`UPDATE conns SET kind = ? WHERE id = ?`, kind, id)
	return err
}

// SetMode records how a connection is handled: passthrough, decrypted or local.
func (s *Store) SetMode(id int64, mode string) error {
	_, err := s.db.Exec(`UPDATE conns SET mode = ? WHERE id = ?`, mode, id)
	return err
}

// SetSNI records the TLS server name of a connection.
func (s *Store) SetSNI(id int64, sni string) error {
	_, err := s.db.Exec(`UPDATE conns SET sni = ? WHERE id = ?`, sni, id)
	return err
}

// AddFrame stores one frame at the current time.
func (s *Store) AddFrame(connID int64, dir string, f Frame) error {
	return s.AddFrameAt(connID, dir, f, time.Now())
}

// AddFrameAt stores one frame with the given time. Frames larger than 64 KiB are cut; the size
// column keeps the full length.
func (s *Store) AddFrameAt(connID int64, dir string, f Frame, at time.Time) error {
	data := f.Data
	plen := len(f.Payload)
	size := len(data)
	if data == nil {
		data = []byte{}
	}
	if len(data) > maxStoredFrame {
		data = data[:maxStoredFrame]
		plen = 0
	}
	if f.Topic == "" {
		plen = 0
	}
	_, err := s.db.Exec(`INSERT INTO frames(conn_id, ts_ms, dir, size, summary, data, topic, payload_len) VALUES(?,?,?,?,?,?,?,?)`,
		connID, ms(at), dir, size, f.Summary, data, f.Topic, plen)
	if err == nil && dir == "up" && plen == telemetryLen && strings.HasPrefix(f.Topic, "loc/tsp/") {
		if fns := s.onLive.Load(); fns != nil {
			for _, fn := range *fns {
				fn()
			}
		}
	}
	return err
}

// EndConn closes the record of a connection.
func (s *Store) EndConn(id int64, up, down int64, upstreamOK bool) error {
	ok := 0
	if upstreamOK {
		ok = 1
	}
	_, err := s.db.Exec(`UPDATE conns SET ended_ms = ?, bytes_up = ?, bytes_down = ?, upstream_ok = ? WHERE id = ?`,
		ms(time.Now()), up, down, ok, id)
	return err
}

const pruneBatch = 5000

// Prune deletes old rows in small batches so forwarding is never blocked for
// long. Live telemetry frames are kept for keepTelemetry, every other frame
// for keepOther.
func (s *Store) Prune(now time.Time, keepOther, keepTelemetry time.Duration) (int64, error) {
	var total int64
	for _, q := range []struct {
		sql string
		arg int64
	}{
		{`DELETE FROM frames WHERE id IN (SELECT id FROM frames WHERE ts_ms < ? AND topic NOT LIKE 'loc/tsp/%' LIMIT ` + "5000" + `)`, ms(now.Add(-keepOther))},
		{`DELETE FROM frames WHERE id IN (SELECT id FROM frames WHERE ts_ms < ? LIMIT ` + "5000" + `)`, ms(now.Add(-keepTelemetry))},
		{`DELETE FROM conns WHERE id IN (SELECT id FROM conns WHERE ended_ms > 0 AND ended_ms < ? AND id NOT IN (SELECT DISTINCT conn_id FROM frames) LIMIT ` + "5000" + `)`, ms(now.Add(-keepOther))},
	} {
		for {
			res, err := s.db.Exec(q.sql, q.arg)
			if err != nil {
				return total, err
			}
			n, _ := res.RowsAffected()
			total += n
			if n < pruneBatch {
				break
			}
		}
	}
	return total, nil
}

func connState(ended int64, ok int) string {
	switch {
	case ended == 0:
		return StateOpen
	case ok == 1:
		return StateClosed
	case ok == 2:
		return StateInterrupted
	}
	return StateFailed
}

func scanConns(rows *sql.Rows) ([]ConnRow, error) {
	defer rows.Close()
	var out []ConnRow
	for rows.Next() {
		var c ConnRow
		var st, en int64
		var ok int
		if err := rows.Scan(&c.ID, &st, &en, &c.Src, &c.Port, &c.Kind, &c.SNI, &c.BytesUp, &c.BytesDown, &ok, &c.Mode); err != nil {
			return nil, err
		}
		c.Started = time.UnixMilli(st)
		c.Ended = time.UnixMilli(en)
		c.State = connState(en, ok)
		out = append(out, c)
	}
	return out, rows.Err()
}

// Conns returns the newest connections.
func (s *Store) Conns(limit int) ([]ConnRow, error) {
	return s.ConnsSince(limit, time.Time{})
}

// ConnsSince returns the newest connections that started after since or are
// still open.
func (s *Store) ConnsSince(limit int, since time.Time) ([]ConnRow, error) {
	rows, err := s.rdb.Query(`SELECT c.id, c.started_ms, c.ended_ms, c.src, c.port, c.kind, c.sni,
		c.bytes_up, c.bytes_down,
		c.upstream_ok, c.mode
		FROM conns c WHERE c.started_ms >= ? OR c.ended_ms = 0 ORDER BY c.id DESC LIMIT ?`, sinceMs(since), limit)
	if err != nil {
		return nil, err
	}
	return scanConns(rows)
}

// ConnsBefore returns up to limit connections older than beforeID, newest
// first. A zero beforeID starts at the newest connection.
func (s *Store) ConnsBefore(beforeID int64, limit int) ([]ConnRow, error) {
	if beforeID <= 0 {
		beforeID = math.MaxInt64
	}
	rows, err := s.rdb.Query(`SELECT c.id, c.started_ms, c.ended_ms, c.src, c.port, c.kind, c.sni,
		c.bytes_up, c.bytes_down, c.upstream_ok, c.mode
		FROM conns c WHERE c.id < ? ORDER BY c.id DESC LIMIT ?`, beforeID, limit)
	if err != nil {
		return nil, err
	}
	return scanConns(rows)
}

const frameSelect = `SELECT f.id, f.conn_id, f.ts_ms, f.dir, f.size, f.summary, f.data, c.src, c.port, f.topic,
	CASE WHEN f.payload_len > 0 THEN substr(f.data, -f.payload_len) ELSE f.payload END, c.mode
	FROM frames f JOIN conns c ON c.id = f.conn_id `

func scanFrame(sc interface{ Scan(...any) error }) (FrameRow, error) {
	var f FrameRow
	var t int64
	err := sc.Scan(&f.ID, &f.ConnID, &t, &f.Dir, &f.Size, &f.Summary, &f.Data, &f.Src, &f.Port, &f.Topic, &f.Payload, &f.Mode)
	f.Time = time.UnixMilli(t)
	return f, err
}

// Frames returns frames, optionally for one connection, newer than afterID,
// and only MQTT messages when publishOnly is set. Without afterID the newest
// come first; with afterID the oldest come first.
func (s *Store) Frames(connID, afterID int64, limit int, publishOnly bool) ([]FrameRow, error) {
	return s.FramesSince(connID, afterID, limit, publishOnly, time.Time{})
}

func sinceMs(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return ms(t)
}

// FramesSince is Frames limited to frames stored after since. A zero since
// means no limit.
func (s *Store) FramesSince(connID, afterID int64, limit int, publishOnly bool, since time.Time) ([]FrameRow, error) {
	order := "DESC"
	if afterID > 0 {
		order = "ASC"
	}
	where := `WHERE f.id > ? AND f.ts_ms >= ?`
	args := []any{afterID, sinceMs(since)}
	if connID > 0 {
		where = `WHERE f.conn_id = ? AND f.id > ? AND f.ts_ms >= ?`
		args = []any{connID, afterID, sinceMs(since)}
	}
	if publishOnly {
		where += ` AND f.topic <> ''`
	}
	rows, err := s.rdb.Query(frameSelect+where+` ORDER BY f.id `+order+` LIMIT ?`, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []FrameRow
	for rows.Next() {
		f, err := scanFrame(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// FramesBefore returns up to limit frames older than beforeID, newest first,
// optionally for one connection and only MQTT messages when publishOnly is set.
// A zero beforeID starts at the newest frame.
func (s *Store) FramesBefore(connID, beforeID int64, limit int, publishOnly bool) ([]FrameRow, error) {
	where := `WHERE f.id < ?`
	args := []any{beforeID}
	if beforeID <= 0 {
		args[0] = int64(math.MaxInt64)
	}
	if connID > 0 {
		where += ` AND f.conn_id = ?`
		args = append(args, connID)
	}
	if publishOnly {
		where += ` AND f.topic <> ''`
	}
	rows, err := s.rdb.Query(frameSelect+where+` ORDER BY f.id DESC LIMIT ?`, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []FrameRow
	for rows.Next() {
		f, err := scanFrame(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// Frame returns one frame by id.
func (s *Store) Frame(id int64) (FrameRow, error) {
	return scanFrame(s.rdb.QueryRow(frameSelect+`WHERE f.id = ?`, id))
}

// Stats returns totals and the per-source summary. Byte totals cover closed
// connections.
func (s *Store) Stats() (Stats, error) {
	var st Stats
	err := s.rdb.QueryRow(`SELECT COUNT(*), COALESCE(SUM(bytes_up), 0), COALESCE(SUM(bytes_down), 0) FROM conns`).
		Scan(&st.Conns, &st.BytesUp, &st.BytesDown)
	if err != nil {
		return st, err
	}
	if err := s.rdb.QueryRow(`SELECT COUNT(*) FROM frames`).Scan(&st.Frames); err != nil {
		return st, err
	}
	rows, err := s.rdb.Query(`SELECT src, COUNT(*), MAX(MAX(started_ms), ended_ms) FROM conns GROUP BY src ORDER BY src`)
	if err != nil {
		return st, err
	}
	defer rows.Close()
	for rows.Next() {
		var x SourceStat
		var last int64
		if err := rows.Scan(&x.Src, &x.Conns, &last); err != nil {
			return st, err
		}
		if last > 0 {
			x.LastSeen = time.UnixMilli(last)
		}
		st.Sources = append(st.Sources, x)
	}
	return st, rows.Err()
}

// LatestTelemetry returns the newest live frame of each inverter.
func (s *Store) LatestTelemetry() ([]Telemetry, error) {
	rows, err := s.rdb.Query(frameSelect + `WHERE f.id IN (SELECT MAX(id) FROM frames
		WHERE topic >= 'loc/tsp/' AND topic < 'loc/tsp0' AND dir = 'up' AND payload_len = 168 GROUP BY topic)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	versions, err := s.latestVersions()
	if err != nil {
		return nil, err
	}
	var out []Telemetry
	for rows.Next() {
		f, err := scanFrame(rows)
		if err != nil {
			return nil, err
		}
		t, ok := ParseTelemetry(f.Payload)
		if !ok {
			continue
		}
		t.CommVersion = versions[t.Serial]
		t.Time = f.Time
		t.AgeSec = int(time.Since(f.Time).Seconds())
		t.SourceIP = f.Src
		t.FrameID = f.ID
		t.Mode = f.Mode
		out = append(out, t)
	}
	return out, rows.Err()
}

// TelemetrySince returns every live frame since t, oldest first.
func (s *Store) TelemetrySince(t time.Time) ([]Telemetry, error) {
	rows, err := s.rdb.Query(frameSelect+`WHERE f.ts_ms >= ? AND f.topic >= 'loc/tsp/' AND f.topic < 'loc/tsp0' AND f.dir = 'up' AND f.payload_len = 168
		ORDER BY f.ts_ms, f.id`, ms(t))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Telemetry
	for rows.Next() {
		f, err := scanFrame(rows)
		if err != nil {
			return nil, err
		}
		tt, ok := ParseTelemetry(f.Payload)
		if !ok {
			continue
		}
		tt.Time = f.Time
		tt.SourceIP = f.Src
		out = append(out, tt)
	}
	return out, rows.Err()
}

// Shape is one kind of frame seen on the wire.
type Shape struct {
	Dir       string
	Kind      string
	Topic     string
	Size      int
	PayloadSz int
	Count     int64
	First     time.Time
	Last      time.Time
	ExampleID int64
}

// Shapes returns every distinct frame shape: direction, packet type, topic
// and packet size, with counts and one example frame.
func (s *Store) Shapes() ([]Shape, error) {
	rows, err := s.rdb.Query(`SELECT dir,
		substr(summary, 1, instr(summary || ' ', ' ') - 1),
		topic, size, payload_len, COUNT(*), MIN(ts_ms), MAX(ts_ms), MAX(id)
		FROM frames GROUP BY 1, 2, 3, 4, 5`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Shape
	for rows.Next() {
		var x Shape
		var a, b int64
		if err := rows.Scan(&x.Dir, &x.Kind, &x.Topic, &x.Size, &x.PayloadSz, &x.Count, &a, &b, &x.ExampleID); err != nil {
			return nil, err
		}
		x.First, x.Last = time.UnixMilli(a), time.UnixMilli(b)
		out = append(out, x)
	}
	return out, rows.Err()
}

// LocalClients returns the source addresses that are answered locally.
func (s *Store) LocalClients() ([]string, error) {
	rows, err := s.rdb.Query(`SELECT src FROM local_clients ORDER BY src`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var src string
		if err := rows.Scan(&src); err != nil {
			return nil, err
		}
		out = append(out, src)
	}
	return out, rows.Err()
}

// SetLocalClient adds or removes a source address from the local set.
func (s *Store) SetLocalClient(src string, on bool) error {
	if on {
		_, err := s.db.Exec(`INSERT OR IGNORE INTO local_clients(src) VALUES(?)`, src)
		return err
	}
	_, err := s.db.Exec(`DELETE FROM local_clients WHERE src = ?`, src)
	return err
}

func redactStoredConnects(db *sql.DB) error {
	var done string
	err := db.QueryRow(`SELECT value FROM meta WHERE key = 'connect_redacted'`).Scan(&done)
	if err == nil {
		return nil
	}
	if err != sql.ErrNoRows {
		return err
	}
	rows, err := db.Query(`SELECT id, data FROM frames WHERE dir = 'up' AND summary LIKE 'CONNECT %'`)
	if err != nil {
		return err
	}
	type fix struct {
		id   int64
		data []byte
	}
	var fixes []fix
	for rows.Next() {
		var id int64
		var data []byte
		if err := rows.Scan(&id, &data); err != nil {
			rows.Close()
			return err
		}
		if fr := (&mqttDecoder{}).Feed(data); len(fr) == 1 && !bytes.Equal(fr[0].Data, data) {
			fixes = append(fixes, fix{id, fr[0].Data})
		}
	}
	rows.Close()
	for _, f := range fixes {
		if _, err := db.Exec(`UPDATE frames SET data = ? WHERE id = ?`, f.data, f.id); err != nil {
			return err
		}
	}
	_, err = db.Exec(`INSERT INTO meta(key, value) VALUES('connect_redacted', '1')`)
	return err
}

// Serials returns the serial numbers seen in live frames.
func (s *Store) Serials() ([]string, error) {
	rows, err := s.rdb.Query(`SELECT topic FROM frames WHERE topic >= 'loc/tsp/' AND topic < 'loc/tsp0' AND dir = 'up' AND payload_len = 168 GROUP BY topic`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var t string
		if err := rows.Scan(&t); err != nil {
			return nil, err
		}
		out = append(out, t[strings.LastIndex(t, "/")+1:])
	}
	return out, rows.Err()
}

func (s *Store) latestVersions() (map[string]string, error) {
	rows, err := s.rdb.Query(frameSelect + `WHERE f.id IN (SELECT MAX(id) FROM frames
		WHERE topic >= 'loc/tsp/' AND topic < 'loc/tsp0' AND dir = 'up' AND payload_len = 46 GROUP BY topic)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		f, err := scanFrame(rows)
		if err != nil {
			return nil, err
		}
		if serial, v, ok := ParseVersionFrame(f.Payload); ok {
			out[serial] = v
		}
	}
	return out, rows.Err()
}

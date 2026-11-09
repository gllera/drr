package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
)

// assetsDir is the data dir's one file tree beside drr.db (spec §3.1; D74,
// the storage-collapse spec §2.2: article bodies live in drr.db).
const assetsDir = "assets"

// Options configures Open.
type Options struct {
	// Mode is Existing (the zero value) or Migrate (serve
	// startup, `store migrate`).
	Mode Mode
}

// Store is an open data dir: drr.db and assets/.
type Store struct {
	db       *sqlDB
	dir      string
	instance string
	matchers matcherCache
}

// Open opens the data dir (Mode Migrate alone creates a missing or empty
// drr.db, D101): openDB for drr.db, in Migrate mode then ensureFTSConfig
// in a write of its own, then settings.instance (read once: a swapped drr.db
// is fatal at the next write, spec §2.3), then assets/ (0750).
//
// The FTS5 config step (D78) belongs to Migrate mode alone (D100): a
// fresh store gets drr's values from the baseline, and serve startup and
// `store migrate` put them back on a store that lacks them (one an older
// binary migrated to schema 5, or a hand-set value), writing nothing when
// they are right. A process opened in Existing mode never runs it: `drr
// art`, `store check` and MCP reads open in that mode, and a read-only
// command must never write.
func Open(ctx context.Context, dir string, opt Options) (*Store, error) {
	db, err := openDB(ctx, dir, opt.Mode)
	if err != nil {
		return nil, err
	}
	if opt.Mode == Migrate {
		if err := db.Write(ctx, func(tx *sql.Tx) error { return ensureFTSConfig(ctx, tx) }); err != nil {
			_ = db.Close()
			return nil, err
		}
	}
	instance, err := db.Instance(ctx)
	if err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("settings.instance: %w", err)
	}
	if err := os.MkdirAll(filepath.Join(dir, assetsDir), 0o750); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("data dir: %w", err)
	}
	return &Store{db: db, dir: dir, instance: instance}, nil
}

// Close closes drr.db.
func (s *Store) Close() error { return s.db.Close() }

// Dir is the data dir.
func (s *Store) Dir() string { return s.dir }

// Instance is settings.instance as Open read it: the value every reader
// route's `i` parameter must equal (spec §4.4).
func (s *Store) Instance() string { return s.instance }

// Read runs fn in one read transaction. Mutators on its Tx return an error
// (and the read pool's query_only refuses anyway).
func (s *Store) Read(ctx context.Context, fn func(*Tx) error) error {
	return s.db.Read(ctx, func(tx *sql.Tx) error { return fn(&Tx{s: s, tx: tx}) })
}

// Write runs fn in one BEGIN IMMEDIATE transaction (sqlDB.Write), which
// commits when fn succeeds. Everything a write changes is inside drr.db, so
// that COMMIT is the whole crash argument (D74, the storage-collapse spec
// §2.2). Counters are bumped eagerly inside fn (Tx.bump), so nothing happens
// after it.
func (s *Store) Write(ctx context.Context, fn func(*Tx) error) error {
	return s.db.Write(ctx, func(tx *sql.Tx) error { return fn(&Tx{s: s, tx: tx, write: true}) })
}

// errReadOnly is a mutator called on a read transaction.
var errReadOnly = errors.New("engine: mutation on a read transaction")

// Tx is one transaction.
type Tx struct {
	s     *Store
	tx    *sql.Tx
	write bool
	// bumped caches the post-bump value of gen/rgen: each is bumped at most
	// once per transaction, at the first qualifying change.
	bumped map[string]int64
	// stamped holds the feeds StampSeen recorded rows for in this
	// transaction: only those can be over the flood cap (EvictSeen,
	// EvictSeenCap).
	stamped map[int]bool
	// zeroed is set when this transaction brought an asset_refs.n to 0.
	zeroed bool
}

func (t *Tx) mustWrite() error {
	if !t.write {
		return errReadOnly
	}
	return nil
}

// bump increments settings[key] (gen, rgen, cgen or tgen) once per
// transaction, eagerly, and returns the new value; later calls return the
// cached value. A rolled back transaction rolls the bump back with it. tgen's
// row is written by its first bump: no migration adds it, and a store without
// it reads 0 (Settings, D189).
func (t *Tx) bump(ctx context.Context, key string) (int64, error) {
	if v, ok := t.bumped[key]; ok {
		return v, nil
	}
	q := `UPDATE settings SET value = value + 1 WHERE key = ? RETURNING value`
	if key == "tgen" {
		q = `INSERT INTO settings(key, value) VALUES (?, 1) ON CONFLICT(key) DO UPDATE SET value = value + 1 RETURNING value`
	}
	var v int64
	if err := t.tx.QueryRowContext(ctx, q, key).Scan(&v); err != nil {
		return 0, fmt.Errorf("bump %s: %w", key, err)
	}
	if t.bumped == nil {
		t.bumped = map[string]int64{}
	}
	t.bumped[key] = v
	return v, nil
}

// Settings is the settings table (spec §3.4).
type Settings struct {
	Instance  string
	Gen, RGen int64
	FetchedAt int64
	DedupDays int // 0 = no row = the built-in default
	// CGen is the category-membership generation (D136): a lane
	// of a category reopens when it moves. Every write that moves it also
	// moves Gen, so the state's ETag needs no part of its own.
	CGen int64
	// TGen is the tier generation (D189): every write that
	// changes an article's tier moves it, whatever the article's id, and a
	// lane shown under a relevance threshold reopens when it moves, since
	// its members change below its top. 0 while the store has no tgen row.
	// Every write that moves it also moves Gen, as CGen's do.
	TGen int64
	// Profile is the relevance profile (settings rprofile, D189), "" when absent.
	Profile string
}

// queryAll runs q and collects every row, scanned by scan, into a slice (nil
// for none). The rows are closed before it returns, so the caller's next
// statement on the transaction never runs beside an open cursor.
func queryAll[T any](ctx context.Context, tx *sql.Tx, scan func(*sql.Rows, *T) error, q string, args ...any) ([]T, error) {
	rows, err := tx.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	return collect(rows, scan)
}

// collect drains rows into a slice (nil for none), closing them before it
// returns.
func collect[T any](rows *sql.Rows, scan func(*sql.Rows, *T) error) ([]T, error) {
	defer rows.Close()
	var out []T
	for rows.Next() {
		var v T
		if err := scan(rows, &v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// execCount runs a write statement and returns how many rows it changed.
func (t *Tx) execCount(ctx context.Context, q string, args ...any) (int, error) {
	res, err := t.tx.ExecContext(ctx, q, args...)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// Settings reads the settings rows.
func (t *Tx) Settings(ctx context.Context) (Settings, error) {
	var st Settings
	type setting struct {
		key string
		v   any
	}
	kvs, err := queryAll(ctx, t.tx, func(r *sql.Rows, kv *setting) error { return r.Scan(&kv.key, &kv.v) },
		`SELECT key, value FROM settings WHERE key IN ('instance','gen','rgen','fetched_at','dd','cgen','tgen','rprofile')`)
	if err != nil {
		return st, err
	}
	for _, kv := range kvs {
		key, v := kv.key, kv.v
		if key == "instance" {
			st.Instance = fmt.Sprint(v)
			continue
		}
		if key == "rprofile" {
			if b, ok := settingText(v); ok {
				st.Profile = string(b)
			}
			continue
		}
		n, err := settingInt(v)
		if err != nil {
			return st, fmt.Errorf("settings %s: %w", key, err)
		}
		switch key {
		case "gen":
			st.Gen = n
		case "rgen":
			st.RGen = n
		case "fetched_at":
			st.FetchedAt = n
		case "dd":
			st.DedupDays = int(n)
		case "cgen":
			st.CGen = n
		case "tgen":
			st.TGen = n
		}
	}
	return st, nil
}

func settingInt(v any) (int64, error) {
	if x, ok := v.(int64); ok {
		return x, nil
	}
	if b, ok := settingText(v); ok {
		return strconv.ParseInt(string(b), 10, 64)
	}
	return 0, fmt.Errorf("unexpected value %v (%T)", v, v)
}

// settingText is a settings value's text; false for a value of another type.
func settingText(v any) ([]byte, bool) {
	switch x := v.(type) {
	case string:
		return []byte(x), true
	case []byte:
		return x, true
	}
	return nil, false
}

// settingRow is the settings value stored under key, if any.
func (t *Tx) settingRow(ctx context.Context, key string) (any, bool, error) {
	var v any
	err := t.tx.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	return v, err == nil, err
}

// setSetting upserts the settings row key.
func (t *Tx) setSetting(ctx context.Context, key string, v any) error {
	_, err := t.tx.ExecContext(ctx, `INSERT INTO settings(key, value) VALUES (?, ?)
  ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, v)
	return err
}

// seq is sqlite_sequence's value for table, -1 when it has no row.
func (t *Tx) seq(ctx context.Context, table string) (int64, error) {
	var v int64
	err := t.tx.QueryRowContext(ctx, `SELECT seq FROM sqlite_sequence WHERE name = ?`, table).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return -1, nil
	}
	return v, err
}

// LastID is the highest article id ever allocated (sqlite_sequence), -1 for a
// store that never had one.
func (t *Tx) LastID(ctx context.Context) (int64, error) { return t.seq(ctx, "articles") }

// nextID is the next id of table (decision D42): coalesce(seq, -1) + 1, so a
// fresh store's first feed and first article are 0, and an id is never
// reused (the AUTOINCREMENT sequence only grows on insert).
func (t *Tx) nextID(ctx context.Context, table string) (int64, error) {
	s, err := t.seq(ctx, table)
	return s + 1, err
}

// SetFetchedAt sets settings.fetched_at to exactly at (Append's own use, and
// a test fixture's).
func (t *Tx) SetFetchedAt(ctx context.Context, at int64) error {
	if err := t.mustWrite(); err != nil {
		return err
	}
	_, err := t.tx.ExecContext(ctx, `UPDATE settings SET value = ? WHERE key = 'fetched_at'`, at)
	return err
}

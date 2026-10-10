package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	"drr/sqlstore"
)

// The data dir's two file trees beside drr.db (spec §3.1).
const (
	packsDir  = "packs"
	assetsDir = "assets"
)

// Options configures Open.
type Options struct {
	// Mode is sqlstore's: Existing (the zero value) or Migrate (serve
	// startup, `store migrate`).
	Mode sqlstore.Mode
	// RotateSize is the pack rotation threshold; 0 means RotateSize. Tests
	// shrink it.
	RotateSize int64
	// FS is the crash seam; nil means the real filesystem.
	FS FS
}

// Store is an open data dir: drr.db, packs/ and assets/.
type Store struct {
	db       *sqlstore.DB
	dir      string
	instance string
	fs       FS
	packs    packWriter
	matchers matcherCache
}

// Open opens (creating when missing) the data dir: sqlstore.Open for drr.db,
// then settings.instance (read once: a swapped drr.db is fatal at the next
// write, spec §2.3), then packs/ and assets/ (0750).
func Open(ctx context.Context, dir string, opt Options) (*Store, error) {
	db, err := sqlstore.Open(ctx, dir, opt.Mode)
	if err != nil {
		return nil, err
	}
	instance, err := db.Instance(ctx)
	if err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("settings.instance: %w", err)
	}
	for _, sub := range []string{packsDir, assetsDir} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o750); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("data dir: %w", err)
		}
	}
	fsys := opt.FS
	if fsys == nil {
		fsys = osFS{}
	}
	rotate := opt.RotateSize
	if rotate <= 0 {
		rotate = RotateSize
	}
	return &Store{
		db:       db,
		dir:      dir,
		instance: instance,
		fs:       fsys,
		packs:    packWriter{fs: fsys, dir: filepath.Join(dir, packsDir), rotate: rotate},
	}, nil
}

// Close closes drr.db.
func (s *Store) Close() error { return s.db.Close() }

// Dir is the data dir.
func (s *Store) Dir() string { return s.dir }

// Instance is settings.instance as Open read it: the value every reader
// route's `i` parameter must equal (spec §4.4).
func (s *Store) Instance() string { return s.instance }

// ReadMember returns the raw gzip member at (pack, off, n): the bytes
// /api/article serves unchanged (step 3).
func (s *Store) ReadMember(pack, off, n int64) ([]byte, error) {
	return readMember(s.packs.dir, pack, off, n)
}

// readArticle reads and decodes the member at (pack, off, n): its article and
// its ISIZE.
func (s *Store) readArticle(pack, off, n int64) (ArticleData, int64, error) {
	m, err := s.ReadMember(pack, off, n)
	if err != nil {
		return ArticleData{}, 0, err
	}
	return decodeMember(m)
}

// Read runs fn in one read transaction. Mutators on its Tx return an error
// (and the read pool's query_only refuses anyway).
func (s *Store) Read(ctx context.Context, fn func(*Tx) error) error {
	return s.db.Read(ctx, func(tx *sql.Tx) error { return fn(&Tx{s: s, tx: tx}) })
}

// Write runs fn in one BEGIN IMMEDIATE transaction (sqlstore.Write) and, when
// fn succeeds, calls the FS gate as the last act before COMMIT: a gate error
// rolls everything back, exactly like a crash before COMMIT (design §2.1).
// Counters are bumped eagerly inside fn (Tx.bump), so nothing happens after it.
func (s *Store) Write(ctx context.Context, fn func(*Tx) error) error {
	return s.db.Write(ctx, func(tx *sql.Tx) error {
		if err := fn(&Tx{s: s, tx: tx, write: true}); err != nil {
			return err
		}
		return s.fs.Commit()
	})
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
	// transaction: only those can be over the flood cap (EvictSeen).
	stamped map[int]bool
	// zeroed is set when this transaction brought an asset_refs.n to 0.
	zeroed bool
	// facts are the members' ISIZE and asset keys collected before this
	// transaction began (UseExpiryFacts, D6's remedy); dropArticle reads
	// any member they do not cover.
	facts map[int64]memberFacts
}

func (t *Tx) mustWrite() error {
	if !t.write {
		return errReadOnly
	}
	return nil
}

// bump increments settings[key] (gen or rgen) once per transaction, eagerly,
// and returns the new value; later calls return the cached value. A rolled
// back transaction rolls the bump back with it.
func (t *Tx) bump(ctx context.Context, key string) (int64, error) {
	if v, ok := t.bumped[key]; ok {
		return v, nil
	}
	var v int64
	if err := t.tx.QueryRowContext(ctx, `UPDATE settings SET value = value + 1 WHERE key = ? RETURNING value`, key).Scan(&v); err != nil {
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
	Instance       string
	Gen, RGen      int64
	FetchedAt      int64
	Pack, PackSize int64
	DedupDays      int // 0 = no row = the built-in default
}

// queryAll runs q and collects every row, scanned by scan, into a slice (nil
// for none). The rows are closed before it returns, so the caller's next
// statement on the transaction never runs beside an open cursor.
func queryAll[T any](ctx context.Context, tx *sql.Tx, scan func(*sql.Rows, *T) error, q string, args ...any) ([]T, error) {
	rows, err := tx.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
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

// Settings reads the settings rows.
func (t *Tx) Settings(ctx context.Context) (Settings, error) {
	var st Settings
	rows, err := t.tx.QueryContext(ctx,
		`SELECT key, value FROM settings WHERE key IN ('instance','gen','rgen','fetched_at','pack','pack_size','dd')`)
	if err != nil {
		return st, err
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		var v any
		if err := rows.Scan(&key, &v); err != nil {
			return st, err
		}
		if key == "instance" {
			st.Instance = fmt.Sprint(v)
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
		case "pack":
			st.Pack = n
		case "pack_size":
			st.PackSize = n
		case "dd":
			st.DedupDays = int(n)
		}
	}
	return st, rows.Err()
}

func settingInt(v any) (int64, error) {
	switch x := v.(type) {
	case int64:
		return x, nil
	case string:
		return strconv.ParseInt(x, 10, 64)
	case []byte:
		return strconv.ParseInt(string(x), 10, 64)
	}
	return 0, fmt.Errorf("unexpected value %v (%T)", v, v)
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

// maxIDSQL doubles as SetSequence's table allowlist.
var maxIDSQL = map[string]string{
	"feeds":    `SELECT coalesce(max(id), -1) FROM feeds`,
	"articles": `SELECT coalesce(max(id), -1) FROM articles`,
}

// SetSequence sets table's sqlite_sequence value (the importer: articles =
// srr's total_art − 1). table is "feeds" or "articles". seq never lowers the
// current sequence — ids are never reused (D5, D42) — and is never below the
// table's highest id. −1 is therefore legal only on a table that has no
// sequence yet, and leaves it without one (D42: an empty srr store gets no
// articles row), so the next allocation is 0.
func (t *Tx) SetSequence(ctx context.Context, table string, seq int64) error {
	if err := t.mustWrite(); err != nil {
		return err
	}
	q, ok := maxIDSQL[table]
	if !ok {
		return fmt.Errorf("SetSequence: unknown table %q", table)
	}
	if seq < -1 {
		return fmt.Errorf("SetSequence(%s, %d): below -1", table, seq)
	}
	cur, err := t.seq(ctx, table)
	if err != nil {
		return err
	}
	if seq < cur {
		return fmt.Errorf("SetSequence(%s, %d): below the current sequence %d (ids are never reused)", table, seq, cur)
	}
	var maxID int64
	if err := t.tx.QueryRowContext(ctx, q).Scan(&maxID); err != nil {
		return err
	}
	if seq < maxID {
		return fmt.Errorf("SetSequence(%s, %d): below the table's highest id %d", table, seq, maxID)
	}
	switch {
	case seq == cur:
		return nil
	case cur == -1:
		_, err = t.tx.ExecContext(ctx, `INSERT INTO sqlite_sequence(name, seq) VALUES (?, ?)`, table, seq)
	default:
		_, err = t.tx.ExecContext(ctx, `UPDATE sqlite_sequence SET seq = ? WHERE name = ?`, seq, table)
	}
	return err
}

// SetFetchedAt sets settings.fetched_at to exactly at (Append's own use; the
// importer writes max(srr's root t, the manifest's fetched_at, the highest
// imported a), IMP-k, so D1's stamps stay monotone across the import).
func (t *Tx) SetFetchedAt(ctx context.Context, at int64) error {
	if err := t.mustWrite(); err != nil {
		return err
	}
	_, err := t.tx.ExecContext(ctx, `UPDATE settings SET value = ? WHERE key = 'fetched_at'`, at)
	return err
}

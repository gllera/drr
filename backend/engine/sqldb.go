package engine

// This file owns drr.db's connection layer (spec §2.3, §3.4; D74, the storage-collapse spec §2.1): opening it
// with the mandatory pragmas, the read pool and the single-connection write
// pool, the schema and its migrations (schema.go), and the preconditions every
// write transaction checks. It knows the DDL and nothing else about feeds or
// articles.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// FileName is the database file inside a data dir.
const FileName = "drr.db"

// SchemaVersion is the PRAGMA user_version this binary reads and writes: the
// last entry of migrations (TestSchemaVersionIsLatestMigration).
const SchemaVersion = 10

// ApplicationID is the PRAGMA application_id the baseline (createSchema)
// stamps on every drr.db ("drr\x00"). A SQLite file with tables but without
// it is not drr's, whatever its user_version says.
const ApplicationID = 0x64727200

var (
	// ErrBusy is SQLite's write lock — or this process's single write
	// connection — staying taken past its wait. It wraps os.ErrExist, the
	// contention signal serve maps to 409, MCP to "store busy" and the CLI to
	// exit code 3 (decision D7).
	ErrBusy = fmt.Errorf("store busy: %w", os.ErrExist)
	// ErrSchemaVersion: drr.db's user_version is not the one this binary
	// expects, and this process may not (or cannot) migrate it.
	ErrSchemaVersion = errors.New("drr.db schema version mismatch")
	// ErrReplaced: <data>/drr.db is no longer the file this process opened.
	ErrReplaced = errors.New("drr.db was replaced under this process")
	// ErrNotDrr: the file is a SQLite database drr did not create.
	ErrNotDrr = errors.New("not a drr database")
)

// Mode says what Open may do to an existing database's schema.
type Mode int

const (
	// Existing requires drr.db to exist and be at SchemaVersion: a missing
	// or empty drr.db is refused (fs.ErrNotExist, naming `drr store
	// migrate`), never created, so a mistyped -o cannot conjure an empty
	// store (D101).
	Existing Mode = iota
	// Migrate also applies pending migrations and brings articles_fts's
	// merge config to drr's values (D78, D100): `drr serve` startup and
	// `drr store migrate`. Migrate alone creates a missing drr.db (and its
	// dir): one of the three moments migrations run (spec §3.4).
	Migrate
)

// Seams, swapped by tests.
var (
	busyTimeoutMS  = 15000            // PRAGMA busy_timeout: the cross-process lock wait
	acquireTimeout = 30 * time.Second // wait for this process's one write connection
	onFatal        = func(err error) {
		slog.Error("drr.db changed under this process; exiting", "err", err)
		os.Exit(70)
	}
)

// SetTimeoutsForTest sets the busy_timeout and the write-connection
// acquisition deadline that Open gives the stores it opens AFTER this call
// (both are fixed per store at Open: busy_timeout is baked into the DSN), and
// returns a func restoring the previous values. Test-only (decision D49):
// tests outside this package use it to make lock contention answer in
// milliseconds instead of 15 s. Production code never calls it.
func SetTimeoutsForTest(busy, acquire time.Duration) (restore func()) {
	oldBusy, oldAcquire := busyTimeoutMS, acquireTimeout
	busyTimeoutMS, acquireTimeout = int(busy.Milliseconds()), acquire
	return func() { busyTimeoutMS, acquireTimeout = oldBusy, oldAcquire }
}

// sqlDB is an open drr.db.
type sqlDB struct {
	path     string
	read     *sql.DB
	write    *sql.DB
	dev, ino uint64
	acquire  time.Duration // acquireTimeout as of Open
}

// openDB opens the database in dir; only Mode Migrate creates dir and drr.db
// when missing.
func openDB(ctx context.Context, dir string, mode Mode) (*sqlDB, error) {
	// dir is spliced into a file: URI, where '?' and '#' end the path and
	// %HH is decoded: "x%41" would silently open (and create, and migrate)
	// "xA"'s drr.db instead.
	if strings.ContainsAny(dir, "?#%") {
		return nil, fmt.Errorf("data dir %q: '?', '#' and '%%' are not allowed in the path", dir)
	}
	path := filepath.Join(dir, FileName)
	if mode == Migrate {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return nil, fmt.Errorf("data dir: %w", err)
		}
	} else if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("no drr store in %s (check -o or DRR_STORE; `drr store migrate` creates one): %w", dir, err)
	}
	write, err := sql.Open("sqlite", dsn(path, "_txlock=immediate"))
	if err != nil {
		return nil, err
	}
	write.SetMaxOpenConns(1)
	write.SetMaxIdleConns(1)
	write.SetConnMaxLifetime(0)
	write.SetConnMaxIdleTime(0)
	d := &sqlDB{path: path, write: write, acquire: acquireTimeout}
	if err := d.open(ctx, mode); err != nil {
		_ = d.Close()
		return nil, err
	}
	return d, nil
}

func (d *sqlDB) open(ctx context.Context, mode Mode) error {
	if err := d.precheck(ctx, mode); err != nil {
		return err
	}
	if err := checkFTS5(ctx, d.write); err != nil {
		return err
	}
	st, err := inspect(ctx, d.write)
	if err != nil {
		return d.inspectError(err)
	}
	pending, err := d.admit(st, mode)
	if err != nil {
		return err
	}
	if pending {
		if err := d.migrate(ctx); err != nil {
			return err
		}
	}
	if d.dev, d.ino, err = statID(d.path); err != nil {
		return err
	}
	read, err := sql.Open("sqlite", dsn(d.path, "_pragma=query_only(1)"))
	if err != nil {
		return err
	}
	// Keep every open connection idle between bursts: database/sql's default
	// of 2 would close and reopen (pragmas, schema parse) the rest each time.
	read.SetMaxOpenConns(runtime.GOMAXPROCS(0))
	read.SetMaxIdleConns(runtime.GOMAXPROCS(0))
	d.read = read
	return nil
}

// precheck judges an existing drr.db through a read-only connection that
// carries no journal_mode pragma, before any pool connects: the pools' DSN
// switches the file to WAL at connect time, a persistent change a foreign or
// refused database must never receive (spec §3.4: a refused file is never
// migrated or overwritten). open re-judges the file through the write pool
// afterwards; this pass only keeps a refused file untouched.
func (d *sqlDB) precheck(ctx context.Context, mode Mode) error {
	if _, err := os.Stat(d.path); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	// On a cleanly closed drr.db (WAL mode, no -wal or -shm left) this
	// read-only probe creates both files and cannot remove them when it
	// closes. That is harmless: they are SQLite's own, empty, and the pools
	// that connect next use them.
	probe, err := sql.Open("sqlite", fmt.Sprintf("file:%s?mode=ro&_pragma=busy_timeout(%d)", d.path, busyTimeoutMS))
	if err != nil {
		return err
	}
	defer func() { _ = probe.Close() }()
	st, err := inspect(ctx, probe)
	if err != nil {
		return d.inspectError(err)
	}
	_, err = d.admit(st, mode)
	return err
}

// inspectError maps SQLite's "file is not a database" (a file that is not
// SQLite at all) to ErrNotDrr, and contention to ErrBusy.
func (d *sqlDB) inspectError(err error) error {
	var se *sqlite.Error
	if errors.As(err, &se) && se.Code()&0xff == sqlite3.SQLITE_NOTADB {
		return fmt.Errorf("%w: %s is not a SQLite database: %w", ErrNotDrr, d.path, err)
	}
	return mapBusy(err)
}

// admit decides what the database inspect described allows in mode: an error
// refuses it, pending says migrations must run. A fresh file (no schema at
// all) is drr's to create unless another application already claimed it, and
// only Mode Migrate creates one: in Mode Existing an empty drr.db is no store,
// refused as a missing one is (D101). A version below the baseline is
// refused in every mode, naming the tag whose binary migrates it (D100).
func (d *sqlDB) admit(st dbState, mode Mode) (pending bool, err error) {
	latest := latestVersion()
	v, fresh := st.version, st.fresh
	switch {
	case st.appID != ApplicationID && (st.appID != 0 || !fresh):
		return false, fmt.Errorf("%w: %s has application_id %#x, drr's is %#x", ErrNotDrr, d.path, st.appID, ApplicationID)
	case fresh && mode != Migrate:
		return false, fmt.Errorf("no drr store in %s, an empty file (check -o or DRR_STORE; `drr store migrate` creates one): %w", d.path, fs.ErrNotExist)
	case v > latest:
		return false, fmt.Errorf("%w: %s is at version %d, newer than this drr (%d)", ErrSchemaVersion, d.path, v, latest)
	case v == 0 && !fresh:
		return false, fmt.Errorf("%w: %s holds tables but no drr schema version", ErrNotDrr, d.path)
	case v > 0 && v < baselineVersion:
		return false, fmt.Errorf("%w: %s: schema %d predates this drr, which opens %d and later: open it with drr built from tag %s and run `drr store migrate`",
			ErrSchemaVersion, d.path, v, baselineVersion, chainTag)
	case v < latest && !fresh && mode != Migrate:
		return false, fmt.Errorf("%w: %s is at version %d, this drr needs %d — run `drr store migrate` or restart drr.service",
			ErrSchemaVersion, d.path, v, latest)
	}
	return v < latest, nil
}

// Path is the database file's path.
func (d *sqlDB) Path() string { return d.path }

// Close closes both pools.
func (d *sqlDB) Close() error {
	var errs []error
	if d.read != nil {
		errs = append(errs, d.read.Close())
	}
	if d.write != nil {
		errs = append(errs, d.write.Close())
	}
	return errors.Join(errs...)
}

// Read runs fn in one read transaction from the read pool. Read connections
// are query_only, so fn cannot write by mistake.
func (d *sqlDB) Read(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := d.read.BeginTx(ctx, nil)
	if err != nil {
		return mapBusy(err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// Write runs fn in one BEGIN IMMEDIATE transaction on the single write
// connection and commits it. Right after BEGIN it checks that drr.db is still
// at this binary's schema version and still the file this process opened
// (spec §2.3); a mismatch rolls back and calls onFatal (the process exits).
// Contention returns an error wrapping ErrBusy.
func (d *sqlDB) Write(ctx context.Context, fn func(*sql.Tx) error) error {
	conn, err := d.writeConn(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	tx, err := conn.BeginTx(ctx, nil) // _txlock=immediate: BEGIN IMMEDIATE
	if err != nil {
		return mapBusy(err)
	}
	finished := false
	defer func() {
		if !finished {
			_ = tx.Rollback()
		}
	}()
	if err := d.checkUnchanged(ctx, tx); err != nil {
		if errors.Is(err, ErrSchemaVersion) || errors.Is(err, ErrReplaced) {
			_ = tx.Rollback()
			finished = true
			onFatal(err)
		}
		return err
	}
	if err := fn(tx); err != nil {
		return mapBusy(err)
	}
	finished = true
	return mapBusy(tx.Commit())
}

// writeConn takes this process's one write connection, waiting at most
// d.acquire (acquireTimeout as of Open): database/sql's pool wait ignores
// busy_timeout, so without a deadline a queued request would wait on the
// request context alone. Either deadline expiring is contention (ErrBusy); a
// cancelled ctx passes through.
func (d *sqlDB) writeConn(ctx context.Context) (*sql.Conn, error) {
	actx, cancel := context.WithTimeout(ctx, d.acquire)
	defer cancel()
	conn, err := d.write.Conn(actx)
	if err == nil {
		return conn, nil
	}
	if ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
		return nil, fmt.Errorf("%w: this process's write connection stayed taken for %s", ErrBusy, d.acquire)
	}
	return nil, mapBusy(err)
}

func (d *sqlDB) checkUnchanged(ctx context.Context, tx *sql.Tx) error {
	var v int
	if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&v); err != nil {
		return err
	}
	if latest := latestVersion(); v != latest {
		return fmt.Errorf("%w: %s is now at version %d, this process runs %d", ErrSchemaVersion, d.path, v, latest)
	}
	dev, ino, err := statID(d.path)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrReplaced, err)
	}
	if dev != d.dev || ino != d.ino {
		return fmt.Errorf("%w: %s", ErrReplaced, d.path)
	}
	return nil
}

// mapBusy turns SQLite contention (BUSY, LOCKED) and a context deadline into
// an error wrapping ErrBusy; everything else passes through.
func mapBusy(err error) error {
	if err == nil || errors.Is(err, ErrBusy) {
		return err
	}
	if se, ok := errors.AsType[*sqlite.Error](err); ok {
		switch se.Code() & 0xff {
		case sqlite3.SQLITE_BUSY, sqlite3.SQLITE_LOCKED:
			return fmt.Errorf("%w: %w", ErrBusy, err)
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%w: %w", ErrBusy, err)
	}
	return err
}

func dsn(path string, extra ...string) string {
	params := []string{
		"_pragma=journal_mode(WAL)",
		fmt.Sprintf("_pragma=busy_timeout(%d)", busyTimeoutMS),
		"_pragma=synchronous(FULL)",
		"_pragma=foreign_keys(ON)",
		"_pragma=journal_size_limit(16777216)",
	}
	return "file:" + path + "?" + strings.Join(append(params, extra...), "&")
}

// ftsArgs is articles_fts's exact definition (spec §3.4).
const ftsArgs = "fts5(tf, content='', contentless_delete=1, detail=full, " +
	"tokenize='unicode61 remove_diacritics 0', prefix='3')"

// checkFTS5 creates (and drops) a temporary table with articles_fts's exact
// definition: a driver without FTS5, or a SQLite too old for
// contentless_delete, refuses to start rather than failing at the first search.
func checkFTS5(ctx context.Context, db *sql.DB) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.ExecContext(ctx, "CREATE VIRTUAL TABLE temp.drr_fts5_probe USING "+ftsArgs); err != nil {
		return fmt.Errorf("sqlite FTS5 with contentless_delete is unavailable: %w", err)
	}
	_, err = conn.ExecContext(ctx, "DROP TABLE temp.drr_fts5_probe")
	return err
}

// dbState is what inspect reads from a database before admit judges it.
type dbState struct {
	version int  // PRAGMA user_version
	appID   int  // PRAGMA application_id
	fresh   bool // no schema object at all
}

// inspect reads user_version, application_id and whether the database holds
// any schema yet, in ONE read transaction: as separate autocommit reads, a
// concurrent first Open's migration could commit between them and show
// version 0 beside a full schema, a false ErrNotDrr. ReadOnly makes modernc
// issue a plain deferred BEGIN even on the write pool, whose
// _txlock=immediate would otherwise take the write lock and make Open wait
// out another process's write.
func inspect(ctx context.Context, db *sql.DB) (st dbState, err error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return st, err
	}
	defer func() { _ = tx.Rollback() }()
	if err = tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&st.version); err != nil {
		return st, err
	}
	if err = tx.QueryRowContext(ctx, "PRAGMA application_id").Scan(&st.appID); err != nil {
		return st, err
	}
	var n int
	if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema").Scan(&n); err != nil {
		return st, err
	}
	st.fresh = n == 0
	return st, nil
}

func statID(path string) (dev, ino uint64, err error) {
	fi, err := os.Stat(path)
	if err != nil {
		return 0, 0, err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, fmt.Errorf("stat %s: no device/inode on this platform", path)
	}
	return widen(st.Dev), st.Ino, nil
}

// widen converts Stat_t.Dev (uint64 on linux, int32 on darwin) without a
// platform-specific file.
func widen[T ~int32 | ~uint64](v T) uint64 { return uint64(v) } //nolint:gosec // device ids are non-negative

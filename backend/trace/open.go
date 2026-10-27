package trace

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

//go:embed schema.sql
var schemaDDL string

// errRefused marks a file that is a database but not this binary's traces.db
// (another application id or version): the one reason, besides a damaged
// file (Corrupt), to set a file aside.
var errRefused = errors.New("not this binary's traces.db")

// errDamaged is a QuickCheck that found a fault; Corrupt reports it.
var errDamaged = errors.New("quick_check found traces.db damaged")

// Corrupt reports whether err says a traces.db is damaged: SQLite's
// SQLITE_CORRUPT or SQLITE_NOTADB (any extended code), wrapped or not, or a
// QuickCheck that found a fault. A write open sets such a file aside, and so
// does drr serve's writer when one of its statements meets the damage later
// (D176, recorder I1).
func Corrupt(err error) bool {
	if errors.Is(err, errDamaged) {
		return true
	}
	se, ok := errors.AsType[*sqlite.Error](err)
	if !ok {
		return false
	}
	switch se.Code() & 0xff {
	case sqlite3.SQLITE_NOTADB, sqlite3.SQLITE_CORRUPT:
		return true
	}
	return false
}

// QuickCheck runs PRAGMA quick_check(1) (D176, recorder I1): nil when
// SQLite finds the file sound, else an error Corrupt reports with the first
// fault, or the error that stopped the check. An open reads only the header
// and page 1, so a file damaged past them opens and fails later; this reads
// every page, which is why drr serve's writer runs it once, at its start and
// in its own goroutine.
func (s *Store) QuickCheck(ctx context.Context) error {
	var res string
	if err := s.db.QueryRowContext(ctx, "PRAGMA quick_check(1)").Scan(&res); err != nil {
		return err
	}
	if res != "ok" {
		return fmt.Errorf("%w: %s", errDamaged, res)
	}
	return nil
}

func dsn(path string, extra ...string) string {
	params := append([]string{
		"_pragma=busy_timeout(15000)",
		"_pragma=foreign_keys(ON)",
	}, extra...)
	return "file:" + path + "?" + strings.Join(params, "&")
}

// Open opens traces.db in dir. With write it creates a missing file and sets
// aside one that is a foreign or newer database or is not a database at all
// (see the package doc); any other failure is returned and the file is left
// alone. Without write a missing file is ErrNoTraces and nothing is created,
// moved or written.
func Open(ctx context.Context, dir string, write bool) (*Store, error) {
	return open(ctx, dir, write, true)
}

// OpenForKeep opens traces.db for writing as Open does, except that a file
// that is foreign, of another version or not a database is an error and is
// left exactly as it is: only `drr serve`'s writer starts a file over, never
// a keep request from the CLI or MCP.
func OpenForKeep(ctx context.Context, dir string) (*Store, error) {
	return open(ctx, dir, true, false)
}

func open(ctx context.Context, dir string, write, mayStartOver bool) (*Store, error) {
	if strings.ContainsAny(dir, "?#%") {
		return nil, fmt.Errorf("data dir %q: '?', '#' and '%%' are not allowed in the path", dir)
	}
	path := filepath.Join(dir, FileName)
	_, statErr := os.Stat(path)
	exists := statErr == nil
	if statErr != nil && !errors.Is(statErr, fs.ErrNotExist) {
		return nil, statErr
	}
	if !write {
		if !exists {
			return nil, fmt.Errorf("%w: %s", ErrNoTraces, dir)
		}
		if err := judge(ctx, path); err != nil {
			return nil, err
		}
		db, err := sql.Open("sqlite", dsn(path, "mode=ro", "_pragma=query_only(1)"))
		if err != nil {
			return nil, err
		}
		return &Store{db: db, path: path}, nil
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, fmt.Errorf("data dir: %w", err)
	}
	if exists {
		if err := judge(ctx, path); err != nil {
			if !mayStartOver || !setAsideWorthy(err) {
				return nil, err
			}
			if err := setAside(path, err); err != nil {
				return nil, err
			}
		}
	}
	// NORMAL: the file is disposable, a crash may lose the last commits.
	db, err := sql.Open("sqlite", dsn(path, "_txlock=immediate", "_pragma=journal_mode(WAL)",
		"_pragma=synchronous(NORMAL)", "_pragma=journal_size_limit(16777216)"))
	if err != nil {
		return nil, err
	}
	// One connection, as engine's write pool: writers in a process queue in Go.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)
	s := &Store{db: db, path: path, write: true}
	if err := s.ensureSchema(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// setAsideWorthy: only a refusal, or SQLite saying the file is not a
// database or is corrupt. Permissions, I/O errors, a lock and the like are
// not the file's fault and go back to the caller.
func setAsideWorthy(err error) bool {
	return errors.Is(err, errRefused) || Corrupt(err)
}

// state is what a file says about itself.
type state struct {
	appID, version int
	fresh          bool
}

type queryRower interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// inspect reads a file's identity: the one place the "fresh" rule lives (no
// schema, no application id, no version).
func inspect(ctx context.Context, q queryRower) (st state, err error) {
	if err = q.QueryRowContext(ctx, "PRAGMA user_version").Scan(&st.version); err != nil {
		return st, err
	}
	if err = q.QueryRowContext(ctx, "PRAGMA application_id").Scan(&st.appID); err != nil {
		return st, err
	}
	var n int
	if err = q.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema").Scan(&n); err != nil {
		return st, err
	}
	st.fresh = n == 0 && st.appID == 0 && st.version == 0
	return st, nil
}

// admit says why a described file is not ours to use, nil when it is.
func (st state) admit() error {
	switch {
	case st.fresh:
		return nil
	case st.appID != ApplicationID:
		return fmt.Errorf("%w: application_id %#x, not %#x", errRefused, st.appID, ApplicationID)
	case st.version != SchemaVersion:
		return fmt.Errorf("%w: schema version %d, this drr reads %d", errRefused, st.version, SchemaVersion)
	}
	return nil
}

// judge looks at an existing file through a read-only connection with no
// journal_mode pragma, so a file it refuses is left exactly as it was.
func judge(ctx context.Context, path string) error {
	probe, err := sql.Open("sqlite", dsn(path, "mode=ro"))
	if err != nil {
		return err
	}
	defer func() { _ = probe.Close() }()
	tx, err := probe.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	st, err := inspect(ctx, tx)
	if err != nil {
		return err
	}
	return st.admit()
}

// setAside renames the file, with its -wal and -shm, to traces.db.broken-<unix>
// so a fresh one can start. It WARNs once the main file has moved; when that
// rename fails it returns the error (a file that cannot move cannot be
// started over).
func setAside(path string, why error) error {
	suffix := ".broken-" + strconv.FormatInt(time.Now().Unix(), 10)
	if err := os.Rename(path, path+suffix); err != nil {
		return fmt.Errorf("traces.db is unusable (%w) and cannot be set aside: %w", why, err)
	}
	for _, sfx := range []string{"-wal", "-shm"} {
		if err := os.Rename(path+sfx, path+suffix+sfx); err != nil && !errors.Is(err, fs.ErrNotExist) {
			slog.Warn("traces.db: a side file could not be set aside", "file", path+sfx, "err", err)
		}
	}
	slog.Warn("traces.db set aside, starting a new one", "file", path, "moved_to", path+suffix, "why", why)
	return nil
}

// StartOver sets dir's traces.db aside as a write open sets aside a file it
// refuses (one WARN), and opens a fresh one for writing: drr serve's writer,
// for a file that Corrupt says turned out damaged once open (D176,
// recorder I1). The caller has closed its store on the file.
func StartOver(ctx context.Context, dir string, why error) (*Store, error) {
	if err := setAside(filepath.Join(dir, FileName), why); err != nil {
		return nil, err
	}
	return Open(ctx, dir, true)
}

// PruneBroken deletes every set-aside set in dir (traces.db.broken-<unix>
// with its -wal and -shm) but the newest, by its <unix>, so the copies that
// schema bumps, rollbacks across one and damaged files leave do not pile up
// in the data dir (D176, recorder M6). A name that is no such set is
// left alone. It returns the names it removed and the first error of a file
// it could not remove.
func PruneBroken(dir string) (removed []string, err error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	sets := map[uint64][]string{}
	var newest uint64
	for _, e := range ents {
		rest, ok := strings.CutPrefix(e.Name(), FileName+".broken-")
		if !ok || !e.Type().IsRegular() {
			continue
		}
		for _, sfx := range []string{"-wal", "-shm"} {
			if r, ok := strings.CutSuffix(rest, sfx); ok {
				rest = r
				break
			}
		}
		n, perr := strconv.ParseUint(rest, 10, 64) // digits only: no sign, no blank
		if perr != nil {
			continue
		}
		sets[n] = append(sets[n], e.Name())
		newest = max(newest, n)
	}
	for n, names := range sets {
		if n == newest {
			continue
		}
		for _, name := range names {
			if rerr := os.Remove(filepath.Join(dir, name)); rerr != nil && !errors.Is(rerr, fs.ErrNotExist) {
				if err == nil {
					err = rerr
				}
				continue
			}
			removed = append(removed, name)
		}
	}
	slices.Sort(removed)
	return removed, err
}

func (s *Store) ensureSchema(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	st, err := inspect(ctx, tx)
	if err != nil {
		return err
	}
	if err := st.admit(); err != nil {
		return fmt.Errorf("traces.db changed while opening: %w", err)
	}
	if !st.fresh {
		return nil
	}
	if _, err := tx.ExecContext(ctx, schemaDDL); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA application_id = %d", ApplicationID)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", SchemaVersion)); err != nil {
		return err
	}
	return tx.Commit()
}

// Close closes the file.
func (s *Store) Close() error { return s.db.Close() }

// Path is the file's path.
func (s *Store) Path() string { return s.path }

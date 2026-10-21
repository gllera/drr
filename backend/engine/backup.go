package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// This file is drr.db's two whole-file operations (D78): BackupTo, an online
// snapshot by VACUUM INTO, and Vacuum, SQLite's VACUUM. SQLite refuses both
// inside a transaction, so neither goes through sqlDB.Read or sqlDB.Write:
// each takes one connection and runs its statement in autocommit.

// BackupTo writes a consistent, compact copy of drr.db to dbPath and returns
// its size (D78). The copy is one snapshot of the database, taken while drr
// serves and fetches: every transaction committed before it began, none
// after, and never part of one. It is written without free pages, in
// rollback-journal mode (drr switches it back to WAL when it opens it).
//
// The copy is a new instance (D99): its settings.instance is drawn
// afresh before it is published. A restore hands out again the ids the store
// allocated after the snapshot, and the reader drops its cached articles and
// cards and its queued marks only when the instance changes (spec §4.4):
// under the old instance a reused id would be answered from those caches
// with another article, and a queued mark would land on that article.
//
// dbPath appears only complete, so no crash leaves a file there that looks
// like a backup: VACUUM INTO writes a temporary file in the same directory
// (.<name>.partial-<random>, claimed exclusively), which is fsynced — VACUUM
// INTO does not sync its output — then published (publish) and the
// directory fsynced. A crash leaves at most the temporary file (and its
// journal), under a name no restore reads. The publish is a hard link to
// dbPath, atomic and never replacing a file. Where the filesystem has no hard
// links (FAT, some network shares) it is a rename after a second check
// instead, which leaves a window of two system calls in which a file created
// at dbPath is replaced; a filesystem with hard links has no such window.
//
// An existing dbPath is refused with an error wrapping fs.ErrExist and left
// as it was: it is checked before any work, and the publish refuses one that
// appeared during the copy. On every error BackupTo removes what it wrote.
func (s *Store) BackupTo(ctx context.Context, dbPath string) (bytes int64, err error) {
	// VACUUM INTO resolves a relative name against the working directory, as
	// os does; an absolute one also keeps it from reading as a file: URI.
	path, err := filepath.Abs(dbPath)
	if err != nil {
		return 0, err
	}
	if err := refuseExisting(path); err != nil {
		return 0, fmt.Errorf("backup target: %w", err)
	}
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".partial-*")
	if err != nil {
		return 0, fmt.Errorf("backup target: %w", err)
	}
	tmp := f.Name()
	defer func() {
		_ = os.Remove(tmp) // gone already after a publish
		_ = os.Remove(tmp + "-journal")
	}()
	// CreateTemp makes it 0600; the data dir's files are group-readable.
	err = f.Chmod(0o640)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return 0, fmt.Errorf("backup target: %w", err)
	}
	if backupClaimed != nil {
		backupClaimed(tmp)
	}
	if err = s.db.vacuumInto(ctx, tmp); err != nil {
		return 0, fmt.Errorf("backup to %s: %w", path, err)
	}
	if err = rotateInstance(ctx, tmp); err != nil {
		return 0, fmt.Errorf("backup to %s: %w", path, err)
	}
	if bytes, err = syncFile(tmp); err != nil {
		return 0, err
	}
	published, err := publish(tmp, path)
	if published && err == nil {
		err = SyncDir(dir)
	}
	if err != nil {
		if published {
			_ = os.Remove(path)
		}
		return 0, fmt.Errorf("backup target: %w", err)
	}
	return bytes, nil
}

// Seams, swapped by tests: linkFile is the publish's hard link (a test makes
// it fail to reach the rename), and backupClaimed, nil in production, runs
// right after BackupTo claimed its temporary file, the known point a test
// acts at before the copy (a target made, a context cancelled).
var (
	linkFile      = os.Link
	backupClaimed func(tmp string)
)

// refuseExisting is an error wrapping fs.ErrExist when path exists, and
// Lstat's error when it cannot tell.
func refuseExisting(path string) error {
	switch _, err := os.Lstat(path); {
	case err == nil:
		return fmt.Errorf("%s: %w", path, fs.ErrExist)
	case !errors.Is(err, fs.ErrNotExist):
		return err
	}
	return nil
}

// publish puts the finished copy tmp at path without replacing a file there,
// and reports whether path is now the copy. It hard-links tmp to path, which
// refuses an existing path atomically (EEXIST: fs.ErrExist), then removes the
// temporary name. Where the filesystem has no hard links (FAT, some network
// shares: any link error but EEXIST), it checks path again and renames tmp
// to it: a file created at path between that check and the rename is
// replaced, a window of two system calls that a filesystem with hard links
// does not have.
func publish(tmp, path string) (published bool, err error) {
	err = linkFile(tmp, path)
	switch {
	case err == nil:
		// The copy is published; a stranded temporary name is the lesser evil,
		// so its removal failing is not this call's error (BackupTo would
		// otherwise remove the finished copy). The deferred cleanup retries it.
		_ = os.Remove(tmp)
		return true, nil
	case errors.Is(err, fs.ErrExist):
		return false, err
	}
	if err := refuseExisting(path); err != nil {
		return false, err
	}
	if err := os.Rename(tmp, path); err != nil {
		return false, err
	}
	return true, nil
}

// vacuumInto runs VACUUM INTO path in autocommit on the write connection.
// The read pool cannot run it: its query_only refuses VACUUM INTO with
// SQLITE_READONLY ("attempt to write a readonly database"; measured on this
// driver), since query_only forbids every write, the output file's included.
// On drr.db the statement takes a read transaction only, one WAL snapshot for
// the whole copy, so other processes' writers go on committing while it runs
// and none of their commits lands in the copy. In this process it holds the
// one write connection until the copy is done, so a writer here waits for it
// (acquireTimeout): the one caller is `drr store backup`, a process of its
// own.
func (d *sqlDB) vacuumInto(ctx context.Context, path string) error {
	conn, err := d.writeConn(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	_, err = conn.ExecContext(ctx, `VACUUM INTO ?`, path)
	return mapBusy(err)
}

// rotateInstance writes a new settings.instance into the finished copy at
// path, BackupTo's private temporary file, on one connection of its own
// opened mode=rw (never creating a file) and closed before it returns. The
// connection keeps SQLite's default rollback journal, so the copy stays out
// of WAL mode and the commit deletes its -journal; BackupTo fsyncs the file
// after. The path is percent-encoded into the file: URI, so a '?', '#' or
// '%' in it names this file and no other.
func rotateInstance(ctx context.Context, path string) error {
	instance, err := newInstance()
	if err != nil {
		return err
	}
	uri := (&url.URL{Scheme: "file", Path: filepath.ToSlash(path), RawQuery: "mode=rw"}).String()
	db, err := sql.Open("sqlite", uri)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	res, err := db.ExecContext(ctx, `UPDATE settings SET value = ? WHERE key = 'instance'`, instance)
	if err != nil {
		return fmt.Errorf("new instance: %w", err)
	}
	switch n, err := res.RowsAffected(); {
	case err != nil:
		return fmt.Errorf("new instance: %w", err)
	case n != 1:
		return fmt.Errorf("new instance: %d settings.instance rows updated, want 1", n)
	}
	return db.Close()
}

// syncFile fsyncs path and returns its size.
func syncFile(path string) (int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	err = f.Sync()
	fi, serr := f.Stat()
	if cerr := f.Close(); err == nil {
		err = errors.Join(serr, cerr)
	}
	if err != nil {
		return 0, fmt.Errorf("sync %s: %w", path, err)
	}
	return fi.Size(), nil
}

// SyncDir fsyncs a directory, so the entries made or removed in it are
// durable: BackupTo's publish, and the links `drr store backup --assets`
// makes.
func SyncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = d.Sync()
	if cerr := d.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("sync %s: %w", dir, err)
	}
	return nil
}

// ReferencedAssetKeys lists the asset keys the database at dbPath references
// (asset_refs with n > 0), sorted (D78): the files `drr store backup
// --assets` links beside a snapshot BackupTo wrote, read from the snapshot
// itself, so they are exactly the keys its articles name. It opens dbPath
// read-only (mode=ro) on one connection of its own, outside any pool, closed
// before it returns: a snapshot is a rollback-journal file nothing else has
// open, so the listing writes nothing and creates no file beside it.
func ReferencedAssetKeys(ctx context.Context, dbPath string) ([]string, error) {
	// As in openDB: '?', '#' and '%' would end or re-encode the URI's path.
	if strings.ContainsAny(dbPath, "?#%") {
		return nil, fmt.Errorf("snapshot %q: '?', '#' and '%%' are not allowed in the path", dbPath)
	}
	db, err := sql.Open("sqlite", "file:"+dbPath+"?mode=ro")
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	rows, err := db.QueryContext(ctx, `SELECT key FROM asset_refs WHERE n > 0 ORDER BY key`)
	if err != nil {
		return nil, fmt.Errorf("asset keys of %s: %w", dbPath, err)
	}
	defer rows.Close()
	var keys []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			return nil, err
		}
		keys = append(keys, k)
	}
	return keys, rows.Err()
}

// Vacuum runs SQLite's VACUUM on drr.db (D78): it rebuilds the file without
// its free pages (the pages a large deletion freed, which later inserts would
// otherwise reuse), then checkpoints the WAL, so the file on disk has shrunk
// when Vacuum returns. It holds the write lock for the whole rebuild — seconds
// per 100,000 articles — so other processes' writers wait (busy_timeout, then
// ErrBusy); readers keep reading their snapshots throughout (WAL). It needs
// about twice the file in free disk: SQLite builds the new copy in a temporary
// file, then writes it back through the WAL.
func (s *Store) Vacuum(ctx context.Context) error { return s.db.vacuum(ctx) }

func (d *sqlDB) vacuum(ctx context.Context) error {
	conn, err := d.writeConn(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	if err := d.checkConn(ctx, conn); err != nil {
		return err
	}
	// VACUUM needs a connection with no transaction open, which conn is.
	if _, err := conn.ExecContext(ctx, `VACUUM`); err != nil {
		return mapBusy(err)
	}
	// The rebuilt pages are in the WAL; the checkpoint copies them into
	// drr.db and truncates both files. TRUNCATE waits (busy_timeout) for the
	// readers still on a pre-VACUUM snapshot, then for none: a reader that
	// outlasts the wait leaves busy set and the shrink to a later
	// checkpoint. The VACUUM is committed, so a caller that goes away does
	// not cut this short (D50).
	var busy, frames, moved int
	if err := conn.QueryRowContext(context.WithoutCancel(ctx), `PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &frames, &moved); err != nil {
		return mapBusy(err)
	}
	if busy != 0 {
		slog.Warn("vacuum: a reader held an older snapshot past the busy timeout; drr.db shrinks at a later checkpoint",
			"wal_frames", frames, "checkpointed", moved)
	}
	return nil
}

// checkConn is Write's precondition check (spec §2.3) for a statement SQLite
// runs only outside a transaction: in a BEGIN IMMEDIATE on conn, rolled back
// at once, drr.db must still be at this binary's schema version and the file
// this process opened; a mismatch calls onFatal, as Write does.
func (d *sqlDB) checkConn(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, nil) // _txlock=immediate: BEGIN IMMEDIATE
	if err != nil {
		return mapBusy(err)
	}
	err = d.checkUnchanged(ctx, tx)
	_ = tx.Rollback()
	if errors.Is(err, ErrSchemaVersion) || errors.Is(err, ErrReplaced) {
		onFatal(err)
	}
	return mapBusy(err)
}

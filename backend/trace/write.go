package trace

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"

	"drr/internal/jsonx"
)

// staged is a blob compressed and hashed before BEGIN, so the write lock is
// never held over compression.
type staged struct {
	sha  string
	z    []byte
	size int
}

type blobSet struct{ blobs map[string]staged }

// add stages data (once per sha256 of its raw bytes) and returns the sha; a
// nil data is no blob (nil, so the column is NULL).
func (b *blobSet) add(data []byte, optional bool) (any, error) {
	if optional && data == nil {
		return nil, nil
	}
	sum := sha256.Sum256(data)
	sha := hex.EncodeToString(sum[:])
	if _, ok := b.blobs[sha]; ok {
		return sha, nil
	}
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(data); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	if b.blobs == nil {
		b.blobs = map[string]staged{}
	}
	b.blobs[sha] = staged{sha: sha, z: buf.Bytes(), size: len(data)}
	return sha, nil
}

func (b *blobSet) insert(ctx context.Context, tx *sql.Tx) error {
	for _, s := range b.blobs {
		if _, err := tx.ExecContext(ctx, "INSERT INTO blobs(sha, data, size) VALUES (?, ?, ?) ON CONFLICT DO NOTHING", s.sha, s.z, s.size); err != nil {
			return err
		}
	}
	return nil
}

func marshal(v any, empty string) (string, error) {
	b, err := jsonx.Marshal(v)
	if err != nil {
		return "", err
	}
	if string(b) == "null" {
		return empty, nil
	}
	return string(b), nil
}

type inputRow struct {
	kind, key, meta string
	blob, guid      any
}

func stageInput(bs *blobSet, in Input, guid any) (inputRow, error) {
	meta, err := marshal(in.Meta, "{}")
	if err != nil {
		return inputRow{}, err
	}
	blob, err := bs.add(in.Body, true)
	if err != nil {
		return inputRow{}, err
	}
	return inputRow{kind: in.Kind, key: in.Key, meta: meta, blob: blob, guid: guid}, nil
}

func (r inputRow) insert(ctx context.Context, tx *sql.Tx, fetch int64, seq int) error {
	_, err := tx.ExecContext(ctx, "INSERT INTO inputs(fetch, seq, kind, key, meta, blob, guid) VALUES (?,?,?,?,?,?,?)",
		fetch, seq, r.kind, r.key, r.meta, r.blob, r.guid)
	return err
}

type itemRow struct {
	rec          ItemRec
	item, report any
	notes        string
}

// Write stores a recording in one transaction and returns its fetch id.
func (s *Store) Write(ctx context.Context, r *Recording) (int64, error) {
	if !s.write {
		return 0, ErrReadOnly
	}
	pipe, err := marshal(r.Pipe, "[]")
	if err != nil {
		return 0, err
	}
	var bs blobSet
	inputs := make([]inputRow, len(r.Inputs))
	for i, in := range r.Inputs {
		var guid any
		if in.Kind == "reference" {
			guid = int64(in.GUID)
		}
		if inputs[i], err = stageInput(&bs, in, guid); err != nil {
			return 0, err
		}
	}
	items := make([]itemRow, len(r.Items))
	for i, it := range r.Items {
		row := itemRow{rec: it}
		if row.item, err = bs.add(it.Item, false); err != nil {
			return 0, err
		}
		if row.report, err = bs.add(it.Report, true); err != nil {
			return 0, err
		}
		if row.notes, err = marshal(it.Notes, "[]"); err != nil {
			return 0, err
		}
		items[i] = row
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := bs.insert(ctx, tx); err != nil {
		return 0, err
	}
	res, err := tx.ExecContext(ctx, "INSERT INTO fetches(feed, at, version, url, ingest, pipe, lang, summarize) VALUES (?,?,?,?,?,?,?,?)",
		r.Feed, r.At, r.Version, r.URL, r.Ingest, pipe, r.Lang, r.Summarize)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	for i, in := range inputs {
		if err := in.insert(ctx, tx, id, i); err != nil {
			return 0, err
		}
	}
	for _, it := range items {
		x := it.rec
		if _, err := tx.ExecContext(ctx, `INSERT INTO items(fetch, guid, article, title, link, item, notes, dropped, hash, why, until, coverage, report)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			id, int64(x.GUID), x.Article, x.Title, x.Link, it.item, it.notes, x.Dropped, x.Hash, x.Why, x.Until, x.Coverage, it.report); err != nil {
			return 0, err
		}
	}
	return id, tx.Commit()
}

// AddReference adds a reference page (kind reference, whatever in.Kind says)
// to a recorded item. A coverage or report given replaces the item's; one
// left nil keeps what is stored.
func (s *Store) AddReference(ctx context.Context, fetchID int64, guid uint32, in Input, coverage *float64, report []byte) error {
	if !s.write {
		return ErrReadOnly
	}
	in.Kind = "reference"
	var bs blobSet
	row, err := stageInput(&bs, in, int64(guid))
	if err != nil {
		return err
	}
	rep, err := bs.add(report, true)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var one int
	if err := tx.QueryRowContext(ctx, "SELECT 1 FROM items WHERE fetch = ? AND guid = ?", fetchID, int64(guid)).Scan(&one); errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: fetch %d item %d", ErrNotFound, fetchID, guid)
	} else if err != nil {
		return err
	}
	var seq int
	if err := tx.QueryRowContext(ctx, "SELECT COALESCE(MAX(seq), -1) + 1 FROM inputs WHERE fetch = ?", fetchID).Scan(&seq); err != nil {
		return err
	}
	if err := bs.insert(ctx, tx); err != nil {
		return err
	}
	if err := row.insert(ctx, tx, fetchID, seq); err != nil {
		return err
	}
	if coverage != nil || rep != nil {
		if _, err := tx.ExecContext(ctx, "UPDATE items SET coverage = COALESCE(?, coverage), report = COALESCE(?, report) WHERE fetch = ? AND guid = ?",
			coverage, rep, fetchID, int64(guid)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// pruneBlobsSQL deletes up to LIMIT blobs nothing references. The NOT EXISTS
// predicates repeat the partial indexes' (blob IS NOT NULL, report IS NOT
// NULL), so each lookup is an index search (TestPruneBlobsUsesIndexes).
const pruneBlobsSQL = `DELETE FROM blobs WHERE sha IN (SELECT sha FROM blobs b WHERE
	NOT EXISTS (SELECT 1 FROM inputs WHERE blob = b.sha AND blob IS NOT NULL) AND
	NOT EXISTS (SELECT 1 FROM items WHERE item = b.sha) AND
	NOT EXISTS (SELECT 1 FROM items WHERE report = b.sha AND report IS NOT NULL) LIMIT ?)`

// Prune deletes the items whose until has passed, then the fetches left with
// no item, then the blobs nothing references, each step batch rows per
// transaction until none is left (a slow disk never sees a long write lock).
// It returns the number of items deleted.
func (s *Store) Prune(ctx context.Context, now int64, batch int) (deleted int, err error) {
	if !s.write {
		return 0, ErrReadOnly
	}
	if batch <= 0 {
		batch = 500
	}
	steps := []struct {
		sql   string
		count bool
		args  []any
	}{
		{`DELETE FROM items WHERE rowid IN (SELECT rowid FROM items WHERE until < ? LIMIT ?)`, true, []any{now, batch}},
		{`DELETE FROM fetches WHERE id IN (SELECT id FROM fetches f WHERE NOT EXISTS (SELECT 1 FROM items i WHERE i.fetch = f.id) LIMIT ?)`, false, []any{batch}},
		{pruneBlobsSQL, false, []any{batch}},
	}
	for _, st := range steps {
		for {
			res, err := s.db.ExecContext(ctx, st.sql, st.args...)
			if err != nil {
				return deleted, err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return deleted, err
			}
			if st.count {
				deleted += int(n)
			}
			if n == 0 {
				break
			}
		}
	}
	return deleted, nil
}

// Keep asks for the next n items of a feed to be kept (replacing an earlier
// request); n must be positive.
func (s *Store) Keep(ctx context.Context, feed, n int) error {
	if !s.write {
		return ErrReadOnly
	}
	if n <= 0 {
		return fmt.Errorf("keep %d items: must be positive", n)
	}
	_, err := s.db.ExecContext(ctx, "INSERT INTO keeps(feed, n) VALUES (?, ?) ON CONFLICT(feed) DO UPDATE SET n = excluded.n", feed, n)
	return err
}

// TakeKeep spends one of a feed's kept-item requests and says whether there was one.
func (s *Store) TakeKeep(ctx context.Context, feed int) (bool, error) {
	if !s.write {
		return false, ErrReadOnly
	}
	res, err := s.db.ExecContext(ctx, "UPDATE keeps SET n = n - 1 WHERE feed = ? AND n > 0", feed)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// PendingKeeps is how many of a feed's next items are still to be kept: its
// keeps.n, 0 for a feed with no request.
func (s *Store) PendingKeeps(ctx context.Context, feed int) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, "SELECT n FROM keeps WHERE feed = ?", feed).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return n, err
}

// AddDropped adds n to the count of recordings dropped on a UTC day (a full
// queue, its byte budget, a capture that panicked).
func (s *Store) AddDropped(ctx context.Context, day string, n int64) error {
	if !s.write {
		return ErrReadOnly
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES ('dropped:' || ?, CAST(? AS TEXT))
		ON CONFLICT(key) DO UPDATE SET value = CAST(CAST(value AS INTEGER) + ? AS TEXT)`, day, n, n)
	return err
}

// CheckWritable takes and releases the write lock without changing anything:
// a read-only file or disk opens fine and fails only here.
func (s *Store) CheckWritable(ctx context.Context) error {
	if !s.write {
		return ErrReadOnly
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	// BEGIN IMMEDIATE alone succeeds on a read-only file; a statement that
	// matches no row still needs the write.
	_, err = tx.ExecContext(ctx, "DELETE FROM keeps WHERE 0")
	return err
}

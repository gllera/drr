package trace

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"strings"

	"drr/internal/jsonx"
	"drr/mod"
)

func inflate(data []byte) ([]byte, error) {
	if data == nil {
		return nil, nil
	}
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	defer func() { _ = zr.Close() }()
	return io.ReadAll(zr)
}

func scanNotes(s string) ([]mod.Note, error) {
	var notes []mod.Note
	if err := jsonx.Unmarshal([]byte(s), &notes); err != nil {
		return nil, err
	}
	return notes, nil
}

// CountSince counts a feed's items in fetches at or after since. An empty
// why counts every item, as ListQuery.Why does; otherwise only those kept for
// that reason (sample, note, keep).
func (s *Store) CountSince(ctx context.Context, feed int, since int64, why string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM items i JOIN fetches f ON f.id = i.fetch
		WHERE f.feed = ? AND f.at >= ? AND (? = '' OR i.why = ?)`, feed, since, why, why).Scan(&n)
	return n, err
}

// firstFetchSQL is FirstFetch's statement: fetches_feed_at answers MIN(at)
// for one feed with one index probe (TestFirstFetchUsesItsIndex).
const firstFetchSQL = "SELECT MIN(at) FROM fetches WHERE feed = ?"

// FirstFetch is the at of a feed's oldest fetch in the file, and false when
// the file holds none of the feed's: the start of what the file covers of
// that feed, which serve's sampling counts its days from (D176,
// recorder M5).
func (s *Store) FirstFetch(ctx context.Context, feed int) (at int64, ok bool, err error) {
	var v sql.Null[int64]
	if err := s.db.QueryRowContext(ctx, firstFetchSQL, feed).Scan(&v); err != nil {
		return 0, false, err
	}
	return v.V, v.Valid, nil
}

// List returns items newest first: by the fetch's at, then fetch id, both
// descending, then guid.
func (s *Store) List(ctx context.Context, q ListQuery) ([]ItemRow, error) {
	where := []string{"f.at >= ?"}
	args := []any{q.Since}
	if q.Until != 0 {
		where = append(where, "f.at < ?")
		args = append(args, q.Until)
	}
	if len(q.Feeds) > 0 {
		where = append(where, "f.feed IN ("+strings.TrimSuffix(strings.Repeat("?,", len(q.Feeds)), ",")+")")
		for _, f := range q.Feeds {
			args = append(args, f)
		}
	}
	if q.Why != "" {
		where = append(where, "i.why = ?")
		args = append(args, q.Why)
	}
	limit := q.Limit
	if limit <= 0 {
		limit = 200
	}
	args = append(args, limit)
	//nolint:gosec // where holds only fixed fragments; every value is a bound argument
	rows, err := s.db.QueryContext(ctx, `SELECT i.fetch, f.feed, f.at, i.guid, i.article, i.title, i.link, i.notes, i.dropped, i.why, i.until, i.coverage
		FROM items i JOIN fetches f ON f.id = i.fetch WHERE `+strings.Join(where, " AND ")+
		` ORDER BY f.at DESC, i.fetch DESC, i.guid LIMIT ?`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []ItemRow
	for rows.Next() {
		var r ItemRow
		var guid int64
		var art sql.NullInt64
		var cov sql.NullFloat64
		var notes string
		if err := rows.Scan(&r.FetchID, &r.Feed, &r.At, &guid, &art, &r.Title, &r.Link, &notes, &r.Dropped, &r.Why, &r.Until, &cov); err != nil {
			return nil, err
		}
		r.GUID = uint32(guid) //nolint:gosec // stored from a uint32
		if art.Valid {
			r.Article = &art.Int64
		}
		if cov.Valid {
			r.Coverage = &cov.Float64
		}
		if r.Notes, err = scanNotes(notes); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// FeedOf is the feed a fetch belongs to, without reading its recording;
// ErrNotFound for a fetch traces.db does not hold.
func (s *Store) FeedOf(ctx context.Context, fetchID int64) (int, error) {
	var feed int
	err := s.db.QueryRowContext(ctx, "SELECT feed FROM fetches WHERE id = ?", fetchID).Scan(&feed)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("%w: fetch %d", ErrNotFound, fetchID)
	}
	return feed, err
}

// Get returns a fetch's recording with its blobs inflated, read in one
// transaction so a prune cannot slip between its parts.
func (s *Store) Get(ctx context.Context, fetchID int64) (*Recording, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	r := &Recording{}
	var pipe string
	err = tx.QueryRowContext(ctx, "SELECT feed, at, version, url, ingest, pipe, lang, summarize FROM fetches WHERE id = ?", fetchID).
		Scan(&r.Feed, &r.At, &r.Version, &r.URL, &r.Ingest, &pipe, &r.Lang, &r.Summarize)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: fetch %d", ErrNotFound, fetchID)
	}
	if err != nil {
		return nil, err
	}
	if err := jsonx.Unmarshal([]byte(pipe), &r.Pipe); err != nil {
		return nil, err
	}
	if r.Inputs, err = getInputs(ctx, tx, fetchID); err != nil {
		return nil, err
	}
	if r.Items, err = getItems(ctx, tx, fetchID); err != nil {
		return nil, err
	}
	return r, nil
}

func getInputs(ctx context.Context, tx *sql.Tx, fetchID int64) ([]Input, error) {
	rows, err := tx.QueryContext(ctx, `SELECT i.kind, i.key, i.meta, i.guid, b.data FROM inputs i LEFT JOIN blobs b ON b.sha = i.blob
		WHERE i.fetch = ? ORDER BY i.seq`, fetchID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Input
	for rows.Next() {
		var x Input
		var meta string
		var guid sql.NullInt64
		var data []byte
		if err := rows.Scan(&x.Kind, &x.Key, &meta, &guid, &data); err != nil {
			return nil, err
		}
		if err := jsonx.Unmarshal([]byte(meta), &x.Meta); err != nil {
			return nil, err
		}
		if guid.Valid {
			x.GUID = uint32(guid.Int64) //nolint:gosec // stored from a uint32
		}
		if x.Body, err = inflate(data); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

func getItems(ctx context.Context, tx *sql.Tx, fetchID int64) ([]ItemRec, error) {
	rows, err := tx.QueryContext(ctx, `SELECT i.guid, i.article, i.title, i.link, ib.data, i.notes, i.stripped, i.dropped, i.hash, i.why, i.until, i.coverage, rb.data
		FROM items i JOIN blobs ib ON ib.sha = i.item LEFT JOIN blobs rb ON rb.sha = i.report WHERE i.fetch = ? ORDER BY i.guid`, fetchID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []ItemRec
	for rows.Next() {
		var x ItemRec
		var guid int64
		var art sql.NullInt64
		var cov sql.NullFloat64
		var notes, stripped string
		var item, report []byte
		if err := rows.Scan(&guid, &art, &x.Title, &x.Link, &item, &notes, &stripped, &x.Dropped, &x.Hash, &x.Why, &x.Until, &cov, &report); err != nil {
			return nil, err
		}
		x.GUID = uint32(guid) //nolint:gosec // stored from a uint32
		if art.Valid {
			x.Article = &art.Int64
		}
		if cov.Valid {
			x.Coverage = &cov.Float64
		}
		if x.Item, err = inflate(item); err != nil {
			return nil, err
		}
		if x.Report, err = inflate(report); err != nil {
			return nil, err
		}
		if x.Notes, err = scanNotes(notes); err != nil {
			return nil, err
		}
		if err := jsonx.Unmarshal([]byte(stripped), &x.Stripped); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// NotesSince returns the notes of a feed's items, newest first, for those
// that have any, in fetches at or after since, with the article each item
// stored (nil for none). CountSince with an empty why counts every item of
// the same fetches, noted or not. A row whose notes do not parse is skipped
// with one WARN for the call (D176): one bad row never blinds the doctor.
func (s *Store) NotesSince(ctx context.Context, feed int, since int64) ([]NoteRow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT i.article, i.notes FROM items i JOIN fetches f ON f.id = i.fetch
		WHERE f.feed = ? AND f.at >= ? AND i.notes <> '[]' ORDER BY f.at DESC, i.fetch DESC, i.guid`, feed, since)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []NoteRow
	var bad int
	var first error
	for rows.Next() {
		var art sql.NullInt64
		var raw string
		if err := rows.Scan(&art, &raw); err != nil {
			return nil, err
		}
		notes, err := scanNotes(raw)
		if err != nil {
			bad, first = bad+1, cmp.Or(first, err)
			continue
		}
		r := NoteRow{Notes: notes}
		if art.Valid {
			r.Article = &art.Int64
		}
		out = append(out, r)
	}
	warnBad("notes", feed, bad, first)
	return out, rows.Err()
}

// warnBad is the one WARN a read makes for the rows it skipped.
func warnBad(what string, feed, n int, first error) {
	if n > 0 {
		slog.Warn("traces.db: unreadable rows", "what", what, "feed", feed, "rows", n, "first", first)
	}
}

// StrippedSince returns what #strip removed from a feed's stored, undropped
// items in fetches at or after since, newest first, at most limit of them
// (D177: the check that reads them is quadratic in their count,
// doctor.StripDriftMaxSample). A row that does not parse is skipped with one
// WARN for the call.
func (s *Store) StrippedSince(ctx context.Context, feed int, since int64, limit int) ([]StripRow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT i.article, i.title, i.stripped FROM items i JOIN fetches f ON f.id = i.fetch
		WHERE f.feed = ? AND f.at >= ? AND i.article IS NOT NULL AND i.dropped = '' AND i.stripped <> '[]'
		ORDER BY f.at DESC, i.fetch DESC, i.guid LIMIT ?`, feed, since, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []StripRow
	var bad int
	var first error
	for rows.Next() {
		var r StripRow
		var raw string
		if err := rows.Scan(&r.Article, &r.Title, &raw); err != nil {
			return nil, err
		}
		if err := jsonx.Unmarshal([]byte(raw), &r.Stripped); err != nil {
			bad, first = bad+1, cmp.Or(first, err)
			continue
		}
		out = append(out, r)
	}
	warnBad("stripped", feed, bad, first)
	return out, rows.Err()
}

// CoverageSince returns the coverage reports of a feed's stored articles
// (items with a coverage and an article), newest first. A report blob that
// does not inflate gives its row with a nil Report and one WARN for the call.
func (s *Store) CoverageSince(ctx context.Context, feed int, since int64) ([]CoverageRow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT i.article, i.coverage, b.data FROM items i JOIN fetches f ON f.id = i.fetch
		LEFT JOIN blobs b ON b.sha = i.report
		WHERE f.feed = ? AND f.at >= ? AND i.coverage IS NOT NULL AND i.article IS NOT NULL
		ORDER BY f.at DESC, i.fetch DESC, i.guid`, feed, since)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []CoverageRow
	var bad int
	var first error
	for rows.Next() {
		var c CoverageRow
		var data []byte
		if err := rows.Scan(&c.Article, &c.Share, &data); err != nil {
			return nil, err
		}
		if c.Report, err = inflate(data); err != nil {
			bad, first = bad+1, cmp.Or(first, err)
			c.Report = nil
		}
		out = append(out, c)
	}
	warnBad("coverage report", feed, bad, first)
	return out, rows.Err()
}

// Stats describes the file.
func (s *Store) Stats(ctx context.Context) (Stats, error) {
	st := Stats{DroppedByDay: map[string]int64{}}
	err := s.db.QueryRowContext(ctx, `SELECT
		(SELECT page_count * page_size FROM pragma_page_count, pragma_page_size),
		(SELECT count(*) FROM fetches),
		(SELECT count(*) FROM items),
		(SELECT COALESCE(SUM(n), 0) FROM keeps),
		(SELECT COALESCE(MIN(at), 0) FROM fetches),
		(SELECT COALESCE(MAX(at), 0) FROM fetches)`).Scan(&st.Bytes, &st.Fetches, &st.Items, &st.Kept, &st.Oldest, &st.Newest)
	if err != nil {
		return st, err
	}
	rows, err := s.db.QueryContext(ctx, "SELECT substr(key, 9), value FROM meta WHERE key LIKE 'dropped:%'")
	if err != nil {
		return st, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var day, v string
		if err := rows.Scan(&day, &v); err != nil {
			return st, err
		}
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return st, fmt.Errorf("meta dropped:%s: %w", day, err)
		}
		st.DroppedByDay[day] = n
	}
	return st, rows.Err()
}

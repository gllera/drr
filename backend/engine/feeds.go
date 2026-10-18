package engine

import (
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// FeedConfig is a feed's operator-set half.
type FeedConfig struct {
	URL, Title, Tag string
	NoTitle         bool
	ExpireDays      int
	Recipe, Ingest  string
	Pipe, Secrets   []string
	DedupDays       int
	DedupTitle      bool
}

// FetchState is the fetch pipeline's per-feed state: the HTTP validators, the
// boundary GUIDs and the health vitals (srr inbox.go's eight guard fields).
type FetchState struct {
	ETag, LastModified string
	BG                 []uint32
	Watermark          int64
	FetchError         string
	LastOK             int64
	FailStreak         int
	LastNew            int64
}

// FeedRow is one feeds row plus its ★ Saved count.
type FeedRow struct {
	ID int
	FeedConfig
	FetchState
	ContentBytes, AssetBytes int64 // cb, ab
	Total, Unread, Saved     int   // the two counters and the derived ★ Saved count
	CreatedAt                int64
}

// NewFeed is an InsertFeed request.
type NewFeed struct {
	// ID nil allocates the next id; an explicit id (the importer) must exceed
	// the feeds sequence, so an id is never reused.
	ID *int
	FeedConfig
	// FetchState is written by the same INSERT (a seeded ETag, a migrated bg).
	FetchState
	CreatedAt int64
}

// FeedPatch names the columns an UpdateFeed writes: nil = not named. The
// UPDATE names exactly the non-nil fields whose value differs from the row
// (spec §3.4 rule (c)).
type FeedPatch struct {
	URL, Title, Tag, Recipe, Ingest, ETag, LastModified, FetchError *string
	NoTitle, DedupTitle                                             *bool
	ExpireDays, DedupDays, FailStreak                               *int
	Pipe, Secrets                                                   *[]string
	BG                                                              *[]uint32
	Watermark, LastOK, LastNew                                      *int64
}

// feedColumns is every feeds column feedSelect and feedRowSQL read, in
// scanFeed's order, up to the saved count (the last scanned column).
const feedColumns = `SELECT f.id, f.url, coalesce(f.title,''), coalesce(f.tag,''), coalesce(f.nt,0), coalesce(f.exp,0),
       coalesce(f.recipe,''), coalesce(f.ingest,''), f.pipe, f.secrets, coalesce(f.dd,0), coalesce(f.dt,0),
       coalesce(f.etag,''), coalesce(f.last_modified,''), f.bg, coalesce(f.wm,0), coalesce(f.ferr,''),
       coalesce(f.last_ok,0), coalesce(f.fail_streak,0), coalesce(f.last_new,0),
       f.cb, f.ab, f.total, f.unread, coalesce(f.created_at,0), `

// feedSelect reads every feeds column plus the ★ Saved count. INDEXED BY is
// required: without it SQLite picks articles_feed for the GROUP BY and scans
// the whole table (design §1.4: 801 ms at 1M rows; 0.27 ms with it).
const feedSelect = feedColumns + `coalesce(s.n,0)
FROM feeds f
LEFT JOIN (SELECT feed_id, count(*) AS n FROM articles INDEXED BY articles_saved
           WHERE saved IS NOT NULL GROUP BY feed_id) s ON s.feed_id = f.id`

// feedRowSQL is feedSQL without the saved-count join: the same columns from
// feeds f alone, a constant 0 for the count. The aggregate materialises over
// every saved article (one table page per saved row, since bodies live in the
// row), and a write session that never reads the count must not pay for it
// under the write lock.
const feedRowSQL = feedColumns + `0
FROM feeds f
WHERE f.id = ?`

const (
	feedsSQL = feedSelect + `
ORDER BY f.id`
	feedSQL = feedSelect + `
WHERE f.id = ?`
)

type rowScanner interface{ Scan(dest ...any) error }

func scanFeed(sc rowScanner) (FeedRow, error) {
	var (
		f              FeedRow
		nt, dt         int
		pipe, secrets  sql.NullString
		bg             []byte
		total, unread  int
		saved          int
		cb, ab, create int64
	)
	if err := sc.Scan(&f.ID, &f.URL, &f.Title, &f.Tag, &nt, &f.ExpireDays,
		&f.Recipe, &f.Ingest, &pipe, &secrets, &f.DedupDays, &dt,
		&f.ETag, &f.LastModified, &bg, &f.Watermark, &f.FetchError,
		&f.LastOK, &f.FailStreak, &f.LastNew,
		&cb, &ab, &total, &unread, &create, &saved); err != nil {
		return f, err
	}
	var err error
	f.NoTitle, f.DedupTitle = nt != 0, dt != 0
	if f.Pipe, err = decodeList(pipe); err != nil {
		return f, fmt.Errorf("feed %d pipe: %w", f.ID, err)
	}
	if f.Secrets, err = decodeList(secrets); err != nil {
		return f, fmt.Errorf("feed %d secrets: %w", f.ID, err)
	}
	if f.BG, err = decodeBG(bg); err != nil {
		return f, fmt.Errorf("feed %d bg: %w", f.ID, err)
	}
	f.ContentBytes, f.AssetBytes, f.CreatedAt = cb, ab, create
	f.Total, f.Unread, f.Saved = total, unread, saved
	return f, nil
}

// Feeds returns every feed, in id order.
func (t *Tx) Feeds(ctx context.Context) ([]FeedRow, error) {
	return queryAll(ctx, t.tx, func(r *sql.Rows, f *FeedRow) (err error) {
		*f, err = scanFeed(r)
		return err
	}, feedsSQL)
}

// Feed returns one feed; an unknown id wraps fs.ErrNotExist.
func (t *Tx) Feed(ctx context.Context, id int) (FeedRow, error) {
	return t.feedBy(ctx, feedSQL, id)
}

// feedBy reads the one feed row query selects for id.
func (t *Tx) feedBy(ctx context.Context, query string, id int) (FeedRow, error) {
	f, err := scanFeed(t.tx.QueryRowContext(ctx, query, id))
	if errors.Is(err, sql.ErrNoRows) {
		return f, fmt.Errorf("feed %d: %w", id, fs.ErrNotExist)
	}
	return f, err
}

// FeedRow is Feed without the ★ Saved count: Saved is always 0 and no caller
// may read it. It is for the write path (UpdateFeed's diff, the fetch
// session's guard read), which holds the write lock and uses every other
// column but never the count; display paths use Feed.
func (t *Tx) FeedRow(ctx context.Context, id int) (FeedRow, error) {
	return t.feedBy(ctx, feedRowSQL, id)
}

// FeedIDByURL returns the id of the feed holding url.
func (t *Tx) FeedIDByURL(ctx context.Context, url string) (int, bool, error) {
	var id int
	err := t.tx.QueryRowContext(ctx, `SELECT id FROM feeds WHERE url = ?`, url).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	return id, err == nil, err
}

// urlTakenError is decision D4's refusal: a plain validation error (400 /
// exit 1), never os.ErrExist (which means "store busy").
func urlTakenError(id int) error {
	return fmt.Errorf("a feed with this URL already exists (id %d)", id)
}

// mapURLConflict turns a UNIQUE violation on feeds.url — unreachable through
// InsertFeed/UpdateFeed, which check first in the same transaction — into the
// same D4 error, belt and braces.
func (t *Tx) mapURLConflict(ctx context.Context, err error, url string) error {
	var se *sqlite.Error
	if !errors.As(err, &se) || se.Code() != sqlite3.SQLITE_CONSTRAINT_UNIQUE || !strings.Contains(se.Error(), "feeds.url") {
		return err
	}
	if id, ok, qerr := t.FeedIDByURL(ctx, url); qerr == nil && ok {
		return urlTakenError(id)
	}
	return err
}

// InsertFeed inserts a feed, config and fetch state in one INSERT, and bumps
// gen. It refuses a URL another feed holds (D4) and an explicit id at or
// below the feeds sequence (ids are never reused).
func (t *Tx) InsertFeed(ctx context.Context, f NewFeed) (int, error) {
	if err := t.mustWrite(); err != nil {
		return 0, err
	}
	if f.URL == "" {
		return 0, errors.New("a feed needs a URL")
	}
	if id, ok, err := t.FeedIDByURL(ctx, f.URL); err != nil {
		return 0, err
	} else if ok {
		return 0, urlTakenError(id)
	}
	id, err := t.nextID(ctx, "feeds")
	if err != nil {
		return 0, err
	}
	if f.ID != nil {
		if int64(*f.ID) < id {
			return 0, fmt.Errorf("feed id %d is below the next free id %d: ids are never reused", *f.ID, id)
		}
		id = int64(*f.ID)
	}
	pipe, err := encodeList(f.Pipe)
	if err != nil {
		return 0, err
	}
	secrets, err := encodeList(f.Secrets)
	if err != nil {
		return 0, err
	}
	if _, err := t.tx.ExecContext(ctx, `INSERT INTO feeds(id, url, title, tag, nt, exp, recipe, ingest, pipe, secrets, dd, dt,
                  etag, last_modified, bg, wm, ferr, last_ok, fail_streak, last_new, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, f.URL, f.Title, f.Tag, boolInt(f.NoTitle), f.ExpireDays, f.Recipe, f.Ingest, pipe, secrets,
		f.DedupDays, boolInt(f.DedupTitle), f.ETag, f.LastModified, encodeBG(f.BG), f.Watermark,
		f.FetchError, f.LastOK, f.FailStreak, f.LastNew, f.CreatedAt); err != nil {
		return 0, t.mapURLConflict(ctx, err, f.URL)
	}
	if _, err := t.bump(ctx, "gen"); err != nil {
		return 0, err
	}
	return int(id), nil
}

// patchSet collects an UPDATE's SET list.
type patchSet struct {
	cols []string
	args []any
	gen  bool // a column the gen rule names (url, title, tag, nt, exp) changed
}

func (p *patchSet) add(col string, v any, gen bool) {
	p.cols = append(p.cols, col+" = ?")
	p.args = append(p.args, v)
	p.gen = p.gen || gen
}

func patchStr(p *patchSet, col string, v *string, cur string, gen bool) {
	if v != nil && *v != cur {
		p.add(col, *v, gen)
	}
}

func patchBool(p *patchSet, col string, v *bool, cur, gen bool) {
	if v != nil && *v != cur {
		p.add(col, boolInt(*v), gen)
	}
}

func patchInt[T int | int64](p *patchSet, col string, v *T, cur T, gen bool) {
	if v != nil && *v != cur {
		p.add(col, *v, gen)
	}
}

// UpdateFeed writes the patch's columns whose values differ from the row
// (read in this transaction): a column the caller did not name is never
// written, so a value a concurrent writer committed survives (rule (c)). It
// bumps gen iff url, title, tag, nt or exp changed. An unknown id wraps
// fs.ErrNotExist; a URL another feed holds is D4's error.
func (t *Tx) UpdateFeed(ctx context.Context, id int, p FeedPatch) error {
	if err := t.mustWrite(); err != nil {
		return err
	}
	row, err := t.FeedRow(ctx, id)
	if err != nil {
		return err
	}
	var ps patchSet
	patchStr(&ps, "url", p.URL, row.URL, true)
	patchStr(&ps, "title", p.Title, row.Title, true)
	patchStr(&ps, "tag", p.Tag, row.Tag, true)
	patchBool(&ps, "nt", p.NoTitle, row.NoTitle, true)
	patchInt(&ps, "exp", p.ExpireDays, row.ExpireDays, true)
	patchStr(&ps, "recipe", p.Recipe, row.Recipe, false)
	patchStr(&ps, "ingest", p.Ingest, row.Ingest, false)
	for _, l := range []struct {
		col string
		v   *[]string
		cur []string
	}{{"pipe", p.Pipe, row.Pipe}, {"secrets", p.Secrets, row.Secrets}} {
		if l.v != nil && !slices.Equal(*l.v, l.cur) {
			enc, err := encodeList(*l.v)
			if err != nil {
				return err
			}
			ps.add(l.col, enc, false)
		}
	}
	patchInt(&ps, "dd", p.DedupDays, row.DedupDays, false)
	patchBool(&ps, "dt", p.DedupTitle, row.DedupTitle, false)
	patchStr(&ps, "etag", p.ETag, row.ETag, false)
	patchStr(&ps, "last_modified", p.LastModified, row.LastModified, false)
	if p.BG != nil && !slices.Equal(*p.BG, row.BG) {
		ps.add("bg", encodeBG(*p.BG), false)
	}
	patchInt(&ps, "wm", p.Watermark, row.Watermark, false)
	patchStr(&ps, "ferr", p.FetchError, row.FetchError, false)
	patchInt(&ps, "last_ok", p.LastOK, row.LastOK, false)
	patchInt(&ps, "fail_streak", p.FailStreak, row.FailStreak, false)
	patchInt(&ps, "last_new", p.LastNew, row.LastNew, false)
	if len(ps.cols) == 0 {
		return nil
	}
	if p.URL != nil && *p.URL != row.URL {
		if *p.URL == "" {
			return errors.New("a feed needs a URL")
		}
		var other int
		err := t.tx.QueryRowContext(ctx, `SELECT id FROM feeds WHERE url = ? AND id <> ?`, *p.URL, id).Scan(&other)
		if err == nil {
			return urlTakenError(other)
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	//nolint:gosec // G202: the column names are this function's literals; every value is a bound parameter
	stmt := `UPDATE feeds SET ` + strings.Join(ps.cols, ", ") + ` WHERE id = ?`
	if _, err := t.tx.ExecContext(ctx, stmt, append(ps.args, id)...); err != nil {
		if p.URL != nil {
			return t.mapURLConflict(ctx, err, *p.URL)
		}
		return err
	}
	if ps.gen {
		if _, err := t.bump(ctx, "gen"); err != nil {
			return err
		}
	}
	return nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// encodeList stores a string list as a JSON array, NULL when empty.
func encodeList(l []string) (any, error) {
	if len(l) == 0 {
		return nil, nil
	}
	b, err := json.Marshal(l)
	if err != nil {
		return nil, err
	}
	return string(b), nil
}

func decodeList(s sql.NullString) ([]string, error) {
	if !s.Valid || s.String == "" {
		return nil, nil
	}
	var l []string
	if err := json.Unmarshal([]byte(s.String), &l); err != nil {
		return nil, err
	}
	if len(l) == 0 {
		return nil, nil
	}
	return l, nil
}

// encodeBG stores the boundary GUIDs as a little-endian u32 array, NULL when
// empty.
func encodeBG(bg []uint32) any {
	if len(bg) == 0 {
		return nil
	}
	b := make([]byte, 4*len(bg))
	for i, h := range bg {
		binary.LittleEndian.PutUint32(b[4*i:], h)
	}
	return b
}

func decodeBG(b []byte) ([]uint32, error) {
	if len(b) == 0 {
		return nil, nil
	}
	if len(b)%4 != 0 {
		return nil, fmt.Errorf("%d bytes is not a u32 array", len(b))
	}
	bg := make([]uint32, len(b)/4)
	for i := range bg {
		bg[i] = binary.LittleEndian.Uint32(b[4*i:])
	}
	return bg, nil
}

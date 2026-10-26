package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"drr/internal/jsonx"
)

// FeedConfig is a feed's operator-set half, the one declaration of the
// writable set (D107). It carries its JSON and YAML tags, as Recipe does,
// because the main package's feed shapes marshal it: the export document's
// feed is it, in this member order. It is two parts so the main package's
// feedView can embed both, every writable field with them, and print its
// read-only `error` between them, right after the source that error is about.
type FeedConfig struct {
	FeedSource  `yaml:",inline"`
	FeedOptions `yaml:",inline"`
}

// FeedSource is a feed's name and the URL it is fetched from.
type FeedSource struct {
	Title string `json:"title" yaml:"title"`
	URL   string `json:"url" yaml:"url"`
}

// FeedOptions is a feed's tag, its recipe and the per-feed overrides of it,
// and its retention and dedup knobs.
type FeedOptions struct {
	Tag    string   `json:"tag,omitempty" yaml:"tag,omitempty"`
	Recipe string   `json:"recipe,omitempty" yaml:"recipe,omitempty"`
	Ingest string   `json:"ingest,omitempty" yaml:"ingest,omitempty"`
	Pipe   []string `json:"pipe,omitempty" yaml:"pipe,omitempty"`
	// Secrets is the feed-level secret-scope grant override (drr.yaml scopes
	// whose vars reach the feed's external commands); empty inherits the recipe's.
	Secrets    []string `json:"secrets,omitempty" yaml:"secrets,omitempty"`
	NoTitle    bool     `json:"no_title,omitzero" yaml:"no_title,omitempty"`
	ExpireDays int      `json:"expire_days,omitzero" yaml:"expire_days,omitempty"`
	// DedupDays / DedupTitle are the per-feed seen-pool overrides (0 inherits
	// the store default; -1 disables; DedupTitle adds the folded-title axis).
	DedupDays  int  `json:"dedup_days,omitzero" yaml:"dedup_days,omitempty"`
	DedupTitle bool `json:"dedup_title,omitzero" yaml:"dedup_title,omitempty"`
	// CheckMinutes is the least gap, in minutes, between the fetch loop's
	// checks of this feed (0 = drr decides; D135).
	CheckMinutes int `json:"check_minutes,omitzero" yaml:"check_minutes,omitempty"`
	// Summarize asks the fetch pipeline to write a summary for each new
	// article of this feed (D156).
	Summarize bool `json:"summarize,omitzero" yaml:"summarize,omitempty"`
}

// FetchState is the fetch pipeline's per-feed state: the HTTP validators, the
// health vitals (srr inbox.go's guard fields, less the boundary GUIDs: the
// dedup window is a bit on the seen rows since D92, not fetch state). It is
// comparable: the main package's stale-fetch guard compares two with ==.
type FetchState struct {
	// ETag / LastModified are the HTTP conditional-fetch validators. A lagging
	// validator only costs a redundant full fetch (dedup then suppresses).
	ETag, LastModified string
	// Watermark is the max published unix-second ever seen across fetches.
	Watermark  int64
	FetchError string
	// LastOK is the unix-second of the last successful fetch (including 304
	// Not-Modified). Zero when the feed has never been fetched successfully.
	LastOK int64
	// FailStreak is the number of consecutive fetch failures. Reset to 0 on any
	// success (including 304 Not-Modified). Incremented on each failure.
	FailStreak int
	// LastNew is the unix-second of the last fetch that ingested ≥1 new article.
	// Not updated on 304 or on a 200 with zero new items.
	LastNew int64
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
	// ID nil allocates the next id; an explicit id (a test fixture's) must
	// exceed the feeds sequence, so an id is never reused.
	ID *int
	FeedConfig
	// FetchState is written by the same INSERT (a seeded ETag).
	FetchState
	CreatedAt int64
}

// FeedPatch names the columns an UpdateFeed writes: nil = not named. The
// UPDATE names exactly the non-nil fields whose value differs from the row
// (spec §3.4 rule (c)).
type FeedPatch struct {
	URL, Title, Tag, Recipe, Ingest, ETag, LastModified, FetchError *string
	NoTitle, DedupTitle, Summarize                                  *bool
	ExpireDays, DedupDays, CheckMinutes, FailStreak                 *int
	Pipe, Secrets                                                   *[]string
	Watermark, LastOK, LastNew                                      *int64
}

// feedColumns is every feeds column feedSelect and feedRowSQL read, in
// scanFeed's order, up to the saved count (the last scanned column).
const feedColumns = `SELECT f.id, f.url, coalesce(f.title,''), coalesce(f.tag,''), coalesce(f.nt,0), coalesce(f.exp,0),
       coalesce(f.recipe,''), coalesce(f.ingest,''), f.pipe, f.secrets, coalesce(f.dd,0), coalesce(f.dt,0), coalesce(f.cm,0), coalesce(f.sm,0),
       coalesce(f.etag,''), coalesce(f.last_modified,''), coalesce(f.wm,0), coalesce(f.ferr,''),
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
		nt, dt, sm     int
		pipe, secrets  sql.NullString
		total, unread  int
		saved          int
		cb, ab, create int64
	)
	if err := sc.Scan(&f.ID, &f.URL, &f.Title, &f.Tag, &nt, &f.ExpireDays,
		&f.Recipe, &f.Ingest, &pipe, &secrets, &f.DedupDays, &dt, &f.CheckMinutes, &sm,
		&f.ETag, &f.LastModified, &f.Watermark, &f.FetchError,
		&f.LastOK, &f.FailStreak, &f.LastNew,
		&cb, &ab, &total, &unread, &create, &saved); err != nil {
		return f, err
	}
	var err error
	f.NoTitle, f.DedupTitle, f.Summarize = nt != 0, dt != 0, sm != 0
	if f.Pipe, err = decodeList(pipe); err != nil {
		return f, fmt.Errorf("feed %d pipe: %w", f.ID, err)
	}
	if f.Secrets, err = decodeList(secrets); err != nil {
		return f, fmt.Errorf("feed %d secrets: %w", f.ID, err)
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

// fetchedSinceSQL is the feed card's past-week count (D169): a range
// of articles_feed_fetched, index only.
const fetchedSinceSQL = `SELECT count(*) FROM articles WHERE feed_id = ? AND fetched_at > ?`

// FetchedSince is how many of feed's stored articles were fetched after
// since, strictly. A read.
func (t *Tx) FetchedSince(ctx context.Context, feed int, since int64) (int, error) {
	var n int
	if err := t.tx.QueryRowContext(ctx, fetchedSinceSQL, feed, since).Scan(&n); err != nil {
		return 0, fmt.Errorf("feed %d fetched since %d: %w", feed, since, err)
	}
	return n, nil
}

// feedTitlesSinceSQL reads no body: id, title and fetch time only.
const feedTitlesSinceSQL = `SELECT id, coalesce(title, ''), fetched_at FROM articles WHERE feed_id = ? AND fetched_at > ? ORDER BY id`

// TitleRow is one stored article's id, title and fetch time.
type TitleRow struct {
	ID        int64
	Title     string
	FetchedAt int64
}

// FeedTitlesSince returns feed's articles fetched after since, strictly, by
// id, with no body read (D173: the duplicate-title check). A read.
func (t *Tx) FeedTitlesSince(ctx context.Context, feed int, since int64) ([]TitleRow, error) {
	rows, err := t.tx.QueryContext(ctx, feedTitlesSinceSQL, feed, since)
	if err != nil {
		return nil, fmt.Errorf("feed %d titles since %d: %w", feed, since, err)
	}
	defer rows.Close()
	var out []TitleRow
	for rows.Next() {
		var r TitleRow
		if err := rows.Scan(&r.ID, &r.Title, &r.FetchedAt); err != nil {
			return nil, fmt.Errorf("feed %d titles since %d: %w", feed, since, err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("feed %d titles since %d: %w", feed, since, err)
	}
	return out, nil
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
	if _, err := t.tx.ExecContext(ctx, `INSERT INTO feeds(id, url, title, tag, nt, exp, recipe, ingest, pipe, secrets, dd, dt, cm, sm,
                  etag, last_modified, wm, ferr, last_ok, fail_streak, last_new, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, f.URL, f.Title, f.Tag, boolInt(f.NoTitle), f.ExpireDays, f.Recipe, f.Ingest, pipe, secrets,
		f.DedupDays, boolInt(f.DedupTitle), f.CheckMinutes, boolInt(f.Summarize), f.ETag, f.LastModified, f.Watermark,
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

// set adds col when the patch names it (v non-nil) with a value that differs
// from the row's cur.
func (p *patchSet) set[T string | int | int64](col string, v *T, cur T, gen bool) {
	if v != nil && *v != cur {
		p.add(col, *v, gen)
	}
}

// setBool is set for a bool column, stored as 0/1.
func (p *patchSet) setBool(col string, v *bool, cur, gen bool) {
	if v != nil && *v != cur {
		p.add(col, boolInt(*v), gen)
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
	ps.set("url", p.URL, row.URL, true)
	ps.set("title", p.Title, row.Title, true)
	ps.set("tag", p.Tag, row.Tag, true)
	ps.setBool("nt", p.NoTitle, row.NoTitle, true)
	ps.set("exp", p.ExpireDays, row.ExpireDays, true)
	ps.set("recipe", p.Recipe, row.Recipe, false)
	ps.set("ingest", p.Ingest, row.Ingest, false)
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
	ps.set("dd", p.DedupDays, row.DedupDays, false)
	ps.setBool("dt", p.DedupTitle, row.DedupTitle, false)
	ps.set("cm", p.CheckMinutes, row.CheckMinutes, false)
	ps.setBool("sm", p.Summarize, row.Summarize, false)
	ps.set("etag", p.ETag, row.ETag, false)
	ps.set("last_modified", p.LastModified, row.LastModified, false)
	ps.set("wm", p.Watermark, row.Watermark, false)
	ps.set("ferr", p.FetchError, row.FetchError, false)
	ps.set("last_ok", p.LastOK, row.LastOK, false)
	ps.set("fail_streak", p.FailStreak, row.FailStreak, false)
	ps.set("last_new", p.LastNew, row.LastNew, false)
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
	if p.Tag != nil && *p.Tag != row.Tag {
		// The feed may now be claimed nowhere: the next round releases its
		// articles' hits (D138). It deletes only unclaimed articles'
		// hits, so marking it when the feed is still claimed is safe; no ctv
		// moves, so a tag change into a claim waits for the next tree edit.
		if err := t.markRelease(ctx); err != nil {
			return err
		}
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
	b, err := jsonx.Marshal(l)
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
	if err := jsonx.Unmarshal([]byte(s.String), &l); err != nil {
		return nil, err
	}
	if len(l) == 0 {
		return nil, nil
	}
	return l, nil
}

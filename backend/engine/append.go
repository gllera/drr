package engine

import (
	"compress/gzip"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"slices"
)

// NewArticle is one row for InsertArticles.
type NewArticle struct {
	// ID is the article id: strictly ascending within a call, the first above
	// LastID (ids are never reused).
	ID int64
	// Prep is the article; the row's feed_id, fetched_at, … are
	// Prep.Article's, and its tier is Prep.Tier (D189).
	Prep *Prepared
	// Read is the row's and its hits' read flag (fetch: false; a test
	// fixture's imported shape: true).
	Read bool
}

// feedDelta and ruleDelta aggregate one call's counter changes, applied with
// one relative UPDATE per feed, rule or category (spec §3.4 rule (a)); a
// category's is a ruleDelta keyed by its id, the sentinel NoCategory included
// (D136). ut is unread by tier bucket (D189): every unread move
// goes through addUnread, so ut always sums to unread.
type feedDelta struct {
	total, unread, cb, ab int64
	ut                    Buckets
}

type ruleDelta struct {
	total, unread int64
	ut            Buckets
}

// addUnread moves n unread articles of tier t: unread and t's bucket.
func (f *feedDelta) addUnread(n int64, t *int) {
	f.unread += n
	f.ut[TierBucket(t)] += n
}

// addUnread moves n unread hits of articles of tier t: unread and t's bucket.
func (r *ruleDelta) addUnread(n int64, t *int) {
	r.unread += n
	r.ut[TierBucket(t)] += n
}

type deltas struct {
	feeds map[int]*feedDelta
	rules map[string]*ruleDelta
	cats  map[int64]*ruleDelta
}

func newDeltas() *deltas {
	return &deltas{feeds: map[int]*feedDelta{}, rules: map[string]*ruleDelta{}, cats: map[int64]*ruleDelta{}}
}

func (d *deltas) feed(id int) *feedDelta {
	f := d.feeds[id]
	if f == nil {
		f = &feedDelta{}
		d.feeds[id] = f
	}
	return f
}

func (d *deltas) rule(name string) *ruleDelta {
	r := d.rules[name]
	if r == nil {
		r = &ruleDelta{}
		d.rules[name] = r
	}
	return r
}

func (d *deltas) cat(id int64) *ruleDelta {
	c := d.cats[id]
	if c == nil {
		c = &ruleDelta{}
		d.cats[id] = c
	}
	return c
}

// catsMoved reports whether any category counter has a non-zero delta.
func (d *deltas) catsMoved() bool {
	for _, c := range d.cats {
		if *c != (ruleDelta{}) {
			return true
		}
	}
	return false
}

// apply writes the deltas, feeds by id, rules by name and categories by id.
// An UPDATE of a feed that no longer exists is a no-op (an ab release to a
// deleted owner), as is one of a category row already deleted.
func (d *deltas) apply(ctx context.Context, tx *sql.Tx) error {
	for _, id := range slices.Sorted(maps.Keys(d.feeds)) {
		f := d.feeds[id]
		if *f == (feedDelta{}) {
			continue
		}
		args := append([]any{f.total, f.unread, f.cb, f.ab}, f.ut.args()...)
		if _, err := tx.ExecContext(ctx, `UPDATE feeds SET total = total + ?, unread = unread + ?, cb = cb + ?, ab = ab + ?, `+utMoves+` WHERE id = ?`,
			append(args, id)...); err != nil {
			return err
		}
	}
	for _, name := range slices.Sorted(maps.Keys(d.rules)) {
		r := d.rules[name]
		if *r == (ruleDelta{}) {
			continue
		}
		args := append([]any{r.total, r.unread}, r.ut.args()...)
		if _, err := tx.ExecContext(ctx, `UPDATE watch_rules SET total = total + ?, unread = unread + ?, `+utMoves+` WHERE name = ?`,
			append(args, name)...); err != nil {
			return err
		}
	}
	for _, id := range slices.Sorted(maps.Keys(d.cats)) {
		c := d.cats[id]
		if *c == (ruleDelta{}) {
			continue
		}
		args := append([]any{c.total, c.unread}, c.ut.args()...)
		if _, err := tx.ExecContext(ctx, `UPDATE categories SET total = total + ?, unread = unread + ?, `+utMoves+` WHERE id = ?`,
			append(args, id)...); err != nil {
			return err
		}
	}
	return nil
}

// InsertArticles is the low insert layer under Append, which the test
// fixtures and the perf stores also call with ids of their own (design
// §1.7): per article the row with its isize, then its bodies row (the
// member; D74, D77: the next statement of the same transaction, so no failure
// or crash can keep one without the other), its FTS entry (the folded title,
// empty included), its watch hits (for each rule live in this transaction: the
// Prep's pre-match verdict when it holds one for that rule's name and spec,
// else a match now, D77), and per Prep.Keys entry its article_assets row and
// asset reference; then the relative counter updates and the gen bump.
// sizes holds the stat'd size of each key the caller's stat gate saw
// (StatAssets); a key absent from it was not stat'd. A decrease of
// fetched_at along ids is tolerated (the production store's imported rows
// have some, spec §6); ids are not.
func (t *Tx) InsertArticles(ctx context.Context, arts []NewArticle, sizes map[string]int64) error {
	if err := t.mustWrite(); err != nil {
		return err
	}
	if len(arts) == 0 {
		return nil
	}
	prev, err := t.LastID(ctx)
	if err != nil {
		return err
	}
	for _, a := range arts {
		if a.Prep == nil {
			return fmt.Errorf("article %d: no prepared member", a.ID)
		}
		if a.ID <= prev {
			return fmt.Errorf("article id %d is not above %d: ids ascend and are never reused", a.ID, prev)
		}
		if !validTier(a.Prep.Tier) {
			return fmt.Errorf("article %d: tier %d is not 0..3", a.ID, *a.Prep.Tier)
		}
		prev = a.ID
	}
	rules, err := t.watchMatchers(ctx)
	if err != nil {
		return err
	}
	// One statement per row shape, compiled once for the whole batch: the
	// driver has no statement cache, so ExecContext would compile each one
	// per article.
	insArticle, err := t.tx.PrepareContext(ctx, `INSERT INTO articles(id, feed_id, fetched_at, published, title, lang, isize, read, tier)
VALUES (?, ?, ?, nullif(?, 0), ?, nullif(?, ''), ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer insArticle.Close()
	insBody, err := t.tx.PrepareContext(ctx, `INSERT INTO bodies(id, body) VALUES (?, ?)`)
	if err != nil {
		return err
	}
	defer insBody.Close()
	insAsset, err := t.tx.PrepareContext(ctx, `INSERT INTO article_assets(article_id, key) VALUES (?, ?)`)
	if err != nil {
		return err
	}
	defer insAsset.Close()
	insFTS, err := t.tx.PrepareContext(ctx, `INSERT INTO articles_fts(rowid, tf) VALUES (?, ?)`)
	if err != nil {
		return err
	}
	defer insFTS.Close()
	// A hit carries its article's read flag and tier (D203).
	insHit, err := t.tx.PrepareContext(ctx, `INSERT INTO watch_hits(article_id, rule, read, tier) VALUES (?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer insHit.Close()
	d := newDeltas()
	for _, a := range arts {
		ad := a.Prep.Article
		if _, err := insArticle.ExecContext(ctx, a.ID, ad.FeedID, ad.FetchedAt, ad.Published, ad.Title, ad.Lang,
			a.Prep.ISize, boolInt(a.Read), a.Prep.Tier); err != nil {
			return fmt.Errorf("article %d (feed %d): %w", a.ID, ad.FeedID, err)
		}
		if _, err := insBody.ExecContext(ctx, a.ID, a.Prep.Member); err != nil {
			return fmt.Errorf("article %d (feed %d): body: %w", a.ID, ad.FeedID, err)
		}
		if _, err := insFTS.ExecContext(ctx, a.ID, Fold(ad.Title)); err != nil {
			return err
		}
		for _, r := range rules {
			if !r.matches(a.Prep) {
				continue
			}
			if _, err := insHit.ExecContext(ctx, a.ID, r.name, boolInt(a.Read), a.Prep.Tier); err != nil {
				return err
			}
			rd := d.rule(r.name)
			rd.total++
			if !a.Read {
				rd.addUnread(1, a.Prep.Tier)
			}
		}
		fd := d.feed(ad.FeedID)
		fd.total++
		if !a.Read {
			fd.addUnread(1, a.Prep.Tier)
		}
		fd.cb += a.Prep.ISize
		for _, key := range a.Prep.Keys {
			if _, err := insAsset.ExecContext(ctx, a.ID, key); err != nil {
				return fmt.Errorf("article %d: asset key %s: %w", a.ID, key, err)
			}
			if err := t.addRef(ctx, key, ad.FeedID, sizes, d); err != nil {
				return err
			}
		}
	}
	if err := d.apply(ctx, t.tx); err != nil {
		return err
	}
	_, err = t.bump(ctx, "gen")
	return err
}

// addRef counts one article's reference to key (spec §3.4's ab rules, D3,
// D46). A new row takes the committing feed as owner and the stat'd size —
// or 0 for a key nobody stat'd (a feed-supplied key); raising a row from n = 0
// re-owns it to the committing feed with the stat'd size, else the row's last
// known size (D46); either way the owner's ab grows by that size. A live row
// only counts, except that a stat'd size repairs a size-0 row (imported while
// its file was missing, spec §6), charging its owner.
func (t *Tx) addRef(ctx context.Context, key string, feed int, sizes map[string]int64, d *deltas) error {
	sz, statted := sizes[key]
	var (
		n, size int64
		owner   sql.NullInt64
	)
	err := t.tx.QueryRowContext(ctx, `SELECT n, owner_feed, size FROM asset_refs WHERE key = ?`, key).Scan(&n, &owner, &size)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		if !statted {
			sz = 0
		}
		if _, err := t.tx.ExecContext(ctx, `INSERT INTO asset_refs(key, n, owner_feed, size) VALUES (?, 1, ?, ?)`, key, feed, sz); err != nil {
			return err
		}
		d.feed(feed).ab += sz
	case err != nil:
		return err
	case n <= 0:
		if !statted {
			sz = size
		}
		if _, err := t.tx.ExecContext(ctx, `UPDATE asset_refs SET n = n + 1, owner_feed = ?, size = ? WHERE key = ?`, feed, sz, key); err != nil {
			return err
		}
		d.feed(feed).ab += sz
	case statted && size == 0:
		if _, err := t.tx.ExecContext(ctx, `UPDATE asset_refs SET n = n + 1, size = ? WHERE key = ?`, sz, key); err != nil {
			return err
		}
		if owner.Valid {
			d.feed(int(owner.Int64)).ab += sz
		}
	default:
		if _, err := t.tx.ExecContext(ctx, `UPDATE asset_refs SET n = n + 1 WHERE key = ?`, key); err != nil {
			return err
		}
	}
	return nil
}

// AppendResult is what Append committed: the effective stamp (D1) and the
// ids it allocated, in input order.
type AppendResult struct {
	Stamp int64
	IDs   []int64
}

// Append is the fetch layer over InsertArticles. Inside BEGIN IMMEDIATE it
// re-reads settings.fetched_at (D1): when a peer committed a later stamp, it
// takes that stamp, and any article whose member carries another one is
// re-encoded (CPU only, allowed by §2.3; its watch pre-match is kept, since no
// rule reads fetched_at), so fetched_at is non-decreasing in id with no
// exception. A stamp equal to the stored one bumps gen (D43: two commits in
// one second must still move the state ETag). It sets fetched_at even when
// arts is empty, then allocates ids from nextID in input order (the caller
// has stable-sorted arts by published) and inserts them unread.
func (t *Tx) Append(ctx context.Context, stamp int64, arts []*Prepared, sizes map[string]int64) (AppendResult, error) {
	if err := t.mustWrite(); err != nil {
		return AppendResult{}, err
	}
	st, err := t.Settings(ctx)
	if err != nil {
		return AppendResult{}, err
	}
	stamp = max(stamp, st.FetchedAt)
	if stamp == st.FetchedAt {
		if _, err := t.bump(ctx, "gen"); err != nil {
			return AppendResult{}, err
		}
	}
	if err := t.SetFetchedAt(ctx, stamp); err != nil {
		return AppendResult{}, err
	}
	if len(arts) == 0 {
		return AppendResult{Stamp: stamp}, nil
	}
	next, err := t.nextID(ctx, "articles")
	if err != nil {
		return AppendResult{}, err
	}
	var gz *gzip.Writer
	news := make([]NewArticle, len(arts))
	ids := make([]int64, len(arts))
	for i, p := range arts {
		if p == nil {
			return AppendResult{}, fmt.Errorf("article %d of the batch: nil", i)
		}
		if p.Article.FetchedAt != stamp {
			ad := p.Article
			ad.FetchedAt = stamp
			if gz == nil {
				gz = gzip.NewWriter(io.Discard)
			}
			// No rule reads fetched_at: the pre-match stands, and so does the
			// tier (D189).
			watch, tier := p.Watch, p.Tier
			if p, err = prepare(ad, gz, p.Keys); err != nil {
				return AppendResult{}, err
			}
			p.Watch, p.Tier = watch, tier
		}
		ids[i] = next + int64(i)
		news[i] = NewArticle{ID: ids[i], Prep: p}
	}
	if err := t.InsertArticles(ctx, news, sizes); err != nil {
		return AppendResult{}, err
	}
	return AppendResult{Stamp: stamp, IDs: ids}, nil
}

// StatAssets stats each key's file (the D3 gate over a record's own keys),
// once per distinct key. A missing file is reported in missing, in input
// order; a key outside the grammar or any other stat error is returned and
// aborts the transaction (D11). It requires the write transaction: holding
// BEGIN IMMEDIATE is what keeps a sweep (which needs the write lock) from
// unlinking a file between this stat and COMMIT.
func (t *Tx) StatAssets(ctx context.Context, keys []string) (sizes map[string]int64, missing []string, err error) {
	if err := t.mustWrite(); err != nil {
		return nil, nil, err
	}
	sizes = make(map[string]int64, len(keys))
	gone := map[string]bool{}
	for _, key := range keys {
		if _, ok := sizes[key]; ok || gone[key] {
			continue
		}
		p, err := assetPath(t.s.dir, key)
		if err != nil {
			return nil, nil, err
		}
		fi, err := os.Stat(p)
		if errors.Is(err, fs.ErrNotExist) {
			gone[key] = true
			missing = append(missing, key)
			continue
		}
		if err != nil {
			return nil, nil, fmt.Errorf("stat %s: %w", key, err)
		}
		sizes[key] = fi.Size()
	}
	return sizes, missing, nil
}

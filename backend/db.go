package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"slices"
	"sync"
	"time"

	"drr/engine"
)

// The store session over drr's engine (D74, the storage-collapse spec §2.5):
// one session is one SQLite transaction, and each write names what it writes.
// Reads query the session's transaction on every call, except Recipes, which
// reads the table once per session; a feed read before an edit is the base
// SaveFeed diffs against, so a write names exactly the columns its caller
// changed (spec §3.4 rule (c)). The SQL COMMIT happens when the session's
// function returns nil.

// DB is one store session: the process store and the session's transaction.
type DB struct {
	store *engine.Store
	tx    *engine.Tx
	// sweep requests one SweepAssets after a successful COMMIT (D47): every
	// fetch cycle end sets it (closeCycle, D75; a feed's own session never
	// does); a transaction that zeroed a reference requests one through
	// Tx.ZeroedRefs.
	sweep bool
	// recipes is the session's read of the recipes table, `default` seeded,
	// nil until the first Recipes or PutRecipe. Inside the session's
	// transaction only the session writes the table, through PutRecipe and
	// DeleteRecipe, and each of those drops it.
	recipes map[string]Recipe
}

// storeOptions is the engine options openStore opens with: zero in
// production (resetStoreForTest sets Mode Migrate for tests, which create
// their stores); openStoreMigrate adds Mode Migrate.
var storeOptions engine.Options

// storeMemo is the process's one open store, keyed on its data dir: every
// session of a process shares its pools (spec §3.2).
var storeMemo struct {
	sync.Mutex
	dir string
	// mode is the engine mode s was opened with: Migrate only through
	// openStoreMigrate (serve startup).
	mode engine.Mode
	s    *engine.Store
}

// openStore returns the process's store for globals.Store, opening it
// (Mode Existing: a missing drr.db is refused, D101) on first use.
func openStore(ctx context.Context) (*engine.Store, error) {
	storeMemo.Lock()
	defer storeMemo.Unlock()
	if storeMemo.s != nil && storeMemo.dir == globals.Store {
		return storeMemo.s, nil
	}
	return openStoreLocked(ctx, storeOptions)
}

// openStoreMigrate opens the process's store with Mode Migrate, replacing
// any store already open: `drr serve` startup, the one long-lived process
// allowed to apply pending migrations (spec §3.4). Every later openStore in
// the process returns this store.
func openStoreMigrate(ctx context.Context) error {
	storeMemo.Lock()
	defer storeMemo.Unlock()
	opt := storeOptions
	opt.Mode = engine.Migrate
	_, err := openStoreLocked(ctx, opt)
	return err
}

func openStoreLocked(ctx context.Context, opt engine.Options) (*engine.Store, error) {
	if storeMemo.s != nil {
		_ = storeMemo.s.Close()
		storeMemo.s = nil
	}
	s, err := engine.Open(ctx, globals.Store, opt)
	if err != nil {
		return nil, err
	}
	storeMemo.dir, storeMemo.mode, storeMemo.s = globals.Store, opt.Mode, s
	return s, nil
}

// closeStore closes the process's store: at process exit, and in every
// test's cleanup.
func closeStore() {
	storeMemo.Lock()
	defer storeMemo.Unlock()
	if storeMemo.s != nil {
		if err := storeMemo.s.Close(); err != nil {
			slog.Warn("close store", "error", err)
		}
		storeMemo.s = nil
	}
}

// errRollback, returned by a write session's function, rolls the session
// back and is not an error: withDBCtx answers nil. The dry runs and
// setWatchRule's no-op path return it so that nothing they wrote persists.
var errRollback = errors.New("session rolled back")

// withDB opens a session, runs fn, and ends it. Use for commands that don't
// need to manage the parent context themselves.
func withDB(locked bool, fn func(ctx context.Context, db *DB) error) error {
	return withDBCtx(context.Background(), locked, fn)
}

// withDBCtx runs fn in one store session: a read transaction, or (locked) a
// BEGIN IMMEDIATE write transaction that commits when fn returns nil and
// rolls back when it returns an error (errRollback: a rollback that answers
// nil). After a committed write that asked for it, it runs the one asset
// sweep (D47) under a context the caller cannot cancel, warning on failure:
// the sweep is maintenance the next write retries.
func withDBCtx(ctx context.Context, locked bool, fn func(ctx context.Context, db *DB) error) error {
	s, err := openStore(ctx)
	if err != nil {
		return err
	}
	if !locked {
		return s.Read(ctx, func(tx *engine.Tx) error {
			return fn(ctx, &DB{store: s, tx: tx})
		})
	}
	var db *DB
	err = s.Write(ctx, func(tx *engine.Tx) error {
		db = &DB{store: s, tx: tx}
		return fn(ctx, db)
	})
	if errors.Is(err, errRollback) {
		return nil
	}
	if err != nil {
		return err
	}
	if db.sweep || db.tx.ZeroedRefs() {
		sweepAfter(ctx, s)
	}
	return nil
}

// sweepAfter is the post-COMMIT asset sweep (spec §3.3 step 5).
func sweepAfter(ctx context.Context, s *engine.Store) {
	if n, err := s.SweepAssets(context.WithoutCancel(ctx)); err != nil {
		slog.Warn("asset sweep failed; the next write retries it", "removed", n, "error", err)
	} else if n > 0 {
		slog.Debug("asset sweep", "removed", n)
	}
}

// The cycle end's FTS5 merge rounds (D78): FTS5's automerge is off
// (engine.ensureFTSConfig), so the segments each feed session flushes and
// the tombstones each deletion leaves are merged here, after the write that
// made them, in rounds of their own: each round is one write transaction
// that writes about ftsMergePages leaf pages of index (engine.MergeFTS), and
// at most ftsMergeMaxRounds of them run per call. What a call leaves undone
// the next one continues. Measured on the production snapshot (D78's probe):
// a 256-page round held the write lock about 20 ms at the median and at most
// about 60 ms (128 pages: up to 34 ms over the cycles and once 76 ms in a
// noisy run, for twice the rounds; 512: up to 95 ms), and the most rounds
// one call needed was 12, the first merge after 200 cycles without one; 32
// rounds of 256 pages cover the whole index (about 2,400 pages) three times
// over. perfdb's build merges in rounds of ftsMergePages too
// (perfdb.MergePages, pinned equal by TestPerfStoreMergesInTheCycleEndsRounds):
// changing it changes the perf stores and needs a perfdb.GeneratorVersion
// bump.
const (
	ftsMergePages     = 256
	ftsMergeMaxRounds = 32
)

// ftsMergeRound is one merge round: engine.Store.MergeFTS, a var so tests
// observe where the rounds run (after which COMMIT, outside which session).
var ftsMergeRound = (*engine.Store).MergeFTS

// mergeFTSRounds runs FTS5 merge rounds on s until one reports no more work,
// ftsMergeMaxRounds have run, or ctx is done, each round its own short write
// transaction. A round in flight always finishes — it runs under a context
// the caller cannot cancel, D50's rule for a write that started — but ctx is
// checked before each round, so a caller that stops (a shutdown past its
// grace period, a client that left, ^C) waits for one round at most; the
// work left is the next call's, as the index is sound after every round. It
// is maintenance: an error is a warning, never returned, and the next cycle
// end (or deletion) retries. It reports how many rounds ran and whether work
// may remain.
func mergeFTSRounds(ctx context.Context, s *engine.Store) (rounds int, more bool) {
	round := context.WithoutCancel(ctx)
	more = true
	for more && rounds < ftsMergeMaxRounds && ctx.Err() == nil {
		var err error
		more, err = ftsMergeRound(s, round, ftsMergePages)
		rounds++
		if err != nil {
			slog.Warn("fts merge failed; the next cycle end retries it", "rounds", rounds, "error", err)
			return rounds, true
		}
	}
	slog.Debug("fts merge", "rounds", rounds, "more", more)
	return rounds, more
}

// feedBatchBudget is the article rows one of removeFeed's sessions deletes
// (D77): engine.ExpireBudget, one slice of the write lock. A var so tests
// reach several sessions with a handful of articles.
var feedBatchBudget = engine.ExpireBudget

// betweenFeedBatches is a test seam: nil in production. When set, removeFeed
// calls it after each committed batch that left the feed in place, before the
// next session — where a fetch's session, another deletion or an
// interruption can land.
var betweenFeedBatches func()

// removeFeed deletes feed id with its articles, hits, seen rows and asset
// references (spec §3.5) in budgeted write sessions (D77), so no one hold of
// the write lock deletes more than feedBatchBudget rows: each session is one
// engine DeleteFeedBatch, lowest ids first, saved ones included, with its own
// post-COMMIT sweep (D47), and the session that leaves the feed no article
// deletes its row. It runs its own sessions, so its caller holds none: a
// session open around it would wait on itself for the one write connection.
//
// The first session reads the feed (an unknown id wraps fs.ErrNotExist, a
// negative one is an error) and runs guard on it, when non-nil, before
// deleting anything, so a guard's refusal is exact against a fetch that
// commits in between. A feed another deletion finished between two sessions
// ends the loop as done. It returns the summed counts of the batches that
// committed (the confirmation, D8), with the error that stopped it, if any:
// interrupted between sessions (a cancelled ctx, ErrBusy), the feed is left
// with fewer articles and exact counters, and the next removeFeed finishes
// it. The session that finishes the deletion is followed by the FTS5 merge
// rounds (mergeFTSRounds, D78): a deletion's tombstones are the index's
// biggest merge source, and its sessions merge nothing themselves.
func removeFeed(ctx context.Context, id int, guard func(*Feed) error) (engine.FeedDeleted, error) {
	var sum engine.FeedDeleted
	for first := true; ; first = false {
		var b engine.FeedBatch
		var s *engine.Store
		err := withDBCtx(ctx, true, func(ctx context.Context, db *DB) error {
			s = db.store
			if first {
				f, err := db.FeedByID(ctx, id)
				if err != nil {
					return err
				}
				if guard != nil {
					if err := guard(f); err != nil {
						return err
					}
				}
			}
			var err error
			b, err = db.tx.DeleteFeedBatch(ctx, id, feedBatchBudget)
			return err
		})
		if !first && errors.Is(err, fs.ErrNotExist) {
			return sum, nil
		}
		if err != nil {
			return sum, err
		}
		sum.Articles += b.Articles
		sum.Saved += b.Saved
		if b.Done {
			mergeFTSRounds(ctx, s)
			return sum, nil
		}
		if betweenFeedBatches != nil {
			betweenFeedBatches()
		}
	}
}

// Tx is the session's engine transaction, for the calls DB does not wrap.
func (db *DB) Tx() *engine.Tx { return db.tx }

// Feeds returns every feed, keyed by id, as the session's transaction sees
// it now. Each call reads the table; a caller that needs it more than once in
// one session keeps the map.
func (db *DB) Feeds(ctx context.Context) (map[int]*Feed, error) {
	rows, err := db.tx.Feeds(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[int]*Feed, len(rows))
	for _, r := range rows {
		out[r.ID] = rowToFeed(r)
	}
	return out, nil
}

// feedForWrite is FeedByID for a write session that never reads Saved: the
// returned feed's Saved is 0 (the saved-count join is skipped, D76). The
// fetch session's guard read uses it; display, admin, CLI and MCP reads stay
// on FeedByID.
func (db *DB) feedForWrite(ctx context.Context, id int) (*Feed, error) {
	return db.feedVia(ctx, id, db.tx.FeedRow)
}

// FeedByID returns the feed with id; an unknown id wraps fs.ErrNotExist
// (serve's writeErr maps it to 404). drr has no id ceiling (D5).
func (db *DB) FeedByID(ctx context.Context, id int) (*Feed, error) {
	return db.feedVia(ctx, id, db.tx.Feed)
}

// feedVia reads feed id with read and converts the row, wrapping a missing
// feed's error.
func (db *DB) feedVia(ctx context.Context, id int, read func(context.Context, int) (engine.FeedRow, error)) (*Feed, error) {
	if id < 0 {
		return nil, fmt.Errorf("feed id must be ≥ 0, got %d", id)
	}
	r, err := read(ctx, id)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("feed id %d not found: %w", id, fs.ErrNotExist)
	}
	if err != nil {
		return nil, err
	}
	return rowToFeed(r), nil
}

// FeedByURL returns the feed that holds url now, or nil, nil when none does.
func (db *DB) FeedByURL(ctx context.Context, url string) (*Feed, error) {
	id, ok, err := db.tx.FeedIDByURL(ctx, url)
	if err != nil || !ok {
		return nil, err
	}
	return db.FeedByID(ctx, id)
}

// AddFeed inserts c now (config and fetch state in one INSERT, created_at =
// now, D48), so its id is known at once, and sets c's id and CreatedAt. A URL
// another feed holds is D4's error (the engine's). A feed carrying
// engine-owned values (counters, byte counts, created_at) is refused: those
// are the engine's, and a silent drop would hide a seeding bug.
func (db *DB) AddFeed(ctx context.Context, c *Feed) error {
	if c.Total != 0 || c.Unread != 0 || c.Saved != 0 || c.ContentBytes != 0 || c.AssetBytes != 0 || c.CreatedAt != 0 {
		return fmt.Errorf("feed %q carries engine-owned values (total, unread, saved, cb, ab, created_at): the engine sets those", c.URL)
	}
	nf := newFeedOf(c, time.Now().UTC().Unix())
	id, err := db.tx.InsertFeed(ctx, nf)
	if err != nil {
		return err
	}
	c.id, c.CreatedAt = id, nf.CreatedAt
	return nil
}

// SaveFeed writes the fields cur changed against base, its copy as read
// before the edit (Feed.clone): one UpdateFeed naming exactly those columns,
// so a column a peer wrote since is never overwritten, and no statement at
// all when nothing changed. The engine bumps gen for a reader-facing column
// and refuses a URL another feed holds (D4). Within one session a URL freed
// by an earlier write may be taken again (D74, the storage-collapse spec
// §2.5, which retires D53's "held at load"). Every save funnels here: an
// operator's (upsertView: `feed upd`, `feed apply`, the admin API, the MCP
// tools, `store import`) and a fetch session's (applyFetched).
//
// A change of what the fetch runs also records the checkpoint cfg-<id> at
// the store's last article id, in the same transaction: the feed doctor's
// content checks count only articles stored after a feed's last config
// change (D173). That is the effective ingest or pipe, resolved over
// the session's recipes as the fetch resolves them (a recipe of "" made
// "default", a pipe of ["#default"] over the recipe or a move between two
// recipes of the same content changes neither, checkup M11), dedup-title, or
// the URL (a teaser feed swapped for a full-text one is judged on the new
// articles, checkup M12; a discovery repoint, the fetch's own save, marks
// before that fetch's articles). A save that re-sends a value changes
// nothing, so the patch (which names only real differences) decides. Every
// edit path reaches this one method.
//
// A URL change writes the url column and nothing else: the feed's seen rows,
// window and pool, stay (D92, decision C). Most repoints are the same source
// at a new address — http to https, feedburner to the origin, a moved feed,
// a `feed apply` putting a homepage URL back over the feed URL discovery
// found — and must re-ingest nothing. A new source's first non-empty
// response replaces the window, and the old source's pool rows age out by
// the feed's horizon. The accepted cost: a new source whose GUIDs collide
// with the old one's skips those items. setFeedURL still resets the fetch
// state (validators, watermark, health), which belongs to the URL.
func (db *DB) SaveFeed(ctx context.Context, base, cur *Feed) error {
	if base.id != cur.id {
		return fmt.Errorf("save of feed %d against the base of feed %d", cur.id, base.id)
	}
	p, changed := patchOf(valuesOf(base), valuesOf(cur))
	if !changed {
		return nil
	}
	if err := db.tx.UpdateFeed(ctx, cur.id, p); err != nil {
		return err
	}
	mark := p.URL != nil || p.DedupTitle != nil
	if !mark && (p.Recipe != nil || p.Ingest != nil || p.Pipe != nil) {
		recipes, err := db.sessionRecipes(ctx)
		if err != nil {
			return err
		}
		was, is := base.effective(recipes), cur.effective(recipes)
		mark = was.Ingest != is.Ingest || !slices.Equal(was.Pipe, is.Pipe)
	}
	if mark {
		return db.markConfigChange(ctx, cur.id)
	}
	return nil
}

// markConfigChange records cfg-<feed> at the last article id (D173),
// inside the session's write transaction.
func (db *DB) markConfigChange(ctx context.Context, feedID int) error {
	last, err := db.tx.LastID(ctx)
	if err != nil {
		return err
	}
	_, _, err = db.tx.SetCheckpoint(ctx, cfgCheckpointName(feedID), last, time.Now().Unix())
	return err
}

// markRecipeUsers marks exactly the feeds whose effective ingest or pipe a
// recipe write changed (D173): each feed's own ingest and pipe over
// its recipe, resolved as the fetch does (effectiveRecipe), before the write
// (the session's recipes as they stood, before) and after it. Whichever
// recipe changed: a change of default marks the feeds on a recipe that
// expands #default and not a feed whose own pipe skips it, and a feed that
// names a recipe the store does not hold runs on default like one with none.
// Called after the write, so the session's recipes map is the new one.
func (db *DB) markRecipeUsers(ctx context.Context, before map[string]Recipe) error {
	after, err := db.sessionRecipes(ctx)
	if err != nil {
		return err
	}
	feeds, err := db.tx.Feeds(ctx)
	if err != nil {
		return err
	}
	for _, f := range feeds {
		own := Recipe{Ingest: f.Ingest, Pipe: f.Pipe}
		was, is := effectiveRecipe(before, f.Recipe, own), effectiveRecipe(after, f.Recipe, own)
		if was.Ingest == is.Ingest && slices.Equal(was.Pipe, is.Pipe) {
			continue
		}
		if err := db.markConfigChange(ctx, f.ID); err != nil {
			return err
		}
	}
	return nil
}

// Recipes returns the stored recipes, with the reserved `default` recipe
// seeded in memory when the store holds none. The session reads the table
// once and answers from that read until its own PutRecipe or DeleteRecipe
// writes; every call returns a fresh copy, which the caller may edit.
func (db *DB) Recipes(ctx context.Context) (map[string]Recipe, error) {
	cur, err := db.sessionRecipes(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]Recipe, len(cur))
	for name, r := range cur {
		out[name] = Recipe{Ingest: r.Ingest, Pipe: slices.Clone(r.Pipe), Secrets: slices.Clone(r.Secrets)}
	}
	return out, nil
}

// sessionRecipes is db.recipes, read from the session's transaction (and
// `default` seeded) when the session has not read it yet or has written a
// recipe since. Callers must not edit it.
func (db *DB) sessionRecipes(ctx context.Context) (map[string]Recipe, error) {
	if db.recipes != nil {
		return db.recipes, nil
	}
	recipes, err := db.tx.Recipes(ctx)
	if err != nil {
		return nil, err
	}
	if _, ok := recipes[defaultRecipeName]; !ok {
		recipes[defaultRecipeName] = Recipe{Pipe: defaultRootPipe()}
	}
	db.recipes = recipes
	return recipes, nil
}

// PutRecipe stores r under name unless Recipes already answers r for it, so
// an unchanged recipe writes nothing and the in-memory `default` reaches the
// table only once edited. Recipes do not bump gen.
func (db *DB) PutRecipe(ctx context.Context, name string, r Recipe) error {
	cur, err := db.sessionRecipes(ctx)
	if err != nil {
		return err
	}
	if old, ok := cur[name]; ok && recipeEqual(old, r) {
		return nil
	}
	db.recipes = nil // cur stays the map as it was: nothing edits it
	if err := db.tx.PutRecipe(ctx, name, r); err != nil {
		return err
	}
	return db.markRecipeUsers(ctx, cur)
}

// DeleteRecipe deletes a stored recipe; an absent one is a no-op. The feeds
// that used it fall back to default, so those whose effective ingest or pipe
// that changes are marked (D173).
func (db *DB) DeleteRecipe(ctx context.Context, name string) error {
	cur, err := db.sessionRecipes(ctx)
	if err != nil {
		return err
	}
	_, existed := cur[name]
	db.recipes = nil // cur stays the map as it was: nothing edits it
	if err := db.tx.DeleteRecipe(ctx, name); err != nil {
		return err
	}
	if !existed {
		return nil
	}
	return db.markRecipeUsers(ctx, cur)
}

// DedupDays is the stored store-wide dedup default (settings dd); 0 means
// the built-in defaultDedupDays.
func (db *DB) DedupDays(ctx context.Context) (int, error) {
	set, err := db.tx.Settings(ctx)
	return set.DedupDays, err
}

// SetDedupDays sets the store-wide dedup default; 0 resets it.
func (db *DB) SetDedupDays(ctx context.Context, d int) error {
	return db.tx.SetDedupDays(ctx, d)
}

// Settings is the settings table as the session's transaction sees it now:
// gen, rgen, fetched_at, the dd default.
func (db *DB) Settings(ctx context.Context) (engine.Settings, error) {
	return db.tx.Settings(ctx)
}

// LastID is the highest article id ever allocated, -1 on an empty store
// (D42).
func (db *DB) LastID(ctx context.Context) (int64, error) {
	return db.tx.LastID(ctx)
}

// seenSnapshot is the dedup-pool view of the given feeds the fan-out reads:
// their seen rows, window bits included (D92), copied into a fresh pool
// inside this read transaction.
func (db *DB) seenSnapshot(ctx context.Context, ids []int) (*seenPool, error) {
	pool := newSeenPool()
	err := db.tx.LoadSeen(ctx, ids, func(feedID int, h uint32, day int64, window bool) {
		pool.load(feedID, h, uint16(day), window)
	})
	if err != nil {
		return nil, err
	}
	return pool, nil
}

// seenWindowSum is the feed's live window fingerprint (D92), read inside the
// feed's write session for applyFetched's guard.
func (db *DB) seenWindowSum(ctx context.Context, feedID int) (windowSum, error) {
	n, sum, prod, err := db.tx.SeenWindowSum(ctx, feedID)
	return windowSum{n: n, sum: sum, prod: prod}, err
}

func recipeEqual(a, b Recipe) bool {
	return a.Ingest == b.Ingest && slices.Equal(a.Pipe, b.Pipe) && slices.Equal(a.Secrets, b.Secrets)
}

// feedValues is the writable half of a feed — config and fetch state — as a
// value copy: what SaveFeed diffs.
type feedValues struct {
	engine.FeedConfig
	engine.FetchState
}

// valuesOf copies f's writable fields, slices included, so a later in-place
// edit of f cannot reach the copy. The window is the seen rows' bit since
// D92, and no Feed field writes it.
func valuesOf(f *Feed) feedValues {
	c := engine.FeedConfig(f.config())
	c.Pipe, c.Secrets = slices.Clone(c.Pipe), slices.Clone(c.Secrets)
	return feedValues{FeedConfig: c, FetchState: f.FetchState}
}

// rowToFeed is the one engine row → Feed conversion.
func rowToFeed(r engine.FeedRow) *Feed {
	f := &Feed{
		id:           r.ID,
		FetchState:   r.FetchState,
		Total:        r.Total,
		Unread:       r.Unread,
		Saved:        r.Saved,
		ContentBytes: r.ContentBytes,
		AssetBytes:   r.AssetBytes,
		CreatedAt:    r.CreatedAt,
	}
	f.setConfig(feedConfig(r.FeedConfig))
	return f
}

// newFeedOf is the one Feed → InsertFeed request conversion.
func newFeedOf(f *Feed, now int64) engine.NewFeed {
	v := valuesOf(f)
	return engine.NewFeed{FeedConfig: v.FeedConfig, FetchState: v.FetchState, CreatedAt: now}
}

// patchOf names exactly the fields cur changed against old.
func patchOf(old, cur feedValues) (p engine.FeedPatch, changed bool) {
	set := func(c bool) { changed = changed || c }
	set(diff(&p.URL, old.URL, cur.URL))
	set(diff(&p.Title, old.Title, cur.Title))
	set(diff(&p.Tag, old.Tag, cur.Tag))
	set(diff(&p.NoTitle, old.NoTitle, cur.NoTitle))
	set(diff(&p.ExpireDays, old.ExpireDays, cur.ExpireDays))
	set(diff(&p.Recipe, old.Recipe, cur.Recipe))
	set(diff(&p.Ingest, old.Ingest, cur.Ingest))
	set(diffSlice(&p.Pipe, old.Pipe, cur.Pipe))
	set(diffSlice(&p.Secrets, old.Secrets, cur.Secrets))
	set(diff(&p.DedupDays, old.DedupDays, cur.DedupDays))
	set(diff(&p.DedupTitle, old.DedupTitle, cur.DedupTitle))
	set(diff(&p.CheckMinutes, old.CheckMinutes, cur.CheckMinutes))
	set(diff(&p.Summarize, old.Summarize, cur.Summarize))
	set(diff(&p.ETag, old.ETag, cur.ETag))
	set(diff(&p.LastModified, old.LastModified, cur.LastModified))
	set(diff(&p.Watermark, old.Watermark, cur.Watermark))
	set(diff(&p.FetchError, old.FetchError, cur.FetchError))
	set(diff(&p.LastOK, old.LastOK, cur.LastOK))
	set(diff(&p.FailStreak, old.FailStreak, cur.FailStreak))
	set(diff(&p.LastNew, old.LastNew, cur.LastNew))
	return p, changed
}

func diff[T comparable](dst **T, old, cur T) bool {
	if old == cur {
		return false
	}
	*dst = &cur
	return true
}

func diffSlice[T comparable](dst **[]T, old, cur []T) bool {
	if slices.Equal(old, cur) {
		return false
	}
	*dst = &cur
	return true
}

// sweepStoreLeftovers removes the stale atomic-write leftovers from every
// shard of the process store's assets/ (D78): at `drr serve` start and at the first
// cycle end of each UTC day (D78, D89). Best-effort maintenance: it logs removals (the engine does) and
// never fails its caller.
func sweepStoreLeftovers(ctx context.Context) {
	s, err := openStore(ctx)
	if err != nil {
		slog.Warn("atomic-write leftover sweep skipped", "err", err)
		return
	}
	if _, _, err := s.SweepTempLeftovers(time.Now()); err != nil {
		slog.Warn("atomic-write leftover sweep failed", "err", err)
	}
}

// checkpointNamed returns the checkpoint called name, if the store holds one.
func checkpointNamed(ctx context.Context, db *DB, name string) (engine.Checkpoint, bool, error) {
	cps, err := db.Tx().Checkpoints(ctx)
	if err != nil {
		return engine.Checkpoint{}, false, err
	}
	for _, cp := range cps {
		if cp.Name == name {
			return cp, true, nil
		}
	}
	return engine.Checkpoint{}, false, nil
}

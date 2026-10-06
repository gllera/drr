package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"drr/engine"
	"drr/sqlstore"
)

// The store facade over drr's engine (step-2 design §1.6): one store session
// is one SQLite transaction plus an in-memory mirror of the small operator
// tables (feeds, recipes, the dd default), loaded inside that transaction.
// Commit flushes, in feed-id order, a patch of exactly the columns the caller
// changed (spec §3.4 rule (c)); the SQL COMMIT happens when the session's
// function returns.

// DB is one store session.
type DB struct {
	store *engine.Store
	// tx is the session's transaction; nil only on a detached test handle.
	tx *engine.Tx
	// detached is set only by openDetached (a test seam), never by
	// production code: such a handle runs each AddFeed, RemoveFeed and Commit
	// in its own write transaction.
	detached bool
	core     DBCore
	set      engine.Settings // read-only: the settings as loaded
	lastID   int64
	// loaded holds a value copy of every feed as loaded (or as inserted, or
	// as last flushed): the base Commit diffs against.
	loaded map[int]feedValues
	// urlAtLoad maps each URL to the feed id that held it at load: D53's
	// "held at load" half of urlTaken.
	urlAtLoad map[string]int
	recipes0  map[string]Recipe // the recipes as loaded, the in-memory `default` included
	dd0       int
	// sweep requests one SweepAssets after a successful COMMIT (D47): every
	// fetch write phase sets it; a transaction that zeroed a reference
	// requests one through Tx.ZeroedRefs.
	sweep     bool
	committed bool
}

// DBCore is the session's in-memory mirror of the operator tables. Common
// code reads and writes exactly these three (the facade contract, §5.3).
type DBCore struct {
	Feeds     map[int]*Feed
	Recipes   map[string]Recipe
	DedupDays int
}

// storeOptions is the engine options openStore opens with: zero in
// production; tests set the crash seam or a small rotation size (after
// closeStore, so the next open uses them).
var storeOptions engine.Options

// storeMemo is the process's one open store, keyed on its data dir: every
// session of a process shares its pools (spec §3.2).
var storeMemo struct {
	sync.Mutex
	dir string
	// mode is the sqlstore mode s was opened with: Migrate only through
	// openStoreMigrate (serve startup).
	mode sqlstore.Mode
	s    *engine.Store
}

// openStore returns the process's store for globals.Store, opening it
// (Mode Existing: a missing drr.db is created) on first use.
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
	opt.Mode = sqlstore.Migrate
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

// errNoCommit rolls back a write session whose function returned without
// calling Commit: nothing persists without Commit (srr's rule — setWatchRule's
// no-op path and the dry runs rely on it). withDBCtx turns it into nil.
var errNoCommit = errors.New("write session ended without Commit")

// withDB opens a session, runs fn, and ends it. Use for commands that don't
// need to manage the parent context themselves.
func withDB(locked bool, fn func(ctx context.Context, db *DB) error) error {
	return withDBCtx(context.Background(), locked, fn)
}

// withDBCtx runs fn in one store session: a read transaction, or (locked) a
// BEGIN IMMEDIATE write transaction that commits when fn returns nil after
// calling Commit. After a committed write that asked for it, it runs the one
// asset sweep (D47) under a context the caller cannot cancel, warning on
// failure: the sweep is maintenance the next write retries.
func withDBCtx(ctx context.Context, locked bool, fn func(ctx context.Context, db *DB) error) error {
	s, err := openStore(ctx)
	if err != nil {
		return err
	}
	if !locked {
		return s.Read(ctx, func(tx *engine.Tx) error {
			db := &DB{store: s, tx: tx}
			if err := db.load(ctx); err != nil {
				return err
			}
			return fn(ctx, db)
		})
	}
	var db *DB
	err = s.Write(ctx, func(tx *engine.Tx) error {
		db = &DB{store: s, tx: tx}
		if err := db.load(ctx); err != nil {
			return err
		}
		if err := fn(ctx, db); err != nil {
			return err
		}
		if !db.committed {
			return errNoCommit
		}
		return nil
	})
	if errors.Is(err, errNoCommit) {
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

// load reads the session's mirror inside its transaction: the settings, the
// highest article id, every feed and every recipe, with the reserved
// `default` recipe seeded in memory when the store holds none.
func (db *DB) load(ctx context.Context) error {
	t := db.tx
	var err error
	if db.set, err = t.Settings(ctx); err != nil {
		return err
	}
	if db.lastID, err = t.LastID(ctx); err != nil {
		return err
	}
	rows, err := t.Feeds(ctx)
	if err != nil {
		return err
	}
	recipes, err := t.Recipes(ctx)
	if err != nil {
		return err
	}
	if _, ok := recipes[defaultRecipeName]; !ok {
		recipes[defaultRecipeName] = Recipe{Pipe: defaultRootPipe()}
	}
	db.core = DBCore{Feeds: make(map[int]*Feed, len(rows)), Recipes: recipes, DedupDays: db.set.DedupDays}
	db.loaded = make(map[int]feedValues, len(rows))
	db.urlAtLoad = make(map[string]int, len(rows))
	for _, r := range rows {
		f := rowToFeed(r)
		db.core.Feeds[r.ID] = f
		db.loaded[r.ID] = valuesOf(f)
		db.urlAtLoad[r.URL] = r.ID
	}
	db.recipes0 = maps.Clone(recipes)
	db.dd0 = db.core.DedupDays
	return nil
}

// Tx is the session's engine transaction, for the calls the facade does not
// wrap. A detached test handle has none.
func (db *DB) Tx() *engine.Tx {
	if db.tx == nil {
		panic("db.Tx() on a detached handle: run the call inside withDB")
	}
	return db.tx
}

// Feeds is the session's feed mirror, keyed by id.
func (db *DB) Feeds() map[int]*Feed { return db.core.Feeds }

// FeedByID returns the feed with id; an unknown id wraps fs.ErrNotExist
// (serve's writeErr maps it to 404). drr has no id ceiling (D5).
func (db *DB) FeedByID(id int) (*Feed, error) {
	if id < 0 {
		return nil, fmt.Errorf("feed id must be ≥ 0, got %d", id)
	}
	ch := db.core.Feeds[id]
	if ch == nil {
		return nil, fmt.Errorf("feed id %d not found: %w", id, fs.ErrNotExist)
	}
	return ch, nil
}

// AddFeed inserts c now (config and fetch state in one INSERT, created_at =
// now, D48), so its id is known at once, and adds it to the mirror. A URL
// another feed holds now or held at load is D4's error (D53). A feed carrying
// engine-owned values (counters, byte counts, created_at) is refused: those
// are the engine's, and a silent drop would hide a seeding bug.
func (db *DB) AddFeed(c *Feed) error {
	if owner, taken := db.urlTaken(c.URL, -1); taken {
		return fmt.Errorf("a feed with this URL already exists (id %d)", owner)
	}
	if c.Total != 0 || c.Unread != 0 || c.Saved != 0 || c.ContentBytes != 0 || c.AssetBytes != 0 || c.CreatedAt != 0 {
		return fmt.Errorf("feed %q carries engine-owned values (total, unread, saved, cb, ab, created_at): the engine sets those", c.URL)
	}
	nf := newFeedOf(c, time.Now().UTC().Unix())
	insert := func(ctx context.Context, t *engine.Tx) error {
		id, err := t.InsertFeed(ctx, nf)
		if err != nil {
			return err
		}
		c.id = id
		return nil
	}
	if err := db.write(context.Background(), insert); err != nil {
		return err
	}
	c.CreatedAt = nf.CreatedAt
	db.core.Feeds[c.id] = c
	db.loaded[c.id] = valuesOf(c)
	return nil
}

// RemoveFeed deletes a feed with its articles, hits, seen rows and asset
// references (spec §3.5) and drops it from the mirror. Its URL stays taken
// for the rest of the session (D53). An unknown id wraps fs.ErrNotExist.
func (db *DB) RemoveFeed(ctx context.Context, id int) error {
	if err := db.write(ctx, func(ctx context.Context, t *engine.Tx) error {
		_, err := t.DeleteFeed(ctx, id)
		return err
	}); err != nil {
		return err
	}
	delete(db.core.Feeds, id)
	delete(db.loaded, id)
	return nil
}

// Commit flushes the session's changes: the dd default and the recipes that
// differ from load, then, in ascending feed id, one UpdateFeed per feed
// naming exactly the fields that differ from its load-time copy. On a
// session the write commits when its function returns; on a detached handle
// the flush is its own write transaction.
func (db *DB) Commit(ctx context.Context) error {
	if err := db.write(ctx, db.flush); err != nil {
		return err
	}
	db.rebase()
	db.committed = true
	return nil
}

// write runs fn on the session's transaction, or, on a detached handle, in a
// write transaction of its own followed by the sweep it asked for.
func (db *DB) write(ctx context.Context, fn func(context.Context, *engine.Tx) error) error {
	if !db.detached {
		return fn(ctx, db.tx)
	}
	var zeroed bool
	if err := db.store.Write(ctx, func(t *engine.Tx) error {
		if err := fn(ctx, t); err != nil {
			return err
		}
		zeroed = t.ZeroedRefs()
		return nil
	}); err != nil {
		return err
	}
	if zeroed {
		sweepAfter(ctx, db.store)
	}
	return nil
}

// flush writes the differences between the mirror and its load-time copies.
// A key of core.Feeds that load or AddFeed did not produce is a programming
// error: only those two may put a feed in the mirror.
func (db *DB) flush(ctx context.Context, t *engine.Tx) error {
	if db.core.DedupDays != db.dd0 {
		if err := t.SetDedupDays(ctx, db.core.DedupDays); err != nil {
			return err
		}
	}
	for _, name := range slices.Sorted(maps.Keys(db.core.Recipes)) {
		r := db.core.Recipes[name]
		if r0, ok := db.recipes0[name]; ok && recipeEqual(r, r0) {
			continue
		}
		if err := t.PutRecipe(ctx, name, r); err != nil {
			return err
		}
	}
	for _, name := range slices.Sorted(maps.Keys(db.recipes0)) {
		if _, ok := db.core.Recipes[name]; !ok {
			if err := t.DeleteRecipe(ctx, name); err != nil {
				return err
			}
		}
	}
	for _, id := range slices.Sorted(maps.Keys(db.core.Feeds)) {
		f := db.core.Feeds[id]
		base, ok := db.loaded[id]
		if !ok || f.id != id {
			return fmt.Errorf("feed %d was not loaded or added by this session", id)
		}
		if p, changed := patchOf(base, valuesOf(f)); changed {
			if err := t.UpdateFeed(ctx, id, p); err != nil {
				return err
			}
		}
	}
	return nil
}

// rebase makes the mirror's current values the base of the next Commit.
func (db *DB) rebase() {
	for id, f := range db.core.Feeds {
		db.loaded[id] = valuesOf(f)
	}
	db.recipes0 = maps.Clone(db.core.Recipes)
	db.dd0 = db.core.DedupDays
}

func recipeEqual(a, b Recipe) bool {
	return a.Ingest == b.Ingest && slices.Equal(a.Pipe, b.Pipe) && slices.Equal(a.Secrets, b.Secrets)
}

// feedValues is the writable half of a feed — config and fetch state — as a
// value copy: what Commit diffs.
type feedValues struct {
	engine.FeedConfig
	engine.FetchState
}

// valuesOf copies f's writable fields, slices included, so a later in-place
// edit of f cannot reach the copy.
func valuesOf(f *Feed) feedValues {
	return feedValues{
		FeedConfig: engine.FeedConfig{
			URL: f.URL, Title: f.Title, Tag: f.Tag, NoTitle: f.NoTitle, ExpireDays: f.ExpireDays,
			Recipe: f.Recipe, Ingest: f.Ingest, Pipe: slices.Clone(f.Pipe), Secrets: slices.Clone(f.Secrets),
			DedupDays: f.DedupDays, DedupTitle: f.DedupTitle,
		},
		FetchState: engine.FetchState{
			ETag: f.ETag, LastModified: f.LastModified, BG: slices.Clone(f.BoundaryGUIDs),
			Watermark: f.Watermark, FetchError: f.FetchError, LastOK: f.LastOK,
			FailStreak: f.FailStreak, LastNew: f.LastNew,
		},
	}
}

// rowToFeed is the one engine row → Feed conversion.
func rowToFeed(r engine.FeedRow) *Feed {
	f := &Feed{
		id:            r.ID,
		Title:         r.Title,
		URL:           r.URL,
		ETag:          r.ETag,
		LastModified:  r.LastModified,
		Watermark:     r.Watermark,
		BoundaryGUIDs: r.BG,
		FetchError:    r.FetchError,
		LastOK:        r.LastOK,
		FailStreak:    r.FailStreak,
		LastNew:       r.LastNew,
		Tag:           r.Tag,
		Recipe:        r.Recipe,
		Ingest:        r.Ingest,
		Pipe:          r.Pipe,
		Secrets:       r.Secrets,
		NoTitle:       r.NoTitle,
		ExpireDays:    r.ExpireDays,
		DedupDays:     r.DedupDays,
		DedupTitle:    r.DedupTitle,
		Total:         r.Total,
		Unread:        r.Unread,
		Saved:         r.Saved,
		ContentBytes:  r.ContentBytes,
		AssetBytes:    r.AssetBytes,
	}
	f.CreatedAt = r.CreatedAt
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
	set(diff(&p.ETag, old.ETag, cur.ETag))
	set(diff(&p.LastModified, old.LastModified, cur.LastModified))
	set(diffSlice(&p.BG, old.BG, cur.BG))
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

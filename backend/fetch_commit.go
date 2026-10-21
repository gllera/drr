package main

import (
	"cmp"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"slices"
	"time"

	"drr/engine"
)

// feedCommit is what a feed's write session hands back to its worker: the
// articles it appended, why a guard discarded its record ("" when it
// applied), and the alert it owes, which the worker delivers once it has
// given back its slots.
type feedCommit struct {
	appended  int
	discarded string
	alert     *alertDelivery
}

// commitFeed is one feed's write session (D75, spec §3.3), run by the feed's
// worker as soon as its fetch returns, success or failure: a failed feed still
// saves its error and streak, and may owe a notify alert. It sorts the feed's
// new items by published (stable, so dateless items keep the lowest ids of the
// feed's batch; there is no sort across feeds), matches them against the
// watch rules the cycle's snapshot read (D77) and prepares their members at the
// stamp max(now, the cycle's floor), with no lock held, then, inside one BEGIN
// IMMEDIATE under a context the caller cannot cancel (D50), folds the record
// onto the live row (applyFetched's guards, the D3 own-key stat included, so no
// sweep can unlink a key between its stat and the COMMIT that references it),
// appends the articles when there are any (D1 re-checks the stamp), stamps
// the feed's seen hashes, sets its window when it changed (D92) and applies
// the feed's own flood cap (EvictSeenCap) when either wrote.
// A guard discard is not an error: the session commits having written
// nothing. Any error rolls the whole session back (D11), so nothing of the
// feed is written and the next cycle retries it.
//
// The session only adds asset references, so it never requests the sweep: a
// sweep here could unlink a zero-reference file a slower feed's uploader found
// on disk and skipped, failing that feed's D3 gate (closeCycle sweeps once).
// The feed's alert is decided after the guards, and only for a record they
// kept: a discarded record alerts nothing, since its crossing is not the
// stored one (the feed is gone or repointed, a peer's commit that alerted on
// its own crossing superseded it, or the next cycle fetches it again). It
// takes its notify turn before COMMIT (D12) and comes back undelivered: the
// worker delivers it after giving back its slots, so a slow hook never holds
// a fetch. A session that took its turn and then failed (its COMMIT, or a
// panic) owes no alert, and hands the bare turn off instead of passing it on
// here: passing it on waits for every earlier turn, and an earlier hook still
// running must not pin this worker's slots.
func (o *FetchCmd) commitFeed(ctx context.Context, res *fetchResults, pools *fetchPools, rec fetchedFeed) (feedCommit, error) {
	var turn *notifyTurn
	// On every path but the one that hands the turn to the delivery, a panic
	// included (no result reaches the worker then, so the hand-off starts
	// here; it never blocks): the turn is passed on in its place, behind the
	// earlier ones, by a goroutine runFetch waits for (notifyTurns).
	defer func() {
		if turn != nil {
			res.handOff(ctx, &alertDelivery{turn: turn})
		}
	}()
	// D90: the record's cache sources reach the cycle's results on every
	// path: consumed when the session committed and kept the record (below),
	// kept otherwise — a guard discard, a session that failed or panicked, a
	// member that would not encode — so they stay for the retry, which
	// re-collects the same items, and out of the removal even when another
	// feed consumed the same file (kept wins).
	consumed := false
	defer func() {
		if !consumed {
			res.keep(rec.feed.ownSources)
		}
	}()

	items := rec.feed.newItems
	slices.SortStableFunc(items, func(a, b *Item) int { return cmp.Compare(a.Published, b.Published) })
	// D77: the watch rules' regexps run here, with no lock held, against the
	// rules the snapshot read; the session re-matches only a rule changed
	// since. Before the stamp is picked: no rule reads it, so a re-stamp keeps
	// the verdicts, and the floor check below covers the time they took.
	for _, it := range items {
		it.watch = res.watch.Match(it.Title, it.Content, it.Lang)
	}
	stamp := max(time.Now().UTC().Unix(), res.stampFloor.Load())
	if err := o.prepareFeed(items, stamp, pools); err != nil {
		return feedCommit{}, err
	}
	// A session that committed while this one prepared has raised the floor
	// past stamp: re-stamp and re-prepare once, here, rather than leave the
	// re-encode to Append under the write lock (it still covers a commit that
	// lands while this session waits for the lock, or a peer process's, D1).
	if floor := res.stampFloor.Load(); floor > stamp {
		stamp = max(time.Now().UTC().Unix(), floor)
		if err := o.prepareFeed(items, stamp, pools); err != nil {
			return feedCommit{}, err
		}
	}

	var (
		applied   bool
		effective = stamp
		out       feedCommit
		alerts    []notifyAlert
	)
	if err := withDBCtx(context.WithoutCancel(ctx), true, func(ctx context.Context, db *DB) error {
		tx := db.Tx()
		stat := func(keys []string) (map[string]int64, []string, error) { return tx.StatAssets(ctx, keys) }
		a, sizes, err := applyFetched(ctx, db, &rec, stat)
		if err != nil {
			return err
		}
		if applied = a != nil; applied {
			if len(a.items) > 0 {
				preps := make([]*engine.Prepared, len(a.items))
				for i, it := range a.items {
					preps[i] = it.prep
				}
				r, err := tx.Append(ctx, stamp, preps, sizes)
				if err != nil {
					return err
				}
				effective, out.appended = r.Stamp, len(r.IDs)
			}
			day := effective / 86400
			if len(a.stamps) > 0 {
				if err := tx.StampSeen(ctx, a.feed.id, a.stamps, day); err != nil {
					return err
				}
			}
			// The window after the stamps (D92): it flags this response's GUID
			// hashes, a row the stamps just wrote keeping their day, and clears
			// the bit on the feed's last window's other rows. Pool on or off;
			// an empty window (304, empty, stale, or the snapshot's own window,
			// which needs no write) keeps the last one.
			if len(a.window) > 0 {
				if err := tx.SetSeenWindow(ctx, a.feed.id, a.window, day); err != nil {
					return err
				}
			}
			if len(a.stamps) > 0 || len(a.window) > 0 {
				// The flood cap (engine.SeenFeedCap, which counts and trims
				// unflagged rows only, D92) applies only to the feeds stamped in
				// the evicting transaction, so it runs here, in the session that
				// stamped, for this feed alone (D75): the age, dead- and
				// disabled-feed passes walk the whole pool, and closeCycle runs
				// them, once per UTC day (D77).
				if err := tx.EvictSeenCap(ctx, a.feed.id); err != nil {
					return err
				}
			}
			// Only a record the guards kept owes its alert.
			alerts = notifyAlertsFor(&rec)
		}
		// D12: the turn is taken after the session's SQL and before its
		// COMMIT. A COMMIT that then fails returns below, and the deferred
		// hand-off passes the turn on without firing an alert.
		if len(alerts) > 0 {
			turn = takeNotifyTurn()
		}
		return nil
	}); err != nil {
		return feedCommit{}, err
	}

	res.raiseFloor(effective)
	if applied {
		res.committed.Add(1)
		res.consume(rec.feed.ownSources)
		consumed = true
		res.newArticles.Add(int64(out.appended))
	} else {
		res.discarded.Add(1)
		out.discarded = rec.discarded
	}
	if turn != nil {
		out.alert = &alertDelivery{turn: turn, alerts: alerts}
		turn = nil // the delivery passes it on now
	}
	return out, nil
}

// prepareFeed encodes and compresses one feed's new members before its write
// session begins (spec §3.3 step 1, D51, D75): every one carries the feed's
// stamp, through one pooled gzip writer, and its item's watch-rule verdicts
// (D77). Sequential: the fan-out already runs one worker per feed. It takes
// no context on purpose: a fetched feed is never thrown away for a cancelled
// caller (D50); members are pure CPU work over memory.
func (o *FetchCmd) prepareFeed(items []*Item, stamp int64, pools *fetchPools) error {
	if len(items) == 0 {
		return nil
	}
	gz := pools.gz.Get().(*gzip.Writer)
	defer pools.gz.Put(gz)
	for _, it := range items {
		p, err := engine.Prepare(it.articleData(stamp), gz)
		if err != nil {
			return fmt.Errorf("encode article %q of feed %d: %w", it.Title, it.Feed.id, err)
		}
		p.Watch = it.watch
		it.prep = p
	}
	return nil
}

// closeCycle is the cycle end (D75, spec §3.3), run once every worker has
// committed its feed or given up. One write session, under a context the
// caller cannot cancel (D50), appends nothing at the stamp max(now, the
// cycle's floor) — which sets settings.fetched_at, so a quiet cycle still moves
// it, and bumps gen when that stamp equals the stored one (D43) — runs the seen
// pool's full eviction (EvictSeen: age, dead and disabled feeds, a pass that
// runs at the first cycle end of each UTC day of the stamp, D77; its cap
// applies to no feed here, since this session stamps none), runs one budgeted
// expiry pass and requests the one post-COMMIT asset sweep (D47): expiry is
// what can zero a reference, and no feed of the cycle still has an upload in
// flight. Then, outside the write scope and whatever the session's outcome,
// the cycle leaves the process's registry of consumed cache sources (D90):
// when it is the last active cycle, the cache sources the window's committed
// records consumed are removed, minus those a discarded or failed record
// kept. Then, after a committed cycle end only, the FTS5 merge rounds
// (mergeFTSRounds, D78: they merge the segments the cycle's feed sessions
// flushed and the tombstones its expiry left, in short write transactions of
// their own, so neither the feed sessions nor this one pays FTS5's merging
// inside its COMMIT) and the ingest-cache sweep; then the store-wide sweep of
// stale atomic-write leftovers in assets/ (D78), the asset-health summary and
// the cycle's summary line, which is logged whether or not the session
// committed; its error is returned after them.
// The two sweeps run at the first committed cycle end of each UTC day of the
// stamp (D89), the leftover sweep also at a failed one, since their removal
// ages are 72 h (the cache's default window) and 24 h: more often buys
// nothing. The merge rounds, the summaries, the session and the registry
// leave (D90) are not gated.
func (o *FetchCmd) closeCycle(ctx context.Context, res *fetchResults) error {
	stamp := max(time.Now().UTC().Unix(), res.stampFloor.Load())
	day := stamp / 86400
	sweep := day != o.sweptDay
	var s *engine.Store
	err := withDBCtx(context.WithoutCancel(ctx), true, func(ctx context.Context, db *DB) error {
		s = db.store
		tx := db.Tx()
		r, err := tx.Append(ctx, stamp, nil, nil)
		if err != nil {
			return err
		}
		if err := tx.EvictSeen(ctx, r.Stamp/86400); err != nil {
			return err
		}
		if _, err := tx.Expire(ctx, r.Stamp, engine.ExpireBudget); err != nil {
			return err
		}
		db.sweep = true
		return nil
	})
	if res.progress != nil {
		res.progress.finish()
	}
	// D90: the cycle hands its consumed and kept sources to the process's
	// registry and leaves it here, after the last worker and whatever the
	// cycle-end session's outcome: the consumed ones belong to feed sessions
	// that already committed. The last active cycle's leave removes them;
	// while another cycle is active they wait for its end, since one of its
	// feeds may have found the same file and not uploaded it yet. Every cycle
	// end, never behind a once-per-day gate.
	res.leaveCycle()
	// The rounds take the cycle's own context, not a detached one: the
	// --interval loop cancels a cycle only once shutdown's grace period has
	// run out (fetchLoop), `drr fetch` at its signal, and an on-demand cycle
	// when its caller leaves. Each of those stops the rounds after the one in
	// flight, and the next cycle end continues the work; the session above
	// still commits whatever the context (D50).
	if err == nil {
		mergeFTSRounds(ctx, s)
	}

	// The age sweep reclaims what no committed record consumed (the registry
	// removes those, D90) once it is unused past the window: dropped items'
	// media, interrupted-run debris, a declined corrupt asset, the files a
	// discarded or failed record kept and no retry used again. Both cache
	// consumers refresh a file's mtime on reuse, so a failed feed retrying
	// next cycle never loses its cache. Outside the write scope: the walk
	// lstat()s the whole cache and touches no store.
	if err == nil && sweep {
		if n := sweepAssetCache(globals.CacheDir, globals.CacheMaxAge); n > 0 {
			slog.Info("asset cache swept", "removed", n)
		}
	}

	// Atomic-write leftovers a hard-killed process stranded in any shard of
	// assets/ (D78); AssetPut only sweeps the shard it writes into.
	if sweep {
		sweepStoreLeftovers(ctx)
	}

	// Both sweeps run once per UTC day of the stamp (D89): a file or leftover
	// goes only once older than the cache window or 24 h, so a sweep per
	// cycle (every few minutes under --interval) walks the tree for nothing.
	// A failed session leaves the day unspent, so the next committed cycle
	// end runs the cache sweep.
	if err == nil && sweep {
		o.sweptDay = day
	}

	// Aggregate asset-pipeline health: each peek/process failure and each
	// declined corrupt asset already warned per asset, but a systemic cause
	// (webify missing from the service PATH, a broken transcoder) drowns in
	// per-asset noise while every asset silently degrades to an unprocessed
	// original — surface it once per cycle, loudly.
	if a := res.assets; a != nil {
		if pf := a.procFailed.Load(); pf > 0 {
			slog.Warn("asset processing degraded this cycle — check the asset-peek/asset-process commands (PATH?)",
				"failed_commands", pf, "asset_jobs", a.done.Load())
		}
		if c := a.corrupt.Load(); c > 0 {
			slog.Warn("corrupt media assets declined this cycle (published without media)", "count", c)
		}
	}

	// The fetch outcomes count the feeds the fan-out started (a cancelled one
	// was cut before it recorded anything, and ran no session); the session
	// outcomes say what each of the others left in the store, which stands
	// whether or not the cycle end committed.
	slog.Info("fetch complete",
		"new_articles", res.newArticles.Load(),
		"fetched", res.fetched.Load(),
		"failed", res.failed.Load(),
		"cancelled", res.cancelled.Load(),
		"committed", res.committed.Load(),
		"discarded", res.discarded.Load(),
		"errored", res.errored.Load(),
	)
	return err
}

// fetchedFeed pairs a fan-out feed (the snapshot object its worker mutated)
// with the pre-fetch values its write session guards on: the URL the live
// store should still hold, and the fetch state (whose FailStreak is also the
// notify hook's pre-cycle streak) and window fingerprint (D92) that must not
// have moved underneath. applyFetched records why it discarded the record,
// for the worker's report.
type fetchedFeed struct {
	feed        *Feed
	priorURL    string
	priorState  feedFetchState
	priorWindow windowSum
	discarded   string
}

// untouched reports whether the fetch left the snapshot feed as the record
// captured it: no new items, no seen stamps, no window (D92; a fetch whose
// window is the snapshot's still carries it, seenWindowSame), and the URL and
// fetch state from before the fetch. Feed.Fetch leaves a feed so when a
// cancellation cuts its fetch (a shutdown is not a feed fault), and a session
// would write nothing of it and owe no alert; under a cancelled cycle it is
// what tells a cut fetch from one that finished, whatever error an earlier
// cycle left on the feed.
func (r fetchedFeed) untouched() bool {
	ch := r.feed
	return len(ch.newItems) == 0 && len(ch.seenStamps) == 0 && len(ch.seenWindow) == 0 &&
		ch.URL == r.priorURL && fetchState(ch).equal(r.priorState)
}

// appliedFeed is one fan-out record that survived applyFetched's guards: the
// live feed it folded onto, its new items (already repointed at that feed),
// the seen-pool hashes its write session stamps for it and the window it
// sets (D92; empty keeps the feed's last: a 304, empty or stale response, or
// one whose window is the snapshot's, Feed.seenWindowSame).
type appliedFeed struct {
	feed   *Feed
	items  []*Item
	stamps []uint32
	window []uint32
}

// statFunc stats asset keys inside the write transaction: the sizes of the
// keys present, the keys missing, or an I/O error that aborts the session. It
// is the D3 own-key gate (step-2 design §3.5 step 5): a feed's write session
// passes the engine's StatAssets; nil means "no gate" (tests of the other
// guards).
type statFunc func(keys []string) (sizes map[string]int64, missing []string, err error)

// applyFetched folds the lock-free fan-out's result for one feed (D75: a
// feed's own session passes its one record) onto the live feed row this write
// session reads by id, and saves the surviving feed's changed fields. The
// guards are srr's, in srr's order, and every one discards the WHOLE record —
// no items, no seen stamps, no window, no fetch state:
//
//  1. the feed was removed during the fan-out;
//  2. its URL changed during the fan-out (an operator repoint): the results
//     describe a different source;
//  3. another fetch of the same feed advanced its fetch state or moved its
//     window (a GUI single-feed fetch racing the loop): our items were
//     deduped against a superseded window and would re-ingest the winner's
//     articles. The window is compared up to its fingerprint (D92: the
//     count, the sum and the hi16·lo16 product sum of its hashes,
//     windowSum), since a peer that fetched in the same second (LastOK is a
//     unix second) with unmoved validators and only dateless news leaves the
//     fetch state as it found it;
//  4. an asset its own upload step produced (Feed.ownKeys) is gone from
//     assets/ (D3): its articles would reference a missing file. Nothing of
//     the record is kept, so its validators do not advance and the next cycle
//     re-fetches, re-uploads and commits it.
//
// A surviving record adopts the fan-out's fetch state wholesale. Its own
// discovery repoint (the snapshot's URL moved off the pre-fan-out URL) is kept
// only when no other feed holds that URL in this transaction now (D4: a URL an
// earlier commit gave up may be taken, D74, the storage-collapse spec §2.5);
// otherwise the repoint is skipped with a warning, the feed keeps its URL and
// the record still applies. That is what keeps the cycle's sessions from ever
// writing two feeds with one URL, in whatever order they commit.
//
// stat is the D3 gate described at statFunc; the sizes it reports for the
// surviving record's own keys are returned for the session's asset
// accounting, and its I/O error aborts the session (D11), as does any error
// reading the live row other than its absence. A discard is warn-only: it
// returns a nil *appliedFeed and sets its reason on the record
// (fetchedFeed.discarded) for the caller's report and summary.
func applyFetched(ctx context.Context, db *DB, f *fetchedFeed, stat statFunc) (*appliedFeed, map[string]int64, error) {
	sizes := map[string]int64{}
	snap := f.feed
	live, err := db.feedForWrite(ctx, snap.id)
	if errors.Is(err, fs.ErrNotExist) {
		slog.Warn("feed removed during the fan-out; discarding its fetch",
			"feed_id", snap.id, "url", snap.URL)
		f.discarded = "the feed was removed during its fetch"
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	if live.URL != f.priorURL {
		slog.Warn("feed URL repointed during the fan-out; discarding its fetch",
			"feed", live, "fetched_url", f.priorURL, "feed_url", live.URL)
		f.discarded = "the feed's URL changed during its fetch"
		return nil, nil, nil
	}
	advanced := !fetchState(live).equal(f.priorState)
	if !advanced {
		w, err := db.seenWindowSum(ctx, live.id)
		if err != nil {
			return nil, nil, err
		}
		advanced = w != f.priorWindow
	}
	if advanced {
		slog.Warn("another fetch advanced this feed during the fan-out; discarding this cycle's result",
			"feed", live)
		f.discarded = "another fetch of the feed committed first"
		return nil, nil, nil
	}
	if stat != nil && len(snap.ownKeys) > 0 {
		got, missing, err := stat(snap.ownKeys)
		if err != nil {
			return nil, nil, err
		}
		if len(missing) > 0 {
			slog.Warn("an asset this cycle uploaded is gone; discarding the feed's fetch (the next cycle uploads it again)",
				"feed", live, "asset", missing[0], "missing", len(missing))
			f.discarded = "an asset its fetch uploaded is gone"
			return nil, nil, nil
		}
		maps.Copy(sizes, got)
	}
	base := live.clone()
	if snap.URL != live.URL {
		owner, taken, err := db.Tx().FeedIDByURL(ctx, snap.URL)
		if err != nil {
			return nil, nil, err
		}
		if taken && owner != live.id {
			slog.Warn("discovered feed URL belongs to another feed; keeping this feed's URL",
				"feed", live, "discovered_url", snap.URL, "owner_id", owner)
		} else {
			live.URL = snap.URL
		}
	}
	fetchState(snap).applyTo(live)
	// A discovery repoint adopted above keeps every seen row, as any URL
	// change does (D92, SaveFeed): the window too when this response is
	// 304, empty or stale and brings none to replace it.
	if err := db.SaveFeed(ctx, base, live); err != nil {
		return nil, nil, err
	}
	for _, it := range snap.newItems {
		it.Feed = live
	}
	window := snap.seenWindow
	if snap.seenWindowSame {
		window = nil // the live window is the snapshot's: guard 3 compared them
	}
	return &appliedFeed{feed: live, items: snap.newItems, stamps: snap.seenStamps, window: window}, sizes, nil
}

// feedFetchState is the per-feed fetch state a cycle produces: exactly the set
// Feed.Fetch mutates and the feed's write session persists in the feeds row.
// The worker's guard record captures it before the network I/O
// (fetchedFeed.priorState) and the session compares and adopts it. The window
// is not in it (D92: seen rows): the guard compares it beside this state, by
// its fingerprint (fetchedFeed.priorWindow), because two fetches in one
// second can leave LastOK, the validators and the watermark equal.
type feedFetchState struct {
	Watermark    int64
	ETag         string
	LastModified string
	FetchError   string
	LastOK       int64
	FailStreak   int
	LastNew      int64
}

// fetchState projects the per-feed fetch state Feed.Fetch mutates — the
// feedFetchState set — so the guard, the fold and setFeedURL's reset share one
// field list.
func fetchState(ch *Feed) feedFetchState {
	return feedFetchState{
		Watermark:    ch.Watermark,
		ETag:         ch.ETag,
		LastModified: ch.LastModified,
		FetchError:   ch.FetchError,
		LastOK:       ch.LastOK,
		FailStreak:   ch.FailStreak,
		LastNew:      ch.LastNew,
	}
}

// applyTo adopts the state wholesale onto f — the single write-side fold of
// the projection above, shared by applyFetched and setFeedURL's reset (a zero
// feedFetchState IS the fresh-source state), so the field set can't drift.
func (s feedFetchState) applyTo(f *Feed) {
	f.Watermark = s.Watermark
	f.ETag = s.ETag
	f.LastModified = s.LastModified
	f.FetchError = s.FetchError
	f.LastOK = s.LastOK
	f.FailStreak = s.FailStreak
	f.LastNew = s.LastNew
}

// equal reports whether two fetch states are identical — the "did anything
// advance this feed underneath the fan-out" guard of applyFetched.
func (s feedFetchState) equal(o feedFetchState) bool {
	return s.Watermark == o.Watermark &&
		s.ETag == o.ETag &&
		s.LastModified == o.LastModified &&
		s.FetchError == o.FetchError &&
		s.LastOK == o.LastOK &&
		s.FailStreak == o.FailStreak &&
		s.LastNew == o.LastNew
}

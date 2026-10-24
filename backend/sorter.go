package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"slices"
	"sync"
	"time"

	"drr/engine"
)

// The sorting rounds (D136, the categories design §4 and §5.2).
// drr serve sorts the unsorted articles of the last sortWindow in the
// background: once at startup and after every fetch cycle it runs
// (kickSorter at the end of runFetch), one round at a time, never holding a
// fetch slot. A round reads the tree, its version (ctv) and the candidates in
// one read session; each call's articles in a read session of their own;
// makes the call with no session open; and writes the call's verdicts and
// misses in one short write session, which writes nothing when the tree
// moved while the model ran (ApplySorts and RecordMisses compare the version
// inside it). The round then reads the tree again before its next call.
//
// A round makes at most its budget of calls, newest articles first, up to
// sortBatch articles a call; a backlog drains over successive rounds. A
// split's two calls are always made together, so a round starts one only
// with two calls left. The budget is at least sortMinCalls (ruling R19), so
// a round can always follow its probe (below) with a split: with less, a bad
// article's batch-mates would be carried unsplit for as long as articles
// keep arriving, while every round's probe sorted the arrivals and reported
// success.
//
// Isolation and outages. A failed call writes nothing. A temporary API error
// (errCategorizeTransient: a rate limit, a server error or overload, a
// dropped connection, the call's timeout, once the SDK's retries are spent)
// says nothing about the batch, so it ends the round like an outage: no
// split, no miss, and the group the call was trying goes back to the carry
// as it was (a fresh batch held whole). Only a failure the batch can cause
// (a refusal, a max_tokens stop, output that is not the schema's JSON, a
// 400) is isolated, and the round has to tell an article that breaks every
// batch it is in from an outage, which must mark nothing (§4). The rules,
// refining §4's split in halves (D136):
//
//   - A batch that fails is split in halves and both are tried. A half that
//     fails while the other succeeds is at fault: split again, down to one
//     article, whose failure then counts as a miss (RecordMisses: three make
//     it unsortable). Both halves failing is an outage: the round stops.
//   - More generally, two failed calls in a row stop the round as an outage,
//     except that the first half of a split gets its sibling's call unless
//     its failure was temporary.
//   - A lone article tried in a call of its own (one carried over, below, or
//     a batch of one) that fails is counted only when the call right before
//     it succeeded, or once a later call of the round does: alone, its
//     failure looks the same as an outage.
//   - What a round leaves unresolved is carried to the next one, so a bad
//     article is not mixed into a fresh batch and isolated again from
//     scratch, which would hold up a backlog: a failing half the budget left
//     unsplit, the two halves an outage stopped at (each split on its own
//     once a call succeeds, so a second bad article in the other half, which
//     looks like an outage, cannot stall sorting), the articles that failed
//     alone and are not unsortable yet (tried alone again, each before a
//     batch whose success answers for it), and a failed probe (below).
//   - Probe first. When the carry holds a group whose failure no success
//     told from an outage, the round's first call is a probe that the API is
//     up: the newest fresh batch, or else that group sent unchanged. If the
//     probe fails the round stops there and splits nothing, so after its
//     first round (a batch and its halves) an outage costs one call a round
//     however long it lasts, and the carry never fragments: it holds the two
//     halves that first round stopped at and the held batches. It grows by
//     at most one batch a round, the failed probe: the newest articles not
//     carried yet, which are the arrivals or, with a backlog in the window,
//     its next batch. So it never outgrows the window's unsorted articles. A fresh batch that fails as the probe is held: never
//     a probe again (one article in it that breaks every batch would
//     otherwise stop every round), and once a call succeeds the held
//     articles go in full batches. The first round the API answers sorts the
//     two halves in at most four calls (one of them may be the probe) and
//     the rest in full batches. With no fresh article, the probe is a
//     carried group; one that holds a bad article fails every round until an
//     article arrives, marking nothing.
//
// Opt-in (D138). Only a claimed article is sorted: one whose feed, or
// its feed's tag, a source claims, the tree's own (sorted over the whole
// tree, D136's call) or a branch's (below). A plan reads the claimed feeds
// (ClaimedFeeds) and the tree's sources with the tree in its read session,
// and takes its candidates only from those feeds (SortCandidates), so the
// claimed articles are found however many unclaimed ones are newer; it drops
// from the carry, and from what an again run owes, every article no source
// claims any more; and a call reads the claims again when it reads its
// articles and leaves out one claimed nowhere, as it does one that is gone,
// so no request holds an unclaimed article whatever planned it (the
// anti-goal: no hidden spend). With no claim anywhere a round has no work:
// no call and no sorting write (a pending release still writes, below). A
// claim's removal marks a release (the setting crel), and while it is set a
// round first runs its batches (releaseUnclaimed): before the plan, one write
// session per batch on a budget of releaseBatchBudget hits, with no call and
// none of the round's budget spent, until the release is done; one a
// shutdown cut is resumed by the next round from where its walk stood.
// `drr category sort` runs the same rounds, so it releases first too.
//
// Scopes (D137, category_scope.go). A plan reads each article's feed
// and tag (SortSources) in its read session and resolves its scope against
// the tree and claims read there: the holder of its feed's claim, else of its
// tag's, a branch or the tree (engine.NoCategory, sorted over the whole
// tree). Every group a round builds or carries holds one scope, so no call mixes
// them: fresh and held articles are batched per scope, newest first within
// one, the batches ordered by their newest id; a split's halves keep their
// group's scope; and a plan splits each carried group by scope (a source edit
// between rounds moves ctv), each part keeping the group's kind and
// provenness. A scoped call offers only the scope's descendants under a line
// saying the articles belong to the scope, and an empty verdict there is the
// scope itself, never No category. An article whose scope has no live
// children is placed at it by code, after the plan's read session, in write
// sessions of the plan's own of at most sortBatch verdicts each, with no call
// and no budget spent; a round whose plan placed articles reads on while
// budget is left, so placed articles never crowd its calls out. A stale
// placement session makes the round plan again without spending budget, so
// the round's end relies on ctv not moving between each plan's read and its
// placement writes: only continuous operator edits of the tree could keep it
// from ending. A scoped article's misses carry its scope as their
// fallback (RecordMisses), so its SortMissLimit-th miss places it there
// instead of making it unsortable. The isolation rules are blind to scope:
// any call's success tells any lone failure from an outage.
//
// Closed branches (D141, category_scope.go): every call offers,
// and every leaf placement is judged on, its scope's callableTree, which
// leaves out each closed branch's subtree unless the scope is inside it, so
// the articles of a scope whose children are all closed are placed at it by
// code, and a tree-claimed article whose top-level branches are all closed
// on No category, the same way.
//
// A configuration error (errCategorizeConfig: a refused key, billing, an
// unknown model) stops the round and every later one until the process
// restarts; nothing is marked. A cancelled round (shutdown) writes nothing and
// is no failure.

// sortWindow is what a serve round covers: articles fetched in the last
// week (spec §5.2); older ones are sorted only by `drr category sort`.
const sortWindow = 7 * 24 * time.Hour

// sortBatch is the most articles one call sorts (spec §5.1).
const sortBatch = 100

// sortMinCalls is the smallest budget a round takes (ruling R19): its probe
// and one split's two calls.
const sortMinCalls = 3

// releaseBatchBudget is one release batch's budget of hits
// (ReleaseUnclaimedBatch's, D138): engine.ExpireBudget, one slice of
// the write lock, which `make perf`'s release row holds under its ceiling. A
// var so a test reaches several batches with a handful of hits, as
// categoryBatchBudget does.
var releaseBatchBudget = engine.ExpireBudget

// betweenReleaseBatches is a test seam: nil in production. releaseUnclaimed
// calls it after each committed batch that was not the last.
var betweenReleaseBatches func()

// releaseUnclaimed runs a marked release to its end before a round plans
// (D138): while the store marks one (crel), one batch on a budget of
// releaseBatchBudget hits per write session (ReleaseUnclaimedBatch), with no
// call. A batch may release none and still not be done (its window held only
// claimed articles), so it loops until a batch is done, never until one
// releases nothing. Each session reads the marker again first, so a release
// another process finished meanwhile is not walked again from the top. A
// cancelled context stops it between batches, and the next round resumes it
// where the walk stood. One INFO counts the hits it released.
func releaseUnclaimed(ctx context.Context) error {
	var pending bool
	if err := withDBCtx(ctx, false, func(ctx context.Context, db *DB) (err error) {
		pending, err = db.ReleasePending(ctx)
		return err
	}); err != nil {
		return fmt.Errorf("categories: release: %w", err)
	}
	if !pending {
		return nil
	}
	released := 0
	defer func() {
		if released > 0 {
			slog.Info("categories: released articles no source claims", "hits", released)
		}
	}()
	for {
		if ctx.Err() != nil {
			return fmt.Errorf("categories: release: %w", context.Cause(ctx))
		}
		var n int
		var done bool
		if err := withDBCtx(ctx, true, func(ctx context.Context, db *DB) error {
			owed, err := db.ReleasePending(ctx)
			if err != nil || !owed {
				done = true
				return err
			}
			n, done, err = db.ReleaseUnclaimedBatch(ctx, releaseBatchBudget)
			return err
		}); err != nil {
			return fmt.Errorf("categories: release: %w", err)
		}
		released += n
		if done {
			return nil
		}
		if betweenReleaseBatches != nil {
			betweenReleaseBatches()
		}
	}
}

// sorter runs the sorting rounds of one process.
type sorter struct {
	cls   *classifier
	calls int
	// kick asks for a round: buffered, so a kick while a round runs asks
	// for one more, and further kicks fold into it.
	kick chan struct{}

	// roundMu runs one round at a time and guards carry.
	roundMu sync.Mutex
	// carry is what the last round left unresolved, tried first by the next.
	carry []sortGroup

	mu sync.Mutex
	st sortStatus
}

// sortStatus is the sorter's health readout, since the process started.
type sortStatus struct {
	LastOK, LastFailure int64  // unix seconds; 0 = never
	LastError           string // "" after a success
	Failures            int    // consecutive failed rounds
	Config              string // a configuration error that stopped rounds; "" otherwise
	// The calls made and the tokens the API billed for them (input
	// excludes the cached prefix's tokens, as the API reports it).
	Calls                     int64
	InputTokens, OutputTokens int64
}

// procSorter is the process's sorter: set by serve when
// --categorize-key-file is given, before anything that reads it starts.
var procSorter *sorter

// newSorter builds the sorter --categorize-* configures: the budget and the
// classifier, whose key file it reads now (a bad one fails here).
func newSorter(f categorizeFlags) (*sorter, error) {
	if f.CategorizeCalls < sortMinCalls {
		return nil, fmt.Errorf("categorize: --categorize-calls %d: want at least %d, a probe and a split's two calls", f.CategorizeCalls, sortMinCalls)
	}
	cls, err := newClassifier(f)
	if err != nil {
		return nil, err
	}
	return &sorter{cls: cls, calls: f.CategorizeCalls, kick: make(chan struct{}, 1)}, nil
}

// kickSorter asks the process's sorter for a round, without waiting; a no-op
// in a process without one.
func kickSorter() {
	s := procSorter
	if s == nil {
		return
	}
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

// run serves kicks with windowRound, one round at a time, until ctx is done.
// A configuration error stops the rounds until the process restarts.
func (s *sorter) run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.kick:
		}
		if ctx.Err() != nil {
			return
		}
		if s.status().Config != "" {
			continue
		}
		var n int
		var ended bool
		// A panic is the round's failure, not the process's: the goroutine
		// runs outside net/http's recovery. The round never reached its own
		// record then, so the status records it here (D136).
		err := runCycleSafe("sorting round", func() (err error) {
			n, err = s.windowRound(ctx)
			ended = true
			return err
		})
		if !ended {
			s.record(ctx, err)
		}
		if err == nil && n > 0 {
			slog.Info("categories: sorting round", "sorted", n)
		}
	}
}

// windowRound is serve's round: the articles fetched in the last
// sortWindow, newest first, within the sorter's budget.
func (s *sorter) windowRound(ctx context.Context) (int, error) {
	since := time.Now().Add(-sortWindow).Unix()
	var from int64
	var ok bool
	if err := withDBCtx(ctx, false, func(ctx context.Context, db *DB) (err error) {
		from, ok, err = db.SortWindowStart(ctx, since)
		return err
	}); err != nil {
		s.record(ctx, err)
		return 0, err
	}
	upto := int64(math.MaxInt64)
	if !ok {
		// No article is that recent: an empty range, so the round makes no
		// call and drops what it carried, which the window left behind.
		from, upto = 0, -1
	}
	return s.round(ctx, from, upto, s.calls)
}

// round sorts the unsorted articles with ids in [from, upto], newest first,
// in at most calls calls (at least sortMinCalls), and
// returns how many it sorted. Its error is the failure that ended it: an
// outage, a call no later one answered for, a configuration error, a store
// error or the context's.
func (s *sorter) round(ctx context.Context, from, upto int64, calls int) (sorted int, err error) {
	return s.roundOver(ctx, &sortScope{from: from, upto: upto}, calls)
}

// sortScope is the articles a round covers: those with ids in [from, upto]
// not settled under the current tree. An again run (`drr category sort
// --again`, D136) covers the settled ones too: the articles in
// [from, below] are candidates whatever their sorts row says
// (engine.UnheldTreeVersion), and each plan takes the ones it reads from
// there (take): below moves under them, and they are owed a call, candidates
// whatever their sorts row says, until one sends them (sent). So the run
// sends each article of the range once (the isolation rules aside, which
// resend a failing one) and ends, however a plan's calls interleave in id:
// one batch per scope (D137) sends ids of several stretches of the
// range at once, and the budget or a stale write can leave any batch of a
// plan unsent. Above below it is an ordinary range again: an article sent
// but left out of the answer, or whose write a tree edit discarded, is sent
// again until settled, and an article the run carries is kept whatever its
// sorts row says. An article's first miss of the run restarts its count
// (engine.RecordMissesAgain), so each gets SortMissLimit chances in the run,
// counted from zero: one unsortable before the run is pending after its first
// miss, a candidate again, not unsortable again at once behind the run's
// cursor.
type sortScope struct {
	from, upto int64
	again      bool
	below      int64 // again: the highest id no plan of the run has taken yet
	// owed is, in an again run, the articles a plan took and no call has
	// sent yet (D137).
	owed map[int64]bool
	// counted is, in an again run, the articles a miss of the run was
	// written for: their next miss counts on from the run's.
	counted map[int64]bool
}

// againScope is the scope of an again run over [from, upto].
func againScope(from, upto int64) *sortScope {
	return &sortScope{from: from, upto: upto, again: true, below: upto, owed: map[int64]bool{}, counted: map[int64]bool{}}
}

// firstMisses is, in an again run, the ids among misses no miss of the run
// was written for yet, whose count restarts; nil in any other run.
func (sc *sortScope) firstMisses(misses []int64) []int64 {
	if !sc.again {
		return nil
	}
	var out []int64
	for _, id := range misses {
		if !sc.counted[id] {
			out = append(out, id)
		}
	}
	return out
}

// missesWritten records, in an again run, that a committed write counted a
// miss for each of ids.
func (sc *sortScope) missesWritten(ids []int64) {
	if !sc.again {
		return
	}
	for _, id := range ids {
		sc.counted[id] = true
	}
}

// recordMisses counts the misses of ids in db's write session: an again
// run's through RecordMissesAgain, each article's first miss of the run
// starting a fresh count, any other run's through RecordMisses. fallback is
// the scoped ids' scopes, where their last miss places them (D137).
func (sc *sortScope) recordMisses(ctx context.Context, db *DB, tv int64, ids []int64, fallback map[int64]int64) ([]int64, bool, error) {
	if sc.again {
		return db.RecordMissesAgain(ctx, tv, ids, sc.firstMisses(ids), fallback)
	}
	return db.RecordMisses(ctx, tv, ids, fallback)
}

// candidates is up to limit of the scope's candidates under tree version
// tv, newest first, read from the claimed feeds only (D138): the not
// yet settled above below and (again) the owed ones, then (again) every
// article at or below below. An owed article is merged in unread, so it may
// be claimed nowhere now: the plan drops it then (planOnce). It changes
// nothing: a plan takes what it reads (take).
func (sc *sortScope) candidates(ctx context.Context, db *DB, tv int64, limit int, claimed []int64) ([]int64, error) {
	if !sc.again {
		return db.SortCandidates(ctx, sc.from, sc.upto, tv, limit, claimed)
	}
	var out []int64
	if sc.below < sc.upto {
		ids, err := db.SortCandidates(ctx, max(sc.from, sc.below+1), sc.upto, tv, limit, claimed)
		if err != nil {
			return nil, err
		}
		out = ids
	}
	if len(sc.owed) > 0 {
		// Owed ids are above below too: merged in, newest first.
		seen := make(map[int64]bool, len(out))
		for _, id := range out {
			seen[id] = true
		}
		for id := range sc.owed {
			if !seen[id] {
				out = append(out, id)
			}
		}
		slices.SortFunc(out, func(a, b int64) int { return cmp.Compare(b, a) })
		out = out[:min(len(out), limit)]
	}
	if n := limit - len(out); n > 0 && sc.below >= sc.from {
		ids, err := db.SortCandidates(ctx, sc.from, sc.below, engine.UnheldTreeVersion, n, claimed)
		if err != nil {
			return nil, err
		}
		out = append(out, ids...)
	}
	return out, nil
}

// unsettled is up to limit of the scope's candidates under the store's
// current tree and claims, read in db's session: what a run over the scope
// has left to sort (sortRange). An article claimed nowhere is never left.
func (sc *sortScope) unsettled(ctx context.Context, db *DB, limit int) ([]int64, error) {
	tv, err := db.CategoryTreeVersion(ctx)
	if err != nil {
		return nil, err
	}
	claimed, err := db.ClaimedFeeds(ctx)
	if err != nil {
		return nil, err
	}
	return sc.candidates(ctx, db, tv, limit, claimed)
}

// take records, in an again run, a plan's candidates: those at or below
// below are owed a call, and below moves under them.
func (sc *sortScope) take(ids []int64) {
	if !sc.again {
		return
	}
	// below starts at upto, which may be math.MaxInt64: never below+1.
	var lo int64
	took := false
	for _, id := range ids {
		if id <= sc.below {
			sc.owed[id] = true
			if !took || id < lo {
				lo, took = id, true
			}
		}
	}
	if took {
		sc.below = lo - 1
	}
}

// keeps reports whether a carried article id of feed, which a source
// claims (the plan checked, D138), stays a candidate under tv: inside
// the range and, but in an again run, not settled.
func (sc *sortScope) keeps(ctx context.Context, db *DB, id, feed, tv int64) (bool, error) {
	if id < sc.from || id > sc.upto {
		return false, nil
	}
	if sc.again {
		tv = engine.UnheldTreeVersion
	}
	c, err := db.SortCandidates(ctx, id, id, tv, 1, []int64{feed})
	return len(c) == 1, err
}

// addSources adds the source (SortSources) of each of ids that has an
// article and is not in into yet to into, a new map when into is nil, in db's
// session: one read for them all, none for no ids.
func addSources(ctx context.Context, db *DB, ids []int64, into map[int64]engine.ArticleSource) (map[int64]engine.ArticleSource, error) {
	if into == nil {
		into = map[int64]engine.ArticleSource{}
	}
	ids = slices.DeleteFunc(slices.Clone(ids), func(id int64) bool { _, ok := into[id]; return ok })
	if len(ids) == 0 {
		return into, nil
	}
	srcs, err := db.SortSources(ctx, ids)
	if err != nil {
		return nil, err
	}
	maps.Copy(into, srcs)
	return into, nil
}

// sent settles what an again run owes for ids: a call sent them, a plan
// placed them at their scope, or they are gone.
func (sc *sortScope) sent(ids []int64) {
	if !sc.again {
		return
	}
	for _, id := range ids {
		delete(sc.owed, id)
	}
}

// carrying reports whether the last round left anything unresolved.
func (s *sorter) carrying() bool {
	s.roundMu.Lock()
	defer s.roundMu.Unlock()
	return len(s.carry) > 0
}

// roundOver is round over a scope, which an again run's calls move.
func (s *sorter) roundOver(ctx context.Context, sc *sortScope, calls int) (sorted int, err error) {
	s.roundMu.Lock()
	defer s.roundMu.Unlock()
	if c := s.status().Config; c != "" {
		return 0, fmt.Errorf("%w: sorting is stopped until drr restarts: %s", errCategorizeConfig, c)
	}
	if calls < sortMinCalls {
		return 0, fmt.Errorf("sorting round: a budget of %d calls, want at least %d", calls, sortMinCalls)
	}
	// A release goes first (D138): it spends none of the budget, and a
	// failed one fails the round before anything is planned or sent.
	if err := releaseUnclaimed(ctx); err != nil {
		s.record(ctx, err)
		return 0, err
	}
	r := &sortRun{s: s, scope: sc, budget: calls, carry: s.carry}
	err = r.run(ctx)
	s.carry = r.carry
	s.record(ctx, err)
	return r.sorted, err
}

// record updates the status after a round: a success clears the failures, a
// failure counts, and a configuration error stops the rounds. A failure is
// one WARN, logged before the status moves (spec §4: once a round, never per
// article). A round the context cut (a shutdown) changes nothing.
func (s *sorter) record(ctx context.Context, err error) {
	if err != nil && ctx.Err() != nil {
		return
	}
	switch {
	case errors.Is(err, errCategorizeConfig):
		slog.Warn("categories: sorting stopped until drr restarts; fix the configuration", "err", err)
	case err != nil:
		slog.Warn("categories: sorting round failed; its articles stay unsorted for the next round",
			"err", err, "failures", s.status().Failures+1)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().Unix()
	if err == nil {
		s.st.LastOK, s.st.LastError, s.st.Failures = now, "", 0
		return
	}
	s.st.LastFailure, s.st.LastError = now, err.Error()
	s.st.Failures++
	if errors.Is(err, errCategorizeConfig) {
		s.st.Config = err.Error()
	}
}

// account adds one call's usage to the status.
func (s *sorter) account(use classifyUsage) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.st.Calls++
	s.st.InputTokens += use.Input
	s.st.OutputTokens += use.Output
}

// status is a copy of the sorter's health readout.
func (s *sorter) status() sortStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.st
}

// groupKind is what a round knows about a group of articles.
type groupKind int

const (
	// groupFresh: candidates no call failed on; never carried.
	groupFresh groupKind = iota
	// groupFailed: failed as a whole; split it, never resend it whole
	// (unless it is a round's probe).
	groupFailed
	// groupAlone: one article that failed alone, or in a call no success
	// answered for; try it in a call of its own.
	groupAlone
	// groupHeld: a fresh batch that failed as a round's probe, so nothing
	// told its failure from an outage. It is never a probe again, and once a
	// call has succeeded its articles go with the other held ones in full
	// batches.
	groupHeld
)

// sortGroup is a round's unit of work.
type sortGroup struct {
	ids  []int64
	kind groupKind
	// proven: a call of the same round succeeded, so the API was up when
	// the group failed. A carried group that is not makes the next round
	// probe first.
	proven bool
	// scope is the branch every one of ids is sorted within, engine.NoCategory
	// for the whole tree (D137): a group never holds two scopes. A
	// carried group's is the last plan's, which the next plan reads again.
	scope int64
}

// failedGroup is ids of scope that failed: a group to split, or one article
// to try alone.
func failedGroup(ids []int64, scope int64, proven bool) sortGroup {
	if len(ids) == 1 {
		return sortGroup{ids: ids, kind: groupAlone, proven: proven, scope: scope}
	}
	return sortGroup{ids: ids, kind: groupFailed, proven: proven, scope: scope}
}

// suspect is one article of scope to try alone.
func suspect(id, scope int64, proven bool) sortGroup {
	return failedGroup([]int64{id}, scope, proven)
}

// callOutcome is one call's result for the isolation rules.
type callOutcome int

const (
	callOK     callOutcome = iota // answered (written, or discarded as stale)
	callEmpty                     // every article was gone or claimed nowhere: no call made
	callFailed                    // failed; the round goes on
	callOutage                    // failed right after another failure: the round stops
)

// sortRun is one round in progress.
type sortRun struct {
	s      *sorter
	scope  *sortScope
	budget int // calls left
	sorted int

	// The tree the round's calls are made under, and its version.
	tree []treePath
	tv   int64
	// closed and parents are the tree's closed branches and each branch's
	// parent (treeShape), read with it: what callableTree filters a call's
	// tree by (D141).
	closed  map[int64]bool
	parents map[int64]int64
	// scopes is the scope of each article the last plan routed to a call,
	// resolved under tree (D137).
	scopes map[int64]int64
	// stale is set when a write found the tree changed: the round reads it
	// again before its next call.
	stale bool

	queue []sortGroup
	// carry is the groups to try first: the last round's on entry, this
	// round's on exit.
	carry []sortGroup
	// probing: the queue's head is the round's probe (order), whose failure
	// ends the round with nothing split.
	probing bool
	// waiting is the lone articles whose own call failed with no success
	// since; the next successful call's write session counts their misses.
	waiting []int64
	// missed is the articles counted a miss for failing alone this round,
	// which the next round tries alone first.
	missed []int64
	// unanswered counts the lone failures the last drain left in waiting:
	// a round that ends with one has failed (it cannot tell it from an
	// outage).
	unanswered int
	// succeeded: a call of the round succeeded. prevOK: the last call did.
	// prevFailed: the last call failed and nothing has answered for it yet.
	succeeded, prevOK, prevFailed bool
	lastErr                       error
}

// run plans and drains until the round is done: no tree, no work left, the
// budget spent, or a failure; a stale write, or a plan that placed articles
// by code (D137), makes it plan again.
func (r *sortRun) run(ctx context.Context) error {
	for {
		work, placed, err := r.plan(ctx)
		if err != nil {
			return err
		}
		if !work {
			break
		}
		if err := r.drain(ctx); err != nil {
			return err
		}
		// A plan that placed articles by code read fewer for its calls than
		// its budget could take (D137): read on, as after a stale
		// write, while budget is left.
		if (!r.stale && !placed) || r.budget <= 0 {
			break
		}
		r.stale = false
	}
	if r.unanswered > 0 {
		return fmt.Errorf("categorize: an article's call of its own failed and no call next to it succeeded to tell it from an outage: %w", r.lastErr)
	}
	return nil
}

// plan reads the work and orders it (planOnce), and reports whether there
// is work to drain and whether its last read placed articles by code. A
// read that placed every article it read at its scope, and so has nothing
// to call, reads on (D137): placing spends none of the budget, so
// placed articles must not crowd a round's calls out. It ends, as run's
// reading on does: a placed article is settled under the tree, and an again
// run's has left the cursor's reach.
func (r *sortRun) plan(ctx context.Context) (work, placed bool, err error) {
	for {
		n, err := r.planOnce(ctx)
		if err != nil {
			return false, false, err
		}
		if work := len(r.queue) > 0 || r.stale; work || n == 0 {
			return work, n > 0, nil
		}
	}
}

// planOnce reads the tree, its version, the claims and the work in one read
// session: the carried groups (only their ids still unsorted under the tree,
// in the range and claimed, D138), then the other candidates, newest
// first, of the claimed feeds only, and each article's scope (D137), in the
// order order gives; a carried group spanning scopes is split by scope
// (partition). An article claimed nowhere is dropped, and an again run owes
// it nothing more. An article whose scope has no live children a call of it
// may see (callableTree, D141) is set aside and placed at its scope
// in a write session after the read session ends (place), and a tree-claimed
// one whose top-level branches are all closed on No category; placed is how
// many there were. An empty tree is no work, and then
// nothing is called or written (Review Focus 4); so is a tree with no claim
// anywhere, which drops the carry.
func (r *sortRun) planOnce(ctx context.Context) (placed int, err error) {
	carried := r.carry
	r.carry, r.queue = nil, nil
	var took, gone []int64
	var leaf []engine.SortVerdict
	err = withDBCtx(ctx, false, func(ctx context.Context, db *DB) error {
		took, gone, leaf = nil, nil, nil
		cats, err := db.Categories(ctx)
		if err != nil {
			return err
		}
		if r.tree = treePaths(cats); len(r.tree) == 0 {
			return nil
		}
		r.closed, r.parents = treeShape(cats)
		if r.tv, err = db.CategoryTreeVersion(ctx); err != nil {
			return err
		}
		rootTags, rootFeeds, err := db.RootSources(ctx)
		if err != nil {
			return err
		}
		claimed, err := db.ClaimedFeeds(ctx)
		if err != nil {
			return err
		}
		index := newScopeIndex(cats, rootTags, rootFeeds)
		var carriedIDs []int64
		for _, g := range carried {
			carriedIDs = append(carriedIDs, g.ids...)
		}
		srcs, err := addSources(ctx, db, carriedIDs, nil)
		if err != nil {
			return err
		}
		held := map[int64]bool{}
		var kept []sortGroup
		for _, g := range carried {
			var keep []int64
			for _, id := range g.ids {
				if held[id] {
					continue
				}
				// Gone, or claimed nowhere since it was carried
				// (D138): dropped.
				src, live := srcs[id]
				if !live {
					continue
				}
				if _, claimed := index.of(src); !claimed {
					continue
				}
				ok, err := r.scope.keeps(ctx, db, id, src.Feed, r.tv)
				if err != nil {
					return err
				}
				if ok {
					keep = append(keep, id)
					held[id] = true
				}
			}
			if len(keep) > 0 {
				g.ids = keep
				kept = append(kept, g)
			}
		}
		if took, err = r.scope.candidates(ctx, db, r.tv, r.budget*sortBatch, claimed); err != nil {
			return err
		}
		cands := slices.DeleteFunc(slices.Clone(took), func(id int64) bool { return held[id] })
		if srcs, err = addSources(ctx, db, cands, srcs); err != nil {
			return err
		}
		// callable is, per scope, whether a call of it would offer a branch
		// (D141), judged once per scope.
		callable := map[int64]bool{}
		hasCall := func(sc int64) bool {
			ok, seen := callable[sc]
			if !seen {
				ok = len(callableTree(r.tree, r.closed, r.parents, sc)) > 0
				callable[sc] = ok
			}
			return ok
		}
		r.scopes = make(map[int64]int64, len(srcs))
		// routed reports whether id goes to a call: not when it is gone
		// since its candidacy was read (an again run's owed article), nor
		// when no source claims it (an owed article whose claim went since
		// a plan took it, D138), which it adds to gone, nor when a call of
		// its scope would offer nothing, which sets it aside in leaf: at its
		// scope (D137's leaf, judged on the callable tree), or on No
		// category for the whole tree's (an empty verdict, D141).
		routed := func(id int64) bool {
			src, ok := srcs[id]
			if !ok {
				gone = append(gone, id)
				return false
			}
			sc, claimed := index.of(src)
			if !claimed {
				gone = append(gone, id)
				return false
			}
			if !hasCall(sc) {
				v := engine.SortVerdict{ID: id, Categories: []int64{}}
				if sc != engine.NoCategory {
					v.Categories = []int64{sc}
				}
				leaf = append(leaf, v)
				return false
			}
			r.scopes[id] = sc
			return true
		}
		var parts []sortGroup
		for _, g := range kept {
			var ids []int64
			for _, id := range g.ids {
				if routed(id) {
					ids = append(ids, id)
				}
			}
			parts = append(parts, r.partition(g, ids)...)
		}
		var fresh []int64
		for _, id := range cands {
			if routed(id) {
				fresh = append(fresh, id)
			}
		}
		r.queue = r.order(parts, fresh)
		return nil
	})
	if err != nil {
		r.carry = carried
		return 0, err
	}
	if len(r.tree) == 0 {
		r.carry = carried
		return 0, nil
	}
	r.scope.take(took)
	r.scope.sent(gone)
	if len(leaf) == 0 {
		return 0, nil
	}
	if err := r.place(ctx, leaf); err != nil {
		r.carry, r.queue = carried, nil
		return 0, err
	}
	return len(leaf), nil
}

// place writes the verdicts of the articles a plan set aside, whose scope
// has no live children a call of it may see (D137, D141): each at
// its scope, rolled up to the scope's ancestors as any verdict is, or on No
// category for a tree-claimed article whose top-level branches are all
// closed (an empty verdict), with no call. It writes them in
// sessions of at most sortBatch verdicts, as a call's write is, so no
// placement holds the write lock longer however large the budget, and
// ascending by id: ApplySorts reads the hits' top once per session, and an
// ascending session's articles lie above every hit the earlier sessions
// wrote, so the sessions move cgen exactly when one session would (D136's
// rule), never for a fresh window. Each committed session counts its
// articles and settles what an again run owes for them. When the tree moved
// since the plan's read, that session and the rest write nothing and the
// round reads the tree again, as after any stale write; the rest are read
// again then, and an again run still owes them.
func (r *sortRun) place(ctx context.Context, vs []engine.SortVerdict) error {
	slices.SortFunc(vs, func(a, b engine.SortVerdict) int { return cmp.Compare(a.ID, b.ID) })
	for chunk := range slices.Chunk(vs, sortBatch) {
		var applied int
		var stale bool
		if err := withDBCtx(ctx, true, func(ctx context.Context, db *DB) (err error) {
			applied, stale, err = db.ApplySorts(ctx, r.tv, chunk)
			return err
		}); err != nil {
			return err
		}
		if stale {
			r.stale = true
			return nil
		}
		r.sorted += applied
		ids := make([]int64, len(chunk))
		for i, v := range chunk {
			ids[i] = v.ID
		}
		r.scope.sent(ids)
	}
	return nil
}

// scopeOf is the scope the last plan resolved for id (D137).
func (r *sortRun) scopeOf(id int64) int64 {
	if sc, ok := r.scopes[id]; ok {
		return sc
	}
	return engine.NoCategory
}

// byScope splits ids by the scope the last plan resolved: the scopes in the
// order ids first name them, and each one's ids in ids' order.
func (r *sortRun) byScope(ids []int64) ([]int64, map[int64][]int64) {
	var scopes []int64
	by := map[int64][]int64{}
	for _, id := range ids {
		sc := r.scopeOf(id)
		if _, ok := by[sc]; !ok {
			scopes = append(scopes, sc)
		}
		by[sc] = append(by[sc], id)
	}
	return scopes, by
}

// partition is a carried group's ids, all still candidates, split by scope
// (D137): a part per scope, each keeping the group's kind and
// provenness, and a failed group's part of one article that article alone,
// as a carried group cut to one is.
func (r *sortRun) partition(g sortGroup, ids []int64) []sortGroup {
	scopes, by := r.byScope(ids)
	out := make([]sortGroup, 0, len(scopes))
	for _, sc := range scopes {
		if g.kind == groupHeld {
			out = append(out, sortGroup{ids: by[sc], kind: groupHeld, proven: g.proven, scope: sc})
		} else {
			out = append(out, failedGroup(by[sc], sc, g.proven))
		}
	}
	return out
}

// batches chunks ids, newest first, into calls of kind holding one scope
// each (D137): at most sortBatch ids a call, newest first within a
// scope, and the batches in the order of their newest id, so the newest
// articles still go first.
func (r *sortRun) batches(ids []int64, kind groupKind) []sortGroup {
	scopes, by := r.byScope(ids)
	var out []sortGroup
	for _, sc := range scopes {
		for b := range slices.Chunk(by[sc], sortBatch) {
			out = append(out, sortGroup{ids: b, kind: kind, scope: sc})
		}
	}
	slices.SortFunc(out, func(a, b sortGroup) int { return cmp.Compare(b.ids[0], a.ids[0]) })
	return out
}

// order is a plan's queue. When a carried group is not proven and no call
// of the round has succeeded yet, the first call is a probe that the API is
// up: the newest fresh batch, or else the first such group, sent unchanged
// (a held one only when no other is left). Then each lone article, followed
// by a group whose success can answer for it; the failed groups; the held
// articles in full batches; the fresh batches. Fresh and held batches hold
// one scope each (batches).
func (r *sortRun) order(kept []sortGroup, cands []int64) []sortGroup {
	fresh := r.batches(cands, groupFresh)
	notProven := func(g sortGroup) bool { return !g.proven }
	r.probing = !r.succeeded && slices.ContainsFunc(kept, notProven)
	var queue []sortGroup
	if r.probing {
		if len(fresh) > 0 {
			queue, fresh = append(queue, fresh[0]), fresh[1:]
		} else {
			i := slices.IndexFunc(kept, func(g sortGroup) bool { return !g.proven && g.kind != groupHeld })
			if i < 0 {
				i = slices.IndexFunc(kept, notProven)
			}
			queue = append(queue, kept[i])
			kept = slices.Delete(slices.Clone(kept), i, i+1)
		}
	}
	var lone, groups []sortGroup
	var heldIDs []int64
	for _, g := range kept {
		switch g.kind {
		case groupAlone:
			lone = append(lone, g)
		case groupFailed:
			groups = append(groups, g)
		case groupHeld:
			heldIDs = append(heldIDs, g.ids...)
		}
	}
	slices.Sort(heldIDs)
	slices.Reverse(heldIDs)
	groups = append(groups, r.batches(heldIDs, groupHeld)...)
	groups = append(groups, fresh...)
	for i, g := range lone {
		queue = append(queue, g)
		if i < len(groups) {
			queue = append(queue, groups[i])
		}
	}
	if len(groups) > len(lone) {
		queue = append(queue, groups[len(lone):]...)
	}
	return queue
}

// drain works through the queue until it is empty, the budget is spent, a
// write went stale or the round fails, then carries what is left unresolved.
func (r *sortRun) drain(ctx context.Context) (err error) {
	defer r.keepUnresolved()
	for len(r.queue) > 0 && !r.stale {
		g := r.queue[0]
		if r.probing {
			if r.budget < 1 {
				return nil
			}
			r.queue = r.queue[1:]
			out, err := r.call(ctx, g, false)
			if err != nil {
				return err
			}
			switch out {
			case callOK:
				r.probing = false
			case callFailed, callOutage:
				// Nothing is split: carry the probe as it was, a fresh
				// batch held.
				if g.kind == groupFresh {
					g.kind = groupHeld
				}
				g.proven = false
				r.carry = append(r.carry, g)
				return fmt.Errorf("categorize: the round's first call failed, so it stops with nothing split until a call succeeds: %w", r.lastErr)
			}
			continue
		}
		if g.kind == groupFailed {
			if r.budget < 2 {
				// A split takes two calls: the next round makes them.
				r.carry = append(r.carry, g)
				r.queue = r.queue[1:]
				continue
			}
			r.queue = r.queue[1:]
			if err := r.split(ctx, g); err != nil {
				return err
			}
			continue
		}
		if r.budget < 1 {
			return nil
		}
		r.queue = r.queue[1:]
		answered := r.prevOK
		out, err := r.call(ctx, g, false)
		if err != nil {
			return err
		}
		switch out {
		case callFailed:
			switch {
			case len(g.ids) > 1:
				r.queue = slices.Insert(r.queue, 0, failedGroup(g.ids, g.scope, r.succeeded))
			case answered:
				// The call right before succeeded: the failure is the
				// article's.
				r.prevFailed = false
				if err := r.missAlone(ctx, g.ids[0]); err != nil {
					return err
				}
			default:
				r.waiting = append(r.waiting, g.ids[0])
			}
		case callOutage:
			if len(g.ids) == 1 {
				r.carry = append(r.carry, suspect(g.ids[0], g.scope, false))
			} else {
				r.carry = append(r.carry, sortGroup{ids: g.ids, kind: groupHeld, scope: g.scope})
			}
			return r.outage()
		}
	}
	return nil
}

// split tries both halves of a group that failed whole and acts on the
// pair: one half failing is that half's fault, both failing an outage. A
// temporary error on either half is an outage too, which counts nothing.
// The halves keep the group's scope.
func (r *sortRun) split(ctx context.Context, g sortGroup) error {
	h1, h2 := g.ids[:len(g.ids)/2], g.ids[len(g.ids)/2:]
	half := func(ids []int64) sortGroup { return sortGroup{ids: ids, kind: g.kind, scope: g.scope} }
	o1, err := r.call(ctx, half(h1), true)
	if err != nil {
		return err
	}
	if o1 == callOutage {
		// A temporary error: the group goes back to the carry as it was,
		// unsplit, and h2 is not called.
		r.carry = append(r.carry, g)
		return r.outage()
	}
	if o1 == callFailed && len(h1) == 1 {
		// The sibling's success, if it comes, counts the miss in its own
		// write session.
		r.waiting = append(r.waiting, h1[0])
	}
	o2, err := r.call(ctx, half(h2), false)
	if err != nil {
		return err
	}
	switch {
	case o2 == callOutage:
		// Nothing told these failures from an outage, or h2's was
		// temporary. A failed h1 is carried (one article is waiting
		// already); h1's success answers for the group's failure, so h2 is
		// carried proven, to be split without a probe.
		if o1 == callFailed && len(h1) > 1 {
			r.carry = append(r.carry, failedGroup(h1, g.scope, false))
		}
		r.carry = append(r.carry, failedGroup(h2, g.scope, o1 == callOK))
		return r.outage()
	case o1 == callFailed:
		// h2 answered for h1, or (all of h2 gone) nothing did; one article
		// is waiting either way.
		if len(h1) > 1 {
			r.queue = slices.Insert(r.queue, 0, failedGroup(h1, g.scope, r.succeeded))
		}
	case o2 == callFailed && o1 == callOK:
		// h1's success answers for h2.
		r.prevFailed = false
		if len(h2) == 1 {
			return r.missAlone(ctx, h2[0])
		}
		r.queue = slices.Insert(r.queue, 0, failedGroup(h2, g.scope, true))
	case o2 == callFailed:
		// All of h1 was gone: nothing answered for h2.
		if len(h2) == 1 {
			r.waiting = append(r.waiting, h2[0])
		} else {
			r.queue = slices.Insert(r.queue, 0, failedGroup(h2, g.scope, r.succeeded))
		}
	}
	return nil
}

// outage is the error of a round that two failed calls in a row, or a
// temporary error, stopped.
func (r *sortRun) outage() error {
	if errors.Is(r.lastErr, errCategorizeTransient) {
		return fmt.Errorf("categorize: the round stops as an outage and marks nothing: %w", r.lastErr)
	}
	return fmt.Errorf("categorize: two calls in a row failed, so the round stops as an outage and marks nothing: %w", r.lastErr)
}

// call sorts g's articles in one call under the round's tree, or under its
// scope's subtree (callTree): it builds their articles in a read session,
// calls the API with no session open, and on an answer writes it (write).
// It reads the claims again when it reads the articles and leaves out one
// claimed nowhere (the call-time claim filter, D138). first marks the first half of a split, whose failure never stops the
// round unless it is temporary. A cancelled context, a configuration error
// and a store error are returned as errors; a failed call is an outcome, and
// a temporary one (errCategorizeTransient) is always callOutage: it says
// nothing about the batch.
func (r *sortRun) call(ctx context.Context, g sortGroup, first bool) (callOutcome, error) {
	if err := ctx.Err(); err != nil {
		return 0, fmt.Errorf("sorting round: %w", context.Cause(ctx))
	}
	tree, scope, err := r.callTree(g.scope)
	if err != nil {
		return 0, err
	}
	var arts []sortArticle
	if err := withDBCtx(ctx, false, func(ctx context.Context, db *DB) (err error) {
		if arts, err = db.sortArticles(ctx, g.ids); err != nil || len(arts) == 0 {
			return err
		}
		arts, err = claimedArticles(ctx, db, arts)
		return err
	}); err != nil {
		return 0, err
	}
	if len(arts) == 0 {
		return callEmpty, nil
	}
	r.scope.sent(g.ids)
	r.budget--
	verdicts, use, err := r.s.cls.classify(ctx, tree, scope, arts)
	r.s.account(use)
	if err != nil {
		// A shutdown's cancellation is no failure of the batch: nothing is
		// isolated or counted.
		if ctx.Err() != nil {
			return 0, fmt.Errorf("sorting round: %w", context.Cause(ctx))
		}
		if errors.Is(err, errCategorizeConfig) {
			return 0, err
		}
		r.lastErr, r.prevOK = err, false
		outage := errors.Is(err, errCategorizeTransient) || (r.prevFailed && !first)
		r.prevFailed = true
		if outage {
			return callOutage, nil
		}
		return callFailed, nil
	}
	r.succeeded, r.prevOK, r.prevFailed = true, true, false
	if err := ctx.Err(); err != nil {
		return 0, fmt.Errorf("sorting round: %w", context.Cause(ctx))
	}
	return callOK, r.write(ctx, arts, verdicts, g.scope)
}

// callTree is what a call of scope offers: its callableTree (D141),
// which for an unscoped one is the round's tree less its closed subtrees,
// else the scope's subtree less the closed ones it is not inside, with the
// scope's branch (D137). A plan routes to a call only a scope whose
// callable tree holds a branch, read with the tree the round's calls are
// made under, so a scope missing from it, or with nothing callable in it, is
// an invariant broken: an error that fails the round, never an empty-tree
// call whose failure isolation would count against the group's articles.
func (r *sortRun) callTree(scope int64) ([]treePath, *treePath, error) {
	tree := callableTree(r.tree, r.closed, r.parents, scope)
	if scope == engine.NoCategory {
		if len(tree) == 0 {
			return nil, nil, errors.New("sorting round: the whole tree's call has no open branch in the round's tree: a group was routed under another tree")
		}
		return tree, nil, nil
	}
	b, ok := scopeBranch(r.tree, scope)
	if !ok || len(tree) == 0 {
		return nil, nil, fmt.Errorf("sorting round: scope %d is not a branch with children in the round's tree (present %v): a group was routed under another tree", scope, ok)
	}
	return tree, &b, nil
}

// claimedArticles is arts less those no source claims now, read in db's
// session (D138): a call leaves out an article whose claim went since
// its plan, as it does one that is gone, so a request never holds an
// unclaimed article, whatever the round planned before the edit (a claim's
// removal moves ctv, so the call's write is stale and the round plans again).
func claimedArticles(ctx context.Context, db *DB, arts []sortArticle) ([]sortArticle, error) {
	ids := make([]int64, len(arts))
	for i, a := range arts {
		ids[i] = a.ID
	}
	srcs, err := db.SortSources(ctx, ids)
	if err != nil {
		return nil, err
	}
	claimed, err := db.ClaimedFeeds(ctx)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(arts, func(a sortArticle) bool {
		src, ok := srcs[a.ID]
		if !ok {
			return true // gone since sortArticles read it
		}
		_, found := slices.BinarySearch(claimed, src.Feed) // ascending
		return !found
	}), nil
}

// fallback is the miss fallback of ids (D137): each scoped one's
// scope, where its SortMissLimit-th miss places it instead of making it
// unsortable; nil when none is scoped.
func (r *sortRun) fallback(ids []int64) map[int64]int64 {
	var out map[int64]int64
	for _, id := range ids {
		if sc := r.scopeOf(id); sc != engine.NoCategory {
			if out == nil {
				out = map[int64]int64{}
			}
			out[id] = sc
		}
	}
	return out
}

// placedAtScope is, of the ids fallback covers, those the write session's
// misses just placed at their scope (D137), ascending: still there
// and settled under tv, as a placed article is (sorted) and a pending one is
// not. It reads in the write session that counted the misses, after them:
// the articles' feeds in one read, then one candidate probe each, on its
// own feed (D138: candidates are read by feed).
func placedAtScope(ctx context.Context, db *DB, tv int64, fallback map[int64]int64) ([]int64, error) {
	if len(fallback) == 0 {
		return nil, nil
	}
	srcs, err := db.SortSources(ctx, slices.Collect(maps.Keys(fallback)))
	if err != nil {
		return nil, err
	}
	var out []int64
	for id, src := range srcs {
		pending, err := db.SortCandidates(ctx, id, id, tv, 1, []int64{src.Feed})
		if err != nil {
			return nil, err
		}
		if len(pending) == 0 {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out, nil
}

// write is one answered call's write session: the verdicts, then the misses,
// which are the articles the answer left out and the lone failures this
// success answers for. In a call of a scope, an empty verdict is the scope
// itself, never No category, and a scoped miss carries its scope as its
// fallback (D137); an article a miss placed counts as sorted. When
// the tree moved meanwhile, nothing is written and the round reads the tree
// again.
func (r *sortRun) write(ctx context.Context, arts []sortArticle, verdicts map[int64][]int64, scope int64) error {
	vs := make([]engine.SortVerdict, 0, len(arts))
	var misses []int64
	for _, a := range arts {
		cats, ok := verdicts[a.ID]
		if !ok {
			misses = append(misses, a.ID)
			continue
		}
		if len(cats) == 0 && scope != engine.NoCategory {
			// No sub-branch fits: the article belongs to its scope.
			cats = []int64{scope}
		}
		vs = append(vs, engine.SortVerdict{ID: a.ID, Categories: cats})
	}
	alone := r.waiting
	misses = append(misses, alone...)
	fallback := r.fallback(misses)
	var applied int
	var unsortable, placed []int64
	var stale bool
	if err := withDBCtx(ctx, true, func(ctx context.Context, db *DB) (err error) {
		if applied, stale, err = db.ApplySorts(ctx, r.tv, vs); err != nil || stale {
			return err
		}
		if unsortable, stale, err = r.scope.recordMisses(ctx, db, r.tv, misses, fallback); err != nil || stale {
			return err
		}
		placed, err = placedAtScope(ctx, db, r.tv, fallback)
		return err
	}); err != nil {
		return err
	}
	if stale {
		r.stale = true
		return nil
	}
	r.scope.missesWritten(misses)
	r.sorted += applied + len(placed)
	r.waiting = nil
	r.missedAlone(alone, unsortable, placed)
	return nil
}

// missAlone counts a miss for one article that failed alone next to a
// success, in a write session of its own.
func (r *sortRun) missAlone(ctx context.Context, id int64) error {
	ids := []int64{id}
	fallback := r.fallback(ids)
	var unsortable, placed []int64
	var stale bool
	if err := withDBCtx(ctx, true, func(ctx context.Context, db *DB) (err error) {
		if unsortable, stale, err = r.scope.recordMisses(ctx, db, r.tv, ids, fallback); err != nil || stale {
			return err
		}
		placed, err = placedAtScope(ctx, db, r.tv, fallback)
		return err
	}); err != nil {
		return err
	}
	if stale {
		// The miss was against the old tree: try the article alone again.
		r.stale = true
		r.carry = append(r.carry, suspect(id, r.scopeOf(id), true))
		return nil
	}
	r.scope.missesWritten(ids)
	r.sorted += len(placed)
	r.missedAlone(ids, unsortable, placed)
	return nil
}

// missedAlone records the articles a miss was counted for after failing
// alone, WARNs once naming those now unsortable (spec §4), and keeps the
// others to try alone first next round, but for those the miss placed at
// their scope (D137): they are sorted, and an again run, which keeps
// whatever it carries, would send them again.
func (r *sortRun) missedAlone(ids, unsortable, placed []int64) {
	if len(unsortable) > 0 {
		slog.Warn("categories: articles unsortable: the model gave no usable verdict for them", "ids", unsortable)
	}
	for _, id := range ids {
		if !slices.Contains(unsortable, id) && !slices.Contains(placed, id) {
			r.missed = append(r.missed, id)
		}
	}
}

// keepUnresolved moves what the drain leaves into carry: the queue's failed,
// lone and held groups (its fresh batches are candidates again anyway), the
// unanswered lone failures, and the articles missed alone.
func (r *sortRun) keepUnresolved() {
	for _, g := range r.queue {
		if g.kind != groupFresh {
			r.carry = append(r.carry, g)
		}
	}
	r.unanswered = len(r.waiting)
	for _, id := range r.waiting {
		r.carry = append(r.carry, suspect(id, r.scopeOf(id), false))
	}
	for _, id := range r.missed {
		r.carry = append(r.carry, suspect(id, r.scopeOf(id), true))
	}
	r.queue, r.waiting, r.missed = nil, nil, nil
}

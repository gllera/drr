package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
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
// (engine.UnheldTreeVersion), and every call lowers below past the articles
// it sends, so the run sends each article of the range once (the isolation
// rules aside, which resend a failing one) and ends. Above below it is an
// ordinary range again: an article sent but left out of the answer, or whose
// write a tree edit discarded, is sent again until settled, and an article
// the run carries is kept whatever its sorts row says. An article's first
// miss of the run restarts its count (engine.RecordMissesAgain), so each
// gets SortMissLimit chances in the run, counted from zero: one unsortable
// before the run is pending after its first miss, a candidate again, not
// unsortable again at once behind the run's cursor.
type sortScope struct {
	from, upto int64
	again      bool
	below      int64 // again: the highest id the run has not sent yet
	// counted is, in an again run, the articles a miss of the run was
	// written for: their next miss counts on from the run's.
	counted map[int64]bool
}

// againScope is the scope of an again run over [from, upto].
func againScope(from, upto int64) *sortScope {
	return &sortScope{from: from, upto: upto, again: true, below: upto, counted: map[int64]bool{}}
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
// starting a fresh count, any other run's through RecordMisses.
func (sc *sortScope) recordMisses(ctx context.Context, db *DB, tv int64, ids []int64) ([]int64, bool, error) {
	if sc.again {
		return db.RecordMissesAgain(ctx, tv, ids, sc.firstMisses(ids))
	}
	return db.RecordMisses(ctx, tv, ids)
}

// candidates is up to limit of the scope's candidates under tree version
// tv, newest first: the not yet settled above below, then (again) every
// article at or below it.
func (sc *sortScope) candidates(ctx context.Context, db *DB, tv int64, limit int) ([]int64, error) {
	if !sc.again {
		return db.SortCandidates(ctx, sc.from, sc.upto, tv, limit)
	}
	var out []int64
	if sc.below < sc.upto {
		ids, err := db.SortCandidates(ctx, max(sc.from, sc.below+1), sc.upto, tv, limit)
		if err != nil {
			return nil, err
		}
		out = ids
	}
	if n := limit - len(out); n > 0 && sc.below >= sc.from {
		ids, err := db.SortCandidates(ctx, sc.from, sc.below, engine.UnheldTreeVersion, n)
		if err != nil {
			return nil, err
		}
		out = append(out, ids...)
	}
	return out, nil
}

// keeps reports whether a carried article id stays a candidate under tv:
// inside the range and, but in an again run, not settled.
func (sc *sortScope) keeps(ctx context.Context, db *DB, id, tv int64) (bool, error) {
	if id < sc.from || id > sc.upto {
		return false, nil
	}
	if sc.again {
		tv = engine.UnheldTreeVersion
	}
	c, err := db.SortCandidates(ctx, id, id, tv, 1)
	return len(c) == 1, err
}

// sent lowers an again run's below past ids, a call's articles (never
// empty).
func (sc *sortScope) sent(ids []int64) {
	if !sc.again {
		return
	}
	if lo := slices.Min(ids); lo <= sc.below {
		sc.below = lo - 1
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
}

// failedGroup is ids that failed: a group to split, or one article to try
// alone.
func failedGroup(ids []int64, proven bool) sortGroup {
	if len(ids) == 1 {
		return sortGroup{ids: ids, kind: groupAlone, proven: proven}
	}
	return sortGroup{ids: ids, kind: groupFailed, proven: proven}
}

// suspect is one article to try alone.
func suspect(id int64, proven bool) sortGroup { return failedGroup([]int64{id}, proven) }

// callOutcome is one call's result for the isolation rules.
type callOutcome int

const (
	callOK     callOutcome = iota // answered (written, or discarded as stale)
	callEmpty                     // every article was gone: no call made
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
// budget spent, or a failure; a stale write makes it plan again.
func (r *sortRun) run(ctx context.Context) error {
	for {
		work, err := r.plan(ctx)
		if err != nil {
			return err
		}
		if !work {
			break
		}
		if err := r.drain(ctx); err != nil {
			return err
		}
		if !r.stale || r.budget <= 0 {
			break
		}
		r.stale = false
	}
	if r.unanswered > 0 {
		return fmt.Errorf("categorize: an article's call of its own failed and no call next to it succeeded to tell it from an outage: %w", r.lastErr)
	}
	return nil
}

// plan reads the tree, its version and the work in one read session: the
// carried groups (only their ids still unsorted under the tree and in the
// range), then the other candidates, newest first, in the order order
// gives. It reports false when there is nothing to do; an empty tree is no
// work, and then nothing is called or written (Review Focus 4).
func (r *sortRun) plan(ctx context.Context) (bool, error) {
	carried := r.carry
	r.carry, r.queue = nil, nil
	err := withDBCtx(ctx, false, func(ctx context.Context, db *DB) error {
		cats, err := db.Categories(ctx)
		if err != nil {
			return err
		}
		if r.tree = treePaths(cats); len(r.tree) == 0 {
			return nil
		}
		if r.tv, err = db.CategoryTreeVersion(ctx); err != nil {
			return err
		}
		held := map[int64]bool{}
		var kept []sortGroup
		for _, g := range carried {
			var ids []int64
			for _, id := range g.ids {
				if held[id] {
					continue
				}
				keep, err := r.scope.keeps(ctx, db, id, r.tv)
				if err != nil {
					return err
				}
				if keep {
					ids = append(ids, id)
					held[id] = true
				}
			}
			switch {
			case len(ids) == 0:
				continue
			case g.kind == groupHeld:
				g.ids = ids
			default:
				g = failedGroup(ids, g.proven)
			}
			kept = append(kept, g)
		}
		cands, err := r.scope.candidates(ctx, db, r.tv, r.budget*sortBatch)
		if err != nil {
			return err
		}
		r.queue = r.order(kept, slices.DeleteFunc(cands, func(id int64) bool { return held[id] }))
		return nil
	})
	if err != nil {
		r.carry = carried
		return false, err
	}
	if len(r.tree) == 0 {
		r.carry = carried
		return false, nil
	}
	return len(r.queue) > 0, nil
}

// order is a plan's queue. When a carried group is not proven and no call
// of the round has succeeded yet, the first call is a probe that the API is
// up: the newest fresh batch, or else the first such group, sent unchanged
// (a held one only when no other is left). Then each lone article, followed
// by a group whose success can answer for it; the failed groups; the held
// articles in full batches; the fresh batches.
func (r *sortRun) order(kept []sortGroup, cands []int64) []sortGroup {
	var fresh []sortGroup
	for b := range slices.Chunk(cands, sortBatch) {
		fresh = append(fresh, sortGroup{ids: b})
	}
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
	for b := range slices.Chunk(heldIDs, sortBatch) {
		groups = append(groups, sortGroup{ids: b, kind: groupHeld})
	}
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
			out, err := r.call(ctx, g.ids, false)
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
		out, err := r.call(ctx, g.ids, false)
		if err != nil {
			return err
		}
		switch out {
		case callFailed:
			switch {
			case len(g.ids) > 1:
				r.queue = slices.Insert(r.queue, 0, failedGroup(g.ids, r.succeeded))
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
				r.carry = append(r.carry, suspect(g.ids[0], false))
			} else {
				r.carry = append(r.carry, sortGroup{ids: g.ids, kind: groupHeld})
			}
			return r.outage()
		}
	}
	return nil
}

// split tries both halves of a group that failed whole and acts on the
// pair: one half failing is that half's fault, both failing an outage. A
// temporary error on either half is an outage too, which counts nothing.
func (r *sortRun) split(ctx context.Context, g sortGroup) error {
	h1, h2 := g.ids[:len(g.ids)/2], g.ids[len(g.ids)/2:]
	o1, err := r.call(ctx, h1, true)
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
	o2, err := r.call(ctx, h2, false)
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
			r.carry = append(r.carry, failedGroup(h1, false))
		}
		r.carry = append(r.carry, failedGroup(h2, o1 == callOK))
		return r.outage()
	case o1 == callFailed:
		// h2 answered for h1, or (all of h2 gone) nothing did; one article
		// is waiting either way.
		if len(h1) > 1 {
			r.queue = slices.Insert(r.queue, 0, failedGroup(h1, r.succeeded))
		}
	case o2 == callFailed && o1 == callOK:
		// h1's success answers for h2.
		r.prevFailed = false
		if len(h2) == 1 {
			return r.missAlone(ctx, h2[0])
		}
		r.queue = slices.Insert(r.queue, 0, failedGroup(h2, true))
	case o2 == callFailed:
		// All of h1 was gone: nothing answered for h2.
		if len(h2) == 1 {
			r.waiting = append(r.waiting, h2[0])
		} else {
			r.queue = slices.Insert(r.queue, 0, failedGroup(h2, r.succeeded))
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

// call sorts ids in one call under the round's tree: it builds their
// articles in a read session, calls the API with no session open, and on an
// answer writes it (write). first marks the first half of a split, whose
// failure never stops the round unless it is temporary. A cancelled context,
// a configuration error and a store error are returned as errors; a failed
// call is an outcome, and a temporary one (errCategorizeTransient) is always
// callOutage: it says nothing about the batch.
func (r *sortRun) call(ctx context.Context, ids []int64, first bool) (callOutcome, error) {
	if err := ctx.Err(); err != nil {
		return 0, fmt.Errorf("sorting round: %w", context.Cause(ctx))
	}
	var arts []sortArticle
	if err := withDBCtx(ctx, false, func(ctx context.Context, db *DB) (err error) {
		arts, err = db.sortArticles(ctx, ids)
		return err
	}); err != nil {
		return 0, err
	}
	if len(arts) == 0 {
		return callEmpty, nil
	}
	r.scope.sent(ids)
	r.budget--
	verdicts, use, err := r.s.cls.classify(ctx, r.tree, arts)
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
	return callOK, r.write(ctx, arts, verdicts)
}

// write is one answered call's write session: the verdicts, then the misses,
// which are the articles the answer left out and the lone failures this
// success answers for. When the tree moved meanwhile, nothing is written and
// the round reads the tree again.
func (r *sortRun) write(ctx context.Context, arts []sortArticle, verdicts map[int64][]int64) error {
	vs := make([]engine.SortVerdict, 0, len(arts))
	var misses []int64
	for _, a := range arts {
		if cats, ok := verdicts[a.ID]; ok {
			vs = append(vs, engine.SortVerdict{ID: a.ID, Categories: cats})
		} else {
			misses = append(misses, a.ID)
		}
	}
	alone := r.waiting
	misses = append(misses, alone...)
	var applied int
	var unsortable []int64
	var stale bool
	if err := withDBCtx(ctx, true, func(ctx context.Context, db *DB) (err error) {
		if applied, stale, err = db.ApplySorts(ctx, r.tv, vs); err != nil || stale {
			return err
		}
		unsortable, stale, err = r.scope.recordMisses(ctx, db, r.tv, misses)
		return err
	}); err != nil {
		return err
	}
	if stale {
		r.stale = true
		return nil
	}
	r.scope.missesWritten(misses)
	r.sorted += applied
	r.waiting = nil
	r.missedAlone(alone, unsortable)
	return nil
}

// missAlone counts a miss for one article that failed alone next to a
// success, in a write session of its own.
func (r *sortRun) missAlone(ctx context.Context, id int64) error {
	var unsortable []int64
	var stale bool
	if err := withDBCtx(ctx, true, func(ctx context.Context, db *DB) (err error) {
		unsortable, stale, err = r.scope.recordMisses(ctx, db, r.tv, []int64{id})
		return err
	}); err != nil {
		return err
	}
	if stale {
		// The miss was against the old tree: try the article alone again.
		r.stale = true
		r.carry = append(r.carry, suspect(id, true))
		return nil
	}
	r.scope.missesWritten([]int64{id})
	r.missedAlone([]int64{id}, unsortable)
	return nil
}

// missedAlone records the articles a miss was counted for after failing
// alone, WARNs once naming those now unsortable (spec §4), and keeps the
// others to try alone first next round.
func (r *sortRun) missedAlone(ids, unsortable []int64) {
	if len(unsortable) > 0 {
		slog.Warn("categories: articles unsortable: the model gave no usable verdict for them", "ids", unsortable)
	}
	for _, id := range ids {
		if !slices.Contains(unsortable, id) {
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
		r.carry = append(r.carry, suspect(id, false))
	}
	for _, id := range r.missed {
		r.carry = append(r.carry, suspect(id, true))
	}
	r.queue, r.waiting, r.missed = nil, nil, nil
}

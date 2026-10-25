package main

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/anthropics/anthropic-sdk-go"

	"drr/aitx"
	"drr/engine"
	"drr/internal/jsonx"
)

// The batcher (D158, spec §5.3–§5.6): a goroutine of every drr
// serve that turns the summary queue into Message Batches and their answers
// into late summaries. A batch-mode fetch stores a ticked feed's new articles
// without "s" and queues them in their feed's COMMIT; the batcher, every
// summaryBatchPoll, syncs the persisted day count, prunes the queue, receives
// the open batches that have ended, reserves what the still open ones may
// cost against the day's cap, and in batch mode sends the unsent rows as one
// batch at most every summary-batch-every, cut to what is left of the day.
//
// Without a key it only prunes, so a queue nothing sends is bounded by
// summaryQueueMaxAge; in batch mode it also says once why the waiting rows
// are not sent (R14), as it does for a missing summary transform. It
// receives in either mode whenever the engine is usable, so a switch back to
// live still collects the batches already sent.
// Every API call runs outside every session; an answer is checked and
// rendered outside them too (Answer, summaryCard, SummarizedMember), and its
// write is a short session of at most summaryApplyChunk articles
// (Tx.SetSummary), never inside a feed's.
//
// A row is sent at most summaryMaxSends times, whatever sent it back: a
// request that errored or expired, a batch the API no longer knows or that
// ended without the row's result, or a summary transform that changed between
// send and receive. Everything else (the model's keep, a refusal, max-tokens,
// an answer the checks reject, an empty card, a result type the client does
// not know) ends the row at once, as live mode does.
//
// A batch's spend reaches the day's count: its answers' usage when they are
// read, applied or not (a batch closed unread because the transform changed
// is read for its usage alone), or its reservation when the usage cannot be
// read or the API no longer knows the batch. The one gap is the answer of an
// article deleted before its result was read: it is skipped as a non-member,
// which a row already applied is too. A batch not received within
// summaryQueueMaxAge of its send is cancelled and closed, its rows dropped
// (they are that old already, past the prune's age) and its reservation
// counted as spent, rather than holding them until the API forgets it.

const (
	// summaryBatchPoll is how often the batcher ticks.
	summaryBatchPoll = 5 * time.Minute
	// summaryQueueMaxAge is how long an unsent row waits before the prune
	// drops it (spec §5.6, "rows do not pile up"), and how long an open
	// batch may go unreceived before the batcher abandons it.
	summaryQueueMaxAge = 72 * time.Hour
	// summaryMaxSends is how many times a row is sent at most.
	summaryMaxSends = 2
	// summaryBatchMaxRequests and summaryBatchMaxBytes bound one batch, under
	// the API's 100,000 requests and 256 MB.
	summaryBatchMaxRequests = 10000
	summaryBatchMaxBytes    = 200 << 20
	// summaryApplyChunk is how many results one write session applies.
	summaryApplyChunk = 50
	// summaryCancelWait bounds the cancel of a batch the ledger could not
	// record, which runs even when a shutdown cut the record, and of a batch
	// abandoned unreceived.
	summaryCancelWait = 30 * time.Second
	// summaryBatchKind is the ledger's kind for summary batches.
	summaryBatchKind = "summary"
)

// summaryBatchReport is what the last received batch did: the INFO line's
// counts, kept for the overview (A9). Failed counts by reason the requests
// that came back without a summary: errored, expired and canceled ones, and
// the answers kept nothing of (the model's keep is Kept, not here).
type summaryBatchReport struct {
	At, Tokens                          int64
	Batch                               string
	Summarized, Kept, Requeued, Dropped int
	Failed                              map[string]int
}

// summaryBatchStatus is the batcher's mode ("live" or "batch") and its last
// received batch, nil before any.
type summaryBatchStatus struct {
	Mode string
	Last *summaryBatchReport
}

// procSummaryBatcher is drr serve's batcher, nil in every other command.
var procSummaryBatcher *summaryBatcher

// summaryBatcher is the batcher's state: the summary engine (nil without a
// key) and the summary flags it was built with, the time of the last send,
// the last received batch's report and the warn-once state. Only its own
// goroutine ticks it; status may be read from any.
type summaryBatcher struct {
	eng *aitx.Engine
	cfg summaryFlags

	// lastSent is when the last batch was sent, seeded on the first read of
	// the ledger from the newest open batch's sent_at, so a restart keeps
	// the pace and one with no open batch sends at once.
	lastSent time.Time
	seeded   bool
	// warned is the warn-once state: a step's WARN names the class of the
	// error it said, once, until the step next succeeds (summaryOffWarned's
	// rule).
	warned map[string]string

	mu   sync.Mutex
	last *summaryBatchReport
}

func newSummaryBatcher(eng *aitx.Engine, cfg summaryFlags) *summaryBatcher {
	return &summaryBatcher{eng: eng, cfg: cfg, warned: map[string]string{}}
}

// run ticks at once, then every summaryBatchPoll, until ctx is done. A tick's
// panic is the tick's failure, not the process's (runCycleSafe), and a
// tick's error WARNs once. On its way out it saves the tokens the last tick
// counted, under a context the shutdown does not cancel: the next process
// starts its day from the store.
func (b *summaryBatcher) run(ctx context.Context) {
	defer syncSummaryUsage(context.WithoutCancel(ctx), b.eng)
	tk := time.NewTicker(summaryBatchPoll)
	defer tk.Stop()
	for {
		err := runCycleSafe("summary batcher", func() error { return b.tick(ctx, time.Now()) })
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			b.warn("tick", err, "summary batcher: the tick failed; the next one retries")
		default:
			b.ok("tick")
		}
		select {
		case <-ctx.Done():
			return
		case <-tk.C:
		}
	}
}

// tick is one round at now: sync the persisted day, prune the queue, then
// with a usable engine reserve the open batches, receive the ended ones,
// reserve again and, in batch mode, send. The first reserve holds the
// ledger's reservations from a restart's first tick on, whatever the
// receive takes or fails with. An API error WARNs once and leaves its batch
// or its rows for the next tick; the error returned is the store's (or
// ctx's) that stopped the round. Batch mode with rows waiting and no usable
// engine says why once (R14).
func (b *summaryBatcher) tick(ctx context.Context, now time.Time) error {
	syncSummaryUsage(context.WithoutCancel(ctx), b.eng)
	b.prune(ctx, now)
	eng, why := b.usable()
	if eng == nil {
		if !b.cfg.SummaryBatch {
			return nil
		}
		waiting, err := unsentSummaries(ctx)
		if err != nil {
			return err
		}
		b.idle(why, waiting)
		return nil
	}
	if err := b.reserve(ctx, eng); err != nil {
		return err
	}
	if err := b.receive(ctx, eng, now); err != nil {
		return err
	}
	if err := b.reserve(ctx, eng); err != nil {
		return err
	}
	if !b.cfg.SummaryBatch {
		return nil
	}
	return b.send(ctx, eng, now)
}

// status is the batcher's mode and a copy of its last report.
func (b *summaryBatcher) status() summaryBatchStatus {
	st := summaryBatchStatus{Mode: "live"}
	if b.cfg.SummaryBatch {
		st.Mode = "batch"
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.last != nil {
		last := *b.last
		last.Failed = maps.Clone(last.Failed)
		st.Last = &last
	}
	return st
}

// usable is the engine when it can call the API; otherwise nil and why not,
// as usableSummary says it: no key, or a configuration error stopped it.
func (b *summaryBatcher) usable() (*aitx.Engine, string) {
	switch {
	case b.eng == nil:
		return nil, aiOffNoKey
	case b.eng.Stopped():
		return nil, aiOffStopped
	}
	return b.eng, ""
}

// idle WARNs, once per reason until the next send, that batch mode has
// waiting rows the batcher cannot send, and why (R14: batch mode never goes
// quiet while rows wait). No rows, no WARN.
func (b *summaryBatcher) idle(why string, waiting int) {
	if waiting > 0 {
		b.warnOnce("idle", why, "summary batch mode: queued articles are not sent: "+why, "waiting", waiting)
	}
}

// unsentSummaries counts the queue's unsent rows.
func unsentSummaries(ctx context.Context) (n int, err error) {
	err = withDBCtx(ctx, false, func(ctx context.Context, db *DB) error {
		n, _, _, err = db.Tx().SummaryQueueStats(ctx)
		return err
	})
	return n, err
}

// prune drops the unsent rows whose article is gone, whose feed no longer
// summarizes, or that waited summaryQueueMaxAge, and says so when it dropped
// any. A failure WARNs once: the next tick prunes again.
func (b *summaryBatcher) prune(ctx context.Context, now time.Time) {
	var p engine.SummaryPrune
	err := withDBCtx(ctx, true, func(ctx context.Context, db *DB) error {
		var err error
		p, err = db.Tx().PruneSummaryQueue(ctx, now.Add(-summaryQueueMaxAge).Unix())
		return err
	})
	if err != nil {
		if ctx.Err() == nil {
			b.warn("prune", err, "summary queue not pruned; the next tick prunes it")
		}
		return
	}
	b.ok("prune")
	if p.Gone+p.Unticked+p.Aged > 0 {
		slog.Info("summary queue pruned", "gone", p.Gone, "unticked", p.Unticked, "aged", p.Aged)
	}
}

// receive reads the open summary batches and the stored summary transform,
// seeds lastSent on the first read, and receives each batch in turn. The seed
// is the newest open batch's send: a process that starts with no open batch
// sends at once, so across restarts two sends can be closer than
// summary-batch-every.
func (b *summaryBatcher) receive(ctx context.Context, eng *aitx.Engine, now time.Time) error {
	var (
		open []engine.AIBatch
		tr   *aitx.Transform
	)
	if err := withDBCtx(ctx, false, func(ctx context.Context, db *DB) error {
		var err error
		if open, err = db.Tx().OpenBatches(ctx, summaryBatchKind); err != nil {
			return err
		}
		tr, _, err = storedSummaryTransform(ctx, db)
		return err
	}); err != nil {
		return err
	}
	if !b.seeded {
		for _, ob := range open {
			if at := time.Unix(ob.SentAt, 0); at.After(b.lastSent) {
				b.lastSent = at
			}
		}
		b.seeded = true
	}
	for _, ob := range open {
		if err := b.receiveBatch(ctx, eng, ob, tr, now); err != nil {
			return err
		}
	}
	return nil
}

// batchAnswer is one result of a batch and the article it names.
type batchAnswer struct {
	id  int64
	res aitx.BatchResult
}

// receiveBatch receives ob once it has ended: its results are applied in
// chunks of summaryApplyChunk, each read, checked and written on its own,
// skipping a result whose article is no longer one of the batch's queue rows
// (applied by an earlier read of the same results, or deleted) before its
// answer is checked or counted. So a read that resumes after a crash, a
// shutdown or a failed write writes no body twice and counts no token of a
// committed chunk twice (Review Focus 1); the chunk the failure cut, whose
// answers were checked before its write failed, is checked and counted again:
// up to summaryApplyChunk answers' tokens counted twice, an over-count, the
// safe direction for the cap. A results read that fails leaves the batch open
// for the next tick; a clean one closes it, which sends back once the rows
// that had no result, and saves the day's tokens at once, so a crash before
// the next tick loses none of the batch's. A batch built with another summary
// transform than the stored one is closed unread (closeUnread), its rows sent
// back once; a batch the API no longer knows is closed the same way (Review
// Focus 4), and one that has not been received summaryQueueMaxAge after its
// send, ended or not, is abandoned (closeStale). Its WARNs are its own:
// another batch's success does not reset them.
func (b *summaryBatcher) receiveBatch(ctx context.Context, eng *aitx.Engine, ob engine.AIBatch, tr *aitx.Transform, now time.Time) error {
	ended, err := eng.BatchEnded(ctx, ob.ID)
	switch {
	case errors.Is(err, aitx.ErrBatchGone):
		return b.closeGone(ctx, eng, ob, now, err)
	case err != nil:
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if stale(ob, now) {
			return b.closeStale(ctx, eng, ob, now, err)
		}
		// A 401 here does not stop the engine (BatchEnded classifies
		// nothing but a 404): the next send's error does.
		b.warn("poll:"+ob.ID, err, "summary batch not checked; the next tick asks again", "batch", ob.ID)
		return nil
	}
	b.ok("poll:" + ob.ID)
	if !ended {
		if stale(ob, now) {
			return b.closeStale(ctx, eng, ob, now, nil)
		}
		return nil
	}
	var members []engine.QueuedSummary
	if err := withDBCtx(ctx, false, func(ctx context.Context, db *DB) (err error) {
		members, err = db.Tx().BatchMembers(ctx, ob.ID)
		return err
	}); err != nil {
		return err
	}
	if tr == nil || transformHash(tr) != ob.Spec {
		return b.closeUnread(ctx, eng, ob, members, now)
	}
	rep := &summaryBatchReport{At: now.Unix(), Batch: ob.ID, Failed: map[string]int{}}
	pending := make(map[int64]bool, len(members))
	for _, m := range members {
		pending[m.ID] = true
	}
	var (
		chunk            []batchAnswer
		applyErr         error
		skipped, foreign int
	)
	apply := func() error {
		applyErr = b.applyChunk(ctx, eng, ob, tr, chunk, rep)
		chunk = nil
		return applyErr
	}
	// BatchResults reads the whole stream before it hands out the first
	// result, so no chunk's session is open during the download.
	err = eng.BatchResults(ctx, ob.ID, func(r aitx.BatchResult) error {
		id, ok := articleOfCustomID(r.CustomID)
		switch {
		case !ok:
			foreign++
			b.warn("custom-id:"+ob.ID, fmt.Errorf("custom_id %q names no article", r.CustomID),
				"summary batch result with a custom_id drr does not send; ignored", "batch", ob.ID)
			return nil
		case !pending[id]:
			skipped++
			return nil
		}
		delete(pending, id)
		chunk = append(chunk, batchAnswer{id: id, res: r})
		if len(chunk) < summaryApplyChunk {
			return nil
		}
		return apply()
	})
	if err == nil && len(chunk) > 0 {
		err = apply()
	}
	switch {
	case applyErr != nil:
		return applyErr
	case errors.Is(err, aitx.ErrBatchGone):
		return b.closeGone(ctx, eng, ob, now, err)
	case err != nil:
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if stale(ob, now) {
			return b.closeStale(ctx, eng, ob, now, err)
		}
		b.warn("results:"+ob.ID, err, "summary batch results not read; the next tick reads them again", "batch", ob.ID)
		return nil
	}
	requeued, dropped, err := b.closeBatch(ctx, ob.ID, summaryMaxSends)
	if err != nil {
		return err
	}
	rep.Requeued += requeued
	rep.Dropped += dropped
	b.record(rep)
	failed, failedBy := countBy(rep.Failed)
	attrs := []any{"batch", ob.ID, "summarized", rep.Summarized, "kept", rep.Kept, "failed", failed}
	if failed > 0 {
		attrs = append(attrs, "failed_by", failedBy)
	}
	attrs = append(attrs, "requeued", rep.Requeued, "dropped", rep.Dropped, "tokens", rep.Tokens)
	if skipped > 0 {
		attrs = append(attrs, "skipped", skipped)
	}
	if foreign > 0 {
		attrs = append(attrs, "foreign", foreign)
	}
	slog.Info("summary batch received", attrs...)
	syncSummaryUsage(context.WithoutCancel(ctx), eng)
	return nil
}

// lateSummary is one summary ready to write: the article's new member and
// the inflated sizes of the old and the new (SummarizedMember).
type lateSummary struct {
	id, oldISize, newISize int64
	member                 []byte
}

// applyChunk applies one chunk of ob's results: the articles' bodies in one
// read session, then outside every session each answer through Answer (which
// counts its usage), summaryCard and SummarizedMember, then one write
// session for the chunk's summaries and the release of its other rows. A
// write that fails leaves the chunk's answers counted: the next read checks
// and counts them again (receiveBatch). An article whose body is gone was
// deleted after the batch's members were read (its queue row went with it):
// its answer is not checked. A request that
// errored, expired or was canceled goes back to the queue while it has sends
// left; every other answer, and a result of an unknown type, ends its row. Counts go to rep once the write has
// committed.
func (b *summaryBatcher) applyChunk(ctx context.Context, eng *aitx.Engine, ob engine.AIBatch, tr *aitx.Transform, chunk []batchAnswer, rep *summaryBatchReport) error {
	bodies := make([][]byte, len(chunk))
	if err := withDBCtx(ctx, false, func(ctx context.Context, db *DB) error {
		for i, a := range chunk {
			m, loc, err := db.Tx().Body(ctx, a.id)
			if err != nil {
				return err
			}
			if loc == engine.Found {
				bodies[i] = m
			}
		}
		return nil
	}); err != nil {
		return err
	}
	var (
		writes       []lateSummary
		final, retry []int64
		kept         int
		tokens       int64
		failed       = map[string]int{}
	)
	paid := func(m *anthropic.Message) { // an answer applied to nothing was still paid for
		if m != nil {
			eng.CountUsage(summaryTransform, m.Usage)
			tokens += m.Usage.InputTokens + m.Usage.OutputTokens + m.Usage.CacheCreationInputTokens + m.Usage.CacheReadInputTokens
		}
	}
	for i, a := range chunk {
		if bodies[i] == nil {
			paid(a.res.Message)
			continue
		}
		if a.res.Message == nil {
			failed[a.res.Failure]++
			if a.res.Failure == aitx.ResultUnknown {
				final = append(final, a.id) // a type this client does not know: resending it would not help
			} else {
				retry = append(retry, a.id)
			}
			continue
		}
		ad, err := memberData(bodies[i])
		if err != nil {
			slog.Warn("summary batch: an article's body does not decode; its summary is dropped", "batch", ob.ID, "article", a.id, "err", err)
			failed["body"]++
			final = append(final, a.id)
			paid(a.res.Message)
			continue
		}
		u := a.res.Message.Usage
		tokens += u.InputTokens + u.OutputTokens + u.CacheCreationInputTokens + u.CacheReadInputTokens
		res := eng.Answer(tr, ad.Title, ad.Content, a.res.Message)
		card := summaryCard(res)
		switch {
		case res.Outcome == aitx.Kept:
			kept++
		case res.Outcome == aitx.Failed:
			failed[res.Reason]++
		case card == "":
			failed["empty"]++
		default:
			member, oldISize, newISize, err := engine.SummarizedMember(bodies[i], card)
			if err == nil {
				writes = append(writes, lateSummary{id: a.id, oldISize: oldISize, newISize: newISize, member: member})
				continue
			}
			slog.Warn("summary batch: an article's body cannot take its summary; dropped", "batch", ob.ID, "article", a.id, "err", err)
			failed["body"]++
		}
		final = append(final, a.id)
	}
	var summarized, requeued, dropped int
	if len(writes)+len(final)+len(retry) > 0 {
		if err := withDBCtx(ctx, true, func(ctx context.Context, db *DB) error {
			summarized, requeued, dropped = 0, 0, 0
			tx := db.Tx()
			for _, w := range writes {
				ok, err := tx.SetSummary(ctx, ob.ID, w.id, w.oldISize, w.member, w.newISize)
				if err != nil {
					return err
				}
				// false: the article was deleted or changed meanwhile.
				if ok {
					summarized++
				} else {
					dropped++
				}
			}
			if len(final) > 0 {
				if _, _, err := tx.ReleaseSummaries(ctx, ob.ID, final, false, summaryMaxSends); err != nil {
					return err
				}
			}
			if len(retry) > 0 {
				rq, d, err := tx.ReleaseSummaries(ctx, ob.ID, retry, true, summaryMaxSends)
				if err != nil {
					return err
				}
				requeued, dropped = requeued+rq, dropped+d
			}
			return nil
		}); err != nil {
			return err
		}
	}
	rep.Summarized += summarized
	rep.Kept += kept
	rep.Requeued += requeued
	rep.Dropped += dropped
	rep.Tokens += tokens
	for k, n := range failed {
		rep.Failed[k] += n
	}
	return nil
}

// closeUnread closes an ended batch built with another summary transform
// than the stored one, or with none stored: no answer is applied and its rows
// go back once. It was paid for, so its results are read once for the usage
// of the articles still in it (not those an earlier read applied), counted
// as Answer counts it; a read that fails counts the batch's reservation
// instead, the conservative guess. The close comes before the count, so a
// close that fails leaves nothing counted for the next tick to count again.
func (b *summaryBatcher) closeUnread(ctx context.Context, eng *aitx.Engine, ob engine.AIBatch, members []engine.QueuedSummary, now time.Time) error {
	pending := make(map[int64]bool, len(members))
	for _, m := range members {
		pending[m.ID] = true
	}
	var usages []anthropic.Usage
	readErr := eng.BatchResults(ctx, ob.ID, func(r aitx.BatchResult) error {
		if id, ok := articleOfCustomID(r.CustomID); ok && pending[id] && r.Message != nil {
			delete(pending, id)
			usages = append(usages, r.Message.Usage)
		}
		return nil
	})
	if readErr != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	requeued, dropped, err := b.closeBatch(ctx, ob.ID, summaryMaxSends)
	if err != nil {
		return err
	}
	rep := &summaryBatchReport{At: now.Unix(), Batch: ob.ID, Requeued: requeued, Dropped: dropped, Failed: map[string]int{}}
	attrs := []any{"batch", ob.ID, "articles", len(members), "requeued", requeued, "dropped", dropped}
	if readErr != nil {
		eng.CountEstimate(ob.Reserved)
		rep.Tokens = ob.Reserved
		attrs = append(attrs, "tokens", rep.Tokens, "estimated", true, "err", readErr)
	} else {
		for _, u := range usages {
			eng.CountUsage(summaryTransform, u)
			rep.Tokens += u.InputTokens + u.OutputTokens + u.CacheCreationInputTokens + u.CacheReadInputTokens
		}
		attrs = append(attrs, "tokens", rep.Tokens)
	}
	b.record(rep)
	syncSummaryUsage(context.WithoutCancel(ctx), eng)
	slog.Info("summary batch not applied: the summary transform changed or is gone since it was sent", attrs...)
	return nil
}

// stale reports whether ob was sent summaryQueueMaxAge or longer before now.
func stale(ob engine.AIBatch, now time.Time) bool {
	return now.Sub(time.Unix(ob.SentAt, 0)) >= summaryQueueMaxAge
}

// closeStale abandons ob, sent summaryQueueMaxAge ago and still not received
// (not ended, or its poll or its results failing; cause is the error, if
// any): best effort it asks the API to cancel it, under its own bound, then
// closes it with its rows dropped, not sent back (queued before the send,
// they are past the prune's age: a resend would be a backfill), and counts
// its reservation as spent, since what it cost is unknown. Without it the
// batch would hold its rows and its reservation until the API forgets it, 29
// days on. One WARN.
func (b *summaryBatcher) closeStale(ctx context.Context, eng *aitx.Engine, ob engine.AIBatch, now time.Time, cause error) error {
	cctx, cancel := context.WithTimeout(ctx, summaryCancelWait)
	cancelErr := eng.CancelBatch(cctx, ob.ID)
	cancel()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	requeued, dropped, err := b.closeBatch(ctx, ob.ID, 0)
	if err != nil {
		return err
	}
	eng.CountEstimate(ob.Reserved)
	b.record(&summaryBatchReport{At: now.Unix(), Batch: ob.ID, Tokens: ob.Reserved, Requeued: requeued, Dropped: dropped, Failed: map[string]int{}})
	syncSummaryUsage(context.WithoutCancel(ctx), eng)
	attrs := []any{"batch", ob.ID, "age", now.Sub(time.Unix(ob.SentAt, 0)).Round(time.Minute),
		"requeued", requeued, "dropped", dropped, "tokens", ob.Reserved}
	if cause != nil {
		attrs = append(attrs, "err", cause)
	}
	if cancelErr != nil {
		attrs = append(attrs, "cancel_err", cancelErr)
	}
	slog.Warn(fmt.Sprintf("summary batch abandoned: not received %.0f hours after its send; "+
		"asked the API to cancel it, dropped its articles and counted its reservation as spent", summaryQueueMaxAge.Hours()), attrs...)
	return nil
}

// closeGone closes a batch the API no longer knows (a 404): its rows go back
// to the queue once and the engine is not stopped. The ledger holds only
// batches the API accepted, and the API forgets a batch only once it has
// ended (deleted, or its results past their retention), so it was paid for:
// its reservation is counted as spent, as closeStale counts it. One WARN: the
// ledger row goes with the close, so the 404 cannot come again.
func (b *summaryBatcher) closeGone(ctx context.Context, eng *aitx.Engine, ob engine.AIBatch, now time.Time, cause error) error {
	requeued, dropped, err := b.closeBatch(ctx, ob.ID, summaryMaxSends)
	if err != nil {
		return err
	}
	eng.CountEstimate(ob.Reserved)
	b.record(&summaryBatchReport{At: now.Unix(), Batch: ob.ID, Tokens: ob.Reserved, Requeued: requeued, Dropped: dropped, Failed: map[string]int{}})
	syncSummaryUsage(context.WithoutCancel(ctx), eng)
	slog.Warn("summary batch gone: the API no longer knows it; its articles go back to the queue once and its reservation counts as spent",
		"batch", ob.ID, "requeued", requeued, "dropped", dropped, "tokens", ob.Reserved, "estimated", true, "err", cause)
	return nil
}

// closeBatch deletes batch's ledger row and sends its remaining rows back
// while they have been sent fewer than maxSends times, dropping the rest
// (Tx.CloseBatch; 0 drops them all); the batch's WARNs are forgotten with it.
func (b *summaryBatcher) closeBatch(ctx context.Context, batch string, maxSends int) (requeued, dropped int, err error) {
	err = withDBCtx(ctx, true, func(ctx context.Context, db *DB) error {
		var err error
		requeued, dropped, err = db.Tx().CloseBatch(ctx, batch, maxSends)
		return err
	})
	if err == nil {
		for _, step := range []string{"poll:", "results:", "custom-id:"} {
			b.ok(step + batch)
		}
	}
	return requeued, dropped, err
}

// reserve holds the open batches' reservations against the day's cap: the
// ledger's sum, which survives a restart and a day's turn (Review Focus 5).
func (b *summaryBatcher) reserve(ctx context.Context, eng *aitx.Engine) error {
	var open []engine.AIBatch
	if err := withDBCtx(ctx, false, func(ctx context.Context, db *DB) (err error) {
		open, err = db.Tx().OpenBatches(ctx, summaryBatchKind)
		return err
	}); err != nil {
		return err
	}
	var sum int64
	for _, ob := range open {
		sum += ob.Reserved
	}
	eng.SetReserved(sum)
	return nil
}

// send sends the unsent rows as one batch, at most every summary-batch-every
// counted from the last attempt (R13), and only with a stored summary
// transform, whose absence WARNs once while rows wait (R14): oldest first,
// while the estimates fit in what is left of the day (Room) and the batch in
// summaryBatchMaxRequests and summaryBatchMaxBytes; the rest wait. A row whose
// request cannot be built for a reason of its own (too large, a body that does
// not decode) is dropped; the cap or a stopped engine stops the building and
// leaves every row from there unsent. The batch is recorded with its rows, the
// transform's spec and its reservation; one the ledger cannot record is
// cancelled, and its rows stay unsent.
func (b *summaryBatcher) send(ctx context.Context, eng *aitx.Engine, now time.Time) error {
	if now.Before(b.lastSent.Add(b.cfg.SummaryBatchEvery)) {
		return nil
	}
	// A full day builds nothing (D158, ruling R11): every request
	// would fail for daily-cap, and count it, on every tick.
	room := eng.Room()
	if room <= 0 {
		return nil
	}
	var (
		tr      *aitx.Transform
		why     string
		waiting int
		rows    []engine.QueuedSummary
		bodies  = map[int64][]byte{}
	)
	if err := withDBCtx(ctx, false, func(ctx context.Context, db *DB) error {
		var err error
		if tr, why, err = storedSummaryTransform(ctx, db); err != nil {
			return err
		}
		if tr == nil {
			waiting, _, _, err = db.Tx().SummaryQueueStats(ctx)
			return err
		}
		if rows, err = db.Tx().UnsentSummaries(ctx, summaryBatchMaxRequests); err != nil {
			return err
		}
		for _, q := range rows {
			m, loc, err := db.Tx().Body(ctx, q.ID)
			if err != nil {
				return err
			}
			if loc == engine.Found {
				bodies[q.ID] = m
			}
		}
		return nil
	}); err != nil {
		return err
	}
	if tr == nil {
		b.idle(why, waiting)
		return nil
	}
	if len(rows) == 0 {
		return nil
	}
	var (
		reqs   []aitx.BatchRequest
		ids    []int64
		feeds  = map[int64]bool{}
		est    int64
		size   int
		drop   []int64
		dropBy = map[string]int{}
	)
	for _, q := range rows {
		m, ok := bodies[q.ID]
		if !ok {
			continue // its article is gone: the next prune takes the row
		}
		ad, err := memberData(m)
		if err != nil {
			drop = append(drop, q.ID)
			dropBy["body"]++
			continue
		}
		br, err := eng.BatchRequest(tr, summaryCustomID(q.ID), ad.Title, ad.Content)
		if err != nil {
			reason := "bad-answer"
			var f *aitx.Failure
			if errors.As(err, &f) {
				reason = f.Reason
			}
			// Not the article's failure: every later row would fail the
			// same way. They wait (R11).
			if reason == "daily-cap" || reason == "config" {
				break
			}
			drop = append(drop, q.ID)
			dropBy[reason]++
			continue
		}
		if est+br.Estimate > room || size+br.Size > summaryBatchMaxBytes {
			break
		}
		reqs, ids = append(reqs, br), append(ids, q.ID)
		feeds[q.Feed] = true
		est += br.Estimate
		size += br.Size
	}
	if len(drop) > 0 {
		var n int
		if err := withDBCtx(ctx, true, func(ctx context.Context, db *DB) (err error) {
			n, err = db.Tx().DropUnsentSummaries(ctx, drop)
			return err
		}); err != nil {
			return err
		}
		_, by := countBy(dropBy)
		slog.Info("summary queue rows dropped: their requests cannot be built", "dropped", n, "failed_by", by)
	}
	if len(reqs) == 0 {
		return nil
	}
	// R13: the pace counts every attempt, failed or not, so a failing API
	// is asked once an interval, not every tick, and a create whose answer
	// was lost (a timeout, the batch made all the same) is not sent again
	// for an interval.
	b.lastSent = now
	id, err := eng.SendBatch(ctx, reqs)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		b.warn("send", err, "summary batch not sent; its articles stay queued until the next send", "articles", len(reqs))
		return nil
	}
	b.ok("send")
	if err := withDBCtx(ctx, true, func(ctx context.Context, db *DB) error {
		_, err := db.Tx().RecordBatch(ctx, engine.AIBatch{
			ID: id, Kind: summaryBatchKind, Spec: transformHash(tr), SentAt: now.Unix(), Reserved: est,
		}, ids)
		return err
	}); err != nil {
		// Unrecorded, the batch would be paid for and never read. The
		// cancel is best effort, under a context of its own: a shutdown
		// that cut the record still asks.
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), summaryCancelWait)
		cerr := eng.CancelBatch(cctx, id)
		cancel()
		slog.Warn("summary batch sent but not recorded; asked the API to cancel it, and its articles stay queued",
			"batch", id, "articles", len(reqs), "err", err, "cancel_err", cerr)
		return nil
	}
	slog.Info("summary batch sent", "batch", id, "articles", len(reqs), "feeds", len(feeds), "reserved", est)
	b.ok("idle")
	return b.reserve(ctx, eng)
}

// record keeps rep as the last received batch's report.
func (b *summaryBatcher) record(rep *summaryBatchReport) {
	b.mu.Lock()
	b.last = rep
	b.mu.Unlock()
}

// warn WARNs msg with err unless key's last WARN named the same class of
// error and key's step has not succeeded since. A key is a step, and the
// batch for a batch's own steps.
func (b *summaryBatcher) warn(key string, err error, msg string, attrs ...any) {
	b.warnOnce(key, errClass(err), msg, append(attrs, "err", err)...)
}

// warnOnce WARNs msg unless key's last WARN was of class and key has not
// been forgotten since.
func (b *summaryBatcher) warnOnce(key, class, msg string, attrs ...any) {
	if said, ok := b.warned[key]; ok && said == class {
		return
	}
	b.warned[key] = class
	slog.Warn(msg, attrs...)
}

// ok forgets key's WARN: its step succeeded.
func (b *summaryBatcher) ok(key string) { delete(b.warned, key) }

// errClass is the class a warn-once key holds: the API's status, a
// deadline, the store's lock, or any other error.
func errClass(err error) string {
	var ae *anthropic.Error
	switch {
	case errors.As(err, &ae):
		return "http " + strconv.Itoa(ae.StatusCode)
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, engine.ErrBusy):
		return "busy"
	}
	return "error"
}

// summaryCustomID is article id's custom_id in a batch: "a" and the id, so
// article 0 is "a0".
func summaryCustomID(id int64) string { return "a" + strconv.FormatInt(id, 10) }

// articleOfCustomID is the article a custom_id names (summaryCustomID's
// inverse), and false for one drr does not send.
func articleOfCustomID(s string) (int64, bool) {
	rest, ok := strings.CutPrefix(s, "a")
	if !ok {
		return 0, false
	}
	id, err := engine.ParseID(rest)
	return id, err == nil
}

// transformHash is t's Digest in hex: a summary batch's ledger spec, and the
// transform a digest batch was built with (its spec's t, D159).
func transformHash(t *aitx.Transform) string {
	d := t.Digest()
	return hex.EncodeToString(d[:])
}

// storedSummaryTransform is the stored summary transform a batch can use;
// nil when there is none, and why: absent, of another use, or not parsing
// (the fetch cycle logs the parse error).
func storedSummaryTransform(ctx context.Context, db *DB) (*aitx.Transform, string, error) {
	stored, err := db.Transforms(ctx)
	if err != nil {
		return nil, "", err
	}
	for _, s := range stored {
		if s.Name != summaryTransform {
			continue
		}
		t, perr := aitx.Parse(s.Name, []byte(s.Spec))
		switch {
		case perr != nil:
			return nil, fmt.Sprintf("stored transform %q does not parse", summaryTransform), nil
		case t.Use != aitx.UseSummary:
			return nil, fmt.Sprintf("transform %q has use %q, not %q", summaryTransform, t.Use, aitx.UseSummary), nil
		}
		return t, "", nil
	}
	return nil, fmt.Sprintf("no stored transform %q", summaryTransform), nil
}

// memberData decodes an article's body member.
func memberData(m []byte) (engine.ArticleData, error) {
	var ad engine.ArticleData
	raw, err := engine.MemberJSON(m)
	if err != nil {
		return ad, err
	}
	return ad, jsonx.Unmarshal(raw, &ad)
}

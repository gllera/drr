package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"drr/aitx"
	"drr/engine"
)

// What the summary batcher (D158) and the #digest fetch (D159) share: the
// stored transform's lookup and the batch ledger's helpers. Each kind's rows
// are its own, and so is the engine whose day cap they reserve against.

// storedTransform is the stored transform called name when it parses and has
// use; otherwise nil and why not: none stored, not parsing (perr, the parse
// error, apart: a summary batch's why leaves it to the fetch cycle's log), or
// of another use. err is the store's.
func storedTransform(ctx context.Context, db *DB, name string, use aitx.Use) (t *aitx.Transform, why string, perr, err error) {
	stored, err := db.Transforms(ctx)
	if err != nil {
		return nil, "", nil, err
	}
	for _, s := range stored {
		if s.Name != name {
			continue
		}
		if t, perr = aitx.Parse(s.Name, []byte(s.Spec)); perr != nil {
			return nil, fmt.Sprintf("stored transform %q does not parse", name), perr, nil
		}
		if why = transformUnusable(name, t, use); why != "" {
			return nil, why, nil, nil
		}
		return t, "", nil, nil
	}
	return nil, transformUnusable(name, nil, use), nil, nil
}

// transformUnusable is why t, the transform called name (nil when none is
// stored), cannot run as use; "" when it can.
func transformUnusable(name string, t *aitx.Transform, use aitx.Use) string {
	switch {
	case t == nil:
		return fmt.Sprintf("no stored transform %q", name)
	case t.Use != use:
		return fmt.Sprintf("transform %q has use %q, not %q", name, t.Use, use)
	}
	return ""
}

// batchCancelWait bounds the cancel of a batch the ledger could not record,
// which runs even when a shutdown cut the record, and of a batch abandoned
// unreceived.
const batchCancelWait = 30 * time.Second

// reserveBatches holds the open batches of kind's reservations against eng's
// day cap: the ledger's sum, which survives a restart and a day's turn
// (Review Focus 5).
func reserveBatches(ctx context.Context, eng *aitx.Engine, kind string) error {
	var reserved int64
	if err := withDBCtx(ctx, false, func(ctx context.Context, db *DB) (err error) {
		_, reserved, err = db.Tx().BatchTotals(ctx, kind)
		return err
	}); err != nil {
		return err
	}
	eng.SetReserved(reserved)
	return nil
}

// cancelBatch asks the API to cancel batch id, best effort, under its own
// bound.
func cancelBatch(ctx context.Context, eng *aitx.Engine, id string) error {
	cctx, cancel := context.WithTimeout(ctx, batchCancelWait)
	defer cancel()
	return eng.CancelBatch(cctx, id)
}

// sentBefore reports whether ob was sent maxAge or longer before now.
func sentBefore(ob engine.AIBatch, now time.Time, maxAge time.Duration) bool {
	return now.Sub(time.Unix(ob.SentAt, 0)) >= maxAge
}

// batchState is what a poll found of an open batch (pollBatch).
type batchState int

const (
	// batchPending: not ended, or its poll or its results' read failed, and
	// sent less than the caller's maxAge ago.
	batchPending batchState = iota
	// batchStale: as pending, but sent maxAge or longer ago.
	batchStale
	// batchGone: the API no longer knows the batch, or no longer serves its
	// results.
	batchGone
	// batchEnded: ended, with its results read whole.
	batchEnded
)

// batchPoll is what pollBatch found: the state, whether the API said the
// batch ended (so a failure was its results' read), the error that left it
// unread or gone, and an ended batch's results.
type batchPoll struct {
	state   batchState
	ended   bool
	err     error
	results []aitx.BatchResult
}

// step is the call err came from: "poll" (the batch's state) or "results"
// (an ended batch's results).
func (p batchPoll) step() string {
	if p.ended {
		return "results"
	}
	return "poll"
}

// stepErr is err prefixed with its step.
func (p batchPoll) stepErr() error { return fmt.Errorf("%s: %w", p.step(), p.err) }

// goneWhy says how a gone batch went.
func (p batchPoll) goneWhy() string {
	if p.ended {
		return "gone: its results are no longer served"
	}
	return "gone: the API no longer knows it"
}

// pollBatch polls ob and, once it has ended, reads its results whole (they
// are downloaded whole before any is handed out in any case); one not ended,
// unpolled or unreadable is stale once sent maxAge before now. Its error is
// only ctx's: every other outcome is in the poll.
func pollBatch(ctx context.Context, eng *aitx.Engine, ob engine.AIBatch, now time.Time, maxAge time.Duration) (batchPoll, error) {
	var p batchPoll
	ended, err := eng.BatchEnded(ctx, ob.ID)
	switch {
	case errors.Is(err, aitx.ErrBatchGone):
		return batchPoll{state: batchGone, err: err}, nil
	case err != nil:
		if ctx.Err() != nil {
			return batchPoll{}, ctx.Err()
		}
		p.err = err
	case ended:
		p.ended = true
		err = eng.BatchResults(ctx, ob.ID, func(r aitx.BatchResult) error {
			p.results = append(p.results, r)
			return nil
		})
		switch {
		case err != nil && ctx.Err() != nil:
			return batchPoll{}, ctx.Err()
		case errors.Is(err, aitx.ErrBatchGone):
			return batchPoll{state: batchGone, ended: true, err: err}, nil
		case err != nil:
			p.err, p.results = err, nil
		default:
			p.state = batchEnded
			return p, nil
		}
	}
	if sentBefore(ob, now, maxAge) {
		p.state = batchStale
	}
	return p, nil
}

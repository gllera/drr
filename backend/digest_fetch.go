package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"drr/aitx"
	"drr/engine"
	"drr/ingest"
	"drr/internal/jsonx"
	"drr/mod"
)

// The #digest feed's fetch (D159, spec §5.2, §5.3, §5.5): only drr
// serve makes editions; any other process leaves the #digest feeds out of its
// cycles (skipDigestFeeds), so none of their state moves there. A feed's
// first fetch there, with no checkpoint, sends nothing: it seeds the
// checkpoint at the current edition day (seedDigest), so its first edition is
// the next due instant's. At the feed's due time a cycle reads the window,
// sends it as a Message Batches request of one (custom id d<feed id>) and
// records the batch in the ledger (ai_batches, kind digest) with its spec:
// the day, the due instant, the window's bounds, the transform and its digest
// and the window's articles, so a late answer still renders against the
// window it was sent with, and a restart resumes it. The cycles after poll
// it; the one that finds it ended returns the edition as the fetch's one
// item, and the feed's write session (commitFeed) moves the feed's checkpoint
// to the window's upper bound, closes the batch and clears the attempts in the
// same COMMIT as the article. A batch is polled before its age is judged: one that ended while serve was away
// still publishes as its own day's edition, and only one still running,
// unreadable or unpolled digestBatchStale after its send is abandoned. A paid
// failure (a send, a failed or unusable answer, a batch abandoned or gone, an
// edition not stored) counts one attempt at its day; after digestMaxAttempts
// the day is given up and every cycle fails naming the next due instant.
// Every digest fetch first sweeps the ledger for batches no live #digest feed
// will receive (sweepDigestBatches). Nothing runs inside a write transaction
// but the ledger, attempts and seed writes: the API calls and the window's
// read are outside every write session.

const (
	// digestBatchKind is the ledger's kind for digest batches.
	digestBatchKind = "digest"
	// digestMaxAttempts is how many paid failures one edition day takes.
	digestMaxAttempts = 2
	// digestBatchStale is how long after its send an open digest batch that
	// has not ended (or cannot be polled or read) is abandoned: cancelled,
	// closed and its reservation counted as spent. The API ends every batch
	// within 24 hours.
	digestBatchStale = 25 * time.Hour
)

// digestNow is the digest's clock: the day, the due instant, the window's
// floor, a batch's age and its send time. A var so that a test can move the
// day (D159).
var digestNow = time.Now

// digestServeOnlySaid makes the "made by drr serve" INFO once per process.
var digestServeOnlySaid atomic.Bool

// digestLedgerMu serializes the process's digest ledger work: each reserve
// reads the ledger and sets the engine's Reserved as one step, a send holds
// it from its reserve to the reserve after its record, so two digest feeds of
// one cycle never pass the cap on each other's reservation, and a sweep holds
// it so two feeds never close the same orphan.
var digestLedgerMu sync.Mutex

// digestBatchSpec is a digest batch's ledger spec: the feed, the edition's
// day and due instant, the window (C, L] it covered, the transform's name and
// its digest as hex (T), the language, and the window's articles in order,
// numbered from 1 as the model read them.
type digestBatchSpec struct {
	Feed      int         `json:"feed"`
	Day       string      `json:"day"`
	Due       int64       `json:"due"`
	After     int64       `json:"after"`
	Upto      int64       `json:"upto"`
	T         string      `json:"t"`
	Transform string      `json:"transform"`
	Lang      string      `json:"lang"`
	Arts      []digestArt `json:"arts"`
}

// digestArt is one article of a sent window: enough to render a story that
// cites it, whether or not the article is still stored.
type digestArt struct {
	ID    int64  `json:"id"`
	Feed  string `json:"feed"`
	Title string `json:"title"`
	Link  string `json:"link"`
}

// digestDone carries an edition from fetchDigest to its feed's write
// session: the edition's GUID hash, the batch to close, the checkpoint to
// move to (Upto, At), the day an attempt counts against when the edition
// is not stored, and the window's ids the edition's member records
// (D167).
type digestDone struct {
	GUID              uint32
	Batch, Checkpoint string
	Upto, At          int64
	Day               string
	Window            []int64
}

// markEdition gives the edition's item, found by its GUID after the pipe
// (which never changes a GUID: processItem refuses a step that does), the
// window's ids as its member's "dw" (D167). The ids ride this carrier,
// never the item through the pipe, so an external step (the external wire
// has no such field) can neither drop nor forge them. Run by the feed's
// write session before it prepares the members, outside the transaction.
func (dd *digestDone) markEdition(items []*Item) {
	for _, it := range items {
		if it.guid == dd.GUID {
			it.digestWindow = dd.Window
		}
	}
}

// digestCustomID is a digest batch's one custom id.
func digestCustomID(feedID int) string { return "d" + strconv.Itoa(feedID) }

// skipDigestFeeds is the rule of a process that is not drr serve
// (D159), as skipAIFeeds is a keyless process's (D140): a feed whose
// effective ingest is #digest is never fetched there, so none of its fetch
// state moves (a failing digest keeps its error and streak), and the process
// says once why. It returns the feeds left and the ids it dropped, ascending,
// for the on-demand cycles' reports.
func skipDigestFeeds(feeds []*Feed, recipes map[string]Recipe) (rest []*Feed, skipped []int) {
	rest = slices.DeleteFunc(feeds, func(ch *Feed) bool {
		if ch.effective(recipes).Ingest != ingest.Digest {
			return false
		}
		skipped = append(skipped, ch.id)
		return true
	})
	if len(skipped) > 0 {
		slices.Sort(skipped)
		if digestServeOnlySaid.CompareAndSwap(false, true) {
			slog.Info(digestServeOnly, "skipped", len(skipped))
		}
	}
	return rest, skipped
}

// digestServeOnly is why a process that is not drr serve leaves a #digest
// feed out of a cycle: the log line, and the reason drr_fetch reports.
const digestServeOnly = "digest editions are made by drr serve"

// digestState is what fetchDigest's read session found.
type digestState struct {
	tr        *aitx.Transform // the stored transform, nil when trErr says why not
	trErr     error
	open      *engine.AIBatch // this feed's open batch (its oldest), or nil
	spec      digestBatchSpec // open's spec
	unseeded  bool            // the feed has no checkpoint: its first fetch
	published bool            // the current day's edition is out
	attempts  engine.DigestAttempts
	window    digestWindow // read only when a send may follow
}

// usedUp reports whether the day's attempts are all spent.
func (st digestState) usedUp() bool { return st.attempts.N >= digestMaxAttempts }

// fetchDigest is the #digest ingest of drr serve. It sweeps the ledger, then
// resumes the feed's open batch, or seeds the checkpoint of a feed that has
// none, or sends the current day's when it is due and neither published nor
// out of attempts. It returns the edition as its one item, with c.digestDone
// set, only when a batch ended with a usable answer; every other path returns
// no item, and a failure is an error naming its reason.
func (c *Feed) fetchDigest(ctx context.Context, run *fetchRun) (ingest.Result, error) {
	if run != nil && run.preview {
		// A preview is not a fetch: one live call, in any process, that
		// writes nothing (digest_preview.go).
		return c.previewDigest(ctx, run)
	}
	if !procDigestServe {
		// Unreached through a cycle, whose snapshot leaves the #digest feeds
		// out in such a process (skipDigestFeeds): no batch is sent or read
		// outside serve.
		return ingest.Result{}, nil
	}
	p, err := parseDigestURL(c.URL)
	if err != nil {
		return ingest.Result{}, err
	}
	eng, why := usableDigest()
	if eng == nil {
		return ingest.Result{}, fmt.Errorf("digest: %s", why)
	}
	now := digestNow()
	if err := sweepDigestBatches(ctx, eng, c.id, now); err != nil {
		return ingest.Result{}, err
	}
	day, due := digestDue(p, now)
	st, err := c.readDigestState(ctx, p, now, day, due)
	if err != nil {
		return ingest.Result{}, err
	}
	switch {
	case st.open != nil:
		res, err := c.receiveDigest(ctx, eng, st, now)
		if err == nil && st.trErr != nil {
			err = st.trErr
		}
		return res, err
	case st.unseeded:
		// Seeded whatever the transform: the first edition is the next due
		// instant after the feed's first fetch.
		if err := c.seedDigest(ctx, p, due); err != nil {
			return ingest.Result{}, err
		}
		return ingest.Result{}, st.trErr
	case st.trErr != nil:
		return ingest.Result{}, st.trErr
	case st.published:
		return ingest.Result{}, nil
	case st.usedUp():
		next := digestNextDue(p, due)
		return ingest.Result{}, fmt.Errorf("digest: the %s edition failed %d times; the next is due at %s",
			day, st.attempts.N, next.Format(time.RFC3339))
	}
	return ingest.Result{}, c.sendDigest(ctx, eng, p, st, day, due, now)
}

// readDigestState reads, in one read session, the feed's open batch and its
// stored transform and, with no open batch, its checkpoint (none: unseeded)
// and, with a usable transform, whether day (due at due) is published, its
// attempts at day and, when none of those rules a send out, the window and
// the feed's previous edition (D164). A transform that is missing,
// does not parse or is not a digest's is trErr, not an error of the read: an
// open batch is still received (and closed unread once it has ended).
func (c *Feed) readDigestState(ctx context.Context, p digestParams, now time.Time, day string, due time.Time) (digestState, error) {
	var st digestState
	err := withDBCtx(ctx, false, func(ctx context.Context, db *DB) error {
		open, err := db.Tx().OpenBatches(ctx, digestBatchKind)
		if err != nil {
			return err
		}
		for i := range open {
			var s digestBatchSpec
			if jsonx.Unmarshal([]byte(open[i].Spec), &s) == nil && s.Feed == c.id {
				st.open, st.spec = &open[i], s
				break
			}
		}
		if st.tr, st.trErr, err = storedDigestTransform(ctx, db, p.Transform); err != nil {
			return err
		}
		if st.open != nil {
			return nil
		}
		cp, ok, err := digestCheckpoint(ctx, db, c.id)
		if err != nil {
			return err
		}
		if st.unseeded = !ok; st.unseeded || st.trErr != nil {
			return nil
		}
		if st.published = digestPublished(cp, due); st.published {
			return nil
		}
		a, err := db.Tx().DigestAttempts(ctx, c.id)
		if err != nil {
			return err
		}
		// Another day's attempts are not day's: a new day starts again.
		if a.Day == day {
			st.attempts = a
		}
		if st.usedUp() {
			return nil
		}
		span := liveSpan(now, &cp)
		if st.window, err = readDigestWindow(ctx, db, p, span); err != nil {
			return err
		}
		st.window.Prev, err = readDigestPrev(ctx, db, c.id, span)
		return err
	})
	return st, err
}

// seedDigest is the first fetch of a feed with no checkpoint (D159):
// it sends nothing and writes the checkpoint, in a short write session of its
// own, at the current edition day's due instant with the newest article
// fetched by then (-1 with none). That day then counts as published, and the
// first edition, at the next due instant, covers what came after it (within
// the 72-hour floor). A checkpoint set meanwhile (by hand,
// drr_set_checkpoint) is kept. A cut fetch seeds nothing (D102).
func (c *Feed) seedDigest(ctx context.Context, p digestParams, due time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	id, seeded := int64(-1), false
	err := withDBCtx(ctx, true, func(ctx context.Context, db *DB) error {
		if _, ok, err := digestCheckpoint(ctx, db, c.id); err != nil || ok {
			return err
		}
		last, ok, err := db.Tx().LastIDFetchedBy(ctx, due.Unix())
		if err != nil {
			return err
		}
		if ok {
			id = last
		}
		if _, _, err := db.Tx().SetCheckpoint(ctx, digestCheckpointName(c.id), id, due.Unix()); err != nil {
			return err
		}
		seeded = true
		return nil
	})
	switch {
	case err != nil && ctx.Err() != nil:
		return ctx.Err()
	case err != nil:
		return fmt.Errorf("digest: the checkpoint not seeded: %w", err)
	case seeded:
		slog.Info("digest feed seeded: its first edition is the next due instant's", "feed", c,
			"checkpoint", id, "published", due.Format(time.RFC3339), "next", digestNextDue(p, due).Format(time.RFC3339))
	}
	return nil
}

// storedDigestTransform returns the stored transform called name, or why it
// cannot run a digest (missing, not parsing, or of another use) as unusable;
// err is the store's.
func storedDigestTransform(ctx context.Context, db *DB, name string) (t *aitx.Transform, unusable, err error) {
	stored, err := db.Transforms(ctx)
	if err != nil {
		return nil, nil, err
	}
	for _, s := range stored {
		if s.Name != name {
			continue
		}
		t, perr := aitx.Parse(s.Name, []byte(s.Spec))
		switch {
		case perr != nil:
			return nil, fmt.Errorf("digest: stored transform %q does not parse: %w", name, perr), nil
		case t.Use != aitx.UseDigest:
			return nil, fmt.Errorf("digest: transform %q has use %q, not %q", name, t.Use, aitx.UseDigest), nil
		}
		return t, nil, nil
	}
	return nil, fmt.Errorf("digest: no stored transform %q", name), nil
}

// digestNextDue is the due instant of the edition after the one due at due.
func digestNextDue(p digestParams, due time.Time) time.Time {
	y, m, d := due.UTC().Date()
	return time.Date(y, m, d+1, p.Hour, p.Min, 0, 0, time.UTC)
}

// digestStale reports whether ob was sent digestBatchStale or longer before
// now.
func digestStale(ob engine.AIBatch, now time.Time) bool {
	return now.Sub(time.Unix(ob.SentAt, 0)) >= digestBatchStale
}

// sendDigest composes the window, builds the request and sends it as one
// batch, recorded in the ledger with its spec and reservation. An empty or
// too large window, or a request the cap or the configuration refuses, is
// an error and no attempt, since nothing was paid for. A send the API fails
// may still have been created (its answer lost on the way back), so it counts
// its estimate and one attempt; so does a batch the ledger cannot record,
// which is cancelled: the estimate is counted in memory first, so the cap
// bounds the repeats even when the store cannot be written.
func (c *Feed) sendDigest(ctx context.Context, eng *aitx.Engine, p digestParams, st digestState, day string, due, now time.Time) error {
	w, recorded, err := composeDigestWindow(p, day, st.window)
	if err != nil {
		return fmt.Errorf("digest: the %s edition: %w", day, err)
	}
	spec := digestBatchSpec{Feed: c.id, Day: day, Due: due.Unix(), After: st.window.After, Upto: st.window.Upto,
		T: transformHash(st.tr), Transform: st.tr.Name, Lang: p.Lang, Arts: recorded}
	raw, err := jsonx.Marshal(spec)
	if err != nil {
		return fmt.Errorf("digest: the %s edition's spec: %w", day, err)
	}

	digestLedgerMu.Lock()
	defer digestLedgerMu.Unlock()
	if err := reserveDigestLocked(ctx, eng); err != nil {
		return fmt.Errorf("digest: reading the ledger: %w", err)
	}
	// The day's tokens other processes stored count against the cap too.
	syncDigestUsage(ctx, eng)
	req, err := eng.DigestRequest(st.tr, digestCustomID(c.id), w)
	if err != nil {
		return fmt.Errorf("digest: the %s edition not sent: %w", day, err)
	}
	traced, onItsWay := aitx.OnItsWay(ctx)
	id, err := eng.SendBatch(traced, []aitx.BatchRequest{req})
	if err != nil {
		if ctx.Err() != nil {
			if !onItsWay() {
				return ctx.Err()
			}
			// Cut once on its way, the create may have made a batch whose id
			// never came back, so the ledger never holds it: its estimate
			// counts, and so does an attempt, or a restart would send the day
			// again with that spend out of the cap.
			eng.CountEstimate(req.Estimate)
			bg := context.WithoutCancel(ctx)
			syncDigestUsage(bg, eng)
			if _, aerr := closeDigest(bg, c.id, "", day); aerr != nil {
				slog.Warn("digest attempt not counted", "feed", c, "day", day, "err", aerr)
			}
			return ctx.Err()
		}
		eng.CountEstimate(req.Estimate)
		syncDigestUsage(context.WithoutCancel(ctx), eng)
		n, aerr := closeDigest(ctx, c.id, "", day)
		if aerr != nil {
			return fmt.Errorf("digest: the %s edition's batch was not sent: %w (and its attempt not counted: %w)", day, err, aerr)
		}
		return fmt.Errorf("digest: the %s edition's batch was not sent; its estimate of %d tokens counts as spent (attempt %d of %d): %w",
			day, req.Estimate, n, digestMaxAttempts, err)
	}
	// The batch is sent and paid for: record it whatever ctx says, or cancel
	// it, since a batch the ledger does not hold is never received.
	b := engine.AIBatch{ID: id, Kind: digestBatchKind, Spec: string(raw), SentAt: now.Unix(), Reserved: req.Estimate}
	if err := withDBCtx(context.WithoutCancel(ctx), true, func(ctx context.Context, db *DB) error {
		_, err := db.Tx().RecordBatch(ctx, b, nil)
		return err
	}); err != nil {
		eng.CountEstimate(req.Estimate)
		cancelErr := cancelDigestBatch(context.WithoutCancel(ctx), eng, id)
		n, aerr := closeDigest(context.WithoutCancel(ctx), c.id, "", day)
		syncDigestUsage(context.WithoutCancel(ctx), eng)
		msg := fmt.Sprintf("digest: batch %s not recorded, so cancelled; its estimate of %d tokens counts as spent", id, req.Estimate)
		if cancelErr != nil {
			msg = fmt.Sprintf("digest: batch %s not recorded, and not cancelled (%v); its estimate of %d tokens counts as spent", id, cancelErr, req.Estimate)
		}
		if aerr != nil {
			return fmt.Errorf("%s (its attempt not counted: %w): %w", msg, aerr, err)
		}
		return fmt.Errorf("%s (attempt %d of %d): %w", msg, n, digestMaxAttempts, err)
	}
	if err := reserveDigestLocked(context.WithoutCancel(ctx), eng); err != nil {
		slog.Warn("digest reservation not updated", "feed", c, "batch", id, "err", err)
	}
	slog.Info("digest batch sent", "feed", c, "day", day, "batch", id, "articles", w.Len(), "tokens", req.Estimate)
	return nil
}

// composeDigestWindow is what the model reads of win: the window under the
// process's input cap, its header naming win's period and previous edition
// (D164), and the articles as a batch's spec records them (shared by
// a send and a preview, so both number the stories alike).
func composeDigestWindow(p digestParams, day string, win digestWindow) (*aitx.Window, []digestArt, error) {
	arts := make([]aitx.WindowArticle, len(win.Sources))
	recorded := make([]digestArt, len(win.Sources))
	for i, s := range win.Sources {
		arts[i] = aitx.WindowArticle{ID: s.ID, Feed: s.Feed, Title: s.Title, Link: s.Link, Text: s.Text}
		recorded[i] = digestArt{ID: s.ID, Feed: s.Feed, Title: s.Title, Link: s.Link}
	}
	h := aitx.Header{Lang: p.Lang, Date: day, From: win.From, To: win.To, Prev: win.Prev}
	w, err := h.Compose(arts, procDigestCfg.DigestMaxInput)
	return w, recorded, err
}

// digestEditionItem is the one item an edition is stored as: its GUID, the
// title and HTML of the answer, published at the edition's due instant, with
// no link (shared by a received batch and a preview).
func digestEditionItem(guid uint32, ed aitx.Edition, due time.Time) *mod.RawItem {
	return &mod.RawItem{GUID: guid, Title: ed.Title, Content: ed.HTML, Published: &due}
}

// digestPoll is what a poll of an open digest batch found: ended with its
// results, gone (why says how), or neither, with the failure, if any, that
// left it unread.
type digestPoll struct {
	ended, gone bool
	why         string
	results     []aitx.BatchResult
	err         error
}

// pollDigestBatch polls batch id and, once it has ended, reads its results
// whole. Its error is only ctx's: every other outcome is in the poll.
func pollDigestBatch(ctx context.Context, eng *aitx.Engine, id string) (digestPoll, error) {
	ended, err := eng.BatchEnded(ctx, id)
	switch {
	case errors.Is(err, aitx.ErrBatchGone):
		return digestPoll{gone: true, why: "gone: the API no longer knows it"}, nil
	case err != nil:
		if ctx.Err() != nil {
			return digestPoll{}, ctx.Err()
		}
		return digestPoll{err: fmt.Errorf("poll: %w", err)}, nil
	case !ended:
		return digestPoll{}, nil
	}
	var all []aitx.BatchResult
	readErr := eng.BatchResults(ctx, id, func(r aitx.BatchResult) error {
		all = append(all, r)
		return nil
	})
	switch {
	case readErr != nil && ctx.Err() != nil:
		return digestPoll{}, ctx.Err()
	case errors.Is(readErr, aitx.ErrBatchGone):
		return digestPoll{gone: true, why: "gone: its results are no longer served"}, nil
	case readErr != nil:
		return digestPoll{err: fmt.Errorf("results: %w", readErr)}, nil
	}
	return digestPoll{ended: true, results: all}, nil
}

// cancelDigestBatch asks the API to cancel batch id, best effort, under its
// own bound.
func cancelDigestBatch(ctx context.Context, eng *aitx.Engine, id string) error {
	cctx, cancel := context.WithTimeout(ctx, summaryCancelWait)
	defer cancel()
	return eng.CancelBatch(cctx, id)
}

// receiveDigest handles the feed's open batch, polled first whatever its age:
// gone is abandoned; not ended, unpolled or unreadable is left alone, or
// abandoned once stale; ended is read. An ended batch built with another
// transform than the stored one, or with none stored now, is closed unread;
// otherwise its one result is the edition, or a paid failure.
func (c *Feed) receiveDigest(ctx context.Context, eng *aitx.Engine, st digestState, now time.Time) (ingest.Result, error) {
	ob, s := *st.open, st.spec
	pr, err := pollDigestBatch(ctx, eng, ob.ID)
	switch {
	case err != nil:
		return ingest.Result{}, err
	case pr.gone:
		return ingest.Result{}, c.abandonDigest(ctx, eng, ob, s, pr.why)
	case !pr.ended && !digestStale(ob, now):
		if pr.err != nil {
			slog.Warn("digest batch not read; the next cycle tries again", "feed", c, "batch", ob.ID, "err", pr.err)
		}
		return ingest.Result{}, nil
	case !pr.ended:
		why := fmt.Sprintf("not received %s after its send", digestBatchStale)
		if pr.err != nil {
			why += fmt.Sprintf(" (%v)", pr.err)
		}
		if cerr := cancelDigestBatch(ctx, eng, ob.ID); cerr != nil {
			slog.Warn("digest batch not cancelled", "feed", c, "batch", ob.ID, "err", cerr)
		}
		return ingest.Result{}, c.abandonDigest(ctx, eng, ob, s, why+"; cancelled")
	}
	// Every path from here counts the answer's usage, when it has one: the
	// day's tokens are saved once it is counted.
	defer syncDigestUsage(context.WithoutCancel(ctx), eng)
	var res *aitx.BatchResult
	for i := range pr.results {
		if pr.results[i].CustomID == digestCustomID(c.id) {
			res = &pr.results[i]
			break
		}
	}

	if st.tr == nil || s.T != transformHash(st.tr) {
		// Built with another transform than the stored one, or none is
		// stored now: its answer is not this transform's to render. Paid
		// for, so counted; no attempt.
		if err := closeDigestUnread(ctx, eng, ob, s, pr.results); err != nil {
			return ingest.Result{}, err
		}
		reserveAfterClose(ctx, eng, ob)
		slog.Info("digest batch not applied: the digest transform changed or went since it was sent", "feed", c, "batch", ob.ID, "day", s.Day)
		return ingest.Result{}, nil
	}

	var why string
	var ed aitx.Edition
	switch {
	case res == nil:
		why = "has no result for the feed"
	case res.Message == nil:
		why = fmt.Sprintf("request %s", res.Failure)
		if res.Err != nil {
			why += fmt.Sprintf(" (%v)", res.Err)
		}
	default:
		w, err := s.window()
		if err != nil {
			why = fmt.Sprintf("spec holds no usable window: %v", err)
			eng.CountUsage(st.tr.Name, res.Message.Usage)
			break
		}
		var f *aitx.Failure
		// Counted again if a guard discards this record and the next cycle
		// reads the batch again: the safe side.
		if ed, f = eng.AnswerDigest(st.tr, w, res.Message); f != nil {
			why = "answer failed: " + f.Error()
		}
	}
	if why != "" {
		n, err := closeDigest(ctx, c.id, ob.ID, s.Day)
		if err != nil {
			return ingest.Result{}, closeFailed(ctx, ob, err)
		}
		reserveAfterClose(ctx, eng, ob)
		return ingest.Result{}, fmt.Errorf("digest: the %s edition's batch %s %s (attempt %d of %d)",
			s.Day, ob.ID, why, n, digestMaxAttempts)
	}

	guid := ingest.Hash(fmt.Sprintf("drr-digest:%d:%s:%s", c.id, s.Day, ob.ID))
	c.digestDone = &digestDone{GUID: guid, Batch: ob.ID, Checkpoint: digestCheckpointName(c.id),
		Upto: s.Upto, At: s.Due, Day: s.Day, Window: s.ids()}
	slog.Info("digest batch received", "feed", c, "day", s.Day, "batch", ob.ID, "stories", len(ed.Refs))
	return ingest.Result{Items: []*mod.RawItem{digestEditionItem(guid, ed, time.Unix(s.Due, 0))}}, nil
}

// window is the spec's window again, from its recorded articles: the same
// numbering and date the model was sent, with no text (rendering needs
// none), whether or not the articles are still stored.
func (s digestBatchSpec) window() (*aitx.Window, error) {
	arts := make([]aitx.WindowArticle, len(s.Arts))
	for i, a := range s.Arts {
		arts[i] = aitx.WindowArticle{ID: a.ID, Feed: a.Feed, Title: a.Title, Link: a.Link}
	}
	return aitx.ComposeWindow(s.Lang, s.Day, arts, 0)
}

// ids is the window's article ids in the order the model read them: every
// article the batch was sent with, cited by the answer or not (D167).
func (s digestBatchSpec) ids() []int64 {
	ids := make([]int64, len(s.Arts))
	for i, a := range s.Arts {
		ids[i] = a.ID
	}
	return ids
}

// usageName is the transform a batch's usage counts under: the spec's, else
// the default digest transform's name (a spec too old or too broken to say).
func (s digestBatchSpec) usageName() string {
	if s.Transform != "" {
		return s.Transform
	}
	return digestDefaultXform
}

// closeDigestUnread closes an ended batch whose answers will not be applied
// and counts every answer's usage, once the close is written (no attempt).
// The caller re-reads the reservations: a sweep holds the ledger lock.
func closeDigestUnread(ctx context.Context, eng *aitx.Engine, ob engine.AIBatch, s digestBatchSpec, results []aitx.BatchResult) error {
	if err := closeDigestBatch(ctx, ob.ID); err != nil {
		return closeFailed(ctx, ob, err)
	}
	for _, r := range results {
		if r.Message != nil {
			eng.CountUsage(s.usageName(), r.Message.Usage)
		}
	}
	return nil
}

// abandonDigest closes a batch that will not be received (stale or gone),
// counts its reservation as spent, since what it cost is unknown, and one
// attempt at its day, and returns the fetch's error.
func (c *Feed) abandonDigest(ctx context.Context, eng *aitx.Engine, ob engine.AIBatch, s digestBatchSpec, why string) error {
	n, err := closeDigest(ctx, c.id, ob.ID, s.Day)
	if err != nil {
		return closeFailed(ctx, ob, err)
	}
	eng.CountEstimate(ob.Reserved)
	syncDigestUsage(context.WithoutCancel(ctx), eng)
	reserveAfterClose(ctx, eng, ob)
	return fmt.Errorf("digest: the %s edition's batch %s %s; its reservation of %d tokens counts as spent (attempt %d of %d)",
		s.Day, ob.ID, why, ob.Reserved, n, digestMaxAttempts)
}

// closeDigest closes batch (when not empty) and counts one attempt of feed at
// day in one short write session, and returns the day's attempts. A cut
// fetch records nothing (D102): it returns ctx's error.
func closeDigest(ctx context.Context, feed int, batch, day string) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	var n int
	err := withDBCtx(ctx, true, func(ctx context.Context, db *DB) error {
		if batch != "" {
			if _, _, err := db.Tx().CloseBatch(ctx, batch, 0); err != nil {
				return err
			}
		}
		var err error
		n, err = db.Tx().AddDigestAttempt(ctx, feed, day)
		return err
	})
	return n, err
}

// closeDigestBatch closes batch in one short write session and counts no
// attempt: a batch no feed's day pays for (an orphan's, or one closed unread).
// A cut fetch records nothing (D102): it returns ctx's error.
func closeDigestBatch(ctx context.Context, batch string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return withDBCtx(ctx, true, func(ctx context.Context, db *DB) error {
		_, _, err := db.Tx().CloseBatch(ctx, batch, 0)
		return err
	})
}

// closeFailed is the fetch's error when a batch's close did not write: ctx's
// when the cycle cut the fetch, else the write's, with the batch left open
// for the next cycle.
func closeFailed(ctx context.Context, ob engine.AIBatch, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return fmt.Errorf("digest: batch %s not closed: %w", ob.ID, err)
}

// reserveAfterClose re-reads the reservations once ob is closed; a failure
// WARNs, leaving the reservation high until the next reserve.
func reserveAfterClose(ctx context.Context, eng *aitx.Engine, ob engine.AIBatch) {
	if err := reserveDigest(context.WithoutCancel(ctx), eng); err != nil {
		slog.Warn("digest reservation not updated", "batch", ob.ID, "err", err)
	}
}

// reserveDigest holds the open digest batches' reservations against the
// day's cap: the ledger's sum, which survives a restart and a day's turn.
func reserveDigest(ctx context.Context, eng *aitx.Engine) error {
	digestLedgerMu.Lock()
	defer digestLedgerMu.Unlock()
	return reserveDigestLocked(ctx, eng)
}

func reserveDigestLocked(ctx context.Context, eng *aitx.Engine) error {
	var open []engine.AIBatch
	if err := withDBCtx(ctx, false, func(ctx context.Context, db *DB) (err error) {
		open, err = db.Tx().OpenBatches(ctx, digestBatchKind)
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

// digestOrphan is an open digest batch no live #digest feed will receive:
// its spec does not decode (spec nil), or its feed is gone or no longer
// #digest.
type digestOrphan struct {
	ob   engine.AIBatch
	spec *digestBatchSpec
}

// sweepDigestBatches is every digest fetch's first step, under the ledger
// lock and before the feed's transform is loaded, so no transform problem
// blocks it: every open digest batch but those of live #digest feeds (each
// its own feed's) is an orphan. One whose spec does not decode is cancelled,
// best effort, and closed at once, its reservation counted as spent. Any
// other is polled first, as a feed's own batch is: ended, its usage is
// counted and it is closed unread; gone, closed with its reservation
// counted; not ended (or unpolled, unreadable) and stale, cancelled and
// closed with its reservation counted; otherwise left for a later sweep. No
// attempt is counted: the feed it would count against makes no edition.
// It ends by setting the engine's reservations from the ledger, so a
// restarted process holds them from its first digest fetch on.
func sweepDigestBatches(ctx context.Context, eng *aitx.Engine, self int, now time.Time) error {
	digestLedgerMu.Lock()
	defer digestLedgerMu.Unlock()
	var orphans []digestOrphan
	if err := withDBCtx(ctx, false, func(ctx context.Context, db *DB) error {
		open, err := db.Tx().OpenBatches(ctx, digestBatchKind)
		if err != nil {
			return err
		}
		var feeds map[int]*Feed
		var recipes map[string]Recipe
		for _, ob := range open {
			var s digestBatchSpec
			if jsonx.Unmarshal([]byte(ob.Spec), &s) != nil {
				orphans = append(orphans, digestOrphan{ob: ob})
				continue
			}
			if s.Feed == self {
				continue
			}
			if feeds == nil {
				if feeds, err = db.Feeds(ctx); err != nil {
					return err
				}
				if recipes, err = db.Recipes(ctx); err != nil {
					return err
				}
			}
			if f, ok := feeds[s.Feed]; ok && f.effective(recipes).Ingest == ingest.Digest {
				continue
			}
			orphans = append(orphans, digestOrphan{ob: ob, spec: &s})
		}
		return nil
	}); err != nil {
		return fmt.Errorf("digest: reading the ledger: %w", err)
	}
	counted := false
	defer func() {
		if counted {
			syncDigestUsage(context.WithoutCancel(ctx), eng)
		}
	}()
	for _, o := range orphans {
		c, err := closeOrphanDigest(ctx, eng, o, now)
		counted = counted || c
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			slog.Warn("digest batch with no feed not closed; the next sweep tries again", "batch", o.ob.ID, "err", err)
		}
	}
	if err := reserveDigestLocked(ctx, eng); err != nil {
		return fmt.Errorf("digest: reading the ledger: %w", err)
	}
	return nil
}

// closeOrphanDigest handles one orphan (sweepDigestBatches) and reports
// whether it counted tokens.
func closeOrphanDigest(ctx context.Context, eng *aitx.Engine, o digestOrphan, now time.Time) (bool, error) {
	ob := o.ob
	abandon := func(why string, cancel bool) (bool, error) {
		var cancelErr error
		if cancel {
			cancelErr = cancelDigestBatch(ctx, eng, ob.ID)
		}
		if err := closeDigestBatch(ctx, ob.ID); err != nil {
			return false, err
		}
		eng.CountEstimate(ob.Reserved)
		attrs := []any{"batch", ob.ID, "tokens", ob.Reserved}
		if cancelErr != nil {
			attrs = append(attrs, "cancel_err", cancelErr)
		}
		slog.Warn("digest batch closed: "+why+"; its reservation counts as spent", attrs...)
		return true, nil
	}
	if o.spec == nil {
		return abandon("its spec does not decode", true)
	}
	pr, err := pollDigestBatch(ctx, eng, ob.ID)
	switch {
	case err != nil:
		return false, err
	case pr.gone:
		return abandon(fmt.Sprintf("its feed %d is gone or no longer #digest, and the batch is %s", o.spec.Feed, pr.why), false)
	case !pr.ended && !digestStale(ob, now):
		return false, nil
	case !pr.ended:
		why := fmt.Sprintf("its feed %d is gone or no longer #digest, and it was not received %s after its send", o.spec.Feed, digestBatchStale)
		if pr.err != nil {
			why += fmt.Sprintf(" (%v)", pr.err)
		}
		return abandon(why, true)
	}
	if err := closeDigestUnread(ctx, eng, ob, *o.spec, pr.results); err != nil {
		return false, err
	}
	slog.Info("digest batch closed unread: its feed is gone or no longer #digest", "batch", ob.ID, "feed_id", o.spec.Feed, "day", o.spec.Day)
	return true, nil
}

// commitDigest is the edition's half of its feed's write session
// (commitFeed), inside the session's transaction once the guards kept the
// record: an edition the session appended moves the feed's checkpoint to
// (Upto, At), closes its batch and deletes the attempts row; one it did not
// (the pipe dropped it, the watermark skipped it, or the fetch failed after
// it) still closes the batch, and counts one attempt at its day. It returns
// that attempt's number, 0 when the edition was stored.
func commitDigest(ctx context.Context, tx *engine.Tx, feedID int, dd *digestDone, items []*Item) (int, error) {
	if _, _, err := tx.CloseBatch(ctx, dd.Batch, 0); err != nil {
		return 0, err
	}
	for _, it := range items {
		if it.guid != dd.GUID {
			continue
		}
		if _, _, err := tx.SetCheckpoint(ctx, dd.Checkpoint, dd.Upto, dd.At); err != nil {
			return 0, err
		}
		return 0, tx.ClearDigestAttempts(ctx, feedID)
	}
	return tx.AddDigestAttempt(ctx, feedID, dd.Day)
}

// digestCommitted is commitFeed's step after a session that ran
// commitDigest: the WARN for an edition not stored, with its cause (the
// fetch failed after the edition; the edition is older than the feed's
// watermark, which the watermark skip and the stale-response guard drop; else
// the pipe), and the reservations re-read, the batch being closed.
func digestCommitted(ctx context.Context, f *Feed, dd *digestDone, attempt int, priorWatermark int64) {
	if attempt > 0 {
		cause := "pipe"
		switch {
		case f.FetchError != "":
			cause = "fetch error"
		case dd.At < priorWatermark:
			cause = "watermark"
		}
		slog.Warn("digest edition not stored", "feed", f, "batch", dd.Batch, "day", dd.Day, "cause", cause,
			"attempt", attempt, "of", digestMaxAttempts, "fetch_error", f.FetchError)
	}
	if eng := procDigest; eng != nil {
		if err := reserveDigest(context.WithoutCancel(ctx), eng); err != nil {
			slog.Warn("digest reservation not updated", "feed", f, "batch", dd.Batch, "err", err)
		}
	}
}

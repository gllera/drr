package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"drr/aitx"
	"drr/ingest"
	"drr/mod"
)

// previewDigest is the #digest ingest of a preview (D159, the digest design §5.6):
// the edition the feed would make now, from one live Messages call over the
// URL's window of the last 24 hours, whatever the feed's checkpoint says: c is
// a stored feed or only a URL, and a preview reads no checkpoint. With a day
// on ctx (`drr preview --day`, withDigestDay) it replays that past day's
// edition instead (replaySpan, D165): due at the day's at, over
// the 24 hours up to it, with the previous edition as of then; a day whose
// edition is still to come is refused.
//
// It runs in any process with a usable digest engine and writes nothing: no
// batch is sent, the ledger is not swept and no attempt or checkpoint moves.
// The engine's own call counts against the day's cap, which is read first and
// saved after, as the other previews' are. Its item is dated as the day's
// edition is, with a GUID of its own.
func (c *Feed) previewDigest(ctx context.Context, _ *fetchRun) (ingest.Result, error) {
	p, err := parseDigestURL(c.URL)
	if err != nil {
		return ingest.Result{}, err
	}
	now := digestNow()
	day, due := digestDue(p, now)
	replay, replaying := digestDayOf(ctx)
	if replaying {
		y, m, d := replay.Date()
		due = time.Date(y, m, d, p.Hour, p.Min, 0, 0, time.UTC)
		day = due.Format(time.DateOnly)
		if due.After(now) {
			return ingest.Result{}, refuse("--day %s: its edition is due at %s, in the future: only a past edition replays",
				day, due.Format(time.RFC3339))
		}
	}
	eng, why := usableDigest()
	if eng == nil {
		return ingest.Result{}, fmt.Errorf("digest: %s", why)
	}
	var tr *aitx.Transform
	var unusable error
	var win digestWindow
	if err := withDBCtx(ctx, false, func(ctx context.Context, db *DB) (err error) {
		if tr, unusable, err = storedDigestTransform(ctx, db, p.Transform); err != nil || unusable != nil {
			return err
		}
		span := liveSpan(now, nil)
		if replaying {
			if span, err = replaySpan(ctx, db, due); err != nil {
				return err
			}
		}
		if win, err = readDigestWindow(ctx, db, p, span); err != nil {
			return err
		}
		win.Prev, err = previewDigestPrev(ctx, db, c.URL, span)
		return err
	}); err != nil {
		return ingest.Result{}, err
	}
	if unusable != nil {
		return ingest.Result{}, unusable
	}
	w, _, err := composeDigestWindow(p, day, win)
	if err != nil {
		return ingest.Result{}, fmt.Errorf("digest: the %s edition: %w", day, err)
	}
	// The cap sees what serve's open batches hold and the day other processes
	// stored. The ledger lock is taken for the read only: in serve's process a
	// send's reserve-then-record holds it, and a SetReserved in between would
	// drop the in-flight send's reservation.
	if err := reserveDigest(ctx, eng); err != nil {
		return ingest.Result{}, fmt.Errorf("digest: reading the ledger: %w", err)
	}
	syncDigestUsage(ctx, eng)
	defer syncDigestUsage(context.WithoutCancel(ctx), eng)
	ed, f := eng.Digest(ctx, tr, w)
	if f != nil {
		return ingest.Result{}, fmt.Errorf("digest: the %s edition: %w", day, f)
	}
	guid := ingest.Hash(fmt.Sprintf("drr-digest:preview:%s:%s:%s:%s", strings.Join(p.Tags, ","), p.Lang, p.Transform, day))
	return ingest.Result{Items: []*mod.RawItem{digestEditionItem(guid, ed, due)}}, nil
}

// previewDigestPrev is a preview's previous edition (D164): that
// of the stored feed whose URL is url, read over s as a send reads its own;
// nil for a URL no feed holds. A preview's Feed is only its URL, so the feed
// is found by it (a digest URL belongs to one feed, D92).
func previewDigestPrev(ctx context.Context, db *DB, url string, s digestSpan) (*aitx.Previous, error) {
	id, ok, err := db.Tx().FeedIDByURL(ctx, url)
	if err != nil || !ok {
		return nil, err
	}
	return readDigestPrev(ctx, db, id, s)
}

// digestDayKey carries `drr preview --day`'s day on a context (D165).
type digestDayKey struct{}

// withDigestDay returns ctx carrying day, a UTC date as YYYY-MM-DD, for a
// preview to replay that day's #digest edition (D165): only `drr
// preview --day` sets it, so MCP's preview and POST /api/preview never
// replay. A day that does not parse is refused.
func withDigestDay(ctx context.Context, day string) (context.Context, error) {
	d, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return ctx, refuse("--day %q: want a UTC date as YYYY-MM-DD", day)
	}
	return context.WithValue(ctx, digestDayKey{}, d), nil
}

// digestDayOf is the day withDigestDay put on ctx, if any.
func digestDayOf(ctx context.Context) (time.Time, bool) {
	d, ok := ctx.Value(digestDayKey{}).(time.Time)
	return d, ok
}

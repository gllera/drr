package main

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"drr/engine"
	"drr/ingest"
	"drr/mod"
)

// checkupNow is the checkup's clock; tests swap it.
var checkupNow = time.Now

// checkupDone is the per-run carrier of a #checkup feed's edition: set by
// fetchCheckup whenever it decided an edition was due, read by the feed's
// write session, which moves the checkpoint whether or not the edition was
// stored, so no drop can make the next cycle build it again. Held marks an
// edition the seen check already holds: nothing was built or returned.
type checkupDone struct {
	GUID uint32
	At   int64
	Held bool
}

// fetchCheckup is the #checkup ingest (D175): drr's own, run inside the
// fetch by any process (no batch, no money). It makes one edition when the
// feed has no checkpoint (the first fetch makes one at once) or the checkpoint
// is older than the latest due instant, and otherwise returns nothing. An
// edition whose GUID the feed has already seen (a first edition made on the due
// day before its time) is not built: the checkpoint moves and no item returns.
// A preview builds one whatever the checkpoint says and writes nothing. It
// reads the store in one read session; no write transaction and no command
// runs here.
func (c *Feed) fetchCheckup(ctx context.Context, run *fetchRun) (ingest.Result, error) {
	p, err := parseCheckupURL(c.URL)
	if err != nil {
		return ingest.Result{}, err
	}
	preview := run != nil && run.preview
	now := checkupNow().UTC()
	var (
		rep  checkupReport
		prev *engine.Checkpoint
		done *checkupDone
		made bool
	)
	err = withDBCtx(ctx, false, func(ctx context.Context, db *DB) error {
		if !preview {
			cp, found, err := checkpointNamed(ctx, db, checkupCheckpointName(c.id))
			if err != nil {
				return err
			}
			if found {
				if cp.At >= checkupDue(p, now).Unix() {
					return nil
				}
				prev = &cp
			}
			guid := checkupGUID(checkupEditionAt(p, now, prev))
			if c.checkupSeen(run, guid) {
				done = &checkupDone{GUID: guid, At: now.Unix(), Held: true}
				return nil
			}
		}
		rep, err = buildCheckupReport(ctx, db, c, p, now, prev)
		made = err == nil
		return err
	})
	if err != nil {
		return ingest.Result{}, fmt.Errorf("checkup: %w", err)
	}
	if done != nil {
		c.checkupDone = done
	}
	if !made {
		return ingest.Result{}, nil
	}
	body, err := renderCheckup(rep)
	if err != nil {
		return ingest.Result{}, err
	}
	at := rep.Date
	guid := checkupGUID(at)
	if !preview {
		c.checkupDone = &checkupDone{GUID: guid, At: now.Unix()}
	}
	return ingest.Result{Items: []*mod.RawItem{{GUID: guid, Title: rep.Title(), Content: body, Published: &at}}}, nil
}

// checkupGUID is the dedup GUID of the edition dated at.
func checkupGUID(at time.Time) uint32 {
	return ingest.Hash("checkup:" + at.UTC().Format(time.DateOnly))
}

// checkupSeen asks the seen check fetchURL will apply whether the feed already
// holds guid: any pool row with the pool on, else the feed's window.
func (c *Feed) checkupSeen(run *fetchRun, guid uint32) bool {
	pooled, flagged := run.seen.lookup(c.id, guid)
	if c.dedupDays(run.dedupDays) > 0 {
		return pooled
	}
	return flagged
}

// commitCheckup is commitFeed's step in the session that applied a record with
// a checkupDone: the checkpoint moves to cd.At whether or not the edition was
// appended, to its id when it was and to -1 when it was dropped (already held,
// below the watermark, or by the pipe). ids are the appended items' ids, in
// items' order. It reports whether the edition was stored.
func commitCheckup(ctx context.Context, tx *engine.Tx, feedID int, cd *checkupDone, items []*Item, ids []int64) (bool, error) {
	id := int64(-1)
	for i, it := range items {
		if it.guid == cd.GUID && i < len(ids) {
			id = ids[i]
		}
	}
	_, _, err := tx.SetCheckpoint(ctx, checkupCheckpointName(feedID), id, cd.At)
	return id >= 0, err
}

// checkupCommitted is commitFeed's step after the session: one Info line, that
// the edition is stored or that it was dropped and why.
func checkupCommitted(f *Feed, cd *checkupDone, stored bool) {
	switch {
	case stored:
		slog.Info("checkup edition stored", "feed", f)
	case cd.Held:
		slog.Info("checkup edition dropped: already held", "feed", f)
	default:
		slog.Info("checkup edition dropped: below the feed's watermark or by the pipe", "feed", f)
	}
}

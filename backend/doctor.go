// The feed doctor's store reads (D173): which feeds the content checks
// may judge, and from which article on.
package main

import (
	"context"
	"log/slog"
	"slices"
	"strconv"
	"time"

	"drr/doctor"
	"drr/engine"
	"drr/internal/jsonx"
	"drr/trace"
)

// cfgCheckpointName names the checkpoint that marks a feed's last config
// change: the checks count only articles stored after it.
func cfgCheckpointName(feedID int) string { return "cfg-" + strconv.Itoa(feedID) }

// markAcknowledged sets Acknowledged on the findings of feed f that an ack covers.
func markAcknowledged(fs []doctor.Finding, f *Feed, acks []checkupAck) {
	for i := range fs {
		fs[i].Acknowledged = slices.ContainsFunc(acks, func(a checkupAck) bool { return a.covers(f, fs[i].Check) })
	}
}

// sampleSize is the content checks' sample: a feed's newest articles.
const sampleSize = 10

// feedContent is one feed's findings (checks 1-6) and the state they were
// taken in.
type feedContent struct {
	Findings     []doctor.Finding
	WaitingSince int64    // the config change the feed waits on; 0 when not waiting
	Sample       [2]int64 // oldest and newest fetched_at of the sample
	// TracesFailed is a read of traces.db that failed for this feed: checks
	// 4-6 did not run for it, and the caller reads the file no more
	// (doctorTraceReads.saw; D176, checkup I2).
	TracesFailed bool
}

// recordingDays is how far back checks 4-6 read the recordings.
const recordingDays = 7

// recorderStale is how long the recorder may record nothing before checks 4-6
// count as not checked since its last recording: serve records every feed
// it fetches, many times a day, so a day of silence is a stopped recorder
// (D176, Review Focus 5).
const recorderStale = 24 * time.Hour

// doctorTraces opens the data dir's traces.db for the doctor's reads: nil
// when there is none, and nil with a WARN and unreadable true when it cannot
// be opened, so the checks over the store still answer (D176). The
// caller closes it, in the same call, and never holds it across a write
// session.
func doctorTraces(ctx context.Context, dir string) (tr *trace.Store, unreadable bool) {
	tr, err := openTracesRead(ctx, dir)
	if err != nil {
		slog.Warn("traces.db unreadable: fallbacks, coverage and removals not checked", "err", err)
		return nil, true
	}
	return tr, false
}

// doctorTraceReads is traces.db as one doctor call (drr_feed_health with
// content, a checkup edition) reads it (D176): opened and its Stats
// read once, closed by the caller before the call returns. The first failure
// ends the reading, so a damaged file costs the call its recordings and
// nothing else (checkup I2, replay I4): a file that cannot be opened or
// whose Stats fail is read for no feed, and after a feed whose read failed
// (feedContent.TracesFailed) the remaining feeds are checked over the store
// only. state then says traces.db unreadable.
type doctorTraceReads struct {
	file       *trace.Store // the open file, nil without one
	tr         *trace.Store // what the next feed's checks read: file, or nil once reading ended
	stats      trace.Stats
	statsErr   error
	unreadable bool // the open, or a feed's read, failed
}

// openDoctorTraces opens dir's traces.db for one doctor call.
func openDoctorTraces(ctx context.Context, dir string) *doctorTraceReads {
	d := &doctorTraceReads{}
	if d.file, d.unreadable = doctorTraces(ctx, dir); d.file == nil {
		return d
	}
	if d.stats, d.statsErr = d.file.Stats(ctx); d.statsErr != nil {
		slog.Warn("traces.db unreadable: fallbacks, coverage and removals not checked", "err", d.statsErr)
		return d
	}
	d.tr = d.file
	return d
}

// store is what the next feed's checks read: nil without a file, and once
// the reading ended.
func (d *doctorTraceReads) store() *trace.Store { return d.tr }

// saw ends the reading after a feed whose read of traces.db failed.
func (d *doctorTraceReads) saw(fc feedContent) {
	if fc.TracesFailed {
		d.tr, d.unreadable = nil, true
	}
}

// state is tracesState of this call's reads at now.
func (d *doctorTraceReads) state(now int64) (since, newest int64, note string) {
	return tracesState(d.stats, d.statsErr, d.unreadable, now)
}

func (d *doctorTraceReads) close() {
	if d.file != nil {
		_ = d.file.Close()
	}
}

// tracesState is what checks 4-6 can say of the recordings at now
// (D176): since and newest are the oldest and newest recorded fetch's
// at (0 when the file is unreadable or holds none), and note is "" when the
// checks read a live recorder, else why their silence vouches for nothing:
// the file is unreadable (statsErr, or unreadable: its open or a feed's read
// failed), holds no recording, or holds none newer than recorderStale before
// now (a stopped recorder is not "checked", Review Focus 5; the checks still
// judge what it recorded before).
func tracesState(st trace.Stats, statsErr error, unreadable bool, now int64) (since, newest int64, note string) {
	switch {
	case unreadable || statsErr != nil:
		return 0, 0, "Fallbacks not checked: traces.db unreadable."
	case st.Newest == 0:
		return 0, 0, "Fallbacks not checked: no recordings."
	case now-st.Newest > int64(recorderStale/time.Second):
		note = "Fallbacks not checked since " + checkupDay(time.Unix(st.Newest, 0)) + ": nothing recorded since."
	}
	return st.Oldest, st.Newest, note
}

// feedContentFindings runs checks 1-3 over a Summarize feed's sample: the
// newest sampleSize articles stored after the feed's cfg checkpoint
// (ListArticles lists newest first and After is only a lower bound), or the
// newest overall without one. With fewer than doctor.MinSample after a
// checkpoint the feed waits and has no finding. With tr, checks 4 (fallbacks)
// and 6 (stripped) run for every feed and check 5 (coverage) for Summarize
// feeds, over the recordings of the last 7 days that follow the feed's
// config change (D176, D177). A read of tr that fails
// skips checks 4-6 for the feed with one WARN and sets TracesFailed: a
// damaged traces.db never fails the call (checkup I2). Reads the stores only
// (D173).
func feedContentFindings(ctx context.Context, db *DB, tr *trace.Store, f *Feed, now int64) (feedContent, error) {
	var out feedContent
	cps, err := db.Tx().Checkpoints(ctx)
	if err != nil {
		return out, err
	}
	var cp *engine.Checkpoint
	since := now - recordingDays*86400
	if i := slices.IndexFunc(cps, func(c engine.Checkpoint) bool { return c.Name == cfgCheckpointName(f.id) }); i >= 0 {
		cp = &cps[i]
		since = max(since, cp.At)
	}
	if f.Summarize {
		if err := articleChecks(ctx, db, f, cp, now, &out); err != nil || out.WaitingSince != 0 {
			return out, err
		}
	}
	if tr == nil {
		return out, nil
	}
	fs, err := traceChecks(ctx, tr, f, since)
	if err != nil {
		// A cancelled call is the caller's error, not a damaged file.
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		slog.Warn("traces.db read failed: fallbacks, coverage and removals not checked", "feed", f, "err", err)
		out.TracesFailed = true
		return out, nil
	}
	out.Findings = append(out.Findings, fs...)
	return out, nil
}

// traceChecks is checks 4-6 over feed f's recordings in fetches at or after
// since; any read error returns, and no finding with it.
func traceChecks(ctx context.Context, tr *trace.Store, f *Feed, since int64) ([]doctor.Finding, error) {
	noteRows, err := tr.NotesSince(ctx, f.id, since)
	if err != nil {
		return nil, err
	}
	notes := make([]doctor.NoteSample, len(noteRows))
	for i, r := range noteRows {
		notes[i] = doctor.NoteSample{Article: r.Article, Notes: r.Notes}
	}
	// Check 4 counts out of every item recorded in the window, noted or not
	// ("4 of 12", spec §4): CountSince filters on the fetch's at, as
	// NotesSince does, so both read the same items.
	recorded, err := tr.CountSince(ctx, f.id, since, "")
	if err != nil {
		return nil, err
	}
	out := doctor.Fallbacks(notes, recorded)
	if f.Summarize {
		rows, err := tr.CoverageSince(ctx, f.id, since)
		if err != nil {
			return nil, err
		}
		samples := make([]doctor.CoverageSample, len(rows))
		for i, r := range rows {
			samples[i] = doctor.CoverageSample{Article: r.Article, Share: r.Share}
			var rep doctor.Coverage
			if len(r.Report) > 0 && jsonx.Unmarshal(r.Report, &rep) == nil && len(rep.Missing) > 0 {
				samples[i].Missing = rep.Missing[0]
			}
		}
		out = append(out, doctor.LowCoverage(samples)...)
	}
	// Check 6 reads the removals of stored articles only, so every sample
	// has its article (StripSample's -1 is for none), and only the newest.
	strips, err := tr.StrippedSince(ctx, f.id, since, doctor.StripDriftMaxSample)
	if err != nil {
		return nil, err
	}
	removed := make([]doctor.StripSample, len(strips))
	for i, r := range strips {
		removed[i] = doctor.StripSample{Article: r.Article, Title: r.Title, Stripped: r.Stripped}
	}
	return append(out, doctor.StripDrift(removed)...), nil
}

// articleChecks is checks 1-3 over a Summarize feed's article sample.
func articleChecks(ctx context.Context, db *DB, f *Feed, cp *engine.Checkpoint, now int64, out *feedContent) error {
	q := engine.ArticleQuery{FeedIDs: []int{f.id}, Limit: sampleSize}
	if cp != nil {
		q.After = &cp.ID
	}
	page, err := db.Tx().ListArticles(ctx, q)
	if err != nil {
		return err
	}
	if len(page.Articles) < doctor.MinSample {
		if cp != nil {
			out.WaitingSince = cp.At
		}
		return nil
	}
	// An article whose member does not decode lists with no content
	// (ListArticles WARNs, naming it) and is judged as the reader would show
	// it: empty, which is the thin case the check exists for.
	arts := make([]doctor.Article, len(page.Articles))
	for i, a := range page.Articles {
		arts[i] = doctor.Article{ID: a.ID, Title: a.Title, Link: a.Link, Content: a.Content, FetchedAt: a.FetchedAt}
	}
	out.Sample = [2]int64{arts[len(arts)-1].FetchedAt, arts[0].FetchedAt}
	if t := doctor.Thin(arts); t != nil {
		out.Findings = append(out.Findings, *t)
	}
	out.Findings = append(out.Findings, doctor.Repeated(ctx, arts)...)
	rows, err := db.Tx().FeedTitlesSince(ctx, f.id, now-doctor.DuplicateDays*86400)
	if err != nil {
		return err
	}
	titles := make([]doctor.Title, 0, len(rows))
	for _, r := range rows {
		if cp == nil || r.ID > cp.ID {
			titles = append(titles, doctor.Title{ID: r.ID, Title: r.Title, FetchedAt: r.FetchedAt})
		}
	}
	out.Findings = append(out.Findings, doctor.Duplicates(titles)...)
	return nil
}

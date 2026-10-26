// The feed doctor's store reads (D173): which feeds the content checks
// may judge, and from which article on.
package main

import (
	"context"
	"slices"
	"strconv"

	"drr/doctor"
	"drr/engine"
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

// feedContent is one feed's content findings (checks 1-3) and the state they
// were taken in.
type feedContent struct {
	Findings     []doctor.Finding
	WaitingSince int64    // the config change the feed waits on; 0 when not waiting
	Sample       [2]int64 // oldest and newest fetched_at of the sample
}

// feedContentFindings runs checks 1-3 over f's sample: the newest
// sampleSize articles stored after the feed's cfg checkpoint (ListArticles
// lists newest first and After is only a lower bound), or the newest overall
// without one. With fewer than doctor.MinSample after a checkpoint the feed
// waits and has no finding. Reads the store only (D173).
func feedContentFindings(ctx context.Context, db *DB, f *Feed, now int64) (feedContent, error) {
	var out feedContent
	cps, err := db.Tx().Checkpoints(ctx)
	if err != nil {
		return out, err
	}
	q := engine.ArticleQuery{FeedIDs: []int{f.id}, Limit: sampleSize}
	var cp *engine.Checkpoint
	if i := slices.IndexFunc(cps, func(c engine.Checkpoint) bool { return c.Name == cfgCheckpointName(f.id) }); i >= 0 {
		cp = &cps[i]
		q.After = &cp.ID
	}
	page, err := db.Tx().ListArticles(ctx, q)
	if err != nil {
		return out, err
	}
	if len(page.Articles) < doctor.MinSample {
		if cp != nil {
			out.WaitingSince = cp.At
		}
		return out, nil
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
	out.Findings = append(out.Findings, doctor.Repeated(arts)...)
	rows, err := db.Tx().FeedTitlesSince(ctx, f.id, now-doctor.DuplicateDays*86400)
	if err != nil {
		return out, err
	}
	titles := make([]doctor.Title, 0, len(rows))
	for _, r := range rows {
		if cp == nil || r.ID > cp.ID {
			titles = append(titles, doctor.Title{ID: r.ID, Title: r.Title, FetchedAt: r.FetchedAt})
		}
	}
	out.Findings = append(out.Findings, doctor.Duplicates(titles)...)
	return out, nil
}

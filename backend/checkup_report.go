package main

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"drr/doctor"
	"drr/engine"
	"drr/ingest"
)

// The weekly checkup's report (D175): what the feed doctor found over
// the whole store, read in one session and written by templates
// (checkup_render.go), never by an AI. It reads the store only: no network, no
// command.

const (
	// checkupQuietDays is how long a healthy feed may store nothing new before
	// the checkup calls it quiet.
	checkupQuietDays = 21
	// checkupSampleLinks is how many sample articles an entry links.
	checkupSampleLinks = 2
	// checkupMaxError cuts an error text in a group's label and key.
	checkupMaxError = 120
)

// checkupSample is one linked sample article of a content entry.
type checkupSample struct {
	ID    int64
	Title string
}

// checkupContent is one content finding of one feed, with its linked samples.
type checkupContent struct {
	Feed    *Feed
	F       doctor.Finding
	Samples []checkupSample
}

// checkupGroup is the feeds that fail or stale alike: one tag, one status, one
// error text. Since is the oldest last successful fetch among them, 0 when none
// ever succeeded.
type checkupGroup struct {
	Label         string
	Feeds         []string
	Status, Error string
	Since         int64
}

// checkupQuiet is a healthy feed that stored nothing new for Days days. Since
// is when it went quiet: its newest article's fetched_at plus checkupQuietDays.
type checkupQuiet struct {
	Feed  string
	Days  int
	Since int64
}

// checkupWaiting is a feed whose config changed at Since and that has too few
// new articles to be judged.
type checkupWaiting struct {
	Feed  string
	Since int64
}

// checkupReport is everything one edition says.
type checkupReport struct {
	Date      time.Time // the edition's date: the due instant, or now for a first edition
	Content   []checkupContent
	Failing   []checkupGroup
	Quiet     []checkupQuiet
	StillOpen []string // lines for groups and quiet feeds already open at the previous edition
	Waiting   []checkupWaiting
	Acked     []string // the acknowledged findings, each with this week's number
	Next      time.Time
}

// Title is the edition's title; the count is its Content, Failing and Quiet
// entries (still open, waiting and acknowledged ones are not new).
func (r checkupReport) Title() string {
	n := len(r.Content) + len(r.Failing) + len(r.Quiet)
	head := "Checkup, " + checkupDay(r.Date) + ": "
	switch n {
	case 0:
		return head + "all feeds look fine"
	case 1:
		return head + "1 thing to look at"
	}
	return fmt.Sprintf("%s%d things to look at", head, n)
}

// checkupDay is a date as the edition writes it: "2 November".
func checkupDay(t time.Time) string { return t.UTC().Format("2 January") }

// checkupEditionAt is the instant an edition is dated: the due instant, or now
// for a feed's first edition (prev nil: no checkpoint).
func checkupEditionAt(p checkupParams, now time.Time, prev *engine.Checkpoint) time.Time {
	if prev == nil {
		return now.UTC()
	}
	return checkupDue(p, now)
}

// checkupNextAfter is the next edition's date: the first due instant after now
// whose date differs from the edition's own, so a first edition made on the due
// day before its time is not followed by a second one that day.
func checkupNextAfter(p checkupParams, now, at time.Time) time.Time {
	next := checkupNextDue(p, checkupDue(p, now))
	for next.Format(time.DateOnly) == at.UTC().Format(time.DateOnly) {
		next = checkupNextDue(p, next)
	}
	return next
}

// buildCheckupReport reads the store in the caller's one session and builds the
// report at now. prev is the feed's checkpoint as it stood before this
// edition, nil for a first edition, whose Still open section is therefore
// empty but for the waiting feeds. self and every feed whose effective ingest
// is #digest or #checkup are left out.
func buildCheckupReport(ctx context.Context, db *DB, self *Feed, p checkupParams, now time.Time, prev *engine.Checkpoint) (checkupReport, error) {
	at := checkupEditionAt(p, now, prev)
	r := checkupReport{Date: at, Next: checkupNextAfter(p, now, at)}
	var prevAt int64
	if prev != nil {
		prevAt = prev.At
	}
	feeds, err := db.Feeds(ctx)
	if err != nil {
		return r, err
	}
	recipes, err := db.Recipes(ctx)
	if err != nil {
		return r, err
	}
	acks, err := checkupAcks(ctx, db)
	if err != nil {
		return r, err
	}
	acks = append(acks, p.OK...) // a preview's feed may not be stored
	acked := func(f *Feed, check string) bool {
		return slices.ContainsFunc(acks, func(a checkupAck) bool { return a.covers(f, check) })
	}
	unix := now.Unix()
	type groupKey struct{ tag, status, err string }
	groups := map[groupKey][]*Feed{}
	ackedFailing := map[string][]*Feed{} // tag -> feeds
	var ackedLines []string
	for _, id := range slices.Sorted(maps.Keys(feeds)) {
		f := feeds[id]
		switch f.effective(recipes).Ingest {
		case ingest.Digest, ingest.Checkup:
			continue
		}
		if self != nil && self.URL == f.URL {
			continue
		}
		status, _ := feedStatus(f.FetchError, f.FailStreak, f.LastOK, unix)
		if status != healthOK {
			if acked(f, "failing") {
				ackedFailing[f.Tag] = append(ackedFailing[f.Tag], f)
			} else {
				k := groupKey{f.Tag, status, truncated(f.FetchError)}
				groups[k] = append(groups[k], f)
			}
		}
		if f.Summarize {
			if err := r.addContent(ctx, db, f, unix, acked, &ackedLines); err != nil {
				return r, err
			}
		}
		if status != healthOK {
			continue
		}
		// Quiet needs a newest article to date from: a healthy feed that
		// stored nothing at all is not listed.
		page, err := db.Tx().ListArticles(ctx, engine.ArticleQuery{FeedIDs: []int{f.id}, Limit: 1})
		if err != nil {
			return r, err
		}
		if len(page.Articles) == 0 || unix-page.Articles[0].FetchedAt < checkupQuietDays*86400 {
			continue
		}
		newest := page.Articles[0].FetchedAt
		days := int((unix - newest) / 86400)
		if acked(f, "quiet") {
			ackedLines = append(ackedLines, fmt.Sprintf("%s (quiet, %d days)", f.Title, days))
			continue
		}
		r.Quiet = append(r.Quiet, checkupQuiet{Feed: f.Title, Days: days, Since: newest + checkupQuietDays*86400})
	}
	for tag, fs := range ackedFailing {
		if tag == "" || len(fs) == 1 {
			for _, f := range fs {
				ackedLines = append(ackedLines, f.Title+" ("+checkupFailingNote(f)+")")
			}
			continue
		}
		ackedLines = append(ackedLines, fmt.Sprintf("%d %s feeds (%s)", len(fs), tag, checkupFailingNote(fs...)))
	}
	slices.Sort(ackedLines)
	r.Acked = ackedLines
	for k, fs := range groups {
		g := checkupGroup{Status: k.status, Error: k.err}
		for _, f := range fs {
			g.Feeds = append(g.Feeds, f.Title)
			if f.LastOK > 0 && (g.Since == 0 || f.LastOK < g.Since) {
				g.Since = f.LastOK
			}
		}
		slices.Sort(g.Feeds)
		switch {
		case len(fs) == 1:
			g.Label = fs[0].Title
		case k.tag != "":
			g.Label = fmt.Sprintf("%d %s feeds", len(fs), k.tag)
		default:
			g.Label = fmt.Sprintf("%d feeds", len(fs))
		}
		r.Failing = append(r.Failing, g)
	}
	slices.SortFunc(r.Failing, func(a, b checkupGroup) int {
		return cmp.Or(cmp.Compare(len(b.Feeds), len(a.Feeds)), cmp.Compare(a.Label, b.Label), cmp.Compare(a.Error, b.Error))
	})
	slices.SortFunc(r.Quiet, func(a, b checkupQuiet) int {
		return cmp.Or(cmp.Compare(b.Days, a.Days), cmp.Compare(a.Feed, b.Feed))
	})
	slices.SortFunc(r.Waiting, func(a, b checkupWaiting) int { return cmp.Compare(a.Feed, b.Feed) })
	// A group or a quiet feed that started before the previous edition is no
	// news: one line under Still open. Never for a first edition, and never for
	// a group with no successful fetch to date it from.
	r.Failing = slices.DeleteFunc(r.Failing, func(g checkupGroup) bool {
		if prev == nil || g.Since == 0 || g.Since >= prevAt {
			return false
		}
		r.StillOpen = append(r.StillOpen, checkupGroupLine(g))
		return true
	})
	r.Quiet = slices.DeleteFunc(r.Quiet, func(q checkupQuiet) bool {
		if prev == nil || q.Since >= prevAt {
			return false
		}
		r.StillOpen = append(r.StillOpen, fmt.Sprintf("Quiet: %s (%d days).", q.Feed, q.Days))
		return true
	})
	return r, nil
}

// addContent runs the content checks over Summarize feed f: findings go to
// Content with their samples' titles, acknowledged ones to ackedLines with
// this week's numbers, and a feed waiting after a change to Waiting.
func (r *checkupReport) addContent(ctx context.Context, db *DB, f *Feed, now int64, acked func(*Feed, string) bool, ackedLines *[]string) error {
	fc, err := feedContentFindings(ctx, db, f, now)
	if err != nil {
		return err
	}
	if fc.WaitingSince != 0 {
		r.Waiting = append(r.Waiting, checkupWaiting{Feed: f.Title, Since: fc.WaitingSince})
	}
	for _, fi := range fc.Findings {
		if acked(f, fi.Check) {
			*ackedLines = append(*ackedLines, f.Title+" ("+checkupAckDetail(fi)+")")
			continue
		}
		c := checkupContent{Feed: f, F: fi}
		for _, sid := range fi.Samples[:min(len(fi.Samples), checkupSampleLinks)] {
			a, ok, err := db.Tx().Article(ctx, sid)
			if err != nil {
				return err
			}
			if ok {
				c.Samples = append(c.Samples, checkupSample{ID: sid, Title: a.Title})
			}
		}
		r.Content = append(r.Content, c)
	}
	return nil
}

// checkupGroupLine is a failing group as one sentence.
func checkupGroupLine(g checkupGroup) string {
	what := g.Error
	switch {
	case what != "":
	case g.Status == healthStale:
		what = "no successful fetch"
	case g.Status == healthNeverFetched:
		what = "never fetched successfully"
	default:
		what = "failing"
	}
	s := g.Label + ": " + what
	if g.Since > 0 {
		s += " since " + checkupDay(time.Unix(g.Since, 0))
	}
	return s + "."
}

// checkupAckDetail is an acknowledged finding with this week's number.
func checkupAckDetail(f doctor.Finding) string {
	switch {
	case f.Check == "thin":
		return fmt.Sprintf("thin, %d words median", f.MedianWords)
	case f.Of > 0:
		return fmt.Sprintf("%s, %d of %d", f.Check, f.Count, f.Of)
	case f.Count > 0:
		return fmt.Sprintf("%s, %d", f.Check, f.Count)
	}
	return f.Check
}

// truncated trims an error text and cuts it to checkupMaxError runes.
func truncated(s string) string {
	out, cut := truncateRunes(strings.TrimSpace(s), checkupMaxError)
	if cut {
		out += "…"
	}
	return out
}

// checkupFailingNote is "failing since <date>" over feeds, the date the oldest
// last successful fetch; no date when none ever succeeded.
func checkupFailingNote(fs ...*Feed) string {
	var since int64
	for _, f := range fs {
		if f.LastOK > 0 && (since == 0 || f.LastOK < since) {
			since = f.LastOK
		}
	}
	if since == 0 {
		return "failing"
	}
	return "failing since " + checkupDay(time.Unix(since, 0))
}

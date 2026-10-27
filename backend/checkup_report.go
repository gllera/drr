package main

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"regexp"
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

// checkupSample is one linked sample article of a content entry. Title is
// empty when the article has none to show.
type checkupSample struct {
	ID    int64
	Title string
}

// checkupContent is one content entry: a feed's findings of one check, merged
// (D175). F is the check's finding, or for duplicates the sum of its
// findings, and for repeated the block of the highest count; More is how many
// other repeated blocks the feed has. Samples are the first checkupSampleLinks.
type checkupContent struct {
	Feed    *Feed
	F       doctor.Finding
	More    int
	Samples []checkupSample
}

// checkupGroup is the feeds that fail or stale alike: one tag, one status, one
// error text (checkupErrorKey). Since is the oldest last successful fetch among
// them, 0 when none ever succeeded; Created is then the date to start from: the
// oldest created_at among them, 1 for a feed whose creation is unknown (an
// imported one, long before any edition).
type checkupGroup struct {
	Label         string
	Feeds         []string
	Status, Error string
	Since         int64
	Created       int64
}

// checkupQuiet is a healthy feed that stored nothing new for Days days. Since
// is when it went quiet: its newest article's fetched_at (or, with none stored,
// the feed's last_new) plus checkupQuietDays.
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
	// TracesSince is the oldest recording checks 4-6 read (D176), 0 without.
	TracesSince int64
	// TracesNote is tracesState's note: why the checks over the recordings
	// vouch for nothing ("" when they read a live recorder). The footer says
	// it and an edition with no entry does not say fine (D175).
	TracesNote string
	Next       time.Time
}

// Title is the edition's title; the count is its Content, Failing and Quiet
// entries (still open, waiting and acknowledged ones are not new). With none
// of those it says fine only when the body does: an edition whose Still open
// section lists anything (still-open and waiting lines) says how many
// (D175).
func (r checkupReport) Title() string {
	n := len(r.Content) + len(r.Failing) + len(r.Quiet)
	head := "Checkup, " + checkupDay(r.Date) + ": "
	if open := len(r.StillOpen) + len(r.Waiting); n == 0 && open > 0 {
		return fmt.Sprintf("%snothing new, %d still open", head, open)
	}
	switch n {
	case 0:
		if r.TracesNote != "" {
			return head + "nothing new, fallbacks not checked"
		}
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
// is #checkup are left out (a #digest feed is judged like any other).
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
	// traces.db is read here, in the read phase, and closed before returning;
	// it is never open across the caller's write session (D176).
	trs := openDoctorTraces(ctx, globals.Store)
	defer trs.close()
	type groupKey struct{ tag, status, err string }
	groups := map[groupKey][]*Feed{}
	ackedFailing := map[string][]*Feed{} // tag -> feeds
	var ackedLines []string
	for _, id := range slices.Sorted(maps.Keys(feeds)) {
		f := feeds[id]
		if f.effective(recipes).Ingest == ingest.Checkup {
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
				k := groupKey{f.Tag, status, checkupErrorKey(f.FetchError)}
				groups[k] = append(groups[k], f)
			}
		}
		if err := r.addContent(ctx, db, trs, f, unix, acked, &ackedLines); err != nil {
			return r, err
		}
		if status != healthOK {
			continue
		}
		// Quiet is dated from the newest stored article; a feed whose articles
		// all expired (expire_days under checkupQuietDays) from its last_new
		// instead, and one that never stored anything is not listed.
		page, err := db.Tx().ListArticles(ctx, engine.ArticleQuery{FeedIDs: []int{f.id}, Limit: 1})
		if err != nil {
			return r, err
		}
		newest := f.LastNew
		if len(page.Articles) > 0 {
			newest = page.Articles[0].FetchedAt
		}
		if newest <= 0 || unix-newest < checkupQuietDays*86400 {
			continue
		}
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
	// After the feed loop: a feed's failed read ends the reading and the note
	// then says unreadable (D175).
	r.TracesSince, _, r.TracesNote = trs.state(unix)
	for k, fs := range groups {
		g := checkupGroup{Status: k.status, Error: k.err}
		for _, f := range fs {
			g.Feeds = append(g.Feeds, f.Title)
			created := max(f.CreatedAt, 1)
			if g.Created == 0 || created < g.Created {
				g.Created = created
			}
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
	// news: one line under Still open. Never for a first edition. A group is
	// dated from its oldest last successful fetch, and with none from the
	// oldest created_at of its feeds, so it is new only in the first edition
	// that lists it (D175).
	r.Failing = slices.DeleteFunc(r.Failing, func(g checkupGroup) bool {
		if prev == nil || cmp.Or(g.Since, g.Created) >= prevAt {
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

// addContent runs the content checks over feed f (checks 1-3 and 5 only for a Summarize feed): findings go to
// Content, one entry per check (merge), acknowledged ones to ackedLines
// with this week's numbers, and a feed waiting after a change to Waiting.
func (r *checkupReport) addContent(ctx context.Context, db *DB, trs *doctorTraceReads, f *Feed, now int64, acked func(*Feed, string) bool, ackedLines *[]string) error {
	fc, err := feedContentFindings(ctx, db, trs.store(), f, now)
	if err != nil {
		return err
	}
	// A failed read of traces.db ends the reading for the remaining feeds;
	// the footer's note then says unreadable (D176).
	trs.saw(fc)
	if fc.WaitingSince != 0 {
		r.Waiting = append(r.Waiting, checkupWaiting{Feed: f.Title, Since: fc.WaitingSince})
	}
	var entries []checkupContent
	for _, fi := range fc.Findings {
		if i := slices.IndexFunc(entries, func(c checkupContent) bool { return c.F.Check == fi.Check }); i >= 0 {
			entries[i].merge(fi)
			continue
		}
		entries = append(entries, checkupContent{Feed: f, F: fi})
	}
	for _, c := range entries {
		if acked(f, c.F.Check) {
			*ackedLines = append(*ackedLines, f.Title+" ("+checkupAckDetail(c.F)+")")
			continue
		}
		for _, sid := range c.F.Samples[:min(len(c.F.Samples), checkupSampleLinks)] {
			// The title comes from the article's row: its member may not
			// decode, and one such article must not stop the edition. A gone
			// article is not linked; an unreadable one is, without a title.
			title, ok, err := db.Tx().ArticleTitle(ctx, sid)
			if err != nil {
				return err
			}
			if ok {
				c.Samples = append(c.Samples, checkupSample{ID: sid, Title: title})
			}
		}
		r.Content = append(r.Content, c)
	}
	return nil
}

// merge folds another finding of the entry's check into it: duplicate titles
// add their counts and samples, and repeated keeps the block of the highest
// count, counting the others in More; any other check keeps its first finding.
func (c *checkupContent) merge(fi doctor.Finding) {
	switch c.F.Check {
	case "duplicates":
		c.F.Count += fi.Count
		c.F.Samples = append(slices.Clone(c.F.Samples), fi.Samples...)
	case "repeated":
		c.More++
		if fi.Count > c.F.Count {
			c.F = fi
		}
	}
}

// checkupURLRe matches an http(s) URL inside an error text.
var checkupURLRe = regexp.MustCompile(`https?://[^\s"'<>)]+`)

// checkupAddrRe matches the host:port address a dial error names, IPv4 or
// [IPv6].
var checkupAddrRe = regexp.MustCompile(`\d+\.\d+\.\d+\.\d+:\d+|\[[0-9a-fA-F:.]+\]:\d+`)

// checkupErrorKey is an error text as failing groups key on it, and as the
// edition shows it: each URL replaced by ‹url› and each dialled address by
// ‹addr›, so ten feeds timing out on ten hosts are one group, then cut as
// truncated does (D175).
func checkupErrorKey(s string) string {
	s = checkupURLRe.ReplaceAllString(s, "‹url›")
	return truncated(checkupAddrRe.ReplaceAllString(s, "‹addr›"))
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

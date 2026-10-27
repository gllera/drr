package main

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"drr/doctor"
	"drr/engine"
	"drr/ingest"
	"drr/mod"
)

// The weekly checkup edition (D175).

// checkupStore sets up a store with a clock for the checkup and its log quiet.
func checkupStore(t *testing.T) *testDB {
	t.Helper()
	db, _ := setupTestDB(t)
	captureLogs(t)
	t.Cleanup(func() { checkupNow = time.Now })
	return db
}

// addCheckup adds a #checkup feed (default pipe) with the given URL query.
func addCheckup(t *testing.T, db *testDB, query string) *Feed {
	t.Helper()
	f := &Feed{Title: "Checkup", URL: "checkup:" + query, Tag: "checkup", Ingest: ingest.Checkup}
	seedFeed(t, db, f)
	return f
}

// vitals writes a feed's fetch vitals as the fetch path does.
func vitals(t *testing.T, f *Feed, lastOK int64, errText string, streak int) {
	t.Helper()
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		return db.tx.UpdateFeed(ctx, f.id, engine.FeedPatch{LastOK: &lastOK, FetchError: &errText, FailStreak: &streak})
	}); err != nil {
		t.Fatal(err)
	}
}

func checkupCycle(t *testing.T, f *Feed) {
	t.Helper()
	o := &FetchCmd{only: []int{f.id}}
	if _, err := o.runFetch(ctx, newFetchClient(2), nil); err != nil {
		t.Fatalf("fetch cycle: %v", err)
	}
}

func checkupCheckpoint(t *testing.T, f *Feed) (engine.Checkpoint, bool) {
	t.Helper()
	var cp engine.Checkpoint
	var ok bool
	if err := withDB(false, func(ctx context.Context, db *DB) (err error) {
		cp, ok, err = checkpointNamed(ctx, db, checkupCheckpointName(f.id))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return cp, ok
}

func setCheckupCheckpoint(t *testing.T, f *Feed, at time.Time) {
	t.Helper()
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		_, _, err := db.Tx().SetCheckpoint(ctx, checkupCheckpointName(f.id), -1, at.Unix())
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// report builds the report of self at now over the store.
func reportOf(t *testing.T, self *Feed, now time.Time, prev *engine.Checkpoint) checkupReport {
	t.Helper()
	p, err := parseCheckupURL(self.URL)
	if err != nil {
		t.Fatal(err)
	}
	var r checkupReport
	if err := withDB(false, func(ctx context.Context, db *DB) (err error) {
		r, err = buildCheckupReport(ctx, db, self, p, now, prev)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return r
}

func mustContain(t *testing.T, html string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if !strings.Contains(html, p) {
			t.Errorf("edition lacks %q:\n%s", p, html)
		}
	}
}

func TestCheckupFirstEditionAtOnce(t *testing.T) {
	db := checkupStore(t)
	f := addCheckup(t, db, "")
	checkupCycle(t, f)
	arts := editionsOf(t, f)
	if len(arts) != 1 || !strings.HasPrefix(arts[0].Title, "Checkup, "+checkupDay(time.Now())+": ") {
		t.Fatalf("articles %+v, want one titled Checkup, <date>: …", arts)
	}
	if _, ok := checkupCheckpoint(t, f); !ok {
		t.Fatal("no checkup checkpoint after the first edition")
	}
	checkupCycle(t, f)
	if n := len(editionsOf(t, f)); n != 1 {
		t.Fatalf("%d articles after a second cycle the same day, want 1", n)
	}
}

func TestCheckupWeekly(t *testing.T) {
	db := checkupStore(t)
	f := addCheckup(t, db, "?day=mon&at=07:00")
	wed := time.Date(2026, 10, 14, 12, 0, 0, 0, time.UTC)
	checkupNow = func() time.Time { return wed }
	due := time.Date(2026, 10, 12, 7, 0, 0, 0, time.UTC)
	setCheckupCheckpoint(t, f, due.Add(-time.Hour))
	checkupCycle(t, f)
	arts := editionsOf(t, f)
	if len(arts) != 1 || arts[0].Published != due.Unix() || !strings.HasPrefix(arts[0].Title, "Checkup, 12 October: ") {
		t.Fatalf("articles %+v, want one published at the due instant", arts)
	}
	if cp, _ := checkupCheckpoint(t, f); cp.At != wed.Unix() {
		t.Fatalf("checkpoint at %d, want %d", cp.At, wed.Unix())
	}
	checkupCycle(t, f)
	if n := len(editionsOf(t, f)); n != 1 {
		t.Fatalf("%d articles after a second cycle, want 1", n)
	}
	// Not due yet: the checkpoint was set after Monday's due instant.
	checkupNow = func() time.Time { return wed.AddDate(0, 0, 3) }
	checkupCycle(t, f)
	if n := len(editionsOf(t, f)); n != 1 {
		t.Fatalf("%d articles before the next due instant, want 1", n)
	}
	checkupNow = func() time.Time { return wed.AddDate(0, 0, 6) } // Tuesday 20 October
	checkupCycle(t, f)
	if n := len(editionsOf(t, f)); n != 2 {
		t.Fatalf("%d articles after the next due instant, want 2", n)
	}
}

func TestCheckupSections(t *testing.T) {
	db := checkupStore(t)
	now := time.Now().UTC()
	day := int64(86400)
	// A quiet feed's article goes first: fetched_at never decreases with the id.
	quiet := &Feed{Title: "Dusty", URL: "https://example.com/dusty"}
	seedFeed(t, db, quiet)
	putArticlesAt(t, now.Unix()-30*day, &Item{Feed: quiet, Title: "old", Content: "<p>old</p>", Link: "https://example.com/old"})
	vitals(t, quiet, now.Unix()-60, "", 0)
	thin := &Feed{Title: "Comparador", URL: "https://example.com/thin", Summarize: true}
	seedFeed(t, db, thin)
	putSample(t, thin, 0, 10, 30, "")
	vitals(t, thin, now.Unix()-60, "", 0)
	waiting := &Feed{Title: "Changed", URL: "https://example.com/changed", Summarize: true}
	seedFeed(t, db, waiting)
	putSample(t, waiting, 100, 5, 300, "")
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		last, err := db.Tx().LastID(ctx)
		if err != nil {
			return err
		}
		_, _, err = db.Tx().SetCheckpoint(ctx, cfgCheckpointName(waiting.id), last, now.Unix()-day)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	putSample(t, waiting, 200, 1, 300, "")
	vitals(t, waiting, now.Unix()-60, "", 0)
	for i, age := range []int64{3, 5, 9} {
		yt := &Feed{Title: fmt.Sprintf("Channel %d", i), URL: fmt.Sprintf("https://example.com/yt%d", i), Tag: "yt"}
		seedFeed(t, db, yt)
		vitals(t, yt, now.Unix()-age*day, "HTTP 404", 1)
	}
	self := addCheckup(t, db, fmt.Sprintf("?ok=%d:thin", thin.id))

	r := reportOf(t, self, now, nil)
	if got, want := r.Title(), "Checkup, "+checkupDay(now)+": 2 things to look at"; got != want {
		t.Errorf("title %q, want %q", got, want)
	}
	html, err := renderCheckup(r)
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, html,
		"3 yt feeds: HTTP 404 since "+checkupDay(now.Add(-9*time.Duration(day)*time.Second)),
		"Dusty: nothing new for 30 days.",
		"Not shown, acknowledged: Comparador (thin, 30 words median).",
		"Next checkup: "+r.Next.Format("Monday 2 January")+".")
	_, open, ok := strings.Cut(html, "<h2>Still open</h2>")
	if !ok || !strings.Contains(open, "Changed: changed "+checkupDay(now.Add(-24*time.Hour))+", waiting for new articles.") {
		t.Errorf("the waiting feed is not in the Still open section:\n%s", html)
	}
	if strings.Contains(html, "<h2>Content</h2>") || strings.Contains(html, "<li><strong>Comparador") {
		t.Errorf("the acknowledged thin feed is listed as content:\n%s", html)
	}
	t.Logf("sample edition:\n%s", html)
}

// liveRecorder makes traces.db hold a fresh recording, so an edition may say
// its fallbacks were checked (D175).
func liveRecorder(t *testing.T, f *Feed) {
	t.Helper()
	recordItems(t, f.id, time.Now().Unix()-60, plain(1)...)
}

func TestCheckupAllFine(t *testing.T) {
	db := checkupStore(t)
	f := addCheckup(t, db, "")
	liveRecorder(t, f)
	checkupCycle(t, f)
	arts := editionsOf(t, f)
	if len(arts) != 1 || !strings.HasSuffix(arts[0].Title, ": all feeds look fine") {
		t.Fatalf("articles %+v, want one ending all feeds look fine", arts)
	}
}

func TestCheckupLeavesOutItselfAndCheckupFeeds(t *testing.T) {
	db := checkupStore(t)
	now := time.Now().UTC()
	old := now.Unix() - 40*86400
	dg := &Feed{Title: "Other checkup", URL: "checkup:?day=tue", Tag: "checkup", Ingest: ingest.Checkup}
	seedFeed(t, db, dg)
	self := addCheckup(t, db, "")
	other := &Feed{Title: "Plain", URL: "https://example.com/plain"}
	seedFeed(t, db, other)
	for _, f := range []*Feed{dg, self, other} {
		putArticlesAt(t, old, &Item{Feed: f, Title: "old", Content: "<p>old</p>", Link: "https://example.com/o" + f.Title})
		vitals(t, f, now.Unix()-60, "", 0)
	}
	r := reportOf(t, self, now, nil)
	if len(r.Quiet) != 1 || r.Quiet[0].Feed != "Plain" {
		t.Fatalf("quiet %+v, want only Plain", r.Quiet)
	}
}

// A healthy feed with no stored article is not quiet: there is no newest
// article to date it from.
func TestCheckupEmptyHealthyFeedIsNotQuiet(t *testing.T) {
	db := checkupStore(t)
	empty := &Feed{Title: "Empty", URL: "https://example.com/empty"}
	seedFeed(t, db, empty)
	vitals(t, empty, time.Now().Unix()-60, "", 0)
	self := addCheckup(t, db, "")
	if r := reportOf(t, self, time.Now(), nil); len(r.Quiet) != 0 {
		t.Fatalf("quiet %+v, want none", r.Quiet)
	}
}

func TestCheckupStillOpen(t *testing.T) {
	db := checkupStore(t)
	now := time.Now().UTC()
	day := int64(86400)
	mk := func(title, tag string, lastOK int64) {
		f := &Feed{Title: title, URL: "https://example.com/" + title, Tag: tag}
		seedFeed(t, db, f)
		vitals(t, f, lastOK, "HTTP 404", 1)
	}
	mk("Old1", "x", now.Unix()-20*day)
	mk("Old2", "x", now.Unix()-19*day)
	mk("Fresh", "yt", now.Unix()-1*day)
	self := addCheckup(t, db, "")
	prev := now.Unix() - 7*day
	r := reportOf(t, self, now, &engine.Checkpoint{At: prev})
	if len(r.Failing) != 1 || r.Failing[0].Label != "Fresh" {
		t.Fatalf("failing %+v, want only Fresh", r.Failing)
	}
	want := "2 x feeds: HTTP 404 since " + checkupDay(time.Unix(now.Unix()-20*day, 0)) + "."
	if len(r.StillOpen) != 1 || r.StillOpen[0] != want {
		t.Fatalf("still open %q, want [%q]", r.StillOpen, want)
	}
	if first := reportOf(t, self, now, nil); len(first.StillOpen) != 0 || len(first.Failing) != 2 {
		t.Fatalf("first edition: failing %d, still open %q; want 2 and none", len(first.Failing), first.StillOpen)
	}
}

func TestCheckupPreviewWritesNothing(t *testing.T) {
	db := checkupStore(t)
	other := &Feed{Title: "Plain", URL: "https://example.com/plain"}
	seedFeed(t, db, other)
	vitals(t, other, time.Now().Unix()-60, "boom", 1)
	_, out, err := mcpPreviewFeed(ctx, nil, previewFeedIn{URL: "checkup:", Ingest: ingest.Checkup})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Articles) != 1 || !strings.HasPrefix(out.Articles[0].Title, "Checkup, ") {
		t.Fatalf("preview %+v, want one checkup article", out.Articles)
	}
	if n := articleTotal(t); n != 0 {
		t.Fatalf("%d articles stored by a preview", n)
	}
	cps := 0
	if err := withDB(false, func(ctx context.Context, db *DB) error {
		c, err := db.Tx().Checkpoints(ctx)
		cps = len(c)
		return err
	}); err != nil || cps != 0 {
		t.Fatalf("checkpoints %d, err %v; want none", cps, err)
	}
}

func TestCheckupSampleLinksOpenInPlace(t *testing.T) {
	db := checkupStore(t)
	dup := &Feed{Title: "Dupes", URL: "https://example.com/dupes", Summarize: true}
	seedFeed(t, db, dup)
	putSample(t, dup, 0, 3, 300, "")
	putTitled(t, dup, 50, "Same headline again")
	putTitled(t, dup, 51, "Same headline again")
	vitals(t, dup, time.Now().Unix()-60, "", 0)
	self := addCheckup(t, db, "")
	checkupCycle(t, self)
	arts := editionsOf(t, self)
	if len(arts) != 1 {
		t.Fatalf("%d editions", len(arts))
	}
	var ids []int64
	if err := withDB(false, func(ctx context.Context, db *DB) error {
		page, err := db.Tx().ListArticles(ctx, engine.ArticleQuery{FeedIDs: []int{dup.id}, Limit: 100})
		for _, a := range page.Articles {
			if a.Title == "Same headline again" {
				ids = append(ids, a.ID)
			}
		}
		return err
	}); err != nil || len(ids) != 2 {
		t.Fatalf("duplicate ids %v, err %v", ids, err)
	}
	for _, id := range ids {
		mustContain(t, arts[0].Content, fmt.Sprintf("href=./#%d>Same headline again</a>", id))
	}
	mustContain(t, arts[0].Content, "Turn on dedup by title.")
}

// D175: a first edition made on the due day before its time shares its
// GUID with that day's weekly edition. The later cycle writes nothing but moves
// the checkpoint, and the first edition names the Monday after.
func TestCheckupSameDayFirstEditionIsNotRepeated(t *testing.T) {
	db := checkupStore(t)
	logs := captureLogs(t)
	f := addCheckup(t, db, "?day=mon&at=07:00")
	at := func(h, m int) {
		d := time.Date(2026, 10, 19, h, m, 0, 0, time.UTC)
		checkupNow = func() time.Time { return d }
	}
	at(6, 0)
	checkupCycle(t, f)
	arts := editionsOf(t, f)
	if len(arts) != 1 {
		t.Fatalf("%d editions after the first cycle, want 1", len(arts))
	}
	mustContain(t, arts[0].Content, "Next checkup: Monday 26 October.")
	at(7, 30)
	checkupCycle(t, f)
	due := time.Date(2026, 10, 19, 7, 0, 0, 0, time.UTC)
	cp, _ := checkupCheckpoint(t, f)
	if len(editionsOf(t, f)) != 1 || cp.At < due.Unix() {
		t.Fatalf("after 07:30: %d editions, checkpoint at %d; want 1 and at least %d", len(editionsOf(t, f)), cp.At, due.Unix())
	}
	for _, h := range []int{8, 12} {
		at(h, 0)
		checkupCycle(t, f)
	}
	if again, _ := checkupCheckpoint(t, f); len(editionsOf(t, f)) != 1 || again.At != cp.At {
		t.Fatalf("later cycles: %d editions, checkpoint %d -> %d; want 1 and no move", len(editionsOf(t, f)), cp.At, again.At)
	}
	if n := strings.Count(logs.String(), "already held"); n != 1 {
		t.Errorf("%d dropped-edition lines, want 1:\n%s", n, logs)
	}
}

// D175: a checkpoint set back by hand dates the next edition below the
// feed's watermark, which drops it; the checkpoint still moves, so the report is
// not rebuilt every cycle.
func TestCheckupBelowWatermarkMovesTheCheckpoint(t *testing.T) {
	db := checkupStore(t)
	logs := captureLogs(t)
	f := addCheckup(t, db, "?day=mon&at=07:00")
	wed := time.Date(2026, 10, 14, 12, 0, 0, 0, time.UTC)
	checkupNow = func() time.Time { return wed }
	checkupCycle(t, f)
	setCheckupCheckpoint(t, f, time.Date(2026, 10, 11, 0, 0, 0, 0, time.UTC))
	thu := wed.AddDate(0, 0, 1)
	checkupNow = func() time.Time { return thu }
	for i := range 3 {
		checkupCycle(t, f)
		cp, _ := checkupCheckpoint(t, f)
		if cp.At != thu.Unix() || len(editionsOf(t, f)) != 1 {
			t.Fatalf("cycle %d: checkpoint %d, %d editions; want %d and 1", i, cp.At, len(editionsOf(t, f)), thu.Unix())
		}
	}
	if n := strings.Count(logs.String(), "checkup edition dropped"); n != 1 {
		t.Errorf("%d dropped-edition lines, want 1:\n%s", n, logs)
	}
}

// A checkpoint whose At is 0 is a checkpoint: the edition is the due one, not a
// first edition dated today.
func TestCheckupZeroAtCheckpointIsNotFirst(t *testing.T) {
	db := checkupStore(t)
	f := addCheckup(t, db, "?day=mon&at=07:00")
	wed := time.Date(2026, 10, 14, 12, 0, 0, 0, time.UTC)
	checkupNow = func() time.Time { return wed }
	setCheckupCheckpoint(t, f, time.Unix(0, 0))
	checkupCycle(t, f)
	arts := editionsOf(t, f)
	if len(arts) != 1 || !strings.HasPrefix(arts[0].Title, "Checkup, 12 October: ") {
		t.Fatalf("articles %+v, want the 12 October edition", arts)
	}
}

func TestCheckupQuietMovesToStillOpen(t *testing.T) {
	db := checkupStore(t)
	now := time.Now().UTC()
	quiet := &Feed{Title: "Dusty", URL: "https://example.com/dusty"}
	seedFeed(t, db, quiet)
	putArticlesAt(t, now.Unix()-30*86400, &Item{Feed: quiet, Title: "old", Content: "<p>old</p>", Link: "https://example.com/old"})
	vitals(t, quiet, now.Unix()-60, "", 0)
	self := addCheckup(t, db, "")
	// It went quiet 9 days ago (newest + 21 days).
	if r := reportOf(t, self, now, &engine.Checkpoint{At: now.Unix() - 12*86400}); len(r.Quiet) != 1 || len(r.StillOpen) != 0 {
		t.Fatalf("quiet since after the previous edition: %+v, still open %q", r.Quiet, r.StillOpen)
	}
	r := reportOf(t, self, now, &engine.Checkpoint{At: now.Unix() - 5*86400})
	if len(r.Quiet) != 0 || len(r.StillOpen) != 1 || r.StillOpen[0] != "Quiet: Dusty (30 days)." {
		t.Fatalf("quiet since before the previous edition: %+v, still open %q", r.Quiet, r.StillOpen)
	}
	// An edition after a checkpoint is dated by its due instant, not by now.
	p, err := parseCheckupURL(self.URL)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := r.Title(), "Checkup, "+checkupDay(checkupDue(p, now))+": nothing new, 1 still open"; got != want {
		t.Errorf("title %q, want %q", got, want)
	}
}

// The title says fine only when the body does (D175): with nothing
// new it counts the Still open section's lines, still-open and waiting alike,
// and with something new it counts only that.
func TestCheckupTitleCountsStillOpen(t *testing.T) {
	day := time.Date(2026, 11, 2, 6, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		r    checkupReport
		want string
	}{
		{checkupReport{}, "all feeds look fine"},
		{checkupReport{StillOpen: []string{"Quiet: Dusty (30 days)."}}, "nothing new, 1 still open"},
		{checkupReport{StillOpen: []string{"Quiet: Dusty (30 days)."}, Waiting: []checkupWaiting{{Feed: "W", Since: day.Unix()}}},
			"nothing new, 2 still open"},
		{checkupReport{Waiting: []checkupWaiting{{Feed: "W", Since: day.Unix()}}}, "nothing new, 1 still open"},
		{checkupReport{Quiet: []checkupQuiet{{Feed: "Q", Days: 30}}, StillOpen: []string{"Quiet: Dusty (30 days)."}}, "1 thing to look at"},
	} {
		c.r.Date = day
		if got, want := c.r.Title(), "Checkup, 2 November: "+c.want; got != want {
			t.Errorf("title %q, want %q", got, want)
		}
		html, err := renderCheckup(c.r)
		if err != nil {
			t.Fatal(err)
		}
		if fine := strings.Contains(html, "All feeds look fine."); fine != (c.want == "all feeds look fine") {
			t.Errorf("%q: the body says fine = %v", c.want, fine)
		}
	}
}

func TestCheckupTitleCounts(t *testing.T) {
	db := checkupStore(t)
	now := time.Now().UTC()
	self := addCheckup(t, db, "")
	liveRecorder(t, self)
	if got, want := reportOf(t, self, now, nil).Title(), "Checkup, "+checkupDay(now)+": all feeds look fine"; got != want {
		t.Errorf("title %q, want %q", got, want)
	}
	f := &Feed{Title: "Broken", URL: "https://example.com/broken"}
	seedFeed(t, db, f)
	vitals(t, f, now.Unix()-60, "boom", 1)
	if got, want := reportOf(t, self, now, nil).Title(), "Checkup, "+checkupDay(now)+": 1 thing to look at"; got != want {
		t.Errorf("title %q, want %q", got, want)
	}
}

// Acknowledged failing and quiet findings sit in the footer with this week's
// number, by feed id or by tag.
func TestCheckupAcknowledgedFailingAndQuiet(t *testing.T) {
	db := checkupStore(t)
	now := time.Now().UTC()
	day := int64(86400)
	quiet := &Feed{Title: "Dusty", URL: "https://example.com/dusty"}
	seedFeed(t, db, quiet)
	putArticlesAt(t, now.Unix()-30*day, &Item{Feed: quiet, Title: "old", Content: "<p>old</p>", Link: "https://example.com/old"})
	vitals(t, quiet, now.Unix()-60, "", 0)
	solo := &Feed{Title: "Solo", URL: "https://example.com/solo"}
	seedFeed(t, db, solo)
	vitals(t, solo, now.Unix()-4*day, "HTTP 500", 1)
	for i := range 2 {
		f := &Feed{Title: fmt.Sprintf("X%d", i), URL: fmt.Sprintf("https://example.com/x%d", i), Tag: "x"}
		seedFeed(t, db, f)
		vitals(t, f, now.Unix()-(10+int64(i))*day, "HTTP 403", 1)
	}
	self := addCheckup(t, db, fmt.Sprintf("?ok=x:failing,%d:failing,%d:quiet", solo.id, quiet.id))
	liveRecorder(t, self)
	r := reportOf(t, self, now, nil)
	html, err := renderCheckup(r)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(r.Title(), "all feeds look fine") {
		t.Errorf("title %q, want all feeds look fine", r.Title())
	}
	mustContain(t, html,
		"Dusty (quiet, 30 days)",
		"Solo (failing since "+checkupDay(now.Add(-4*24*time.Hour))+")",
		"2 x feeds (failing since "+checkupDay(now.Add(-11*24*time.Hour))+")")
}

// D176: a fallback entry's next step is its top reason's likely cause
// asked, with this week's numbers (spec §6: "blocked from the server? (HTTP
// 403 on 4 of 12 this week)"), then what to do; a reason with no known cause
// is named as it is, and with no reason the step is the generic one.
func TestCheckupFallbackStep(t *testing.T) {
	notes := func(kind string, reasons ...string) [][]mod.Note {
		out := make([][]mod.Note, len(reasons))
		for i, r := range reasons {
			out[i] = []mod.Note{{Step: "#readability", Kind: kind, Reason: r}}
		}
		return out
	}
	four := func(r string) []string { return []string{r, r, r, r} }
	for _, tc := range []struct {
		name  string
		notes [][]mod.Note
		want  string
	}{
		{"blocked", notes(mod.NoteExcerpt, four("HTTP 403")...),
			"Blocked from the server? (HTTP 403 on 4 of 12 this week) Reading it needs a route from another address, which is the operator&#39;s to set up outside drr."},
		// A row covering several reasons counts all of them (D176).
		{"gone", notes(mod.NoteExcerpt, "HTTP 410", "HTTP 404", "HTTP 404", "HTTP 404"),
			"The page is gone, or the feed&#39;s links are wrong? (HTTP 404 or HTTP 410 on 4 of 12 this week) Open a sample&#39;s link to tell which."},
		{"gone beside blocked", notes(mod.NoteExcerpt, "HTTP 410", "HTTP 404", "HTTP 404", "HTTP 403"),
			"The page is gone, or the feed&#39;s links are wrong? (HTTP 404 or HTTP 410 on 3 of 12 this week)"},
		{"down across both reasons", notes(mod.NoteExcerpt, "timeout", "timeout", "network error", "network error", "network error"),
			"The site is slow or down? (network error or timeout on 5 of 12 this week)"},
		{"down", notes(mod.NoteExcerpt, four("timeout")...),
			"The site is slow or down? (timeout on 4 of 12 this week) If it lasts, check that the site still answers."},
		{"markup", notes(mod.NoteExcerpt, four("selector matched nothing")...),
			"The site changed its markup, so the selector needs updating? (selector matched nothing on 4 of 12 this week) Ask Claude to update the selector."},
		{"truncated", notes(mod.NoteTruncated, four("page longer than maxbody")...),
			"The page is longer than the step&#39;s maxbody, so the article may lack its end? (4 of 12 this week) Ask Claude to raise the step&#39;s maxbody, tried with a live preview: a recording holds only the first maxbody bytes of such a page."},
		{"unknown reason", notes(mod.NoteExcerpt, four("HTTP 500")...),
			"Fallback excerpt: 4 of 12 recorded items. Most often HTTP 500 on 4 of 12 this week. Ask Claude to fix F."},
		{"ai failure", notes(mod.NoteAIFailed, four("bad-answer")...),
			"Most often bad-answer on 4 of 12 this week. Ask Claude to fix F."},
		{"empty reason", notes(mod.NoteExcerpt, four("")...),
			"Fallback excerpt: 4 of 12 recorded items. Ask Claude to fix F."},
		{"empty beside a known one", notes(mod.NoteExcerpt, "", "", "", "HTTP 429"),
			"Blocked from the server? (HTTP 429 on 1 of 12 this week)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			samples := make([]doctor.NoteSample, len(tc.notes))
			for i, n := range tc.notes {
				samples[i] = doctor.NoteSample{Notes: n}
			}
			fs := doctor.Fallbacks(samples, 12)
			if len(fs) != 1 {
				t.Fatalf("findings = %+v", fs)
			}
			r := checkupReport{Date: time.Now(), Next: time.Now(), Content: []checkupContent{{Feed: &Feed{Title: "F"}, F: fs[0]}}}
			html, err := renderCheckup(r)
			if err != nil {
				t.Fatal(err)
			}
			mustContain(t, html, tc.want)
			if strings.Contains(html, "( on") || strings.Contains(html, "Most often  on") {
				t.Errorf("an empty reason is printed:\n%s", html)
			}
		})
	}
}

// Task 8 part A of plan 4 (checkup I1, I3, M3, M6, M7, M8): the edition
// survives what the store holds, and says each thing once (D175).

// checkup I1: an article whose member does not decode, named as a sample, is
// linked without a title and the edition is still written.
func TestCheckupSurvivesAnUndecodableSample(t *testing.T) {
	db := checkupStore(t)
	dup := &Feed{Title: "Dupes", URL: "https://example.com/dupes", Summarize: true}
	seedFeed(t, db, dup)
	putSample(t, dup, 0, 3, 300, "")
	putTitled(t, dup, 50, "Same headline again today")
	putTitled(t, dup, 51, "Same headline again today")
	vitals(t, dup, time.Now().Unix()-60, "", 0)
	var ids []int64
	if err := withDB(false, func(ctx context.Context, db *DB) error {
		page, err := db.Tx().ListArticles(ctx, engine.ArticleQuery{FeedIDs: []int{dup.id}, Limit: 100})
		for _, a := range page.Articles {
			if a.Title == "Same headline again today" {
				ids = append(ids, a.ID)
			}
		}
		return err
	}); err != nil || len(ids) != 2 {
		t.Fatalf("ids %v, err %v", ids, err)
	}
	storeSQL(t, fmt.Sprintf(`UPDATE bodies SET body = x'00' WHERE id = %d`, ids[0]))
	self := addCheckup(t, db, "")
	checkupCycle(t, self)
	arts := editionsOf(t, self)
	if len(arts) != 1 {
		t.Fatalf("%d editions, want 1", len(arts))
	}
	for _, id := range ids {
		mustContain(t, arts[0].Content, fmt.Sprintf("href=./#%d>", id))
	}
	mustContain(t, arts[0].Content, "Same headline again today</a>")
}

// checkup I3: one entry per feed and check, counted once in the title.
func TestCheckupOneEntryPerFeedAndCheck(t *testing.T) {
	db := checkupStore(t)
	f := &Feed{Title: "FayerWayer", URL: "https://example.com/fw", Summarize: true}
	seedFeed(t, db, f)
	for k := range 4 {
		putTitled(t, f, 100+k, fmt.Sprintf("Same story filed twice %d", k))
		putTitled(t, f, 200+k, fmt.Sprintf("Same story filed twice %d", k))
	}
	for i := range 10 {
		body := bodyOf(i, 300, "") +
			"<p>Síguenos en Google News para no perderte ninguna noticia del día</p>" +
			"<p>Este contenido fue publicado originalmente por la redacción de nuestro sitio</p>"
		putArticles(t, &Item{Feed: f, Title: fmt.Sprintf("story number %d here", i), Content: body, Link: fmt.Sprintf("https://example.com/a%d", i)})
	}
	vitals(t, f, time.Now().Unix()-60, "", 0)
	self := addCheckup(t, db, "")
	r := reportOf(t, self, time.Now().UTC(), nil)
	if len(r.Content) != 2 {
		t.Fatalf("%d content entries, want 2 (duplicates, repeated): %+v", len(r.Content), r.Content)
	}
	if got, want := r.Title(), "Checkup, "+checkupDay(r.Date)+": 2 things to look at"; got != want {
		t.Errorf("title %q, want %q", got, want)
	}
	byCheck := map[string]checkupContent{}
	for _, c := range r.Content {
		byCheck[c.F.Check] = c
	}
	if d := byCheck["duplicates"]; d.F.Count != 8 || len(d.Samples) != checkupSampleLinks {
		t.Errorf("duplicates entry: count %d, %d samples; want 8 and %d", d.F.Count, len(d.Samples), checkupSampleLinks)
	}
	if c := byCheck["repeated"]; c.More != 1 {
		t.Errorf("repeated entry: more = %d, want 1", c.More)
	}
	html, err := renderCheckup(r)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(html, "<li><strong>FayerWayer</strong>"); n != 2 {
		t.Errorf("%d FayerWayer lines, want 2:\n%s", n, html)
	}
	mustContain(t, html, "and 1 more block")
}

// The repeated entry shows the block of the highest count.
func TestCheckupRepeatedShowsTheTopBlock(t *testing.T) {
	db := checkupStore(t)
	f := &Feed{Title: "Blocks", URL: "https://example.com/blocks", Summarize: true}
	seedFeed(t, db, f)
	for i := range 10 {
		body := bodyOf(i, 300, "") + "<p>Síguenos en Google News para no perderte ninguna noticia del día</p>"
		if i < 7 {
			body += "<p>Este contenido fue publicado originalmente por la redacción de nuestro sitio</p>"
		}
		putArticles(t, &Item{Feed: f, Title: fmt.Sprintf("story number %d here", i), Content: body, Link: fmt.Sprintf("https://example.com/b%d", i)})
	}
	vitals(t, f, time.Now().Unix()-60, "", 0)
	r := reportOf(t, addCheckup(t, db, ""), time.Now().UTC(), nil)
	if len(r.Content) != 1 || r.Content[0].F.Count != 10 || !strings.Contains(r.Content[0].F.Block, "Síguenos") || r.Content[0].More != 1 {
		t.Fatalf("content %+v, want the 10-of-10 block with 1 more", r.Content)
	}
}

// checkup M3: a #digest feed is in Failing and Quiet; #checkup feeds are not.
func TestCheckupIncludesDigestFeeds(t *testing.T) {
	db := checkupStore(t)
	now := time.Now().UTC()
	dg := &Feed{Title: "Digest", URL: "digest:?lang=English", Tag: "digest", Ingest: ingest.Digest}
	seedFeed(t, db, dg)
	putArticlesAt(t, now.Unix()-40*86400, &Item{Feed: dg, Title: "old", Content: "<p>old</p>", Link: "https://example.com/od"})
	vitals(t, dg, now.Unix()-60, "", 0)
	bad := &Feed{Title: "Digest2", URL: "digest:?lang=Spanish", Tag: "digest", Ingest: ingest.Digest}
	seedFeed(t, db, bad)
	vitals(t, bad, now.Unix()-60, "batch failed", 1)
	self := addCheckup(t, db, "")
	other := &Feed{Title: "Other checkup", URL: "checkup:?day=tue", Tag: "checkup", Ingest: ingest.Checkup}
	seedFeed(t, db, other)
	vitals(t, other, now.Unix()-60, "boom", 1)
	// A fresh digest feed with no article yet is not quiet; a never-fetched one fails.
	fresh := &Feed{Title: "Fresh", URL: "digest:?lang=French", Tag: "digest", Ingest: ingest.Digest}
	seedFeed(t, db, fresh)
	vitals(t, fresh, now.Unix()-60, "", 0)
	never := &Feed{Title: "Never", URL: "digest:?lang=German", Tag: "digest", Ingest: ingest.Digest}
	seedFeed(t, db, never)
	r := reportOf(t, self, now, nil)
	if len(r.Failing) != 2 || r.Failing[0].Label != "Digest2" || r.Failing[1].Label != "Never" || r.Failing[1].Status != healthNeverFetched {
		t.Errorf("failing %+v, want Digest2 and Never (never fetched)", r.Failing)
	}
	if html, err := renderCheckup(r); err != nil {
		t.Fatal(err)
	} else {
		mustContain(t, html, "Never: never fetched successfully.")
	}
	if len(r.Quiet) != 1 || r.Quiet[0].Feed != "Digest" {
		t.Errorf("quiet %+v, want Digest", r.Quiet)
	}
}

// checkup M6: a healthy feed with no stored article is dated from last_new.
func TestCheckupQuietFromLastNew(t *testing.T) {
	db := checkupStore(t)
	now := time.Now().UTC()
	f := &Feed{Title: "Shortlived", URL: "https://example.com/short", ExpireDays: 7}
	seedFeed(t, db, f)
	vitals(t, f, now.Unix()-60, "", 0)
	lastNew := now.Unix() - 30*86400
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		return db.tx.UpdateFeed(ctx, f.id, engine.FeedPatch{LastNew: &lastNew})
	}); err != nil {
		t.Fatal(err)
	}
	r := reportOf(t, addCheckup(t, db, ""), now, nil)
	if len(r.Quiet) != 1 || r.Quiet[0].Days != 30 || r.Quiet[0].Since != lastNew+checkupQuietDays*86400 {
		t.Fatalf("quiet %+v, want Shortlived for 30 days", r.Quiet)
	}
}

// checkup M7: a failing group that never succeeded is new only in the first
// edition that lists it: dated from the oldest feed's creation.
func TestCheckupNeverFetchedGroupIsNewOnce(t *testing.T) {
	db := checkupStore(t)
	now := time.Now().UTC()
	f := &Feed{Title: "Never", URL: "https://example.com/never"}
	seedFeed(t, db, f)
	vitals(t, f, 0, "HTTP 404", 1)
	self := addCheckup(t, db, "")
	// Created just now: the previous edition (a week ago) did not know it.
	r := reportOf(t, self, now, &engine.Checkpoint{At: now.Unix() - 7*86400})
	if len(r.Failing) != 1 || len(r.StillOpen) != 0 {
		t.Fatalf("new feed: failing %+v, still open %q", r.Failing, r.StillOpen)
	}
	// Created before the previous edition: still open.
	r = reportOf(t, self, now.Add(14*24*time.Hour), &engine.Checkpoint{At: now.Unix() + 7*86400})
	if len(r.Failing) != 0 || len(r.StillOpen) != 1 || !strings.Contains(r.StillOpen[0], "Never") {
		t.Fatalf("old feed: failing %+v, still open %q", r.Failing, r.StillOpen)
	}
}

// checkup M8: network errors embed the URL; ten feeds timing out on ten URLs
// are one group.
func TestCheckupNetworkErrorsGroup(t *testing.T) {
	db := checkupStore(t)
	now := time.Now().UTC()
	for i := range 10 {
		f := &Feed{Title: fmt.Sprintf("Slow%02d", i), URL: fmt.Sprintf("https://example.com/slow%d", i), Tag: "news"}
		seedFeed(t, db, f)
		addr := fmt.Sprintf("192.0.2.%d:443", i+1)
		if i%2 == 1 {
			addr = fmt.Sprintf("[2001:db8::%x]:443", i)
		} else if i%4 == 0 {
			addr = fmt.Sprintf("198.51.100.%d:8443", i+1)
		}
		vitals(t, f, now.Unix()-60, fmt.Sprintf(`Get "https://example.com/slow%d": dial tcp %s: i/o timeout`, i, addr), 1)
	}
	r := reportOf(t, addCheckup(t, db, ""), now, nil)
	if len(r.Failing) != 1 || len(r.Failing[0].Feeds) != 10 {
		t.Fatalf("failing %+v, want one group of 10", r.Failing)
	}
	if got, want := r.Failing[0].Error, `Get "‹url›": dial tcp ‹addr›: i/o timeout`; got != want {
		t.Errorf("group error %q, want %q", got, want)
	}
}

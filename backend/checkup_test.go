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

func TestCheckupAllFine(t *testing.T) {
	db := checkupStore(t)
	f := addCheckup(t, db, "")
	checkupCycle(t, f)
	arts := editionsOf(t, f)
	if len(arts) != 1 || !strings.HasSuffix(arts[0].Title, ": all feeds look fine") {
		t.Fatalf("articles %+v, want one ending all feeds look fine", arts)
	}
}

func TestCheckupLeavesOutItselfAndDigests(t *testing.T) {
	db := checkupStore(t)
	now := time.Now().UTC()
	old := now.Unix() - 40*86400
	dg := &Feed{Title: "Digest", URL: "digest:?lang=English", Tag: "digest", Ingest: ingest.Digest}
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
}

func TestCheckupTitleCounts(t *testing.T) {
	db := checkupStore(t)
	now := time.Now().UTC()
	self := addCheckup(t, db, "")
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

func TestCheckupFallbackWithoutReasonOmitsCause(t *testing.T) {
	f := &Feed{Title: "F"}
	fi := doctor.Finding{Check: "excerpt", Text: "Fallback excerpt: 4 of 12 recorded items", Count: 4, Of: 12, Reasons: map[string]int{"": 4}}
	r := checkupReport{Date: time.Now(), Next: time.Now(), Content: []checkupContent{{Feed: f, F: fi}}}
	html, err := renderCheckup(r)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(html, "Likely cause") {
		t.Errorf("an empty reason is printed:\n%s", html)
	}
	mustContain(t, html, "Ask Claude to fix F.")
}

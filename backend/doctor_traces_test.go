package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"drr/doctor"
	"drr/internal/jsonx"
	"drr/mod"
	"drr/trace"
)

// D176: checks 4 and 5 read the recordings (traces.db).

// recordItems writes one fetch of feed at the time at, with the given items.
func recordItems(t *testing.T, feed int, at int64, items ...trace.ItemRec) {
	t.Helper()
	st, err := trace.Open(ctx, globals.Store, true)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	for i := range items {
		items[i].GUID = uint32(at%100000)*100 + uint32(i) + 1
	}
	if _, err := st.Write(ctx, &trace.Recording{Feed: feed, At: at, Version: "test", URL: "https://example.com/f", Items: items}); err != nil {
		t.Fatal(err)
	}
}

// noted is n items each carrying one note.
func noted(n int, kind, reason string) []trace.ItemRec {
	out := make([]trace.ItemRec, n)
	for i := range out {
		out[i] = trace.ItemRec{Title: fmt.Sprintf("n%d", i), Notes: []mod.Note{{Step: "#readability", Kind: kind, Reason: reason}}}
	}
	return out
}

// plain is n items with no note.
func plain(n int) []trace.ItemRec {
	out := make([]trace.ItemRec, n)
	for i := range out {
		out[i] = trace.ItemRec{Title: fmt.Sprintf("p%d", i)}
	}
	return out
}

// covered is an item of a stored article with the given coverage share.
func covered(article int64, share float64, missing string) trace.ItemRec {
	rep, err := jsonx.Marshal(doctor.Coverage{Share: share, Missing: []string{missing}, SpanWords: 100})
	if err != nil {
		panic(err)
	}
	return trace.ItemRec{Title: fmt.Sprintf("a%d", article), Article: &article, Coverage: &share, Report: rep}
}

func healthOf(t *testing.T, id int) feedHealthFeed {
	t.Helper()
	out, err := feedHealth(ctx, feedHealthIn{Content: true, IncludeHealthy: true, FeedIDs: []int{id}}, time.Now().Unix())
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Feeds) != 1 {
		t.Fatalf("feeds = %+v", out.Feeds)
	}
	return out.Feeds[0]
}

func findingOf(fs []doctor.Finding, check string) *doctor.Finding {
	for i := range fs {
		if fs[i].Check == check {
			return &fs[i]
		}
	}
	return nil
}

func setCfgCheckpointAt(t *testing.T, f *Feed, at int64) {
	t.Helper()
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		last, err := db.Tx().LastID(ctx)
		if err != nil {
			return err
		}
		_, _, err = db.Tx().SetCheckpoint(ctx, cfgCheckpointName(f.id), last, at)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestFallbacksFromRecordings(t *testing.T) {
	db := checkupStore(t)
	now := time.Now().UTC()
	f := &Feed{Title: "Scraper", URL: "https://example.com/scraper"}
	seedFeed(t, db, f)
	vitals(t, f, now.Unix()-60, "", 0)
	recordItems(t, f.id, now.Unix()-3600, noted(4, "excerpt", "HTTP 403")...)
	// The feed's other items this week carry no note: check 4 counts out of
	// all 12 recorded items, not out of the 4 noted ones (spec §4).
	recordItems(t, f.id, now.Unix()-1800, plain(8)...)

	got := healthOf(t, f.id)
	fi := findingOf(got.Content, "excerpt")
	if fi == nil || fi.Count != 4 || fi.Of != 12 || fi.Reasons["HTTP 403"] != 4 || len(got.Content) != 1 {
		t.Fatalf("drr_feed_health content = %+v, want one excerpt finding, 4 of 12, reasons {HTTP 403: 4}", got.Content)
	}
	// The tool's finding names the likely cause and the next step (spec §4).
	if fi.Reason != "HTTP 403" || fi.Cause != "blocked from the server" || !strings.HasPrefix(fi.Next, "Reading it needs a route") {
		t.Fatalf("finding = %+v, want the HTTP 403 cause and its next step", fi)
	}

	self := addCheckup(t, db, "")
	r := reportOf(t, self, now, nil)
	html, err := renderCheckup(r)
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, html, "<h2>Content</h2>", "<strong>Scraper</strong>", "Fallback excerpt: 4 of 12 recorded items", "Blocked from the server? (HTTP 403 on 4 of 12 this week) Reading it needs a route", "Fallbacks checked since "+checkupDay(now.Add(-time.Hour))+".")
	t.Logf("rendered checkup:\n%s", html)

	// Items recorded before the 7-day window count for nothing.
	recordItems(t, f.id, now.Unix()-8*86400, plain(5)...)
	if fi := findingOf(healthOf(t, f.id).Content, "excerpt"); fi == nil || fi.Of != 12 {
		t.Fatalf("finding = %+v, want still 4 of 12", fi)
	}
}

// A feed whose config changed after its noted items reports nothing for them
// (the cfg checkpoint's waiting rule applies to the recordings).
func TestFallbacksIgnoreRecordingsBeforeAConfigChange(t *testing.T) {
	db := checkupStore(t)
	now := time.Now().Unix()
	f := &Feed{Title: "Scraper", URL: "https://example.com/scraper"}
	seedFeed(t, db, f)
	recordItems(t, f.id, now-2*86400, noted(4, "excerpt", "HTTP 403")...)
	setCfgCheckpointAt(t, f, now-86400)
	if got := healthOf(t, f.id); len(got.Content) != 0 {
		t.Fatalf("content = %+v, want none: the notes predate the config change", got.Content)
	}
	recordItems(t, f.id, now-3600, noted(3, "excerpt", "HTTP 403")...)
	got := healthOf(t, f.id)
	if fi := findingOf(got.Content, "excerpt"); fi == nil || fi.Count != 3 || fi.Of != 3 {
		t.Fatalf("content = %+v, want the 3 notes after the change", got.Content)
	}
}

func TestAcknowledgedFallbackAndCoverage(t *testing.T) {
	db := checkupStore(t)
	now := time.Now().UTC()
	f := &Feed{Title: "Comparador", URL: "https://example.com/c", Summarize: true}
	seedFeed(t, db, f)
	putSample(t, f, 0, 10, 300, "")
	vitals(t, f, now.Unix()-60, "", 0)
	at := now.Unix() - 3600
	recordItems(t, f.id, at, noted(4, "excerpt", "HTTP 403")...)
	recordItems(t, f.id, at+1, covered(1, 0.2, "lost a"), covered(2, 0.3, "lost b"), covered(3, 0.4, "lost c"))
	self := addCheckup(t, db, fmt.Sprintf("?ok=%d:excerpt,%d:coverage", f.id, f.id))
	r := reportOf(t, self, now, nil)
	if len(r.Content) != 0 {
		t.Fatalf("content = %+v, want both acknowledged", r.Content)
	}
	html, err := renderCheckup(r)
	if err != nil {
		t.Fatal(err)
	}
	// The three covered items carry no note: 4 of the 7 recorded items.
	mustContain(t, html, "Not shown, acknowledged: ", "Comparador (excerpt, 4 of 7)", "Comparador (coverage, 3 of 3)")
	// The tool marks them, it does not drop them.
	out, err := feedHealth(ctx, feedHealthIn{Content: true, FeedIDs: []int{f.id}}, now.Unix())
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Feeds) != 1 {
		t.Fatalf("feeds = %+v", out.Feeds)
	}
	for _, k := range []string{"excerpt", "coverage"} {
		if fi := findingOf(out.Feeds[0].Content, k); fi == nil || !fi.Acknowledged {
			t.Errorf("%s finding = %+v, want acknowledged", k, fi)
		}
	}
}

// Check 5 is for Summarize feeds only; check 4 is for every feed.
func TestCoverageOnlyForSummarizeFeeds(t *testing.T) {
	db := checkupStore(t)
	now := time.Now().Unix()
	plain := &Feed{Title: "Plain", URL: "https://example.com/p"}
	seedFeed(t, db, plain)
	sum := &Feed{Title: "Sum", URL: "https://example.com/s", Summarize: true}
	seedFeed(t, db, sum)
	putSample(t, sum, 0, 10, 300, "")
	for _, f := range []*Feed{plain, sum} {
		recordItems(t, f.id, now-3600, covered(1, 0.2, "lost a"), covered(2, 0.3, "lost b"), covered(3, 0.9, "lost c"))
	}
	if got := healthOf(t, plain.id); len(got.Content) != 0 {
		t.Errorf("plain feed content = %+v, want none", got.Content)
	}
	got := healthOf(t, sum.id)
	fi := findingOf(got.Content, "coverage")
	if fi == nil || fi.Block != "lost a" || len(got.Content) != 1 {
		t.Fatalf("summarize feed content = %+v, want one coverage finding with the worst article's block", got.Content)
	}
}

func TestCoverageBelowMinSampleIsNoFinding(t *testing.T) {
	db := checkupStore(t)
	f := &Feed{Title: "Sum", URL: "https://example.com/s", Summarize: true}
	seedFeed(t, db, f)
	putSample(t, f, 0, 10, 300, "")
	recordItems(t, f.id, time.Now().Unix()-3600, covered(1, 0.1, "a"), covered(2, 0.1, "b"))
	if got := healthOf(t, f.id); len(got.Content) != 0 {
		t.Fatalf("content = %+v, want none from %d samples", got.Content, doctor.MinSample-1)
	}
}

// Without traces, plan 2's findings are unchanged.
func TestContentFindingsWithoutTraces(t *testing.T) {
	db, _ := setupTestDB(t)
	f := &Feed{Title: "A", URL: "http://x/a", Summarize: true}
	seedFeed(t, db, f)
	putSample(t, f, 0, 10, 65, "Found this article interesting? Follow us on social media.")
	got := checkNames(contentOf(t, f).Findings)
	if len(got) != 2 || got[0] != "thin" || got[1] != "repeated" {
		t.Fatalf("findings = %v, want thin and repeated", got)
	}
	// An empty data dir has no traces.db: the wrapper answers nil, quietly.
	if tr, bad := doctorTraces(ctx, globals.Store); tr != nil || bad {
		t.Fatal("doctorTraces opened a store that is not there")
	}
}

func TestCheckupFooterTracesSince(t *testing.T) {
	db := checkupStore(t)
	now := time.Now().UTC()
	f := &Feed{Title: "Scraper", URL: "https://example.com/scraper"}
	seedFeed(t, db, f)
	self := addCheckup(t, db, "")
	render := func() string {
		html, err := renderCheckup(reportOf(t, self, now, nil))
		if err != nil {
			t.Fatal(err)
		}
		return html
	}
	html := render()
	mustContain(t, html, "Fallbacks not checked: no recordings.")
	if strings.Contains(html, "Fallbacks checked since") {
		t.Errorf("no traces.db, yet a since line:\n%s", html)
	}
	recordItems(t, f.id, now.Unix()-2*86400, noted(1, "excerpt", "HTTP 403")...)
	recordItems(t, f.id, now.Unix()-3600, plain(1)...) // a live recorder
	html = render()
	mustContain(t, html, "Fallbacks checked since "+checkupDay(now.Add(-48*time.Hour))+".")
	if strings.Contains(html, "not checked") {
		t.Errorf("a fresh traces.db, yet not checked:\n%s", html)
	}
}

// A traces.db that cannot be opened costs the findings nothing but the
// recordings: one WARN per call, plan 2's findings, the footer says not checked.
func TestForeignTracesDBStillAnswers(t *testing.T) {
	db := checkupStore(t)
	logs := captureLogs(t)
	now := time.Now().UTC()
	f := &Feed{Title: "A", URL: "https://example.com/a", Summarize: true}
	seedFeed(t, db, f)
	putSample(t, f, 0, 10, 65, "")
	vitals(t, f, now.Unix()-60, "", 0)
	if err := os.WriteFile(filepath.Join(globals.Store, trace.FileName), []byte("this is not a database, but a long enough text to be judged so"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := healthOf(t, f.id); findingOf(got.Content, "thin") == nil {
		t.Fatalf("content = %+v, want plan 2's thin finding", got.Content)
	}
	self := addCheckup(t, db, "")
	html, err := renderCheckup(reportOf(t, self, now, nil))
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, html, "articles are short", "Fallbacks not checked: traces.db unreadable.")
	if strings.Contains(html, "no recordings") {
		t.Errorf("an unreadable file is not \"no recordings\":\n%s", html)
	}
	if n := strings.Count(logs.String(), "level=WARN"); n < 2 || !strings.Contains(logs.String(), "traces.db") {
		t.Errorf("logs = %q, want a traces.db WARN per call", logs.String())
	}
}

// tracesExec runs statements on the data dir's traces.db, as damage would.
func tracesExec(t *testing.T, stmts ...string) {
	t.Helper()
	raw, err := sql.Open("sqlite", "file:"+filepath.Join(globals.Store, trace.FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = raw.Close() }()
	for _, s := range stmts {
		if _, err := raw.Exec(s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
}

// healthAll is drr_feed_health with content over every feed, healthy ones too.
func healthAll(t *testing.T, now int64) feedHealthOut {
	t.Helper()
	out, err := feedHealth(ctx, feedHealthIn{Content: true, IncludeHealthy: true}, now)
	if err != nil {
		t.Fatalf("drr_feed_health {content: true}: %v", err)
	}
	return out
}

func healthFeed(t *testing.T, out feedHealthOut, id int) feedHealthFeed {
	t.Helper()
	for _, f := range out.Feeds {
		if f.ID == id {
			return f
		}
	}
	t.Fatalf("feed %d not listed: %+v", id, out.Feeds)
	return feedHealthFeed{}
}

// reportChecks is the report's content entries as "feed:check".
func reportChecks(r checkupReport) []string {
	var out []string
	for _, c := range r.Content {
		out = append(out, c.Feed.Title+":"+c.F.Check)
	}
	slices.Sort(out)
	return out
}

const tracesUnreadableNote = "Fallbacks not checked: traces.db unreadable."

// D176 (checkup I2, replay I4): a damaged traces.db never stops the
// content checks. The reads skip a row they cannot parse (I2's probe: report
// blobs that do not inflate, a notes row that does not parse) and judge the
// rest. A read that fails anyway, on a row that does not scan, costs the call
// the recordings: checks 1-3 still answer, the feeds after it are not read,
// the report says traces.db unreadable, and one WARN names it. Stats that
// fail leave the file unread for every feed.
func TestContentFindingsDegradeOnABadTraceRow(t *testing.T) {
	db := checkupStore(t)
	now := time.Now().UTC()
	a := &Feed{Title: "A", URL: "https://example.com/a", Summarize: true}
	b := &Feed{Title: "B", URL: "https://example.com/b"}
	for _, f := range []*Feed{a, b} {
		seedFeed(t, db, f)
		vitals(t, f, now.Unix()-60, "", 0)
	}
	putSample(t, a, 0, 10, 65, "") // thin
	recordItems(t, a.id, now.Unix()-3600, covered(0, 0.5, "x"), covered(1, 0.5, "y"), covered(2, 0.5, "z"))
	recordItems(t, a.id, now.Unix()-1800, noted(4, "excerpt", "HTTP 403")...)
	recordItems(t, b.id, now.Unix()-1800, noted(4, "excerpt", "HTTP 403")...)
	self := addCheckup(t, db, "")
	notedRow := func(agg string) string {
		return fmt.Sprintf("(SELECT %s(i.rowid) FROM items i JOIN fetches f ON f.id = i.fetch WHERE f.feed = %d AND i.notes <> '[]')", agg, a.id)
	}
	tracesExec(t,
		`UPDATE blobs SET data = x'00' WHERE sha IN (SELECT report FROM items WHERE report IS NOT NULL)`,
		`UPDATE items SET notes = '{' WHERE rowid = `+notedRow("min"))

	out := healthAll(t, now.Unix())
	fa := healthFeed(t, out, a.id)
	if fi := findingOf(fa.Content, "excerpt"); fi == nil || fi.Count != 3 || fi.Of != 7 ||
		findingOf(fa.Content, "thin") == nil || findingOf(fa.Content, "coverage") == nil {
		t.Fatalf("A content = %+v, want thin, coverage and excerpt 3 of 7 (the bad rows skipped)", fa.Content)
	}
	if out.Traces != "" {
		t.Errorf("traces = %q, want checked: the reads skipped the rows, the file was read", out.Traces)
	}
	if got, want := reportChecks(reportOf(t, self, now, nil)), []string{"A:coverage", "A:excerpt", "A:thin", "B:excerpt"}; !slices.Equal(got, want) {
		t.Errorf("checkup content = %v, want %v", got, want)
	}

	// An article id that is no number fails NotesSince's scan: A's first read.
	tracesExec(t, `UPDATE items SET article = 'not an id' WHERE rowid = `+notedRow("max"))
	logs := captureLogs(t)
	out = healthAll(t, now.Unix())
	if got := checkNames(healthFeed(t, out, a.id).Content); !slices.Equal(got, []string{"thin"}) {
		t.Errorf("A content = %v, want checks 1-3's thin only", got)
	}
	if fb := healthFeed(t, out, b.id); len(fb.Content) != 0 {
		t.Errorf("B content = %+v, want none: the reading ended at A's failure", fb.Content)
	}
	if out.Traces != tracesUnreadableNote {
		t.Errorf("traces = %q, want %q", out.Traces, tracesUnreadableNote)
	}
	if n := strings.Count(logs.String(), "traces.db read failed"); n != 1 {
		t.Errorf("%d read-failure WARNs, want 1:\n%s", n, logs)
	}
	logs.Reset()
	r := reportOf(t, self, now, nil)
	if got := reportChecks(r); !slices.Equal(got, []string{"A:thin"}) || r.TracesNote != tracesUnreadableNote {
		t.Errorf("checkup content = %v, note %q; want A:thin only and the unreadable note", got, r.TracesNote)
	}
	html, err := renderCheckup(r)
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, html, "articles are short", tracesUnreadableNote)
	if n := strings.Count(logs.String(), "traces.db read failed"); n != 1 {
		t.Errorf("checkup: %d read-failure WARNs, want 1:\n%s", n, logs)
	}

	// The row repaired, a dropped count that is no number fails Stats: no
	// feed reads the file, though its rows would read.
	tracesExec(t, `UPDATE items SET article = NULL WHERE article = 'not an id'`,
		`INSERT INTO meta (key, value) VALUES ('dropped:2026-10-26', 'many')`)
	out = healthAll(t, now.Unix())
	if fb := healthFeed(t, out, b.id); len(fb.Content) != 0 || out.Traces != tracesUnreadableNote {
		t.Errorf("Stats failed: B content = %+v, traces %q; want none and %q", fb.Content, out.Traces, tracesUnreadableNote)
	}
	if got := reportChecks(reportOf(t, self, now, nil)); !slices.Equal(got, []string{"A:thin"}) {
		t.Errorf("Stats failed: checkup content = %v, want A:thin only", got)
	}
}

// D177: check 6 runs for every feed over what #strip removed from
// the stored articles of the recordings since the feed's config change (as
// checks 4 and 5): a removal no other article's removals share is likely
// story text.
func TestStrippedFindingFromRecordings(t *testing.T) {
	db := checkupStore(t)
	now := time.Now().UTC()
	f := &Feed{Title: "Noticias", URL: "https://example.com/noticias"}
	seedFeed(t, db, f)
	vitals(t, f, now.Unix()-60, "", 0)
	putSample(t, f, 0, 4, 300, "")
	const footer = "<p>Suscríbete a nuestro boletín semanal y recibe las noticias más importantes del día en tu correo cada mañana</p>"
	const story = "<p>El alcalde anunció el martes que el nuevo puente sobre el río abrirá al tráfico la próxima primavera tras dos años de obras</p>"
	items := make([]trace.ItemRec, 4)
	for i := range items {
		id := int64(i)
		items[i] = trace.ItemRec{Title: fmt.Sprintf("title %d", i), Article: &id, Stripped: []string{footer}}
	}
	items[2].Stripped = append(items[2].Stripped, story)
	recordItems(t, f.id, now.Unix()-3600, items...)

	fi := findingOf(healthOf(t, f.id).Content, "stripped")
	if fi == nil || fi.Count != 1 || fi.Of != 4 || !slices.Equal(fi.Samples, []int64{2}) {
		t.Fatalf("stripped finding = %+v, want 1 of 4, sample article 2", fi)
	}
	self := addCheckup(t, db, "")
	if got := reportChecks(reportOf(t, self, now, nil)); !slices.Equal(got, []string{"Noticias:stripped"}) {
		t.Errorf("checkup content = %v, want the stripped entry", got)
	}
	// Removals recorded before the feed's config change count for nothing.
	setCfgCheckpointAt(t, f, now.Unix()-60)
	if fi := findingOf(healthOf(t, f.id).Content, "stripped"); fi != nil {
		t.Errorf("after a config change: %+v, want none", fi)
	}
}

// D177 (final review I2), end to end: a rule meant for nine
// one-word ad labels that also takes each article's own 40-word key-facts
// box. What #strip keeps on the item, recorded, is what check 6 reads, so the
// box must survive the cap of StripKeepMax removals for the check to fire.
func TestStrippedFindingSeesTheBoxPastTheLabels(t *testing.T) {
	db := checkupStore(t)
	now := time.Now().UTC()
	f := &Feed{Title: "Noticias", URL: "https://example.com/noticias"}
	seedFeed(t, db, f)
	vitals(t, f, now.Unix()-60, "", 0)
	putSample(t, f, 0, 5, 300, "")
	items := make([]trace.ItemRec, 5)
	for i := range items {
		box := make([]string, 40)
		for k := range box {
			box[k] = fmt.Sprintf("dato%dx%d", i, k)
		}
		in := "<p>" + strings.TrimSpace(strings.Repeat("palabra ", 300)) + "</p>" +
			strings.Repeat(`<aside class="ad">Publicidad</aside>`, 9) + `<aside class="facts">` + strings.Join(box, " ") + "</aside>"
		it := &mod.RawItem{GUID: uint32(i), Content: in, Link: "https://example.com/a"}
		if err := mod.Process(ctx, `#strip select="aside"`, it); err != nil {
			t.Fatal(err)
		}
		id := int64(i)
		items[i] = trace.ItemRec{Title: fmt.Sprintf("title %d", i), Article: &id, Stripped: it.Stripped}
	}
	recordItems(t, f.id, now.Unix()-3600, items...)
	fi := findingOf(healthOf(t, f.id).Content, "stripped")
	if fi == nil || fi.Count != 5 || fi.Of != 5 || !strings.HasPrefix(fi.Block, "dato0x0 ") {
		t.Fatalf("stripped finding = %+v, want 5 of 5, the first article's box", fi)
	}
}

// D177 (final Minor 1): check 6 compares every sample's removals
// with every other's, so it reads only the newest StripDriftMaxSample: the
// 501st newest, an older fetch's one item, is not read. Each fetch holds one
// article with a removal no other shares, among short shared labels.
func TestStrippedReadsTheNewestSamplesOnly(t *testing.T) {
	db := checkupStore(t)
	now := time.Now().UTC()
	f := &Feed{Title: "Noticias", URL: "https://example.com/noticias"}
	seedFeed(t, db, f)
	vitals(t, f, now.Unix()-60, "", 0)
	putSample(t, f, 0, 4, 300, "")
	unique := func(n int) string {
		w := make([]string, 30)
		for k := range w {
			w[k] = fmt.Sprintf("dato%dx%d", n, k)
		}
		return "<p>" + strings.Join(w, " ") + "</p>"
	}
	oldID := int64(9999)
	recordItems(t, f.id, now.Unix()-7200, trace.ItemRec{Title: "old", Article: &oldID, Stripped: []string{unique(1)}})
	items := make([]trace.ItemRec, doctor.StripDriftMaxSample)
	for i := range items {
		id := int64(i)
		items[i] = trace.ItemRec{Title: fmt.Sprintf("title %d", i), Article: &id, Stripped: []string{"<p>Publicidad</p>"}}
	}
	items[0].Stripped = append(items[0].Stripped, unique(0))
	recordItems(t, f.id, now.Unix()-3600, items...)

	fi := findingOf(healthOf(t, f.id).Content, "stripped")
	if fi == nil || fi.Count != 1 || fi.Of != doctor.StripDriftMaxSample || !slices.Equal(fi.Samples, []int64{0}) {
		t.Fatalf("stripped finding = %+v, want 1 of %d, sample article 0 only", fi, doctor.StripDriftMaxSample)
	}
}

// D176 (Review Focus 5): a recorder that stopped is not "checked":
// checks 4-6 say since when nothing was recorded, and drr_feed_health with
// content carries the note.
func TestTracesStateStale(t *testing.T) {
	now := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC).Unix()
	const day = int64(86400)
	live := trace.Stats{Fetches: 3, Oldest: now - 3*day, Newest: now - 3600}
	for _, tc := range []struct {
		name       string
		st         trace.Stats
		statsErr   error
		unreadable bool
		since      int64
		note       string
	}{
		{"checked", live, nil, false, now - 3*day, ""},
		{"a day old", trace.Stats{Fetches: 1, Oldest: now - 9*day, Newest: now - day}, nil, false, now - 9*day, ""},
		{"stopped", trace.Stats{Fetches: 1, Oldest: now - 20*day, Newest: now - 10*day}, nil, false, now - 20*day,
			"Fallbacks not checked since 16 October: nothing recorded since."},
		{"no recordings", trace.Stats{}, nil, false, 0, "Fallbacks not checked: no recordings."},
		{"unreadable", live, nil, true, 0, tracesUnreadableNote},
		{"stats failed", live, errors.New("meta dropped:x: invalid syntax"), false, 0, tracesUnreadableNote},
	} {
		since, newest, note := tracesState(tc.st, tc.statsErr, tc.unreadable, now)
		wantNewest := tc.st.Newest
		if tc.since == 0 {
			wantNewest = 0
		}
		if since != tc.since || newest != wantNewest || note != tc.note {
			t.Errorf("%s: tracesState = %d, %d, %q; want %d, %d, %q", tc.name, since, newest, note, tc.since, wantNewest, tc.note)
		}
	}

	db := checkupStore(t)
	f := &Feed{Title: "Scraper", URL: "https://example.com/scraper"}
	seedFeed(t, db, f)
	at := time.Now().Unix()
	if out := healthAll(t, at); out.Traces != "Fallbacks not checked: no recordings." {
		t.Errorf("no traces.db: traces = %q", out.Traces)
	}
	recordItems(t, f.id, at-10*day, noted(4, "excerpt", "HTTP 403")...)
	want := "Fallbacks not checked since " + checkupDay(time.Unix(at-10*day, 0)) + ": nothing recorded since."
	if out := healthAll(t, at); out.Traces != want {
		t.Errorf("recorder stopped 10 days ago: traces = %q, want %q", out.Traces, want)
	}
	if out, err := feedHealth(ctx, feedHealthIn{IncludeHealthy: true}, at); err != nil || out.Traces != "" {
		t.Errorf("without content: traces = %q, %v; want none", out.Traces, err)
	}
	recordItems(t, f.id, at-60, plain(1)...)
	if out := healthAll(t, at); out.Traces != "" || strings.Contains(rawJSON(t, out), `"traces"`) {
		t.Errorf("a live recorder: traces = %q, want none (and no traces key)", out.Traces)
	}
}

// D175 (checkup I2/I3): a recorder that stopped is no vouching. The
// footer says since when nothing was recorded, and an edition with no entry
// says so in its title and body instead of "all feeds look fine".
func TestCheckupFooterRecorderStopped(t *testing.T) {
	db := checkupStore(t)
	now := time.Now().UTC()
	const day = int64(86400)
	f := &Feed{Title: "Scraper", URL: "https://example.com/scraper"}
	seedFeed(t, db, f)
	vitals(t, f, now.Unix()-60, "", 0)
	recordItems(t, f.id, now.Unix()-20*day, plain(1)...)
	recordItems(t, f.id, now.Unix()-10*day, plain(1)...)
	self := addCheckup(t, db, "")
	r := reportOf(t, self, now, nil)
	want := "Fallbacks not checked since " + checkupDay(now.Add(-240*time.Hour)) + ": nothing recorded since."
	html, err := renderCheckup(r)
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, html, want)
	if strings.Contains(html, "Fallbacks checked since") || strings.Contains(html, "All feeds look fine") {
		t.Errorf("a stopped recorder vouches for nothing:\n%s", html)
	}
	if got, w := r.Title(), "Checkup, "+checkupDay(r.Date)+": nothing new, fallbacks not checked"; got != w {
		t.Errorf("title %q, want %q", got, w)
	}
	// A live recorder under 7 days old: checked, and fine.
	recordItems(t, f.id, now.Unix()-3600, plain(1)...)
	r = reportOf(t, self, now, nil)
	if got, w := r.Title(), "Checkup, "+checkupDay(r.Date)+": all feeds look fine"; got != w {
		t.Errorf("title %q, want %q", got, w)
	}
	html, _ = renderCheckup(r)
	if strings.Contains(html, "not checked") {
		t.Errorf("live recorder, yet not checked:\n%s", html)
	}
}

// D177: the stripped entry names the removed text and the rule to
// review, with its samples and no doubled period, and ok=<feed>:stripped
// acknowledges it.
func TestCheckupStrippedEntryAndAck(t *testing.T) {
	db := checkupStore(t)
	now := time.Now().UTC()
	f := &Feed{Title: "Noticias", URL: "https://example.com/noticias"}
	seedFeed(t, db, f)
	vitals(t, f, now.Unix()-60, "", 0)
	putSample(t, f, 0, 4, 300, "")
	const footer = "<p>Suscríbete a nuestro boletín semanal y recibe las noticias más importantes del día en tu correo cada mañana</p>"
	const story = "<p>El alcalde anunció el martes que el nuevo puente sobre el río abrirá al tráfico la próxima primavera tras dos años de obras</p>"
	items := make([]trace.ItemRec, 4)
	for i := range items {
		id := int64(i)
		items[i] = trace.ItemRec{Title: fmt.Sprintf("title %d", i), Article: &id, Stripped: []string{footer}}
	}
	items[2].Stripped = append(items[2].Stripped, story)
	recordItems(t, f.id, now.Unix()-3600, items...)
	self := addCheckup(t, db, "")
	html, err := renderCheckup(reportOf(t, self, now, nil))
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, html, "likely story text. «El alcalde anunció", "Sample: <a href=\"./#2\">", "Ask Claude to review Noticias&#39;s #strip rule.")
	if strings.Contains(html, "..") {
		t.Errorf("double period:\n%s", html)
	}
	acked := addCheckup(t, db, fmt.Sprintf("?ok=%d:stripped", f.id))
	r := reportOf(t, acked, now, nil)
	if got := reportChecks(r); len(got) != 0 {
		t.Errorf("acknowledged, yet content = %v", got)
	}
	if !slices.ContainsFunc(r.Acked, func(s string) bool { return strings.HasPrefix(s, "Noticias (stripped, 1 of 4") }) {
		t.Errorf("acked = %v, want the stripped line", r.Acked)
	}
	// The tool marks it, it does not drop it.
	out, err := feedHealth(ctx, feedHealthIn{Content: true, FeedIDs: []int{f.id}}, now.Unix())
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Feeds) != 1 {
		t.Fatalf("feeds = %+v", out.Feeds)
	}
	if fi := findingOf(out.Feeds[0].Content, "stripped"); fi == nil || !fi.Acknowledged {
		t.Errorf("stripped finding = %+v, want acknowledged", fi)
	}
}

// D175: samples are kept 30 days, so a healthy recorder's oldest
// recording is usually older than the 7 days the checks read; the footer still
// says they were checked.
func TestCheckupFooterOldestRecording(t *testing.T) {
	db := checkupStore(t)
	now := time.Now().UTC()
	f := &Feed{Title: "Scraper", URL: "https://example.com/scraper"}
	seedFeed(t, db, f)
	vitals(t, f, now.Unix()-60, "", 0)
	recordItems(t, f.id, now.Unix()-20*86400, plain(1)...)
	recordItems(t, f.id, now.Unix()-3600, plain(1)...)
	self := addCheckup(t, db, "")
	html, err := renderCheckup(reportOf(t, self, now, nil))
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, html, "Fallbacks checked over the last 7 days.")
}

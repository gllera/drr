package main

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"drr/aitx"
	"drr/engine"
	"drr/ingest"
)

// digestSpec is a transform spec of use digest (D159).
const digestSpec = `use: digest
prompt: |
  Write the digest.
fields:
  top: text
  stories:
    list:
      claim: text
      ref: ref
template: |
  <p>{{.top}}</p>{{range .stories}}<a href="{{.ref.href}}">{{.ref.title}}</a>{{end}}
`

func seedDigestTransform(t *testing.T, name, spec string) {
	t.Helper()
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		_, err := db.PutTransform(ctx, name, spec)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestParseDigestURL(t *testing.T) {
	ok := []struct {
		raw  string
		want digestParams
	}{
		{"digest:spanish?lang=Spanish&at=06:00",
			digestParams{Tags: []string{"spanish"}, Lang: "Spanish", Transform: "digest", Hour: 6, Min: 0}},
		{"digest:english?lang=English",
			digestParams{Tags: []string{"english"}, Lang: "English", Transform: "digest", Hour: 7}},
		{"digest:news,tech/ai?lang=Brazilian-Portuguese&at=23:59&transform=weekly_2",
			digestParams{Tags: []string{"news", "tech/ai"}, Lang: "Brazilian-Portuguese", Transform: "weekly_2", Hour: 23, Min: 59}},
		// Tags and feed ids in one list, in any order, or ids alone (D161,
		// D162): an all-digit item is a feed id, since no tag is
		// all digits; feed 0 is a feed (D5).
		{"digest:spanish,english,12,0?lang=Spanish",
			digestParams{Tags: []string{"spanish", "english"}, Feeds: []int{12, 0}, Lang: "Spanish", Transform: "digest", Hour: 7}},
		{"digest:12,news,40?lang=Spanish",
			digestParams{Tags: []string{"news"}, Feeds: []int{12, 40}, Lang: "Spanish", Transform: "digest", Hour: 7}},
		{"digest:7?lang=English",
			digestParams{Feeds: []int{7}, Lang: "English", Transform: "digest", Hour: 7}},
		// No tag and no feed: every feed (D162).
		{"digest:?lang=Spanish",
			digestParams{Lang: "Spanish", Transform: "digest", Hour: 7}},
	}
	for _, c := range ok {
		got, err := parseDigestURL(c.raw)
		if err != nil {
			t.Errorf("%s: %v", c.raw, err)
			continue
		}
		if fmt.Sprint(got.Tags) != fmt.Sprint(c.want.Tags) || fmt.Sprint(got.Feeds) != fmt.Sprint(c.want.Feeds) ||
			got.Lang != c.want.Lang || got.Transform != c.want.Transform ||
			got.Hour != c.want.Hour || got.Min != c.want.Min {
			t.Errorf("%s = %+v, want %+v", c.raw, got, c.want)
		}
	}
	ids := make([]string, digestMaxFeeds+1)
	for i := range ids {
		ids[i] = strconv.Itoa(i)
	}
	many := "digest:" + strings.Join(ids, ",") + "?lang=Spanish"
	bad := map[string]string{
		"digest:news,01?lang=Spanish":                   "feed id",
		"digest:news,1,,2?lang=Spanish":                 "empty",
		"digest:3,news,3?lang=Spanish":                  "twice",
		many:                                            "over 256",
		"digest:news?lang=Spanish&feeds=12":             "unknown key",
		"digest:Bad Tag?lang=Spanish":                   "tag",
		"digest:news,?lang=Spanish":                     "empty",
		"digest:news":                                   "lang",
		"digest:news?lang=":                             "lang",
		"digest:news?lang=Span1sh":                      "lang",
		"digest:news?lang=" + strings.Repeat("a", 33):   "lang",
		"digest:news?lang=Spanish&at=24:00":             "at",
		"digest:news?lang=Spanish&at=7:00":              "at",
		"digest:news?lang=Spanish&at=07:60":             "at",
		"digest:news?lang=Spanish&when=now":             "when",
		"digest:news?lang=Spanish&transform=Bad%20Name": "transform",
		"https://example.com/feed":                      "digest:",
		// at is UTC (D160): a zone is an unknown key, refused naming why.
		"digest:news?lang=Spanish&at=07:00&tz=Europe/Madrid": "at is UTC",
	}
	for raw, want := range bad {
		if _, err := parseDigestURL(raw); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want one naming %q", raw, err, want)
		}
	}
}

// at is UTC (D160): the edition day is the UTC date of the latest
// at-instant at or before now, whatever zone now carries, and every day is
// 24 hours, the October 25 2026 DST change in Europe/Madrid included.
func TestDigestDue(t *testing.T) {
	p, err := parseDigestURL("digest:news?lang=Spanish&at=07:00")
	if err != nil {
		t.Fatal(err)
	}
	at := func(s string) time.Time {
		v, err := time.Parse("2006-01-02 15:04", s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	madrid, err := time.LoadLocation("Europe/Madrid")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ now, day, due string }{
		{"2026-11-10 06:59", "2026-11-09", "2026-11-09 07:00"},
		{"2026-11-10 07:00", "2026-11-10", "2026-11-10 07:00"},
		{"2026-11-10 23:59", "2026-11-10", "2026-11-10 07:00"},
		{"2026-10-25 06:30", "2026-10-24", "2026-10-24 07:00"},
		{"2026-10-25 07:30", "2026-10-25", "2026-10-25 07:00"},
	} {
		for _, now := range []time.Time{at(c.now), at(c.now).In(madrid)} {
			day, due := digestDue(p, now)
			if day != c.day || !due.Equal(at(c.due)) || due.Location() != time.UTC {
				t.Errorf("now %s = %s, %s; want %s, %s UTC", now, day, due, c.day, c.due)
			}
			if next := digestNextDue(p, due.In(madrid)); !next.Equal(due.Add(24 * time.Hour)) {
				t.Errorf("after %s: next due %s, want 24 hours later", due, next)
			}
		}
	}
}

func TestDigestCheckpointName(t *testing.T) {
	if got := digestCheckpointName(12); got != "digest-12" {
		t.Fatalf("got %q", got)
	}
}

func TestReadDigestWindow(t *testing.T) {
	d, _ := setupTestDB(t)
	seedDigestTransform(t, "digest", digestSpec)
	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	feed := func(title, url, tag, ing string) *Feed {
		f := &Feed{Title: title, URL: url, Tag: tag, Ingest: ing}
		if err := d.AddFeed(f); err != nil {
			t.Fatal(err)
		}
		return f
	}
	es1 := feed("Uno", "https://example.com/1.xml", "spanish", "")
	es2 := feed("Dos", "https://example.com/2.xml", "spanish", "")
	en := feed("Three", "https://example.com/3.xml", "english", "")
	dgTag := feed("Prior", "https://example.com/4.xml", "digest", "")
	self := feed("Edition", "digest:spanish?lang=Spanish", "spanish", ingest.Digest)

	hours := func(h int) int64 { return now.Add(-time.Duration(h) * time.Hour).Unix() }
	put := func(f *Feed, ageH int, title, content, summary string) {
		putArticlesAt(t, hours(ageH), &Item{Feed: f, Title: title, Content: content, Summary: summary, Link: "https://example.com/" + title})
	}
	put(es1, 100, "ancient", "x", "")                                                                                    // id 0: older than 72 h
	put(es1, 50, "old", "x", "")                                                                                         // id 1
	put(es2, 30, "mid", "<p>mid body</p>", "")                                                                           // id 2
	put(en, 29, "english", "x", "")                                                                                      // id 3: not a tag of the digest
	put(dgTag, 28, "prior-digest", "x", "")                                                                              // id 4: tagged digest
	put(self, 27, "edition", "x", "")                                                                                    // id 5: a #digest feed
	put(es1, 26, "summed", "<p>body</p>", `<section data-drr="card"><p>`+strings.Repeat("alpha ", 100)+`</p></section>`) // id 6
	put(es2, 2, "late", strings.Repeat("beta ", 200), "")                                                                // id 7

	p, err := parseDigestURL("digest:spanish?lang=Spanish")
	if err != nil {
		t.Fatal(err)
	}
	read := func(cp *engine.Checkpoint) (digestWindow, error) {
		var w digestWindow
		err := withDBCtx(context.Background(), false, func(ctx context.Context, db *DB) error {
			var err error
			w, err = readDigestWindow(ctx, db, p, liveSpan(now, cp))
			return err
		})
		return w, err
	}
	at := func(id int64) *engine.Checkpoint {
		return &engine.Checkpoint{Name: digestCheckpointName(self.id), ID: id, At: now.Unix()}
	}
	ids := func(w digestWindow) []int64 {
		out := []int64{}
		for _, s := range w.Sources {
			out = append(out, s.ID)
		}
		return out
	}

	// A preview's, with no checkpoint: the last 24 hours (fetched_at ≥
	// now−24h), oldest first.
	w, err := read(nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(ids(w)); got != "[7]" {
		t.Fatalf("preview: ids %s, want [7]", got)
	}
	if w.After != -1 || w.Upto != 7 {
		t.Fatalf("preview: After %d, Upto %d; want -1, 7", w.After, w.Upto)
	}

	// A checkpoint: (C, L], the 72 h floor, tagged feeds only, oldest first.
	w, err = read(at(1))
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(ids(w)); got != "[2 6 7]" {
		t.Fatalf("checkpoint 1: ids %s, want [2 6 7]", got)
	}
	if w.After != 1 || w.Upto != 7 || w.Since != now.Add(-72*time.Hour).Unix() {
		t.Fatalf("window = After %d Upto %d Since %d", w.After, w.Upto, w.Since)
	}
	s := w.Sources
	if s[0].Feed != "Dos" || s[0].Title != "mid" || s[0].Link != "https://example.com/mid" || s[0].Text != "mid body" {
		t.Errorf("source 0 = %+v", s[0])
	}
	// Text: the summary (400) when there is one, cut on a word with "…".
	if !strings.HasSuffix(s[1].Text, " alpha…") || len([]rune(s[1].Text)) > 401 || strings.Contains(s[1].Text, "body") {
		t.Errorf("summary text = %q", s[1].Text)
	}
	// Else the content (600).
	if !strings.HasSuffix(s[2].Text, " beta…") || len([]rune(s[2].Text)) > 601 || len([]rune(s[2].Text)) < 590 {
		t.Errorf("content text = %q (%d runes)", s[2].Text, len([]rune(s[2].Text)))
	}

	// The 72 h floor bites a checkpoint older than it.
	w, err = read(at(-1))
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(ids(w)); got != "[1 2 6 7]" {
		t.Fatalf("checkpoint -1: ids %s, want [1 2 6 7] (id 0 is past 72 h)", got)
	}

	// Feeds beside the tags (D161): a listed feed's articles join the
	// tagged ones; a listed digest feed (tagged digest or ingested by
	// #digest) stays out, and an id that is no feed is skipped.
	p, err = parseDigestURL(fmt.Sprintf("digest:spanish,%d,%d,%d,999?lang=Spanish", en.id, dgTag.id, self.id))
	if err != nil {
		t.Fatal(err)
	}
	w, err = read(at(1))
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(ids(w)); got != "[2 3 6 7]" {
		t.Fatalf("tags and feeds: ids %s, want [2 3 6 7]", got)
	}
	if w.Sources[1].Feed != "Three" {
		t.Errorf("the listed feed's story is from %q, want Three", w.Sources[1].Feed)
	}
	// Feeds alone.
	p, err = parseDigestURL(fmt.Sprintf("digest:%d?lang=English", en.id))
	if err != nil {
		t.Fatal(err)
	}
	w, err = read(at(1))
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(ids(w)); got != "[3]" {
		t.Fatalf("feeds alone: ids %s, want [3]", got)
	}
	// No tag and no feed: every feed but the digest ones (D162).
	p, err = parseDigestURL("digest:?lang=Spanish")
	if err != nil {
		t.Fatal(err)
	}
	w, err = read(at(1))
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(ids(w)); got != "[2 3 6 7]" {
		t.Fatalf("all feeds: ids %s, want [2 3 6 7]", got)
	}
}

func TestReadDigestWindowTooMany(t *testing.T) {
	d, _ := setupTestDB(t)
	f := &Feed{Title: "A", URL: "https://example.com/a.xml", Tag: "news"}
	if err := d.AddFeed(f); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	items := make([]*Item, 5001)
	for i := range items {
		items[i] = &Item{Feed: f, Title: fmt.Sprint("t", i), Content: "x"}
	}
	putArticlesAt(t, now.Unix(), items...)
	p, err := parseDigestURL("digest:news?lang=English")
	if err != nil {
		t.Fatal(err)
	}
	err = withDBCtx(context.Background(), false, func(ctx context.Context, db *DB) error {
		_, err := readDigestWindow(ctx, db, p, liveSpan(now, nil))
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "5000") {
		t.Fatalf("err = %v, want one naming the 5000 cap", err)
	}
}

func TestDigestPublished(t *testing.T) {
	due := time.Date(2026, 11, 10, 7, 0, 0, 0, time.UTC)
	cp := func(at time.Time) engine.Checkpoint { return engine.Checkpoint{ID: -1, At: at.Unix()} }
	if digestPublished(cp(due.Add(-24*time.Hour)), due) {
		t.Fatal("yesterday's edition counted as today's")
	}
	if !digestPublished(cp(due), due) || !digestPublished(cp(due.Add(time.Hour)), due) {
		t.Fatal("an edition at or after the due instant is published")
	}
}

func TestValidateDigestFeed(t *testing.T) {
	refs := func(transforms map[string]string) pipeRefs {
		return pipeRefs{recipes: map[string]Recipe{}, transforms: transforms}
	}
	good := map[string]string{"digest": digestSpec, "plain": testTransformSpec}
	feed := func(url string) *Feed {
		return &Feed{Title: "D", URL: url, Ingest: ingest.Digest}
	}
	if err := normalizeFeed(feed("digest:spanish?lang=Spanish"), refs(good)); err != nil {
		t.Fatalf("valid digest feed: %v", err)
	}
	for _, c := range []struct {
		name string
		f    *Feed
		r    pipeRefs
		want string
	}{
		{"bad url", feed("digest:spanish"), refs(good), "lang"},
		{"no transform", feed("digest:spanish?lang=Spanish&transform=ghost"), refs(good), `no transform "ghost"`},
		{"rewrite transform", feed("digest:spanish?lang=Spanish&transform=plain"), refs(good), `has use "rewrite"`},
		{"digest url without the ingest", &Feed{Title: "D", URL: "digest:spanish?lang=Spanish"}, refs(good), "#digest"},
		{"digest ingest with a web url", &Feed{Title: "D", URL: "https://example.com/f.xml", Ingest: ingest.Digest}, refs(good), "digest:"},
		{"summarize", &Feed{Title: "D", URL: "digest:spanish?lang=Spanish", Ingest: ingest.Digest, Summarize: true}, refs(good), "summarize is not allowed"},
	} {
		if err := normalizeFeed(c.f, c.r); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want one naming %q", c.name, err, c.want)
		}
	}
	// The ingest is trimmed before the digest checks (D159): a
	// padded " #digest " is #digest, refused with a web URL and stored trimmed
	// with a digest one.
	padded := &Feed{Title: "D", URL: "https://example.com/f.xml", Ingest: " #digest "}
	if err := normalizeFeed(padded, refs(good)); err == nil || !strings.Contains(err.Error(), "digest:") {
		t.Errorf("padded #digest with a web url: err = %v, want the digest URL asked for", err)
	}
	padded = &Feed{Title: "D", URL: "digest:spanish?lang=Spanish", Ingest: " #digest "}
	if err := normalizeFeed(padded, refs(good)); err != nil || padded.Ingest != ingest.Digest {
		t.Errorf("padded #digest with a digest url: err = %v, ingest %q", err, padded.Ingest)
	}
	// A recipe can carry the ingest: the feed is a digest feed all the same.
	r := refs(good)
	r.recipes["dg"] = Recipe{Ingest: ingest.Digest}
	f := &Feed{Title: "D", URL: "digest:spanish", Recipe: "dg"}
	if err := normalizeFeed(f, r); err == nil || !strings.Contains(err.Error(), "lang") {
		t.Errorf("recipe-carried digest ingest: err = %v, want the URL refused", err)
	}
	if _, err := validateIngest("#nope"); err == nil || !strings.Contains(err.Error(), "#digest") {
		t.Errorf("validateIngest message = %v, want both built-ins named", err)
	}
	if _, err := validateIngest(ingest.Digest); err != nil {
		t.Errorf("validateIngest(#digest) = %v", err)
	}
}

// D159: a transform a #digest feed names stays use digest: it cannot
// be removed or set to another use while one does.
func TestTransformRefsDigest(t *testing.T) {
	d, _ := setupTestDB(t)
	seedDigestTransform(t, "digest", digestSpec)
	f := &Feed{Title: "D", URL: "digest:spanish?lang=Spanish", Ingest: ingest.Digest}
	if err := d.AddFeed(f); err != nil {
		t.Fatal(err)
	}
	err := transformSet(t, "digest", testTransformSpec)
	want := fmt.Sprintf(`transform "digest" has use "rewrite", but #digest feeds feed(s) %d name it`, f.id)
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("set to rewrite = %v, want %s", err, want)
	}
	err = (&TransformRmCmd{Name: "digest"}).Run()
	if err == nil || !strings.Contains(err.Error(), fmt.Sprint(f.id)) {
		t.Fatalf("rm = %v, want a refusal naming feed %d", err, f.id)
	}
	// With no digest feed naming it, both go through.
	if err := d.RemoveFeed(context.Background(), f.id); err != nil {
		t.Fatal(err)
	}
	if err := transformSet(t, "digest", testTransformSpec); err != nil {
		t.Fatalf("set with no digest feed: %v", err)
	}
}

func TestImportRefusesDigestMismatch(t *testing.T) {
	setupEmptyDB(t)
	apply := func(doc *configDoc) error {
		return withDB(true, func(ctx context.Context, db *DB) error { return applyConfigDoc(ctx, db, doc) })
	}
	// A document feed names a transform the document sets to rewrite.
	doc := &configDoc{
		Transforms: map[string]string{"digest": testTransformSpec},
		Feeds:      []docFeed{{feedConfig: feedConfig{Title: "D", URL: "digest:spanish?lang=Spanish", Ingest: ingest.Digest}}},
	}
	if err := apply(doc); err == nil || !strings.Contains(err.Error(), `has use "rewrite"`) {
		t.Fatalf("staged digest feed on a rewrite transform: err = %v", err)
	}
	// A stored digest feed names a transform the document sets to rewrite.
	seedDigestTransform(t, "digest", digestSpec)
	f := &Feed{Title: "S", URL: "digest:spanish?lang=Spanish", Ingest: ingest.Digest}
	if err := withDB(true, func(ctx context.Context, db *DB) error { return db.AddFeed(ctx, f) }); err != nil {
		t.Fatal(err)
	}
	doc = &configDoc{Transforms: map[string]string{"digest": testTransformSpec}}
	want := fmt.Sprintf(`transform "digest" has use "rewrite", but #digest feeds feed(s) %d name it`, f.id)
	if err := apply(doc); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("stored digest feed: err = %v, want %s", err, want)
	}
}

// A use: digest spec is stored through the CLI path end to end, and #ai still
// refuses to run it.
func TestSetTransformAcceptsDigestUse(t *testing.T) {
	d, _ := setupTestDB(t)
	if err := transformSet(t, "digest", digestSpec); err != nil {
		t.Fatalf("set use: digest: %v", err)
	}
	f := &Feed{Title: "A", URL: "https://example.com/a.xml", Pipe: []string{"#ai name=digest"}}
	if err := d.AddFeed(f); err != nil {
		t.Fatal(err)
	}
	err := transformSet(t, "digest", digestSpec+"# edited\n")
	if err == nil || !strings.Contains(err.Error(), `has use "digest", but #ai runs only rewrite transforms`) {
		t.Fatalf("set with an #ai user = %v, want the #ai refusal", err)
	}
}

// The cursor loop runs past one page (digestPageSize 500): every in-window
// article comes back once, oldest first, and the out-of-window ones do not.
func TestReadDigestWindowManyPages(t *testing.T) {
	d, _ := setupTestDB(t)
	in := &Feed{Title: "In", URL: "https://example.com/in.xml", Tag: "news"}
	out := &Feed{Title: "Out", URL: "https://example.com/out.xml", Tag: "other"}
	for _, f := range []*Feed{in, out} {
		if err := d.AddFeed(f); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	batch := func(f *Feed, n int, age time.Duration) {
		items := make([]*Item, n)
		for i := range items {
			items[i] = &Item{Feed: f, Title: fmt.Sprint("t", i), Content: "x"}
		}
		putArticlesAt(t, now.Add(-age).Unix(), items...)
	}
	batch(in, 3, 48*time.Hour) // before the 24 h window
	batch(out, 5, time.Hour)   // another tag
	batch(in, 600, time.Hour)
	batch(out, 4, time.Minute)
	batch(in, 7, time.Minute)
	p, err := parseDigestURL("digest:news?lang=English")
	if err != nil {
		t.Fatal(err)
	}
	var w digestWindow
	if err := withDBCtx(context.Background(), false, func(ctx context.Context, db *DB) error {
		var err error
		w, err = readDigestWindow(ctx, db, p, liveSpan(now, nil))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(w.Sources) != 607 {
		t.Fatalf("got %d sources, want 607", len(w.Sources))
	}
	// The window's ids: 8..607 then 612..618 (3 old + 5 other come first).
	want := int64(8)
	for i, s := range w.Sources {
		if i == 600 {
			want = 612
		}
		if s.ID != want || s.Feed != "In" {
			t.Fatalf("source %d = id %d feed %q, want id %d from In", i, s.ID, s.Feed, want)
		}
		want++
	}
}

// D164: a window's span names the period its header prints. A
// preview's is the last 24 hours; a send's starts at its checkpoint's at, the
// previous due instant, floored at the 72-hour floor, and both end now. The
// window's period never starts after the oldest article it lists.
func TestReadDigestWindowPeriod(t *testing.T) {
	now := time.Date(2026, 11, 10, 7, 2, 0, 0, time.UTC)
	for _, c := range []struct {
		name     string
		cp       *engine.Checkpoint
		from     time.Time
		after    int64
		sinceAge time.Duration
	}{
		{"preview", nil, now.Add(-24 * time.Hour), -1, 24 * time.Hour},
		{"send", &engine.Checkpoint{ID: 4, At: now.Add(-24*time.Hour - 2*time.Minute).Unix()}, now.Add(-24*time.Hour - 2*time.Minute), 4, 72 * time.Hour},
		{"send past the floor", &engine.Checkpoint{ID: -1, At: now.Add(-100 * time.Hour).Unix()}, now.Add(-72 * time.Hour), -1, 72 * time.Hour},
	} {
		s := liveSpan(now, c.cp)
		if !s.From.Equal(c.from) || !s.To.Equal(now) || s.After != c.after || s.Since != now.Add(-c.sinceAge).Unix() {
			t.Errorf("%s: span %+v; want from %s to %s, after %d, since %s back",
				c.name, s, c.from, now, c.after, c.sinceAge)
		}
	}

	d, _ := setupTestDB(t)
	f := &Feed{Title: "Uno", URL: "https://example.com/1.xml", Tag: "spanish"}
	if err := d.AddFeed(f); err != nil {
		t.Fatal(err)
	}
	putArticlesAt(t, now.Add(-time.Hour).Unix(), &Item{Feed: f, Title: "a", Content: "x"})
	p, err := parseDigestURL("digest:spanish?lang=Spanish")
	if err != nil {
		t.Fatal(err)
	}
	var w digestWindow
	if err := withDBCtx(context.Background(), false, func(ctx context.Context, db *DB) (err error) {
		w, err = readDigestWindow(ctx, db, p, liveSpan(now, nil))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !w.From.Equal(now.Add(-24*time.Hour)) || !w.To.Equal(now) || len(w.Sources) != 1 || w.Prev != nil {
		t.Fatalf("window from %s to %s, %d sources, prev %v", w.From, w.To, len(w.Sources), w.Prev)
	}
	// A checkpoint whose at is later than an article it leaves in the window
	// (set by hand at a cutover): the period starts at the oldest listed
	// article's fetched_at, so it holds every article it lists.
	if err := withDBCtx(context.Background(), false, func(ctx context.Context, db *DB) (err error) {
		w, err = readDigestWindow(ctx, db, p, liveSpan(now, &engine.Checkpoint{ID: -1, At: now.Add(-30 * time.Minute).Unix()}))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !w.From.Equal(now.Add(-time.Hour)) || !w.To.Equal(now) || len(w.Sources) != 1 {
		t.Fatalf("window from %s to %s, %d sources; want the period from the article's fetched_at %s",
			w.From, w.To, len(w.Sources), now.Add(-time.Hour))
	}
}

// ttsEdition is an edition as the digest feed's pipe stores it after an
// external narration step (srr-tts): an audio element carrying its timing
// table, and data-tts on each narrated block.
const ttsEdition = `<p><audio controls preload="none" data-tts-t="0,4.2,11.8" src="/assets/ab/0123456789abcdef.m4a"></audio></p>` +
	`<p data-tts="1"><strong>Top:</strong> Lo esencial del día.</p>` +
	`<h3 data-tts="2">Tecnología</h3>` +
	`<p data-tts="3"><strong><a href="./#41">El cierre de la planta</a></strong> — Cierra en marzo. <small>(Feed One)</small></p>` +
	`<hr><p><small>También:</small></p><ul><li data-tts="4"><small><a href="./#7">Una menor</a> (Feed Two)</small></li></ul>`

// D164: the previous edition's text is its stored HTML as plain
// text, rendered bare (htmlTextBare): the narration step's audio element and
// data-tts attributes leave nothing in it, a link keeps its text only (an old
// generator's edition links every story to its source by absolute URL), an
// image renders nothing, the lines are kept, and a long edition is cut to
// digestPrevRunes on a word boundary.
func TestDigestPrevText(t *testing.T) {
	got := digestPrevText(ttsEdition)
	const want = "Top: Lo esencial del día.\n\nTecnología\n\nEl cierre de la planta — Cierra en marzo. (Feed One)\n\nTambién:\n\n- Una menor (Feed Two)"
	if got != want {
		t.Fatalf("digestPrevText =\n%q\nwant\n%q", got, want)
	}
	for _, leak := range []string{"audio", "tts", "assets", "m4a", "4.2", "#41", "./#"} {
		if strings.Contains(got, leak) {
			t.Errorf("the text holds %q: %q", leak, got)
		}
	}
	rss := digestPrevText(`<h3>Tecnología</h3><p><b><a href="https://example.com/cierre">El cierre</a></b> — Cierra. ` +
		`<img src="https://example.com/c.png" alt="Un gráfico"></p><ul><li><a href="./#7">Una menor</a> (Feed Two)</li></ul>`)
	if want := "Tecnología\n\nEl cierre — Cierra.\n\n- Una menor (Feed Two)"; rss != want {
		t.Fatalf("an edition with absolute links and an image:\n%q\nwant\n%q", rss, want)
	}
	// D166: an edition as long as the production ones is kept whole,
	// its last story included: the new editions of 2026-10-24/25 ran 6,170 to
	// 6,671 characters and the old generator's 8,725, whose repeat story sat
	// past a 6,000 cut, so the model never saw it.
	var stories strings.Builder
	for i := range 25 {
		fmt.Fprintf(&stories, "<p><strong><a href=\"./#%d\">Historia %d</a></strong> — %s</p>", i, i, strings.Repeat("dato ", 66))
	}
	whole := digestPrevText(stories.String())
	if n := utf8.RuneCountInString(whole); n < 8500 || strings.HasSuffix(whole, "…") || !strings.Contains(whole, "Historia 24 —") {
		t.Fatalf("a production-sized edition: %d runes, cut %v; want it whole, its last story included", n, strings.HasSuffix(whole, "…"))
	}
	long := digestPrevText("<p>" + strings.Repeat("palabra ", 2000) + "</p>")
	if n := utf8.RuneCountInString(long); n > digestPrevRunes+1 || n < digestPrevRunes-8 || !strings.HasSuffix(long, " palabra…") {
		t.Fatalf("a long edition: %d runes, ends %q; want at most %d on a word boundary with …", n, long[len(long)-20:], digestPrevRunes)
	}
	if digestPrevText("") != "" || digestPrevText(`<p><audio controls src="/assets/ab/x.m4a"></audio></p>`) != "" {
		t.Error("an edition with no text has a text")
	}
}

// D164: the previous edition is the digest feed's own newest
// article fetched within the 72 hours before the span's end; a live span
// takes any newer one too, a replay's (an explicit Upto, D165) only
// one fetched at or before its end. An edition with no text is none.
func TestReadDigestPrev(t *testing.T) {
	d, _ := setupTestDB(t)
	seedDigestTransform(t, "digest", digestSpec)
	now := time.Date(2026, 11, 10, 7, 0, 0, 0, time.UTC)
	dg := &Feed{Title: "Resumen", URL: "digest:spanish?lang=Spanish", Tag: "digest", Ingest: ingest.Digest}
	es := &Feed{Title: "Uno", URL: "https://example.com/1.xml", Tag: "spanish"}
	for _, f := range []*Feed{dg, es} {
		if err := d.AddFeed(f); err != nil {
			t.Fatal(err)
		}
	}
	read := func(s digestSpan) *aitx.Previous {
		t.Helper()
		var prev *aitx.Previous
		if err := withDBCtx(context.Background(), false, func(ctx context.Context, db *DB) (err error) {
			prev, err = readDigestPrev(ctx, db, dg.id, s)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return prev
	}
	edition := func(at time.Time, title string) {
		putArticlesAt(t, at.Unix(), &Item{Feed: dg, Title: title, Content: "<p>" + title + " text</p>"})
	}
	live := liveSpan(now, &engine.Checkpoint{ID: -1, At: now.Add(-24 * time.Hour).Unix()})
	if p := read(live); p != nil {
		t.Fatalf("no edition stored: prev %+v", p)
	}
	edition(now.Add(-72*time.Hour-time.Second), "Stale")
	if p := read(live); p != nil {
		t.Fatalf("an edition past the 72-hour floor: prev %+v", p)
	}
	edition(now.Add(-72*time.Hour), "Floor")
	putArticlesAt(t, now.Add(-2*time.Hour).Unix(), &Item{Feed: es, Title: "Another feed's", Content: "<p>x</p>"})
	if p := read(live); p == nil || *p != (aitx.Previous{Title: "Floor", Text: "Floor text"}) {
		t.Fatalf("prev %+v, want the edition at the floor", p)
	}
	edition(now.Add(-time.Hour), "Newest")
	if p := read(live); p == nil || p.Title != "Newest" {
		t.Fatalf("prev %+v, want the newest", p)
	}
	// A replay's span ends at its due instant: an edition fetched after it is
	// not its previous one, one fetched at it is (D165).
	upto := int64(99)
	for _, c := range []struct {
		end  time.Time
		want string
	}{
		{now.Add(-time.Hour - time.Second), "Floor"},
		{now.Add(-time.Hour), "Newest"},
		{now.Add(time.Hour), "Newest"},
	} {
		if p := read(digestSpan{Upto: &upto, To: c.end}); p == nil || p.Title != c.want {
			t.Errorf("a replay's span ending %s: prev %+v, want %s", c.end, p, c.want)
		}
	}
	if p := read(digestSpan{Upto: &upto, To: now.Add(-72*time.Hour - time.Second)}); p == nil || p.Title != "Stale" {
		t.Errorf("a replay's span ending at the stale edition: prev %+v, want it", p)
	}
	// The newest edition with no text is none: no older one stands in.
	putArticlesAt(t, now.Unix(), &Item{Feed: dg, Title: "Empty", Content: `<p><audio src="/assets/ab/x.m4a"></audio></p>`})
	if p := read(live); p != nil {
		t.Fatalf("an edition with no text: prev %+v", p)
	}
}

// D165: a replay's span is the articles fetched in (due − 24 h, due]
// as id bounds, -1 where no article was fetched by the bound, so a store
// with nothing by the due instant replays an empty window.
func TestReplaySpan(t *testing.T) {
	d, _ := setupTestDB(t)
	f := &Feed{Title: "Uno", URL: "https://example.com/1.xml", Tag: "spanish"}
	if err := d.AddFeed(f); err != nil {
		t.Fatal(err)
	}
	due := time.Date(2026, 11, 10, 7, 0, 0, 0, time.UTC)
	span := func() digestSpan {
		t.Helper()
		var s digestSpan
		if err := withDBCtx(context.Background(), false, func(ctx context.Context, db *DB) (err error) {
			s, err = replaySpan(ctx, db, due)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if !s.From.Equal(due.Add(-24*time.Hour)) || !s.To.Equal(due) || s.Since != due.Add(-72*time.Hour).Unix() || s.Upto == nil {
			t.Fatalf("span %+v: want the period due-24h to due, the 72-hour floor and an explicit Upto", s)
		}
		return s
	}
	if s := span(); s.After != -1 || *s.Upto != -1 {
		t.Fatalf("empty store: (%d, %d], want (-1, -1]", s.After, *s.Upto)
	}
	putArticlesAt(t, due.Add(time.Second).Unix(), &Item{Feed: f, Title: "after", Content: "x"})
	if s := span(); s.After != -1 || *s.Upto != -1 {
		t.Fatalf("only an article after due: (%d, %d], want (-1, -1]", s.After, *s.Upto)
	}
	d2, _ := setupTestDB(t)
	f2 := &Feed{Title: "Dos", URL: "https://example.com/2.xml", Tag: "spanish"}
	if err := d2.AddFeed(f2); err != nil {
		t.Fatal(err)
	}
	putArticlesAt(t, due.Add(-24*time.Hour).Unix(), &Item{Feed: f2, Title: "start", Content: "x"}) // id 0
	putArticlesAt(t, due.Unix(), &Item{Feed: f2, Title: "due", Content: "x"})                      // id 1
	if s := span(); s.After != 0 || *s.Upto != 1 {
		t.Fatalf("(%d, %d], want (0, 1]", s.After, *s.Upto)
	}
}

// D189: the window reads each article's tier with the rest of its
// row and names it ("" for an unscored one); tier 0 is a value, not absence.
func TestDigestWindowCarriesTiers(t *testing.T) {
	d, _ := setupTestDB(t)
	seedDigestTransform(t, "digest", digestSpec)
	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	f := &Feed{Title: "Uno", URL: "https://example.com/1.xml", Tag: "spanish"}
	if err := d.AddFeed(f); err != nil {
		t.Fatal(err)
	}
	tier := func(n int) *int { return &n }
	at := now.Add(-time.Hour).Unix()
	for _, it := range []*Item{
		{Feed: f, Title: "skipped", tier: tier(0)},
		{Feed: f, Title: "must", tier: tier(3)},
		{Feed: f, Title: "unscored"},
	} {
		putArticlesAt(t, at, it)
	}
	p, err := parseDigestURL("digest:spanish?lang=Spanish")
	if err != nil {
		t.Fatal(err)
	}
	var w digestWindow
	if err := withDBCtx(context.Background(), false, func(ctx context.Context, db *DB) error {
		var err error
		w, err = readDigestWindow(ctx, db, p, liveSpan(now, nil))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, s := range w.Sources {
		got = append(got, s.Title+"="+s.Tier)
	}
	if want := "[skipped=skip must=must unscored=]"; fmt.Sprint(got) != want {
		t.Fatalf("source tiers %v, want %s", got, want)
	}
	win, _, err := composeDigestWindow(digestParams{Lang: "Spanish"}, "2026-11-10", w)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{"[1] Uno — skipped [skip]\n", "[2] Uno — must [must]\n", "[3] Uno — unscored\n"} {
		if !strings.Contains(win.Text(), line) {
			t.Errorf("window text lacks %q:\n%s", line, win.Text())
		}
	}
}

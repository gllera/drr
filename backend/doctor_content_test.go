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
	"drr/internal/jsonx"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// bodyOf is an article of n distinct words and a closing credit line (D173).
func bodyOf(i, n int, credit string) string {
	w := make([]string, n)
	for k := range w {
		w[k] = fmt.Sprintf("w%dx%d", i, k)
	}
	s := "<p>" + strings.Join(w, " ") + "</p>"
	if credit != "" {
		s += "<p>" + credit + "</p>"
	}
	return s
}

func putSample(t *testing.T, f *Feed, from, n, words int, credit string) {
	t.Helper()
	for i := from; i < from+n; i++ {
		putArticles(t, &Item{Feed: f, Title: fmt.Sprintf("title %d", i), Content: bodyOf(i, words, credit),
			Link: fmt.Sprintf("https://example.com/a%d", i)})
	}
}

func contentOf(t *testing.T, f *Feed) feedContent {
	t.Helper()
	var fc feedContent
	err := withDB(false, func(ctx context.Context, db *DB) error {
		var err error
		fc, err = feedContentFindings(ctx, db, nil, f, time.Now().Unix())
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return fc
}

func checkNames(fs []doctor.Finding) (names []string) {
	for _, f := range fs {
		names = append(names, f.Check)
	}
	return names
}

func TestContentFindingsThinAndRepeated(t *testing.T) {
	db, _ := setupTestDB(t)
	f := &Feed{Title: "A", URL: "http://x/a", Summarize: true}
	seedFeed(t, db, f)
	putSample(t, f, 0, 10, 65, "Found this article interesting? Follow us on social media.")
	fc := contentOf(t, f)
	got := checkNames(fc.Findings)
	if len(got) != 2 || got[0] != "thin" || got[1] != "repeated" {
		t.Fatalf("findings = %v, want thin and repeated", got)
	}
	if fc.WaitingSince != 0 || fc.Sample[0] == 0 || fc.Sample[1] < fc.Sample[0] {
		t.Errorf("waiting %d, sample %v", fc.WaitingSince, fc.Sample)
	}
}

// D173: after a config change only the articles stored after the
// checkpoint count, and fewer than MinSample of them give no finding.
func TestContentFindingsWaitAfterChange(t *testing.T) {
	db, _ := setupTestDB(t)
	f := &Feed{Title: "A", URL: "http://x/a", Summarize: true}
	seedFeed(t, db, f)
	putSample(t, f, 0, 10, 65, "Follow us on social media for more news.")
	const at = int64(1_700_000_000)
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
	putSample(t, f, 10, 1, 300, "")
	fc := contentOf(t, f)
	if len(fc.Findings) != 0 || fc.WaitingSince != at {
		t.Fatalf("one new article: %+v, want no findings and waiting since %d", fc, at)
	}
	putSample(t, f, 11, 2, 300, "")
	fc = contentOf(t, f)
	if len(fc.Findings) != 0 || fc.WaitingSince != 0 || fc.Sample[0] == 0 {
		t.Fatalf("three clean new articles: %+v, want no findings and no waiting", fc)
	}
}

func TestAcknowledgedMarking(t *testing.T) {
	f := &Feed{id: 4, Tag: "news"}
	other := &Feed{id: 5, Tag: "x"}
	acks := []checkupAck{{FeedID: 4, IsFeed: true, Check: "thin"}, {Tag: "news", Check: "repeated"}}
	mk := func() []doctor.Finding {
		return []doctor.Finding{{Check: "thin"}, {Check: "repeated"}, {Check: "duplicates"}}
	}
	fs := mk()
	markAcknowledged(fs, f, acks)
	if !fs[0].Acknowledged || !fs[1].Acknowledged || fs[2].Acknowledged {
		t.Errorf("feed 4: %+v, want thin and repeated acknowledged only", fs)
	}
	fs = mk()
	markAcknowledged(fs, other, acks)
	if fs[0].Acknowledged || fs[1].Acknowledged {
		t.Errorf("other feed: %+v, want none acknowledged", fs)
	}
}

func TestFeedHealthContent(t *testing.T) {
	db, _ := setupTestDB(t)
	a := &Feed{Title: "A", URL: "http://x/a", Summarize: true}
	b := &Feed{Title: "B", URL: "http://x/b"}
	seedFeed(t, db, a)
	seedFeed(t, db, b)
	putSample(t, a, 0, 10, 65, "Follow us on social media for more news.")
	putSample(t, b, 100, 10, 65, "Follow us on social media for more news.")
	now := time.Now().Unix()
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		for id := range 2 {
			if err := db.tx.UpdateFeed(ctx, id, engine.FeedPatch{LastOK: &now}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	plain, err := feedHealth(ctx, feedHealthIn{}, now)
	if err != nil || len(plain.Feeds) != 0 {
		t.Fatalf("without content: %+v, %v; want no feed listed", plain.Feeds, err)
	}
	out, err := feedHealth(ctx, feedHealthIn{Content: true}, now)
	if err != nil {
		t.Fatal(err)
	}
	if got := ids(out.Feeds); len(got) != 1 || got[0] != 0 {
		t.Fatalf("with content ids = %v, want [0] (the Summarize feed; the other gets no checks)", got)
	}
	if n := checkNames(out.Feeds[0].Content); len(n) != 2 {
		t.Errorf("findings = %v, want thin and repeated", n)
	}

	cs := mcpSessionWith(t, addHealthTools)
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "drr_feed_health", Arguments: map[string]any{"content": true}})
	if err != nil || res.IsError {
		t.Fatalf("CallTool: %v %+v", err, res)
	}
	var viaMCP feedHealthOut
	if err := jsonx.Unmarshal([]byte(rawJSON(t, res.StructuredContent)), &viaMCP); err != nil || len(viaMCP.Feeds) != 1 || len(viaMCP.Feeds[0].Content) != 2 {
		t.Fatalf("over MCP: %+v, %v", viaMCP.Feeds, err)
	}

	// D175: a #checkup feed's ok list acknowledges the finding it
	// names (feed 0's thin) and no other (its repeated).
	seedFeed(t, db, &Feed{Title: "C", URL: "checkup:?ok=0:thin", Ingest: ingest.Checkup})
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		return db.tx.UpdateFeed(ctx, 2, engine.FeedPatch{LastOK: &now})
	}); err != nil {
		t.Fatal(err)
	}
	out, err = feedHealth(ctx, feedHealthIn{Content: true}, now)
	if err != nil || len(out.Feeds) != 1 {
		t.Fatalf("with the checkup feed: %+v, %v", out.Feeds, err)
	}
	for _, f := range out.Feeds[0].Content {
		if want := f.Check == "thin"; f.Acknowledged != want {
			t.Errorf("%s acknowledged = %v, want %v", f.Check, f.Acknowledged, want)
		}
	}
}

// D173 (checkup M5): drr_feed_health dates each feed's sample, so
// "the last 10 have 65 words" says how old those 10 are; a feed with no
// sample has no range.
func TestFeedHealthSampleRange(t *testing.T) {
	db, _ := setupTestDB(t)
	a := &Feed{Title: "A", URL: "http://x/a", Summarize: true}
	b := &Feed{Title: "B", URL: "http://x/b"}
	seedFeed(t, db, a)
	seedFeed(t, db, b)
	old := time.Now().Unix() - 40*86400
	for i := range 10 {
		putArticlesAt(t, old+int64(i)*3600, &Item{Feed: a, Title: fmt.Sprintf("title %d", i), Content: bodyOf(i, 65, ""),
			Link: fmt.Sprintf("https://example.com/a%d", i)})
	}
	out, err := feedHealth(ctx, feedHealthIn{Content: true, IncludeHealthy: true}, time.Now().Unix())
	if err != nil || len(out.Feeds) != 2 {
		t.Fatalf("feeds = %+v, %v", out.Feeds, err)
	}
	fa, fb := out.Feeds[0], out.Feeds[1]
	if fa.SampleFrom != old || fa.SampleTo != old+9*3600 || !hasCheck(fa.Content, "thin") {
		t.Errorf("A: sample %d..%d, content %v; want %d..%d and thin", fa.SampleFrom, fa.SampleTo, checkNames(fa.Content), old, old+9*3600)
	}
	if fb.SampleFrom != 0 || fb.SampleTo != 0 {
		t.Errorf("B (no checks 1-3): sample %d..%d, want none", fb.SampleFrom, fb.SampleTo)
	}
	js := rawJSON(t, out)
	if !strings.Contains(js, fmt.Sprintf(`"sample_from":%d,"sample_to":%d`, old, old+9*3600)) || strings.Count(js, `"sample_from"`) != 1 {
		t.Errorf("JSON = %s, want sample_from and sample_to on A only", js)
	}
}

// D173: the preview's checks cover every previewed article, whatever the limit.
func TestPreviewFeedChecks(t *testing.T) {
	setupTestDB(t)
	allowLoopback(t)
	feeds := newAIFeeds(t)
	var items []string
	for i := range 10 {
		items = append(items, fmt.Sprintf(`<item><title>t%d</title><link>https://e.example/%d</link><guid>g%d</guid><description>&lt;p&gt;short text %d&lt;/p&gt;</description></item>`, i, i, i, i))
	}
	feeds.set("/a", rssOf(items...))
	_, out, err := mcpPreviewFeed(ctx, nil, previewFeedIn{URL: feeds.url("/a"), Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Articles) != 2 || out.Total != 10 {
		t.Fatalf("articles %d, total %d", len(out.Articles), out.Total)
	}
	if got := checkNames(out.Checks); len(got) == 0 || got[0] != "thin" {
		t.Fatalf("checks = %+v, want thin", out.Checks)
	}
}

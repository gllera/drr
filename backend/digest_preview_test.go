package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"drr/internal/jsonx"
)

// D159: previewing a digest edition (the digest design §5.6). A preview makes one
// live Messages call over the current window, in any process, and writes
// nothing: no ledger row, checkpoint, attempts row or article.

const previewDigestURL = "digest:spanish?lang=Spanish&at=07:00"

// previewFixture is a digest fixture whose engine talks to a live fake
// answering with a two-story edition, in a process that is not serve.
func previewFixture(t *testing.T) (*digestFixture, *fakeMessages, []int64) {
	t.Helper()
	x := newDigestFixture(t)
	answer := replyMessage("end_turn", digestAnswer(t, 1, 2))
	live := newFakeMessages(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" {
			t.Errorf("a preview called %s: only the live Messages call is allowed", r.URL.Path)
		}
		answer(w, r)
	})
	useDigest(t, live.srv.URL)
	procDigestServe = false
	ids := x.put(t, x.es, 5*time.Hour, "Alfa", "Beta")
	x.put(t, x.en, 5*time.Hour, "Gamma")
	x.clock(7 * time.Hour)
	return x, live, ids
}

// untouched fails the test when the digest state of f or the ledger moved.
func (x *digestFixture) untouched(t *testing.T, f *Feed, wantCP int64) {
	t.Helper()
	if open := openDigestBatches(t); len(open) != 0 {
		t.Errorf("ledger %+v, want empty", open)
	}
	if a := attemptsOf(t, f); a.N != 0 || a.Day != "" {
		t.Errorf("attempts %+v, want none", a)
	}
	cp, ok := checkpointOf(t, f)
	if wantCP < 0 && ok || wantCP >= 0 && (!ok || cp.ID != wantCP) {
		t.Errorf("checkpoint %+v (%v), want id %d", cp, ok, wantCP)
	}
}

func TestPreviewDigestLive(t *testing.T) {
	x, live, ids := previewFixture(t)
	dg := x.digestFeed(t, "Resumen", "spanish")
	// A checkpoint past Alfa: a preview still reads the last 24 hours.
	setDigestCheckpoint(t, dg, ids[0], x.due(0).Add(-24*time.Hour))
	cases := map[string]func() (title, content string, published int64, n int, err error){
		"drr preview": func() (string, string, int64, int, error) {
			page, err := previewPageOf(ctx, "default", nil, "#digest", nil, previewDigestURL, false, 0)
			if err != nil || len(page.Items) != 1 {
				return "", "", 0, len(page.Items), err
			}
			return page.Items[0].Title, page.Items[0].Content, page.Items[0].Published, 1, nil
		},
		"drr_preview_feed": func() (string, string, int64, int, error) {
			_, out, err := mcpPreviewFeed(ctx, nil, previewFeedIn{URL: previewDigestURL, Ingest: "#digest"})
			if err != nil || len(out.Articles) != 1 {
				return "", "", 0, len(out.Articles), err
			}
			return out.Articles[0].Title, out.Articles[0].Content, out.Articles[0].Published, 1, nil
		},
	}
	for name, run := range cases {
		before := len(live.requests())
		title, content, published, n, err := run()
		if err != nil || n != 1 {
			t.Fatalf("%s: %d items, err %v; want the edition", name, n, err)
		}
		if title != "Digest — "+x.day(0) || published != x.due(0).Unix() {
			t.Errorf("%s: title %q, published %d; want the day's %q at its due instant", name, title, published, "Digest — "+x.day(0))
		}
		if !linksTo(content, ids[0]) || !linksTo(content, ids[1]) {
			t.Errorf("%s: content %q does not link both stories", name, content)
		}
		reqs := live.requests()[before:]
		if len(reqs) != 1 || reqs[0].path != "/v1/messages" {
			t.Fatalf("%s: API requests %+v, want one live Messages call", name, reqs)
		}
		body := string(reqs[0].body)
		for _, w := range []string{"Alfa", "Beta"} {
			if !strings.Contains(body, w) {
				t.Errorf("%s: the call lacks %s: the checkpoint must not cut a preview's window", name, w)
			}
		}
		if strings.Contains(body, "Gamma") {
			t.Errorf("%s: the call holds another tag's article", name)
		}
	}
	x.untouched(t, dg, ids[0])
	// The one write: the day's tokens, by what the two calls used.
	st := procDigest.Status()
	if st.DayTokens < 2*940 || storedDigestDayTokens(t, st.Day) != st.DayTokens {
		t.Errorf("engine day tokens %d, stored %d; want the two calls' usage stored", st.DayTokens, storedDigestDayTokens(t, st.Day))
	}
	if got := articleTotal(t); got != 3 {
		t.Errorf("%d articles stored, want the 3 seeded: a preview stores nothing", got)
	}

	// Serve itself previews live too, and still sends no batch.
	procDigestServe = true
	if _, err := previewPageOf(ctx, "default", nil, "#digest", nil, previewDigestURL, false, 0); err != nil {
		t.Fatal(err)
	}
	x.untouched(t, dg, ids[0])
}

// A preview names a URL that is no stored feed, with no stored digest feed at
// all: nothing but the transform has to exist.
func TestPreviewDigestUnstoredURL(t *testing.T) {
	_, _, ids := previewFixture(t)
	page, err := previewPageOf(ctx, "default", nil, "#digest", nil, "digest:spanish,english?lang=English", false, 0)
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("page %+v, err %v", page, err)
	}
	if !linksTo(page.Items[0].Content, ids[0]) {
		t.Errorf("content %q", page.Items[0].Content)
	}
	if open := openDigestBatches(t); len(open) != 0 {
		t.Errorf("ledger %+v", open)
	}
}

func TestPreviewDigestNoKey(t *testing.T) {
	x := newDigestFixture(t)
	resetDigestProc()
	x.put(t, x.es, 5*time.Hour, "Alfa")
	x.clock(7 * time.Hour)
	_, err := previewPageOf(ctx, "default", nil, "#digest", nil, previewDigestURL, false, 0)
	if err == nil || !strings.Contains(err.Error(), "digest: "+aiOffNoKey) {
		t.Fatalf("err %v, want digest: %s", err, aiOffNoKey)
	}
	if len(x.api.requests()) != 0 {
		t.Error("the API was called")
	}
}

// A window with nothing in it, and a transform that does not exist, are
// errors that cost nothing.
func TestPreviewDigestRefusals(t *testing.T) {
	_, live, _ := previewFixture(t)
	for _, c := range []struct{ url, want string }{
		{"digest:nothing?lang=Spanish", "has no article"},
		{"digest:spanish?lang=Spanish&transform=nope", "nope"},
		{"digest:spanish", "lang"},
	} {
		_, err := previewPageOf(ctx, "default", nil, "#digest", nil, c.url, false, 0)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err %v, want it to name %q", c.url, err, c.want)
		}
	}
	if n := len(live.requests()); n != 0 {
		t.Errorf("%d API calls, want none", n)
	}
}

// drr_fetch in a process that is not serve names the #digest feeds it left
// out, apart from the #ai ones, with a reason. The reader's fetch stream does
// not: it runs inside serve, which never skips one, so its done frame has no
// such field (D159).
func TestFetchReportsSkippedDigestFeeds(t *testing.T) {
	x := newDigestFixture(t)
	procDigestServe = false
	dg := x.digestFeed(t, "Resumen", "spanish")
	x.put(t, x.es, 5*time.Hour, "Alfa")
	x.clock(7 * time.Hour)

	res, err := mcpSession(t).CallTool(ctx, &mcp.CallToolParams{Name: "drr_fetch", Arguments: map[string]any{"feed_ids": []int{dg.id}}})
	if err != nil || res.IsError {
		t.Fatalf("drr_fetch = %v, %v", err, res)
	}
	var out fetchOut
	if err := jsonx.Unmarshal([]byte(rawJSON(t, res.StructuredContent)), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.SkippedDigest) != 1 || out.SkippedDigest[0] != dg.id || len(out.Skipped) != 0 || len(out.Feeds) != 0 {
		t.Fatalf("report %+v, want the digest feed in skipped_digest only", out)
	}
	if !strings.Contains(out.SkippedDigestWhy, "drr serve") {
		t.Errorf("reason %q does not say editions are made by drr serve", out.SkippedDigestWhy)
	}

	srv := httptest.NewServer(newMux())
	t.Cleanup(srv.Close)
	r, err := http.Post(fmt.Sprintf("%s/api/fetch?id=%d", srv.URL, dg.id), "", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	body, _ := io.ReadAll(r.Body)
	if !strings.Contains(string(body), "event: done") || strings.Contains(string(body), "skipped") {
		t.Errorf("fetch stream:\n%s\nwant a done frame naming no skipped feed", body)
	}

	// In serve the feed is not skipped.
	procDigestServe = true
	res, err = mcpSession(t).CallTool(ctx, &mcp.CallToolParams{Name: "drr_fetch", Arguments: map[string]any{"feed_ids": []int{dg.id}}})
	if err != nil {
		t.Fatal(err)
	}
	out = fetchOut{}
	if err := jsonx.Unmarshal([]byte(rawJSON(t, res.StructuredContent)), &out); err != nil || len(out.SkippedDigest) != 0 {
		t.Errorf("in serve: report %+v, err %v; want no skipped_digest", out, err)
	}
}

// storedDigestDayTokens is the store's digest total for day, read without
// adding to it.
func storedDigestDayTokens(t *testing.T, day int64) int64 {
	t.Helper()
	var total int64
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		var err error
		total, err = db.Tx().AddDayTokens(ctx, "digest", day, 0)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return total
}

// An open digest batch's reservation counts against a preview's cap, even in
// a process that did not send it: the preview fails on the cap, sends nothing.
func TestPreviewDigestCountsOpenReservations(t *testing.T) {
	x, live, _ := previewFixture(t)
	d := testDigestFlags(live.srv.URL)
	d.DigestDailyTokens = 1000
	if err := installDigest(testAIFlags(t, live.srv.URL), d); err != nil {
		t.Fatal(err)
	}
	plant(t, "msgbatch_9", digestBatchSpec{Feed: 99, Day: x.day(0)}, 1000, x.base.Add(7*time.Hour))
	_, err := previewPageOf(ctx, "default", nil, "#digest", nil, previewDigestURL, false, 0)
	if err == nil || !strings.Contains(err.Error(), "daily") {
		t.Fatalf("err %v, want the daily cap", err)
	}
	if n := len(live.requests()); n != 0 {
		t.Errorf("%d API calls, want none", n)
	}
}

// liveText is the user message of a live Messages call's body.
func liveText(t *testing.T, r fakeRequest) string {
	t.Helper()
	var body struct {
		Messages []struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"messages"`
	}
	if err := jsonx.Unmarshal(r.body, &body); err != nil || len(body.Messages) != 1 || len(body.Messages[0].Content) != 1 {
		t.Fatalf("live call body %s: %v", r.body, err)
	}
	return body.Messages[0].Content[0].Text
}

// D164: a preview's header names its period, the last 24 hours, and
// a stored digest feed's preview carries the feed's newest edition (within
// the 72-hour floor) as the previous one; a URL no feed holds has none.
func TestPreviewDigestPeriodAndPrevious(t *testing.T) {
	x, live, _ := previewFixture(t)
	dg := x.digestFeed(t, "Resumen", "spanish")
	putArticlesAt(t, x.base.Add(6*time.Hour).Unix(), &Item{Feed: dg, Title: "Digest — " + x.day(-1), Content: ttsEdition})
	now := x.due(0)
	for _, c := range []struct {
		url, prev string
	}{
		{previewDigestURL, "Previous edition (Digest — " + x.day(-1) + "), already published:\n  Top: Lo esencial del día.\n"},
		{"digest:spanish,english?lang=Spanish", ""},
	} {
		before := len(live.requests())
		if _, err := previewPageOf(ctx, "default", nil, "#digest", nil, c.url, false, 0); err != nil {
			t.Fatalf("%s: %v", c.url, err)
		}
		reqs := live.requests()[before:]
		if len(reqs) != 1 {
			t.Fatalf("%s: %d calls, want 1", c.url, len(reqs))
		}
		text := liveText(t, reqs[0])
		if want := coversLine(now.Add(-24*time.Hour), now) + c.prev; !strings.Contains(text, want) || !strings.Contains(text, "\n\n[1] Uno — Alfa\n") {
			t.Errorf("%s: request\n%s\nwant it to hold\n%s", c.url, text, want)
		}
		if c.prev == "" && strings.Contains(text, "Previous edition") {
			t.Errorf("%s: a URL no feed holds has a previous edition:\n%s", c.url, text)
		}
		if strings.Contains(text, "audio") || strings.Contains(text, "tts") {
			t.Errorf("%s: the narration leaks:\n%s", c.url, text)
		}
	}
	x.untouched(t, dg, -1)
}

// D165: drr preview --day D replays the edition of a past day D: its
// due instant is D at the URL's at (UTC), its window the URL's feeds'
// articles fetched in (due − 24 h, due] (ids above the last fetched by due −
// 24 h up to the last fetched by due), its header's period due − 24 h to due,
// its previous edition the stored feed's newest article fetched at or before
// due and within the 72 hours before it, and the edition is dated D. It
// writes nothing.
func TestPreviewDigestReplayDay(t *testing.T) {
	x := newDigestFixture(t)
	live := newFakeMessages(t, replyMessage("end_turn", digestAnswer(t, 1, 2)))
	useDigest(t, live.srv.URL)
	procDigestServe = false
	dg := x.digestFeed(t, "Resumen", "spanish")
	due := x.due(0)
	edition := func(at time.Time, title string) {
		putArticlesAt(t, at.Unix(), &Item{Feed: dg, Title: title, Content: "<p>" + title + " text.</p>"})
	}
	es := func(at time.Time, title string) int64 { return x.put(t, x.es, at.Sub(x.base), title)[0] }
	edition(due.Add(-72*time.Hour-time.Second), "Too old")
	edition(due.Add(-30*time.Hour), "Previous")
	es(due.Add(-24*time.Hour-time.Second), "Before the window")
	es(due.Add(-24*time.Hour), "At the window's start")
	first := es(due.Add(-24*time.Hour+time.Second), "Just inside")
	x.put(t, x.en, due.Add(-time.Hour).Sub(x.base), "Another tag")
	last := es(due, "At the due instant")
	es(due.Add(time.Second), "Just after")
	edition(due.Add(time.Hour), "Too new")
	x.put(t, x.es, 30*time.Hour, "Next day", "Next day again")
	x.clock(34 * time.Hour) // the live edition would be the next day's

	dctx, err := withDigestDay(ctx, x.day(0))
	if err != nil {
		t.Fatal(err)
	}
	page, err := previewPageOf(dctx, "default", nil, "#digest", nil, dg.URL, false, 0)
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("page %+v, err %v; want the replayed edition", page, err)
	}
	it := page.Items[0]
	if it.Title != "Digest — "+x.day(0) || it.Published != due.Unix() {
		t.Errorf("title %q, published %d; want the edition of %s at %d", it.Title, it.Published, x.day(0), due.Unix())
	}
	if !linksTo(it.Content, first) || !linksTo(it.Content, last) {
		t.Errorf("content %q does not link the window's two articles", it.Content)
	}
	reqs := live.requests()
	if len(reqs) != 1 {
		t.Fatalf("%d calls, want one live call", len(reqs))
	}
	text := liveText(t, reqs[0])
	want := "Edition date: " + x.day(0) + "\nArticles: 2\n" + coversLine(due.Add(-24*time.Hour), due) +
		"Previous edition (Previous), already published:\n  Previous text.\n\n" +
		"[1] Uno — Just inside\n  Just inside body\n\n[2] Uno — At the due instant\n"
	if !strings.Contains(text, want) {
		t.Errorf("request\n%s\nwant it to hold\n%s", text, want)
	}
	for _, out := range []string{"Before the window", "At the window's start", "Another tag", "Just after", "Next day", "Too old", "Too new"} {
		if strings.Contains(text, out) {
			t.Errorf("the request holds %q:\n%s", out, text)
		}
	}
	x.untouched(t, dg, -1)

	// A URL no feed holds replays the same window with no previous edition.
	dctx, err = withDigestDay(ctx, x.day(0))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := previewPageOf(dctx, "default", nil, "#digest", nil, "digest:spanish?lang=Spanish", false, 0); err != nil {
		t.Fatal(err)
	}
	text = liveText(t, live.requests()[1])
	if !strings.Contains(text, coversLine(due.Add(-24*time.Hour), due)+"\n[1] Uno — Just inside\n") || strings.Contains(text, "Previous edition") {
		t.Errorf("the URL alone:\n%s", text)
	}

	// Without --day the same preview is the live one: the next day's, over
	// the last 24 hours.
	if _, err := previewPageOf(ctx, "default", nil, "#digest", nil, dg.URL, false, 0); err != nil {
		t.Fatal(err)
	}
	text = liveText(t, live.requests()[2])
	if !strings.Contains(text, "Edition date: "+x.day(1)+"\n") || !strings.Contains(text, "Next day") || strings.Contains(text, "Just inside") {
		t.Errorf("the live preview:\n%s", text)
	}
}

// D165: --day is refused, as a validation error that calls nothing,
// for a date that does not parse, a non-#digest ingest and an edition whose
// due instant is still to come; a day due exactly now replays.
func TestPreviewDigestReplayRefusals(t *testing.T) {
	x, live, _ := previewFixture(t) // the clock at base's 07:00, the day's due instant
	for _, day := range []string{"", "2026-13-01", "25/10/2026", "2026-10-25T07:00:00Z", " 2026-10-25", "yesterday"} {
		if _, err := withDigestDay(ctx, day); !errors.Is(err, errValidation) || exitCodeFor(err) != 4 || !strings.Contains(err.Error(), "YYYY-MM-DD") {
			t.Errorf("--day %q: err %v, want a validation error naming YYYY-MM-DD", day, err)
		}
	}
	dctx, err := withDigestDay(ctx, x.day(0))
	if err != nil {
		t.Fatal(err)
	}
	_, err = previewPageOf(dctx, "default", nil, "", nil, "http://127.0.0.1:1/feed.xml", false, 0)
	if !errors.Is(err, errValidation) || !strings.Contains(err.Error(), "#digest") {
		t.Errorf("--day on a #feed preview: err %v, want a validation error naming #digest", err)
	}
	for _, c := range []struct{ day, url string }{
		{x.day(1), previewDigestURL},
		{x.day(0), "digest:spanish?lang=Spanish&at=07:01"},
	} {
		dctx, err := withDigestDay(ctx, c.day)
		if err != nil {
			t.Fatal(err)
		}
		_, err = previewPageOf(dctx, "default", nil, "#digest", nil, c.url, false, 0)
		if !errors.Is(err, errValidation) || !strings.Contains(err.Error(), "future") {
			t.Errorf("--day %s on %s: err %v, want a validation error: the edition is due in the future", c.day, c.url, err)
		}
	}
	if n := len(live.requests()); n != 0 {
		t.Fatalf("%d API calls, want none", n)
	}
	if _, err := previewPageOf(dctx, "default", nil, "#digest", nil, previewDigestURL, false, 0); err != nil {
		t.Fatalf("--day %s, due now: %v", x.day(0), err)
	}
}

// D165: --day is drr preview's flag, read into PreviewCmd.Day.
func TestPreviewDayFlag(t *testing.T) {
	cli, _, err := parseCLI(t, "preview", "--day", "2026-10-25", "-i", "#digest", "digest:spanish?lang=Spanish")
	if err != nil || cli.Preview.Day != "2026-10-25" {
		t.Fatalf("parse: err %v, day %q", err, cli.Preview.Day)
	}
}

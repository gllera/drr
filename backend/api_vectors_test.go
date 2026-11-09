package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json/jsontext"
	"flag"
	"fmt"
	"io"
	"mime"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"drr/engine"
	"drr/internal/jsonx"
)

// The API vectors (step-5 design §13.1, RDR-15): a fixed store built through
// the engine, its dump, and an ordered script of requests driven through the
// real mux, each recorded with its status, ETag and JSON body. The reader's
// fake server (frontend/src/js/testkit/fake-server.ts) loads the dump and must
// answer the same script the same way (fake-server.vectors.test.ts), so the
// two implementations of spec §4.2 cannot silently diverge.
//
// Regenerate: go test -run TestAPIVectors -update-api-vectors (from backend/).
var updateAPIVectors = flag.Bool("update-api-vectors", false, "rewrite "+apiVectorsFile+" from the real handlers")

const (
	apiVectorsFile = "testdata/api-vectors.json"
	vecInstance    = "INSTANCE" // the store's random instance, written as this placeholder
	vecS0          = int64(1_700_000_000)
)

type apiVectors struct {
	Comment string          `json:"comment"`
	Store   vectorStore     `json:"store"`
	Script  []vectorRequest `json:"script"`
}

// vectorStore is the fake's ApiVectorsStore.
type vectorStore struct {
	Instance  string                `json:"instance"`
	Gen       int64                 `json:"gen"`
	RGen      int64                 `json:"rgen"`
	FetchedAt int64                 `json:"fetched_at"`
	LastID    int64                 `json:"last_id"`
	Feeds     map[string]vectorFeed `json:"feeds"`
	Watch     map[string]vectorRule `json:"watch"`
	// Categories are the live branches by id; each article's Cats are the
	// branches it sits in, ancestors included, -1 for "No category", absent
	// for an article never sorted (D136).
	Categories map[string]vectorCategory `json:"categories"`
	Articles   []vectorArticle           `json:"articles"`
}

// vectorCategory is a branch's tree fields and its fixed tier, absent when it
// has none (D189).
type vectorCategory struct {
	Name   string `json:"name"`
	Parent int64  `json:"parent"`
	Pos    int    `json:"pos"`
	Tier   *int64 `json:"tier,omitzero"`
}

// vectorFeed is stateFeedWire minus the counters the fake counts itself: total,
// unread and the unread buckets.
type vectorFeed struct {
	Title        string `json:"title"`
	URL          string `json:"url"`
	Tag          string `json:"tag"`
	NoTitle      bool   `json:"nt"`
	ExpireDays   int    `json:"exp"`
	Watermark    int64  `json:"wm"`
	FetchError   string `json:"ferr"`
	LastOK       int64  `json:"last_ok"`
	FailStreak   int    `json:"fail_streak"`
	LastNew      int64  `json:"last_new"`
	ContentBytes int64  `json:"cb"`
	AssetBytes   int64  `json:"ab"`
}

type vectorRule struct {
	Since int64 `json:"since"`
}

// vectorArticle is one article of the dump; Tier is null when unscored
// (D189).
type vectorArticle struct {
	ID    int64              `json:"id"`
	F     int                `json:"f"`
	W     int64              `json:"w"`
	T     string             `json:"t"`
	Read  bool               `json:"read"`
	Saved *int64             `json:"saved"`
	Tier  *int64             `json:"tier"`
	Hits  []string           `json:"hits"`
	Cats  []int64            `json:"cats,omitempty"`
	Body  engine.ArticleData `json:"body"`
}

type vectorRequest struct {
	Method   string            `json:"method"`
	URL      string            `json:"url"`
	Headers  map[string]string `json:"headers,omitempty"`
	Body     string            `json:"body,omitempty"`
	Status   int               `json:"status"`
	ETag     string            `json:"etag,omitempty"`
	Response jsontext.Value    `json:"response,omitzero"`
}

type vecArticle struct {
	feed      int
	title     string
	published int64
	content   string
	tier      *int64 // nil: unscored (D189)
}

// The fixed store. Feeds 0 Alpha (news), 1 Beta (news, titleless, failing),
// 2 Gamma (untagged, 30-day expiry), 3 Delta (deleted after the second batch,
// leaving gaps at 1, 5 and 10). Rules: apple (title=/apple/i), zebra (no hit).
var vecFeeds = []engine.NewFeed{
	{URL: "https://alpha.example/feed", Title: "Alpha", Tag: "news"},
	{
		URL: "https://beta.example/feed", Title: "Beta", Tag: "news", NoTitle: true,
		FetchError: "timeout", FailStreak: 2, LastOK: vecS0 - 1_000,
	},
	{
		URL: "https://gamma.example/feed", Title: "Gamma", ExpireDays: 30,
		Watermark: vecS0 - 10_000, LastNew: vecS0 - 50,
	},
	{URL: "https://delta.example/feed", Title: "Delta", Tag: "gone"},
}

var vecBatches = []struct {
	stamp int64
	arts  []vecArticle
}{
	{vecS0 + 100, []vecArticle{
		{0, "Apple pie recipe", vecS0 - 1_000_000, "<p>Apple pie</p>", new(int64(3))}, // 0
		{3, "Delta one", 0, "<p>d1</p>", new(int64(2))},                               // 1, deleted
		{1, "", vecS0 + 50, "<p>a short note</p>", nil},                               // 2, titleless
		{0, "Banana bread", 0, "<p>bread</p>", new(int64(0))},                         // 3
		{2, "Apple orchard news", 0, "<p>orchard</p>", new(int64(2))},                 // 4
		{3, "Delta two", 0, "<p>d2</p>", nil},                                         // 5, deleted
	}},
	{vecS0 + 200, []vecArticle{
		{0, "Concert in the park", 0, "<p>music</p>", new(int64(1))}, // 6
		{1, "", 0, "<p>another note</p>", new(int64(2))},             // 7
		{2, "De la concertación", 0, "<p>es</p>", nil},               // 8
		{0, "Green apple tart", 0, "<p>tart</p>", new(int64(1))},     // 9
		{3, "Delta three", 0, "<p>d3</p>", nil},                      // 10, deleted
		{1, "", 0, "<p>third note</p>", new(int64(3))},               // 11
	}},
	{vecS0 + 300, []vecArticle{
		{0, "Late news", 0, "<p>late</p>", new(int64(3))},   // 12
		{2, "Apple late", 0, "<p>late2</p>", new(int64(0))}, // 13
	}},
}

// vecWindows are the members that carry a #digest edition's window
// (D167): article 12 stands for an edition whose window held 0, 2, 5
// (gone since) and 9, so GET /api/article/12 pins the wire's "dw".
var vecWindows = map[int64][]int64{12: {0, 2, 5, 9}}

// The script: GETs, then POSTs applied in order, then GETs that see them. A
// header value's $ETAG is the ETag of the last response that carried one.
var vecScript = []vectorRequest{
	{Method: "GET", URL: "/api/state", Status: 200},
	{Method: "GET", URL: "/api/state", Headers: map[string]string{"If-None-Match": "W/$ETAG"}, Status: 304},
	{Method: "GET", URL: "/api/list?lane=all&unread=0&at=newest&limit=3&i=INSTANCE", Status: 200},
	{Method: "GET", URL: "/api/list?lane=all&unread=0&at=oldest&limit=3&i=INSTANCE", Status: 200},
	{Method: "GET", URL: "/api/list?lane=all&unread=0&at=first_unread&limit=4&i=INSTANCE", Status: 200},
	{Method: "GET", URL: "/api/list?lane=all&unread=1&at=first_unread&limit=4&i=INSTANCE", Status: 200},
	{Method: "GET", URL: "/api/list?lane=all&unread=0&at=6&limit=5&i=INSTANCE", Status: 200},
	{Method: "GET", URL: "/api/list?lane=all&unread=0&at=12&limit=4&i=INSTANCE", Status: 200},
	{Method: "GET", URL: "/api/list?lane=all&unread=1&at=7&limit=4&i=INSTANCE", Status: 200},
	{Method: "GET", URL: "/api/list?lane=all&unread=0&at=5&limit=4&i=INSTANCE", Status: 200},
	{Method: "GET", URL: "/api/list?lane=f%3A99&unread=0&at=0&limit=4&i=INSTANCE", Status: 200},
	{Method: "GET", URL: "/api/list?lane=all&unread=0&at=9&limit=1&i=INSTANCE", Status: 200},
	{Method: "GET", URL: "/api/list?lane=all&unread=0&before=6&limit=3&i=INSTANCE", Status: 200},
	{Method: "GET", URL: "/api/list?lane=all&unread=0&after=6&limit=3&i=INSTANCE", Status: 200},
	{Method: "GET", URL: "/api/list?lane=all&unread=0&before=0&i=INSTANCE", Status: 200},
	{Method: "GET", URL: "/api/list?lane=all&unread=1&after=13&i=INSTANCE", Status: 200},
	{Method: "GET", URL: "/api/list?lane=t%3Anews&unread=0&at=newest&i=INSTANCE", Status: 200},
	{Method: "GET", URL: "/api/list?lane=w%3Aapple&unread=0&at=newest&i=INSTANCE", Status: 200},
	{Method: "GET", URL: "/api/list?lane=w%3Azebra&unread=0&at=first_unread&i=INSTANCE", Status: 200},
	{Method: "GET", URL: "/api/list?lane=f%3A1&unread=1&at=oldest&i=INSTANCE", Status: 200},
	{Method: "GET", URL: "/api/list?lane=f%3A3&unread=0&at=newest&i=INSTANCE", Status: 200},
	{Method: "GET", URL: "/api/list?lane=saved&at=3&unread=1&i=INSTANCE", Status: 200},
	{Method: "GET", URL: "/api/list?lane=search&q=apple&unread=0&at=newest&i=INSTANCE", Status: 200},
	{Method: "GET", URL: "/api/list?lane=search&q=app&scope=t%3Anews&unread=0&at=newest&limit=2&i=INSTANCE", Status: 200},
	{Method: "GET", URL: "/api/list?lane=search&q=apple&unread=0&before=6&limit=2&i=INSTANCE", Status: 200},
	{Method: "GET", URL: "/api/list?lane=search&q=apple&unread=0&after=0&limit=2&i=INSTANCE", Status: 200},
	{Method: "GET", URL: "/api/list?lane=search&q=de%20la%20con&unread=0&at=newest&i=INSTANCE", Status: 200},
	{Method: "GET", URL: "/api/list?lane=search&q=apple&unread=0&at=3&limit=3&i=INSTANCE", Status: 200},
	{Method: "GET", URL: "/api/list?lane=search&q=de%20la&at=newest&i=INSTANCE", Status: 400},
	{Method: "GET", URL: "/api/list?lane=search&q=apple&scope=saved&at=newest&i=INSTANCE", Status: 400},
	{Method: "GET", URL: "/api/list?lane=search&q=apple&unread=1&at=newest&i=INSTANCE", Status: 400},
	{Method: "GET", URL: "/api/list?lane=search&q=apple&i=INSTANCE", Status: 400},
	// D189: tier= on every lane kind and a search, under the unread
	// filter and the cursors; the saved lane refuses any tier, 0 included.
	{Method: "GET", URL: "/api/list?lane=all&unread=0&tier=2&at=newest&i=INSTANCE", Status: 200},
	{Method: "GET", URL: "/api/list?lane=f%3A0&unread=0&tier=2&at=newest&i=INSTANCE", Status: 200},
	{Method: "GET", URL: "/api/list?lane=t%3Anews&unread=0&tier=2&at=newest&i=INSTANCE", Status: 200},
	{Method: "GET", URL: "/api/list?lane=w%3Aapple&unread=0&tier=2&at=newest&i=INSTANCE", Status: 200},
	{Method: "GET", URL: "/api/list?lane=c%3A0&unread=0&tier=2&at=newest&i=INSTANCE", Status: 200},
	{Method: "GET", URL: "/api/list?lane=c%3Anone&unread=0&tier=1&at=newest&i=INSTANCE", Status: 200},
	{Method: "GET", URL: "/api/list?lane=all&unread=1&tier=2&at=first_unread&limit=2&i=INSTANCE", Status: 200},
	{Method: "GET", URL: "/api/list?lane=all&unread=0&tier=1&at=6&limit=3&i=INSTANCE", Status: 200},
	{Method: "GET", URL: "/api/list?lane=all&unread=0&tier=2&at=6&limit=2&i=INSTANCE", Status: 200}, // an anchor under the threshold
	{Method: "GET", URL: "/api/list?lane=all&unread=0&tier=1&before=9&limit=2&i=INSTANCE", Status: 200},
	{Method: "GET", URL: "/api/list?lane=all&unread=0&tier=1&after=0&limit=2&i=INSTANCE", Status: 200},
	{Method: "GET", URL: "/api/list?lane=all&unread=0&tier=0&at=newest&limit=3&i=INSTANCE", Status: 200},
	{Method: "GET", URL: "/api/list?lane=search&q=apple&unread=0&tier=2&at=newest&i=INSTANCE", Status: 200},
	{Method: "GET", URL: "/api/list?lane=saved&tier=1&i=INSTANCE", Status: 400},
	{Method: "GET", URL: "/api/list?lane=saved&tier=0&i=INSTANCE", Status: 400},
	{Method: "GET", URL: "/api/list?lane=all&unread=0&tier=4&at=newest&i=INSTANCE", Status: 400},
	{Method: "GET", URL: "/api/list?lane=all&unread=0&tier=x&at=newest&i=INSTANCE", Status: 400},
	{Method: "GET", URL: "/api/list?lane=search&q=apple&tier=01&at=newest&i=INSTANCE", Status: 400},
	{Method: "GET", URL: "/api/article/0?i=INSTANCE", Status: 200},
	{Method: "GET", URL: "/api/article/2?i=INSTANCE", Status: 200},
	{Method: "GET", URL: "/api/article/12?i=INSTANCE", Status: 200},
	{Method: "GET", URL: "/api/article/5?i=INSTANCE", Status: 410},
	{Method: "GET", URL: "/api/article/14?i=INSTANCE", Status: 404},
	{Method: "GET", URL: "/api/article/007?i=INSTANCE", Status: 400},
	{Method: "GET", URL: "/api/list?lane=all&at=newest", Status: 400},
	{Method: "GET", URL: "/api/list?lane=all&at=newest&i=wrong", Status: 412},
	{Method: "GET", URL: "/api/list?lane=all&at=007&i=INSTANCE", Status: 400},
	{Method: "GET", URL: "/api/list?lane=f%3A007&at=newest&i=INSTANCE", Status: 400},
	{Method: "GET", URL: "/api/list?lane=all&at=newest&before=3&i=INSTANCE", Status: 400},
	{Method: "GET", URL: "/api/list?lane=all&at=newest&limit=101&i=INSTANCE", Status: 400},
	{Method: "GET", URL: "/api/list?lane=all&at=newest&unread=2&i=INSTANCE", Status: 400},
	{Method: "POST", URL: "/api/read?i=wrong", Headers: map[string]string{"Content-Type": "text/plain"}, Body: "ids=1", Status: 412},
	{Method: "POST", URL: "/api/read?i=INSTANCE", Headers: map[string]string{"Content-Type": "text/plain"}, Body: `{"ids":[0],"read":true}`, Status: 415},
	{Method: "POST", URL: "/api/read?i=INSTANCE", Headers: map[string]string{"Content-Type": "application/json"}, Body: `{"ids":[0]}`, Status: 400},
	// D189: a lane mark under a threshold marks only what the lane
	// shows (0 here; 2 unscored and 6, 9 at tier 1 stay unread).
	{Method: "POST", URL: "/api/read/lane?i=INSTANCE", Headers: map[string]string{"Content-Type": "application/json"}, Body: `{"lane":"t:news","upto":9,"tier":2}`, Status: 200},
	{Method: "POST", URL: "/api/read/lane?i=INSTANCE", Headers: map[string]string{"Content-Type": "application/json"}, Body: `{"lane":"t:news","upto":9,"tier":4}`, Status: 400},
	{Method: "POST", URL: "/api/read?i=INSTANCE", Headers: map[string]string{"Content-Type": "application/json"}, Body: `{"ids":[0,2,4,99],"read":true}`, Status: 200},
	{Method: "POST", URL: "/api/read?i=INSTANCE", Headers: map[string]string{"Content-Type": "application/json"}, Body: `{"ids":[3,13],"read":true}`, Status: 200}, // D64: feed 0 counted though 3 does not flip
	{Method: "POST", URL: "/api/read?i=INSTANCE", Headers: map[string]string{"Content-Type": "application/json"}, Body: `{"ids":[],"read":false}`, Status: 200},
	{Method: "GET", URL: "/api/list?lane=c%3A1&unread=0&at=newest&i=INSTANCE", Status: 200},
	{Method: "GET", URL: "/api/list?lane=c%3A0&unread=0&at=oldest&limit=3&i=INSTANCE", Status: 200},
	{Method: "GET", URL: "/api/list?lane=c%3A0&unread=1&at=first_unread&i=INSTANCE", Status: 200},
	{Method: "GET", URL: "/api/list?lane=c%3Anone&unread=0&at=newest&i=INSTANCE", Status: 200},
	{Method: "GET", URL: "/api/list?lane=c%3A99&unread=0&at=newest&i=INSTANCE", Status: 200},
	{Method: "POST", URL: "/api/read/lane?i=INSTANCE", Headers: map[string]string{"Content-Type": "application/json"}, Body: `{"lane":"c:1","upto":11}`, Status: 200},
	{Method: "POST", URL: "/api/read/lane?i=INSTANCE", Headers: map[string]string{"Content-Type": "application/json"}, Body: `{"lane":"c:none","upto":13}`, Status: 200},
	{Method: "POST", URL: "/api/read/lane?i=INSTANCE", Headers: map[string]string{"Content-Type": "application/json"}, Body: `{"lane":"t:news","upto":9}`, Status: 200},
	{Method: "POST", URL: "/api/read/lane?i=INSTANCE", Headers: map[string]string{"Content-Type": "application/json"}, Body: `{"lane":"saved","upto":9}`, Status: 400},
	{Method: "POST", URL: "/api/read/lane?i=INSTANCE", Headers: map[string]string{"Content-Type": "application/json"}, Body: `{"lane":"w:nothing","upto":13}`, Status: 200},
	{Method: "POST", URL: "/api/saved?i=INSTANCE", Headers: map[string]string{"Content-Type": "application/json"}, Body: `{"id":6,"saved":true}`, Status: 200},
	{Method: "POST", URL: "/api/saved?i=INSTANCE", Headers: map[string]string{"Content-Type": "application/json"}, Body: `{"id":4,"saved":true}`, Status: 200},
	{Method: "POST", URL: "/api/saved?i=INSTANCE", Headers: map[string]string{"Content-Type": "application/json"}, Body: `{"id":5,"saved":true}`, Status: 404},
	{Method: "POST", URL: "/api/saved?i=INSTANCE", Headers: map[string]string{"Content-Type": "application/json"}, Body: `{"id":99,"saved":false}`, Status: 200},
	{Method: "GET", URL: "/api/state", Status: 200},
	{Method: "GET", URL: "/api/list?lane=all&unread=1&at=first_unread&i=INSTANCE", Status: 200},
	{Method: "GET", URL: "/api/list?lane=saved&i=INSTANCE", Status: 200},
	{Method: "GET", URL: "/api/list?lane=w%3Aapple&unread=0&after=0&limit=2&i=INSTANCE", Status: 200},
}

func TestAPIVectors(t *testing.T) {
	testGlobals(t, Globals{})
	st, err := openStore(ctx)
	if err != nil {
		t.Fatal(err)
	}
	inst := st.Instance()
	store := buildVectorStore(t, st)

	h := newMux()
	script := make([]vectorRequest, 0, len(vecScript))
	lastTag := "" // with the placeholder
	for _, r := range vecScript {
		got := r
		got.Headers = nil
		var body io.Reader
		if r.Body != "" {
			body = strings.NewReader(r.Body)
		}
		req := httptest.NewRequest(r.Method, strings.ReplaceAll(r.URL, vecInstance, inst), body)
		req.Host = "localhost"
		for k, v := range r.Headers {
			v = strings.ReplaceAll(v, "$ETAG", lastTag)
			if got.Headers == nil {
				got.Headers = map[string]string{}
			}
			got.Headers[k] = v
			req.Header.Set(k, strings.ReplaceAll(v, vecInstance, inst))
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != r.Status {
			t.Fatalf("%s %s: status %d, want %d: %s", r.Method, r.URL, rec.Code, r.Status, rec.Body.String())
		}
		if tag := rec.Header().Get("ETag"); tag != "" {
			got.ETag = strings.ReplaceAll(tag, inst, vecInstance)
			lastTag = got.ETag
		}
		mt, _, _ := mime.ParseMediaType(rec.Header().Get("Content-Type"))
		if raw := strings.TrimSpace(rec.Body.String()); mt == "application/json" && raw != "" {
			got.Response = jsontext.Value(strings.ReplaceAll(raw, inst, vecInstance))
		}
		script = append(script, got)
	}

	b, err := jsonx.MarshalIndent(apiVectors{
		Comment: "The API vectors (step-5 design 13.1, RDR-15): written by backend/api_vectors_test.go " +
			"(go test -run TestAPIVectors -update-api-vectors) from the real handlers, replayed by " +
			"frontend/src/js/testkit/fake-server.vectors.test.ts against the fake server. A search pages newest first (D88), so it is compared exactly like an ordered lane.",
		Store:  store,
		Script: script,
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	b = append(b, '\n')
	if *updateAPIVectors {
		if err := os.MkdirAll(filepath.Dir(apiVectorsFile), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(apiVectorsFile, b, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	disk, err := os.ReadFile(apiVectorsFile)
	if err != nil {
		t.Fatalf("%v (run: go test -run TestAPIVectors -update-api-vectors)", err)
	}
	if !bytes.Equal(disk, b) {
		t.Fatalf("%s is stale against the handlers or the fixed store: run `go test -run TestAPIVectors -update-api-vectors`, "+
			"then make the fake server (frontend/src/js/testkit/fake-server.ts) answer the new vectors", apiVectorsFile)
	}
}

// buildVectorStore builds the fixed store through the engine and returns its
// dump: the feeds and scalars as the engine stores them, and the articles from
// this test's own model — cross-checked against the engine's counters, so the
// dump never depends on the HTTP layer it is used to pin.
func buildVectorStore(t *testing.T, st *engine.Store) vectorStore {
	t.Helper()
	write := func(fn func(tx *engine.Tx) error) {
		t.Helper()
		if err := st.Write(ctx, fn); err != nil {
			t.Fatal(err)
		}
	}
	write(func(tx *engine.Tx) error {
		for k, f := range vecFeeds {
			id, err := tx.InsertFeed(ctx, f)
			if err != nil {
				return err
			}
			if id != k {
				return fmt.Errorf("feed %d got id %d", k, id)
			}
		}
		if _, err := tx.SetWatchRule(ctx, "apple", "title=/apple/i", vecS0); err != nil {
			return err
		}
		_, err := tx.SetWatchRule(ctx, "zebra", "title=/zebra/i", vecS0+1)
		return err
	})

	apple := regexp.MustCompile(`(?i)apple`)
	var arts []vectorArticle
	id := int64(0)
	for k, b := range vecBatches {
		gz := gzip.NewWriter(io.Discard)
		preps := make([]*engine.Prepared, 0, len(b.arts))
		for _, a := range b.arts {
			ad := engine.ArticleData{FeedID: a.feed, FetchedAt: b.stamp, Published: a.published, Title: a.title, Content: a.content,
				DigestWindow: vecWindows[id]}
			p, err := engine.Prepare(ad, gz)
			if err != nil {
				t.Fatal(err)
			}
			if a.tier != nil {
				p.Tier = new(int(*a.tier))
			}
			preps = append(preps, p)
			w := a.published
			if w == 0 {
				w = b.stamp
			}
			hits := []string{}
			if apple.MatchString(a.title) {
				hits = append(hits, "apple")
			}
			arts = append(arts, vectorArticle{ID: id, F: a.feed, W: w, T: a.title, Tier: a.tier, Hits: hits, Body: ad})
			id++
		}
		want := make([]int64, 0, len(b.arts))
		for n := id - int64(len(b.arts)); n < id; n++ {
			want = append(want, n)
		}
		write(func(tx *engine.Tx) error {
			res, err := tx.Append(ctx, b.stamp, preps, nil)
			if err == nil && !slices.Equal(res.IDs, want) {
				err = fmt.Errorf("batch %d got ids %v, want %v (D42: the first id is 0)", k, res.IDs, want)
			}
			return err
		})
		if k == 1 { // Delta goes: its ids become gaps that answer 410
			write(func(tx *engine.Tx) error {
				_, err := tx.DeleteFeedBatch(ctx, 3, engine.ExpireBudget)
				return err
			})
			arts = slices.DeleteFunc(arts, func(a vectorArticle) bool { return a.F == 3 })
		}
	}
	write(func(tx *engine.Tx) error {
		_, err := tx.MarkRead(ctx, []int64{3, 7, 12}, true)
		return err
	})
	for _, s := range []struct {
		id    int64
		saved bool
	}{{4, true}, {0, true}, {9, true}, {0, false}} {
		write(func(tx *engine.Tx) error {
			_, _, err := tx.SetSaved(ctx, s.id, s.saved)
			return err
		})
	}
	seq := map[int64]int64{4: 1, 9: 3} // the save sequence the engine assigns (max + 1)
	for k := range arts {
		a := &arts[k]
		a.Read = a.ID == 3 || a.ID == 7 || a.ID == 12
		if n, ok := seq[a.ID]; ok {
			a.Saved = &n
		}
	}

	// The tree: offers (0) with shoes (1, fixed tier must) under it; articles
	// 0 and 11 sit in shoes (so also in offers), 6 and 9 in offers alone, 2
	// and 13 in "No category". Every other article was never sorted. Feed 3's
	// articles are gone. A sort writes the highest fixed tier of the
	// branches it names (verdictTier, D189), so only articles
	// already at must go into shoes: 6 and 9 stay at tier 1, the witnesses
	// of a member under the threshold (the at=6 anchor, the tiered lane
	// mark), and 11 is the unread member the c:1 lane mark flips. The guard
	// below holds every article's tier to the fixture's.
	cats := map[string]vectorCategory{"0": {Name: "offers", Parent: -1}, "1": {Name: "shoes", Parent: 0, Tier: new(int64(engine.TierMust))}}
	var tv int64
	write(func(tx *engine.Tx) error {
		offers, err := tx.AddCategory(ctx, engine.NewCategory{Parent: engine.TopLevel, Name: "offers"})
		if err != nil {
			return err
		}
		if _, err := tx.AddCategory(ctx, engine.NewCategory{Parent: offers, Name: "shoes", Tier: new(engine.TierMust)}); err != nil {
			return err
		}
		tv, err = tx.CategoryTreeVersion(ctx)
		return err
	})
	write(func(tx *engine.Tx) error {
		_, _, err := tx.ApplySorts(ctx, tv, []engine.SortVerdict{
			{ID: 0, Categories: []int64{1}}, {ID: 6, Categories: []int64{0}}, {ID: 9, Categories: []int64{0}}, {ID: 11, Categories: []int64{1}},
			{ID: 2}, {ID: 13},
		})
		return err
	})
	catsOf := map[int64][]int64{0: {0, 1}, 6: {0}, 9: {0}, 11: {0, 1}, 2: {-1}, 13: {-1}}
	for k := range arts {
		arts[k].Cats = catsOf[arts[k].ID]
	}
	// The dump's tiers are the fixture's, and the fake reads them: each must
	// be what the store holds after the sorts, or the fake and the recorded
	// cards would disagree and a case the fixture names could be lost.
	var page engine.Page
	if err := st.Read(ctx, func(tx *engine.Tx) (err error) {
		page, err = tx.ListPage(ctx, engine.PageQuery{Lane: engine.Lane{Kind: engine.LaneAll}, Limit: engine.MaxPageLimit,
			Cursor: engine.Cursor{Kind: engine.CursorBefore, ID: engine.MaxCursorID}})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	stored := map[int64]*int{}
	for _, c := range page.Cards {
		stored[c.ID] = c.Tier
	}
	for _, a := range arts {
		got, ok := stored[a.ID]
		if !ok || !sameTier(a.Tier, got) {
			t.Fatalf("article %d: the store holds tier %s (live %v), the fixture says %s: a sort's fixed tier moved it (verdictTier)", a.ID, tierText(got), ok, tierText(a.Tier))
		}
	}

	out := vectorStore{Instance: vecInstance, Feeds: map[string]vectorFeed{}, Watch: map[string]vectorRule{}, Categories: cats, Articles: arts}
	if err := st.Read(ctx, func(tx *engine.Tx) error {
		s, err := tx.Settings(ctx)
		if err != nil {
			return err
		}
		out.Gen, out.RGen, out.FetchedAt = s.Gen, s.RGen, s.FetchedAt
		if out.LastID, err = tx.LastID(ctx); err != nil {
			return err
		}
		feeds, err := tx.Feeds(ctx)
		if err != nil {
			return err
		}
		for _, f := range feeds {
			total, unread := 0, 0
			for _, a := range arts {
				if a.F == f.ID {
					total++
					if !a.Read {
						unread++
					}
				}
			}
			if total != f.Total || unread != f.Unread {
				return fmt.Errorf("feed %d: the model says %d/%d, the engine %d/%d", f.ID, total, unread, f.Total, f.Unread)
			}
			out.Feeds[fmt.Sprint(f.ID)] = vectorFeed{
				Title: f.Title, URL: f.URL, Tag: f.Tag, NoTitle: f.NoTitle, ExpireDays: f.ExpireDays,
				Watermark: f.Watermark, FetchError: f.FetchError, LastOK: f.LastOK, FailStreak: f.FailStreak,
				LastNew: f.LastNew, ContentBytes: f.ContentBytes, AssetBytes: f.AssetBytes,
			}
		}
		live, err := tx.Categories(ctx)
		if err != nil {
			return err
		}
		for _, c := range live {
			total, unread := int64(0), int64(0)
			for _, a := range arts {
				if slices.Contains(a.Cats, c.ID) {
					total++
					if !a.Read {
						unread++
					}
				}
			}
			want := cats[fmt.Sprint(c.ID)]
			if total != c.Total || unread != c.Unread || want.Name != c.Name || !sameTier(want.Tier, c.Tier) {
				return fmt.Errorf("category %d: the model says %d/%d, the engine %d/%d", c.ID, total, unread, c.Total, c.Unread)
			}
		}
		rules, err := tx.WatchRules(ctx)
		if err != nil {
			return err
		}
		for _, r := range rules {
			var total, unread int64
			for _, a := range arts {
				if slices.Contains(a.Hits, r.Name) {
					total++
					if !a.Read {
						unread++
					}
				}
			}
			if total != r.Total || unread != r.Unread {
				return fmt.Errorf("rule %s: the model says %d/%d, the engine %d/%d", r.Name, total, unread, r.Total, r.Unread)
			}
			out.Watch[r.Name] = vectorRule{Since: r.Since}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if out.LastID != 13 {
		t.Fatalf("last_id = %d, want 13", out.LastID)
	}
	return out
}

// tierText is a tier for a message: its value, or null when unscored.
func tierText[T int | int64](p *T) string {
	if p == nil {
		return "null"
	}
	return fmt.Sprint(*p)
}

// sameTier reports whether the dump's tier is the engine's (D189).
func sameTier(dump *int64, engine *int) bool {
	if dump == nil || engine == nil {
		return dump == nil && engine == nil
	}
	return *dump == int64(*engine)
}

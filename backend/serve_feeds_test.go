package main

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"drr/internal/jsonx"
)

func TestCreateFeed(t *testing.T) {
	setupTestDB(t)
	stubPassthroughResolve(t)
	body := `{"title":"New","url":"https://n.example/feed","tag":"news"}`
	rec := doReq(t, newMux(), "POST", "/api/feeds", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (%s)", rec.Code, rec.Body)
	}
	var got feedListView
	if err := jsonx.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.ID != 0 || got.Title != "New" || got.Tag != "news" {
		t.Fatalf("got %+v", got)
	}

	// Round-trip: it is now listed in the overview.
	ov := doReq(t, newMux(), "GET", "/api/overview", "")
	if !strings.Contains(ov.Body.String(), "https://n.example/feed") {
		t.Fatalf("created feed not listed in overview: %s", ov.Body)
	}
}

func TestCreateFeedBadRecipe(t *testing.T) {
	setupTestDB(t)
	stubPassthroughResolve(t)
	body := `{"title":"X","url":"https://x.example/feed","recipe":"nope"}`
	rec := doReq(t, newMux(), "POST", "/api/feeds", body)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}

func TestCreateFeedLockContention(t *testing.T) {
	setupTestDB(t)
	stubPassthroughResolve(t)
	// Hold the store the way another drr process would.
	holdStoreLock(t)
	body := `{"title":"X","url":"https://x.example/feed"}`
	rec := doReq(t, newMux(), "POST", "/api/feeds", body)
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409 (%s)", rec.Code, rec.Body)
	}
}

// TestCreateFeedProbesOutsideLock guards that subscribe-time discovery runs
// BEFORE the store lock is taken (like handleImport), so a slow feed URL can't
// hold the write lock for the probe's duration and 409 the fetch loop / other
// GUI mutations. The resolve seam records whether the lock is held at probe
// time.
func TestCreateFeedProbesOutsideLock(t *testing.T) {
	setupTestDB(t)
	var lockedDuringProbe bool
	stubResolve(t, func(_ context.Context, u string) (string, error) {
		lockedDuringProbe = storeLockHeld(t)
		return u, nil
	})

	body := `{"title":"X","url":"https://x.example/feed"}`
	rec := doReq(t, newMux(), "POST", "/api/feeds", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (%s)", rec.Code, rec.Body)
	}
	if lockedDuringProbe {
		t.Fatal("resolveFeedURL ran while the store was write-locked; the network probe must run outside the write scope")
	}
}

func TestUpdateFeedPreservesStateOnSameURL(t *testing.T) {
	db, _ := setupTestDB(t)
	stubPassthroughResolve(t)
	seedFeed(t, db, &Feed{Title: "Old", URL: "https://u.example/feed", FailStreak: 3, FetchError: "x"})

	body := `{"title":"Renamed","url":"https://u.example/feed","tag":"news"}`
	rec := doReq(t, newMux(), "PUT", "/api/feeds/0", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d (%s)", rec.Code, rec.Body)
	}
	// Same URL ⇒ fetch state preserved.
	err := withDB(false, func(_ context.Context, d *DB) error {
		ch, e := d.FeedByID(ctx, 0)
		if e != nil {
			return e
		}
		if ch.Title != "Renamed" || ch.Tag != "news" {
			t.Fatalf("not updated: %+v", ch)
		}
		if ch.FailStreak != 3 || ch.FetchError != "x" {
			t.Fatalf("fetch state should be preserved: %+v", ch)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestUpdateFeedResetsStateOnNewURL(t *testing.T) {
	db, _ := setupTestDB(t)
	stubPassthroughResolve(t)
	seedFeed(t, db, &Feed{Title: "Old", URL: "https://u.example/feed", FailStreak: 3, FetchError: "x"})

	body := `{"title":"Old","url":"https://v.example/feed"}`
	rec := doReq(t, newMux(), "PUT", "/api/feeds/0", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d (%s)", rec.Code, rec.Body)
	}
	err := withDB(false, func(_ context.Context, d *DB) error {
		ch, e := d.FeedByID(ctx, 0)
		if e != nil {
			return e
		}
		if ch.URL != "https://v.example/feed" || ch.FailStreak != 0 || ch.FetchError != "" {
			t.Fatalf("new URL should reset state: %+v", ch)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestDeleteFeed(t *testing.T) {
	db, _ := setupTestDB(t)
	seedFeed(t, db, &Feed{Title: "Doomed", URL: "https://d.example/feed"})

	rec := doReq(t, newMux(), "DELETE", "/api/feeds/0", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d (%s)", rec.Code, rec.Body)
	}
	if got := strings.TrimSpace(rec.Body.String()); got != `{"status":"deleted"}` {
		t.Errorf("body = %s, want {\"status\":\"deleted\"}", got)
	}
	// Verify deletion via direct DB read (GET /api/feeds/{id} was removed).
	err := withDB(false, func(_ context.Context, d *DB) error {
		_, e := d.FeedByID(ctx, 0)
		if e == nil {
			t.Fatalf("feed 0 still exists after delete")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// A busy store between two sessions of a deletion is a 409 and leaves the
// feed with its remaining articles (the next delete finishes it).
func TestDeleteFeedBusyMidLoop(t *testing.T) {
	db, _ := setupTestDB(t)
	f := &Feed{Title: "Doomed", URL: "https://d.example/feed"}
	seedFeed(t, db, f)
	putArticles(t, &Item{Feed: f, Title: "a", Content: "c"}, &Item{Feed: f, Title: "b", Content: "c"},
		&Item{Feed: f, Title: "c", Content: "c"})
	held := false
	withFeedBatches(t, 1, func() {
		if !held {
			held = true
			holdStoreLock(t)
		}
	})
	rec := doReq(t, newMux(), "DELETE", "/api/feeds/0", "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409 (%s)", rec.Code, rec.Body)
	}
	if !held {
		t.Fatal("the seam never ran: the deletion finished in one session")
	}
	if n := feedTotal(t, 0); n != 2 {
		t.Errorf("feed 0 holds %d articles after the busy session, want 2", n)
	}
}

func TestDeleteFeedNotFound(t *testing.T) {
	setupTestDB(t)
	rec := doReq(t, newMux(), "DELETE", "/api/feeds/42", "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
}

// PUT to a nonexistent feed id 404s via FeedByID (the update-side mirror of
// DELETE's not-found; only DELETE's 404 was previously covered).
func TestUpdateFeedNotFound(t *testing.T) {
	setupTestDB(t)
	stubPassthroughResolve(t)
	rec := doReq(t, newMux(), "PUT", "/api/feeds/999",
		`{"title":"X","url":"https://x.example/feed"}`)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 (%s)", rec.Code, rec.Body)
	}
}

// A non-numeric {id} path param is a 400 from pathID (strconv.Atoi), before any
// store access — DELETE and PUT share the same pathID guard.
func TestPathIDNonNumeric(t *testing.T) {
	setupTestDB(t)
	rec := doReq(t, newMux(), "DELETE", "/api/feeds/abc", "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (%s)", rec.Code, rec.Body)
	}
}

// saveFeed rejects a titleless create: the probe resolves the URL, then the
// locked write fails with "title required" (400). The offline field checks pass,
// so this exercises saveFeed's own guard, not validateFeedFields.
func TestCreateFeedRequiresTitle(t *testing.T) {
	setupTestDB(t)
	stubPassthroughResolve(t)
	rec := doReq(t, newMux(), "POST", "/api/feeds", `{"url":"https://x.example/feed"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (%s)", rec.Code, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), "title required") {
		t.Errorf("body = %s, want a 'title required' message", rec.Body)
	}
}

// The GUI's PUT is a full replace, so a body without a title asks to blank it:
// saveFeed's guard refuses that too (400), and the stored title stays.
func TestUpdateFeedRequiresTitle(t *testing.T) {
	db, _ := setupTestDB(t)
	stubPassthroughResolve(t)
	seedFeed(t, db, &Feed{Title: "Keep", URL: "https://x.example/feed"})
	rec := doReq(t, newMux(), "PUT", "/api/feeds/0", `{"url":"https://x.example/feed"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (%s)", rec.Code, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), "title required") {
		t.Errorf("body = %s, want a 'title required' message", rec.Body)
	}
	if got := reopenDB(t).Feeds()[0].Title; got != "Keep" {
		t.Errorf("Title = %q, want %q (should not have committed)", got, "Keep")
	}
}

// applyFeedsHandler 400s when the body is neither a JSON object nor array
// (parseApplyInput rejects a bare scalar before any DB scope is opened).
func TestApplyFeedsRejectsNonObjectOrArray(t *testing.T) {
	setupTestDB(t)
	rec := doReq(t, newMux(), "POST", "/api/feeds/apply", `42`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (%s)", rec.Code, rec.Body)
	}
}

func TestApplyFeedsArray(t *testing.T) {
	setupTestDB(t)
	body := `[{"title":"One","url":"https://1.example/feed"},{"title":"Two","url":"https://2.example/feed","tag":"news"}]`
	rec := doReq(t, newMux(), "POST", "/api/feeds/apply", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d (%s)", rec.Code, rec.Body)
	}
	ov := doReq(t, newMux(), "GET", "/api/overview", "")
	var got overviewView
	jsonx.Unmarshal(ov.Body.Bytes(), &got)
	if len(got.Feeds) != 2 {
		t.Fatalf("len = %d, want 2", len(got.Feeds))
	}
}

func TestApplyFeedsAtomicOnBadElement(t *testing.T) {
	setupTestDB(t)
	// Second element has no url ⇒ whole batch rejected, nothing persisted.
	body := `[{"title":"Good","url":"https://g.example/feed"},{"title":"Bad"}]`
	rec := doReq(t, newMux(), "POST", "/api/feeds/apply", body)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
	ov := doReq(t, newMux(), "GET", "/api/overview", "")
	var got overviewView
	jsonx.Unmarshal(ov.Body.Bytes(), &got)
	if len(got.Feeds) != 0 {
		t.Fatalf("batch should be atomic; got %d feeds", len(got.Feeds))
	}
}

// A GUI feed save carries the titleless flag (the edit modal checkbox), so a
// PUT sets and clears it with full-replace semantics like `feed apply`.
func TestServeFeedSaveRoundTripsNoTitle(t *testing.T) {
	db, _ := setupTestDB(t)
	seedFeed(t, db, &Feed{Title: "Chan", URL: "https://t.example.com/feed"})

	// Read the persisted state (not the in-memory db which predates the handler).
	readNoTitle := func() bool {
		t.Helper()
		var noTitle bool
		err := withDB(false, func(_ context.Context, d *DB) error {
			ch, e := d.FeedByID(ctx, 0)
			if e != nil {
				return e
			}
			noTitle = ch.NoTitle
			return nil
		})
		if err != nil {
			t.Fatalf("FeedByID: %v", err)
		}
		return noTitle
	}

	rec := doReq(t, newMux(), "PUT", "/api/feeds/0",
		`{"title":"Chan","url":"https://t.example.com/feed","no_title":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT status = %d, body %s", rec.Code, rec.Body.String())
	}
	if !readNoTitle() {
		t.Errorf("NoTitle = false after PUT with no_title:true, want true")
	}

	// Unchecked box ⇒ the body carries no_title:false, clearing the flag.
	rec = doReq(t, newMux(), "PUT", "/api/feeds/0",
		`{"title":"Chan","url":"https://t.example.com/feed","no_title":false}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT status = %d, body %s", rec.Code, rec.Body.String())
	}
	if readNoTitle() {
		t.Errorf("NoTitle = true after PUT with no_title:false, want false")
	}
}

// The GUI save body is full-replace, so the feed-level {ingest, pipe}
// overrides must round-trip through PUT: set → echoed + stored, omitted →
// cleared.
func TestServeFeedSaveRoundTripsIngestPipe(t *testing.T) {
	db, _ := setupTestDB(t)
	stubPassthroughResolve(t)
	seedFeed(t, db, &Feed{Title: "Chan", URL: "https://t.example.com/feed"})
	// Over HTTP a feed may only name a stored command (D114): the CLI's path stores it first.
	storeCommands(t, "held", "my-fetcher")

	rec := doReq(t, newMux(), "PUT", "/api/feeds/0",
		`{"title":"Chan","url":"https://t.example.com/feed","ingest":"my-fetcher","pipe":["#readability","#default"]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT status = %d, body %s", rec.Code, rec.Body.String())
	}
	var got feedListView
	if err := jsonx.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.Ingest != "my-fetcher" || len(got.Pipe) != 2 {
		t.Fatalf("echo ingest=%q pipe=%v, want my-fetcher/[#readability #default]", got.Ingest, got.Pipe)
	}
	err := withDB(false, func(_ context.Context, d *DB) error {
		ch, e := d.FeedByID(ctx, 0)
		if e != nil {
			return e
		}
		if ch.Ingest != "my-fetcher" || len(ch.Pipe) != 2 {
			t.Fatalf("stored ingest=%q pipe=%v", ch.Ingest, ch.Pipe)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// Full replace: a body without the fields clears both overrides.
	rec = doReq(t, newMux(), "PUT", "/api/feeds/0",
		`{"title":"Chan","url":"https://t.example.com/feed"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT status = %d, body %s", rec.Code, rec.Body.String())
	}
	err = withDB(false, func(_ context.Context, d *DB) error {
		ch, e := d.FeedByID(ctx, 0)
		if e != nil {
			return e
		}
		if ch.Ingest != "" || ch.Pipe != nil {
			t.Fatalf("overrides not cleared: ingest=%q pipe=%v", ch.Ingest, ch.Pipe)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// A feed-level pipe with a typo'd built-in is rejected by the same validation
// as a recipe pipe (400, nothing stored).
func TestServeFeedSaveRejectsBadPipeToken(t *testing.T) {
	setupTestDB(t)
	stubPassthroughResolve(t)
	body := `{"title":"X","url":"https://x.example/feed","pipe":["#sanitise"]}`
	rec := doReq(t, newMux(), "POST", "/api/feeds", body)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (%s)", rec.Code, rec.Body)
	}
}

func TestServeFeedExpireDaysRoundTrip(t *testing.T) {
	db, _ := setupTestDB(t)
	stubPassthroughResolve(t)
	seedFeed(t, db, &Feed{Title: "Old", URL: "https://u.example/feed"})

	// expire_days is writable; content_bytes is server-owned (like error) — a
	// client echoing a value back must not overwrite the counter.
	body := `{"title":"Old","url":"https://u.example/feed","expire_days":30,"content_bytes":99}`
	rec := doReq(t, newMux(), "PUT", "/api/feeds/0", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d (%s)", rec.Code, rec.Body)
	}
	var got feedListView
	if err := jsonx.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.ExpireDays != 30 || got.ContentBytes != 0 {
		t.Fatalf("echo expire_days=%d content_bytes=%d, want 30/0", got.ExpireDays, got.ContentBytes)
	}
	ch := reopenDB(t).Feeds()[0]
	if ch.ExpireDays != 30 || ch.ContentBytes != 0 {
		t.Fatalf("stored ExpireDays=%d ContentBytes=%d, want 30/0", ch.ExpireDays, ch.ContentBytes)
	}
}

func TestServeFeedSaveOmittedExpireDaysZeroes(t *testing.T) {
	db, _ := setupTestDB(t)
	stubPassthroughResolve(t)
	seedFeed(t, db, &Feed{Title: "Old", URL: "https://u.example/feed", ExpireDays: 30})

	// Full-replace semantics: a body omitting expire_days clears it — the
	// reason the webui modal must always send the field.
	body := `{"title":"Old","url":"https://u.example/feed"}`
	rec := doReq(t, newMux(), "PUT", "/api/feeds/0", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d (%s)", rec.Code, rec.Body)
	}
	err := withDB(false, func(_ context.Context, d *DB) error {
		ch, e := d.FeedByID(ctx, 0)
		if e != nil {
			return e
		}
		if ch.ExpireDays != 0 {
			t.Fatalf("ExpireDays = %d, want 0 (full replace)", ch.ExpireDays)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// listViewOf (the serve GUI projection) carries the titleless flag so the edit
// modal can seed its checkbox from the overview snapshot. (Moved here from
// cmd_feeds_test.go — it tests serve_feeds.go's listViewOf.)
func TestFeedListViewEmitsNoTitle(t *testing.T) {
	v := listViewOf(&Feed{Title: "T", URL: "https://x/feed", NoTitle: true})
	if !v.NoTitle {
		t.Errorf("listViewOf NoTitle = false, want true (serve GUI must round-trip the flag)")
	}
}

// The GUI projection must carry the per-feed seen-pool config so the edit
// modal can seed its inputs from the overview snapshot — without it the webui
// can't display the dedup settings and its full-replace save silently wipes them.
func TestFeedListViewEmitsDedup(t *testing.T) {
	v := listViewOf(&Feed{Title: "T", URL: "https://x/feed", DedupDays: -1, DedupTitle: true})
	if v.DedupDays != -1 || !v.DedupTitle {
		t.Errorf("listViewOf dedup = %d/%v, want -1/true (serve GUI must round-trip the pool config)", v.DedupDays, v.DedupTitle)
	}
}

// The dedup pool overrides round-trip through the API, and a full-replace body
// that omits them resets both — the reason the webui modal must always send
// them (mirrors TestServeFeedSaveRoundTripsIngestPipe / …OmittedExpireDaysZeroes).
func TestServeFeedSaveRoundTripsDedup(t *testing.T) {
	db, _ := setupTestDB(t)
	stubPassthroughResolve(t)
	seedFeed(t, db, &Feed{Title: "Chan", URL: "https://t.example.com/feed"})

	rec := doReq(t, newMux(), "PUT", "/api/feeds/0",
		`{"title":"Chan","url":"https://t.example.com/feed","dedup_days":-1,"dedup_title":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT status = %d, body %s", rec.Code, rec.Body.String())
	}
	var got feedListView
	if err := jsonx.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.DedupDays != -1 || !got.DedupTitle {
		t.Fatalf("echo dedup_days=%d dedup_title=%v, want -1/true", got.DedupDays, got.DedupTitle)
	}
	if err := withDB(false, func(_ context.Context, d *DB) error {
		ch, e := d.FeedByID(ctx, 0)
		if e != nil {
			return e
		}
		if ch.DedupDays != -1 || !ch.DedupTitle {
			t.Fatalf("stored dedup_days=%d dedup_title=%v", ch.DedupDays, ch.DedupTitle)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Full replace: a body without the fields resets both to defaults.
	rec = doReq(t, newMux(), "PUT", "/api/feeds/0",
		`{"title":"Chan","url":"https://t.example.com/feed"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT status = %d, body %s", rec.Code, rec.Body.String())
	}
	if err := withDB(false, func(_ context.Context, d *DB) error {
		ch, e := d.FeedByID(ctx, 0)
		if e != nil {
			return e
		}
		if ch.DedupDays != 0 || ch.DedupTitle {
			t.Fatalf("dedup not reset: dedup_days=%d dedup_title=%v", ch.DedupDays, ch.DedupTitle)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// A dedup_days below the -1 disable sentinel is rejected offline (400) before
// the URL probe, like a bad pipe token.
func TestServeFeedSaveRejectsBadDedupDays(t *testing.T) {
	setupTestDB(t)
	stubPassthroughResolve(t)
	body := `{"title":"X","url":"https://x.example/feed","dedup_days":-2}`
	rec := doReq(t, newMux(), "POST", "/api/feeds", body)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (%s)", rec.Code, rec.Body)
	}
}

// The secret-scope grant round-trips through the API — projection, echo, and
// store — and a full-replace body that omits it clears it: the reason the webui
// modal must always send the field (mirrors TestServeFeedSaveRoundTripsDedup).
func TestServeFeedSaveRoundTripsSecrets(t *testing.T) {
	db, _ := setupTestDB(t)
	stubPassthroughResolve(t)
	seedFeed(t, db, &Feed{Title: "Chan", URL: "https://t.example.com/feed"})

	rec := doReq(t, newMux(), "PUT", "/api/feeds/0",
		`{"title":"Chan","url":"https://t.example.com/feed","secrets":["telegram","github"]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT status = %d, body %s", rec.Code, rec.Body.String())
	}
	var got feedListView
	if err := jsonx.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !slices.Equal(got.Secrets, []string{"telegram", "github"}) {
		t.Fatalf("echo secrets=%v, want [telegram github]", got.Secrets)
	}
	if err := withDB(false, func(_ context.Context, d *DB) error {
		ch, e := d.FeedByID(ctx, 0)
		if e != nil {
			return e
		}
		if !slices.Equal(ch.Secrets, []string{"telegram", "github"}) {
			t.Fatalf("stored secrets=%v", ch.Secrets)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Full replace: a body without the field clears the grant.
	rec = doReq(t, newMux(), "PUT", "/api/feeds/0",
		`{"title":"Chan","url":"https://t.example.com/feed"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT status = %d, body %s", rec.Code, rec.Body.String())
	}
	if err := withDB(false, func(_ context.Context, d *DB) error {
		ch, e := d.FeedByID(ctx, 0)
		if e != nil {
			return e
		}
		if ch.Secrets != nil {
			t.Fatalf("secrets not cleared: %v", ch.Secrets)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// A grant entry carrying '.' can never match a drr.yaml scope (parseSecrets
// forbids '.' there) — rejected offline (400), like a bad pipe token.
func TestServeFeedSaveRejectsDottedSecretScope(t *testing.T) {
	setupTestDB(t)
	stubPassthroughResolve(t)
	body := `{"title":"X","url":"https://x.example/feed","secrets":["a.b"]}`
	rec := doReq(t, newMux(), "POST", "/api/feeds", body)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (%s)", rec.Code, rec.Body)
	}
}

// D135: the admin API stores check_minutes and refuses one past the
// ceiling with a 400, writing nothing.
func TestServeFeedSaveCheckMinutes(t *testing.T) {
	db, _ := setupTestDB(t)
	stubPassthroughResolve(t)
	seedFeed(t, db, &Feed{Title: "Chan", URL: "https://t.example.com/feed"})
	stored := func() int {
		t.Helper()
		var n int
		if err := withDB(false, func(_ context.Context, d *DB) error {
			ch, e := d.FeedByID(ctx, 0)
			if e == nil {
				n = ch.CheckMinutes
			}
			return e
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	rec := doReq(t, newMux(), "PUT", "/api/feeds/0",
		`{"title":"Chan","url":"https://t.example.com/feed","check_minutes":1441}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "check minutes must be <= 1440") {
		t.Fatalf("PUT 1441 = %d %s, want 400 with the ceiling error", rec.Code, rec.Body.String())
	}
	if got := stored(); got != 0 {
		t.Fatalf("a refused save stored check_minutes = %d", got)
	}
	rec = doReq(t, newMux(), "PUT", "/api/feeds/0",
		`{"title":"Chan","url":"https://t.example.com/feed","check_minutes":60}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT 60 = %d %s", rec.Code, rec.Body.String())
	}
	if got := stored(); got != 60 {
		t.Errorf("stored check_minutes = %d, want 60", got)
	}
}

// D156: the admin API round-trips summarize; a body without it resets it.
func TestServeFeedSaveSummarize(t *testing.T) {
	db, _ := setupTestDB(t)
	stubPassthroughResolve(t)
	seedFeed(t, db, &Feed{Title: "Chan", URL: "https://t.example.com/feed"})
	rec := doReq(t, newMux(), "PUT", "/api/feeds/0",
		`{"title":"Chan","url":"https://t.example.com/feed","summarize":true}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"summarize":true`) {
		t.Fatalf("PUT summarize = %d %s", rec.Code, rec.Body)
	}
	rec = doReq(t, newMux(), "PUT", "/api/feeds/0", `{"title":"Chan","url":"https://t.example.com/feed"}`)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "summarize") {
		t.Errorf("a body without summarize must reset it: %d %s", rec.Code, rec.Body)
	}
}

// A title of only spaces is no title either (D218 B6).
func TestCreateFeedRefusesBlankTitle(t *testing.T) {
	setupTestDB(t)
	stubPassthroughResolve(t)
	rec := doReq(t, newMux(), "POST", "/api/feeds", `{"title":"  ","url":"https://x.example/feed"}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "title required") {
		t.Fatalf("status = %d, body = %s, want 400 with 'title required'", rec.Code, rec.Body)
	}
}

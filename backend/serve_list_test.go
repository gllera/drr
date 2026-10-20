package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"drr/engine"
)

// fixtureStamp is the reader fixture's first batch stamp.
const fixtureStamp = int64(1_700_000_000)

// seedReaderFixture seeds the reader routes' store: feeds "News" (tag news),
// "Notes" (tag news, titleless) and "Misc" (untagged, no articles); the watch
// rule "apple" (title=/apple/i), set before any article; twelve articles in
// one batch — even ids News's, odd ids Notes's; titles "Apple pie" (0),
// "Morning news" (2), "Apple tart" (4), "Evening news" (6), "Concert de la
// ciudad" (8) and "Apple harvest" (10) — of which 2 and 6 are read and 4 then
// 1 are ★ Saved; then article 12 of a fourth feed, deleted with its feed, so
// last_id is 12 and id 12 is gone.
func seedReaderFixture(t *testing.T) (news, notes, misc *Feed) {
	t.Helper()
	db, _ := setupTestDB(t)
	news = &Feed{Title: "News", URL: "https://news.example/feed", Tag: "news"}
	notes = &Feed{Title: "Notes", URL: "https://notes.example/feed", Tag: "news", NoTitle: true}
	misc = &Feed{Title: "Misc", URL: "https://misc.example/feed"}
	gone := &Feed{Title: "Gone", URL: "https://gone.example/feed", Tag: "old"}
	for _, f := range []*Feed{news, notes, misc, gone} {
		seedFeed(t, db, f)
	}
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		return setWatchRule(ctx, db, "apple", "title=/apple/i")
	}); err != nil {
		t.Fatalf("watch rule: %v", err)
	}
	titles := []string{"Apple pie", "Morning news", "Apple tart", "Evening news", "Concert de la ciudad", "Apple harvest"}
	var items []*Item
	for id := range 12 {
		if id%2 == 0 {
			items = append(items, &Item{Feed: news, Title: titles[id/2], Content: "<p>news</p>", Link: "https://news.example/a"})
		} else {
			items = append(items, &Item{Feed: notes, Content: "<p>a note</p>"})
		}
	}
	putArticlesAt(t, fixtureStamp, items...)
	putArticlesAt(t, fixtureStamp+60, &Item{Feed: gone, Title: "Old apple", Content: "<p>old</p>"})
	if err := db.RemoveFeed(ctx, gone.id); err != nil {
		t.Fatalf("remove feed: %v", err)
	}
	st, err := openStore(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Write(ctx, func(tx *engine.Tx) error {
		if _, err := tx.MarkRead(ctx, []int64{2, 6}, true); err != nil {
			return err
		}
		for _, id := range []int64{4, 1} {
			if _, _, err := tx.SetSaved(ctx, id, true); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("marks: %v", err)
	}
	return news, notes, misc
}

// D57's grammar: every malformed request is a 400 naming what is wrong; set
// lanes ignore the cursor parameters unparsed; an ordered lane ignores q and
// scope. Every answer of the route is no-store (D59).
func TestListGrammar(t *testing.T) {
	seedReaderFixture(t)
	h := newMux()
	long := strings.Repeat("a", maxQueryBytes+1)
	for _, c := range []struct {
		query string
		want  int
		body  string
	}{
		{"at=newest", http.StatusBadRequest, "missing lane"},
		{"lane=&at=newest", http.StatusBadRequest, "invalid lane token"},
		{"lane=ALL&at=newest", http.StatusBadRequest, "invalid lane token"},
		{"lane=f:007&at=newest", http.StatusBadRequest, "invalid lane token"},
		{"lane=f:-1&at=newest", http.StatusBadRequest, "invalid lane token"},
		{"lane=all&lane=f:0&at=newest", http.StatusBadRequest, "parameter lane given 2 times"},
		{"lane=all", http.StatusBadRequest, "exactly one of at, before and after, not 0"},
		{"lane=all&at=newest&before=3", http.StatusBadRequest, "exactly one of at, before and after, not 2"},
		{"lane=all&at=newest&at=oldest", http.StatusBadRequest, "parameter at given 2 times"},
		{"lane=all&at=007", http.StatusBadRequest, `at: invalid id "007"`},
		{"lane=all&at=-1", http.StatusBadRequest, `at: invalid id "-1"`},
		{"lane=all&at=", http.StatusBadRequest, `at: invalid id ""`},
		{"lane=all&at=9007199254740992", http.StatusBadRequest, "at: invalid id"},
		{"lane=all&before=newest", http.StatusBadRequest, `before: invalid id "newest"`},
		{"lane=all&after=x", http.StatusBadRequest, `after: invalid id "x"`},
		{"lane=all&at=newest&limit=0", http.StatusBadRequest, "limit must be 1 to 100"},
		{"lane=all&at=newest&limit=101", http.StatusBadRequest, "limit must be 1 to 100"},
		{"lane=all&at=newest&limit=050", http.StatusBadRequest, "limit must be 1 to 100"},
		{"lane=all&at=newest&unread=2", http.StatusBadRequest, "unread must be 0 or 1"},
		{"lane=all&at=newest&unread=", http.StatusBadRequest, "unread must be 0 or 1"},
		{"lane=search", http.StatusBadRequest, "lane=search needs q"},
		{"lane=search&q=de%20la", http.StatusBadRequest, "a search needs a word of 3 or more letters"},
		{"lane=search&q=", http.StatusBadRequest, "a search needs a word of 3 or more letters"},
		{"lane=search&q=" + long, http.StatusBadRequest, "q is over 1024 bytes"},
		{"lane=search&q=apple&scope=saved", http.StatusBadRequest, "scope must be an ordered lane"},
		{"lane=search&q=apple&scope=search", http.StatusBadRequest, "scope must be an ordered lane"},
		{"lane=search&q=apple&scope=f:007", http.StatusBadRequest, "invalid lane token"},
		// D88: a search takes the ordered grammar, so the junk that the saved lane
		// ignores is a 400 here, validated like an ordered lane's.
		{"lane=search&q=apple&at=x&unread=2&limit=0", http.StatusBadRequest, "unread must be 0 or 1"},
		{"lane=search&q=apple&at=newest&unread=2", http.StatusBadRequest, "unread must be 0 or 1"},
		{"lane=search&q=apple&at=newest&unread=1", http.StatusBadRequest, "a search ignores unread"},
		{"lane=search&q=apple&at=first_unread", http.StatusBadRequest, "a search has no first_unread anchor"},
		{"lane=search&q=apple&at=newest&limit=0", http.StatusBadRequest, "limit must be 1 to 100"},
		{"lane=search&q=apple", http.StatusBadRequest, "exactly one of at, before and after"},

		{"lane=all&at=9007199254740991", http.StatusOK, `"at":null`},
		{"lane=all&at=0&limit=1&unread=0", http.StatusOK, `"cards":[{"id":0,`},
		{"lane=all&before=0", http.StatusOK, `"cards":[]`},
		{"lane=saved&at=007&before=x&unread=2&limit=0", http.StatusOK, `"truncated":false`},
		{"lane=all&at=newest&q=x&scope=junk", http.StatusOK, `"newer_unread":0`},
	} {
		rec := readerReq(t, h, "GET", "/api/list?"+c.query, "")
		got := rec.Body.String()
		if rec.Code != http.StatusOK {
			got = errMsg(t, rec)
		}
		if rec.Code != c.want || !strings.Contains(got, c.body) {
			t.Errorf("%s = %d %q, want %d containing %q", c.query, rec.Code, got, c.want, c.body)
		}
		if rec.Result().Header.Get("Cache-Control") != "no-store" {
			t.Errorf("%s: Cache-Control %q, want no-store", c.query, rec.Result().Header.Get("Cache-Control"))
		}
	}
}

// D56: at= always carries at (an object or null) and newer_unread; before=
// carries neither; after= carries newer_unread only. A token naming no feed,
// tag or rule answers at: null even when a row has the anchor id; a known
// lane answers the anchor's own card, member or not.
func TestListPresenceRules(t *testing.T) {
	news, _, misc := seedReaderFixture(t)
	h := newMux()
	get := func(q string) map[string]any {
		t.Helper()
		rec := readerReq(t, h, "GET", "/api/list?"+q, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("%s = %d (%s)", q, rec.Code, rec.Body)
		}
		return decodeBody(t, rec)
	}
	keys := func(m map[string]any) string {
		var ks []string
		for _, k := range []string{"gen", "rgen", "cards", "at", "more_older", "more_newer", "newer_unread"} {
			if _, ok := m[k]; ok {
				ks = append(ks, k)
			}
		}
		if len(ks) != len(m) {
			t.Errorf("undeclared keys in %v", m)
		}
		return strings.Join(ks, ",")
	}
	for q, want := range map[string]string{
		"lane=all&at=5":     "gen,rgen,cards,at,more_older,more_newer,newer_unread",
		"lane=all&before=5": "gen,rgen,cards,more_older,more_newer",
		"lane=all&after=5":  "gen,rgen,cards,more_older,more_newer,newer_unread",
		"lane=all&after=11": "gen,rgen,cards,more_older,more_newer,newer_unread",
	} {
		if got := keys(get(q)); got != want {
			t.Errorf("%s keys = %s, want %s", q, got, want)
		}
	}
	atID := func(q string) any {
		t.Helper()
		at := get(q)["at"]
		if at == nil {
			return nil
		}
		return at.(map[string]any)["id"]
	}
	for q, want := range map[string]any{
		"lane=all&at=5":       5.0,
		"lane=f:99&at=5":      nil, // D56: an unknown feed, an existing row
		"lane=t:nothing&at=5": nil,
		"lane=w:zebra&at=5":   nil,
		"lane=all&at=12":      nil, // the deleted article
		"lane=all&at=13":      nil, // above last_id
		"lane=f:" + strconv.Itoa(misc.id) + "&at=5": 5.0, // a known, empty lane: the anchor's own card
		"lane=f:" + strconv.Itoa(news.id) + "&at=1": 1.0, // a non-member anchor
	} {
		if got := atID(q); got != want {
			t.Errorf("%s: at.id = %v, want %v", q, got, want)
		}
	}
	if m := get("lane=f:" + strconv.Itoa(news.id) + "&at=1&limit=2"); len(m["cards"].([]any)) != 2 {
		t.Errorf("a non-member anchor's page = %v, want two member cards", m["cards"])
	}
}

// The handler answers exactly what the engine computes: for every lane kind,
// cursor kind and filter, the response is the engine page through its wire
// converter (D56), and the saved lane and searches likewise.
func TestListMatchesTheEngine(t *testing.T) {
	news, _, _ := seedReaderFixture(t)
	h := newMux()
	st, err := openStore(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := func(v any) string {
		rec := httptest.NewRecorder()
		writeJSON(rec, http.StatusOK, v)
		return rec.Body.String()
	}
	lanes := []engine.Lane{{Kind: engine.LaneAll}, {Kind: engine.LaneFeed, Feed: news.id}, {Kind: engine.LaneTag, Name: "news"}, {Kind: engine.LaneWatch, Name: "apple"}}
	cursors := map[string]engine.Cursor{
		"at=newest":       {Kind: engine.CursorAt, Anchor: engine.AtNewest},
		"at=oldest":       {Kind: engine.CursorAt, Anchor: engine.AtOldest},
		"at=first_unread": {Kind: engine.CursorAt, Anchor: engine.AtFirstUnread},
		"at=5":            {Kind: engine.CursorAt, Anchor: engine.AtID, ID: 5},
		"before=6":        {Kind: engine.CursorBefore, ID: 6},
		"after=3":         {Kind: engine.CursorAfter, ID: 3},
	}
	for _, lane := range lanes {
		for cq, cur := range cursors {
			for _, unread := range []bool{false, true} {
				pq := engine.PageQuery{Lane: lane, Unread: unread, Cursor: cur, Limit: 3}
				var page engine.Page
				if err := st.Read(ctx, func(tx *engine.Tx) (err error) { page, err = tx.ListPage(ctx, pq); return err }); err != nil {
					t.Fatal(err)
				}
				var w string
				if cur.Kind == engine.CursorAt {
					w = want(listAtWireOf(page))
				} else {
					w = want(listPageWireOf(page, cur.Kind == engine.CursorAfter))
				}
				u := "0"
				if unread {
					u = "1"
				}
				q := "/api/list?lane=" + url.QueryEscape(lane.String()) + "&" + cq + "&unread=" + u + "&limit=3"
				if got := readerReq(t, h, "GET", q, "").Body.String(); got != w {
					t.Errorf("%s =\n%s\nwant (the engine's page)\n%s", q, got, w)
				}
			}
		}
	}
	var saved engine.SetPage
	var all, scoped engine.Page
	newest := engine.Cursor{Kind: engine.CursorAt, Anchor: engine.AtNewest}
	match, _ := engine.BuildMatch("apple")
	if err := st.Read(ctx, func(tx *engine.Tx) (err error) {
		if saved, err = tx.ListSaved(ctx); err != nil {
			return err
		}
		if all, err = tx.SearchPage(ctx, match, engine.PageQuery{Lane: engine.Lane{Kind: engine.LaneAll}, Cursor: newest, Limit: engine.MaxPageLimit}); err != nil {
			return err
		}
		scoped, err = tx.SearchPage(ctx, match, engine.PageQuery{Lane: engine.Lane{Kind: engine.LaneTag, Name: "news"}, Cursor: newest, Limit: engine.MaxPageLimit})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got, w := readerReq(t, h, "GET", "/api/list?lane=saved", "").Body.String(), want(setLaneWireOf(saved)); got != w {
		t.Errorf("lane=saved =\n%s\nwant (the engine's answer)\n%s", got, w)
	}
	// A search answers an ordered lane's at= page (D88).
	for q, page := range map[string]engine.Page{
		"q=Apple":                all,
		"q=apple&scope=t%3Anews": scoped,
	} {
		if got, w := readerReq(t, h, "GET", "/api/list?lane=search&unread=0&at=newest&"+q, "").Body.String(), want(listAtWireOf(page)); got != w {
			t.Errorf("search %s =\n%s\nwant (the engine's answer)\n%s", q, got, w)
		}
	}
	if len(saved.Cards) != 2 || saved.Cards[0].ID != 4 || len(all.Cards) != 3 {
		t.Errorf("fixture drift: saved %v, apple hits %v", saved.Cards, all.Cards)
	}
}

// A search past its deadline answers 503 {"error":"timeout"} (spec §4.3),
// never 409: the engine reports a deadline at BEGIN as busy, so the deadline is
// decided first (D55).
func TestListSearchDeadlineIs503(t *testing.T) {
	seedReaderFixture(t)
	h := newMux()
	restore := setSearchDeadlineForTest(time.Nanosecond)
	rec := readerReq(t, h, "GET", "/api/list?lane=search&q=apple&at=newest", "")
	restore()
	if rec.Code != http.StatusServiceUnavailable || rec.Body.String() != `{"error":"timeout"}`+"\n" {
		t.Fatalf("a search past its deadline = %d %q, want 503 timeout", rec.Code, rec.Body)
	}
	if rec.Result().Header.Get("Cache-Control") != "no-store" {
		t.Errorf("503 Cache-Control %q, want no-store", rec.Result().Header.Get("Cache-Control"))
	}
	if rec := readerReq(t, h, "GET", "/api/list?lane=search&q=apple&at=newest", ""); rec.Code != http.StatusOK {
		t.Errorf("the next search = %d, want 200", rec.Code)
	}
}

// A client that went away before its list or search ran gets nothing written
// and no error logged (D55): the reader aborts a superseded search on every
// keystroke, and a 500 per abort would be noise.
func TestListClientGoneWritesNothing(t *testing.T) {
	seedReaderFixture(t)
	logs := captureLogs(t)
	for _, q := range []string{"lane=all&at=newest", "lane=saved", "lane=search&q=apple&at=newest", "lane=search&q=apple&scope=w%3Aapple&at=newest"} {
		spy := &spyWriter{}
		newMux().ServeHTTP(spy, goneRequest(t, "GET", withI(t, "/api/list?"+q), ""))
		if spy.status != 0 || spy.body.Len() != 0 {
			t.Errorf("%s: a gone client got %d %q, want nothing written", q, spy.status, spy.body.String())
		}
	}
	if strings.Contains(logs.String(), "level=ERROR") || strings.Contains(logs.String(), "level=WARN") {
		t.Errorf("a gone client was logged: %s", logs)
	}
}

// setSearchDeadlineForTest replaces the search deadline until restore runs.
func setSearchDeadlineForTest(d time.Duration) (restore func()) {
	old := searchDeadline.Swap(int64(d))
	return func() { searchDeadline.Store(old) }
}

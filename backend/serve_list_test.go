package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"drr/engine"
	"drr/internal/jsonx"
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

// seedTierFixture seeds feed "News" (tag news) with seven articles, ids 0..6,
// of tiers unscored, 0, 1, 2, 3, unscored and 2 (D189); the watch
// rule "apple" hits 0, 3 and 4 (every "Apple" title); 6 is read.
func seedTierFixture(t *testing.T) (news *Feed) {
	t.Helper()
	db, _ := setupTestDB(t)
	news = &Feed{Title: "News", URL: "https://news.example/feed", Tag: "news"}
	seedFeed(t, db, news)
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		return setWatchRule(ctx, db, "apple", "title=/apple/i")
	}); err != nil {
		t.Fatalf("watch rule: %v", err)
	}
	tiers := []*int{nil, new(0), new(1), new(2), new(3), nil, new(2)}
	titles := []string{"Apple zero", "One", "Two", "Apple three", "Apple four", "Five", "Six"}
	items := make([]*Item, len(tiers))
	for id, tier := range tiers {
		items[id] = &Item{Feed: news, Title: titles[id], Content: "<p>x</p>", Link: "https://news.example/a", tier: tier}
	}
	putArticlesAt(t, fixtureStamp, items...)
	st, err := openStore(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Write(ctx, func(tx *engine.Tx) error { _, err := tx.MarkRead(ctx, []int64{6}, true); return err }); err != nil {
		t.Fatal(err)
	}
	return news
}

// GET /api/list's tier= (D189): canonical 0..3 after unread, 0 or
// absent no filter; a tiered page holds only cards at or above the threshold,
// each card carries "tier" (null when unscored), a search takes it like an
// ordered lane, and the saved lane refuses any tier, 0 included.
func TestListTierParam(t *testing.T) {
	seedTierFixture(t)
	h := newMux()
	cards := func(q string) []map[string]any {
		t.Helper()
		rec := readerReq(t, h, "GET", "/api/list?"+q, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("%s = %d (%s)", q, rec.Code, rec.Body)
		}
		var out []map[string]any
		for _, c := range decodeBody(t, rec)["cards"].([]any) {
			out = append(out, c.(map[string]any))
		}
		return out
	}
	idsAndTiers := func(cs []map[string]any) string {
		var parts []string
		for _, c := range cs {
			tier, ok := c["tier"]
			if !ok {
				t.Errorf("card %v has no tier key", c)
			}
			parts = append(parts, fmt.Sprintf("%v:%v", c["id"], tier))
		}
		return strings.Join(parts, " ")
	}
	for q, want := range map[string]string{
		"lane=all&at=newest&tier=2":                     "6:2 4:3 3:2",
		"lane=all&at=newest&tier=2&unread=1":            "4:3 3:2",
		"lane=all&at=newest&tier=3":                     "4:3",
		"lane=all&at=newest&tier=1":                     "6:2 4:3 3:2 2:1",
		"lane=all&at=newest&tier=0":                     "6:2 5:<nil> 4:3 3:2 2:1 1:0 0:<nil>",
		"lane=all&at=newest":                            "6:2 5:<nil> 4:3 3:2 2:1 1:0 0:<nil>",
		"lane=t:news&before=6&tier=2":                   "4:3 3:2",
		"lane=w:apple&at=newest&tier=2":                 "4:3 3:2",
		"lane=search&q=apple&at=newest&tier=2":          "4:3 3:2",
		"lane=search&q=apple&scope=w%3Aapple&at=newest": "4:3 3:2 0:<nil>",
	} {
		if got := idsAndTiers(cards(q)); got != want {
			t.Errorf("%s: cards %s, want %s", q, got, want)
		}
	}
	for _, c := range []struct{ query, want string }{
		{"lane=all&at=newest&tier=4", `tier must be 0 to 3, not "4"`},
		{"lane=all&at=newest&tier=01", `tier must be 0 to 3, not "01"`},
		{"lane=all&at=newest&tier=%2B1", `tier must be 0 to 3, not "+1"`},
		{"lane=all&at=newest&tier=1.0", `tier must be 0 to 3, not "1.0"`},
		{"lane=all&at=newest&tier=x", `tier must be 0 to 3, not "x"`},
		{"lane=all&at=newest&tier=", `tier must be 0 to 3, not ""`},
		{"lane=all&at=newest&tier=-1", `tier must be 0 to 3, not "-1"`},
		{"lane=all&at=newest&tier=1&tier=2", "parameter tier given 2 times"},
		{"lane=search&q=apple&at=newest&tier=4", `tier must be 0 to 3, not "4"`},
		{"lane=saved&tier=1", "the saved lane takes no tier"},
		{"lane=saved&tier=0", "the saved lane takes no tier"},
		{"lane=saved&tier=x", "the saved lane takes no tier"},
	} {
		rec := readerReq(t, h, "GET", "/api/list?"+c.query, "")
		if rec.Code != http.StatusBadRequest || errMsg(t, rec) != c.want {
			t.Errorf("%s = %d %q, want 400 %q", c.query, rec.Code, rec.Body, c.want)
		}
	}
}

// GET /api/state carries each feed's, rule's, branch's and "No category"'s
// unread buckets [unscored, skip, maybe, read, must] (their sum is unread),
// and rprof, whether a relevance profile is set (D189).
func TestStateCarriesTierBuckets(t *testing.T) {
	news := seedTierFixture(t)
	st, err := openStore(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var branch int64
	if err := st.Write(ctx, func(tx *engine.Tx) (err error) {
		if branch, err = tx.AddCategory(ctx, engine.NewCategory{Parent: engine.TopLevel, Name: "tech"}); err != nil {
			return err
		}
		tv, err := tx.CategoryTreeVersion(ctx)
		if err != nil {
			return err
		}
		_, _, err = tx.ApplySorts(ctx, tv, []engine.SortVerdict{
			{ID: 0, Categories: []int64{branch}}, {ID: 2, Categories: []int64{branch}}, {ID: 3, Categories: []int64{branch}}, {ID: 5},
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	state := func() stateWire {
		t.Helper()
		rec := readerReq(t, newMux(), "GET", "/api/state", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("state %d (%s)", rec.Code, rec.Body)
		}
		var s stateWire
		if err := jsonx.Unmarshal(rec.Body.Bytes(), &s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := state()
	// Unread: 0 and 5 unscored, 1 skip, 2 maybe, 3 read, 4 must (6 is read).
	if f := s.Feeds[news.id]; f.UT != [5]int64{2, 1, 1, 1, 1} || f.Unread != 6 {
		t.Errorf("feed ut %v unread %d, want [2 1 1 1 1] and 6", f.UT, f.Unread)
	}
	if w := s.Watch["apple"]; w.UT != [5]int64{1, 0, 0, 1, 1} || w.Unread != 3 {
		t.Errorf("rule ut %v unread %d, want [1 0 0 1 1] and 3", w.UT, w.Unread)
	}
	if c := s.Categories[branch]; c.UT != [5]int64{1, 0, 1, 1, 0} || c.Unread != 3 {
		t.Errorf("branch ut %v unread %d, want [1 0 1 1 0] and 3", c.UT, c.Unread)
	}
	if u := s.Uncategorized; u.UT != [5]int64{1, 0, 0, 0, 0} || u.Unread != 1 {
		t.Errorf("No category ut %v unread %d, want [1 0 0 0 0] and 1", u.UT, u.Unread)
	}
	if s.RProf {
		t.Error("rprof = true with no profile")
	}
	if err := st.Write(ctx, func(tx *engine.Tx) error { _, err := tx.SetProfile(ctx, "I follow example things"); return err }); err != nil {
		t.Fatal(err)
	}
	if !state().RProf {
		t.Error("rprof = false after the profile was set")
	}
}

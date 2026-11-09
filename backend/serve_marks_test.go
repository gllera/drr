package main

import (
	"drr/engine"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"drr/internal/jsonx"
)

// markResp decodes a mark response.
func markResp(t *testing.T, method, target, body string) markWire {
	t.Helper()
	rec := readerReq(t, newMux(), method, target, body)
	if rec.Code != http.StatusOK {
		t.Fatalf("%s %s %s = %d (%s)", method, target, body, rec.Code, rec.Body)
	}
	if cc := rec.Result().Header.Get("Cache-Control"); cc != "no-store" {
		t.Errorf("%s %s: Cache-Control %q, want no-store", method, target, cc)
	}
	var m markWire
	if err := jsonx.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// unscoredMark is the mark response over articles that are all unscored:
// every count in its bucket maps' unscored bucket (D189).
func unscoredMark(rgen int64, changed []int64, unread map[int]int64, watch map[string]int64, cats map[int64]int64) markWire {
	return markWire{RGen: rgen, Changed: changed, Unread: unread, Watch: watch, Categories: cats,
		UT: unscoredUT(unread), WatchUT: unscoredUT(watch), CatUT: unscoredUT(cats)}
}

func unscoredUT[K comparable](counts map[K]int64) map[K][5]int64 {
	out := map[K][5]int64{}
	for k, n := range counts {
		out[k] = [5]int64{n}
	}
	return out
}

// POST /api/read flips what differs, ignores unknown ids, and reports the
// counts of every feed and rule a NAMED id with a row belongs to, flipped or
// not (D64); an empty ids is a no-op that still moves rgen (D52).
func TestPostReadFlipsAndCountsTheNamedIDs(t *testing.T) {
	news, notes, _ := seedReaderFixture(t)
	rgen := readerSettings(t).RGen
	// The fixture: News 0,2,4,6,8,10 (2 and 6 read), Notes 1..11 odd (all
	// unread); apple hits 0, 4 and 10.
	got := markResp(t, "POST", "/api/read", `{"ids":[0,2,4,99],"read":true}`)
	want := unscoredMark(rgen+1, []int64{0, 4}, map[int]int64{news.id: 2}, map[string]int64{"apple": 1}, map[int64]int64{})
	if !reflect.DeepEqual(got, want) {
		t.Errorf("mark 0,2,4,99 read = %+v, want %+v", got, want)
	}
	got = markResp(t, "POST", "/api/read", `{"ids":[1],"read":false}`)
	want = unscoredMark(rgen+2, []int64{}, map[int]int64{notes.id: 6}, map[string]int64{}, map[int64]int64{})
	if !reflect.DeepEqual(got, want) {
		t.Errorf("an already-unread id = %+v, want its feed's count all the same: %+v", got, want)
	}
	got = markResp(t, "POST", "/api/read", `{"ids":[],"read":true}`)
	want = unscoredMark(rgen+3, []int64{}, map[int]int64{}, map[string]int64{}, map[int64]int64{})
	if !reflect.DeepEqual(got, want) {
		t.Errorf("an empty mark = %+v, want %+v", got, want)
	}
	got = markResp(t, "POST", "/api/read", `{"ids":[12],"read":true}`) // the deleted article: ignored, never 410
	if len(got.Changed) != 0 || len(got.Unread) != 0 {
		t.Errorf("a deleted id = %+v, want nothing changed or counted", got)
	}
}

// POST /api/read/lane marks every unread member ≤ upto of an ordered lane and
// reports every feed and rule (D64); a token naming nothing marks nothing.
func TestPostReadLane(t *testing.T) {
	news, notes, misc := seedReaderFixture(t)
	got := markResp(t, "POST", "/api/read/lane", `{"lane":"t:news","upto":9}`)
	want := unscoredMark(got.RGen, []int64{0, 1, 3, 4, 5, 7, 8, 9},
		map[int]int64{news.id: 1, notes.id: 1, misc.id: 0}, map[string]int64{"apple": 1}, map[int64]int64{engine.NoCategory: 0})
	if !reflect.DeepEqual(got, want) {
		t.Errorf("mark t:news ≤ 9 = %+v, want %+v", got, want)
	}
	got = markResp(t, "POST", "/api/read/lane", `{"lane":"w:nothing","upto":13}`)
	want = unscoredMark(got.RGen, []int64{}, map[int]int64{news.id: 1, notes.id: 1, misc.id: 0}, map[string]int64{"apple": 1}, map[int64]int64{engine.NoCategory: 0})
	if !reflect.DeepEqual(got, want) {
		t.Errorf("mark an unknown rule = %+v, want nothing changed and every count: %+v", got, want)
	}
}

// POST /api/saved: a save goes to the queue's end, a resave keeps its place,
// an unsave of an unknown id is a no-op 200, and a save of an id with no row
// is 404 with nothing written — rgen included (spec §4.1).
func TestPostSaved(t *testing.T) {
	seedReaderFixture(t)
	savedList := func() []any {
		t.Helper()
		return decodeBody(t, doReq(t, newMux(), "GET", "/api/state", ""))["saved"].([]any)
	}
	for _, body := range []string{`{"id":6,"saved":true}`, `{"id":4,"saved":true}`, `{"id":99,"saved":false}`} {
		rec := readerReq(t, newMux(), "POST", "/api/saved", body)
		if rec.Code != http.StatusOK || rec.Result().Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("POST /api/saved %s = %d (%s), Cache-Control %q", body, rec.Code, rec.Body, rec.Result().Header.Get("Cache-Control"))
		}
		if m := decodeBody(t, rec); len(m) != 1 || m["rgen"] != float64(readerSettings(t).RGen) {
			t.Errorf("POST /api/saved %s = %v, want {rgen} at the store's rgen", body, m)
		}
	}
	if got := fmt.Sprint(savedList()); got != "[4 1 6]" {
		t.Errorf("saved = %s, want [4 1 6]: a save appends, a resave keeps its place", got)
	}
	rgen := readerSettings(t).RGen
	for _, id := range []string{"12", "13", "-1"} {
		rec := readerReq(t, newMux(), "POST", "/api/saved", `{"id":`+id+`,"saved":true}`)
		if rec.Code != http.StatusNotFound || errMsg(t, rec) != "not found" {
			t.Errorf("save of %s = %d %q, want 404", id, rec.Code, rec.Body)
		}
	}
	if readerSettings(t).RGen != rgen {
		t.Error("a refused save moved rgen: its transaction was not rolled back")
	}
}

// Every refusal happens before anything is written: no i (400), a wrong i
// (412, even with a non-JSON body: D57), a body not labelled JSON (415), a
// missing field or a set lane (400), trailing data (400), a body over the cap
// (413) — and rgen never moves.
func TestMarkRoutesRefuseBeforeWriting(t *testing.T) {
	seedReaderFixture(t)
	rgen := readerSettings(t).RGen
	big := `,"pad":"` + strings.Repeat("a", maxRequestBody) + `"}`
	for _, c := range []struct {
		path, i, contentType, body string
		want                       int
	}{
		{"/api/read", "none", "application/json", `{"ids":[0],"read":true}`, http.StatusBadRequest},
		{"/api/read", "wrong", "application/json", `{"ids":[0],"read":true}`, http.StatusPreconditionFailed},
		{"/api/read", "wrong", "text/plain", `{"ids":[0],"read":true}`, http.StatusPreconditionFailed},
		{"/api/read", "", "text/plain", `{"ids":[0],"read":true}`, http.StatusUnsupportedMediaType},
		{"/api/read", "", "application/json", `{"ids":[0]}`, http.StatusBadRequest},
		{"/api/read", "", "application/json", `{"read":true}`, http.StatusBadRequest},
		{"/api/read", "", "application/json", `{"ids":null,"read":true}`, http.StatusBadRequest},
		{"/api/read", "", "application/json", `{"ids":[0],"read":true} {}`, http.StatusBadRequest},
		{"/api/read", "", "application/json", `{"ids":["0"],"read":true}`, http.StatusBadRequest},
		{"/api/read", "", "application/json", `{"ids":[0],"read":true` + big, http.StatusRequestEntityTooLarge},
		{"/api/read/lane", "none", "application/json", `{"lane":"all","upto":11}`, http.StatusBadRequest},
		{"/api/read/lane", "wrong", "text/plain", `{"lane":"all","upto":11}`, http.StatusPreconditionFailed},
		{"/api/read/lane", "", "text/plain", `{"lane":"all","upto":11}`, http.StatusUnsupportedMediaType},
		{"/api/read/lane", "", "application/json", `{"lane":"saved","upto":11}`, http.StatusBadRequest},
		{"/api/read/lane", "", "application/json", `{"lane":"search","upto":11}`, http.StatusBadRequest},
		{"/api/read/lane", "", "application/json", `{"lane":"f:007","upto":11}`, http.StatusBadRequest},
		{"/api/read/lane", "", "application/json", `{"lane":"all"}`, http.StatusBadRequest},
		{"/api/read/lane", "", "application/json", `{"upto":11}`, http.StatusBadRequest},
		{"/api/read/lane", "", "application/json", `{"lane":"all","upto":11}]`, http.StatusBadRequest},
		{"/api/saved", "none", "application/json", `{"id":0,"saved":true}`, http.StatusBadRequest},
		{"/api/saved", "wrong", "text/plain", `{"id":0,"saved":true}`, http.StatusPreconditionFailed},
		{"/api/saved", "", "text/plain", `{"id":0,"saved":true}`, http.StatusUnsupportedMediaType},
		{"/api/saved", "", "application/json", `{"id":0}`, http.StatusBadRequest},
		{"/api/saved", "", "application/json", `{"saved":true}`, http.StatusBadRequest},
		{"/api/saved", "", "application/json", `{"id":0,"saved":true}x`, http.StatusBadRequest},
	} {
		target := withI(t, c.path)
		switch c.i {
		case "none":
			target = c.path
		case "wrong":
			target = c.path + "?i=wrong"
		}
		rec := doRawReq(t, newMux(), "POST", target, c.contentType, c.body)
		if rec.Code != c.want {
			t.Errorf("POST %s (i %q, %s) %.60s = %d (%s), want %d", c.path, c.i, c.contentType, c.body, rec.Code, rec.Body, c.want)
		}
		if cc := rec.Result().Header.Get("Content-Type"); cc != "application/json" {
			t.Errorf("POST %s %.40s: Content-Type %q, want a JSON error body", c.path, c.body, cc)
		}
	}
	if got := readerSettings(t).RGen; got != rgen {
		t.Errorf("rgen moved %d → %d: a refused mark wrote", rgen, got)
	}
}

// A mark while another process holds the store's write lock is 409 (D7), and
// the next one succeeds.
func TestMarkRoutesBusyIs409(t *testing.T) {
	seedReaderFixture(t)
	routes := []struct{ path, body string }{
		{"/api/read", `{"ids":[0],"read":true}`},
		{"/api/read/lane", `{"lane":"all","upto":0}`},
		{"/api/saved", `{"id":0,"saved":true}`},
	}
	release := holdStoreLock(t)
	for _, rt := range routes {
		rec := readerReq(t, newMux(), "POST", rt.path, rt.body)
		if rec.Code != http.StatusConflict || errMsg(t, rec) != msgLockContention {
			t.Errorf("POST %s under a held lock = %d %q, want 409", rt.path, rec.Code, rec.Body)
		}
	}
	release()
	for _, rt := range routes {
		if rec := readerReq(t, newMux(), "POST", rt.path, rt.body); rec.Code != http.StatusOK {
			t.Errorf("POST %s after the release = %d (%s)", rt.path, rec.Code, rec.Body)
		}
	}
}

// POST /api/read/lane's tier (D189): a lane mark under a threshold
// marks only the members at or above it, what the lane shows, and leaves the
// rest unread; 0 or absent marks every member; a tier outside 0..3 is a 400
// that writes nothing. The response carries every count's unread buckets: ut
// per feed, wut per rule and cut per branch, "No category" under -1.
func TestReadLaneTier(t *testing.T) {
	news := seedTierFixture(t)
	rgen := readerSettings(t).RGen
	for _, c := range []struct{ body, want string }{
		{`{"lane":"all","upto":6,"tier":4}`, `tier must be 0 to 3, not "4"`},
		{`{"lane":"all","upto":6,"tier":-1}`, `tier must be 0 to 3, not "-1"`},
	} {
		rec := readerReq(t, newMux(), "POST", "/api/read/lane", c.body)
		if rec.Code != http.StatusBadRequest || errMsg(t, rec) != c.want {
			t.Errorf("%s = %d %q, want 400 %q", c.body, rec.Code, rec.Body, c.want)
		}
	}
	if got := readerSettings(t).RGen; got != rgen {
		t.Errorf("rgen moved %d → %d: a refused tier wrote", rgen, got)
	}
	// Unread before: 0 and 5 unscored, 1 skip, 2 maybe, 3 read, 4 must.
	got := markResp(t, "POST", "/api/read/lane", `{"lane":"all","upto":6,"tier":2}`)
	want := markWire{RGen: rgen + 1, Changed: []int64{3, 4},
		Unread: map[int]int64{news.id: 4}, UT: map[int][5]int64{news.id: {2, 1, 1, 0, 0}},
		Watch: map[string]int64{"apple": 1}, WatchUT: map[string][5]int64{"apple": {1, 0, 0, 0, 0}},
		Categories: map[int64]int64{engine.NoCategory: 0}, CatUT: map[int64][5]int64{engine.NoCategory: {}}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("mark all ≤ 6 at tier 2 = %+v, want %+v", got, want)
	}
	got = markResp(t, "POST", "/api/read/lane", `{"lane":"w:apple","upto":6,"tier":3}`)
	if len(got.Changed) != 0 || got.WatchUT["apple"] != [5]int64{1, 0, 0, 0, 0} {
		t.Errorf("mark w:apple at tier 3 after its must was read = %+v, want nothing changed", got)
	}
	got = markResp(t, "POST", "/api/read/lane", `{"lane":"all","upto":6,"tier":0}`)
	if !reflect.DeepEqual(got.Changed, []int64{0, 1, 2, 5}) || got.UT[news.id] != [5]int64{} || got.Unread[news.id] != 0 {
		t.Errorf("mark all ≤ 6 at tier 0 = %+v, want the rest marked and every bucket at 0", got)
	}
}

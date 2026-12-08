package main

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"drr/engine"
	"drr/internal/jsonx"
)

// The configuration editor's routes (D204; the config editor
// design's "Part 2"): GET /api/config opens the document, POST
// /api/config/plan lists an edit's changes as data, POST /api/config/apply
// applies exactly the confirmed list, and a store that moved in between is a
// 409 with the new list. The client holds the base; the server keeps no edit
// state. Every answer is decoded here as the reader's manage/types.ts reads
// it: exact member names, and no member the test does not know.

type wireDoc struct {
	YAML string `json:"yaml"`
}

type wireField struct {
	Name   string `json:"name"`
	Before string `json:"before"`
	After  string `json:"after"`
	Diff   string `json:"diff"`
}

type wireCost struct {
	Articles int64 `json:"articles"`
	Saved    int64 `json:"saved"`
	Branches int64 `json:"branches"`
	Filed    int64 `json:"filed"`
}

type wireChange struct {
	Op      string      `json:"op"`
	Kind    string      `json:"kind"`
	Key     string      `json:"key"`
	Label   string      `json:"label"`
	Fields  []wireField `json:"fields"`
	Cost    *wireCost   `json:"cost"`
	Effects []string    `json:"effects"`
	Text    wireText    `json:"text"`
}

// wireText is a change as the terminal's list words it.
type wireText struct {
	Subject string   `json:"subject"`
	Fields  []string `json:"fields"`
	Cost    string   `json:"cost"`
	Effects []string `json:"effects"`
}

type wireConflict struct {
	Kind  string `json:"kind"`
	Key   string `json:"key"`
	Label string `json:"label"`
	Field string `json:"field"`
	Mine  string `json:"mine"`
	Store string `json:"store"`
	Text  string `json:"text"`
}

// wirePlan is a plan's answer (200) and a moved apply's (409), which adds
// error and deleted.
type wirePlan struct {
	Changes   []wireChange   `json:"changes"`
	Conflicts []wireConflict `json:"conflicts"`
	Merged    string         `json:"merged"`
	Base      string         `json:"base"`
	Plan      string         `json:"plan"`
	Error     string         `json:"error"`
	Deleted   []string       `json:"deleted"`
}

type wireLine struct {
	Line    int    `json:"line"`
	Message string `json:"message"`
}

type wireErrors struct {
	Error   string     `json:"error"`
	Errors  []wireLine `json:"errors"`
	Deleted []string   `json:"deleted"`
}

// wireFailed is any other error of an apply: the error, and the labels of
// the deletions that finished before it.
type wireFailed struct {
	Error   string   `json:"error"`
	Deleted []string `json:"deleted"`
}

type wireApplied struct {
	Deleted int `json:"deleted"`
	Applied int `json:"applied"`
}

// wireOf decodes rec's body strictly into T once its status is status.
func wireOf[T any](t *testing.T, rec *httptest.ResponseRecorder, status int) T {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("status %d, want %d (%s)", rec.Code, status, rec.Body)
	}
	var v T
	if err := json.Unmarshal(rec.Body.Bytes(), &v, json.RejectUnknownMembers(true)); err != nil {
		t.Fatalf("decode %s: %v", rec.Body, err)
	}
	return v
}

// routeBody is a JSON object of the name, value pairs nv.
func routeBody(t *testing.T, nv ...string) string {
	t.Helper()
	m := map[string]string{}
	for i := 0; i+1 < len(nv); i += 2 {
		m[nv[i]] = nv[i+1]
	}
	b, err := jsonx.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// routeOpen is GET /api/config's document.
func routeOpen(t *testing.T) string {
	t.Helper()
	return wireOf[wireDoc](t, doReq(t, newMux(), "GET", "/api/config", ""), http.StatusOK).YAML
}

func routePlan(t *testing.T, base, yaml string) *httptest.ResponseRecorder {
	t.Helper()
	return doReq(t, newMux(), "POST", "/api/config/plan", routeBody(t, "base", base, "yaml", yaml))
}

func routeApply(t *testing.T, base, yaml, plan string) *httptest.ResponseRecorder {
	t.Helper()
	return doReq(t, newMux(), "POST", "/api/config/apply", routeBody(t, "base", base, "yaml", yaml, "plan", plan))
}

// routeEdit is the document y as edit leaves it, written as the editor
// writes it: an operator's edit made on the parsed document.
func routeEdit(t *testing.T, y string, edit func(doc *configDoc)) string {
	t.Helper()
	doc, err := decodeEditDoc([]byte(y))
	if err != nil {
		t.Fatalf("decode the document: %v\n%s", err, y)
	}
	edit(doc)
	raw, err := jsonx.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	out, err := docToYAML(raw, configEditHeader, nil)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// replaceOnce is s with its one occurrence of old replaced by repl.
func replaceOnce(t *testing.T, s, old, repl string) string {
	t.Helper()
	if n := strings.Count(s, old); n != 1 {
		t.Fatalf("%q occurs %d times in the document, want once:\n%s", old, n, s)
	}
	return strings.Replace(s, old, repl, 1)
}

// D204: the document as opened, sent back unchanged, plans no
// change and its next base is the document again (byte-stable); an edit
// plans its changes as data (a removed feed with its cost, a branch change
// with its field and side effect, a feed change with its field), and
// applying the plan writes exactly them, under /api/'s remote mark.
func TestConfigRoutesRoundTrip(t *testing.T) {
	seedConfigFixture(t)
	f1 := reopenDB(t).Feeds()[1]
	putArticles(t, &Item{Feed: f1, Title: "b1"}, &Item{Feed: f1, Title: "b2"}, &Item{Feed: f1, Title: "b3"})
	saveArticle(t, feedArticles(t, 1)[1])

	y := routeOpen(t)
	if !strings.HasPrefix(y, "# "+configEditHeader[0]+"\n") || !strings.Contains(y, "\n  - id: 0\n") {
		t.Fatalf("GET /api/config is not the editor's document with ids:\n%s", y)
	}
	if again := routeOpen(t); again != y {
		t.Errorf("a second GET differs:\n%s\nwant\n%s", again, y)
	}

	rec := routePlan(t, y, y)
	p := wireOf[wirePlan](t, rec, http.StatusOK)
	if !strings.Contains(rec.Body.String(), `"changes":[]`) || len(p.Changes)+len(p.Conflicts) != 0 || p.Merged != "" {
		t.Errorf("an unchanged document plans %s, want no change", rec.Body)
	}
	if p.Base != y || p.Plan != changesFingerprint(nil) {
		t.Errorf("base %q, plan %q; want the document as opened and the empty list's fingerprint", p.Base, p.Plan)
	}

	// Feed 0's tag edited in the text; feed 1 removed, with the branch claim
	// that names it, which goes with the feed's row and re-sorts nothing; the profile given a second line.
	edited := routeEdit(t, replaceOnce(t, y, "tag: news", "tag: world"), func(d *configDoc) {
		d.Feeds = slices.DeleteFunc(d.Feeds, func(f docFeed) bool { return *f.ID == 1 })
		docBranchOf(d, 1).Feeds = nil
		d.RelevanceProfile = new("Go and security\nRust too")
	})
	rec = routePlan(t, y, edited)
	p = wireOf[wirePlan](t, rec, http.StatusOK)
	// Each change carries the words the terminal's list writes for it: no
	// subject for the profile, whose one field leads its line.
	want := []wireChange{
		{Op: "-", Kind: "feed", Key: "1", Label: "Beta", Cost: &wireCost{Articles: 3, Saved: 1},
			Text: wireText{Subject: `feed 1 "Beta"`, Cost: "3 articles, 1 saved: deleted for good"}},
		{Op: "~", Kind: "relevance_profile", Fields: []wireField{{
			Name: "relevance_profile", Before: `"Go and security"`, After: `"Go and security\nRust too"`,
			Diff: "@@ -1 +1,2 @@\n Go and security\n+Rust too\n",
		}}, Effects: []string{"resort"},
			Text: wireText{Fields: []string{"relevance_profile:"}, Effects: []string{"⟳ re-sorts the last 7 days of articles (paid)"}}},
		{Op: "~", Kind: "category", Key: "1", Label: "AI/Agents", Fields: []wireField{{Name: "feeds", Before: `["https://b.example.com/feed"]`}},
			Text: wireText{Subject: `category 1 "AI/Agents"`, Fields: []string{"feeds: https://b.example.com/feed → (none)"}}},
		{Op: "~", Kind: "feed", Key: "0", Label: "Alpha & Co", Fields: []wireField{{Name: "tag", Before: `"news"`, After: `"world"`}},
			Text: wireText{Subject: `feed 0 "Alpha & Co"`, Fields: []string{"tag: news → world"}}},
	}
	if !reflect.DeepEqual(p.Changes, want) {
		t.Fatalf("changes %+v\nwant %+v", p.Changes, want)
	}
	// The op is a one-character string, never the byte's number.
	if !strings.Contains(rec.Body.String(), `"op":"~"`) || !strings.Contains(rec.Body.String(), `"op":"-"`) {
		t.Errorf("the ops are not strings: %s", rec.Body)
	}
	if p.Base != y || len(p.Conflicts) != 0 || p.Merged != "" || len(p.Plan) != 64 {
		t.Errorf("plan %+v, want the store's document as the base, no conflict and a fingerprint", p)
	}

	if rec := routeApply(t, y, edited, ""); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "plan is required") {
		t.Errorf("an apply without its plan = %d (%s), want 400", rec.Code, rec.Body)
	}
	if docFeedOf(new(storeDoc(t)), 1) == nil {
		t.Fatal("an apply without its plan wrote")
	}
	res := wireOf[wireApplied](t, routeApply(t, y, edited, p.Plan), http.StatusOK)
	if res != (wireApplied{Deleted: 1, Applied: 3}) {
		t.Errorf("apply = %+v, want 1 deleted and 3 applied", res)
	}
	after := storeDoc(t)
	if f := docFeedOf(&after, 0); docFeedOf(&after, 1) != nil || f == nil || f.Tag != "world" {
		t.Errorf("the store after the apply:\n%s", docJSON(t, &after))
	}
	if n := len(feedArticles(t, 1)); n != 0 {
		t.Errorf("%d of feed 1's articles left", n)
	}
	// The store is now the edited document.
	if p := wireOf[wirePlan](t, routePlan(t, routeOpen(t), edited), http.StatusOK); len(p.Changes)+len(p.Conflicts) != 0 {
		t.Errorf("the edited document against the store after the apply plans %+v, want nothing", p)
	}
}

// D204 (the design's "Merge"): a field the store changed one way
// while the operator changed it another is a conflict, with both values,
// the merged text to resume on (mine's value under a note giving the
// store's) and the store as the next base. It cannot be applied (409, the
// store left as it is); resolved by planning the merged text against that
// base, the operator's value is an explicit change from the store's, which
// applies.
func TestConfigRoutesConflict(t *testing.T) {
	seedConfigFixture(t)
	base := routeOpen(t)
	mine := replaceOnce(t, base, "tag: news", "tag: world")
	editFeed(t, 0, func(f *Feed) { f.Tag = "sports" })

	rec := routePlan(t, base, mine)
	p := wireOf[wirePlan](t, rec, http.StatusOK)
	if want := []wireConflict{{
		Kind: "feed", Key: "0", Label: "Alpha & Co", Field: "tag", Mine: `"world"`, Store: `"sports"`,
		Text: `feed 0 "Alpha & Co"  tag: yours world, the store now sports: edit to resolve`,
	}}; !slices.Equal(p.Conflicts, want) {
		t.Fatalf("conflicts %+v, want %+v", p.Conflicts, want)
	}
	if !strings.Contains(rec.Body.String(), `"changes":[]`) || p.Plan != changesFingerprint(nil) {
		t.Errorf("changes %+v, plan %q: want none while a conflict remains", p.Changes, p.Plan)
	}
	if !strings.Contains(p.Base, "tag: sports") || strings.Contains(p.Base, "tag: world") {
		t.Errorf("the next base is not the store now:\n%s", p.Base)
	}
	if !strings.Contains(p.Merged, "tag: world") || !strings.Contains(lineAbove(t, []byte(p.Merged), "tag: world"), `"sports"`) {
		t.Errorf("merged does not hold mine's value under the store's:\n%s", p.Merged)
	}

	moved := wireOf[wirePlan](t, routeApply(t, base, mine, p.Plan), http.StatusConflict)
	if len(moved.Conflicts) != 1 || len(moved.Changes) != 0 || moved.Deleted != nil {
		t.Errorf("applying a conflict = %+v, want the conflict back", moved)
	}
	if f := docFeedOf(new(storeDoc(t)), 0); f.Tag != "sports" {
		t.Errorf("feed 0's tag %q after a refused apply, want the store's", f.Tag)
	}

	resolved := wireOf[wirePlan](t, routePlan(t, p.Base, p.Merged), http.StatusOK)
	want := []wireChange{{
		Op: "~", Kind: "feed", Key: "0", Label: "Alpha & Co", Fields: []wireField{{Name: "tag", Before: `"sports"`, After: `"world"`}},
		Text: wireText{Subject: `feed 0 "Alpha & Co"`, Fields: []string{"tag: sports → world"}},
	}}
	if !reflect.DeepEqual(resolved.Changes, want) || len(resolved.Conflicts) != 0 {
		t.Fatalf("the merged text plans %+v, want %+v", resolved, want)
	}
	if res := wireOf[wireApplied](t, routeApply(t, p.Base, p.Merged, resolved.Plan), http.StatusOK); res != (wireApplied{Applied: 1}) {
		t.Errorf("apply = %+v", res)
	}
	if f := docFeedOf(new(storeDoc(t)), 0); f.Tag != "world" {
		t.Errorf("feed 0's tag %q, want the operator's", f.Tag)
	}
}

// D204 (the design's "Apply"): a plan made stale by another
// writer is a 409 with the new list and its fingerprint, and writes nothing;
// the new plan applies. When the store moved after step 2's deletions ran,
// the 409 also names the deletions, which stand; and when it moved into an
// end state that fails validation, that is a 400 with the errors at the
// operator's lines, naming the deletions too.
func TestConfigRoutesApplyMoved(t *testing.T) {
	t.Run("before the apply", func(t *testing.T) {
		seedConfigFixture(t)
		base := routeOpen(t)
		mine := replaceOnce(t, base, "tag: news", "tag: world")
		p := wireOf[wirePlan](t, routePlan(t, base, mine), http.StatusOK)
		editFeed(t, 0, func(f *Feed) { f.Title = "Alpha" }) // the change's label moves
		before := storeDoc(t)

		rec := routeApply(t, base, mine, p.Plan)
		moved := wireOf[wirePlan](t, rec, http.StatusConflict)
		want := []wireChange{{
			Op: "~", Kind: "feed", Key: "0", Label: "Alpha", Fields: []wireField{{Name: "tag", Before: `"news"`, After: `"world"`}},
			Text: wireText{Subject: `feed 0 "Alpha"`, Fields: []string{"tag: news → world"}},
		}}
		if !reflect.DeepEqual(moved.Changes, want) || moved.Plan == p.Plan || len(moved.Plan) != 64 {
			t.Fatalf("409 = %s, want the new list %+v and its fingerprint", rec.Body, want)
		}
		if !strings.Contains(moved.Base, "title: Alpha\n") || moved.Error == "" || strings.Contains(rec.Body.String(), `"deleted"`) {
			t.Errorf("409 = %s, want the store now as the base, an error and no deletion", rec.Body)
		}
		if after := storeDoc(t); docJSON(t, &after) != docJSON(t, &before) {
			t.Errorf("a stale apply wrote:\n%s", docJSON(t, &after))
		}
		if res := wireOf[wireApplied](t, routeApply(t, base, mine, moved.Plan), http.StatusOK); res != (wireApplied{Applied: 1}) {
			t.Errorf("the new plan's apply = %+v", res)
		}
		if f := docFeedOf(new(storeDoc(t)), 0); f.Tag != "world" || f.Title != "Alpha" {
			t.Errorf("feed 0 = %+v, want the operator's tag and the other writer's title", f)
		}
	})

	t.Run("after the deletions", func(t *testing.T) {
		seedConfigFixture(t)
		f0 := reopenDB(t).Feeds()[0]
		putArticles(t, &Item{Feed: f0, Title: "a1"}, &Item{Feed: f0, Title: "a2"})
		base := routeOpen(t)
		mine := routeEdit(t, base, func(d *configDoc) {
			d.Feeds = slices.DeleteFunc(d.Feeds, func(f docFeed) bool { return *f.ID == 0 })
			docFeedOf(d, 1).Title = "Beta 2"
		})
		p := wireOf[wirePlan](t, routePlan(t, base, mine), http.StatusOK)
		wrote := false
		withFeedBatches(t, 1, func() {
			if !wrote {
				wrote = true
				editFeed(t, 1, func(f *Feed) { f.Tag = "sports" })
			}
		})

		moved := wireOf[wirePlan](t, routeApply(t, base, mine, p.Plan), http.StatusConflict)
		if !slices.Equal(moved.Deleted, []string{"Alpha & Co"}) {
			t.Errorf("deleted %q, want feed 0's", moved.Deleted)
		}
		want := []wireChange{{
			Op: "~", Kind: "feed", Key: "1", Label: "Beta 2", Fields: []wireField{{Name: "title", Before: `"Beta"`, After: `"Beta 2"`}},
			Text: wireText{Subject: `feed 1 "Beta 2"`, Fields: []string{"title: Beta → Beta 2"}},
		}}
		if !reflect.DeepEqual(moved.Changes, want) {
			t.Fatalf("the new list %+v, want %+v", moved.Changes, want)
		}
		if res := wireOf[wireApplied](t, routeApply(t, base, mine, moved.Plan), http.StatusOK); res != (wireApplied{Applied: 1}) {
			t.Errorf("the new plan's apply = %+v", res)
		}
		if f := docFeedOf(new(storeDoc(t)), 1); f.Title != "Beta 2" || f.Tag != "sports" {
			t.Errorf("feed 1 = %+v, want the operator's title and the other writer's tag", f)
		}
	})

	t.Run("into an invalid end state", func(t *testing.T) {
		seedConfigFixture(t)
		f0 := reopenDB(t).Feeds()[0]
		putArticles(t, &Item{Feed: f0, Title: "a1"}, &Item{Feed: f0, Title: "a2"})
		base := routeOpen(t)
		mine := routeEdit(t, base, func(d *configDoc) {
			d.Feeds = slices.DeleteFunc(d.Feeds, func(f docFeed) bool { return *f.ID == 0 })
			d.Feeds = append(d.Feeds, newFeed(nil, "Gamma", "https://c.example.com/feed"))
		})
		p := wireOf[wirePlan](t, routePlan(t, base, mine), http.StatusOK)
		added := false
		withFeedBatches(t, 1, func() {
			if !added {
				added = true
				seedFeed(t, reopenDB(t), &Feed{Title: "C", URL: "https://c.example.com/feed"})
			}
		})

		res := wireOf[wireErrors](t, routeApply(t, base, mine, p.Plan), http.StatusBadRequest)
		if !slices.Equal(res.Deleted, []string{"Alpha & Co"}) {
			t.Errorf("deleted %q, want feed 0's", res.Deleted)
		}
		// The error sits on whichever of the two entries validation meets
		// second; the other writer's feed has no line in the operator's text,
		// so a line, when there is one, is the new feed's URL.
		if len(res.Errors) != 1 || !strings.Contains(res.Errors[0].Message, `"https://c.example.com/feed" is listed twice`) ||
			!strings.Contains(res.Errors[0].Message, `"Gamma"`) {
			t.Fatalf("errors %+v, want the URL listed twice, naming the new feed", res.Errors)
		}
		if line := res.Errors[0].Line; line != 0 && line != lineHolding([]byte(mine), "url: https://c.example.com/feed") {
			t.Errorf("error at line %d, want none or the new feed's URL", line)
		}
	})
}

// deleteBothFeeds is an edit of the fixture's document y that deletes both
// feeds (feed 0, then feed 1, with branch 1's claim on it) and adds a watch
// rule, which step 3 writes after the deletions; and the plan that lists it.
func deleteBothFeeds(t *testing.T, y string) (mine string, p wirePlan) {
	t.Helper()
	mine = routeEdit(t, y, func(d *configDoc) {
		d.Feeds = nil
		docBranchOf(d, 1).Feeds = nil
		d.Watch["go"] = "title=/go/"
	})
	p = wireOf[wirePlan](t, routePlan(t, y, mine), http.StatusOK)
	var dels []string
	for _, c := range p.Changes {
		if c.Op == "-" {
			dels = append(dels, c.Kind+" "+c.Key)
		}
	}
	if !slices.Equal(dels, []string{"feed 0", "feed 1"}) {
		t.Fatalf("changes %+v, want feed 0's removal, then feed 1's", p.Changes)
	}
	return mine, p
}

// postApply posts an apply under rctx, the request's context, as a reader's
// fetch would send it.
func postApply(t *testing.T, rctx context.Context, base, mine, plan string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(rctx, "POST", "/api/config/apply", strings.NewReader(routeBody(t, "base", base, "yaml", mine, "plan", plan)))
	req.Host = "localhost"
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	newMux().ServeHTTP(rec, req)
	return rec
}

// D204 (D50's precedent): the apply outlives its
// request. A request cancelled between two batches of the second feed's
// deletion (a reload, a closed tab, a proxy's read timeout) cuts nothing:
// the deletion finishes and step 3 writes the rest, so no deletion stands
// with the rest of the confirmed list silently not applied.
func TestConfigRoutesApplyOutlivesRequest(t *testing.T) {
	seedConfigFixture(t)
	f1 := reopenDB(t).Feeds()[1]
	putArticles(t, &Item{Feed: f1, Title: "b1"}, &Item{Feed: f1, Title: "b2"})
	y := routeOpen(t)
	mine, p := deleteBothFeeds(t, y)
	reqCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	withFeedBatches(t, 1, cancel)

	res := wireOf[wireApplied](t, postApply(t, reqCtx, y, mine, p.Plan), http.StatusOK)
	if res != (wireApplied{Deleted: 2, Applied: 2}) {
		t.Errorf("apply = %+v, want both feeds deleted and the other 2 changes applied", res)
	}
	if reqCtx.Err() == nil {
		t.Fatal("the request was never cancelled: the test cut nothing")
	}
	after := storeDoc(t)
	if len(after.Feeds) != 0 || after.Watch["go"] != "title=/go/" {
		t.Errorf("the store after the apply:\n%s\nwant no feed and the watch rule go", docJSON(t, &after))
	}
	if n := len(feedArticles(t, 1)); n != 0 {
		t.Errorf("%d of feed 1's articles left", n)
	}
}

// D204: a branch deletion cut partway leaves the
// branch out of the document with hits left; the failure's error, and its
// WARN line, say how to finish it.
func TestConfigRoutesApplyCutBranchDeletion(t *testing.T) {
	seedConfigFixture(t)
	fileInBranch(t, 2, 3)
	y := routeOpen(t)
	mine := routeEdit(t, y, func(d *configDoc) {
		d.Categories = slices.DeleteFunc(d.Categories, func(b categoryConfig) bool { return *b.ID == 2 })
	})
	p := wireOf[wirePlan](t, routePlan(t, y, mine), http.StatusOK)
	release := func() {}
	withCategoryBatches(t, 1, func() { release = holdStoreLock(t) })
	t.Cleanup(func() { release() })
	logs := captureLogs(t)

	rec := postApply(t, context.Background(), y, mine, p.Plan)
	release()
	const hint = `category 2 "Spain" was partly deleted and no longer shows in the configuration: finish it with drr category rm 2`
	got := wireOf[wireFailed](t, rec, http.StatusConflict)
	if got.Error != msgLockContention+"\n"+hint || len(got.Deleted) != 0 {
		t.Errorf("answer %+v, want the lock's message, then the hint", got)
	}
	if l := logs.String(); !strings.Contains(l, "level=WARN") || !strings.Contains(l, "drr category rm 2") {
		t.Errorf("logs:\n%s\nwant a WARN line with the hint", l)
	}
}

// D204: an apply that stops on a failure after step 2 deleted
// something (here the store locked by another process between two batches of
// the second feed's deletion) answers as writeErr classifies the failure,
// the store busy's 409, with the labels of the deletions that finished,
// which stand, in the body and in a WARN line, for a client gone meanwhile.
func TestConfigRoutesApplyStoppedKeepsDeleted(t *testing.T) {
	seedConfigFixture(t)
	f1 := reopenDB(t).Feeds()[1]
	putArticles(t, &Item{Feed: f1, Title: "b1"}, &Item{Feed: f1, Title: "b2"})
	y := routeOpen(t)
	mine, p := deleteBothFeeds(t, y)
	release := func() {}
	withFeedBatches(t, 1, func() { release = holdStoreLock(t) })
	logs := captureLogs(t)

	rec := postApply(t, context.Background(), y, mine, p.Plan)
	release()
	got := wireOf[wireFailed](t, rec, http.StatusConflict)
	if !slices.Equal(got.Deleted, []string{"Alpha & Co"}) || got.Error != msgLockContention {
		t.Errorf("answer %+v, want the lock's message and feed 0's label", got)
	}
	if l := logs.String(); !strings.Contains(l, "level=WARN") || !strings.Contains(l, "stopped after deleting") || !strings.Contains(l, "Alpha & Co") {
		t.Errorf("logs:\n%s\nwant a WARN line naming feed 0", l)
	}
	after := storeDoc(t)
	if docFeedOf(&after, 0) != nil || docFeedOf(&after, 1) == nil || mapHas(after.Watch, "go") {
		t.Errorf("the store after the stop:\n%s\nwant feed 0 gone, feed 1 kept and no watch rule go", docJSON(t, &after))
	}
}

// The labels of the deletions that stand are written as the change list
// writes a text in a list (displayText), so the dialog shows them as the
// terminal's list would: quoted where bare they would read as something else
// or hide text.
func TestDeletedLabels(t *testing.T) {
	got := deletedLabels([]configChange{{Label: "Alpha & Co"}, {Label: "News, daily"}, {Label: "evil\u202Etxt"}})
	if want := []string{"Alpha & Co", `"News, daily"`, `"evil\u202etxt"`}; !slices.Equal(got, want) {
		t.Errorf("deletedLabels = %q, want %q", got, want)
	}
	if got := deletedLabels(nil); got != nil {
		t.Errorf("deletedLabels(nil) = %q, want nil", got)
	}
}

// D204: the apply's error answers the store cannot be made to
// give over a route without a seam between step 2 and planning again. A
// store that moved and could not be planned again (replan under a
// cancelled ctx: errPlanMoved, no plan) is a 500, never a nil plan
// dereferenced; the store busy, moved or not, is writeErr's 409, which has
// no changes. Both carry the deletions that finished.
func TestConfigRoutesApplyErrorAnswers(t *testing.T) {
	seedConfigFixture(t)
	y := routeOpen(t)
	base, err := decodeEditDoc([]byte(y))
	if err != nil {
		t.Fatal(err)
	}
	mine := routeEdit(t, y, func(d *configDoc) { docFeedOf(d, 1).Title = "Beta 2" })
	mineDoc, err := decodeEditDoc([]byte(mine))
	if err != nil {
		t.Fatal(err)
	}
	done := []configChange{{Op: '-', Kind: "feed", Key: "0", Label: "Alpha & Co"}}
	gone, cancel := context.WithCancel(ctx)
	cancel()
	res, err := (&configApplied{Deleted: done}).replan(gone, base, mineDoc)
	if !errors.Is(err, errPlanMoved) || res.Plan != nil {
		t.Fatalf("replan under a cancelled ctx = plan %v, %v; want errPlanMoved and no plan", res.Plan, err)
	}
	answer := func(res *configApplied, err error) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		writeApplyErr(rec, httptest.NewRequest("POST", "/api/config/apply", nil), res, err, []byte(mine), mineDoc)
		return rec
	}
	captureLogs(t)

	got := wireOf[wireFailed](t, answer(res, err), http.StatusInternalServerError)
	if !slices.Equal(got.Deleted, []string{"Alpha & Co"}) || !strings.Contains(got.Error, errPlanMoved.Error()) {
		t.Errorf("no plan to show: %+v, want the moved store's error and feed 0's label", got)
	}
	for _, busy := range []error{engine.ErrBusy, fmt.Errorf("%w: %w", errPlanMoved, engine.ErrBusy)} {
		got := wireOf[wireFailed](t, answer(&configApplied{Deleted: done}, busy), http.StatusConflict)
		if got.Error != msgLockContention || !slices.Equal(got.Deleted, []string{"Alpha & Co"}) {
			t.Errorf("busy (%v): %+v, want the lock's message and feed 0's label", busy, got)
		}
	}
}

// D204 (the design's "The change list": an error names its entry
// and its YAML line): a syntax error, an unknown member, a value of the
// wrong type and every validation error each come back with the line of the
// operator's text it concerns, from the plan and from the apply; a store
// that dropped an earlier entry does not shift the lines; a base that does
// not decode is named as the base's, with no line (its lines are not the
// operator's text's).
func TestConfigRoutesErrorsCarryLines(t *testing.T) {
	seedConfigFixture(t)
	y := routeOpen(t)
	// at is the line of text holding sub; feedAt the line of the feed entry
	// with id, which an error about the entry as a whole points at.
	at := func(sub string) func(text string) int {
		return func(text string) int {
			t.Helper()
			n := lineHolding([]byte(text), sub)
			if n == 0 {
				t.Fatalf("no line holds %q", sub)
			}
			return n
		}
	}
	feedAt := func(id string) func(text string) int {
		return func(text string) int {
			t.Helper()
			lines := strings.Split(text, "\n")
			feeds := slices.Index(lines, "feeds:")
			if feeds < 0 {
				t.Fatal("the document has no feeds")
			}
			for i := feeds + 1; i < len(lines); i++ {
				if lines[i] == "  - id: "+id {
					return i + 1
				}
			}
			t.Fatalf("no feed entry with id %s", id)
			return 0
		}
	}
	type wantErr struct {
		line func(text string) int // nil: any line
		msg  string
	}
	for _, tc := range []struct {
		name, mine string
		want       []wantErr
	}{
		{"syntax", replaceOnce(t, y, "tag: news", "tag: [news"), []wantErr{{}}},
		{"unknown member", replaceOnce(t, y, "    tag: news\n", "    tag: news\n    colour: red\n"),
			[]wantErr{{at("colour: red"), `unknown member "colour"`}}},
		{"wrong type", replaceOnce(t, y, "dedup_days: 45", "dedup_days: many"), []wantErr{{at("dedup_days: many"), "want an integer"}}},
		{"every validation error", replaceOnce(t, replaceOnce(t, y, "recipe: read", "recipe: nope"), "dedup_days: 45", "dedup_days: -5"),
			[]wantErr{{at("dedup_days: -5"), "dedup_days -5 is invalid"}, {feedAt("0"), `feed 0 "Alpha & Co": recipe "nope" does not exist`}}},
		// The merge refuses it before the end state is judged, at the
		// second entry's line.
		{"an id twice", routeEdit(t, y, func(d *configDoc) { docFeedOf(d, 1).ID = new(0) }), []wantErr{{func(text string) int { return at("title: Beta")(text) - 1 }, `feed 0 "Beta": id 0 is listed twice`}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, route := range []string{"plan", "apply"} {
				rec := routePlan(t, y, tc.mine)
				if route == "apply" {
					rec = routeApply(t, y, tc.mine, changesFingerprint(nil))
				}
				got := wireOf[wireErrors](t, rec, http.StatusBadRequest)
				if len(got.Errors) != len(tc.want) || got.Deleted != nil {
					t.Fatalf("%s: %s, want %d errors", route, rec.Body, len(tc.want))
				}
				for i, w := range tc.want {
					e := got.Errors[i]
					if w.line == nil {
						// The parser's own "line N: " is the line's, not
						// the message's: the error does not say it twice.
						if e.Line <= 0 || e.Message == "" || strings.HasPrefix(e.Message, "line ") {
							t.Errorf("%s: error %+v, want a line and a message without it", route, e)
						}
						continue
					}
					if line := w.line(tc.mine); e.Line != line || !strings.Contains(e.Message, w.msg) {
						t.Errorf("%s: error %d = %+v, want line %d holding %q", route, i, e, line, w.msg)
					}
				}
				for _, e := range got.Errors {
					if !strings.Contains(got.Error, e.Message) {
						t.Errorf("%s: error %q does not hold %q", route, got.Error, e.Message)
					}
				}
			}
		})
	}
	if before := storeDoc(t); docFeedOf(&before, 0).Recipe != "read" {
		t.Fatalf("a refused apply wrote")
	}

	// The store removed feed 0, which the text left as it was: the merged
	// document's first feed is the text's second, and the line is its own.
	if _, err := removeFeed(ctx, 0, nil); err != nil {
		t.Fatal(err)
	}
	mine := replaceOnce(t, y, "    url: https://b.example.com/feed\n", "    url: https://b.example.com/feed\n    recipe: nope\n")
	got := wireOf[wireErrors](t, routePlan(t, y, mine), http.StatusBadRequest)
	if line := feedAt("1")(mine); len(got.Errors) != 1 || got.Errors[0].Line != line || !strings.Contains(got.Errors[0].Message, `feed 1 "Beta"`) {
		t.Errorf("errors %+v, want feed 1's at line %d", got.Errors, line)
	}

	// The base does not decode: one error, named as the base's, at no line.
	got = wireOf[wireErrors](t, routePlan(t, "version: [", y), http.StatusBadRequest)
	if len(got.Errors) != 1 || got.Errors[0].Line != 0 || !strings.HasPrefix(got.Errors[0].Message, "the base document: ") {
		t.Errorf("a broken base: %+v, want one error naming the base, with no line", got)
	}
	// An id twice in the base: named as the base's, at no line of the text.
	twice := routeEdit(t, y, func(d *configDoc) { docFeedOf(d, 1).ID = new(0) })
	got = wireOf[wireErrors](t, routePlan(t, twice, y), http.StatusBadRequest)
	if len(got.Errors) != 1 || got.Errors[0].Line != 0 || got.Errors[0].Message != `the base document: feed 0 "Beta": id 0 is listed twice` {
		t.Errorf("a base with an id twice: %+v, want one error naming the base, with no line", got)
	}
}

// D204, D114, D200, D202 (the design's "Command authority"): over
// HTTP a document may name a shell command only where the store already
// holds it, with the scopes the store pairs it with. A new command or a new
// grant is a 400 naming the CLI command that makes it, from the plan and
// from the apply, and nothing is written; deleting the only feed holding a
// command while adding another with it is refused before any deletion runs.
// A stored command reused on a host its feed already fetches passes, and the
// apply's write session judges it live.
func TestConfigRoutesRefuseNewCommand(t *testing.T) {
	seedConfigFixture(t)
	seedFeed(t, reopenDB(t), &Feed{Title: "Holder", URL: "https://h.example.com/feed", Ingest: "cmd-h"})
	storeGrant(t, "granted", []string{"tg"}, "cmd-g")
	y := routeOpen(t)
	holder := func(d *configDoc) *docFeed {
		for i := range d.Feeds {
			if d.Feeds[i].URL == "https://h.example.com/feed" {
				return &d.Feeds[i]
			}
		}
		t.Fatal("no holder feed in the document")
		return nil
	}
	for _, tc := range []struct {
		name, msg, cli string
		edit           func(d *configDoc)
	}{
		{"a new feed's ingest", `new feed "N": ingest "echo zz" is a new shell command`, "(drr feed add -i)", func(d *configDoc) {
			d.Feeds = append(d.Feeds, newFeed(nil, "N", "https://n.example.com/feed"))
			d.Feeds[len(d.Feeds)-1].Ingest = "echo zz"
		}},
		{"a feed's new pipe step", `feed 0 "Alpha & Co": pipe step "zzstep" is a new shell command`, "(drr feed upd -p)", func(d *configDoc) {
			docFeedOf(d, 0).Pipe = []string{"#sanitize", "zzstep"}
		}},
		{"a recipe's new ingest", `recipe "read": ingest "zzingest" is a new shell command`, "(drr recipe set", func(d *configDoc) {
			r := d.Recipes["read"]
			r.Ingest = "zzingest"
			d.Recipes["read"] = r
		}},
		{"a new grant", `secret scope "tg" is a new grant for the shell command "cmd-h"`, "(drr feed upd", func(d *configDoc) {
			holder(d).Secrets = []string{"tg"}
		}},
		{"the holder deleted and its command added", `new feed "N": ingest "cmd-h" is a new shell command`, "(drr feed add -i)", func(d *configDoc) {
			h := holder(d)
			d.Feeds = slices.DeleteFunc(d.Feeds, func(f docFeed) bool { return f.URL == h.URL })
			d.Feeds = append(d.Feeds, newFeed(nil, "N", "https://n.example.com/feed"))
			d.Feeds[len(d.Feeds)-1].Ingest = "cmd-h"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mine := routeEdit(t, y, tc.edit)
			before := storeDoc(t)
			for _, rec := range []*httptest.ResponseRecorder{routePlan(t, y, mine), routeApply(t, y, mine, changesFingerprint(nil))} {
				got := wireOf[wireErrors](t, rec, http.StatusBadRequest)
				if len(got.Errors) != 1 || !strings.Contains(got.Errors[0].Message, tc.msg) || !strings.Contains(got.Errors[0].Message, tc.cli) ||
					got.Errors[0].Line <= 0 {
					t.Errorf("errors %+v, want one at its line holding %q and %q", got.Errors, tc.msg, tc.cli)
				}
			}
			if after := storeDoc(t); docJSON(t, &after) != docJSON(t, &before) {
				t.Errorf("a refused edit wrote:\n%s", docJSON(t, &after))
			}
		})
	}

	// The holder's command on a new feed of the holder's host, beside the
	// holder, plans and applies.
	mine := routeEdit(t, y, func(d *configDoc) {
		d.Feeds = append(d.Feeds, newFeed(nil, "H2", "https://h.example.com/other"))
		d.Feeds[len(d.Feeds)-1].Ingest = "cmd-h"
	})
	p := wireOf[wirePlan](t, routePlan(t, y, mine), http.StatusOK)
	if res := wireOf[wireApplied](t, routeApply(t, y, mine, p.Plan), http.StatusOK); res != (wireApplied{Applied: 1}) {
		t.Errorf("apply = %+v", res)
	}
}

// D204: the YAML arrives over HTTP, so a
// document with aliases (a billion laughs), a merge key, a non-string key or
// nesting past 64 levels is refused before anything is expanded, as yaml or
// as base, from the plan and from the apply: a fast 400, the operator's text's
// at its line, the base's named as the base's with no line. A body over the
// routes' cap (maxEditBody) is a 413. Nothing is written.
func TestConfigRoutesRefuseHostileYAML(t *testing.T) {
	seedConfigFixture(t)
	y := routeOpen(t)
	before := storeDoc(t)
	laughs := "version: 1\na: &a [x, x, x, x, x, x, x, x, x]\n"
	prev := "a"
	for _, n := range []string{"b", "c", "d", "e", "f", "g", "h", "i"} {
		laughs += n + ": &" + n + " [" + strings.TrimSuffix(strings.Repeat("*"+prev+", ", 9), ", ") + "]\n"
		prev = n
	}
	deep := "version: 1\n"
	for i := range 65 {
		deep += strings.Repeat("  ", i) + "k:\n"
	}
	deep += strings.Repeat("  ", 65) + "v: 1\n"
	for _, tc := range []struct{ name, doc, msg string }{
		{"a billion laughs", laughs, "anchors are not allowed"},
		{"an alias", "version: 1\nfeeds: &f []\nwatch: *f\n", "anchors are not allowed"},
		{"a merge key", "version: 1\nrecipes:\n  r:\n    <<: {pipe: [\"#sanitize\"]}\n", "merge keys"},
		{"a non-string key", "version: 1\n1: x\n", "keys must be strings"},
		{"65 levels", deep, "nesting deeper"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, side := range []string{"yaml", "base"} {
				base, mine := y, tc.doc
				if side == "base" {
					base, mine = tc.doc, y
				}
				for _, route := range []string{"plan", "apply"} {
					start := time.Now()
					rec := routePlan(t, base, mine)
					if route == "apply" {
						rec = routeApply(t, base, mine, changesFingerprint(nil))
					}
					if took := time.Since(start); took > 5*time.Second {
						t.Errorf("%s as %s: %s took %v", tc.name, side, route, took)
					}
					got := wireOf[wireErrors](t, rec, http.StatusBadRequest)
					lined := side == "yaml"
					if len(got.Errors) != 1 || (got.Errors[0].Line > 0) != lined || !strings.Contains(got.Errors[0].Message, tc.msg) ||
						lined == strings.HasPrefix(got.Errors[0].Message, "the base document: ") {
						t.Errorf("%s as %s: %s = %+v, want one error holding %q, at its line only as yaml", tc.name, side, route, got.Errors, tc.msg)
					}
				}
			}
		})
	}
	big := strings.Repeat("#", maxEditBody)
	for _, rec := range []*httptest.ResponseRecorder{routePlan(t, y, big), routeApply(t, y, big, changesFingerprint(nil))} {
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Errorf("a body over the cap = %d (%.200s), want 413", rec.Code, rec.Body)
		}
	}
	if after := storeDoc(t); docJSON(t, &after) != docJSON(t, &before) {
		t.Errorf("a refused document wrote:\n%s", docJSON(t, &after))
	}
}

// D204: finding an error's line parses the operator's whole text
// again, so the errors view spends at most errorLinesBudget bytes of it: a
// long document with many errors gets every error, the first ones at their
// lines and the rest by their messages alone, which name their entries. The
// document stays under the routes' 1 MiB a document (maxEditDoc).
func TestConfigRoutesErrorLinesBounded(t *testing.T) {
	seedConfigFixture(t)
	y := routeOpen(t)
	var b strings.Builder
	b.WriteString(y)
	b.WriteString(strings.Repeat("# padding: a long document\n", (900<<10)/27))
	const broken = 40
	for i := range broken {
		b.WriteString("  - title: Broken " + strconv.Itoa(i) + "\n    url: not a url " + strconv.Itoa(i) + "\n")
	}
	mine := b.String()
	if len(mine) > maxEditDoc {
		t.Fatalf("the document is %d bytes, over the routes' %d", len(mine), maxEditDoc)
	}
	lined := errorLinesBudget / len(mine)
	if lined < 1 || lined >= broken {
		t.Fatalf("%d errors would get lines, want some but not all %d", lined, broken)
	}
	got := wireOf[wireErrors](t, routePlan(t, y, mine), http.StatusBadRequest)
	if len(got.Errors) != broken {
		t.Fatalf("%d errors, want %d", len(got.Errors), broken)
	}
	for i, e := range got.Errors {
		want := 0
		if i < lined {
			want = lineHolding([]byte(mine), "url: not a url "+strconv.Itoa(i)) // Broken 1 before Broken 10
		}
		if e.Line != want || !strings.Contains(e.Message, `new feed "Broken `+strconv.Itoa(i)+`"`) {
			t.Errorf("error %d = %+v, want line %d naming its feed", i, e, want)
		}
	}
}

// padTo is doc with a comment line added that makes it size bytes long.
func padTo(t *testing.T, doc string, size int) string {
	t.Helper()
	if !strings.HasSuffix(doc, "\n") {
		doc += "\n"
	}
	if n := size - len(doc) - 2; n < 0 {
		t.Fatalf("the document is %d bytes, over %d", len(doc), size)
	} else {
		doc += "#" + strings.Repeat("x", n) + "\n"
	}
	return doc
}

// D223: the plan and the apply read at most 1 MiB of each document,
// the base and the operator's text: one larger is a 413 whose message names
// the limit, before either is parsed, and nothing is written. The reader
// posts the whole text on every live check, and a parse grows the server by
// about 90 times the text, so the routes keep no more than a real store's
// document needs. A document of exactly 1 MiB still plans and applies.
func TestConfigRoutesCapEachDocument(t *testing.T) {
	seedConfigFixture(t)
	y := routeOpen(t)
	before := storeDoc(t)
	over := padTo(t, y, 1<<20+1)
	// A body over the routes' cap (maxEditBody) names the document's limit
	// too, the one the operator can act on, not the body's.
	for _, tc := range []struct{ side, base, yaml, msg string }{
		{"yaml", y, over, "the document is over 1 MiB, the limit of a configuration edit"},
		{"base", over, y, "the base document is over 1 MiB, the limit of a configuration edit"},
		{"a body over the cap", y, padTo(t, y, 5<<20), "the document is over 1 MiB, the limit of a configuration edit"},
	} {
		for _, route := range []string{"plan", "apply"} {
			rec := routePlan(t, tc.base, tc.yaml)
			if route == "apply" {
				rec = routeApply(t, tc.base, tc.yaml, changesFingerprint(nil))
			}
			if got := wireOf[wireFailed](t, rec, http.StatusRequestEntityTooLarge); got.Error != tc.msg {
				t.Errorf("%s over the limit: %s = %q, want %q", tc.side, route, got.Error, tc.msg)
			}
		}
	}
	if after := storeDoc(t); docJSON(t, &after) != docJSON(t, &before) {
		t.Errorf("a refused document wrote:\n%s", docJSON(t, &after))
	}

	mine := padTo(t, routeEdit(t, y, func(d *configDoc) { docFeedOf(d, 1).Tag = "capped" }), 1<<20)
	p := wireOf[wirePlan](t, routePlan(t, padTo(t, y, 1<<20), mine), http.StatusOK)
	if len(p.Changes) != 1 || p.Changes[0].Key != "1" {
		t.Fatalf("a document of 1 MiB plans %+v, want the tag's change", p.Changes)
	}
	if res := wireOf[wireApplied](t, routeApply(t, padTo(t, y, 1<<20), mine, p.Plan), http.StatusOK); res != (wireApplied{Applied: 1}) {
		t.Errorf("apply = %+v", res)
	}
}

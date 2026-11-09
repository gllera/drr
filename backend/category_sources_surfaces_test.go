package main

import (
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"drr/engine"
	"drr/internal/jsonx"
)

// The category sources through the routes, the overview, the CLI, MCP and
// export/import (D137).

// feedIDOf is the id of the seeded feed with url.
func feedIDOf(t *testing.T, url string) int {
	t.Helper()
	for id, f := range openDB(t).Feeds() {
		if f.URL == url {
			return id
		}
	}
	t.Fatalf("no feed %q", url)
	return -1
}

func overviewCategories(t *testing.T) []categoryView {
	t.Helper()
	rec := doReq(t, newMux(), "GET", "/api/overview", "")
	var v overviewView
	if err := jsonx.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("decode overview: %v", err)
	}
	return v.Categories
}

func TestCategoryRoutesCarrySources(t *testing.T) {
	seedFeeds(t, feedOf("A", "x", "https://a.example.com/feed"))
	id := feedIDOf(t, "https://a.example.com/feed")
	mux := newMux()
	body := fmt.Sprintf(`{"name":"deals","tags":["ofertas"],"feeds":[%d]}`, id)
	if rec := doReq(t, mux, "POST", "/api/categories", body); rec.Code != http.StatusOK {
		t.Fatalf("POST = %d %s", rec.Code, rec.Body)
	}
	check := func(wantTags []string, wantFeeds []int64) {
		t.Helper()
		cats := overviewCategories(t)
		if len(cats) != 1 || !slices.Equal(cats[0].Tags, wantTags) || !slices.Equal(cats[0].Feeds, wantFeeds) {
			t.Fatalf("overview = %+v, want tags %v feeds %v", cats, wantTags, wantFeeds)
		}
	}
	check([]string{"ofertas"}, []int64{int64(id)})
	if rec := doReq(t, mux, "PUT", "/api/categories/0", `{"name":"offers"}`); rec.Code != 200 {
		t.Fatalf("PUT name = %d %s", rec.Code, rec.Body)
	}
	check([]string{"ofertas"}, []int64{int64(id)})
	if rec := doReq(t, mux, "PUT", "/api/categories/0", `{"tags":[]}`); rec.Code != 200 {
		t.Fatalf("PUT tags [] = %d %s", rec.Code, rec.Body)
	}
	check([]string{}, []int64{int64(id)})
	if rec := doReq(t, mux, "GET", "/api/overview", ""); !strings.Contains(rec.Body.String(), `"tags":[]`) {
		t.Fatalf("an empty list is not []: %s", rec.Body)
	}

	if rec := doReq(t, mux, "POST", "/api/categories", `{"name":"other","feeds":[`+fmt.Sprint(id)+`]}`); rec.Code != 400 ||
		!strings.Contains(rec.Body.String(), fmt.Sprintf(`feed %d is already a source of \"offers\"`, id)) {
		t.Fatalf("claimed feed = %d %s", rec.Code, rec.Body)
	}
	if rec := doReq(t, mux, "POST", "/api/categories", `{"name":"o2","tags":["t"]}`); rec.Code != 200 {
		t.Fatal(rec.Body)
	}
	if rec := doReq(t, mux, "PUT", "/api/categories/0", `{"tags":["t"]}`); rec.Code != 400 ||
		!strings.Contains(rec.Body.String(), `tag \"t\" is already a source of \"o2\"`) {
		t.Fatalf("claimed tag = %d %s", rec.Code, rec.Body)
	}
	if rec := doReq(t, mux, "PUT", "/api/categories/0", `{"tags":["a//b"]}`); rec.Code != 400 {
		t.Fatalf("a//b = %d %s", rec.Code, rec.Body)
	}
	if rec := doReq(t, mux, "PUT", "/api/categories/0", `{"tags":[""]}`); rec.Code != 400 || !strings.Contains(rec.Body.String(), "a tag source cannot be empty") {
		t.Fatalf("empty tag = %d %s", rec.Code, rec.Body)
	}
	if rec := doReq(t, mux, "PUT", "/api/categories/0", `{"tags":["x","x"]}`); rec.Code != 400 || !strings.Contains(rec.Body.String(), `tag \"x\" is listed twice`) {
		t.Fatalf("twice = %d %s", rec.Code, rec.Body)
	}
	// A missing feed is the request's mistake (400); the branch's 404 stays.
	if rec := doReq(t, mux, "PUT", "/api/categories/0", `{"feeds":[99]}`); rec.Code != 400 || !strings.Contains(rec.Body.String(), "category source feed 99") {
		t.Fatalf("missing feed = %d %s", rec.Code, rec.Body)
	}
	if rec := doReq(t, mux, "PUT", "/api/categories/9", `{"tags":["z"]}`); rec.Code != 404 {
		t.Fatalf("missing branch = %d %s", rec.Code, rec.Body)
	}
}

func TestMCPSetCategorySources(t *testing.T) {
	seedFeeds(t, feedOf("A", "x", "https://a.example.com/feed"))
	id := int64(feedIDOf(t, "https://a.example.com/feed"))
	cs := mcpSessionWith(t, addCategoryTools)
	var set setCategoryOut
	if e := callConfig(t, cs, "drr_set_category", map[string]any{"name": "deals", "tags": []string{"ofertas"}, "feeds": []int64{id}}, &set); e != "" {
		t.Fatal(e)
	}
	if !slices.Equal(set.Tags, []string{"ofertas"}) || !slices.Equal(set.Feeds, []int64{id}) {
		t.Fatalf("set = %+v", set.mcpCategory)
	}
	list := func() mcpCategory {
		t.Helper()
		var out listCategoriesOut
		if e := callConfig(t, cs, "drr_list_categories", nil, &out); e != "" {
			t.Fatal(e)
		}
		return out.Categories[0]
	}
	if e := callConfig(t, cs, "drr_set_category", map[string]any{"id": set.ID, "description": "d"}, nil); e != "" {
		t.Fatal(e)
	}
	if c := list(); !slices.Equal(c.Tags, []string{"ofertas"}) || !slices.Equal(c.Feeds, []int64{id}) {
		t.Fatalf("absent fields changed the sources: %+v", c)
	}
	if e := callConfig(t, cs, "drr_set_category", map[string]any{"id": set.ID, "tags": []string{}}, nil); e != "" {
		t.Fatal(e)
	}
	if c := list(); len(c.Tags) != 0 || !slices.Equal(c.Feeds, []int64{id}) {
		t.Fatalf("[] did not clear only the tags: %+v", c)
	}
	if e := callConfig(t, cs, "drr_set_category", map[string]any{"id": set.ID, "tags": []string{"a//b"}}, nil); e == "" {
		t.Fatal("a bad tag was accepted")
	}
}

func TestCategoryCLISources(t *testing.T) {
	seedFeeds(t, feedOf("A", "x", "https://a.example.com/feed"))
	id := feedIDOf(t, "https://a.example.com/feed")
	if _, err := runCategory(t, "add", "deals", "--tags=ofertas,chollos", fmt.Sprintf("--feeds=%d", id)); err != nil {
		t.Fatal(err)
	}
	got := categoryLs(t)
	if len(got) != 1 || !slices.Equal(got[0].Tags, []string{"chollos", "ofertas"}) || !slices.Equal(got[0].Feeds, []int64{int64(id)}) {
		t.Fatalf("ls = %+v", got)
	}
	if _, err := runCategory(t, "set", "0", "--description", "d"); err != nil {
		t.Fatal(err)
	}
	if got = categoryLs(t); len(got[0].Tags) != 2 || len(got[0].Feeds) != 1 {
		t.Fatalf("set without the flags changed the sources: %+v", got)
	}
	if _, err := runCategory(t, "set", "0", "--tags="); err != nil {
		t.Fatal(err)
	}
	if got = categoryLs(t); len(got[0].Tags) != 0 || len(got[0].Feeds) != 1 {
		t.Fatalf("--tags= : %+v", got)
	}
	if _, err := runCategory(t, "set", "0", "--feeds=x"); err == nil {
		t.Fatal("--feeds=x accepted")
	}
}

func TestExportImportCarriesSources(t *testing.T) {
	seedFeeds(t,
		feedOf("A", "x", "https://a.example.com/feed"),
		feedOf("B", "y", "https://b.example.com/feed"))
	a := feedIDOf(t, "https://a.example.com/feed")
	if _, err := runCategory(t, "add", "deals", "--tags=ofertas", fmt.Sprintf("--feeds=%d", a)); err != nil {
		t.Fatal(err)
	}
	doc, raw := exportDoc(t)
	if len(doc.Categories) != 1 || !slices.Equal(doc.Categories[0].Tags, []string{"ofertas"}) ||
		!slices.Equal(doc.Categories[0].Feeds, []string{"https://a.example.com/feed"}) {
		t.Fatalf("export = %+v", doc.Categories)
	}
	setupEmptyDB(t)
	if err := importDoc(raw); err != nil {
		t.Fatal(err)
	}
	again, _ := exportDoc(t)
	if len(again.Categories) != 1 || !sameBranch(again.Categories[0], doc.Categories[0]) {
		t.Fatalf("round trip: %+v then %+v", doc.Categories, again.Categories)
	}
	if got := categoryLs(t); len(got[0].Feeds) != 1 {
		t.Fatalf("ls = %+v", got)
	}
	// A source moves between branches in one document.
	moved := `{"version":1,"categories":[{"path":"deals","tags":[]},{"path":"more","tags":["ofertas"]}],"feeds":[]}`
	if err := importDoc(moved); err != nil {
		t.Fatalf("move: %v", err)
	}
	got, _ := exportDoc(t)
	if len(got.Categories) != 2 || len(got.Categories[0].Tags) != 0 || !slices.Equal(got.Categories[1].Tags, []string{"ofertas"}) {
		t.Fatalf("after the move: %+v", got.Categories)
	}
}

func TestImportRefusesASourceClaimedTwice(t *testing.T) {
	setupEmptyDB(t)
	gen0, ctv0 := treeStamp(t)
	doc := `{"version":1,"categories":[{"path":"a","tags":["ofertas"]},{"path":"b","tags":["ofertas"]}],"feeds":[{"title":"F","url":"https://f.example.com/feed"}]}`
	err := importDoc(doc)
	if err == nil || !strings.Contains(err.Error(), `tag "ofertas" is already a source of "a"`) {
		t.Fatalf("import = %v", err)
	}
	if gen, ctv := treeStamp(t); gen != gen0 || ctv != ctv0 || len(openDB(t).Feeds()) != 0 || len(categoryLs(t)) != 0 {
		t.Fatal("a refused import wrote")
	}
	// A live branch the document does not move it off keeps its claim.
	if _, err := runCategory(t, "add", "live", "--tags=t"); err != nil {
		t.Fatal(err)
	}
	err = importDoc(`{"version":1,"categories":[{"path":"b","tags":["t"]}],"feeds":[]}`)
	if err == nil || !strings.Contains(err.Error(), `tag "t" is already a source of "live"`) {
		t.Fatalf("import = %v", err)
	}
	if got := categoryLs(t); len(got) != 1 {
		t.Fatalf("ls = %+v", got)
	}
}

func TestImportRefusesAnUnknownFeedSource(t *testing.T) {
	setupEmptyDB(t)
	gen0, ctv0 := treeStamp(t)
	err := importDoc(`{"version":1,"categories":[{"path":"deals","feeds":["https://a.example.com/feed"]}],"feeds":[]}`)
	want := `category "deals": feed source "https://a.example.com/feed" is no feed of the store or the document`
	if err == nil || err.Error() != want {
		t.Fatalf("import = %v, want %q", err, want)
	}
	if gen, ctv := treeStamp(t); gen != gen0 || ctv != ctv0 || len(categoryLs(t)) != 0 {
		t.Fatal("a refused import wrote")
	}
}

// A feed URL listed twice in one branch is "listed twice", worded like a
// repeated tag, not a claim by another branch (D137).
func TestImportRefusesARepeatedFeedSource(t *testing.T) {
	setupEmptyDB(t)
	err := importDoc(`{"version":1,"categories":[{"path":"deals","feeds":["https://a.example.com/feed","https://a.example.com/feed"]}],"feeds":[{"title":"A","url":"https://a.example.com/feed"}]}`)
	want := `category "deals": feed "https://a.example.com/feed" is listed twice`
	if err == nil || err.Error() != want {
		t.Fatalf("import = %v, want %q", err, want)
	}
}

// A refused source is errValidation everywhere: the helpers, the CLI's exit
// code 4 and, over HTTP, a 400; a missing branch stays a 404 (D137).
func TestCategorySourceRefusalsAreValidation(t *testing.T) {
	seedFeeds(t, feedOf("A", "x", "https://a.example.com/feed"))
	id := feedIDOf(t, "https://a.example.com/feed")
	if _, err := runCategory(t, "add", "held", "--tags=t", fmt.Sprintf("--feeds=%d", id)); err != nil {
		t.Fatal(err)
	}
	if _, err := runCategory(t, "add", "other"); err != nil {
		t.Fatal(err)
	}
	many := make([]string, engine.MaxCategorySources+1)
	for i := range many {
		many[i] = fmt.Sprintf("t%02d", i)
	}
	cases := []struct {
		name  string
		flags []string
		json  string
		text  string
	}{
		{"claimed tag", []string{"--tags=t"}, `{"tags":["t"]}`, `tag "t" is already a source of "held"`},
		{"claimed feed", []string{fmt.Sprintf("--feeds=%d", id)}, fmt.Sprintf(`{"feeds":[%d]}`, id), "is already a source of"},
		{"cap", []string{"--tags=" + strings.Join(many, ",")}, `{"tags":["` + strings.Join(many, `","`) + `"]}`, "a category has at most 32 sources"},
		{"missing feed", []string{"--feeds=99"}, `{"feeds":[99]}`, "category source feed 99: does not exist"},
	}
	ctx := t.Context()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := runCategory(t, append([]string{"add", "new-" + strings.ReplaceAll(tc.name, " ", "-")}, tc.flags...)...)
			if !errors.Is(err, errValidation) || exitCodeFor(err) != 4 || !strings.Contains(err.Error(), tc.text) {
				t.Errorf("add: %v (exit %d)", err, exitCodeFor(err))
			}
			_, err = runCategory(t, append([]string{"set", "1"}, tc.flags...)...)
			if !errors.Is(err, errValidation) || exitCodeFor(err) != 4 || !strings.Contains(err.Error(), tc.text) {
				t.Errorf("set: %v (exit %d)", err, exitCodeFor(err))
			}
			rec := doReq(t, newMux(), "PUT", "/api/categories/1", tc.json)
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), strings.ReplaceAll(tc.text, `"`, `\"`)) {
				t.Errorf("PUT = %d %s", rec.Code, rec.Body)
			}
		})
	}
	tags := []string{"t"}
	err := updateCategory(ctx, 1, engine.CategoryPatch{Tags: &tags})
	if !errors.Is(err, errValidation) {
		t.Errorf("updateCategory claimed tag: %v", err)
	}
	if _, err := addCategory(ctx, engine.NewCategory{Parent: engine.TopLevel, Name: "z", Feeds: []int64{99}}); !errors.Is(err, errValidation) || errors.Is(err, fs.ErrNotExist) {
		t.Errorf("addCategory missing feed: %v", err)
	}
	err = updateCategory(ctx, 9, engine.CategoryPatch{Tags: &[]string{"zz"}})
	if !errors.Is(err, fs.ErrNotExist) || errors.Is(err, errValidation) {
		t.Errorf("missing branch: %v", err)
	}
}

func TestImportSourceRefusalsExitFour(t *testing.T) {
	setupEmptyDB(t)
	for _, doc := range []string{
		`{"version":1,"categories":[{"path":"a","tags":["t"]},{"path":"b","tags":["t"]}],"feeds":[]}`,
		`{"version":1,"categories":[{"path":"a","feeds":["https://nope.example.com/feed"]}],"feeds":[]}`,
	} {
		if err := importDoc(doc); !errors.Is(err, errValidation) || exitCodeFor(err) != 4 {
			t.Errorf("import %s: %v (exit %d)", doc, err, exitCodeFor(err))
		}
	}
	var tags []string
	for i := range engine.MaxCategorySources + 1 {
		tags = append(tags, fmt.Sprintf(`"t%02d"`, i))
	}
	err := importDoc(`{"version":1,"categories":[{"path":"a","tags":[` + strings.Join(tags, ",") + `]}],"feeds":[]}`)
	if !errors.Is(err, errValidation) || !strings.Contains(err.Error(), "at most 32 sources") {
		t.Errorf("cap: %v", err)
	}
}

func TestCategoryCLITagsAreTrimmed(t *testing.T) {
	setupEmptyDB(t)
	if _, err := runCategory(t, "add", "deals", "--tags=a, b"); err != nil {
		t.Fatal(err)
	}
	if got := categoryLs(t); !slices.Equal(got[0].Tags, []string{"a", "b"}) {
		t.Fatalf("tags = %q", got[0].Tags)
	}
}

// The list a document leaves alone counts against the cap: a branch that
// keeps 30 feeds cannot take 3 tags, and nothing is written.
func TestImportCapCountsTheKeptList(t *testing.T) {
	var feeds []*Feed
	for i := range 30 {
		feeds = append(feeds, feedOf(fmt.Sprintf("F%d", i), "", fmt.Sprintf("https://f%d.example.com/feed", i)))
	}
	seedFeeds(t, feeds...)
	var list []string
	for id := range openDB(t).Feeds() {
		list = append(list, fmt.Sprint(id))
	}
	if _, err := runCategory(t, "add", "big", "--feeds="+strings.Join(list, ",")); err != nil {
		t.Fatal(err)
	}
	gen0, ctv0 := treeStamp(t)
	err := importDoc(`{"version":1,"categories":[{"path":"big","tags":["a","b","c"]}],"feeds":[]}`)
	if !errors.Is(err, errValidation) || !strings.Contains(err.Error(), "a category has at most 32 sources") {
		t.Fatalf("import = %v", err)
	}
	if gen, ctv := treeStamp(t); gen != gen0 || ctv != ctv0 {
		t.Fatal("a refused import wrote")
	}
}

// ---- The tree's own sources (D138) ----

func overviewTree(t *testing.T) treeSourcesView {
	t.Helper()
	rec := doReq(t, newMux(), "GET", "/api/overview", "")
	var v overviewView
	if err := jsonx.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("decode overview: %v", err)
	}
	return v.TreeSources
}

func TestTreeSourcesRoute(t *testing.T) { // D138
	seedFeeds(t, feedOf("A", "x", "https://a.example.com/feed"))
	id := int64(feedIDOf(t, "https://a.example.com/feed"))
	mux := newMux()
	if rec := doReq(t, mux, "GET", "/api/overview", ""); !strings.Contains(rec.Body.String(), `"tree_sources":{"tags":[],"feeds":[]}`) {
		t.Fatalf("an empty tree's sources are not present as []: %s", rec.Body)
	}
	if rec := doReq(t, mux, "PUT", "/api/category-sources", `{"tags":["english"]}`); rec.Code/100 != 2 {
		t.Fatalf("PUT tags = %d %s", rec.Code, rec.Body)
	}
	if got := overviewTree(t); !slices.Equal(got.Tags, []string{"english"}) || len(got.Feeds) != 0 {
		t.Fatalf("tree_sources = %+v", got)
	}
	if rec := doReq(t, mux, "PUT", "/api/category-sources", fmt.Sprintf(`{"feeds":[%d]}`, id)); rec.Code/100 != 2 {
		t.Fatalf("PUT feeds = %d %s", rec.Code, rec.Body)
	}
	if rec := doReq(t, mux, "PUT", "/api/category-sources", `{}`); rec.Code/100 != 2 {
		t.Fatalf("PUT {} = %d %s", rec.Code, rec.Body)
	}
	if got := overviewTree(t); !slices.Equal(got.Tags, []string{"english"}) || !slices.Equal(got.Feeds, []int64{id}) {
		t.Fatalf("{} changed the sources: %+v", got)
	}
	if rec := doReq(t, mux, "PUT", "/api/category-sources", `{"feeds":[]}`); rec.Code/100 != 2 {
		t.Fatalf("PUT feeds [] = %d %s", rec.Code, rec.Body)
	}
	if got := overviewTree(t); !slices.Equal(got.Tags, []string{"english"}) || len(got.Feeds) != 0 {
		t.Fatalf("feeds [] : %+v", got)
	}
	// What a branch holds is refused, with D137's text.
	if rec := doReq(t, mux, "POST", "/api/categories", `{"name":"deals","tags":["ofertas"]}`); rec.Code != 200 {
		t.Fatal(rec.Body)
	}
	if rec := doReq(t, mux, "PUT", "/api/category-sources", `{"tags":["ofertas"]}`); rec.Code != 400 ||
		!strings.Contains(rec.Body.String(), `tag \"ofertas\" is already a source of \"deals\"`) {
		t.Fatalf("branch-held tag = %d %s", rec.Code, rec.Body)
	}
	// The branch side is refused for what the tree holds.
	if rec := doReq(t, mux, "PUT", "/api/categories/0", `{"tags":["english"]}`); rec.Code != 400 ||
		!strings.Contains(rec.Body.String(), `tag \"english\" is already a source of the whole tree`) {
		t.Fatalf("tree-held tag = %d %s", rec.Code, rec.Body)
	}
	if rec := doReq(t, mux, "PUT", "/api/category-sources", `{"tags":["a//b"]}`); rec.Code != 400 {
		t.Fatalf("bad tag = %d %s", rec.Code, rec.Body)
	}
	if rec := doReq(t, mux, "PUT", "/api/category-sources", `{"feeds":[99]}`); rec.Code != 400 {
		t.Fatalf("missing feed = %d %s", rec.Code, rec.Body)
	}
	if rec := doRawReq(t, mux, "PUT", "/api/category-sources", "application/json", ""); rec.Code != 400 {
		t.Fatalf("empty body = %d %s", rec.Code, rec.Body)
	}
	if rec := doReq(t, mux, "PUT", "/api/category-sources", `{"tags":["x","x"]}`); rec.Code != 400 ||
		!strings.Contains(rec.Body.String(), `tag \"x\" is listed twice`) {
		t.Fatalf("twice = %d %s", rec.Code, rec.Body)
	}
	req := httptest.NewRequest("PUT", "/api/category-sources", strings.NewReader(`{"tags":["z"]}`))
	req.Host = "evil.example.com"
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-loopback Host = %d, want 403", rec.Code)
	}
	if got := overviewTree(t); !slices.Equal(got.Tags, []string{"english"}) {
		t.Fatalf("a refused request wrote: %+v", got)
	}
}

func TestTreeSourcesCLI(t *testing.T) { // D138
	seedFeeds(t, feedOf("A", "x", "https://a.example.com/feed"))
	id := feedIDOf(t, "https://a.example.com/feed")
	print := func() treeSourcesView {
		t.Helper()
		out, err := runCategory(t, "sources", "--format=json")
		if err != nil {
			t.Fatal(err)
		}
		var v treeSourcesView
		if err := jsonx.Unmarshal([]byte(out), &v); err != nil {
			t.Fatalf("decode %q: %v", out, err)
		}
		return v
	}
	if v := print(); v.Tags == nil || v.Feeds == nil || len(v.Tags)+len(v.Feeds) != 0 {
		t.Fatalf("empty = %+v", v)
	}
	if out, err := runCategory(t, "sources", "--tags=b, a", fmt.Sprintf("--feeds=%d", id)); err != nil || out != "" {
		t.Fatalf("set = %q, %v", out, err)
	}
	if v := print(); !slices.Equal(v.Tags, []string{"a", "b"}) || !slices.Equal(v.Feeds, []int64{int64(id)}) {
		t.Fatalf("after set = %+v", v)
	}
	if _, err := runCategory(t, "sources", "--tags="); err != nil {
		t.Fatal(err)
	}
	if v := print(); len(v.Tags) != 0 || len(v.Feeds) != 1 {
		t.Fatalf("--tags= : %+v", v)
	}
	if _, err := runCategory(t, "sources", "--feeds="); err != nil {
		t.Fatal(err)
	}
	if v := print(); len(v.Tags) != 0 || len(v.Feeds) != 0 {
		t.Fatalf("--feeds= : %+v", v)
	}
	if _, err := runCategory(t, "add", "deals", "--tags=ofertas"); err != nil {
		t.Fatal(err)
	}
	_, err := runCategory(t, "sources", "--tags=ofertas")
	if !errors.Is(err, errValidation) || exitCodeFor(err) != 4 || !strings.Contains(err.Error(), `tag "ofertas" is already a source of "deals"`) {
		t.Fatalf("claimed = %v (exit %d)", err, exitCodeFor(err))
	}
	if _, err := runCategory(t, "sources", "--feeds=x"); err == nil {
		t.Fatal("--feeds=x accepted")
	}
}

func TestMCPSetTreeSources(t *testing.T) { // D138
	seedFeeds(t, feedOf("A", "x", "https://a.example.com/feed"))
	id := int64(feedIDOf(t, "https://a.example.com/feed"))
	cs := mcpSessionWith(t, addCategoryTools)
	list := func() treeSourcesView {
		t.Helper()
		var out listCategoriesOut
		if e := callConfig(t, cs, "drr_list_categories", nil, &out); e != "" {
			t.Fatal(e)
		}
		return out.TreeSources
	}
	if v := list(); v.Tags == nil || v.Feeds == nil {
		t.Fatalf("empty tree_sources must be []: %+v", v)
	}
	var set treeSourcesView
	if e := callConfig(t, cs, "drr_set_tree_sources", map[string]any{"tags": []string{"english"}, "feeds": []int64{id}}, &set); e != "" {
		t.Fatal(e)
	}
	if !slices.Equal(set.Tags, []string{"english"}) || !slices.Equal(set.Feeds, []int64{id}) {
		t.Fatalf("set = %+v", set)
	}
	if v := list(); !slices.Equal(v.Tags, []string{"english"}) || !slices.Equal(v.Feeds, []int64{id}) {
		t.Fatalf("list = %+v", v)
	}
	if e := callConfig(t, cs, "drr_set_tree_sources", map[string]any{"tags": []string{}}, nil); e != "" {
		t.Fatal(e)
	}
	if v := list(); len(v.Tags) != 0 || !slices.Equal(v.Feeds, []int64{id}) {
		t.Fatalf("[] did not clear only the tags: %+v", v)
	}
	if e := callConfig(t, cs, "drr_set_tree_sources", map[string]any{}, nil); e == "" {
		t.Fatal("an empty call was accepted")
	}
	if e := callConfig(t, cs, "drr_set_tree_sources", map[string]any{"tags": []string{"a//b"}}, nil); e == "" {
		t.Fatal("a bad tag was accepted")
	}
	// The whole registry holds the tool: 30 tools.
	full := mcpSession(t)
	tools, err := full.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(tools.Tools) != 31 {
		t.Fatalf("registry holds %d tools, want 31", len(tools.Tools))
	}
}

func TestExportImportCarriesTreeSources(t *testing.T) { // D138
	seedFeeds(t,
		feedOf("A", "x", "https://a.example.com/feed"),
		feedOf("B", "y", "https://b.example.com/feed"))
	b := feedIDOf(t, "https://b.example.com/feed")
	if doc, raw := exportDoc(t); doc.CategorySources != nil || strings.Contains(raw, "category_sources") {
		t.Fatalf("an empty tree exports %q", raw)
	}
	if _, err := runCategory(t, "sources", "--tags=english,spanish", fmt.Sprintf("--feeds=%d", b)); err != nil {
		t.Fatal(err)
	}
	doc, raw := exportDoc(t)
	if doc.CategorySources == nil || !slices.Equal(doc.CategorySources.Tags, []string{"english", "spanish"}) ||
		!slices.Equal(doc.CategorySources.Feeds, []string{"https://b.example.com/feed"}) {
		t.Fatalf("export = %+v", doc.CategorySources)
	}
	setupEmptyDB(t)
	if err := importDoc(raw); err != nil {
		t.Fatal(err)
	}
	again, _ := exportDoc(t)
	if again.CategorySources == nil || !slices.Equal(again.CategorySources.Tags, doc.CategorySources.Tags) ||
		!slices.Equal(again.CategorySources.Feeds, doc.CategorySources.Feeds) {
		t.Fatalf("round trip: %+v then %+v", doc.CategorySources, again.CategorySources)
	}
	// An absent member, then an absent list, leave the tree's lists alone.
	if err := importDoc(`{"version":1,"feeds":[]}`); err != nil {
		t.Fatal(err)
	}
	if err := importDoc(`{"version":1,"category_sources":{"tags":["only"]},"feeds":[]}`); err != nil {
		t.Fatal(err)
	}
	got, _ := exportDoc(t)
	if !slices.Equal(got.CategorySources.Tags, []string{"only"}) || len(got.CategorySources.Feeds) != 1 {
		t.Fatalf("after partial imports: %+v", got.CategorySources)
	}
	// A source moves from a branch to the tree, and back, in one document.
	if _, err := runCategory(t, "add", "deals", "--tags=ofertas"); err != nil {
		t.Fatal(err)
	}
	if err := importDoc(`{"version":1,"category_sources":{"tags":["ofertas"]},"categories":[{"path":"deals","tags":[]}],"feeds":[]}`); err != nil {
		t.Fatalf("move to the tree: %v", err)
	}
	got, _ = exportDoc(t)
	if !slices.Equal(got.CategorySources.Tags, []string{"ofertas"}) || len(got.Categories[0].Tags) != 0 {
		t.Fatalf("after the move: %+v %+v", got.CategorySources, got.Categories)
	}
	if err := importDoc(`{"version":1,"category_sources":{"tags":[]},"categories":[{"path":"deals","tags":["ofertas"]}],"feeds":[]}`); err != nil {
		t.Fatalf("move back: %v", err)
	}
	got, _ = exportDoc(t)
	if got.CategorySources != nil && len(got.CategorySources.Tags) != 0 || !slices.Equal(got.Categories[0].Tags, []string{"ofertas"}) {
		t.Fatalf("after the move back: %+v %+v", got.CategorySources, got.Categories)
	}
}

func TestImportRefusesATreeSourceAlsoClaimedByABranch(t *testing.T) { // D138
	setupEmptyDB(t)
	gen0, ctv0 := treeStamp(t)
	err := importDoc(`{"version":1,"category_sources":{"tags":["ofertas"]},"categories":[{"path":"deals","tags":["ofertas"]}],"feeds":[{"title":"F","url":"https://f.example.com/feed"}]}`)
	if !errors.Is(err, errValidation) || !strings.Contains(err.Error(), `tag "ofertas" is already a source of the whole tree`) {
		t.Fatalf("import = %v", err)
	}
	if gen, ctv := treeStamp(t); gen != gen0 || ctv != ctv0 || len(openDB(t).Feeds()) != 0 || len(categoryLs(t)) != 0 {
		t.Fatal("a refused import wrote")
	}
	// A live branch's claim holds against a document that sets the tree's.
	if _, err := runCategory(t, "add", "live", "--tags=t"); err != nil {
		t.Fatal(err)
	}
	err = importDoc(`{"version":1,"category_sources":{"tags":["t"]},"feeds":[]}`)
	if !errors.Is(err, errValidation) || !strings.Contains(err.Error(), `tag "t" is already a source of "live"`) {
		t.Fatalf("import = %v", err)
	}
	// And the tree's live claim holds against a branch of the document.
	if _, err := runCategory(t, "sources", "--tags=u"); err != nil {
		t.Fatal(err)
	}
	err = importDoc(`{"version":1,"categories":[{"path":"live","tags":["u"]}],"feeds":[]}`)
	if !errors.Is(err, errValidation) || !strings.Contains(err.Error(), `tag "u" is already a source of the whole tree`) {
		t.Fatalf("import = %v", err)
	}
	// The cap is the tree's.
	var tags []string
	for i := range engine.MaxTreeSources + 1 {
		tags = append(tags, fmt.Sprintf(`"t%03d"`, i))
	}
	err = importDoc(`{"version":1,"category_sources":{"tags":[` + strings.Join(tags, ",") + `]},"feeds":[]}`)
	if !errors.Is(err, errValidation) || !strings.Contains(err.Error(), "at most 256 sources") {
		t.Fatalf("cap: %v", err)
	}
}

// D144: a top-level branch named "the whole tree" is another
// holder than the tree, and the import words it as the engine does, quoted.
// A source the tree holds is the tree's, not "listed twice" by the branch,
// and the branch's own source is the branch's.
func TestImportTellsTheTreeFromABranchNamedLikeIt(t *testing.T) {
	setupEmptyDB(t)
	if _, err := runCategory(t, "sources", "--tags=x"); err != nil {
		t.Fatal(err)
	}
	gen0, ctv0 := treeStamp(t)
	err := importDoc(`{"version":1,"categories":[{"path":"the whole tree","tags":["x"]}],"feeds":[]}`)
	if want := `category "the whole tree": tag "x" is already a source of the whole tree`; !errors.Is(err, errValidation) || err.Error() != want {
		t.Errorf("a branch named like the tree claiming the tree's tag: %v, want %q", err, want)
	}
	if gen, ctv := treeStamp(t); gen != gen0 || ctv != ctv0 || len(categoryLs(t)) != 0 {
		t.Fatal("a refused import wrote")
	}
	if _, err := runCategory(t, "add", "the whole tree", "--tags=y"); err != nil {
		t.Fatal(err)
	}
	err = importDoc(`{"version":1,"categories":[{"path":"b","tags":["y"]}],"feeds":[]}`)
	if want := `category "b": tag "y" is already a source of "the whole tree"`; !errors.Is(err, errValidation) || err.Error() != want {
		t.Errorf("claiming the tag of a branch named like the tree: %v, want %q", err, want)
	}
}

// ---- Closed branches (D141) ----

// TestCategoryRouteSetsClosed (D141): PUT /api/categories/{id} takes closed, the
// overview's categories[] shows it (always present), and a body without it
// leaves it; it is a boolean.
func TestCategoryRouteSetsClosed(t *testing.T) {
	setupEmptyDB(t)
	mux := newMux()
	if rec := doReq(t, mux, "POST", "/api/categories", `{"name":"offers","tags":["ofertas"]}`); rec.Code != http.StatusOK {
		t.Fatalf("POST = %d %s", rec.Code, rec.Body)
	}
	if rec := doReq(t, mux, "GET", "/api/overview", ""); !strings.Contains(rec.Body.String(), `"closed":false`) {
		t.Fatalf("an open branch's closed is not present as false: %s", rec.Body)
	}
	if rec := doReq(t, mux, "PUT", "/api/categories/0", `{"tags":["ofertas"],"feeds":[],"closed":true}`); rec.Code != http.StatusOK {
		t.Fatalf("PUT closed = %d %s", rec.Code, rec.Body)
	}
	if cats := overviewCategories(t); len(cats) != 1 || !cats[0].Closed || !slices.Equal(cats[0].Tags, []string{"ofertas"}) {
		t.Fatalf("overview = %+v, want offers closed with its tag", cats)
	}
	_, ctv := treeStamp(t)
	if rec := doReq(t, mux, "PUT", "/api/categories/0", `{}`); rec.Code != http.StatusOK {
		t.Fatalf("PUT {} = %d %s", rec.Code, rec.Body)
	}
	if cats := overviewCategories(t); !cats[0].Closed {
		t.Fatal("{} opened the branch")
	}
	if rec := doReq(t, mux, "PUT", "/api/categories/0", `{"closed":true}`); rec.Code != http.StatusOK {
		t.Fatalf("PUT the same closed = %d %s", rec.Code, rec.Body)
	}
	if _, again := treeStamp(t); again != ctv {
		t.Fatalf("setting the value it has moved ctv %d → %d", ctv, again)
	}
	if rec := doReq(t, mux, "PUT", "/api/categories/0", `{"closed":"yes"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("PUT closed \"yes\" = %d %s", rec.Code, rec.Body)
	}
	if rec := doReq(t, mux, "PUT", "/api/categories/0", `{"closed":false}`); rec.Code != http.StatusOK {
		t.Fatalf("PUT open = %d %s", rec.Code, rec.Body)
	}
	if cats := overviewCategories(t); cats[0].Closed {
		t.Fatal("closed:false did not open the branch")
	}
}

// TestCategoryCLIClosed (D141): `drr category set <id> --closed=true|false` sets
// it, `ls` shows it, and a set without the flag leaves it.
func TestCategoryCLIClosed(t *testing.T) {
	setupEmptyDB(t)
	if _, err := runCategory(t, "add", "offers"); err != nil {
		t.Fatal(err)
	}
	if got := categoryLs(t); len(got) != 1 || got[0].Closed {
		t.Fatalf("ls = %+v, want offers open", got)
	}
	if _, err := runCategory(t, "set", "0", "--closed=true"); err != nil {
		t.Fatal(err)
	}
	if got := categoryLs(t); !got[0].Closed {
		t.Fatalf("--closed=true: ls = %+v", got)
	}
	out, err := runCategory(t, "ls", "-f", "json")
	if err != nil || !strings.Contains(out, `"closed":true`) {
		t.Fatalf("ls prints %q, %v; want \"closed\":true", out, err)
	}
	if _, err := runCategory(t, "set", "0", "--description", "d"); err != nil {
		t.Fatal(err)
	}
	if got := categoryLs(t); !got[0].Closed {
		t.Fatal("a set without --closed opened the branch")
	}
	if _, err := runCategory(t, "set", "0", "--closed=false"); err != nil {
		t.Fatal(err)
	}
	if got := categoryLs(t); got[0].Closed {
		t.Fatalf("--closed=false: ls = %+v", got)
	}
	if _, err := runCategory(t, "set", "0", "--closed=maybe"); err == nil {
		t.Fatal("--closed=maybe accepted")
	}
	if _, err := runCategory(t, "set", "0"); err == nil || !strings.Contains(err.Error(), "--closed") {
		t.Fatalf("set with nothing = %v, want the flags named, --closed among them", err)
	}
}

// TestMCPSetCategoryClosed (D141): drr_set_category takes closed, on an add and on
// a change, drr_list_categories shows it, and an absent closed leaves it.
func TestMCPSetCategoryClosed(t *testing.T) {
	setupEmptyDB(t)
	cs := mcpSessionWith(t, addCategoryTools)
	var set setCategoryOut
	if e := callConfig(t, cs, "drr_set_category", map[string]any{"name": "offers", "closed": true}, &set); e != "" {
		t.Fatal(e)
	}
	if !set.Closed {
		t.Fatalf("added closed: %+v", set.mcpCategory)
	}
	list := func() mcpCategory {
		t.Helper()
		var out listCategoriesOut
		if e := callConfig(t, cs, "drr_list_categories", nil, &out); e != "" {
			t.Fatal(e)
		}
		return out.Categories[0]
	}
	if c := list(); !c.Closed {
		t.Fatalf("list = %+v, want closed", c)
	}
	if e := callConfig(t, cs, "drr_set_category", map[string]any{"id": set.ID, "description": "d"}, nil); e != "" {
		t.Fatal(e)
	}
	if c := list(); !c.Closed {
		t.Fatal("an absent closed opened the branch")
	}
	if e := callConfig(t, cs, "drr_set_category", map[string]any{"id": set.ID, "closed": false}, &set); e != "" {
		t.Fatal(e)
	}
	if c := list(); c.Closed || set.Closed {
		t.Fatalf("closed:false: list %+v, set %+v", c, set.mcpCategory)
	}
}

// TestExportImportCarriesClosed (D141): export writes closed: true for a closed
// branch and nothing for an open one; import applies a present member and
// leaves the branch alone when it is absent.
func TestExportImportCarriesClosed(t *testing.T) {
	setupEmptyDB(t)
	for _, args := range [][]string{{"add", "news"}, {"add", "offers"}, {"set", "1", "--closed=true"}} {
		if _, err := runCategory(t, args...); err != nil {
			t.Fatal(err)
		}
	}
	doc, raw := exportDoc(t)
	if len(doc.Categories) != 2 || doc.Categories[0].Closed != nil || doc.Categories[1].Closed == nil || !*doc.Categories[1].Closed {
		t.Fatalf("export = %+v", doc.Categories)
	}
	if strings.Count(raw, `"closed"`) != 1 || !strings.Contains(raw, `"closed": true`) {
		t.Fatalf("export writes closed other than once, as true: %s", raw)
	}
	setupEmptyDB(t)
	if err := importDoc(raw); err != nil {
		t.Fatal(err)
	}
	if got := categoryLs(t); len(got) != 2 || got[0].Closed || !got[1].Closed {
		t.Fatalf("round trip: ls = %+v, want news open and offers closed", got)
	}
	// An absent member leaves the branch alone; a present one applies.
	if err := importDoc(`{"version":1,"categories":[{"path":"offers","description":"deals"}],"feeds":[]}`); err != nil {
		t.Fatal(err)
	}
	if got := categoryLs(t); !got[1].Closed || got[1].Description != "deals" {
		t.Fatalf("an absent closed: ls = %+v, want offers still closed", got)
	}
	gen, ctv := treeStamp(t)
	if err := importDoc(`{"version":1,"categories":[{"path":"offers","description":"deals","closed":true}],"feeds":[]}`); err != nil {
		t.Fatal(err)
	}
	if g, c := treeStamp(t); g != gen || c != ctv {
		t.Fatalf("importing the value it has moved gen %d → %d, ctv %d → %d", gen, g, ctv, c)
	}
	if err := importDoc(`{"version":1,"categories":[{"path":"offers","closed":false},{"path":"shut","closed":true}],"feeds":[]}`); err != nil {
		t.Fatal(err)
	}
	if got := categoryLs(t); len(got) != 3 || got[1].Closed || !got[2].Closed || got[2].Path != "shut" {
		t.Fatalf("closed:false and a new closed branch: ls = %+v", got)
	}
}

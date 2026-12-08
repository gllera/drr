package main

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"drr/internal/jsonx"
)

// The config editor's three-way merge and change list (D204; the
// config editor design's "Merge" and "The document"): pure functions over
// documents, so these tests build the documents by hand.

// mergeBase is a store's document as the editor opened it: one item of every
// kind, feed 0 and branch 0 among them (ids are never truthiness, D5, D42).
// Each call returns a fresh copy for a test to edit.
func mergeBase() configDoc {
	return configDoc{
		Version:   configExportVersion,
		DedupDays: 30,
		Recipes: map[string]Recipe{
			"default": {Pipe: []string{"#sanitize", "#minify"}},
			"read":    {Pipe: []string{"#readability", "#default"}},
		},
		Watch:      map[string]string{"rust": "title=/rust/i"},
		Transforms: map[string]string{"deals": "prompt: Find the offers.\n"},
		Categories: []categoryConfig{
			{ID: new(int64(0)), Path: "ai", Description: "Artificial intelligence", Tags: []string{"news"}},
			{ID: new(int64(4)), Path: "ai/agents"},
			{ID: new(int64(5)), Path: "spain", Closed: new(true)},
		},
		RelevanceProfile: new("Go and security"),
		CategorySources:  &treeSourcesConfig{Tags: []string{"english"}},
		Feeds: []docFeed{
			{ID: new(0), feedConfig: feedConfig{Title: "Alpha", URL: "https://a.example.com/feed", Tag: "news"}},
			{ID: new(12), feedConfig: feedConfig{Title: "Beta", URL: "https://b.example.com/feed"}},
		},
	}
}

func docJSON(t *testing.T, doc *configDoc) string {
	t.Helper()
	b, err := jsonx.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func newFeed(id *int, title, url string) docFeed {
	return docFeed{ID: id, feedConfig: feedConfig{Title: title, URL: url}}
}

func TestMergeDocs(t *testing.T) {
	gamma := newFeed(new(13), "Gamma", "https://c.example.com/feed")
	fresh := newFeed(nil, "New", "https://n.example.com/feed")
	for _, tc := range []struct {
		name        string
		mine, store func(*configDoc) // edits of the base; nil leaves it
		want        func(*configDoc) // the merged document, as an edit of the base
		conflicts   []configConflict
	}{
		{
			name: "changed in mine only",
			mine: func(d *configDoc) { d.Feeds[1].Title = "Beta 2" },
			want: func(d *configDoc) { d.Feeds[1].Title = "Beta 2" },
		},
		{
			name:  "changed in the store only",
			store: func(d *configDoc) { d.Transforms["deals"] = "prompt: Find the deals.\n" },
			want:  func(d *configDoc) { d.Transforms["deals"] = "prompt: Find the deals.\n" },
		},
		{
			name:  "the same change on both sides",
			mine:  func(d *configDoc) { d.DedupDays = 45 },
			store: func(d *configDoc) { d.DedupDays = 45 },
			want:  func(d *configDoc) { d.DedupDays = 45 },
		},
		{
			name:  "different fields of one item",
			mine:  func(d *configDoc) { d.Feeds[1].Title = "Beta 2" },
			store: func(d *configDoc) { d.Feeds[1].Tag = "tech" },
			want:  func(d *configDoc) { d.Feeds[1].Title, d.Feeds[1].Tag = "Beta 2", "tech" },
		},
		{
			name:  "different changes to one field: a conflict, mine kept",
			mine:  func(d *configDoc) { d.Feeds[1].URL = "https://b2.example.com/feed" },
			store: func(d *configDoc) { d.Feeds[1].URL = "https://b3.example.com/feed" },
			want:  func(d *configDoc) { d.Feeds[1].URL = "https://b2.example.com/feed" },
			conflicts: []configConflict{{Kind: "feed", Key: "12", Label: "Beta", Field: "url",
				Mine: `"https://b2.example.com/feed"`, Store: `"https://b3.example.com/feed"`}},
		},
		{
			name:  "feed id 0 changed in mine, another feed in the store",
			mine:  func(d *configDoc) { d.Feeds[0].Tag = "" },
			store: func(d *configDoc) { d.Feeds[1].Tag = "tech" },
			want:  func(d *configDoc) { d.Feeds[0].Tag, d.Feeds[1].Tag = "", "tech" },
		},
		{
			name:  "feed id 0 changed on both sides",
			mine:  func(d *configDoc) { d.Feeds[0].Title = "Alpha 2" },
			store: func(d *configDoc) { d.Feeds[0].Title = "Alpha 3" },
			want:  func(d *configDoc) { d.Feeds[0].Title = "Alpha 2" },
			conflicts: []configConflict{{Kind: "feed", Key: "0", Label: "Alpha 2", Field: "title",
				Mine: `"Alpha 2"`, Store: `"Alpha 3"`}},
		},
		{
			name:  "a field one side removes and the other changes",
			mine:  func(d *configDoc) { d.Categories[0].Tags = nil },
			store: func(d *configDoc) { d.Categories[0].Tags = []string{"news", "english"} },
			want:  func(d *configDoc) { d.Categories[0].Tags = nil },
			conflicts: []configConflict{{Kind: "category", Key: "0", Label: "ai", Field: "tags",
				Mine: "", Store: `["news","english"]`}},
		},
		{
			name: "deleted in mine, unchanged in the store",
			mine: func(d *configDoc) { delete(d.Recipes, "read"); d.Feeds = slices.Delete(d.Feeds, 1, 2) },
			want: func(d *configDoc) { delete(d.Recipes, "read"); d.Feeds = slices.Delete(d.Feeds, 1, 2) },
		},
		{
			name:  "deleted in the store, unchanged in mine",
			store: func(d *configDoc) { d.Watch = nil; d.Categories = slices.Delete(d.Categories, 1, 2) },
			want:  func(d *configDoc) { d.Watch = nil; d.Categories = slices.Delete(d.Categories, 1, 2) },
		},
		{
			name:  "deleted on both sides",
			mine:  func(d *configDoc) { d.Transforms = nil },
			store: func(d *configDoc) { d.Transforms = nil },
			want:  func(d *configDoc) { d.Transforms = nil },
		},
		{
			name:  "deleted in mine, changed in the store: a conflict, mine kept",
			mine:  func(d *configDoc) { d.Watch = nil },
			store: func(d *configDoc) { d.Watch["rust"] = "title=/go/i" },
			want:  func(d *configDoc) { d.Watch = nil },
			conflicts: []configConflict{{Kind: "watch", Key: "rust", Label: "rust",
				Mine: "", Store: `"title=/go/i"`}},
		},
		{
			name:  "deleted in the store, changed in mine: a conflict, mine kept",
			mine:  func(d *configDoc) { d.Categories[2].Description = "Spanish news" },
			store: func(d *configDoc) { d.Categories = d.Categories[:2] },
			want:  func(d *configDoc) { d.Categories[2].Description = "Spanish news" },
			conflicts: []configConflict{{Kind: "category", Key: "5", Label: "spain",
				Mine: `{"id":5,"path":"spain","description":"Spanish news","closed":true}`, Store: ""}},
		},
		{
			name:  "a feed added in the store during the edit stays",
			mine:  func(d *configDoc) { d.Feeds[1].Title = "Beta 2" },
			store: func(d *configDoc) { d.Feeds = append(d.Feeds, gamma) },
			want:  func(d *configDoc) { d.Feeds[1].Title = "Beta 2"; d.Feeds = append(d.Feeds, gamma) },
		},
		{
			name: "a feed added in mine",
			mine: func(d *configDoc) { d.Feeds = append(d.Feeds, fresh) },
			want: func(d *configDoc) { d.Feeds = append(d.Feeds, fresh) },
		},
		{
			name:  "added on both sides under one name, the same",
			mine:  func(d *configDoc) { d.Recipes["x"] = Recipe{Pipe: []string{"#minify"}} },
			store: func(d *configDoc) { d.Recipes["x"] = Recipe{Pipe: []string{"#minify"}, Secrets: []string{}} },
			want:  func(d *configDoc) { d.Recipes["x"] = Recipe{Pipe: []string{"#minify"}} },
		},
		{
			// Never a field-by-field mix of the two, which nobody wrote.
			name: "added on both sides under one name, differently: one conflict on the whole item, mine kept",
			mine: func(d *configDoc) { d.Recipes["x"] = Recipe{Pipe: []string{"#minify"}} },
			store: func(d *configDoc) {
				d.Recipes["x"] = Recipe{Pipe: []string{"#sanitize"}, Ingest: "#feed"}
			},
			want: func(d *configDoc) { d.Recipes["x"] = Recipe{Pipe: []string{"#minify"}} },
			conflicts: []configConflict{{Kind: "recipe", Key: "x", Label: "x",
				Mine: `{"pipe":["#minify"]}`, Store: `{"ingest":"#feed","pipe":["#sanitize"]}`}},
		},
		{
			// The store gave a feed id 13 during the edit; mine names it (an
			// edit resumed after a reader subscription, say), as the store has it.
			name:  "mine names an id the store added, as the store has it",
			mine:  func(d *configDoc) { d.Feeds = append([]docFeed{gamma}, d.Feeds...) },
			store: func(d *configDoc) { d.Feeds = append(d.Feeds, gamma) },
			want:  func(d *configDoc) { d.Feeds = append([]docFeed{gamma}, d.Feeds...) },
		},
		{
			name: "mine names an id the store added, differently: one conflict on the whole item, mine kept",
			mine: func(d *configDoc) {
				d.Feeds = append(d.Feeds, newFeed(new(13), "Gamma 2", "https://c.example.com/feed"))
			},
			store: func(d *configDoc) { d.Feeds = append(d.Feeds, gamma) },
			want: func(d *configDoc) {
				d.Feeds = append(d.Feeds, newFeed(new(13), "Gamma 2", "https://c.example.com/feed"))
			},
			conflicts: []configConflict{{Kind: "feed", Key: "13", Label: "Gamma 2",
				Mine:  `{"id":13,"title":"Gamma 2","url":"https://c.example.com/feed"}`,
				Store: `{"id":13,"title":"Gamma","url":"https://c.example.com/feed"}`}},
		},
		{
			name:  "one item each: the profile changed on both sides",
			mine:  func(d *configDoc) { d.RelevanceProfile = new("Go") },
			store: func(d *configDoc) { d.RelevanceProfile = nil },
			want:  func(d *configDoc) { d.RelevanceProfile = new("Go") },
			conflicts: []configConflict{{Kind: "relevance_profile", Field: "relevance_profile",
				Mine: `"Go"`, Store: ""}},
		},
		{
			name:  "one item each: the tree's sources merge by list",
			mine:  func(d *configDoc) { d.CategorySources.Tags = []string{"english", "spanish"} },
			store: func(d *configDoc) { d.CategorySources.Feeds = []string{"https://a.example.com/feed"} },
			want: func(d *configDoc) {
				d.CategorySources = &treeSourcesConfig{Tags: []string{"english", "spanish"}, Feeds: []string{"https://a.example.com/feed"}}
			},
		},
		{
			// An index into merged's lists names the entry mine's text holds
			// at that index, so an error found in merged points at the
			// operator's line: the store's additions go last.
			name: "mine's order, then the store's additions",
			mine: func(d *configDoc) {
				d.Feeds = []docFeed{d.Feeds[1], fresh, d.Feeds[0]}
				d.Categories = []categoryConfig{d.Categories[2], d.Categories[0], d.Categories[1]}
			},
			store: func(d *configDoc) {
				d.Feeds = append([]docFeed{gamma}, d.Feeds...)
				d.Categories = append(d.Categories, categoryConfig{ID: new(int64(9)), Path: "news"})
			},
			want: func(d *configDoc) {
				d.Feeds = []docFeed{d.Feeds[1], fresh, d.Feeds[0], gamma}
				d.Categories = []categoryConfig{d.Categories[2], d.Categories[0], d.Categories[1], {ID: new(int64(9)), Path: "news"}}
			},
		},
		{
			name: "the version is mine's",
			mine: func(d *configDoc) { d.Version = 7 },
			want: func(d *configDoc) { d.Version = 7 },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, mine, store, want := mergeBase(), mergeBase(), mergeBase(), mergeBase()
			for _, edit := range []struct {
				doc *configDoc
				fn  func(*configDoc)
			}{{&mine, tc.mine}, {&store, tc.store}, {&want, tc.want}} {
				if edit.fn != nil {
					edit.fn(edit.doc)
				}
			}
			merged, conflicts, _, err := mergeDocs(&base, &mine, &store)
			if err != nil {
				t.Fatal(err)
			}
			if got, w := docJSON(t, &merged), docJSON(t, &want); got != w {
				t.Errorf("merged:\n%s\nwant\n%s", got, w)
			}
			if !slices.Equal(conflicts, tc.conflicts) {
				t.Errorf("conflicts = %+v\nwant        %+v", conflicts, tc.conflicts)
			}
		})
	}
}

// The merged document is decoded back into a configDoc, so it holds every
// field the merge kept: the Go value matches the hand-built one, slices and
// maps and pointers included, not only its encoding.
func TestMergeDocsUnchangedIsMine(t *testing.T) {
	base, mine, store := mergeBase(), mergeBase(), mergeBase()
	mine.Feeds = append(mine.Feeds, newFeed(nil, "New", "https://n.example.com/feed"))
	merged, conflicts, _, err := mergeDocs(&base, &mine, &store)
	if err != nil || conflicts != nil {
		t.Fatalf("mergeDocs = %v, %v", conflicts, err)
	}
	if merged.Feeds[2].ID != nil || merged.Feeds[0].ID == nil || *merged.Feeds[0].ID != 0 ||
		merged.Categories[0].ID == nil || *merged.Categories[0].ID != 0 || merged.Categories[2].Closed == nil || !*merged.Categories[2].Closed ||
		merged.RelevanceProfile == nil || *merged.RelevanceProfile != "Go and security" ||
		!maps.EqualFunc(merged.Recipes, mine.Recipes, func(a, b Recipe) bool { return slices.Equal(a.Pipe, b.Pipe) }) {
		t.Fatalf("merged = %+v", merged)
	}
}

// D224: the merge reports what it took from the store alone, a
// field only the store changed and an item only the store added, and nothing
// mine changed or both sides set alike, so a local plan can tell a grant that
// would run on the store's change (grantConflicts).
func TestMergeDocsTakenFromStore(t *testing.T) {
	base, mine, store := mergeBase(), mergeBase(), mergeBase()
	store.Feeds[1].URL = "https://b2.example.com/feed"
	mine.Feeds[1].Secrets = []string{"tg"}
	mine.Feeds[0].Tag, store.Feeds[0].Tag = "both", "both"
	store.Feeds = append(store.Feeds, newFeed(new(13), "Gamma", "https://c.example.com/feed"))
	store.Recipes["read"] = Recipe{Ingest: "cmd-r", Pipe: store.Recipes["read"].Pipe}
	merged, conflicts, taken, err := mergeDocs(&base, &mine, &store)
	if err != nil || conflicts != nil {
		t.Fatalf("mergeDocs = %v, %v", conflicts, err)
	}
	want := []configConflict{
		{Kind: "recipe", Key: "read", Label: "read", Field: "ingest", Store: `"cmd-r"`},
		{Kind: "feed", Key: "12", Label: "Beta", Field: "url", Mine: `"https://b.example.com/feed"`, Store: `"https://b2.example.com/feed"`},
		{Kind: "feed", Key: "13", Label: "Gamma", Store: `{"id":13,"title":"Gamma","url":"https://c.example.com/feed"}`},
	}
	if !slices.Equal(taken, want) {
		t.Errorf("taken = %+v\nwant    %+v", taken, want)
	}
	if merged.Feeds[1].URL != "https://b2.example.com/feed" || len(merged.Feeds) != 3 || merged.Recipes["read"].Ingest != "cmd-r" {
		t.Errorf("merged = %+v", merged)
	}
	// withMine puts mine's value back on each field and keeps an added item.
	back, err := withMine(&merged, taken)
	if err != nil {
		t.Fatal(err)
	}
	if back.Feeds[1].URL != "https://b.example.com/feed" || !slices.Equal(back.Feeds[1].Secrets, []string{"tg"}) ||
		len(back.Feeds) != 3 || back.Recipes["read"].Ingest != "" || back.Feeds[0].Tag != "both" {
		t.Errorf("withMine = %+v", back)
	}
}

// D204: a value the store keeps as no value at all is read as
// absent, so a mine that only writes such explicit defaults (closed: false,
// tier: none, an empty profile, empty lists, empty tree sources) changes
// nothing and conflicts with nothing, even where the store changed that
// field meanwhile.
func TestMergeExplicitDefaults(t *testing.T) {
	base, mine, store := mergeBase(), mergeBase(), mergeBase()
	for _, d := range []*configDoc{&base, &mine, &store} {
		d.RelevanceProfile, d.CategorySources = nil, nil
	}
	mine.RelevanceProfile = new("")
	mine.CategorySources = &treeSourcesConfig{Tags: []string{}, Feeds: []string{}}
	mine.Categories[0].Closed, mine.Categories[0].Feeds = new(false), []string{}
	mine.Categories[1].Tier, mine.Categories[1].Tags = new("none"), []string{}
	mine.Feeds[1].Pipe, mine.Feeds[1].Secrets = []string{}, []string{}
	mine.Recipes["read"] = Recipe{Pipe: mine.Recipes["read"].Pipe, Secrets: []string{}}
	if got, err := diffDocs(&base, &mine); err != nil || got != nil {
		t.Fatalf("diffDocs(base, mine) = %v, %v; want no change:\n%s", got, err, changesText(got))
	}
	store.Categories[0].Closed = new(true) // the store closes the branch mine wrote open
	merged, conflicts, _, err := mergeDocs(&base, &mine, &store)
	if err != nil || conflicts != nil {
		t.Fatalf("mergeDocs = %+v, %v; want no conflict", conflicts, err)
	}
	if got, err := diffDocs(&store, &merged); err != nil || got != nil {
		t.Fatalf("diffDocs(store, merged) = %v, %v; want no change:\n%s", got, err, changesText(got))
	}
	if got, want := docJSON(t, &merged), docJSON(t, &store); got != want {
		t.Fatalf("merged:\n%s\nwant the store's\n%s", got, want)
	}
}

func TestMergeDocsRefuses(t *testing.T) {
	for _, tc := range []struct {
		name       string
		edit       func(base, mine, store *configDoc)
		validation bool // the operator's mistake, not the caller's
		want       string
	}{
		{"an id twice in the base", func(b, _, _ *configDoc) { b.Feeds[1].ID = new(0) }, true, `the base document: feed 0 "Beta": id 0 is listed twice`},
		{"srr's out in mine", func(_, m, _ *configDoc) { m.Out = []byte(`[{"name":"x"}]`) }, true, `"out"`},
		{"a new entry in the store", func(_, _, s *configDoc) { s.Feeds[1].ID = nil }, false, "no id"},
		{"a new entry in the base", func(b, _, _ *configDoc) { b.Categories[1].ID = nil }, false, "no id"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, mine, store := mergeBase(), mergeBase(), mergeBase()
			tc.edit(&base, &mine, &store)
			_, _, _, err := mergeDocs(&base, &mine, &store)
			if err == nil || !strings.Contains(err.Error(), tc.want) || errors.Is(err, errValidation) != tc.validation {
				t.Fatalf("mergeDocs = %v, want an error naming %q (a validation error: %v)", err, tc.want, tc.validation)
			}
		})
	}
}

// D204: an id mine lists twice is refused before
// the merge, each later entry as an error of its own whose pointer is into
// mine (configErrors, errValidation), so the caller points it at the
// operator's line: the second entry's, named by its own title.
func TestMergeDocsRefusesAnIDTwice(t *testing.T) {
	base, mine, store := mergeBase(), mergeBase(), mergeBase()
	mine.Feeds[1].ID = new(0)
	mine.Categories[2].ID = new(int64(4))
	mine.Feeds = append(mine.Feeds, newFeed(new(0), "Gamma", "https://c.example.com/feed"))
	_, _, _, err := mergeDocs(&base, &mine, &store)
	var ces configErrors
	if !errors.As(err, &ces) || !errors.Is(err, errValidation) {
		t.Fatalf("mergeDocs = %v, want configErrors", err)
	}
	want := configErrors{
		{Pointer: "/categories/2/id", Msg: `category 4 "spain": id 4 is listed twice`},
		{Pointer: "/feeds/1/id", Msg: `feed 0 "Beta": id 0 is listed twice`},
		{Pointer: "/feeds/2/id", Msg: `feed 0 "Gamma": id 0 is listed twice`},
	}
	if !slices.Equal(ces, want) {
		t.Errorf("errors %+v, want %+v", ces, want)
	}
}

func TestDiffDocs(t *testing.T) {
	newBranch := categoryConfig{Path: "ai/robots", Description: "Robots"}
	for _, tc := range []struct {
		name string
		to   func(*configDoc)
		want []configChange
	}{
		{name: "identical documents", to: func(*configDoc) {}},
		{
			name: "a field change lists only that field",
			to:   func(d *configDoc) { d.Feeds[1].Tag = "tech" },
			want: []configChange{{Op: '~', Kind: "feed", Key: "12", Label: "Beta",
				Fields: []fieldChange{{Name: "tag", After: `"tech"`}}}},
		},
		{
			name: "a branch rename keeps its id",
			to:   func(d *configDoc) { d.Categories[2].Path = "españa" },
			want: []configChange{{Op: '~', Kind: "category", Key: "5", Label: "españa",
				Fields: []fieldChange{{Name: "path", Before: `"spain"`, After: `"españa"`}}}},
		},
		{
			name: "a feed URL change keeps its id",
			to:   func(d *configDoc) { d.Feeds[0].URL = "https://a2.example.com/feed" },
			want: []configChange{{Op: '~', Kind: "feed", Key: "0", Label: "Alpha",
				Fields: []fieldChange{{Name: "url", Before: `"https://a.example.com/feed"`, After: `"https://a2.example.com/feed"`}}}},
		},
		{
			name: "a removed transform",
			to:   func(d *configDoc) { d.Transforms = nil },
			want: []configChange{{Op: '-', Kind: "transform", Key: "deals", Label: "deals"}},
		},
		{
			name: "a new feed lists every field it sets",
			to: func(d *configDoc) {
				d.Feeds = append(d.Feeds, docFeed{feedConfig: feedConfig{Title: "New", URL: "https://n.example.com/feed", Tag: "x", ExpireDays: 7}})
			},
			want: []configChange{{Op: '+', Kind: "feed", Key: "new:2", Label: "New", Fields: []fieldChange{
				{Name: "title", After: `"New"`}, {Name: "url", After: `"https://n.example.com/feed"`},
				{Name: "tag", After: `"x"`}, {Name: "expire_days", After: "7"},
			}}},
		},
		{
			// DeleteCategoryBatch takes the whole subtree: one line, one cost.
			name: "a removed branch's removed sub-branch is not listed",
			to:   func(d *configDoc) { d.Categories = d.Categories[2:] },
			want: []configChange{{Op: '-', Kind: "category", Key: "0", Label: "ai"}},
		},
		{
			name: "a removed sub-branch whose parent stays is listed",
			to:   func(d *configDoc) { d.Categories = slices.Delete(d.Categories, 1, 2) },
			want: []configChange{{Op: '-', Kind: "category", Key: "4", Label: "ai/agents"}},
		},
		{
			// The new child is listed before its parent, under the parent's
			// name in another case: it is still added after the parent, as
			// the store matches names ignoring case.
			name: "a new branch follows its parent, matched ignoring case",
			to: func(d *configDoc) {
				d.Categories[0].Description = "AI"
				d.Categories[2].Description = "Spain"
				d.Categories = append([]categoryConfig{{Path: "AI/robots"}}, d.Categories...)
			},
			want: []configChange{
				{Op: '~', Kind: "category", Key: "0", Label: "ai", Fields: []fieldChange{{Name: "description", Before: `"Artificial intelligence"`, After: `"AI"`}}},
				{Op: '+', Kind: "category", Key: "new:0", Label: "AI/robots", Fields: []fieldChange{{Name: "path", After: `"AI/robots"`}}},
				{Op: '~', Kind: "category", Key: "5", Label: "spain", Fields: []fieldChange{{Name: "description", After: `"Spain"`}}},
			},
		},
		{
			name: "a field removed and one changed, in the document's order",
			to:   func(d *configDoc) { d.Categories[0].Tags, d.Categories[0].Tier = nil, new("must") },
			want: []configChange{{Op: '~', Kind: "category", Key: "0", Label: "ai", Fields: []fieldChange{
				{Name: "tags", Before: `["news"]`}, {Name: "tier", After: `"must"`},
			}}},
		},
		{
			// Apply order: feed and branch removals first (they run in their
			// own sessions), then dedup_days, transforms, recipes, watch, the
			// profile, branches depth first, feeds, the tree's sources, and
			// last the removals of watch rules, recipes and transforms, in
			// that order (a recipe naming a transform goes before it).
			name: "changes come in apply order",
			to: func(d *configDoc) {
				d.Feeds = d.Feeds[:1]
				d.Feeds[0].Tag = "tech"
				d.Categories = slices.Delete(d.Categories, 1, 2)
				d.Categories[1].Description = "Spain"
				d.Categories = append(d.Categories, newBranch)
				d.DedupDays = 0
				d.Transforms = map[string]string{"t2": "prompt: x\n"}
				d.Recipes = map[string]Recipe{"default": {Pipe: []string{"#sanitize"}}}
				d.Watch = map[string]string{"go": "title=/go/i"}
				d.RelevanceProfile = nil
				d.CategorySources = nil
			},
			want: []configChange{
				{Op: '-', Kind: "feed", Key: "12", Label: "Beta"},
				{Op: '-', Kind: "category", Key: "4", Label: "ai/agents"},
				{Op: '~', Kind: "dedup_days", Fields: []fieldChange{{Name: "dedup_days", Before: "30"}}},
				{Op: '+', Kind: "transform", Key: "t2", Label: "t2", Fields: []fieldChange{{Name: "spec", After: `"prompt: x\n"`}}},
				{Op: '~', Kind: "recipe", Key: "default", Label: "default", Fields: []fieldChange{{Name: "pipe", Before: `["#sanitize","#minify"]`, After: `["#sanitize"]`}}},
				{Op: '+', Kind: "watch", Key: "go", Label: "go", Fields: []fieldChange{{Name: "spec", After: `"title=/go/i"`}}},
				{Op: '~', Kind: "relevance_profile", Fields: []fieldChange{{Name: "relevance_profile", Before: `"Go and security"`}}},
				{Op: '+', Kind: "category", Key: "new:2", Label: "ai/robots", Fields: []fieldChange{{Name: "path", After: `"ai/robots"`}, {Name: "description", After: `"Robots"`}}},
				{Op: '~', Kind: "category", Key: "5", Label: "spain", Fields: []fieldChange{{Name: "description", After: `"Spain"`}}},
				{Op: '~', Kind: "feed", Key: "0", Label: "Alpha", Fields: []fieldChange{{Name: "tag", Before: `"news"`, After: `"tech"`}}},
				{Op: '~', Kind: "category_sources", Fields: []fieldChange{{Name: "tags", Before: `["english"]`}}},
				{Op: '-', Kind: "watch", Key: "rust", Label: "rust"},
				{Op: '-', Kind: "recipe", Key: "read", Label: "read"},
				{Op: '-', Kind: "transform", Key: "deals", Label: "deals"},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			from, to := mergeBase(), mergeBase()
			tc.to(&to)
			got, err := diffDocs(&from, &to)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.EqualFunc(got, tc.want, sameChange) {
				t.Errorf("diffDocs:\n%s\nwant\n%s", changesText(got), changesText(tc.want))
			}
		})
	}
}

// Only the edited document holds new entries: one in the document diffed
// from is the caller's error, never keyed by its position.
func TestDiffDocsRefusesNewEntryInFrom(t *testing.T) {
	for name, edit := range map[string]func(*configDoc){
		"a feed":   func(d *configDoc) { d.Feeds[1].ID = nil },
		"a branch": func(d *configDoc) { d.Categories[0].ID = nil },
	} {
		t.Run(name, func(t *testing.T) {
			from, to := mergeBase(), mergeBase()
			edit(&from)
			if _, err := diffDocs(&from, &to); err == nil || !strings.Contains(err.Error(), "no id") || errors.Is(err, errValidation) {
				t.Fatalf("diffDocs = %v, want the caller's error naming the entry with no id", err)
			}
		})
	}
}

// D204: a branch keeps the name the operator types, so a
// rename that changes only its case is a change, never matched away by
// the store's case-insensitive sibling key (categoryPathKey).
func TestMergeCaseOnlyRename(t *testing.T) {
	base, mine, store := mergeBase(), mergeBase(), mergeBase()
	mine.Categories[0].Path, mine.Categories[1].Path = "AI", "AI/agents"
	merged, conflicts, _, err := mergeDocs(&base, &mine, &store)
	if err != nil || conflicts != nil {
		t.Fatalf("mergeDocs = %v, %v", conflicts, err)
	}
	if merged.Categories[0].Path != "AI" || merged.Categories[1].Path != "AI/agents" {
		t.Fatalf("merged categories = %+v", merged.Categories)
	}
	got, err := diffDocs(&store, &merged)
	if err != nil {
		t.Fatal(err)
	}
	want := []configChange{
		{Op: '~', Kind: "category", Key: "0", Label: "AI", Fields: []fieldChange{{Name: "path", Before: `"ai"`, After: `"AI"`}}},
		{Op: '~', Kind: "category", Key: "4", Label: "AI/agents", Fields: []fieldChange{{Name: "path", Before: `"ai/agents"`, After: `"AI/agents"`}}},
	}
	if !slices.EqualFunc(got, want, sameChange) {
		t.Fatalf("diffDocs:\n%s\nwant\n%s", changesText(got), changesText(want))
	}
}

func sameChange(a, b configChange) bool {
	return a.Op == b.Op && a.Kind == b.Kind && a.Key == b.Key && a.Label == b.Label &&
		slices.Equal(a.Fields, b.Fields) && a.Cost == nil && b.Cost == nil && a.Effects == nil && b.Effects == nil
}

func changesText(cs []configChange) string {
	var b strings.Builder
	for _, c := range cs {
		b.WriteString(string(c.Op) + " " + c.Kind + " " + c.Key + " " + c.Label)
		for _, f := range c.Fields {
			b.WriteString("  " + f.Name + ": " + f.Before + " -> " + f.After)
		}
		b.WriteByte('\n')
	}
	return b.String()
}

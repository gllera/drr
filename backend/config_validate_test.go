package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"drr/aitx"
	"drr/internal/jsonx"
)

// The config editor's end-state validation (D204; the config
// editor design's "The change list" and Part 2's "Command authority"): the
// merged document is judged as the store it leaves, before anything is
// written. Every error is reported, not only the first, each with a pointer
// into merged and a message that names its entry.

// endState validates, in one read session, a copy of the store's document as
// edit leaves it, against the store's document as the session read it (the
// plan's store and merged). remote marks the caller as an HTTP one.
func endState(t *testing.T, remote bool, edit func(doc *configDoc)) error {
	t.Helper()
	_, err := endStateDoc(t, remote, edit)
	return err
}

// endStateDoc is endState with the merged document as validateEndState left
// it.
func endStateDoc(t *testing.T, remote bool, edit func(doc *configDoc)) (configDoc, error) {
	t.Helper()
	ctx := context.Background()
	if remote {
		ctx = withRemoteCaller(ctx)
	}
	var (
		merged configDoc
		verr   error
	)
	if err := withDBCtx(ctx, false, func(ctx context.Context, db *DB) error {
		store, reads, err := readConfigDoc(ctx, db, true)
		if err != nil {
			return err
		}
		raw, err := jsonx.Marshal(store)
		if err != nil {
			return err
		}
		if err := jsonx.Unmarshal(raw, &merged); err != nil {
			return err
		}
		edit(&merged)
		_, verr = validateEndState(ctx, reads, &store, &merged)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return merged, verr
}

// endErrors is err as a configErrors, which must also be errValidation (the
// CLI's exit 4, HTTP's 400).
func endErrors(t *testing.T, err error) configErrors {
	t.Helper()
	var ces configErrors
	if !errors.As(err, &ces) || len(ces) == 0 || !errors.Is(err, errValidation) {
		t.Fatalf("validateEndState = %v (%T), want configErrors that are errValidation", err, err)
	}
	return ces
}

// hasError reports whether ces holds an error at pointer whose message holds
// sub.
func hasError(ces configErrors, pointer, sub string) bool {
	for _, e := range ces {
		if e.Pointer == pointer && strings.Contains(e.Msg, sub) {
			return true
		}
	}
	return false
}

func errorsText(ces configErrors) string {
	var b strings.Builder
	for _, e := range ces {
		fmt.Fprintf(&b, "  %q %s\n", e.Pointer, e.Msg)
	}
	return b.String()
}

// The store's own document, unchanged, is a valid end state, for a local and
// a remote caller alike.
func TestValidateEndStateAccepts(t *testing.T) {
	seedConfigFixture(t)
	for _, remote := range []bool{false, true} {
		if err := endState(t, remote, func(*configDoc) {}); err != nil {
			t.Fatalf("remote %v: the unchanged document = %v", remote, err)
		}
	}
}

// D204: a valid end state comes back as the store's writers will
// keep it, in the same places (the same indices and ids, by which lineOfError
// maps a pointer): a recipe as normalizeRecipe leaves it, a feed as
// normalizeFeed does (a new one too), the profile as validateProfile returns
// it (a blank one absent), a branch's description trimmed as
// prepareNewCategory and prepareCategoryPatch trim it, and every source
// list in the order the store lists a holder's set, ascending. An end state
// that fails is left as written.
func TestValidateEndStateNormalizes(t *testing.T) {
	seedConfigFixture(t)
	edit := func(d *configDoc) {
		d.Recipes["read"] = Recipe{Ingest: " #feed ", Pipe: []string{"#readability ", " ", "#default"}, Secrets: []string{" s1 "}}
		d.RelevanceProfile = new("  Go and Rust\n")
		ai := docBranchOf(d, 0)
		ai.Description, ai.Tags = " Artificial intelligence\n", []string{"tech", "news"}
		docBranchOf(d, 1).Feeds = nil
		docBranchOf(d, 2).Feeds = []string{"https://b.example.com/feed", "https://a.example.com/feed"}
		d.CategorySources.Tags = []string{"spanish", "english"}
		alpha := docFeedOf(d, 0)
		alpha.Ingest, alpha.Secrets = "#feed\t", []string{"", " s1"}
		d.Feeds = append(d.Feeds, docFeed{feedConfig: feedConfig{Title: "C", URL: "https://c.example.com/feed", Pipe: []string{"  #default"}}})
	}
	want := storeDoc(t)
	edit(&want)
	want.Recipes["read"] = Recipe{Ingest: "#feed", Pipe: []string{"#readability", "#default"}, Secrets: []string{"s1"}}
	want.RelevanceProfile = new("Go and Rust")
	ai := docBranchOf(&want, 0)
	ai.Description, ai.Tags = "Artificial intelligence", []string{"news", "tech"}
	docBranchOf(&want, 2).Feeds = []string{"https://a.example.com/feed", "https://b.example.com/feed"}
	want.CategorySources.Tags = []string{"english", "spanish"}
	alpha := docFeedOf(&want, 0)
	alpha.Ingest, alpha.Secrets = "#feed", []string{"s1"}
	want.Feeds[2].Pipe = []string{"#default"}
	for _, remote := range []bool{false, true} {
		got, err := endStateDoc(t, remote, edit)
		if err != nil {
			t.Fatalf("remote %v: validateEndState = %v", remote, err)
		}
		if docJSON(t, &got) != docJSON(t, &want) {
			t.Errorf("remote %v: the end state is\n%s\nwant\n%s", remote, docJSON(t, &got), docJSON(t, &want))
		}
	}

	got, err := endStateDoc(t, false, func(d *configDoc) { d.RelevanceProfile = new(" \n") })
	if err != nil || got.RelevanceProfile != nil {
		t.Errorf("a blank profile: %v, profile %q; want it absent", err, orZero(got.RelevanceProfile))
	}

	broken := func(d *configDoc) {
		edit(d)
		d.Feeds[1].Title = ""
	}
	written := storeDoc(t)
	broken(&written)
	got, err = endStateDoc(t, false, broken)
	if ces := endErrors(t, err); len(ces) != 1 || ces[0].Pointer != "/feeds/1/title" {
		t.Fatalf("errors:\n%swant one at /feeds/1/title", errorsText(ces))
	}
	if docJSON(t, &got) != docJSON(t, &written) {
		t.Errorf("a failing end state was changed:\n%s\nwant it as written\n%s", docJSON(t, &got), docJSON(t, &written))
	}
}

// D204: one key names a list entry in the change list, its id as
// text, or new:<index> for an entry without one, so diffDocs's keys, the end
// check's lookup of a change's entry and the apply's (entryOf) cannot drift.
// Id 0 is an id (D5, D42).
func TestEntryKey(t *testing.T) {
	for _, tc := range []struct {
		id   *int
		i    int
		want string
	}{{nil, 0, "new:0"}, {nil, 7, "new:7"}, {new(0), 3, "0"}, {new(12), 0, "12"}} {
		if got := entryKey(tc.id, tc.i); got != tc.want {
			t.Errorf("entryKey(%v, %d) = %q, want %q", tc.id, tc.i, got, tc.want)
		}
	}
	if got := entryKey(new(int64(0)), 2); got != "0" {
		t.Errorf("a branch's id 0: entryKey = %q, want \"0\"", got)
	}
	if got := entryKey[int64](nil, 2); got != "new:2" {
		t.Errorf("a new branch: entryKey = %q, want \"new:2\"", got)
	}

	from, to := mergeBase(), mergeBase()
	to.Feeds[0].Title = "Alpha 2"
	to.Feeds = append(to.Feeds, newFeed(nil, "Gamma", "https://c.example.com/feed"))
	to.Categories[0].Description = "AI"
	to.Categories = append(to.Categories, categoryConfig{Path: "ai/tools"})
	cs, err := diffDocs(&from, &to)
	if err != nil {
		t.Fatal(err)
	}
	listed := &configPlan{Changes: cs}
	for _, i := range []int{0, 2} { // feed 12 is unchanged
		key := entryKey(to.Feeds[i].ID, i)
		if changeOf(listed, "feed", key) == nil {
			t.Errorf("diffDocs lists no feed %s:\n%s", key, changesText(cs))
		}
		if got := entryOf(key, to.Feeds, func(f docFeed) string { return idText(f.ID) }); got != &to.Feeds[i] {
			t.Errorf("entryOf(%q) = %v, want feed %d of the document", key, got, i)
		}
	}
	for _, i := range []int{0, 3} { // branches 4 and 5 are unchanged
		key := entryKey(to.Categories[i].ID, i)
		if changeOf(listed, "category", key) == nil {
			t.Errorf("diffDocs lists no branch %s:\n%s", key, changesText(cs))
		}
		if got := entryOf(key, to.Categories, func(b categoryConfig) string { return idText(b.ID) }); got != &to.Categories[i] {
			t.Errorf("entryOf(%q) = %v, want branch %d of the document", key, got, i)
		}
	}
}

// Three bad feeds give three errors, each with its pointer, each message
// naming its entry (feed 0 is a feed, D5, D42), joined one per line.
func TestValidateEndStateCollectsAll(t *testing.T) {
	seedConfigFixture(t)
	err := endState(t, false, func(d *configDoc) {
		d.Feeds[0].URL = "nope"
		d.Feeds[1].Title = ""
		d.Feeds = append(d.Feeds, docFeed{feedConfig: feedConfig{Title: "C", URL: "https://c.example.com/feed", Recipe: "nosuch"}})
	})
	ces := endErrors(t, err)
	want := configErrors{
		{Pointer: "/feeds/0/url", Msg: `feed 0 "Alpha & Co": invalid url "nope"`},
		{Pointer: "/feeds/1/title", Msg: `feed 1 "": title is required`},
		{Pointer: "/feeds/2", Msg: `new feed "C": recipe "nosuch" does not exist (available: default, read)`},
	}
	if len(ces) != len(want) {
		t.Fatalf("errors:\n%swant\n%s", errorsText(ces), errorsText(want))
	}
	for i := range want {
		if ces[i] != want[i] {
			t.Errorf("error %d = %+v, want %+v", i, ces[i], want[i])
		}
	}
	lines := strings.Split(err.Error(), "\n")
	if len(lines) != 3 || lines[1] != want[1].Msg {
		t.Errorf("Error() = %q, want the three messages one per line", err.Error())
	}
}

func TestValidateEndStateUnknownID(t *testing.T) {
	for _, tc := range []struct {
		name, pointer, msg string
		edit               func(*configDoc)
	}{
		{"feed", "/feeds/1/id", `"Beta": unknown id 99`, func(d *configDoc) { d.Feeds[1].ID = new(99) }},
		{"branch", "/categories/2/id", `"Spain": unknown id 77`, func(d *configDoc) { d.Categories[2].ID = new(int64(77)) }},
		{"feed id used twice", "/feeds/2/id", `feed 0 "Again": id 0 is listed twice`, func(d *configDoc) {
			d.Feeds = append(d.Feeds, docFeed{ID: new(0), feedConfig: feedConfig{Title: "Again", URL: "https://c.example.com/feed"}})
		}},
		{"branch id used twice", "/categories/3/id", `category 0 "Elsewhere": id 0 is listed twice`, func(d *configDoc) {
			d.Categories = append(d.Categories, categoryConfig{ID: new(int64(0)), Path: "Elsewhere"})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seedConfigFixture(t)
			// A remote caller's check reads the change list, which a
			// repeated id has none of: the edit is refused all the same.
			for _, remote := range []bool{false, true} {
				ces := endErrors(t, endState(t, remote, tc.edit))
				if len(ces) != 1 || !hasError(ces, tc.pointer, tc.msg) {
					t.Fatalf("remote %v: errors:\n%swant one at %s holding %s", remote, errorsText(ces), tc.pointer, tc.msg)
				}
			}
		})
	}
}

// Review focus 3: two feeds trading URLs, or two sibling branches trading
// names, leave a valid end state whose writes collide mid-session, so the
// edit is refused and the message says to make it in two. A URL or a name
// that a deletion in the same edit frees is free: deletions run first.
func TestValidateEndStateRefusesSwaps(t *testing.T) {
	const swap = "which stays: change one, save, then the other"
	for _, tc := range []struct {
		name string
		edit func(*configDoc)
		want map[string]string // pointer → message; none: valid
	}{
		{"URLs", func(d *configDoc) {
			d.Feeds[0].URL, d.Feeds[1].URL = d.Feeds[1].URL, d.Feeds[0].URL
		}, map[string]string{
			"/feeds/0/url": `feed 0 "Alpha & Co": takes the URL of feed 1, ` + swap,
			"/feeds/1/url": `feed 1 "Beta": takes the URL of feed 0, ` + swap,
		}},
		{"a new feed takes a URL that moves", func(d *configDoc) {
			d.Feeds[1].URL = "https://c.example.com/feed"
			d.Categories[1].Feeds = []string{"https://c.example.com/feed"}
			d.Feeds = append(d.Feeds, docFeed{feedConfig: feedConfig{Title: "New", URL: "https://b.example.com/feed"}})
		}, map[string]string{
			"/feeds/2/url": `new feed "New": takes the URL of feed 1, ` + swap,
		}},
		{"a URL a deletion frees", func(d *configDoc) {
			d.Feeds = d.Feeds[:1]
			d.Feeds = append(d.Feeds, docFeed{feedConfig: feedConfig{Title: "New", URL: "https://b.example.com/feed"}})
		}, nil},
		{"sibling names", func(d *configDoc) {
			d.Categories[0].Path, d.Categories[1].Path, d.Categories[2].Path = "Spain", "Spain/Agents", "ai"
		}, map[string]string{
			"/categories/0/path": `category 0 "Spain": takes the name of category 2, ` + swap,
			"/categories/2/path": `category 2 "ai": takes the name of category 0, ` + swap,
		}},
		{"a new branch takes a name that moves", func(d *configDoc) {
			d.Categories[2].Path = "Spain and Portugal"
			d.Categories = append(d.Categories, categoryConfig{Path: "spain"})
		}, map[string]string{
			"/categories/3/path": `new category "spain": takes the name of category 2, ` + swap,
		}},
		{"a name a deletion frees", func(d *configDoc) {
			d.Categories = d.Categories[:2]
			d.Categories[0].Path, d.Categories[1].Path = "Spain", "Spain/Agents"
		}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seedConfigFixture(t)
			err := endState(t, false, tc.edit)
			if tc.want == nil {
				if err != nil {
					t.Fatalf("validateEndState = %v, want valid", err)
				}
				return
			}
			ces := endErrors(t, err)
			if len(ces) != len(tc.want) {
				t.Fatalf("errors:\n%swant %d", errorsText(ces), len(tc.want))
			}
			for ptr, msg := range tc.want {
				if !hasError(ces, ptr, msg) {
					t.Errorf("no error %s %q in:\n%s", ptr, msg, errorsText(ces))
				}
			}
		})
	}
}

// A branch keeps its parent: the store cannot move one. Renaming the parent,
// which rewrites its sub-branches' paths, is no move; removing the parent of
// a branch the document keeps, or naming a parent the document lacks for a
// new branch, is refused.
func TestValidateEndStateRefusesMove(t *testing.T) {
	const move = "moving a branch to another parent is not supported"
	for _, tc := range []struct {
		name, pointer, msg string
		edit               func(*configDoc)
	}{
		{"to a sibling", "/categories/1/path", `category 1 "Spain/Agents": ` + move, func(d *configDoc) { d.Categories[1].Path = "Spain/Agents" }},
		{"to the top", "/categories/1/path", `category 1 "Agents": ` + move, func(d *configDoc) { d.Categories[1].Path = "Agents" }},
		{"under a new branch", "/categories/1/path", move, func(d *configDoc) {
			d.Categories[1].Path = "Fresh/Agents"
			d.Categories = append(d.Categories, categoryConfig{Path: "Fresh"})
		}},
		// Fix wave F4: the parent kept its id and changed its name, so the
		// error says the path to write, not a move.
		{"a renamed parent left behind", "/categories/1/path", `category 1 "AI/Agents": its parent, category 0, is now "ML": write its path as ML/Agents`, func(d *configDoc) {
			d.Categories[0].Path = "ML"
		}},
		{"a renamed parent left behind, and the branch renamed", "/categories/1/path", `category 1 "AI/Bots": its parent, category 0, is now "ML": write its path as ML/Bots`, func(d *configDoc) {
			d.Categories[0].Path, d.Categories[1].Path = "ML", "AI/Bots"
		}},
		{"a renamed parent, and another one written", "/categories/1/path", `category 1 "Spain/Agents": ` + move + ` (its parent is category 0, "ML" in this document)`, func(d *configDoc) {
			d.Categories[0].Path, d.Categories[1].Path = "ML", "Spain/Agents"
		}},
		{"the parent removed", "/categories/0/path", `category 1 "AI/Agents": its parent, category 0 "AI", is removed`, func(d *configDoc) {
			d.Categories = d.Categories[1:]
		}},
		{"a new branch's missing parent", "/categories/3/path", `new category "Nowhere/Child": its parent "Nowhere" is not in the document`, func(d *configDoc) {
			d.Categories = append(d.Categories, categoryConfig{Path: "Nowhere/Child"})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seedConfigFixture(t)
			ces := endErrors(t, endState(t, false, tc.edit))
			if len(ces) != 1 || !hasError(ces, tc.pointer, tc.msg) {
				t.Fatalf("errors:\n%swant one at %s holding %s", errorsText(ces), tc.pointer, tc.msg)
			}
		})
	}
	// Removing a branch removes its subtree (removeCategory,
	// DeleteCategoryBatch), so a descendant the document keeps by id is
	// refused, naming that descendant, however deep it sits.
	t.Run("an ancestor removed under a kept descendant", func(t *testing.T) {
		seedConfigFixture(t)
		if _, err := runCategory(t, "add", "--parent", "1", "Coding"); err != nil {
			t.Fatal(err)
		}
		ces := endErrors(t, endState(t, false, func(d *configDoc) {
			d.Categories = slices.DeleteFunc(d.Categories, func(b categoryConfig) bool { return *b.ID == 0 || *b.ID == 1 })
		}))
		if len(ces) != 1 || !hasError(ces, "/categories/0/path", `category 3 "AI/Agents/Coding": its parent, category 1 "AI/Agents", is removed`) {
			t.Fatalf("errors:\n%s", errorsText(ces))
		}
	})
	t.Run("a parent renamed with its sub-branches", func(t *testing.T) {
		seedConfigFixture(t)
		if err := endState(t, false, func(d *configDoc) {
			d.Categories[0].Path, d.Categories[1].Path = "ML", "ML/Agents"
			d.Categories = append(d.Categories, categoryConfig{Path: "ML/Tools"}, categoryConfig{Path: "ml/Agents/Coding"},
				categoryConfig{Path: "Fresh/Child"}, categoryConfig{Path: "Fresh"})
		}); err != nil {
			t.Fatalf("validateEndState = %v", err)
		}
	})
}

// A recipe goes with the last feed that named it, removed or re-pointed in
// the same document (the design's end-state example).
func TestValidateEndStateRecipeRemovedWithLastFeed(t *testing.T) {
	for name, edit := range map[string]func(*configDoc){
		"feed removed":    func(d *configDoc) { d.Feeds = d.Feeds[1:] },
		"feed re-pointed": func(d *configDoc) { d.Feeds[0].Recipe = "" },
	} {
		t.Run(name, func(t *testing.T) {
			seedConfigFixture(t)
			if err := endState(t, false, func(d *configDoc) {
				delete(d.Recipes, "read")
				edit(d)
			}); err != nil {
				t.Fatalf("validateEndState = %v", err)
			}
		})
	}
}

func TestValidateEndStateRecipeStillNamed(t *testing.T) {
	seedConfigFixture(t)
	ces := endErrors(t, endState(t, false, func(d *configDoc) { delete(d.Recipes, "read") }))
	if !hasError(ces, "", `recipe "read" is removed, but it is still named by feed 0 "Alpha & Co"`) {
		t.Fatalf("errors:\n%s", errorsText(ces))
	}
}

// A transform removed while a pipe still names it is refused, naming the feed.
func TestValidateEndStateTransformStillNamed(t *testing.T) {
	seedConfigFixture(t)
	if err := (&AddCmd{Title: "Gamma", URL: "https://c.example.com/feed", Pipe: []string{"#ai name=deals", "#default"}}).Run(); err != nil {
		t.Fatal(err)
	}
	ces := endErrors(t, endState(t, false, func(d *configDoc) { delete(d.Transforms, "deals") }))
	if !hasError(ces, "", `transform "deals" is removed, but it is still named by feed 2 "Gamma"`) {
		t.Fatalf("errors:\n%s", errorsText(ces))
	}
}

func TestValidateEndStateDefaultRecipe(t *testing.T) {
	seedConfigFixture(t)
	ces := endErrors(t, endState(t, false, func(d *configDoc) { delete(d.Recipes, "default") }))
	if !hasError(ces, "", `cannot remove the reserved "default" recipe`) {
		t.Fatalf("errors:\n%s", errorsText(ces))
	}
}

// A #digest feed names its transform in its URL: a transform it names may
// not change to another use, nor go (D159).
func TestValidateEndStateDigestTransform(t *testing.T) {
	seedConfigFixture(t)
	seedDigestTransform(t, "digest", digestSpec)
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		return db.AddFeed(ctx, &Feed{Title: "Daily", URL: "digest:english?lang=English", Ingest: "#digest"})
	}); err != nil {
		t.Fatal(err)
	}
	ces := endErrors(t, endState(t, false, func(d *configDoc) { d.Transforms["digest"] = testTransformSpec }))
	if !hasError(ces, "/transforms/digest", `transform "digest" has use "rewrite", but #digest feeds feed(s) 2 name it`) {
		t.Fatalf("errors:\n%s", errorsText(ces))
	}
	ces = endErrors(t, endState(t, false, func(d *configDoc) { delete(d.Transforms, "digest") }))
	if !hasError(ces, "", `transform "digest" is removed, but it is still named by feed 2 "Daily"`) {
		t.Fatalf("errors:\n%s", errorsText(ces))
	}
}

// Each check of the end state, one row each: the error's pointer and part of
// its message. Other errors the same edit causes may come with it.
func TestValidateEndStateRefuses(t *testing.T) {
	summary := "use: summary\n" + testTransformSpec
	for _, tc := range []struct {
		name, pointer, msg string
		edit               func(*configDoc)
	}{
		{"version", "/version", "version 2 is newer than this drr supports", func(d *configDoc) { d.Version = 2 }},
		{"dedup_days", "/dedup_days", "dedup_days -1 is invalid", func(d *configDoc) { d.DedupDays = -1 }},
		{"transform spec", "/transforms/deals", `transform "deals"`, func(d *configDoc) { d.Transforms["deals"] = "prompt: [" }},
		{"new transform spec", "/transforms/fresh", `transform "fresh"`, func(d *configDoc) { d.Transforms["fresh"] = "nope" }},
		{"transform use under an ai step", "/transforms/deals", `transform "deals" has use "summary", but #ai runs only rewrite transforms and feed(s) 1 name it`, func(d *configDoc) {
			d.Transforms["deals"] = summary
			d.Feeds[1].Pipe = []string{"#ai name=deals", "#default"}
		}},
		{"a feed names a transform of another use", "/feeds/1", `feed 1 "Beta": pipe step "#ai name=deals": transform "deals" has use "summary"`, func(d *configDoc) {
			d.Transforms["deals"] = summary
			d.Feeds[1].Pipe = []string{"#ai name=deals", "#default"}
		}},
		{"transform removed under a recipe", "", `transform "deals" is removed, but it is still named by feed 0 "Alpha & Co" and recipe "read"`, func(d *configDoc) {
			delete(d.Transforms, "deals")
			d.Recipes["read"] = Recipe{Pipe: []string{"#ai name=deals", "#default"}}
		}},
		{"recipe", "/recipes/read", `recipe "read": `, func(d *configDoc) { d.Recipes["read"] = Recipe{Ingest: "#nope"} }},
		{"recipe over default", "/recipes/x", `recipe "x": a pipe holds at most one #strip`, func(d *configDoc) {
			d.Recipes["default"] = Recipe{Pipe: []string{"#sanitize", "#strip select=nav"}}
			d.Recipes["x"] = Recipe{Pipe: []string{"#strip select=aside", "#default"}}
		}},
		{"watch rule", "/watch/rust", `watch rule "rust"`, func(d *configDoc) { d.Watch["rust"] = "title=/(/" }},
		{"profile", "/relevance_profile", "relevance_profile: profile is over 2000 characters", func(d *configDoc) {
			d.RelevanceProfile = new(strings.Repeat("x", 2001))
		}},
		{"branch name", "/categories/2", `category 2 "Sp\tain": category name`, func(d *configDoc) { d.Categories[2].Path = "Sp\tain" }},
		{"tier", "/categories/2", `category 2 "Spain": tier must be`, func(d *configDoc) { d.Categories[2].Tier = new("urgent") }},
		{"sibling names", "/categories/3/path", `new category "spain": another branch of its parent has this name (names match ignoring case)`, func(d *configDoc) {
			d.Categories = append(d.Categories, categoryConfig{Path: "spain"})
		}},
		{"too many branches", "/categories", "the edit would leave 202 branches, at most 200", func(d *configDoc) {
			for i := range 199 {
				d.Categories = append(d.Categories, categoryConfig{Path: fmt.Sprintf("c%d", i)})
			}
		}},
		{"a source claimed twice", "/categories/2", `category 2 "Spain": tag "news" is already a source of`, func(d *configDoc) { d.Categories[2].Tags = []string{"news"} }},
		{"a branch's sources cap", "/categories/2", `category 2 "Spain": a category has at most 32 sources`, func(d *configDoc) {
			for i := range 33 {
				d.Categories[2].Tags = append(d.Categories[2].Tags, fmt.Sprintf("t%d", i))
			}
		}},
		{"a source that is no feed", "/category_sources", `category_sources: feed source "https://z.example.com/feed" is no feed`, func(d *configDoc) {
			d.CategorySources.Feeds = []string{"https://z.example.com/feed"}
		}},
		{"a source that names a new feed nowhere", "/categories/1", `category 1 "AI/Agents": feed source "https://z.example.com/feed" is no feed of the store or the document`, func(d *configDoc) {
			d.Categories[1].Feeds = []string{"https://z.example.com/feed"}
		}},
		{"a URL listed twice", "/feeds/1/url", `feed 1 "Beta": the url "https://a.example.com/feed" is listed twice (also feed 0 "Alpha & Co")`, func(d *configDoc) {
			d.Feeds[1].URL = d.Feeds[0].URL
		}},
		{"summarize on a digest feed", "/feeds/2", `new feed "Digest": digest feed: summarize is not allowed`, func(d *configDoc) {
			d.Feeds = append(d.Feeds, docFeed{feedConfig: feedConfig{Title: "Digest", URL: "digest:english?lang=English", Ingest: "#digest", Summarize: true}})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seedConfigFixture(t)
			ces := endErrors(t, endState(t, false, tc.edit))
			if !hasError(ces, tc.pointer, tc.msg) {
				t.Fatalf("errors:\n%swant one at %q holding %s", errorsText(ces), tc.pointer, tc.msg)
			}
		})
	}
}

// D204 (fix wave F2(a), ruling R28): sources name feeds by URL,
// and a feed by its id. A source left on the stored URL of a feed the edit
// keeps under a new URL, or deletes, is refused with what to write: the new
// URL in the holder's feeds too, or the source gone with its feed. A
// branch's and the tree's alike.
func TestValidateEndStateSourcesNameFeedsByURL(t *testing.T) {
	const b, b2 = "https://b.example.com/feed", "https://b2.example.com/feed"
	byTree := func(d *configDoc) {
		d.Categories[1].Feeds = nil
		d.CategorySources.Feeds = []string{b}
	}
	for _, tc := range []struct {
		name, pointer, msg string
		edit               func(*configDoc)
	}{
		{"a branch's feed under a new URL", "/categories/1",
			`category 1 "AI/Agents": feed 1 "Beta" now has URL ` + b2 + `: write it in this branch's feeds too (sources name feeds by URL)`,
			func(d *configDoc) { d.Feeds[1].URL = b2 }},
		{"a branch's feed deleted", "/categories/1",
			`category 1 "AI/Agents": feed 1 "Beta" is deleted: remove its URL from this branch's feeds too (sources name feeds by URL)`,
			func(d *configDoc) { d.Feeds = d.Feeds[:1] }},
		{"the tree's feed under a new URL", "/category_sources",
			`category_sources: feed 1 "Beta 2" now has URL ` + b2 + `: write it in the tree's feeds too (sources name feeds by URL)`,
			func(d *configDoc) {
				byTree(d)
				d.Feeds[1].URL, d.Feeds[1].Title = b2, "Beta 2"
			}},
		{"the tree's feed deleted", "/category_sources",
			`category_sources: feed 1 "Beta" is deleted: remove its URL from the tree's feeds too (sources name feeds by URL)`,
			func(d *configDoc) {
				byTree(d)
				d.Feeds = d.Feeds[:1]
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seedConfigFixture(t)
			ces := endErrors(t, endState(t, false, tc.edit))
			if len(ces) != 1 || !hasError(ces, tc.pointer, tc.msg) {
				t.Fatalf("errors:\n%swant one at %s: %s", errorsText(ces), tc.pointer, tc.msg)
			}
		})
	}
	// store import keeps its message: its document names no feed by id.
	t.Run("store import", func(t *testing.T) {
		seedConfigFixture(t)
		err := importDoc(`{"version":1,"categories":[{"path":"AI/Agents","feeds":["` + b2 + `"]}],"feeds":[]}`)
		if !errors.Is(err, errValidation) || !strings.Contains(err.Error(), `feed source "`+b2+`" is no feed of the store or the document`) {
			t.Fatalf("import = %v, want the source refused as no feed", err)
		}
	})
}

// Over HTTP each new or changed feed and recipe is judged against the store
// as the apply's write session will find it: without the feeds and recipes
// the document removes, and with each earlier write of the session made. So
// deleting the only feed that holds a command while adding another with it
// is refused (D114), naming the way to do it, and a local caller may do it.
func TestValidateEndStateRemoteDeleteHolderAndAdd(t *testing.T) {
	db, _ := setupTestDB(t)
	seedFeed(t, db, &Feed{Title: "A", URL: "https://a.example.com/feed", Ingest: "cmd-a"})
	replace := func(d *configDoc) {
		d.Feeds = []docFeed{{feedConfig: feedConfig{Title: "B", URL: "https://b.example.com/feed", Ingest: "cmd-a"}}}
	}
	ces := endErrors(t, endState(t, true, replace))
	if len(ces) != 1 || !hasError(ces, "/feeds/0", `new feed "B": ingest "cmd-a" is a new shell command`) ||
		!strings.Contains(ces[0].Msg, "(drr feed add -i)") || !strings.Contains(ces[0].Msg, "only what this edit removes holds it") {
		t.Fatalf("errors:\n%s", errorsText(ces))
	}
	if err := endState(t, false, replace); err != nil {
		t.Fatalf("a local caller: %v", err)
	}
	// A recipe the edit removes holds nothing for the edit's writes either.
	storeCommands(t, "r", "cmd-r")
	ces = endErrors(t, endState(t, true, func(d *configDoc) {
		delete(d.Recipes, "r")
		d.Feeds[0].Ingest = "cmd-r"
	}))
	if len(ces) != 1 || !hasError(ces, "/feeds/0", `feed 0 "A": ingest "cmd-r" is a new shell command`) ||
		!strings.Contains(ces[0].Msg, "(drr feed upd -i)") || !strings.Contains(ces[0].Msg, "only what this edit removes holds it") {
		t.Fatalf("errors:\n%s", errorsText(ces))
	}
	// Adding the feed first and removing the holder in a later edit works.
	if err := endState(t, true, func(d *configDoc) {
		d.Feeds = append(d.Feeds, docFeed{feedConfig: feedConfig{Title: "B", URL: "https://b.example.com/feed", Ingest: "cmd-a"}})
	}); err != nil {
		t.Fatalf("adding beside the holder: %v", err)
	}
}

// The remote check follows the apply's order: two feeds trading commands pass
// against the store as read, but the second write finds the first already
// made, as the write session's own check would (D114, D200, D202).
func TestValidateEndStateRemoteFollowsApplyOrder(t *testing.T) {
	db, _ := setupTestDB(t)
	seedFeed(t, db, &Feed{Title: "A", URL: "https://a.example.com/feed", Ingest: "cmd-a", Secrets: []string{"s1"}})
	seedFeed(t, db, &Feed{Title: "C", URL: "https://c.example.com/feed", Ingest: "cmd-c"})
	seedFeed(t, db, &Feed{Title: "E", URL: "https://e.example.com/feed", Ingest: "cmd-e"})
	for _, tc := range []struct {
		name, pointer, msg string
		edit               func(*configDoc)
	}{
		{"commands traded", "/feeds/2", `feed 2 "E": ingest "cmd-c" is a new shell command`, func(d *configDoc) {
			d.Feeds[1].Ingest, d.Feeds[2].Ingest = "cmd-e", "cmd-c"
		}},
		{"a new grant", "/feeds/1", `feed 1 "C": secret scope "s1" is a new grant for the shell command "cmd-c"`, func(d *configDoc) {
			d.Feeds[1].Secrets = []string{"s1"}
		}},
		{"a pairing on a new host", "/feeds/3", `new feed "D": secret scope "s1" of the shell command "cmd-a" is new for the host "d.example.com"`, func(d *configDoc) {
			d.Feeds = append(d.Feeds, docFeed{feedConfig: feedConfig{Title: "D", URL: "https://d.example.com/feed", Ingest: "cmd-a", Secrets: []string{"s1"}}})
		}},
		{"a new recipe command", "/recipes/r", `recipe "r": pipe step "cmd-z" is a new shell command`, func(d *configDoc) {
			d.Recipes["r"] = Recipe{Pipe: []string{"cmd-z"}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ces := endErrors(t, endState(t, true, tc.edit))
			if len(ces) != 1 || !hasError(ces, tc.pointer, tc.msg) || strings.Contains(ces[0].Msg, "this edit removes") {
				t.Fatalf("errors:\n%swant one at %s holding %s", errorsText(ces), tc.pointer, tc.msg)
			}
			if err := endState(t, false, tc.edit); err != nil {
				t.Fatalf("a local caller: %v", err)
			}
		})
	}
	// A recipe holding a stored command, and a feed reusing one where it is
	// held, pass.
	if err := endState(t, true, func(d *configDoc) {
		d.Recipes["r"] = Recipe{Ingest: "cmd-c"}
		d.Feeds[1].Title = "C2"
	}); err != nil {
		t.Fatalf("stored commands: %v", err)
	}
}

// D204: the remote check is linear in the edit. It keeps the
// store's command set up to date as each staged write lands, never building
// it again per write, which grew with the square of the edit: an end state
// of 5,000 feeds, each a write naming a stored command, validates over HTTP
// in under 2 s. A time bound, not a benchmark; the race detector's slowdown
// voids it.
func TestValidateEndStateRemoteScales(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector's slowdown voids a time bound")
	}
	db, _ := setupTestDB(t)
	seedFeed(t, db, &Feed{Title: "A", URL: "https://a.example.com/feed", Ingest: "cmd-a", Pipe: []string{"#sanitize", "step-a"}})
	start := time.Now()
	err := endState(t, true, func(d *configDoc) {
		for i := range scaleFeeds {
			d.Feeds = append(d.Feeds, docFeed{feedConfig: feedConfig{
				Title: fmt.Sprintf("F%d", i), URL: fmt.Sprintf("https://f%d.example.com/feed", i),
				Ingest: "cmd-a", Pipe: []string{"#sanitize", "step-a"},
			}})
		}
	})
	took := time.Since(start)
	if err != nil {
		t.Fatalf("validateEndState = %v", err)
	}
	t.Logf("%d feeds: %v", scaleFeeds, took)
	if took > 2*time.Second {
		t.Errorf("%d new feeds over HTTP validated in %v, want under 2s", scaleFeeds, took)
	}
}

const scaleFeeds = 5000

// D204: the staged store's command set is commandsIn's over its
// recipes and feeds after every staged write, so the remote check's verdicts
// are the ones a set built again per write gives: a command another value
// still holds stays, the last holder's replacement drops it, a value named
// twice in one pipe counts twice, and a new feed or recipe adds its own.
func TestStagedStoreKeepsCommandsIn(t *testing.T) {
	recipes := map[string]Recipe{
		"default": {Pipe: []string{"#sanitize", "#minify"}},
		"r":       {Ingest: "cmd-r", Pipe: []string{"step-x", "step-x"}},
	}
	feeds := map[int]*Feed{
		0: {Ingest: "cmd-a", Pipe: []string{"step-x"}},
		1: {Ingest: "cmd-a"},
		2: {Ingest: "cmd-b", Pipe: []string{"#default", "step-y"}},
	}
	s := newStagedStore(maps.Clone(recipes), maps.Clone(feeds))
	same := func(step string) {
		t.Helper()
		if want := commandsIn(s.recipes, s.feeds); !maps.Equal(s.cmds, want) {
			t.Fatalf("%s: cmds %v, want commandsIn's %v", step, slices.Sorted(maps.Keys(s.cmds)), slices.Sorted(maps.Keys(want)))
		}
	}
	same("built")
	for _, w := range []struct {
		step string
		put  func()
	}{
		{"one of cmd-a's two holders replaced", func() { s.putFeed(0, &Feed{Ingest: "cmd-c"}) }},
		{"cmd-a's last holder replaced", func() { s.putFeed(1, &Feed{Ingest: "cmd-b"}) }},
		{"step-x's double holder replaced", func() { s.putRecipe("r", Recipe{Ingest: "cmd-r"}) }},
		{"cmd-b's last holder replaced", func() { s.putFeed(2, &Feed{Pipe: []string{"step-y"}}) }},
		{"a new feed", func() { s.putFeed(-4, &Feed{Ingest: "cmd-a", Pipe: []string{"step-z"}}) }},
		{"a new recipe", func() { s.putRecipe("n", Recipe{Pipe: []string{"step-x"}}) }},
		{"the new feed replaced", func() { s.putFeed(-4, &Feed{}) }},
		{"an unchanged write", func() { s.putRecipe("n", Recipe{Pipe: []string{"step-x"}}) }},
	} {
		w.put()
		same(w.step)
	}
	var none *stagedStore // a store with nothing removed: writes are no-ops
	none.putFeed(0, &Feed{})
	none.putRecipe("r", Recipe{})
}

// The editor refuses "#default x=1" in a feed pipe, at the feed entry as every normalizeFeed error is (D218 B1).
func TestValidateEndStateRefusesDefaultWithParameters(t *testing.T) {
	seedConfigFixture(t)
	ces := endErrors(t, endState(t, false, func(d *configDoc) { d.Feeds[0].Pipe = []string{"#default x=1"} }))
	if !hasError(ces, "/feeds/0", "#default takes no parameters") {
		t.Fatalf("no error at /feeds/0 in:\n%s", errorsText(ces))
	}
}

// A transform named summary must have use: summary (D218 B2): the
// summary engine looks it up by name and, with another use, every summary
// stops with only a log warning.
func TestCheckSummaryName(t *testing.T) {
	err := checkSummaryName("summary", aitx.UseRewrite)
	if err == nil || !strings.Contains(err.Error(), "summary") || !strings.Contains(err.Error(), string(aitx.UseRewrite)) {
		t.Fatalf("checkSummaryName(summary, rewrite) = %v, want an error naming summary and the use", err)
	}
	for _, name := range []string{"summary", "brief"} {
		if err := checkSummaryName(name, aitx.UseSummary); err != nil {
			t.Errorf("checkSummaryName(%q, summary) = %v, want nil", name, err)
		}
	}
	if err := checkSummaryName("deals", aitx.UseRewrite); err != nil {
		t.Errorf("checkSummaryName(deals, rewrite) = %v, want nil", err)
	}
}

func TestSetTransformRefusesSummaryWithAnotherUse(t *testing.T) {
	setupTestDB(t)
	err := transformSet(t, "summary", testTransformSpec) // use defaults to rewrite
	var br badRequest
	if !errors.As(err, &br) || !strings.Contains(err.Error(), "summary") {
		t.Fatalf("set summary with use rewrite = %v, want a badRequest naming summary", err)
	}
}

func TestValidateEndStateRefusesSummaryWithAnotherUse(t *testing.T) {
	seedConfigFixture(t)
	ces := endErrors(t, endState(t, false, func(d *configDoc) { d.Transforms["summary"] = testTransformSpec }))
	if !hasError(ces, "/transforms/summary", `transform "summary"`) {
		t.Fatalf("no error at /transforms/summary in:\n%s", errorsText(ces))
	}
}

// A title of only spaces is no title (D218 B6).
func TestValidateEndStateRefusesBlankTitle(t *testing.T) {
	seedConfigFixture(t)
	ces := endErrors(t, endState(t, false, func(d *configDoc) { d.Feeds[0].Title = "   " }))
	if !hasError(ces, "/feeds/0/title", "title is required") {
		t.Fatalf("no title error in:\n%s", errorsText(ces))
	}
}

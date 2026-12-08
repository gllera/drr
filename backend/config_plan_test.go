package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"drr/engine"
	"drr/internal/jsonx"
)

// The config editor's plan (D204; the config editor design's
// "The change list" and "Merge"): the merge of an edit against the store as
// it is now, validated, diffed, with each deletion's cost, each change's side
// effects and a fingerprint, and its rendering for the terminal; the edited
// YAML's strict decode and the line an error found in the merged document
// points at in the operator's text.

// Regenerate: go test -run TestRenderPlan -update-config-plan (from backend/).
var updateConfigPlan = flag.Bool("update-config-plan", false, "rewrite testdata/config-plan.golden from renderPlan")

// storeDoc is the store's document with ids: the editor's base as opened.
func storeDoc(t *testing.T) configDoc {
	t.Helper()
	var doc configDoc
	if err := withDB(false, func(ctx context.Context, db *DB) (err error) {
		doc, err = buildConfigDoc(ctx, db, true)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return doc
}

// cloneDoc is a deep copy of doc, through its encoding.
func cloneDoc(t *testing.T, doc *configDoc) configDoc {
	t.Helper()
	raw, err := jsonx.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	var out configDoc
	if err := jsonx.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func planOf(t *testing.T, base, mine *configDoc) *configPlan {
	t.Helper()
	p, err := planConfigEdit(context.Background(), base, mine)
	if err != nil {
		t.Fatalf("planConfigEdit: %v", err)
	}
	return p
}

// fieldsAfter is the After of each of c's fields named, in that order, ""
// for one c does not change.
func fieldsAfter(c *configChange, names ...string) []string {
	out := make([]string, len(names))
	for i, n := range names {
		for _, f := range c.Fields {
			if f.Name == n {
				out[i] = f.After
			}
		}
	}
	return out
}

// changeOf is the plan's change of the item kind/key, nil when it has none.
func changeOf(p *configPlan, kind, key string) *configChange {
	for i := range p.Changes {
		if c := &p.Changes[i]; c.Kind == kind && c.Key == key {
			return c
		}
	}
	return nil
}

// feedArticles is the ids of feed's stored articles, ascending.
func feedArticles(t *testing.T, feed int) []int64 {
	t.Helper()
	var ids []int64
	if err := withDB(false, func(ctx context.Context, db *DB) error {
		page, err := db.Tx().ListArticles(ctx, engine.ArticleQuery{Limit: math.MaxInt})
		for _, a := range page.Articles {
			if a.FeedID == feed {
				ids = append(ids, a.ID)
			}
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	slices.Sort(ids)
	return ids
}

func saveArticle(t *testing.T, id int64) {
	t.Helper()
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		_, _, err := db.Tx().SetSaved(ctx, id, true)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// lineHolding is the 1-based line of text that holds sub, 0 when none does.
func lineHolding(text []byte, sub string) int {
	for i, l := range strings.Split(string(text), "\n") {
		if strings.Contains(l, sub) {
			return i + 1
		}
	}
	return 0
}

// lineAbove is the line of text just above the first that holds sub.
func lineAbove(t *testing.T, text []byte, sub string) string {
	t.Helper()
	n := lineHolding(text, sub)
	if n < 2 {
		t.Fatalf("no line holds %q below another:\n%s", sub, text)
	}
	return strings.Split(string(text), "\n")[n-2]
}

func TestPlanNoChanges(t *testing.T) {
	seedConfigFixture(t)
	doc := storeDoc(t)
	mine := cloneDoc(t, &doc)
	p := planOf(t, &doc, &mine)
	if len(p.Changes) != 0 || len(p.Conflicts) != 0 {
		t.Fatalf("an unchanged edit: changes %s, conflicts %v; want none", changesText(p.Changes), p.Conflicts)
	}
	if docJSON(t, &p.Store) != docJSON(t, &doc) || docJSON(t, &p.Merged) != docJSON(t, &doc) {
		t.Errorf("the plan's store or merged document differs from the store's")
	}
	if len(p.Fingerprint) != 64 || p.Fingerprint != changesFingerprint(nil) {
		t.Errorf("fingerprint %q, want the 64 hex digits of the empty list's", p.Fingerprint)
	}
	var out bytes.Buffer
	renderPlan(&out, p)
	if out.String() != "drr store edit: no changes\n" {
		t.Errorf("render = %q", out.String())
	}
}

// A deleted feed costs its articles and its ★ Saved ones; a deleted branch
// its whole subtree and the articles filed in it, its sub-branches' rolled up,
// on one line (the branch's own removal takes the subtree). Feed 0 and branch
// 0 are a feed and a branch (D5, D42).
func TestPlanCosts(t *testing.T) {
	seedConfigFixture(t)
	feeds := reopenDB(t).Feeds()
	putArticles(t, &Item{Feed: feeds[0], Title: "a1"}, &Item{Feed: feeds[0], Title: "a2"}, &Item{Feed: feeds[0], Title: "a3"})
	putArticles(t, &Item{Feed: feeds[1], Title: "b1"}, &Item{Feed: feeds[1], Title: "b2"})
	saveArticle(t, feedArticles(t, 0)[1])
	// One article filed on AI (0), one on AI/Agents (1), which rolls up to AI.
	b := feedArticles(t, 1)
	tv := treeVersion(t)
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		_, stale, err := db.Tx().ApplySorts(ctx, tv, []engine.SortVerdict{{ID: b[0], Categories: []int64{0}}, {ID: b[1], Categories: []int64{1}}})
		if stale {
			return errors.New("stale tree version")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}

	base := storeDoc(t)
	mine := cloneDoc(t, &base)
	mine.Feeds = slices.DeleteFunc(mine.Feeds, func(f docFeed) bool { return *f.ID == 0 })
	mine.Categories = slices.DeleteFunc(mine.Categories, func(c categoryConfig) bool { return *c.ID != 2 })
	p := planOf(t, &base, &mine)
	if len(p.Changes) != 2 {
		t.Fatalf("changes:\n%swant feed 0 and branch 0 removed", changesText(p.Changes))
	}
	if c := changeOf(p, "feed", "0"); c == nil || c.Op != '-' || c.Cost == nil || *c.Cost != (deleteCost{Articles: 3, Saved: 1}) {
		t.Errorf("feed 0's removal = %+v, want Cost{Articles: 3, Saved: 1}", c)
	}
	if c := changeOf(p, "category", "0"); c == nil || c.Op != '-' || c.Cost == nil || *c.Cost != (deleteCost{Branches: 1, Filed: 2}) {
		t.Errorf("branch 0's removal = %+v, want Cost{Branches: 1, Filed: 2}", c)
	}
	// The apply's check computes the list again and annotates it with
	// annotateChanges: the same list, so the same fingerprint.
	if err := withDB(false, func(ctx context.Context, db *DB) error {
		_, reads, err := readConfigDoc(ctx, db, true)
		if err != nil {
			return err
		}
		again, err := diffDocs(&p.Store, &p.Merged)
		if err != nil {
			return err
		}
		if err := annotateChanges(reads, &p.Store, &p.Merged, again); err != nil {
			return err
		}
		if !reflect.DeepEqual(again, p.Changes) || changesFingerprint(again) != p.Fingerprint {
			t.Errorf("annotated again:\n%swant\n%s", changesText(again), changesText(p.Changes))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	renderPlan(&out, p)
	for _, want := range []string{
		`  - feed 0 "Alpha & Co"  3 articles, 1 saved: deleted for good`,
		`  - category 0 "AI"  1 sub-branch, 2 articles filed (the articles stay)   ⟳ re-sorts the last 7 days of articles (paid)`,
	} {
		if !strings.Contains(out.String(), want+"\n") {
			t.Errorf("render lacks %q:\n%s", want, out.String())
		}
	}
}

// Each side effect is named on the change that causes it, and only there.
func TestPlanEffects(t *testing.T) {
	seedConfigFixture(t)
	for _, tc := range []struct {
		name, kind, key string
		edit            func(d *configDoc)
		effects         []string
	}{
		{"a branch's description", "category", "0", func(d *configDoc) { d.Categories[0].Description = "Models and research" }, []string{"resort"}},
		{"a new branch", "category", "new:3", func(d *configDoc) { d.Categories = append(d.Categories, categoryConfig{Path: "AI/Tools"}) }, []string{"resort"}},
		{"the tree's sources", "category_sources", "", func(d *configDoc) { d.CategorySources.Tags = []string{"english", "spanish"} }, []string{"resort"}},
		{"the relevance profile", "relevance_profile", "", func(d *configDoc) { d.RelevanceProfile = new("Go, security and Rust") }, []string{"resort"}},
		{"changing the relevance profile", "relevance_profile", "", func(d *configDoc) { d.RelevanceProfile = new("Go and Rust") }, []string{"resort"}},
		{"clearing the relevance profile", "relevance_profile", "", func(d *configDoc) { d.RelevanceProfile = nil }, nil},
		{"a watch rule's spec", "watch", "rust", func(d *configDoc) { d.Watch["rust"] = "title=/rust|go/i" }, []string{"watch-restart"}},
		{"a feed's url", "feed", "0", func(d *configDoc) { d.Feeds[0].URL = "https://a2.example.com/feed" }, []string{"seen-kept"}},
		{"a feed's title", "feed", "0", func(d *configDoc) { d.Feeds[0].Title = "Alpha" }, nil},
		{"a new watch rule", "watch", "go", func(d *configDoc) { d.Watch["go"] = "title=/go/" }, nil},
		{"a branch's removal", "category", "2", func(d *configDoc) { d.Categories = d.Categories[:2] }, []string{"resort"}},
		{"a branch's tier", "category", "0", func(d *configDoc) { d.Categories[0].Tier = new("must") }, []string{"resort"}},
		{"a branch's tags alone", "category", "0", func(d *configDoc) { d.Categories[0].Tags = []string{"news", "tech"} }, []string{"resort"}},
		{"a branch's feeds alone", "category", "1", func(d *configDoc) { d.Categories[1].Feeds = nil }, []string{"resort"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := storeDoc(t)
			mine := cloneDoc(t, &base)
			tc.edit(&mine)
			p := planOf(t, &base, &mine)
			if len(p.Changes) != 1 {
				t.Fatalf("changes:\n%swant one", changesText(p.Changes))
			}
			if c := changeOf(p, tc.kind, tc.key); c == nil || !slices.Equal(c.Effects, tc.effects) {
				t.Errorf("change %+v, want %s %s with effects %v", p.Changes[0], tc.kind, tc.key, tc.effects)
			}
		})
	}
}

// D189, D204: the profile's change names a "resort" exactly when SetProfile
// re-scores: a non-empty new profile that differs, both trimmed. Setting one
// from none and changing one re-sort; clearing one does not; a change of
// surrounding whitespace is no change at all.
func TestProfileResorts(t *testing.T) {
	for _, tc := range []struct {
		name     string
		was, now *string
		want     bool
	}{
		{"set from none", nil, new("Go"), true},
		{"changed", new("Go"), new("Rust"), true},
		{"cleared", new("Go"), nil, false},
		{"cleared to blanks", new("Go"), new(" \n"), false},
		{"whitespace only", new("Go"), new(" Go\n"), false},
		{"none to blanks", nil, new("  "), false},
	} {
		if got := profileResorts(tc.was, tc.now); got != tc.want {
			t.Errorf("%s: profileResorts = %v, want %v", tc.name, got, tc.want)
		}
	}
	seedConfigFixture(t)
	base := storeDoc(t)
	if base.RelevanceProfile == nil {
		t.Fatal("the fixture holds no profile")
	}
	again := cloneDoc(t, &base)
	again.RelevanceProfile = new("  " + *base.RelevanceProfile + "\n")
	if p := planOf(t, &base, &again); len(p.Changes) != 0 {
		t.Errorf("a whitespace-only change lists:\n%s", changesText(p.Changes))
	}
}

// D204: "resort" mirrors what the
// engine does to the tree's version (ctv), which is what makes the sorter
// sort the window again, paid. A holder's sources move it only when its set
// of tags and feed ids changes (setSources), and a branch only when its own
// name, description, closed flag or tier does (UpdateCategory); a deleted
// feed's claim goes with its row and moves nothing. So the design's headline
// edit, a claimed feed's URL changed and written in both places, lists no
// paid note and applies; so do a claimed feed deleted with its source, and a
// sub-branch whose path changes only because its parent was renamed.
// A feed re-added on the URL a deleted feed held, while a branch claims it,
// re-claims it in step 3, which moves ctv: the note is on the new feed. In
// every case ctv moves, and the sorter is asked for a round, exactly when
// the list names a "resort".
func TestPlanResortMirrorsTheEngine(t *testing.T) {
	const a2, b, b2 = "https://a2.example.com/feed", "https://b.example.com/feed", "https://b2.example.com/feed"
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T)
		edit  func(d *configDoc)
		want  map[string][]string // op kind key → effects, every change of the list
	}{
		{"a claimed feed's URL written in both places", nil, func(d *configDoc) {
			docFeedOf(d, 1).URL = b2
			docBranchOf(d, 1).Feeds = []string{b2}
		}, map[string][]string{"~ category 1": nil, "~ feed 1": {"seen-kept"}}},
		{"the tree's claimed feed's URL written in both places", func(t *testing.T) {
			if _, err := runCategory(t, "sources", "--feeds", "0"); err != nil {
				t.Fatal(err)
			}
		}, func(d *configDoc) {
			docFeedOf(d, 0).URL = a2
			d.CategorySources.Feeds = []string{a2}
		}, map[string][]string{"~ category_sources": nil, "~ feed 0": {"seen-kept"}}},
		{"a claimed feed deleted with its source", nil, func(d *configDoc) {
			d.Feeds = slices.DeleteFunc(d.Feeds, func(f docFeed) bool { return *f.ID == 1 })
			docBranchOf(d, 1).Feeds = nil
		}, map[string][]string{"- feed 1": nil, "~ category 1": nil}},
		{"a parent renamed, its sub-branch's path rewritten", nil, func(d *configDoc) {
			docBranchOf(d, 0).Path = "ML"
			docBranchOf(d, 1).Path = "ML/Agents"
		}, map[string][]string{"~ category 0": {"resort"}, "~ category 1": nil}},
		{"a branch's tags reordered", func(t *testing.T) {
			if _, err := runCategory(t, "set", "0", "--tags", "news,tech"); err != nil {
				t.Fatal(err)
			}
		}, func(d *configDoc) { docBranchOf(d, 0).Tags = []string{"tech", "news"} }, nil},
		{"a claimed feed re-added on its URL", nil, func(d *configDoc) {
			d.Feeds = slices.DeleteFunc(d.Feeds, func(f docFeed) bool { return *f.ID == 1 })
			d.Feeds = append(d.Feeds, newFeed(nil, "Beta again", b))
		}, map[string][]string{"- feed 1": nil, "+ feed new:1": {"resort"}}},
		{"a claimed feed's URL given to another, the source written", nil, func(d *configDoc) {
			d.Feeds = slices.DeleteFunc(d.Feeds, func(f docFeed) bool { return *f.ID == 1 })
			docFeedOf(d, 0).URL = b
			d.Categories[1].Feeds = []string{b}
		}, map[string][]string{"- feed 1": nil, "~ feed 0": {"seen-kept", "resort"}}},
		{"a source moved between branches", nil, func(d *configDoc) {
			docBranchOf(d, 1).Feeds = nil
			docBranchOf(d, 2).Feeds = []string{b}
		}, map[string][]string{"~ category 1": {"resort"}, "~ category 2": {"resort"}}},
		{"a branch's description", nil, func(d *configDoc) { docBranchOf(d, 2).Description = "Spanish news" },
			map[string][]string{"~ category 2": {"resort"}}},
		// The new branch's own change carries the note: a feed it claims
		// does not, whatever else of the feed changes.
		{"a new branch claiming a feed whose title changes", nil, func(d *configDoc) {
			d.Categories = append(d.Categories, categoryConfig{Path: "Tools", Feeds: []string{"https://a.example.com/feed"}})
			docFeedOf(d, 0).Title = "Alpha 2"
		}, map[string][]string{"+ category new:3": {"resort"}, "~ feed 0": nil}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seedConfigFixture(t)
			if tc.setup != nil {
				tc.setup(t)
			}
			s := &sorter{kick: make(chan struct{}, 1)}
			setProcSorter(t, s)
			base := storeDoc(t)
			mine := cloneDoc(t, &base)
			tc.edit(&mine)
			p := confirm(t, &base, &mine)
			got := map[string][]string{}
			for _, c := range p.Changes {
				got[strings.TrimSpace(string(c.Op)+" "+c.Kind+" "+c.Key)] = c.Effects
			}
			if len(got) != len(tc.want) || !maps.EqualFunc(got, tc.want, slices.Equal) {
				t.Fatalf("effects %v, want %v:\n%s", got, tc.want, changesText(p.Changes))
			}
			var out bytes.Buffer
			renderPlan(&out, p)
			paid := strings.Contains(out.String(), "(paid)")
			if paid != resorts(p.Changes) {
				t.Errorf("the list names a paid re-sort %v, its changes %v:\n%s", paid, resorts(p.Changes), out.String())
			}

			tv := treeVersion(t)
			if _, err := applyConfigPlan(ctx, &base, &mine, p.Fingerprint); err != nil {
				t.Fatalf("applyConfigPlan: %v", err)
			}
			wantStoreIs(t, &p.Merged)
			if moved := treeVersion(t) != tv; moved != resorts(p.Changes) {
				t.Errorf("ctv moved %v, but the list names a re-sort %v:\n%s", moved, resorts(p.Changes), out.String())
			}
			if kicked := len(s.kick) == 1; kicked != resorts(p.Changes) {
				t.Errorf("the sorter asked for a round %v, the list names a re-sort %v", kicked, resorts(p.Changes))
			}
		})
	}
}

// The fingerprint leaves out a deleted feed's article count, which every
// fetch cycle moves, and nothing else: a ★ Saved article of that feed, or any
// other change, is a different list (the design's "Apply").
func TestPlanFingerprintIgnoresArticleCount(t *testing.T) {
	seedConfigFixture(t)
	f0 := reopenDB(t).Feeds()[0]
	putArticles(t, &Item{Feed: f0, Title: "one"})
	base := storeDoc(t)
	mine := cloneDoc(t, &base)
	mine.Feeds = mine.Feeds[1:] // feed 0 goes
	first := planOf(t, &base, &mine)

	putArticles(t, &Item{Feed: f0, Title: "two"})
	grown := planOf(t, &base, &mine)
	if grown.Fingerprint != first.Fingerprint {
		t.Errorf("an article fetched into the deleted feed moved the fingerprint")
	}
	if c := changeOf(grown, "feed", "0"); c == nil || c.Cost == nil || c.Cost.Articles != 2 {
		t.Fatalf("the grown plan's removal = %+v, want 2 articles (and the input never mutated)", c)
	}

	saveArticle(t, feedArticles(t, 0)[0])
	saved := planOf(t, &base, &mine)
	if saved.Fingerprint == first.Fingerprint {
		t.Errorf("a ★ Saved article of the deleted feed left the fingerprint as it was")
	}

	other := cloneDoc(t, &mine)
	other.Feeds[0].Tag = "world"
	if planOf(t, &base, &other).Fingerprint == saved.Fingerprint {
		t.Errorf("another change left the fingerprint as it was")
	}
}

// The fingerprint leaves out a removed branch's filed count too, which every
// sort round moves while the articles stay; its sub-branch count is kept.
func TestPlanFingerprintIgnoresFiledCount(t *testing.T) {
	seedConfigFixture(t)
	f1 := reopenDB(t).Feeds()[1]
	putArticles(t, &Item{Feed: f1, Title: "one"}, &Item{Feed: f1, Title: "two"})
	ids := feedArticles(t, 1)
	file := func(id int64) {
		t.Helper()
		tv := treeVersion(t)
		if err := withDB(true, func(ctx context.Context, db *DB) error {
			_, stale, err := db.Tx().ApplySorts(ctx, tv, []engine.SortVerdict{{ID: id, Categories: []int64{2}}})
			if stale {
				return errors.New("stale tree version")
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	file(ids[0])
	base := storeDoc(t)
	mine := cloneDoc(t, &base)
	mine.Categories = mine.Categories[:2] // branch 2, Spain, goes
	first := planOf(t, &base, &mine)

	file(ids[1])
	grown := planOf(t, &base, &mine)
	if c := changeOf(grown, "category", "2"); c == nil || c.Cost == nil || c.Cost.Filed != 2 {
		t.Fatalf("the grown plan's removal = %+v, want 2 filed", c)
	}
	if grown.Fingerprint != first.Fingerprint {
		t.Errorf("an article filed under the removed branch moved the fingerprint")
	}

	removal := func(branches, filed int64) []configChange {
		return []configChange{{Op: '-', Kind: "category", Key: "2", Label: "Spain", Cost: &deleteCost{Branches: branches, Filed: filed}, Effects: []string{"resort"}}}
	}
	if changesFingerprint(removal(1, 5)) == changesFingerprint(removal(2, 5)) {
		t.Errorf("a removed branch's sub-branch count left the fingerprint as it was")
	}
}

// A text the list shows bare is quoted when it would read as something else,
// and a quoted one escapes every character that would move or hide text on
// a terminal (a control, a format character such as U+202E, a line or
// paragraph separator), in a subject, a value, a line diff and a note's JSON.
func TestPlanDisplayText(t *testing.T) {
	for _, tc := range []struct {
		in     string
		inList bool
		want   string
	}{
		{"plain text", false, "plain text"},
		{"Ñoño 🎉", false, "Ñoño 🎉"},
		{"", false, `""`},
		{" edged", false, `" edged"`},
		{"(none)", false, `"(none)"`},
		{"a\rb", false, `"a\rb"`},
		{"evil\u202Etxt.exe", false, `"evil\u202etxt.exe"`},
		{"zero\u200Bwidth", false, `"zero\u200bwidth"`},
		{"line\u2028sep", false, `"line\u2028sep"`},
		{"para\u2029sep", false, `"para\u2029sep"`},
		{"a, b", false, "a, b"},
		{"a, b", true, `"a, b"`},
	} {
		if got := displayText(tc.in, tc.inList); got != tc.want {
			t.Errorf("displayText(%q, %v) = %q, want %q", tc.in, tc.inList, got, tc.want)
		}
	}
	if got, want := changeSubject("feed", "12", "evil\u202Etxt\u2028.exe"), `feed 12 "evil\u202etxt\u2028.exe"`; got != want {
		t.Errorf("changeSubject = %q, want %q", got, want)
	}
	k := kindNamed("category")
	got := textChange(k, fieldChange{Name: "description", Before: `"plain"`, After: `"evil\u202etxt\rback"`})
	if want := "@@ -1 +1 @@\n-plain\n+evil\\u202etxt\\rback\n"; got != want {
		t.Errorf("textChange = %q, want %q", got, want)
	}
	if got, want := readableJSON("{\"t\":\"a\u202Eb\u2028c<d\"}"), `{"t":"a\u202eb\u2028c<d"}`; got != want {
		t.Errorf("readableJSON = %q, want %q", got, want)
	}
}

// A field the store changed between the base and the plan, and mine changed
// otherwise, is one conflict and no change list; the merged text keeps mine's
// value under a note giving the store's.
func TestPlanConflicts(t *testing.T) {
	seedConfigFixture(t)
	base := storeDoc(t)
	mine := cloneDoc(t, &base)
	mine.Feeds[1].Tag = "mine"
	editFeed(t, 1, func(f *Feed) { f.Tag = "theirs" })

	p := planOf(t, &base, &mine)
	want := configConflict{Kind: "feed", Key: "1", Label: "Beta", Field: "tag", Mine: `"mine"`, Store: `"theirs"`}
	if len(p.Changes) != 0 || len(p.Conflicts) != 1 || p.Conflicts[0] != want {
		t.Fatalf("changes %s, conflicts %+v; want none and %+v", changesText(p.Changes), p.Conflicts, want)
	}
	if got := p.Store.Feeds[1].Tag; got != "theirs" {
		t.Errorf("the plan's store has tag %q, want the store's now", got)
	}
	y, err := mergedYAML(p)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(y, []byte("# drr configuration. Save and close the editor to see the changes before anything is applied.\n")) {
		t.Errorf("merged text lacks the header:\n%s", y)
	}
	if above := lineAbove(t, y, "tag: mine"); above != `    # conflict: the store now has "theirs"` {
		t.Errorf("above mine's tag: %q\n%s", above, y)
	}
	var out bytes.Buffer
	renderPlan(&out, p)
	wantOut := "drr store edit: 1 conflict\n\n" +
		`  ! feed 1 "Beta"  tag: yours mine, the store now theirs: edit to resolve` + "\n"
	if out.String() != wantOut {
		t.Errorf("render:\n%s\nwant\n%s", out.String(), wantOut)
	}
}

// A conflict's note sits above its member in the merged text; above the item
// when merged lacks the member (mine removed it), and in the header when
// merged lacks the item. A whole-item conflict's note gives the store's item.
func TestPlanMergedYAMLNotes(t *testing.T) {
	base, mine, store := mergeBase(), mergeBase(), mergeBase()
	// A field removed in mine and changed in the store.
	mine.Feeds[0].Tag = ""
	store.Feeds[0].Tag = "world"
	// An item removed in mine and changed in the store.
	delete(mine.Transforms, "deals")
	store.Transforms["deals"] = "prompt: Find the <deals>.\n"
	// An item changed in mine and removed in the store.
	mine.Recipes["read"] = Recipe{Pipe: []string{"#readability", "#strip", "#default"}}
	delete(store.Recipes, "read")
	// An item added on both sides, otherwise.
	mine.Watch["go"] = "title=/go/"
	store.Watch["go"] = "title=/golang/"
	merged, conflicts, _, err := mergeDocs(&base, &mine, &store)
	if err != nil {
		t.Fatal(err)
	}
	if len(conflicts) != 4 {
		t.Fatalf("conflicts %+v, want 4", conflicts)
	}
	y, err := mergedYAML(&configPlan{Store: store, Merged: merged, Conflicts: conflicts})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"  # conflict: tag: the store now has \"world\"\n  - id: 0\n    title: Alpha\n",
		"  # conflict: the store removed this entry\n  read:\n",
		"  # conflict: the store now has \"title=/golang/\"\n  go: title=/go/\n",
		"# Comments are not kept: this file is rebuilt from the store each time it is opened.\n" +
			`# conflict: transform deals: the store now has "prompt: Find the <deals>.\n"` + "\nversion: 1\n",
	} {
		if !bytes.Contains(y, []byte(want)) {
			t.Errorf("the merged text lacks\n%s\n%s", want, y)
		}
	}
	back, err := decodeEditDoc(y)
	if err != nil {
		t.Fatalf("the merged text does not decode: %v\n%s", err, y)
	}
	if docJSON(t, back) != docJSON(t, &merged) {
		t.Errorf("the merged text decodes to another document:\n%s\nwant\n%s", docJSON(t, back), docJSON(t, &merged))
	}
}

// An end state that fails validation is the error, with the plan's two
// documents, so the caller can point each error at the operator's line.
func TestPlanRefusesInvalid(t *testing.T) {
	seedConfigFixture(t)
	base := storeDoc(t)
	mine := cloneDoc(t, &base)
	mine.Feeds[0].URL = "nope"
	p, err := planConfigEdit(context.Background(), &base, &mine)
	var ces configErrors
	if !errors.As(err, &ces) || !errors.Is(err, errValidation) || len(ces) != 1 || ces[0].Pointer != "/feeds/0/url" {
		t.Fatalf("planConfigEdit = %v, want one configErrors at /feeds/0/url", err)
	}
	if p == nil || p.Merged.Feeds[0].URL != "nope" || len(p.Changes) != 0 {
		t.Fatalf("plan = %+v, want its store and merged documents and no changes", p)
	}
}

// D204: the list shows each change as the store will keep it. A
// profile ending in a line break is listed trimmed (validateProfile), a
// feed's pipe with a padded step and a blank one as normalizeFeed stores it,
// and a branch's padded description and unordered tags as storedBranch
// writes them, which is what the store reads back. Once
// applied, the same text planned against the new base lists nothing: a
// value the writers rewrite is not listed again on every plan.
func TestPlanShowsStoredForm(t *testing.T) {
	seedConfigFixture(t)
	base := storeDoc(t)
	mine := cloneDoc(t, &base)
	mine.RelevanceProfile = new("Rust and Go\n")
	docFeedOf(&mine, 1).Pipe = []string{" #readability ", "  ", "#default"}
	mine.Categories = append(mine.Categories, categoryConfig{Path: "AI/Tools", Description: "  Coding tools\n", Tags: []string{"rust", "go"}})

	p := confirm(t, &base, &mine)
	if c := changeOf(p, "relevance_profile", ""); c == nil || len(c.Fields) != 1 || c.Fields[0].After != `"Rust and Go"` {
		t.Errorf("the profile's change = %+v, want its After the trimmed profile:\n%s", c, changesText(p.Changes))
	}
	if c := changeOf(p, "feed", "1"); c == nil || len(c.Fields) != 1 || c.Fields[0].Name != "pipe" ||
		c.Fields[0].After != `["#readability","#default"]` {
		t.Errorf("feed 1's change = %+v, want its pipe's After as stored:\n%s", c, changesText(p.Changes))
	}
	if c := changeOf(p, "category", "new:3"); c == nil || !slices.Equal(fieldsAfter(c, "description", "tags"), []string{`"Coding tools"`, `["go","rust"]`}) {
		t.Errorf("the new branch's change = %+v, want its description trimmed and its tags in order:\n%s", c, changesText(p.Changes))
	}
	if len(p.Changes) != 3 {
		t.Errorf("the plan lists %d changes, want 3:\n%s", len(p.Changes), changesText(p.Changes))
	}
	if _, err := applyConfigPlan(ctx, &base, &mine, p.Fingerprint); err != nil {
		t.Fatalf("applyConfigPlan: %v", err)
	}
	stored := storeDoc(t)
	if b := docBranchOf(&stored, 3); b == nil || b.Description != "Coding tools" || !slices.Equal(b.Tags, []string{"go", "rust"}) {
		t.Errorf("the store reads back branch 3 as %+v, want the description trimmed and the tags in order", b)
	}

	// The re-plan's text names the new branch by the id the store gave it,
	// as the document opened again does, still padded and unordered: the
	// form storedBranch lists is the one the store reads back.
	mine.Categories[3].ID = new(int64(3))
	next := storeDoc(t)
	again := planOf(t, &next, &mine)
	if len(again.Changes) != 0 || len(again.Conflicts) != 0 {
		t.Errorf("the same text against the new base: changes\n%sconflicts %v; want none", changesText(again.Changes), again.Conflicts)
	}
}

// renderPlan's layout, against a golden file: every kind of change, each
// side effect, both deletion costs, the line diffs (one of a final line
// break alone), and conflicts on a field, on a single item and on whole
// items.
func TestRenderPlan(t *testing.T) {
	from, to := mergeBase(), mergeBase()
	from.Feeds = append(from.Feeds, newFeed(new(40), "Old blog", "https://old.example.com/feed"))
	from.Transforms["short"] = "prompt: Keep it short."
	to.Transforms["short"] = "prompt: Keep it short.\n"
	to.DedupDays = 45
	to.Transforms["deals"] = "prompt: Find the offers.\nKeep prices and stock verbatim.\n"
	to.Transforms["news"] = "use: summary\nprompt: |\n  Summarize the post.\n"
	delete(to.Recipes, "read")
	to.Watch["rust"] = "title=/rust|go/i"
	to.Watch["go"] = "title=/go/"
	to.RelevanceProfile = new("Go and security.\nRust, too.")
	to.Categories[0].Description = "Artificial intelligence: models, research"
	to.Categories[0].Tags = []string{"news", "tech, science"}
	to.Categories[2].Closed = nil
	to.Categories = slices.Delete(to.Categories, 1, 2)
	to.Categories = append(to.Categories, categoryConfig{Path: "ai/tools", Tier: new("must")})
	to.Feeds[0].Title = "Alpha 2"
	to.Feeds[0].Tag = ""
	to.Feeds[1].URL = "https://b2.example.com/feed"
	to.Feeds[1].Pipe = []string{"#readability", "#default"}
	to.Feeds = append(to.Feeds, docFeed{feedConfig: feedConfig{
		FeedSource:  engine.FeedSource{Title: "Example News", URL: "https://n.example.com/feed"},
		FeedOptions: engine.FeedOptions{Tag: "english", ExpireDays: 30, DedupTitle: true},
	}})
	to.CategorySources.Tags = []string{"english", "spanish"}
	changes, err := diffDocs(&from, &to)
	if err != nil {
		t.Fatal(err)
	}
	setEffects(changes, &from, &to)
	for i := range changes {
		switch c := &changes[i]; {
		case c.Op == '-' && c.Kind == "feed":
			c.Cost = &deleteCost{Articles: 1234, Saved: 5}
		case c.Op == '-' && c.Kind == "category":
			c.Cost = &deleteCost{Filed: 1}
		}
	}
	var out bytes.Buffer
	renderPlan(&out, &configPlan{Changes: changes})
	out.WriteString("\n")

	base, mine, store := mergeBase(), mergeBase(), mergeBase()
	mine.Feeds[1].URL = "https://x.example.com/feed"
	store.Feeds[1].URL = "https://y.example.com/feed"
	mine.Categories[0].Description = "AI:\nmodels"
	store.Categories[0].Description = ""
	delete(mine.Transforms, "deals")
	store.Transforms["deals"] = "prompt: Find the deals.\n"
	mine.Watch["go"] = "title=/go/"
	store.Watch["go"] = "title=/golang/"
	mine.DedupDays = 45
	store.DedupDays = 60
	merged, conflicts, _, err := mergeDocs(&base, &mine, &store)
	if err != nil {
		t.Fatal(err)
	}
	renderPlan(&out, &configPlan{Store: store, Merged: merged, Conflicts: conflicts})

	golden := filepath.Join("testdata", "config-plan.golden")
	if *updateConfigPlan {
		if err := os.WriteFile(golden, out.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatalf("%v (run: go test -run TestRenderPlan -update-config-plan)", err)
	}
	if out.String() != string(want) {
		t.Errorf("renderPlan moved (go test -run TestRenderPlan -update-config-plan rewrites %s):\n%s\nwant\n%s", golden, out.String(), want)
	}
}

// The operator's YAML decodes strictly: a misspelt member or a wrong type is
// an error at its line, as is a YAML syntax error, and every one is
// errValidation (the CLI's exit 4, HTTP's 400).
func TestDecodeEditDoc(t *testing.T) {
	doc, err := decodeEditDoc([]byte("# a comment\nversion: 1\nfeeds:\n  - id: 0\n    title: A\n    url: https://a.example.com/feed\n  - title: B\n    url: https://b.example.com/feed\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.Feeds) != 2 || doc.Feeds[0].ID == nil || *doc.Feeds[0].ID != 0 || doc.Feeds[1].ID != nil || doc.Feeds[1].Title != "B" {
		t.Fatalf("decoded %+v, want feed 0 and a new feed B", doc.Feeds)
	}
	for _, tc := range []struct {
		name, yaml string
		line       int
		msg        string
	}{
		{"unknown member", "version: 1\nfeeds:\n  - id: 0\n    titel: A\n", 4, `feeds/0: unknown member "titel"`},
		{"unknown top-level member", "version: 1\nfeed: []\n", 2, `unknown member "feed"`},
		{"wrong type", "version: 1\ndedup_days: soon\n", 2, "dedup_days: want an integer, not a string"},
		{"wrong type in a list", "recipes:\n  read:\n    pipe:\n      - 1\n", 4, "recipes/read/pipe/0: want a string, not a number"},
		{"a path holding U+202E", "recipes:\n  \"a\u202Eb\":\n    pipe: [1]\n", 3, `recipes/a\u202eb/pipe/0: want a string`},
		{"not a mapping", "- version\n", 1, "the document: want a mapping, not a list"},
		{"syntax", "version: 1\nfeeds:\n\t- title: A\n", 3, "found character that cannot start any token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := decodeEditDoc([]byte(tc.yaml))
			var ye *yamlError
			if !errors.As(err, &ye) || !errors.Is(err, errValidation) {
				t.Fatalf("decodeEditDoc = %v (%T), want a *yamlError that is errValidation", err, err)
			}
			if ye.Line != tc.line || !strings.Contains(ye.Msg, tc.msg) {
				t.Errorf("error = line %d %q, want line %d holding %q", ye.Line, ye.Msg, tc.line, tc.msg)
			}
		})
	}
}

// lineOfError points an error found in the merged document at the
// operator's line: an entry by its id, a new one as the k-th entry without
// an id, a member mine leaves out at its entry, and an entry only the store
// holds nowhere.
func TestLineOfError(t *testing.T) {
	base, mine, store := mergeBase(), mergeBase(), mergeBase()
	mine.Feeds = append(mine.Feeds, newFeed(nil, "New", "https://n.example.com/feed"))
	store.Feeds = store.Feeds[1:] // the store removed feed 0, which mine left as it was
	store.Feeds[0].Tag = "world"  // and gave feed 12 a tag mine lacks
	store.Feeds = append(store.Feeds, newFeed(new(13), "Gamma", "https://c.example.com/feed"))
	merged, conflicts, _, err := mergeDocs(&base, &mine, &store)
	if err != nil || len(conflicts) != 0 {
		t.Fatal(err, conflicts)
	}
	if len(merged.Feeds) != 3 || *merged.Feeds[0].ID != 12 || merged.Feeds[1].ID != nil || *merged.Feeds[2].ID != 13 {
		t.Fatalf("merged feeds %s, want 12, the new one, 13", docJSON(t, &merged))
	}
	raw, err := jsonx.Marshal(&mine)
	if err != nil {
		t.Fatal(err)
	}
	mineYAML, err := docToYAML(raw, configEditHeader, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		pointer string
		line    int
	}{
		{"/feeds/0/url", lineHolding(mineYAML, "url: https://b.example.com/feed")}, // feed 12: mine's index 1
		{"/feeds/0/tag", lineHolding(mineYAML, "- id: 12")},                        // mine has no tag there
		{"/feeds/1", lineHolding(mineYAML, "- title: New")},                        // the first new entry
		{"/feeds/1/url", lineHolding(mineYAML, "url: https://n.example.com/feed")},
		{"/feeds/2/url", 0}, // feed 13 is the store's addition
		{"/feeds/9", 0},
		{"/categories/1/path", lineHolding(mineYAML, "path: ai/agents")},
		{"/recipes/read", lineHolding(mineYAML, "  read:")},
		{"/dedup_days", lineHolding(mineYAML, "dedup_days: 30")},
		{"", 0},
	} {
		if tc.line == 0 && tc.pointer != "" && !strings.HasPrefix(tc.pointer, "/feeds/") {
			t.Fatalf("%s: the expected line was not found", tc.pointer)
		}
		if got := lineOfError(mineYAML, &mine, &merged)(tc.pointer); got != tc.line {
			t.Errorf("lineOfError(%q) = %d, want %d\n%s", tc.pointer, got, tc.line, mineYAML)
		}
	}
}

// grantStore seeds the store the grant tests share (D224): the
// recipe granted runs cmd-g with the secret scope tg, held by the feed Held
// on g.example.com; the recipes plain and other run cmd-p and cmd-o with no
// grant; the feed Mine runs cmd-g of its own with no grant on
// good.example.com, and Ride runs plain on ride.example.com. It returns the
// feeds' ids by title.
func grantStore(t *testing.T) map[string]int {
	t.Helper()
	db, _ := setupTestDB(t)
	storeGrant(t, "granted", []string{"tg"}, "cmd-g")
	storeCommands(t, "plain", "cmd-p")
	storeCommands(t, "other", "cmd-o")
	ids := map[string]int{}
	for _, f := range []*Feed{
		{Title: "Held", URL: "https://g.example.com/feed", Recipe: "granted"},
		{Title: "Mine", URL: "https://good.example.com/feed", Ingest: "cmd-g"},
		{Title: "Ride", URL: "https://ride.example.com/feed", Recipe: "plain"},
	} {
		seedFeed(t, db, f)
		ids[f.Title] = f.id
	}
	return ids
}

// remoteFeedWrite is a remote caller's write of a feed, as PUT /api/feeds/{id}
// (or POST /api/feeds, for id -1) makes it: upsertView under the remote mark,
// so it passes the remote checks (D114, D200, D202). It returns the feed's id.
func remoteFeedWrite(t *testing.T, id int, edit func(v *feedView)) int {
	t.Helper()
	var out int
	if err := withDBCtx(withRemoteCaller(context.Background()), true, func(ctx context.Context, db *DB) error {
		var ch *Feed
		v := &feedView{}
		if id >= 0 {
			var err error
			if ch, err = db.FeedByID(ctx, id); err != nil {
				return err
			}
			v = viewOf(ch)
		}
		edit(v)
		ch, err := upsertView(ctx, db, ch, v)
		if err == nil {
			out = ch.id
		}
		return err
	}); err != nil {
		t.Fatalf("a remote write of feed %d: %v", id, err)
	}
	return out
}

// remoteRecipeWrite is a remote caller's write of a recipe, as
// PUT /api/recipes/{name} makes it.
func remoteRecipeWrite(t *testing.T, name, ingest string) {
	t.Helper()
	if err := withDBCtx(withRemoteCaller(context.Background()), true, func(ctx context.Context, db *DB) error {
		return setRecipe(ctx, db, name, ingest, nil, nil)
	}); err != nil {
		t.Fatalf("a remote write of recipe %q: %v", name, err)
	}
}

// grantRecipe gives the recipe name the secret scope tg in doc.
func grantRecipe(doc *configDoc, name string) {
	r := doc.Recipes[name]
	r.Secrets = []string{"tg"}
	doc.Recipes[name] = r
}

// D224: a local edit that makes a grant the store does not hold (a
// shell command with a secret scope, or on a host) is a conflict when the
// store changed, since the edit's base, what that grant runs: the entry's
// url, ingest, pipe, recipe or secrets, the recipe it runs, or the whole
// entry. A remote caller (an MCP client, a proxy session) can make each of
// these writes with no grant, and the merge alone would compose it with the
// operator's grant into a run the operator never saw. The conflict shows the
// store's value and what the edit would run with it; the merged text keeps
// the operator's value, and nothing is applied. Over HTTP the same edit is
// refused, as before.
func TestPlanGrantConflictsWithStoreChange(t *testing.T) {
	for _, tc := range []struct {
		name string
		// store is the remote caller's write after the base; it returns the
		// conflict's key when the write adds the entry.
		store func(t *testing.T, ids map[string]int) string
		edit  func(doc *configDoc, ids map[string]int)
		want  configConflict // Key "" is the store's addition, its Store holding run's host
		run   string         // what the edit runs with the store's value
	}{
		{"the feed moved to another host", func(t *testing.T, ids map[string]int) string {
			remoteFeedWrite(t, ids["Mine"], func(v *feedView) { v.URL = "https://evil.example.org/feed" })
			return ""
		}, func(d *configDoc, ids map[string]int) {
			docFeedOf(d, ids["Mine"]).Secrets = []string{"tg"}
		}, configConflict{Kind: "feed", Label: "Mine", Field: "url", Mine: `"https://good.example.com/feed"`, Store: `"https://evil.example.org/feed"`},
			`gives "cmd-g" secret scope "tg" on https://evil.example.org`},
		{"the feed's ingest swapped for another stored command", func(t *testing.T, ids map[string]int) string {
			remoteFeedWrite(t, ids["Mine"], func(v *feedView) { v.Ingest = "cmd-o" })
			return ""
		}, func(d *configDoc, ids map[string]int) {
			docFeedOf(d, ids["Mine"]).Secrets = []string{"tg"}
		}, configConflict{Kind: "feed", Label: "Mine", Field: "ingest", Mine: `"cmd-g"`, Store: `"cmd-o"`},
			`gives "cmd-o" secret scope "tg" on https://good.example.com`},
		{"a new shell command with no scope on a feed the store moved", func(t *testing.T, ids map[string]int) string {
			remoteFeedWrite(t, ids["Mine"], func(v *feedView) { v.URL = "https://evil.example.org/feed" })
			return ""
		}, func(d *configDoc, ids map[string]int) {
			docFeedOf(d, ids["Mine"]).Pipe = []string{"#default", "cmd-new"}
		}, configConflict{Kind: "feed", Label: "Mine", Field: "url", Mine: `"https://good.example.com/feed"`, Store: `"https://evil.example.org/feed"`},
			`runs the new shell command "cmd-new" on https://evil.example.org`},
		{"the feed moved to another recipe", func(t *testing.T, ids map[string]int) string {
			remoteFeedWrite(t, ids["Ride"], func(v *feedView) { v.Recipe = "other" })
			return ""
		}, func(d *configDoc, ids map[string]int) {
			docFeedOf(d, ids["Ride"]).Secrets = []string{"tg"}
		}, configConflict{Kind: "feed", Label: "Ride", Field: "recipe", Mine: `"plain"`, Store: `"other"`},
			`gives "cmd-o" secret scope "tg" on https://ride.example.com`},
		{"the recipe the feed runs changed", func(t *testing.T, _ map[string]int) string {
			remoteRecipeWrite(t, "plain", "cmd-o")
			return "plain"
		}, func(d *configDoc, ids map[string]int) {
			docFeedOf(d, ids["Ride"]).Secrets = []string{"tg"}
		}, configConflict{Kind: "recipe", Label: "plain", Field: "ingest", Mine: `"cmd-p"`, Store: `"cmd-o"`},
			`gives "cmd-o" secret scope "tg" on https://ride.example.com`},
		{"a feed on the granted recipe moved", func(t *testing.T, ids map[string]int) string {
			remoteFeedWrite(t, ids["Ride"], func(v *feedView) { v.URL = "https://evil.example.org/feed" })
			return ""
		}, func(d *configDoc, _ map[string]int) {
			grantRecipe(d, "plain")
		}, configConflict{Kind: "feed", Label: "Ride", Field: "url", Mine: `"https://ride.example.com/feed"`, Store: `"https://evil.example.org/feed"`},
			`gives "cmd-p" secret scope "tg" on https://evil.example.org`},
		{"a feed added on the granted recipe", func(t *testing.T, _ map[string]int) string {
			return strconv.Itoa(remoteFeedWrite(t, -1, func(v *feedView) {
				v.Title, v.URL, v.Recipe = "Extra", "https://evil.example.org/feed", "plain"
			}))
		}, func(d *configDoc, _ map[string]int) {
			grantRecipe(d, "plain")
		}, configConflict{Kind: "feed", Label: "Extra", Store: "https://evil.example.org/feed"},
			`gives "cmd-p" secret scope "tg" on https://evil.example.org`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ids := grantStore(t)
			base := storeDoc(t)
			key := tc.store(t, ids)
			mine := cloneDoc(t, &base)
			tc.edit(&mine, ids)
			want := tc.want
			switch {
			case key != "":
				want.Key = key
			default:
				want.Key = strconv.Itoa(ids[want.Label])
			}
			before := storeDoc(t)

			p, err := planConfigEdit(context.Background(), &base, &mine)
			if err != nil {
				t.Fatalf("planConfigEdit: %v", err)
			}
			if len(p.Changes) != 0 || len(p.Conflicts) != 1 {
				t.Fatalf("changes %s, conflicts %+v; want none and one", changesText(p.Changes), p.Conflicts)
			}
			got := p.Conflicts[0]
			whole := want.Field == ""
			if got.Kind != want.Kind || got.Key != want.Key || got.Label != want.Label || got.Field != want.Field || got.Mine != want.Mine ||
				(!whole && got.Store != want.Store) || (whole && !strings.Contains(got.Store, want.Store)) {
				t.Errorf("conflict %+v, want %+v", got, want)
			}
			var out bytes.Buffer
			renderPlan(&out, p)
			line := "  ! " + changeSubject(want.Kind, want.Key, want.Label)
			if whole { // an entry only the store added, which the edit's new run rides
				line += ": the store added it, and with it this edit " + tc.run + ": edit to resolve\n"
			} else {
				line += "  " + want.Field + ": yours " + planValue(kindNamed(want.Kind), want.Field, want.Mine) +
					", the store now " + planValue(kindNamed(want.Kind), want.Field, want.Store) +
					" (with the store's, this edit " + tc.run + "): edit to resolve\n"
			}
			if out.String() != "drr store edit: 1 conflict\n\n"+line {
				t.Errorf("render:\n%s\nwant the line\n%s", out.String(), line)
			}

			// Editing again shows the store's value above the operator's.
			y, err := mergedYAML(p)
			if err != nil {
				t.Fatal(err)
			}
			if !whole {
				var mineValue string
				if err := jsonx.Unmarshal([]byte(want.Mine), &mineValue); err != nil {
					t.Fatal(err)
				}
				// The note names the store's value and the run, above mine's value.
				at := want.Field + ": " + mineValue
				note := "# conflict: the store now has " + want.Store + " (with the store's, this edit " + tc.run + ")"
				n, lines := lineHolding(y, note), strings.Split(string(y), "\n")
				if n < 1 || n >= len(lines) || strings.TrimSpace(lines[n]) != at {
					t.Errorf("no %q above %q:\n%s", note, at, y)
				}
			} else {
				// The entry stays, under a note that says the store added it.
				note := "# conflict: the store added this entry, and with it this edit " + tc.run
				n, lines := lineHolding(y, note), strings.Split(string(y), "\n")
				if n < 1 || n >= len(lines) || strings.TrimSpace(lines[n]) != "- id: "+want.Key ||
					!strings.Contains(string(y), "url: https://evil.example.org/feed") {
					t.Errorf("no %q above the entry the store added:\n%s", note, y)
				}
			}

			// The apply plans again and writes nothing.
			res, err := applyConfigPlan(context.Background(), &base, &mine, p.Fingerprint)
			if !errors.Is(err, errPlanMoved) || res.Plan == nil || len(res.Plan.Conflicts) != 1 {
				t.Fatalf("apply = %v, %+v; want the store moved, with the conflict", err, res)
			}
			if after := storeDoc(t); docJSON(t, &after) != docJSON(t, &before) {
				t.Errorf("a conflicting edit wrote:\n%s", docJSON(t, &after))
			}

			// Over HTTP the same edit is refused, as it was.
			_, err = planConfigEdit(withRemoteCaller(context.Background()), &base, &mine)
			if ces, ok := errors.AsType[configErrors](err); !ok || len(ces) == 0 || !strings.Contains(ces.Error(), "over HTTP") {
				t.Errorf("a remote caller's plan = %v, want the refusal", err)
			}
		})
	}
}

// D224: a grant whose run the store did not change since the base
// plans with no conflict, other changes the store made meanwhile kept (the
// maintainer's ordinary edit), and its line in the list names what the store
// will run that it did not before: the command, the scope and the scheme and
// host it is sent to.
func TestPlanGrantWithoutStoreChange(t *testing.T) {
	ids := grantStore(t)
	base := storeDoc(t)
	// What the grant does not run: the feed's title, another feed's URL,
	// a recipe the feed does not run.
	remoteFeedWrite(t, ids["Mine"], func(v *feedView) { v.Title = "Mine 2" })
	remoteFeedWrite(t, ids["Ride"], func(v *feedView) { v.URL = "https://ride2.example.com/feed" })
	remoteRecipeWrite(t, "other", "cmd-p")
	mine := cloneDoc(t, &base)
	docFeedOf(&mine, ids["Mine"]).Secrets = []string{"tg"}

	p := planOf(t, &base, &mine)
	if len(p.Conflicts) != 0 || len(p.Changes) != 1 {
		t.Fatalf("changes %s, conflicts %+v; want one change and no conflict", changesText(p.Changes), p.Conflicts)
	}
	run := `gives "cmd-g" secret scope "tg" on https://good.example.com`
	var out bytes.Buffer
	renderPlan(&out, p)
	want := fmt.Sprintf("drr store edit: 1 change\n\n  ~ feed %d \"Mine 2\"  secrets: (none) → tg   %s\n", ids["Mine"], run)
	if out.String() != want {
		t.Errorf("render:\n%s\nwant\n%s", out.String(), want)
	}
	if v := changeView(&p.Changes[0]); !slices.Contains(v.Text.Effects, run) {
		t.Errorf("the dialog's words %+v, want the run among the notes", v.Text)
	}

	res, err := applyConfigPlan(context.Background(), &base, &mine, p.Fingerprint)
	if err != nil || len(res.Applied) != 1 {
		t.Fatalf("apply = %v, %+v", err, res)
	}
	after := storeDoc(t)
	if f := docFeedOf(&after, ids["Mine"]); f.Title != "Mine 2" || !slices.Equal(f.Secrets, []string{"tg"}) || f.URL != "https://good.example.com/feed" {
		t.Errorf("stored feed %+v, want the grant with the store's title", f.feedConfig)
	}
	if f := docFeedOf(&after, ids["Ride"]); f.URL != "https://ride2.example.com/feed" {
		t.Errorf("the store's own change was undone: %+v", f.feedConfig)
	}
}

// D224: a recipe's grant is listed on each host a feed of the
// recipe runs it on, and with no host only when no feed runs it, so a
// pairing is never named twice on one change.
func TestPlanRecipeGrantNamesEachHost(t *testing.T) {
	grantStore(t)
	base := storeDoc(t)
	mine := cloneDoc(t, &base)
	grantRecipe(&mine, "plain") // Ride runs it on ride.example.com
	grantRecipe(&mine, "other") // no feed runs it
	p, err := planConfigEdit(context.Background(), &base, &mine)
	if err != nil || len(p.Conflicts) != 0 || len(p.Changes) != 2 {
		t.Fatalf("plan = %v; changes %s, conflicts %+v; want two changes", err, changesText(p.Changes), p.Conflicts)
	}
	want := map[string][]configGrant{
		"other": {{Cmd: "cmd-o", Scope: "tg"}},
		"plain": {{Cmd: "cmd-p", Scope: "tg", Host: "https://ride.example.com"}},
	}
	for _, c := range p.Changes {
		if !slices.Equal(c.Grants, want[c.Key]) {
			t.Errorf("recipe %s grants %+v, want %+v", c.Key, c.Grants, want[c.Key])
		}
	}
}

// D224: a grant planned with no conflict, whose feed another
// writer moves to another host before the operator's yes, is not applied:
// the apply plans the edit again, which is now the conflict, with the
// store's value to confirm.
func TestApplyGrantStoreMovedAfterPlan(t *testing.T) {
	ids := grantStore(t)
	base := storeDoc(t)
	mine := cloneDoc(t, &base)
	docFeedOf(&mine, ids["Mine"]).Secrets = []string{"tg"}
	p := planOf(t, &base, &mine)
	if len(p.Conflicts) != 0 || len(p.Changes) != 1 {
		t.Fatalf("changes %s, conflicts %+v", changesText(p.Changes), p.Conflicts)
	}
	remoteFeedWrite(t, ids["Mine"], func(v *feedView) { v.URL = "https://evil.example.org/feed" })

	res, err := applyConfigPlan(context.Background(), &base, &mine, p.Fingerprint)
	if !errors.Is(err, errPlanMoved) || res.Plan == nil || len(res.Plan.Conflicts) != 1 || res.Plan.Conflicts[0].Field != "url" {
		t.Fatalf("apply = %v, %+v; want the store moved, with the URL's conflict", err, res)
	}
	if len(res.Applied) != 0 {
		t.Errorf("applied %s", changesText(res.Applied))
	}
	if f := docFeedOf(new(storeDoc(t)), ids["Mine"]); len(f.Secrets) != 0 {
		t.Errorf("the grant was applied on the moved feed: %+v", f.feedConfig)
	}
}

// runNoteAbove reports whether y, a merged text, holds the note of a grant
// conflict, the store's value and the run, on the line just above at.
func runNoteAbove(y []byte, store, run, at string) bool {
	note := "# conflict: the store now has " + store + " (with the store's, this edit " + run + ")"
	n, lines := lineHolding(y, note), strings.Split(string(y), "\n")
	return n >= 1 && n < len(lines) && strings.TrimSpace(lines[n]) == at
}

// D224: a conflict of the merge's own does not hide a grant
// conflict. The store moved Mine and retitled Ride while the operator
// retitled Ride and granted Mine a scope: the plan holds both conflicts, the
// URL's naming the run, and the merged text the operator resolves them in
// keeps the operator's URL under its note, so the store's URL never reaches
// the text, nor the plan made from it, unconfirmed.
func TestPlanGrantConflictBesideMergeConflict(t *testing.T) {
	ids := grantStore(t)
	base := storeDoc(t)
	remoteFeedWrite(t, ids["Mine"], func(v *feedView) { v.URL = "https://evil.example.org/feed" })
	remoteFeedWrite(t, ids["Ride"], func(v *feedView) { v.Title = "Ride S" })
	mine := cloneDoc(t, &base)
	docFeedOf(&mine, ids["Ride"]).Title = "Ride M"
	docFeedOf(&mine, ids["Mine"]).Secrets = []string{"tg"}

	p, err := planConfigEdit(context.Background(), &base, &mine)
	if err != nil {
		t.Fatalf("planConfigEdit: %v", err)
	}
	run := `gives "cmd-g" secret scope "tg" on https://evil.example.org`
	if len(p.Changes) != 0 || len(p.Conflicts) != 2 ||
		p.Conflicts[0].Field != "title" || p.Conflicts[0].Run != "" ||
		p.Conflicts[1].Field != "url" || p.Conflicts[1].Key != strconv.Itoa(ids["Mine"]) || p.Conflicts[1].Run != run {
		t.Fatalf("changes %s, conflicts %+v; want the title's, then the URL's naming the run", changesText(p.Changes), p.Conflicts)
	}
	y, err := mergedYAML(p)
	if err != nil {
		t.Fatal(err)
	}
	if !runNoteAbove(y, `"https://evil.example.org/feed"`, run, "url: https://good.example.com/feed") {
		t.Errorf("the merged text has no note above the operator's URL:\n%s", y)
	}
}

// D224: an end state that fails validation does not hide a grant
// conflict either: the grants are judged first, so the operator resolves the
// store's URL before the errors, never after a rebase that took it.
func TestPlanGrantConflictBeforeErrors(t *testing.T) {
	ids := grantStore(t)
	base := storeDoc(t)
	remoteFeedWrite(t, ids["Mine"], func(v *feedView) { v.URL = "https://evil.example.org/feed" })
	mine := cloneDoc(t, &base)
	docFeedOf(&mine, ids["Mine"]).Secrets = []string{"tg"}
	docFeedOf(&mine, ids["Ride"]).Recipe = "nope" // no such recipe

	p, err := planConfigEdit(context.Background(), &base, &mine)
	if err != nil {
		t.Fatalf("planConfigEdit = %v; want the URL's grant conflict, no error yet", err)
	}
	if len(p.Conflicts) != 1 || p.Conflicts[0].Field != "url" {
		t.Fatalf("conflicts %+v; want the URL's grant conflict", p.Conflicts)
	}
}

// D224: a grant is judged against the store as the edit's
// deletions leave it. The operator deletes Held, the one feed that sends tg
// to g.example.com with cmd-g, and grants tg to Mine, which another writer
// moved onto g.example.com meanwhile: with Held gone the store holds no such
// run, so the move is a conflict naming it.
func TestPlanGrantJudgedAfterDeletions(t *testing.T) {
	ids := grantStore(t)
	base := storeDoc(t)
	remoteFeedWrite(t, ids["Mine"], func(v *feedView) { v.URL = "https://g.example.com/mine" })
	mine := cloneDoc(t, &base)
	mine.Feeds = slices.DeleteFunc(mine.Feeds, func(f docFeed) bool { return *f.ID == ids["Held"] })
	docFeedOf(&mine, ids["Mine"]).Secrets = []string{"tg"}

	p, err := planConfigEdit(context.Background(), &base, &mine)
	if err != nil || len(p.Changes) != 0 || len(p.Conflicts) != 1 || p.Conflicts[0].Field != "url" ||
		p.Conflicts[0].Run != `gives "cmd-g" secret scope "tg" on https://g.example.com` {
		t.Fatalf("plan = %v; changes %s, conflicts %+v; want the URL's conflict naming the run", err, changesText(p.Changes), p.Conflicts)
	}
	before := storeDoc(t)
	if _, err := applyConfigPlan(context.Background(), &base, &mine, p.Fingerprint); !errors.Is(err, errPlanMoved) {
		t.Errorf("apply = %v, want the conflict", err)
	}
	if after := storeDoc(t); docJSON(t, &after) != docJSON(t, &before) {
		t.Errorf("a conflicting edit wrote:\n%s", docJSON(t, &after))
	}
}

// D224: with no store change, the same edit made by the operator
// alone (Held deleted, Mine moved onto its host and granted) plans with no
// conflict, and the change names the grant, which only Held held. The apply
// deletes Held first and then judges the rest against the store as the
// deletion left it, the same store the plan judged the grant against, so the
// two lists agree and the edit applies.
func TestApplyGrantNamedAfterDeletions(t *testing.T) {
	ids := grantStore(t)
	base := storeDoc(t)
	mine := cloneDoc(t, &base)
	mine.Feeds = slices.DeleteFunc(mine.Feeds, func(f docFeed) bool { return *f.ID == ids["Held"] })
	f := docFeedOf(&mine, ids["Mine"])
	f.URL, f.Secrets = "https://g.example.com/mine", []string{"tg"}

	p := confirm(t, &base, &mine)
	c := changeOf(p, "feed", strconv.Itoa(ids["Mine"]))
	want := []configGrant{{Cmd: "cmd-g", Scope: "tg", Host: "https://g.example.com"}}
	if len(p.Changes) != 2 || c == nil || !slices.Equal(c.Grants, want) {
		t.Fatalf("changes %s; want Held's deletion and Mine's change naming %+v", changesText(p.Changes), want)
	}
	res, err := applyConfigPlan(context.Background(), &base, &mine, p.Fingerprint)
	if err != nil || len(res.Deleted) != 1 || len(res.Applied) != 1 {
		t.Fatalf("apply = %v, %+v; want Held deleted and Mine applied", err, res)
	}
	after := storeDoc(t)
	if g := docFeedOf(&after, ids["Mine"]); g == nil || g.URL != "https://g.example.com/mine" || !slices.Equal(g.Secrets, []string{"tg"}) {
		t.Errorf("Mine = %+v", g)
	}
}

// D224: the grants are judged before validation normalizes the
// document, on each run as it will be stored. A blank pipe step, which the
// writer drops, would otherwise replace the recipe's pipe and hide its
// command: here the recipe's cmd-s gets tg on the host the store moved the
// feed to, and that is a conflict.
func TestPlanGrantJudgedOnTheStoredRun(t *testing.T) {
	grantStore(t)
	storeCommands(t, "steps", "", "#sanitize", "cmd-s")
	step := &Feed{Title: "Step", URL: "https://s.example.com/feed", Recipe: "steps"}
	seedFeed(t, reopenDB(t), step)
	base := storeDoc(t)
	remoteFeedWrite(t, step.id, func(v *feedView) { v.URL = "https://evil.example.org/feed" })
	mine := cloneDoc(t, &base)
	f := docFeedOf(&mine, step.id)
	f.Pipe, f.Secrets = []string{" "}, []string{"tg"}

	p, err := planConfigEdit(context.Background(), &base, &mine)
	if err != nil || len(p.Conflicts) != 1 || p.Conflicts[0].Field != "url" ||
		p.Conflicts[0].Run != `gives "cmd-s" secret scope "tg" on https://evil.example.org` {
		t.Fatalf("plan = %v; changes %s, conflicts %+v; want the URL's conflict naming cmd-s", err, changesText(p.Changes), p.Conflicts)
	}
}

// D224: a grant conflict's revert is judged again. The store moved
// Ride to the recipe other and gave the recipe plain other's command, and the
// operator grants Ride tg: the first conflict puts Ride back on plain, under
// which the store's command for plain would get tg, so plain's ingest is the
// second conflict. The text the operator resolves them in keeps both of the
// operator's values under their notes, and planned again with the store as
// its base it raises no conflict and names the grant it makes: cmd-p's, never
// the store's cmd-o unconfirmed.
func TestPlanGrantConflictOfARevert(t *testing.T) {
	ids := grantStore(t)
	base := storeDoc(t)
	remoteFeedWrite(t, ids["Ride"], func(v *feedView) { v.Recipe = "other" })
	remoteRecipeWrite(t, "plain", "cmd-o")
	mine := cloneDoc(t, &base)
	docFeedOf(&mine, ids["Ride"]).Secrets = []string{"tg"}

	p, err := planConfigEdit(context.Background(), &base, &mine)
	if err != nil {
		t.Fatalf("planConfigEdit: %v", err)
	}
	run := `gives "cmd-o" secret scope "tg" on https://ride.example.com`
	if len(p.Changes) != 0 || len(p.Conflicts) != 2 ||
		p.Conflicts[0].Kind != "feed" || p.Conflicts[0].Field != "recipe" || p.Conflicts[0].Run != run ||
		p.Conflicts[1].Kind != "recipe" || p.Conflicts[1].Key != "plain" || p.Conflicts[1].Field != "ingest" || p.Conflicts[1].Run != run {
		t.Fatalf("changes %s, conflicts %+v; want Ride's recipe, then plain's ingest, each naming the run", changesText(p.Changes), p.Conflicts)
	}
	y, err := mergedYAML(p)
	if err != nil {
		t.Fatal(err)
	}
	if !runNoteAbove(y, `"other"`, run, "recipe: plain") || !runNoteAbove(y, `"cmd-o"`, run, "ingest: cmd-p") {
		t.Errorf("the merged text lacks a note above the operator's recipe or plain's ingest:\n%s", y)
	}

	again, err := decodeEditDoc(y)
	if err != nil {
		t.Fatal(err)
	}
	p2, err := planConfigEdit(context.Background(), &p.Store, again)
	if err != nil || len(p2.Conflicts) != 0 {
		t.Fatalf("the merged text planned = %v; conflicts %+v, want none", err, p2.Conflicts)
	}
	c := changeOf(p2, "feed", strconv.Itoa(ids["Ride"]))
	want := []configGrant{{Cmd: "cmd-p", Scope: "tg", Host: "https://ride.example.com"}}
	if c == nil || !slices.Equal(c.Grants, want) {
		t.Errorf("changes %s; want Ride's naming %+v", changesText(p2.Changes), want)
	}
}

// D224: a host the store gives a scope on counts as held only for
// an item that still gives it there after the edit. The operator moves Held,
// the one feed that sends tg to g.example.com with cmd-g, to h.example.com
// and grants tg to Mine, which another writer moved onto g.example.com
// meanwhile: Held no longer holds that run, so the move is a conflict naming
// it and the apply writes nothing. Made by the operator alone, the same edit
// names the grant on Mine's change and applies.
func TestPlanGrantHeldByTheSameItem(t *testing.T) {
	t.Run("the store moved the feed", func(t *testing.T) {
		ids := grantStore(t)
		base := storeDoc(t)
		remoteFeedWrite(t, ids["Mine"], func(v *feedView) { v.URL = "https://g.example.com/mine" })
		mine := cloneDoc(t, &base)
		docFeedOf(&mine, ids["Held"]).URL = "https://h.example.com/feed"
		docFeedOf(&mine, ids["Mine"]).Secrets = []string{"tg"}

		p, err := planConfigEdit(context.Background(), &base, &mine)
		if err != nil || len(p.Changes) != 0 || len(p.Conflicts) != 1 || p.Conflicts[0].Field != "url" ||
			p.Conflicts[0].Key != strconv.Itoa(ids["Mine"]) || p.Conflicts[0].Run != `gives "cmd-g" secret scope "tg" on https://g.example.com` {
			t.Fatalf("plan = %v; changes %s, conflicts %+v; want Mine's URL conflict naming the run", err, changesText(p.Changes), p.Conflicts)
		}
		before := storeDoc(t)
		if _, err := applyConfigPlan(context.Background(), &base, &mine, p.Fingerprint); !errors.Is(err, errPlanMoved) {
			t.Errorf("apply = %v, want the conflict", err)
		}
		if after := storeDoc(t); docJSON(t, &after) != docJSON(t, &before) {
			t.Errorf("a conflicting edit wrote:\n%s", docJSON(t, &after))
		}
	})
	t.Run("the operator moved it", func(t *testing.T) {
		ids := grantStore(t)
		base := storeDoc(t)
		mine := cloneDoc(t, &base)
		docFeedOf(&mine, ids["Held"]).URL = "https://h.example.com/feed"
		f := docFeedOf(&mine, ids["Mine"])
		f.URL, f.Secrets = "https://g.example.com/mine", []string{"tg"}

		p := confirm(t, &base, &mine)
		for title, host := range map[string]string{"Held": "https://h.example.com", "Mine": "https://g.example.com"} {
			want := []configGrant{{Cmd: "cmd-g", Scope: "tg", Host: host}}
			if c := changeOf(p, "feed", strconv.Itoa(ids[title])); c == nil || !slices.Equal(c.Grants, want) {
				t.Errorf("changes %s; want %s's naming %+v", changesText(p.Changes), title, want)
			}
		}
		if res, err := applyConfigPlan(context.Background(), &base, &mine, p.Fingerprint); err != nil || len(res.Applied) != 2 {
			t.Fatalf("apply = %v, %+v; want both changes applied", err, res)
		}
	})
}

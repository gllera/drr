package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"testing"

	"drr/engine"
)

// The config editor's apply (D204; the config editor design's
// "Apply"): the confirmed list is checked against the store again and
// applied exactly, deletions first in their own batched sessions (D77), then
// everything else in one write session that checks the store did not move;
// a store that moved writes nothing more and hands back a new list.

// confirm plans mine against base, as the list the operator confirms.
func confirm(t *testing.T, base, mine *configDoc) *configPlan {
	t.Helper()
	p := planOf(t, base, mine)
	if len(p.Conflicts) > 0 {
		t.Fatalf("the edit has conflicts: %+v", p.Conflicts)
	}
	return p
}

// docFeedOf is doc's feed id, nil when it has none.
func docFeedOf(doc *configDoc, id int) *docFeed {
	for i := range doc.Feeds {
		if f := &doc.Feeds[i]; f.ID != nil && *f.ID == id {
			return f
		}
	}
	return nil
}

// docBranchOf is doc's branch id, nil when it has none.
func docBranchOf(doc *configDoc, id int64) *categoryConfig {
	for i := range doc.Categories {
		if b := &doc.Categories[i]; b.ID != nil && *b.ID == id {
			return b
		}
	}
	return nil
}

// wantStoreIs fails unless the store's document (buildConfigDoc with ids)
// holds what merged holds: no change from one to the other, a new entry of
// merged matched to the store's by its URL or path.
func wantStoreIs(t *testing.T, merged *configDoc) {
	t.Helper()
	after := storeDoc(t)
	want := cloneDoc(t, merged)
	for i := range want.Feeds {
		if f := &want.Feeds[i]; f.ID == nil {
			for _, s := range after.Feeds {
				if s.URL == f.URL {
					f.ID = s.ID
				}
			}
		}
	}
	for i := range want.Categories {
		if b := &want.Categories[i]; b.ID == nil {
			for _, s := range after.Categories {
				if categoryPathKey(s.Path) == categoryPathKey(b.Path) {
					b.ID = s.ID
				}
			}
		}
	}
	cs, err := diffDocs(&after, &want)
	if err != nil {
		t.Fatal(err)
	}
	if len(cs) > 0 {
		t.Errorf("the store differs from the merged document; from the store to it:\n%s", changesText(cs))
	}
}

// keyed is a change list as op kind key lines, for a comparison.
func keyed(cs []configChange) []string {
	out := make([]string, len(cs))
	for i, c := range cs {
		out[i] = string(c.Op) + " " + c.Kind + " " + c.Key
	}
	return out
}

// D204: one change of every kind, additions, changes and
// removals, leaves the store as the merged document says, a member the edit
// removes included: an absent member is its default (the profile and the
// tree's sources cleared, a branch's tier cleared and its closed flag
// opened, a feed's pipe and tag cleared), never "leave it". A source moves
// between two branches in the one edit, and a new branch claims a feed the
// same edit adds.
func TestApplyEveryKind(t *testing.T) {
	seedConfigFixture(t)
	for _, c := range []interface{ Run() error }{
		&RecipeSetCmd{Name: "gone", Pipe: []string{"#readability", "#default"}},
		&WatchSetCmd{Name: "old", Match: []string{"title=/old/"}},
		&AddCmd{Title: "Delta", URL: "https://d.example.com/feed"},
	} {
		if err := c.Run(); err != nil {
			t.Fatal(err)
		}
	}
	if err := transformSet(t, "old", testTransformSpec); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "Gone"}, {"add", "--parent", "3", "Sub"}} {
		if _, err := runCategory(t, args...); err != nil {
			t.Fatal(args, err)
		}
	}
	editFeed(t, 1, func(f *Feed) { f.Pipe, f.Tag = []string{"#readability", "#default"}, "sports" })

	base := storeDoc(t)
	mine := cloneDoc(t, &base)
	mine.DedupDays = 60
	mine.Transforms["deals"] = "prompt: |\n  Find every offer in the post.\nfields:\n  offers:\n    list:\n      product: text\n      price: verbatim\ntemplate: |\n  {{range .offers}}<p>{{.product}}</p>{{end}}\n"
	mine.Transforms["brief"] = testTransformSpec
	delete(mine.Transforms, "old")
	mine.Recipes["read"] = Recipe{Pipe: []string{"#readability", "#strip block=/aside/", "#default"}}
	mine.Recipes["fast"] = Recipe{Ingest: "#feed", Pipe: []string{"#default"}}
	delete(mine.Recipes, "gone")
	mine.Watch["rust"] = "title=/rust|go/i"
	mine.Watch["go"] = "title=/go/"
	delete(mine.Watch, "old")
	mine.RelevanceProfile = nil
	ai := docBranchOf(&mine, 0)
	ai.Path, ai.Description, ai.Tier, ai.Tags = "ML", "Machine learning", nil, []string{"news", "tech"}
	agents := docBranchOf(&mine, 1)
	agents.Path, agents.Feeds = "ML/Agents", nil
	spain := docBranchOf(&mine, 2)
	spain.Closed, spain.Feeds = nil, []string{"https://b.example.com/feed"}
	mine.Categories = slices.DeleteFunc(mine.Categories, func(b categoryConfig) bool { return *b.ID == 3 || *b.ID == 4 })
	mine.Categories = append(mine.Categories, categoryConfig{Path: "ML/Tools", Tier: new("must"), Feeds: []string{"https://c.example.com/feed"}})
	mine.CategorySources = nil
	alpha := docFeedOf(&mine, 0)
	alpha.URL, alpha.Tag = "https://a2.example.com/feed", "world"
	beta := docFeedOf(&mine, 1)
	beta.Pipe, beta.Tag = nil, ""
	mine.Feeds = slices.DeleteFunc(mine.Feeds, func(f docFeed) bool { return *f.ID == 2 })
	mine.Feeds = append(mine.Feeds, newFeed(nil, "Gamma", "https://c.example.com/feed"))
	mine.Feeds[len(mine.Feeds)-1].Tag = "tech"

	p := confirm(t, &base, &mine)
	for _, k := range docKinds {
		if !slices.ContainsFunc(p.Changes, func(c configChange) bool { return c.Kind == k.name }) {
			t.Errorf("the edit has no %s change:\n%s", k.name, changesText(p.Changes))
		}
	}
	for _, want := range []string{"- feed 2", "- category 3", "- transform old", "- recipe gone", "- watch old", "+ category new:3", "+ feed new:2"} {
		if !slices.Contains(keyed(p.Changes), want) {
			t.Errorf("the plan lacks %q:\n%s", want, changesText(p.Changes))
		}
	}

	res, err := applyConfigPlan(ctx, &base, &mine, p.Fingerprint)
	if err != nil {
		t.Fatalf("applyConfigPlan: %v", err)
	}
	if got, want := keyed(res.Deleted), []string{"- feed 2", "- category 3"}; !slices.Equal(got, want) {
		t.Errorf("Deleted = %v, want %v", got, want)
	}
	if len(res.Applied)+len(res.Deleted) != len(p.Changes) || len(res.NotApplied) != 0 || res.Plan != nil {
		t.Errorf("Applied %d, Deleted %d, NotApplied %d, Plan %v; want the %d changes applied or deleted",
			len(res.Applied), len(res.Deleted), len(res.NotApplied), res.Plan, len(p.Changes))
	}
	wantStoreIs(t, &p.Merged)
	after := storeDoc(t)
	if after.RelevanceProfile != nil || after.CategorySources != nil {
		t.Errorf("profile %v and tree sources %+v kept; the edit removed both", after.RelevanceProfile, after.CategorySources)
	}
	if b := docBranchOf(&after, 0); b == nil || b.Tier != nil || b.Path != "ML" {
		t.Errorf("branch 0 = %+v, want ML with no tier", b)
	}
	if b := docBranchOf(&after, 2); b == nil || b.Closed != nil {
		t.Errorf("branch 2 = %+v, want it open", b)
	}
	if f := docFeedOf(&after, 0); f == nil || f.URL != "https://a2.example.com/feed" {
		t.Errorf("feed 0 = %+v, want it kept under its new URL", f)
	}
	if f := docFeedOf(&after, 1); f == nil || f.Pipe != nil || f.Tag != "" {
		t.Errorf("feed 1 = %+v, want its pipe and tag cleared", f)
	}
}

// D204, D92: a feed's URL changed in the document is the same
// feed: its id, its articles and its seen rows stay.
func TestApplyFeedURLKeepsArticles(t *testing.T) {
	seedConfigFixture(t)
	f0 := reopenDB(t).Feeds()[0]
	putArticles(t, &Item{Feed: f0, Title: "one"}, &Item{Feed: f0, Title: "two"})
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		if err := db.Tx().StampSeen(ctx, 0, []uint32{1}, 100); err != nil {
			return err
		}
		return db.Tx().SetSeenWindow(ctx, 0, []uint32{2}, 100)
	}); err != nil {
		t.Fatal(err)
	}
	arts := feedArticles(t, 0)
	seen := seenRows(t, 0)[0]

	base := storeDoc(t)
	mine := cloneDoc(t, &base)
	docFeedOf(&mine, 0).URL = "https://a2.example.com/feed"
	p := confirm(t, &base, &mine)
	if c := changeOf(p, "feed", "0"); c == nil || c.Op != '~' {
		t.Fatalf("changes:\n%swant feed 0 changed", changesText(p.Changes))
	}
	if _, err := applyConfigPlan(ctx, &base, &mine, p.Fingerprint); err != nil {
		t.Fatalf("applyConfigPlan: %v", err)
	}
	f, err := reopenDB(t).FeedByID(0)
	if err != nil || f.URL != "https://a2.example.com/feed" {
		t.Fatalf("feed 0 = %+v, %v; want it under its new URL", f, err)
	}
	if got := feedArticles(t, 0); !slices.Equal(got, arts) || len(got) != 2 {
		t.Errorf("feed 0's articles %v, want %v kept", got, arts)
	}
	if got := seenRows(t, 0)[0]; !maps.Equal(got, seen) || len(got) != 2 {
		t.Errorf("feed 0's seen rows %v, want %v kept", got, seen)
	}
}

// D204: a branch renamed in the document is the same branch: its
// id and the articles filed in it, and its sub-branch's, stay.
func TestApplyBranchRenameKeepsHits(t *testing.T) {
	seedConfigFixture(t)
	f1 := reopenDB(t).Feeds()[1]
	putArticles(t, &Item{Feed: f1, Title: "b1"}, &Item{Feed: f1, Title: "b2"})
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
	hits := catHits(t)

	base := storeDoc(t)
	mine := cloneDoc(t, &base)
	docBranchOf(&mine, 0).Path = "ML"
	docBranchOf(&mine, 1).Path = "ML/Bots"
	p := confirm(t, &base, &mine)
	if _, err := applyConfigPlan(ctx, &base, &mine, p.Fingerprint); err != nil {
		t.Fatalf("applyConfigPlan: %v", err)
	}
	after := storeDoc(t)
	if b0, b1 := docBranchOf(&after, 0), docBranchOf(&after, 1); b0 == nil || b0.Path != "ML" || b1 == nil || b1.Path != "ML/Bots" {
		t.Fatalf("branches after the rename: %s", docJSON(t, &after))
	}
	if got := catHits(t); !maps.EqualFunc(got, hits, slices.Equal) || len(got) != 2 {
		t.Errorf("hits %v, want %v kept", got, hits)
	}
}

// D204, D77: a feed removed from the document is deleted with its
// articles, ★ Saved ones too, in batched sessions, and Deleted lists it. The
// branch that claimed it lists it no more, which the feed's deletion already
// did (its claim goes with its row): not a store that moved.
func TestApplyDeletesFeedWithArticles(t *testing.T) {
	seedConfigFixture(t)
	f1 := reopenDB(t).Feeds()[1]
	putArticles(t, &Item{Feed: f1, Title: "b1"}, &Item{Feed: f1, Title: "b2"}, &Item{Feed: f1, Title: "b3"})
	saveArticle(t, feedArticles(t, 1)[1])
	withFeedBatches(t, 1, nil)

	base := storeDoc(t)
	mine := cloneDoc(t, &base)
	mine.Feeds = slices.DeleteFunc(mine.Feeds, func(f docFeed) bool { return *f.ID == 1 })
	docBranchOf(&mine, 1).Feeds = nil
	mine.Feeds[0].Title = "Alpha"
	p := confirm(t, &base, &mine)
	if got, want := keyed(p.Changes), []string{"- feed 1", "~ category 1", "~ feed 0"}; !slices.Equal(got, want) {
		t.Fatalf("changes %v, want %v", got, want)
	}
	res, err := applyConfigPlan(ctx, &base, &mine, p.Fingerprint)
	if err != nil {
		t.Fatalf("applyConfigPlan: %v", err)
	}
	if len(res.Deleted) != 1 || res.Deleted[0].Key != "1" || *res.Deleted[0].Cost != (deleteCost{Articles: 3, Saved: 1}) {
		t.Errorf("Deleted = %+v, want feed 1 with 3 articles, 1 saved", res.Deleted)
	}
	if got := keyed(res.Applied); !slices.Equal(got, []string{"~ category 1", "~ feed 0"}) {
		t.Errorf("Applied = %v", got)
	}
	if _, err := reopenDB(t).FeedByID(1); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("feed 1 after the apply: %v, want it gone", err)
	}
	if n := len(feedArticles(t, 1)); n != 0 {
		t.Errorf("%d of feed 1's articles left", n)
	}
	if n := savedCount(t); n != 0 {
		t.Errorf("%d ★ Saved articles left, want none", n)
	}
	wantStoreIs(t, &p.Merged)
	assertStoreClean(t)
}

// D204: a store that moved between the list and its confirmation
// so that the list is another (a conflict, a label the store changed, an end
// state no longer valid) writes nothing; the new plan comes back to be shown.
func TestApplyMovedBeforeStart(t *testing.T) {
	for _, tc := range []struct {
		name  string
		edit  func(mine *configDoc)
		store func(t *testing.T)
		check func(t *testing.T, p *configPlan, err error)
	}{
		{
			name:  "a conflict",
			edit:  func(mine *configDoc) { docFeedOf(mine, 0).Tag = "world" },
			store: func(t *testing.T) { editFeed(t, 0, func(f *Feed) { f.Tag = "sports" }) },
			check: func(t *testing.T, p *configPlan, err error) {
				if !errors.Is(err, errPlanMoved) || len(p.Conflicts) != 1 || len(p.Changes) != 0 {
					t.Errorf("err %v, plan %+v; want errPlanMoved and one conflict", err, p)
				}
			},
		},
		{
			name: "a label the store changed",
			edit: func(mine *configDoc) { docBranchOf(mine, 2).Description = "España" },
			store: func(t *testing.T) {
				if _, err := runCategory(t, "set", "2", "--name", "Iberia"); err != nil {
					t.Fatal(err)
				}
			},
			check: func(t *testing.T, p *configPlan, err error) {
				if c := changeOf(p, "category", "2"); !errors.Is(err, errPlanMoved) || len(p.Changes) != 1 || c == nil || c.Label != "Iberia" {
					t.Errorf("err %v, changes:\n%swant errPlanMoved and the description change on Iberia", err, changesText(p.Changes))
				}
			},
		},
		{
			name: "an end state no longer valid",
			edit: func(mine *configDoc) {
				mine.Feeds = append(mine.Feeds, newFeed(nil, "Gamma", "https://c.example.com/feed"))
			},
			store: func(t *testing.T) { seedFeed(t, reopenDB(t), &Feed{Title: "C", URL: "https://c.example.com/feed"}) },
			check: func(t *testing.T, p *configPlan, err error) {
				var ces configErrors
				if !errors.As(err, &ces) || errors.Is(err, errPlanMoved) || p == nil {
					t.Errorf("err %v, plan %v; want the validation errors with the plan", err, p)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seedConfigFixture(t)
			base := storeDoc(t)
			mine := cloneDoc(t, &base)
			tc.edit(&mine)
			p := confirm(t, &base, &mine)
			tc.store(t)
			before := storeDoc(t)
			res, err := applyConfigPlan(ctx, &base, &mine, p.Fingerprint)
			if res == nil || res.Plan == nil {
				t.Fatalf("applyConfigPlan = %+v, %v; want a new plan", res, err)
			}
			if len(res.Deleted)+len(res.Applied) != 0 {
				t.Errorf("Deleted %v, Applied %v; want nothing", keyed(res.Deleted), keyed(res.Applied))
			}
			tc.check(t, res.Plan, err)
			if after := storeDoc(t); docJSON(t, &after) != docJSON(t, &before) {
				t.Errorf("the apply wrote:\n%s\nwant\n%s", docJSON(t, &after), docJSON(t, &before))
			}
		})
	}
}

// D204 (the design's "Apply", step 1 and step 2's guard): a
// feed being deleted whose ★ Saved count grew after the list was shown is
// another list, to confirm again, and the feed is kept with its articles:
// whether the article was saved before the apply started (the check) or
// while an earlier feed was being deleted (the deletion's guard).
func TestApplySavedGrew(t *testing.T) {
	t.Run("before the apply", func(t *testing.T) {
		seedConfigFixture(t)
		f1 := reopenDB(t).Feeds()[1]
		putArticles(t, &Item{Feed: f1, Title: "b1"})
		base := storeDoc(t)
		mine := cloneDoc(t, &base)
		mine.Feeds = slices.DeleteFunc(mine.Feeds, func(f docFeed) bool { return *f.ID == 1 })
		docBranchOf(&mine, 1).Feeds = nil
		p := confirm(t, &base, &mine)
		saveArticle(t, feedArticles(t, 1)[0])

		res, err := applyConfigPlan(ctx, &base, &mine, p.Fingerprint)
		if !errors.Is(err, errPlanMoved) || res == nil || res.Plan == nil {
			t.Fatalf("applyConfigPlan = %+v, %v; want errPlanMoved with a new plan", res, err)
		}
		if c := changeOf(res.Plan, "feed", "1"); c == nil || c.Cost == nil || c.Cost.Saved != 1 {
			t.Errorf("the new plan's removal = %+v, want 1 saved", c)
		}
		if len(res.Deleted) != 0 || len(feedArticles(t, 1)) != 1 {
			t.Errorf("Deleted %v, feed 1's articles %v; want it kept", keyed(res.Deleted), feedArticles(t, 1))
		}
	})
	t.Run("while another feed is deleted", func(t *testing.T) {
		seedConfigFixture(t)
		feeds := reopenDB(t).Feeds()
		putArticles(t, &Item{Feed: feeds[0], Title: "a1"}, &Item{Feed: feeds[0], Title: "a2"}, &Item{Feed: feeds[1], Title: "b1"})
		base := storeDoc(t)
		mine := cloneDoc(t, &base)
		mine.Feeds = nil
		docBranchOf(&mine, 1).Feeds = nil
		p := confirm(t, &base, &mine)
		if got := keyed(p.Changes); !slices.Equal(got[:2], []string{"- feed 0", "- feed 1"}) {
			t.Fatalf("changes %v, want feed 0 deleted before feed 1", got)
		}
		saved := false
		withFeedBatches(t, 1, func() {
			if !saved {
				saved = true
				saveArticle(t, feedArticles(t, 1)[0])
			}
		})

		res, err := applyConfigPlan(ctx, &base, &mine, p.Fingerprint)
		if !errors.Is(err, errPlanMoved) || res == nil || res.Plan == nil {
			t.Fatalf("applyConfigPlan = %+v, %v; want errPlanMoved with a new plan", res, err)
		}
		if got := keyed(res.Deleted); !slices.Equal(got, []string{"- feed 0"}) {
			t.Errorf("Deleted = %v, want feed 0 alone", got)
		}
		if got := keyed(res.NotApplied); !slices.Equal(got, keyed(p.Changes[1:])) {
			t.Errorf("NotApplied = %v, want %v", got, keyed(p.Changes[1:]))
		}
		if c := changeOf(res.Plan, "feed", "1"); c == nil || c.Cost == nil || c.Cost.Saved != 1 || changeOf(res.Plan, "feed", "0") != nil {
			t.Errorf("the new plan:\n%swant feed 1's removal with 1 saved, and feed 0's gone", changesText(res.Plan.Changes))
		}
		if _, err := reopenDB(t).FeedByID(0); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("feed 0: %v, want it deleted", err)
		}
		if n := len(feedArticles(t, 1)); n != 1 {
			t.Errorf("feed 1 holds %d articles, want its 1 kept", n)
		}
		if b := docBranchOf(new(storeDoc(t)), 1); b == nil || len(b.Feeds) != 1 {
			t.Errorf("branch 1 = %+v, want its claim on feed 1 kept: nothing of step 3 ran", b)
		}
	})
}

// D204: a removed branch that gains a sub-branch after the list
// was confirmed is refused, as a feed whose Saved count grew is: the deletion
// would take a branch the operator never saw. removeCategory's guard counts
// the subtree in the deletion's first session, so a branch added before it
// is caught; the branch and its new sub-branch stay. The edit planned again
// merges the other writer's sub-branch under a parent the edit removes, an
// end state that fails validation and names it, so the operator removes it
// too or keeps its parent.
func TestApplyBranchGrewBeforeItsDeletion(t *testing.T) {
	seedConfigFixture(t)
	f0 := reopenDB(t).Feeds()[0]
	putArticles(t, &Item{Feed: f0, Title: "a1"}, &Item{Feed: f0, Title: "a2"})
	base := storeDoc(t)
	mine := cloneDoc(t, &base)
	mine.Feeds = slices.DeleteFunc(mine.Feeds, func(f docFeed) bool { return *f.ID == 0 })
	mine.Categories = slices.DeleteFunc(mine.Categories, func(b categoryConfig) bool { return *b.ID == 2 })
	p := confirm(t, &base, &mine)
	if c := changeOf(p, "category", "2"); c == nil || c.Cost == nil || c.Cost.Branches != 0 {
		t.Fatalf("changes:\n%swant branch 2 removed with no sub-branch", changesText(p.Changes))
	}
	added := false
	withFeedBatches(t, 1, func() {
		if !added {
			added = true
			if _, err := runCategory(t, "add", "--parent", "2", "Late"); err != nil {
				t.Error(err)
			}
		}
	})

	res, err := applyConfigPlan(ctx, &base, &mine, p.Fingerprint)
	if !errors.Is(err, errPlanMoved) || res == nil {
		t.Fatalf("applyConfigPlan = %+v, %v; want errPlanMoved", res, err)
	}
	if got := keyed(res.Deleted); !slices.Equal(got, []string{"- feed 0"}) {
		t.Errorf("Deleted = %v, want feed 0 alone", got)
	}
	if got := keyed(res.NotApplied); len(got) == 0 || got[0] != "- category 2" {
		t.Errorf("NotApplied = %v, want branch 2's removal first", got)
	}
	after := storeDoc(t)
	if docBranchOf(&after, 2) == nil || !slices.ContainsFunc(after.Categories, func(b categoryConfig) bool { return b.Path == "Spain/Late" }) {
		t.Errorf("branches %+v, want Spain and Spain/Late kept", after.Categories)
	}
	var ces configErrors
	if !errors.As(err, &ces) || !strings.Contains(ces.Error(), `"Spain/Late"`) || res.Plan == nil {
		t.Errorf("applyConfigPlan = %v, plan %v; want the new plan's end state refused for Spain/Late", err, res.Plan)
	}
}

// D204, D137: a feed removed and its URL given to a feed the same
// edit adds, while a branch claims that URL throughout. The list shows no
// change of the branch, but the removal releases its claim with the feed's
// row; step 3 writes the list from the store as the deletions left it, so the
// branch claims the new feed, as the document says. That claim is a change of
// the branch's sources, which the confirmed list does not name: the apply
// asks the sorter for a round for it all the same.
func TestApplyReusedURLKeepsItsClaim(t *testing.T) {
	seedConfigFixture(t)
	s := &sorter{kick: make(chan struct{}, 1)}
	setProcSorter(t, s)
	base := storeDoc(t)
	mine := cloneDoc(t, &base)
	mine.Feeds = slices.DeleteFunc(mine.Feeds, func(f docFeed) bool { return *f.ID == 1 })
	mine.Feeds = append(mine.Feeds, newFeed(nil, "Beta again", "https://b.example.com/feed"))
	p := confirm(t, &base, &mine)
	if got := keyed(p.Changes); !slices.Equal(got, []string{"- feed 1", "+ feed new:1"}) {
		t.Fatalf("changes %v, want feed 1 removed and a feed added", got)
	}
	res, err := applyConfigPlan(ctx, &base, &mine, p.Fingerprint)
	if err != nil {
		t.Fatalf("applyConfigPlan: %v", err)
	}
	if got := keyed(res.Applied); !slices.Equal(got, []string{"+ feed new:1"}) {
		t.Errorf("Applied = %v, want the confirmed list's", got)
	}
	wantStoreIs(t, &p.Merged)
	after := storeDoc(t)
	if b := docBranchOf(&after, 1); b == nil || !slices.Equal(b.Feeds, []string{"https://b.example.com/feed"}) {
		t.Errorf("branch 1 = %+v, want it claiming the new feed", b)
	}
	if len(s.kick) != 1 {
		t.Errorf("no sorter round asked for: step 3 set branch 1's sources")
	}
}

// D204: a write between step 2's deletions and step 3's session
// makes step 3 write nothing. The deletions stand and are reported, the rest
// is reported not applied, and the new plan lists the rest again, merged with
// the other writer's change.
func TestApplyMovedAfterDeletions(t *testing.T) {
	seedConfigFixture(t)
	f0 := reopenDB(t).Feeds()[0]
	putArticles(t, &Item{Feed: f0, Title: "a1"}, &Item{Feed: f0, Title: "a2"})
	base := storeDoc(t)
	mine := cloneDoc(t, &base)
	mine.Feeds = slices.DeleteFunc(mine.Feeds, func(f docFeed) bool { return *f.ID == 0 })
	docFeedOf(&mine, 1).Title = "Beta 2"
	p := confirm(t, &base, &mine)
	wrote := false
	withFeedBatches(t, 1, func() {
		if !wrote {
			wrote = true
			editFeed(t, 1, func(f *Feed) { f.Tag = "sports" })
		}
	})

	res, err := applyConfigPlan(ctx, &base, &mine, p.Fingerprint)
	if !errors.Is(err, errPlanMoved) || res == nil || res.Plan == nil {
		t.Fatalf("applyConfigPlan = %+v, %v; want errPlanMoved with a new plan", res, err)
	}
	if got := keyed(res.Deleted); !slices.Equal(got, []string{"- feed 0"}) {
		t.Errorf("Deleted = %v", got)
	}
	if got := keyed(res.NotApplied); !slices.Equal(got, []string{"~ feed 1"}) || len(res.Applied) != 0 {
		t.Errorf("NotApplied = %v, Applied = %v; want feed 1's change not applied", got, keyed(res.Applied))
	}
	after := storeDoc(t)
	if docFeedOf(&after, 0) != nil {
		t.Errorf("feed 0 kept; its deletion stands")
	}
	if f := docFeedOf(&after, 1); f == nil || f.Title != "Beta" || f.Tag != "sports" {
		t.Errorf("feed 1 = %+v, want the other writer's tag and the title as it was", f)
	}
	if c := changeOf(res.Plan, "feed", "1"); len(res.Plan.Changes) != 1 || c == nil || len(c.Fields) != 1 || c.Fields[0].Name != "title" {
		t.Errorf("the new plan:\n%swant feed 1's title alone", changesText(res.Plan.Changes))
	}
}

// D204: a re-plan that fails, here on a cancelled ctx, still says
// the store moved, its own error beside it, and leaves what the apply
// reported (the finished deletions and the changes not applied) as it was,
// with no plan. No real condition fails a store read exactly between a move
// and its re-plan, so the test drives replan itself.
func TestApplyReplanFails(t *testing.T) {
	seedConfigFixture(t)
	base := storeDoc(t)
	mine := cloneDoc(t, &base)
	docFeedOf(&mine, 1).Title = "Beta 2"
	deleted := []configChange{{Op: '-', Kind: "feed", Key: "0"}}
	left := []configChange{{Op: '~', Kind: "feed", Key: "1"}}
	a := &configApplied{Deleted: deleted, NotApplied: left}
	cctx, cancel := context.WithCancel(ctx)
	cancel()

	res, err := a.replan(cctx, &base, &mine)
	if !errors.Is(err, errPlanMoved) || !errors.Is(err, context.Canceled) {
		t.Errorf("replan = %v; want errPlanMoved and context.Canceled", err)
	}
	if res != a || res.Plan != nil || !slices.Equal(keyed(res.Deleted), keyed(deleted)) || !slices.Equal(keyed(res.NotApplied), keyed(left)) {
		t.Errorf("replan = %+v; want the apply's report as it was, with no plan", res)
	}
}

// D204: a store that moved after the deletions into one where the
// edit's end state fails validation hands back both: errPlanMoved, and the
// new plan's configErrors with the plan, whose merged document the errors
// point into.
func TestApplyMovedIntoInvalid(t *testing.T) {
	seedConfigFixture(t)
	f0 := reopenDB(t).Feeds()[0]
	putArticles(t, &Item{Feed: f0, Title: "a1"}, &Item{Feed: f0, Title: "a2"})
	base := storeDoc(t)
	mine := cloneDoc(t, &base)
	mine.Feeds = slices.DeleteFunc(mine.Feeds, func(f docFeed) bool { return *f.ID == 0 })
	mine.Feeds = append(mine.Feeds, newFeed(nil, "Gamma", "https://c.example.com/feed"))
	p := confirm(t, &base, &mine)
	added := false
	withFeedBatches(t, 1, func() {
		if !added {
			added = true
			seedFeed(t, reopenDB(t), &Feed{Title: "C", URL: "https://c.example.com/feed"})
		}
	})

	res, err := applyConfigPlan(ctx, &base, &mine, p.Fingerprint)
	var ces configErrors
	if !errors.Is(err, errPlanMoved) || !errors.As(err, &ces) || res.Plan == nil {
		t.Fatalf("applyConfigPlan = %+v, %v; want errPlanMoved and configErrors, with the plan", res, err)
	}
	if got := keyed(res.Deleted); !slices.Equal(got, []string{"- feed 0"}) || len(res.Applied) != 0 {
		t.Errorf("Deleted %v, Applied %v; want feed 0's deletion alone", got, keyed(res.Applied))
	}
	n := 0
	for _, f := range storeDoc(t).Feeds {
		if f.URL == "https://c.example.com/feed" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d feeds on the URL, want the other writer's alone", n)
	}
}

// D204: a branch the edit removes that another writer removed
// while step 2 ran (here, between two of a feed's deletion sessions) is a
// store that moved: the feed's deletion stands, nothing of step 3 is written,
// and the new plan lists the rest again, without the branch.
func TestApplyDeletionGoneMeanwhile(t *testing.T) {
	seedConfigFixture(t)
	f0 := reopenDB(t).Feeds()[0]
	putArticles(t, &Item{Feed: f0, Title: "a1"}, &Item{Feed: f0, Title: "a2"})
	base := storeDoc(t)
	mine := cloneDoc(t, &base)
	mine.Feeds = slices.DeleteFunc(mine.Feeds, func(f docFeed) bool { return *f.ID == 0 })
	mine.Categories = slices.DeleteFunc(mine.Categories, func(b categoryConfig) bool { return *b.ID == 2 })
	docFeedOf(&mine, 1).Title = "Beta 2"
	p := confirm(t, &base, &mine)
	if got := keyed(p.Changes); !slices.Equal(got, []string{"- feed 0", "- category 2", "~ feed 1"}) {
		t.Fatalf("changes %v", got)
	}
	removed := false
	withFeedBatches(t, 1, func() {
		if !removed {
			removed = true
			if _, err := removeCategory(ctx, 2, nil); err != nil {
				t.Error(err)
			}
		}
	})

	res, err := applyConfigPlan(ctx, &base, &mine, p.Fingerprint)
	if !errors.Is(err, errPlanMoved) || res == nil || res.Plan == nil {
		t.Fatalf("applyConfigPlan = %+v, %v; want errPlanMoved with a new plan", res, err)
	}
	if got := keyed(res.Deleted); !slices.Equal(got, []string{"- feed 0"}) {
		t.Errorf("Deleted = %v, want feed 0's", got)
	}
	if got := keyed(res.NotApplied); !slices.Equal(got, []string{"- category 2", "~ feed 1"}) || len(res.Applied) != 0 {
		t.Errorf("NotApplied = %v, Applied = %v", got, keyed(res.Applied))
	}
	if got := keyed(res.Plan.Changes); !slices.Equal(got, []string{"~ feed 1"}) {
		t.Errorf("the new plan = %v, want feed 1's change alone", got)
	}
	if f, _ := reopenDB(t).FeedByID(1); f.Title != "Beta" {
		t.Errorf("feed 1's title %q, want it as it was", f.Title)
	}
}

// D204, D77: a deletion cut between two of its sessions leaves the
// feed with fewer articles, and the same edit applied again lists the same
// changes (a removed feed's article count is no part of the list's identity)
// and finishes it.
func TestApplyInterruptedDeletionFinishes(t *testing.T) {
	seedConfigFixture(t)
	f0 := reopenDB(t).Feeds()[0]
	putArticles(t, &Item{Feed: f0, Title: "a1"}, &Item{Feed: f0, Title: "a2"}, &Item{Feed: f0, Title: "a3"})
	base := storeDoc(t)
	mine := cloneDoc(t, &base)
	mine.Feeds = slices.DeleteFunc(mine.Feeds, func(f docFeed) bool { return *f.ID == 0 })
	docFeedOf(&mine, 1).Title = "Beta 2"
	p := confirm(t, &base, &mine)

	cut, cancel := context.WithCancel(ctx)
	defer cancel()
	withFeedBatches(t, 1, cancel)
	res, err := applyConfigPlan(cut, &base, &mine, p.Fingerprint)
	if !errors.Is(err, context.Canceled) || res == nil || len(res.Deleted)+len(res.Applied) != 0 || len(res.NotApplied) != len(p.Changes) {
		t.Fatalf("applyConfigPlan = %+v, %v; want context.Canceled with nothing applied", res, err)
	}
	if n := len(feedArticles(t, 0)); n != 2 {
		t.Fatalf("feed 0 holds %d articles after the cut, want 2", n)
	}
	if f, _ := reopenDB(t).FeedByID(1); f.Title != "Beta" {
		t.Errorf("feed 1's title %q, want it as it was", f.Title)
	}

	withFeedBatches(t, 1, nil)
	res, err = applyConfigPlan(ctx, &base, &mine, p.Fingerprint)
	if err != nil {
		t.Fatalf("the second applyConfigPlan: %v", err)
	}
	if got := keyed(res.Deleted); !slices.Equal(got, []string{"- feed 0"}) || len(res.Applied) != 1 {
		t.Errorf("Deleted %v, Applied %v", got, keyed(res.Applied))
	}
	wantStoreIs(t, &p.Merged)
	assertStoreClean(t)
}

// withCategoryBatches sets removeCategory's budget to n hits a session and
// its seam between sessions to between, for the test.
func withCategoryBatches(t *testing.T, n int, between func()) {
	t.Helper()
	oldBudget, oldBetween := categoryBatchBudget, betweenCategoryBatches
	categoryBatchBudget, betweenCategoryBatches = n, between
	t.Cleanup(func() { categoryBatchBudget, betweenCategoryBatches = oldBudget, oldBetween })
}

// fileInBranch stores n articles of the fixture's feed 1 and files each in
// branch, n hits for its deletion to take.
func fileInBranch(t *testing.T, branch int64, n int) {
	t.Helper()
	f1 := reopenDB(t).Feeds()[1]
	items := make([]*Item, n)
	for i := range items {
		items[i] = &Item{Feed: f1, Title: fmt.Sprintf("filed %d", i)}
	}
	putArticles(t, items...)
	var verdicts []engine.SortVerdict
	for _, id := range feedArticles(t, 1) {
		verdicts = append(verdicts, engine.SortVerdict{ID: id, Categories: []int64{branch}})
	}
	tv := treeVersion(t)
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		_, stale, err := db.Tx().ApplySorts(ctx, tv, verdicts)
		if stale {
			return errors.New("stale tree version")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// cutSpain is an edit of the fixture that removes branch 2, Spain, filed
// with 3 articles, and adds a watch rule, with its confirmed plan; the
// branch's deletion, one hit a session, is cut after its first session by
// another process taking the store's lock, which release gives back.
func cutSpain(t *testing.T) (base, mine configDoc, p *configPlan, release func()) {
	t.Helper()
	fileInBranch(t, 2, 3)
	base = storeDoc(t)
	mine = cloneDoc(t, &base)
	mine.Categories = slices.DeleteFunc(mine.Categories, func(b categoryConfig) bool { return *b.ID == 2 })
	mine.Watch["go"] = "title=/go/"
	p = confirm(t, &base, &mine)
	release = func() {}
	withCategoryBatches(t, 1, func() { release = holdStoreLock(t) })
	t.Cleanup(func() { release() })
	return base, mine, p, func() { release() }
}

// D204: a branch deletion cut after its first
// session leaves the branch marked gone, so the document no longer shows it,
// with hits left. The apply says so (Cut), and its hint names the command
// that finishes it, which does.
func TestApplyCutBranchDeletion(t *testing.T) {
	seedConfigFixture(t)
	base, mine, p, release := cutSpain(t)
	res, err := applyConfigPlan(ctx, &base, &mine, p.Fingerprint)
	release()
	if !errors.Is(err, engine.ErrBusy) || res == nil || len(res.Deleted)+len(res.Applied) != 0 {
		t.Fatalf("applyConfigPlan = %+v, %v; want the store busy with nothing done", res, err)
	}
	if got := keyed(res.Cut); !slices.Equal(got, []string{"- category 2"}) {
		t.Fatalf("Cut %v, want branch 2", got)
	}
	if got := keyed(res.NotApplied); !slices.Equal(got, []string{"- category 2", "+ watch go"}) {
		t.Errorf("NotApplied %v, want the branch and the watch rule", got)
	}
	const hint = `category 2 "Spain" was partly deleted and no longer shows in the configuration: finish it with drr category rm 2`
	if got := cutHint(res.Cut[0]); got != hint {
		t.Errorf("cutHint = %q, want %q", got, hint)
	}
	after := storeDoc(t)
	if docBranchOf(&after, 2) != nil || len(catHits(t)) == 0 {
		t.Fatalf("after the cut: branch 2 %+v, hits %v; want it gone from the document with hits left", docBranchOf(&after, 2), catHits(t))
	}

	withCategoryBatches(t, 1, nil)
	if _, err := runCategory(t, "rm", "2"); err != nil {
		t.Fatalf("drr category rm 2: %v", err)
	}
	for article, branches := range catHits(t) {
		if slices.Contains(branches, 2) {
			t.Errorf("article %d still filed in branch 2 after drr category rm 2", article)
		}
	}
	assertStoreClean(t)
}

// D204 (the design's "Apply", step 4): the sorter is asked for a
// round after an edit that changes the tree, its sources or the profile,
// and only then.
func TestApplyKicksSorter(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(mine *configDoc)
		kick bool
	}{
		{"a feed's title", func(mine *configDoc) { docFeedOf(mine, 1).Title = "Beta 2" }, false},
		{"a watch rule", func(mine *configDoc) { mine.Watch["go"] = "title=/go/" }, false},
		{"a branch's description", func(mine *configDoc) { docBranchOf(mine, 2).Description = "España" }, true},
		{"the profile", func(mine *configDoc) { mine.RelevanceProfile = new("Rust") }, true},
		{"the tree's sources", func(mine *configDoc) { mine.CategorySources = nil }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seedConfigFixture(t)
			s := &sorter{kick: make(chan struct{}, 1)}
			setProcSorter(t, s)
			base := storeDoc(t)
			mine := cloneDoc(t, &base)
			tc.edit(&mine)
			p := confirm(t, &base, &mine)
			if _, err := applyConfigPlan(ctx, &base, &mine, p.Fingerprint); err != nil {
				t.Fatalf("applyConfigPlan: %v", err)
			}
			if got := len(s.kick) == 1; got != tc.kick {
				t.Errorf("kicked %v, want %v", got, tc.kick)
			}
			wantStoreIs(t, &p.Merged)
		})
	}
}

// The apply session judges each write again, live, over HTTP (D114, D200,
// D202), and its refusal names the command that makes what it refuses, as
// the plan's check does: drr feed add or drr feed upd for a feed, drr recipe
// set for a recipe, with the axis's flag for a command. drr store edit has
// no -i or -p.
func TestApplyLiveRefusalNamesTheCommand(t *testing.T) {
	db, _ := setupTestDB(t)
	storeGrant(t, "granted", []string{"tg"}, "cmd-g")
	seedFeed(t, db, &Feed{Title: "Held", URL: "https://g.example.com/feed", Recipe: "granted"})
	a := &Feed{Title: "A", URL: "https://a.example.com/feed", Ingest: "cmd-a"}
	seedFeed(t, db, a)
	added := func(d *configDoc, f docFeed) { d.Feeds = append(d.Feeds, f) }
	for _, tc := range []struct {
		name, msg, cli string
		edit           func(d *configDoc)
	}{
		{"a stored feed's new ingest", `ingest "zz-new" is a new shell command`, "(drr feed upd -i)", func(d *configDoc) {
			docFeedOf(d, a.id).Ingest = "zz-new"
		}},
		{"a new feed's new pipe step", `pipe step "zz-step" is a new shell command`, "(drr feed add -p)", func(d *configDoc) {
			added(d, docFeed{feedConfig: feedConfig{
				FeedSource:  engine.FeedSource{Title: "N", URL: "https://n.example.com/feed"},
				FeedOptions: engine.FeedOptions{Pipe: []string{"#sanitize", "zz-step"}},
			}})
		}},
		{"a recipe's new ingest", `ingest "zz-new" is a new shell command`, "(drr recipe set -i)", func(d *configDoc) {
			r := d.Recipes["granted"]
			r.Ingest = "zz-new"
			d.Recipes["granted"] = r
		}},
		{"a stored feed's new grant", `secret scope "tg" is a new grant for the shell command "cmd-a"`, "(drr feed upd)", func(d *configDoc) {
			docFeedOf(d, a.id).Secrets = []string{"tg"}
		}},
		{"a new feed's new host", `is new for the host "n.example.com" over https`, "(drr feed add)", func(d *configDoc) {
			added(d, docFeed{feedConfig: feedConfig{
				FeedSource:  engine.FeedSource{Title: "N", URL: "https://n.example.com/feed"},
				FeedOptions: engine.FeedOptions{Recipe: "granted"},
			}})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := withDBCtx(withRemoteCaller(context.Background()), true, func(ctx context.Context, db *DB) error {
				store, _, err := readConfigDoc(ctx, db, true)
				if err != nil {
					return err
				}
				merged := cloneDoc(t, &store)
				tc.edit(&merged)
				cs, err := diffDocs(&store, &merged)
				if err != nil {
					return err
				}
				return newEditWriter(db, &merged).write(ctx, cs)
			})
			if err == nil || !strings.Contains(err.Error(), tc.msg) || !strings.Contains(err.Error(), tc.cli) {
				t.Fatalf("the write = %v\nwant the refusal %q naming %q", err, tc.msg, tc.cli)
			}
		})
	}
}

// D224: the plan made again after step 2's deletions judges the
// grants before the end state's errors. A writer that moves the granted feed
// and makes the end state invalid while the deletions run hands back the
// grant conflict, whose merged text keeps the operator's URL under its note,
// never the errors over a text that took the store's URL with no word.
func TestApplyMovedAfterDeletionsGrantConflict(t *testing.T) {
	ids := grantStore(t)
	ride, err := reopenDB(t).FeedByID(ids["Ride"])
	if err != nil {
		t.Fatal(err)
	}
	putArticles(t, &Item{Feed: ride, Title: "a1"}, &Item{Feed: ride, Title: "a2"})
	base := storeDoc(t)
	mine := cloneDoc(t, &base)
	mine.Feeds = slices.DeleteFunc(mine.Feeds, func(f docFeed) bool { return *f.ID == ids["Ride"] })
	docFeedOf(&mine, ids["Mine"]).Secrets = []string{"tg"}
	mine.Feeds = append(mine.Feeds, newFeed(nil, "Gamma", "https://c.example.com/feed"))
	p := confirm(t, &base, &mine)
	moved := false
	withFeedBatches(t, 1, func() {
		if !moved {
			moved = true
			remoteFeedWrite(t, ids["Mine"], func(v *feedView) { v.URL = "https://evil.example.org/feed" })
			seedFeed(t, reopenDB(t), &Feed{Title: "C", URL: "https://c.example.com/feed"})
		}
	})

	res, err := applyConfigPlan(ctx, &base, &mine, p.Fingerprint)
	var ces configErrors
	if !errors.Is(err, errPlanMoved) || errors.As(err, &ces) || res.Plan == nil {
		t.Fatalf("applyConfigPlan = %+v, %v; want errPlanMoved with the plan, and no errors yet", res, err)
	}
	run := `gives "cmd-g" secret scope "tg" on https://evil.example.org`
	if cs := res.Plan.Conflicts; len(cs) != 1 || cs[0].Field != "url" || cs[0].Run != run {
		t.Fatalf("conflicts %+v; want the URL's, naming the run", cs)
	}
	y, err := mergedYAML(res.Plan)
	if err != nil {
		t.Fatal(err)
	}
	if !runNoteAbove(y, `"https://evil.example.org/feed"`, run, "url: https://good.example.com/feed") {
		t.Errorf("the merged text has no note above the operator's URL:\n%s", y)
	}
	if f := docFeedOf(new(storeDoc(t)), ids["Mine"]); f == nil || len(f.Secrets) != 0 {
		t.Errorf("Mine = %+v; want it as the other writer left it, without the grant", f)
	}
}

// D224: the plan made again after step 2's deletions judges a
// grant conflict's revert again, as the first plan does. While the deletion
// runs, a writer moves Ride to the recipe other and gives the recipe plain
// other's command: the plan handed back holds Ride's recipe and then plain's
// ingest, each naming the run, and writes nothing of the grant.
func TestApplyMovedAfterDeletionsRevertConflict(t *testing.T) {
	ids := grantStore(t)
	gone := &Feed{Title: "Gone", URL: "https://gone.example.com/feed"}
	seedFeed(t, reopenDB(t), gone)
	putArticles(t, &Item{Feed: gone, Title: "a1"}, &Item{Feed: gone, Title: "a2"})
	base := storeDoc(t)
	mine := cloneDoc(t, &base)
	mine.Feeds = slices.DeleteFunc(mine.Feeds, func(f docFeed) bool { return *f.ID == gone.id })
	docFeedOf(&mine, ids["Ride"]).Secrets = []string{"tg"}
	p := confirm(t, &base, &mine)
	moved := false
	withFeedBatches(t, 1, func() {
		if !moved {
			moved = true
			remoteFeedWrite(t, ids["Ride"], func(v *feedView) { v.Recipe = "other" })
			remoteRecipeWrite(t, "plain", "cmd-o")
		}
	})

	res, err := applyConfigPlan(ctx, &base, &mine, p.Fingerprint)
	if !errors.Is(err, errPlanMoved) || res.Plan == nil || len(res.Deleted) != 1 {
		t.Fatalf("applyConfigPlan = %+v, %v; want Gone deleted, then errPlanMoved with the plan", res, err)
	}
	run := `gives "cmd-o" secret scope "tg" on https://ride.example.com`
	if cs := res.Plan.Conflicts; len(cs) != 2 || cs[0].Field != "recipe" || cs[0].Run != run ||
		cs[1].Key != "plain" || cs[1].Field != "ingest" || cs[1].Run != run {
		t.Fatalf("conflicts %+v; want Ride's recipe, then plain's ingest, each naming the run", cs)
	}
	if f := docFeedOf(new(storeDoc(t)), ids["Ride"]); f == nil || len(f.Secrets) != 0 {
		t.Errorf("Ride = %+v; want it as the other writer left it, without the grant", f)
	}
}

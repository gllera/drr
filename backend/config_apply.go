package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strconv"
	"strings"

	"drr/engine"
)

// The config editor's apply (D204; the config editor design's
// "Apply"). applyConfigPlan applies exactly the list the operator confirmed.
// Feed and branch deletions run in batched sessions of their own (D77), so
// the apply cannot be one transaction; it runs in four steps:
//
//  1. Check: plan the edit again. Conflicts, or a list whose fingerprint is
//     not the confirmed one, write nothing and hand back the new plan.
//  2. Delete the removed feeds, each refused when its ★ Saved count grew past
//     the confirmed one, then the removed branches (root-most only: a
//     branch's removal takes its subtree), each refused when its subtree
//     grew past the confirmed one, with no session held.
//  3. Write everything else in one write session, in the list's order, once
//     the session has checked that the store is the one step 1 planned
//     against, apart from what step 2's deletions did.
//  4. After the commit, ask the sorter for a round when a change re-sorts,
//     in the confirmed list or in the one step 3 wrote.
//
// A store that moves after step 2 began keeps the deletions that finished,
// writes nothing of step 3, and hands back the edit planned again, which
// lists what is left.

// storeEditCLI is the cli the edit's recipe and feed writes pass to
// storeRecipe and storeFeed, whose command checks name it in a refusal.
const storeEditCLI = "drr store edit"

// errPlanMoved is a store that is no longer the one the confirmed list was
// made against: the list, or what is left of it, is not applied, and
// configApplied.Plan is the edit planned again, to be shown and confirmed.
var errPlanMoved = errors.New("the configuration changed since the list was shown")

// configApplied is what an apply did: the deletions that finished, the other
// changes, written together in one session (all of them or none), and the
// confirmed changes not applied. Cut is the branch deletion among NotApplied
// that a failure cut after its first session: the branch is marked gone, so
// no document shows it, and its hits are left (cutHint). On errPlanMoved,
// Plan is the edit planned against the store as it is now.
type configApplied struct {
	Deleted, Applied, NotApplied []configChange
	Cut                          []configChange
	Plan                         *configPlan
}

// cutHint is what to do about c, a branch deletion cut partway
// (configApplied.Cut; D204, fix wave F5): the document no longer
// shows the branch, so editing again cannot finish it, and deleting it again
// does (removeCategory).
func cutHint(c configChange) string {
	return fmt.Sprintf("%s was partly deleted and no longer shows in the configuration: finish it with drr category rm %s",
		changeSubject(c.Kind, c.Key, c.Label), c.Key)
}

// cutHints is cutHint of each of cs.
func cutHints(cs []configChange) []string {
	out := make([]string, len(cs))
	for i, c := range cs {
		out[i] = cutHint(c)
	}
	return out
}

// applyConfigPlan applies the edit mine makes of base, the document as
// opened, whose plan the operator confirmed: fingerprint is that plan's
// Fingerprint. The result is never nil. It stops with:
//   - errPlanMoved and Plan: the store moved, before step 1 (nothing is
//     written) or after step 2 began (the finished deletions stand). When the
//     new plan's end state fails validation, the error wraps its
//     configErrors too; when planning again fails (a store error, a cancelled
//     ctx), it wraps that error and Plan is nil;
//   - configErrors and Plan, from step 1: the end state no longer passes
//     validation, and nothing is written (planConfigEdit's error as it is);
//   - any other error (a store error, a cancelled ctx), with what finished
//     before it. A feed's deletion cut between two of its sessions leaves the
//     feed with fewer articles, and applying the same edit again lists the
//     same changes (a removed feed's article count is no part of the list's
//     identity) and finishes it, unless the cut deletion took a ★ Saved
//     article: that is another list, handed back as errPlanMoved. A branch's
//     deletion cut so is Cut: the branch is gone from every document, and
//     only deleting it again finishes it (cutHint).
func applyConfigPlan(ctx context.Context, base, mine *configDoc, fingerprint string) (*configApplied, error) {
	out := &configApplied{}
	p, err := planConfigEdit(ctx, base, mine)
	switch {
	case err != nil:
		out.Plan = p // nil but for configErrors
		return out, err
	case len(p.Conflicts) > 0 || p.Fingerprint != fingerprint:
		out.Plan = p
		return out, errPlanMoved
	}
	var dels, rest []configChange
	for _, c := range p.Changes {
		if isBatchedDeletion(c) {
			dels = append(dels, c)
		} else {
			rest = append(rest, c)
		}
	}
	for i, c := range dels {
		if cut, err := deleteEntry(ctx, c); err != nil {
			if cut {
				out.Cut = []configChange{c}
			}
			out.NotApplied = slices.Concat(dels[i:], rest)
			if errors.Is(err, errPlanMoved) || errors.Is(err, fs.ErrNotExist) {
				return out.replan(ctx, base, mine)
			}
			return out, err
		}
		out.Deleted = append(out.Deleted, c)
	}
	resort := resorts(p.Changes)
	if len(rest) > 0 {
		moved, wrote, err := writeRest(ctx, p, dels)
		if moved || err != nil {
			out.NotApplied = rest
			if moved {
				return out.replan(ctx, base, mine)
			}
			return out, err
		}
		resort = resort || resorts(wrote)
	}
	out.Applied = rest
	if resort {
		kickSorter()
	}
	return out, nil
}

// resorts is whether a change of cs re-sorts. Step 3 writes the list it
// computes, which may name a re-sort the confirmed one does not: a feed
// removed and its URL given to a feed the edit adds, while a branch claims
// it, sets that branch's sources again once the removal released them.
func resorts(cs []configChange) bool {
	return slices.ContainsFunc(cs, func(c configChange) bool { return slices.Contains(c.Effects, "resort") })
}

// isBatchedDeletion is whether c is one of step 2's deletions: a feed's or a
// branch's, which run in batched sessions of their own (D77).
func isBatchedDeletion(c configChange) bool {
	return c.Op == '-' && (c.Kind == "feed" || c.Kind == "category")
}

// replan finishes an apply the store moved under: the edit planned again
// against the store as it is now, so the finished deletions, which stand,
// are no part of it, and what is left is listed again.
// A plan that fails (a store error, a cancelled ctx) leaves Plan nil, and its
// error is wrapped with errPlanMoved: the store did move, and Deleted and
// NotApplied say what the apply did and did not do.
func (a *configApplied) replan(ctx context.Context, base, mine *configDoc) (*configApplied, error) {
	p, err := planConfigEdit(ctx, base, mine)
	a.Plan = p
	if err != nil {
		return a, fmt.Errorf("%w: %w", errPlanMoved, err)
	}
	return a, errPlanMoved
}

// deleteEntry is one of step 2's deletions, through its batched path, with
// no session held. A feed is refused (errPlanMoved) when its ★ Saved count
// grew past the confirmed list's, and a branch when its subtree did (a
// sub-branch another writer added): the guards of removeFeed and
// removeCategory check it in the deletion's first session, so exactly
// against a write that commits before it; the operator confirmed losing
// that much, and no more. A feed or a branch already gone is
// fs.ErrNotExist: another writer removed it after step 1. cut is a branch
// deletion that failed after its first session committed, which marked the
// branch gone (removeCategory: an error with hits removed).
func deleteEntry(ctx context.Context, c configChange) (cut bool, err error) {
	subject := changeSubject(c.Kind, c.Key, c.Label)
	switch c.Kind {
	case "feed":
		id, err := strconv.Atoi(c.Key)
		if err != nil {
			return false, fmt.Errorf("config apply: feed key %q: %w", c.Key, err)
		}
		var saved int64
		if c.Cost != nil {
			saved = c.Cost.Saved
		}
		if _, err := removeFeed(ctx, id, func(f *Feed) error {
			if int64(f.Saved) > saved {
				return errPlanMoved
			}
			return nil
		}); err != nil {
			return false, fmt.Errorf("%s: %w", subject, err)
		}
		return false, nil
	case "category":
		id, err := strconv.ParseInt(c.Key, 10, 64)
		if err != nil {
			return false, fmt.Errorf("config apply: branch key %q: %w", c.Key, err)
		}
		var branches int64
		if c.Cost != nil {
			branches = c.Cost.Branches
		}
		hits, err := removeCategory(ctx, id, func(tree []engine.Category) error {
			if cost := branchCost(tree, id); cost != nil && cost.Branches > branches {
				return errPlanMoved
			}
			return nil
		})
		if err != nil {
			// A batch that is not the last removes hits, its budget's
			// worth, so hits mean the first session committed.
			return hits > 0, fmt.Errorf("%s: %w", subject, err)
		}
		return false, nil
	}
	return false, fmt.Errorf("config apply: %s is no batched deletion", subject)
}

// writeRest is step 3: every change but step 2's deletions, in one write
// session. The session first checks that the store is the one the plan read,
// apart from the deletions: the list from the store now to the merged
// document must be the list from the plan's store, as the deletions left it
// (afterDeletions), to the same document. With no deletion that is the
// confirmed list less its deletions. Otherwise it writes nothing (the
// session rolls back) and reports moved. The writes then follow the list it
// computed, in its order (diffDocs's), which is the confirmed one's: over
// HTTP the end-state check judged each recipe and feed write staged in that
// order, and storeRecipe and storeFeed judge them again here, live (D114,
// D200, D202). wrote is that list, once committed.
func writeRest(ctx context.Context, p *configPlan, dels []configChange) (moved bool, wrote []configChange, err error) {
	expected := afterDeletions(&p.Store, dels)
	err = withDBCtx(ctx, true, func(ctx context.Context, db *DB) error {
		want, err := changeList(ctx, db, &expected, &p.Merged)
		if err != nil {
			return err
		}
		store, err := buildConfigDoc(ctx, db, true)
		if err != nil {
			return err
		}
		now, err := changeList(ctx, db, &store, &p.Merged)
		if err != nil {
			return err
		}
		if changesFingerprint(now) != changesFingerprint(want) {
			moved = true
			return errRollback
		}
		wrote = now
		return newEditWriter(db, &p.Merged).write(ctx, now)
	})
	if moved || err != nil {
		wrote = nil
	}
	return moved, wrote, err
}

// changeList is the list from one document to another, annotated as the plan
// annotates its own (annotateChanges): changesFingerprint hashes the side
// effects and the costs too.
func changeList(ctx context.Context, db *DB, from, to *configDoc) ([]configChange, error) {
	cs, err := diffDocs(from, to)
	if err != nil {
		return nil, err
	}
	return cs, annotateChanges(ctx, db, from, to, cs)
}

// afterDeletions is store, the plan's store document, as step 2's deletions
// leave it: without the removed feeds and branches, a branch with its
// subtree (DeleteCategoryBatch), and without a removed feed's URL in the
// sources of a branch or of the tree that claimed it, a claim that goes with
// the feed's row (D137). store itself is left as it is.
func afterDeletions(store *configDoc, dels []configChange) configDoc {
	goneFeed, goneBranch := map[string]bool{}, map[string]bool{}
	for _, c := range dels {
		if c.Kind == "feed" {
			goneFeed[c.Key] = true
		} else {
			goneBranch[c.Key] = true
		}
	}
	out := *store
	out.Feeds = make([]docFeed, 0, len(store.Feeds))
	goneURL := map[string]bool{}
	for _, f := range store.Feeds {
		if f.ID != nil && goneFeed[strconv.Itoa(*f.ID)] {
			goneURL[f.URL] = true
			continue
		}
		out.Feeds = append(out.Feeds, f)
	}
	released := func(url string) bool { return goneURL[url] }
	var roots []string // the removed branches' path keys
	for _, b := range store.Categories {
		if b.ID != nil && goneBranch[strconv.FormatInt(*b.ID, 10)] {
			roots = append(roots, categoryPathKey(b.Path))
		}
	}
	out.Categories = nil
	for _, b := range store.Categories {
		key := categoryPathKey(b.Path)
		if slices.ContainsFunc(roots, func(r string) bool { return key == r || strings.HasPrefix(key, r+"/") }) {
			continue
		}
		b.Feeds = slices.DeleteFunc(slices.Clone(b.Feeds), released)
		out.Categories = append(out.Categories, b)
	}
	if store.CategorySources != nil {
		ts := *store.CategorySources
		ts.Feeds = slices.DeleteFunc(slices.Clone(ts.Feeds), released)
		out.CategorySources = &ts
	}
	return out
}

// editWriter writes step 3's changes in its session. Each change writes the
// merged document's end value of the fields it changes, an absent member
// being its default (no profile, no sources, open, no tier), never "leave
// it" as store import reads one (D204), through the write path
// the item's own command uses.
type editWriter struct {
	db     *DB
	merged *configDoc
	refs   *pipeRefs        // the session's recipes and transforms; nil once a write changed them
	ids    map[string]int64 // a branch's path key in merged → its id

	// The source lists the edit changes, set together once the feeds are
	// written (setSources); a list the edit leaves is nil.
	claims    []categoryConfig
	treeClaim *treeSourcesConfig
	claimed   bool
}

func newEditWriter(db *DB, merged *configDoc) *editWriter {
	w := &editWriter{db: db, merged: merged, ids: map[string]int64{}}
	for _, b := range merged.Categories {
		if b.ID != nil {
			w.ids[categoryPathKey(b.Path)] = *b.ID
		}
	}
	return w
}

// write applies cs, a list from the store as the session reads it to the
// merged document, in its order: the dedup default, transforms, recipes,
// watch rules, the profile, branches, feeds, the sources, then the removals
// of watch rules, recipes and transforms. A branch's source lists are set
// with the tree's, after the feeds (setSources), since a branch may claim a
// feed the edit adds.
func (w *editWriter) write(ctx context.Context, cs []configChange) error {
	for _, c := range cs {
		switch {
		case c.Kind == "category_sources":
			var ts treeSourcesConfig
			if w.merged.CategorySources != nil {
				ts = *w.merged.CategorySources
			}
			w.treeClaim = &treeSourcesConfig{Tags: endList(c, "tags", ts.Tags), Feeds: endList(c, "feeds", ts.Feeds)}
			if err := w.setSources(ctx); err != nil {
				return err
			}
			continue
		case c.Op == '-':
			if err := w.setSources(ctx); err != nil {
				return err
			}
		}
		if err := w.apply(ctx, c); err != nil {
			return fmt.Errorf("%s: %w", changeSubject(c.Kind, c.Key, c.Label), err)
		}
	}
	return w.setSources(ctx)
}

// apply writes one change but the tree's sources.
func (w *editWriter) apply(ctx context.Context, c configChange) error {
	db, m := w.db, w.merged
	switch c.Kind {
	case "dedup_days":
		return db.SetDedupDays(ctx, m.DedupDays)
	case "transform":
		w.refs = nil
		if c.Op == '-' {
			return removeTransform(ctx, db, c.Key)
		}
		_, err := db.PutTransform(ctx, c.Key, m.Transforms[c.Key])
		return err
	case "recipe":
		if c.Op == '-' {
			w.refs = nil
			return removeRecipe(ctx, db, c.Key)
		}
		refs, err := w.pipeRefs(ctx)
		if err != nil {
			return err
		}
		r, err := normalizeRecipe(c.Key, m.Recipes[c.Key], refs.transforms)
		if err != nil {
			return err
		}
		w.refs = nil
		return storeRecipe(ctx, db, storeEditCLI, c.Key, r)
	case "watch":
		if c.Op == '-' {
			return removeWatchRule(ctx, db, c.Key)
		}
		_, err := db.SetWatchRule(ctx, c.Key, m.Watch[c.Key])
		return err
	case "relevance_profile":
		profile, err := validateProfile(orZero(m.RelevanceProfile))
		if err != nil {
			return err
		}
		_, err = db.Tx().SetProfile(ctx, profile)
		return err
	case "category":
		if c.Op != '-' {
			return w.branch(ctx, c)
		}
	case "feed":
		if c.Op != '-' {
			return w.feed(ctx, c)
		}
	}
	return fmt.Errorf("config apply: no write for %c %s", c.Op, c.Kind)
}

// pipeRefs is the session's recipes and transforms, read again after a
// write changed them.
func (w *editWriter) pipeRefs(ctx context.Context) (pipeRefs, error) {
	if w.refs == nil {
		refs, err := loadPipeRefs(ctx, w.db)
		if err != nil {
			return pipeRefs{}, err
		}
		w.refs = &refs
	}
	return *w.refs, nil
}

// branch adds a branch (its parent, which the list places before it, is
// stored or added by then) or patches the fields its change names, through
// the prepare functions every entry point runs, and records its source lists
// for setSources.
func (w *editWriter) branch(ctx context.Context, c configChange) error {
	b := entryOf(c.Key, w.merged.Categories, func(b categoryConfig) string { return idText(b.ID) })
	if b == nil {
		return fmt.Errorf("config apply: the merged document has no branch %s", c.Key)
	}
	if tags, feeds := endList(c, "tags", b.Tags), endList(c, "feeds", b.Feeds); tags != nil || feeds != nil {
		w.claims = append(w.claims, categoryConfig{Path: b.Path, Tags: tags, Feeds: feeds})
	}
	parentPath, name, child := splitParent(b.Path)
	if c.Op == '+' {
		parent := engine.TopLevel
		if child {
			id, ok := w.ids[categoryPathKey(parentPath)]
			if !ok {
				return fmt.Errorf("its parent %q is not in the document", parentPath)
			}
			parent = id
		}
		tier, err := tierNew(b.Tier)
		if err != nil {
			return err
		}
		nc := engine.NewCategory{Parent: parent, Name: name, Description: b.Description, Closed: orZero(b.Closed), Tier: tier}
		if err := prepareNewCategory(&nc); err != nil {
			return err
		}
		id, err := w.db.AddCategory(ctx, nc)
		if err != nil {
			return err
		}
		w.ids[categoryPathKey(b.Path)] = id
		return nil
	}
	var p engine.CategoryPatch
	if changesField(&c, "path") {
		p.Name = &name
	}
	if changesField(&c, "description") {
		p.Description = new(b.Description)
	}
	if changesField(&c, "closed") {
		p.Closed = new(orZero(b.Closed))
	}
	if changesField(&c, "tier") {
		t, err := parseTierArg(cmp.Or(orZero(b.Tier), "none")) // absent: none, which clears it
		if err != nil {
			return err
		}
		p.Tier = &t
	}
	if p == (engine.CategoryPatch{}) {
		return nil // only its sources change
	}
	if err := prepareCategoryPatch(&p); err != nil {
		return err
	}
	return w.db.UpdateCategory(ctx, *b.ID, p)
}

// feed adds a feed or writes a stored one's configuration, as upsertView
// does: the URL claimed (a changed URL keeps the feed's id, articles and seen
// rows, D92), the fields written and normalized, then storeFeed, whose checks
// over HTTP judge the write live.
func (w *editWriter) feed(ctx context.Context, c configChange) error {
	f := entryOf(c.Key, w.merged.Feeds, func(f docFeed) string { return idText(f.ID) })
	if f == nil {
		return fmt.Errorf("config apply: the merged document has no feed %s", c.Key)
	}
	refs, err := w.pipeRefs(ctx)
	if err != nil {
		return err
	}
	ch, self := &Feed{}, -1
	var base *Feed // nil: a feed to add
	if c.Op == '~' {
		if ch, err = w.db.FeedByID(ctx, *f.ID); err != nil {
			return err
		}
		base, self = ch.clone(), *f.ID
	}
	if base == nil || ch.URL != f.URL {
		if err := claimURL(ctx, w.db, ch, self, f.URL); err != nil {
			return err
		}
	}
	writeConfig(ch, f.feedConfig)
	if err := normalizeFeed(ch, refs); err != nil {
		return err
	}
	return storeFeed(ctx, w.db, storeEditCLI, base, ch)
}

// setSources sets, once, the source lists the edit changes: store import's
// two passes (applyImportSources), which let a source move from one holder to
// another within the edit. It runs after the feeds, so a branch may claim a
// feed the edit adds, and before the removals that close the list.
func (w *editWriter) setSources(ctx context.Context) error {
	if w.claimed {
		return nil
	}
	w.claimed = true
	if len(w.claims) == 0 && w.treeClaim == nil {
		return nil
	}
	live, err := w.db.Tx().Categories(ctx)
	if err != nil {
		return err
	}
	rootTags, rootFeeds, err := w.db.Tx().RootSources(ctx)
	if err != nil {
		return err
	}
	return applyImportSources(ctx, w.db, w.claims, w.treeClaim, live, w.ids, rootTags, rootFeeds)
}

// endList is a source list's end value when c changes it, empty (not nil)
// when the document leaves it out, so applyImportSources sets it; nil, which
// leaves the list, when c does not change it.
func endList(c configChange, field string, v []string) []string {
	if !changesField(&c, field) {
		return nil
	}
	return append([]string{}, v...)
}

// entryOf is the entry of list a change key names: new:<i> the i-th, as
// diffDocs keys a new entry of the document it diffs to, else the entry
// whose id (as idOf writes it) is the key; nil when none is.
func entryOf[T any](key string, list []T, idOf func(T) string) *T {
	if i, ok := strings.CutPrefix(key, "new:"); ok {
		n, err := strconv.Atoi(i)
		if err != nil || n < 0 || n >= len(list) {
			return nil
		}
		return &list[n]
	}
	for i := range list {
		if idOf(list[i]) == key {
			return &list[i]
		}
	}
	return nil
}

// idText is an entry's id as a change key writes it, "" for none.
func idText[T int | int64](id *T) string {
	if id == nil {
		return ""
	}
	return strconv.FormatInt(int64(*id), 10)
}

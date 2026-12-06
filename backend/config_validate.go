package main

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"drr/aitx"
	"drr/engine"
)

// End-state validation of a configuration edit (D204; the config
// editor design's "The change list" and Part 2's "Command authority"). The
// merged document is judged as the store the edit leaves, before anything is
// written: a recipe may go with the last feed that named it, and a feed may
// name a recipe the same edit adds. Every check is the one the store's
// writers make (normalizeFeed, normalizeRecipe, aitx.Parse, checkAIUse,
// checkDigestUse, validateWatchRule, validateProfile, the tree's entry check
// and source claims), run over the end state's maps. On top come the checks
// the apply's order needs: a URL or a sibling name the store holds on an
// entry that stays cannot be taken in the same edit (the writes would
// collide mid-session), a branch keeps its parent, and over HTTP each write
// is judged as the apply's write session will judge it. A valid end state
// comes back as the writers will store it (endCheck.end), so the change list
// shows each value as stored, and the same text planned again once applied
// lists nothing.

// configError is one error of an edit. Pointer is a JSON pointer (RFC 6901)
// into the merged document, "" for an error with no place there (an item the
// edit removes). Msg names its entry (`feed 12 "Foo": …`, `new feed "Bar":
// …`), so it stays right where no line can be found for the pointer.
type configError struct{ Pointer, Msg string }

// configErrors is every error an edit's end state holds. It is errValidation,
// so the CLI exits 4 and HTTP answers 400.
type configErrors []configError

func (es configErrors) Error() string {
	msgs := make([]string, len(es))
	for i, e := range es {
		msgs[i] = e.Msg
	}
	return strings.Join(msgs, "\n")
}

func (configErrors) Unwrap() error { return errValidation }

// validateEndState judges merged, the document an edit leaves, against store,
// the store's document as the caller's read session read it, and reads, what
// that read held besides (readConfigDoc), and returns the change list or
// every error found as configErrors. A store error is returned as it is. On
// success, merged is the end state as the store's writers will store it
// (endCheck.end), each entry in its place, so its indices and ids are the
// ones the operator's text gave, and changes is the list from store to it
// (diffDocs's), over HTTP the one checkAuthority judged; on an error merged
// is left as it was.
func validateEndState(ctx context.Context, reads *storeReads, store, merged *configDoc) (changes []configChange, err error) {
	c := &endCheck{store: store, merged: merged, end: *merged}
	c.end.Recipes = maps.Clone(merged.Recipes)
	c.end.Categories = slices.Clone(merged.Categories)
	c.end.Feeds = slices.Clone(merged.Feeds)
	if err := checkDocVersion(merged.Version); err != nil {
		c.add("/version", "", err)
	}
	if err := checkDedupDefault(merged.DedupDays); err != nil {
		c.add("/dedup_days", "", err)
	}
	c.checkTransforms()
	c.checkRecipes()
	c.checkWatchAndProfile()
	c.checkCategories()
	c.checkFeeds()
	c.checkSources()
	c.checkRemovals()
	judged := isRemoteCaller(ctx)
	if judged {
		if changes, err = c.checkAuthority(reads); err != nil {
			return nil, err
		}
	}
	if len(c.errs) > 0 {
		return nil, c.errs
	}
	if !judged {
		if changes, err = diffDocs(store, &c.end); err != nil {
			return nil, err
		}
	}
	*merged = c.end
	return changes, nil
}

// endCheck is one validation: the two documents, the errors found, and the
// end state's maps, built once and shared by the checks.
type endCheck struct {
	store, merged *configDoc
	errs          configErrors

	// end is merged as the store's writers will store it (D204),
	// each member normalized by the check of its kind: a recipe as
	// normalizeRecipe leaves it, a feed as normalizeFeed does, the profile as
	// validateProfile returns it, a branch as storedBranch writes it, and the
	// tree's sources in the store's order. A member that fails its check is
	// left as merged has it. Its Recipes, Categories and Feeds are its own;
	// its Transforms and Watch, and an entry's own lists, are merged's until
	// replaced, and are never changed in place.
	end configDoc

	transforms map[string]string   // every transform of the end state, name → spec
	uses       map[string]aitx.Use // the new and changed transforms that parse
	recipes    map[string]Recipe   // normalized where they pass, default seeded

	// feeds is the end state's feeds, normalized where they pass, by key: a
	// stored feed's id, or -(i+1) for merged.Feeds[i] when it is new (or
	// names an id the store does not hold, or one listed before it).
	feeds    map[int]*Feed
	feedKeys []int           // merged.Feeds[i]'s key in feeds
	feedAt   map[int]int     // a key of feeds → its index in merged.Feeds
	keptFeed map[int]int     // a stored feed's id → its index in merged.Feeds
	byKey    map[string]int  // a feed's change key (entryKey, diffDocs's) → its index
	newURLs  map[string]bool // the URLs of the feeds keyed below 0
}

func (c *endCheck) add(pointer, entry string, err error) {
	msg := err.Error()
	if entry != "" {
		msg = entry + ": " + msg
	}
	c.errs = append(c.errs, configError{Pointer: pointer, Msg: msg})
}

// feedEntry names a feed of the document in an error.
func feedEntry(f docFeed) string {
	if f.ID == nil {
		return fmt.Sprintf("new feed %q", f.Title)
	}
	return fmt.Sprintf("feed %d %q", *f.ID, f.Title)
}

// categoryEntry names a branch of the document in an error.
func categoryEntry(b categoryConfig) string {
	if b.ID == nil {
		return fmt.Sprintf("new category %q", b.Path)
	}
	return fmt.Sprintf("category %d %q", *b.ID, b.Path)
}

// joinNames is names as "a", "a and b" or "a, b and c".
func joinNames(names []string) string {
	if len(names) < 2 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

// checkTransforms parses each new or changed transform. An unchanged one was
// judged when it was stored, and the pipes that name it are judged at their
// own entries (normalizeFeed, normalizeRecipe).
func (c *endCheck) checkTransforms() {
	c.transforms = maps.Clone(c.merged.Transforms)
	if c.transforms == nil {
		c.transforms = map[string]string{}
	}
	c.uses = map[string]aitx.Use{}
	for _, name := range slices.Sorted(maps.Keys(c.merged.Transforms)) {
		spec := c.merged.Transforms[name]
		if old, ok := c.store.Transforms[name]; ok && old == spec {
			continue
		}
		t, err := aitx.Parse(name, []byte(spec))
		if err != nil {
			c.add(string(jsontext.Pointer("/transforms").AppendToken(name)), "", err)
			continue
		}
		c.uses[name] = t.Use
	}
}

// checkRecipes normalizes every recipe against the end state's transforms
// and checks each against the default it expands, which the end state may
// change too. The default stays: a store always has one.
func (c *endCheck) checkRecipes() {
	c.recipes = make(map[string]Recipe, len(c.merged.Recipes)+1)
	valid := map[string]bool{}
	for _, name := range slices.Sorted(maps.Keys(c.merged.Recipes)) {
		raw := c.merged.Recipes[name]
		r, err := normalizeRecipe(name, raw, c.transforms)
		if err != nil {
			c.add(string(jsontext.Pointer("/recipes").AppendToken(name)), fmt.Sprintf("recipe %q", name), err)
			r = raw
		} else {
			valid[name] = true
			c.end.Recipes[name] = r
		}
		c.recipes[name] = r
	}
	if _, ok := c.recipes[defaultRecipeName]; !ok {
		def, stored := c.store.Recipes[defaultRecipeName]
		if stored {
			c.add("", "", fmt.Errorf("cannot remove the reserved %q recipe", defaultRecipeName))
		} else {
			def = Recipe{Pipe: defaultRootPipe()} // as the session seeds it
		}
		c.recipes[defaultRecipeName] = def
	}
	// The feeds that run a recipe are judged at their own entries
	// (normalizeFeed's stripOnePerFeed), so none is passed here.
	for _, name := range slices.Sorted(maps.Keys(valid)) {
		if name == defaultRecipeName {
			continue
		}
		if err := stripOnePerRecipe(name, c.recipes, nil, nil); err != nil {
			c.add(string(jsontext.Pointer("/recipes").AppendToken(name)), fmt.Sprintf("recipe %q", name), err)
		}
	}
}

func (c *endCheck) checkWatchAndProfile() {
	for _, name := range slices.Sorted(maps.Keys(c.merged.Watch)) {
		// validateWatchRule's errors name the rule.
		if err := validateWatchRule(name, c.merged.Watch[name]); err != nil {
			c.add(string(jsontext.Pointer("/watch").AppendToken(name)), "", err)
		}
	}
	if p := c.merged.RelevanceProfile; p != nil {
		stored, err := validateProfile(*p)
		switch {
		case err != nil:
			c.add("/relevance_profile", "relevance_profile", err)
		case stored == "": // no profile, as buildConfigDoc writes none
			c.end.RelevanceProfile = nil
		default:
			c.end.RelevanceProfile = &stored
		}
	}
}

// sibling is a stored branch's place: its parent's id (engine.TopLevel for a
// top-level branch) and its name's key (categoryPathKey, as the store's
// sibling index compares names).
type sibling struct {
	parent int64
	name   string
}

// splitParent cuts a path at its last "/": the parent's path and the name,
// child false when the path has no parent.
func splitParent(path string) (parent, name string, child bool) {
	i := strings.LastIndexByte(path, '/')
	if i < 0 {
		return "", path, false
	}
	return path[:i], path[i+1:], true
}

// checkCategories checks the tree. Each entry passes the tree's entry check
// and the branch count stays within the store's cap; ids are the store's,
// once each; paths are unique by key, so siblings' names are. A stored
// branch keeps its parent (the store cannot move one) and that parent stays
// (removing a branch removes its subtree); a new branch's parent is in the
// end state. A branch may not take the name a sibling that stays holds in
// the store.
func (c *endCheck) checkCategories() {
	cats := c.merged.Categories
	if n := len(cats); n > engine.MaxCategories {
		c.add("/categories", "categories", fmt.Errorf("the edit would leave %d branches, at most %d", n, engine.MaxCategories))
	}
	storePath := map[int64]string{}
	storeID := map[string]int64{} // path key → id
	for _, b := range c.store.Categories {
		if b.ID != nil {
			storePath[*b.ID] = b.Path
			storeID[categoryPathKey(b.Path)] = *b.ID
		}
	}
	stored := map[int64]sibling{}
	siblings := map[sibling]int64{}
	for id, path := range storePath {
		s := sibling{parent: engine.TopLevel}
		parent, name, child := splitParent(path)
		if child {
			p, ok := storeID[categoryPathKey(parent)]
			if !ok {
				continue // a store document lists every parent
			}
			s.parent = p
		}
		s.name = categoryPathKey(name)
		stored[id] = s
		siblings[s] = id
	}

	kept := map[int64]int{} // a stored branch's id → its index in cats
	known := make([]bool, len(cats))
	for i, b := range cats {
		if b.ID == nil {
			continue
		}
		ptr := fmt.Sprintf("/categories/%d/id", i)
		// mergeDocs refuses an id listed twice, at its line, before
		// planConfigEdit validates; kept here so the maps below never
		// hold two entries under one id, whoever calls.
		if _, dup := kept[*b.ID]; dup {
			c.add(ptr, categoryEntry(b), fmt.Errorf("id %d is listed twice", *b.ID))
		} else if _, ok := stored[*b.ID]; !ok {
			c.add(ptr, categoryEntry(b), fmt.Errorf("unknown id %d: the store holds no such branch; leave the id out to add one", *b.ID))
		} else {
			kept[*b.ID], known[i] = i, true
		}
	}
	byPath := map[string]int{}
	for i, b := range cats {
		if key := categoryPathKey(b.Path); !mapHas(byPath, key) {
			byPath[key] = i
		}
	}

	for i, b := range cats {
		entry, ptr := categoryEntry(b), fmt.Sprintf("/categories/%d", i)
		if err := checkCategoryEntry(b); err != nil {
			c.add(ptr, entry, err)
		} else {
			c.end.Categories[i] = storedBranch(b)
		}
		if byPath[categoryPathKey(b.Path)] != i {
			c.add(ptr+"/path", entry, errors.New("another branch of its parent has this name (names match ignoring case)"))
			continue
		}
		parentPath, name, child := splitParent(b.Path)
		parent, parentNew, parentMissing := engine.TopLevel, false, false
		if child {
			switch k, ok := byPath[categoryPathKey(parentPath)]; {
			case !ok:
				parentMissing = true
			case known[k]:
				parent = *cats[k].ID
			default:
				parentNew = true
			}
		}
		if known[i] {
			was := stored[*b.ID].parent
			if was != engine.TopLevel && !mapHas(kept, was) {
				c.add(ptr+"/path", entry, fmt.Errorf("its parent, category %d %q, is removed, and removing a branch removes its sub-branches: remove this one too, or keep its parent", was, storePath[was]))
				continue
			}
			if parentMissing || parentNew || parent != was {
				if was != engine.TopLevel && categoryPathKey(parentPath) == categoryPathKey(storePath[was]) {
					// It names its parent's stored path, and the parent,
					// kept by id, is renamed: a path names a branch's
					// whole line, so every descendant's path follows the
					// rename (fix wave F4).
					if now := cats[kept[was]].Path; categoryPathKey(now) != categoryPathKey(storePath[was]) {
						c.add(ptr+"/path", entry, fmt.Errorf("its parent, category %d, is now %q: write its path as %s/%s", was, now, now, name))
						continue
					}
				}
				where := "it is a top-level branch"
				if was != engine.TopLevel {
					where = fmt.Sprintf("its parent is category %d, %q in this document", was, cats[kept[was]].Path)
				}
				c.add(ptr+"/path", entry, fmt.Errorf("moving a branch to another parent is not supported (%s)", where))
				continue
			}
		} else if parentMissing {
			c.add(ptr+"/path", entry, fmt.Errorf("its parent %q is not in the document", parentPath))
			continue
		}
		if parentNew {
			continue // a branch the edit adds has no stored sub-branch
		}
		key := categoryPathKey(name)
		owner, held := siblings[sibling{parent, key}]
		if !held || (known[i] && owner == *b.ID) {
			continue
		}
		if k, stays := kept[owner]; stays {
			if _, now, _ := splitParent(cats[k].Path); categoryPathKey(now) != key {
				c.add(ptr+"/path", entry, fmt.Errorf("takes the name of category %d, which stays: change one, save, then the other", owner))
			}
		}
	}
}

// storedBranch is b as the tree's writers store it: its description trimmed
// (cleanCategory, as prepareNewCategory and prepareCategoryPatch trim it),
// and its source lists in the store's order (storedSources). Its path and
// tier are stored as they are: checkCategoryEntry refuses a name with space
// around it and a tier by any other name.
func storedBranch(b categoryConfig) categoryConfig {
	_, name, _ := splitParent(b.Path)
	_, b.Description = cleanCategory(name, b.Description)
	b.Tags, b.Feeds = storedSources(b.Tags), storedSources(b.Feeds)
	return b
}

// storedSources is a holder's source list as the store lists it: a holder's
// sources are a set, read back ascending (the engine's tags, buildConfigDoc's
// feed URLs), so the order the document gives them is not kept. A list named
// twice is refused by the claim check (checkSources), not folded here.
func storedSources(list []string) []string {
	return slices.Sorted(slices.Values(list))
}

func mapHas[K comparable, V any](m map[K]V, k K) bool {
	_, ok := m[k]
	return ok
}

// checkFeeds checks every feed and builds the end state's feed map: ids are
// the store's, once each; the title is set, the URL valid and unique, and not
// one a stored feed that stays holds in the store; and normalizeFeed passes
// against the end state's recipes and transforms (Summarize on a #digest
// feed included).
func (c *endCheck) checkFeeds() {
	storeURL := map[int]string{}
	owner := map[string]int{} // a stored URL → its feed's id
	for _, f := range c.store.Feeds {
		if f.ID != nil {
			storeURL[*f.ID] = f.URL
			owner[f.URL] = *f.ID
		}
	}
	feeds := c.merged.Feeds
	c.feeds = make(map[int]*Feed, len(feeds))
	c.feedKeys = make([]int, len(feeds))
	c.feedAt = make(map[int]int, len(feeds))
	c.keptFeed = map[int]int{}
	c.byKey = make(map[string]int, len(feeds))
	c.newURLs = map[string]bool{}
	for i, f := range feeds {
		c.feedKeys[i] = -(i + 1)
		key := entryKey(f.ID, i)
		if f.ID == nil {
			c.byKey[key] = i
			continue
		}
		ptr := fmt.Sprintf("/feeds/%d/id", i)
		if _, dup := c.byKey[key]; dup { // as checkCategories: mergeDocs refuses it first
			c.add(ptr, feedEntry(f), fmt.Errorf("id %d is listed twice", *f.ID))
			continue
		}
		c.byKey[key] = i
		if _, ok := storeURL[*f.ID]; !ok {
			c.add(ptr, feedEntry(f), fmt.Errorf("unknown id %d: the store holds no such feed; leave the id out to add one", *f.ID))
			continue
		}
		c.keptFeed[*f.ID], c.feedKeys[i] = i, *f.ID
	}

	refs := pipeRefs{recipes: c.recipes, transforms: c.transforms}
	seen := map[string]int{}
	for i, f := range feeds {
		entry, ptr := feedEntry(f), fmt.Sprintf("/feeds/%d", i)
		self := c.feedKeys[i]
		if strings.TrimSpace(f.Title) == "" { // D218 B6: spaces are no title
			c.add(ptr+"/title", entry, errors.New("title is required"))
		}
		switch j, dup := seen[f.URL]; {
		case !validFeedURL(f.URL):
			c.add(ptr+"/url", entry, fmt.Errorf("invalid url %q", f.URL))
		case dup:
			c.add(ptr+"/url", entry, fmt.Errorf("the url %q is listed twice (also %s)", f.URL, feedEntry(feeds[j])))
		default:
			seen[f.URL] = i
			if o, held := owner[f.URL]; held && o != self {
				if k, stays := c.keptFeed[o]; stays && feeds[k].URL != f.URL {
					c.add(ptr+"/url", entry, fmt.Errorf("takes the URL of feed %d, which stays: change one, save, then the other", o))
				}
			}
		}
		ch := &Feed{}
		writeConfig(ch, f.feedConfig)
		if err := normalizeFeed(ch, refs); err != nil {
			c.add(ptr, entry, err)
		} else {
			c.end.Feeds[i].feedConfig = ch.config()
		}
		c.feeds[self] = ch
		c.feedAt[self] = i
		if self < 0 {
			c.newURLs[f.URL] = true
		}
	}
}

// checkSources checks every holder's sources with store import's claim
// check over the end state alone: no live branch and no stored list stands,
// since merged lists every branch and an absent list is an empty one. The
// tree's own lists are kept in the store's order (storedSources), as a
// branch's are (storedBranch).
func (c *endCheck) checkSources() {
	if ts := c.merged.CategorySources; ts != nil {
		c.end.CategorySources = &treeSourcesConfig{Tags: storedSources(ts.Tags), Feeds: storedSources(ts.Feeds)}
	}
	checkSourceClaims(c.merged.Categories, c.merged.CategorySources, nil, c.feeds, nil, nil, nil, func(i int, err error) bool {
		if ms := (*missingSourceError)(nil); errors.As(err, &ms) {
			err = c.missingSource(ms, i < 0)
		}
		if i < 0 {
			c.add("/category_sources", "category_sources", err)
		} else {
			c.add(fmt.Sprintf("/categories/%d", i), categoryEntry(c.merged.Categories[i]), err)
		}
		return true
	})
}

// missingSource says why a holder's feed source names no feed of the end
// state when its URL is a stored feed's (D204, fix wave F2(a),
// ruling R28): sources name feeds by URL and the document names a feed by
// its id, so a feed the edit keeps under a new URL, or removes, leaves its
// stored URL in the sources that claimed it. tree is whether the holder is
// the tree. Any other URL is ms as it is.
func (c *endCheck) missingSource(ms *missingSourceError, tree bool) error {
	where := "this branch's feeds"
	if tree {
		where = "the tree's feeds"
	}
	for _, f := range c.store.Feeds {
		if f.ID == nil || f.URL != ms.URL {
			continue
		}
		if k, kept := c.keptFeed[*f.ID]; kept {
			now := c.merged.Feeds[k]
			return fmt.Errorf("%s now has URL %s: write it in %s too (sources name feeds by URL)", feedEntry(now), now.URL, where)
		}
		return fmt.Errorf("%s is deleted: remove its URL from %s too (sources name feeds by URL)", feedEntry(f), where)
	}
	return ms
}

// feedNames names the end state's feeds of the given keys, in the document's
// order.
func (c *endCheck) feedNames(keys []int) []string {
	at := make([]int, 0, len(keys))
	for _, k := range keys {
		at = append(at, c.feedAt[k])
	}
	slices.Sort(at)
	at = slices.Compact(at)
	names := make([]string, len(at))
	for i, j := range at {
		names[i] = feedEntry(c.merged.Feeds[j])
	}
	return names
}

// checkRemovals checks a new or changed transform's use against the pipes
// and #digest feeds of the end state that name it, and that nothing in the
// end state names a transform or a recipe the edit removes. A feed that is
// not a stored one is judged at its own entry (normalizeFeed), so the use
// checks skip it, as store import skips the feeds its document brings, and
// no message names it by its key.
func (c *endCheck) checkRemovals() {
	for _, name := range slices.Sorted(maps.Keys(c.uses)) {
		ptr, use := string(jsontext.Pointer("/transforms").AppendToken(name)), c.uses[name]
		if err := checkAIUse(name, use, c.feeds, c.recipes, c.newURLs, nil); err != nil {
			c.add(ptr, "", err)
		}
		if err := checkDigestUse(name, use, c.feeds, c.recipes, c.newURLs); err != nil {
			c.add(ptr, "", err)
		}
		if err := checkSummaryName(name, use); err != nil { // D218 B2
			c.add(ptr, "", err)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(c.store.Transforms)) {
		if mapHas(c.merged.Transforms, name) {
			continue
		}
		names := c.feedNames(slices.Concat(aiFeedsNaming(c.feeds, c.recipes, name, nil), digestFeedsNaming(c.feeds, c.recipes, name, nil)))
		for _, r := range aiRecipesNaming(c.recipes, name, nil) {
			names = append(names, fmt.Sprintf("recipe %q", r))
		}
		if len(names) > 0 {
			c.add("", "", fmt.Errorf("transform %q is removed, but it is still named by %s", name, joinNames(names)))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(c.store.Recipes)) {
		if name == defaultRecipeName || mapHas(c.merged.Recipes, name) {
			continue
		}
		var keys []int
		for i, f := range c.merged.Feeds {
			if f.Recipe == name {
				keys = append(keys, c.feedKeys[i])
			}
		}
		if len(keys) > 0 {
			c.add("", "", fmt.Errorf("recipe %q is removed, but it is still named by %s", name, joinNames(c.feedNames(keys))))
		}
	}
}

// checkAuthority judges, for a remote caller, each new or changed recipe and
// feed as the apply's write session will (storeRecipe, storeFeed: D114,
// D200, D202), in its order (diffDocs's, from the store to the end state as
// stored, c.end: the list the apply writes), against the store as that
// session finds it, which is the plan's read of it (reads): without the feeds
// the deletions before it remove and, stricter than the session, which
// removes them after its writes, without the recipes the edit removes; and
// with each earlier write of the session made. So a write the session would
// refuse is refused before any deletion runs. It returns the list it judged.
func (c *endCheck) checkAuthority(reads *storeReads) ([]configChange, error) {
	// Copies: the check removes from them and stages its writes in them.
	recipes, feeds := maps.Clone(reads.recipes), maps.Clone(reads.feeds)
	changes, err := diffDocs(c.store, &c.end) // the list the apply writes
	if err != nil {
		if len(c.errs) > 0 {
			// An end state already refused has no change list: an id
			// listed twice, which mergeDocs refuses before validation, so
			// only a caller judging a document of its own brings one here.
			return nil, nil
		}
		return nil, err
	}
	removedRecipes, removedFeeds := map[string]Recipe{}, map[int]*Feed{}
	for name, r := range recipes {
		if !mapHas(c.merged.Recipes, name) {
			removedRecipes[name] = r
			delete(recipes, name)
		}
	}
	for id, f := range feeds {
		if !mapHas(c.keptFeed, id) {
			removedFeeds[id] = f
			delete(feeds, id)
		}
	}
	// now is the session's store at each write; all is it with what the
	// edit removes, nil when the edit removes nothing. A staged write lands
	// in both: the names and ids it writes are never removed ones.
	now := newStagedStore(recipes, feeds)
	var all *stagedStore
	if len(removedRecipes)+len(removedFeeds) > 0 {
		rs, fs := maps.Clone(recipes), maps.Clone(feeds)
		maps.Copy(rs, removedRecipes)
		maps.Copy(fs, removedFeeds)
		all = newStagedStore(rs, fs)
	}
	// judge records check's refusal against the session's store, and says
	// when only what the edit removes holds what the write needs.
	judge := func(ptr, entry string, check func(*stagedStore) error) {
		err := check(now)
		if err == nil {
			return
		}
		msg := err.Error()
		if all != nil && check(all) == nil {
			msg += "; only what this edit removes holds it: keep that in this edit and remove it in the next"
		}
		c.errs = append(c.errs, configError{Pointer: ptr, Msg: entry + ": " + msg})
	}
	for _, ch := range changes {
		if ch.Op == '-' {
			continue
		}
		switch ch.Kind {
		case "recipe":
			name, cli := ch.Key, "drr recipe set"
			r, ok := c.recipes[name]
			if !ok {
				// Unreachable: diffDocs keys a recipe by its name in c.end,
				// whose names are merged's, and checkRecipes read each one.
				// Judged as a zero recipe it could pass where the write
				// would not, so the check fails closed.
				return nil, fmt.Errorf("config check: recipe %q of the change list is not in the end state", name)
			}
			judge(string(jsontext.Pointer("/recipes").AppendToken(name)), fmt.Sprintf("recipe %q", name), func(s *stagedStore) error {
				if err := commandRefusal(cli, r.Ingest, r.Pipe, s.cmds); err != nil {
					return err
				}
				with := maps.Clone(s.recipes)
				with[name] = r
				return grantRefusal(cli, cli, s.recipes, s.feeds, storeRuns(with, s.feeds))
			})
			now.putRecipe(name, r)
			all.putRecipe(name, r)
		case "feed":
			i, ok := c.byKey[ch.Key]
			if !ok {
				// Unreachable: diffDocs keys each entry of c.end, merged's
				// entries in their places, by entryKey, as checkFeeds keys
				// byKey, and a document naming an id twice has no change
				// list (above). A feed skipped would be a write never
				// judged, so the check fails closed.
				return nil, fmt.Errorf("config check: feed %s of the change list is not in the end state", ch.Key)
			}
			key, cli := c.feedKeys[i], feedCLI(ch.Op == '+')
			f := c.feeds[key]
			judge(fmt.Sprintf("/feeds/%d", i), feedEntry(c.merged.Feeds[i]), func(s *stagedStore) error {
				if err := commandRefusal(cli, f.Ingest, f.Pipe, s.cmds); err != nil {
					return err
				}
				return grantRefusal(cli, cli, s.recipes, s.feeds, []runUse{{run: f.effective(s.recipes), url: f.URL, fetches: true}})
			})
			now.putFeed(key, f)
			all.putFeed(key, f)
		}
	}
	return changes, nil
}

// stagedStore is the store as the apply's write session finds it at one of
// the remote check's staged writes: its recipes and feeds, and commandsIn's
// set over them (D204). The set is built once and kept as each
// write lands, by counting how many ingest and pipe-step values hold each
// string: a write that replaces a value drops a string only when no other
// holds it. Building it again per write made the check quadratic in the
// edit's size. putRecipe and putFeed do nothing on a nil store (the check's
// store with what the edit removes, when it removes nothing).
type stagedStore struct {
	recipes map[string]Recipe
	feeds   map[int]*Feed
	held    map[string]int  // an ingest or pipe-step string → the values of recipes and feeds that hold it
	cmds    map[string]bool // the strings held, commandsIn(recipes, feeds)
}

// newStagedStore is the staged store of recipes and feeds, which it takes
// and changes as writes land.
func newStagedStore(recipes map[string]Recipe, feeds map[int]*Feed) *stagedStore {
	s := &stagedStore{recipes: recipes, feeds: feeds, held: map[string]int{}, cmds: map[string]bool{}}
	for _, r := range recipes {
		s.count(r.Ingest, r.Pipe, 1)
	}
	for _, f := range feeds {
		s.count(f.Ingest, f.Pipe, 1)
	}
	return s
}

// putRecipe stages the write of r as the recipe name.
func (s *stagedStore) putRecipe(name string, r Recipe) {
	if s == nil {
		return
	}
	if old, ok := s.recipes[name]; ok {
		s.count(old.Ingest, old.Pipe, -1)
	}
	s.recipes[name] = r
	s.count(r.Ingest, r.Pipe, 1)
}

// putFeed stages the write of f as the feed key (a stored feed's id, or the
// end check's key of a new one).
func (s *stagedStore) putFeed(key int, f *Feed) {
	if s == nil {
		return
	}
	if old, ok := s.feeds[key]; ok {
		s.count(old.Ingest, old.Pipe, -1)
	}
	s.feeds[key] = f
	s.count(f.Ingest, f.Pipe, 1)
}

// count adds n to the count of ingest and of each step of pipe, as
// commandsIn adds them to its set (an empty ingest included).
func (s *stagedStore) count(ingest string, pipe []string, n int) {
	s.hold(ingest, n)
	for _, step := range pipe {
		s.hold(step, n)
	}
}

// hold adds n to v's count, and keeps v in cmds while the count is above 0.
func (s *stagedStore) hold(v string, n int) {
	s.held[v] += n
	if s.held[v] > 0 {
		s.cmds[v] = true
		return
	}
	delete(s.held, v)
	delete(s.cmds, v)
}

package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json/jsontext"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"slices"
	"strings"

	"drr/aitx"
	"drr/engine"
	"drr/internal/jsonx"
)

// Whole-configuration export/import. OPML (`drr feed export`) stays the
// interop format, but its leaf carries only Title+XMLURL — restoring from it
// yields a store that silently fetches the WRONG content: every feed's
// recipe/ingest/pipe override, retention window, dedup tuning and no_title
// flag is gone, as are the recipes map, the watch rules and the store-wide
// dedup default. These verbs are the lossless backup path.
//
// Deliberately NOT exported: fetch STATE (watermark, validators, dedup pool,
// vitals, byte counters) and read state. That is derived bookkeeping the
// next fetch cycle rebuilds, or reading history — this is a config backup,
// not a store clone.

// configExportVersion is the envelope version of the export document. Bumped
// only if the shape changes incompatibly; import refuses anything higher.
const configExportVersion = 1

// configDoc is the exported document — one JSON object, stable key order.
type configDoc struct {
	Version int `json:"version"`
	// DedupDays is the store-wide default dedup horizon (settings "dd").
	DedupDays int `json:"dedup_days,omitzero"`
	// Recipes is the named {ingest, pipe} map, "default" included.
	Recipes map[string]Recipe `json:"recipes,omitempty"`
	// Out is srr's syndication configuration. drr has no syndication (spec
	// §2.5): an export never writes it, and importing an srr document that
	// carries it ignores it with one warning (outIgnored).
	Out jsontext.Value `json:"out,omitzero"`
	// Watch is the keyword-watchlist rule set: name → match specification. The
	// PATTERNS are config and travel; a rule's since is derived state that
	// belongs to the store the rules land in, so an import stamps it
	// apply-forward there, exactly as `drr watch set` does.
	Watch map[string]string `json:"watch,omitempty"`
	// Transforms is the AI transform set: name → spec text (D140). Import
	// parses each with aitx.Parse before anything is written and applies them
	// before the recipes and feeds whose pipes name them.
	Transforms map[string]string `json:"transforms,omitempty"`
	// Categories is the category tree, depth first (every branch follows its
	// parent, siblings keep their order), each by its a/b/c path. No ids and no
	// counters travel: an id is store-local and import matches branches by path
	// (D136, the categories design §6.2).
	Categories []categoryConfig `json:"categories,omitempty"`
	// CategorySources are the tags and feeds (by URL) the whole tree claims;
	// omitted when it claims none. An absent member, or an absent list in it,
	// leaves the tree's list alone on import (D138).
	CategorySources *treeSourcesConfig `json:"category_sources,omitempty"`
	// Feeds carries every writable per-feed field, keyed by URL on import:
	// feedConfig, the one declaration of the set (D107), so a knob cannot
	// be left out of the document and restore as its zero value, which would
	// look like a successful restore. No ids and no server-owned counters: an
	// id is store-local (a restore into a fresh store assigns its own, and
	// matching on URL is what makes import idempotent).
	Feeds []feedConfig `json:"feeds"`
}

// treeSourcesConfig is the tree's own sources in the export document.
type treeSourcesConfig struct {
	Tags  []string `json:"tags,omitempty"`
	Feeds []string `json:"feeds,omitempty"`
}

// categoryConfig is one branch of the exported tree.
type categoryConfig struct {
	Path        string `json:"path"`
	Description string `json:"description,omitempty"`
	// Tags and Feeds are the sources the branch claims (D137), the
	// feeds by URL since an id is store-local. An absent list leaves the
	// branch's own alone on import.
	Tags  []string `json:"tags,omitempty"`
	Feeds []string `json:"feeds,omitempty"`
	// Closed is true for a closed branch and omitted for an open one on
	// export (D141). A pointer so that import tells an absent
	// member, which leaves the branch as it is (as an absent list does),
	// from false, which opens it.
	Closed *bool `json:"closed,omitzero"`
}

// ExportAllCmd writes the whole store configuration as one JSON document.
type ExportAllCmd struct{}

func (o *ExportAllCmd) Run() error {
	return withDB(false, func(ctx context.Context, db *DB) error {
		out, err := configDocBytes(ctx, db)
		if err != nil {
			return err
		}
		_, err = stdout.Write(out)
		return err
	})
}

// configDocBytes serializes the store's export document (indented JSON +
// trailing newline). Shared by `drr store export` and serve's
// GET /api/export?format=json so the lossless backup can't drift between them.
func configDocBytes(ctx context.Context, db *DB) ([]byte, error) {
	doc, err := buildConfigDoc(ctx, db)
	if err != nil {
		return nil, err
	}
	out, err := jsonx.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encoding config: %w", err)
	}
	return append(out, '\n'), nil
}

// buildConfigDoc projects the live store into the export document. Feeds are
// sorted by URL so successive exports of an unchanged store are byte-stable
// (map iteration order is not) — a diffable backup. Watch rules travel as
// name → spec; their `since` belongs to the store they land in.
func buildConfigDoc(ctx context.Context, db *DB) (configDoc, error) {
	rules, err := db.WatchRules(ctx)
	if err != nil {
		return configDoc{}, err
	}
	var watch map[string]string
	if len(rules) > 0 {
		watch = make(map[string]string, len(rules))
		for _, r := range rules {
			watch[r.Name] = r.Spec
		}
	}
	tfs, err := db.Transforms(ctx)
	if err != nil {
		return configDoc{}, err
	}
	var transforms map[string]string
	if len(tfs) > 0 {
		transforms = make(map[string]string, len(tfs))
		for _, tf := range tfs {
			transforms[tf.Name] = tf.Spec
		}
	}
	cats, err := db.Categories(ctx)
	if err != nil {
		return configDoc{}, err
	}
	all, err := db.Feeds(ctx)
	if err != nil {
		return configDoc{}, err
	}
	var tree []categoryConfig
	paths := engine.CategoryPaths(cats)
	for _, c := range cats {
		cc := categoryConfig{Path: paths[c.ID], Description: c.Description, Tags: slices.Clone(c.Tags)}
		if c.Closed {
			cc.Closed = new(true)
		}
		for _, id := range c.Feeds {
			if f := all[int(id)]; f != nil {
				cc.Feeds = append(cc.Feeds, f.URL)
			}
		}
		slices.Sort(cc.Feeds)
		tree = append(tree, cc)
	}
	var treeSrc *treeSourcesConfig
	rootTags, rootFeeds, err := db.RootSources(ctx)
	if err != nil {
		return configDoc{}, err
	}
	ts := treeSourcesConfig{Tags: slices.Clone(rootTags)}
	for _, id := range rootFeeds {
		if f := all[int(id)]; f != nil {
			ts.Feeds = append(ts.Feeds, f.URL)
		}
	}
	slices.Sort(ts.Feeds)
	if len(ts.Tags) > 0 || len(ts.Feeds) > 0 {
		treeSrc = &ts
	}
	recipes, err := db.Recipes(ctx)
	if err != nil {
		return configDoc{}, err
	}
	dd, err := db.DedupDays(ctx)
	if err != nil {
		return configDoc{}, err
	}
	feeds := make([]feedConfig, 0, len(all))
	for _, ch := range all {
		feeds = append(feeds, ch.config())
	}
	slices.SortFunc(feeds, func(a, b feedConfig) int {
		return cmp.Or(cmp.Compare(a.URL, b.URL), cmp.Compare(a.Title, b.Title))
	})
	return configDoc{
		Version:         configExportVersion,
		DedupDays:       dd,
		Recipes:         recipes,
		Watch:           watch,
		Transforms:      transforms,
		Categories:      tree,
		CategorySources: treeSrc,
		Feeds:           feeds,
	}, nil
}

// ImportAllCmd restores a document written by `drr store export`.
type ImportAllCmd struct {
	File string `short:"f" type:"path" help:"Read JSON from PATH instead of stdin."`

	in io.Reader // test seam; defaults to os.Stdin
}

func (o *ImportAllCmd) Run() error {
	data, err := readInput(o.in, o.File)
	if err != nil {
		return err
	}
	var doc configDoc
	if err := jsonx.Unmarshal(data, &doc); err != nil {
		return fmt.Errorf("decode config: %w", err)
	}
	if doc.Version > configExportVersion {
		return fmt.Errorf("config document version %d is newer than this drr supports (%d)", doc.Version, configExportVersion)
	}

	return withDB(true, func(ctx context.Context, db *DB) error {
		return applyConfigDoc(ctx, db, &doc)
	})
}

// storeImportCLI is the cli applyConfigDoc's recipe and feed writes name
// (storeFeed, storeRecipe). Their command check (D114) refuses nothing
// on this path: `drr store import` is its only caller, a local process whose
// context no HTTP mount marks remote.
const storeImportCLI = "drr store import"

// applyConfigDoc validates the WHOLE document before mutating anything, then
// applies it: store default → transforms → recipes → watch rules → feeds. Like applyViews, a late
// failure returns its error, which rolls the write session back, so the store
// stays exactly at its pre-import state.
func applyConfigDoc(ctx context.Context, db *DB, doc *configDoc) error {
	if doc.DedupDays < 0 {
		return fmt.Errorf("dedup_days %d is invalid (a negative store default has no meaning; a per-feed -1 disables the pool)", doc.DedupDays)
	}
	// Recipes must validate before the feeds that reference them, and a feed
	// may name a recipe this document introduces — so stage the merged map and
	// validate feeds against THAT, not against the store's current recipes.
	refs, err := loadPipeRefs(ctx, db)
	if err != nil {
		return err
	}
	recipes := refs.recipes
	// The document's transforms count too: they are stored before the
	// recipes and feeds that name them (D140).
	for name := range doc.Transforms {
		refs.transforms[name] = true
	}
	for name, r := range doc.Recipes {
		norm, err := normalizeRecipe(name, r, refs.transforms)
		if err != nil {
			return fmt.Errorf("recipe %q: %w", name, err)
		}
		recipes[name] = norm
	}
	// Feeds: validate every entry (URL shape, recipe reference, pipe tokens,
	// bounded expire/dedup) before the first write.
	staged := make([]*Feed, 0, len(doc.Feeds))
	seen := map[string]bool{}
	for i := range doc.Feeds {
		f := &doc.Feeds[i]
		if f.Title == "" {
			return fmt.Errorf("feed %d: title is required", i)
		}
		if !validFeedURL(f.URL) {
			return fmt.Errorf("feed %q: invalid url %q", f.Title, f.URL)
		}
		if seen[f.URL] {
			return fmt.Errorf("feed %q: duplicate url %q in the document", f.Title, f.URL)
		}
		seen[f.URL] = true
		ch := &Feed{}
		writeConfig(ch, *f)
		if err := normalizeFeed(ch, refs); err != nil {
			return fmt.Errorf("feed %q: %w", f.Title, err)
		}
		staged = append(staged, ch)
	}
	// Watch rules validate up front like everything else: a spec that will not
	// compile must fail the import, not land in drr.db and warn on every
	// fetch cycle from then on.
	for _, name := range slices.Sorted(maps.Keys(doc.Watch)) {
		if err := validateWatchRule(name, doc.Watch[name]); err != nil {
			return err
		}
	}

	// Transforms too: one that will not parse must fail the import, not land
	// in the store for the step to refuse on every fetch (D140).
	for _, name := range slices.Sorted(maps.Keys(doc.Transforms)) {
		if _, err := aitx.Parse(name, []byte(doc.Transforms[name])); err != nil {
			return badRequest{err}
		}
	}

	cats, err := db.Categories(ctx)
	if err != nil {
		return err
	}
	if err := validateCategoryTree(doc.Categories, cats); err != nil {
		return err
	}
	stagedURLs := make(map[string]bool, len(staged))
	for _, f := range staged {
		stagedURLs[f.URL] = true
	}
	if err := validateImportSources(ctx, db, doc.Categories, doc.CategorySources, cats, stagedURLs); err != nil {
		return err
	}

	// --- apply (validation passed) ---
	if err := db.SetDedupDays(ctx, doc.DedupDays); err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(doc.Transforms)) {
		if _, err := db.PutTransform(ctx, name, doc.Transforms[name]); err != nil {
			return fmt.Errorf("transform %q: %w", name, err)
		}
	}
	// PutRecipe writes only a recipe that differs from the stored one (the
	// in-memory default included), so an unchanged default stays unstored.
	for _, name := range slices.Sorted(maps.Keys(doc.Recipes)) {
		if err := storeRecipe(ctx, db, storeImportCLI, name, recipes[name]); err != nil {
			return err
		}
	}
	for _, name := range slices.Sorted(maps.Keys(doc.Watch)) {
		// Apply-forward, like `drr watch set`: an imported rule cannot claim a
		// lane over articles it was never evaluated against, and the source
		// store's `since` means nothing here anyway.
		if _, err := db.SetWatchRule(ctx, name, doc.Watch[name]); err != nil {
			return fmt.Errorf("watch rule %q: %w", name, err)
		}
	}

	catIDs, err := applyCategoryTree(ctx, db, doc.Categories, cats)
	if err != nil {
		return err
	}

	created, updated := 0, 0
	for _, want := range staged {
		ch, err := db.FeedByURL(ctx, want.URL)
		if err != nil {
			return err
		}
		if ch != nil {
			// Same source ⇒ same feed: keep its id and all fetch state
			// (setFeedURL no-ops on an unchanged URL). feedConfig is the
			// writable field set, so this cannot fall behind a newly added
			// knob the way a hand-listed literal did.
			base := ch.clone()
			writeConfig(ch, want.config())
			if err := storeFeed(ctx, db, storeImportCLI, base, ch); err != nil {
				return err
			}
			updated++
			continue
		}
		if err := claimURL(ctx, db, want, -1, want.URL); err != nil {
			return fmt.Errorf("feed %q: %w", want.Title, err)
		}
		if err := storeFeed(ctx, db, storeImportCLI, nil, want); err != nil {
			return fmt.Errorf("add feed %q: %w", want.Title, err)
		}
		created++
	}

	if err := applyImportSources(ctx, db, doc.Categories, doc.CategorySources, cats, catIDs); err != nil {
		return err
	}

	if outIgnored(doc.Out) {
		slog.Warn("store import ignores the document's \"out\" member: srr syndication slots have no meaning in drr")
	}
	fmt.Fprintf(stdout, "imported: %d feeds created, %d updated, %d recipes\n",
		created, updated, len(doc.Recipes))
	return nil
}

// outIgnored reports whether an imported document carries srr syndication
// slots: an "out" member that is present and is neither null nor an empty
// array. drr imports everything else in such a document and drops these.
func outIgnored(raw jsontext.Value) bool {
	s := bytes.TrimSpace(raw)
	return len(s) > 0 && !bytes.Equal(s, []byte("null")) && !bytes.Equal(s, []byte("[]"))
}

// splitCategoryPath splits an a/b/c path into its segments; a name never
// holds "/" (validateCategory refuses it), so the split is exact.
func splitCategoryPath(path string) []string { return strings.Split(path, "/") }

// categoryPathKey is the key import matches a path by: every ASCII letter
// lowered, nothing else, which is how the engine's COLLATE NOCASE compares
// sibling names (D136). Folding the whole path folds each segment,
// since "/" is no letter; two paths with one key name one branch.
func categoryPathKey(path string) string {
	return strings.Map(func(r rune) rune {
		if 'A' <= r && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return r
	}, path)
}

// validateCategoryTree checks the document's tree against the live one before
// anything is written: every segment passes validateCategory (the
// description, trimmed as applyCategoryTree stores it, on the last), a path
// appears once (ignoring ASCII case, as sibling names are unique), its parent
// is live or earlier in the document, and the live count after the import,
// counting only the paths no live branch has, stays within MaxCategories.
func validateCategoryTree(want []categoryConfig, live []engine.Category) error {
	known := map[string]bool{}
	for _, p := range engine.CategoryPaths(live) {
		known[categoryPathKey(p)] = true
	}
	inDoc := map[string]bool{}
	added := 0
	for _, c := range want {
		segs := splitCategoryPath(c.Path)
		for i, name := range segs {
			desc := ""
			if i == len(segs)-1 {
				desc = strings.TrimSpace(c.Description)
			}
			if err := validateCategory(name, desc); err != nil {
				return fmt.Errorf("category %q: %w", c.Path, err)
			}
		}
		key := categoryPathKey(c.Path)
		if inDoc[key] {
			return fmt.Errorf("category %q: listed twice in the document (names match ignoring case)", c.Path)
		}
		if len(segs) > 1 {
			parent := strings.Join(segs[:len(segs)-1], "/")
			if pk := categoryPathKey(parent); !known[pk] && !inDoc[pk] {
				return fmt.Errorf("category %q: its parent %q is neither in the store nor earlier in the document", c.Path, parent)
			}
		}
		inDoc[key] = true
		if !known[key] {
			added++
		}
	}
	if len(live)+added > engine.MaxCategories {
		return fmt.Errorf("categories: the import would leave %d branches, at most %d", len(live)+added, engine.MaxCategories)
	}
	return nil
}

// applyCategoryTree merges the document's tree into the store by path,
// matched ignoring ASCII case (categoryPathKey): a new branch is added after
// its siblings under the document's name, an existing one only has its
// description and closed updated and keeps its stored name (nothing is
// written when neither changes; an absent closed leaves it, D141).
// It never deletes: branches the document does not name stay.
func applyCategoryTree(ctx context.Context, db *DB, want []categoryConfig, live []engine.Category) (map[string]int64, error) {
	paths := engine.CategoryPaths(live)
	ids := map[string]int64{}
	for _, c := range live {
		ids[categoryPathKey(paths[c.ID])] = c.ID
	}
	for _, c := range want {
		segs := splitCategoryPath(c.Path)
		key := categoryPathKey(c.Path)
		desc := strings.TrimSpace(c.Description)
		if id, ok := ids[key]; ok {
			// UpdateCategory writes, and moves ctv and gen, only for a
			// field that differs from the stored one.
			if _, err := db.tx.UpdateCategory(ctx, id, engine.CategoryPatch{Description: &desc, Closed: c.Closed}); err != nil {
				return nil, fmt.Errorf("category %q: %w", c.Path, err)
			}
			continue
		}
		parent := engine.TopLevel
		if len(segs) > 1 {
			parent = ids[categoryPathKey(strings.Join(segs[:len(segs)-1], "/"))]
		}
		id, err := db.tx.AddCategory(ctx, engine.NewCategory{Parent: parent, Name: segs[len(segs)-1], Description: desc, Closed: orZero(c.Closed)})
		if err != nil {
			return nil, fmt.Errorf("category %q: %w", c.Path, err)
		}
		ids[key] = id
	}
	return ids, nil
}

// importSourceKeys is a document branch's claims as the store keys them, tag
// then feed (t:<tag>, f:<url>), for the claimed-twice check.
func importSourceKeys(c categoryConfig) []string {
	keys := make([]string, 0, len(c.Tags)+len(c.Feeds))
	for _, t := range c.Tags {
		keys = append(keys, "t:"+t)
	}
	for _, f := range c.Feeds {
		keys = append(keys, "f:"+f)
	}
	return keys
}

// validateImportSources checks every source of the document before anything
// is written (D137): each tag passes validateCategorySources, each feed
// URL is a feed of the store or of the document, a branch holds at most
// engine.MaxCategorySources, and no source is claimed twice: by two branches
// of the document, or by a live branch the document leaves its list alone
// for (the document may move a source off a live branch by listing the
// branch's sources without it). staged is the URLs of the document's feeds.
func validateImportSources(ctx context.Context, db *DB, want []categoryConfig, tree *treeSourcesConfig, live []engine.Category, staged map[string]bool) error {
	all, err := db.Feeds(ctx)
	if err != nil {
		return err
	}
	urls := make(map[string]bool, len(all)+len(staged))
	urlOf := make(map[int64]string, len(all))
	for id, f := range all {
		urls[f.URL] = true
		urlOf[int64(id)] = f.URL
	}
	paths := engine.CategoryPaths(live)
	// owner is each source's claimant after the import: the live branches
	// whose lists the document does not set keep theirs.
	owner := map[string]string{}
	liveByKey := map[string]engine.Category{}
	set := map[string][2]bool{} // by path key: which of the lists the document sets
	for _, c := range want {
		set[categoryPathKey(c.Path)] = [2]bool{c.Tags != nil, c.Feeds != nil}
	}
	for _, c := range live {
		key := categoryPathKey(paths[c.ID])
		liveByKey[key] = c
		if !set[key][0] {
			for _, t := range c.Tags {
				owner["t:"+t] = paths[c.ID]
			}
		}
		if !set[key][1] {
			for _, f := range c.Feeds {
				if u, ok := urlOf[f]; ok {
					owner["f:"+u] = paths[c.ID]
				}
			}
		}
	}
	// The tree is a holder too (D138): the lists the document leaves
	// alone keep their claims, and the lists it sets claim before the
	// branches do, with the tree's own cap.
	const treeName = "the whole tree"
	// holder words a source's holder as the engine does: a branch quoted,
	// the tree not (D138).
	holder := func(o string) string {
		if o == treeName {
			return o
		}
		return fmt.Sprintf("%q", o)
	}
	rootTags, rootFeeds, err := db.RootSources(ctx)
	if err != nil {
		return err
	}
	if tree == nil || tree.Tags == nil {
		for _, t := range rootTags {
			owner["t:"+t] = treeName
		}
	}
	if tree == nil || tree.Feeds == nil {
		for _, f := range rootFeeds {
			if u, ok := urlOf[f]; ok {
				owner["f:"+u] = treeName
			}
		}
	}
	if tree != nil {
		if err := validateCategorySources(tree.Tags); err != nil {
			return refuse("category_sources: %w", err)
		}
		for _, u := range tree.Feeds {
			if !urls[u] && !staged[u] {
				return refuse("category_sources: feed source %q is no feed of the store or the document", u)
			}
		}
		keys := importSourceKeys(categoryConfig{Tags: tree.Tags, Feeds: tree.Feeds})
		n := len(keys)
		if tree.Tags == nil {
			n += len(rootTags)
		}
		if tree.Feeds == nil {
			n += len(rootFeeds)
		}
		if n > engine.MaxTreeSources {
			return refuse("category_sources: the tree has at most %d sources", engine.MaxTreeSources)
		}
		for _, k := range keys {
			if o, taken := owner[k]; taken {
				if o == treeName {
					return refuse("category_sources: %s is listed twice", describeSource(k))
				}
				return refuse("category_sources: %s is already a source of %s", describeSource(k), holder(o))
			}
			owner[k] = treeName
		}
	}
	for _, c := range want {
		if err := validateCategorySources(c.Tags); err != nil {
			return refuse("category %q: %w", c.Path, err)
		}
		for _, u := range c.Feeds {
			if !urls[u] && !staged[u] {
				return refuse("category %q: feed source %q is no feed of the store or the document", c.Path, u)
			}
		}
		keys := importSourceKeys(c)
		// The list the document leaves alone still counts against the cap.
		n := len(keys)
		if lc, ok := liveByKey[categoryPathKey(c.Path)]; ok {
			if c.Tags == nil {
				n += len(lc.Tags)
			}
			if c.Feeds == nil {
				n += len(lc.Feeds)
			}
		}
		if n > engine.MaxCategorySources {
			return refuse("category %q: a category has at most %d sources", c.Path, engine.MaxCategorySources)
		}
		for _, k := range keys {
			if o, taken := owner[k]; taken {
				if o == c.Path {
					return refuse("category %q: %s is listed twice", c.Path, describeSource(k))
				}
				return refuse("category %q: %s is already a source of %s", c.Path, describeSource(k), holder(o))
			}
			owner[k] = c.Path
		}
	}
	return nil
}

// describeSource words a source key for an error.
func describeSource(k string) string {
	if t, ok := strings.CutPrefix(k, "t:"); ok {
		return fmt.Sprintf("tag %q", t)
	}
	return fmt.Sprintf("feed %q", k[2:])
}

// applyImportSources sets the sources the document lists, after its feeds are
// applied. A source may move between branches in one import, so it runs in
// two passes: the first trims each listed list to what it keeps, releasing
// what moves away, and the second sets the full lists, which no live branch
// then holds. An absent list leaves the branch's alone.
func applyImportSources(ctx context.Context, db *DB, want []categoryConfig, tree *treeSourcesConfig, live []engine.Category, ids map[string]int64) error {
	cur := map[int64]engine.Category{}
	for _, c := range live {
		cur[c.ID] = c
	}
	type target struct {
		id    int64
		path  string
		tags  *[]string
		feeds *[]int64
	}
	feedIDs := func(who string, urls []string) (*[]int64, error) {
		ids := make([]int64, 0, len(urls))
		for _, u := range urls {
			id, ok, err := db.tx.FeedIDByURL(ctx, u)
			if err != nil {
				return nil, err
			}
			if !ok {
				return nil, fmt.Errorf("%s: feed source %q is no feed of the store or the document", who, u)
			}
			ids = append(ids, int64(id))
		}
		return &ids, nil
	}
	// The tree's own lists, set in the same two passes (D138).
	var treeTags *[]string
	var treeFeeds *[]int64
	var haveTags []string
	var haveFeeds []int64
	if tree != nil {
		var err error
		if haveTags, haveFeeds, err = db.RootSources(ctx); err != nil {
			return err
		}
		if tree.Tags != nil {
			tags := slices.Clone(tree.Tags)
			treeTags = &tags
		}
		if tree.Feeds != nil {
			if treeFeeds, err = feedIDs("category_sources", tree.Feeds); err != nil {
				return err
			}
		}
	}
	var targets []target
	for _, c := range want {
		if c.Tags == nil && c.Feeds == nil {
			continue
		}
		tg := target{id: ids[categoryPathKey(c.Path)], path: c.Path}
		if c.Tags != nil {
			tags := slices.Clone(c.Tags)
			tg.tags = &tags
		}
		if c.Feeds != nil {
			feeds := make([]int64, 0, len(c.Feeds))
			for _, u := range c.Feeds {
				id, ok, err := db.tx.FeedIDByURL(ctx, u)
				if err != nil {
					return err
				}
				if !ok {
					return fmt.Errorf("category %q: feed source %q is no feed of the store or the document", c.Path, u)
				}
				feeds = append(feeds, int64(id))
			}
			tg.feeds = &feeds
		}
		targets = append(targets, tg)
	}
	apply := func(trim bool) error {
		if treeTags != nil || treeFeeds != nil {
			tp, fp := treeTags, treeFeeds
			if trim {
				if tp != nil {
					kept := keepIn(haveTags, *tp)
					tp = &kept
				}
				if fp != nil {
					kept := keepIn(haveFeeds, *fp)
					fp = &kept
				}
			}
			if _, err := db.tx.SetRootSources(ctx, tp, fp); err != nil {
				return fmt.Errorf("category_sources: %w", sourceRefusal(err))
			}
		}
		for _, tg := range targets {
			p := engine.CategoryPatch{Tags: tg.tags, Feeds: tg.feeds}
			if trim {
				have := cur[tg.id] // a branch the import added has none
				if tg.tags != nil {
					kept := keepIn(have.Tags, *tg.tags)
					p.Tags = &kept
				}
				if tg.feeds != nil {
					kept := keepIn(have.Feeds, *tg.feeds)
					p.Feeds = &kept
				}
			}
			if _, err := db.tx.UpdateCategory(ctx, tg.id, p); err != nil {
				return fmt.Errorf("category %q: %w", tg.path, sourceRefusal(err))
			}
		}
		return nil
	}
	if err := apply(true); err != nil {
		return err
	}
	return apply(false)
}

// keepIn is the members of have that want also lists, never nil.
func keepIn[T comparable](have, want []T) []T {
	kept := []T{}
	for _, h := range have {
		if slices.Contains(want, h) {
			kept = append(kept, h)
		}
	}
	return kept
}

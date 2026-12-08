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
	"strconv"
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
	// parent, siblings keep their order), each by its a/b/c path. No counters
	// travel, and an export carries no ids: an id is store-local and import
	// matches branches by path (D136, the categories design §6.2).
	Categories []categoryConfig `json:"categories,omitempty"`
	// RelevanceProfile is the relevance profile (D189): omitted
	// when empty. On import an absent member leaves the profile, "" clears it.
	RelevanceProfile *string `json:"relevance_profile,omitzero"`
	// CategorySources are the tags and feeds (by URL) the whole tree claims;
	// omitted when it claims none. An absent member, or an absent list in it,
	// leaves the tree's list alone on import (D138).
	CategorySources *treeSourcesConfig `json:"category_sources,omitempty"`
	// Feeds carries every writable per-feed field, keyed by URL on import:
	// feedConfig, the one declaration of the set (D107), so a knob cannot
	// be left out of the document and restore as its zero value, which would
	// look like a successful restore. No server-owned counters, and an export
	// carries no ids: an id is store-local (a restore into a fresh store
	// assigns its own, and matching on URL is what makes import idempotent).
	Feeds []docFeed `json:"feeds"`
}

// docFeed is one feed of the document: feedConfig inlined, so it stays the
// one declaration of the feed fields (D107), and the feed's id before them.
// The config editor's document carries the id, so a URL change is an update
// and not a removal plus an addition; nil is a feed the edit adds, and id 0
// is a feed (D204). An export leaves it out and an import ignores
// it.
type docFeed struct {
	ID *int `json:"id,omitzero"`
	feedConfig
}

// treeSourcesConfig is the tree's own sources in the export document.
type treeSourcesConfig struct {
	Tags  []string `json:"tags,omitempty"`
	Feeds []string `json:"feeds,omitempty"`
}

// categoryConfig is one branch of the exported tree.
type categoryConfig struct {
	// ID is the branch's id in the config editor's document, so a rename is
	// an update; nil is a branch the edit adds (D204). An export
	// leaves it out and an import, which matches by path, ignores it.
	ID          *int64 `json:"id,omitzero"`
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
	// Tier is the branch's fixed relevance tier as a name, omitted when it
	// has none (D189). On import absent leaves it, "none" clears.
	Tier *string `json:"tier,omitzero"`
}

// ExportAllCmd writes the whole store configuration as one document: JSON,
// or with -f yaml the document `drr store edit` opens, without its ids and
// its head comment (D204).
type ExportAllCmd struct {
	Format string `short:"f" default:"json" enum:"json,yaml" help:"The document's format: json, or yaml as drr store edit writes it (without ids)."`
}

func (o *ExportAllCmd) Run() error {
	return withDB(false, func(ctx context.Context, db *DB) error {
		out, err := configDocBytes(ctx, db)
		if err == nil && o.Format == "yaml" {
			out, err = docToYAML(out, nil, nil)
		}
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
	doc, err := buildConfigDoc(ctx, db, false)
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
// name → spec; their `since` belongs to the store they land in. With ids,
// every feed and branch carries its id: the config editor's document
// (D204). Without, the export's bytes are what they always were.
func buildConfigDoc(ctx context.Context, db *DB, ids bool) (configDoc, error) {
	doc, _, err := readConfigDoc(ctx, db, ids)
	return doc, err
}

// storeReads is what readConfigDoc read of the store besides the document,
// as the session read it: the feeds by id, with their counts; the recipes,
// `default` seeded (the document's own map, which no reader changes); and
// the category tree. The configuration editor judges and costs an edit from
// them (checkAuthority, setCosts), so one plan reads each once.
type storeReads struct {
	feeds   map[int]*Feed
	recipes map[string]Recipe
	tree    []engine.Category
}

// readConfigDoc is buildConfigDoc, with what it read of the store.
func readConfigDoc(ctx context.Context, db *DB, ids bool) (configDoc, *storeReads, error) {
	rules, err := db.WatchRules(ctx)
	if err != nil {
		return configDoc{}, nil, err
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
		return configDoc{}, nil, err
	}
	var transforms map[string]string
	if len(tfs) > 0 {
		transforms = make(map[string]string, len(tfs))
		for _, tf := range tfs {
			transforms[tf.Name] = tf.Spec
		}
	}
	cats, err := db.Tx().Categories(ctx)
	if err != nil {
		return configDoc{}, nil, err
	}
	all, err := db.Feeds(ctx)
	if err != nil {
		return configDoc{}, nil, err
	}
	var tree []categoryConfig
	paths := engine.CategoryPaths(cats)
	for _, c := range cats {
		cc := categoryConfig{Path: paths[c.ID], Description: c.Description, Tags: slices.Clone(c.Tags)}
		if ids {
			cc.ID = new(c.ID)
		}
		if c.Closed {
			cc.Closed = new(true)
		}
		cc.Tier = tierView(c.Tier)
		for _, id := range c.Feeds {
			if f := all[int(id)]; f != nil {
				cc.Feeds = append(cc.Feeds, f.URL)
			}
		}
		slices.Sort(cc.Feeds)
		tree = append(tree, cc)
	}
	var treeSrc *treeSourcesConfig
	rootTags, rootFeeds, err := db.Tx().RootSources(ctx)
	if err != nil {
		return configDoc{}, nil, err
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
		return configDoc{}, nil, err
	}
	dd, err := db.DedupDays(ctx)
	if err != nil {
		return configDoc{}, nil, err
	}
	feeds := make([]docFeed, 0, len(all))
	for id, ch := range all {
		f := docFeed{feedConfig: ch.config()}
		if ids {
			f.ID = new(id)
		}
		feeds = append(feeds, f)
	}
	slices.SortFunc(feeds, func(a, b docFeed) int {
		return cmp.Or(cmp.Compare(a.URL, b.URL), cmp.Compare(a.Title, b.Title))
	})
	profile, err := db.Tx().Profile(ctx)
	if err != nil {
		return configDoc{}, nil, err
	}
	var relevance *string
	if profile != "" {
		relevance = &profile
	}
	return configDoc{
		RelevanceProfile: relevance,
		Version:          configExportVersion,
		DedupDays:        dd,
		Recipes:          recipes,
		Watch:            watch,
		Transforms:       transforms,
		Categories:       tree,
		CategorySources:  treeSrc,
		Feeds:            feeds,
	}, &storeReads{feeds: all, recipes: recipes, tree: cats}, nil
}

// ImportAllCmd restores a document written by `drr store export`, JSON or
// YAML.
type ImportAllCmd struct {
	File string `short:"f" type:"path" help:"Read the document (JSON or YAML) from PATH instead of stdin."`

	in io.Reader // test seam; defaults to os.Stdin
}

func (o *ImportAllCmd) Run() error {
	data, err := readInput(o.in, o.File)
	if err != nil {
		return err
	}
	// JSON when the first non-space byte is "{", else YAML. A YAML document
	// is a person's hand-edited text, so it decodes as drr store edit reads
	// one (decodeEditDoc): the codec refuses a hostile document before it
	// expands, and a misspelt key is refused at its line, not dropped. JSON
	// keeps the export's lenient decode (D204). Ids decode and go
	// unused: applyConfigDoc matches feeds by URL and branches by path, as
	// an id is store-local.
	var doc configDoc
	if t := bytes.TrimLeft(data, " \t\r\n"); len(t) == 0 || t[0] != '{' {
		d, err := decodeEditDoc(data)
		if err != nil {
			return fmt.Errorf("decode config: %w", err)
		}
		doc = *d
	} else if err := jsonx.Unmarshal(data, &doc); err != nil {
		return fmt.Errorf("decode config: %w", err)
	}
	if err := checkDocVersion(doc.Version); err != nil {
		return err
	}

	return withDB(true, func(ctx context.Context, db *DB) error {
		return applyConfigDoc(ctx, db, &doc)
	})
}

// checkDocVersion refuses a document newer than this drr writes. Store
// import and the config editor's end state share it (D204).
func checkDocVersion(v int) error {
	if v > configExportVersion {
		return fmt.Errorf("config document version %d is newer than this drr supports (%d)", v, configExportVersion)
	}
	return nil
}

// checkDedupDefault refuses a store-wide dedup default outside [0, maxDedupDays], the rule
// validateStoreDedupDays holds for `drr store dedup` and PUT /api/dedup (D218).
// Store import and the config editor's end state share it (D204).
func checkDedupDefault(days int) error {
	if days < 0 || days > maxDedupDays {
		return fmt.Errorf("dedup_days %d is invalid (want 0 to %d; a per-feed -1 disables the pool, the store default cannot)", days, maxDedupDays)
	}
	return nil
}

// storeImportCLI is the cli applyConfigDoc's recipe and feed writes name
// (storeFeed, storeRecipe). Their command check (D114) refuses nothing
// on this path: `drr store import` is its only caller, a local process whose
// context no HTTP mount marks remote. So the name is never printed, and the
// -i or -p flag the refusal would append, which store import lacks, does not
// matter.
const storeImportCLI = "drr store import"

// applyConfigDoc validates the WHOLE document before mutating anything, then
// applies it: store default → transforms → recipes → watch rules → feeds. Like applyViews, a late
// failure returns its error, which rolls the write session back, so the store
// stays exactly at its pre-import state. It reads no id: a feed is matched
// by URL and a branch by path (D204).
func applyConfigDoc(ctx context.Context, db *DB, doc *configDoc) error {
	if err := checkDedupDefault(doc.DedupDays); err != nil {
		return err
	}
	// Recipes must validate before the feeds that reference them, and a feed
	// may name a recipe this document introduces — so stage the merged map and
	// validate feeds against THAT, not against the store's current recipes.
	refs, err := loadPipeRefs(ctx, db)
	if err != nil {
		return err
	}
	recipes := refs.recipes
	storedRecipes := maps.Clone(recipes) // before the document's: digestFeedsOnRecipes
	// The document's transforms count too: they are stored before the
	// recipes and feeds that name them (D140).
	for name, spec := range doc.Transforms {
		refs.transforms[name] = spec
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
		f := &doc.Feeds[i].feedConfig
		if strings.TrimSpace(f.Title) == "" { // D218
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
	parsed := make(map[string]*aitx.Transform, len(doc.Transforms))
	for _, name := range slices.Sorted(maps.Keys(doc.Transforms)) {
		t, err := aitx.Parse(name, []byte(doc.Transforms[name]))
		if err != nil {
			return badRequest{err}
		}
		parsed[name] = t
	}

	var profile *string
	if doc.RelevanceProfile != nil {
		v, err := validateProfile(*doc.RelevanceProfile)
		if err != nil {
			return err
		}
		profile = &v
	}
	cats, err := db.Tx().Categories(ctx)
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
	// A transform set to a use other than rewrite may not be named by a pipe
	// that stays: the stored feeds the document does not replace (by URL) and
	// the stored recipes it does not replace, as setTransform refuses (D156).
	storedFeeds, err := db.Feeds(ctx)
	if err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(doc.Recipes)) {
		if err := stripOnePerRecipe(name, recipes, storedFeeds, stagedURLs); err != nil {
			return badRequest{err}
		}
	}
	// A stored feed the document leaves may not be moved onto or off #digest
	// by a recipe the document changes (D159).
	if err := digestFeedsOnRecipes(storedRecipes, recipes, storedFeeds, stagedURLs, refs.transforms); err != nil {
		return badRequest{err}
	}
	for _, name := range slices.Sorted(maps.Keys(parsed)) {
		if err := checkAIUse(name, parsed[name].Use, storedFeeds, recipes, stagedURLs, doc.Recipes); err != nil {
			return badRequest{err}
		}
	}
	// The same for a digest transform: a #digest feed the document does not
	// replace may not keep naming one the document sets to another use
	// (D159). A feed the document brings was judged by normalizeFeed.
	for _, name := range slices.Sorted(maps.Keys(parsed)) {
		if err := checkDigestUse(name, parsed[name].Use, storedFeeds, recipes, stagedURLs); err != nil {
			return badRequest{err}
		}
		if err := checkSummaryName(name, parsed[name].Use); err != nil { // D218
			return badRequest{err}
		}
	}
	// The tree's own sources, read once for the check and the apply: nothing
	// between them writes them (applyCategoryTree adds branches and patches
	// their description and closed bit; the feed loop adds and updates feeds).
	rootTags, rootFeeds, err := db.Tx().RootSources(ctx)
	if err != nil {
		return err
	}
	if err := validateImportSources(doc.Categories, doc.CategorySources, cats, storedFeeds, rootTags, rootFeeds, stagedURLs); err != nil {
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

	if profile != nil {
		// No kickSorter here: a store import runs in the CLI, which has no
		// sorter, and drr serve's next fetch cycle scores the window again.
		if _, err := db.Tx().SetProfile(ctx, *profile); err != nil {
			return err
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

	if err := applyImportSources(ctx, db, doc.Categories, doc.CategorySources, cats, catIDs, rootTags, rootFeeds); err != nil {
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

// categoryPathKey is the key import matches a path by: the engine's sibling
// name key (engine.CategoryNameKey, COLLATE NOCASE, D136) over the whole
// path, which keys each segment; two paths with one key name one branch.
func categoryPathKey(path string) string { return engine.CategoryNameKey(path) }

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
		if err := checkCategoryEntry(c); err != nil {
			return fmt.Errorf("category %q: %w", c.Path, err)
		}
		key := categoryPathKey(c.Path)
		if inDoc[key] {
			return fmt.Errorf("category %q: listed twice in the document (names match ignoring case)", c.Path)
		}
		if parent, _, child := splitParent(c.Path); child {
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

// checkCategoryEntry is one branch entry's own check: every segment of its
// path passes validateCategory (the description, trimmed as it is stored, on
// the last) and its tier is a tier's name. validateCategoryTree and the config
// editor's end state share it (D204).
func checkCategoryEntry(c categoryConfig) error {
	segs := splitCategoryPath(c.Path)
	for i, name := range segs {
		desc := ""
		if i == len(segs)-1 {
			desc = strings.TrimSpace(c.Description)
		}
		if err := validateCategory(name, desc); err != nil {
			return err
		}
	}
	if c.Tier != nil {
		if _, err := parseTierArg(*c.Tier); err != nil {
			return err
		}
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
		key := categoryPathKey(c.Path)
		desc := strings.TrimSpace(c.Description)
		patchTier, err := tierPatch(c.Tier)
		if err != nil {
			return nil, fmt.Errorf("category %q: %w", c.Path, err)
		}
		if id, ok := ids[key]; ok {
			// UpdateCategory writes, and moves ctv and gen, only for a
			// field that differs from the stored one.
			if _, err := db.tx.UpdateCategory(ctx, id, engine.CategoryPatch{Description: &desc, Closed: c.Closed, Tier: patchTier}); err != nil {
				return nil, fmt.Errorf("category %q: %w", c.Path, err)
			}
			continue
		}
		parent := engine.TopLevel
		parentPath, name, child := splitParent(c.Path)
		if child {
			parent = ids[categoryPathKey(parentPath)]
		}
		id, err := db.tx.AddCategory(ctx, engine.NewCategory{Parent: parent, Name: name, Description: desc, Closed: orZero(c.Closed), Tier: newTier(patchTier)})
		if err != nil {
			return nil, fmt.Errorf("category %q: %w", c.Path, err)
		}
		ids[key] = id
	}
	return ids, nil
}

// newTier is a patch tier as a new branch's: engine.NoTier means none.
func newTier(p *int) *int {
	if p == nil || *p == engine.NoTier {
		return nil
	}
	return p
}

// importSourceKeys is a holder's claims in the document as
// engine.SourceClaims keys them, tag then feed: t:<tag>, and f:<quoted URL>,
// so a refusal names a feed by its URL (D137).
func importSourceKeys(tags, feedURLs []string) []string {
	keys := make([]string, 0, len(tags)+len(feedURLs))
	for _, t := range tags {
		keys = append(keys, "t:"+t)
	}
	for _, u := range feedURLs {
		keys = append(keys, "f:"+strconv.Quote(u))
	}
	return keys
}

// validateImportSources checks every source of the document before anything
// is written (D137): each tag passes validateCategorySources, each feed
// URL is a feed of the store or of the document, and then the engine's one
// check of a holder's sources (engine.SourceClaims.Claim) holds each holder
// to its cap, a list the document leaves alone counting against it, and
// refuses a source claimed twice: by two holders of the document, or by a
// live holder the document leaves that list alone for (the document may move
// a source off a live holder by listing the holder's sources without it).
// all is the store's feeds and rootTags and rootFeeds the tree's own sources,
// as the caller's session read them; staged is the URLs of the document's
// feeds.
func validateImportSources(want []categoryConfig, tree *treeSourcesConfig, live []engine.Category, all map[int]*Feed, rootTags []string, rootFeeds []int64, staged map[string]bool) error {
	var first error
	checkSourceClaims(want, tree, live, all, rootTags, rootFeeds, staged, func(i int, err error) bool {
		who := "category_sources"
		if i >= 0 {
			who = fmt.Sprintf("category %q", want[i].Path)
		}
		first = refuse("%s: %w", who, err)
		return false
	})
	return first
}

// missingSourceError is a holder's feed source that names no feed of the
// store or the document. Store import reports it as it is; the config
// editor, whose document names a feed by its id, says why when the URL is a
// stored feed's (endCheck.checkSources).
type missingSourceError struct{ URL string }

func (e *missingSourceError) Error() string {
	return fmt.Sprintf("feed source %q is no feed of the store or the document", e.URL)
}

// checkSourceClaims is validateImportSources's check, handing each holder's
// refusal to report, with the holder's index in want (-1 for the tree), and
// going on while report returns true: the config editor's end state collects
// them all (D204).
func checkSourceClaims(want []categoryConfig, tree *treeSourcesConfig, live []engine.Category, all map[int]*Feed, rootTags []string, rootFeeds []int64, staged map[string]bool, report func(i int, err error) bool) {
	urls := make(map[string]bool, len(all)+len(staged))
	urlOf := make(map[int64]string, len(all))
	for id, f := range all {
		urls[f.URL] = true
		urlOf[int64(id)] = f.URL
	}
	feedURLs := func(ids []int64) []string {
		var out []string
		for _, f := range ids {
			if u, ok := urlOf[f]; ok {
				out = append(out, u)
			}
		}
		return out
	}
	paths := engine.CategoryPaths(live)
	// claims is each source's holder after the import, starting with the
	// standing ones: the live branches whose lists the document does not set
	// keep theirs.
	claims := engine.SourceClaims{}
	stand := func(h engine.SourceHolder, keys []string) {
		for _, k := range keys {
			claims[k] = h
		}
	}
	liveByKey := map[string]engine.Category{}
	set := map[string][2]bool{} // by path key: which of the lists the document sets
	for _, c := range want {
		set[categoryPathKey(c.Path)] = [2]bool{c.Tags != nil, c.Feeds != nil}
	}
	for _, c := range live {
		key := categoryPathKey(paths[c.ID])
		liveByKey[key] = c
		h := engine.SourceHolder{Path: paths[c.ID]}
		if !set[key][0] {
			stand(h, importSourceKeys(c.Tags, nil))
		}
		if !set[key][1] {
			stand(h, importSourceKeys(nil, feedURLs(c.Feeds)))
		}
	}
	// The tree is a holder too (D138): the lists the document leaves
	// alone keep their claims, and the lists it sets claim before the
	// branches do, with the tree's own cap. As a holder the tree is never a
	// branch, whatever the branch is named (D144).
	treeHolder := engine.SourceHolder{Tree: true}
	if tree == nil || tree.Tags == nil {
		stand(treeHolder, importSourceKeys(rootTags, nil))
	}
	if tree == nil || tree.Feeds == nil {
		stand(treeHolder, importSourceKeys(nil, feedURLs(rootFeeds)))
	}
	// claim checks one holder's lists and records their claims: haveTags and
	// haveFeeds are the holder's stored lists' lengths (a list the document
	// leaves alone still counts against the cap).
	claim := func(h engine.SourceHolder, tags, feeds []string, haveTags, haveFeeds int) error {
		if err := validateCategorySources(tags); err != nil {
			return err
		}
		for _, u := range feeds {
			if !urls[u] && !staged[u] {
				return &missingSourceError{URL: u}
			}
		}
		kept := 0
		if tags == nil {
			kept += haveTags
		}
		if feeds == nil {
			kept += haveFeeds
		}
		return claims.Claim(h, importSourceKeys(tags, feeds), kept, nil)
	}
	if tree != nil {
		if err := claim(treeHolder, tree.Tags, tree.Feeds, len(rootTags), len(rootFeeds)); err != nil && !report(-1, err) {
			return
		}
	}
	for i, c := range want {
		lc := liveByKey[categoryPathKey(c.Path)] // none for a branch the import adds
		if err := claim(engine.SourceHolder{Path: c.Path}, c.Tags, c.Feeds, len(lc.Tags), len(lc.Feeds)); err != nil && !report(i, err) {
			return
		}
	}
}

// applyImportSources sets the sources the document lists, after its feeds are
// applied. A source may move between branches in one import, so it runs in
// two passes: the first trims each listed list to what it keeps, releasing
// what moves away, and the second sets the full lists, which no live branch
// then holds. An absent list leaves the branch's alone. rootTags and
// rootFeeds are the tree's own lists as the session read them, the first
// pass's base when the document sets the tree's.
func applyImportSources(ctx context.Context, db *DB, want []categoryConfig, tree *treeSourcesConfig, live []engine.Category, ids map[string]int64, rootTags []string, rootFeeds []int64) error {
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
	haveTags, haveFeeds := rootTags, rootFeeds
	if tree != nil {
		if tree.Tags != nil {
			tags := slices.Clone(tree.Tags)
			treeTags = &tags
		}
		if tree.Feeds != nil {
			var err error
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
			var err error
			if tg.feeds, err = feedIDs(fmt.Sprintf("category %q", c.Path), c.Feeds); err != nil {
				return err
			}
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

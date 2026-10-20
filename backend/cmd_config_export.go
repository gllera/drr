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
	// Feeds carries every writable per-feed field, keyed by URL on import.
	Feeds []configFeed `json:"feeds"`
}

// configFeed is the per-feed half: exactly the writable fields, no ids and no
// server-owned counters (an id is store-local — a restore into a fresh store
// assigns its own, and matching on URL is what makes import idempotent).
type configFeed struct {
	Title      string   `json:"title"`
	URL        string   `json:"url"`
	Tag        string   `json:"tag,omitempty"`
	Recipe     string   `json:"recipe,omitempty"`
	Ingest     string   `json:"ingest,omitempty"`
	Pipe       []string `json:"pipe,omitempty"`
	Secrets    []string `json:"secrets,omitempty"`
	NoTitle    bool     `json:"no_title,omitzero"`
	ExpireDays int      `json:"expire_days,omitzero"`
	DedupDays  int      `json:"dedup_days,omitzero"`
	DedupTitle bool     `json:"dedup_title,omitzero"`
}

// configFeedOf and view are the document's two edges, and the ONLY places this
// file spells the writable field set. Everything past them rides feedView, so
// the Feed side of both directions is writeFeedView/viewOf — the pair
// TestWritableFeedFieldsRouteEverywhere and TestFeedViewCopiesRoundTrip pin.
// That matters most on import, whose whole reason for existing (see the file
// header) is that OPML restores the wrong config silently: a knob missing from
// a hand-listed literal here restores as its zero value, which looks like a
// successful restore.
func configFeedOf(v *feedView) configFeed {
	return configFeed{
		Title:      v.Title,
		URL:        v.URL,
		Tag:        v.Tag,
		Recipe:     v.Recipe,
		Ingest:     v.Ingest,
		Pipe:       v.Pipe,
		Secrets:    v.Secrets,
		NoTitle:    v.NoTitle,
		ExpireDays: v.ExpireDays,
		DedupDays:  v.DedupDays,
		DedupTitle: v.DedupTitle,
	}
}

func (f *configFeed) view() *feedView {
	return &feedView{
		Title:      f.Title,
		URL:        f.URL,
		Tag:        f.Tag,
		Recipe:     f.Recipe,
		Ingest:     f.Ingest,
		Pipe:       f.Pipe,
		Secrets:    f.Secrets,
		NoTitle:    f.NoTitle,
		ExpireDays: f.ExpireDays,
		DedupDays:  f.DedupDays,
		DedupTitle: f.DedupTitle,
	}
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
	all, err := db.Feeds(ctx)
	if err != nil {
		return configDoc{}, err
	}
	recipes, err := db.Recipes(ctx)
	if err != nil {
		return configDoc{}, err
	}
	dd, err := db.DedupDays(ctx)
	if err != nil {
		return configDoc{}, err
	}
	feeds := make([]configFeed, 0, len(all))
	for _, ch := range all {
		feeds = append(feeds, configFeedOf(viewOf(ch)))
	}
	slices.SortFunc(feeds, func(a, b configFeed) int {
		return cmp.Or(cmp.Compare(a.URL, b.URL), cmp.Compare(a.Title, b.Title))
	})
	return configDoc{
		Version:   configExportVersion,
		DedupDays: dd,
		Recipes:   recipes,
		Watch:     watch,
		Feeds:     feeds,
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

// applyConfigDoc validates the WHOLE document before mutating anything, then
// applies it: store default → recipes → watch rules → feeds. Like applyViews, a late
// failure returns its error, which rolls the write session back, so the store
// stays exactly at its pre-import state.
func applyConfigDoc(ctx context.Context, db *DB, doc *configDoc) error {
	if doc.DedupDays < 0 {
		return fmt.Errorf("dedup_days %d is invalid (a negative store default has no meaning; a per-feed -1 disables the pool)", doc.DedupDays)
	}
	// Recipes must validate before the feeds that reference them, and a feed
	// may name a recipe this document introduces — so stage the merged map and
	// validate feeds against THAT, not against the store's current recipes.
	recipes, err := db.Recipes(ctx)
	if err != nil {
		return err
	}
	for name, r := range doc.Recipes {
		norm, err := normalizeRecipe(name, r)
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
		writeFeedView(ch, f.view())
		if err := normalizeFeed(ch, recipes); err != nil {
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

	// --- apply (validation passed) ---
	if err := db.SetDedupDays(ctx, doc.DedupDays); err != nil {
		return err
	}
	// PutRecipe writes only a recipe that differs from the stored one (the
	// in-memory default included), so an unchanged default stays unstored.
	for _, name := range slices.Sorted(maps.Keys(doc.Recipes)) {
		if err := db.PutRecipe(ctx, name, recipes[name]); err != nil {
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

	created, updated := 0, 0
	for _, want := range staged {
		ch, err := db.FeedByURL(ctx, want.URL)
		if err != nil {
			return err
		}
		if ch != nil {
			// Same source ⇒ same feed: keep its id and all fetch state
			// (setFeedURL no-ops on an unchanged URL).
			// viewOf carries the writable field set (plus read-only fields
			// writeFeedView ignores by construction), so this cannot fall
			// behind a newly added knob the way a hand-listed literal did.
			base := ch.clone()
			writeFeedView(ch, viewOf(want))
			if err := db.SaveFeed(ctx, base, ch); err != nil {
				return err
			}
			updated++
			continue
		}
		if err := claimURL(ctx, db, want, -1, want.URL); err != nil {
			return fmt.Errorf("feed %q: %w", want.Title, err)
		}
		if err := db.AddFeed(ctx, want); err != nil {
			return fmt.Errorf("add feed %q: %w", want.Title, err)
		}
		created++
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

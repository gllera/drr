package main

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"

	"golang.org/x/sync/errgroup"
)

type ImportCmd struct {
	Net netFlags `embed:"" group:"Network flags:"`

	Path   string   `arg:""                help:"Feeds opml file."`
	ID     []string `short:"i"             help:"Ids to import."`
	All    bool     `short:"a"             help:"Import all."`
	Tag    *string  `short:"g"             help:"Tag to assign to imported feeds. Overrides OPML group tags."`
	DryRun bool     `short:"n"             help:"Dry run. List resulting feeds without importing."`
	Recipe *string  `short:"r" optional:"" help:"Recipe name applied to every imported feed (must exist). Empty (\"\") clears (⇒ default)."`
}

func (o *ImportCmd) Run() error {
	nodes, err := ParseOPMLTree(o.Path)
	if err != nil {
		return err
	}

	var output io.Writer = os.Stdout
	if !o.DryRun && (o.All || len(o.ID) > 0) {
		output = io.Discard
	}
	w := tabwriter.NewWriter(output, 1, 1, 2, ' ', 0)

	fmt.Fprintf(w, "ID\tTitle\tURL\n")
	fmt.Fprintf(w, "---\t-----\t---\n")

	iw := &importWalker{w: w, selectedIDs: o.ID, tagOverride: o.Tag != nil, seen: map[string]bool{}}
	newFeeds, err := iw.walk(nodes, "", "", nil, o.All)
	if err != nil {
		return err
	}
	w.Flush()

	if len(newFeeds) == 0 {
		return nil
	}

	kept, failed, err := resolveImportBatch(context.Background(), newFeeds, o.Recipe, o.Tag)
	if err != nil {
		return err
	}
	reportImportFailures(failed)

	if o.DryRun {
		w = tabwriter.NewWriter(os.Stdout, 1, 1, 2, ' ', 0)
		fmt.Fprintf(w, "\nTitle\tURL\tTag\n")
		fmt.Fprintf(w, "-----\t---\t---\n")
		for _, c := range kept {
			fmt.Fprintf(w, "%s\t%s\t%s\n", c.Title, c.URL, c.Tag)
		}
		w.Flush()
		return nil
	}

	if len(kept) == 0 {
		return nil
	}

	return withDB(true, func(ctx context.Context, db *DB) error {
		return commitImportedFeeds(ctx, db, kept)
	})
}

type importWalker struct {
	w           io.Writer
	selectedIDs []string
	tagOverride bool            // true when -g is set: skip OPML group-tag resolution. resolveTag can error on an un-normalizable group name, and applyImportDefaults overwrites Tag from -g regardless, so resolving here would only raise a spurious error.
	seen        map[string]bool // URLs already emitted: OPML commonly cross-lists the same xmlUrl in several folders, so dedup to one feed (first folder wins its tag).
}

func (iw *importWalker) walk(nodes []*OPMLNode, prefix, indent string, groupPath []string, importAll bool) ([]*Feed, error) {
	slices.SortFunc(nodes, func(a, b *OPMLNode) int {
		return cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})

	var result []*Feed

	// emit records a selected feed. path is the group path used to derive its
	// tag (skipped when -g overrides it). The same xmlUrl is commonly cross-listed
	// in several folders, so a URL already emitted is skipped (first folder wins
	// its tag) — exactly one feed per distinct URL.
	emit := func(ch *Feed, path []string) error {
		if iw.seen[ch.URL] {
			return nil
		}
		iw.seen[ch.URL] = true
		if !iw.tagOverride {
			tag, err := resolveTag(path)
			if err != nil {
				return err
			}
			ch.Tag = tag
		}
		result = append(result, ch)
		return nil
	}

	for i, n := range nodes {
		id := prefix + strconv.Itoa(i+1)

		if n.Feed != nil && len(n.Children) == 0 {
			fmt.Fprintf(iw.w, "%s\t%s%s\t%s\n", id, indent, n.Name, n.Feed.URL)
			if iw.isSelected(id, importAll) {
				if err := emit(n.Feed, groupPath); err != nil {
					return nil, err
				}
			}
		} else if len(n.Children) > 0 {
			fmt.Fprintf(iw.w, "%s\t%s[%s]\t-\n", id, indent, n.Name)
			childPath := append(append([]string{}, groupPath...), n.Name)

			if n.Feed != nil {
				chID := id + ".0"
				fmt.Fprintf(iw.w, "%s\t%s  %s\t%s\n", chID, indent, n.Name, n.Feed.URL)
				if iw.isSelected(chID, importAll) || iw.isSelected(id, false) {
					// A group that is also a feed: its own feed shares the tag
					// its children get (the group's own name), not the parent path.
					if err := emit(n.Feed, childPath); err != nil {
						return nil, err
					}
				}
			}

			childImportAll := importAll || iw.isSelected(id, false)
			feeds, err := iw.walk(n.Children, id+".", indent+"  ", childPath, childImportAll)
			if err != nil {
				return nil, err
			}
			result = append(result, feeds...)
		}
	}

	return result, nil
}

func (iw *importWalker) isSelected(id string, importAll bool) bool {
	if importAll {
		return true
	}
	for _, sel := range iw.selectedIDs {
		if strings.HasPrefix(id+".", sel+".") {
			return true
		}
	}
	return false
}

// applyImportDefaults stamps Recipe / Tag onto every imported feed. recipe and
// tag pointers are nil when the corresponding CLI flag is absent.
func applyImportDefaults(feeds []*Feed, recipe, tag *string) {
	if recipe != nil {
		for _, c := range feeds {
			c.Recipe = *recipe
		}
	}
	if tag != nil {
		for _, c := range feeds {
			c.Tag = *tag
		}
	}
}

// importFailure records a feed the import skips (and reports) rather than
// aborting the batch: its URL could not be resolved to a feed at subscribe
// time, or it resolves to the feed an earlier entry of the file already
// brings in (Duplicate).
// Error is the failure text as a string (not an error) so the HTTP import handler
// can serialize the slice directly to JSON. Tag rides along because the failure
// is only final for the CLI's import-all: the webui review sheet keeps these
// feeds as unchecked editable rows (the probe ran the default recipe's ingest —
// a recipe with an external ingest may be exactly what makes the URL fetchable),
// and rebuilding that row needs the OPML group tag.
type importFailure struct {
	Title string `json:"title"`
	URL   string `json:"url"`
	Tag   string `json:"tag,omitempty"`
	Error string `json:"error"`
	// Duplicate marks an entry skipped because it resolves to the feed an
	// earlier entry of the file brings in, so the admin's review sheet can
	// label it without parsing Error.
	Duplicate bool `json:"duplicate,omitzero"`
}

// resolveImportFeeds runs subscribe-time discovery over the import set: feeds
// whose effective ingest is the built-in #feed are probed concurrently (a
// homepage URL is repointed to its discovered <link rel=alternate> feed),
// external-ingest feeds pass through untouched. It returns the feeds to import
// (with resolved URLs) and the ones it skipped — import is partial-success,
// not all-or-nothing. An entry is skipped when its URL could not be resolved,
// or when it resolves to the same feed URL as an entry earlier in the file (a
// homepage and the feed it advertises, say): the walker can only collapse URLs
// the file spells identically, and the later entry would otherwise fail the
// whole import under D4 as a second claim on one URL. The URL an EXISTING
// feed holds still fails it (commitImportedFeeds).
func resolveImportFeeds(ctx context.Context, feeds []*Feed, recipes map[string]Recipe) (kept []*Feed, failed []importFailure) {
	resolved := make([]string, len(feeds))
	errs := make([]error, len(feeds))

	// errgroup like every other bounded fan-out here, and deliberately NOT
	// WithContext: a URL that fails to resolve is one skipped feed, never a
	// reason to cancel the probes of its siblings.
	var g errgroup.Group
	g.SetLimit(max(1, globals.Workers))
	for i, c := range feeds {
		if !resolvesFeed(recipes, c.Recipe, c.Ingest) {
			resolved[i] = c.URL // external ingest: stored as-is, never probed
			continue
		}
		g.Go(func() error {
			resolved[i], errs[i] = resolveFeedURL(ctx, c.URL)
			return nil
		})
	}
	_ = g.Wait()

	first := map[string]string{} // resolved URL → title of the entry that kept it
	for i, c := range feeds {
		if errs[i] != nil {
			failed = append(failed, importFailure{Title: c.Title, URL: c.URL, Tag: c.Tag, Error: errs[i].Error()})
			continue
		}
		if title, dup := first[resolved[i]]; dup {
			failed = append(failed, importFailure{Title: c.Title, URL: c.URL, Tag: c.Tag, Duplicate: true,
				Error: fmt.Sprintf("duplicate of an entry earlier in this file (%q): both resolve to %s", title, resolved[i])})
			continue
		}
		first[resolved[i]] = c.Title
		c.URL = resolved[i]
		kept = append(kept, c)
	}
	return kept, failed
}

// resolveImportBatch runs the shared post-walk import pipeline: stamps recipe/tag
// defaults, reads the recipes map (read-only), validates the stamped recipe up
// front — a typo'd --recipe must fail before probing every OPML URL over the
// network (resolvesFeed is lenient and would otherwise treat it as #feed) —
// then runs subscribe-time discovery. Shared by ImportCmd and handleImport.
func resolveImportBatch(ctx context.Context, newFeeds []*Feed, recipe, tag *string) ([]*Feed, []importFailure, error) {
	applyImportDefaults(newFeeds, recipe, tag)

	recipes, err := loadRecipes(ctx)
	if err != nil {
		return nil, nil, err
	}
	if recipe != nil {
		if err := validateRecipeRef(recipes, *recipe); err != nil {
			return nil, nil, err
		}
	}
	kept, failed := resolveImportFeeds(ctx, newFeeds, recipes)
	return kept, failed, nil
}

// loadRecipes reads the store's recipes map (a read session) — what every
// caller that must resolve a recipe outside a write scope needs: import (to
// gate #feed discovery per feed) and preview (to render one).
func loadRecipes(ctx context.Context) (map[string]Recipe, error) {
	var recipes map[string]Recipe
	err := withDBCtx(ctx, false, func(ctx context.Context, db *DB) error {
		var err error
		recipes, err = db.Recipes(ctx)
		return err
	})
	return recipes, err
}

// commitImportedFeeds claims each resolved feed's URL (D4: an OPML entry for a
// URL another feed holds fails the whole import, naming that feed), normalizes
// and adds it; the session commits them together. Shared by `drr feed import`
// and the HTTP import handler; call it inside a withDB(true)/withDBCtx(…, true)
// scope.
func commitImportedFeeds(ctx context.Context, db *DB, feeds []*Feed) error {
	refs, err := loadPipeRefs(ctx, db)
	if err != nil {
		return err
	}
	for _, c := range feeds {
		if err := claimURL(ctx, db, c, -1, c.URL); err != nil {
			return fmt.Errorf("feed %q: %w", c.Title, err)
		}
		if err := normalizeFeed(c, refs); err != nil {
			return err
		}
		// An OPML outline carries no ingest or pipe, but the commit is a feed
		// writer like any other (D114).
		if err := refuseNewCommands(ctx, db, feedCLI(true), c.Ingest, c.Pipe); err != nil {
			return err
		}
		warnFeedSanitizeGap(c) // accepted, but said (D115)
		if err := db.AddFeed(ctx, c); err != nil {
			return err
		}
	}
	return nil
}

// reportImportFailures prints the skipped feeds — no feed found at the URL,
// or a duplicate of an earlier entry — each with its reason, to the
// (test-overridable) stdout.
func reportImportFailures(failed []importFailure) {
	if len(failed) == 0 {
		return
	}
	fmt.Fprintf(stdout, "\nSkipped %d feed(s):\n", len(failed))
	for _, f := range failed {
		fmt.Fprintf(stdout, "  %s\t%s\t%s\n", f.Title, f.URL, f.Error)
	}
}

func resolveTag(groupPath []string) (string, error) {
	if len(groupPath) == 0 {
		return "", nil
	}

	parts := make([]string, len(groupPath))
	for i, p := range groupPath {
		n, err := normalizeGroupName(p)
		if err != nil {
			return "", err
		}
		parts[i] = n
	}
	return strings.Join(parts, "/"), nil
}

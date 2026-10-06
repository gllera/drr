package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"

	"drr/ingest"
)

// stdout is the destination for printFormatted. Tests substitute this to
// capture command output without spawning a subprocess.
var stdout io.Writer = os.Stdout

// resolveClient is the ONE client behind every subscribe-time probe (feed
// add/upd -u, import, serve's /api/resolve, the MCP save path). Built on first
// use, so it reads the resolved --workers: an OPML import probes that many URLs
// at once. It replaces a throwaway client per probe, which built a fresh
// transport whose idle connections nothing ever closed — a 200-feed import left
// 200 connection pools holding sockets until their peers hung up (FET14).
var resolveClient = sync.OnceValue(func() *http.Client { return newFetchClient(max(1, globals.Workers)) })

// resolveFeedURL resolves a subscription URL to its canonical feed URL via the
// built-in #feed fetcher's auto-discovery (a homepage URL is repointed to its
// <link rel=alternate> feed; an unresolvable URL returns an error so callers
// hard-fail). A package var so tests stub it offline. Only invoked when the
// feed's effective ingest strategy is the built-in #feed (see resolvesFeed).
var resolveFeedURL = func(ctx context.Context, rawURL string) (string, error) {
	return ingest.Resolve(ctx, resolveClient(), rawURL, globals.MaxFeedSize*(1<<10))
}

// resolvesFeed reports whether subscribe-time discovery applies: only when the
// feed's effective ingest strategy (its own override, falling back to its
// recipe's, then default's) is the built-in #feed. External ingest strategies
// own their own source and are stored as-is.
func resolvesFeed(recipes map[string]Recipe, recipeName, feedIngest string) bool {
	return effectiveRecipe(recipes, recipeName, Recipe{Ingest: feedIngest}).Ingest == ingest.Builtin
}

// resolveFeedProbe validates the recipe reference and — when the URL is new
// or changed (newURL != oldURL) and the effective ingest is #feed — resolves
// the URL via subscribe-time discovery. feedIngest is the feed-level ingest
// override (may be empty). Returns the resolved URL (unchanged if no probe
// ran). Called before any network probe so an unknown recipe surfaces as a
// clear "recipe does not exist" error rather than a resolve failure.
func resolveFeedProbe(ctx context.Context, recipes map[string]Recipe, recipe, feedIngest, oldURL, newURL string) (string, error) {
	if err := validateRecipeRef(recipes, recipe); err != nil {
		return "", err
	}
	if newURL != oldURL && resolvesFeed(recipes, recipe, feedIngest) {
		resolved, err := resolveFeedURL(ctx, newURL)
		if err != nil {
			return "", fmt.Errorf("resolve feed %q: %w", newURL, err)
		}
		return resolved, nil
	}
	return newURL, nil
}

func printFormatted(format string, v any) error {
	var output []byte
	var err error
	switch format {
	case "yaml":
		output, err = yaml.Marshal(v)
	default:
		// "" included: kong fills the default at parse time, but a directly
		// constructed command (tests, in-process callers) carries the zero value
		// and must still print rather than silently emit nothing.
		output, err = jsonEncode(v)
	}
	if err != nil {
		return fmt.Errorf("encoding %s: %w", format, err)
	}
	_, err = fmt.Fprint(stdout, string(output))
	return err
}

func printJSON(v any) error {
	return printFormatted("json", v)
}

// normalizeFeed validates a feed just before it is persisted (the single
// chokepoint for add/upd/apply/edit/import): its recipe reference must exist
// (no dangling refs created via the CLI), its feed-level pipe override must
// pass the same token check as a recipe pipe (#default allowed — it expands
// to the recipe's effective pipe), and its tag must be OPML-safe.
// validateIngest trims a feed/recipe ingest override and rejects a "#"-prefixed
// name that isn't a registered built-in — mirroring validatePipe on the pipe
// axis. Without it a typo like "#feeds" (or an untrimmed " #feed ") is stored
// verbatim and only fails at fetch time, dispatched as `/bin/sh -c '#feeds'`
// (a shell comment → empty stdout → the ingest engine's hard error), breaking
// every feed on that recipe with no signal at the `recipe set`/`feed add` that
// introduced it. A non-"#" value is an external shell command and passes through.
func validateIngest(name string) (string, error) {
	name = strings.TrimSpace(name)
	if strings.HasPrefix(name, "#") && !ingest.IsBuiltin(name) {
		return "", fmt.Errorf("unknown built-in ingest %q (the only built-in is %q; a non-# value is a shell command)", name, ingest.Builtin)
	}
	return name, nil
}

// validateFeedFields runs the DB-independent field validations (expire bounds,
// ingest/pipe tokens, tag) shared by normalizeFeed and resolveFeedViewURL's
// pre-flight, so bad input is rejected BEFORE the subscribe-time network probe
// rather than after a wasted round-trip. Pure check, no mutation. The recipe-ref
// check is separate — it needs the recipes map and already runs inside
// resolveFeedProbe before any network I/O.
func validateFeedFields(expireDays, dedupDays int, ingest string, pipe []string, tag string) error {
	if expireDays < 0 {
		return fmt.Errorf("expire days must be >= 0 (got %d)", expireDays)
	}
	// Sanity ceiling: keeps the cutoff arithmetic (now − days·86400) far from
	// int64 overflow and rejects obviously-typo'd values.
	if expireDays > 36500 {
		return fmt.Errorf("expire days must be <= 36500 (100 years) (got %d)", expireDays)
	}
	// dedup days: 0 inherits the store default, >0 sets the horizon, -1 disables
	// the pool for this feed. -1 is the ONLY valid negative (the disable
	// sentinel); anything lower is a typo.
	if dedupDays < dedupDisabled {
		return fmt.Errorf("dedup days must be >= -1 (-1 disables the pool; got %d)", dedupDays)
	}
	if dedupDays > 36500 {
		return fmt.Errorf("dedup days must be <= 36500 (got %d)", dedupDays)
	}
	if _, err := validateIngest(ingest); err != nil {
		return err
	}
	if err := validatePipe(filterPipe(pipe), true); err != nil {
		return err
	}
	return validateTag(tag)
}

func normalizeFeed(ch *Feed, recipes map[string]Recipe) error {
	if err := validateFeedFields(ch.ExpireDays, ch.DedupDays, ch.Ingest, ch.Pipe, ch.Tag); err != nil {
		return err
	}
	if err := validateRecipeRef(recipes, ch.Recipe); err != nil {
		return err
	}
	// Apply the normalizations the checks above validated.
	ch.Ingest = strings.TrimSpace(ch.Ingest)
	ch.Pipe = filterPipe(ch.Pipe)
	ch.Secrets = filterPipe(ch.Secrets)
	return validateSecretScopes(ch.Secrets)
}

// validateRecipeRef accepts an empty name (⇒ default) or any existing recipe;
// a non-empty unknown name is an eager error listing the available recipes.
func validateRecipeRef(recipes map[string]Recipe, name string) error {
	if name == "" {
		return nil
	}
	if _, ok := recipes[name]; ok {
		return nil
	}
	avail := slices.Sorted(maps.Keys(recipes))
	return fmt.Errorf("recipe %q does not exist (available: %s)", name, strings.Join(avail, ", "))
}

// validateTag rejects tags that OPML import would mutate or refuse, so that
// export → import -a is always identity. It splits on "/" and validates each
// segment through normalizeGroupName (same rules import applies): the segment
// must survive normalization unchanged — no uppercasing, spaces, dashes,
// non-ASCII letters, or empty/numeric-only segments allowed.
func validateTag(tag string) error {
	if tag == "" {
		return nil
	}
	for _, seg := range strings.Split(tag, "/") {
		norm, err := normalizeGroupName(seg)
		if err != nil {
			return fmt.Errorf("tag %q: segment %q: %w", tag, seg, err)
		}
		if norm != seg {
			return fmt.Errorf("tag %q: segment %q is not normalized (OPML import would change it to %q)", tag, seg, norm)
		}
	}
	return nil
}

type AddCmd struct {
	Net netFlags `embed:"" group:"Network flags:"`

	// Plain value fields, unlike UpdCmd's pointers: on a strict CREATE, an
	// absent flag and its zero value mean the same thing, so nil-vs-empty
	// carries no information here.
	Title   string   `short:"t" required:"" help:"Feed title."`
	URL     string   `short:"u" required:"" help:"Feed RSS url."`
	Tag     string   `short:"g" optional:"" help:"Feed tag."`
	Recipe  string   `short:"r" optional:"" help:"Recipe name (must exist). Empty inherits 'default'."`
	Ingest  string   `short:"i" optional:"" help:"Feed-level ingest override: built-in ('#feed') or shell command. Empty inherits the recipe's."`
	Pipe    []string `short:"p" sep:"none" optional:"" help:"Feed-level pipeline step; repeat -p per step. Overrides the recipe's pipe; #default expands to the recipe's effective pipe."`
	Secrets []string `name:"secrets" sep:"none" optional:"" help:"Secret scope granted to this feed's external commands; repeat per scope. Overrides the recipe's grant."`
	Expire  int      `short:"e" name:"expire-days" optional:"" help:"Expire articles after N days (0 = keep forever)."`
	// DedupDays / DedupTitle tune the persistent seen.gz dedup pool per feed.
	DedupDays  int  `name:"dedup-days" optional:"" help:"Dedup horizon in days for this feed (0 = store default, -1 = disable the pool)."`
	DedupTitle bool `name:"dedup-title" optional:"" help:"Also dedup by folded title (catches a re-promotion with a fresh guid but the same headline)."`
}

func (o *AddCmd) Run() error {
	if o.Title == "" {
		return fmt.Errorf("title is required")
	}
	if o.URL == "" {
		return fmt.Errorf("--url is required")
	}
	v := &feedView{ // nil ID ⇒ create
		Title:      o.Title,
		URL:        o.URL,
		Tag:        o.Tag,
		Recipe:     o.Recipe,
		Ingest:     o.Ingest,
		Pipe:       o.Pipe,
		Secrets:    o.Secrets,
		ExpireDays: o.Expire,
		DedupDays:  o.DedupDays,
		DedupTitle: o.DedupTitle,
	}
	// The upsert every writing surface shares: offline field checks, then the
	// subscribe-time probe with NO lock, then the write under .locked.
	_, err := saveFeedTwoPhase(context.Background(), true, func(*DB) (*feedView, error) { return v, nil })
	return err
}

// feedView is the canonical JSON/YAML shape for feed records. Used
// by `feed ls`, `feed show`, `feed apply`, and `feed edit`. ID is a pointer
// so `apply` can distinguish "absent => create" from "id 0 => update". One
// feed = one URL: the URL is a flat field; the last fetch error (if any)
// rides alongside it as a read-only `error` for visibility.
type feedView struct {
	ID     *int     `json:"id,omitempty" yaml:"id,omitempty"`
	Title  string   `json:"title"        yaml:"title"`
	URL    string   `json:"url"          yaml:"url"`
	Error  string   `json:"error,omitempty" yaml:"error,omitempty"`
	Tag    string   `json:"tag,omitempty" yaml:"tag,omitempty"`
	Recipe string   `json:"recipe,omitempty" yaml:"recipe,omitempty"`
	Ingest string   `json:"ingest,omitempty" yaml:"ingest,omitempty"`
	Pipe   []string `json:"pipe,omitempty" yaml:"pipe,omitempty"`
	// Secrets is the feed-level secret-scope grant override (srr.yaml scopes
	// whose vars reach the feed's external commands); empty inherits the recipe's.
	Secrets    []string `json:"secrets,omitempty" yaml:"secrets,omitempty"`
	NoTitle    bool     `json:"no_title,omitempty" yaml:"no_title,omitempty"`
	ExpireDays int      `json:"expire_days,omitempty" yaml:"expire_days,omitempty"`
	// DedupDays / DedupTitle are the per-feed seen.gz pool overrides (0 inherits
	// the store default; -1 disables; DedupTitle adds the folded-title axis).
	DedupDays  int  `json:"dedup_days,omitempty" yaml:"dedup_days,omitempty"`
	DedupTitle bool `json:"dedup_title,omitempty" yaml:"dedup_title,omitempty"`
	// Expired is read-only (server-owned, like Error): reported by ls/show/
	// edit, never applied back by writeFeedView.
	Expired int `json:"expired,omitempty" yaml:"expired,omitempty"`
	// ContentBytes/AssetBytes are read-only like Expired: the cumulative
	// uncompressed JSONL bytes the feed's articles added to data/ packs, and
	// the live store footprint of its self-hosted assets/ objects.
	ContentBytes int64 `json:"content_bytes,omitempty" yaml:"content_bytes,omitempty"`
	AssetBytes   int64 `json:"asset_bytes,omitempty" yaml:"asset_bytes,omitempty"`
}

// viewOf builds an output feedView for a stored Feed.
func viewOf(ch *Feed) *feedView {
	id := ch.id
	return &feedView{
		ID:           &id,
		Title:        ch.Title,
		URL:          ch.URL,
		Error:        ch.FetchError,
		Tag:          ch.Tag,
		Recipe:       ch.Recipe,
		Ingest:       ch.Ingest,
		Pipe:         ch.Pipe,
		Secrets:      ch.Secrets,
		NoTitle:      ch.NoTitle,
		ExpireDays:   ch.ExpireDays,
		DedupDays:    ch.DedupDays,
		DedupTitle:   ch.DedupTitle,
		Expired:      ch.Expired,
		ContentBytes: ch.ContentBytes,
		AssetBytes:   ch.AssetBytes,
	}
}

type UpdCmd struct {
	Net netFlags `embed:"" group:"Network flags:"`

	ID      int      `arg:""                help:"Feed id to update."`
	Title   *string  `short:"t" optional:"" help:"Feed title (empty rejected)."`
	URL     *string  `short:"u" optional:"" help:"Feed RSS url. Changing it resets the feed's fetch state (etag/watermark/dedup)."`
	Tag     *string  `short:"g" optional:"" help:"Feed tag. Empty (\"\") to clear."`
	Recipe  *string  `short:"r" optional:"" help:"Recipe name (must exist). Empty (\"\") to clear (⇒ default)."`
	Ingest  *string  `short:"i" optional:"" help:"Feed-level ingest override. Empty (\"\") to clear (⇒ recipe's)."`
	Pipe    []string `short:"p" sep:"none" optional:"" help:"Feed-level pipeline step; repeat -p per step (#default expands to the recipe's effective pipe). A single -p \"\" clears (⇒ recipe's)."`
	Secrets []string `name:"secrets" sep:"none" optional:"" help:"Secret scope granted to this feed's external commands; repeat per scope. Overrides the recipe's grant. A single --secrets \"\" clears (⇒ recipe's)."`
	Expire  *int     `short:"e" name:"expire-days" optional:"" help:"Expire articles after N days (0 = keep forever)."`
	// DedupDays / DedupTitle tune the persistent seen.gz dedup pool per feed.
	DedupDays  *int  `name:"dedup-days" optional:"" help:"Dedup horizon in days for this feed (0 = store default, -1 = disable the pool)."`
	DedupTitle *bool `name:"dedup-title" optional:"" help:"Also dedup by folded title (catches a re-promotion with a fresh guid but the same headline)."`
}

func (o *UpdCmd) Run() error {
	// The flags mean exactly what drr_update_feed's pointers mean (nil = keep),
	// so the CLI rides the same merge-on-absent build. A repeatable flag is nil
	// when absent; a lone -p "" / --secrets "" is present and filters to nil =
	// cleared (normalizeFeed's filterPipe).
	in := updateFeedIn{
		ID:         o.ID,
		Title:      o.Title,
		URL:        o.URL,
		Tag:        o.Tag,
		Recipe:     o.Recipe,
		Ingest:     o.Ingest,
		ExpireDays: o.Expire,
		DedupDays:  o.DedupDays,
		DedupTitle: o.DedupTitle,
	}
	if o.Pipe != nil {
		in.Pipe = &o.Pipe
	}
	if o.Secrets != nil {
		in.Secrets = &o.Secrets
	}
	if in == (updateFeedIn{ID: o.ID}) {
		return fmt.Errorf("nothing to update")
	}
	// Offline pre-checks, before any store read or network probe. titleErr is
	// upd's whole title rule, shared with drr_update_feed.
	if err := in.titleErr(); err != nil {
		return err
	}
	if o.URL != nil && !validFeedURL(*o.URL) {
		return fmt.Errorf("invalid url %q", *o.URL)
	}
	// resolveFeedProbe (inside the two-phase save) probes for discovery only
	// when the URL actually changes and the effective ingest is #feed.
	_, err := saveFeedTwoPhase(context.Background(), false, updateFeedBuild(in))
	return err
}

// setFeedURL points the feed at url, preserving the per-feed fetch
// state (ETag/Watermark/BoundaryGUIDs/LastModified/FetchError) when the URL is
// unchanged and resetting it when the URL changes — a new source shares no
// dedup/cache history with the old one.
func setFeedURL(ch *Feed, url string) {
	if ch.URL == url {
		return
	}
	ch.URL = url
	feedFetchState{}.applyTo(ch)
}

type RmCmd struct {
	ID     []int `arg:"" help:"Feed ids to remove."`
	DryRun bool  `short:"n" name:"dry-run" help:"Report what removing these feeds would do (articles, delta-chain membership, referencing syndication slots) and exit without changing anything."`
}

func (o *RmCmd) Run() error {
	// The dry run opens the store READ-ONLY: a preview must not even take the
	// write lock, so it is safe to run against a store a fetch loop is using.
	if o.DryRun {
		return withDB(false, func(ctx context.Context, db *DB) error {
			for _, id := range o.ID {
				if err := o.report(ctx, db, id); err != nil {
					return err
				}
			}
			fmt.Fprintln(stdout, "(dry run — nothing was removed)")
			return nil
		})
	}
	return withDB(true, func(ctx context.Context, db *DB) error {
		for _, id := range o.ID {
			ch, err := db.FeedByID(id)
			if err != nil {
				return err
			}
			// A feed with committed articles is the irreversible case: its idx
			// entries stay in the immutable packs as orphans forever, and its
			// dedup/fetch state is purged. Require an explicit --force so a
			// mistyped id cannot do that in one keystroke.
			if live := ch.LiveArt(); live > 0 && !globals.Force {
				return fmt.Errorf("feed %d (%q) has %d stored article(s); removal is irreversible (its idx entries stay in the immutable packs). Re-run with --force, or preview with --dry-run", id, ch.Title, live)
			}
			if err := db.RemoveFeed(ctx, id); err != nil {
				return err
			}
		}
		return db.Commit(ctx)
	})
}

// report prints what removing one feed would do. Read-only.
func (o *RmCmd) report(ctx context.Context, db *DB, id int) error {
	ch, err := db.FeedByID(id)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "feed %d: %q\n", id, ch.Title)
	fmt.Fprintf(stdout, "  url: %s\n", ch.URL)
	fmt.Fprintf(stdout, "  live articles: %d (all-time %d, expired %d) — their idx entries stay in the immutable packs as orphans\n",
		ch.LiveArt(), ch.TotalArt, ch.Expired)

	// Delta-chain membership decides whether removal must first consolidate the
	// live chain (RemoveFeed's id-reuse guard) — the expensive, surprising half.
	if db.core.numDeltas() > 0 {
		chain, err := db.loadDeltaChain(ctx)
		if err != nil {
			return fmt.Errorf("reading the delta chain: %w", err)
		}
		n := 0
		for i := range chain.Arts {
			if chain.Arts[i].FeedID == id {
				n++
			}
		}
		if n > 0 {
			fmt.Fprintf(stdout, "  delta chain: %d article(s) — removal would consolidate the %d live segment(s) first\n", n, db.core.numDeltas())
		} else {
			fmt.Fprintf(stdout, "  delta chain: not present (no consolidation needed)\n")
		}
	}
	var slots []string
	for _, of := range db.core.Out {
		if slices.Contains(of.Feeds, id) {
			slots = append(slots, of.Name)
		} else if ch.Tag != "" && slices.Contains(of.Tags, ch.Tag) {
			slots = append(slots, of.Name+" (via tag "+ch.Tag+")")
		}
	}
	if len(slots) > 0 {
		fmt.Fprintf(stdout, "  syndication slots that reference it: %s\n", strings.Join(slots, ", "))
	}
	return nil
}

type LsCmd struct {
	Tag *string `short:"g" optional:"" help:"Filter by tag."`
	formatFlag
}

func (o *LsCmd) Run() error {
	return withDB(false, func(_ context.Context, db *DB) error {
		out := make([]*feedView, 0, len(db.Feeds()))
		for _, ch := range db.Feeds() {
			if o.Tag != nil && ch.Tag != *o.Tag {
				continue
			}
			out = append(out, viewOf(ch))
		}
		slices.SortFunc(out, func(a, b *feedView) int {
			return cmp.Compare(strings.ToLower(a.Title), strings.ToLower(b.Title))
		})
		return printFormatted(o.Format, out)
	})
}

type ShowCmd struct {
	ID int `arg:"" help:"Feed id."`
	formatFlag
}

func (o *ShowCmd) Run() error {
	return withDB(false, func(_ context.Context, db *DB) error {
		ch, err := db.FeedByID(o.ID)
		if err != nil {
			return err
		}
		return printFormatted(o.Format, viewOf(ch))
	})
}

type ApplyCmd struct {
	File string `short:"f" type:"path" help:"Read JSON from PATH instead of stdin."`

	in io.Reader // test seam; defaults to os.Stdin
}

// readInput reads a command's document input: the test seam if one is set, else
// the named file, else stdin ("" and "-" both mean stdin). The one place the
// stdin-or-file convention the `--file` commands share is spelled — including
// the scope-sensitive Close, which is the part a fourth copy gets subtly wrong.
func readInput(seam io.Reader, path string) ([]byte, error) {
	return readInputCapped(seam, path, 0)
}

// readInputCapped is readInput refusing more than maxBytes of input (0 = no
// cap): it reads one byte past the cap, so an over-cap input is an error
// rather than a silent truncation.
func readInputCapped(seam io.Reader, path string, maxBytes int64) ([]byte, error) {
	src := seam
	if src == nil {
		if path == "" || path == "-" {
			src = os.Stdin
		} else {
			f, err := os.Open(path)
			if err != nil {
				return nil, fmt.Errorf("open %s: %w", path, err)
			}
			defer f.Close()
			src = f
		}
	}
	if maxBytes > 0 {
		src = io.LimitReader(src, maxBytes+1)
	}
	data, err := io.ReadAll(src)
	if err != nil {
		return nil, fmt.Errorf("read input: %w", err)
	}
	if maxBytes > 0 && int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("payload exceeds %d bytes", maxBytes)
	}
	return data, nil
}

func (o *ApplyCmd) Run() error {
	data, err := readInput(o.in, o.File)
	if err != nil {
		return err
	}

	views, err := parseApplyInput(data)
	if err != nil {
		return err
	}

	return withDB(true, func(ctx context.Context, db *DB) error {
		return applyViews(ctx, db, views)
	})
}

// applyViews validates the whole batch, then applies it. Commit only runs
// if every entry validates and applies cleanly — a late failure abandons
// the closure with the in-memory mutations unpersisted, so the on-disk
// db.gz stays at the pre-apply state.
func applyViews(ctx context.Context, db *DB, views []*feedView) error {
	type pending struct {
		view *feedView
		ch   *Feed // existing feed for update; nil for create
	}
	ops := make([]pending, 0, len(views))
	for i, v := range views {
		if v == nil {
			return fmt.Errorf("feed #%d: null entry", i)
		}
		if v.Title == "" {
			return fmt.Errorf("feed #%d: title required", i)
		}
		if v.URL == "" {
			return fmt.Errorf("feed #%d: url required", i)
		}
		if !validFeedURL(v.URL) {
			return fmt.Errorf("feed #%d: invalid url %q", i, v.URL)
		}
		if v.ID == nil {
			ops = append(ops, pending{view: v})
			continue
		}
		ch, err := db.FeedByID(*v.ID)
		if err != nil {
			return err
		}
		ops = append(ops, pending{view: v, ch: ch})
	}

	for _, op := range ops {
		target := op.ch
		if target == nil {
			target = &Feed{}
		}
		writeFeedView(target, op.view)
		if err := normalizeFeed(target, db.core.Recipes); err != nil {
			return fmt.Errorf("feed %q: %w", op.view.Title, err)
		}
		if op.ch == nil {
			if err := db.AddFeed(target); err != nil {
				return err
			}
		}
	}
	return db.Commit(ctx)
}

// writeFeedView applies a feedView onto ch. The URL goes through
// setFeedURL so per-feed fetch state is preserved when the URL is
// unchanged (an update keeping the same source) and reset when it changes.
func writeFeedView(ch *Feed, v *feedView) {
	ch.Title = v.Title
	setFeedURL(ch, v.URL)
	ch.Tag = v.Tag
	ch.Recipe = v.Recipe
	ch.Ingest = v.Ingest
	ch.Pipe = v.Pipe
	ch.Secrets = v.Secrets
	ch.NoTitle = v.NoTitle
	ch.ExpireDays = v.ExpireDays
	ch.DedupDays = v.DedupDays
	ch.DedupTitle = v.DedupTitle
}

// parseApplyInput accepts either a single feedView or an array.
// Auto-detect on the first non-whitespace byte.
func parseApplyInput(data []byte) ([]*feedView, error) {
	trim := bytes.TrimLeft(data, " \t\r\n")
	if len(trim) == 0 {
		return nil, fmt.Errorf("input must be a feed object or array of feed objects")
	}
	if trim[0] == '[' {
		var views []*feedView
		if err := json.Unmarshal(data, &views); err != nil {
			return nil, fmt.Errorf("decode array: %w", err)
		}
		return views, nil
	}
	if trim[0] == '{' {
		var view feedView
		if err := json.Unmarshal(data, &view); err != nil {
			return nil, fmt.Errorf("decode object: %w", err)
		}
		return []*feedView{&view}, nil
	}
	return nil, fmt.Errorf("input must be a feed object or array of feed objects")
}

type EditCmd struct {
	ID int `arg:"" help:"Feed id to edit."`
}

func (o *EditCmd) Run() error {
	editor := resolveEditor()
	if editor == "" {
		return fmt.Errorf("no editor found ($VISUAL, $EDITOR, vi)")
	}

	// 1. Load + serialize to a tempfile.
	view, err := loadFeedView(o.ID)
	if err != nil {
		return err
	}
	original, err := json.MarshalIndent(view, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal feed: %w", err)
	}

	tmp, err := os.CreateTemp("", fmt.Sprintf("drr-feed-%d-*.json", o.ID))
	if err != nil {
		return fmt.Errorf("create tempfile: %w", err)
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(original); err != nil {
		tmp.Close()
		os.Remove(tmpPath)
		return fmt.Errorf("write tempfile: %w", err)
	}
	tmp.Close()

	// 2. Spawn editor.
	// Not CommandContext, and not for want of a context: this is an interactive
	// foreground editor holding the user's terminal. The tty already delivers
	// SIGINT to the whole foreground process group, so Ctrl-C reaches the editor
	// directly; binding it to a context would add a second path that can kill it
	// mid-edit — losing the buffer and leaving the terminal in raw mode — to
	// solve a cancellation problem the shell has already solved.
	// G204 likewise: `editor` is $VISUAL/$EDITOR or the "vi" fallback, i.e. the
	// operator's own environment choosing which program to run on their own
	// terminal. Refusing it would break the command.
	//nolint:noctx,gosec // interactive editor; the tty owns its lifetime, $EDITOR is the operator's
	cmd := exec.Command(editor, tmpPath)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("editor exited with status %v (tempfile: %s): %w", cmd.ProcessState, tmpPath, err)
	}

	// 3. Re-read and check for changes.
	edited, err := os.ReadFile(tmpPath)
	if err != nil {
		return fmt.Errorf("read edited file %s: %w", tmpPath, err)
	}
	if bytes.Equal(edited, original) {
		os.Remove(tmpPath)
		return nil
	}

	// 4. Parse + validate id.
	var newView feedView
	if err := json.Unmarshal(edited, &newView); err != nil {
		return fmt.Errorf("invalid JSON in %s: %w", tmpPath, err)
	}
	if newView.ID == nil || *newView.ID != o.ID {
		got := -1
		if newView.ID != nil {
			got = *newView.ID
		}
		return fmt.Errorf("edited document changed id from %d to %d; refusing to apply (tempfile: %s)", o.ID, got, tmpPath)
	}

	// 5. Apply.
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		return applyViews(ctx, db, []*feedView{&newView})
	}); err != nil {
		return fmt.Errorf("%w (tempfile: %s)", err, tmpPath)
	}
	os.Remove(tmpPath)
	return nil
}

// loadFeedView reads the DB unlocked (read-only) and returns the
// feedView for ID. The DB lock for the apply step is acquired separately
// in EditCmd.Run.
func loadFeedView(id int) (*feedView, error) {
	var view *feedView
	err := withDB(false, func(_ context.Context, db *DB) error {
		ch, err := db.FeedByID(id)
		if err != nil {
			return err
		}
		view = viewOf(ch)
		return nil
	})
	return view, err
}

// resolveEditor returns the first non-empty of $VISUAL, $EDITOR, then "vi"
// if available on PATH.
func resolveEditor() string {
	for _, env := range []string{"VISUAL", "EDITOR"} {
		if v := os.Getenv(env); v != "" {
			return v
		}
	}
	if _, err := exec.LookPath("vi"); err == nil {
		return "vi"
	}
	return ""
}

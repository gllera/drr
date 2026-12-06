package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json/v2"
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

	"drr/engine"
	"drr/ingest"
	"drr/internal/jsonx"
)

// stdout is the destination for printFormatted. Tests substitute this to
// capture command output without spawning a subprocess.
var stdout io.Writer = os.Stdout

// stderr carries a command's note beside its stdout document, such as
// `drr category ls`'s relevance line, so a script that reads the document
// reads it whole. Tests substitute it as they do stdout.
var stderr io.Writer = os.Stderr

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
		return "", fmt.Errorf("unknown built-in ingest %q (the built-ins are %q and %q; a non-# value is a shell command)", name, ingest.Builtin, ingest.Digest)
	}
	return name, nil
}

// maxCheckMinutes is the ceiling of a feed's check_minutes: one day (D135).
const maxCheckMinutes = 1440

// validateFeedFields runs the DB-independent field validations (expire, dedup and
// check-minutes bounds, ingest/pipe tokens, tag) shared by normalizeFeed and saveFeedTwoPhase's
// pre-flight, so bad input is rejected BEFORE the subscribe-time network probe
// rather than after a wasted round-trip. Pure check, no mutation. The recipe-ref
// check is separate — it needs the recipes map and already runs inside
// resolveFeedProbe before any network I/O.
func validateFeedFields(expireDays, dedupDays, checkMinutes int, ingest string, pipe []string, tag string) error {
	if expireDays < 0 {
		return fmt.Errorf("expire days must be >= 0 (got %d)", expireDays)
	}
	// Sanity ceiling: keeps the cutoff arithmetic (now − days·86400) far from
	// int64 overflow and rejects obviously-typo'd values.
	if expireDays > maxExpireDays {
		return fmt.Errorf("expire days must be <= %d (100 years) (got %d)", maxExpireDays, expireDays)
	}
	// dedup days: 0 inherits the store default, >0 sets the horizon, -1 disables
	// the pool for this feed. -1 is the ONLY valid negative (the disable
	// sentinel); anything lower is a typo.
	if dedupDays < dedupDisabled {
		return fmt.Errorf("dedup days must be >= -1 (-1 disables the pool; got %d)", dedupDays)
	}
	if dedupDays > maxDedupDays {
		return fmt.Errorf("dedup days must be <= %d (got %d)", maxDedupDays, dedupDays)
	}
	// check minutes (D135): 0 = drr decides; the ceiling is one day.
	if checkMinutes < 0 {
		return fmt.Errorf("check minutes must be >= 0 (got %d)", checkMinutes)
	}
	if checkMinutes > maxCheckMinutes {
		return fmt.Errorf("check minutes must be <= %d (24 h) (got %d)", maxCheckMinutes, checkMinutes)
	}
	if _, err := validateIngest(ingest); err != nil {
		return err
	}
	if err := validatePipe(filterPipe(pipe), true); err != nil {
		return err
	}
	return validateTag(tag)
}

// feedCLI names the CLI command that writes a feed's ingest or pipe: `feed add`
// for a new feed, `feed upd` for a stored one (refuseNewCommands's message).
func feedCLI(create bool) string {
	if create {
		return "drr feed add"
	}
	return "drr feed upd"
}

func normalizeFeed(ch *Feed, refs pipeRefs) error {
	if err := validateFeedFields(ch.ExpireDays, ch.DedupDays, ch.CheckMinutes, ch.Ingest, ch.Pipe, ch.Tag); err != nil {
		return err
	}
	if err := validateRecipeRef(refs.recipes, ch.Recipe); err != nil {
		return err
	}
	if err := validateTransformRefs(filterPipe(ch.Pipe), refs.transforms); err != nil {
		return err
	}
	// Apply the normalizations the checks above validated, before the digest
	// check, which reads the effective ingest: a padded " #digest" is #digest
	// (D159).
	ch.Ingest = strings.TrimSpace(ch.Ingest)
	ch.Pipe = filterPipe(ch.Pipe)
	ch.Secrets = filterPipe(ch.Secrets)
	if err := stripOnePerFeed(ch, refs.recipes); err != nil {
		return err
	}
	if err := validateDigestFeed(ch, refs); err != nil {
		return err
	}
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
// export → import -a is always identity. Each "/"-separated part must be
// non-empty, not all digits, and made only of a–z, 0–9 and _: exactly the
// parts normalizeGroupName leaves unchanged.
func validateTag(tag string) error {
	if tag == "" {
		return nil
	}
	// D218 B5: its own messages. normalizeGroupName's are written for
	// an OPML import ("use -g to override tag") and mean nothing in the editor.
	for seg := range strings.SplitSeq(tag, "/") {
		switch {
		case seg == "":
			return fmt.Errorf("tag %q: a part between slashes is empty", tag)
		case strings.Trim(seg, "0123456789") == "":
			return fmt.Errorf("tag %q: part %q is all digits: add a letter or an _", tag, seg)
		}
		for _, r := range seg {
			if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' {
				return fmt.Errorf("tag %q: part %q may hold only a–z, 0–9 and _", tag, seg)
			}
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
	Ingest  string   `short:"i" optional:"" help:"Feed-level ingest override: built-in ('#feed', '#digest') or shell command. Empty inherits the recipe's."`
	Pipe    []string `short:"p" sep:"none" optional:"" help:"Feed-level pipeline step; repeat -p per step. Overrides the recipe's pipe; #default expands to the recipe's effective pipe."`
	Secrets []string `name:"secrets" sep:"none" optional:"" help:"Secret scope granted to this feed's external commands; repeat per scope. Overrides the recipe's grant."`
	Expire  int      `short:"e" name:"expire-days" optional:"" help:"Expire articles after N days (0 = keep forever)."`
	// DedupDays / DedupTitle tune the persistent seen (dedup) pool per feed.
	DedupDays    int  `name:"dedup-days" optional:"" help:"Dedup horizon in days for this feed (0 = store default, -1 = disable the pool)."`
	DedupTitle   bool `name:"dedup-title" optional:"" help:"Also dedup by folded title (catches a re-promotion with a fresh guid but the same headline)."`
	CheckMinutes int  `name:"check-minutes" optional:"" help:"Check this feed at most every N minutes in any --interval loop (0 = drr decides; max 1440). A one-shot drr fetch, Fetch now and Fetch all ignore it."`
	Summarize    bool `name:"summarize" optional:"" help:"Write an AI summary of each new article of this feed (takes effect only on a process with an AI key, ai-key-file)."`
}

func (o *AddCmd) Run() error {
	if strings.TrimSpace(o.Title) == "" { // D218 B6
		return fmt.Errorf("title is required")
	}
	if o.URL == "" {
		return fmt.Errorf("--url is required")
	}
	v := &feedView{ // nil ID ⇒ create
		Title:        o.Title,
		URL:          o.URL,
		Tag:          o.Tag,
		Recipe:       o.Recipe,
		Ingest:       o.Ingest,
		Pipe:         o.Pipe,
		Secrets:      o.Secrets,
		ExpireDays:   o.Expire,
		DedupDays:    o.DedupDays,
		DedupTitle:   o.DedupTitle,
		CheckMinutes: o.CheckMinutes,
		Summarize:    o.Summarize,
	}
	// The upsert every writing surface shares: offline field checks, then the
	// subscribe-time probe with no store scope open, then the write scope.
	_, err := saveFeedTwoPhase(context.Background(), true, nil, func(context.Context, *DB, *Feed) (*feedView, error) {
		c := *v // a fresh copy per call: saveFeedTwoPhase builds twice
		return &c, nil
	})
	return err
}

// feedConfig is a feed's writable configuration as the CLI, the admin API and
// MCP carry it: engine.FeedConfig, whose tagged declaration is the one
// declaration of the set (D107), so engine.FeedConfig(c) converts it to the
// engine's half of a feeds row and back. It is the export document's per-feed
// member as it stands; its member order is the export document's, which keeps
// successive backups diffable.
//
// feedView embeds its two parts with its read-only `error` between them, so a
// field added to the set reaches feedView too, and feedView.config's literal
// stops the build if a third part appears (TestFeedShapesKeepTheirMemberOrder
// pins both orders).
type feedConfig engine.FeedConfig

// config is f's writable configuration. Its slices are f's own: valuesOf
// clones them for SaveFeed's diff.
func (f *Feed) config() feedConfig {
	return feedConfig{
		Title: f.Title, URL: f.URL, Tag: f.Tag, Recipe: f.Recipe, Ingest: f.Ingest,
		Pipe: f.Pipe, Secrets: f.Secrets, NoTitle: f.NoTitle, ExpireDays: f.ExpireDays,
		DedupDays: f.DedupDays, DedupTitle: f.DedupTitle, CheckMinutes: f.CheckMinutes,
		Summarize: f.Summarize,
	}
}

// setConfig copies c onto f as it stands, the URL included, with no reset of
// the fetch state: it fills a feed read from its row (rowToFeed). An edit goes
// through writeConfig.
func (f *Feed) setConfig(c feedConfig) {
	f.Title, f.URL, f.Tag, f.Recipe, f.Ingest = c.Title, c.URL, c.Tag, c.Recipe, c.Ingest
	f.Pipe, f.Secrets, f.NoTitle, f.ExpireDays = c.Pipe, c.Secrets, c.NoTitle, c.ExpireDays
	f.DedupDays, f.DedupTitle, f.CheckMinutes = c.DedupDays, c.DedupTitle, c.CheckMinutes
	f.Summarize = c.Summarize
}

// writeConfig applies an edit's configuration onto ch. The URL goes through
// setFeedURL, so the feed's fetch state is kept when the URL is unchanged (an
// update keeping the same source) and zeroed when it changes (D92); the rest
// is copied as it stands.
func writeConfig(ch *Feed, c feedConfig) {
	setFeedURL(ch, c.URL)
	ch.setConfig(c)
}

// feedView is the canonical JSON/YAML shape for feed records. Used
// by `feed ls`, `feed show`, `feed apply`, and `feed edit`. ID is a pointer
// so `apply` can distinguish "absent => create" from "id 0 => update". One
// feed = one URL: the URL is a flat field. The writable members come from
// feedConfig's two embedded parts, which are all a save applies (config, then
// writeConfig); the last fetch error (if any) sits between them, right after
// the source it is about, as a read-only `error` for visibility.
type feedView struct {
	ID                 *int `json:"id,omitzero" yaml:"id,omitempty"`
	engine.FeedSource  `yaml:",inline"`
	Error              string `json:"error,omitempty" yaml:"error,omitempty"`
	engine.FeedOptions `yaml:",inline"`
	// ContentBytes/AssetBytes are read-only (server-owned, like Error):
	// reported by ls/show/edit, never applied back (only config() is).
	// They are the stored size of the feed's articles and of the self-hosted
	// assets/ files it owns.
	ContentBytes int64 `json:"content_bytes,omitzero" yaml:"content_bytes,omitempty"`
	AssetBytes   int64 `json:"asset_bytes,omitzero" yaml:"asset_bytes,omitempty"`
}

// config is v's writable configuration. The literal is positional so a part
// added to feedConfig and not embedded here stops the build.
func (v *feedView) config() feedConfig {
	return feedConfig{v.FeedSource, v.FeedOptions}
}

// viewOf builds an output feedView for a stored Feed.
func viewOf(ch *Feed) *feedView {
	id, c := ch.id, ch.config()
	return &feedView{
		ID:           &id,
		FeedSource:   c.FeedSource,
		Error:        ch.FetchError,
		FeedOptions:  c.FeedOptions,
		ContentBytes: ch.ContentBytes,
		AssetBytes:   ch.AssetBytes,
	}
}

type UpdCmd struct {
	Net netFlags `embed:"" group:"Network flags:"`

	ID      int      `arg:""                help:"Feed id to update."`
	Title   *string  `short:"t" optional:"" help:"Feed title (empty rejected)."`
	URL     *string  `short:"u" optional:"" help:"Feed RSS url. Changing it resets the feed's fetch state (etag/watermark) and keeps its dedup memory."`
	Tag     *string  `short:"g" optional:"" help:"Feed tag. Empty (\"\") to clear."`
	Recipe  *string  `short:"r" optional:"" help:"Recipe name (must exist). Empty (\"\") to clear (⇒ default)."`
	Ingest  *string  `short:"i" optional:"" help:"Feed-level ingest override. Empty (\"\") to clear (⇒ recipe's)."`
	Pipe    []string `short:"p" sep:"none" optional:"" help:"Feed-level pipeline step; repeat -p per step (#default expands to the recipe's effective pipe). A single -p \"\" clears (⇒ recipe's)."`
	Secrets []string `name:"secrets" sep:"none" optional:"" help:"Secret scope granted to this feed's external commands; repeat per scope. Overrides the recipe's grant. A single --secrets \"\" clears (⇒ recipe's)."`
	Expire  *int     `short:"e" name:"expire-days" optional:"" help:"Expire articles after N days (0 = keep forever)."`
	// DedupDays / DedupTitle tune the persistent seen (dedup) pool per feed.
	DedupDays    *int  `name:"dedup-days" optional:"" help:"Dedup horizon in days for this feed (0 = store default, -1 = disable the pool)."`
	DedupTitle   *bool `name:"dedup-title" optional:"" help:"Also dedup by folded title (catches a re-promotion with a fresh guid but the same headline)."`
	CheckMinutes *int  `name:"check-minutes" optional:"" help:"Check this feed at most every N minutes in any --interval loop (0 = drr decides; max 1440). A one-shot drr fetch, Fetch now and Fetch all ignore it."`
	Summarize    *bool `name:"summarize" negatable:"" optional:"" help:"Write an AI summary of each new article of this feed; --no-summarize stops it."`
}

func (o *UpdCmd) Run() error {
	// The flags mean exactly what drr_update_feed's pointers mean (nil = keep),
	// so the CLI rides the same merge-on-absent build. A repeatable flag is nil
	// when absent; a lone -p "" / --secrets "" is present and filters to nil =
	// cleared (normalizeFeed's filterPipe).
	in := updateFeedIn{
		ID:           o.ID,
		Title:        o.Title,
		URL:          o.URL,
		Tag:          o.Tag,
		Recipe:       o.Recipe,
		Ingest:       o.Ingest,
		ExpireDays:   o.Expire,
		DedupDays:    o.DedupDays,
		DedupTitle:   o.DedupTitle,
		CheckMinutes: o.CheckMinutes,
		Summarize:    o.Summarize,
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
	_, err := saveFeedTwoPhase(context.Background(), false, &in.ID, updateFeedBuild(in))
	return err
}

// claimURL points ch at url after the one D4 check every user write path
// shares (upsertView, for saveFeed and applyViews; commitImportedFeeds;
// applyConfigDoc), before any field is written: a URL another feed holds in
// this session's transaction now is refused with a validation error naming
// that feed — 400 from the API, exit 1 from the CLI, never os.ErrExist's 409.
// self is ch's id when ch is a stored feed (its own URL is never "another
// feed's"), -1 for a new one not yet added.
func claimURL(ctx context.Context, db *DB, ch *Feed, self int, url string) error {
	owner, taken, err := db.Tx().FeedIDByURL(ctx, url)
	if err != nil {
		return err
	}
	if taken && owner != self {
		return fmt.Errorf("a feed with this URL already exists (id %d)", owner)
	}
	setFeedURL(ch, url)
	return nil
}

// setFeedURL points the feed at url, preserving the per-feed fetch
// state (Feed.FetchState: the validators, the watermark and the health) when
// the URL is unchanged and zeroing it when the URL changes: the validators and
// the health belong to the URL. The dedup memory does not: the feed's seen rows,
// window and pool, stay when DB.SaveFeed writes the new URL (D92, decision
// C; SaveFeed says why).
func setFeedURL(ch *Feed, url string) {
	if ch.URL == url {
		return
	}
	ch.URL = url
	ch.FetchState = engine.FetchState{}
}

type RmCmd struct {
	ID     []int `arg:"" help:"Feed ids to remove."`
	DryRun bool  `short:"n" name:"dry-run" help:"Report what removing these feeds would do (their article and ★ Saved counts) and exit without changing anything."`
	Force  bool  `help:"Remove a feed that still has articles. They are deleted with it, ★ Saved ones included, and cannot be recovered."`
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
	// Every id is checked before any is removed, so a guard refusal removes
	// nothing (a busy store mid-way does not, which is why each removed id is
	// reported); removeFeed runs its own budgeted sessions (D77) and checks its
	// feed again in its first one, so the guard is exact against a fetch that
	// commits in between.
	if err := withDB(false, func(ctx context.Context, db *DB) error {
		for _, id := range o.ID {
			ch, err := db.FeedByID(ctx, id)
			if err != nil {
				return err
			}
			if err := o.guard(ch); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	for _, id := range o.ID {
		res, err := removeFeed(context.Background(), id, o.guard)
		if err != nil {
			// The sessions that committed before the error stand (D77): say
			// so, since the next `feed rm` finishes the feed.
			if res.Articles > 0 {
				fmt.Fprintf(stdout, "removed feed %d: %d articles, %d saved (interrupted; run again to finish)\n", id, res.Articles, res.Saved)
			}
			return err
		}
		fmt.Fprintf(stdout, "removed feed %d: %d articles, %d saved\n", id, res.Articles, res.Saved)
	}
	return nil
}

// guard refuses to remove a feed with stored articles without --force: that
// is the irreversible case, its articles go with it, ★ Saved ones included
// (D8), and the flag means a mistyped id cannot remove it in one keystroke.
func (o *RmCmd) guard(ch *Feed) error {
	if ch.Total > 0 && !o.Force {
		return fmt.Errorf("feed %d (%q) has %d stored article(s), %d of them ★ Saved; removing it deletes them and cannot be undone. Re-run with --force, or preview with --dry-run",
			ch.id, ch.Title, ch.Total, ch.Saved)
	}
	return nil
}

// report prints what removing one feed would do. Read-only.
func (o *RmCmd) report(ctx context.Context, db *DB, id int) error {
	ch, err := db.FeedByID(ctx, id)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "feed %d: %q\n", id, ch.Title)
	fmt.Fprintf(stdout, "  url: %s\n", ch.URL)
	fmt.Fprintf(stdout, "  articles: %d\n", ch.Total)
	fmt.Fprintf(stdout, "  saved: %d\n", ch.Saved)
	return nil
}

type LsCmd struct {
	Tag *string `short:"g" optional:"" help:"Filter by tag."`
	formatFlag
}

func (o *LsCmd) Run() error {
	return withDB(false, func(ctx context.Context, db *DB) error {
		feeds, err := db.Feeds(ctx)
		if err != nil {
			return err
		}
		out := make([]*feedView, 0, len(feeds))
		for _, ch := range feeds {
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
	return withDB(false, func(ctx context.Context, db *DB) error {
		ch, err := db.FeedByID(ctx, o.ID)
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
	data, err := io.ReadAll(src)
	if err != nil {
		return nil, fmt.Errorf("read input: %w", err)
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

// applyViews validates the whole batch, then applies it. The session commits
// only if every entry validates and applies cleanly — a late failure returns
// its error, which rolls the write session back, so the store stays at the
// pre-apply state. An id named twice is one feed object, so the later entry
// replaces the earlier one in full, as a full-replace apply means.
func applyViews(ctx context.Context, db *DB, views []*feedView) error {
	type pending struct {
		view *feedView
		ch   *Feed // existing feed for update; nil for create
	}
	ops := make([]pending, 0, len(views))
	loaded := map[int]*Feed{}
	for i, v := range views {
		if v == nil {
			return fmt.Errorf("feed #%d: null entry", i)
		}
		if strings.TrimSpace(v.Title) == "" { // D218 B6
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
		ch, ok := loaded[*v.ID]
		if !ok {
			var err error
			if ch, err = db.FeedByID(ctx, *v.ID); err != nil {
				return err
			}
			loaded[*v.ID] = ch
		}
		ops = append(ops, pending{view: v, ch: ch})
	}

	for _, op := range ops {
		if _, err := upsertView(ctx, db, op.ch, op.view); err != nil {
			return fmt.Errorf("feed %q: %w", op.view.Title, err)
		}
	}
	return nil
}

// upsertView writes v onto the stored feed ch, or onto a new feed when ch is
// nil, inside db's write scope: claimURL, the writable fields, normalizeFeed,
// then storeFeed.
func upsertView(ctx context.Context, db *DB, ch *Feed, v *feedView) (*Feed, error) {
	var base *Feed // nil for a new feed
	self := -1
	if ch == nil {
		ch = &Feed{}
	} else {
		self, base = ch.id, ch.clone()
	}
	if err := claimURL(ctx, db, ch, self, v.URL); err != nil {
		return nil, err
	}
	writeConfig(ch, v.config())
	refs, err := loadPipeRefs(ctx, db)
	if err != nil {
		return nil, err
	}
	if err := normalizeFeed(ch, refs); err != nil {
		return nil, err
	}
	if err := storeFeed(ctx, db, feedCLI(base == nil), base, ch); err != nil {
		return nil, err
	}
	return ch, nil
}

// storeFeed is the tail every feed writer shares (upsertView,
// commitImportedFeeds, applyConfigDoc), in its one order: the command check
// and the secret-scope check naming cli, the latter on the feed's URL (D114,
// D200, D202), then the
// sanitizer-gap warning, after every check the write makes so a refused write
// says nothing (D115), then AddFeed for a new feed (base nil) or SaveFeed of
// the fields ch changed from base. The caller has normalized ch.
func storeFeed(ctx context.Context, db *DB, cli string, base, ch *Feed) error {
	if err := refuseNewCommands(ctx, db, cli, ch.Ingest, ch.Pipe); err != nil {
		return err
	}
	if err := refuseFeedGrants(ctx, db, cli, ch.Recipe, Recipe{Ingest: ch.Ingest, Pipe: ch.Pipe, Secrets: ch.Secrets}, ch.URL); err != nil {
		return err
	}
	warnFeedSanitizeGap(ch) // accepted, but said (D115)
	if base == nil {
		return db.AddFeed(ctx, ch)
	}
	return db.SaveFeed(ctx, base, ch)
}

// parseApplyInput accepts either a single feedView or an array.
// Auto-detect on the first non-whitespace byte.
func parseApplyInput(data []byte) ([]*feedView, error) {
	trim := bytes.TrimLeft(data, " \t\r\n")
	if len(trim) == 0 {
		return nil, fmt.Errorf("input must be a feed object or array of feed objects")
	}
	// v2's Unmarshal, as decodeJSON's (D95): a member named twice and invalid
	// UTF-8 are refused, and names match their fields exactly.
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
	original, err := jsonx.MarshalIndent(view, "", "  ")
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

	// 4. Parse + validate id. Strictly, as feed apply parses (D95).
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
	err := withDB(false, func(ctx context.Context, db *DB) error {
		ch, err := db.FeedByID(ctx, id)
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

package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"slices"
	"sync"

	"drr/engine"
	"drr/ingest"
	"drr/mod"

	"golang.org/x/sync/errgroup"
)

// pipeDefault is the token expanded inline to the next pipe down the fallback
// chain at the position where it appears in a Pipe slice: in a recipe's pipe
// it means the default recipe's pipe, in a feed's pipe the feed's effective
// recipe pipe.
const pipeDefault = "#default"

// resolveSecrets composes the effective secret-scope grant with the ingest
// axis's precedence rule: the first non-empty list wins (feed > recipe >
// default). All empty resolves to nil — NO secrets, the fail-closed default
// that makes SEC5's containment hold for unconfigured feeds.
func resolveSecrets(lists ...[]string) []string {
	for _, l := range lists {
		if len(l) > 0 {
			return l
		}
	}
	return nil
}

// grantSecrets resolves the effective secret-scope grant for a recipe (+ an
// optional feed-level-style override), warns once on scopes drr.yaml does not
// define, and stamps the grant onto ctx for mod.SubprocessEnv. Used by the
// preview/resolve paths, which simulate a feed carrying the overrides;
// Feed.Fetch resolves the same grant through effectiveRecipe (it wants the
// feed in its warn line).
func grantSecrets(ctx context.Context, recipes map[string]Recipe, recipeName string, override []string) context.Context {
	scopes := effectiveRecipe(recipes, recipeName, Recipe{Secrets: override}).Secrets
	if missing := mod.MissingScopes(scopes); len(missing) > 0 {
		slog.Warn("granted secret scopes drr.yaml does not define", "scopes", missing)
	}
	return mod.WithSecretScopes(ctx, scopes)
}

// resolvePipe composes the effective pipeline by expanding "#default"
// tokens in override to base (the next pipe down the fallback chain). An
// empty override (nil or []) inherits base; a non-empty override replaces it.
// Chained once per level — resolvePipe(resolvePipe(def, recipe), feed) — so a
// feed pipe's #default expands to its recipe's effective pipe.
func resolvePipe(base, override []string) []string {
	if len(override) == 0 {
		return base
	}
	out := make([]string, 0, len(override)+len(base))
	for _, m := range override {
		if m == pipeDefault {
			out = append(out, base...)
		} else {
			out = append(out, m)
		}
	}
	return out
}

// effectiveRecipe resolves the full three-axis {ingest, pipe, secrets} that a
// feed carrying `override` on top of recipe `recipeName` would run: each
// override axis wins over the recipe when set, each recipe axis falls back to
// `default` independently, and #default in the override's pipe expands to the
// recipe's effective pipe. Every surface that performs or simulates a fetch —
// Feed.Fetch, preview, /api/resolve, subscribe-time discovery — resolves
// through this one function, so adding an axis (as SEC5's secrets was) lands
// on all of them at once and a preview can never drift from a real fetch.
func effectiveRecipe(recipes map[string]Recipe, recipeName string, override Recipe) Recipe {
	r := recipeFor(recipes, recipeName)
	def := recipeFor(recipes, defaultRecipeName)
	return Recipe{
		Ingest:  ingest.Select(override.Ingest, r.Ingest, def.Ingest),
		Pipe:    resolvePipe(resolvePipe(def.Pipe, r.Pipe), override.Pipe),
		Secrets: resolveSecrets(override.Secrets, r.Secrets, def.Secrets),
	}
}

// effective is effectiveRecipe for the feed itself: its own ingest, pipe and
// secrets over its recipe's.
func (c *Feed) effective(recipes map[string]Recipe) Recipe {
	return effectiveRecipe(recipes, c.Recipe, Recipe{Ingest: c.Ingest, Pipe: c.Pipe, Secrets: c.Secrets})
}

type Feed struct {
	id    int
	Title string
	URL   string
	// FetchState is the per-feed fetch state a cycle produces (the engine's
	// type documents each field): exactly the set Fetch mutates and the feed's
	// write session persists in the feeds row. The worker's guard record
	// captures it before the network I/O (fetchedFeed.priorState), the session
	// compares it with == and adopts it whole, and setFeedURL's reset zeroes
	// it (D107). The feed's window, the GUID hashes of its most recent
	// non-empty response, is not in it: it is the window bit of its seen rows
	// (D92, the seen.go header), which a fetch reads from the cycle's pool and
	// its write session sets from seenWindow, and which the guard compares
	// beside this state by its fingerprint (fetchedFeed.priorWindow), because
	// two fetches in one second can leave this state equal.
	engine.FetchState
	Tag string
	// Recipe is the name of the {ingest, pipe} recipe this feed uses. Empty
	// resolves to the "default" recipe (recipeFor). A dangling name is tolerated
	// at read time (⇒ default) but the CLI refuses to create one.
	Recipe string
	// Ingest is the feed-level ingest override: built-in ("#feed") or shell
	// command. Set it wins over the recipe's ingest (and the default's); empty
	// inherits the recipe (ingest.Select).
	Ingest string
	// Pipe is the feed-level pipeline override. Empty inherits the feed's
	// effective recipe pipe; non-empty replaces it, with "#default" expanding
	// inline to that recipe pipe (resolvePipe, chained per level). Same
	// pre-recipes key-revival note as Ingest.
	Pipe []string
	// Secrets is the feed-level secret-scope grant override: the drr.yaml
	// secret scopes whose vars reach this feed's external ingest/pipe commands.
	// Set it wins over the recipe's grant; empty inherits it (resolveSecrets).
	// Backend-only, like recipe/ingest/pipe.
	Secrets []string
	// NoTitle marks a feed whose article titles duplicate the content lead
	// (microblog sources like Telegram, where the title is the first line of the
	// body). The reader hides the heading for these; the home list still uses the
	// title as its row label. Set out-of-band via `feed apply`/`edit` — the
	// external-ingest protocol emits articles, not feed config.
	NoTitle bool
	// ExpireDays is the per-feed retention window in days: each fetch cycle
	// expires this feed's articles fetched more than ExpireDays·24h ago (spec
	// §3.5). 0 = keep forever (the default).
	ExpireDays int
	// DedupDays is the per-feed seen-pool horizon in days: how long the pool
	// remembers this feed's item GUIDs (and folded titles, when DedupTitle) after
	// they leave the feed window, suppressing re-promotion duplicates. 0 inherits
	// the store default (settings dd, else defaultDedupDays); >0 overrides
	// it; -1 disables the pool for this feed (window-only dedup, D92). Resolved
	// by (*Feed).dedupDays. Backend-only, like recipe/ingest/pipe.
	DedupDays int
	// DedupTitle opts this feed into the title dedup axis: the pool also
	// remembers each item's folded-title hash, catching a re-promotion that mints
	// a fresh GUID for the same headline. Off by default (titles are far less
	// unique than GUIDs) and gated by !NoTitle. Backend-only.
	DedupTitle bool
	// CheckMinutes is the least gap in minutes between the fetch loop's checks
	// of this feed (D135); 0 = drr decides. A fetch a person asks for
	// ignores it. Backend-only.
	CheckMinutes int
	// Summarize asks for an AI summary of each new article of this feed
	// (D156). Backend-only.
	Summarize bool
	// CreatedAt is the unix second the feed was inserted (D48; 0 = unknown,
	// the value of every feed the srr import brought, spec §6). Engine-owned and read-only, like the counters
	// below; exposed nowhere in step 2.
	CreatedAt int64
	// Total is the feed's stored article count, Unread how many of them are
	// unread, Saved how many are in ★ Saved — engine-owned, loaded with the
	// feed and never written back from here (spec §3.4 rule (c)).
	Total  int
	Unread int
	Saved  int
	// ContentBytes is the uncompressed size of the feed's stored articles and
	// AssetBytes the size of the self-hosted assets/ files it is charged for
	// (spec §3.4 cb/ab). Engine-owned: loaded with the feed for display, and
	// charged by the feed's write session that commits the referencing
	// articles (D75) — never by the fan-out, so bytes uploaded for a discarded
	// record charge nobody.
	ContentBytes int64
	AssetBytes   int64
	newItems     []*Item
	// seenStamps is the per-run scratch of pool stamps this feed collected in its
	// first pass — the GUID hash of every current-window item, plus each item's
	// folded-title hash when the title axis is on; empty when the pool is off.
	// Assigned only at fetchURL's successful tail (past the stale/empty guards)
	// and stamped into the pool by the feed's write session (StampSeen).
	// Lowercase, like newItems: per-run scratch.
	seenStamps []uint32
	// seenWindow is the per-run scratch of the feed's next window (D92): the
	// GUID hash of every first occurrence in the response, in response order,
	// pool on or off, never a title hash. Assigned only at fetchURL's
	// successful tail, like seenStamps, so a 304, empty, stale or failed fetch
	// leaves it empty and the feed keeps its last window; the feed's write
	// session flags it (SetSeenWindow).
	seenWindow []uint32
	// seenWindowSame reports that seenWindow is exactly the window the
	// cycle's snapshot held for the feed (D92), so its session skips
	// SetSeenWindow. seenWindow stays set: the fetch completed and recorded
	// its window.
	seenWindowSame bool
	// ownKeys is the per-run scratch of the assets/ keys this feed's own upload
	// step produced (uploaded, or claimed through the run memo or an existing
	// object): sorted and unique, set only when every upload succeeded. The
	// feed's write session stats them (D3): one that vanished before its
	// COMMIT discards the record, so no article ever references a missing own
	// file.
	// Keys that only appear in feed-supplied content are counted, never gated.
	ownKeys []string
	// ownSources is the per-run scratch of the cache files this feed's own
	// upload step consumed: cachePath of every marker rewritten to a key,
	// sorted and unique, set only when every upload succeeded, like ownKeys. A
	// kept, committed record hands them over as consumed, removed at its
	// cycle's end (D90); a discarded or failed record hands them over as kept,
	// so they stay for its retry.
	ownSources []string
	// cut is the per-run verdict that the cycle's cancellation cut this
	// fetch (Feed.Fetch's cancellation branch, D102): it records nothing,
	// its worker runs no session and counts it cancelled (spec §3.3).
	cut bool
	// digestDone is the per-run carrier of a #digest feed's edition
	// (D159): set by fetchDigest when it returns one, read by the
	// feed's write session, which moves the checkpoint, closes the batch and
	// clears the attempts in the edition's COMMIT.
	digestDone *digestDone
	// trace is this fetch's capture (D176), nil unless `drr serve`
	// records: procTraces set, not a preview, an ingest with outside inputs.
	trace *fetchCapture
}

// clone copies f with its writable slices (Pipe, Secrets) deep-copied and its
// id kept: the base a caller reads before an edit and hands to DB.SaveFeed
// with the edited feed. The per-run scratch is shared, which no base reads.
func (f *Feed) clone() *Feed {
	c := *f
	c.Pipe = slices.Clone(f.Pipe)
	c.Secrets = slices.Clone(f.Secrets)
	return &c
}

func (c *Feed) LogValue() slog.Value {
	return slog.GroupValue(
		slog.Int("id", c.id),
		slog.String("title", c.Title),
	)
}

// Item is the in-memory representation of an article during fetch; its
// feed's write session stores it as an ArticleData (articleData).
type Item struct {
	Feed      *Feed
	Title     string
	Content   string
	Link      string
	Published int64
	Lang      string
	// Summary is the article's summary card, sanitized, or empty: set by the
	// feed's worker when the feed summarizes (summaryRun.summarize,
	// D156), stored as the member's "s".
	Summary string
	// notes are all the item's processing notes, which a preview returns
	// (renderPreview sets them, drr_preview_feed reads them); drr.db stores none.
	notes []mod.Note
	// guid is the item's dedup GUID hash (mod.RawItem.GUID), set by the
	// fetch: with the feed's id it names the article in the process's
	// summary cache (summaryKey, D157). Zero on an item no fetch
	// made (a preview's).
	guid uint32
	// queueSummary marks an item of a batch-mode ticked feed to be queued for
	// a summary in its feed's session (D158).
	queueSummary bool
	// dedupKey is the item's #ai dedup key (mod.RawItem.DedupKey,
	// D184), nil without one: its feed's write session stores it
	// with the article (recordDedup).
	dedupKey *int64
	// tier is the item's stored relevance tier (mod.RawItem.Tier,
	// D189), nil: unscored; prepareFeed carries it onto prep.
	tier *int
	// markers are the "#"-upload markers its producers wrote
	// (mod.RawItem.Markers, D201): the only ones uploadAssets
	// honours.
	markers mod.Markers
	// digestWindow is a #digest edition's window ids (D167), set by
	// its feed's write session from the feed's digestDone (markEdition),
	// stored as the member's "dw"; nil on every other item.
	digestWindow []int64
	// prep is the article's encoded and compressed member, built by its
	// feed's worker (prepareFeed) before the feed's write session (spec §3.3
	// step 1, D75), which appends it.
	prep *engine.Prepared
	// watch is the article's watch-rule verdicts against the cycle's
	// snapshot rules (D77), reached by its feed's worker before the stamp is
	// picked; every prepare carries them onto prep.
	watch []engine.WatchMatch
}

// articleData is the one Item→ArticleData mapping: the record an article is
// stored as, stamped with its batch's fetched_at.
func (it *Item) articleData(fetchedAt int64) engine.ArticleData {
	return engine.ArticleData{
		FeedID:       it.Feed.id,
		FetchedAt:    fetchedAt,
		Published:    it.Published,
		Title:        it.Title,
		Link:         it.Link,
		Content:      it.Content,
		Lang:         it.Lang,
		Summary:      it.Summary,
		DigestWindow: it.digestWindow,
	}
}

// dedupDays resolves this feed's effective seen-pool horizon from its own
// DedupDays and the store default (settings dd, passed in): a positive day
// count when the pool is active, or dedupDisabled (a non-positive sentinel) when
// the feed opts out. Only the per-feed value may disable (-1); a store default
// <= 0 is treated as unset and falls through to defaultDedupDays (there is no
// store-wide off switch — per-feed -1 is that lever).
func (c *Feed) dedupDays(store int) int {
	return engine.EffectiveDedupDays(c.DedupDays, store)
}

// fetchRun bundles the run-scoped dependencies shared by every feed in a
// single fetch: built once in FetchCmd.fetch and concurrent-safe, so one
// *fetchRun is shared across all workers. The genuinely per-worker value (the
// pooled read buffer) stays a separate call parameter.
type fetchRun struct {
	client *http.Client
	// assets is the content-addressed uploader for files a fetcher self-hosts
	// into cacheDir; fetchURL's end-of-pipeline step calls UploadCacheRef on it.
	assets *assetFetcher
	// cacheDir is the single download/working dir shared by every feed this
	// run, built once in FetchCmd.fetch (always non-empty). Any fetcher (built-in
	// or external) may stash files here and self-host them, owning the layout
	// inside.
	cacheDir  string
	fetchedAt int64
	// maxAssetSize is the self-hosted-object size cap in bytes (--max-asset-size),
	// passed to each ingest Request so an external fetcher enforces it at download.
	// Set from assets.maxBytes (already converted from KB) to avoid a redundant
	// KB→bytes step.
	maxAssetSize int
	// recipes is the store's recipes map, read-only during a fetch run;
	// each feed resolves its recipe (and the default) from it.
	recipes map[string]Recipe
	// seen is the persistent dedup pool, window bits included (D92), read-only
	// during the concurrent fan-out (the cycle-start snapshot). May be nil
	// (pool never loaded) — seenPool's methods are nil-safe. Each feed's
	// stamps and window ride its record (Feed.seenStamps, Feed.seenWindow) to
	// its write session, which writes them (StampSeen, SetSeenWindow); the pool
	// itself is never written.
	seen *seenPool
	// dedupDays is the store-default horizon (settings dd), threaded onto
	// the run so each feed's fetchURL can resolve its effective horizon (and the
	// disabled gate) during the lock-free fan-out, before the pool is written.
	dedupDays int
	// ai is the process's AI engine and the transforms the snapshot read,
	// nil when the process runs no #ai step (D140); concurrent-safe.
	ai *aiRun
	// summary is the cycle's summarizer (D156), which the fan-out's
	// worker runs on the new items of a feed with Summarize ticked, after
	// its fetch; nil summarizes nothing. Concurrent-safe.
	summary *summaryRun
	// preview is a preview's run (D159): its #digest ingest makes one
	// live call over the current window and writes nothing, in any process.
	preview bool
	// record is set only by `drr serve`'s scheduled cycles: with a sink
	// installed they capture each fetch (D176).
	record bool
	// holds is set only by `drr serve`'s scheduled cycles: the budget under
	// which fetchURL holds an item back (D186, fetch_hold.go).
	holds *holdBudget
}

func (c *Feed) Fetch(ctx context.Context, run *fetchRun, buf []byte) {
	c.newItems = c.newItems[:0]
	c.cut = false
	c.digestDone = nil
	c.trace = nil
	// Expose the run's shared asset cache dir to pipeline mods (e.g. #selfhost)
	// via context, so a built-in can download media into it and emit upload
	// markers. drr preview never sets it, so #selfhost no-ops there.
	ctx = mod.WithCacheDir(ctx, run.cacheDir)
	// The feed a step's WARN names (D172).
	ctx = mod.WithLogFeed(ctx, c)
	eff := c.effective(run.recipes)
	pipe := eff.Pipe
	if procTraces != nil && run.record && !run.preview && capturable(eff.Ingest) {
		c.trace = newFetchCapture(c, eff, run)
		ctx = mod.WithRecorder(ctx, c.trace)
		ctx = mod.WithHTTPClient(ctx, tracedClient(mod.SafeClient(), c.trace))
	}
	// Stamp the resolved secret-scope grant onto the fetch ctx: only these
	// scopes' vars reach this feed's external ingest/pipe commands
	// (mod.SubprocessEnv). A scope drr.yaml does not define is warn-only —
	// recipes live in the (possibly shared) store while secrets are per-box
	// config, so another box's grant must not fail this one's fetch; the scope
	// simply contributes nothing (fail-closed).
	if missing := mod.MissingScopes(eff.Secrets); len(missing) > 0 {
		slog.Warn("feed grants secret scopes drr.yaml does not define", "feed", c, "scopes", missing)
	}
	ctx = mod.WithSecretScopes(ctx, eff.Secrets)
	// Compile the resolved pipeline once per fetch, before the item loop
	// (D125). A bad token (unknown built-in, stray #default, malformed
	// params) is a config error that would fail identically for every item;
	// surface it loudly here instead of letting fetchURL skip every item one
	// by one.
	compiled, err := mod.Compile(pipe)
	if err != nil {
		err = fmt.Errorf("invalid pipeline %v: %w", pipe, err)
		slog.Error("feed pipeline invalid; skipping fetch", "feed", c, "err", err)
		c.fail(err.Error())
		return
	}
	// The #ai steps' transforms resolve where the pipe does (the AI-transforms design §5.1,
	// D140): one the store no longer holds, or holds but cannot parse,
	// is a configuration error like a bad token, before any request. run.ai
	// is nil only in a process with no usable engine, whose snapshot never
	// hands the fan-out an #ai feed (skipAIFeeds): such a feed fails here
	// rather than be stored without its cards. An engine that stops during
	// the cycle keeps the posts already under way unchanged (D140).
	if names := mod.AITransforms(pipe); len(names) > 0 {
		if err := run.ai.unknownTransform(names); err != nil {
			slog.Error("feed pipeline invalid; skipping fetch", "feed", c, "err", err)
			c.fail(err.Error())
			return
		}
		var rw mod.Rewriter = run.ai.forFeed(c)
		if c.trace != nil {
			rw = recordingRewriter{feedRewriter: run.ai.forFeed(c), cap: c.trace}
		}
		ctx = mod.WithRewriter(ctx, rw)
	}
	items, err := c.fetchURL(ctx, run, buf, compiled, eff.Ingest)
	if err != nil {
		if ctx.Err() != nil {
			// The cycle's cancellation (a shutdown past its grace, a reader's
			// fetch card closed, drr_fetch aborted) cut this fetch mid-flight: not
			// a feed fault, and a cut fetch records nothing (spec §3.3, D102).
			// Marked cut, it runs no session, so neither this error nor anything
			// the fetch got this far reaches the store, and the next cycle
			// fetches the feed again.
			c.cut = true
			slog.Debug("feed fetch cut by the cycle's cancellation", "feed", c, "url", c.URL)
			return
		}
		prevErr, prevStreak := c.FetchError, c.FailStreak
		c.fail(err.Error())
		logFeedFailure(c, prevErr, prevStreak, err)
		return
	}
	c.FetchError = ""
	c.LastOK = run.fetchedAt
	c.FailStreak = 0
	c.newItems = append(c.newItems, items...)
}

// logFeedFailure logs a failed poll at ERROR only when its streak starts,
// crosses the alert threshold (--notify-after) or its message changes from the
// previous poll's; the repeats of an unchanged outage log at debug (D106).
// The outage itself stays visible in the feed's error and streak.
func logFeedFailure(c *Feed, prevErr string, prevStreak int, err error) {
	level := slog.LevelDebug
	if prevStreak == 0 || c.FetchError != prevErr ||
		(c.FailStreak == max(globals.NotifyAfter, 1) && prevStreak < c.FailStreak) {
		level = slog.LevelError
	}
	slog.Log(context.Background(), level, "feed fetch failed", "feed", c, "url", c.URL, "streak", c.FailStreak, "err", err)
}

// fail records one failed fetch: its message, and one more in the streak the
// backoff and the health grade read.
func (c *Feed) fail(msg string) {
	c.FetchError = msg
	c.FailStreak++
}

// fetchURL routes the feed's single URL through the selected FetchFunc so
// the dedup / watermark / pipeline path stays uniform across the built-in
// (#feed) and external ingest strategies. ingestName is resolved once by
// Feed.Fetch before this is called.
func (c *Feed) fetchURL(ctx context.Context, run *fetchRun, buf []byte, pipe *mod.Pipeline, ingestName string) ([]*Item, error) {
	slog.Debug("downloading feed", "url", c.URL, "feed", c)

	// Reset the per-fetch stamp and window scratch up front, so every early
	// return below (ingest error, 304, empty/all-nil, stale) leaves them empty:
	// the session stamps nothing and the feed keeps its last window. They are
	// populated only at the successful tail, past the stale/empty guards.
	c.seenStamps = nil
	c.seenWindow = nil
	c.seenWindowSame = false
	c.ownKeys = nil
	c.ownSources = nil

	// Every fetcher gets the run's shared cache dir as its working directory
	// (Request.AssetDir, always non-empty here — created in FetchCmd.fetch) and
	// may self-host files it leaves there: the post-pipeline upload step below
	// scans each item for the "#"-markers its producers wrote
	// (mod.RawItem.Markers, D201) naming a real file in the dir and
	// uploads them. Built-in or external, the fetcher owns the layout inside.
	//
	// A #digest feed is drr's own ingest (D159): fetchDigest makes
	// its edition, and the item it returns takes the path every item does.
	var result ingest.Result
	var err error
	switch ingestName {
	case ingest.Digest:
		result, err = c.fetchDigest(ctx, run)
	default:
		client := run.client
		if c.trace != nil {
			client = tracedClient(client, c.trace)
		}
		result, err = ingest.Fetch(ctx, ingestName, client, buf, ingest.Request{
			URL:          c.URL,
			ETag:         c.ETag,
			LastModified: c.LastModified,
			// len, not cap — the rule readBody states and the other caller
			// (cmd_preview) already follows. Identical today (the pool hands out a
			// buffer whose len is its cap), but MaxSize is what an EXTERNAL ingest
			// strategy is told the limit is, and a re-sliced buffer would tell it a
			// different number than the reader enforces.
			MaxSize:      len(buf) - 1,
			MaxAssetSize: run.maxAssetSize,
			AssetDir:     run.cacheDir,
		})
		if err != nil {
			err = fmt.Errorf("ingest %q: %w", ingestName, err)
		}
	}
	if err != nil {
		return nil, err
	}

	// Auto-discovery repoint: the #feed fetcher found a feed URL embedded in an
	// HTML page and fetched from that URL instead. Persist the repoint so the
	// next fetch goes directly to the feed without rediscovering. We do NOT call
	// setFeedURL here — that would reset etag/watermark/vitals. This is the same
	// logical feed, just with the canonical URL now known, so its session keeps
	// every seen row too, the window included, as any URL change does (D92,
	// DB.SaveFeed). The URL is taken before the 304, empty and stale returns
	// below, which leave the window as it is.
	if result.ResolvedURL != "" && result.ResolvedURL != c.URL {
		slog.Info("feed URL repointed via auto-discovery", "feed", c, "old_url", c.URL, "new_url", result.ResolvedURL)
		c.URL = result.ResolvedURL
	}

	if c.trace != nil {
		c.trace.setLang(result.Lang)
	}

	if result.NotModified {
		return nil, nil
	}

	// A 200 OK with zero items (e.g. transient empty feed) advances
	// the HTTP cache headers but leaves Watermark and the window untouched
	// (no seenWindow: the session keeps the last one, D92), so prior items
	// still dedup when the feed recovers.
	if len(result.Items) == 0 {
		c.ETag = result.ETag
		c.LastModified = result.LastModified
		return nil, nil
	}

	// With the pool off, back-dated items below Watermark are not recovered
	// (single-cursor limitation); with it on, they are within the horizon
	// (backdated, below). Watermark-second or dateless items that disappear
	// from the feed and reappear are re-ingested as duplicates when the pool
	// no longer holds them (snapshot semantics over carry-over). The
	// stale-response guard below removes the common flap — a stale cache copy
	// predating every watermark item — but a response that keeps one
	// watermark sibling while dropping another still re-ingests the dropped
	// one.
	priorWatermark := c.Watermark

	maxPub := priorWatermark
	// boundary holds the response's first occurrences, for the within-response
	// duplicate skip alone. Sized to the response: it ends up with at most one
	// entry per item, and the count is known before the pass.
	boundary := make(map[uint32]struct{}, len(result.Items))

	// Stale-response detection inputs, gathered over first occurrences of
	// every GUID (seen or not — a response containing the watermark item at
	// its original pub proves it is fresh enough).
	var maxSeen int64
	var hasDateless bool

	// Persistent-dedup gate for this feed: a positive effective horizon means
	// the seen pool is active (the store default rides run.dedupDays so this
	// resolves during the lock-free fan-out); the title axis additionally needs
	// DedupTitle and a titled feed.
	horizon := c.dedupDays(run.dedupDays)
	poolOn := horizon > 0
	dtOn := poolOn && c.DedupTitle && !c.NoTitle
	// backdated is the earliest pub a new item below Watermark may carry and
	// still be a candidate (D185): a site that publishes a post
	// dated before its newest one. Pool off, none may (math.MaxInt64): the
	// window is the feed's only memory, and it holds the last response alone.
	// Pool on, an item no row remembers (GUID, or folded title on the title
	// axis) is new when its pub is within the horizon (fetchedAt − horizon
	// days), on a UTC day after the day of the feed's oldest row, and before
	// the pub of an item of this response that a row does remember
	// (newestSeen, applied after the pass).
	//
	// The oldest-row bound proves the item was never stored under this GUID
	// (or folded title): a stored item has a row from the fetch that stored
	// it, dated that session's day, no earlier than the day of the pub it was
	// stored with (pubs are clamped to fetchedAt below), and re-dated by
	// every later stamp; while the row lives the item is seen. A live feed's
	// row goes only by the age pass, the pool-disabled purge or the flood cap
	// (engine.Tx.EvictSeen, EvictSeenCap), and each leaves the feed's
	// remaining rows at the deleted rows' days or later (the age pass and the
	// cap delete the oldest unflagged rows, and all three raise the window
	// rows to the newest day they deleted, the engine's evictUnflagged). So a
	// stored item whose row went, served again under its GUID with the pub
	// it was stored with, is dated on the oldest remaining row's day or
	// before, and stays skipped. That covers the flood cap, which deletes
	// rows within the horizon, a horizon lowered and raised again, and a pool
	// switched off and on, for evictions since the raise was deployed. An
	// item whose pub moved since it was stored (re-dated, or dated in the
	// future then, so stored at its fetch time) is a re-promotion once its
	// row is gone, as one re-dated above Watermark always was. A feed with no
	// row has had no window, so nothing below a Watermark to recover either.
	//
	// The rows prove nothing about a post the site now serves under another
	// GUID: a site that changes its GUIDs (link-derived ones change with the
	// link) serves its whole window as new. With the title axis off, the
	// newestSeen bound keeps such a response to what main stored: it holds no
	// item a row remembers, so nothing below Watermark is admitted, and the
	// posts at or above it are stored again as before. With it on, a post
	// whose folded title a row remembers is seen, so an older post whose
	// title changed too, or that has none, may be admitted. It does not cover one post whose GUID alone
	// changed (a link-derived GUID after a slug edit) served beside a
	// remembered newer post: that post is admitted and stored a second time,
	// within the horizon and after the oldest row's day, unless the title axis
	// (dedup_title) remembers its folded title. Its cost: a back-dated post in
	// a response with no remembered item dated after it stays lost, as before.
	//
	// Every fetch re-dates the rows of every item it serves, so the oldest
	// row is the last day an item was served before it left the response: a
	// feed whose items never leave it (a full archive, a podcast) keeps every
	// row at the last fetch's day and admits no back-dated post on any day.
	backdated := int64(math.MaxInt64)
	var newestSeen int64
	if poolOn {
		if d, ok := run.seen.oldestDay(c.id); ok {
			backdated = max(run.fetchedAt-int64(horizon)*86400, (int64(d)+1)*86400)
		}
	}
	// The record's window and stamps, built as the pass meets each first
	// occurrence and handed to the feed only at the successful tail: guids is
	// every first-occurrence GUID (the next window, seenWindow, for every
	// feed), stamps the same GUIDs and, title axis on, their folded titles'
	// hashes (seenStamps, pool on only).
	guids := make([]uint32, 0, len(result.Items))
	var stamps []uint32
	if poolOn {
		stamps = make([]uint32, 0, len(result.Items))
	}
	// sameWindow stays true while every first occurrence is in the
	// snapshot's window (D92); with the count equal at the tail, the response
	// is that window exactly and its session skips the write.
	sameWindow := true

	// First pass: cheap dedup/watermark classification over the whole
	// response, no pipeline work yet; the stale-response guard below must see
	// the complete fetch before any item is committed to ingestion.
	type candidate struct {
		item *mod.RawItem
		pub  int64
		// gi is the item's index in guids, and si and ns where its stamps
		// sit in stamps (ns 0 with the pool off): a held item's are taken
		// out at the tail (D186).
		gi, si, ns int
	}
	candidates := make([]candidate, 0, len(result.Items))
	for _, i := range result.Items {
		// Skip subsequent occurrences of the same GUID first so a within-fetch
		// duplicate cannot pollute the window or maxPub with a stale pub.
		if _, dup := boundary[i.GUID]; dup {
			continue
		}
		boundary[i.GUID] = struct{}{}
		// Every current-window item (ingested or already-seen), not only new
		// ones: the whole response is the next window (D92: no cap), and a
		// long-lived window item's clock stays fresh in the pool until it
		// disappears.
		guids = append(guids, i.GUID)
		// One pool read answers both questions about the GUID: is it pooled,
		// and is it in the feed's window (D92).
		pooled, flagged := run.seen.lookup(c.id, i.GUID)
		sameWindow = sameWindow && flagged
		// Empty titles are excluded from the title axis: engine.Fold("") is ""
		// and titleHash("") is one fixed value, so every titleless item would
		// collide on it and all but one would be silently dropped forever. A
		// titled feed (not NoTitle) can still carry occasional titleless posts.
		titled := dtOn && i.Title != ""
		var th uint32
		if titled {
			th = titleHash(i.Title)
		}
		if poolOn {
			stamps = append(stamps, i.GUID)
			if titled {
				stamps = append(stamps, th) // a pool stamp, never a window hash
			}
		}

		var pubUnix int64
		if i.Published != nil {
			if u := i.Published.Unix(); u > 0 {
				// Clamp future-dated items so a publisher CMS bug
				// (year-2099 default) can't push Watermark past now and
				// silently swallow every subsequent real item.
				pubUnix = min(u, run.fetchedAt)
			}
		}

		if pubUnix == 0 {
			hasDateless = true
		} else if pubUnix > maxSeen {
			maxSeen = pubUnix
		}

		// Already seen (D92): with the pool off, the feed's window alone — the
		// last response's GUIDs, kept with the pool off and never aged; with
		// it on, any row of the GUID (a window row is always a pool row) or of
		// its folded title.
		seen := flagged
		if poolOn {
			seen = pooled || (titled && run.seen.has(c.id, th))
		}
		if seen {
			newestSeen = max(newestSeen, pubUnix)
			// A GUID we have already seen — in the feed's window or the
			// persistent pool: keep deduping it, but do NOT let a publisher
			// re-dating an existing post raise Watermark. Otherwise a
			// genuinely-new article later dated between the old and the bumped
			// value is permanently and silently dropped by the watermark check.
			// This is exactly what fixes re-promotion: the pool remembers the
			// GUID long after it left the window.
			continue
		}
		// Only newly-seen items advance the watermark; a back-dated one sits
		// below it, so it never does (D185).
		if pubUnix > maxPub {
			maxPub = pubUnix
		}
		if pubUnix != 0 && pubUnix < priorWatermark && pubUnix < backdated {
			continue
		}
		cand := candidate{item: i, pub: pubUnix, gi: len(guids) - 1}
		if poolOn {
			cand.ns = 1
			if titled {
				cand.ns = 2
			}
			cand.si = len(stamps) - cand.ns
		}
		candidates = append(candidates, cand)
	}
	// A back-dated candidate needs an item of this response, remembered by a
	// row, dated after it (D185, backdated above): a response of
	// posts served under new GUIDs has none.
	candidates = slices.DeleteFunc(candidates, func(cand candidate) bool {
		return cand.pub != 0 && cand.pub < priorWatermark && cand.pub >= newestSeen
	})

	// Stale-response guard: a 200 whose newest dated item sits strictly below
	// the watermark is a stale copy of the feed (a flappy CDN cache serving an
	// older generation), not new content. Every dated item in it would be
	// skipped by the watermark check anyway, but making it the window takes
	// the bit off the watermark items' GUIDs (D92) — so the fresh copy one
	// cycle later re-ingests them wherever the pool no longer holds them (a
	// pool-disabled feed, or rows past the horizon). Ignore it wholesale,
	// preserving Watermark, the window and the HTTP validators. Dateless
	// items bypass the watermark by design, so any dateless presence means
	// the response may carry new content and disables the guard.
	//
	// Its INPUTS are Watermark and the response's own dates alone — maxSeen and
	// hasDateless are gathered above over first occurrences of every GUID,
	// before the already-seen test, so the window reaches the condition
	// nowhere. The window is the guard's PURPOSE, not its input (D92; pinned
	// by TestStaleResponseGuardDoesNotConsultTheWindow). applyFetched's
	// stale-fetch guard is another matter: it compares the window's
	// fingerprint, to see a peer fetch that superseded this one.
	if maxSeen > 0 && maxSeen < priorWatermark && !hasDateless {
		slog.Warn("ignoring stale feed response", "url", c.URL, "newest", maxSeen, "watermark", priorWatermark)
		return nil, nil
	}

	// Second pass: run the module pipeline for the items committed to ingestion.
	// Asset self-hosting (the "#"-marker upload) is deferred to uploadAssets below
	// so it can run concurrently across the feed's items.
	//
	// In drr serve's scheduled cycles (run.holds) a step may hold an item
	// back for the next fetch (D186): #readability's page fetch
	// failed for a reason that may pass. Only an item the next fetch is sure
	// to take in again may be held: a dateless one, or one dated at or above
	// the prior Watermark, which the tail keeps the Watermark at or below. A
	// back-dated one (D185) is not, since the horizon, the oldest
	// row's day and the remembered newer item move under it; it stores the
	// fallback as before. Pool off, a dated one must be dated strictly above
	// the prior Watermark and every other candidate (one that ties stores its
	// fallback): the window is that feed's only memory, so the tail puts the
	// Watermark one second past every post stored before or beside a held
	// one, where a stale copy that takes such a post out of the window cannot
	// make the fresh copy after it store the post again, and that Watermark
	// must not pass the held one. A preview holds nothing, nor does a #digest
	// feed, whose edition (no link, so never a page to fetch) is paid for
	// once.
	holdCtx := ctx
	if run.holds != nil && !run.preview && ingestName != ingest.Digest {
		holdCtx = mod.WithHolder(ctx, feedHolder{b: run.holds, feed: c.id})
	}
	// newestCandidate is the newest candidate's pub, and atNewest how many
	// candidates carry it.
	var newestCandidate int64
	atNewest := 0
	for _, cand := range candidates {
		switch {
		case cand.pub > newestCandidate:
			newestCandidate, atNewest = cand.pub, 1
		case cand.pub == newestCandidate:
			atNewest++
		}
	}
	holdable := func(pub int64) bool {
		switch {
		case pub == 0:
			return true
		case poolOn:
			return pub >= priorWatermark
		default:
			return pub > priorWatermark && pub == newestCandidate && atNewest == 1
		}
	}
	var items []*Item
	var held []candidate
	for _, cand := range candidates {
		i := cand.item
		var rec *capturedItem
		if c.trace != nil {
			rec = c.trace.before(i)
		}
		pctx := ctx
		if holdable(cand.pub) {
			pctx = holdCtx
		}
		droppedBy, err := processItemBy(pctx, pipe, i, result.Lang)
		if rec != nil {
			c.trace.after(rec, i, droppedBy, err)
		}
		if err != nil {
			// One bad item must not discard the whole feed's batch. Config
			// errors (unknown pipe token / bad params) are caught up front by
			// mod.Compile in Feed.Fetch, so an error here is a per-item
			// runtime failure (a step's panic included, D125): skip just
			// this item. It stays in the window, so it is not retried next
			// fetch.
			slog.Warn("dropping item: pipeline error", "url", c.URL, "link", i.Link, "err", err)
			continue
		}
		// A held item is left out whole: not stored, so neither summarized
		// nor queued for a summary (D156, D158), and its GUID and stamps are
		// taken out of the record at the tail.
		if i.Held {
			held = append(held, cand)
			continue
		}
		// A pipeline step may deliberately drop an item by setting i.Drop=true
		// (e.g. #filter or an external mod emitting {"drop":true}). The item
		// is NOT appended to items and NOT asset-uploaded, but its GUID was
		// already buffered into the window above, so it is not re-evaluated on
		// subsequent fetches — identical to the existing per-item skip
		// behaviour above.
		if i.Drop {
			continue
		}
		items = append(items, &Item{
			Feed:      c,
			Title:     i.Title,
			Content:   i.Content,
			Link:      i.Link,
			Published: cand.pub,
			Lang:      i.Lang,
			guid:      i.GUID,
			dedupKey:  i.DedupKey,
			tier:      i.Tier,
			markers:   i.Markers,
		})
	}

	// A cancellation that reached the second pass may have cut a step short
	// and left an item degraded (an external step killed mid-item drops it,
	// its GUID already in the window; a built-in may keep what it had), and a
	// cut fetch records nothing (spec §3.3, D102): stop before the uploads,
	// so Feed.Fetch marks the fetch cut.
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// Store-side end-of-pipeline step (kept out of processItem, which stays a
	// pure, store-free transform): self-host each item's "#"-marked assets.
	if err := run.uploadAssets(ctx, c, items); err != nil {
		return nil, err
	}

	if len(items) > 0 {
		c.LastNew = run.fetchedAt
	}
	// The held items (D186) leave the record whole, so the next
	// fetch takes each in again as new: their GUIDs leave the window and
	// their GUID and title stamps leave the pool's stamps (by index: a title
	// hash may be another item's too). The Watermark is the newest of the
	// prior Watermark and the other candidates' pubs, then no later than the
	// oldest held one's pub. A held item is dated at or above the prior
	// Watermark (or dateless), so the Watermark stays at or above the prior
	// one. Pool on, a stored post at the Watermark keeps its own seen row, so
	// nothing more is needed. Pool off, the window is the only memory: the
	// Watermark is one second past that newest pub, so after a hold cycle
	// every item stored before or beside a held one is dated strictly below
	// it, and a stored post that a stale copy takes out of the window is
	// skipped when the fresh copy brings it back, never stored twice. A held
	// item there is dated strictly above the prior Watermark and every other
	// candidate (or dateless), so the cap moves nothing.
	//
	// The prior validators are kept: this response's are not saved (a 304 to
	// them would hide the held items, even when every item of the response
	// was held), nor are they cleared. They name the copy of the last fetch
	// that held nothing, in which no held item was new, so a server now
	// serving one answers 200; a 304 means the feed went back to that copy,
	// and the item comes in with its next change. An external ingest that
	// keeps its state in the etag (a cursor) gets its prior state back and
	// sends the batch since then again, the held item with it, instead of
	// starting over. Two cases clear them instead, so the next fetch asks
	// unconditionally: a partial response, from any ingest (one whose cursor
	// would otherwise be saved past the held item), and a response
	// auto-discovery fetched from another URL, the prior validators being
	// the old URL's (ingest's feedFetch does not forward them either).
	watermark := maxPub
	if len(held) > 0 {
		watermark = priorWatermark
		for _, cand := range candidates {
			if !cand.item.Held {
				watermark = max(watermark, cand.pub)
			}
		}
		if !poolOn {
			watermark++
		}
		skipGUID, skipStamp := make(map[int]bool, len(held)), make(map[int]bool, 2*len(held))
		for _, cand := range held {
			if cand.pub != 0 {
				watermark = min(watermark, cand.pub)
			}
			skipGUID[cand.gi] = true
			for k := range cand.ns {
				skipStamp[cand.si+k] = true
			}
		}
		guids = withoutIndexes(guids, skipGUID)
		stamps = withoutIndexes(stamps, skipStamp)
		if result.Partial || result.ResolvedURL != "" {
			result.ETag, result.LastModified = "", ""
		} else {
			result.ETag, result.LastModified = c.ETag, c.LastModified
		}
	}
	// A partial response (parse stopped at a malformed mid-feed element) keeps
	// the prior Watermark — the same preservation NotModified and the
	// stale-response guard apply. Advancing it would let a first-subscribe
	// truncation raise wm past the never-ingested older backlog, so the refetch
	// (forced by the withheld validators — result.ETag/LastModified are empty
	// here, clearing the stored ones below) would watermark-skip it anyway. The
	// prefix items ingested above are the window (and, pool on, pooled), so the
	// refetch dedups them and ingests only the remainder.
	if !result.Partial {
		c.Watermark = watermark
	}
	// Commit the window and the pool stamps only here — past the all-nil and
	// stale-response guards' early returns — so a transient stale/empty copy
	// neither replaces the window nor refreshes the pool (its clock must not
	// tick on a response that carried no fresh window). The window is every
	// first-occurrence GUID of the response (D92: no cap, so nothing the
	// response carries is skipped from ingestion or left unremembered), pool
	// on or off; the stamps exist only with the pool on, and only they carry
	// title hashes: a flagged title hash would outlive the horizon.
	c.seenWindow = guids
	// The response's GUIDs are distinct and each is flagged, so the same count
	// makes them the snapshot's window exactly, not a subset: the session
	// skips SetSeenWindow, which would upsert every hash and clear none. When
	// the record applies, the live window equals the snapshot's up to its
	// fingerprint, which the stale-fetch guard compares (applyFetched).
	c.seenWindowSame = sameWindow && len(guids) == run.seen.window(c.id).n
	c.seenStamps = stamps // nil with the pool off
	c.ETag = result.ETag
	c.LastModified = result.LastModified
	return items, nil
}

// uploadAssets is the end-of-pipeline self-hosting step: it rewrites each item's
// "#"-upload markers to their final assets/ store keys (the per-item work lives
// in rewriteItemAssets). Marker-bearing items are processed concurrently; an
// item no producer gave a marker (the common case: a #feed feed's,
// D201), or whose content holds none, is skipped without spawning
// a goroutine. The run-global asset worker pool lives on the shared
// assetFetcher and is held by the singleflight LEADER job only (see
// UploadCacheRef), so this fan-out is unbounded per feed but the actual
// peek/transcode/upload concurrency across ALL feeds stays capped at cap(a.sem).
// The per-feed errgroup returns the first hard upload error and cancels its
// siblings via gctx — which also lets a follower coalescing on a shared asset
// bail promptly (DoChan caller-select) — failing the whole feed; the caller
// leaves feed state (watermark, dedup, etag) untouched, so a transient store
// error self-heals next fetch while a persistent one wedges the feed until the
// store recovers.
//
// On success it records the feed's own keys (c.ownKeys, sorted and unique):
// every key UploadCacheRef returned, whether this call uploaded it or found
// it already stored; and beside them the cache files those keys came from
// (c.ownSources, sorted and unique), which the feed's session hands to the
// cycle as consumed or kept (D90). A failed batch records neither — its feed
// carries no items — and charges nobody: the feed's write session charges ab
// when it commits the articles that reference a key (D3).
func (run *fetchRun) uploadAssets(ctx context.Context, c *Feed, items []*Item) error {
	var (
		mu      sync.Mutex
		keys    []string
		sources []string
	)
	own := func(key, src string) {
		mu.Lock()
		keys = append(keys, key)
		sources = append(sources, src)
		mu.Unlock()
	}
	g, gctx := errgroup.WithContext(ctx)
	for _, i := range items {
		if len(i.markers) == 0 || !mod.HasAssetMarkers(i.Content) {
			continue
		}
		g.Go(func() error {
			return run.rewriteItemAssets(gctx, i, own)
		})
	}
	if err := g.Wait(); err != nil {
		return err
	}
	slices.Sort(keys)
	slices.Sort(sources)
	c.ownKeys = slices.Compact(keys)
	c.ownSources = slices.Compact(sources)
	return nil
}

// rewriteItemAssets rewrites one item's "#"-upload markers to assets/ keys via
// UploadCacheRef, passing each key it rewrote, with the cache file it came
// from (D90), to own. A marker no producer wrote (i.markers,
// D201) and errNotAsset references (bare #fragments, paths
// escaping the cache dir) are declined and left untouched; any other upload
// failure is returned (failing the feed).
func (run *fetchRun) rewriteItemAssets(ctx context.Context, i *Item, own func(key, src string)) (err error) {
	// On a hard upload error RewriteAttrs's returned content is unused: the error
	// fails the feed (uploadAssets → fetchURL returns no items), so the item — and
	// this i.Content write — is discarded and never observed.
	i.Content, err = mod.RewriteAttrs(i.Content, func(local string) (string, bool, error) {
		// A marker-shaped value the feed's content brought (a built-in
		// ingest's item, a fetched page, what an external step passed
		// through) names no cache file: uploading it would copy another
		// feed's pending media, and the cycle end would remove it.
		if !i.markers.Has(local) {
			return "", false, nil
		}
		key, err := run.assets.UploadCacheRef(ctx, run.cacheDir, local)
		switch {
		case err == nil:
			own(key, cachePath(run.cacheDir, local))
			return key, true, nil
		case errors.Is(err, errNotAsset):
			return "", false, nil
		case errors.Is(err, errCorruptAsset):
			// Broken source bytes won't get better on retry: decline the
			// marker (the article publishes without working media, the reader
			// collapses the dead element) instead of wedging the feed forever.
			slog.Warn("declining corrupt media asset", "asset", local, "link", i.Link, "err", err)
			return "", false, nil
		default:
			return "", false, fmt.Errorf("self-host asset %q: %w", local, err)
		}
	})
	return err
}

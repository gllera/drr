package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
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
	// checkupDone is the same carrier for a #checkup feed's edition
	// (D175): set by fetchCheckup, read by the write session, which
	// moves the checkpoint in the edition's COMMIT.
	checkupDone *checkupDone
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
	// PageError is #readability's excerpt reason (D172), stored as the
	// member's "pe"; notes are all the item's processing notes, which a
	// preview returns and a later plan records, and stripped is what #strip
	// removed (mod.RawItem.Stripped), which a preview's checks read.
	PageError string
	notes     []mod.Note
	stripped  []string
	// guid is the item's dedup GUID hash (mod.RawItem.GUID), set by the
	// fetch: with the feed's id it names the article in the process's
	// summary cache (summaryKey, D157). Zero on an item no fetch
	// made (a preview's).
	guid uint32
	// queueSummary marks an item of a batch-mode ticked feed to be queued for
	// a summary in its feed's session (D158).
	queueSummary bool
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
		PageError:    it.PageError,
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
}

func (c *Feed) Fetch(ctx context.Context, run *fetchRun, buf []byte) {
	c.newItems = c.newItems[:0]
	c.cut = false
	c.digestDone = nil
	c.checkupDone = nil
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
	// The #ai steps' transforms resolve where the pipe does (spec §5.1,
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
	// scans each item for "#"-markers naming a real file in the dir and uploads
	// them. Built-in or external, the fetcher owns the layout inside.
	//
	// A #digest feed is drr's own ingest (D159): fetchDigest makes
	// its edition, and the item it returns takes the path every item does.
	var result ingest.Result
	var err error
	switch ingestName {
	case ingest.Digest:
		result, err = c.fetchDigest(ctx, run)
	case ingest.Checkup:
		// Likewise drr's own (D175): a code-written edition.
		result, err = c.fetchCheckup(ctx, run)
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

	// Back-dated items below Watermark are not recovered (single-cursor
	// limitation), and watermark-second or dateless items that disappear
	// from the feed and reappear are re-ingested as duplicates (snapshot
	// semantics over carry-over). The stale-response guard below removes the
	// common flap — a stale cache copy predating every watermark item — but a
	// response that keeps one watermark sibling while dropping another still
	// re-ingests the dropped one.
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
	poolOn := c.dedupDays(run.dedupDays) > 0
	dtOn := poolOn && c.DedupTitle && !c.NoTitle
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
			// A GUID we have already seen — in the feed's window or the
			// persistent pool: keep deduping it, but do NOT let a publisher
			// re-dating an existing post raise Watermark. Otherwise a
			// genuinely-new article later dated between the old and the bumped
			// value is permanently and silently dropped by the watermark check.
			// This is exactly what fixes re-promotion: the pool remembers the
			// GUID long after it left the window.
			continue
		}
		// Only newly-seen items advance the watermark.
		if pubUnix > maxPub {
			maxPub = pubUnix
		}
		if pubUnix != 0 && pubUnix < priorWatermark {
			continue
		}
		candidates = append(candidates, candidate{i, pubUnix})
	}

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
	var items []*Item
	for _, cand := range candidates {
		i := cand.item
		var rec *capturedItem
		if c.trace != nil {
			rec = c.trace.before(i)
		}
		droppedBy, err := processItemBy(ctx, pipe, i, result.Lang)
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
			PageError: mod.PageError(i.Notes),
			notes:     i.Notes,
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
	// A partial response (parse stopped at a malformed mid-feed element) keeps
	// the prior Watermark — the same preservation NotModified and the
	// stale-response guard apply. Advancing it would let a first-subscribe
	// truncation raise wm past the never-ingested older backlog, so the refetch
	// (forced by the withheld validators — result.ETag/LastModified are empty
	// here, clearing the stored ones below) would watermark-skip it anyway. The
	// prefix items ingested above are the window (and, pool on, pooled), so the
	// refetch dedups them and ingests only the remainder.
	if !result.Partial {
		c.Watermark = maxPub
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
// in rewriteItemAssets). Marker-bearing items are processed concurrently;
// marker-less items are skipped without spawning a goroutine (the common case:
// #feed feeds emit no markers). The run-global asset worker pool lives on the
// shared assetFetcher and is held by the singleflight LEADER job only (see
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
		if !mod.HasAssetMarkers(i.Content) {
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
// from (D90), to own. errNotAsset references
// (bare #fragments, paths escaping the cache dir) are declined and left
// untouched; any other upload failure is returned (failing the feed).
func (run *fetchRun) rewriteItemAssets(ctx context.Context, i *Item, own func(key, src string)) (err error) {
	// On a hard upload error RewriteAttrs's returned content is unused: the error
	// fails the feed (uploadAssets → fetchURL returns no items), so the item — and
	// this i.Content write — is discarded and never observed.
	i.Content, err = mod.RewriteAttrs(i.Content, func(local string) (string, bool, error) {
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

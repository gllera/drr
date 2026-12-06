// Serve-side view types the management dialogs render from (moved verbatim
// from admin/types.ts). These mirror the Go structs in backend/serve_overview.go
// + backend/serve_feeds.go (overviewView / feedListView / tagCount) and
// backend/engine (Recipe). They are the server's admin-API projection — NOT the
// reader's wire types (format.gen.ts) — so they are deliberately hand-written
// here. Keep the whole mirror in this one file so any drift against the Go
// shapes is one diff to review.

// One feed row in GET /api/overview (backend feedListView). The omitempty Go
// fields are optional here; the console mutates the health fields optimistically
// while an SSE fetch streams, so nothing is readonly.
export interface FeedListView {
   id: number
   title: string
   url: string
   tag?: string
   recipe?: string
   ingest?: string
   pipe?: string[]
   // Secret-scope grant override (scope NAMES from drr.yaml — never values).
   // Must round-trip through the edit modal: the save body is full-replace.
   secrets?: string[]
   no_title?: boolean
   error?: string
   fail_streak: number
   last_ok: number
   last_new: number
   // Stored article count, and how many of them are in ★ Saved (D26). A feed's
   // deletion deletes both, so the delete confirmation states them.
   total: number
   saved: number
   // How many articles it stored in the past seven days, by fetch time
   // (D169): the overview's rows only, absent from a save's echo.
   past_week?: number
   expire_days?: number
   dedup_days?: number
   dedup_title?: boolean
   // Minutes between checks, D135; absent = 0 = drr decides.
   check_minutes?: number
   // The feed's articles get an AI summary, D156; absent = off.
   summarize?: boolean
   content_bytes?: number
   asset_bytes?: number
}

// One tag bucket for the feeds-tab tag filter (backend tagCount). Tag "" is the
// untagged bucket.
export interface TagCount {
   tag: string
   feeds: number
   articles: number
}

// A named {ingest, pipe, secrets} processing recipe (backend Recipe).
export interface Recipe {
   ingest?: string
   pipe?: string[]
   // Secret scopes granted to the recipe's external commands (names only).
   secrets?: string[]
}

// One branch of the category tree in GET /api/overview (backend overviewView
// categories): depth first, parent -1 = top level; total/unread are the
// branch's own lane counts.
export interface CategoryView {
   id: number
   parent: number
   name: string
   description: string
   pos: number
   total: number
   unread: number
   // The sources the branch claims (D137): tag names and feed ids, always present.
   tags: string[]
   feeds: number[]
   // Closed (D141): only articles of its own sources may land here.
   closed: boolean
   // The fixed relevance tier every article of the branch gets (D189):
   // "skip" | "maybe" | "read" | "must", or null for none.
   tier: string | null
}

// The sorter's health and usage (overviewView sorting). Timestamps are unix
// seconds, 0 = never; enabled false (the rest zero/empty) = no sorter.
export interface SortingView {
   enabled: boolean
   model: string
   last_ok: number
   last_failure: number
   last_error: string
   failures: number
   config_error: string
   unsortable: number
   calls: number
   input_tokens: number
   output_tokens: number
}

// The whole-store snapshot (GET /api/overview, backend overviewView). Every tab
// renders from one of these; it is re-pulled on boot and after each mutation.
export interface OverviewView {
   feeds: FeedListView[]
   tags: TagCount[]
   recipes: Record<string, Recipe>
   categories: CategoryView[]
   // The articles in no category lane.
   uncategorized: { total: number; unread: number }
   sorting: SortingView
   // The tags and feeds the whole tree claims (D138), always present.
   tree_sources: { tags: string[]; feeds: number[] }
   // The relevance profile and the last 7 days' articles by tier, buckets
   // [unscored, skip, maybe, read, must] (D189).
   relevance: { profile: string; breakdown: number[] }
   // The store's change counter and the highest article id ever allocated
   // (-1 on an empty store), D26.
   gen: number
   last_id: number
   fetched_at: number
   total: number
   dedup_days: number
   version: string
}

// One SSE `feed` frame from POST /api/fetch (backend feedProgress).
export interface FeedProgress {
   id: number
   title: string
   error?: string
   new: number
}

// The SSE `done` frame that ends a clean POST /api/fetch (backend fetchDone):
// skipped names the feeds the server did not fetch because they use #ai and
// it runs no AI transforms: no ai-key-file, or an engine a configuration error
// stopped (D140); absent when there are none.
export interface FetchDone {
   status: string
   skipped?: number[]
}

// POST /api/resolve — the add-feed URL probe (backend resolve handler).
export interface ResolveResult {
   url?: string
   title?: string
   items: number
}

// One previewed article (POST /api/preview) — content is raw article HTML.
export interface PreviewArticle {
   title?: string
   link?: string
   content: string
}

// The store check report (POST /api/store/check, D25).
export interface InspectResult {
   ok: boolean
   error?: string
   report: string
}

// One OPML dry-run row (POST /api/import?dry_run=1) — a resolvable feed, or a
// skipped one carrying its resolution error.
export interface ImportFeed {
   url: string
   title?: string
   tag?: string
   recipe?: string
   error?: string
   // A skipped entry that resolves to the feed an earlier entry of the file
   // already brings in (error then says which); every other skipped entry is
   // one whose URL did not resolve.
   duplicate?: boolean
}

// The OPML dry-run result: resolvable feeds + skipped ones (unresolvable, or
// duplicates of an earlier entry).
export interface ImportDryRun {
   feeds?: ImportFeed[]
   skipped?: ImportFeed[]
}

// The configuration editor's routes (D204; backend serve_config.go,
// the config editor design's "Part 2"). The values a change or a conflict
// carries are the compact JSON of each side, "" when absent; each also
// carries its text, the words the terminal's list writes for it (backend
// config_plan.go listChange, conflictText), which manage/config.ts shows.

// GET /api/config: the store's configuration as the editor's YAML document,
// which the dialog keeps as its base (backend configDocView).
export interface ConfigDocView {
   yaml: string
}

// One field of a change (backend configFieldView): before and after as compact
// JSON; diff, the terminal's line diff, for a long text (a transform's or a
// watch rule's spec, the relevance profile, a branch's description).
export interface ConfigFieldChange {
   name: string
   before: string
   after: string
   diff?: string
}

// What a removal loses (backend configCostView): a feed's articles and ★
// Saved ones, a branch's sub-branches and filed articles.
export interface ConfigCost {
   articles: number
   saved: number
   branches: number
   filed: number
}

// One change of the list, in apply order (backend configChangeView). kind is
// one of backend config_merge.go's docKinds names ("dedup_days", "transform",
// "recipe", "watch", "relevance_profile", "category", "feed",
// "category_sources"); key the name, a feed's or branch's id as text,
// new:<index> for a new entry, or "" for a single item; effects any of
// "resort", "watch-restart", "seen-kept"; text the change as the terminal's
// list words it.
export interface ConfigChangeView {
   op: "+" | "~" | "-"
   kind: string
   key: string
   label: string
   fields?: ConfigFieldChange[]
   cost?: ConfigCost
   effects?: string[]
   text: ConfigChangeText
}

// A change as the terminal's list words it (backend configChangeTextView):
// the subject, absent for a kind whose one field is the item (its fields then
// lead the line); the fields shown on the line (each value's
// "name: before → after", then each long text's "name:", its line diff in
// fields); a removal's cost; the side effects.
export interface ConfigChangeText {
   subject?: string
   fields?: string[]
   cost?: string
   effects?: string[]
}

// A field, or with field "" the whole item, that the operator and the store
// both changed differently (backend configConflictView); text is the
// conflict as the terminal's list words it after its "!".
export interface ConfigConflict {
   kind: string
   key: string
   label: string
   field: string
   mine: string
   store: string
   text: string
}

// POST /api/config/plan's 200, and the apply's 409 (backend configPlanView,
// configMovedView): the changes (none while a conflict remains), the
// conflicts, the merged text to edit again with them, the store's document as
// the plan read it (the base the merged text pairs with), the list's
// fingerprint, which the apply takes as plan. A 409 adds its error and the
// labels of the feeds and branches deleted before the store moved, which stand,
// each written as the list writes a text (quoted when it must be).
export interface ConfigPlanView {
   changes: ConfigChangeView[]
   conflicts?: ConfigConflict[]
   merged?: string
   base: string
   plan: string
   error?: string
   deleted?: string[]
}

// One error of an edit: the 1-based line of the operator's text, 0 when none
// is known, and its message, which names its entry (backend configErrorView).
export interface ConfigError {
   line: number
   message: string
}

// The 400 of the plan or the apply (backend configErrorsView): every error, and
// for an apply the labels deleted before the store moved, as the 409 has them.
export interface ConfigErrorsView {
   error: string
   errors: ConfigError[]
   deleted?: string[]
}

// POST /api/config/apply's 200 (backend configAppliedView): the feeds and
// branches deleted, and the other changes written.
export interface ConfigAppliedView {
   deleted: number
   applied: number
}

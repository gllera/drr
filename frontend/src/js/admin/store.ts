// The store snapshot + tab router. The whole store (GET /api/overview) is
// fetched once into `state.snapshot`; every tab renders from it, so switching
// tabs never hits the store. The snapshot is re-read only on boot (a browser
// reload re-runs it), after a mutation via refresh(), and by the focus-refresh.

import { apiGet, apiLooksMissing, NO_API_HINT } from "./api"
import { banner, clearBanner } from "./banner"
import type { FeedListView, OverviewView } from "./types"

const EMPTY: OverviewView = {
   feeds: [],
   tags: [],
   recipes: {},
   gen: 0,
   last_id: -1,
   total: 0,
   fetched_at: 0,
   // 0, not the backend's built-in 30: serve_overview.go states outright that
   // it always sends this value "so the webui needn't know the built-in
   // default". boot() catches a failed loadSnapshot and still shows the tab, so
   // a mirrored 30 rendered as the store's real setting against a store nobody
   // could read — and Save would have PUT it back. 0 renders empty (tools.ts's
   // `|| ""`) until a snapshot lands.
   dedup_days: 0,
   version: "",
}

// Shared mutable state. A live object reference (not exported `let`s) so tabs
// read `state.snapshot` and applyFeedEvent can mutate it in place.
export const state = {
   snapshot: EMPTY,
   currentTab: "feeds",
   snapshotAt: 0,
   // The feed id admin was opened with (`#feeds/<id>`, from the reader's feed
   // card), or null. The header's "Reader" link carries it back as that feed's
   // lane (`./#!<id>`), so Reader returns to the card the operator left.
   arrivedFrom: null as number | null,
}

// tab name -> sync render fn, drawing from state.snapshot. Tab modules register
// themselves here at import time (main.ts imports them for the side effect).
export const renderers: Record<string, () => void> = {}

// The feed modal and the row flash, registered by feeds.ts at import time like
// its renderer. A registry rather than an import: feeds.ts imports this module,
// and main.ts evaluates store before feeds, so a store → feeds import would run
// feeds.ts's module body while `renderers` above is still uninitialized.
export const feedHooks: {
   openFeedModal?: (f: FeedListView | null) => void
   flashRow?: (id: number) => void
} = {}

const TABS = ["feeds", "recipes", "tools"]

// parseAdminHash is the admin hash grammar (spec §3.1): `#<tab>`, plus on the
// Feeds tab a feed segment — `#feeds/<id>` (a non-negative integer; id 0 is a
// feed, D5/D42) or `#feeds/new`. An unknown tab is Feeds; a segment that is
// neither an id nor `new`, or one off the Feeds tab, is dropped.
export function parseAdminHash(hash: string): { tab: string; feed?: number | "new" } {
   const [head, seg] = hash.replace(/^#/, "").split("/", 2)
   const tab = TABS.includes(head) ? head : "feeds"
   if (tab !== "feeds" || seg === undefined) return { tab }
   if (seg === "new") return { tab, feed: "new" }
   if (/^\d+$/.test(seg)) return { tab, feed: Number(seg) }
   return { tab }
}

// drawTab (re)renders the current tab from the cached snapshot — no fetch.
function drawTab(): void {
   const r = renderers[state.currentTab]
   if (r) {
      try {
         r()
      } catch (e) {
         banner((e as Error).message)
      }
   }
}

export function showTab(name: string): void {
   state.currentTab = name
   history.replaceState(null, "", "#" + name) // deep-linkable; survives the reload-to-refresh model
   for (const b of document.querySelectorAll<HTMLElement>("#tabs button"))
      b.classList.toggle("active", b.dataset.tab === name)
   for (const s of document.querySelectorAll<HTMLElement>(".tab")) s.classList.toggle("active", s.id === name)
   clearBanner()
   drawTab()
}

// loadSnapshot re-pulls the whole-store snapshot without redrawing; snapshotAt
// drives the focus-refresh throttle below.
export async function loadSnapshot(): Promise<void> {
   state.snapshot = (await apiGet("/api/overview")) as OverviewView
   state.snapshotAt = Date.now()
   // The header's version label rides the snapshot (the running binary's
   // version) — set here so every snapshot path keeps it current.
   document.getElementById("ver")!.textContent = state.snapshot.version || ""
}

// refresh re-pulls the snapshot and redraws the current tab. It deliberately
// does NOT clear the banner, so a caller can set a success message and then
// refresh the data under it.
export async function refresh(): Promise<void> {
   await loadSnapshot()
   drawTab()
}

// A hidden tab drifts while the background --interval loop (or a cron fetch)
// writes the store, so a stale-enough snapshot is re-pulled when the operator
// comes back. Tools is not redrawn in place — that would wipe its streamed
// fetch/check logs; it re-reads the snapshot on its next render anyway.
const FOCUS_REFRESH_MS = 30000

// setReaderLink points the header's "Reader" link at the reader's last position
// (`./`: the reader restores its stored hash when the URL has none) or, when
// admin was opened from a feed card, at that feed's list lane (`./#!<id>`, the
// reader's bare numeric token). Relative, so it resolves against the page like
// the reader's openAdmin does — never root-absolute.
function setReaderLink(): void {
   const a = document.querySelector<HTMLAnchorElement>("a.to-reader")
   if (a) a.setAttribute("href", state.arrivedFrom === null ? "./" : "./#!" + state.arrivedFrom)
}

// The snapshot boot is loading, or has loaded. A feed segment that arrives
// before the snapshot (boot's own hash, or a hashchange during boot) waits on
// it, so the modal opens once, after the feeds are known.
let snapshotLoading: Promise<void> = Promise.resolve()

// routeHash shows the hash's tab, then consumes its feed segment: `new` opens
// the add modal; an id opens that feed's editor, flashes its row and is
// remembered as arrivedFrom; an id the snapshot lacks banners. The hash is
// rewritten to the bare tab — by showTab's replaceState, or by the same call
// alone when a hashchange names the tab already up (a redraw there would wipe
// Tools' streamed log; boot always draws) — so a reload, a closed modal or a
// tab click never reopens the segment.
async function routeHash(hash: string, draw: "always" | "if-changed"): Promise<void> {
   const { tab, feed } = parseAdminHash(hash)
   if (draw === "always" || tab !== state.currentTab) showTab(tab)
   else history.replaceState(null, "", "#" + tab)
   if (feed === undefined) return
   await snapshotLoading
   // A segment is a fresh question: a banner an earlier one left ("No feed with
   // id 99") must not stand beside the editor this one opens. A failed boot's
   // banner stays, since the empty snapshot can answer nothing.
   if (state.snapshot.feeds.length > 0 || state.snapshotAt > 0) clearBanner()
   if (feed === "new") {
      feedHooks.openFeedModal?.(null)
   } else {
      const f = state.snapshot.feeds.find((x) => x.id === feed)
      if (f) {
         state.arrivedFrom = f.id
         setReaderLink()
         feedHooks.openFeedModal?.(f)
         feedHooks.flashRow?.(f.id)
      } else {
         banner(`No feed with id ${feed}`)
      }
   }
}

export function wireTabRouter(): void {
   document
      .querySelectorAll<HTMLElement>("#tabs button")
      .forEach((b) => b.addEventListener("click", () => showTab(b.dataset.tab!)))

   // Same-document hash navigation (a bookmark or hand-edited #tab on an open
   // page, or `#feeds/<id>` from a reader card) routes too; boot handles the
   // initial hash. showTab's own replaceState does not fire this.
   window.addEventListener("hashchange", () => void routeHash(location.hash, "if-changed"))

   document.addEventListener("visibilitychange", async () => {
      if (document.visibilityState !== "visible") return
      if (Date.now() - state.snapshotAt < FOCUS_REFRESH_MS) return
      if (document.body.classList.contains("fetching")) return
      try {
         await loadSnapshot()
         if (state.currentTab !== "tools") drawTab()
      } catch {
         // transient — the next focus (or any mutation) retries
      }
   })
}

// boot: pull the whole-store snapshot once, then render the hash-addressed tab
// (default Feeds) from it. A browser reload re-runs this.
export async function boot(): Promise<void> {
   state.arrivedFrom = null
   setReaderLink()
   let failed: unknown = null
   snapshotLoading = loadSnapshot().catch((e: unknown) => {
      failed = e
   })
   await snapshotLoading
   if (failed) {
      // The tab still shows (showTab clears the banner, so it goes first); the
      // segment, if any, has no snapshot to resolve against and is dropped.
      showTab(parseAdminHash(location.hash).tab)
      const msg = (failed as Error).message
      // Only append the "needs `drr serve`" hint when the API itself looks
      // missing (a network error, or 404/502/503/504) — an expired
      // forward-auth session (401/403) or a 409 lock means the API IS there
      // and answered, and the hint would mislead.
      banner(apiLooksMissing(failed) ? `${msg} — ${NO_API_HINT}` : msg)
      return
   }
   await routeHash(location.hash, "always")
}

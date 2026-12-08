import { readFileSync } from "node:fs"
import { dirname, join } from "node:path"
import { fileURLToPath } from "node:url"
import { describe, it, expect, vi, beforeAll, beforeEach, afterEach } from "vitest"
import { PACK_BASE } from "./base"
import { srcColorIndex } from "./fmt"
import { PANE_WIDTH_KEY } from "./keys"
import { extractAssetKeys } from "./sanitize"
// pin.ts is NOT mocked — it's a thin localStorage registry (stateless: every
// call reads/writes srr-pins), so the top-level instance here and the fresh one
// app.ts imports after vi.resetModules() both see the same localStorage.
import { listPins, pinFilter } from "./pin"
// A constant only: the pane app.ts wires is its own fresh instance.
import { RESIZE_SETTLE_MS } from "./pane"
import { shimDialog } from "./testkit/dialog"

// app.ts is the DOM/async orchestrator: it has no exports, runs init() at import,
// and wires every listener. We mock its collaborators, seed the full toolbar +
// reader + popup skeleton, then drive it through real events (hashchange, click,
// keydown) and assert routing decisions / the guard mutex / the error popup
// (a <dialog> on dialog.ts, D127) — the pure-logic P1s the heavy
// e2e-browser layer can't economically pin.

interface ShowFeed {
   article: { f: number; a: number; p: number; t: string; l: string; c: string }
   has_left: boolean
   has_right: boolean
   right_count: number
   feed?: { id: number; tag: string }
   placeholder?: boolean
   filtered?: boolean
}
const showFeed = (o: Partial<ShowFeed> = {}): ShowFeed => ({
   article: { f: 1, a: 0, p: 0, t: "Title", l: "", c: "<p>body</p>" },
   has_left: false,
   has_right: false,
   right_count: 0,
   ...o,
})
// The reader chrome nav.chromeOf projects (D126): the arrows and the pill.
interface Chrome {
   has_left: boolean
   has_right: boolean
   right_count: number
}
const chrome = (o: Partial<Chrome> = {}): Chrome => ({ has_left: false, has_right: false, right_count: 0, ...o })

const nav = vi.hoisted(() => {
   const sf = () => ({
      article: { f: 1, a: 0, p: 0, t: "T", l: "", c: "<p>x</p>" },
      has_left: false,
      has_right: false,
      right_count: 0,
   })
   const mock = {
      SAVED_TOKEN: "~saved",
      SEARCH_PREFIX: "q:",
      WATCH_PREFIX: "w:",
      // Faithful: a watch key names a rule the store lists, not any "w:" spelling.
      isWatchKey: vi.fn((k: string) => k.startsWith("w:") && Object.hasOwn(data.watchRules(), k.slice(2))),
      // Every c: spelling these cases use names a live branch (D136).
      isCategoryKey: vi.fn((k: string) => k.startsWith("c:")),
      // The boot's landing request (design §4.4): what data.init sends beside
      // the state for this hash. The mock's is empty; boot cases set their own.
      bootLanding: vi.fn((): object => ({})),
      // The landings nav drops (5f-b): one a newer entry superseded, one whose
      // request named a replaced instance, and an abort (api.isAbort: the
      // transport's kind or a signal's AbortError, D88). app.ts reports none.
      isStaleLanding: vi.fn(
         (e: unknown) =>
            e instanceof data.InstanceChangedError ||
            (e instanceof Error &&
               (e.name === "SupersededLanding" ||
                  e.name === "AbortError" ||
                  (e as Error & { kind?: unknown }).kind === "abort")),
      ),
      // A step with no member beyond the cursor (nav.LaneEnd): its side, else null.
      laneEndSide: vi.fn((e: unknown) =>
         e instanceof Error && e.name === "LaneEnd" ? (e as Error & { side: "prev" | "next" }).side : null,
      ),
      fromHash: vi.fn(async () => sf()),
      applyFilter: vi.fn((tokens: string[]) => M?.laneTokens.set([...tokens])),
      tokensSuffix: vi.fn(() => ""),
      // The real implementations: pure grammar helpers with no nav state, so
      // faithful inline copies (not stubs) keep the routing tests accurate.
      hashPos: (hash: string) => {
         const bang = hash.indexOf("!")
         return bang === -1 ? hash : hash.substring(0, bang)
      },
      parseHashTokens: (hash: string) => {
         const bang = hash.indexOf("!")
         if (bang === -1) return []
         return hash
            .substring(bang + 1)
            .split("+")
            .filter((t: string) => t.length > 0)
            .map((t: string) => {
               try {
                  return decodeURIComponent(t)
               } catch {
                  return t
               }
            })
      },
      SAVED_TOKEN: "~saved",
      getCurrentFilterKey: vi.fn(() => ""),
      // Faithful to nav.filterLabel over nav/lane.ts's labelFor: a saved lane
      // reads `★ <scope>` while scoped (D84), a watch key its rule's name.
      filterLabel: vi.fn((key: string): string => {
         const labelFor = (k: string) =>
            k === ""
               ? "All"
               : k === "~saved"
                 ? "★ Saved"
                 : mock.isWatchKey(k)
                   ? k.slice(2)
                   : /^\d+$/.test(k)
                     ? data.feedTitle(Number(k))
                     : k
         const scope = key === "~saved" ? mock.savedScope() : ""
         return scope !== "" ? `★ ${labelFor(scope)}` : labelFor(key)
      }),
      getFilterEntries: vi.fn(() => [""]),
      cycleFilter: vi.fn(async () => sf()),
      cycleToken: vi.fn<(dir: number) => string>(() => ""),
      // The lane capsule's neighbour and its badge (faithful to nav.laneCount's keys).
      peekLane: vi.fn<(dir: number) => string | null>(() => null),
      laneCount: vi.fn((key: string): number | null => {
         if (key === "") return mock.allUnread()
         if (key === "~saved" || key.startsWith("s:")) return null
         if (mock.isWatchKey(key)) return mock.watchUnread(key.slice(2))
         const id = mock.feedIdOf(key)
         return id !== null ? mock.feedUnread(id) : mock.tagUnread(key)
      }),
      isSearchFilter: vi.fn(() => false),
      searchQuery: vi.fn(() => ""),
      // RDR8 — the lane an active query is scoped to ("" = search everything).
      searchScope: vi.fn(() => ""),
      // The open search view's note (nav.searchNote, design §6.6) — search-ui's bar
      // renders it (5i.2). "" = no note.
      searchNote: vi.fn((): "" | "short" | "long" | "timeout" => ""),
      // An ordered lane (all, f:, t:, w:) — what search-ui scopes a query to.
      isOrderedLane: vi.fn(() => true),
      isUnreadOnly: vi.fn(() => M?.unreadOnly() ?? false),
      isCategoryMode: vi.fn(() => false),
      setUnreadOnly: vi.fn((on: boolean) => seedUnreadOnly(on)),
      // The effective relevance threshold and its cycle (D189).
      minTier: vi.fn(() => 0),
      setMinTier: vi.fn(),
      cycleMinTier: vi.fn(),
      cardTier: vi.fn<(id: number) => number | null>(() => null),
      // The marks (design §7.4): what nav offers, and the two acts. markLaneRead
      // answers readstate's handle, or null when nothing is offered.
      canMarkLaneRead: vi.fn(() => false),
      markLaneRead: vi.fn((): { flipped: number; undo: () => Promise<boolean> } | null => null),
      markCurrentUnread: vi.fn(),
      // The kicker's Keep unread (D97 addendum 2) marks the article on screen
      // through markRead, by the flag it reads: the mock's articles are read
      // unless a case says otherwise.
      markRead: vi.fn<(id: number, read: boolean) => void>(),
      isShownRead: vi.fn<(id: number) => boolean>(() => true),
      // The [ALL] unread the badge and the title lead with (design §5.1).
      allUnread: vi.fn(() => 0),
      // One lane's unread — the picker's badges, and the Read pill's count.
      feedUnread: vi.fn<(feed: number) => number>(() => 0),
      tagUnread: vi.fn<(tag: string) => number>(() => 0),
      watchUnread: vi.fn<(rule: string) => number>(() => 0),
      // The readerChrome effect's projection (D126): synchronous, null with
      // nothing on screen — so by default the effect paints nothing over a
      // landing's own chrome. A case that re-derives the arrows sets its own.
      chromeOf: vi.fn((): Chrome | null => null),
      currentChron: vi.fn(() => M?.cursor().chron ?? -1),
      isSaved: vi.fn(() => false),
      toggleSaved: vi.fn((chron: number) => {
         M?.saved.set([...(M?.saved() ?? []), chron])
         return true
      }),
      // The focus-only re-entry's hash write (openArticle): no landing, so
      // nothing else in the mock moves — only that the URL was published.
      publishHash: vi.fn(),
      // The boot publish of ★ Saved.
      publishSaved: vi.fn(),
      select: vi.fn((chron: number, feedId: number) => seedCursor(chron, feedId)),
      // Whether the lane's view holds an id (restPaneOnLaneChange). The mock's
      // lanes match every article, as listAnchor's do; a case that rests the
      // pane answers false by hand.
      isMember: vi.fn(() => true),
      // The feed of a resident card (restPaneOnLaneChange's cursor seat).
      cardFeed: vi.fn(() => 7),
      reapplyLane: vi.fn(),
      goTo: vi.fn(async () => sf()),
      goToArticle: vi.fn(async () => sf()),
      left: vi.fn(async () => sf()),
      right: vi.fn(async () => sf()),
      first: vi.fn(async () => sf()),
      last: vi.fn(async () => sf()),
      // nav's contract: the live article while it still matches the lane, else the
      // lane's own anchor (-1 = newest). The mock's lanes match every article.
      listAnchor: vi.fn(async () => M?.cursor().chron ?? -1),
      // The split view's resting-pane placeholder (the restingPane effect): a paint,
      // not a navigation, so the mock is a plain placeholder IShowFeed.
      restingState: vi.fn(async () => ({ ...sf(), placeholder: true, has_right: true })),
      switchFilter: vi.fn(async () => sf()),
      // The same entry from a token list — every picker pick and ★ toggle made
      // from the reader (D84).
      switchTokens: vi.fn(async () => sf()),
      // The saved lane's scope token ("" for the plain queue), D84.
      savedScope: vi.fn(() => ""),
      // The active lane re-entered through its own entry decision (rerunPlaceholder).
      reenterLane: vi.fn(async () => sf()),
      seek: vi.fn(async () => 0),
      filterKey: vi.fn(() => ""),
      filter: { feeds: new Map<number, number>(), saved: false, search: false, active: false, tokens: [] as string[] },
      // The ENG4 filter read accessors, reading the same mock `filter` the cases
      // seed — so a case that sets `nav.filter.saved = true` drives app/menus/
      // pin-ui exactly as it did when those modules read the field directly.
      // They go through `mock.filter` at CALL time rather than closing over the
      // object: two cases below REPLACE nav.filter wholesale (`nav.filter = {…}`,
      // the unread-only pin setup and the frontier-gesture badge setup), and an
      // accessor bound to the original object would keep answering for the old
      // one — which is exactly how this mock first went wrong.
      isSavedFilter: vi.fn(() => mock.filter.saved),
      isFilterActive: vi.fn(() => mock.filter.active),
      // The route.ts grammar re-exports — real logic, not spies: app's routing
      // decisions under test ARE these classifications.
      // Canonical decimals in [0, 2^53−1] only (RDR-31, route.ts).
      isPosInt: (s: string) => /^(0|[1-9]\d*)$/.test(s) && Number(s) <= Number.MAX_SAFE_INTEGER,
      feedIdOf: (token: string) => (/^\d+$/.test(token) ? Number(token) : null),
   }
   return mock
})
vi.mock("./nav", () => nav)

// The lane capsule's swipe machine: captured, not run (its own suite is lane-swipe.test.ts).
const laneSwipe = vi.hoisted(() => ({ bindLaneSwipe: vi.fn(() => () => {}) }))
vi.mock("./lane-swipe", () => laneSwipe)

// The read API's facade (./data, design §4.5): every module this suite runs
// for real reads the same mock store.
const data = vi.hoisted(() => ({
   init: vi.fn(async () => {}),
   bootDone: vi.fn(),
   instance: vi.fn(() => "inst-1"),
   // state.ts's class, as the facade re-exports it: nav's isStaleLanding (the
   // mock above) tells a landing that named a replaced instance by it.
   InstanceChangedError: class InstanceChangedError extends Error {},
   // The resident state's shape (State, writable here so a case can swap the
   // feeds): a real module that reads `db.saved` or `db.watch` (saved.ts
   // republishing on model.instance) finds them.
   db: {
      total_art: 0,
      fetched_at: 0,
      last_id: -1,
      feeds: {},
      saved: [],
      watch: {},
   } as unknown as { -readonly [K in keyof import("./data").State]: import("./data").State[K] },
   feedTitle: vi.fn(() => "Feed"),
   lastFetchedAt: vi.fn(() => 0),
   loadArticle: vi.fn(async () => ({ f: 1, a: 0, p: 0, c: "<p>x</p>" })),
   watchRules: vi.fn<() => Record<string, number>>(() => ({})),
}))
vi.mock("./data", () => data)

// The outbox runs for real (saved.ts reads it), but app.ts's init() of it is a
// spy: the boot order is this suite's business, the queue outbox.test.ts's.
const outboxInit = vi.hoisted(() => vi.fn(() => () => {}))
vi.mock("./outbox", async (importOriginal) => ({
   ...(await importOriginal<typeof import("./outbox")>()),
   init: outboxInit,
}))

const list = vi.hoisted(() => ({
   setup: vi.fn(),
   setScroller: vi.fn(),
   setCursorOwner: vi.fn(),
   reconcile: vi.fn((): Promise<void> | null => null),
   followCursor: vi.fn(),
   show: vi.fn(async () => {}),
   render: vi.fn(async () => {}),
   refresh: vi.fn(),
   invalidate: vi.fn(),
   onStoreGrown: vi.fn(async () => {}),
   moveSelection: vi.fn(async () => 0),
}))
vi.mock("./list", () => list)

// The shared directed empty-state element lives in its own leaf now (the reader
// reaches it without importing the list surface). The real wording/branches are
// exercised in list.test.ts — here it is a marker.
const emptyState = vi.hoisted(() => ({
   emptyStateEl: vi.fn(() => {
      const e = document.createElement("div")
      e.className = "srr-list-empty"
      e.textContent = "No articles under this filter yet."
      return e
   }),
}))
vi.mock("./empty-state", () => emptyState)

const dropdown = vi.hoisted(() => {
   const mock = {
      showContextMenu: vi.fn(),
      closeMenu: vi.fn(),
      // The real bindPressMenu opens through dropdown's own internal
      // showContextMenu binding, which the export spy above can't intercept —
      // so the mock re-wires the one contract these cases drive: contextmenu on
      // the anchor opens the freshly-derived items through the spy.
      bindPressMenu: vi.fn((anchor: HTMLElement, items: () => unknown[]) => {
         anchor.addEventListener("contextmenu", (e) => {
            const list = items()
            if (list.length > 0) {
               mock.showContextMenu(anchor, list)
               e.preventDefault()
            }
         })
      }),
   }
   return mock
})
// The menu's open and close are stubbed (the menu itself is dropdown.test.ts's
// business); the rest of the module is the real one.
vi.mock("./dropdown", async (importOriginal) => ({ ...(await importOriginal<object>()), ...dropdown }))

// The Settings page (settings/page.test.ts owns it, D206): app.ts
// hands it the status readout, opens it from `?`, keeps
// its readout live beside the menu footer's, and hands it the URL's settings
// addresses (showAddress) and the reader hashes that leave it (leaveSettings).
const settingsPage = vi.hoisted(() => ({
   setup: vi.fn(),
   openSettings: vi.fn(),
   refreshStatus: vi.fn(),
   showAddress: vi.fn(),
   isSettingsOpen: vi.fn(() => false),
   leaveSettings: vi.fn(async () => true),
   isSettingsEntry: vi.fn<(state: unknown) => boolean>(() => false),
   isReaderReturn: vi.fn<(hash: string) => boolean>(() => false),
}))
vi.mock("./settings/page", () => settingsPage)

// Live content sync: app.ts only wires it (refresh.init with the background
// guard and the instance re-route). The polls themselves are refresh.test.ts's
// business.
const refresh = vi.hoisted(() => ({
   init: vi.fn(),
   refreshNow: vi.fn(async () => ""),
   lastRefreshError: vi.fn(() => ""),
}))
vi.mock("./refresh", () => refresh)

// The filter picker overlay is its own module; app.ts opens it from the lane
// capsule's name and passes {onSelect, onClose} to picker.setup — we mock
// it and capture those hooks. renderStatus backs the settings menu's footer.
const picker = vi.hoisted(() => ({
   setup: vi.fn(),
   open: vi.fn(),
   close: vi.fn(),
   render: vi.fn(),
   renderStatus: vi.fn(),
   isOpen: vi.fn(() => false),
}))
vi.mock("./picker", () => picker)
// The hooks object app.ts passes to picker.setup (onSelect / onClose) —
// captured for assertions.
const pickerHooks = () => (picker.setup as ReturnType<typeof vi.fn>).mock.calls.at(-1)?.[1]

vi.mock("./fmt", async (importOriginal) => {
   const real = await importOriginal<typeof import("./fmt")>()
   return {
      formatDate: () => "01/01/2020 00:00",
      readerDateline: () => ({ text: "1h ago", title: "01/01/2020 00:00" }),
      srcColorIndex: () => 0,
      // The real one's contract, on the stubbed palette: a feed's slot (0), or
      // no tint at all for null.
      stampSrc: (n: HTMLElement, feedId: number | null) => {
         if (feedId === null) delete n.dataset.src
         else n.dataset.src = "0"
      },
      timeAgo: () => "1h",
      timeAgoProse: (unix: number) => (unix === 0 ? "just now" : "4 minutes ago"),
      isStale: (unix: number) => unix > 0 && unix < 1000,
      countBadge: (n: number) => (n > 999 ? "999+" : String(n)),
      CHECK_SVG: '<svg class="check"></svg>',
      // The element factory the real dropdown.ts builds its menus and dialogs with.
      el: real.el,
   }
})
vi.mock("./sanitize", async (importOriginal) => {
   const real = await importOriginal<typeof import("./sanitize")>()
   return {
      sanitizeFragment: (s: string) => {
         const t = document.createElement("template")
         t.innerHTML = s
         return t.content
      },
      collapseBrokenMedia: () => {},
      handleFragmentClick: () => {},
      handleRouteClick: () => {},
      extractAssetKeys: vi.fn((): string[] => []),
      // The real bodies: player.safeSrc and the masthead permalink run the
      // store-base rule through them, and a stub would either reject every store
      // path or accept a foreign one.
      routeContentUrl: real.routeContentUrl,
      linkHref: real.linkHref,
      // The lightbox's delegated listener gates its clicks through it.
      plainClickLink: real.plainClickLink,
   }
})

const gestures = vi.hoisted(() => {
   // One stable resetScroll / rebaseScroll pair the setupGestures() result
   // closes over, so tests can assert the reader render path restores the
   // controls through it, and the list's compensations only rebase them.
   const resetScroll = vi.fn()
   const rebaseScroll = vi.fn()
   return {
      resetScroll,
      rebaseScroll,
      setupGestures: vi.fn(() => ({ resetScroll, rebaseScroll })),
      // The player's queue rows bind their swipe through it as they render
      // (player.test.ts drives that swipe; gestures.test.ts the helper).
      bindHorizontalDrag: vi.fn(() => () => {}),
   }
})
vi.mock("./gestures", () => gestures)

// pager.ts's real body would call the mocked gestures' setPager, absent from
// that mock factory above — stub the module wholesale. What app.ts wires into
// it (pagerCommit) is this file's business below; pager.ts's own pane/drag
// behavior is pager.test.ts's.
const pagerMock = vi.hoisted(() => ({ setup: vi.fn() }))
vi.mock("./pager", () => pagerMock)

const SKELETON = `
   <dialog class="srr-dialog srr-popup"><div class="srr-popup-card"><span class="srr-popup-text"></span>
      <button class="srr-popup-retry srr-hidden">Retry</button>
      <button class="srr-popup-close">x</button></div></dialog>
   <main class="srr-container">
      <div class="srr-searchbar"><input class="srr-search-input" /><button class="srr-search-clear"></button>
         <div class="srr-search-note"></div></div>
      <article class="srr-reader" hidden>
         <div class="srr-masthead">
            <div class="srr-title-row"><div class="srr-kicker"><span class="srr-source"></span></div><h1 class="srr-title" tabindex="-1"></h1>
               <div class="srr-byline"><time class="srr-date"></time><span class="srr-byline-tier srr-tier" hidden></span></div></div>
            <div class="srr-article-actions">
               <button class="srr-keep-unread" type="button" aria-pressed="false" disabled></button>
               <button class="srr-save" type="button" aria-pressed="false" disabled></button>
               <a class="srr-open-original" rel="noreferrer" hidden></a>
            </div>
            <button class="srr-summary-toggle" type="button" aria-pressed="false"></button>
         </div>
         <div class="srr-content"></div></article>
      <div class="srr-list" hidden></div>
      <nav class="srr-toolbar">
         <span class="srr-tb-pane">
            <button class="srr-pane-toggle"></button>
            <button class="srr-settings" aria-haspopup="menu" aria-label="Settings"></button>
         </span>
         <span class="srr-tb-reader">
            <button class="srr-back" aria-label="Back to list"><span class="srr-back-icon"></span></button>
            <div class="srr-lane">
               <button class="srr-lane-prev" type="button"></button>
               <button class="srr-lane-name" type="button" aria-haspopup="dialog">
                  <span class="srr-lane-track"><span class="srr-lane-label"></span><span class="srr-lane-peek"></span></span>
               </button>
               <button class="srr-lane-next" type="button"></button>
            </div>
            <button class="srr-open-reader" aria-label="Start reading">
               <span class="srr-read-count"></span><span class="srr-open-reader-icon"></span>
            </button>
            <button class="srr-prev" disabled></button>
            <button class="srr-next" disabled><span class="srr-next-count"></span></button>
         </span>
         <button class="srr-player-dock" hidden><span class="srr-player-eq"></span></button>
      </nav>
      <section class="srr-picker" hidden></section>
      <div class="srr-player" tabindex="-1" hidden>
         <div class="srr-player-media"></div>
         <button class="srr-player-expand"></button>
         <div class="srr-player-cover" aria-hidden="true"><span></span><span></span><span></span><span></span><span></span></div>
         <div class="srr-player-body">
            <button class="srr-player-title"><span class="srr-player-source"></span><span class="srr-player-name"></span></button>
            <div class="srr-player-seek" role="slider" tabindex="0"><div class="srr-player-seek-fill"></div></div>
            <div class="srr-player-times"><span class="srr-player-time"></span><span class="srr-player-duration"></span></div>
         </div>
         <button class="srr-player-close"></button>
         <div class="srr-player-controls">
            <button class="srr-player-prev srr-player-step-void"></button>
            <button class="srr-player-back"></button>
            <button class="srr-player-toggle"></button>
            <button class="srr-player-fwd"></button>
            <button class="srr-player-next srr-player-step-void"></button>
         </div>
         <section class="srr-player-upnext">
            <h2>Up next <span class="srr-player-count"></span></h2>
            <div class="srr-player-list" role="list"></div>
            <p class="srr-player-empty"></p>
         </section>
      </div>
      <div class="srr-snackbar" hidden><span class="srr-snackbar-text"></span>
         <button class="srr-snackbar-action srr-hidden"></button></div>
   </main>`

const flush = () => new Promise((r) => setTimeout(r))
// The error popup is a <dialog> (jsdom has no showModal / close: the shim).
beforeAll(shimDialog)
const $popup = () => document.querySelector<HTMLDialogElement>(".srr-popup")!
const escAt = (t: EventTarget) =>
   t.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }))
// A press down and up on `el` (a press on the popup's shell is one outside
// its card).
const press = (el: Element) => {
   el.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true, cancelable: true }))
   el.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }))
}
// Drain the reader's fade-clear, which `flush` does NOT wait for: render()
// schedules clearContentTransition behind a DOUBLE requestAnimationFrame, and
// jsdom drives rAF off a ~16ms real timer, so after a landing render those two
// callbacks are still pending while a 0ms macrotask has long since resolved.
// They also survive vi.useFakeTimers() — installing fake timers replaces the
// timer functions but cannot unschedule what the real ones already queued — so
// any later assertion on content.style.opacity races them in REAL wall-clock
// time: on a fast machine the assertion wins, on a loaded 2-core CI runner the
// stale clear lands first and a fade reads as "". That is a flake in the tests
// expecting "0", and worse in the ones expecting "" (a leaked clear would make
// a BROKEN slide branch pass). Awaiting two frames drains them in queue order:
// the render's first callback runs before ours, so by the time this resolves
// its second one — the actual clear — has already run.
const settleFade = () => new Promise<void>((r) => requestAnimationFrame(() => requestAnimationFrame(() => r())))
const hashTo = (h: string) => {
   window.location.hash = h
   window.dispatchEvent(new Event("hashchange"))
}

// The model instance app.ts is using. vi.resetModules() gives every boot a fresh
// one (the frontend architecture plan, not in the repository, §2),
// so boot() captures it, and the nav mock reads and writes THROUGH it — a case
// that seeds the cursor or unread-only is seen by app.ts's effects exactly as a
// real nav write would be. Seeds made before boot() are replayed into the fresh
// instance, so a describe-level beforeEach may seed before booting.
let M: typeof import("./model") | undefined
// The same per-boot registry's signals module, so the nav mock's multi-atom
// writes (markAllRead/markUnreadFrom/undoFrontierMove) can batch into ONE
// flush — mirroring real nav.ts's "one landing is one flush" discipline —
// rather than each write independently retriggering the readerChrome effect.
let S: typeof import("./signals") | undefined
const seeded = { cursor: { chron: -1, feedId: -1 }, unreadOnly: false }
const seedCursor = (chron: number, feedId = 1) => {
   seeded.cursor = { chron, feedId }
   M?.cursor.set(seeded.cursor)
}
const seedUnreadOnly = (on: boolean) => {
   seeded.unreadOnly = on
   M?.unreadOnly.set(on)
}
// What readstate.ts publishes on every overlay change: a mark (a row swipe, a
// menu item, a reading landing), an acknowledgement, another tab's write.
const bumpRead = () => M?.readRev.update((n) => n + 1)
// What refresh.publishSnapshot does after nav reconciled to a new db.gz: both
// atoms in one batch, as refresh.ts writes them (the chrome projects at once,
// so an unbatched pair would paint the snapshot before the growth).
const publishStore = (grown: boolean) =>
   S?.batch(() => {
      M?.snapshot.update((n) => n + 1)
      if (grown) M?.storeGrown.update((n) => n + 1)
   })
// Cross the breakpoint the way the app sees it: layout.ts's effect owns
// body.srr-split, so a hand-edited class is overwritten on the next layout
// change. Write the model instead — through the SAME registry app.ts was
// imported into (boot() resets modules), hence the dynamic import.
const setSplit = async (on: boolean) => (await import("./model")).split.set(on)

// A REAL breakpoint crossing, through split.ts's own matchMedia listener: the
// model write AND the onSplitChange listeners run, where setSplit writes the
// model alone. Call stubBreakpoint() BEFORE boot() so initSplit subscribes to
// the stub, and vi.unstubAllGlobals() in the case's finally.
let crossing: ((e: { matches: boolean }) => void) | null = null
const stubBreakpoint = (matches: boolean) =>
   vi.stubGlobal("matchMedia", (q: string) =>
      q === "(min-width: 1000px)"
         ? {
              matches,
              addEventListener: (_: string, fn: (e: { matches: boolean }) => void) => (crossing = fn),
           }
         : { matches: false, addEventListener: () => {} },
   )
const crossSplit = (on: boolean) => crossing!({ matches: on })

// app.ts binds window/document listeners (hashchange, click, keydown, …) at
// load. vi.resetModules() + re-import per test would STACK another set onto the
// shared window/document — one hashchange would then fire every prior instance's
// route(). Record what each boot adds and tear it down between tests so exactly
// one app instance is live.
const added: Array<[EventTarget, string, EventListenerOrEventListenerObject]> = []

// Boot a fresh app instance with an initial hash already on location.
async function boot(initialHash = "") {
   document.body.innerHTML = SKELETON
   window.location.hash = initialHash
   vi.resetModules()
   // Import the model FIRST, in the fresh registry: app.ts's own import of
   // ./model then resolves to this same instance.
   M = await import("./model")
   S = await import("./signals")
   M.cursor.set(seeded.cursor)
   M.unreadOnly.set(seeded.unreadOnly)
   await import("./app")
   await flush() // let init()'s awaited data.init + initial route settle
}

beforeEach(() => {
   localStorage.clear()
   window.location.hash = ""
   vi.clearAllMocks()
   // nav.filter is shared plain state, not a mock fn — reset it by hand so a
   // test that flips saved/search or seeds feeds can't leak into the next.
   nav.filter.feeds = new Map()
   nav.filter.saved = false
   nav.filter.search = false
   nav.filter.active = false
   nav.filter.tokens = []
   seeded.cursor = { chron: -1, feedId: -1 }
   seeded.unreadOnly = false
   M = undefined
   data.init.mockResolvedValue(undefined)
   data.watchRules.mockReturnValue({})
   nav.listAnchor.mockImplementation(async () => M?.cursor().chron ?? -1)
   nav.fromHash.mockResolvedValue(showFeed())
   nav.canMarkLaneRead.mockReturnValue(false)
   nav.chromeOf.mockReturnValue(null)
   data.instance.mockReturnValue("inst-1")
   // vi.clearAllMocks clears calls but NOT mockReturnValue — pin the picker's
   // open-state explicitly so a test that flips it can't leak into the next.
   picker.isOpen.mockReturnValue(false)
   // jsdom doesn't implement these; render() and the toolbar use them.
   window.scrollTo = () => {}
   vi.spyOn(history, "pushState").mockImplementation(() => {})
   vi.spyOn(history, "replaceState").mockImplementation(() => {})
   added.length = 0
   for (const t of [window, document] as EventTarget[]) {
      const orig = t.addEventListener.bind(t)
      vi.spyOn(t, "addEventListener").mockImplementation((type, h, opts) => {
         if (h) added.push([t, type, h])
         orig(type, h, opts)
      })
   }
})
afterEach(() => {
   for (const [t, type, h] of added) t.removeEventListener(type, h)
   vi.restoreAllMocks()
   vi.resetModules()
})

// The layout record's inputs (layout.ts) are written by their owners: focus by
// the surface switchers, readerPainted by the reader's render paths.
describe("layout inputs mirror into the model", () => {
   it("writes focus from the surface switchers and readerPainted from the reader", async () => {
      await boot()
      const model = await import("./model") // app.ts's registry (boot() reset modules)
      expect(model.focus()).toBe("list")
      expect(model.readerPainted()).toBe(false)
      nav.fromHash.mockResolvedValue(showFeed())
      hashTo("#2")
      await flush()
      expect(model.focus()).toBe("reader")
      expect(model.readerPainted()).toBe(true)
      nav.fromHash.mockResolvedValue({ ...showFeed(), placeholder: true })
      hashTo("#3")
      await flush()
      expect(model.readerPainted()).toBe(false)
      hashTo("#!news")
      await flush()
      expect(model.focus()).toBe("list")
   })

   it("stamps the layout from the model, not from the surface switchers", async () => {
      await boot()
      const model = await import("./model")
      nav.fromHash.mockResolvedValue(showFeed())
      hashTo("#2")
      await flush()
      expect(document.body.classList.contains("srr-view-list")).toBe(false)
      expect(document.querySelector(".srr-list")!.hasAttribute("hidden")).toBe(true)
      // A focus write alone — no switcher runs — must re-derive the classes.
      model.focus.set("list")
      expect(document.body.classList.contains("srr-view-list")).toBe(true)
      expect(document.querySelector(".srr-list")!.hasAttribute("hidden")).toBe(false)
      expect(document.querySelector(".srr-reader")!.hasAttribute("hidden")).toBe(true)
   })

   it("boots a reading position with the reader's chrome, never flashing the list's", async () => {
      let release!: () => void
      data.init.mockImplementationOnce(() => new Promise<void>((r) => (release = r)))
      await boot("#2") // init() is parked on data.init: nothing has routed yet
      expect(document.body.classList.contains("srr-view-list")).toBe(false)
      expect((document.querySelector(".srr-list") as HTMLElement).hidden).toBe(true)
      release()
      await flush()
   })

   it("boots a list hash with the list's chrome", async () => {
      let release!: () => void
      data.init.mockImplementationOnce(() => new Promise<void>((r) => (release = r)))
      await boot("#!news")
      expect(document.body.classList.contains("srr-view-list")).toBe(true)
      release()
      await flush()
   })

   it("publishes ★ Saved before the first route", async () => {
      await boot()
      expect(nav.publishSaved).toHaveBeenCalledTimes(1)
      const firstRoute = Math.min(...nav.applyFilter.mock.invocationCallOrder)
      expect(nav.publishSaved.mock.invocationCallOrder[0]).toBeLessThan(firstRoute)
   })

   it("hands the list a cursor owner that answers the layout's readerLive", async () => {
      await boot()
      const owner = list.setCursorOwner.mock.calls.at(-1)![0] as () => boolean
      expect(owner()).toBe(false)
      await setSplit(true)
      nav.fromHash.mockImplementationOnce(async () => {
         seedCursor(2)
         return showFeed()
      })
      hashTo("#2")
      await flush()
      expect(owner()).toBe(true)
   })

   // The render paints the chrome its landing computed; the readerChrome
   // effect projects it again once, after the command (D126), so a write
   // made while the landing awaited (another tab's mark here) is not left out.
   it("a guarded landing re-projects its chrome once, after the render, over the state it left", async () => {
      await boot()
      nav.fromHash.mockImplementation(async () => {
         seedCursor(2)
         return showFeed({ has_left: true, has_right: true })
      })
      hashTo("#2") // the reader, on 2
      await flush()
      nav.right.mockImplementationOnce(async () => {
         seedCursor(3) // resolve()'s commit
         nav.chromeOf.mockReturnValue(chrome({ has_left: true, has_right: false, right_count: 0 }))
         bumpRead() // another tab's mark while the landing awaits: nothing projects under the hold
         expect(nav.chromeOf).not.toHaveBeenCalled()
         return showFeed({ has_left: true, has_right: true, right_count: 1 }) // computed before that mark
      })
      nav.chromeOf.mockClear()
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowRight", bubbles: true }))
      await flush()
      expect(nav.right).toHaveBeenCalledTimes(1)
      expect(nav.chromeOf).toHaveBeenCalledTimes(1)
      const button = (sel: string) => (document.querySelector(sel) as HTMLButtonElement).disabled
      expect([button(".srr-prev"), button(".srr-next")]).toEqual([false, true])
      expect(document.querySelector(".srr-next-count")!.textContent).toBe("0")
   })

   it("a lane pick from the list holds rendering across its writes: the list reconciles after the render", async () => {
      await boot()
      list.reconcile.mockClear()
      list.show.mockClear()
      pickerHooks()!.onSelect("42")
      await flush()
      expect(list.show).toHaveBeenCalledTimes(1)
      expect(list.reconcile).toHaveBeenCalled()
      expect(list.reconcile.mock.invocationCallOrder[0]).toBeGreaterThan(list.show.mock.invocationCallOrder[0])
   })
})

// Clicks the popup's button with location.reload stubbed; answers how many
// times it reloaded.
function clickRetryReloads(): number {
   const realLoc = window.location
   const reload = vi.fn()
   Object.defineProperty(window, "location", {
      value: { ...realLoc, hash: realLoc.hash, reload },
      configurable: true,
      writable: true,
   })
   try {
      ;(document.querySelector(".srr-popup-retry") as HTMLButtonElement).click()
      return reload.mock.calls.length
   } finally {
      Object.defineProperty(window, "location", { value: realLoc, configurable: true, writable: true })
   }
}

// The boot on the read API (design §4.4, §8.2).
describe("boot on the read API", () => {
   const at = (f: { mock: { invocationCallOrder: number[] } }) => f.mock.invocationCallOrder[0]

   it("writes the unread-only default and starts the outbox before data.init, which takes the hash's landing", async () => {
      const landing = { article: 2 }
      nav.bootLanding.mockReturnValueOnce(landing)
      await boot("#2")
      expect(nav.bootLanding).toHaveBeenCalledWith("2")
      expect(data.init).toHaveBeenCalledWith(landing)
      // The landing list carries `unread`, so the first-run default comes first;
      // the outbox is loaded before the landing is built, because the landing
      // list waits on it to drain (outbox.drained sees an empty queue otherwise).
      expect(at(nav.setUnreadOnly)).toBeLessThan(at(nav.bootLanding))
      expect(at(outboxInit)).toBeLessThan(at(nav.bootLanding))
      expect(at(outboxInit)).toBeLessThan(at(data.init))
   })

   it("drops the boot memo once the first route has run", async () => {
      await boot("#!news")
      expect(data.bootDone).toHaveBeenCalledTimes(1)
      expect(at(data.bootDone)).toBeGreaterThan(at(list.show))
   })

   it("a boot the server refuses shows its message with a Reload that reloads, and routes nothing", async () => {
      const msg = "This reader is older than the server (API v2, supported v1) — reload to update."
      data.init.mockRejectedValueOnce(new Error(msg))
      await boot()
      expect($popup().open).toBe(true)
      expect(document.querySelector(".srr-popup-text")!.textContent).toBe(msg)
      expect(document.querySelector(".srr-popup-retry")!.textContent).toBe("Reload")
      expect(nav.applyFilter).not.toHaveBeenCalled()
      expect(data.bootDone).not.toHaveBeenCalled()
      // The popup's buttons are wired before the boot can fail: an installed app
      // has no browser reload to fall back on.
      expect(clickRetryReloads()).toBe(1)
   })
})

// D196, amending D88: a poll that meets a newer API version
// (refresh.ts sets model.readerOutdated) shows the boot's Reload popup.
describe("reader outdated (poll)", () => {
   const popup = $popup
   const text = () => document.querySelector(".srr-popup-text")!.textContent
   const retry = () => document.querySelector(".srr-popup-retry") as HTMLButtonElement

   it("shows the Reload popup, whose button reloads the page", async () => {
      await boot()
      M!.readerOutdated.set("This reader is older than the server (API v9, supported v2) — reload to update.")
      expect(popup().open).toBe(true)
      expect(text()).toContain("older than the server")
      expect(retry().textContent).toBe("Reload")
      expect(clickRetryReloads()).toBe(1)
   })
})

// RDR-11: a redirected or non-JSON answer, or a 401, sets model.sessionExpired
// (api.ts); the outbox keeps its queue and the one useful act is a reload.
describe("session expired", () => {
   const popup = $popup
   const text = () => document.querySelector(".srr-popup-text")!.textContent
   const retry = () => document.querySelector(".srr-popup-retry") as HTMLButtonElement
   const close = () => document.querySelector(".srr-popup-close") as HTMLButtonElement
   const SESSION = "Your session expired — reload to sign in again"

   it("raises one prompt to reload that nothing dismisses and no later failure replaces", async () => {
      await boot()
      M!.sessionExpired.set(true)
      expect(popup().open).toBe(true)
      expect(text()).toBe(SESSION)
      expect(retry().textContent).toBe("Reload")
      expect(retry().classList.contains("srr-hidden")).toBe(false)
      expect(close().classList.contains("srr-hidden")).toBe(true)
      close().click()
      const esc = new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true })
      retry().dispatchEvent(esc) // Escape in the prompt: claimed, and inert
      expect(esc.defaultPrevented).toBe(true)
      escAt(document.body) // Escape with the focus fallen outside it
      const cancel = new Event("cancel", { cancelable: true }) // the browser's own (a back gesture)
      popup().dispatchEvent(cancel)
      expect(cancel.defaultPrevented).toBe(true)
      press(popup()) // a press outside its card
      expect(popup().open).toBe(true)
      nav.left.mockRejectedValueOnce(new Error("GET /api/list: the session expired"))
      const prev = document.querySelector(".srr-prev") as HTMLButtonElement
      prev.disabled = false
      prev.click()
      await flush()
      expect(text()).toBe(SESSION)
   })

   // Under close-watcher rules a cancel is not always cancelable (no user
   // activation since the last one), and the browser then closes the dialog
   // itself: the prompt comes straight back.
   it("a close it could not refuse shows it again", async () => {
      await boot()
      M!.sessionExpired.set(true)
      popup().close()
      expect(popup().open).toBe(true)
      expect(text()).toBe(SESSION)
      expect(close().classList.contains("srr-hidden")).toBe(true)
      expect(clickRetryReloads()).toBe(1)
   })

   // The latent bug C3 names: the prompt used to open beneath a management
   // dialog's top layer, inert. Now it is a <dialog> itself, shown after it.
   it("lands above an open management dialog, where its Reload is reachable", async () => {
      await boot()
      const dialog = await import("./dialog") // app.ts's registry (boot() reset modules)
      const editor = dialog.openDialog("srr-mdlg feed-editor", [document.createElement("input")])
      const modal = vi.spyOn(HTMLDialogElement.prototype, "showModal")
      M!.sessionExpired.set(true)
      expect(modal.mock.contexts).toEqual([popup()])
      expect(dialog.topDialog()).toBe(popup())
      expect(editor.open).toBe(true) // beneath, inert; the reload takes it
      expect(document.activeElement).toBe(retry())
      escAt(retry())
      expect(popup().open).toBe(true)
      expect(dialog.topDialog()).toBe(popup())
      expect(clickRetryReloads()).toBe(1)
   })

   it("its button reloads the page", async () => {
      await boot()
      M!.sessionExpired.set(true)
      expect(clickRetryReloads()).toBe(1)
   })

   // The commonest way in: the app opened after the login cookie lapsed, so the
   // boot's own GET /api/state is the request the proxy redirects.
   it("a session that expired at boot prompts the same, and its button reloads", async () => {
      data.init.mockImplementationOnce(async () => {
         M!.sessionExpired.set(true)
         throw new Error("GET /api/state: the session expired")
      })
      await boot()
      expect(popup().open).toBe(true)
      expect(text()).toBe(SESSION) // the boot failure does not replace it
      expect(close().classList.contains("srr-hidden")).toBe(true)
      expect(nav.applyFilter).not.toHaveBeenCalled()
      expect(clickRetryReloads()).toBe(1)
   })
})

describe("route() — surface selection from the hash", () => {
   it("routes a numeric position to the reader via nav.fromHash", async () => {
      await boot()
      nav.fromHash.mockClear()
      nav.applyFilter.mockClear() // drop the boot's own route("") → applyFilter([])
      hashTo("#2")
      await flush()
      expect(nav.fromHash).toHaveBeenCalledWith("2")
      expect(nav.applyFilter).not.toHaveBeenCalled()
      expect(document.querySelector(".srr-reader")!.hasAttribute("hidden")).toBe(false) // reader shown
   })

   it("routes a token-only hash to the LIST (applyFilter + list.show, not fromHash)", async () => {
      await boot()
      nav.fromHash.mockClear()
      list.show.mockClear()
      hashTo("#!news")
      await flush()
      expect(nav.applyFilter).toHaveBeenCalledWith(["news"])
      expect(nav.fromHash).not.toHaveBeenCalled()
      expect(list.show).toHaveBeenCalled()
      expect(document.body.classList.contains("srr-view-list")).toBe(true)
   })

   it("routes an empty hash to the [ALL] list (applyFilter with no tokens)", async () => {
      await boot()
      nav.applyFilter.mockClear()
      hashTo("#")
      await flush()
      expect(nav.applyFilter).toHaveBeenCalledWith([])
   })

   it("decodes + splits multi-token filters and passes a malformed token through verbatim", async () => {
      await boot()
      nav.applyFilter.mockClear()
      hashTo("#!a%2Bb+%E0%A4%A") // "a+b" (escaped +) then a lone malformed %-escape
      await flush()
      expect(nav.applyFilter).toHaveBeenCalledWith(["a+b", "%E0%A4%A"])
   })
})

// Split view (two-pane desktop): jsdom has no matchMedia, so initSplit() seeds model.split from
// body.srr-split: stamping the class before boot() drives every split branch. The class MUST
// come off in afterEach — every other suite in this file depends on narrow mode.
describe("split view (body.srr-split)", () => {
   const reader = () => document.querySelector(".srr-reader") as HTMLElement
   const listPane = () => document.querySelector(".srr-list") as HTMLElement
   const prevBtn = () => document.querySelector(".srr-prev") as HTMLButtonElement
   const nextBtn = () => document.querySelector(".srr-next") as HTMLButtonElement

   beforeEach(() => document.body.classList.add("srr-split"))
   afterEach(() => {
      document.body.classList.remove("srr-split")
      // clearAllMocks resets calls, not mockReturnValue — pin the default back
      // (the stateful-currentChron describes below do the same). Resetting HERE
      // rather than at the end of a case matters: a failing assertion skips the
      // rest of its body, so an in-body reset would leak the mock into every
      // case after it and turn one real failure into a cascade.
      seedCursor(-1)
      nav.isSearchFilter.mockReturnValue(false)
      nav.allUnread.mockReturnValue(0)
      nav.listAnchor.mockImplementation(async () => M?.cursor().chron ?? -1)
      nav.isMember.mockReturnValue(true)
      data.db.feeds = {} as unknown as import("./data").State["feeds"]
   })

   it("keeps both panes visible when an article opens, without force-disabling prev/next", async () => {
      await boot()
      nav.fromHash.mockResolvedValue(showFeed({ has_left: true, has_right: true }))
      hashTo("#2")
      await flush()
      expect(reader().hasAttribute("hidden")).toBe(false)
      expect(listPane().hasAttribute("hidden")).toBe(false) // narrow showReader would hide it
      expect(prevBtn().disabled).toBe(false) // render() set them from has_left/has_right…
      expect(nextBtn().disabled).toBe(false) // …and nothing re-disabled them
   })

   it("returning to the list keeps the open article beside it, and hides it when none is open", async () => {
      await boot()
      // An article is on screen (per the mocked nav) — the reader pane stays.
      // The landing seeds the cursor as nav does, INSIDE the landing: a flush
      // that saw a painted reader with no cursor would be "mounted, not live",
      // and the restingPane effect would paint the placeholder over it.
      nav.fromHash.mockImplementation(async () => {
         seedCursor(2)
         return showFeed({ has_left: true, has_right: true })
      })
      hashTo("#2")
      await flush()
      hashTo("#!news")
      await flush()
      expect(document.body.classList.contains("srr-view-list")).toBe(true)
      expect(listPane().hasAttribute("hidden")).toBe(false)
      expect(reader().hasAttribute("hidden")).toBe(false)
      expect(prevBtn().disabled).toBe(false)
      expect(nextBtn().disabled).toBe(false)
      // No article on screen (-1): the pane RESTS rather than blanking — two
      // thirds of a desktop window with nothing in it (and dead arrows) read as
      // a broken app, so the reader's own directed empty panel stands in until
      // the first open.
      seedCursor(-1)
      hashTo("#!other")
      await flush()
      expect(reader().hasAttribute("hidden")).toBe(false)
      expect(reader().classList.contains("srr-reader-empty")).toBe(true)
      expect(reader().querySelector(".srr-list-empty")).not.toBeNull()
      // Armed off the placeholder's has_right: "Tap Next to start reading" has
      // to be a true sentence.
      expect(nextBtn().disabled).toBe(false)
      // The LIST still owns the surface: a resting paint is not a navigation,
      // so it must not pull focus into the reader region.
      expect(document.activeElement).not.toBe(reader().querySelector(".srr-content"))
   })

   it("paints the resting panel at the list's first paint, not after its fill", async () => {
      let finish!: () => void
      list.show.mockImplementationOnce(async (_anchorNow?: boolean, onInteractive?: () => void) => {
         onInteractive?.()
         await new Promise<void>((r) => (finish = r))
      })
      await boot() // jsdom has no matchMedia: initSplit seeds model.split from the class beforeEach stamped
      expect(nav.restingState).toHaveBeenCalled()
      finish()
      await flush()
   })

   // Every caller that re-derives the reader's chrome does so BECAUSE the pane
   // went stale, and under split the pane is on screen whichever surface has
   // focus. reader.ts gated the WRITE on the reader holding focus, so the chrome
   // was derived and thrown away whenever the list held focus — defeating all
   // four callers at once. `nav.chromeOf` being called is not the assertion:
   // it always was. What must land is the DOM.
   it("writes the re-derived reader chrome while the LIST surface has focus", async () => {
      await boot()
      nav.fromHash.mockImplementation(async () => {
         seedCursor(2) // as nav does, inside the landing
         return showFeed({ has_left: true, has_right: true, right_count: 13 })
      })
      hashTo("#2")
      await flush()
      hashTo("#!news") // the LIST takes focus; the article stays in the pane
      await flush()
      expect(nextBtn().disabled).toBe(false)

      // Mark-all-read's shape: nothing is unread ahead any more.
      nav.chromeOf.mockReturnValue(chrome({ has_left: false, has_right: false, right_count: 0 }))
      seedUnreadOnly(true)
      pickerHooks()!.onToggleShowRead()
      await flush()
      expect(nextBtn().disabled).toBe(true)
      expect(prevBtn().disabled).toBe(true)
      expect(document.querySelector(".srr-next-count")!.textContent).toBe("0")
   })

   // readerLive() reads el.article.hidden (via reader.hasArticle), and the
   // single-surface layout sets that flag on the list — so the question was being
   // asked of a pane still marked hidden by the layout being left. It answered
   // "nothing here" for a reader holding a perfectly good article, and the
   // resting paint destroyed it: read something, go back to the list, drag the
   // window under 1000px and back, and it was replaced by "Not started".
   it("keeps the article when the list surface re-enters split from the narrow layout", async () => {
      await boot()
      nav.fromHash.mockImplementation(async () => {
         seedCursor(2) // as nav does, inside the landing
         return showFeed({ has_left: true, has_right: true })
      })
      hashTo("#2")
      await flush()
      const title = document.querySelector(".srr-title")!.textContent

      // Narrow: the single-surface list hides the article (and disables its nav).
      await setSplit(false)
      hashTo("#!news")
      await flush()
      expect(reader().hasAttribute("hidden")).toBe(true)

      // …and back. The article must survive, not be replaced by the resting panel.
      await setSplit(true)
      hashTo("#!other")
      await flush()
      expect(reader().hasAttribute("hidden")).toBe(false)
      expect(reader().classList.contains("srr-reader-empty")).toBe(false)
      expect(document.querySelector(".srr-title")!.textContent).toBe(title)
   })

   // Under split the reader never leaves the screen, so Escape back into it is a
   // FOCUS change. Routing it through nav.goTo re-rendered the article that was
   // already there — tearing down its DOM and scrolling it back to the top — so
   // glancing at the list and returning threw away your place in a long article
   // that had been visible the whole time.
   it("re-entering the reader on the article it already shows is a focus change, not a render", async () => {
      await boot()
      nav.fromHash.mockResolvedValue(showFeed({ has_left: true, has_right: true }))
      // Before the render: the MOUNTED chron is stamped as the article paints.
      seedCursor(2)
      hashTo("#2")
      await flush()
      hashTo("#!news") // the LIST takes focus; the article stays in the pane
      await flush()
      const mounted = document.querySelector(".srr-content")!.firstElementChild
      expect(mounted).not.toBeNull()

      nav.goTo.mockClear()
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }))
      await flush()
      expect(document.body.classList.contains("srr-view-list")).toBe(false)
      expect(nav.goTo).not.toHaveBeenCalled()
      // Node IDENTITY: a re-render replaces the content host's children.
      expect(document.querySelector(".srr-content")!.firstElementChild).toBe(mounted)
   })

   // A focus change still has to move the URL. It is what a copied link shares
   // and what a reload restores from, and skipping it left both naming the LIST
   // — Escape, Escape, reload landed on an empty resting pane instead of the
   // article that had been on screen throughout.
   it("publishes the article hash on a focus-only re-entry", async () => {
      await boot()
      nav.fromHash.mockResolvedValue(showFeed({ has_left: true, has_right: true }))
      seedCursor(2)
      hashTo("#2")
      await flush()
      hashTo("#!news")
      await flush()

      nav.publishHash.mockClear()
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }))
      await flush()
      expect(nav.goTo).not.toHaveBeenCalled() // still not a render…
      expect(nav.publishHash).toHaveBeenCalled() // …but the URL followed the surface
   })

   // The row tap is the OTHER affordance for "put this article on the reader",
   // and it went straight to nav.goTo — so clicking the row the pane was already
   // showing re-rendered it and threw the scroll to the top, while Escape on the
   // same article kept your place. Two ways to do one thing, disagreeing.
   it("a row tap on the article the pane already shows is a focus change too", async () => {
      await boot()
      nav.fromHash.mockResolvedValue(showFeed({ has_left: true, has_right: true }))
      seedCursor(2)
      hashTo("#2")
      await flush()
      hashTo("#!news")
      await flush()
      const mounted = document.querySelector(".srr-content")!.firstElementChild

      const openRow = list.setup.mock.calls[0][1] as (chron: number) => void
      nav.goTo.mockClear()
      openRow(2)
      await flush()
      expect(nav.goTo).not.toHaveBeenCalled()
      expect(document.querySelector(".srr-content")!.firstElementChild).toBe(mounted)
      expect(document.body.classList.contains("srr-view-list")).toBe(false)

      // …and a tap on any OTHER row is still a real navigation.
      openRow(9)
      await flush()
      expect(nav.goTo).toHaveBeenCalledWith(9)
   })

   // The ★ set has TWO paints on screen at once here — the row's star and the
   // reader's save button — and each toggle path used to repaint only its own,
   // on the premise that the other re-derives "when you return to it". Under
   // split there is no return: the toolbar and the row sat asserting opposite
   // things about one article, and a second toggle then composed them into a
   // state neither showed.
   it("a save from the reader re-derives the pane's stars", async () => {
      await boot()
      nav.fromHash.mockResolvedValue(showFeed({ has_left: true, has_right: true }))
      seedCursor(2)
      hashTo("#2")
      await flush()

      list.refresh.mockClear()
      ;(document.querySelector(".srr-save") as HTMLButtonElement).click()
      await flush()
      expect(nav.toggleSaved).toHaveBeenCalledWith(2)
      // refresh() is the whole re-derive: stars, aria, and in the ★ Saved lane
      // dropping the row the un-save just took out of the lane.
      expect(list.refresh).toHaveBeenCalled()
   })

   it("a ★ written anywhere re-derives the reader's save button — for the article it shows", async () => {
      await boot()
      nav.fromHash.mockResolvedValue(showFeed({ has_left: true, has_right: true }))
      seedCursor(2)
      hashTo("#2")
      await flush()
      const save = document.querySelector(".srr-save") as HTMLButtonElement
      try {
         nav.isSaved.mockImplementation((c: number) => c === 9)
         M!.saved.set([9]) // some other row's star — the button describes chron 2
         expect(save.classList.contains("srr-saved")).toBe(false)
         nav.isSaved.mockImplementation((c: number) => c === 2)
         M!.saved.set([9, 2])
         expect(save.classList.contains("srr-saved")).toBe(true)
         expect(save.getAttribute("aria-pressed")).toBe("true")
      } finally {
         nav.isSaved.mockImplementation(() => false)
      }
   })

   // ★ and Keep unread ride the masthead's kicker line (D97 addendum 2), out of
   // the floating controls: ★ moved, so its click and `b` still save the
   // article on screen, and Keep unread toggles that article's read flag —
   // `u`'s act while it is read, read again while it is kept unread.
   it("★ on the kicker line saves the article on screen, by a click and by `b`", async () => {
      await boot()
      nav.fromHash.mockResolvedValue(showFeed({ has_left: true, has_right: true }))
      seedCursor(2)
      hashTo("#2")
      await flush()
      const save = document.querySelector(".srr-save") as HTMLButtonElement
      expect(save.closest(".srr-article-actions")).not.toBeNull()
      expect(save.closest(".srr-toolbar")).toBeNull()
      expect(save.disabled).toBe(false)
      save.click()
      expect(nav.toggleSaved).toHaveBeenCalledTimes(1)
      expect(nav.toggleSaved).toHaveBeenLastCalledWith(2)
      expect(save.classList.contains("srr-saved")).toBe(true) // the mock saved it: the effect repainted
      expect(save.getAttribute("aria-pressed")).toBe("true")
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "b", bubbles: true }))
      expect(nav.toggleSaved).toHaveBeenCalledTimes(2)
   })

   it("Keep unread follows the article's read flag and toggles it: kept unread, then read again", async () => {
      await boot()
      nav.fromHash.mockResolvedValue(showFeed({ has_left: true, has_right: true }))
      seedCursor(2)
      hashTo("#2")
      await flush()
      const keep = document.querySelector(".srr-keep-unread") as HTMLButtonElement
      try {
         // Landed, so read: the toggle is armed and not pressed.
         expect(keep.disabled).toBe(false)
         expect(keep.getAttribute("aria-pressed")).toBe("false")
         expect(nav.isShownRead).toHaveBeenLastCalledWith(2)
         // A press keeps it unread: `u`'s act, and the overlay's move repaints it.
         nav.markRead.mockClear()
         nav.markRead.mockImplementationOnce(() => {
            nav.isShownRead.mockReturnValue(false)
            bumpRead()
         })
         keep.click()
         expect(nav.markRead.mock.calls).toEqual([[2, false]])
         expect(keep.getAttribute("aria-pressed")).toBe("true")
         // A press again reads it.
         nav.markRead.mockImplementationOnce(() => {
            nav.isShownRead.mockReturnValue(true)
            bumpRead()
         })
         keep.click()
         expect(nav.markRead.mock.calls).toEqual([
            [2, false],
            [2, true],
         ])
         expect(keep.getAttribute("aria-pressed")).toBe("false")
         // `u`, the mark menu or another device moving the flag moves the toggle too.
         nav.isShownRead.mockReturnValue(false)
         bumpRead()
         expect(keep.getAttribute("aria-pressed")).toBe("true")
      } finally {
         nav.isShownRead.mockImplementation(() => true)
      }
   })

   // The READ half of the same seam, and the one the ★ fix missed. A row swipe's
   // mark-read moves the frontier the pane's pending pill counts against, but
   // list.refresh() re-derives only the ROWS — so the pill kept its pre-swipe
   // number beside rows that had visibly changed, and the tab badge with it.
   // Measured in Chrome at 1280: reading #5 with "25 ›", swipe a newer row read,
   // rows drop to 24 unread and the pill still says 25, for good. Narrow only
   // ever hid it: re-entering the reader re-derived both.
   it("a row swipe's mark-read re-derives the pane's pill and the unread badge", async () => {
      await boot()
      nav.fromHash.mockResolvedValue(showFeed({ has_left: true, has_right: true, right_count: 25 }))
      seedCursor(2)
      hashTo("#2")
      await flush()
      expect(document.querySelector(".srr-next-count")!.textContent).toBe("25")

      // The swipe consumed one of them.
      nav.chromeOf.mockReturnValue(chrome({ has_left: true, has_right: true, right_count: 24 }))
      nav.allUnread.mockReturnValue(24)
      bumpRead() // the swipe's mark, as readstate publishes it
      await flush()
      expect(document.querySelector(".srr-next-count")!.textContent).toBe("24")
      expect(document.title).toContain("(24)")
   })

   // …but landing somewhere NEW is a real navigation and must still render. The
   // guard is the MOUNTED chron, not model.cursor: the list moves that cursor too.
   it("still renders when the cursor has moved off the article the pane shows", async () => {
      await boot()
      nav.fromHash.mockResolvedValue(showFeed({ has_left: true, has_right: true }))
      seedCursor(2)
      hashTo("#2") // the pane mounts chron 2…
      await flush()
      hashTo("#!news")
      await flush()
      seedCursor(7) // …and the list stepped the shared cursor off it
      nav.goTo.mockClear()
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }))
      await flush()
      expect(nav.goTo).toHaveBeenCalledWith(7)
   })

   // The resting pane's Next is the "start reading" affordance its own copy
   // advertises, and nav.restingState builds that panel for a cursor of -1. But
   // the pane only exists beside a list that has ALREADY seeded the shared cursor
   // at its anchor, so a nav.right() step landed one past it: the panel offered
   // the backlog and opened its second article, marking the first read behind you.
   it("starts reading AT the highlighted article from the resting pane, not past it", async () => {
      await boot()
      seedCursor(-1)
      hashTo("#!news")
      await flush()
      expect(reader().classList.contains("srr-reader-empty")).toBe(true)
      expect(nextBtn().disabled).toBe(false)

      // The list's anchor seed lands: the shared cursor now names the top unread.
      seedCursor(4)
      nav.right.mockClear()
      nav.goTo.mockClear()
      nextBtn().click()
      await flush()
      expect(nav.right).not.toHaveBeenCalled() // would have opened chron 5
      expect(nav.goTo).toHaveBeenCalledWith(4)
   })

   // The keyboard's → (and `d`) is the same affordance. Under split a reader-side
   // lane switch lands the placeholder with the reader focused, and the list's
   // rebuild has seeded the shared cursor at the lane's anchor, so a nav.right()
   // from stepRight would open the SECOND article: stepRight shares
   // startOrStepRight with the Next click.
   it("keyboard → from a split placeholder opens the highlighted article too", async () => {
      await boot()
      nav.fromHash.mockResolvedValue({ ...showFeed({ has_right: true }), placeholder: true })
      hashTo("#0") // the reader surface on a lane entry's placeholder, Next armed
      await flush()
      expect(document.body.classList.contains("srr-view-list")).toBe(false)
      expect(reader().classList.contains("srr-reader-empty")).toBe(true)
      seedCursor(4) // the list's anchor seed
      nav.right.mockClear()
      nav.goTo.mockClear()
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowRight", bubbles: true, cancelable: true }))
      await flush()
      expect(nav.right).not.toHaveBeenCalled() // would have opened chron 5
      expect(nav.goTo).toHaveBeenCalledWith(4)
   })

   // …and a placeholder in the READER surface is NOT the opposite case, though it
   // was routed as one on the premise that "pos is -1 (nav.switchFilter put it
   // there), so a →-step resolves the first match itself". Under split the list
   // has already seeded that cursor for the new lane, so right() stepped one PAST
   // its first unread and consumed it: measured in Chrome, switching to a
   // never-opened lane from the reader's filter button and pressing Next once
   // opened the lane's SECOND article, dropped the pill by two and left the first
   // marked read behind you. Both panels are the same panel; "the pane holds no
   // article" is the whole test.
   it("starts reading AT the highlighted article from a reader-surface placeholder too", async () => {
      await boot()
      nav.fromHash.mockResolvedValue({ ...showFeed({ has_right: true }), placeholder: true })
      hashTo("#0") // a POSITIONED hash routes to the reader surface
      await flush()
      expect(document.body.classList.contains("srr-view-list")).toBe(false)
      expect(reader().classList.contains("srr-reader-empty")).toBe(true)
      // The list's rebuild for the new lane seeds the shared cursor at its anchor.
      seedCursor(4)
      nav.right.mockClear()
      nav.goTo.mockClear()
      nextBtn().click()
      await flush()
      expect(nav.right).not.toHaveBeenCalled() // would have opened chron 5
      expect(nav.goTo).toHaveBeenCalledWith(4)
   })

   // Off split the premise HOLDS — there is no list on screen to seed the cursor,
   // so a placeholder's Next resolves the first match itself and must keep
   // stepping. The split gate is what keeps the two apart.
   // …and off split too, since a split-to-narrow crossing keeps the seed the
   // list left beside the placeholder: nav.right() from it would open the
   // SECOND article. The gate is "the surface holds no article" on every layout.
   it("starts reading AT the seeded article from a narrow placeholder too", async () => {
      await boot()
      await setSplit(false)
      nav.fromHash.mockResolvedValue({ ...showFeed({ has_right: true }), placeholder: true })
      hashTo("#0")
      await flush()
      expect(reader().classList.contains("srr-reader-empty")).toBe(true)
      seedCursor(4)
      nav.right.mockClear()
      nav.goTo.mockClear()
      nextBtn().click()
      await flush()
      expect(nav.right).not.toHaveBeenCalled()
      expect(nav.goTo).toHaveBeenCalledWith(4)
   })

   // The pane keeps its article while a query changes under it (a query is a list
   // presentation mode, not a landing) — but its arrows and pill went on
   // describing the filter that was replaced. Next stayed armed for a lane that
   // no longer existed, and pressing it raised the raw internal "no right match"
   // in the error dialog.
   it("re-derives the pane's chrome when the list switches to a search filter", async () => {
      await boot()
      nav.fromHash.mockImplementation(async () => {
         seedCursor(2) // as nav does, inside the landing
         return showFeed({ has_left: true, has_right: true, right_count: 25 })
      })
      // A live pane's chrome effect re-projects after the landing and on the
      // incidental setCursor/lane moves below (a real navigation wouldn't leave
      // the count stale either) — arm the mock to agree with the landing.
      nav.chromeOf.mockReturnValue(chrome({ has_left: true, has_right: true, right_count: 25 }))
      hashTo("#2")
      await flush()
      hashTo("#!news")
      await flush()
      expect(nextBtn().disabled).toBe(false)
      expect(document.querySelector(".srr-next-count")!.textContent).toBe("25")

      // Entering search: the query matches nothing, so the pane's Next is dead.
      nav.isSearchFilter.mockReturnValue(true)
      nav.chromeOf.mockReturnValue(chrome({ has_left: false, has_right: false, right_count: 0 }))
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "/", bubbles: true, cancelable: true }))
      await flush()
      expect(nextBtn().disabled).toBe(true)
      expect(document.querySelector(".srr-next-count")!.textContent).toBe("0")
   })

   // …and on EVERY query change, not just on entering search. A single
   // re-derive at entry would freeze the empty-query answer — Next dead — over
   // every query typed after it, which is the same staleness pointing the other
   // way. (Enter applies straight through; the 200ms debounce rides "input".)
   it("re-derives the pane's chrome on every query change, not just at search entry", async () => {
      await boot()
      nav.fromHash.mockResolvedValue(showFeed({ has_left: true, has_right: true, right_count: 25 }))
      // A live pane's chrome effect re-projects after the landing and on the
      // incidental lane move below — arm the mock to agree with the landing.
      nav.chromeOf.mockReturnValue(chrome({ has_left: true, has_right: true, right_count: 25 }))
      seedCursor(2)
      hashTo("#2")
      await flush()
      hashTo("#!news")
      await flush()
      expect(document.querySelector(".srr-next-count")!.textContent).toBe("25")

      nav.isSearchFilter.mockReturnValue(true)
      // A query WITH hits: the pane keeps its article, but its arrows point into
      // the hit set now — 15 ahead, nothing behind.
      nav.chromeOf.mockReturnValue(chrome({ has_left: false, has_right: true, right_count: 15 }))
      const input = document.querySelector(".srr-search-input") as HTMLInputElement
      input.value = "sport"
      input.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }))
      await flush()
      expect(document.querySelector(".srr-next-count")!.textContent).toBe("15")
      expect(prevBtn().disabled).toBe(true)
      expect(nextBtn().disabled).toBe(false)
   })

   it("brings the list cursor along after a guarded navigation — split only", async () => {
      await boot()
      list.followCursor.mockClear()
      nav.fromHash.mockImplementationOnce(async () => {
         seedCursor(2)
         return showFeed()
      })
      hashTo("#2")
      await flush()
      expect(list.followCursor).toHaveBeenCalled()
      // Narrow: the same navigation must NOT touch the hidden list.
      await setSplit(false)
      list.followCursor.mockClear()
      nav.fromHash.mockImplementationOnce(async () => {
         seedCursor(3)
         return showFeed()
      })
      hashTo("#3")
      await flush()
      expect(list.followCursor).not.toHaveBeenCalled()
   })

   // A store refresh has TWO cues (the reader's pending-pill pulse, the list's
   // "N new" pill) and the pre-split code picked one by `view`. Under split both
   // surfaces are on screen, so both are owed — and the list half is the one
   // that mattered: while you read (the normal split state) a whole fetch cycle
   // landed with the always-visible pane showing neither a new row nor a pill.
   it("reconciles BOTH panes after a store refresh, whichever surface has focus", async () => {
      await boot("#2") // reader surface
      nav.fromHash.mockResolvedValue(showFeed({ has_right: true, right_count: 2 }))
      hashTo("#5")
      await flush()
      seedCursor(5)
      list.onStoreGrown.mockClear()
      nav.chromeOf.mockClear()
      publishStore(true) // refresh.ts's publish after nav reconciled
      await flush()
      expect(list.onStoreGrown).toHaveBeenCalledTimes(1) // the pane grows…
      expect(nav.chromeOf).toHaveBeenCalled() // …and the reader's chrome re-derives
   })

   // The readerChrome effect's gate is the record's readerLive, NOT
   // readerMounted: under split the reader is mounted beside a RESTING panel too,
   // and the list has already seeded the cursor there — so a readerMounted gate
   // would write the cursor article's arrows and pill over the resting panel.
   it("keeps a projected chrome off the resting panel after a store refresh", async () => {
      await boot()
      expect(reader().classList.contains("srr-reader-empty")).toBe(true)
      seedCursor(4) // the list's anchor seed
      nav.chromeOf.mockReturnValue(chrome({ has_left: true, has_right: true, right_count: 9 }))
      publishStore(true)
      await flush()
      expect(prevBtn().disabled).toBe(true)
      expect(document.querySelector(".srr-next-count")!.textContent).not.toBe("9")
   })

   // Same shape, read-state half: another tab's mark changes what is read, and
   // the pane is on screen showing those rows.
   it("re-derives the pane's rows when the read state moves while the reader has focus", async () => {
      await boot("#2")
      hashTo("#5")
      await flush()
      seedCursor(5)
      list.refresh.mockClear()
      bumpRead() // another tab's mark, as readstate publishes it
      await flush()
      expect(list.refresh).toHaveBeenCalled()
   })

   // The row cursor IS the reader's article under split (list.followCursor), and
   // the reader's ‹ › sit enabled on both surfaces — so ←/→ must step the
   // article, not walk a second list-only cursor that leaves the two panes
   // naming different articles.
   it("steps the reader with ←/→ from the LIST surface when the pane is live", async () => {
      await boot()
      nav.fromHash.mockImplementation(async () => {
         seedCursor(2) // as nav does, inside the landing
         return showFeed({ has_left: true, has_right: true })
      })
      hashTo("#2")
      await flush()
      hashTo("#!news") // back to the list surface, article still in the pane
      await flush()
      list.moveSelection.mockClear()
      nav.right.mockClear()
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowRight", bubbles: true }))
      await flush()
      expect(nav.right).toHaveBeenCalled()
      expect(list.moveSelection).not.toHaveBeenCalled()
   })

   // A lane picked from the LIST surface re-filters the list. The pane beside it
   // RESTS: nothing lands and nothing is marked (shown means read, D79; D33's
   // follow-up landing is gone). A pane with nothing open is the restingPane
   // effect's, which paints the new lane's placeholder. A pane still showing an
   // article of the lane just left is rested by the command itself
   // (restPaneOnLaneChange: the placeholder, cursor -1), so the pane never names
   // an article the lane lacks; a pane whose article the new lane still holds
   // keeps it (RDR-27).
   describe("a lane pick rests the pane", () => {
      // The pane must really HOLD an article — the follow-up asks the reader,
      // not model.cursor (which the list moves too), so these open one for real.
      const withArticleOpen = async () => {
         await boot()
         nav.fromHash.mockImplementation(async () => {
            seedCursor(20) // as nav does, inside the landing
            return showFeed({ has_left: true, has_right: true })
         })
         hashTo("#20")
         await flush()
         // …then back to the LIST surface with the article still in the pane:
         // picker.onSelect routes a pick by `view`, and this describe drives the
         // LIST half. (The reader half is switchFilter's own placeholder landing;
         // see "a lane picked from the READER surface" below.)
         hashTo("#!news")
         await flush()
         // The follow-up asks the READER whether a real article is mounted.
         expect(reader().hasAttribute("hidden")).toBe(false)
         expect(reader().classList.contains("srr-reader-empty")).toBe(false)
      }

      it("rests a pane showing another lane's article: the placeholder, the cursor on the lane's anchor, nothing lands", async () => {
         await withArticleOpen() // the pane shows chron 20
         nav.isMember.mockReturnValue(false) // the new lane does not hold it
         nav.listAnchor.mockResolvedValue(40) // the new lane's anchor
         nav.goTo.mockClear()
         nav.last.mockClear()
         pickerHooks()!.onSelect("42")
         await flush()
         expect(nav.goTo).not.toHaveBeenCalled()
         expect(nav.last).not.toHaveBeenCalled()
         // The seat the list's rebuild declined while the pane was live: the
         // highlight names what Next will open.
         expect(nav.select).toHaveBeenLastCalledWith(40, 7)
         expect(nav.select).not.toHaveBeenCalledWith(-1, -1)
         expect(reader().classList.contains("srr-reader-empty")).toBe(true)
         expect(document.body.classList.contains("srr-view-list")).toBe(true)
      })

      it("keeps a pane whose article the new lane still holds", async () => {
         await withArticleOpen()
         nav.isMember.mockReturnValue(true)
         nav.goTo.mockClear()
         nav.last.mockClear()
         pickerHooks()!.onSelect("42")
         await flush()
         expect(nav.goTo).not.toHaveBeenCalled()
         expect(nav.last).not.toHaveBeenCalled()
         expect(reader().classList.contains("srr-reader-empty")).toBe(false)
         expect(nav.select).not.toHaveBeenCalledWith(-1, -1)
      })

      // Resting the pane is the PANE catching up with a lane change made on the
      // list, not a trip to the reader: the surface stays the list, and the hash
      // stays the `#!tokens` entry goToList pushed (no landing rewrites it).
      it("keeps the LIST surface and its list hash", async () => {
         await withArticleOpen()
         nav.isMember.mockReturnValue(false)
         nav.tokensSuffix.mockReturnValue("!42")
         pickerHooks()!.onSelect("42")
         await flush()
         expect(document.body.classList.contains("srr-view-list")).toBe(true)
         const pushed = (history.pushState as unknown as { mock: { calls: unknown[][] } }).mock.calls
         expect(pushed[pushed.length - 1][2]).toBe("#!42")
         expect(localStorage.getItem("srr-hash")).toBe("#!42")
         // …and the pane is resting, not hidden.
         expect(reader().hasAttribute("hidden")).toBe(false)
         expect(reader().classList.contains("srr-reader-empty")).toBe(true)
      })

      // Browser back/forward onto ANOTHER lane's list entry is the same pick made
      // by history instead of the picker: the pane rests the same way.
      it("a list hash reached by history rests the pane like a pick, keeping the list surface", async () => {
         await withArticleOpen()
         nav.isMember.mockReturnValue(false)
         nav.tokensSuffix.mockReturnValue("!sport")
         nav.listAnchor.mockResolvedValue(40)
         nav.goTo.mockClear()
         nav.last.mockClear()
         hashTo("#!sport")
         await flush()
         expect(nav.goTo).not.toHaveBeenCalled()
         expect(nav.last).not.toHaveBeenCalled()
         expect(nav.select).toHaveBeenLastCalledWith(40, 7)
         expect(reader().classList.contains("srr-reader-empty")).toBe(true)
         expect(document.body.classList.contains("srr-view-list")).toBe(true)
      })

      // Back onto the SAME lane's list entry is Escape made by history: route()
      // re-applies that lane (under unread-only its bounds now sit past the
      // article just read), but the pane keeps its article, exactly as Escape does.
      it("a list hash for the lane already applied never rests the pane", async () => {
         await withArticleOpen() // on #!news
         nav.isMember.mockReturnValue(false) // the re-applied lane no longer holds 20
         nav.goTo.mockClear()
         nav.last.mockClear()
         hashTo("#!news")
         await flush()
         expect(nav.goTo).not.toHaveBeenCalled()
         expect(nav.last).not.toHaveBeenCalled()
         expect(nav.select).not.toHaveBeenCalledWith(-1, -1)
         expect(reader().classList.contains("srr-reader-empty")).toBe(false)
      })

      it("a list hash reached by history whose lane still holds the article leaves the pane alone", async () => {
         await withArticleOpen()
         nav.isMember.mockReturnValue(true)
         nav.goTo.mockClear()
         nav.last.mockClear()
         hashTo("#!sport")
         await flush()
         expect(nav.goTo).not.toHaveBeenCalled()
         expect(nav.last).not.toHaveBeenCalled()
         expect(nav.select).not.toHaveBeenCalledWith(-1, -1)
         expect(reader().classList.contains("srr-reader-empty")).toBe(false)
      })

      // A pane with nothing open is the restingPane effect's: a pick repaints its
      // placeholder for the new lane, and nothing lands.
      it("a lane pick leaves the resting pane resting: nothing lands", async () => {
         await boot()
         expect(reader().classList.contains("srr-reader-empty")).toBe(true) // resting: nothing open
         nav.listAnchor.mockResolvedValue(9)
         nav.goTo.mockClear()
         nav.last.mockClear()
         nav.restingState.mockClear()
         pickerHooks()!.onSelect("42")
         await flush()
         expect(nav.goTo).not.toHaveBeenCalled()
         expect(nav.last).not.toHaveBeenCalled()
         expect(nav.restingState).toHaveBeenCalled()
         expect(reader().classList.contains("srr-reader-empty")).toBe(true)
         expect(document.body.classList.contains("srr-view-list")).toBe(true)
      })

      it("a list hash for the lane already applied leaves the pane resting", async () => {
         await boot()
         nav.listAnchor.mockResolvedValue(9)
         nav.goTo.mockClear()
         nav.last.mockClear()
         hashTo("#!") // the lane already applied, beside a pane with nothing open
         await flush()
         expect(nav.goTo).not.toHaveBeenCalled()
         expect(nav.last).not.toHaveBeenCalled()
         expect(reader().classList.contains("srr-reader-empty")).toBe(true)
      })

      it("an empty lane leaves a resting pane resting: the resting panel answers it", async () => {
         await boot()
         nav.listAnchor.mockResolvedValue(-1)
         nav.goTo.mockClear()
         nav.last.mockClear()
         nav.restingState.mockClear()
         pickerHooks()!.onSelect("42")
         await flush()
         expect(nav.goTo).not.toHaveBeenCalled()
         expect(nav.last).not.toHaveBeenCalled()
         expect(nav.restingState).toHaveBeenCalled()
         expect(reader().classList.contains("srr-reader-empty")).toBe(true)
      })

      // A query is typed WHILE reading: a pane that followed it would jump on
      // every keystroke, so it stays where it is, member of the result or not.
      it("a search lane is exempt: a query never moves the pane", async () => {
         await withArticleOpen()
         nav.isMember.mockReturnValue(false)
         nav.isSearchFilter.mockReturnValue(true)
         nav.goTo.mockClear()
         nav.last.mockClear()
         hashTo("#!q%3Acon")
         await flush()
         expect(nav.goTo).not.toHaveBeenCalled()
         expect(nav.last).not.toHaveBeenCalled()
         expect(nav.select).not.toHaveBeenCalledWith(-1, -1)
         expect(reader().classList.contains("srr-reader-empty")).toBe(false)
      })

      // The placeholder is a request (the lane's first page). When it fails the
      // pane is left as it is: the list asked the same question and reports its
      // own failure with its Retry, which a second popup here would replace.
      // Nothing escapes: every caller runs the rest un-awaited.
      it("a placeholder request that fails leaves the pane alone, and nothing escapes", async () => {
         const escaped: unknown[] = []
         const onEscape = (e: unknown) => void escaped.push(e)
         process.on("unhandledRejection", onEscape)
         try {
            await withArticleOpen()
            nav.isMember.mockReturnValue(false)
            nav.restingState.mockRejectedValueOnce(new Error("GET /api/list: 500"))
            nav.goTo.mockClear()
            nav.last.mockClear()
            pickerHooks()!.onSelect("42")
            await flush()
            await flush()
            expect(nav.goTo).not.toHaveBeenCalled()
            expect(nav.last).not.toHaveBeenCalled()
            expect(nav.select).not.toHaveBeenCalledWith(-1, -1)
            expect(reader().classList.contains("srr-reader-empty")).toBe(false)
            expect($popup().open).toBe(false)
            expect(escaped).toEqual([])
         } finally {
            process.off("unhandledRejection", onEscape)
         }
      })

      it("leaves the pane alone in the narrow layout", async () => {
         await withArticleOpen()
         await setSplit(false)
         nav.isMember.mockReturnValue(false)
         nav.goTo.mockClear()
         nav.last.mockClear()
         pickerHooks()!.onSelect("42")
         await flush()
         expect(nav.goTo).not.toHaveBeenCalled()
         expect(nav.last).not.toHaveBeenCalled()
         expect(nav.select).not.toHaveBeenCalledWith(-1, -1)
      })
   })

   // A pick made while the READER holds focus goes through nav.switchFilter,
   // which lands on the new lane's not-started placeholder (D79: a lane entry
   // shows no article, Next opens its first). The pane shows what it answered,
   // and app.ts adds no follow-up.

   describe("a lane picked from the READER surface", () => {
      const readingWhenPicked = async () => {
         await boot()
         nav.fromHash.mockResolvedValue(showFeed({ has_left: true, has_right: true }))
         hashTo("#20") // the READER surface keeps focus — no trip back to the list
         await flush()
         seedCursor(20)
         expect(document.body.classList.contains("srr-view-list")).toBe(false)
      }

      it("is switchTokens's own placeholder landing: no follow-up lands the pane", async () => {
         await readingWhenPicked()
         nav.switchTokens.mockResolvedValue({ ...showFeed({ has_right: true, right_count: 2 }), placeholder: true })
         nav.listAnchor.mockResolvedValue(9)
         nav.goTo.mockClear()
         nav.last.mockClear()
         pickerHooks()!.onSelect("42")
         await flush()
         expect(nav.switchTokens).toHaveBeenCalledWith(["42"])
         expect(nav.goTo).not.toHaveBeenCalled()
         expect(nav.last).not.toHaveBeenCalled()
         expect(reader().classList.contains("srr-reader-empty")).toBe(true)
         expect(nextBtn().disabled).toBe(false) // armed with the lane's backlog
      })

      // Caught-up / empty lanes answer a placeholder, and "All caught up" is the
      // RIGHT panel there: nav.last would open something already read.
      it("leaves a caught-up lane on its placeholder", async () => {
         await readingWhenPicked()
         nav.switchTokens.mockResolvedValue({ ...showFeed({ has_right: false }), placeholder: true })
         nav.listAnchor.mockResolvedValue(9)
         nav.goTo.mockClear()
         nav.last.mockClear()
         pickerHooks()!.onSelect("42")
         await flush()
         expect(nav.goTo).not.toHaveBeenCalled()
         expect(nav.last).not.toHaveBeenCalled()
         expect(reader().classList.contains("srr-reader-empty")).toBe(true)
      })

      // The W/S keymap and the two-finger cycle are the same lane change through
      // a different door: the same single landing.
      it("the W/S filter cycle is the same single landing", async () => {
         await readingWhenPicked()
         nav.getFilterEntries.mockReturnValue(["", "news", "sport"])
         nav.cycleFilter.mockResolvedValue(showFeed({ has_right: true }))
         nav.goTo.mockClear()
         document.dispatchEvent(new KeyboardEvent("keydown", { key: "s", bubbles: true, cancelable: true }))
         await flush()
         expect(nav.cycleFilter).toHaveBeenCalled()
         expect(nav.goTo).not.toHaveBeenCalled()
      })
   })

   // The loading veil dims the ARTICLE, which is the reader's own cue. Under
   // split the list renders constantly beside a reader that is not loading at
   // all, and the shared class dimmed that live article to 25% (and killed its
   // pointer events) on every one of those renders.
   it("does not dim the live pane while the LIST is loading", async () => {
      await boot()
      nav.fromHash.mockResolvedValue(showFeed({ has_left: true, has_right: true }))
      hashTo("#2")
      await flush()
      seedCursor(2)
      let dimmedDuringListRender: boolean | null = null
      list.show.mockImplementationOnce(async () => {
         dimmedDuringListRender = document.body.classList.contains("srr-loading-reader")
      })
      hashTo("#!news")
      await flush()
      expect(dimmedDuringListRender).toBe(false)
   })

   // A Show-read flip or a frontier gesture made from the LIST surface shifts the
   // bounds the READER's arrows and pending pill are derived from — and under
   // split that reader is on screen, so leaving it un-derived left a next-count
   // that no longer matched the lane.
   it("re-derives the live pane's chrome when the bounds shift from the list surface", async () => {
      await boot()
      nav.fromHash.mockImplementation(async () => {
         seedCursor(2) // as nav does, inside the landing
         return showFeed({ has_left: true, has_right: true })
      })
      hashTo("#2")
      await flush()
      hashTo("#!news") // list surface, article still in the pane
      await flush()
      nav.chromeOf.mockClear()
      list.reconcile.mockClear()
      pickerHooks()!.onToggleShowRead()
      await flush()
      expect(list.reconcile).toHaveBeenCalledWith(true) // the pane rebuilds…
      expect(nav.chromeOf).toHaveBeenCalled() // …and the reader's chrome re-derives
   })

   // …and with NOTHING in the pane the list keeps its own row stepping: there is
   // no article to step, and the resting panel is not a cursor.
   it("keeps the list's row stepping when the split pane is resting", async () => {
      await boot()
      seedCursor(-1)
      list.moveSelection.mockClear()
      nav.right.mockClear()
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowRight", bubbles: true }))
      await flush()
      expect(list.moveSelection).toHaveBeenCalledWith("newer")
      expect(nav.right).not.toHaveBeenCalled()
   })

   // The scroller follows the BREAKPOINT and nothing else: keyed on model.split
   // alone, so a focus change never swaps it (or resets the controls' scroll baseline).
   it("swaps the list's scroller on a breakpoint crossing, never on a focus change", async () => {
      await boot()
      list.setScroller.mockClear()
      nav.fromHash.mockResolvedValue(showFeed())
      hashTo("#2") // focus → reader
      await flush()
      hashTo("#!news") // focus → list
      await flush()
      expect(list.setScroller).not.toHaveBeenCalled()
      await setSplit(false)
      expect(list.setScroller).toHaveBeenCalledTimes(1)
   })

   // A resting paint that lands during a guarded landing would paint over the
   // article about to arrive. model.rendering holds it off (plan D4).
   it("holds the resting paint off while a guarded landing is in flight", async () => {
      await boot()
      const model = await import("./model")
      nav.restingState.mockClear()
      let land!: (o: unknown) => void
      nav.fromHash.mockImplementationOnce(() => new Promise((r) => (land = r)))
      hashTo("#2")
      await flush()
      model.paneHidden.set(true) // a layout input moves mid-landing
      await flush()
      expect(nav.restingState).not.toHaveBeenCalled()
      land(showFeed({ has_left: true }))
      await flush()
      expect(nav.restingState).not.toHaveBeenCalled() // the landing took focus
      expect(reader().classList.contains("srr-reader-empty")).toBe(false)
   })

   it("repaints the resting pane when the lane changes beside it", async () => {
      await boot()
      const model = await import("./model")
      nav.restingState.mockClear()
      model.laneTokens.set(["news"])
      await flush()
      expect(nav.restingState).toHaveBeenCalledTimes(1)
   })

   // A reader-surface placeholder is the normal lane-entry state now (D79): its
   // pill and Next arming re-derive from the same inputs the split pane's do,
   // through the same resting paint (renderResting: no focus grab, no title, no
   // scroll). Inverts plan D4's "never paints over a reader-surface placeholder".
   it("repaints a reader-surface placeholder's chrome when the read state moves", async () => {
      await boot()
      nav.fromHash.mockResolvedValue({ ...showFeed({ has_right: true }), placeholder: true })
      hashTo("#0")
      await flush()
      expect(document.body.classList.contains("srr-view-list")).toBe(false)
      nav.restingState.mockClear()
      bumpRead()
      await flush()
      expect(nav.restingState).toHaveBeenCalled()
      expect(reader().classList.contains("srr-reader-empty")).toBe(true)
      expect(document.body.classList.contains("srr-view-list")).toBe(false) // focus stayed on the reader
   })

   // Before the layout record, showList/showReader both closed the picker, so
   // an open overlay closed on a breakpoint crossing along with everything
   // else. onSplitChange's replacement body (relayoutPane) dropped that call —
   // an open picker silently survived a crossing instead. A crossing is a
   // surface-changing gesture like Escape or a filter pick, both of which
   // close it too.
   //
   // setSplit() (used throughout this describe block) writes model.split
   // directly and so never runs split.ts's onSplitChange listeners — those
   // fire only from a REAL matchMedia "change" event (split.test.ts's own
   // idiom). This case stubs matchMedia to capture that listener and fires it
   // for real, the only way to exercise app.ts's onSplitChange callback body.
   //
   // The crossing must land with FOCUS ON THE READER: relayoutPane's list
   // branch (focus === "list") runs showList(), which closes the picker on
   // its own and would pass even with the fix reverted — a false negative.
   // The reader branch never calls showList/showReader, so it is the one
   // case that actually isolates onSplitChange's own picker.close() call.
   it("closes an open picker on a breakpoint crossing", async () => {
      let fire: ((e: { matches: boolean }) => void) | null = null
      vi.stubGlobal("matchMedia", (query: string) => {
         if (query === "print") return { matches: false, addEventListener: () => {} }
         return {
            matches: true,
            addEventListener: (_: string, fn: (e: { matches: boolean }) => void) => {
               fire = fn
            },
         }
      })
      try {
         await boot()
         nav.fromHash.mockResolvedValue(showFeed({ has_left: true, has_right: true }))
         hashTo("#2") // focus → reader
         await flush()
         picker.close.mockClear()
         fire!({ matches: false })
         expect(picker.close).toHaveBeenCalled()
      } finally {
         vi.unstubAllGlobals()
      }
   })

   it("a real crossing into split re-seats the cursor before any paint reads it, and re-lays out the pane", async () => {
      stubBreakpoint(true)
      const probedAt: number[] = []
      try {
         await boot()
         nav.fromHash.mockImplementationOnce(async () => {
            seedCursor(2)
            return showFeed()
         })
         hashTo("#2")
         await flush()
         crossSplit(false)
         M!.focus.set("list") // the narrow LIST holds focus…
         seedCursor(9) // …and has claimed the cursor (a search rebuild seats it on its newest hit)
         await flush()
         nav.chromeOf.mockImplementation(() => {
            probedAt.push(seeded.cursor.chron)
            return null
         })
         nav.select.mockClear()
         list.followCursor.mockClear()
         list.show.mockClear()
         picker.close.mockClear()
         crossSplit(true)
         await flush()
         expect(nav.select).toHaveBeenCalledWith(2, expect.any(Number)) // the pane keeps its article
         expect(probedAt).toEqual([2]) // the chrome projected once, for the pane's article, never the list's row
         expect(list.followCursor).not.toHaveBeenCalled() // the crossing's rebuild is relayoutPane's…
         expect(list.show).toHaveBeenCalledTimes(1) // …which rebuilds the list pane once
         expect(picker.close).toHaveBeenCalled()
      } finally {
         // Leave model.split narrow again before the stub comes off: this test's
         // app.ts instance and its effects outlive the case (vi.resetModules()
         // only clears the import cache, it doesn't dispose subscriptions), so a
         // stale model.split left true would have the describe's own afterEach
         // (seedCursor(-1), a plain model write) re-trigger this instance's
         // initLayout effect and re-stamp body.srr-split — every other suite in
         // this file depends on narrow mode once this describe is done.
         crossSplit(false)
         vi.unstubAllGlobals()
         nav.chromeOf.mockReturnValue(null)
      }
   })

   it("boots a list hash under split with the pane resting", async () => {
      nav.listAnchor.mockResolvedValue(4)
      await boot("#!news")
      expect(nav.goTo).not.toHaveBeenCalled()
      expect(nav.last).not.toHaveBeenCalled()
      expect(nav.restingState).toHaveBeenCalled()
      expect(reader().classList.contains("srr-reader-empty")).toBe(true)
      expect(document.body.classList.contains("srr-view-list")).toBe(true)
   })

   it("a crossing into split with the list focused leaves the pane resting", async () => {
      stubBreakpoint(false)
      try {
         await boot("#!news")
         nav.listAnchor.mockResolvedValue(4)
         nav.goTo.mockClear()
         nav.restingState.mockClear()
         crossSplit(true)
         await flush()
         await flush()
         expect(nav.goTo).not.toHaveBeenCalled()
         expect(nav.last).not.toHaveBeenCalled()
         expect(nav.restingState).toHaveBeenCalled()
         expect(reader().classList.contains("srr-reader-empty")).toBe(true)
         expect(document.body.classList.contains("srr-view-list")).toBe(true)
      } finally {
         crossSplit(false)
         vi.unstubAllGlobals()
      }
   })

   // An instance change (a restore) leaves the reader holding an article of the
   // replaced database; its id names another article now (design §4.3, RDR-30).
   // nav clears the cursor on it — by hand here, the mock being no nav.
   const changeInstanceClearingCursor = () => {
      data.instance.mockReturnValue("inst-2")
      M!.instance.set("inst-2")
      seedCursor(-1)
   }

   it("a crossing after a narrow instance change re-seats no cursor from the replaced instance", async () => {
      stubBreakpoint(false)
      try {
         await boot()
         nav.fromHash.mockImplementationOnce(async () => {
            seedCursor(2)
            return showFeed()
         })
         hashTo("#2")
         await flush()
         M!.focus.set("list")
         changeInstanceClearingCursor()
         await flush()
         nav.select.mockClear()
         crossSplit(true)
         await flush()
         expect(nav.select).not.toHaveBeenCalled()
         expect(seeded.cursor.chron).toBe(-1)
      } finally {
         crossSplit(false)
         vi.unstubAllGlobals()
      }
   })

   it("an instance change beside a live pane leaves it resting, even once the list claims the cursor", async () => {
      await boot()
      await setSplit(true)
      nav.fromHash.mockImplementationOnce(async () => {
         seedCursor(2)
         return showFeed()
      })
      hashTo("#2")
      await flush()
      M!.focus.set("list") // the list holds the keyboard; the article stays live in the pane
      changeInstanceClearingCursor()
      seedCursor(9) // the new instance's list seeds its anchored row
      await flush()
      expect((await import("./layout")).layout().readerLive).toBe(false)
      expect(reader().classList.contains("srr-reader-empty")).toBe(true) // the resting panel, not the old article
   })
})

// The reader's programmatic scroll-to-top on every render must ALSO resync the
// controls' scroll baseline (gestures.resetScroll), so the floating controls
// arrive full size instead of keeping the previous article's compact state —
// the reader can't rely on the scrollTo(0,0) scroll event firing (it doesn't
// when already at y=0, and mobile coalesces / mis-reads it).
describe("reader render — the controls' scroll reset (resetScroll)", () => {
   // The reader's reset is its own surface's: under split a landing must not
   // restore the list pane's compacted row (spec §4, per pane).
   it("restores the reader's controls when an article is rendered", async () => {
      await boot()
      gestures.resetScroll.mockClear()
      hashTo("#2")
      await flush()
      expect(document.querySelector(".srr-reader")!.hasAttribute("hidden")).toBe(false) // reader shown
      expect(gestures.resetScroll).toHaveBeenCalledWith("reader")
      expect(gestures.resetScroll).not.toHaveBeenCalledWith("list")
   })

   // …and the list's, after its own programmatic scrolls (list.setup's scroll
   // pair), is the list's: the reading column's controls stay as they are. A
   // jump resets them; a trim's or a prepend's compensation is no jump and
   // only rebases them (D97 follow-up), so a long list scrolled down stays
   // compact across its page-ins.
   it("the list's programmatic scroll resets the list's controls only; its compensation only rebases them", async () => {
      await boot()
      const scroll = list.setup.mock.calls.at(-1)?.[2] as { reset: () => void; rebase: () => void }
      gestures.resetScroll.mockClear()
      gestures.rebaseScroll.mockClear()
      scroll.reset()
      expect(gestures.resetScroll).toHaveBeenCalledExactlyOnceWith("list")
      expect(gestures.rebaseScroll).not.toHaveBeenCalled()
      scroll.rebase()
      expect(gestures.rebaseScroll).toHaveBeenCalledExactlyOnceWith("list")
      expect(gestures.resetScroll).toHaveBeenCalledOnce()
   })

   // A crossing swaps the list's scroller and moves both surfaces: the reset
   // names none, so both start over.
   it("a breakpoint crossing resets both surfaces", async () => {
      await boot()
      gestures.resetScroll.mockClear()
      await setSplit(true)
      try {
         await flush()
         expect(gestures.resetScroll).toHaveBeenCalledWith()
      } finally {
         document.body.classList.remove("srr-split")
      }
   })

   it("restores them again on each subsequent navigation", async () => {
      await boot()
      hashTo("#2")
      await flush()
      gestures.resetScroll.mockClear()
      hashTo("#3") // step to the next article
      await flush()
      expect(gestures.resetScroll).toHaveBeenCalled()
   })

   it("restores them on the directed empty-state (placeholder) render too", async () => {
      await boot()
      nav.fromHash.mockResolvedValue(showFeed({ placeholder: true, has_right: false }))
      gestures.resetScroll.mockClear()
      hashTo("#5")
      await flush()
      // Placeholder path (renderEmptyReader) — still must restore the controls.
      expect(gestures.resetScroll).toHaveBeenCalledWith("reader")
   })
})

describe("next pill pending count", () => {
   const countEl = () => document.querySelector(".srr-next-count") as HTMLElement
   const nextBtn = () => document.querySelector(".srr-next") as HTMLButtonElement

   it("shows the pending digits and folds the count into the accessible name", async () => {
      await boot()
      nav.fromHash.mockResolvedValue(showFeed({ has_right: true, right_count: 12 }))
      hashTo("#5")
      await flush()
      expect(countEl().textContent).toBe("12")
      expect(nextBtn().getAttribute("aria-label")).toBe("Next article — 12 remaining")
      expect(nextBtn().title).toContain("12 remaining")
   })

   it("caps the digits at 999+ like the picker badges", async () => {
      await boot()
      nav.fromHash.mockResolvedValue(showFeed({ has_right: true, right_count: 4321 }))
      hashTo("#5")
      await flush()
      expect(countEl().textContent).toBe("999+")
      // The accessible name keeps the exact figure — the cap is a width concern.
      expect(nextBtn().getAttribute("aria-label")).toBe("Next article — 4321 remaining")
   })

   it("hides the digits only on an unknown (-1) count", async () => {
      await boot()
      nav.fromHash.mockResolvedValue(showFeed({ has_right: true, right_count: -1 }))
      hashTo("#5")
      await flush()
      expect(countEl().textContent).toBe("") // degraded probe: pill works, digits hidden
      expect(nextBtn().getAttribute("aria-label")).toBe("Next article")
   })

   it("shows an explicit 0 on the disabled pill at the last article — nothing ahead, said out loud", async () => {
      await boot()
      nav.fromHash.mockResolvedValue(showFeed({ has_right: false, right_count: 0 }))
      hashTo("#5")
      await flush()
      expect(nextBtn().disabled).toBe(true)
      expect(countEl().textContent).toBe("0")
      expect(nextBtn().getAttribute("aria-label")).toBe("Next article — 0 remaining")
   })

   it("clears stale digits when the placeholder renders", async () => {
      await boot()
      nav.fromHash.mockResolvedValue(showFeed({ has_right: true, right_count: 3 }))
      hashTo("#5")
      await flush()
      expect(countEl().textContent).toBe("3")

      nav.fromHash.mockResolvedValue(
         showFeed({ placeholder: true, article: { f: 0, a: 0, p: 0, t: "(no matching articles)", l: "", c: "" } }),
      )
      hashTo("#6")
      await flush()
      expect(countEl().textContent).toBe("")
   })
})

describe("reader placeholder — directed empty state (no matching articles)", () => {
   it("mounts the shared empty state, hides the article chrome, and disables prev/next/save", async () => {
      await boot()
      nav.fromHash.mockResolvedValue(
         showFeed({ placeholder: true, article: { f: 0, a: 0, p: 0, t: "(no matching articles)", l: "", c: "" } }),
      )
      hashTo("#5")
      await flush()

      const reader = document.querySelector(".srr-reader") as HTMLElement
      expect(reader.hasAttribute("hidden")).toBe(false) // reader surface is shown
      // The list's directed empty state is mounted in the content area instead of a
      // bare title + empty body.
      expect(emptyState.emptyStateEl).toHaveBeenCalled()
      expect(reader.querySelector(".srr-content .srr-list-empty")).not.toBeNull()
      // Chrome hidden (no stray "[DELETED]" source for the synthetic feed 0), and
      // the bare placeholder title is cleared.
      expect(reader.classList.contains("srr-reader-empty")).toBe(true)
      expect((document.querySelector(".srr-title") as HTMLElement).textContent).toBe("")
      // Nothing to step to, save or keep unread.
      expect((document.querySelector(".srr-prev") as HTMLButtonElement).disabled).toBe(true)
      expect((document.querySelector(".srr-next") as HTMLButtonElement).disabled).toBe(true)
      expect((document.querySelector(".srr-save") as HTMLButtonElement).disabled).toBe(true)
      expect((document.querySelector(".srr-keep-unread") as HTMLButtonElement).disabled).toBe(true)
      expect((document.querySelector(".srr-keep-unread") as HTMLButtonElement).getAttribute("aria-pressed")).toBe(
         "false",
      )
   })

   it("keeps Next armed (enabled + the pill's count) on a placeholder with articles ahead", async () => {
      // A placeholder nav arms (has_right + the pill's count, design §7.5):
      // reading starts with a →/D/click/swipe from right here — the placeholder
      // must NOT force a detour through the list.
      await boot()
      nav.fromHash.mockResolvedValue(
         showFeed({
            placeholder: true,
            has_right: true,
            right_count: 7,
            article: { f: 0, a: 0, p: 0, t: "(no matching articles)", l: "", c: "" },
         }),
      )
      hashTo("#5")
      await flush()

      expect(emptyState.emptyStateEl).toHaveBeenCalledWith()
      const next = document.querySelector(".srr-next") as HTMLButtonElement
      expect(next.disabled).toBe(false)
      expect((document.querySelector(".srr-next-count") as HTMLElement).textContent).toBe("7")
      // Prev/save/keep unread stay dead — nothing behind, nothing to save or keep.
      expect((document.querySelector(".srr-prev") as HTMLButtonElement).disabled).toBe(true)
      expect((document.querySelector(".srr-save") as HTMLButtonElement).disabled).toBe(true)
      expect((document.querySelector(".srr-keep-unread") as HTMLButtonElement).disabled).toBe(true)
      // The armed button really starts reading: a click on a surface holding no
      // article opens the lane's landing (enterReader → listAnchor → goTo), never
      // a step from a cursor the list may have seeded.
      nav.listAnchor.mockResolvedValue(9)
      nav.goTo.mockResolvedValue(showFeed({ article: { f: 1, a: 9, p: 0, t: "First", l: "", c: "<p>hi</p>" } }))
      next.click()
      await flush()
      expect(nav.goTo).toHaveBeenCalledWith(9)
      expect(nav.right).not.toHaveBeenCalled()
   })

   it("clears the empty-state marker when a real article renders next", async () => {
      await boot()
      nav.fromHash.mockResolvedValue(
         showFeed({ placeholder: true, article: { f: 0, a: 0, p: 0, t: "(no matching articles)", l: "", c: "" } }),
      )
      hashTo("#5")
      await flush()
      expect((document.querySelector(".srr-reader") as HTMLElement).classList.contains("srr-reader-empty")).toBe(true)

      nav.fromHash.mockResolvedValue(showFeed({ article: { f: 1, a: 0, p: 0, t: "Real", l: "", c: "<p>hi</p>" } }))
      hashTo("#6")
      await flush()
      const reader = document.querySelector(".srr-reader") as HTMLElement
      expect(reader.classList.contains("srr-reader-empty")).toBe(false)
      expect(reader.querySelector(".srr-list-empty")).toBeNull()
      expect((document.querySelector(".srr-title") as HTMLElement).textContent).toBe("Real")
   })

   it("moves focus into the visible content, not the hidden heading", async () => {
      // The empty state hides the whole title row; focus must land on .srr-content instead.
      await boot()
      nav.fromHash.mockResolvedValue(
         showFeed({ placeholder: true, article: { f: 0, a: 0, p: 0, t: "(no matching articles)", l: "", c: "" } }),
      )
      hashTo("#5")
      await flush()
      expect(document.activeElement).toBe(document.querySelector(".srr-content"))
   })
})

describe("reader titleless feeds (Telegram-style: title duplicates the body)", () => {
   it("flags the reader titleless and points the ↗ permalink at the article link", async () => {
      await boot()
      // Feed 7 is flagged nt (its titles duplicate the content lead).
      data.db.feeds = { 7: { nt: true } } as unknown as import("./data").State["feeds"]
      nav.fromHash.mockResolvedValue(
         showFeed({ article: { f: 7, a: 0, p: 0, t: "Dup line", l: "http://example.com/p/7", c: "<p>Dup line</p>" } }),
      )
      hashTo("#7")
      await flush()
      const reader = document.querySelector(".srr-reader") as HTMLElement
      expect(reader.classList.contains("srr-reader-titleless")).toBe(true)
      // The ↗ beside the kicker is the permalink (D132), titleless or not.
      expect((document.querySelector(".srr-open-original") as HTMLAnchorElement).getAttribute("href")).toBe(
         "http://example.com/p/7",
      )
   })

   it("keeps the heading but still offers the ↗ permalink on an ordinary feed", async () => {
      await boot()
      // Feed 1 has no nt flag (absent from the map); its article carries a link.
      nav.fromHash.mockResolvedValue(
         showFeed({ article: { f: 1, a: 0, p: 0, t: "Real", l: "http://example.com/p/1", c: "<p>x</p>" } }),
      )
      hashTo("#8")
      await flush()
      const reader = document.querySelector(".srr-reader") as HTMLElement
      expect(reader.classList.contains("srr-reader-titleless")).toBe(false)
      // The ↗ is the permalink regardless of titleless; paintMasthead sets its
      // href on every linked article.
      expect((document.querySelector(".srr-open-original") as HTMLAnchorElement).getAttribute("href")).toBe(
         "http://example.com/p/1",
      )
   })

   it("moves focus into the visible content, not the hidden heading", async () => {
      // feed.nt hides the <h1>; focus must land on .srr-content instead.
      await boot()
      data.db.feeds = { 7: { nt: true } } as unknown as import("./data").State["feeds"]
      nav.fromHash.mockResolvedValue(
         showFeed({ article: { f: 7, a: 0, p: 0, t: "Dup line", l: "http://example.com/p/7", c: "<p>Dup line</p>" } }),
      )
      hashTo("#7")
      await flush()
      expect(document.activeElement).toBe(document.querySelector(".srr-content"))
   })
})

describe("reader compaction tombstone (§9.3 — expired article, no stored content)", () => {
   it("renders 'no longer stored' when the article payload is absent, keeping source + date", async () => {
      await boot()
      // `srr store compact` drops c/t/l and keeps f/a/p — the wire line has no `c`.
      nav.fromHash.mockResolvedValue(showFeed({ article: { f: 1, a: 0, p: 1700000000 } as unknown as IArticle }))
      hashTo("#42")
      await flush()
      const content = document.querySelector(".srr-content") as HTMLElement
      expect(content.querySelector(".srr-expired-note")?.textContent).toBe("This article is no longer stored")
      // It is NOT the "(no matching articles)" empty state — the reader chrome stays.
      expect(content.querySelector(".srr-list-empty")).toBeNull()
      const reader = document.querySelector(".srr-reader") as HTMLElement
      expect(reader.classList.contains("srr-reader-empty")).toBe(false)
      // Source · date still render (the masthead is intact — a sibling of [DELETED]).
      expect((document.querySelector(".srr-date") as HTMLElement).hidden).toBe(false)
   })

   it("renders normal content when the payload is present (no false tombstone)", async () => {
      await boot()
      nav.fromHash.mockResolvedValue(showFeed({ article: { f: 1, a: 0, p: 0, c: "<p>alive</p>" } as IArticle }))
      hashTo("#43")
      await flush()
      const content = document.querySelector(".srr-content") as HTMLElement
      expect(content.querySelector(".srr-expired-note")).toBeNull()
      expect(content.textContent).toContain("alive")
   })
})

// FEB2 — the backend's #enclosure injects podcast <audio controls>, so this
// path is live: before it, one swipe destroyed the element mid-episode and
// returning restarted from zero.
describe("reader media state survives prev/next", () => {
   const content = () => document.querySelector(".srr-content") as HTMLElement
   const showAt = async (chron: number, body: string) => {
      seedCursor(chron)
      nav.fromHash.mockResolvedValue(showFeed({ article: { f: 1, a: 0, p: 0, c: body } as IArticle }))
      hashTo("#" + chron)
      await flush()
   }
   const PODCAST = '<audio src="assets/aa/1.mp3" controls></audio>'

   it("restores the position of a played <audio> when you step back to the article", async () => {
      await boot()
      await showAt(1, PODCAST)
      const played = content().querySelector("audio") as HTMLMediaElement
      played.currentTime = 12.5
      played.playbackRate = 1.5

      await showAt(2, "<p>next article</p>")
      await showAt(1, PODCAST)

      const restored = content().querySelector("audio") as HTMLMediaElement
      expect(restored).not.toBe(played) // genuinely a fresh element
      // currentTime is only settable once duration is known, so the restore
      // rides loadedmetadata (jsdom's readyState stays 0, like a cold element).
      restored.dispatchEvent(new Event("loadedmetadata"))
      expect(restored.currentTime).toBe(12.5)
      expect(restored.playbackRate).toBe(1.5)
   })

   it("does not resume playback on its own — position only", async () => {
      await boot()
      await showAt(1, PODCAST)
      const played = content().querySelector("audio") as HTMLMediaElement
      played.currentTime = 30
      const play = vi.fn()
      await showAt(2, "<p>x</p>")
      await showAt(1, PODCAST)
      const restored = content().querySelector("audio") as HTMLMediaElement
      restored.play = play
      restored.dispatchEvent(new Event("loadedmetadata"))
      expect(play).not.toHaveBeenCalled()
   })

   it("remembers nothing for an untouched element (no stale seek on return)", async () => {
      await boot()
      await showAt(1, PODCAST) // never played
      await showAt(2, "<p>x</p>")
      await showAt(1, PODCAST)
      const restored = content().querySelector("audio") as HTMLMediaElement
      restored.dispatchEvent(new Event("loadedmetadata"))
      expect(restored.currentTime).toBe(0)
   })

   it("keeps each article's media separate", async () => {
      await boot()
      await showAt(1, PODCAST)
      ;(content().querySelector("audio") as HTMLMediaElement).currentTime = 5
      await showAt(2, PODCAST)
      const second = content().querySelector("audio") as HTMLMediaElement
      second.dispatchEvent(new Event("loadedmetadata"))
      expect(second.currentTime).toBe(0) // article 1's position must not leak here
   })

   // RDR-30: ids are only unique within one database. A restore reuses them,
   // so a position remembered under the old instance must not restore onto the
   // new instance's article at the same id.
   it("keys the position by instance: the same id under a new instance restores nothing", async () => {
      await boot()
      await showAt(1, PODCAST)
      ;(content().querySelector("audio") as HTMLMediaElement).currentTime = 12.5
      await showAt(2, "<p>x</p>")
      data.instance.mockReturnValue("inst-2")
      M!.instance.set("inst-2") // state.ts installed the restored database
      await showAt(1, PODCAST)
      const fresh = content().querySelector("audio") as HTMLMediaElement
      fresh.dispatchEvent(new Event("loadedmetadata"))
      expect(fresh.currentTime).toBe(0)
   })

   // RDR16 — the step past position memory: a PLAYING episode is not re-created
   // on return, it is the same live element the whole way through. This is the
   // wiring test for the render path's fixed harvest → adopt → replace → restore
   // → rehome order; the player's own behaviour lives in player.test.ts.
   it("a PLAYING episode survives prev/next as the same live element", async () => {
      await boot()
      await showAt(1, PODCAST)
      const episode = content().querySelector("audio") as HTMLMediaElement
      Object.defineProperty(episode, "paused", { value: false, configurable: true })
      episode.currentTime = 30
      // The player takes only queued episodes: queue it through its chip.
      ;(episode.nextElementSibling as HTMLButtonElement).click()
      episode.dispatchEvent(new Event("play"))

      // Step away: the element must be MOVED to the player, not destroyed.
      await showAt(2, "<p>next article</p>")
      expect(episode.parentElement).toBe(document.querySelector(".srr-player-media"))
      expect(document.querySelector(".srr-player")?.hasAttribute("hidden")).toBe(false)
      expect(episode.currentTime).toBe(30) // never reloaded, so never rewound

      // Step back: the very same node returns to its slot in the article.
      await showAt(1, PODCAST)
      expect(content().querySelector("audio")).toBe(episode)
      expect(episode.currentTime).toBe(30)
      // Back in content, it needs its controls again (sanitize.ts forces them there).
      expect(episode.hasAttribute("controls")).toBe(true)
   })

   it("harvests BEFORE adopting, so the adopted element does not shift saved indices", async () => {
      await boot()
      // Two elements: play the FIRST, leave a position on the SECOND. If adoption
      // ran before the harvest, the second's position would be saved at index 0
      // and come back on the wrong element.
      const TWO = PODCAST + '<audio src="assets/aa/2.mp3" controls></audio>'
      await showAt(1, TWO)
      const [first, second] = [...content().querySelectorAll("audio")] as HTMLMediaElement[]
      Object.defineProperty(first, "paused", { value: false, configurable: true })
      // The player takes only queued episodes: queue it through its chip.
      ;(first.nextElementSibling as HTMLButtonElement).click()
      first.dispatchEvent(new Event("play"))
      first.currentTime = 10
      second.currentTime = 99

      await showAt(2, "<p>x</p>")
      await showAt(1, TWO)

      const back = [...content().querySelectorAll("audio")] as HTMLMediaElement[]
      expect(back[0]).toBe(first) // the live one rehomed at its own index
      back[1].dispatchEvent(new Event("loadedmetadata"))
      expect(back[1].currentTime).toBe(99) // and index 1 kept index 1's position
   })

   // The read half of the FEB2 seam: a queued episode played DETACHED (its
   // article no longer mounted) resumes from the position the harvest stored,
   // through the readPosition dep app.ts wires into the player.
   it("a queued episode resumes from the position the harvest remembered", async () => {
      const proto = HTMLMediaElement.prototype
      const origPlay = proto.play
      proto.play = vi.fn().mockResolvedValue(undefined)
      try {
         await boot()
         await showAt(1, PODCAST)
         // Queue the episode via its chip, leave a listening position, step away.
         ;(content().querySelector(".srr-queue-chip") as HTMLButtonElement).click()
         const episode = content().querySelector("audio") as HTMLMediaElement
         episode.currentTime = 45
         await showAt(2, "<p>next article</p>") // harvest stores 45 for (chron 1, index 0)

         // Nothing active + a queue = the READY bar; its play button starts the
         // head detached, and it must pick up where the harvest left off.
         ;(document.querySelector(".srr-player-toggle") as HTMLButtonElement).click()
         const built = document.querySelector(".srr-player-media audio") as HTMLMediaElement
         expect(built).toBeTruthy()
         Object.defineProperty(built, "duration", { value: 3600, configurable: true })
         built.dispatchEvent(new Event("loadedmetadata"))
         expect(built.currentTime).toBe(45)
      } finally {
         proto.play = origPlay
      }
   })

   // The bar's title button names ONE article, so it must route through
   // nav.goToArticle — the exact jump — never goTo, whose filter snap showed a
   // neighboring article whenever the active lane could not address the episode
   // (the switched-tag bug: play, switch tags, click the bar title).
   it("the bar title jumps to the EXACT article that owns the episode", async () => {
      await boot()
      await showAt(1, PODCAST)
      const episode = content().querySelector("audio") as HTMLMediaElement
      Object.defineProperty(episode, "paused", { value: false, configurable: true })
      // The player takes only queued episodes: queue it through its chip.
      ;(episode.nextElementSibling as HTMLButtonElement).click()
      episode.dispatchEvent(new Event("play"))
      await showAt(2, "<p>next article</p>") // adopted — the bar is up
      nav.goTo.mockClear()
      ;(document.querySelector(".srr-player-title") as HTMLButtonElement).click()
      await flush()
      expect(nav.goToArticle).toHaveBeenCalledWith(1)
      expect(nav.goTo).not.toHaveBeenCalled()
   })

   // The exact jump can CHANGE the filter (a lane that can't address the episode
   // falls back to [ALL]) — the one player path that can exit search mode. The
   // pinned bar must re-derive with it: under split nothing else syncs it (the
   // pane never closes), so a jump out of a query left a stale bar pinned over
   // an [ALL] list.
   it("the bar title jump re-syncs the search bar after leaving search mode", async () => {
      await boot()
      await showAt(1, PODCAST)
      const episode = content().querySelector("audio") as HTMLMediaElement
      Object.defineProperty(episode, "paused", { value: false, configurable: true })
      // The player takes only queued episodes: queue it through its chip.
      ;(episode.nextElementSibling as HTMLButtonElement).click()
      episode.dispatchEvent(new Event("play"))
      await showAt(2, "<p>next article</p>")
      // The stale state under test: search mode was on when the title was
      // clicked, and the jump's landing cleared it (nav mock default: off).
      document.body.classList.add("srr-searching")
      ;(document.querySelector(".srr-player-title") as HTMLButtonElement).click()
      await flush()
      expect(document.body.classList.contains("srr-searching")).toBe(false)
   })
})

// RDR7 — content images were inert (no enlargement path at all on desktop). The
// viewer's own behavior is covered in lightbox.test.ts; what matters HERE is the
// wiring: that the reader registers it as ONE delegated listener on the content
// host, and that an open viewer takes the inputs the reader would otherwise act
// on — it is a modal over the article, not a decoration on top of it.
describe("reader image lightbox (RDR7)", () => {
   const content = () => document.querySelector(".srr-content") as HTMLElement
   const overlay = () => document.querySelector(".srr-lightbox")
   const viewerOpen = () => overlay()?.classList.contains("srr-open") === true
   const PIC = '<p>lead</p><img src="http://cdn.test/pic.png" alt="chart">'
   const esc = () =>
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }))

   const showPic = async (chron = 7) => {
      nav.fromHash.mockResolvedValue(showFeed({ article: { f: 1, a: 0, p: 0, c: PIC } as IArticle }))
      hashTo("#" + chron)
      await flush()
      const img = content().querySelector("img") as HTMLImageElement
      img.click()
      return img
   }

   // The viewer's document keydown trap is capture-phase; leaving one attached
   // would swallow the next test's keys.
   afterEach(() => (document.querySelector(".srr-lightbox-close") as HTMLButtonElement | null)?.click())

   it("opens the viewer when a bare content image is clicked", async () => {
      await boot()
      await showPic()
      expect(viewerOpen()).toBe(true)
      expect(overlay()!.querySelector("img")!.getAttribute("src")).toBe("http://cdn.test/pic.png")
   })

   it("Escape closes the viewer and does NOT also drop the reader back to the list", async () => {
      await boot()
      const img = await showPic()
      esc()
      await flush()
      expect(viewerOpen()).toBe(false)
      // app.ts's Escape toggles reader ⇄ list; the viewer's capture-phase trap is
      // what keeps that from firing under the same keypress.
      expect(document.querySelector(".srr-reader")!.hasAttribute("hidden")).toBe(false)
      expect(document.body.classList.contains("srr-view-list")).toBe(false)
      // Focus lands back on the picture the reader was looking at.
      expect(document.activeElement).toBe(img)
   })

   it("keeps the reader keymap from walking articles behind the image", async () => {
      await boot()
      await showPic()
      nav.right.mockClear()
      nav.left.mockClear()
      for (const key of ["ArrowRight", "ArrowLeft", "d", "a"])
         document.dispatchEvent(new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true }))
      expect(nav.right).not.toHaveBeenCalled()
      expect(nav.left).not.toHaveBeenCalled()
   })

   it("makes the two-finger cycle inert", async () => {
      await boot()
      await showPic()
      nav.cycleFilter.mockClear()
      // The gesture deps app passed to setupGestures — touch never goes through
      // the keydown trap, so this needs the isOpen() flag. (The reader's touch
      // prev/next is the pager's now; its own lightbox guard is pinned in the
      // pagerCommit describe below.)
      const deps = gestures.setupGestures.mock.calls[0][0] as { onCycle: (d: number) => void }
      deps.onCycle(1)
      expect(nav.cycleFilter).not.toHaveBeenCalled()
   })

   // The touch half of the same claim, now that a reader swipe is a pager drag:
   // gestures can't see the lightbox (it imports nothing), so the guard lives at
   // the commit seam — the twin of the picker case in the pagerCommit describe.
   it("makes a committed pager drag inert", async () => {
      await boot()
      await showPic()
      nav.right.mockClear()
      const commit = pagerMock.setup.mock.calls.at(-1)![0].commit as (s: "prev" | "next") => Promise<boolean>
      expect(await commit("next")).toBe(false)
      expect(nav.right).not.toHaveBeenCalled()
   })

   it("closes when the BROWSER navigates (back/forward), which the UI can't", async () => {
      await boot()
      await showPic(7)
      expect(viewerOpen()).toBe(true)
      hashTo("#8")
      await flush()
      expect(viewerOpen()).toBe(false)
   })
})

// RDR4 — `g` ships in every pack line and nothing read it, so a Spanish body
// inherited <html lang="en">: wrong screen-reader voice, wrong hyphenation, and
// an undeclared-RTL body rendered LTR.
describe("reader language stamping (the article's `g`)", () => {
   const content = () => document.querySelector(".srr-content") as HTMLElement

   it("stamps the article's language and dir=auto on the content host", async () => {
      await boot()
      nav.fromHash.mockResolvedValue(showFeed({ article: { f: 1, a: 0, p: 0, c: "<p>hola</p>", g: "es" } as IArticle }))
      hashTo("#5")
      await flush()
      expect(content().lang).toBe("es")
      expect(content().dir).toBe("auto")
   })

   // An article the writer wasn't confident about is marked language-UNKNOWN
   // (lang=""), NOT handed back to <html lang="en">. The difference is the whole
   // point: unknown suppresses `hyphens: auto`, where inheriting would hyphenate
   // possibly-non-English prose on English patterns. So assert the attribute is
   // PRESENT and empty — `.lang` alone reads "" either way and would pass if the
   // stamp regressed to removing it.
   it("marks an article of unknown language as such, rather than inheriting", async () => {
      await boot()
      nav.fromHash.mockResolvedValue(showFeed({ article: { f: 1, a: 0, p: 0, c: "<p>x</p>" } as IArticle }))
      hashTo("#6")
      await flush()
      expect(content().hasAttribute("lang")).toBe(true)
      expect(content().getAttribute("lang")).toBe("")
   })

   // The empty state is the reader's OWN copy, so here inheriting is right and
   // "unknown" is wrong — assistive tech would pick a fallback voice to read
   // "All caught up". Removing the attribute is what inherits.
   it("hands the host back to <html lang> when the empty state renders", async () => {
      await boot()
      nav.fromHash.mockResolvedValue(showFeed({ article: { f: 1, a: 0, p: 0, c: "<p>x</p>", g: "ar" } as IArticle }))
      hashTo("#7")
      await flush()
      expect(content().lang).toBe("ar")
      expect(content().dir).toBe("auto")

      nav.fromHash.mockResolvedValue(showFeed({ placeholder: true }))
      hashTo("#8")
      await flush()
      expect(content().hasAttribute("lang")).toBe(false)
      expect(content().hasAttribute("dir")).toBe(false)
   })
})

// The pager's committed drag already animated the arrival (the slide), so the
// render it triggers must not ALSO dim-and-fade — reader.setEntryTransition
// is app.ts's per-step signal bracketing the guarded call. It is CONSUMED by
// the render it was set for (see reader.ts); app.ts's finally clears it for
// the case where that render never happens at all.
describe("pager slide entry (reader.setEntryTransition)", () => {
   const content = () => document.querySelector(".srr-content") as HTMLElement
   // ONE route, and therefore exactly one render. hashTo() is worth two: jsdom
   // queues its OWN hashchange when the assignment changes the hash, on top of
   // the one the helper dispatches. That is invisible to every other case here,
   // but a flag the render CONSUMES is spent by the first of the pair — and
   // which render honors it is the whole subject below — so these cases land in
   // the reader first and then re-route the same hash by hand.
   const rerender = async () => {
      window.dispatchEvent(new Event("hashchange"))
      await flush()
   }
   // reader.ts is real (unmocked) and holds the flag as module state, so — like
   // dropdown.ts/search.ts — the live instance app.ts is driving must be fetched
   // via a post-boot dynamic import, not the file's own top-level static one
   // (boot()'s vi.resetModules() leaves those as two different module instances).
   const enterReader = async () => {
      await boot()
      hashTo("#2")
      await flush()
      // This landing's own fade is still clearing itself two frames from now —
      // drain it here so it can't land on top of an assertion below (and so it
      // can't make one pass for the wrong reason). See settleFade.
      await settleFade()
      return await import("./reader")
   }

   it("a slide-entry render never dims the content host", async () => {
      const reader = await enterReader()
      reader.setEntryTransition("slide")
      try {
         await rerender()
         // Without the flag render writes opacity:0 + translateY(6px) and clears
         // them two rAFs later; with it, nothing is ever written.
         expect(content().style.opacity).toBe("")
         expect(content().style.transform).toBe("")
      } finally {
         reader.setEntryTransition(null)
      }
   })

   // The consume is what bounds a STALE flag. app.ts's finally only runs once
   // its guarded step settles, and a pager step can chain two 30s-bounded
   // fetches — right at guard()'s BUSY_STUCK_MS, past which a DIFFERENT action
   // reclaims the stale mutex and renders while the flag still reads "slide"
   // (and a step that never settles would strand it for the life of the page).
   // So the flag must buy exactly one render, not every render until something
   // clears it — here the second landing is that unrelated render.
   it("spends the slide on the first render, so a second one fades normally", async () => {
      const reader = await enterReader()
      reader.setEntryTransition("slide")
      try {
         await rerender()
         expect(content().style.opacity).toBe("")

         // Nothing cleared the flag in between — this render is the one that
         // must NOT inherit the drag's suppression.
         await rerender()
         expect(content().style.opacity).toBe("0")
         expect(content().style.transform).toBe("translateY(6px)")
      } finally {
         reader.setEntryTransition(null)
      }
   })
})

// The seam pager.ts drives through app.ts: pager.setup's captured `commit`
// (the mocked module's one call) IS pagerCommit — the same guard(nav.left/
// right) step the keyboard uses. "Success is the cursor moved" is the whole
// contract, so these drive nav.left/right's mock to actually move
// nav.currentChron() (never hand-count calls — reader.render itself reads
// currentChron() too, at a point these tests don't want to have to track).
describe("pagerCommit — app.ts's seam to the pager", () => {
   const getCommit = () => {
      const call = pagerMock.setup.mock.calls.at(-1)
      return call![0].commit as (side: "prev" | "next") => Promise<boolean>
   }
   // Some cases below drive nav.currentChron() as stateful (mockImplementation);
   // restore the plain default so a later, unrelated test never inherits it.
   afterEach(() => seedCursor(-1))

   it("commits through the same guarded nav call the keyboard uses, and reports true once the cursor moved", async () => {
      await boot()
      hashTo("#2")
      await flush()
      seedCursor(2)
      nav.right.mockImplementationOnce(async () => {
         seedCursor(3) // resolve() commits pos only on success — this IS that commit
         return showFeed()
      })
      const ok = await getCommit()("next")
      expect(nav.right).toHaveBeenCalledTimes(1)
      expect(nav.left).not.toHaveBeenCalled()
      expect(ok).toBe(true)
   })

   it("refuses off the reader surface without ever touching nav.left/right", async () => {
      await boot() // no hash — view stays "list"
      const ok = await getCommit()("next")
      expect(ok).toBe(false)
      expect(nav.right).not.toHaveBeenCalled()
      expect(nav.left).not.toHaveBeenCalled()
   })

   it("refuses while the player VIEW is open over the reader — and Escape closes the view", async () => {
      await boot()
      // A steppable article, so the positive control at the end is meaningful
      // (with no right neighbour → would ring the edge bell instead).
      nav.fromHash.mockResolvedValue(showFeed({ has_left: true, has_right: true }))
      hashTo("#2")
      await flush()
      ;(document.querySelector(".srr-player-dock") as HTMLButtonElement).click() // open the view
      nav.right.mockClear()
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowRight", bubbles: true }))
      await flush()
      expect(nav.right).not.toHaveBeenCalled()
      expect(await getCommit()("next")).toBe(false)
      // Escape outside the view's own focus closes the view, not the reader.
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }))
      await flush()
      const model = await import("./model") // app.ts's registry (boot() reset modules)
      expect(model.focus()).toBe("reader")
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowRight", bubbles: true }))
      await flush()
      expect(nav.right).toHaveBeenCalled()
   })

   it("refuses while the picker overlay is open over the reader", async () => {
      await boot()
      hashTo("#2")
      await flush()
      picker.isOpen.mockReturnValue(true)
      const ok = await getCommit()("prev")
      expect(ok).toBe(false)
      expect(nav.left).not.toHaveBeenCalled()
      picker.isOpen.mockReturnValue(false)
   })

   it("sets the slide entry transition for the guarded step, then restores the ordinary fade afterward", async () => {
      await boot()
      hashTo("#2")
      await flush()
      await settleFade() // this landing's own fade clear must not land on an assertion below
      const content = document.querySelector(".srr-content") as HTMLElement
      seedCursor(2)
      nav.right.mockImplementationOnce(async () => {
         seedCursor(3)
         return showFeed()
      })
      await getCommit()("next")
      // The commit's own render must not dim — the drag already animated the
      // arrival (reader.ts's slide branch, the same one the previous describe
      // block pins directly).
      expect(content.style.opacity).toBe("")

      // A later, ORDINARY navigation — not through the pager — must fade again:
      // proof the flag didn't leak "slide" past the guarded step's finally.
      hashTo("#4")
      await flush()
      expect(content.style.opacity).toBe("0")
   })

   it("still clears the slide entry transition when the guarded step is refused by a busy mutex", async () => {
      await boot()
      hashTo("#2")
      await flush() // lands in the reader; mutex free again
      await settleFade() // ...and its fade clear is drained, so the assertion below owns the style
      const content = document.querySelector(".srr-content") as HTMLElement

      // Hold the mutex open with a second, stalled navigation — guard() drops
      // the pager's step (busy) without ever calling nav.right, which is the
      // ONLY way to reach pagerCommit's finally with no render in between.
      nav.fromHash.mockImplementationOnce(() => new Promise<never>(() => {}))
      hashTo("#3")
      await flush()
      nav.right.mockClear()
      const ok = await getCommit()("next")
      expect(ok).toBe(false)
      expect(nav.right).not.toHaveBeenCalled()

      // Reclaim the wedged mutex (same self-heal as "guard() — busy mutex")
      // and confirm the next render fades normally instead of the pager's
      // still-"slide" flag leaking past a busy refusal.
      try {
         vi.useFakeTimers()
         vi.setSystemTime(Date.now() + 10 * 60_000)
         nav.fromHash.mockResolvedValue(showFeed())
         hashTo("#5")
         await vi.advanceTimersByTimeAsync(0)
      } finally {
         vi.useRealTimers()
      }
      expect(content.style.opacity).toBe("0")
   })

   it("still clears the slide entry transition when the guarded step rejects", async () => {
      await boot()
      hashTo("#2")
      await flush()
      await settleFade() // this landing's own fade clear must not land on an assertion below
      const content = document.querySelector(".srr-content") as HTMLElement

      nav.right.mockRejectedValueOnce(new Error("pack fetch failed"))
      const ok = await getCommit()("next")
      expect(ok).toBe(false) // guard() swallows the rejection into the error popup

      // A later ordinary render must still fade — the finally ran despite the
      // rejection, so nothing was left stuck at "slide".
      hashTo("#4")
      await flush()
      expect(content.style.opacity).toBe("0")
   })
})

describe("reader dateline + permalink structure", () => {
   // readerDateline is mocked to a constant {text,title}; these assert app.ts's
   // render actually WIRES it into the masthead date element and shapes the permalink
   // — the integration the unit tests of readerDateline itself can't cover.
   it("wires the relative dateline into the masthead date text + hover title", async () => {
      await boot()
      nav.fromHash.mockResolvedValue(
         showFeed({ article: { f: 1, a: 0, p: 1700000000, t: "Real", l: "http://example.com/p/1", c: "<p>x</p>" } }),
      )
      hashTo("#9")
      await flush()
      const date = document.querySelector(".srr-date") as HTMLElement
      // The mock's text and title are DISTINCT strings, so a text↔title transposition
      // in the render path (el.date.textContent vs el.date.title) is caught here.
      expect(date.textContent).toBe("1h ago")
      expect(date.title).toBe("01/01/2020 00:00")
      expect(date.hidden).toBe(false)
   })

   it("hides the masthead date on an undated (p=0) article", async () => {
      await boot()
      nav.fromHash.mockResolvedValue(
         showFeed({ article: { f: 1, a: 0, p: 0, t: "Real", l: "http://example.com/p/1", c: "<p>x</p>" } }),
      )
      hashTo("#10")
      await flush()
      const date = document.querySelector(".srr-date") as HTMLElement
      expect(date.hidden).toBe(true)
      expect(date.textContent).toBe("")
   })

   it("the headline row is plain text and the ↗ is the one permalink (D132)", async () => {
      await boot()
      nav.fromHash.mockResolvedValue(
         showFeed({ article: { f: 1, a: 0, p: 1700000000, t: "Real", l: "http://example.com/p/1", c: "<p>x</p>" } }),
      )
      hashTo("#11")
      await flush()
      // A tap that misses the kicker's actions lands on text, never on a link
      // that leaves the app: the row holds no anchor, the ↗ beside it is one.
      const row = document.querySelector(".srr-title-row") as HTMLElement
      expect(row.tagName).toBe("DIV")
      expect(row.querySelectorAll("a").length).toBe(0)
      const open = document.querySelector(".srr-open-original") as HTMLAnchorElement
      expect([open.getAttribute("href"), open.hidden]).toEqual(["http://example.com/p/1", false])
   })
})

// The kicker is the source (the dateline is the byline's, D225): the
// feed's tag left it (D133), the lane capsule at the bottom naming a tag lane.
describe("reader kicker (the source, no tag)", () => {
   it("shows a tagged feed's article without its tag", async () => {
      await boot()
      data.db.feeds = { 3: { tag: "ofertas" } } as unknown as import("./data").State["feeds"]
      nav.fromHash.mockResolvedValue(showFeed({ article: { f: 3, a: 0, p: 0, t: "Deal", l: "", c: "<p>x</p>" } }))
      hashTo("#3")
      await flush()
      const kicker = document.querySelector(".srr-kicker") as HTMLElement
      expect(kicker.querySelector(".srr-desk")).toBeNull()
      expect(kicker.textContent).not.toContain("ofertas")
   })
})

// The lane capsule names the lane on both surfaces (D97): the label the
// readout and the back button's breadcrumb used to carry between them.
describe("the lane label paints the lane", () => {
   const lane = () => document.querySelector(".srr-lane") as HTMLElement
   const label = () => document.querySelector(".srr-lane-label") as HTMLElement
   const name = () => document.querySelector(".srr-lane-name") as HTMLButtonElement
   const back = () => document.querySelector(".srr-back") as HTMLButtonElement
   // clearAllMocks resets calls, not mockReturnValue: leave the next describe on All.
   afterEach(() => nav.getCurrentFilterKey.mockReturnValue(""))

   it("names a tag lane, flags it as filtered, and says what a tap does", async () => {
      // Seeded before boot: the laneLabel effect repaints on a lane/store/mount
      // move, and the mocked fromHash below never touches model.laneTokens.
      nav.getCurrentFilterKey.mockReturnValue("Sport")
      await boot()
      hashTo("#3!Sport")
      await flush()
      expect(label().textContent).toBe("Sport")
      expect(lane().classList.contains("srr-filter-on")).toBe(true)
      expect(lane().dataset.src).toBeUndefined()
      expect(name().getAttribute("aria-label")).toBe("Lane: Sport. Tap for every feed and tag")
      expect(name().title).toBe("Lane: Sport. Tap for every feed and tag")
   })

   it("names a single-feed lane by title, tinted with its source color", async () => {
      nav.getCurrentFilterKey.mockReturnValue("7")
      await boot()
      hashTo("#3!7")
      await flush()
      expect(label().textContent).toBe("Feed") // data.feedTitle mock
      expect(lane().dataset.src).toBe(String(srcColorIndex(7)))
      expect(lane().classList.contains("srr-filter-on")).toBe(true)
   })

   it("repaints a feed a refresh renamed: the memo keys on the label, not the lane alone", async () => {
      nav.getCurrentFilterKey.mockReturnValue("7")
      await boot()
      hashTo("#3!7")
      await flush()
      expect(label().textContent).toBe("Feed")
      data.feedTitle.mockReturnValue("Renamed")
      try {
         publishStore(false) // the same lane, a new snapshot: the laneLabel effect re-runs
         await flush()
         expect(label().textContent).toBe("Renamed")
         expect(name().getAttribute("aria-label")).toBe("Lane: Renamed. Tap for every feed and tag")
      } finally {
         data.feedTitle.mockReturnValue("Feed")
      }
   })

   it("reads All on the unfiltered wire, untinted and not flagged", async () => {
      // clearAllMocks resets calls, not mockReturnValue — pin the key explicitly.
      nav.getCurrentFilterKey.mockReturnValue("")
      await boot()
      hashTo("#3")
      await flush()
      expect(label().textContent).toBe("All")
      expect(lane().classList.contains("srr-filter-on")).toBe(false)
      expect(lane().dataset.src).toBeUndefined()
      expect(name().getAttribute("aria-label")).toBe("Lane: All. Tap for every feed and tag")
   })

   // The capsule repeats the relevance threshold's dots after the lane's name
   // when it is above All, and says it in the name's accessible name (D189).
   it("shows the threshold's dots after the name above All, and none at All", async () => {
      nav.getCurrentFilterKey.mockReturnValue("Sport")
      nav.minTier.mockReturnValue(2)
      try {
         await boot()
         hashTo("#3!Sport")
         await flush()
         const dots = lane().querySelector(".srr-lane-track > .srr-tier")!
         expect(label().textContent).toBe("Sport")
         expect(dots.previousElementSibling).toBe(label())
         expect([dots.querySelectorAll("i.on").length, dots.getAttribute("aria-label")]).toEqual([2, "Worth reading"])
         expect(name().getAttribute("aria-label")).toBe(
            "Lane: Sport, Relevance: Worth reading and above. Tap for every feed and tag",
         )
         nav.minTier.mockReturnValue(0)
         M?.stateRev.update((n) => n + 1) // the laneLabel effect follows the state (rprof) and the threshold
         await flush()
         expect(lane().querySelector(".srr-tier")).toBeNull()
         expect(name().getAttribute("aria-label")).toBe("Lane: Sport. Tap for every feed and tag")
      } finally {
         nav.minTier.mockReturnValue(0)
      }
   })

   it("names ★ Saved, untinted and flagged as filtered", async () => {
      nav.getCurrentFilterKey.mockReturnValue("~saved")
      await boot()
      hashTo("#3!~saved")
      await flush()
      expect(label().textContent).toBe("★ Saved")
      expect(lane().dataset.src).toBeUndefined()
      expect(lane().classList.contains("srr-filter-on")).toBe(true)
      expect(name().getAttribute("aria-label")).toBe("Lane: ★ Saved. Tap for every feed and tag")
   })

   // D84: a feed's or a tag's saved set reads `★ <scope>`; the lane is ★ Saved,
   // so the scope's feed lends the capsule no tint.
   it("names a scoped saved lane after its scope, untinted", async () => {
      nav.getCurrentFilterKey.mockReturnValue("~saved")
      nav.savedScope.mockReturnValue("7")
      try {
         await boot()
         hashTo("#3!~saved+7")
         await flush()
         expect(label().textContent).toBe("★ Feed") // data.feedTitle mock
         expect(lane().dataset.src).toBeUndefined()
         expect(lane().classList.contains("srr-filter-on")).toBe(true)
      } finally {
         nav.savedScope.mockReturnValue("")
      }
   })

   it("names a watch lane by its rule, untinted", async () => {
      nav.getCurrentFilterKey.mockReturnValue("w:hot")
      data.watchRules.mockReturnValue({ hot: 0 })
      await boot()
      hashTo("#3!w%3Ahot")
      await flush()
      expect(label().textContent).toBe("hot")
      expect(lane().dataset.src).toBeUndefined()
      expect(lane().classList.contains("srr-filter-on")).toBe(true)
   })

   it("names a scoped search by its lane, not the query", async () => {
      nav.getCurrentFilterKey.mockReturnValue("")
      nav.isSearchFilter.mockReturnValue(true)
      nav.searchScope.mockReturnValue("7")
      try {
         await boot()
         expect(label().textContent).toBe("Feed")
         expect(lane().dataset.src).toBe(String(srcColorIndex(7)))
      } finally {
         nav.isSearchFilter.mockReturnValue(false)
         nav.searchScope.mockReturnValue("")
      }
   })

   // The breadcrumb left the back button: the lane sits beside it now.
   it("leaves the back button a plain 'Back to list' on every lane", async () => {
      nav.getCurrentFilterKey.mockReturnValue("Sport")
      await boot()
      hashTo("#3!Sport")
      await flush()
      expect(back().querySelector(".srr-back-label")).toBeNull()
      expect(back().getAttribute("aria-label")).toBe("Back to list")
   })
})

// The Read pill (the phone list's right edge) carries the shown lane's unread
// count — the number the picker badges that lane with.
describe("the Read pill counts the lane's unread", () => {
   const count = () => document.querySelector(".srr-read-count") as HTMLElement
   const pill = () => document.querySelector(".srr-open-reader") as HTMLButtonElement
   // clearAllMocks resets calls, not mockReturnValue: pin the lane to All on the
   // way in (a case above leaves a tag lane), and the count to 0 on the way out.
   beforeEach(() => nav.getCurrentFilterKey.mockReturnValue(""))
   afterEach(() => {
      nav.allUnread.mockReturnValue(0)
      nav.getCurrentFilterKey.mockReturnValue("")
   })

   it("All counts every unread", async () => {
      nav.allUnread.mockReturnValue(12)
      await boot()
      expect(count().textContent).toBe("12")
      expect(pill().getAttribute("aria-label")).toBe("Start reading, 12 unread")
   })

   it("a tag, a feed and a watch lane count their own badge", async () => {
      nav.tagUnread.mockImplementation((t: string) => (t === "Sport" ? 5 : 0))
      nav.feedUnread.mockImplementation((f: number) => (f === 7 ? 3 : 0))
      nav.watchUnread.mockImplementation((r: string) => (r === "hot" ? 2 : 0))
      data.watchRules.mockReturnValue({ hot: 0 })
      try {
         for (const [key, n] of [
            ["Sport", "5"],
            ["7", "3"],
            ["w:hot", "2"],
         ]) {
            nav.getCurrentFilterKey.mockReturnValue(key)
            await boot()
            expect(count().textContent).toBe(n)
         }
      } finally {
         nav.tagUnread.mockImplementation(() => 0)
         nav.feedUnread.mockImplementation(() => 0)
         nav.watchUnread.mockImplementation(() => 0)
      }
   })

   it("follows the read state: empty, and a plain name, once the lane is read", async () => {
      nav.allUnread.mockReturnValue(4)
      await boot()
      expect(count().textContent).toBe("4")
      nav.allUnread.mockReturnValue(0)
      bumpRead() // a mark moved the overlay
      await flush()
      expect(count().textContent).toBe("")
      expect(pill().getAttribute("aria-label")).toBe("Start reading")
   })

   it("shows no count on ★ Saved or a search, which have no unread badge", async () => {
      nav.allUnread.mockReturnValue(9)
      nav.getCurrentFilterKey.mockReturnValue("~saved")
      await boot()
      expect(count().textContent).toBe("")
      nav.getCurrentFilterKey.mockReturnValue("")
      nav.isSearchFilter.mockReturnValue(true)
      try {
         await boot()
         expect(count().textContent).toBe("")
      } finally {
         nav.isSearchFilter.mockReturnValue(false)
      }
   })
})

describe("init() — foreign-hash rejection (OAuth/Access fragment)", () => {
   it("strips a foreign non-numeric boot hash and falls back to the list, never treating it as a position", async () => {
      await boot("#access_token=abc.def&state=xyz")
      // The fragment was replaced away (bare path, no '#') and routing never
      // treated it as a reader position.
      const replaced = (history.replaceState as unknown as { mock: { calls: unknown[][] } }).mock.calls.map((c) => c[2])
      expect(replaced.some((u) => typeof u === "string" && !u.includes("#"))).toBe(true)
      expect(nav.fromHash).not.toHaveBeenCalled()
   })

   it("treats a non-canonical number (a leading zero, a sign) as no position either", async () => {
      await boot("#007")
      expect(nav.fromHash).not.toHaveBeenCalled()
      expect(nav.applyFilter).toHaveBeenCalled()
   })
})

// The boot reads its hash before data.init() (a reading-position boot takes the
// reader's chrome from the first paint), but the hashchange listener only exists
// once init is done: a URL that moved while the store loaded is the one to route.
describe("init() — a hash that moves while the store loads", () => {
   it("routes the hash the URL holds when init finishes, not the one it booted with", async () => {
      let release!: () => void
      data.init.mockImplementationOnce(() => new Promise<void>((r) => (release = r)))
      const booted = boot("#!news")
      await vi.waitFor(() => expect(data.init).toHaveBeenCalled())
      window.location.hash = "#!sport" // a link, or the browser, while db.gz loads
      release()
      await booted
      await flush()
      expect(nav.applyFilter).toHaveBeenLastCalledWith(["sport"])
      expect(nav.applyFilter).not.toHaveBeenCalledWith(["news"])
   })
})

// The Settings page's addresses (D206): `#settings[/<section>
// [/<sub>]]` is the page's, never the reader's. A boot on one routes the reader
// to its stored position, then opens Settings there; the URL's moves (jsdom's
// own hashchange, with its oldURL) open it, move it, or leave it.
describe("Settings addresses", () => {
   const at = (f: { mock: { invocationCallOrder: number[] } }) => f.mock.invocationCallOrder[0]
   // A move of the URL's hash and the hashchange jsdom fires for it.
   const moveTo = async (h: string) => {
      window.location.hash = h
      await flush()
      await flush()
   }
   // A boot on `h` with no hashchange of jsdom's own in flight (a browser
   // fires none for the URL a page loads with): the URL is there first.
   const bootAt = async (h: string) => {
      await moveTo(h)
      await boot(h)
   }
   afterEach(() => {
      settingsPage.isSettingsOpen.mockReset().mockReturnValue(false)
      settingsPage.leaveSettings.mockReset().mockResolvedValue(true)
      settingsPage.isSettingsEntry.mockReset().mockReturnValue(false)
      settingsPage.isReaderReturn.mockReset().mockReturnValue(false)
   })

   it("a boot on #settings/recipes routes the reader to the stored srr-hash and opens Settings at Recipes, keeping the address", async () => {
      localStorage.setItem("srr-hash", "#2")
      // A reload: the entry is one the page wrote, kept as it is, its own
      // entries and the reader's beneath them untouched.
      settingsPage.isSettingsEntry.mockReturnValue(true)
      await bootAt("#settings/recipes")
      expect(nav.bootLanding).toHaveBeenCalledWith("2")
      expect(nav.fromHash).toHaveBeenCalledWith("2")
      expect(settingsPage.showAddress).toHaveBeenCalledTimes(1)
      // The page remembers the hash the reader booted on as the reader's.
      expect(settingsPage.showAddress).toHaveBeenCalledWith({ section: "recipes", sub: null }, "#2")
      // After the reader's first route, which wrote no hash under the address.
      expect(at(settingsPage.showAddress)).toBeGreaterThan(at(nav.fromHash))
      expect(history.replaceState).not.toHaveBeenCalled()
      expect(history.pushState).not.toHaveBeenCalled()
      expect(location.hash).toBe("#settings/recipes")
      expect(localStorage.getItem("srr-hash")).toBe("#2")
   })

   it("a bookmarked address puts the reader's stored entry beneath it; a malformed one opens Settings with no section", async () => {
      localStorage.setItem("srr-hash", "#!news")
      await bootAt("#settings/nope")
      // The entry becomes the reader's (never the bare path a foreign hash
      // gets), and the page pushes its address above it.
      expect(history.replaceState).toHaveBeenCalledWith(null, "", "#!news")
      expect(nav.applyFilter).toHaveBeenCalledWith(["news"])
      expect(settingsPage.showAddress).toHaveBeenCalledWith({ section: null, sub: null }, "#!news")
      expect(at(settingsPage.showAddress)).toBeGreaterThan(at(list.show))
      expect(localStorage.getItem("srr-hash")).toBe("#!news")
   })

   it("a hashchange to #settings/store opens Settings; a hashchange to a reader hash while open closes it (after the leave check) and routes", async () => {
      await boot("#!news")
      await flush()
      nav.applyFilter.mockClear()
      nav.fromHash.mockClear()
      await moveTo("#settings/store")
      // The hash the URL left is the reader's, beneath the address.
      expect(settingsPage.showAddress).toHaveBeenCalledWith({ section: "store", sub: null }, "#!news")
      expect(nav.applyFilter).not.toHaveBeenCalled()
      expect(nav.fromHash).not.toHaveBeenCalled()
      // Open: the leave check answers first, then the reader routes.
      settingsPage.isSettingsOpen.mockReturnValue(true)
      let answer!: (ok: boolean) => void
      settingsPage.leaveSettings.mockImplementationOnce(() => new Promise<boolean>((r) => (answer = r)))
      await moveTo("#2")
      expect(settingsPage.leaveSettings).toHaveBeenCalledTimes(1)
      expect(nav.fromHash).not.toHaveBeenCalled()
      settingsPage.isSettingsOpen.mockReturnValue(false)
      answer(true)
      await flush()
      expect(nav.fromHash).toHaveBeenCalledWith("2")
      // A check that keeps Settings routes nothing (the page pushes its
      // address back).
      await moveTo("#settings/store")
      settingsPage.isSettingsOpen.mockReturnValue(true)
      settingsPage.leaveSettings.mockResolvedValueOnce(false)
      nav.applyFilter.mockClear()
      await moveTo("#!sport")
      expect(settingsPage.leaveSettings).toHaveBeenCalledTimes(2)
      expect(nav.applyFilter).not.toHaveBeenCalled()
   })

   // Back past Settings' first entry, or Back to reading's step back, lands on
   // the entry the page opened over: the reader is still there, as it was.
   // Whether it is that entry is the page's to say (the reader's hash it
   // remembered at open), never srr-hash, which every tab shares.
   it("a step from a settings address back onto the reader's own entry routes nothing", async () => {
      await boot("#!news")
      await flush()
      // Another tab moved srr-hash meanwhile: no matter.
      localStorage.setItem("srr-hash", "#!other")
      await moveTo("#settings/feeds")
      nav.applyFilter.mockClear()
      list.show.mockClear()
      settingsPage.isReaderReturn.mockImplementation((h) => h === "#!news")
      await moveTo("#!news")
      expect(settingsPage.isReaderReturn).toHaveBeenLastCalledWith("#!news")
      expect(nav.applyFilter).not.toHaveBeenCalled()
      expect(list.show).not.toHaveBeenCalled()
      expect(localStorage.getItem("srr-hash")).toBe("#!other")
      // Any other reader hash is a route, and so is srr-hash's.
      await moveTo("#settings/feeds")
      await moveTo("#!other")
      expect(nav.applyFilter).toHaveBeenCalledWith(["other"])
      await moveTo("#settings/feeds")
      await moveTo("#!sport")
      expect(nav.applyFilter).toHaveBeenCalledWith(["sport"])
      // Not from a settings address, the page is not asked: a route.
      nav.applyFilter.mockClear()
      await moveTo("#!news")
      expect(nav.applyFilter).toHaveBeenCalledWith(["news"])
   })

   it("srr-hash is never written with a settings address", async () => {
      localStorage.setItem("srr-hash", "#2")
      await boot("#2")
      await flush()
      await moveTo("#settings/feeds")
      settingsPage.isSettingsOpen.mockReturnValue(true)
      // An instance change under Settings re-routes the reader's own position,
      // and its render under the address stores nothing.
      const onInstance = (refresh.init.mock.calls[0] as unknown as [unknown, () => void])[1]
      nav.fromHash.mockClear()
      onInstance()
      await flush()
      expect(nav.fromHash).toHaveBeenCalledWith("2")
      expect(document.querySelector(".srr-title")!.textContent).toBe("Title")
      expect(localStorage.getItem("srr-hash")).toBe("#2")
      expect(location.hash).toBe("#settings/feeds")
      // A list route under the address writes neither the URL nor srr-hash.
      localStorage.setItem("srr-hash", "#!news")
      vi.mocked(history.replaceState).mockClear()
      onInstance()
      await flush()
      expect(nav.applyFilter).toHaveBeenLastCalledWith(["news"])
      expect(history.replaceState).not.toHaveBeenCalled()
      expect(localStorage.getItem("srr-hash")).toBe("#!news")
   })
})

describe("guard() — busy mutex", () => {
   it("drops an overlapping navigation while one is in flight (fromHash runs once)", async () => {
      await boot()
      let release!: () => void
      nav.fromHash.mockImplementation(() => new Promise((r) => (release = () => r(showFeed()))))
      hashTo("#2")
      await flush()
      hashTo("#3") // arrives while #2 is still in flight → dropped by the busy guard
      await flush()
      expect(nav.fromHash).toHaveBeenCalledTimes(1)
      expect(nav.fromHash).toHaveBeenLastCalledWith("2")
      release()
      await flush()
   })

   it("self-heals a wedged mutex so a stalled navigation stops dropping later navs forever", async () => {
      await boot()
      // A navigation whose promise never settles — a fetch with no timeout that
      // stalls mid-body — leaves busy stuck true. This is the reported bug: from
      // then on every guard()-routed action (swipe/arrows/buttons) silently
      // no-ops until the page is reloaded.
      nav.fromHash.mockImplementationOnce(() => new Promise<never>(() => {}))
      hashTo("#2")
      await flush()
      expect(nav.fromHash).toHaveBeenCalledTimes(1)
      nav.fromHash.mockResolvedValue(showFeed())
      // Far past any bounded operation the held mutex is treated as stale, so a
      // fresh navigation reclaims it instead of being dropped (swipe works again).
      try {
         vi.useFakeTimers()
         vi.setSystemTime(Date.now() + 10 * 60_000)
         hashTo("#3")
         await vi.advanceTimersByTimeAsync(0)
      } finally {
         vi.useRealTimers()
      }
      expect(nav.fromHash).toHaveBeenLastCalledWith("3")
   })

   it("a stale-mutex reclaim from guardBg resets model.rendering, not just the holds set", async () => {
      // guard() takes a rendering hold via beginRendering()/endRendering(), but
      // guardBg() (the background-refresh mutex twin wired as refresh.init's
      // `exclusive` arg) never does — it has no render of its own to gate. If
      // acquire()'s stale reclaim only cleared renderingHolds and left
      // model.rendering untouched, a reclaim performed BY guardBg would leave
      // model.rendering latched true forever (nothing left to flip it back),
      // silently wedging every effect gated on rendering() until some later
      // guard()-routed navigation fixed it as a side effect of its own
      // begin/endRendering pair. This pins the fix: the reclaim resets
      // model.rendering itself, in acquire(), regardless of which caller
      // triggers it.
      await boot()
      const model = await import("./model")
      // guardBg is the function app.ts wired as refresh.init's first (and
      // only) argument.
      const guardBg = refresh.init.mock.calls[0][0] as (fn: () => Promise<void>) => Promise<boolean>

      // Wedge the mutex via a guard()-routed navigation whose promise never
      // settles — this is the one path that takes a rendering hold.
      nav.fromHash.mockImplementationOnce(() => new Promise<never>(() => {}))
      hashTo("#2")
      await flush()
      expect(model.rendering()).toBe(true)

      // Far past BUSY_STUCK_MS, a DIFFERENT caller — guardBg, not guard() —
      // reclaims the stale mutex.
      try {
         vi.useFakeTimers()
         vi.setSystemTime(Date.now() + 10 * 60_000)
         const p = guardBg(async () => {})
         await vi.advanceTimersByTimeAsync(0)
         await p
      } finally {
         vi.useRealTimers()
      }

      // The reclaim must not leave model.rendering stuck true with zero
      // outstanding holds.
      expect(model.rendering()).toBe(false)
   })

   it("guardBg() skips cleanly, touching nothing, while a LIVE (non-stale) guard() hold is in progress", async () => {
      // The inverse of the reclaim above: acquire()'s held() check must return
      // first for a hold that is merely in-flight, not stale — guardBg() has no
      // business running its background work, or resetting rendering state it
      // never held, just because something else currently holds the mutex.
      await boot()
      const model = await import("./model")
      const guardBg = refresh.init.mock.calls[0][0] as (fn: () => Promise<void>) => Promise<boolean>

      nav.fromHash.mockImplementationOnce(() => new Promise<never>(() => {}))
      hashTo("#2")
      await flush()
      expect(model.rendering()).toBe(true)

      const bgFn = vi.fn(async () => {})
      const ran = await guardBg(bgFn) // well within BUSY_STUCK_MS — a live hold

      expect(ran).toBe(false)
      expect(bgFn).not.toHaveBeenCalled()
      expect(model.rendering()).toBe(true) // untouched — not reset, still held by the live navigation
   })

   it("a paint that throws as a landing ends is reported, and the mutex is released", async () => {
      // jsdom fires a real, delayed (task-queued) "hashchange" of its own on a
      // location.hash assignment, IN ADDITION to hashTo()'s explicit dispatch.
      // The explicit one settles within a microtask drain (the mocks below have
      // no internal awaits); the delayed one only shows up across several real
      // ticks. Assert against the microtask-settled state (so the delayed
      // duplicate can't double-count a fast-resolving mock's calls), then drain
      // real ticks so the duplicate doesn't fire during a LATER test.
      const settle = async () => {
         for (let i = 0; i < 10; i++) await Promise.resolve()
      }
      const drainReal = async () => {
         for (let i = 0; i < 10; i++) await flush()
      }
      try {
         await boot()
         await setSplit(true)
         list.followCursor.mockImplementationOnce(() => {
            throw new Error("paint broke")
         })
         nav.fromHash.mockImplementationOnce(async () => {
            seedCursor(2)
            return showFeed()
         })
         hashTo("#2")
         await settle()
         expect(document.querySelector(".srr-popup-text")!.textContent).toBe("paint broke")
         await drainReal() // drain #2's delayed native duplicate before it can leak
         nav.fromHash.mockClear()
         hashTo("#3")
         await settle()
         expect(nav.fromHash).toHaveBeenCalledTimes(1) // not skipped as busy
         await drainReal() // drain #3's delayed native duplicate before it can leak
      } finally {
         // split.ts's initSplit() has no matchMedia stub in jsdom to reset from
         // on the next boot() — it reads body.srr-split BACK (see the "split
         // view" describe's own comment) — so a leftover class here reseeds
         // model.split true for every later test in the file.
         document.body.classList.remove("srr-split")
      }
   })

   // A throw out of the rendering release that paint() cannot catch — any effect
   // over model.rendering that is not a surface paint. Armed after creation, so
   // the effect's own first run is quiet; it throws once, on the next release.
   const throwOnNextRelease = () => {
      let armed = false
      const stop = S!.effect(() => {
         if (!M!.rendering() && armed) {
            armed = false
            throw new Error("release broke")
         }
      })
      armed = true
      return stop
   }

   it("a landing whose rendering release throws still frees the mutex", async () => {
      await boot()
      hashTo("#2")
      await flush()
      const commit = pagerMock.setup.mock.calls.at(-1)![0].commit as (s: "prev" | "next") => Promise<boolean>
      const stop = throwOnNextRelease()
      try {
         await expect(commit("next")).rejects.toThrow("release broke")
         nav.right.mockClear()
         await commit("next")
         expect(nav.right).toHaveBeenCalledTimes(1) // not skipped as busy
      } finally {
         stop()
      }
   })

   it("a list render whose rendering release throws at first paint is reported and frees the mutex", async () => {
      await boot()
      const stop = throwOnNextRelease()
      try {
         list.show.mockImplementationOnce(async (_anchorNow: boolean, onInteractive: () => void) => {
            await Promise.resolve() // route()'s outer hold is gone: this release is the last one
            onInteractive()
         })
         hashTo("#!news")
         await flush()
         expect(document.querySelector(".srr-popup-text")!.textContent).toBe("release broke")
         // jsdom queues a native hashchange beside hashTo()'s own dispatch (see the
         // paint-error case above): drain it before counting, count before the next.
         for (let i = 0; i < 10; i++) await flush()
         list.show.mockClear()
         hashTo("#!sports") // route() reaches list.show synchronously
         expect(list.show).toHaveBeenCalledTimes(1) // not skipped as busy
         for (let i = 0; i < 10; i++) await flush()
      } finally {
         stop()
      }
   })

   it("a stale-mutex reclaim keeps the reclaiming command's own rendering hold", async () => {
      await boot()
      nav.fromHash.mockImplementationOnce(() => new Promise<never>(() => {}))
      hashTo("#2") // wedges the mutex, holding rendering
      await flush()
      const log: boolean[] = []
      const stop = S!.effect(() => void log.push(M!.rendering()))
      let atShow: boolean[] = []
      list.show.mockImplementationOnce(async () => {
         atShow = [...log]
      })
      try {
         vi.useFakeTimers()
         vi.setSystemTime(Date.now() + 10 * 60_000)
         hashTo("#!news") // route() holds rendering, THEN renderListSurface reclaims
         await vi.advanceTimersByTimeAsync(0)
      } finally {
         vi.useRealTimers()
         stop()
      }
      // Dropping route()'s hold too flickered rendering false mid-command, and
      // every deferred paint ran against a half-applied lane.
      expect(atShow).toEqual([true])
      expect(M!.rendering()).toBe(false) // …and the command still released at its end
   })
})

describe("reader edge — margin bell", () => {
   // The default showFeed() has no left/right neighbor, so routing #2 lands on an
   // article with BOTH prev and next disabled — i.e. at both edges at once.
   it("ArrowLeft at the first article rings the bell instead of navigating", async () => {
      await boot()
      hashTo("#2")
      await flush()
      const reader = document.querySelector(".srr-reader") as HTMLElement
      expect((document.querySelector(".srr-prev") as HTMLButtonElement).disabled).toBe(true)
      nav.left.mockClear()
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowLeft", bubbles: true }))
      expect(reader.classList.contains("srr-bell-left")).toBe(true)
      expect(nav.left).not.toHaveBeenCalled()
   })

   it("ArrowRight at the last article rings the bell to the right", async () => {
      await boot()
      hashTo("#2")
      await flush()
      const reader = document.querySelector(".srr-reader") as HTMLElement
      expect((document.querySelector(".srr-next") as HTMLButtonElement).disabled).toBe(true)
      nav.right.mockClear()
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowRight", bubbles: true }))
      expect(reader.classList.contains("srr-bell-right")).toBe(true)
      expect(nav.right).not.toHaveBeenCalled()
   })
})

describe("error popup", () => {
   const popup = $popup
   const retry = () => document.querySelector(".srr-popup-retry") as HTMLButtonElement
   const fail = async (msg = "boom") => {
      nav.fromHash.mockRejectedValue(new Error(msg))
      hashTo("#5")
      await flush()
   }

   it("opens with a retry on a failed navigation, as a native modal <dialog>, focusing Retry", async () => {
      await boot()
      const modal = vi.spyOn(HTMLDialogElement.prototype, "showModal")
      await fail("pack fetch failed")
      expect(modal.mock.contexts).toEqual([popup()])
      expect(popup().open).toBe(true)
      expect(document.querySelector(".srr-popup-text")!.textContent).toBe("pack fetch failed")
      expect(retry().classList.contains("srr-hidden")).toBe(false) // retry shown (retryable error)
      expect(document.activeElement).toBe(retry())
      // A second failure while it is up rewrites it in place: still one popup.
      await fail("second")
      expect(modal).toHaveBeenCalledTimes(1)
      expect(document.querySelector(".srr-popup-text")!.textContent).toBe("second")
   })

   // A message rewritten in place (a second failure, or the session prompt
   // over an open Retry popup, where focus lands on the button that already
   // has it) moves no focus, so only a live region says it: the real markup's
   // text is one, and it names the dialog for the first show's focus move.
   it("the popup's text is an assertive live region in the real markup", () => {
      const html = readFileSync(join(dirname(fileURLToPath(import.meta.url)), "..", "index.html"), "utf8")
      const doc = new DOMParser().parseFromString(html, "text/html")
      const text = doc.querySelector("dialog.srr-popup .srr-popup-text")!
      expect([text.getAttribute("aria-live"), text.getAttribute("aria-atomic")]).toEqual(["assertive", "true"])
      expect(doc.querySelector("dialog.srr-popup")!.getAttribute("aria-labelledby")).toBe(text.id)
   })

   it("Escape closes the popup, and focus goes back where it was", async () => {
      await boot()
      const settings = document.querySelector(".srr-settings") as HTMLButtonElement
      settings.focus()
      await fail()
      expect(popup().open).toBe(true)
      escAt(retry())
      expect(popup().open).toBe(false)
      expect(popup().isConnected).toBe(true) // the skeleton's: shown again on the next error
      expect(document.activeElement).toBe(settings)
      await fail()
      escAt(document.body) // focus fallen outside it: the document guard
      expect(popup().open).toBe(false)
   })

   it("closes on a press outside its card, not on one inside it", async () => {
      await boot()
      await fail()
      press(document.querySelector(".srr-popup-card")!)
      expect(popup().open).toBe(true)
      press(popup())
      expect(popup().open).toBe(false)
   })

   // The latent bug C3 names: showError raised while a management <dialog>
   // was open landed beneath the top layer, inert. One mechanism: it stacks.
   it("an error raised while a management dialog is open lands above it; Escape closes the popup alone", async () => {
      await boot()
      const dialog = await import("./dialog") // app.ts's registry (boot() reset modules)
      const field = document.createElement("input")
      const editor = dialog.openDialog("srr-mdlg feed-editor", [field])
      field.focus()
      const modal = vi.spyOn(HTMLDialogElement.prototype, "showModal")
      M!.readerOutdated.set("This reader is older than the server (API v9, supported v2) — reload to update.")
      expect(modal.mock.contexts).toEqual([popup()])
      expect(dialog.topDialog()).toBe(popup())
      expect(document.activeElement).toBe(retry())
      escAt(retry())
      expect(popup().open).toBe(false)
      expect(editor.open).toBe(true)
      expect(dialog.topDialog()).toBe(editor)
      expect(document.activeElement).toBe(field)
   })
})

// A dialog is an overlay like the picker and the lightbox: touch input that
// starts on its backdrop and reaches the document's gesture machine must not
// drive the surface beneath it (its keys never get that far, dialog.ts).
describe("an open dialog gates the surfaces' touch input", () => {
   it("makes the two-finger cycle and a committed pager drag inert", async () => {
      await boot("#5")
      nav.getFilterEntries.mockReturnValue(["", "news", "sport"]) // something to cycle to
      const dialog = await import("./dialog") // app.ts's registry (boot() reset modules)
      const d = dialog.openDialog("srr-dialog srr-keys-dialog", [document.createElement("button")])
      nav.cycleFilter.mockClear()
      nav.right.mockClear()
      const deps = gestures.setupGestures.mock.calls[0][0] as { onCycle: (d: number) => void }
      deps.onCycle(1)
      expect(nav.cycleFilter).not.toHaveBeenCalled()
      const commit = pagerMock.setup.mock.calls.at(-1)![0].commit as (s: "prev" | "next") => Promise<boolean>
      expect(await commit("next")).toBe(false)
      expect(nav.right).not.toHaveBeenCalled()
      // The control: with the dialog gone the same cycle steps the lane.
      dialog.closeDialog(d)
      deps.onCycle(1)
      await flush()
      expect(nav.cycleFilter).toHaveBeenCalledWith(1)
   })
})

describe("list → reader — the Read pill", () => {
   it("enters the reader at the current article (the tap counterpart of Escape)", async () => {
      await boot() // list surface
      seedCursor(5)
      nav.goTo.mockClear()
      document
         .querySelector<HTMLButtonElement>(".srr-open-reader")!
         .dispatchEvent(new MouseEvent("click", { bubbles: true }))
      await flush()
      expect(nav.goTo).toHaveBeenCalledWith(5)
      expect(document.body.classList.contains("srr-view-list")).toBe(false)
      expect(document.querySelector(".srr-reader")!.hasAttribute("hidden")).toBe(false)
   })

   it("falls back to the newest article when nothing is current (currentChron < 0)", async () => {
      await boot()
      seedCursor(-1)
      nav.listAnchor.mockResolvedValue(-1)
      nav.last.mockClear()
      document
         .querySelector<HTMLButtonElement>(".srr-open-reader")!
         .dispatchEvent(new MouseEvent("click", { bubbles: true }))
      await flush()
      expect(nav.last).toHaveBeenCalled()
      expect(document.body.classList.contains("srr-view-list")).toBe(false)
   })
})

// The list-vs-reader routing in the picker's onSelect callback lives in app.ts.
// These tests pin that decision, per surface: picking from the LIST re-filters
// the list in place (selectFilter → applyFilter + goToList); picking from the
// READER stays in the reader on the picked lane's not-started placeholder (switchFilter,
// the same semantics as the W/S / two-finger filter cycle).
describe("lane picker — the lane capsule's name (both surfaces)", () => {
   const tapLaneName = () =>
      document.querySelector(".srr-lane-name")!.dispatchEvent(new MouseEvent("click", { bubbles: true }))

   it("the lane name opens the picker on the LIST", async () => {
      await boot() // boots into the list (hash "" → list surface)
      picker.open.mockClear()
      tapLaneName()
      expect(picker.open).toHaveBeenCalledTimes(1)
      // The overlay is not a view of its own — the list stays the surface under it.
      expect(document.body.classList.contains("srr-view-list")).toBe(true)
   })

   it("onSelect closes the picker and re-filters the LIST (not the reader)", async () => {
      await boot() // list surface
      nav.switchFilter.mockClear()
      nav.applyFilter.mockClear()
      picker.close.mockClear()
      pickerHooks()!.onSelect("42")
      await flush()
      expect(picker.close).toHaveBeenCalled()
      expect(nav.applyFilter).toHaveBeenCalledWith(["42"])
      // List path only — a pick must NOT take the reader path (switchTokens).
      expect(nav.switchTokens).not.toHaveBeenCalled()
      expect(nav.switchFilter).not.toHaveBeenCalled()
      expect(document.body.classList.contains("srr-view-list")).toBe(true)
      expect(list.show).toHaveBeenCalled()
      expect(document.querySelector(".srr-reader")!.hasAttribute("hidden")).toBe(true)
   })

   it("onSelect('') routes to [ALL] (empty token list)", async () => {
      await boot("#!42")
      nav.applyFilter.mockClear()
      pickerHooks()!.onSelect("")
      await flush()
      expect(nav.applyFilter).toHaveBeenCalledWith([])
   })

   // A pick is an explicit entry (design §7.2). A same-lane applyFilter keeps
   // the view (a back/forward step, RDR-27), so the pick of the lane already
   // shown says so (5f-a).
   it("a pick of the lane already shown re-enters it", async () => {
      await boot("#!42")
      nav.applyFilter.mockClear()
      pickerHooks()!.onSelect("42")
      await flush()
      expect(nav.applyFilter).toHaveBeenCalledWith(["42"], { enter: true })
   })

   it("the same lane name opens the picker over the reader", async () => {
      await boot()
      hashTo("#2")
      await flush()
      picker.open.mockClear()
      tapLaneName()
      expect(picker.open).toHaveBeenCalledTimes(1)
      // The overlay is not a view of its own — the reader stays the surface under it.
      expect(document.body.classList.contains("srr-view-list")).toBe(false)
   })

   it("onSelect from the reader stays in the reader — switchTokens, not the list path", async () => {
      await boot()
      hashTo("#2")
      await flush()
      nav.switchTokens.mockClear()
      nav.applyFilter.mockClear()
      picker.close.mockClear()
      pickerHooks()!.onSelect("42")
      await flush()
      expect(picker.close).toHaveBeenCalled()
      expect(nav.switchTokens).toHaveBeenCalledWith(["42"])
      expect(nav.applyFilter).not.toHaveBeenCalled() // no list re-filter …
      expect(document.body.classList.contains("srr-view-list")).toBe(false) // … and no surface switch
      expect(document.querySelector(".srr-reader")!.hasAttribute("hidden")).toBe(false)
   })

   it("onClose just closes the overlay — the list underneath never moved", async () => {
      await boot()
      picker.close.mockClear()
      list.show.mockClear()
      pickerHooks()!.onClose()
      expect(picker.close).toHaveBeenCalledTimes(1)
      expect(list.show).not.toHaveBeenCalled() // no re-render, no navigation
   })

   // "Show read" is the lane sheet's (D207); app.ts wires the
   // picker's onToggleShowRead hook to flip unread-only and reconcile whichever
   // surface the overlay is open over (the picker re-renders its own rows itself).
   it("onToggleShowRead over the list flips unread-only and rebuilds the list", async () => {
      await boot() // list surface
      seedUnreadOnly(false) // read shown → toggle turns unread-only on
      nav.setUnreadOnly.mockClear()
      list.reconcile.mockClear()
      pickerHooks()!.onToggleShowRead()
      await flush()
      expect(nav.setUnreadOnly).toHaveBeenCalledWith(true)
      expect(list.reconcile).toHaveBeenCalledWith(true) // visible list rebuilds now
      expect(nav.chromeOf).not.toHaveBeenCalled() // no reader on screen
   })

   it("onToggleShowRead over the reader (a real article) flips it, defers the hidden list, and re-derives the reader's chrome", async () => {
      await boot()
      hashTo("#2")
      await flush()
      seedCursor(2) // a real article on screen (not a placeholder)
      seedUnreadOnly(true) // unread-only → toggle turns it off
      nav.setUnreadOnly.mockClear()
      list.reconcile.mockClear()
      nav.chromeOf.mockClear()
      pickerHooks()!.onToggleShowRead()
      await flush()
      expect(nav.setUnreadOnly).toHaveBeenCalledWith(false)
      expect(list.reconcile).toHaveBeenCalledWith(false) // hidden list: deferred rebuild
      expect(nav.chromeOf).toHaveBeenCalledTimes(1) // reader chrome re-derives
   })

   // The lane sheet's relevance threshold takes Show read's path (D189):
   // nav moves the threshold, and a reader placeholder is re-entered.
   it("onCycleTier cycles nav's threshold; over a reader placeholder it re-enters the lane, as Show read does", async () => {
      await boot()
      nav.fromHash.mockResolvedValue({ ...showFeed(), placeholder: true }) // both of hashTo's routes
      hashTo("#2")
      await flush()
      seedCursor(-1)
      nav.reenterLane.mockClear()
      picker.close.mockClear()
      pickerHooks()!.onCycleTier()
      await flush()
      expect(nav.cycleMinTier).toHaveBeenCalledTimes(1)
      expect(nav.reenterLane).toHaveBeenCalledTimes(1)
      // The re-entry's landing renders through showReader, which would close
      // the sheet: the step is made from the open sheet, and it stays open, as
      // it does for ★ (pickerStays).
      expect(picker.close).not.toHaveBeenCalled()
   })

   // The `t` key's step is the sheet's button's (the same cycleTier): nav
   // moves the threshold, and a reader placeholder is re-entered.
   it("the T key cycles nav's threshold; over a reader placeholder it re-enters the lane, as Show read does", async () => {
      await boot()
      ;(data.db as { rprof?: boolean }).rprof = true
      try {
         nav.fromHash.mockResolvedValue({ ...showFeed(), placeholder: true }) // both of hashTo's routes
         hashTo("#2")
         await flush()
         seedCursor(-1)
         nav.cycleMinTier.mockClear()
         nav.reenterLane.mockClear()
         document.dispatchEvent(new KeyboardEvent("keydown", { key: "t", bubbles: true, cancelable: true }))
         await flush()
         expect(nav.cycleMinTier).toHaveBeenCalledTimes(1)
         expect(nav.reenterLane).toHaveBeenCalledTimes(1)
      } finally {
         ;(data.db as { rprof?: boolean }).rprof = false
      }
   })

   // The Settings page gets its header's readout from app.ts, and nothing
   // else: the reader settings it held went back to the lane sheet, whose
   // hooks reconcile them (D207), so there are no reader hooks
   // to hand it.
   it("hands the Settings page the menu footer's readout, and no reader hooks", async () => {
      await boot()
      expect(settingsPage.setup).toHaveBeenCalledTimes(1)
      const deps = settingsPage.setup.mock.calls[0][0] as { status: () => HTMLElement }
      expect(Object.keys(deps)).toEqual(["status"])
      // The readout is the menu footer's: picker.renderStatus over a fresh box.
      picker.renderStatus.mockClear()
      const box = deps.status()
      expect(picker.renderStatus).toHaveBeenCalledWith(box)
   })

   // The Settings header's readout is the menu footer's, kept live by the
   // same pickerStatus effect (D206).
   it("the effect that refreshes the menu footer refreshes the Settings readout too", async () => {
      await boot()
      settingsPage.refreshStatus.mockClear()
      M!.refreshError.set("boom")
      await flush()
      expect(settingsPage.refreshStatus).toHaveBeenCalledTimes(1)
   })

   // `t` steps the same threshold from the keyboard, on any surface, and only
   // with a relevance profile (D189).
   describe("the T key", () => {
      const press = (target: EventTarget = document) =>
         target.dispatchEvent(new KeyboardEvent("keydown", { key: "t", bubbles: true, cancelable: true }))
      afterEach(() => {
         ;(data.db as { rprof?: boolean }).rprof = false
      })
      it("cycles the threshold once with a profile", async () => {
         await boot()
         ;(data.db as { rprof?: boolean }).rprof = true
         nav.cycleMinTier.mockClear()
         press()
         await flush()
         expect(nav.cycleMinTier).toHaveBeenCalledTimes(1)
      })
      it("does nothing without a profile", async () => {
         await boot()
         ;(data.db as { rprof?: boolean }).rprof = false
         nav.cycleMinTier.mockClear()
         press()
         await flush()
         expect(nav.cycleMinTier).not.toHaveBeenCalled()
      })
      it("is ignored while typing in an input", async () => {
         await boot()
         ;(data.db as { rprof?: boolean }).rprof = true
         nav.cycleMinTier.mockClear()
         const input = document.createElement("input")
         document.body.append(input)
         try {
            press(input)
            await flush()
            expect(nav.cycleMinTier).not.toHaveBeenCalled()
         } finally {
            input.remove()
         }
      })
   })

   // `1`–`4` set the threshold outright, most relevant first (D219):
   // 1 Must read, 2 Worth reading and above, 3 Maybe and above, 4 every
   // article. Like `t`, on any surface and only with a relevance profile.
   describe("the 1–4 keys", () => {
      const press = (key: string, target: EventTarget = document) =>
         target.dispatchEvent(new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true }))
      afterEach(() => {
         ;(data.db as { rprof?: boolean }).rprof = false
         nav.minTier.mockReturnValue(0)
      })
      it("set the threshold, 1 the strictest and 4 every article", async () => {
         await boot()
         ;(data.db as { rprof?: boolean }).rprof = true
         nav.minTier.mockReturnValue(-1) // none of them: each press moves it
         for (const [key, tier] of [
            ["1", 3],
            ["2", 2],
            ["3", 1],
            ["4", 0],
         ] as const) {
            nav.setMinTier.mockClear()
            press(key)
            await flush()
            expect(nav.setMinTier.mock.calls).toEqual([[tier]])
         }
         expect(nav.cycleMinTier).not.toHaveBeenCalled()
      })
      it("over a reader placeholder re-enter the lane, as T does", async () => {
         await boot()
         ;(data.db as { rprof?: boolean }).rprof = true
         nav.fromHash.mockResolvedValue({ ...showFeed(), placeholder: true }) // both of hashTo's routes
         hashTo("#2")
         await flush()
         seedCursor(-1)
         nav.reenterLane.mockClear()
         press("1")
         await flush()
         expect(nav.setMinTier).toHaveBeenCalledWith(3)
         expect(nav.reenterLane).toHaveBeenCalledTimes(1)
      })
      it("do nothing on the threshold already set: no step, no re-entry", async () => {
         await boot()
         ;(data.db as { rprof?: boolean }).rprof = true
         nav.fromHash.mockResolvedValue({ ...showFeed(), placeholder: true })
         hashTo("#2")
         await flush()
         seedCursor(-1)
         nav.minTier.mockReturnValue(2)
         nav.setMinTier.mockClear()
         nav.reenterLane.mockClear()
         press("2")
         await flush()
         expect(nav.setMinTier).not.toHaveBeenCalled()
         expect(nav.reenterLane).not.toHaveBeenCalled()
      })
      it("do nothing without a profile", async () => {
         await boot()
         nav.setMinTier.mockClear()
         for (const key of ["1", "2", "3", "4"]) press(key)
         await flush()
         expect(nav.setMinTier).not.toHaveBeenCalled()
      })
      it("leave every other digit alone", async () => {
         await boot()
         ;(data.db as { rprof?: boolean }).rprof = true
         nav.setMinTier.mockClear()
         for (const key of ["0", "5", "9"]) press(key)
         await flush()
         expect(nav.setMinTier).not.toHaveBeenCalled()
      })
      it("are ignored while typing in an input", async () => {
         await boot()
         ;(data.db as { rprof?: boolean }).rprof = true
         nav.setMinTier.mockClear()
         const input = document.createElement("input")
         document.body.append(input)
         try {
            press("1", input)
            await flush()
            expect(nav.setMinTier).not.toHaveBeenCalled()
         } finally {
            input.remove()
         }
      })
   })

   it("onToggleShowRead over a reader PLACEHOLDER (currentChron < 0) re-runs the switch, not a no-op re-projection", async () => {
      await boot()
      nav.fromHash.mockResolvedValue({ ...showFeed(), placeholder: true }) // both of hashTo's routes
      hashTo("#2")
      await flush()
      seedCursor(-1) // reader shows a "Not started"/"caught up" placeholder
      seedUnreadOnly(true)
      nav.setUnreadOnly.mockClear()
      nav.reenterLane.mockClear()
      nav.chromeOf.mockClear()
      picker.close.mockClear()
      pickerHooks()!.onToggleShowRead()
      await flush()
      expect(nav.setUnreadOnly).toHaveBeenCalledWith(false)
      // chromeOf is null for pos < 0, so the surface must re-enter the lane
      expect(nav.reenterLane).toHaveBeenCalledTimes(1)
      expect(nav.chromeOf).not.toHaveBeenCalled()
      // …and the landing's showReader leaves the open sheet up (pickerStays).
      expect(picker.close).not.toHaveBeenCalled()
   })

   it("onToggleShowRead over a MULTI-token reader placeholder re-enters that lane, never [ALL]", async () => {
      await boot()
      nav.fromHash.mockResolvedValue({ ...showFeed(), placeholder: true }) // both of hashTo's routes
      hashTo("#2")
      await flush()
      seedCursor(-1) // placeholder
      nav.filter.active = true
      nav.filter.tokens = ["5", "9"] // multi-token (URL-only) filter, e.g. #!5+9
      nav.getCurrentFilterKey.mockReturnValue("") // getCurrentFilterKey collapses multi-token to ""
      seedUnreadOnly(true)
      nav.switchFilter.mockClear()
      nav.reenterLane.mockClear()
      picker.close.mockClear()
      pickerHooks()!.onToggleShowRead()
      await flush()
      // The lane re-enters AS ITSELF: a key-based switch ("") would re-filter to
      // [ALL] and teleport the reader off feeds 5+9.
      expect(nav.reenterLane).toHaveBeenCalledTimes(1)
      expect(nav.switchFilter).not.toHaveBeenCalled()
      expect(picker.close).not.toHaveBeenCalled() // the sheet stays up (pickerStays)
   })

   // Under split the list pane claims the cursor beside a placeholder (nothing
   // live holds it), so "is the cursor set" no longer says whether the READER
   // shows an article.
   it("onToggleShowRead over a split reader PLACEHOLDER re-runs the switch after the list claimed the cursor", async () => {
      await boot()
      await setSplit(true)
      try {
         nav.fromHash.mockResolvedValue({ ...showFeed(), placeholder: true }) // both of hashTo's routes
         hashTo("#2")
         await flush()
         seedCursor(9) // the list pane's rebuild seeded its anchor row
         seedUnreadOnly(true)
         nav.reenterLane.mockClear()
         picker.close.mockClear()
         pickerHooks()!.onToggleShowRead()
         await flush()
         expect(nav.reenterLane).toHaveBeenCalledTimes(1)
         expect(picker.close).not.toHaveBeenCalled() // the sheet stays up (pickerStays)
      } finally {
         document.body.classList.remove("srr-split") // initSplit reads it back on the next boot
      }
   })

   it("onToggleShowRead leaves a split reader's real article to the chrome effect", async () => {
      await boot()
      await setSplit(true)
      try {
         nav.fromHash.mockImplementation(async () => {
            seedCursor(2)
            return showFeed()
         })
         hashTo("#2")
         await flush()
         nav.switchFilter.mockClear()
         pickerHooks()!.onToggleShowRead()
         await flush()
         expect(nav.switchFilter).not.toHaveBeenCalled()
      } finally {
         document.body.classList.remove("srr-split")
      }
   })
})

// D84: ★ is a modifier on the lane shown, and on a saved lane the picker's
// pick narrows the saved set. app.ts composes the token lists; the mock's key
// and scope follow model.laneTokens the way nav's grammar does for the hash
// tokens used here (keyOf: one token → it, a `~saved` lane → `~saved`).
describe("the picker's ★ toggle and the saved face's picks (D84)", () => {
   const SAVED = "~saved"
   const tokensNow = () => M!.laneTokens()
   beforeEach(() => {
      nav.getCurrentFilterKey.mockImplementation(() => {
         const t = tokensNow()
         return t.includes(SAVED) ? SAVED : t.length === 1 ? t[0] : ""
      })
      nav.savedScope.mockImplementation(() => {
         const t = tokensNow()
         return t.includes(SAVED) ? (t.find((x) => x !== SAVED) ?? "") : ""
      })
   })
   afterEach(() => {
      nav.getCurrentFilterKey.mockReset()
      nav.getCurrentFilterKey.mockReturnValue("")
      nav.savedScope.mockReset()
      nav.savedScope.mockReturnValue("")
   })
   const toggle = async () => {
      nav.applyFilter.mockClear()
      picker.close.mockClear()
      await pickerHooks()!.onToggleSaved()
      await flush()
   }

   it("★ from All opens the plain queue, the panel staying open", async () => {
      await boot()
      await toggle()
      expect(nav.applyFilter).toHaveBeenCalledWith([SAVED])
      expect(picker.close).not.toHaveBeenCalled() // pickerStays
      expect(tokensNow()).toEqual([SAVED])
   })

   it("★ from a feed lane opens that feed's saved set; from a tag lane the tag's", async () => {
      await boot("#!42")
      await toggle()
      expect(nav.applyFilter).toHaveBeenCalledWith([SAVED, "42"])
      expect(picker.close).not.toHaveBeenCalled()
      await boot("#!news")
      await toggle()
      expect(nav.applyFilter).toHaveBeenCalledWith([SAVED, "news"])
   })

   it("★ from a saved lane goes back to its scope — the plain queue to All", async () => {
      await boot("#!~saved+42")
      expect(tokensNow()).toEqual([SAVED, "42"])
      await toggle()
      expect(nav.applyFilter).toHaveBeenCalledWith(["42"])
      await boot("#!~saved")
      await toggle()
      expect(nav.applyFilter).toHaveBeenCalledWith([])
      expect(picker.close).not.toHaveBeenCalled()
   })

   it("★ from a watch lane, a search or a multi-token lane opens the plain queue", async () => {
      data.watchRules.mockReturnValue({ hot: 1 })
      await boot("#!w:hot")
      await toggle()
      expect(nav.applyFilter).toHaveBeenCalledWith([SAVED])
      data.watchRules.mockReturnValue({})
      nav.isSearchFilter.mockReturnValue(true)
      try {
         await boot("#!q:cats")
         await toggle()
         expect(nav.applyFilter).toHaveBeenCalledWith([SAVED])
      } finally {
         nav.isSearchFilter.mockReturnValue(false)
      }
      await boot("#!5+9")
      await toggle()
      expect(nav.applyFilter).toHaveBeenCalledWith([SAVED])
   })

   it("★ from a category lane opens the plain queue: a branch is no saved scope (D136)", async () => {
      await boot("#!c:3")
      await toggle()
      expect(nav.applyFilter).toHaveBeenCalledWith([SAVED])
   })

   // ★ on a feed lane, then a row tap on ANOTHER feed in the
   // saved face lands on that feed's saved set with ★ still pressed; the title
   // tap lands on the plain queue.
   it("a pick on the saved face composes [~saved, token]; the title [~saved]; ★ stays pressed", async () => {
      await boot("#!42")
      await toggle()
      expect(tokensNow()).toEqual([SAVED, "42"])
      nav.applyFilter.mockClear()
      picker.close.mockClear()
      pickerHooks()!.onSelect("7")
      await flush()
      expect(nav.applyFilter).toHaveBeenCalledWith([SAVED, "7"])
      expect(picker.close).toHaveBeenCalled() // a pick closes the panel
      expect(nav.getCurrentFilterKey()).toBe(SAVED) // ★ still pressed
      nav.applyFilter.mockClear()
      pickerHooks()!.onSelect("")
      await flush()
      expect(nav.applyFilter).toHaveBeenCalledWith([SAVED])
      expect(tokensNow()).toEqual([SAVED])
      // The pick of the scope already shown re-enters it (5f-a), as any pick does.
      pickerHooks()!.onSelect("7")
      await flush()
      nav.applyFilter.mockClear()
      pickerHooks()!.onSelect("7")
      await flush()
      expect(nav.applyFilter).toHaveBeenCalledWith([SAVED, "7"], { enter: true })
   })

   it("off a saved lane a pick is the lane itself, as before", async () => {
      await boot("#!42")
      nav.applyFilter.mockClear()
      pickerHooks()!.onSelect("7")
      await flush()
      expect(nav.applyFilter).toHaveBeenCalledWith(["7"])
      pickerHooks()!.onSelect("")
      await flush()
      expect(nav.applyFilter).toHaveBeenCalledWith([])
   })

   it("from the reader both go through switchTokens, the reader keeping focus", async () => {
      await boot()
      hashTo("#2")
      await flush()
      nav.switchTokens.mockClear()
      nav.applyFilter.mockClear()
      picker.close.mockClear()
      await pickerHooks()!.onToggleSaved()
      await flush()
      expect(nav.switchTokens).toHaveBeenCalledWith([SAVED])
      expect(picker.close).not.toHaveBeenCalled()
      expect(nav.applyFilter).not.toHaveBeenCalled()
      // The lane moved (the real switchTokens applies it); the picker's next
      // pick is a saved-face pick.
      M!.laneTokens.set([SAVED])
      nav.switchTokens.mockClear()
      pickerHooks()!.onSelect("7")
      await flush()
      expect(nav.switchTokens).toHaveBeenCalledWith([SAVED, "7"])
      expect(picker.close).toHaveBeenCalled()
      expect(document.body.classList.contains("srr-view-list")).toBe(false)
   })
})

describe("settings menu — the ··· button", () => {
   // The items + opts app.ts handed to the (mocked) showContextMenu on its last open.
   type Item =
      | { label: string; action: () => void; checked?: boolean; disabled?: boolean; separator?: never }
      | { separator: true }
   const menuCall = () => {
      const call = dropdown.showContextMenu.mock.calls.at(-1)
      return { items: call?.[1] as Item[], opts: call?.[2] as { footer?: HTMLElement } | undefined }
   }
   const openMenu = () =>
      document
         .querySelector<HTMLButtonElement>(".srr-settings")!
         .dispatchEvent(new MouseEvent("click", { bubbles: true }))

   it("the settings button opens the settings menu anchored on it: search, a rule and Settings…", async () => {
      await boot()
      openMenu()
      expect(dropdown.showContextMenu).toHaveBeenCalledWith(
         document.querySelector(".srr-settings"),
         expect.anything(),
         expect.anything(),
      )
      const { items } = menuCall()
      // drr has one store and no sync endpoint (spec §2.5): no Stores…, no
      // Sync…. Every setting is Settings' (D206), and there is no
      // admin page: nothing is navigated to.
      expect(items.map((i) => ("separator" in i ? "—" : i.label))).toEqual(["Search articles…", "—", "Settings…"])
   })

   it("'Settings…' opens the Settings page", async () => {
      await boot()
      openMenu()
      menuCall()
         .items.find((i) => i.label === "Settings…")!
         .action()
      expect(settingsPage.openSettings).toHaveBeenCalledWith()
   })

   // Mark all read, given a visible home: the same act on the lane the list
   // shows, absent wherever it would do nothing.
   it("offers 'Mark all as read' where nav offers a lane mark, and runs it", async () => {
      await boot()
      nav.canMarkLaneRead.mockReturnValue(true)
      openMenu()
      const row = menuCall().items.find((i) => i.label === "Mark all as read")
      expect(row).toBeDefined()
      row!.action()
      expect(nav.markLaneRead).toHaveBeenCalledTimes(1)
   })

   it("omits 'Mark all as read' where nav offers none (★ Saved, search, nothing shown yet)", async () => {
      await boot()
      openMenu()
      expect(menuCall().items.map((i) => i.label)).not.toContain("Mark all as read")
   })

   it("'Search articles…' leaves the menu for the list with search applied", async () => {
      await boot()
      openMenu()
      nav.applyFilter.mockClear()
      menuCall()
         .items.find((i) => i.label === "Search articles…")!
         .action()
      await flush()
      expect(nav.applyFilter).toHaveBeenCalledWith(["q:"])
      // Still the list surface — search is a list activity (the bar's visibility
      // itself tracks nav.isSearchFilter, mocked elsewhere).
      expect(document.body.classList.contains("srr-view-list")).toBe(true)
   })

   it("never lists search disabled: the server searches, there is no index to wait for", async () => {
      await boot()
      openMenu()
      expect(menuCall().items.find((i) => i.label === "Search articles…")!.disabled).toBeUndefined()
   })

   it("hands the menu a status footer built by picker.renderStatus", async () => {
      await boot()
      picker.renderStatus.mockClear()
      openMenu()
      const { opts } = menuCall()
      expect(opts?.footer).toBeInstanceOf(HTMLElement)
      expect(picker.renderStatus).toHaveBeenCalledWith(opts!.footer)
   })
})

describe("the mark menu — right-click / long-press on the reader's next pill, + the reader's U key", () => {
   // The items app.ts handed to the (mocked) showContextMenu on its last open.
   const menuItems = () =>
      dropdown.showContextMenu.mock.calls.at(-1)?.[1] as { label: string; action: () => void }[] | undefined
   const rightClick = (sel: string) => {
      const e = new MouseEvent("contextmenu", { bubbles: true, cancelable: true })
      document.querySelector(sel)!.dispatchEvent(e)
      return e
   }
   const bar = () => document.querySelector(".srr-snackbar") as HTMLElement

   it("offers both marks on the reader's next pill and consumes the right-click", async () => {
      await boot()
      hashTo("#2")
      await flush()
      nav.canMarkLaneRead.mockReturnValue(true)
      seedCursor(7)
      const e = rightClick(".srr-next")
      expect(e.defaultPrevented).toBe(true) // ours, not the browser's menu
      expect(dropdown.showContextMenu).toHaveBeenCalledWith(document.querySelector(".srr-next"), expect.anything())
      expect(menuItems()!.map((i) => i.label)).toEqual(["Mark all read", "Mark unread"])
   })

   it("offers no mark all read where nav offers none (★ Saved, search, nothing shown yet)", async () => {
      await boot()
      hashTo("#2")
      await flush()
      seedCursor(7)
      rightClick(".srr-next")
      expect(menuItems()!.map((i) => i.label)).toEqual(["Mark unread"])
   })

   it("'Mark all read' keeps the rows (D32), re-derives the chrome, and offers an Undo that undoes it (RDR-13)", async () => {
      const undo = vi.fn(async () => true)
      await boot()
      seedCursor(7) // a real article on screen, seeded before the landing
      hashTo("#2")
      await flush()
      nav.canMarkLaneRead.mockReturnValue(true)
      nav.markLaneRead.mockImplementationOnce(() => {
         bumpRead() // readstate flips the resident cards
         return { flipped: 4, undo }
      })
      nav.chromeOf.mockClear()
      list.reconcile.mockClear()
      rightClick(".srr-next")
      menuItems()!
         .find((i) => i.label === "Mark all read")!
         .action()
      expect(nav.markLaneRead).toHaveBeenCalledTimes(1)
      expect(list.reconcile).not.toHaveBeenCalled() // the frozen view keeps its rows until re-entry
      await flush()
      expect(nav.chromeOf).toHaveBeenCalledTimes(1) // the reader chrome re-derives
      expect(bar().hidden).toBe(false)
      expect(bar().textContent).toContain("Marked as read")
      ;(document.querySelector(".srr-snackbar-action") as HTMLButtonElement).click()
      expect(undo).toHaveBeenCalledTimes(1)
      expect(bar().hidden).toBe(true)
   })

   it("'Mark unread' marks the article on screen, and only it", async () => {
      await boot()
      seedCursor(7)
      hashTo("#2")
      await flush()
      nav.canMarkLaneRead.mockReturnValue(true)
      rightClick(".srr-next")
      menuItems()!
         .find((i) => i.label === "Mark unread")!
         .action()
      expect(nav.markCurrentUnread).toHaveBeenCalledTimes(1)
      expect(nav.markLaneRead).not.toHaveBeenCalled()
      expect(bar().hidden).toBe(true)
   })

   it("the lane name is NOT an anchor — its right-click falls through to the browser's menu", async () => {
      await boot() // list surface
      nav.canMarkLaneRead.mockReturnValue(true)
      seedCursor(7) // items WOULD apply — the anchor is what's absent
      const e = rightClick(".srr-lane-name")
      expect(e.defaultPrevented).toBe(false)
      expect(dropdown.showContextMenu).not.toHaveBeenCalled()
   })

   it("stays silent with nothing to act on — the native menu is left alone", async () => {
      await boot()
      seedCursor(-1)
      expect(rightClick(".srr-next").defaultPrevented).toBe(false)
      expect(dropdown.showContextMenu).not.toHaveBeenCalled()
   })

   // The 500ms touch-hold open + lift-click swallow lives in dropdown.test.ts
   // ("press-menu trigger") with the wiring itself — bindPressMenu owns it, and
   // this suite's dropdown mock only re-wires the contextmenu path.

   it("a touch hold on the lane name opens no mark menu; its lift's click stays the plain picker tap", async () => {
      await boot() // list surface — the lane name is a tap-to-open-the-picker button only
      nav.canMarkLaneRead.mockReturnValue(true)
      seedCursor(7)
      const laneName = document.querySelector(".srr-lane-name") as HTMLButtonElement
      vi.useFakeTimers()
      try {
         const down = new MouseEvent("pointerdown", { bubbles: true, cancelable: true })
         Object.defineProperty(down, "pointerType", { value: "touch" })
         laneName.dispatchEvent(down)
         vi.advanceTimersByTime(500)
         expect(dropdown.showContextMenu).not.toHaveBeenCalled() // no mark menu on the hold
         picker.open.mockClear()
         laneName.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }))
         // The hold was just a tap: the lift's click opens the picker, and no menu.
         expect(picker.open).toHaveBeenCalledTimes(1)
         expect(dropdown.showContextMenu).not.toHaveBeenCalled()
      } finally {
         vi.useRealTimers()
      }
   })

   // D156: R flips the article on screen between its summary and its
   // original; on an article without a summary there is nothing to flip.
   it("R in the reader flips a summarized article between Summary and Original", async () => {
      nav.fromHash.mockResolvedValue(
         showFeed({ article: { f: 1, a: 0, p: 0, t: "Title", l: "", c: "<p>body</p>", s: "<p>sum</p>" } }),
      )
      await boot()
      hashTo("#2")
      await flush()
      const shown = () =>
         [...document.querySelectorAll<HTMLElement>(".srr-content .srr-pane")]
            .filter((p) => !p.hidden)
            .map((p) => p.dataset.pane)
      expect(shown()).toEqual(["summary"])
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "r", bubbles: true }))
      expect(shown()).toEqual(["original"])
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "r", bubbles: true }))
      expect(shown()).toEqual(["summary"])
      // Ctrl/⌘/Alt+R is the browser's (reload): not claimed, nothing flips.
      for (const mod of ["ctrlKey", "metaKey", "altKey"]) {
         const e = new KeyboardEvent("keydown", { key: "r", bubbles: true, cancelable: true, [mod]: true })
         document.dispatchEvent(e)
         expect([mod, e.defaultPrevented, shown()]).toEqual([mod, false, ["summary"]])
      }
   })

   // D168: the switch is the byline's Summary toggle (D225), shown (by the
   // root's srr-reader-summarized) only on an article with a summary, pressed
   // while the summary shows; a click flips the panes, as `r` does, and either
   // moves its pressed state.
   it("the byline's Summary toggle flips the panes and is pressed while the summary shows", async () => {
      nav.fromHash.mockResolvedValue(
         showFeed({ article: { f: 1, a: 0, p: 0, t: "Title", l: "", c: "<p>body</p>", s: "<p>sum</p>" } }),
      )
      await boot()
      hashTo("#2")
      await flush()
      const toggle = document.querySelector(".srr-summary-toggle") as HTMLButtonElement
      const shown = () =>
         [...document.querySelectorAll<HTMLElement>(".srr-content .srr-pane")]
            .filter((p) => !p.hidden)
            .map((p) => p.dataset.pane)
      const state = () => [shown(), toggle.getAttribute("aria-pressed")]
      expect(document.querySelector(".srr-reader")!.classList.contains("srr-reader-summarized")).toBe(true)
      expect(state()).toEqual([["summary"], "true"])
      toggle.click()
      expect(state()).toEqual([["original"], "false"])
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "r", bubbles: true }))
      expect(state()).toEqual([["summary"], "true"])
      toggle.click()
      expect(state()).toEqual([["original"], "false"])
      expect(document.querySelector(".srr-title")!.textContent).toBe("Title")
   })

   it("an article without a summary leaves the toggle unmarked and unpressed", async () => {
      await boot()
      hashTo("#2")
      await flush()
      expect(document.querySelector(".srr-reader")!.classList.contains("srr-reader-summarized")).toBe(false)
      expect(document.querySelector(".srr-summary-toggle")!.getAttribute("aria-pressed")).toBe("false")
   })

   it("R on an article without a summary changes nothing", async () => {
      await boot()
      hashTo("#2")
      await flush()
      const before = document.querySelector(".srr-content")!.innerHTML
      expect(before).toContain("body")
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "r", bubbles: true }))
      expect(document.querySelector(".srr-content")!.innerHTML).toBe(before)
   })

   it("U in the reader marks the current article unread (the keyboard shortcut)", async () => {
      await boot()
      hashTo("#2")
      await flush()
      seedCursor(2)
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "u", bubbles: true }))
      expect(nav.markCurrentUnread).toHaveBeenCalledTimes(1)
   })
})

describe("live content sync wiring", () => {
   const nextBtn = () => document.querySelector(".srr-next") as HTMLButtonElement
   const pulsing = () => nextBtn().classList.contains("srr-next-pulse")
   const menuItems = () =>
      dropdown.showContextMenu.mock.calls.at(-1)?.[1] as { label: string; action: () => void }[] | undefined
   const rightClick = (sel: string) => {
      document.querySelector(sel)!.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true }))
   }

   // Land in the reader on a known pending count, then run the post-store-refresh
   // reconciliation with whatever the chrome now projects.
   async function refreshWith(before: number, after: number) {
      await boot("#2") // reader surface
      nav.fromHash.mockResolvedValue(showFeed({ has_right: true, right_count: before }))
      seedCursor(5)
      hashTo("#5")
      await flush()
      nav.chromeOf.mockReturnValue(chrome({ has_right: true, right_count: after }))
      publishStore(true) // refresh.ts's publish after nav reconciled
      await flush()
   }

   it("wires refresh.init with the background guard and an instance hook that re-routes the hash", async () => {
      await boot("#7")
      expect(refresh.init).toHaveBeenCalledTimes(1)
      const [guardBg, onInstance] = refresh.init.mock.calls[0] as unknown as [unknown, () => void]
      expect(typeof guardBg).toBe("function")
      nav.fromHash.mockClear()
      onInstance() // refresh adopted a new instance (design §4.3)
      await flush()
      expect(nav.fromHash).toHaveBeenCalledWith("7") // a fresh window under the same hash
   })

   it("the instance hook re-routes a list hash to the list", async () => {
      await boot("#!news")
      const onInstance = (refresh.init.mock.calls[0] as unknown as [unknown, () => void])[1]
      nav.applyFilter.mockClear()
      onInstance()
      await flush()
      expect(nav.applyFilter).toHaveBeenCalledWith(["news"])
   })

   // RDR3, reader half: the store growing is the ONE thing that raises the
   // pending count on its own, and the reader has no list to prepend to — so
   // that (and only that) earns one quiet flare on the pill.
   it("pulses the reader's pending pill when a store refresh grew the count", async () => {
      await refreshWith(3, 6)
      expect((document.querySelector(".srr-next-count") as HTMLElement).textContent).toBe("6")
      expect(pulsing()).toBe(true)
   })

   it("stays silent when the refresh brought nothing ahead (count unchanged or lower)", async () => {
      await refreshWith(3, 3)
      expect(pulsing()).toBe(false)
      await refreshWith(3, 1)
      expect(pulsing()).toBe(false)
   })

   it("does not pulse for a mark that raises the same count", async () => {
      // Mark unread grows the pending count too, but it is the user's own act on
      // screen — the readerChrome effect pulses only for a grown store.
      await boot("#2")
      nav.fromHash.mockResolvedValue(showFeed({ has_right: true, right_count: 2 }))
      hashTo("#5")
      await flush()
      seedCursor(7)
      nav.markCurrentUnread.mockImplementationOnce(() => bumpRead())
      nav.chromeOf.mockReturnValue(chrome({ has_right: true, right_count: 40 }))
      rightClick(".srr-next")
      menuItems()!
         .find((i) => i.label === "Mark unread")!
         .action()
      await flush()
      expect((document.querySelector(".srr-next-count") as HTMLElement).textContent).toBe("40")
      expect(pulsing()).toBe(false)
   })

   it("does not pulse on the list surface (the 'N new' pill is the signal there)", async () => {
      await boot() // list surface
      nav.chromeOf.mockClear()
      publishStore(true)
      await flush()
      expect(nav.chromeOf).not.toHaveBeenCalled()
      expect(list.onStoreGrown).toHaveBeenCalledTimes(1)
      expect(pulsing()).toBe(false)
   })
})

describe("first-run unread-only default", () => {
   it("enables unread-only on first run when no preference is stored", async () => {
      // beforeEach cleared localStorage → the key is absent (never chosen).
      await boot()
      expect(nav.setUnreadOnly).toHaveBeenCalledWith(true)
   })

   it("respects a stored preference and does not force unread-only on at boot", async () => {
      localStorage.setItem("srr-unread-only", "0")
      await boot()
      expect(nav.setUnreadOnly).not.toHaveBeenCalled()
   })
})

describe("Escape — surface toggle ladder", () => {
   const esc = () =>
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }))

   it("reader → list", async () => {
      await boot()
      hashTo("#3") // into the reader
      await flush()
      expect(document.body.classList.contains("srr-view-list")).toBe(false)
      esc()
      await flush()
      expect(document.body.classList.contains("srr-view-list")).toBe(true)
   })

   it("list → reader: opens the selected row (currentChron)", async () => {
      await boot()
      seedCursor(5)
      nav.goTo.mockClear()
      esc()
      await flush()
      expect(nav.goTo).toHaveBeenCalledWith(5)
   })

   it("list → reader: no selection → opens the filter's oldest unseen (listAnchor)", async () => {
      await boot()
      seedCursor(-1)
      nav.listAnchor.mockResolvedValue(8)
      nav.goTo.mockClear()
      esc()
      await flush()
      expect(nav.goTo).toHaveBeenCalledWith(8)
   })

   it("list → reader: nothing unseen → opens the newest (last)", async () => {
      await boot()
      seedCursor(-1)
      nav.listAnchor.mockResolvedValue(-1)
      nav.goTo.mockClear()
      nav.last.mockClear()
      esc()
      await flush()
      expect(nav.goTo).not.toHaveBeenCalled()
      expect(nav.last).toHaveBeenCalledTimes(1)
   })

   it("picker open → Escape closes the overlay and stays on the list", async () => {
      await boot()
      picker.isOpen.mockReturnValue(true)
      picker.close.mockClear()
      nav.goTo.mockClear()
      nav.last.mockClear()
      esc()
      await flush()
      expect(picker.close).toHaveBeenCalled()
      // No surface toggle underneath — the list is exactly where it was.
      expect(nav.goTo).not.toHaveBeenCalled()
      expect(nav.last).not.toHaveBeenCalled()
      expect(document.body.classList.contains("srr-view-list")).toBe(true)
   })

   it("the list keymap is inert while the picker overlay is open", async () => {
      await boot()
      picker.isOpen.mockReturnValue(true)
      list.moveSelection.mockClear()
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "d", bubbles: true, cancelable: true }))
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "/", bubbles: true, cancelable: true }))
      expect(list.moveSelection).not.toHaveBeenCalled()
      expect(document.body.classList.contains("srr-searching")).toBe(false)
   })

   it("an open error popup closes first and does not toggle surfaces", async () => {
      await boot()
      M!.readerOutdated.set("This reader is older than the server (API v9, supported v2) — reload to update.")
      expect($popup().open).toBe(true)
      nav.goTo.mockClear()
      nav.last.mockClear()
      escAt(document.body)
      await flush()
      expect($popup().open).toBe(false)
      expect(nav.goTo).not.toHaveBeenCalled()
      expect(nav.last).not.toHaveBeenCalled()
   })
})

describe("list cycle keys — W/S and ↑/↓ step the filter on the list too", () => {
   const key = (k: string) => {
      const e = new KeyboardEvent("keydown", { key: k, bubbles: true, cancelable: true })
      document.dispatchEvent(e)
      return e
   }

   it("W/↑ re-filter the list to the previous lane, S/↓ to the next", async () => {
      await boot()
      nav.getFilterEntries.mockReturnValue(["", "news", "7"])
      for (const [k, dir, token] of [
         ["w", -1, "news"],
         ["ArrowUp", -1, "news"],
         ["s", 1, "7"],
         ["ArrowDown", 1, "7"],
      ] as const) {
         nav.cycleToken.mockClear().mockReturnValue(token)
         nav.applyFilter.mockClear()
         const e = key(k)
         await flush()
         expect(e.defaultPrevented).toBe(true)
         expect(nav.cycleToken).toHaveBeenCalledWith(dir)
         // The gesture/keyboard cycle rides selectFilter — the list re-filters in
         // place (no reader entry), same path as a picker row.
         expect(nav.applyFilter).toHaveBeenCalledWith([token])
         expect(document.body.classList.contains("srr-view-list")).toBe(true)
      }
   })

   // D156 (D157, modifiers are the browser's): on the list surface too, every Ctrl/⌘/Alt combination is the
   // browser's: no cycle, no row step, no pane toggle, nothing prevented.
   it("leaves Ctrl/⌘/Alt combinations to the browser on the list", async () => {
      await boot()
      nav.getFilterEntries.mockReturnValue(["", "news", "7"])
      nav.cycleToken.mockClear()
      nav.applyFilter.mockClear()
      list.moveSelection.mockClear()
      const combos: [string, KeyboardEventInit][] = [
         ["w", { ctrlKey: true }],
         ["s", { metaKey: true }],
         ["ArrowUp", { ctrlKey: true }],
         ["ArrowDown", { ctrlKey: true, shiftKey: true }],
         ["a", { ctrlKey: true }],
         ["d", { altKey: true }],
         ["ArrowLeft", { altKey: true }],
         ["ArrowRight", { altKey: true }],
         ["l", { ctrlKey: true }],
         ["/", { ctrlKey: true }],
         ["?", { metaKey: true }],
      ]
      for (const [k, mods] of combos) {
         const e = new KeyboardEvent("keydown", { key: k, bubbles: true, cancelable: true, ...mods })
         document.dispatchEvent(e)
         expect([k, mods, e.defaultPrevented]).toEqual([k, mods, false])
      }
      await flush()
      expect(nav.cycleToken).not.toHaveBeenCalled()
      expect(nav.applyFilter).not.toHaveBeenCalled()
      expect(list.moveSelection).not.toHaveBeenCalled()
      expect(key("w").defaultPrevented).toBe(true)
   })

   it("a single-lane rotation leaves the vertical keys to native scrolling", async () => {
      await boot()
      nav.getFilterEntries.mockReturnValue([""])
      nav.cycleToken.mockClear()
      for (const k of ["w", "ArrowUp", "s", "ArrowDown"]) {
         const e = key(k)
         expect(e.defaultPrevented).toBe(false)
      }
      expect(nav.cycleToken).not.toHaveBeenCalled()
   })

   it("inert while the picker overlay is open", async () => {
      await boot()
      nav.getFilterEntries.mockReturnValue(["", "news"])
      picker.isOpen.mockReturnValue(true)
      nav.cycleToken.mockClear()
      nav.applyFilter.mockClear()
      key("w")
      key("ArrowDown")
      await flush()
      expect(nav.cycleToken).not.toHaveBeenCalled()
      expect(nav.applyFilter).not.toHaveBeenCalled()
   })
})

// The lane capsule's swipe (D97): app.ts hands lane-swipe.ts (mocked above) the
// neighbour to peek and onCycle to step.
describe("the lane capsule swipes through onCycle", () => {
   type SwipeDeps = {
      peek(d: 1 | -1): { label: string; count: number | null; feedId: number | null } | null
      step(d: 1 | -1): void
      reducedMotion(): boolean
   }
   const swipeDeps = () => laneSwipe.bindLaneSwipe.mock.calls.at(-1)! as unknown as [HTMLElement, SwipeDeps]

   it("binds the capsule and peeks the neighbour with its label, count and feed", async () => {
      laneSwipe.bindLaneSwipe.mockClear()
      await boot()
      const [target, deps] = swipeDeps()
      expect(target).toBe(document.querySelector(".srr-lane"))
      nav.peekLane.mockReturnValueOnce("7")
      nav.feedUnread.mockReturnValue(5)
      expect(deps.peek(1)).toEqual({ label: nav.filterLabel("7"), count: 5, feedId: 7 })
      expect(nav.peekLane).toHaveBeenLastCalledWith(1)
      nav.peekLane.mockReturnValueOnce("")
      nav.allUnread.mockReturnValue(9)
      expect(deps.peek(-1)).toEqual({ label: "All", count: 9, feedId: null })
      nav.peekLane.mockReturnValueOnce(null)
      expect(deps.peek(1)).toBeNull()
      expect(typeof deps.reducedMotion()).toBe("boolean")
      nav.feedUnread.mockReturnValue(0)
   })

   it("steps like W and S: the list re-filters, the reader cycles, an open picker blocks", async () => {
      await boot()
      const deps = swipeDeps()[1]
      nav.getFilterEntries.mockReturnValue(["", "news", "7"])
      nav.cycleToken.mockClear().mockReturnValue("7")
      nav.applyFilter.mockClear()
      deps.step(1)
      await flush()
      expect(nav.cycleToken).toHaveBeenCalledWith(1)
      expect(nav.applyFilter).toHaveBeenCalledWith(["7"])
      picker.isOpen.mockReturnValue(true)
      nav.cycleToken.mockClear()
      deps.step(-1)
      await flush()
      expect(nav.cycleToken).not.toHaveBeenCalled()
      picker.isOpen.mockReturnValue(false)
      hashTo("#2")
      await flush()
      nav.cycleFilter.mockClear()
      deps.step(-1)
      await flush()
      expect(nav.cycleFilter).toHaveBeenCalledWith(-1)
   })
})

// The lane capsule's ‹ › edges (a fine pointer's buttons, D97) are W and S
// under the mouse: the same onCycle, so the same routing per surface.
describe("‹ › step lanes through onCycle", () => {
   const tap = (sel: string) =>
      document.querySelector(sel)!.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }))

   it("on the list › and ‹ re-filter the list to the next and the previous lane", async () => {
      await boot()
      nav.getFilterEntries.mockReturnValue(["", "news", "7"])
      for (const [sel, dir, token] of [
         [".srr-lane-next", 1, "7"],
         [".srr-lane-prev", -1, "news"],
      ] as const) {
         nav.cycleToken.mockClear().mockReturnValue(token)
         nav.applyFilter.mockClear()
         tap(sel)
         await flush()
         expect(nav.cycleToken).toHaveBeenCalledWith(dir)
         // selectFilter's path: the list re-filters in place, no reader entry.
         expect(nav.applyFilter).toHaveBeenCalledWith([token])
         expect(document.body.classList.contains("srr-view-list")).toBe(true)
      }
   })

   it("in the reader › lands on the next lane's placeholder (nav.cycleFilter)", async () => {
      await boot()
      hashTo("#2")
      await flush()
      nav.getFilterEntries.mockReturnValue(["", "news", "7"])
      nav.cycleFilter.mockClear()
      nav.applyFilter.mockClear()
      tap(".srr-lane-next")
      await flush()
      expect(nav.cycleFilter).toHaveBeenCalledWith(1)
      expect(nav.applyFilter).not.toHaveBeenCalled()
      expect(document.body.classList.contains("srr-view-list")).toBe(false)
   })

   it("does nothing with one lane in the rotation, or under an open picker", async () => {
      await boot()
      nav.getFilterEntries.mockReturnValue([""])
      nav.cycleToken.mockClear()
      tap(".srr-lane-next")
      nav.getFilterEntries.mockReturnValue(["", "news"])
      picker.isOpen.mockReturnValue(true)
      tap(".srr-lane-prev")
      await flush()
      expect(nav.cycleToken).not.toHaveBeenCalled()
   })
})

// The freshness / degradation status readout lives in the settings menu's
// footer now (picker.renderStatus, covered in picker.test.ts), so app.ts no
// longer owns a status banner — that describe was removed with the move.

// The SW-stub tests below (and the existing invokePinAction) leave
// navigator.serviceWorker defined as `undefined`, which keeps
// `"serviceWorker" in navigator` true and makes the next clean boot's
// SW-register block throw on `.getRegistrations()`. Remove the own property so a
// fresh boot sees the jsdom default (absent) — the state the app expects in dev.
function clearServiceWorker() {
   if (Object.prototype.hasOwnProperty.call(navigator, "serviceWorker"))
      delete (navigator as unknown as { serviceWorker?: unknown }).serviceWorker
}

describe("search-bar hints (syncSearchBar)", () => {
   beforeEach(clearServiceWorker)
   const note = () => document.querySelector(".srr-search-note") as HTMLElement
   // Route into the list under a search whose open view carries `n`. The
   // return values are reset after each case (vi.clearAllMocks keeps them).
   const searchWith = async (q: string, n: "short" | "timeout") => {
      await boot()
      nav.isSearchFilter.mockReturnValue(true)
      nav.searchQuery.mockReturnValue(q)
      nav.searchNote.mockReturnValue(n)
      hashTo(`#!q:${q}`)
      await flush()
   }
   afterEach(() => {
      nav.isSearchFilter.mockReturnValue(false)
      nav.searchQuery.mockReturnValue("")
      nav.searchNote.mockReturnValue("")
   })

   it("shows the 3-letter rule's note", async () => {
      await searchWith("ab", "short")
      expect(note().textContent).toBe("Type at least 3 letters")
      expect(note().hidden).toBe(false)
   })

   it("shows the timeout note in the bar, with no popup", async () => {
      await searchWith("con", "timeout")
      expect(note().textContent).toBe("Search took too long — try a longer word")
      expect($popup().open).toBe(false)
   })
})

describe("search input keys — leaving / applying from the pinned bar", () => {
   beforeEach(clearServiceWorker)
   const input = () => document.querySelector(".srr-search-input") as HTMLInputElement

   it("search-input Escape exits and stops the Escape ladder", async () => {
      await boot() // list surface
      nav.applyFilter.mockClear()
      nav.last.mockClear()
      nav.goTo.mockClear()
      input().dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }))
      await flush()
      // exitSearch ran (selectFilter("") → applyFilter([]))…
      expect(nav.applyFilter).toHaveBeenCalledWith([])
      // …and its preventDefault kept the document Escape ladder from also firing
      // (it would have entered the reader via enterReader → nav.last / nav.goTo).
      expect(nav.last).not.toHaveBeenCalled()
      expect(nav.goTo).not.toHaveBeenCalled()
      expect(document.body.classList.contains("srr-view-list")).toBe(true)
   })

   it("search-input Enter applies immediately", async () => {
      await boot()
      // applySearchQuery bails unless the list is in search mode.
      nav.isSearchFilter.mockReturnValue(true)
      input().value = "climate"
      nav.applyFilter.mockClear()
      // Enter applies straight through (no 200ms input debounce, which rides the
      // "input" event, not keydown).
      input().dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }))
      await flush()
      expect(nav.applyFilter).toHaveBeenCalledWith(["q:climate"])
      nav.isSearchFilter.mockReturnValue(false)
   })

   it("a pasted query over 1,024 bytes reaches nav capped (D57)", async () => {
      await boot()
      nav.isSearchFilter.mockReturnValue(true)
      nav.applyFilter.mockClear()
      input().value = "é".repeat(600) // 1,200 bytes
      input().dispatchEvent(new Event("input", { bubbles: true }))
      input().dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }))
      await flush()
      expect(nav.applyFilter).toHaveBeenCalledWith(["q:" + "é".repeat(512)])
      nav.isSearchFilter.mockReturnValue(false)
   })

   it("the clear button exits search", async () => {
      await boot()
      nav.applyFilter.mockClear()
      document.querySelector(".srr-search-clear")!.dispatchEvent(new MouseEvent("click", { bubbles: true }))
      await flush()
      expect(nav.applyFilter).toHaveBeenCalledWith([])
   })
})

// RDR8 (c) + RDR10 — the two keys that work on BOTH surfaces, and the guard that
// keeps them out of a text field.
describe("surface-agnostic keys — / and ?", () => {
   beforeEach(clearServiceWorker)
   const key = (k: string, target: EventTarget = document) => {
      const e = new KeyboardEvent("keydown", { key: k, bubbles: true, cancelable: true })
      target.dispatchEvent(e)
      return e
   }

   it("/ from the READER switches to the list in search mode", async () => {
      await boot()
      hashTo("#3")
      await flush()
      expect(document.body.classList.contains("srr-view-list")).toBe(false)
      nav.applyFilter.mockClear()
      const e = key("/")
      await flush()
      expect(e.defaultPrevented).toBe(true)
      expect(nav.applyFilter).toHaveBeenCalledWith(["q:"])
      expect(document.body.classList.contains("srr-view-list")).toBe(true)
   })

   it("/ from the reader keeps the lane as the query's SCOPE", async () => {
      await boot()
      nav.getCurrentFilterKey.mockReturnValue("tech")
      hashTo("#3")
      await flush()
      nav.applyFilter.mockClear()
      key("/")
      await flush()
      expect(nav.applyFilter).toHaveBeenCalledWith(["q:", "tech"])
      nav.getCurrentFilterKey.mockReturnValue("")
   })

   it("/ from the reader while ALREADY searching returns to the results, query intact", async () => {
      // The reader can be walking a query's hits; `/` there means "back to the
      // results", not "start over" — the query would otherwise be wiped to "q:".
      await boot()
      nav.isSearchFilter.mockReturnValue(true)
      nav.searchQuery.mockReturnValue("climate")
      nav.searchScope.mockReturnValue("tech")
      hashTo("#3")
      await flush()
      nav.applyFilter.mockClear()
      key("/")
      await flush()
      expect(nav.applyFilter).toHaveBeenCalledWith(["q:climate", "tech"])
      expect(document.body.classList.contains("srr-view-list")).toBe(true)
      nav.isSearchFilter.mockReturnValue(false)
      nav.searchQuery.mockReturnValue("")
      nav.searchScope.mockReturnValue("")
   })

   it("/ on the list toggles search off again, returning to the scoped lane", async () => {
      await boot()
      nav.isSearchFilter.mockReturnValue(true)
      nav.searchScope.mockReturnValue("tech")
      nav.applyFilter.mockClear()
      key("/")
      await flush()
      expect(nav.applyFilter).toHaveBeenCalledWith(["tech"])
      nav.isSearchFilter.mockReturnValue(false)
      nav.searchScope.mockReturnValue("")
   })

   // `?` opens Settings at Shortcuts (D206), the page that holds
   // the listing the shortcuts card was, closing an open settings menu first:
   // a menu and a dialog never stack.
   it("? opens Settings at Shortcuts from either surface, the open menu closed first", async () => {
      await boot()
      const e = key("?")
      expect(e.defaultPrevented).toBe(true)
      expect(settingsPage.openSettings).toHaveBeenCalledTimes(1)
      expect(settingsPage.openSettings).toHaveBeenCalledWith("shortcuts")
      expect(dropdown.closeMenu).toHaveBeenCalledTimes(1)
      expect(dropdown.closeMenu.mock.invocationCallOrder[0]).toBeLessThan(
         settingsPage.openSettings.mock.invocationCallOrder[0],
      )
      hashTo("#3") // reader
      await flush()
      key("?")
      expect(settingsPage.openSettings).toHaveBeenCalledTimes(2)
      expect(settingsPage.openSettings).toHaveBeenLastCalledWith("shortcuts")
   })

   it("both keys are inert while typing in a text field", async () => {
      await boot()
      const input = document.querySelector(".srr-search-input") as HTMLInputElement
      nav.applyFilter.mockClear()
      const q = key("?", input)
      const slash = key("/", input)
      expect(settingsPage.openSettings).not.toHaveBeenCalled()
      expect(nav.applyFilter).not.toHaveBeenCalled()
      // Not merely ignored — not swallowed either, so the characters still type.
      expect(q.defaultPrevented).toBe(false)
      expect(slash.defaultPrevented).toBe(false)
   })

   it("? is inert while the picker overlay is open (its own UI owns the keyboard)", async () => {
      await boot()
      picker.isOpen.mockReturnValue(true)
      key("?")
      expect(settingsPage.openSettings).not.toHaveBeenCalled()
   })
})

describe("reader keymap — + / - (text size)", () => {
   beforeEach(() => {
      clearServiceWorker()
      localStorage.removeItem("srr-reading")
      document.documentElement.style.removeProperty("--prose-size")
   })
   const key = (k: string, mods: KeyboardEventInit = {}) => {
      const e = new KeyboardEvent("keydown", { key: k, bubbles: true, cancelable: true, ...mods })
      document.dispatchEvent(e)
      return e
   }

   it("steps the prose size in the reader, = riding with +", async () => {
      await boot()
      hashTo("#3")
      await flush()
      expect(key("+").defaultPrevented).toBe(true)
      expect(JSON.parse(localStorage.getItem("srr-reading")!).size).toBe(2)
      key("=")
      expect(JSON.parse(localStorage.getItem("srr-reading")!).size).toBe(3)
      key("-")
      key("-")
      expect(localStorage.getItem("srr-reading")).toBeNull() // back at the default
   })

   it("leaves Ctrl/⌘ +/- to the browser's page zoom", async () => {
      await boot()
      hashTo("#3")
      await flush()
      expect(key("+", { ctrlKey: true }).defaultPrevented).toBe(false)
      expect(key("-", { metaKey: true }).defaultPrevented).toBe(false)
      expect(localStorage.getItem("srr-reading")).toBeNull()
   })

   // Every Ctrl/⌘/Alt combination is the browser's (find, print, bookmark, a
   // location bar), never the reader's single-letter keymap (D156).
   it("leaves every Ctrl/⌘/Alt combination to the browser", async () => {
      await boot()
      hashTo("#3")
      await flush()
      const combos: [string, KeyboardEventInit][] = [
         ["f", { ctrlKey: true }],
         ["f", { metaKey: true }],
         ["p", { ctrlKey: true }],
         ["b", { ctrlKey: true }],
         ["d", { altKey: true }],
         ["r", { ctrlKey: true }],
      ]
      for (const [k, mods] of combos) expect([k, mods, key(k, mods).defaultPrevented]).toEqual([k, mods, false])
      for (const k of ["f", "p", "b", "d"]) expect([k, key(k).defaultPrevented]).toEqual([k, true])
   })
})

// A widget that owns a key (the seek slider, a playlist handle, the pane grip)
// claims it with preventDefault in its own bubble-phase listener; the document
// keymap stands down for it instead of also stepping the article.
describe("keymap — a key a widget already claimed", () => {
   beforeEach(clearServiceWorker)
   it("runs nothing for a defaultPrevented key", async () => {
      await boot()
      nav.fromHash.mockResolvedValue(showFeed({ has_left: true, has_right: true }))
      hashTo("#2")
      await flush()
      const widget = document.createElement("div")
      widget.addEventListener("keydown", (e) => e.preventDefault())
      document.body.appendChild(widget)
      try {
         nav.right.mockClear()
         widget.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowRight", bubbles: true, cancelable: true }))
         await flush()
         expect(nav.right).not.toHaveBeenCalled()
         // Positive control: the same key unclaimed steps.
         document.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowRight", bubbles: true, cancelable: true }))
         await flush()
         expect(nav.right).toHaveBeenCalled()
      } finally {
         widget.remove()
      }
   })
})

describe("reader keymap — the f key (open in a new tab)", () => {
   beforeEach(clearServiceWorker)
   it("the f key opens the current article link in a new tab", async () => {
      await boot()
      nav.fromHash.mockResolvedValue(
         showFeed({ article: { f: 1, a: 0, p: 0, t: "T", l: "http://example.com/a", c: "<p>x</p>" } }),
      )
      hashTo("#2") // into the reader, article carries a link
      await flush()
      const link = document.querySelector(".srr-open-original") as HTMLAnchorElement
      let modClick = false
      link.addEventListener("click", (e) => {
         const m = e as MouseEvent
         modClick = m.ctrlKey && m.metaKey
         e.preventDefault() // suppress jsdom navigation
      })
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "f", bubbles: true }))
      expect(modClick).toBe(true) // a ctrl/meta click = open in a new tab

      // No-op when the article has no link (the linkless render removes the href).
      nav.fromHash.mockResolvedValue(showFeed({ article: { f: 1, a: 0, p: 0, t: "T", l: "", c: "<p>x</p>" } }))
      hashTo("#3")
      await flush()
      const link2 = document.querySelector(".srr-open-original") as HTMLAnchorElement
      expect(link2.getAttribute("href")).toBeNull()
      expect(link2.hidden).toBe(true)
      let fired = false
      link2.addEventListener("click", () => (fired = true))
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "f", bubbles: true }))
      expect(fired).toBe(false)
   })
})

// FMT2a — a ★-saved article keeps its text forever (immutable packs) but loses
// its self-hosted media when the feed's retention window passes. The saved set
// is device-local, so only this device can keep those bytes.
// RDR12 — the tally already existed; nothing outside the app's own chrome read
// it, so an installed drr gave no sign anything had arrived until you opened it.
describe("unread badge + title readout", () => {
   const withBadging = async (run: (calls: { set: number[]; cleared: number }) => Promise<void>) => {
      const calls = { set: [] as number[], cleared: 0 }
      Object.defineProperty(navigator, "setAppBadge", {
         value: async (n: number) => void calls.set.push(n),
         configurable: true,
      })
      Object.defineProperty(navigator, "clearAppBadge", {
         value: async () => void calls.cleared++,
         configurable: true,
      })
      try {
         await run(calls)
      } finally {
         Object.defineProperty(navigator, "setAppBadge", { value: undefined, configurable: true })
         Object.defineProperty(navigator, "clearAppBadge", { value: undefined, configurable: true })
      }
   }

   afterEach(() => {
      nav.allUnread.mockReturnValue(0)
   })

   it("badges the [ALL] unread and leads the title with it", async () => {
      await withBadging(async (calls) => {
         nav.allUnread.mockReturnValue(7)
         await boot()
         await flush()
         expect(calls.set).toContain(7)
         // The count LEADS: a tab title truncates from the right, so a trailing
         // number is a notification nobody can see.
         expect(document.title.startsWith("(7) ")).toBe(true)
      })
   })

   it("clears the badge at zero — caught up is not 'no news'", async () => {
      await withBadging(async (calls) => {
         nav.allUnread.mockReturnValue(3)
         await boot()
         await flush()
         // A mark is one of the things that can zero it: the overlay moved.
         nav.allUnread.mockReturnValue(0)
         bumpRead()
         await flush()
         expect(calls.cleared).toBeGreaterThan(0)
         expect(document.title.startsWith("(")).toBe(false)
      })
   })

   it("re-tallies on an instance change", async () => {
      nav.allUnread.mockReturnValue(3)
      await boot()
      await flush()
      expect(document.title.startsWith("(3) ")).toBe(true)
      nav.allUnread.mockReturnValue(8)
      M!.instance.set("inst-2")
      await flush()
      expect(document.title.startsWith("(8) ")).toBe(true)
   })

   // An app badge outlives the session that set it — it sits on the installed
   // icon until something clears it. So a launch that finds everything already
   // read is exactly when clearAppBadge has to run: leaving last session's
   // number up is a notification for mail that was read on another device.
   it("clears a previous session's badge on a launch with nothing unread", async () => {
      await withBadging(async (calls) => {
         await boot()
         await flush()
         expect(calls.set).toEqual([])
         expect(calls.cleared).toBeGreaterThan(0)
         expect(document.title.startsWith("(")).toBe(false)
      })
   })

   it("runs without the Badging API at all (Firefox / iOS Safari keep the title)", async () => {
      nav.allUnread.mockReturnValue(5)
      await boot()
      await flush()
      expect(document.title.startsWith("(5) ")).toBe(true)
   })
})

// The tab titles name the reader drr (5a-n).
describe("tab titles", () => {
   it("names the list 'drr', a lane after it, and an article 'drr - <its title>'", async () => {
      await boot()
      expect(document.title).toBe("drr")
      nav.getCurrentFilterKey.mockReturnValue("news")
      M!.laneTokens.set(["news"])
      await flush()
      expect(document.title).toBe("drr · news")
      nav.fromHash.mockResolvedValue(showFeed())
      hashTo("#2")
      await flush()
      expect(document.title).toBe("drr - Title")
      nav.getCurrentFilterKey.mockReturnValue("")
   })
})

// PWA1 — a new worker taking over mid-session used to be completely silent.
describe("service-worker update notice", () => {
   const bar = () => document.querySelector(".srr-snackbar") as HTMLElement

   const bootWithSW = async (controller: object | null) => {
      const listeners: Record<string, (() => void)[]> = {}
      Object.defineProperty(navigator, "serviceWorker", {
         value: {
            controller,
            getRegistrations: () => Promise.resolve([]),
            addEventListener: (t: string, fn: () => void) => (listeners[t] ??= []).push(fn),
         },
         configurable: true,
      })
      await boot()
      return () => listeners.controllerchange?.forEach((fn) => fn())
   }
   afterEach(() => Object.defineProperty(navigator, "serviceWorker", { value: undefined, configurable: true }))

   it("tells you the reader changed under you, and offers the fix", async () => {
      const fire = await bootWithSW({ postMessage: vi.fn() })
      fire()
      expect(bar().hidden).toBe(false)
      expect(bar().textContent).toContain("Reader updated")
      expect((document.querySelector(".srr-snackbar-action") as HTMLElement).textContent).toBe("Reload")
   })

   it("says nothing on first install — that is the worker arriving, not a change", async () => {
      const fire = await bootWithSW(null)
      fire()
      expect(bar().hidden).toBe(true)
   })
})

describe("saved-article asset pinning", () => {
   // The wiring: app.ts registers pin-ui's effect over model.saved, and a save
   // made through saved.ts (the real module in this registry — only ./nav is
   // mocked) is pinned. The pinning rules themselves live in pin-ui.test.ts.
   const withSW = async (run: (sw: { postMessage: ReturnType<typeof vi.fn> }) => Promise<void>) => {
      const fakeSW = { postMessage: vi.fn() }
      Object.defineProperty(navigator, "serviceWorker", {
         value: { controller: fakeSW, getRegistrations: () => Promise.resolve([]), addEventListener: () => {} },
         configurable: true,
      })
      try {
         await run(fakeSW)
      } finally {
         Object.defineProperty(navigator, "serviceWorker", { value: undefined, configurable: true })
      }
   }
   const toggle = async (chron: number) =>
      (await import("./saved")).toggleSaved(chron, { savedMode: false, pos: -1, feed: -1 })

   const KEYS = ["assets/ab/0123456789abcdef.jpg", "assets/cd/fedcba9876543210.mp4"]

   it("pins the article's assets on a save made here and records the scope", async () => {
      await withSW(async (sw) => {
         data.loadArticle.mockResolvedValue({ f: 1, a: 0, p: 0, c: "<p>x</p>" })
         vi.mocked(extractAssetKeys).mockReturnValue(KEYS)
         await boot()
         await toggle(77)
         await flush()
         expect(sw.postMessage).toHaveBeenCalledWith({ type: "pin", names: KEYS, base: PACK_BASE.href })
         expect(listPins().get("~saved:inst-1:77")?.names).toEqual(KEYS)
      })
   })

   it("releases them on un-save — but only what nothing else still shows", async () => {
      await withSW(async (sw) => {
         // Another saved article shares the image; only the video is unique.
         pinFilter("~saved:inst-1:77", KEYS)
         pinFilter("~saved:inst-1:88", [KEYS[0]])
         await boot()
         // The state carries both saves: an applied saved op republishes the set (design §4.2).
         const core = await import("./state")
         core.applySavedOp(77, true, 1)
         core.applySavedOp(88, true, 2)
         await toggle(77)
         await flush()
         expect(sw.postMessage).toHaveBeenCalledWith(expect.objectContaining({ type: "unpin", names: [KEYS[1]] }))
         expect(listPins().has("~saved:inst-1:77")).toBe(false)
      })
   })

   it("pins nothing for a publish that is not a save made here", async () => {
      await withSW(async (sw) => {
         data.loadArticle.mockResolvedValue({ f: 1, a: 0, p: 0, c: "<p>x</p>" })
         vi.mocked(extractAssetKeys).mockReturnValue(KEYS)
         await boot()
         M!.saved.set([...M!.saved(), 77]) // a republish (merge, other tab) as the model sees it
         await flush()
         expect(sw.postMessage).not.toHaveBeenCalledWith(expect.objectContaining({ type: "pin" }))
      })
   })
})

describe("guard() — a landing that lost its premise (nav.isStaleLanding)", () => {
   const popup = $popup
   const superseded = () => Object.assign(new Error("superseded"), { name: "SupersededLanding" })

   it("is dropped silently: no error popup, no retry", async () => {
      await boot()
      nav.left.mockRejectedValueOnce(new data.InstanceChangedError("GET /api/list: the server's instance changed"))
      const prev = document.querySelector(".srr-prev") as HTMLButtonElement
      prev.disabled = false
      prev.click()
      await flush()
      expect(nav.left).toHaveBeenCalledTimes(1)
      expect(popup().open).toBe(false)
      nav.left.mockRejectedValueOnce(superseded()) // a newer entry replaced its lane (5f-b)
      prev.disabled = false
      prev.click()
      await flush()
      expect(popup().open).toBe(false)
      nav.left.mockRejectedValueOnce(new Error("GET /api/list: 500")) // any other failure still reports
      prev.disabled = false
      prev.click()
      await flush()
      expect(popup().open).toBe(true)
   })

   // The list paths report through showError without guard(): a scroll page, a
   // list build, the effects' list error.
   it("is dropped on a list path too", async () => {
      await boot()
      const onListError = (list.setup.mock.calls[0] as unknown[])[3] as (e: unknown) => void
      onListError(new data.InstanceChangedError("GET /api/list: the server's instance changed"))
      onListError(superseded())
      expect(popup().open).toBe(false)
      onListError(new Error("GET /api/list: 500"))
      expect(popup().open).toBe(true)
   })
})

// The lane's end (nav.LaneEnd) is no failure. A chrome armed before the end
// was known (a placing page that failed) steps into it, and guard() answers
// that the way a disabled arrow does: the margin bell, never the error popup
// (the 5k triage's review).
describe("guard() — a step past the lane's end rings the edge bell (nav.laneEndSide)", () => {
   const popup = $popup
   const article = () => document.querySelector("article.srr-reader") as HTMLElement
   const laneEnd = (side: "prev" | "next") =>
      Object.assign(new Error(`no ${side === "prev" ? "left" : "right"} match`), { name: "LaneEnd", side })
   const open = async () => {
      await boot()
      nav.fromHash.mockResolvedValue(showFeed({ has_left: true, has_right: true }))
      hashTo("#2")
      await flush()
   }

   it("an armed Next that meets the lane's end bumps the edge, with no popup", async () => {
      await open()
      nav.right.mockRejectedValueOnce(laneEnd("next"))
      const next = document.querySelector(".srr-next") as HTMLButtonElement
      next.disabled = false
      next.click()
      await flush()
      expect(nav.right).toHaveBeenCalled()
      expect(popup().open).toBe(false)
      expect(article().classList.contains("srr-bell-right")).toBe(true)
      expect(next.classList.contains("srr-edge-pulse")).toBe(true)
   })

   it("…and so do → and ← from the keyboard, each at its own end", async () => {
      await open()
      ;(document.querySelector(".srr-next") as HTMLButtonElement).disabled = false
      ;(document.querySelector(".srr-prev") as HTMLButtonElement).disabled = false
      nav.right.mockRejectedValueOnce(laneEnd("next"))
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowRight", bubbles: true, cancelable: true }))
      await flush()
      expect(nav.right).toHaveBeenCalled()
      expect(article().classList.contains("srr-bell-right")).toBe(true)
      nav.left.mockRejectedValueOnce(laneEnd("prev"))
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowLeft", bubbles: true, cancelable: true }))
      await flush()
      expect(nav.left).toHaveBeenCalled()
      expect(article().classList.contains("srr-bell-left")).toBe(true)
      expect(popup().open).toBe(false)
   })
})

// A crossing's own flush starts the resting probe, and relayoutPane's list
// rebuild then holds rendering past it: the dropped paint must come back once
// the rebuild reaches first paint, or the pane stays blank beside the list.
describe("split — the resting pane after a crossing from the narrow list", () => {
   const article = () => document.querySelector("article.srr-reader") as HTMLElement
   const crossWhileTheListBuilds = async () => {
      let finish!: () => void
      list.show.mockImplementationOnce(() => new Promise<void>((r) => (finish = r)))
      crossSplit(true)
      await flush()
      finish()
      await flush()
      await flush()
   }

   it("paints the resting panel when the list's rebuild outlasts the resting probe", async () => {
      stubBreakpoint(false)
      try {
         await boot("#!")
         expect(article().classList.contains("srr-reader-empty")).toBe(false) // narrow: nothing painted
         await crossWhileTheListBuilds()
         expect(nav.restingState).toHaveBeenCalled()
         expect(article().classList.contains("srr-reader-empty")).toBe(true)
      } finally {
         crossSplit(false)
         vi.unstubAllGlobals()
      }
   })

   it("a split reload onto a caught-up reading position builds the list pane beside the placeholder", async () => {
      stubBreakpoint(true)
      try {
         nav.fromHash.mockResolvedValue({ ...showFeed(), placeholder: true })
         await boot("#5")
         expect(article().classList.contains("srr-reader-empty")).toBe(true)
         expect(list.show.mock.calls.length + list.followCursor.mock.calls.length).toBeGreaterThan(0)
      } finally {
         crossSplit(false)
         vi.unstubAllGlobals()
      }
   })

   it("replaces the old instance's article a narrow instance change left in the pane", async () => {
      stubBreakpoint(false)
      try {
         await boot("#2")
         expect(document.querySelector(".srr-content")!.textContent).toContain("body")
         hashTo("#!")
         await flush()
         data.instance.mockReturnValue("inst-2")
         M!.instance.set("inst-2") // a restore adopted by a poll: its id 2 is another article
         expect(M!.readerPainted()).toBe(false)
         await crossWhileTheListBuilds()
         expect(article().classList.contains("srr-reader-empty")).toBe(true)
         expect(document.querySelector(".srr-content")!.textContent).not.toContain("body")
      } finally {
         crossSplit(false)
         vi.unstubAllGlobals()
      }
   })

   describe("a search pane built by following the cursor", () => {
      const searching = () => document.body.classList.contains("srr-searching")
      // The list pane's build path here is list.followCursor (a rebuild it
      // started), not renderListSurface — the bar must still come up after it.
      const landOnASearchHit = () =>
         nav.fromHash.mockImplementationOnce(async () => {
            nav.isSearchFilter.mockReturnValue(true)
            seedCursor(31)
            return showFeed()
         })
      beforeEach(() => list.followCursor.mockImplementation(() => Promise.resolve()))
      afterEach(() => {
         list.followCursor.mockReset()
         nav.isSearchFilter.mockReturnValue(false)
         document.body.classList.remove("srr-searching") // boot() resets the body's children, not its classes
      })

      it("shows the bar beside a search deep link booted at split", async () => {
         stubBreakpoint(true)
         try {
            landOnASearchHit()
            await boot("#31!q%3Atitle")
            expect(list.followCursor).toHaveBeenCalled()
            expect(searching()).toBe(true)
         } finally {
            crossSplit(false)
            vi.unstubAllGlobals()
         }
      })

      it("shows the bar when a narrow search reader widens", async () => {
         stubBreakpoint(false)
         try {
            landOnASearchHit()
            await boot("#31!q%3Atitle")
            expect(searching()).toBe(false) // the phone reader hides the list pane
            crossSplit(true)
            await flush()
            expect(searching()).toBe(true)
         } finally {
            crossSplit(false)
            vi.unstubAllGlobals()
         }
      })
   })
})

// A hidden pane stays laid out at its real width (visibility, not display:none),
// so hiding or showing it moves nothing the list measured: its rows, their
// pinned heights and its scroll are all still right.
describe("the pane's hide/show re-lays out only what moved", () => {
   const pressL = () => document.dispatchEvent(new KeyboardEvent("keydown", { key: "l", bubbles: true }))
   afterEach(() => document.documentElement.style.removeProperty("--split-pane-open-w"))

   it("L hides and shows the pane without rebuilding the list", async () => {
      stubBreakpoint(true)
      try {
         await boot()
         list.show.mockClear()
         list.invalidate.mockClear()
         pressL()
         await flush()
         expect(document.body.classList.contains("srr-pane-hidden")).toBe(true)
         pressL()
         await flush()
         expect(document.body.classList.contains("srr-pane-hidden")).toBe(false)
         expect(list.invalidate).not.toHaveBeenCalled()
         expect(list.show).not.toHaveBeenCalled()
      } finally {
         crossSplit(false)
         vi.unstubAllGlobals()
      }
   })

   it("still re-lays the list out once the pane's width differs from what it was built at", async () => {
      stubBreakpoint(true)
      try {
         await boot()
         list.show.mockClear()
         list.invalidate.mockClear()
         document.documentElement.style.setProperty("--split-pane-open-w", "500px") // rows re-wrap at 500
         pressL()
         await flush()
         expect(list.invalidate).toHaveBeenCalledTimes(1)
         expect(list.show).toHaveBeenCalledTimes(1)
      } finally {
         crossSplit(false)
         vi.unstubAllGlobals()
      }
   })

   // D148: a window resize re-clamps the pane's width (pane.ts), and
   // once the resize settles the split list re-lays out at it, as after a grip
   // settle: its rows re-wrap at the new width. Once, not per frame.
   const openW = () => document.documentElement.style.getPropertyValue("--split-pane-open-w")
   const resize = (w: number) => {
      vi.stubGlobal("innerWidth", w)
      window.dispatchEvent(new Event("resize"))
   }
   const settleResize = async () => {
      await new Promise((r) => setTimeout(r, RESIZE_SETTLE_MS + 50))
      await flush()
   }

   it("re-lays the split list out once a resize that re-clamped the pane settles", async () => {
      stubBreakpoint(true)
      vi.stubGlobal("innerWidth", 2560)
      localStorage.setItem(PANE_WIDTH_KEY, "896")
      try {
         await boot()
         expect(openW()).toBe("896px")
         list.show.mockClear()
         list.invalidate.mockClear()
         resize(1800)
         resize(1600)
         await settleResize()
         expect(openW()).toBe("560px")
         expect(list.invalidate).toHaveBeenCalledTimes(1)
         expect(list.show).toHaveBeenCalledTimes(1)
      } finally {
         crossSplit(false)
         vi.unstubAllGlobals()
      }
   })

   // Off split the list spans the window: the re-clamp a phone's rotation makes
   // moves no row, so it rebuilds nothing.
   it("rebuilds nothing off split, where the pane's width moves no row", async () => {
      stubBreakpoint(false)
      vi.stubGlobal("innerWidth", 390)
      try {
         await boot()
         expect(openW()).toBe("280px")
         list.show.mockClear()
         list.invalidate.mockClear()
         resize(844)
         await settleResize()
         expect(openW()).toBe("380px")
         expect(list.invalidate).not.toHaveBeenCalled()
         expect(list.show).not.toHaveBeenCalled()
      } finally {
         vi.unstubAllGlobals()
      }
   })
})

// Native media controls are shadow DOM: a key pressed on them reaches the
// document's keymap with the <audio>/<video> host as its target. The arrows
// there are the browser's seek and volume steps, so the keymap stands down,
// as it does for a text field (gestures.ts's onScrubber is the touch twin).
describe("keymap — a key on focused in-article media", () => {
   const keyOn = (t: EventTarget, k: string) => {
      const e = new KeyboardEvent("keydown", { key: k, bubbles: true, cancelable: true })
      t.dispatchEvent(e)
      return e
   }

   it("leaves the arrows and the letter keys to an <audio controls> in the article", async () => {
      await boot()
      nav.fromHash.mockResolvedValue(showFeed({ has_left: true, has_right: true }))
      hashTo("#2")
      await flush()
      nav.getFilterEntries.mockReturnValue(["", "news", "7"])
      const audio = document.createElement("audio")
      audio.controls = true
      document.querySelector(".srr-content")!.append(audio)
      nav.left.mockClear()
      nav.right.mockClear()
      nav.cycleFilter.mockClear()
      for (const k of ["ArrowRight", "ArrowLeft", "ArrowUp", "ArrowDown", "a", "d", "w", "s"])
         expect([k, keyOn(audio, k).defaultPrevented]).toEqual([k, false])
      await flush()
      expect(nav.right).not.toHaveBeenCalled()
      expect(nav.left).not.toHaveBeenCalled()
      expect(nav.cycleFilter).not.toHaveBeenCalled()
      // Positive control: the same key off the media steps.
      expect(keyOn(document, "ArrowRight").defaultPrevented).toBe(true)
      await flush()
      expect(nav.right).toHaveBeenCalled()
   })

   it("leaves the list's cycle keys to a focused <video>", async () => {
      await boot()
      nav.getFilterEntries.mockReturnValue(["", "news", "7"])
      const video = document.createElement("video")
      video.controls = true
      document.body.append(video)
      try {
         nav.cycleToken.mockClear()
         for (const k of ["ArrowUp", "ArrowDown"]) expect(keyOn(video, k).defaultPrevented).toBe(false)
         await flush()
         expect(nav.cycleToken).not.toHaveBeenCalled()
      } finally {
         video.remove()
      }
   })
})

// picker.ts — the feed / tag filter picker: a full-viewport overlay opened by
// the toolbar's filter button (.srr-filter, both surfaces). Ephemeral (not
// hash-routed) and fixed-position, so the list underneath keeps its scroll
// position untouched while it's open. It owns the filter rows ([ALL], ★ Saved,
// tag groups, feeds and watch rules — source-color chips, health-tinted labels,
// unread badges) and the feed/tag/rule/store info dialogs, opened via the header "Info"
// stats toggle: while it's pressed, tapping a row shows that row's detail card
// instead of filtering (the per-row ⓘ buttons this replaces are gone). Picking
// a row normally closes the overlay and re-filters the LIST (app.ts onSelect →
// selectFilter). It also owns the header "Show read" toggle (the unread-only
// view mode — onToggleShowRead flips it via app.ts, which reconciles the
// surface underneath, then the picker re-renders its own rows). The remaining
// settings live on the now-viewing readout's anchored menu (app.ts
// openSettingsMenu), which borrows renderStatus() below for its status footer.
//
// RDR9 ("picker ergonomics at scale") adds three things to that panel, all of
// them local to this module: a type-to-filter row search in the header, a
// remembered scroll offset across opens, and a "★ Favorites" lane above the tag
// groups fed by a third header row-mode.
//
// Manage mode (admin-integration design §4.1) is the fourth row mode: while
// the header's pencil is pressed, tapping a FEED row opens its editor (a
// native <dialog> above the overlay, manage/feed-editor.ts) and every other
// row is inert; the header's "Add feed…" button opens the empty editor. The
// feed card's actions row carries "Edit feed…" beside "Fetch now", and the
// store card ([ALL]) carries the store's pulse, "Fetch all" and "Maintenance…".
import { apiStream, ApiError } from "./api"
import { VERSION } from "./base"
import * as data from "./data"
import { openModal } from "./dropdown"
import {
   ageSince,
   countBadge,
   el,
   formatBytes,
   formatDate,
   isStale,
   STALE_AFTER_SEC,
   stampSrc,
   timeAgoProse,
} from "./fmt"
import { FAVORITES_KEY } from "./keys"
import { errText } from "./manage/api"
import { addFeed, editFeed } from "./manage/feed-editor"
import { fetchAll } from "./manage/fetch"
import { pulseMessage, storePulse, type Pulse } from "./manage/health"
import { showMaintenanceDialog } from "./manage/maintenance"
import type { FeedProgress } from "./manage/types"
import * as nav from "./nav"
import * as refresh from "./refresh"
// The row search folds through search.ts's `fold` — the SAME normalizer the
// article index uses (NFD, marks stripped, per-rune lowercase, non-alphanumerics
// as separators, mirrored byte-for-byte with the Go writer). Typing "ambito"
// finds "Ámbito" in the picker exactly as it does in search, and there is one
// folding rule in the reader rather than a hand-synced second copy — the same
// argument urlish.ts makes for its URL regexes.
import { fold } from "./search"
import { readSSE } from "./sse"
import { readIdSet, writeIdSet } from "./storage"
import { URL_DENY } from "./urlish"

// A feed as the resident /api/state lists it (data.ts, step-5 design §4.5).
type Feed = data.Feed

export type PickerHooks = {
   // Pick a filter (feed id / tag / "" for [ALL] / ~saved). The caller closes the
   // overlay and shows the LIST under that filter.
   onSelect: (token: string) => void
   // Escape / ✕ → close the overlay back to the list.
   onClose: () => void
   // Flip the unread-only ("Show read") view mode. app.ts owns the nav flip + the
   // surface reconciliation (list rebuild / reader re-probe); the picker only
   // re-renders its own rows afterward (their visibility tracks the mode).
   onToggleShowRead: () => void
}

let root: HTMLElement
let filterBox: HTMLElement
// The header's "Show read" toggle button — aria-pressed tracks the mode (pressed
// = read articles shown = unread-only OFF), synced on every render().
let showReadBtn: HTMLElement
// The header's "Info" stats toggle — while pressed, tapping a filter row opens
// its detail card instead of filtering.
let statsBtn: HTMLElement
// The header's "★" favorites toggle (RDR9) — while pressed, tapping a FEED row
// marks/unmarks it instead of filtering.
let favBtn: HTMLElement
// The header's Manage toggle — while pressed, tapping a FEED row opens its
// editor — and the "Add feed…" button it reveals.
let manageBtn: HTMLElement
let addBtn: HTMLButtonElement
// What a row tap MEANS. One variable, not booleans, because the modes are
// mutually exclusive by construction: entering one leaves the others, and a tap
// can never mean two things at once. Ephemeral — reset to "pick" on every
// open(), so the overlay always comes up in its primary picking mode.
type RowMode = "pick" | "info" | "fav" | "manage"
let rowMode: RowMode = "pick"
let hooks: PickerHooks
// The type-to-filter row search (RDR9).
let searchInput: HTMLInputElement
let searchClearBtn: HTMLElement
// The live query, already trimmed. Applied as a VISIBILITY pass over the rows
// that are already in the DOM (applyQuery) rather than a re-render: rebuilding
// per keystroke would rebuild every row, badge included, for nothing.
let query = ""
// Where the panel was scrolled when the query started, restored when it clears —
// narrowing parks you at the top, un-narrowing puts you back.
let preQueryTop = 0
// The "no rows match" note, created with the rows so applyQuery only toggles it.
let emptyNote: HTMLElement | null = null
// Scroll memory across opens (RDR9). Module state, deliberately NOT
// localStorage: it is a within-session convenience ("I was halfway down the
// feed list a moment ago"), and after a reload the row set is rebuilt from a
// store that may have changed underneath, so a persisted offset would land
// somewhere arbitrary. `sig` is the row set the offset was measured against —
// a different one lands at the top, which is the old behaviour.
let scrollMemo: { sig: string; top: number } | null = null
// Signature of the rows currently rendered (see rowSignature).
let rowSig = ""
// Focus restore target across open/close — the readout button that opened the
// overlay (mirrors the modals' restore discipline).
let restoreFocus: HTMLElement | null = null
// The feed / tag info modal (a top-level sibling of the picker overlay, like the
// image-proxy / backup dialogs). Refs grabbed in setup(); closeInfo holds the
// open dialog's teardown for its ✕ button.
let infoDialog: HTMLElement | null = null
let infoTitleEl: HTMLElement
let infoBodyEl: HTMLElement
let closeInfo: (() => void) | null = null

export function setup(el: HTMLElement, h: PickerHooks): void {
   root = el
   hooks = h
   filterBox = el.querySelector(".srr-picker-filter") as HTMLElement
   ;(el.querySelector(".srr-picker-close") as HTMLElement).addEventListener("click", () => hooks.onClose())
   // The "Show read" toggle: flip the mode via app.ts. The rows re-render for
   // the new mode through the pickerRows effect (model.unreadOnly moved); a
   // render here as well would only build the panel twice. The overlay stays
   // open — you keep browsing feeds after flipping.
   showReadBtn = el.querySelector(".srr-picker-showread") as HTMLElement
   showReadBtn.addEventListener("click", () => hooks.onToggleShowRead())
   statsBtn = el.querySelector(".srr-picker-info") as HTMLElement
   statsBtn.addEventListener("click", () => setRowMode(rowMode === "info" ? "pick" : "info"))
   favBtn = el.querySelector(".srr-picker-fav") as HTMLElement
   favBtn.addEventListener("click", () => setRowMode(rowMode === "fav" ? "pick" : "fav"))
   manageBtn = el.querySelector(".srr-picker-manage") as HTMLElement
   manageBtn.addEventListener("click", () => setRowMode(rowMode === "manage" ? "pick" : "manage"))
   // "Add feed…" shows only in manage mode (setRowMode toggles its hidden
   // property); the editor loads the overview snapshot itself.
   addBtn = el.querySelector(".srr-picker-add") as HTMLButtonElement
   addBtn.addEventListener("click", () => void addFeed())
   // The type-to-filter search (RDR9). No debounce: the work per keystroke is a
   // class toggle over rows already in the DOM, not a fetch or a rebuild.
   searchInput = el.querySelector(".srr-picker-search-input") as HTMLInputElement
   searchClearBtn = el.querySelector(".srr-picker-search-clear") as HTMLElement
   searchInput.addEventListener("input", () => setQuery(searchInput.value))
   searchClearBtn.addEventListener("click", () => {
      setQuery("")
      searchInput.focus()
   })
   // Escape is progressive: with a query up it clears the query and the overlay
   // STAYS — after typing, the first Escape means "undo the narrowing", not
   // "throw the panel away". Once the query is empty it is not handled here at
   // all, so app.ts's document-level handler closes the overlay exactly as it
   // always did; a claimed (preventDefault) Escape is one it stands down for.
   root.addEventListener("keydown", (e) => {
      if (e.key !== "Escape" || query === "") return
      e.preventDefault()
      setQuery("")
   })
   // Delegated filter pick: every row carries data-value (feed id / tag / "" /
   // ~saved). The tag collapse toggle stops its own click, but guard anyway.
   // In info mode the same tap routes to the row's detail card instead, in
   // favorites mode to its ★ mark, and in manage mode to its editor.
   filterBox.addEventListener("click", (e) => {
      const t = e.target as HTMLElement
      if (t.closest(".srr-tag-toggle")) return
      const a = t.closest("[data-value]") as HTMLElement | null
      if (!a) return
      e.preventDefault()
      if (rowMode === "info") openRowInfo(a.dataset.value!)
      else if (rowMode === "fav") toggleFavorite(a.dataset.value!)
      else if (rowMode === "manage") openRowManage(a.dataset.value!)
      else hooks.onSelect(a.dataset.value!)
   })
   infoDialog = document.querySelector(".srr-info-dialog")
   if (infoDialog) {
      infoTitleEl = infoDialog.querySelector(".srr-info-title") as HTMLElement
      infoBodyEl = infoDialog.querySelector(".srr-info-body") as HTMLElement
      ;(infoDialog.querySelector(".srr-info-close") as HTMLElement).addEventListener("click", () => closeInfo?.())
   }
}

export function isOpen(): boolean {
   return !root.hidden
}

export function open(): void {
   if (root.hidden) restoreFocus = document.activeElement as HTMLElement | null
   setRowMode("pick")
   // A query does not survive a close: a panel that comes up already narrowed
   // reads as "my feeds are missing", the same trap statsMode avoids by
   // resetting. The remembered SCROLL offset below is the opposite case — it
   // hides nothing, it only picks where the same full list starts.
   setQuery("")
   render()
   root.hidden = false
   // The overlay owns its own scroll (the list's window scroll is untouched
   // underneath). Come back where you left off — but only when the panel still
   // describes the same rows: a store refresh that added or dropped feeds, or a
   // Show-read flip, makes a remembered offset point at a different lane, so
   // those land at the top ([ALL] / ★ Saved first) exactly as before.
   root.scrollTop = scrollMemo && scrollMemo.sig === rowSig ? scrollMemo.top : 0
   // Focus the overlay container so Escape/arrows land here without painting a
   // row pre-selected (:focus-visible fires on programmatic focus — the same
   // reasoning as the context menu's container focus).
   root.tabIndex = -1
   root.focus()
}

// Open the picker already in Manage mode — the settings menu's "Manage
// feeds…" row (admin-integration design §4.1), the pointer home of the header
// pencil toggle, which is otherwise the only way in. Same panel, same rows:
// only what a row tap means differs, and the toggle reads as pressed.
export function openManage(): void {
   open()
   setRowMode("manage")
}

export function close(): void {
   if (root.hidden) return
   // Remember where the panel was, against the row set that offset describes.
   // An offset measured while a query was narrowing the list describes rows
   // that are about to come back, so it is worth nothing — remember the top.
   scrollMemo = { sig: rowSig, top: query === "" ? root.scrollTop : 0 }
   root.hidden = true
   restoreFocus?.focus()
   restoreFocus = null
}

export function render(): void {
   // Pressed = read articles are shown (unread-only OFF) — the button reads as
   // "this option is active", the standard toggle-button semantic.
   showReadBtn.setAttribute("aria-pressed", String(!nav.isUnreadOnly()))
   renderFilterList()
}

// The header mode toggles: they flip what a row tap MEANS (pick the filter /
// open the row's detail card / mark it a favorite / edit the feed). The rows
// themselves don't change — the root classes are styling hooks for each
// mode's cursor and affordance, and the pressed button is what announces the
// changed meaning. "Add feed…" is manage mode's one extra control, so it is
// shown with the mode (the hidden PROPERTY, not a class: styles.css's
// [hidden] rules would outrank a display override).
function setRowMode(m: RowMode): void {
   rowMode = m
   statsBtn.setAttribute("aria-pressed", String(m === "info"))
   favBtn.setAttribute("aria-pressed", String(m === "fav"))
   manageBtn.setAttribute("aria-pressed", String(m === "manage"))
   root.classList.toggle("srr-picker-statsmode", m === "info")
   root.classList.toggle("srr-picker-favmode", m === "fav")
   root.classList.toggle("srr-picker-managemode", m === "manage")
   addBtn.hidden = m !== "manage"
}

// A manage-mode row tap. Only FEEDS have an editor — a tag, a watch rule and
// the scope chips are inert here, the same way ★ Saved is inert in stats
// mode. The editor loads its snapshot and notices a failure itself.
function openRowManage(value: string): void {
   const id = nav.feedIdOf(value)
   if (id === null || data.db.feeds[id] === undefined) return
   void editFeed(id)
}

// ── Type-to-filter (RDR9) ────────────────────────────────────────────────────

// The haystack a row is matched against, folded ONCE at build time and parked on
// the node. Not the row's textContent: that carries an "×12" unread badge,
// which would make a numeric query match arbitrary rows.
function stampMatch(el: HTMLElement, ...parts: string[]): void {
   el.dataset.match = fold(parts.join(" "))
}

function rowMatches(el: HTMLElement, q: string): boolean {
   return (el.dataset.match ?? "").includes(q)
}

// Set the live query and re-run the visibility pass. Called from the input, the
// ✕ clear, Escape, and open() (which always resets it).
function setQuery(next: string): void {
   const q = next.trim()
   if (searchInput.value !== next) searchInput.value = next // programmatic clears
   if (q === query) return
   // Entering the narrowed view parks the scroll at the top (the matches are up
   // there, wherever you had scrolled to); leaving it puts you back.
   if (query === "" && q !== "") preQueryTop = root.scrollTop
   query = q
   searchClearBtn.hidden = q === ""
   root.classList.toggle("srr-picker-filtering", q !== "")
   applyQuery()
   root.scrollTop = q === "" ? preQueryTop : 0
}

// Narrow the rendered rows to the query — a class toggle over nodes that are
// already in the DOM, so the unread badges on them are untouched. `srr-qhidden`
// is its OWN hide reason, composing with the
// unread-only mode's `srr-hidden` rather than fighting it: a row hidden as
// fully-read stays hidden whether or not it matches.
function applyQuery(): void {
   const q = fold(query)
   const on = q !== ""
   let hits = 0
   // Apply the query verdict to one row and report whether it actually SHOWS.
   // "Shows" is the query verdict AND the mode's own srr-hidden — otherwise a
   // store whose matches are all fully-read would claim results and show none.
   // It returns the answer rather than closing over the counter because the
   // tag-group loop below counts per group before folding into the total, and
   // re-inlining the rule there is how the two spellings drifted apart.
   const show = (el: HTMLElement, vis: boolean): boolean => {
      el.classList.toggle("srr-qhidden", !vis)
      return vis && !el.classList.contains("srr-hidden")
   }

   // Tag groups: a header that matches shows its whole group; otherwise the
   // group survives on its matching members alone. Either way a surviving group
   // is force-expanded while filtering — a collapsed group would answer a query
   // with an empty panel.
   for (const group of filterBox.querySelectorAll<HTMLElement>(".srr-tag-group")) {
      const header = group.querySelector<HTMLElement>(".srr-tag-header")
      const whole = !on || (header !== null && rowMatches(header, q))
      let shown = 0
      for (const item of group.querySelectorAll<HTMLElement>(".srr-tag-item")) {
         if (show(item, whole || rowMatches(item, q))) shown++
      }
      const vis = whole || shown > 0
      group.classList.toggle("srr-qhidden", !vis)
      group.classList.toggle("srr-qexpand", on && vis)
      if (vis) hits += Math.max(shown, 1)
   }
   // Untagged feeds and the two scope chips, each on its own.
   for (const row of filterBox.querySelectorAll<HTMLElement>(":scope > a[data-value], .srr-scope-chip")) {
      if (show(row, !on || rowMatches(row, q))) hits++
   }
   // The tag separator is a rule between two groups of rows; with either side
   // filtered away it would be a stray line.
   for (const sep of filterBox.querySelectorAll<HTMLElement>(".srr-tag-sep")) sep.classList.toggle("srr-qhidden", on)
   if (emptyNote) {
      emptyNote.hidden = !on || hits > 0
      emptyNote.textContent = `No feeds or tags match “${query}”`
   }
}

// ── Favorites (RDR9) ─────────────────────────────────────────────────────────

// The favorite feed ids, device-local, under the one store's key (keys.ts
// FAVORITES_KEY, the home spelling `srr-favorites`). Storage that throws
// (private mode, disabled by policy) degrades to "no favorites"; the lane is a
// convenience and must never be able to break the panel.
function readFavorites(): Set<number> {
   return readIdSet(FAVORITES_KEY)
}

function writeFavorites(ids: Set<number>): void {
   writeIdSet(FAVORITES_KEY, ids)
}

// A favorites-mode row tap. Only FEEDS have favorites — a tag is already a lane
// and the scope chips are meta filters, so both are inert here, the same way
// ★ Saved is inert in stats mode.
function toggleFavorite(value: string): void {
   const id = nav.feedIdOf(value)
   if (id === null) return
   const favs = readFavorites()
   if (!favs.delete(id)) favs.add(id)
   writeFavorites(favs)
   // The lane is part of the rendered rows, so the mark rebuilds them. Hold the
   // offset across the rebuild so the row you just tapped stays under your
   // thumb (the lane appearing or vanishing above it still shifts the rows by
   // its own height — that motion IS the feedback for the mark).
   const top = root.scrollTop
   render()
   root.scrollTop = top
}

// ── Filter list ──────────────────────────────────────────────────────────────

// The row's label. It rides in its own span so a flex row (scope chip / feed /
// tag header / watch rule — every row is one) ellipsizes it while chips and
// counts keep their size.
function rowTitle(text: string): HTMLSpanElement {
   const title = el("span", "srr-row-title")
   title.textContent = text
   return title
}

// `match` is the type-to-filter haystack, defaulting to the visible text. A feed
// passes its tag as a second term, and it has to arrive HERE rather than be
// stamped over afterwards: a second stampMatch call re-folds the row (NFD + a
// per-rune walk) for every feed on every render, and silently made this one dead.
function link(value: string, text: string, className: string, ...match: string[]): HTMLAnchorElement {
   const a = document.createElement("a")
   a.href = "#"
   a.dataset.value = value
   stampMatch(a, ...(match.length ? match : [text]))
   a.appendChild(rowTitle(text))
   a.className = className
   return a
}

// Feed-health grade for the row's health tint (ported from dropdown.ts). "" healthy,
// "warn" amber, "crit" red. Degrades gracefully when the new vitals are absent.
// The warn threshold IS fmt's — one definition of "3 days without a successful
// fetch", so retuning it moves the status footer's flag and this per-feed row
// tint together. The CONSTANT rather than isStale() itself: the subjects differ
// (the store's fetched_at there, a feed's last_ok here), and sharing the
// predicate would make one spy govern both in the tests. CRIT is picker's own.
const STALE_CRIT_SEC = 14 * 86400
const FAIL_STREAK_CRIT = 3
function feedGrade(ch: Feed): "" | "warn" | "crit" {
   const ferr = ch.ferr ?? ""
   const streak = ch.fail_streak ?? 0
   const lastOK = ch.last_ok ?? 0
   if (ferr || streak >= FAIL_STREAK_CRIT) return "crit"
   if (lastOK > 0) {
      const ageSec = ageSince(lastOK)
      if (ageSec >= STALE_CRIT_SEC) return "crit"
      if (ageSec >= STALE_AFTER_SEC) return "warn"
   }
   return ""
}

function srcChip(feedId: number): HTMLSpanElement {
   const s = el("span", "srr-src-chip")
   stampSrc(s, feedId)
   s.setAttribute("aria-hidden", "true")
   return s
}

function feedLink(ch: Feed, className: string, fav: boolean): HTMLAnchorElement {
   // A feed is findable by its tag as well as its name: typing a desk shows the
   // feeds filed under it even when the collapsed group header is off screen.
   const a = link(String(ch.id), ch.title, `${className} srr-feed-row`.trim(), ch.title, ch.tag ?? "")
   if (fav) {
      a.dataset.fav = "1"
      const star = el("span", "srr-fav-star")
      // aria-hidden: the ★ Favorites lane, with a real text header, is what
      // carries this membership non-visually — the glyph would otherwise read
      // out on every row of that lane AND its twin in the tag group.
      star.setAttribute("aria-hidden", "true")
      star.textContent = "★"
      a.appendChild(star)
   }
   const grade = feedGrade(ch)
   if (grade !== "") {
      const ferr = ch.ferr ?? ""
      if (ferr) {
         a.title = ferr
         a.setAttribute("aria-label", `${ch.title} — feed error: ${ferr}`)
      } else {
         // Stale-by-age (no ferr): give the row a non-color text cue too, so the
         // health state reaches screen-reader / hover users, not just sighted ones.
         const note = grade === "crit" ? "feed may be unavailable" : "feed may be stale"
         a.title = note
         a.setAttribute("aria-label", `${ch.title} — ${note}`)
      }
      // Health shows as a label tint (data-grade → CSS colors the title). No
      // leading dot, so the label's left edge is unchanged. The title/aria-label
      // (above) carries the state non-visually.
      a.dataset.grade = grade
   }
   a.prepend(srcChip(ch.id))
   return a
}

// The inline unread count, reading as one phrase with the name it follows:
// "Source ×12" (italic, slightly smaller — CSS).
function unreadBadge(n: number): HTMLSpanElement {
   const s = el("span", "srr-unread")
   s.textContent = `×${countBadge(n)}`
   return s
}

// Which tag group to auto-expand: the active tag filter, or the tag of the active
// single-feed filter so you can see where you are.
function activeTag(): string {
   const key = nav.getCurrentFilterKey()
   if (key === "" || key === nav.SAVED_TOKEN) return ""
   const id = nav.feedIdOf(key)
   if (id !== null) return data.db.feeds[id]?.tag ?? ""
   return key
}

// A tag group's collapse chevron — one builder for the ★ Favorites lane and the
// regular tag groups, so the collapse behavior cannot drift between them. It
// stops its own click so the header's delegated filter-pick never fires.
function collapseToggle(groupDiv: HTMLElement): HTMLElement {
   const toggle = el("span", "srr-tag-toggle")
   toggle.addEventListener("click", (e) => {
      e.preventDefault()
      e.stopPropagation()
      groupDiv.classList.toggle("srr-tag-collapsed")
   })
   return toggle
}

// The rendered row set, as a string: the ordered row tokens plus the view mode
// that decides which of them are visible. Two opens with the same signature are
// looking at the same panel, which is exactly when a remembered scroll offset
// still points at the row it was measured against. (Deliberately coarse: the
// unread counts can hide fully-read rows WITHIN one mode without changing
// the signature. A count change re-renders the panel anyway, and an offset
// measured against the same rows still points at the row it was taken on.)
function rowSignature(): string {
   const rows = filterBox.querySelectorAll<HTMLElement>("[data-value], .srr-fav-header")
   const tokens = [...rows].map((e) => e.dataset.value ?? "★")
   return `${nav.isUnreadOnly() ? "u" : "a"}|${tokens.join(",")}`
}

function renderFilterList(): void {
   // When read items are shown (unread-only off) the picker also lists feeds with
   // no articles yet (never-fetched / empty), so they can be inspected or picked;
   // unread-only mode lists only feeds that have articles (and fillUnread further
   // hides the fully-read ones below).
   const { tagged, sortedTags, untagged } = data.groupFeedsByTag(!nav.isUnreadOnly())
   const current = nav.getCurrentFilterKey()
   const currentTag = activeTag()
   const cls = (base: string, v: string) => (v === current ? `${base} srr-active`.trim() : base)
   const frag = document.createDocumentFragment()
   const unreadRows: [HTMLAnchorElement, Feed][] = []
   const headerRows: [HTMLElement, Feed[], number][] = []
   const favs = readFavorites()

   // The two meta filters ride side by side as a scope-chip pair above the
   // feed rows — they aren't feeds (no source chip, no health), so they read
   // as scope pills rather than list members. [ALL]'s unread count is the
   // whole-store total; ★ Saved only shows when something is saved, and [ALL]
   // goes full-width alone until then.
   const scope = el("div", "srr-picker-scope")
   const allRow = link("", "[ALL]", cls("srr-scope-chip", ""))
   scope.appendChild(allRow)
   const savedN = nav.savedCount()
   if (savedN > 0) {
      const savedRow = link(nav.SAVED_TOKEN, "★ Saved", cls("srr-scope-chip", nav.SAVED_TOKEN))
      const num = el("span", "srr-saved-num")
      // Same inline "×N" phrase as the unread counts, so the two chips read alike.
      num.textContent = `×${savedN}`
      savedRow.appendChild(num)
      scope.appendChild(savedRow)
   }
   frag.appendChild(scope)

   // ★ Favorites — the pinned lane above the tag groups (RDR9). A favorite is
   // rendered here IN ADDITION to its normal row, not moved out of it: the tag
   // groups mirror how the feeds are FILED (the wire's own `tag`), and a header
   // whose health tint and unread rollup describe members it no longer lists
   // would simply be lying; the active-filter auto-expand ("show me where I
   // am") also has to find the feed inside its tag. A favorite is a shortcut,
   // not a re-filing — so it appears twice, and the one place that would
   // double-count it (the [ALL] total) is nav's store-wide sum instead.
   // One group builder for both lanes below. The append ORDER is load-bearing and
   // easy to get subtly wrong twice: fillUnread inserts each badge BEFORE the
   // header's .srr-tag-toggle, so the toggle must already be attached when the
   // header is pushed onto headerRows.
   // Build one feed row AND enrol it for its unread badge. The push is the row's
   // ONLY enrolment — fillUnread walks unreadRows and nothing else — so a third
   // build site written without it would produce rows that silently never get a
   // count. One builder means it cannot be forgotten.
   const feedRow = (ch: Feed, base: string): HTMLElement => {
      const item = feedLink(ch, cls(base, String(ch.id)), favs.has(ch.id))
      unreadRows.push([item, ch])
      return item
   }

   // `unread` is the header's badge: the tag's own count (nav.tagUnread), or for
   // the ★ Favorites lane — which is not a tag — the sum over its members.
   const addGroup = (header: HTMLElement, members: Feed[], groupCls: string, unread: number): void => {
      const groupDiv = el("div", groupCls)
      headerRows.push([header, members, unread])
      header.appendChild(collapseToggle(groupDiv))
      groupDiv.appendChild(header)
      for (const ch of members) groupDiv.appendChild(feedRow(ch, "srr-tag-item"))
      frag.appendChild(groupDiv)
   }

   const favFeeds = [...sortedTags.flatMap((t) => tagged.get(t)!), ...untagged].filter((ch) => favs.has(ch.id))
   if (favFeeds.length > 0) {
      // A plain div, not a link: the lane is a VIEW of feeds you marked, not a
      // filter token nav can resolve, so a tap on it has nothing to select.
      const header = el("div", "srr-tag-header srr-fav-header")
      header.appendChild(rowTitle("★ Favorites"))
      stampMatch(header, "★ Favorites")
      // Every member is a favourite by construction, so feedLink's own
      // favs.has(ch.id) is the `true` this lane used to pass explicitly.
      const unread = favFeeds.reduce((sum, ch) => sum + nav.feedUnread(ch.id), 0)
      addGroup(header, favFeeds, "srr-tag-group srr-fav-group", unread)
   }

   for (const tag of sortedTags) {
      const group = tagged.get(tag)!
      const expanded = tag === currentTag && tag !== current
      const header = link(tag, tag, cls("srr-tag-header", tag))
      const worst = group.reduce<"" | "warn" | "crit">((g, ch) => {
         const fg = feedGrade(ch)
         return g === "crit" || fg === "crit" ? "crit" : fg || g
      }, "")
      if (worst) {
         header.dataset.grade = worst
         header.title = worst === "crit" ? "a feed in this tag may be unavailable" : "a feed in this tag may be stale"
      }
      addGroup(header, group, expanded ? "srr-tag-group" : "srr-tag-group srr-tag-collapsed", nav.tagUnread(tag))
   }

   // The keyword-watchlist lanes: one row per rule the state lists, in a group
   // after the tags. A rule is an ordered lane (RDR-22) badged with its unread
   // hits (fillWatch); unlike a feed row, Show read never hides it.
   const watchRows: [HTMLAnchorElement, string][] = []
   const rules = Object.keys(data.watchRules()).sort()
   if (rules.length > 0) {
      const groupDiv = el("div", "srr-tag-group srr-watch-group")
      // A plain div, like the ★ Favorites header: the group is not a lane itself.
      const header = el("div", "srr-tag-header srr-watch-header")
      header.appendChild(rowTitle("Watch"))
      stampMatch(header, "Watch")
      header.appendChild(collapseToggle(groupDiv))
      groupDiv.appendChild(header)
      for (const rule of rules) {
         const token = nav.WATCH_PREFIX + rule
         const row = link(token, rule, cls("srr-tag-item", token))
         watchRows.push([row, rule])
         groupDiv.appendChild(row)
      }
      frag.appendChild(groupDiv)
   }

   if (sortedTags.length > 0 && untagged.length > 0) frag.appendChild(el("div", "srr-tag-sep"))
   for (const ch of untagged) frag.appendChild(feedRow(ch, ""))

   // The row-search's empty state, built with the rows so applyQuery only has to
   // toggle it. role=status so a narrowing that finds nothing is announced.
   emptyNote = el("div", "srr-picker-empty")
   emptyNote.setAttribute("role", "status")
   emptyNote.hidden = true
   frag.appendChild(emptyNote)

   filterBox.replaceChildren(frag)
   // The badges come from the resident state, synchronously, so the panel is
   // numbered the moment it shows and the query below sees what the mode hides.
   fillUnread(unreadRows, headerRows, allRow)
   fillWatch(watchRows)
   // The signature the scroll memory is compared against — every row token in
   // render order (favorites duplicate deliberately: gaining or losing the lane
   // IS a different panel) plus the view mode.
   rowSig = rowSignature()
   // Re-apply the live query: render() is also called with one up (the Show-read
   // flip, a favorite mark, a count change), and the fresh rows come out unfiltered.
   applyQuery()
}

// The unread badges, read synchronously from nav: the resident state's
// applied counts, adjusted by the outbox's queued marks (step-5 design §5.1).
// When unread-only is on, fully-read rows and groups hide, except the active
// lane's own.
function fillUnread(
   rows: [HTMLAnchorElement, Feed][],
   headers: [HTMLElement, Feed[], number][],
   allRow: HTMLAnchorElement,
): void {
   // [ALL]'s number is the whole backlog, nav's store-wide sum — never a sum
   // over the rows, which would count every ★ Favorites feed twice and put the
   // headline number above the app badge. Absent at zero, like every row's.
   const total = nav.allUnread()
   if (total > 0) allRow.appendChild(unreadBadge(total))
   const hideRead = nav.isUnreadOnly()
   const activeKey = nav.getCurrentFilterKey()
   for (const [a, ch] of rows) {
      const n = nav.feedUnread(ch.id)
      // Flex rows: the count sits inline right after the (shrink-to-fit)
      // title — "Source ×12" — so the title ellipsizes ahead of it. On a
      // favorite the trailing ★ is pinned to the row's far edge, so the badge
      // goes BEFORE it and the "name ×N" phrase stays unbroken.
      if (n > 0) a.insertBefore(unreadBadge(n), a.querySelector(".srr-fav-star"))
      if (hideRead && n === 0 && String(ch.id) !== activeKey) a.classList.add("srr-hidden")
   }
   for (const [h, group, n] of headers) {
      if (n > 0) h.insertBefore(unreadBadge(n), h.querySelector(".srr-tag-toggle"))
      if (hideRead && n === 0 && h.dataset.value !== activeKey && !group.some((ch) => String(ch.id) === activeKey))
         h.closest(".srr-tag-group")?.classList.add("srr-hidden")
   }
}

// The Watch rows' badges: each rule's unread hits — the applied counts only,
// because neither a card nor a queued mark says which rules an article hit, so
// the number moves with a mark's response or the next state (spec §4.4).
function fillWatch(rows: [HTMLAnchorElement, string][]): void {
   for (const [row, rule] of rows) {
      const n = nav.watchUnread(rule)
      if (n > 0) row.appendChild(unreadBadge(n))
   }
}

// ── Status ───────────────────────────────────────────────────────────────────

// A flagged status — an amber caution row with a leading dot, matching the
// graded-health "warn" used by the feed-error dots and the feed info card.
function statusFlag(text: string): HTMLElement {
   const row = el("div", "srr-status-flag")
   const dot = el("span", "srr-status-dot")
   dot.setAttribute("aria-hidden", "true")
   row.append(dot, text)
   return row
}

// The freshness block — the settings menu's footer (app.ts builds the node
// and hands it to showContextMenu). The neutral "Updated …" fact reads muted and
// stays relative-only (the absolute date would crowd a menu footer); anything
// wrong is broken out as its own amber flag row rather than tinting the whole
// line. Rebuilt unconditionally — the footer is built per menu open, and
// menus.ts re-fills the same node in place after a refresh.
export function renderStatus(box: HTMLElement): void {
   const fetchedAt = data.lastFetchedAt()
   const refreshErr = refresh.lastRefreshError()

   box.replaceChildren()
   if (fetchedAt > 0) {
      const fresh = el("div", "srr-status-fresh")
      fresh.textContent = `Updated ${timeAgoProse(fetchedAt)}`
      box.append(fresh)
      if (isStale(fetchedAt)) box.append(statusFlag("Feed updates may have paused"))
   }
   // The last background content-refresh failure — this row is the only place
   // it reaches the user (a page reload is the manual recovery gesture).
   if (refreshErr) box.append(statusFlag(`Refresh failed — ${refreshErr}`))
   // The build's version label, always last and always present (even on an
   // empty store — it's exactly what a bug report needs). VERSION is base.ts's
   // build-time define: the release tag in CI builds, "dev" locally.
   const ver = el("div", "srr-status-version")
   ver.textContent = `drr ${VERSION}`
   box.append(ver)
}

// ── Feed / tag info dialog ─────────────────────────────────────────────────────

// A read-only detail card opened by tapping a row in stats mode (the header
// Info toggle). Lays the feed/tag's stored fields out in grouped definition
// grids, every value — the unread count included — read from the resident
// state when the card opens.
// Reader-facing on purpose: internal bookkeeping (feed ids, HTTP validators,
// dedup/pack state, processing recipes) stays off the card — the feed editor
// ("Edit feed…" below) is where operators look.

// Stats-mode row routing: each row token opens its own card flavor — [ALL] the
// store rollup, a feed its detail card, a tag its member rollup. ★ Saved has no
// stored stats of its own (its count is already on the row), so it's inert.
function openRowInfo(value: string): void {
   if (value === "") return openStoreInfo()
   if (value === nav.SAVED_TOKEN) return
   if (nav.isWatchKey(value)) return openWatchInfo(value.slice(nav.WATCH_PREFIX.length))
   const id = nav.feedIdOf(value)
   if (id !== null) {
      const ch = data.db.feeds[id]
      if (ch) openFeedInfo(ch)
      return
   }
   openTagInfo(value)
}

function infoSection(title: string): { sec: HTMLElement; dl: HTMLDListElement } {
   const sec = el("section", "srr-info-sec")
   const h = el("h3", "srr-info-sec-title")
   h.textContent = title
   const dl = el("dl", "srr-info-grid")
   sec.append(h, dl)
   return { sec, dl }
}

// Appends a label / value pair and returns the value cell, so a caller that
// rewrites the row later (the feed card's fetch, below) keeps a reference to
// the node rather than finding it again by label.
function addRow(dl: HTMLDListElement, label: string, value: string | Node): HTMLElement {
   const dt = document.createElement("dt")
   dt.textContent = label
   const dd = document.createElement("dd")
   if (typeof value === "string") dd.textContent = value
   else dd.appendChild(value)
   dl.append(dt, dd)
   return dd
}

// Removes a row addRow built: the value cell and the label before it.
function removeRow(dd: HTMLElement): void {
   dd.previousElementSibling?.remove()
   dd.remove()
}

// A colored dot + word for a feed/tag health grade, reusing feedGrade()'s scale.
function healthChip(grade: "" | "warn" | "crit"): HTMLSpanElement {
   const s = el("span", "srr-info-health")
   if (grade) s.dataset.grade = grade
   s.append(document.createTextNode(grade === "crit" ? "Error" : grade === "warn" ? "Stale" : "Healthy"))
   return s
}

// Absolute date + relative age for a unix timestamp; `fallback` when it's 0.
function fmtTime(t: number, fallback: string): string {
   return t > 0 ? `${formatDate(t)} (${timeAgoProse(t)})` : fallback
}

function buildFeedInfo(ch: Feed): DocumentFragment {
   const frag = document.createDocumentFragment()
   const grade = feedGrade(ch)
   const ferr = ch.ferr ?? ""

   const src = infoSection("Source")
   const a = document.createElement("a")
   // Defense-in-depth: only link out when the URL's scheme is allowed (mirrors the
   // reader's article-link guard in app.ts); a denied scheme renders as plain text.
   if (!URL_DENY.test(ch.url)) a.href = ch.url
   a.textContent = ch.url
   a.className = "srr-info-link"
   a.rel = "noreferrer"
   addRow(src.dl, "URL", a)
   addRow(src.dl, "Tag", ch.tag || "Untagged")
   frag.appendChild(src.sec)

   const content = infoSection("Content")
   // `total` is the live count the server keeps (D36): expired articles are gone.
   addRow(content.dl, "Articles", String(ch.total))
   addRow(content.dl, "Unread", String(nav.feedUnread(ch.id)))
   // The feed's store footprint, in plain units: cb = the uncompressed text of
   // the articles it stores now (an expiry subtracts it, spec §3.4), ab = its
   // live self-hosted assets. Assets only show when there are any.
   addRow(content.dl, "Stored content", formatBytes(ch.cb ?? 0))
   const media = ch.ab ?? 0
   if (media > 0) addRow(content.dl, "Stored assets", formatBytes(media))
   // The retention policy (exp = ExpireDays), in plain words: how long this
   // feed's articles are kept before they expire; 0/absent = kept forever.
   const days = ch.exp ?? 0
   addRow(content.dl, "Retention", days > 0 ? (days === 1 ? "1 day" : `${days} days`) : "Forever")
   frag.appendChild(content.sec)

   // The Health rows keep their value cells: "Fetch now" (infoActions below)
   // rewrites them in place from the fetch stream.
   const health = infoSection("Health")
   const streak = ch.fail_streak ?? 0
   const rows: HealthRows = {
      sec: health.sec,
      dl: health.dl,
      status: addRow(health.dl, "Status", healthChip(grade)),
      lastFetched: addRow(health.dl, "Last fetched", fmtTime(ch.last_ok ?? 0, "Never")),
      lastNew: addRow(health.dl, "Last new article", fmtTime(ch.last_new ?? 0, "—")),
      failed: null,
      streak,
      error: null,
      fresh: null,
   }
   addRow(health.dl, "Latest published", fmtTime(ch.wm ?? 0, "—"))
   if (streak > 0) rows.failed = addRow(health.dl, "Failed attempts", String(streak))
   if (ferr) setInfoError(rows, ferr)
   frag.appendChild(health.sec)

   // The feed card's actions row (admin-integration design §3.2, §4.1); the
   // tag and watch cards have none, the store card has its own (storeActions).
   frag.appendChild(infoActions(ch, rows))

   return frag
}

function openFeedInfo(ch: Feed): void {
   openInfoDialog(ch.title, buildFeedInfo(ch))
}

// The feed card's Health section as "Fetch now" rewrites it: the value cells
// of the rows the stream moves, the optional "Failed attempts" row, the error
// box and the "N new articles" line (both created on demand), and the failure
// count the card currently shows.
interface HealthRows {
   sec: HTMLElement
   dl: HTMLDListElement
   status: HTMLElement
   lastFetched: HTMLElement
   lastNew: HTMLElement
   failed: HTMLElement | null
   streak: number
   error: HTMLElement | null
   fresh: HTMLElement | null
}

// The one in-flight card fetch — the feed card's "Fetch now" or the store
// card's "Fetch all"; the dialog's close aborts it (openInfoDialog).
let fetching: AbortController | null = null

function setInfoError(rows: HealthRows, text: string): void {
   if (!rows.error) {
      rows.error = el("p", "srr-info-error")
      rows.sec.appendChild(rows.error)
   }
   rows.error.textContent = text
}

// The card's own frame of the stream. A success is a fetch: Status goes
// healthy, "Last fetched" to now, and with new articles "Last new article" to
// now plus the "N new articles" line; the server has cleared the feed's error
// and its streak, so the card does too. A failure is not a fetch: Status goes
// to Error, the streak bumps and the error box carries the message. Only the
// card's DOM moves — state.feeds is the refresh's to rewrite (design §3.2).
function applyFeedResult(rows: HealthRows, p: FeedProgress): void {
   if (p.error) {
      rows.status.replaceChildren(healthChip("crit"))
      rows.streak += 1
      if (rows.failed) rows.failed.textContent = String(rows.streak)
      else rows.failed = addRow(rows.dl, "Failed attempts", String(rows.streak))
      setInfoError(rows, p.error)
      return
   }
   const now = Math.floor(Date.now() / 1000)
   rows.status.replaceChildren(healthChip(""))
   rows.lastFetched.textContent = fmtTime(now, "Never")
   if (p.new > 0) {
      rows.lastNew.textContent = fmtTime(now, "—")
      if (!rows.fresh) {
         rows.fresh = el("p", "srr-info-new")
         rows.dl.after(rows.fresh)
      }
      rows.fresh.textContent = p.new === 1 ? "1 new article" : `${p.new} new articles`
   }
   if (rows.failed) {
      removeRow(rows.failed)
      rows.failed = null
   }
   rows.streak = 0
   rows.error?.remove()
   rows.error = null
}

// The actions row (design §3.1–3.2, §4.1): "Fetch now" and "Edit feed…", which
// closes the card and opens the feed's editor in place (a native <dialog>; it
// would otherwise sit under the card's focus trap).
function infoActions(ch: Feed, rows: HealthRows): HTMLElement {
   const row = el("div", "srr-info-actions")
   const btn = el("button", "srr-dialog-btn srr-dialog-primary srr-info-fetch")
   btn.type = "button"
   btn.textContent = "Fetch now"
   btn.addEventListener("click", () => void fetchNow(ch, rows, btn))
   const edit = el("button", "srr-dialog-btn srr-info-edit")
   edit.type = "button"
   edit.textContent = "Edit feed…"
   edit.addEventListener("click", () => {
      closeInfo?.()
      void editFeed(ch.id)
   })
   row.append(btn, edit)
   return row
}

// POST /api/fetch?id=<id> and follow its stream into the card. A failure
// before the stream (a 409 while the loop holds the lock, the API gone) is the
// reader's ApiError: its message goes in the error box, except the "session"
// kind, whose prompt is the model's (api.ts set it). Every stream that opened
// ends in one refresh request — the truth the card's rows anticipate — whether
// it closed with `done`, `error` or nothing. The dialog's close aborts the
// controller; after an abort nothing here touches the card, which is no longer
// the one open.
async function fetchNow(ch: Feed, rows: HealthRows, btn: HTMLButtonElement): Promise<void> {
   const ctl = new AbortController()
   fetching?.abort()
   fetching = ctl
   btn.disabled = true
   btn.textContent = "Fetching…"
   // A second run on the same open card starts from a clean "new" line: the
   // last run's count would otherwise stand beside a run that added none.
   rows.fresh?.remove()
   rows.fresh = null
   // Once the stream has opened, feeds may have been committed whether or not a
   // `done` or `error` frame arrives (a dropped connection ends the body without
   // one), so the refresh is asked for at the end of every opened stream.
   let opened = false
   try {
      const body = await apiStream("/api/fetch", [["id", String(ch.id)]], { signal: ctl.signal })
      opened = true
      await readSSE(body, (ev) => {
         if (ctl.signal.aborted) return
         if (ev.event === "feed") {
            const p = ev.data as FeedProgress | null
            if (p !== null && typeof p === "object" && p.id === ch.id) applyFeedResult(rows, p)
         } else if (ev.event === "error") {
            const d = ev.data as { error?: unknown } | null
            setInfoError(rows, d !== null && typeof d?.error === "string" ? d.error : "The fetch failed")
         }
      })
   } catch (e) {
      if (ctl.signal.aborted) return
      if (e instanceof ApiError && e.kind === "session") return
      setInfoError(rows, e instanceof Error ? e.message : String(e))
   } finally {
      if (fetching === ctl) fetching = null
      if (!ctl.signal.aborted) {
         if (opened) refresh.requestRefresh()
         btn.disabled = false
         btn.textContent = "Fetch now"
      }
   }
}

// A feed-group rollup card body — the store ([ALL]) and a tag share the shape:
// inventory, storage footprint, and a health census of every member's grade.
// storeWide adds the rows only the whole store can answer (Tags, Saved), and
// `unread` is the group's badge number (nav.allUnread or nav.tagUnread).
// Freshness and the search-index state stay out (the settings menu's status
// footer owns both), and pack internals (generation, latest-pack names) never
// show.
function buildGroupInfo(feeds: Feed[], storeWide: boolean, unread: number): DocumentFragment {
   const frag = document.createDocumentFragment()

   // The store's own heartbeat first (admin's pulse alarm, moved here: Part B
   // plan, call 2): when the last committed fetch was, graded like a feed's
   // health, and the alarm sentence once it is hours old.
   if (storeWide) {
      const store = infoSection("Store")
      const fetchedAt = data.lastFetchedAt()
      const pulse = storePulse(fetchedAt, feeds.length)
      const last = el("span", "srr-info-pulse")
      last.append(fmtTime(fetchedAt, "Never"), " ", pulseChip(pulse))
      addRow(store.dl, "Last fetch", last)
      if (pulse !== "ok") {
         const alert = el("p", "srr-info-error")
         alert.textContent = pulseMessage(fetchedAt)
         store.sec.appendChild(alert)
      }
      frag.appendChild(store.sec)
   }

   const content = infoSection("Content")
   addRow(content.dl, "Feeds", String(feeds.length))
   if (storeWide) addRow(content.dl, "Tags", String(new Set(feeds.map((ch) => ch.tag).filter(Boolean)).size))
   // Live counts, expired excluded — the same semantics as the feed card's row.
   addRow(content.dl, "Articles", String(feeds.reduce((sum, ch) => sum + ch.total, 0)))
   addRow(content.dl, "Unread", String(unread))
   if (storeWide) addRow(content.dl, "Saved", String(nav.savedCount()))
   // Group footprint summed over every member — same rows as the feed card.
   addRow(content.dl, "Stored content", formatBytes(feeds.reduce((sum, ch) => sum + (ch.cb ?? 0), 0)))
   const media = feeds.reduce((sum, ch) => sum + (ch.ab ?? 0), 0)
   if (media > 0) addRow(content.dl, "Stored assets", formatBytes(media))
   frag.appendChild(content.sec)

   // The health census: feedGrade counts in the chip vocabulary (Healthy /
   // Stale / Error). Problem rows appear only when nonzero, so a healthy group
   // reads as one quiet line.
   const health = infoSection("Health")
   const grades = feeds.map(feedGrade)
   addRow(health.dl, "Healthy", String(grades.filter((g) => g === "").length))
   const warn = grades.filter((g) => g === "warn").length
   const crit = grades.filter((g) => g === "crit").length
   if (warn > 0) addRow(health.dl, "Stale", String(warn))
   if (crit > 0) addRow(health.dl, "Error", String(crit))
   frag.appendChild(health.sec)

   // The store card alone acts (design §4.1): "Fetch all" and "Maintenance…".
   if (storeWide) frag.appendChild(storeActions())

   return frag
}

// The store pulse as a health chip (healthChip's vocabulary over the store's
// clock): ok → untinted, amber → warn, red → crit.
function pulseChip(p: Pulse): HTMLSpanElement {
   const s = el("span", "srr-info-health")
   const grade = p === "red" ? "crit" : p === "amber" ? "warn" : ""
   if (grade) s.dataset.grade = grade
   s.append(document.createTextNode(p === "red" ? "Overdue" : p === "amber" ? "Stale" : "Fresh"))
   return s
}

// The store card's actions row: "Fetch all" through the one runner
// (manage/fetch.ts, shared with the Maintenance dialog — a cycle already
// running anywhere is refused in place, never queued) with a one-line
// progress readout above the row, and "Maintenance…", which closes the card
// and opens the dialog. While a cycle runs the button reads "Cancel" and
// aborts it; the card's close aborts it too, like the feed card's fetch.
function storeActions(): HTMLElement {
   const row = el("div", "srr-info-actions")
   const btn = el("button", "srr-dialog-btn srr-dialog-primary srr-info-fetchall")
   btn.type = "button"
   btn.textContent = "Fetch all"
   let ctl: AbortController | null = null
   btn.addEventListener("click", () => {
      if (ctl) {
         ctl.abort()
         return
      }
      ctl = new AbortController()
      void fetchAllInto(row, btn, ctl).finally(() => {
         ctl = null
      })
   })
   const maint = el("button", "srr-dialog-btn srr-info-maint")
   maint.type = "button"
   maint.textContent = "Maintenance…"
   maint.addEventListener("click", () => {
      closeInfo?.()
      void showMaintenanceDialog()
   })
   row.append(btn, maint)
   return row
}

// One "Fetch all" cycle painted into the store card: the readout counts the
// frames as they stream ("Fetching… N feeds, K new"), then the result
// ("Fetched N feeds, K new, F failed", or what cancelled it); a rejection —
// the lock's 409, a cycle already running — goes in an error box. After the
// card closed (fetching moved on) nothing here touches the DOM.
async function fetchAllInto(row: HTMLElement, btn: HTMLButtonElement, ctl: AbortController): Promise<void> {
   fetching?.abort()
   fetching = ctl
   btn.textContent = "Cancel"
   // A fresh run starts from a clean readout and no stale error.
   row.parentElement?.querySelectorAll(":scope > .srr-info-new, :scope > .srr-info-error").forEach((n) => n.remove())
   const line = el("p", "srr-info-new")
   line.textContent = "Fetching…"
   row.before(line)
   let feeds = 0
   let fresh = 0
   const live = () => fetching === ctl && !ctl.signal.aborted
   try {
      const r = await fetchAll(
         {
            onFeed: (p: FeedProgress) => {
               feeds++
               if (!p.error) fresh += p.new
               if (live()) line.textContent = `Fetching… ${feeds} feeds, ${fresh} new`
            },
         },
         ctl.signal,
      )
      if (fetching !== ctl) return
      const counts = `${r.feeds} feeds, ${r.fresh} new${r.failed > 0 ? `, ${r.failed} failed` : ""}`
      line.textContent = r.error === "cancelled" ? `Cancelled after ${counts}` : `Fetched ${counts}`
      if (r.error && r.error !== "cancelled") {
         const box = el("p", "srr-info-error")
         box.textContent = r.error
         row.before(box)
      }
   } catch (e) {
      if (fetching !== ctl) return
      line.remove()
      const box = el("p", "srr-info-error")
      box.textContent = errText(e)
      row.before(box)
   } finally {
      if (fetching === ctl) {
         fetching = null
         btn.textContent = "Fetch all"
      }
   }
}

function openStoreInfo(): void {
   const feeds = Object.values(data.db.feeds)
   openInfoDialog("All feeds", buildGroupInfo(feeds, true, nav.allUnread()))
}

// A tag row's card: the store rollup scoped to the tag's member feeds. The
// members come from the same grouping the rendered rows do, so the card always
// describes exactly the feeds listed under the header it was opened from.
function openTagInfo(tag: string): void {
   const group = data.groupFeedsByTag(!nav.isUnreadOnly()).tagged.get(tag)
   if (!group?.length) return
   openInfoDialog(tag, buildGroupInfo(group, false, nav.tagUnread(tag)))
}

// A watch rule's card (spec §5.2): its name, its coverage — from the moment its
// spec was set (`since`: rules apply forward only and nothing backfills) to now
// — and its match count, all straight from the resident state.
function openWatchInfo(rule: string): void {
   const w = data.watchRules()[rule]
   if (w === undefined) return
   const sec = infoSection("Watch")
   addRow(sec.dl, "Rule", rule)
   addRow(sec.dl, "Coverage", w.since > 0 ? `${formatDate(w.since)} – now` : "—")
   addRow(sec.dl, "Matches", String(w.total))
   const frag = document.createDocumentFragment()
   frag.appendChild(sec.sec)
   openInfoDialog(rule, frag)
}

// Opens through dropdown.ts's modal shell (dimmed backdrop, capture-phase Escape
// + Tab focus trap, backdrop-click close, focus restored to the opener — the
// filter row tapped in stats mode), whose shared slot also keeps a re-open from
// stacking. Every close drops the stale closer.
function openInfoDialog(title: string, body: Node): void {
   if (!infoDialog) return
   infoTitleEl.textContent = title
   closeInfo = openModal(infoDialog, infoBodyEl, () => body, {
      focusables: "a[href], button, [tabindex]",
      onClose: () => {
         // A card closed mid-fetch takes its stream with it (design §3.2).
         fetching?.abort()
         fetching = null
         closeInfo = null
      },
   })
   ;(infoDialog.querySelector(".srr-info-close") as HTMLElement | null)?.focus()
}

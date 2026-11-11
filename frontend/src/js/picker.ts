// picker.ts — the feed / tag picker: the lane sheet (D97, spec §3.5), a bottom
// sheet over a dimmed scrim with TWO FACES (admin-integration design §4.6, D82)
// that share only the list container and the sheet's chrome. Ephemeral (not
// hash-routed) and fixed-position, so the list underneath keeps its scroll
// position untouched while it's open.
//
// THE SHEET. The section (root) is the scrim, and a tap on it closes the sheet
// (hooks.onClose, as ⌄ and Escape do). .srr-picker-sheet is the panel, at one
// of two detents (data-detent on the root): "half" for the Filter face, "full"
// for the Manage face, every open starting from its face's own. The grip row
// on its top edge drags it between them (up to full, down to half, down from
// half closes), and nothing else does: a finger on the list scrolls the list,
// and the controls strip on the sheet's bottom edge (the title, Show read, ★
// and the list switch or "Add feed…", the search), under the thumb, stays put. The Filter and saved
// faces open scrolled so the current lane's row sits just above that strip. On
// open a fine pointer lands in the search (type to filter at once), a coarse
// one on the list's scroller (a keyboard would cover the list). It is a modal
// dialog: Tab cycles inside the sheet, and no wheel or scrolling key reaches
// the page underneath.
//
// The FILTER face (reading) is what a tap on the lane capsule (.srr-lane-name)
// opens: the strip's title (All, with the store-wide unread, D83), its ★ (the
// saved lane as a toggle), the tag groups, WATCH and the feed rows —
// source-color chips, health-tinted labels, unread badges.
// Picking a row closes the sheet and re-filters the LIST (app.ts onSelect →
// selectTokens). It also owns the strip's "Show read" toggle
// (the unread-only view mode — onToggleShowRead flips it via app.ts, which
// reconciles the surface underneath, then the picker re-renders its own
// rows). The remaining settings live on the settings menu (menus.ts
// openSettingsMenu), which borrows renderStatus() below for its status footer.
//
// CATEGORY MODE (design §6.4, D136): with the device's setting on (the
// strip's list switch sets it, D152: two icon halves left of Show
// read, feeds and tags or the tree, on the Filter and saved faces),
// the Filter face lists the category tree instead of the tags and feeds — each
// top branch a group folding like a tag group, its descendants depth first
// under it, a branch's unread badge, then the Watch group and, closing the
// list, "No category". The saved face lists no rows there. The Manage face is
// the same in both modes.
//
// While a SAVED lane is shown the Filter face is its SAVED face (D84): the
// title counts the saved total and stands for the plain queue, the rows are
// only the feeds with a saved article (and the tags that keep one), badged
// with saved counts, every group open, no WATCH, "Show read" hidden; the
// active tint is on the row the saved set is scoped to (the title when it is
// not). A row tap picks that row's saved set (app.ts composes `~saved` + the
// token) and ★ stays pressed.
//
// The MANAGE face (operating) is entered only from that menu's "Manage
// feeds…" row (openManage) and left by closing the sheet: "Manage feeds" (the
// title, a tap opening the store card: pulse, "Fetch all", "Maintenance…")
// and "Add feed…" in the strip, a "Find a feed…" box, then every feed
// exactly once under plain tag captions — a caption opens the tag's rollup
// card — each row with its host, an unhealthy one's title tinted. No counts,
// no scope chips, no WATCH, and independent of "Show read": the
// never-fetched and fully-read feeds one manages are listed. A feed row tap
// opens the feed card, which is the editor (manage/feed-editor.ts; its Health
// and Content sections are manage/feed-health.ts's). The store and tag cards
// are manage/group-card.ts's, built from the same info-grid primitives. All
// three are dialogs on dialog.ts's mechanism, above the sheet (D127).
//
// RDR9 ("picker ergonomics at scale") adds two things to the panel, both of
// them local to this module: a type-to-filter row search in the strip and a
// remembered scroll offset across opens, which since D97 only the Manage face
// reads back (the Filter and saved faces open at the current lane instead).
import { VERSION } from "./base"
import * as data from "./data"
import { bindBackdropDismiss } from "./dialog"
import { wrapTabFocus } from "./dropdown"
import { countBadge, el, isStale, stampSrc, timeAgoProse } from "./fmt"
import { addFeed, editFeed } from "./manage/feed-editor"
import { feedGrade, type Grade } from "./manage/feed-health"
import { openStoreCard, openTagCard } from "./manage/group-card"
import { mediaMatches } from "./motion"
import * as nav from "./nav"
import * as refresh from "./refresh"
// The row search folds through search.ts's `fold` — the SAME normalizer the
// article index uses (NFD, marks stripped, per-rune lowercase, non-alphanumerics
// as separators, mirrored byte-for-byte with the Go writer). Typing "ambito"
// finds "Ámbito" in the picker exactly as it does in search, and there is one
// folding rule in the reader rather than a hand-synced second copy — the same
// argument urlish.ts makes for its URL regexes.
import { fold } from "./search"
import { thresholdLabel, tierDots } from "./tier"

// A feed as the resident /api/state lists it (data.ts, step-5 design §4.5).
type Feed = data.Feed

export type PickerHooks = {
   // Pick a filter (feed id / tag / a watch key / "" for the title). The caller
   // closes the sheet and shows that lane — on the saved face, that row's
   // saved set (`~saved` + the token; "" the plain queue), D84.
   onSelect: (token: string) => void
   // ⌄, a tap on the scrim or the grip dragged down from half height (and
   // Escape, app.ts's own) → close the sheet back to the surface underneath.
   onClose: () => void
   // Flip the unread-only ("Show read") view mode. app.ts owns the nav flip + the
   // surface reconciliation (list rebuild / the reader's chrome); the picker only
   // re-renders its own rows afterward (their visibility tracks the mode).
   onToggleShowRead: () => void
   // The strip's ★ toggle (D83, D84): ★ is a modifier on the lane shown —
   // All ⇄ the plain queue, a feed or tag lane ⇄ its saved set — app.ts
   // composes the target. Like onToggleShowRead, the sheet stays open; the
   // picker re-renders through the pickerRows effect when the lane moves.
   onToggleSaved: () => void
   // The strip's relevance threshold (D189): step it All → Must read →
   // Worth reading → Maybe → All (D194). app.ts owns the nav step and the surface
   // underneath, as for Show read; the sheet stays open.
   onCycleTier: () => void
}

// The section: the full-viewport scrim, and the element isOpen() reads.
let root: HTMLElement
// The panel on the scrim, and the Tab trap's container.
let sheet: HTMLElement
// The list's scroller: it owns the panel's scrollTop (the lane placement, the
// Manage face's remembered offset, the query's park at the top), and it is
// where a coarse pointer's open puts the focus.
let scroller: HTMLElement
let filterBox: HTMLElement
// The sheet's height (D97): "half" is where the Filter face opens, "full"
// where the Manage face does; the grip drags between them.
type Detent = "half" | "full"
// How far the grip must travel to move the sheet one detent (or close it from
// half): a deliberate pull, well past a tap's wobble.
const DETENT_DRAG_PX = 80
// The grip drag in flight: its pointer and where it went down.
let drag: { id: number; y0: number } | null = null
// The strip's title. On the Filter face it is the All control (D83): the
// "All" button with the store-wide unread count, a tap picking the All
// lane; the Manage face shows its own "Manage feeds" button instead, a tap
// opening the store card ("All feeds").
let allBtn: HTMLButtonElement
let allCount: HTMLElement
let manageTitle: HTMLButtonElement
// The strip's ★ — the saved lane as a toggle (D83): pressed while the lane
// is ★ Saved; absent while nothing is saved and on the Manage face.
let savedBtn: HTMLButtonElement
// The strip's "Show read" toggle button — aria-pressed tracks the mode (pressed
// = read articles shown = unread-only OFF), synced on every render(). Filter
// face only: the Manage face lists every feed whatever the mode.
let showReadBtn: HTMLElement
// The strip's relevance threshold (D189): the threshold's dots,
// pressed above All. Filter face only, and only while the state has a profile:
// without one nothing is scored, so there is nothing to choose.
let tierBtn: HTMLButtonElement
// The strip's list switch (D152) — the device's category mode as
// two halves of one pill, each pressed while its face is the list's. Filter
// and saved faces only, and absent while there is no tree with the mode off.
let modeBox: HTMLElement
let modeTags: HTMLButtonElement
let modeCats: HTMLButtonElement
// The category mode the Filter face's rows were last built in (null before
// the first build): a render that finds it moved on an open sheet re-places
// the scroll, the rows being another set, as setRowMode's face change does.
let rowsMode: boolean | null = null
// The strip's "Add feed…" button — the Manage face's one extra control.
let addBtn: HTMLButtonElement
// What a row tap MEANS. "pick" is the Filter face's row mode; "manage" IS the
// Manage face (D82) — a different row set, not a different meaning for the same
// rows — and nothing toggles into or out of it but openManage() and open().
// Ephemeral — set on every open, so open() always comes up as the Filter
// face.
type RowMode = "pick" | "manage"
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
// Scroll memory across opens (RDR9), the Manage face's alone since D97: only
// a Manage-face close writes it and only a Manage-face open reads it back, so
// the Filter face, which opens at the current lane instead, never costs it its
// offset. Module state, deliberately NOT
// localStorage: it is a within-session convenience ("I was halfway down the
// feed list a moment ago"), and after a reload the row set is rebuilt from a
// store that may have changed underneath, so a persisted offset would land
// somewhere arbitrary. `sig` is the row set the offset was measured against —
// a different one lands at the top, which is the old behaviour.
let scrollMemo: { sig: string; top: number } | null = null
// Focus restore target across open/close — the control that opened the sheet
// (the lane capsule, the settings button) — mirroring the dialogs' restore
// discipline.
let restoreFocus: HTMLElement | null = null

export function setup(el: HTMLElement, h: PickerHooks): void {
   root = el
   hooks = h
   sheet = el.querySelector(".srr-picker-sheet") as HTMLElement
   scroller = el.querySelector(".srr-picker-scroll") as HTMLElement
   // Focusable by script alone: a coarse pointer's open lands here (see show),
   // where the scrolling keys scroll the list. A named group (index.html), so
   // a screen reader landing on it announces something; render() names it
   // after the face.
   scroller.tabIndex = -1
   filterBox = el.querySelector(".srr-picker-filter") as HTMLElement
   setupScrim()
   setupPageGuard()
   setupGrip(el.querySelector(".srr-picker-grip") as HTMLElement)
   allBtn = el.querySelector(".srr-picker-all") as HTMLButtonElement
   allCount = el.querySelector(".srr-picker-all-count") as HTMLElement
   manageTitle = el.querySelector(".srr-picker-title-manage") as HTMLButtonElement
   allBtn.addEventListener("click", () => hooks.onSelect(""))
   manageTitle.addEventListener("click", () => openStoreCard())
   savedBtn = el.querySelector(".srr-picker-saved") as HTMLButtonElement
   savedBtn.addEventListener("click", () => hooks.onToggleSaved())
   ;(el.querySelector(".srr-picker-close") as HTMLElement).addEventListener("click", () => hooks.onClose())
   // The "Show read" toggle: flip the mode via app.ts. The rows re-render for
   // the new mode through the pickerRows effect (model.unreadOnly moved); a
   // render here as well would only build the panel twice. The sheet stays
   // open — you keep browsing feeds after flipping.
   showReadBtn = el.querySelector(".srr-picker-showread") as HTMLElement
   showReadBtn.addEventListener("click", () => hooks.onToggleShowRead())
   // The relevance threshold steps the same way: the lane and the rows follow
   // through their effects (model.minTier moved), and the sheet stays open.
   tierBtn = el.querySelector(".srr-picker-tier") as HTMLButtonElement
   tierBtn.addEventListener("click", () => hooks.onCycleTier())
   tierBtn.setAttribute("aria-keyshortcuts", "t")
   // The list switch (D152): a press on the other half flips the
   // device's mode through nav, and the pickerRows effect re-renders the rows
   // (model.categoryMode moved). The lane on screen stays, so app.ts has
   // nothing to reconcile; the pressed half does nothing; the sheet stays open.
   modeBox = el.querySelector(".srr-picker-mode") as HTMLElement
   modeTags = modeBox.querySelector(".srr-picker-mode-tags") as HTMLButtonElement
   modeCats = modeBox.querySelector(".srr-picker-mode-cats") as HTMLButtonElement
   const pickMode = (on: boolean): void => {
      if (on !== nav.isCategoryMode()) nav.setCategoryMode(on)
   }
   modeTags.addEventListener("click", () => pickMode(false))
   modeCats.addEventListener("click", () => pickMode(true))
   // "Add feed…" shows on the Manage face alone (setRowMode toggles its hidden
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
   // Escape is progressive: with a query up it clears the query and the sheet
   // STAYS — after typing, the first Escape means "undo the narrowing", not
   // "throw the panel away". Once the query is empty it is not handled here at
   // all, so app.ts's document-level handler closes the sheet exactly as it
   // always did; a claimed (preventDefault) Escape is one it stands down for.
   root.addEventListener("keydown", (e) => {
      // The sheet is a modal dialog (aria-modal): Tab and Shift+Tab cycle inside
      // it rather than walk on into the controls under the scrim.
      if (e.key === "Tab") wrapTabFocus(e, sheet, TAB_STOPS)
      if (e.key !== "Escape" || query === "") return
      e.preventDefault()
      setQuery("")
   })
   // Delegated row tap: every row carries data-value (feed id / tag / watch
   // key). The tag collapse toggle stops its own click, but guard anyway.
   // On the Filter face a tap picks the filter; on the Manage face it opens the
   // row's card (openRowManage).
   filterBox.addEventListener("click", (e) => {
      const t = e.target as HTMLElement
      if (t.closest(".srr-tag-toggle")) return
      const a = t.closest("[data-value]") as HTMLElement | null
      if (!a) return
      e.preventDefault()
      if (rowMode === "manage") openRowManage(a.dataset.value!)
      else hooks.onSelect(a.dataset.value!)
   })
}

// ── The sheet (D97) ──────────────────────────────────────────────────────────

// A tap on the scrim (the section around the sheet) closes, by a light-dismiss
// dialog's rule (dialog.ts bindBackdropDismiss): only a press that went DOWN on
// the scrim counts, so one that starts inside the sheet and lifts over the
// scrim (a text selection, a drag off the list's edge) never does.
function setupScrim(): void {
   bindBackdropDismiss(root, () => hooks.onClose())
}

// The sheet's Tab stops, for wrapTabFocus's two ends: ⌄ (the first, always
// shown) and the strip's last shown control (the search's ✕ while a query is
// up, else the search). A hidden button is never an end; a row hidden in
// between never is either, and the browser's own order skips it.
const TAB_STOPS = "a[href], button:not([hidden]), input"

// The page underneath keeps its scroll position. The list's scroller is the
// sheet's one scroll container: the scrim, the grip row and the strip are not,
// so a wheel or a scrolling key there would reach the page's own scroller (the
// reader, or the list, whose paging it would set off). Both stop at the section
// unless the list can take them: a wheel or key from inside a list with room to
// scroll (overscroll-behavior holds its ends; a list too short to scroll has no
// ends to hold, and would hand the scroll on to the page), a caret key typed in
// the search, Space on a button (which presses it). A ctrl+wheel is the
// browser's zoom and stays its own.
const SCROLL_KEYS = new Set(["ArrowUp", "ArrowDown", "PageUp", "PageDown", "Home", "End", " "])
function setupPageGuard(): void {
   const listTakes = (t: EventTarget | null): boolean =>
      scroller.contains(t as Node) && scroller.scrollHeight > scroller.clientHeight
   root.addEventListener(
      "wheel",
      (e) => {
         if (e.ctrlKey || listTakes(e.target)) return
         e.preventDefault()
      },
      { passive: false },
   )
   root.addEventListener("keydown", (e) => {
      const t = e.target as HTMLElement
      if (!SCROLL_KEYS.has(e.key) || t === searchInput || listTakes(t)) return
      if (e.key === " " && t.closest("button")) return
      e.preventDefault()
   })
}

// The grip row drags the sheet between its detents, the way pane.ts's grip
// drags the split: pointer capture, released on pointerup / pointercancel. The
// sheet follows the finger meanwhile (--sheet-drag, which the stylesheet takes
// off its height, with the height transition off), and on release travel past
// DETENT_DRAG_PX moves it one detent: up to full, down to half, and down from
// half closes it (from full too on a short viewport, where the two are one
// height). A shorter drag, or one the browser cancelled, springs back.
// Only this row drags: the list's own touches scroll it, which is what makes
// a long list usable at all, and the strip's are taps on its controls.
function setupGrip(grip: HTMLElement): void {
   grip.addEventListener("pointerdown", (e: PointerEvent) => {
      // ⌄ sits in this row and must stay a tap: captured, its click would
      // land on the row instead.
      if (e.button !== 0 || (e.target as Element).closest(".srr-picker-close")) return
      e.preventDefault()
      grip.setPointerCapture?.(e.pointerId)
      drag = { id: e.pointerId, y0: e.clientY }
      root.classList.add("srr-picker-dragging")
   })
   grip.addEventListener("pointermove", (e: PointerEvent) => {
      if (drag?.id !== e.pointerId) return
      sheet.style.setProperty("--sheet-drag", `${e.clientY - drag.y0}px`)
   })
   const end = (e: PointerEvent, commit: boolean): void => {
      if (drag?.id !== e.pointerId) return
      const dy = e.clientY - drag.y0
      dropDrag()
      if (commit) settleDrag(dy)
   }
   grip.addEventListener("pointerup", (e) => end(e, true))
   grip.addEventListener("pointercancel", (e) => end(e, false))
}

// Forget a grip drag: the live offset comes off and the height transition is
// back on. Its lift's own path, and close()'s, so a sheet closed mid-drag
// (Escape) never reopens at a stale height or commits a stale lift.
function dropDrag(): void {
   drag = null
   root.classList.remove("srr-picker-dragging")
   sheet.style.removeProperty("--sheet-drag")
}

function settleDrag(dy: number): void {
   if (dy <= -DETENT_DRAG_PX) setDetent("full")
   else if (dy >= DETENT_DRAG_PX) {
      if (root.dataset.detent === "full" && !shortViewport()) setDetent("half")
      else hooks.onClose()
   }
}

// On a short viewport (a phone on its side) the half detent is as tall as the
// full one (styles.css, under the same query): half of it would show about one
// row. There a drag down from full closes, rather than settle at the height it
// started from. Feature-detected like finePointer below.
const SHORT_VIEWPORT = "(max-height: 32rem)"
function shortViewport(): boolean {
   return mediaMatches(SHORT_VIEWPORT)
}

function setDetent(d: Detent): void {
   root.dataset.detent = d
}

// The search takes focus on open only where typing is a keyboard away: on a
// coarse pointer a focused field raises the on-screen keyboard over the very
// list the sheet just opened on (spec §4). Feature-detected like motion.ts's
// probe (mediaMatches): jsdom and old engines have no matchMedia, and read as
// coarse.
function finePointer(): boolean {
   return mediaMatches("(pointer: fine)")
}

export function isOpen(): boolean {
   return !root.hidden
}

// Open the picker on its Filter face, at half height (spec §3.5) — the lane
// capsule's tap.
export function open(): void {
   show("pick", "half")
}

// Open the picker on its Manage face — the settings menu's "Manage feeds…"
// row (admin-integration design §4.6, D82), the only way in, at full height
// (spec §3.5); closing the sheet is the way out, and the lane capsule always
// opens the Filter face.
export function openManage(): void {
   show("manage", "full")
}

function show(m: RowMode, d: Detent): void {
   if (root.hidden) {
      restoreFocus = document.activeElement as HTMLElement | null
      // A fresh open folds by the rule: the folds made on the last one are over.
      folds = new Map()
      foldsLane = null
   }
   // The face and the detent go in BEFORE anything reads layout below: set on a
   // laid-out sheet, a detent change would play the height transition on the
   // way in. (The panel is still hidden here, so the mode does not paint
   // either — the render below is the one paint.)
   setDetent(d)
   setRowMode(m)
   // A query does not survive a close: a panel that comes up already narrowed
   // reads as "my feeds are missing", the same trap the mode reset avoids. The
   // remembered SCROLL offset is the opposite case — it hides nothing, it only
   // picks where the same full list starts.
   setQuery("")
   render()
   root.hidden = false
   placeScroll()
   // Focus the search on a fine pointer, else the list's scroller, so Escape
   // lands here without painting a row pre-selected (:focus-visible fires on
   // programmatic focus — the same reasoning as the context menu's container
   // focus) and the scrolling keys scroll the list.
   if (finePointer()) searchInput.focus()
   else scroller.focus({ preventScroll: true })
}

// Where the list starts on an open (the list's window scroll is untouched
// underneath either way). The Filter and saved faces open on the current lane
// (spec §3.5): its row's bottom on the scroller's bottom edge, just above the
// strip — or the list's top when no row is the lane (the title is All's, or the
// plain saved queue's, and it is already on that edge). The Manage face comes
// back where you left off (RDR9), but only when the panel still describes the
// same rows: a store refresh that added or dropped feeds, or a Show-read flip,
// makes a remembered offset point at a different row, so those land at the
// top. offsetTop is the scroller's own coordinate: the stylesheet makes it the
// rows' offsetParent.
function placeScroll(): void {
   if (rowMode === "manage") {
      scroller.scrollTop = scrollMemo && scrollMemo.sig === rowSignature() ? scrollMemo.top : 0
      return
   }
   const row = filterBox.querySelector<HTMLElement>("a.srr-active")
   scroller.scrollTop = row ? Math.max(0, row.offsetTop + row.offsetHeight - scroller.clientHeight) : 0
}

export function close(): void {
   if (root.hidden) return
   // The Manage face remembers where it was, against the row set that offset
   // describes. An offset measured while a query was narrowing the list
   // describes rows that are about to come back, so it is worth nothing —
   // remember the top.
   if (rowMode === "manage") scrollMemo = { sig: rowSignature(), top: query === "" ? scroller.scrollTop : 0 }
   dropDrag()
   root.hidden = true
   restoreFocus?.focus()
   restoreFocus = null
}

// The one render entry point (the pickerRows effect repaints an open panel
// through it): whichever face is up is rebuilt from the resident state.
export function render(): void {
   // Pressed = read articles are shown (unread-only OFF) — the button reads as
   // "this option is active", the standard toggle-button semantic.
   showReadBtn.setAttribute("aria-pressed", String(!nav.isUnreadOnly()))
   const manage = rowMode === "manage"
   const key = nav.getCurrentFilterKey()
   // The saved face (D84): the Filter face while a saved lane is shown.
   const savedFace = !manage && key === nav.SAVED_TOKEN
   // The title's count is the whole backlog, nav's store-wide sum — absent at
   // zero, like every row's — and the title wears the active tint while the
   // All lane is the one shown. On the saved face the count is the saved total
   // and the title stands for the plain queue: tinted while the lane is that
   // queue, not while it is scoped to a row. The ★ toggle reads the lane too.
   const total = manage ? 0 : savedFace ? nav.savedCount() : nav.allUnread()
   allCount.textContent = total > 0 ? `×${countBadge(total)}` : ""
   allBtn.classList.toggle("srr-active", !manage && (key === "" || (savedFace && nav.savedScope() === "")))
   savedBtn.setAttribute("aria-pressed", String(key === nav.SAVED_TOKEN))
   savedBtn.hidden = manage || nav.savedCount() === 0
   // "Show read" is the Filter face's alone, and the saved set ignores it: the
   // Manage face and the saved face hide it (the hidden PROPERTY — see setRowMode).
   showReadBtn.hidden = manage || savedFace
   // The threshold too, and with no profile there is none (D189).
   const t = nav.minTier()
   tierBtn.replaceChildren(tierDots(t))
   tierBtn.setAttribute("aria-pressed", String(t > 0))
   tierBtn.setAttribute("aria-label", thresholdLabel(t))
   tierBtn.hidden = manage || savedFace || !data.db.rprof
   // The list's group name and the search's placeholder follow the face, and
   // on the Filter face the category mode.
   const cats = nav.isCategoryMode()
   scroller.setAttribute("aria-label", manage ? "Manage feeds" : cats ? "Categories" : "Feeds and tags")
   searchInput.placeholder = manage ? "Find a feed…" : cats ? "Filter categories…" : "Filter feeds…"
   // The list switch (D152) shows on the saved face too, where
   // category mode lists no rows and the switch is the way back; with no tree
   // there is nothing to switch to, unless the mode is on (the way back again).
   modeTags.setAttribute("aria-pressed", String(!cats))
   modeCats.setAttribute("aria-pressed", String(cats))
   modeBox.hidden = manage || (!cats && data.categories().length === 0)
   if (manage) {
      renderManageList()
      return
   }
   const moved = rowsMode !== cats
   rowsMode = cats
   renderFilterList()
   // A flip on an open sheet: the rows are the other face's, placed by the
   // Filter face's rule (an open places its own, after this render).
   if (moved && !root.hidden) placeScroll()
}

// The row mode, and with it the face. "manage" is the other face (D82): the
// strip reads "Manage feeds" (the store card's button) and "Show read" gives
// way to "Add feed…". The words that follow the face — the box's "Find a
// feed…", the list's group named "Manage feeds" rather than "Feeds and tags",
// and "Show read" itself (it also hides on the saved face) — are render()'s,
// and show(), the one caller, renders and places the scroll right after, so a
// face crossed on an open panel gets its own row set placed by its own rule.
// The controls hide through the hidden PROPERTY, not a class: styles.css's
// [hidden] rules would outrank a display override.
function setRowMode(m: RowMode): void {
   const manage = m === "manage"
   rowMode = m
   root.classList.toggle("srr-picker-managemode", manage)
   allBtn.hidden = manage
   manageTitle.hidden = !manage
   addBtn.hidden = !manage
}

// A Manage-face row tap: a feed row opens its card — the editor, which loads
// its snapshot and notices a failure itself — and a tag caption the tag's
// rollup card. The "Untagged" caption carries no data-value, so it never gets
// here; the store card is the strip's title (manageTitle), not a row.
function openRowManage(value: string): void {
   const id = nav.feedIdOf(value)
   if (id !== null) {
      void editFeed(id)
      return
   }
   openTagCard(value)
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
// ✕ clear, Escape, and every open (which always resets it).
function setQuery(next: string): void {
   const q = next.trim()
   if (searchInput.value !== next) searchInput.value = next // programmatic clears
   if (q === query) return
   // Entering the narrowed view parks the scroll at the top (the matches are up
   // there, wherever you had scrolled to); leaving it puts you back.
   if (query === "" && q !== "") preQueryTop = scroller.scrollTop
   query = q
   searchClearBtn.hidden = q === ""
   root.classList.toggle("srr-picker-filtering", q !== "")
   applyQuery()
   scroller.scrollTop = q === "" ? preQueryTop : 0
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
   // with an empty panel. A category group nests: a match in a nested group
   // keeps (and expands) its ancestors, and a matching header shows its whole
   // subtree. Returns the rows the group shows (at least 1 while it stands).
   const visit = (group: HTMLElement, inherited: boolean): number => {
      const header = group.querySelector<HTMLElement>(":scope > .srr-tag-header")
      const whole = inherited || !on || (header !== null && rowMatches(header, q))
      let shown = 0
      for (const child of group.children) {
         if (child.classList.contains("srr-tag-item")) {
            if (show(child as HTMLElement, whole || rowMatches(child as HTMLElement, q))) shown++
         } else if (child.classList.contains("srr-tag-group")) shown += visit(child as HTMLElement, whole)
      }
      const vis = whole || shown > 0
      group.classList.toggle("srr-qhidden", !vis)
      group.classList.toggle("srr-qexpand", on && vis)
      return vis ? Math.max(shown, 1) : 0
   }
   for (const group of filterBox.querySelectorAll<HTMLElement>(":scope > .srr-tag-group")) hits += visit(group, false)
   // Untagged feeds, each on its own.
   let untaggedShown = 0
   for (const row of filterBox.querySelectorAll<HTMLElement>(":scope > a[data-value]")) {
      if (show(row, !on || rowMatches(row, q))) {
         hits++
         if (row.classList.contains("srr-feed-row")) untaggedShown++
      }
   }
   // The Manage face's inert "Untagged" caption has no row of its own to match
   // by: it stands while any untagged row shows and goes with the last of them.
   for (const cap of filterBox.querySelectorAll<HTMLElement>(".srr-manage-caption:not([data-value])"))
      cap.classList.toggle("srr-qhidden", on && untaggedShown === 0)
   // The tag separator is a rule between two groups of rows; with either side
   // filtered away it would be a stray line.
   for (const sep of filterBox.querySelectorAll<HTMLElement>(".srr-tag-sep")) sep.classList.toggle("srr-qhidden", on)
   if (emptyNote) {
      emptyNote.hidden = !on || hits > 0
      emptyNote.textContent = `No ${nav.isCategoryMode() ? "categories" : "feeds or tags"} match “${query}”`
   }
}

// ── Filter list ──────────────────────────────────────────────────────────────

// The row's label. It rides in its own span so a flex row (feed / tag header /
// watch rule — every row is one) ellipsizes it while chips and counts keep
// their size.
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

// The stale-by-age sentence for a feed graded without a ferr (feedGrade is
// manage/feed-health.ts's, shared with the feed card's Status chip): a
// non-color text cue, so the health state reaches screen-reader / hover users
// on the Filter face and reads as the row's note on the Manage face.
function staleNote(grade: Grade): string {
   return grade === "crit" ? "feed may be unavailable" : "feed may be stale"
}

function srcChip(feedId: number): HTMLSpanElement {
   const s = el("span", "srr-src-chip")
   stampSrc(s, feedId)
   s.setAttribute("aria-hidden", "true")
   return s
}

// A graded feed row's health, on either face: a label tint (data-grade → CSS
// colors the title; no leading dot, so the label's left edge is unchanged),
// and the fetch error, else the stale-by-age sentence, on the tooltip and the
// accessible name — the non-color cue, so the state reaches screen-reader and
// hover users, not just sighted ones. Never a line of its own (the feed card
// has the full Health section).
function markGrade(a: HTMLElement, ch: Feed): void {
   const grade = feedGrade(ch)
   if (grade === "") return
   const ferr = ch.ferr ?? ""
   const note = ferr || staleNote(grade)
   a.title = note
   a.setAttribute("aria-label", `${ch.title} — ${ferr ? `feed error: ${ferr}` : note}`)
   a.dataset.grade = grade
}

function feedLink(ch: Feed, className: string): HTMLAnchorElement {
   // A feed is findable by its tag as well as its name: typing a desk shows the
   // feeds filed under it even when the collapsed group header is off screen.
   const a = link(String(ch.id), ch.title, `${className} srr-feed-row`.trim(), ch.title, ch.tag ?? "")
   markGrade(a, ch)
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

// The folds made on the open sheet, by group key — a tag, a branch's lane
// token, WATCH_KEY for the Watch group. The rows are rebuilt on every repaint
// of the open sheet (the pickerRows effect: a threshold step, a Show-read
// flip, a count change), and a rebuild folding by the rule alone closed what
// had just been opened (D189's threshold button was the case). A fold holds
// for one lane on one open: a fresh open starts from the rule (show), and so
// does a lane moved under the open sheet (the ★ toggle), whose rule opens the
// branch holding the new lane.
let folds = new Map<string, boolean>()
let foldsLane: string | null = null
const WATCH_KEY = "\0watch" // no tag, token or rule name holds a NUL

// A group's fold for this build: the one made on the open sheet, else the rule's.
function folded(key: string, byRule: boolean): boolean {
   return folds.get(key) ?? byRule
}

// A tag group's collapse chevron — one builder for the Watch lane, the
// regular tag groups and the branches, so the collapse behavior cannot drift
// between them. It stops its own click so the header's delegated filter-pick
// never fires, and records the fold under the group's key.
function collapseToggle(groupDiv: HTMLElement, key: string): HTMLElement {
   const toggle = el("span", "srr-tag-toggle")
   toggle.addEventListener("click", (e) => {
      e.preventDefault()
      e.stopPropagation()
      folds.set(key, groupDiv.classList.toggle("srr-tag-collapsed"))
   })
   return toggle
}

// The rendered row set, as a string: the view mode that decides which rows are
// visible, and the ordered row tokens. Read on the Manage face alone (the only
// face with a scroll memory), so the face itself is no part of it. Two opens
// with the same signature are looking at the same panel, which is exactly when
// a remembered scroll offset still points at the row it was measured against.
// (Deliberately coarse: the unread counts can hide fully-read rows WITHIN one
// mode without changing the signature. A count change re-renders the panel
// anyway, and an offset measured against the same rows still points at the row
// it was taken on.)
function rowSignature(): string {
   const rows = filterBox.querySelectorAll<HTMLElement>("[data-value]")
   const tokens = [...rows].map((e) => e.dataset.value!)
   return `${nav.isUnreadOnly() ? "u" : "a"}|${tokens.join(",")}`
}

// The saved face's row set (D84): only the feeds with a saved article, under
// only the tags that keep one. New structures — groupFeedsByTag's answer is
// memoized on the state, so it is never filtered in place.
type Groups = ReturnType<typeof data.groupFeedsByTag>
function savedGroups(all: Groups): Groups {
   const kept = (feeds: Feed[]): Feed[] => feeds.filter((ch) => nav.savedCountOf(ch.id) > 0)
   const tagged = new Map<string, Feed[]>()
   for (const tag of all.sortedTags) {
      const members = kept(all.tagged.get(tag)!)
      if (members.length > 0) tagged.set(tag, members)
   }
   return { tagged, sortedTags: [...tagged.keys()], untagged: kept(all.untagged) }
}

// The category face's rows (category mode, not the saved face): the branches as
// nested groups built from the depth-first list, under a note when sorting is
// off (the tree's lanes stop filling, so the user is told why), or the note
// alone for an empty tree. A branch with children is a group folding like a
// tag group (a chevron of its own, collapsed unless it holds the active lane
// below its header); one without is a plain row at its depth. Each row and
// header is enrolled for its unread badge (fillBadges; nav.laneCount: the
// branch's unread, its subtree included).
type CategoryRows = { rows: BadgeRow[]; headers: BadgeHeader[] }
function categoryGroups(frag: DocumentFragment, current: string): CategoryRows {
   const out: CategoryRows = { rows: [], headers: [] }
   const count = (token: string): number => nav.laneCount(token) ?? 0
   const nodes = data.categories()
   const sorting = data.categorySorting()
   if (nodes.length === 0 || !sorting) {
      const note = el("div", "srr-picker-note")
      note.setAttribute("role", "status")
      note.textContent = sorting
         ? "No categories yet. Add them in Categories…"
         : "Sorting is off: drr has no API key configured."
      frag.appendChild(note)
      if (nodes.length === 0) return out
   }
   // Build the branch at nodes[i] and its subtree into `into`; returns the
   // index after the subtree.
   const build = (i: number, into: Node): number => {
      const node = nodes[i]
      let end = i + 1
      while (end < nodes.length && nodes[end].depth > node.depth) end++
      const token = nav.CATEGORY_PREFIX + node.id
      const active = token === current ? " srr-active" : ""
      // Depth 1 sits where a tag's feeds do; each level below steps in.
      const indent = (a: HTMLElement) => a.style.setProperty("--depth", String(node.depth - 1))
      if (end === i + 1) {
         const row = link(token, node.name, node.depth === 0 ? active.trim() : `srr-tag-item${active}`)
         if (node.depth > 0) indent(row)
         out.rows.push([row, token, count(token)])
         into.appendChild(row)
         return end
      }
      const below = nodes.slice(i + 1, end).map((n) => nav.CATEGORY_PREFIX + n.id)
      const collapsed = folded(token, !below.includes(current))
      const groupDiv = el("div", `srr-tag-group srr-cat-group${collapsed ? " srr-tag-collapsed" : ""}`)
      const header = link(token, node.name, `srr-tag-header${node.depth > 0 ? " srr-cat-sub" : ""}${active}`)
      if (node.depth > 0) indent(header)
      header.appendChild(collapseToggle(groupDiv, token))
      groupDiv.appendChild(header)
      out.headers.push([header, below, count(token)])
      for (let j = i + 1; j < end;) j = build(j, groupDiv)
      into.appendChild(groupDiv)
      return end
   }
   for (let i = 0; i < nodes.length;) i = build(i, frag)
   return out
}

function renderFilterList(): void {
   // The saved face (D84): the Filter face while a saved lane is shown. Its
   // rows are the feeds and tags with saved articles, badged with saved counts
   // (savedCountOf, this session's toggles included), every group expanded, no
   // WATCH group (the reader cannot tell which saved ids a rule hit), and the
   // active tint on the row the saved set is scoped to. A row tap composes that
   // row's saved set in app.ts.
   const savedFace = nav.getCurrentFilterKey() === nav.SAVED_TOKEN
   // When read items are shown (unread-only off) the picker also lists feeds with
   // no articles yet (never-fetched / empty), so they can be inspected or picked;
   // unread-only mode lists only feeds that have articles (and fillBadges further
   // hides the fully-read ones below). The saved set ignores the mode.
   // Category mode (design §6.4) lists neither tags nor feeds: the tree stands in.
   const categoryMode = nav.isCategoryMode()
   const groups = data.groupFeedsByTag(savedFace || !nav.isUnreadOnly())
   const { tagged, sortedTags, untagged } = categoryMode
      ? { tagged: new Map<string, Feed[]>(), sortedTags: [] as string[], untagged: [] as Feed[] }
      : savedFace
        ? savedGroups(groups)
        : groups
   const current = savedFace ? nav.savedScope() : nav.getCurrentFilterKey()
   // The folds made on the open sheet hold for one lane (above): a face change
   // is a lane change too (All and the plain saved queue both read "").
   const foldsKey = savedFace ? `${nav.SAVED_TOKEN} ${current}` : current
   if (foldsKey !== foldsLane) {
      folds = new Map()
      foldsLane = foldsKey
   }
   const currentTag = activeTag()
   const cls = (base: string, v: string) => (v === current ? `${base} srr-active`.trim() : base)
   const frag = document.createDocumentFragment()
   const unreadRows: BadgeRow[] = []
   const headerRows: BadgeHeader[] = []

   // No All or ★ Saved row (D83): All is the strip's title and ★ Saved the
   // strip's ★ toggle, so the list is the things to narrow to — the tag
   // groups, the watch rules and the feeds.

   // One group builder for the tag groups. The append ORDER is load-bearing and
   // easy to get subtly wrong: fillBadges inserts each badge BEFORE the
   // header's .srr-tag-toggle, so the toggle must already be attached when the
   // header is pushed onto headerRows.
   // Build one feed row AND enrol it for its badge: the feed's unread, or on the
   // saved face its saved count (savedCountOf, this session's toggles
   // included). The push is the row's ONLY enrolment — fillBadges walks
   // unreadRows and nothing else — so a second build site written without it
   // would produce rows that silently never get a count. One builder means it
   // cannot be forgotten.
   const feedRow = (ch: Feed, base: string): HTMLElement => {
      const item = feedLink(ch, cls(base, String(ch.id)))
      unreadRows.push([item, String(ch.id), savedFace ? nav.savedCountOf(ch.id) : nav.feedUnread(ch.id)])
      return item
   }

   // `unread` is the header's badge: the tag's own count (nav.tagUnread).
   const addGroup = (tag: string, header: HTMLElement, members: Feed[], groupCls: string, unread: number): void => {
      const groupDiv = el("div", groupCls)
      headerRows.push([header, members.map((ch) => String(ch.id)), unread])
      header.appendChild(collapseToggle(groupDiv, tag))
      groupDiv.appendChild(header)
      for (const ch of members) groupDiv.appendChild(feedRow(ch, "srr-tag-item"))
      frag.appendChild(groupDiv)
   }

   // The tree, then (below) the Watch group; the saved face lists no rows.
   const cats: CategoryRows = categoryMode && !savedFace ? categoryGroups(frag, current) : { rows: [], headers: [] }

   for (const tag of sortedTags) {
      const group = tagged.get(tag)!
      // The saved face shows every group open: its rows are few, and what they
      // say (where the saves are) is the point of the face.
      const expanded = !folded(tag, !(savedFace || (tag === currentTag && tag !== current)))
      const header = link(tag, tag, cls("srr-tag-header", tag))
      const worst = group.reduce<Grade>((g, ch) => {
         const fg = feedGrade(ch)
         return g === "crit" || fg === "crit" ? "crit" : fg || g
      }, "")
      if (worst) {
         header.dataset.grade = worst
         header.title = worst === "crit" ? "a feed in this tag may be unavailable" : "a feed in this tag may be stale"
      }
      // The header's badge: the tag's unread, or on the saved face the sum of
      // its (kept) members' saved counts.
      const count = savedFace ? group.reduce((sum, ch) => sum + nav.savedCountOf(ch.id), 0) : nav.tagUnread(tag)
      addGroup(tag, header, group, expanded ? "srr-tag-group" : "srr-tag-group srr-tag-collapsed", count)
   }

   // The keyword-watchlist lanes: one row per rule the state lists, in a group
   // after the tags. A rule is an ordered lane (RDR-22) badged with its unread
   // hits (fillWatch); unlike a feed row, Show read never hides it. Not on the
   // saved face: a rule has no saved count to show (D84).
   const watchRows: [HTMLAnchorElement, string][] = []
   const rules = savedFace ? [] : Object.keys(data.watchRules()).sort()
   if (rules.length > 0) {
      const groupDiv = el("div", `srr-tag-group srr-watch-group${folded(WATCH_KEY, false) ? " srr-tag-collapsed" : ""}`)
      // A plain div, not a link: the group is a VIEW over the rules, not a lane
      // itself (no filter token nav could resolve), so a tap on it has nothing
      // to select.
      const header = el("div", "srr-tag-header srr-watch-header")
      header.appendChild(rowTitle("Watch"))
      stampMatch(header, "Watch")
      header.appendChild(collapseToggle(groupDiv, WATCH_KEY))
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

   // "No category" closes the category face: the articles the classifier filed
   // under no branch, a lane of their own. Shown whenever the tree has a live
   // category, flat or nested (a flat tree has headers empty and rows filled);
   // not with an empty tree (nothing was sorted) and not on the saved face.
   const none = nav.CATEGORY_PREFIX + "none"
   if (categoryMode && !savedFace && cats.rows.length + cats.headers.length > 0) {
      frag.appendChild(el("div", "srr-tag-sep"))
      const row = link(none, data.categoryLabel(-1), cls("", none))
      cats.rows.push([row, none, nav.laneCount(none) ?? 0])
      frag.appendChild(row)
   }

   // The row-search's empty state, built with the rows so applyQuery only has to
   // toggle it. role=status so a narrowing that finds nothing is announced.
   emptyNote = el("div", "srr-picker-empty")
   emptyNote.setAttribute("role", "status")
   emptyNote.hidden = true
   frag.appendChild(emptyNote)

   filterBox.replaceChildren(frag)
   // The badges come from the resident state, synchronously, so the panel is
   // numbered the moment it shows and the query below sees what the mode hides.
   // The saved set ignores the mode (D84): its rows are already the feeds with
   // a save.
   const hideRead = !savedFace && nav.isUnreadOnly()
   fillBadges(unreadRows, headerRows, hideRead)
   fillWatch(watchRows)
   fillBadges(cats.rows, cats.headers, hideRead)
   // Re-apply the live query: render() is also called with one up (the Show-read
   // flip, a count change), and the fresh rows come out unfiltered.
   applyQuery()
}

// A row enrolled for its badge — the row, its lane token, its count — and a
// group header — the header, its members' tokens, its count.
type BadgeRow = [HTMLElement, string, number]
type BadgeHeader = [HTMLElement, string[], number]

// The badges, counted synchronously from nav when the rows were built: the
// resident state's applied counts, adjusted by the outbox's queued marks
// (step-5 design §5.1) — a feed's or a tag's unread, a branch's (its subtree
// included), or on the saved face (D84) a saved count, the same "×N" badge.
// With `hideRead` (unread-only on, never on the saved face) fully-read rows
// hide, and a group whose header is fully read with them, except the active
// lane's own row and the group that holds it.
function fillBadges(rows: BadgeRow[], headers: BadgeHeader[], hideRead: boolean): void {
   const activeKey = nav.getCurrentFilterKey()
   for (const [a, token, n] of rows) {
      // Flex rows: the count sits inline right after the (shrink-to-fit)
      // title — "Source ×12" — so the title ellipsizes ahead of it.
      if (n > 0) a.appendChild(unreadBadge(n))
      if (hideRead && n === 0 && token !== activeKey) a.classList.add("srr-hidden")
   }
   for (const [h, members, n] of headers) {
      if (n > 0) h.insertBefore(unreadBadge(n), h.querySelector(".srr-tag-toggle"))
      if (hideRead && n === 0 && h.dataset.value !== activeKey && !members.includes(activeKey))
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

// ── Manage face ──────────────────────────────────────────────────────────────

// The URL's host for a Manage-face row — what tells two feeds with the same
// title apart; the raw URL when it does not parse (or names no host at all).
function hostOf(url: string): string {
   try {
      return new URL(url).host || url
   } catch {
      return url
   }
}

// A Manage-face feed row: the source chip, the title and the host beside it.
// No unread count (this face does not read). When the feed is graded,
// data-grade tints the title as on the Filter face, and the fetch error or the
// staleness sentence rides the tooltip and the accessible name (D84's
// addendum). The row is findable by its title, host and tag.
function manageRow(ch: Feed, underTag: boolean): HTMLAnchorElement {
   const host = hostOf(ch.url)
   const cls = `${underTag ? "srr-tag-item " : ""}srr-feed-row srr-manage-row`
   const a = link(String(ch.id), ch.title, cls, ch.title, host, ch.tag ?? "")
   const hostEl = el("span", "srr-row-host")
   hostEl.textContent = host
   a.appendChild(hostEl)
   markGrade(a, ch)
   a.prepend(srcChip(ch.id))
   return a
}

// A Manage-face caption: a tag's (a link, so a tap opens the tag card) or the
// inert "Untagged" one. Plain — no collapse toggle, no badge.
function manageCaption(tag: string | null): HTMLElement {
   if (tag !== null) return link(tag, tag, "srr-tag-header srr-manage-caption")
   const cap = el("div", "srr-tag-header srr-manage-caption")
   cap.appendChild(rowTitle("Untagged"))
   stampMatch(cap, "Untagged")
   return cap
}

// The Manage face's rows (D82): every feed exactly once under plain tag
// captions (the store card is the strip's title, not a row), the untagged ones
// last under an inert "Untagged" caption (only when there is a tag to tell
// them from). Every feed, whatever "Show read" says: the never-fetched and the
// fully-read feeds are exactly the ones one comes here to look at. No scope
// chips, no WATCH, no counts. A tag's caption and rows
// ride in a .srr-tag-group so the type-to-filter treats them as the Filter
// face's groups: a caption that matches shows its whole tag, a row that
// matches keeps its caption.
function renderManageList(): void {
   const { tagged, sortedTags, untagged } = data.groupFeedsByTag(true)
   const frag = document.createDocumentFragment()

   // A caption stands for the rows under it: a tag the grouping lists with no
   // member (it never does today, but the caption's contract is the rows')
   // renders nothing, and "Untagged" tells the untagged from a tag that is there.
   const tags = sortedTags.filter((tag) => (tagged.get(tag)?.length ?? 0) > 0)
   for (const tag of tags) {
      const groupDiv = el("div", "srr-tag-group srr-manage-group")
      groupDiv.appendChild(manageCaption(tag))
      for (const ch of tagged.get(tag)!) groupDiv.appendChild(manageRow(ch, true))
      frag.appendChild(groupDiv)
   }
   if (tags.length > 0 && untagged.length > 0) frag.appendChild(manageCaption(null))
   for (const ch of untagged) frag.appendChild(manageRow(ch, false))

   emptyNote = el("div", "srr-picker-empty")
   emptyNote.setAttribute("role", "status")
   emptyNote.hidden = true
   frag.appendChild(emptyNote)

   filterBox.replaceChildren(frag)
   applyQuery()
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

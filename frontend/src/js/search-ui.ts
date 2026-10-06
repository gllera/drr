// search-ui.ts — Title search (list filter mode).
//
// The settings menu's "Search articles…" row / the `/` key toggle a "q:<query>"
// filter (nav search mode): the list renders the matching articles and the reader
// walks them, all via the shared #!q:<query> hash. A search bar pinned atop the
// list owns the input; typing updates the query in place (debounced,
// replaceState) so each keystroke re-renders results without spamming history,
// while entering/leaving search is a single history step. The bar lives outside
// .srr-list, so list.rerender (which clears .srr-list) never disturbs the focused
// input.
//
// RDR8 — search carries a SCOPE. Entering it from a feed, tag or watch lane
// keeps that lane as the query's scope ("search within this tag", `#!q:x+tech`),
// every keystroke re-applies the same pair, and leaving search returns to the
// lane you searched inside rather than dumping you in [ALL]. The server scopes a
// search to an ORDERED lane only (all, f:, t:, w:; RDR-21), so [ALL] and the set
// lanes — ★ Saved, a search — search everything.
//
// The bar is also where a search explains itself (RDR-31): the view's note —
// under the 3-letter rule, over the 1,024-byte cap, the server's search
// deadline, a truncated result — is a line under the input, never the error
// popup.
//
// The debounce timer lives here, and every other surface that must supersede a
// pending query (the reader's render, a URL-driven route, an explicit filter
// change) calls clearSearchDebounce() — one owner, so the timer can't be cleared
// from two places that disagree about who holds it.
import { el } from "./els"
import { SEARCH_MIN_RUNES, SEARCH_RANK_WINDOW } from "./format.gen"
import { layout } from "./layout"
import * as nav from "./nav"
import { MAX_QUERY_BYTES } from "./nav/window"
import { togglePane } from "./pane"
import { truncationNote } from "./search"
import { isSplit } from "./split"

export interface SearchDeps {
   // Enter / leave search as ONE history step (app.ts owns the router). A TOKEN
   // LIST, not a token: a scoped query is `q:<query>` plus its lane.
   selectTokens: (tokens: string[]) => Promise<void>
   // Write the list hash (URL + the reload-restore key, one act — app.ts owns
   // the ritual). false = replaceState: per-keystroke queries must not spam
   // history.
   commitListHash: (push: boolean) => void
}

let d: SearchDeps

// Pending debounced search query. Module state so selectFilter / route / the
// reader's render can cancel it when the filter changes by any means other than
// continued typing.
let searchDebounce: ReturnType<typeof setTimeout> | undefined

export function clearSearchDebounce(): void {
   clearTimeout(searchDebounce)
}

// Wire the pinned search bar. Search is ENTERED from the settings menu (the
// "Search articles…" row → enterSearch) or the `/` key on the list; the bar
// itself owns the query — `input` is debounced (200ms), Enter applies
// immediately, Escape / ✕ leave search.
export function setup(deps: SearchDeps): void {
   d = deps
   el.searchInput.addEventListener("input", () => {
      capInput()
      clearTimeout(searchDebounce)
      searchDebounce = setTimeout(() => applySearchQuery(el.searchInput.value), 200)
   })
   el.searchInput.addEventListener("keydown", (e) => {
      if (e.key === "Enter") {
         e.preventDefault()
         applySearchQuery(el.searchInput.value)
      } else if (e.key === "Escape") {
         // Claimed, so the document-level Escape handler stands down; leave search.
         e.preventDefault()
         void exitSearch()
      }
   })
   el.searchClear.addEventListener("click", () => void exitSearch())
}

// The lane a query is (or would be) scoped to — "" for an unscoped one. Already
// searching: nav owns the answer. Otherwise it is the lane you are looking at
// when that lane is ordered — [ALL] (whose key is ""), a feed, a tag or a watch
// rule; a set lane (★ Saved) searches everything (see the header).
function scopeToken(): string {
   if (nav.isSearchFilter()) return nav.searchScope()
   return nav.isOrderedLane() ? nav.getCurrentFilterKey() : ""
}

// D57: the server answers a `q` over MAX_QUERY_BYTES UTF-8 bytes with a 400. The
// bar never sends one: it keeps the longest prefix of whole code points that
// fits, so a pasted passage searches its beginning instead of failing. A lone
// surrogate counts 3, as TextEncoder encodes it (U+FFFD). With the cap in place,
// the "long" note is reachable only through a hand-edited hash.
function capQuery(q: string): string {
   let bytes = 0
   let end = 0
   for (const ch of q) {
      const cp = ch.codePointAt(0)!
      const n = cp < 0x80 ? 1 : cp < 0x800 ? 2 : cp < 0x10000 ? 3 : 4
      if (bytes + n > MAX_QUERY_BYTES) return q.slice(0, end)
      bytes += n
      end += ch.length
   }
   return q
}

// The cap applied to the field itself, so what the user sees is what is sent.
function capInput(): void {
   const v = el.searchInput.value
   const capped = capQuery(v)
   if (capped !== v) el.searchInput.value = capped
}

// The token pair for a query under the current scope — the ONE place the
// `[q:<query>, scope]` shape is built, so the bar, the debounce and the hash can
// never spell a scoped query three different ways.
function searchTokens(q: string, scope: string): string[] {
   return scope ? [nav.SEARCH_PREFIX + q, scope] : [nav.SEARCH_PREFIX + q]
}

export function toggleSearch(): void {
   // Layout-gated so `/` from the split reader can close the bar too — the
   // strict list-only test made it a one-way door there, leaving a pinned bar
   // and a live query the key could no longer dismiss.
   if (layout().listMounted && nav.isSearchFilter()) void exitSearch()
   else void enterSearch()
}

// Enter search. From the READER this lands on the list in search mode (RDR8's
// `/`-from-the-reader): selectTokens routes through the list surface, which is
// where the pinned bar lives — search has always been a list filter mode.
export async function enterSearch(): Promise<void> {
   // The pinned bar rides the PANE, at the pane's width — so over a hidden pane
   // it is a 0px box (styles.css takes it off screen with the pane outright).
   // Un-hiding is therefore a correctness rule, not a courtesy, and enterSearch
   // is where it belongs: search is a LIST operation and this is the one funnel
   // both the `/` key and the settings menu's row come through.
   //
   // Guarded on the breakpoint because OFF split the rule buys nothing and costs
   // something: the bar is not pane chrome there, while the hidden flag is
   // per-device rather than per-breakpoint — so an unguarded un-hide would let a
   // search at phone width silently discard a preference the user set at desk.
   if (isSplit()) togglePane(false)
   // A q: filter can already be active while the READER is showing (you opened
   // an article from the results and are walking the hits): `/` there means "take
   // me back to those results", not "start the query over".
   const q = nav.isSearchFilter() ? nav.searchQuery() : ""
   await d.selectTokens(searchTokens(q, scopeToken())) // one history step in; the bar drives the query
   el.searchInput.focus()
}

// Leaving search returns to the LANE it was scoped to, not to [ALL]: the scope
// was the lane you were reading when you started searching it.
function exitSearch(): Promise<void> {
   const scope = scopeToken()
   return d.selectTokens(scope ? [scope] : [])
}

// A keystroke's query is the lane write plus the history replace. The rebuild,
// the bar's re-sync after it (the note is the view's the query opens), the
// reader's chrome and the tab title all follow model.laneTokens. The query is
// capped here too: Enter can apply a value no `input` event has capped (one
// seeded from a hand-edited hash).
function applySearchQuery(q: string): void {
   clearTimeout(searchDebounce)
   // Defense in depth against a debounce that fired after the user already left
   // search (e.g. opened an article): only the list-search surface owns the
   // query — and "up" is layout().listMounted, exactly as syncSearchBar gates
   // the bar itself, or stepping the split reader pane through hits would
   // swallow every further keystroke into a bar still on screen and focusable.
   if (!layout().listMounted || !nav.isSearchFilter()) return
   nav.applyFilter(searchTokens(capQuery(q), nav.searchScope()))
   d.commitListHash(false)
}

// Why a search view is empty or partial (nav.searchNote, the view's note:
// design §6.6, §9), as the bar says it. The truncation copy is the search leaf's,
// over the generated ranking window, so it is right under either D65 ranking.
function noteText(note: ReturnType<typeof nav.searchNote>): string {
   switch (note) {
      case "short":
         return `Type at least ${SEARCH_MIN_RUNES} letters`
      case "long":
         return "That query is too long — shorten it"
      case "timeout":
         return "Search took too long — try a longer word"
      case "truncated":
         return truncationNote(SEARCH_RANK_WINDOW)
      default:
         return ""
   }
}

// Reflect the active search state into the bar: show/hide it (CSS gates display
// on body.srr-searching + .srr-view-list), seed the input from the query (unless
// the user is mid-type), and surface the view's note. (Search is entered from
// the settings menu's "Search articles…" row, not a toolbar button.)
export function syncSearchBar(): void {
   const on = nav.isSearchFilter()
   // The bar shows while the list pane does (layout().listMounted) — under
   // split that is on screen no matter which surface has key focus.
   const searching = on && layout().listMounted
   document.body.classList.toggle("srr-searching", searching)
   if (!on) {
      el.searchNote.hidden = true
      syncPaneReserve(searching)
      return
   }
   const q = nav.searchQuery()
   if (document.activeElement !== el.searchInput) el.searchInput.value = q
   // The scope belongs IN the bar (RDR8) — "Search titles…" over a lane-scoped
   // query would claim to be searching everything. The placeholder + accessible
   // name are the honest place for it: the field itself must keep showing only
   // the words, because those are what the user edits.
   const scope = nav.searchScope()
   const lane = scope ? nav.filterLabel(scope) : ""
   el.searchInput.placeholder = lane ? `Search titles in ${lane}…` : "Search titles…"
   el.searchInput.setAttribute("aria-label", lane ? `Search article titles in ${lane}` : "Search article titles")
   // An empty bar has said nothing yet: no "type at least" before the first key.
   const note = q === "" ? "" : noteText(nav.searchNote())
   el.searchNote.textContent = note
   el.searchNote.hidden = !note
   syncPaneReserve(searching)
}

// Under split the bar is FIXED over the pane's top, so the pane reserves its
// height (styles.css). That height is not a constant: the note line above
// appears for a short or truncated query and wraps to two or three lines in a
// 380px pane, and a hard-coded reserve then leaves the bar sitting on the first
// rows. Publish the measured height instead; the stylesheet keeps the one-line
// value as its fallback for the paint before this runs.
// `searching` is passed in rather than read back off body.srr-searching: the
// only caller is syncSearchBar, which computed that boolean one line earlier and
// then wrote it to the DOM — recovering it from the class made an undeclared
// call-ORDER coupling out of what is just an argument.
function syncPaneReserve(searching: boolean): void {
   if (!isSplit()) return
   const h = searching ? el.searchbar.offsetHeight : 0
   document.documentElement.style.setProperty("--split-searchbar-h", h ? `${h}px` : "")
}

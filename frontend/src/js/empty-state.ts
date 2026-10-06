// empty-state.ts — the ONE directed empty state both article-bearing surfaces
// show, extracted from list.ts so the reader does not have to import the whole
// list surface to reach it.
//
// It is a LEAF by the article-view.ts / els.ts rule: it imports data/nav/fmt and
// no controller, and builds its own nodes rather than reaching for a caller's.
// That is the same argument article-view.ts makes for the article fill — two
// surfaces owe the reader the identical thing, so the builder belongs to
// NEITHER of them. Before this the reader borrowed it off list.ts, which
// falsified reader.ts's own "imports no sibling controller" invariant and pulled
// list's gestures/refresh/search/scroller edges into the reader's graph.
import * as data from "./data"
import { CHECK_SVG } from "./fmt"
import * as nav from "./nav"

// The two-argument element factory both this module and list.ts build rows and
// stations with. It lives here rather than in list.ts because list.ts already
// imports this module — so sharing it costs no edge — and because a leaf is
// where a shape with no dependencies belongs.
export function el(tag: string, className: string): HTMLElement {
   const e = document.createElement(tag)
   e.className = className
   return e
}

// Why a search came back empty without matching anything, in the search bar's
// words (step-5 design §8.3): the query never ran (spec §4.3's 3-letter rule,
// or over D57's 1,024 bytes), or it ran out of time (D55's 503). "No titles
// match" would be false for all three.
const UNRUN: Readonly<Record<string, string>> = {
   short: "Type at least 3 letters.",
   long: "That query is too long — shorten it.",
   timeout: "Search took too long — try a longer word.",
}

// The "wire when it's quiet": each empty/in-between state is a directed station —
// a mono eyebrow (the wire voice) over one plain, specific line that says what's
// true and what to do next, instead of a vague "Nothing here". The caught-up
// state (an unread-only view that came back empty) is the reward for the app's
// purpose. Returns the element so BOTH surfaces mount the same voice: the list
// (home) drops it into the feed, and the reader (app.ts) shows it in place of
// the bare "(no matching articles)" placeholder — keyed off the same nav state,
// so the two can't drift.
export function emptyStateEl(): HTMLElement {
   const wrap = el("div", "srr-list-empty")
   const eyebrow = (text: string): void => {
      const e = el("span", "srr-empty-eyebrow")
      e.textContent = text
      wrap.appendChild(e)
   }
   const msg = el("p", "srr-empty-msg")
   const em = (text: string): HTMLElement => {
      const s = el("strong", "srr-empty-em")
      s.textContent = text
      return s
   }

   if (nav.isSearchFilter()) {
      const q = nav.searchQuery()
      // A scoped query (RDR8) names its lane: "no match" means something quite
      // different when the search only ever looked inside one feed or tag, and
      // the pinned bar shows the words but never the scope.
      const scope = nav.searchScope()
      const unrun = q ? UNRUN[nav.searchNote()] : undefined
      if (unrun !== undefined) {
         eyebrow("Search")
         msg.textContent = unrun
      } else if (q) {
         msg.append("No titles match ", em(`“${q}”`))
         if (scope) msg.append(" in ", em(nav.filterLabel(scope)))
         msg.append(". Try fewer or different words.")
      } else {
         eyebrow("Search")
         msg.textContent = scope
            ? `Find an article in ${nav.filterLabel(scope)} by its title.`
            : "Find any article by its title."
      }
   } else if (nav.isSavedFilter()) {
      // ★ Saved ignores the unread-only flag (which defaults ON), so its empty
      // state must be checked BEFORE the caught-up reward below — otherwise an
      // empty Saved view mis-reads as "All caught up".
      eyebrow("Nothing saved")
      const star = el("span", "srr-empty-star")
      star.textContent = "★"
      msg.append("Tap ", star, " on any article to keep it here for later.")
   } else if (nav.isUnreadOnly() && data.totalArticles() > 0) {
      // The one empty state that's a reward, not an absence: an unread-only view
      // that came back empty while the store holds articles means there's
      // nothing left to read — in every ordered lane, a w: rule's included
      // (RDR-22: watch lanes are ordered lanes, with an unread filter of their
      // own). Mark it with a plain checkmark in the warm accent the cold/absent
      // states never get; the eyebrow + line match the other states.
      wrap.classList.add("srr-caughtup")
      const check = el("div", "srr-caughtup-check")
      check.setAttribute("aria-hidden", "true") // decorative; the eyebrow + line are the accessible text
      check.innerHTML = CHECK_SVG
      wrap.appendChild(check)
      eyebrow("All caught up")
      const key = nav.getCurrentFilterKey()
      // Name the tag/feed/rule (filterLabel turns a single-feed lane's raw id
      // into its title), not the key — "" ([ALL]) stays the unscoped line.
      if (key) msg.append("Nothing unread in ", em(nav.filterLabel(key)), ".")
      else msg.textContent = "You've read everything."
   } else if (nav.isFilterActive()) {
      // Name the scope (filterLabel resolves a raw id to its title) — the common
      // case for the reader's empty-lane placeholder; a lane whose key is ""
      // reads the unscoped line.
      const key = nav.getCurrentFilterKey()
      if (key) msg.append("Nothing in ", em(nav.filterLabel(key)), " yet.")
      else msg.textContent = "No articles under this filter yet."
   } else {
      eyebrow("No dispatches")
      msg.textContent = "New articles show up here once your feeds are fetched."
   }
   wrap.appendChild(msg)
   return wrap
}

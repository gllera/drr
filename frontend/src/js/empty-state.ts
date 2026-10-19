// empty-state.ts — the ONE directed empty state both article-bearing surfaces
// show, extracted from list.ts so the reader does not have to import the whole
// list surface to reach it.
//
// It is a LEAF by the article-view.ts / els.ts rule: it imports data/nav/fmt/search
// and no controller, and builds its own nodes rather than reaching for a caller's.
// That is the same argument article-view.ts makes for the article fill — two
// surfaces owe the reader the identical thing, so the builder belongs to
// NEITHER of them. Before this the reader borrowed it off list.ts, which
// falsified reader.ts's own "imports no sibling controller" invariant and pulled
// list's gestures/refresh/search/scroller edges into the reader's graph.
import * as data from "./data"
import { CHECK_SVG, el } from "./fmt"
import * as nav from "./nav"
import { UNRUN_NOTES } from "./search"

// The "wire when it's quiet": each empty/in-between state is a directed station —
// a mono eyebrow (the wire voice) over one plain, specific line that says what's
// true and what to do next, instead of a vague "Nothing here". The caught-up
// state (an unread-only view that came back empty) is the reward for the app's
// purpose. The not-started state (spec 2026-10-19 §5) is the reader's NORMAL
// lane-entry surface: a lane entry lands on the placeholder, not on its first
// article, and this element — the lane's label over its unread backlog, armed
// for Next — is what the reader shows there. Returns the element so BOTH
// surfaces mount the same voice: the list (home) drops it into the feed, and
// the reader (app.ts) shows it in place of the bare "(no matching articles)"
// placeholder — keyed off the same nav state, so the two can't drift. The list
// never shows the not-started variant: a lane with a landing has rows.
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
   let backlog: number | null

   if (nav.isSearchFilter()) {
      const q = nav.searchQuery()
      // A scoped query (RDR8) names its lane: "no match" means something quite
      // different when the search only ever looked inside one feed or tag, and
      // the pinned bar shows the words but never the scope.
      const scope = nav.searchScope()
      // A query that never ran, or ran out of time, says why in the bar's words
      // (search.ts UNRUN_NOTES): "No titles match" would be false for all three.
      const unrun = q ? UNRUN_NOTES[nav.searchNote()] : undefined
      if (unrun !== undefined) {
         eyebrow("Search")
         msg.textContent = `${unrun}.`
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
   } else if ((backlog = nav.startBacklog()) !== null) {
      // Not started (spec 2026-10-19 §5): the lane's view has a landing, so the
      // reader is resting on the placeholder a lane entry lands on, with Next
      // armed. The count is the Next pill's — the unread backlog, 0 with Show
      // read on and nothing unread. Checked right after search (a search lane
      // never reads this) and BEFORE ★ Saved and the caught-up reward: a
      // non-empty Saved lane entered from the reader has a landing and must
      // not read "Nothing saved", and a lane with a landing is never caught
      // up. No checkmark, no srr-caughtup: this is a start, not a reward.
      const key = nav.getCurrentFilterKey()
      eyebrow(key ? nav.filterLabel(key) : "All")
      // ★ Saved's pill counts the remaining saves, read or not (spec §5.2: the
      // resident set), so its line says "saved", never a false "unread".
      const noun = nav.isSavedFilter() ? "saved" : "unread"
      msg.textContent =
         backlog === 0 ? "Nothing unread. Tap Next for the newest." : `${backlog} ${noun}. Tap Next to start reading.`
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

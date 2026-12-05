// row-parts.ts — the row parts the lane sheet (picker.ts) and Settings › Feeds
// (settings/feed-list.ts) build their rows from (D206: the
// Feeds list is the lane sheet's old Manage face, so both draw the same rows):
// the link a row is, its title span, the find box's folded haystack and its
// match, the source chip, and a feed row's health grade with its non-color
// cue. No state of its own; it writes no model atom.

import type { Feed } from "./data"
import { el, stampSrc } from "./fmt"
import { feedGrade, type Grade } from "./manage/feed-health"
import { fold } from "./search"

// The haystack a row is matched against, folded ONCE at build time and parked
// on the node (search.ts's fold, the article index's own normalizer). Not the
// row's textContent: the lane sheet's carries an "×12" unread badge, which
// would make a numeric query match arbitrary rows.
export function stampMatch(e: HTMLElement, ...parts: string[]): void {
   e.dataset.match = fold(parts.join(" "))
}

// Does a row's haystack hold `q` (already folded)?
export function rowMatches(e: HTMLElement, q: string): boolean {
   return (e.dataset.match ?? "").includes(q)
}

// The row's label. It rides in its own span so a flex row (feed / tag header /
// watch rule — every row is one) ellipsizes it while chips, counts and the
// host keep their size.
export function rowTitle(text: string): HTMLSpanElement {
   const title = el("span", "srr-row-title")
   title.textContent = text
   return title
}

// A row: a link carrying its value (data-value) and its title. `match` is the
// find box's haystack, defaulting to the visible text. A feed passes its tag
// (and its host) as further terms, and they have to arrive HERE rather than be
// stamped over afterwards: a second stampMatch call re-folds the row (NFD + a
// per-rune walk) for every feed on every render, and silently made this one
// dead.
export function link(value: string, text: string, className: string, ...match: string[]): HTMLAnchorElement {
   const a = document.createElement("a")
   a.href = "#"
   a.dataset.value = value
   stampMatch(a, ...(match.length ? match : [text]))
   a.appendChild(rowTitle(text))
   a.className = className
   return a
}

// The stale-by-age sentence for a feed graded without a ferr (feedGrade is
// manage/feed-health.ts's, shared with the feed editor's Status chip): a
// non-color text cue, so the health state reaches screen-reader and hover
// users.
export function staleNote(grade: Grade): string {
   return grade === "crit" ? "feed may be unavailable" : "feed may be stale"
}

// The feed's source-colour chip, hidden from assistive tech (the title names
// the feed).
export function srcChip(feedId: number): HTMLSpanElement {
   const s = el("span", "srr-src-chip")
   stampSrc(s, feedId)
   s.setAttribute("aria-hidden", "true")
   return s
}

// A graded feed row's health: a label tint (data-grade → CSS colours the
// title; no leading dot, so the label's left edge is unchanged), and the fetch
// error, else the stale-by-age sentence, on the tooltip and the accessible
// name — the non-color cue, so the state reaches screen-reader and hover
// users, not just sighted ones. Never a line of its own: the feed editor has
// the full Health section.
export function markGrade(a: HTMLElement, ch: Feed): void {
   const grade = feedGrade(ch)
   if (grade === "") return
   const ferr = ch.ferr ?? ""
   const note = ferr || staleNote(grade)
   a.title = note
   a.setAttribute("aria-label", `${ch.title} — ${ferr ? `feed error: ${ferr}` : note}`)
   a.dataset.grade = grade
}

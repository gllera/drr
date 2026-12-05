// settings/feed-list.ts — the Feeds section's list (D206): the
// lane sheet's Manage face rows, moved here (picker.ts's renderManageList,
// manageRow, manageCaption, hostOf and the Manage half of applyQuery, with the
// row helpers they share: link, rowTitle, stampMatch, markGrade, staleNote,
// srcChip). Every feed exactly once under plain tag captions, the untagged ones
// last under an inert "Untagged" caption (only when there is a tag to tell
// them from), every feed whatever "Show read" says: the never-fetched and the
// fully-read feeds are exactly the ones one comes here to look at. A row is
// the source chip, the title and the URL's host; an unhealthy feed's title
// wears its grade tint, and its sentence rides the tooltip and the accessible
// name. No counts, no scope chips, no WATCH.
//
// A tag caption is a link (data-value = the tag) and a feed row one too
// (data-value = its id), as on the Manage face: the section tells them apart
// by class (.srr-manage-caption, .srr-manage-row). A tag's caption and rows
// ride in a .srr-tag-group, so "Find a feed…" treats them as the Manage face
// did: a caption that matches shows its whole tag, a row that matches keeps
// its caption. Everything is read from the resident state (data.db), as the
// Manage face read it.

import * as data from "../data"
import { el, stampSrc } from "../fmt"
import { feedGrade, type Grade } from "../manage/feed-health"
import { fold } from "../search"

type Feed = data.Feed

// The haystack a row is matched against, folded once at build time and parked
// on the node (search.ts's fold, the article index's own normalizer).
function stampMatch(e: HTMLElement, ...parts: string[]): void {
   e.dataset.match = fold(parts.join(" "))
}

function rowMatches(e: HTMLElement, q: string): boolean {
   return (e.dataset.match ?? "").includes(q)
}

// The row's label, in its own span so the flex row ellipsizes it while the
// chip and the host keep their size.
function rowTitle(text: string): HTMLSpanElement {
   const title = el("span", "srr-row-title")
   title.textContent = text
   return title
}

// `match` is the find box's haystack, defaulting to the visible text.
function link(value: string, text: string, className: string, ...match: string[]): HTMLAnchorElement {
   const a = document.createElement("a")
   a.href = "#"
   a.dataset.value = value
   stampMatch(a, ...(match.length ? match : [text]))
   a.appendChild(rowTitle(text))
   a.className = className
   return a
}

// The stale-by-age sentence for a feed graded without a ferr: the non-color
// cue, on the tooltip and the accessible name.
function staleNote(grade: Grade): string {
   return grade === "crit" ? "feed may be unavailable" : "feed may be stale"
}

function srcChip(feedId: number): HTMLSpanElement {
   const s = el("span", "srr-src-chip")
   stampSrc(s, feedId)
   s.setAttribute("aria-hidden", "true")
   return s
}

// A graded row's health: data-grade tints the title (CSS), and the fetch
// error, else the stale-by-age sentence, rides the tooltip and the accessible
// name. Never a line of its own: the feed's editor has the Health section.
function markGrade(a: HTMLElement, ch: Feed): void {
   const grade = feedGrade(ch)
   if (grade === "") return
   const ferr = ch.ferr ?? ""
   const note = ferr || staleNote(grade)
   a.title = note
   a.setAttribute("aria-label", `${ch.title} — ${ferr ? `feed error: ${ferr}` : note}`)
   a.dataset.grade = grade
}

// The URL's host — what tells two feeds with the same title apart; the raw
// URL when it does not parse (or names no host at all).
function hostOf(url: string): string {
   try {
      return new URL(url).host || url
   } catch {
      return url
   }
}

// A feed row: the source chip, the title and the host beside it, findable by
// its title, host and tag.
function feedRow(ch: Feed, underTag: boolean): HTMLAnchorElement {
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

// A caption: a tag's (a link, so a tap opens the tag's rollup) or the inert
// "Untagged" one. Plain: no collapse toggle, no badge.
function caption(tag: string | null): HTMLElement {
   if (tag !== null) return link(tag, tag, "srr-tag-header srr-manage-caption")
   const cap = el("div", "srr-tag-header srr-manage-caption")
   cap.appendChild(rowTitle("Untagged"))
   stampMatch(cap, "Untagged")
   return cap
}

// The rows, from the resident state. A caption stands for the rows under it:
// a tag the grouping lists with no member renders nothing.
export function feedRows(): DocumentFragment {
   const { tagged, sortedTags, untagged } = data.groupFeedsByTag(true)
   const frag = document.createDocumentFragment()
   const tags = sortedTags.filter((tag) => (tagged.get(tag)?.length ?? 0) > 0)
   for (const tag of tags) {
      const group = el("div", "srr-tag-group srr-manage-group")
      group.appendChild(caption(tag))
      for (const ch of tagged.get(tag)!) group.appendChild(feedRow(ch, true))
      frag.appendChild(group)
   }
   if (tags.length > 0 && untagged.length > 0) frag.appendChild(caption(null))
   for (const ch of untagged) frag.appendChild(feedRow(ch, false))
   return frag
}

// findRows narrows the rows in `box` to `query` — a class toggle
// (.srr-qhidden) over nodes already drawn — and answers how many rows show.
// A tag group shows whole when its caption matches, else on its matching rows
// alone; the inert "Untagged" caption stands while any untagged row shows.
export function findRows(box: HTMLElement, query: string): number {
   const q = fold(query.trim())
   const on = q !== ""
   const show = (e: Element, vis: boolean): boolean => {
      e.classList.toggle("srr-qhidden", !vis)
      return vis
   }
   let hits = 0
   for (const group of box.querySelectorAll<HTMLElement>(":scope > .srr-tag-group")) {
      const header = group.querySelector<HTMLElement>(":scope > .srr-tag-header")
      const whole = !on || (header !== null && rowMatches(header, q))
      let shown = 0
      for (const row of group.querySelectorAll<HTMLElement>(":scope > .srr-tag-item"))
         if (show(row, whole || rowMatches(row, q))) shown++
      if (show(group, whole || shown > 0)) hits += Math.max(shown, 1)
   }
   let untagged = 0
   for (const row of box.querySelectorAll<HTMLElement>(":scope > a[data-value]"))
      if (show(row, !on || rowMatches(row, q))) untagged++
   for (const cap of box.querySelectorAll<HTMLElement>(":scope > .srr-manage-caption:not([data-value])"))
      show(cap, !on || untagged > 0)
   return hits + untagged
}

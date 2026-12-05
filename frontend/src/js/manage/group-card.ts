// manage/group-card.ts — a feed group's rollup (D82), the body the store and
// tag cards had: Settings › Store & data draws the store's (every feed), and
// Settings › Feeds a tag's (its member feeds), D206. Read-only:
// the group's stored fields in grouped definition grids —
// manage/feed-health.ts's primitives, the same grids the feed editor's Health
// and Content sections use — every value read from the resident state when
// it is drawn. Nothing here writes a model atom.

import * as data from "../data"
import { el, formatBytes } from "../fmt"
import * as nav from "../nav"
import { noSourcesAnywhere, sortingSummary } from "./categories"
import { addRow, feedGrade, fmtTime, infoSection } from "./feed-health"
import { pulseMessage, storePulse, type Pulse } from "./health"
import { loadOverview, overview } from "./overview"

type Feed = data.Feed

// A feed-group rollup — the store ([ALL]) and a tag share the shape:
// inventory, storage footprint, and a health census of every member's grade.
// storeWide adds the rows only the whole store can answer (Tags, Saved), and
// `unread` is the group's badge number (nav.allUnread or nav.tagUnread).
// Freshness and the search-index state stay out (the settings menu's status
// footer owns both), and pack internals (generation, latest-pack names) never
// show.
export function buildGroupInfo(feeds: Feed[], storeWide: boolean, unread: number): DocumentFragment {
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
      void addSortingRow(store.dl)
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

   return frag
}

// The store rollup's Sorting line (design §4): the snapshot's sorter health,
// read when the rollup is drawn. The rollup itself paints from the resident
// state, so the row joins once the overview is in hand (at once when it
// already is); a failed read leaves the rollup without the row.
export async function addSortingRow(dl: HTMLDListElement): Promise<void> {
   const snap = overview() ?? (await loadOverview().catch(() => null))
   if (snap?.sorting) addRow(dl, "Sorting", sortingSummary(snap.sorting, noSourcesAnywhere(snap)))
}

// The store pulse as a health chip (the feed editor's grade vocabulary over the
// store's clock): ok → untinted, amber → warn, red → crit.
function pulseChip(p: Pulse): HTMLSpanElement {
   const s = el("span", "srr-info-health")
   const grade = p === "red" ? "crit" : p === "amber" ? "warn" : ""
   if (grade) s.dataset.grade = grade
   s.append(document.createTextNode(p === "red" ? "Overdue" : p === "amber" ? "Stale" : "Fresh"))
   return s
}

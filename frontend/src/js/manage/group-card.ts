// manage/group-card.ts — the Manage face's two rollup cards (D82): the store
// card ("All feeds", from the strip's title) and a tag's card (from its
// caption). Read-only: the group's stored fields in grouped definition grids —
// manage/feed-health.ts's primitives, the same grids the feed card's Health
// and Content sections use — every value read from the resident state when
// the card opens. The store card alone acts: "Fetch all" through the one
// runner (manage/fetch.ts), "Maintenance…" and "Configuration…" (the whole
// configuration as one YAML document, manage/config.ts, D204). The
// feed card is the editor (manage/feed-editor.ts), not a card here.
//
// A card is one of the reader's dialogs on dialog.ts's mechanism (D127;
// picker.ts, which opens it, held it on the reader's overlay before): a
// titled card with a ✕ on the light-dismissable shell, built per open and
// removed on close, above the lane sheet like the feed card. Nothing here
// writes a model atom.

import * as data from "../data"
import { closeDialog } from "../dialog"
import { openCard } from "../dropdown"
import { el, formatBytes } from "../fmt"
import * as nav from "../nav"
import { errText } from "./api"
import { noSourcesAnywhere, sortingSummary } from "./categories"
import { showConfigDialog } from "./config"
import { addRow, feedGrade, fmtTime, infoSection } from "./feed-health"
import { fetchAll } from "./fetch"
import { pulseMessage, storePulse, type Pulse } from "./health"
import { showMaintenanceDialog } from "./maintenance"
import { loadOverview, overview } from "./overview"
import type { FeedProgress } from "./types"

type Feed = data.Feed

// The one in-flight card fetch — the store card's "Fetch all"; the card's
// close aborts it (openCard).
let fetching: AbortController | null = null

// A feed-group rollup card body — the store ([ALL]) and a tag share the shape:
// inventory, storage footprint, and a health census of every member's grade.
// storeWide adds the rows only the whole store can answer (Tags, Saved), and
// `unread` is the group's badge number (nav.allUnread or nav.tagUnread).
// Freshness and the search-index state stay out (the settings menu's status
// footer owns both), and pack internals (generation, latest-pack names) never
// show. Exported for the Settings page's sections (D206).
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

   // The store card alone acts (design §4.1): "Fetch all", "Maintenance…" and
   // "Configuration…"; the tag card has no actions row.
   if (storeWide) frag.appendChild(storeActions())

   return frag
}

// The store card's Sorting line (design §4): the snapshot's sorter health,
// read when the card opens. The card itself paints from the resident state, so
// the row joins once the overview is in hand (at once when it already is); a
// failed read leaves the card without the row.
export async function addSortingRow(dl: HTMLDListElement): Promise<void> {
   const snap = overview() ?? (await loadOverview().catch(() => null))
   if (snap?.sorting) addRow(dl, "Sorting", sortingSummary(snap.sorting, noSourcesAnywhere(snap)))
}

// The store pulse as a health chip (the feed card's grade vocabulary over the
// store's clock): ok → untinted, amber → warn, red → crit.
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
// progress readout above the row, then "Maintenance…" and "Configuration…",
// each of which closes the card and opens its dialog: dialogs stack, but the
// card's numbers are a snapshot that Maintenance's fetches, checks and imports,
// or a configuration edit's deletions, would leave stale beneath it.
// While a cycle runs the button reads "Cancel" and stops watching it; the
// card's close does too, like the feed card's "Fetch now".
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
      const card = maint.closest("dialog")
      if (card) closeDialog(card)
      void showMaintenanceDialog()
   })
   const config = el("button", "srr-dialog-btn srr-info-config")
   config.type = "button"
   config.textContent = "Configuration…"
   config.addEventListener("click", () => {
      const card = config.closest("dialog")
      if (card) closeDialog(card)
      void showConfigDialog()
   })
   row.append(btn, maint, config)
   return row
}

// One "Fetch all" cycle painted into the store card: the readout counts the
// frames as they stream ("Fetching… N feeds, K new"), then the result
// ("Fetched N feeds, K new, F failed"). The cycle runs under the server's
// fetch loop, not the request (D104): Cancel only stops watching, and the
// readout says the cycle runs on to its end. A rejection — the lock's 409, a
// cycle already running — goes in an error box. After the card closed
// (fetching moved on) nothing here touches the DOM.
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
      line.textContent =
         r.error === "cancelled"
            ? `Stopped watching after ${counts}: the cycle runs on to its end on the server`
            : `Fetched ${counts}`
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

// The store card, from the Manage face's title: the rollup over every feed.
export function openStoreCard(): HTMLDialogElement {
   const feeds = Object.values(data.db.feeds)
   return openInfoCard("All feeds", buildGroupInfo(feeds, true, nav.allUnread()))
}

// A tag caption's card: the store rollup scoped to the tag's member feeds. The
// members come from the same grouping the Manage face rendered (every feed,
// empty ones included), so the card always describes exactly the feeds listed
// under the caption it was opened from. No card for a tag with no member.
export function openTagCard(tag: string): HTMLDialogElement | null {
   const group = data.groupFeedsByTag(true).tagged.get(tag)
   if (!group?.length) return null
   return openInfoCard(tag, buildGroupInfo(group, false, nav.tagUnread(tag)))
}

// The card on the reader cards' shell (dropdown.ts openCard): its title and ✕
// in the head, the body under them, focus on the ✕. However it closes (✕,
// Escape, a press outside the card, Maintenance…) it takes a "Fetch all"
// stream with it; the cycle itself runs on to its end on the server (D104).
function openInfoCard(title: string, body: Node): HTMLDialogElement {
   return openCard("info", title, () => body, {
      closeX: true,
      onClose: () => {
         fetching?.abort()
         fetching = null
      },
   })
}

// manage/feed-health.ts — a feed's health and content readouts, as the feed
// card shows them (admin-integration design §4.1, D82): the grade a feed's
// vitals earn (feedGrade, which the picker's row tint and the tag cards'
// census share), the status line — the graded word as a button that opens a
// detail panel of timestamps, the age of the last fetch, "Fetch now" — whose
// rows the fetch stream rewrites live, and the Content line (footprint,
// articles, the past week's, unread) in one muted sentence. The info-grid primitives
// (infoSection, addRow, healthChip, fmtTime) are exported too: the store and
// tag cards in picker.ts build the titled grids the feed card no longer has.
//
// Everything here reads the resident /api/state's feed (data.Feed): the
// vitals the reader already holds. Nothing writes a model atom — a fetch that
// opened its stream ends in refresh.requestRefresh(), the one legal way the
// reader learns what the stream changed (design §3.2).

import { apiStream, ApiError } from "../api"
import * as data from "../data"
import { ageSince, el, formatBytes, formatDate, timeAgoProse } from "../fmt"
import { FAIL_STREAK_CRIT, STALE_AFTER_SEC, STALE_CRIT_SEC } from "../format.gen"
import * as nav from "../nav"
import * as refresh from "../refresh"
import { readSSE } from "../sse"
import type { FeedProgress, FetchDone } from "./types"

export type Feed = data.Feed
export type Grade = "" | "warn" | "crit"

// Feed-health grade for a row's health tint and the card's Status chip: ""
// healthy, "warn" amber, "crit" red. Degrades gracefully when the vitals are
// absent. The thresholds are drr_feed_health's, which gen-ts emits from
// mcp_health.go (D115), and the warn one is also fmt's isStale's — one
// definition of "3 days without a successful fetch", so retuning it moves the
// MCP tool's grade, the status footer's flag and the per-feed tint together.
// The CONSTANT rather than isStale() itself: the subjects differ (the store's
// fetched_at there, a feed's last_ok here), and sharing the predicate would
// make one spy govern both in the tests.
export function feedGrade(ch: Feed): Grade {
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

// ── The info grid ────────────────────────────────────────────────────────────

export function infoSection(title: string): { sec: HTMLElement; dl: HTMLDListElement } {
   const sec = el("section", "srr-info-sec")
   const h = el("h3", "srr-info-sec-title")
   h.textContent = title
   const dl = el("dl", "srr-info-grid")
   sec.append(h, dl)
   return { sec, dl }
}

// Appends a label / value pair and returns the value cell, so a caller that
// rewrites the row later (the Health section's fetch) keeps a reference to
// the node rather than finding it again by label.
export function addRow(dl: HTMLDListElement, label: string, value: string | Node): HTMLElement {
   const dt = document.createElement("dt")
   dt.textContent = label
   const dd = document.createElement("dd")
   if (typeof value === "string") dd.textContent = value
   else dd.appendChild(value)
   dl.append(dt, dd)
   return dd
}

// Removes a row addRow built: the value cell and the label before it.
export function removeRow(dd: HTMLElement): void {
   dd.previousElementSibling?.remove()
   dd.remove()
}

// A colored dot + word for a feed/tag health grade, in feedGrade's scale.
export function healthChip(grade: Grade): HTMLSpanElement {
   const s = el("span", "srr-info-health")
   if (grade) s.dataset.grade = grade
   s.append(document.createTextNode(grade === "crit" ? "Error" : grade === "warn" ? "Stale" : "Healthy"))
   return s
}

// Absolute date + relative age for a unix timestamp; `fallback` when it's 0.
export function fmtTime(t: number, fallback: string): string {
   return t > 0 ? `${formatDate(t)} (${timeAgoProse(t)})` : fallback
}

// ── The Content line ─────────────────────────────────────────────────────────

// The feed's store footprint, articles, the past week's articles and unread,
// one muted line (D169): the size is cb, the uncompressed text of the
// articles it stores now (an expiry subtracts it, spec §3.4), plus ab, its
// live self-hosted assets, with the split in the line's title when there are
// any. `total` is the live count the server keeps (D36): expired articles are
// gone. `pastWeek` is the overview's past_week, how many it stored in the past
// seven days; without one the part is left out. Retention is NOT here: it is
// the editor's own "Expire after" field.
export function buildFeedContent(ch: Feed, pastWeek?: number): HTMLElement {
   const text = ch.cb ?? 0
   const media = ch.ab ?? 0
   const parts = [`~${formatBytes(text + media)}`, `${ch.total.toLocaleString()} article${ch.total === 1 ? "" : "s"}`]
   if (pastWeek !== undefined) parts.push(`~${pastWeek.toLocaleString()} a week`)
   parts.push(`${nav.feedUnread(ch.id).toLocaleString()} unread`)
   const line = el("p", "srr-info-content")
   line.textContent = parts.join(" · ")
   if (media > 0) line.title = `${formatBytes(text)} text · ${formatBytes(media)} assets`
   return line
}

// ── The status line and "Fetch now" ──────────────────────────────────────────

// The status section as "Fetch now" rewrites it: the status button (the
// graded word, the "×N" streak beside it, the timestamps in its title), the
// age span, the detail panel and the value cells of the rows the stream moves
// inside it, the optional "Failed attempts" row, the error box and the "N new
// articles" line (both created on demand), and the failure count the section
// currently shows.
export interface HealthRows {
   sec: HTMLElement
   notes: HTMLElement
   dl: HTMLDListElement
   status: HTMLButtonElement
   age: HTMLElement
   detail: HTMLElement
   lastFetched: HTMLElement
   lastNew: HTMLElement
   latest: HTMLElement
   failed: HTMLElement | null
   streak: number
   error: HTMLElement | null
   fresh: HTMLElement | null
}

const DETAIL_ID = "f_health_detail"

// The status button's face: the grade's word and dot (healthChip's vocabulary
// over the same class), then the streak as "×N" when there is one. Its title
// repeats the detail panel's three timestamps, one per line, for a hover.
function setStatus(rows: HealthRows, grade: Grade, streak: number): void {
   const btn = rows.status
   if (grade) btn.dataset.grade = grade
   else delete btn.dataset.grade
   const kids: Node[] = [document.createTextNode(grade === "crit" ? "Error" : grade === "warn" ? "Stale" : "Healthy")]
   if (streak > 0) {
      const s = el("span", "srr-status-streak")
      s.textContent = `×${streak}`
      kids.push(s)
   }
   btn.replaceChildren(...kids)
   btn.title = [
      `Last fetched: ${rows.lastFetched.textContent ?? ""}`,
      `Last new article: ${rows.lastNew.textContent ?? ""}`,
      `Latest published: ${rows.latest.textContent ?? ""}`,
   ].join("\n")
}

// The age span: how long ago the last successful fetch was, or that there
// was none.
function setAge(rows: HealthRows, lastOK: number): void {
   rows.age.textContent = lastOK > 0 ? `fetched ${timeAgoProse(lastOK)}` : "never fetched"
}

// The error box is the section's last child: after the "N new" line when one
// stands, else after the detail panel (the status line, "Fetch now" included,
// comes first and stays put).
export function setInfoError(rows: HealthRows, text: string): void {
   if (!rows.error) {
      rows.error = el("p", "srr-info-error")
      rows.notes.append(rows.error)
   }
   rows.error.textContent = text
}

// The section's own frame of the stream. A success is a fetch: the status
// goes healthy, the age to now, "Last fetched" to now, and with new articles
// "Last new article" to now plus the "N new articles" line; the server has
// cleared the feed's error and its streak, so the section does too. A failure
// is not a fetch: the status goes to Error with the streak bumped, and the
// error box carries the message. Only this DOM moves — state.feeds is the
// refresh's to rewrite (design §3.2).
export function applyFeedResult(rows: HealthRows, p: FeedProgress): void {
   if (p.error) {
      rows.streak += 1
      if (rows.failed) rows.failed.textContent = String(rows.streak)
      else rows.failed = addRow(rows.dl, "Failed attempts", String(rows.streak))
      setStatus(rows, "crit", rows.streak)
      setInfoError(rows, p.error)
      return
   }
   const now = Math.floor(Date.now() / 1000)
   rows.lastFetched.textContent = fmtTime(now, "Never")
   setAge(rows, now)
   if (p.new > 0) {
      rows.lastNew.textContent = fmtTime(now, "—")
      setFresh(rows, p.new === 1 ? "1 new article" : `${p.new} new articles`)
   }
   if (rows.failed) {
      removeRow(rows.failed)
      rows.failed = null
   }
   rows.streak = 0
   setStatus(rows, "", 0)
   rows.error?.remove()
   rows.error = null
}

// The "N new articles" line, first of the notes: created on first use, then
// rewritten. A skipped feed's line takes the same slot (fetchNow).
function setFresh(rows: HealthRows, text: string): void {
   if (!rows.fresh) {
      rows.fresh = el("p", "srr-info-new")
      rows.notes.prepend(rows.fresh)
   }
   rows.fresh.textContent = text
}

// What a `done` frame naming this feed in skipped says: the server did not
// fetch it, so the rows stay as they are (D140, spec §5.5).
const NOT_FETCHED_AI =
   "Not fetched: this feed uses #ai and the server's AI transforms are off (no ai-key-file, or a configuration error)."

// A built status section: the element, its live rows, and `abort`, which the
// host dialog calls on close so a stream in flight dies with the card
// (design §3.2) and nothing here touches a DOM that is no longer shown.
export interface FeedHealth {
   sec: HTMLElement
   notes: HTMLElement
   fetchBtn: HTMLButtonElement
   rows: HealthRows
   abort: () => void
}

// buildFeedHealth builds the status section for a feed as the resident state
// lists it. One line: the status button (feedGrade's word, the streak as
// "×N"), the age of the last fetch, and the actions row with "Fetch now"
// (`.srr-info-actions > .srr-info-fetch`, pushed to the far end), which
// streams POST /api/fetch?id= into the rows. Under it, hidden until the
// button is tapped, the detail panel: Last fetched, Last new article, Latest
// published, Failed attempts (when the streak is nonzero). Then the error box
// (when the feed carries an error). The panel toggles on the button, which
// says so (aria-expanded, aria-controls), and closes on a pointerdown
// anywhere else in the owning dialog — not the native popover (jsdom lacks
// it, and anchoring it is more work than the one listener); Escape is the
// dialog's (kit.ts), not the panel's.
export function buildFeedHealth(ch: Feed): FeedHealth {
   const sec = el("div", "srr-feed-status")
   const notes = el("div", "srr-status-notes")
   const line = el("div", "srr-status-line")
   const status = el("button", "srr-info-health")
   status.type = "button"
   status.setAttribute("aria-expanded", "false")
   status.setAttribute("aria-controls", DETAIL_ID)
   const age = el("span", "srr-status-age")
   const detail = el("div", "srr-status-detail")
   detail.id = DETAIL_ID
   detail.hidden = true
   const dl = el("dl", "srr-info-grid")
   detail.appendChild(dl)

   const streak = ch.fail_streak ?? 0
   const rows: HealthRows = {
      sec,
      notes,
      dl,
      status,
      age,
      detail,
      lastFetched: addRow(dl, "Last fetched", fmtTime(ch.last_ok ?? 0, "Never")),
      lastNew: addRow(dl, "Last new article", fmtTime(ch.last_new ?? 0, "—")),
      latest: addRow(dl, "Latest published", fmtTime(ch.wm ?? 0, "—")),
      failed: null,
      streak,
      error: null,
      fresh: null,
   }
   if (streak > 0) rows.failed = addRow(dl, "Failed attempts", String(streak))
   setStatus(rows, feedGrade(ch), streak)
   setAge(rows, ch.last_ok ?? 0)

   // The detail panel: open on the button, closed by a pointerdown outside
   // the panel and the button. The outside listener lives on the owning
   // dialog (the document when the section stands alone) only while the
   // panel is open.
   let outside: EventTarget | null = null
   const onOutside = (e: Event) => {
      const t = e.target
      if (t instanceof Node && (detail.contains(t) || status.contains(t))) return
      closeDetail()
   }
   const closeDetail = () => {
      if (detail.hidden) return
      detail.hidden = true
      status.setAttribute("aria-expanded", "false")
      outside?.removeEventListener("pointerdown", onOutside)
      outside = null
   }
   const openDetail = () => {
      detail.hidden = false
      status.setAttribute("aria-expanded", "true")
      outside = sec.closest("dialog") ?? document
      outside.addEventListener("pointerdown", onOutside)
   }
   status.addEventListener("click", () => (detail.hidden ? openDetail() : closeDetail()))

   let fetching: AbortController | null = null
   const btn = el("button", "btn srr-info-fetch")
   btn.type = "button"
   btn.textContent = "Fetch now"
   btn.addEventListener("click", () => {
      fetching?.abort()
      fetching = new AbortController()
      void fetchNow(ch, rows, btn, fetching)
   })
   line.append(status, age)
   sec.append(line, detail)
   const ferr = ch.ferr ?? ""
   if (ferr) setInfoError(rows, ferr)

   return {
      sec,
      notes,
      fetchBtn: btn,
      rows,
      abort: () => {
         fetching?.abort()
         fetching = null
         closeDetail()
      },
   }
}

// POST /api/fetch?id=<id> and follow its stream into the Health rows. A
// failure before the stream (a 409 while the loop holds the lock, the API
// gone) is the reader's ApiError: its message goes in the error box, except
// the "session" kind, whose prompt is the model's (api.ts set it). A `done`
// that names the feed in skipped (it uses #ai and the server's AI transforms
// are off, D140) is no fetch: one plain line says so. Every
// stream that opened ends in one refresh request — the truth the rows
// anticipate — whether it closed with `done`, `error` or nothing. After an
// abort (the host dialog closed) nothing here touches the section.
export async function fetchNow(
   ch: Feed,
   rows: HealthRows,
   btn: HTMLButtonElement,
   ctl: AbortController,
): Promise<void> {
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
         } else if (ev.event === "done") {
            const d = ev.data as Partial<FetchDone> | null
            if (d !== null && Array.isArray(d?.skipped) && d.skipped.includes(ch.id)) setFresh(rows, NOT_FETCHED_AI)
         }
      })
   } catch (e) {
      if (ctl.signal.aborted) return
      if (e instanceof ApiError && e.kind === "session") return
      setInfoError(rows, e instanceof Error ? e.message : String(e))
   } finally {
      if (!ctl.signal.aborted) {
         if (opened) refresh.requestRefresh()
         btn.disabled = false
         btn.textContent = "Fetch now"
      }
   }
}

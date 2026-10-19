// manage/feed-health.ts — a feed's health and content readouts, as the feed
// card shows them (admin-integration design §4.1, D82): the grade a feed's
// vitals earn (feedGrade, which the picker's row tint and the tag cards'
// census share), the Health section whose rows "Fetch now" rewrites live from
// the fetch stream, and the Content section (articles, unread, footprint).
// The info-grid primitives (infoSection, addRow, healthChip, fmtTime) are
// exported too: the store and tag cards in picker.ts build the same grids.
//
// Everything here reads the resident /api/state's feed (data.Feed): the
// vitals the reader already holds. Nothing writes a model atom — a fetch that
// opened its stream ends in refresh.requestRefresh(), the one legal way the
// reader learns what the stream changed (design §3.2).

import { apiStream, ApiError } from "../api"
import * as data from "../data"
import { ageSince, el, formatBytes, formatDate, STALE_AFTER_SEC, timeAgoProse } from "../fmt"
import * as nav from "../nav"
import * as refresh from "../refresh"
import { readSSE } from "../sse"
import type { FeedProgress } from "./types"

export type Feed = data.Feed
export type Grade = "" | "warn" | "crit"

// Feed-health grade for a row's health tint and the card's Status chip: ""
// healthy, "warn" amber, "crit" red. Degrades gracefully when the vitals are
// absent. The warn threshold IS fmt's — one definition of "3 days without a
// successful fetch", so retuning it moves the status footer's flag and the
// per-feed tint together. The CONSTANT rather than isStale() itself: the
// subjects differ (the store's fetched_at there, a feed's last_ok here), and
// sharing the predicate would make one spy govern both in the tests.
const STALE_CRIT_SEC = 14 * 86400
const FAIL_STREAK_CRIT = 3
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

// ── The Content section ──────────────────────────────────────────────────────

// Articles, unread, and the feed's store footprint in plain units: cb = the
// uncompressed text of the articles it stores now (an expiry subtracts it,
// spec §3.4), ab = its live self-hosted assets, shown only when there are any.
// `total` is the live count the server keeps (D36): expired articles are gone.
// Retention is NOT a row here: it is the editor's own "Expire after" field.
export function buildFeedContent(ch: Feed): HTMLElement {
   const content = infoSection("Content")
   addRow(content.dl, "Articles", String(ch.total))
   addRow(content.dl, "Unread", String(nav.feedUnread(ch.id)))
   addRow(content.dl, "Stored content", formatBytes(ch.cb ?? 0))
   const media = ch.ab ?? 0
   if (media > 0) addRow(content.dl, "Stored assets", formatBytes(media))
   return content.sec
}

// ── The Health section and "Fetch now" ───────────────────────────────────────

// The Health section as "Fetch now" rewrites it: the value cells of the rows
// the stream moves, the optional "Failed attempts" row, the error box and the
// "N new articles" line (both created on demand), and the failure count the
// section currently shows.
export interface HealthRows {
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

// The error box sits under the grid (after the "N new" line when one stands),
// never after the actions row the section ends with: the button stays last.
export function setInfoError(rows: HealthRows, text: string): void {
   if (!rows.error) {
      rows.error = el("p", "srr-info-error")
      ;(rows.fresh ?? rows.dl).after(rows.error)
   }
   rows.error.textContent = text
}

// The section's own frame of the stream. A success is a fetch: Status goes
// healthy, "Last fetched" to now, and with new articles "Last new article" to
// now plus the "N new articles" line; the server has cleared the feed's error
// and its streak, so the section does too. A failure is not a fetch: Status
// goes to Error, the streak bumps and the error box carries the message. Only
// this DOM moves — state.feeds is the refresh's to rewrite (design §3.2).
export function applyFeedResult(rows: HealthRows, p: FeedProgress): void {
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

// A built Health section: the element, its live rows, and `abort`, which the
// host dialog calls on close so a stream in flight dies with the card
// (design §3.2) and nothing here touches a DOM that is no longer shown.
export interface FeedHealth {
   sec: HTMLElement
   rows: HealthRows
   abort: () => void
}

// buildFeedHealth builds the Health section for a feed as the resident state
// lists it: Status (healthChip of feedGrade), Last fetched, Last new article,
// Latest published, Failed attempts (when the streak is nonzero), the error
// box (when the feed carries an error), and the actions row with "Fetch now"
// (`.srr-info-actions > .srr-info-fetch`), which streams POST /api/fetch?id=
// into the rows above it.
export function buildFeedHealth(ch: Feed): FeedHealth {
   const health = infoSection("Health")
   const streak = ch.fail_streak ?? 0
   const rows: HealthRows = {
      sec: health.sec,
      dl: health.dl,
      status: addRow(health.dl, "Status", healthChip(feedGrade(ch))),
      lastFetched: addRow(health.dl, "Last fetched", fmtTime(ch.last_ok ?? 0, "Never")),
      lastNew: addRow(health.dl, "Last new article", fmtTime(ch.last_new ?? 0, "—")),
      failed: null,
      streak,
      error: null,
      fresh: null,
   }
   addRow(health.dl, "Latest published", fmtTime(ch.wm ?? 0, "—"))
   if (streak > 0) rows.failed = addRow(health.dl, "Failed attempts", String(streak))
   const ferr = ch.ferr ?? ""
   if (ferr) setInfoError(rows, ferr)

   let fetching: AbortController | null = null
   const row = el("div", "srr-info-actions")
   const btn = el("button", "srr-dialog-btn srr-dialog-primary srr-info-fetch")
   btn.type = "button"
   btn.textContent = "Fetch now"
   btn.addEventListener("click", () => {
      fetching?.abort()
      fetching = new AbortController()
      void fetchNow(ch, rows, btn, fetching)
   })
   row.append(btn)
   health.sec.appendChild(row)

   return {
      sec: health.sec,
      rows,
      abort: () => {
         fetching?.abort()
         fetching = null
      },
   }
}

// POST /api/fetch?id=<id> and follow its stream into the Health rows. A
// failure before the stream (a 409 while the loop holds the lock, the API
// gone) is the reader's ApiError: its message goes in the error box, except
// the "session" kind, whose prompt is the model's (api.ts set it). Every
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

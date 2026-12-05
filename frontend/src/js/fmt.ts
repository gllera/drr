import { STALE_AFTER_SEC } from "./format.gen"

// Seconds since `unix`, never negative. The ONE clock basis every age readout
// shares (timeAgo, timeAgoProse, readerDateline) — the comment on timeAgoProse
// already asked for that ("the same clock basis as timeAgo so tests can control
// 'now' uniformly"); this is it, rather than three copies of the expression.
export function ageSince(unix: number): number {
   return Math.max(0, Math.floor(Date.now() / 1000) - unix)
}

export function timeAgo(unix: number): string {
   const sec = ageSince(unix)
   if (sec < 60) return `${sec}s`
   if (sec < 3600) return `${Math.floor(sec / 60)}m`
   if (sec < 86400) return `${Math.floor(sec / 3600)}h`
   if (sec < 2592000) return `${Math.floor(sec / 86400)}d`
   if (sec < 31536000) return `${Math.floor(sec / 2592000)}mo`
   return `${Math.floor(sec / 31536000)}y`
}

// Prose form of timeAgo: "just now", "1 minute ago", "2 hours ago", etc.
// Uses the same clock basis as timeAgo so tests can control "now" uniformly.
export function timeAgoProse(unix: number): string {
   const sec = ageSince(unix)
   if (sec < 60) return "just now"
   const n = (count: number, unit: string) => `${count} ${unit}${count === 1 ? "" : "s"} ago`
   if (sec < 3600) return n(Math.floor(sec / 60), "minute")
   if (sec < 86400) return n(Math.floor(sec / 3600), "hour")
   if (sec < 2592000) return n(Math.floor(sec / 86400), "day")
   if (sec < 31536000) return n(Math.floor(sec / 2592000), "month")
   return n(Math.floor(sec / 31536000), "year")
}

// Returns true when the last fetch is old enough to suggest something is wrong:
// a crude global freshness threshold, STALE_AFTER_SEC (3 days without a
// successful backend fetch, drr_feed_health's warn line, which gen-ts emits from
// mcp_health.go, D115), long enough to suggest the backend may be down.
// A fetched_at of 0 (never fetched / absent) is treated as not-stale: there is
// nothing honest to report yet.
export function isStale(unix: number): boolean {
   if (unix <= 0) return false
   return ageSince(unix) >= STALE_AFTER_SEC
}

// Compact article-count readout shared by the config unread badges and the
// reader's next-pill count: exact up to 999, then a flat "999+" — a backlog
// past a thousand reads as "a lot" either way, and the cap bounds the width
// inside chrome that can't grow (the badge column, the toolbar pill).
export function countBadge(n: number): string {
   return n > 999 ? "999+" : String(n)
}

// Human-readable byte size for the store and tag rollups' storage rows
// (manage/group-card.ts, in Settings › Store & data and Feeds): decimal units
// (KB = 1000 — the consumer-storage convention), one decimal that drops when
// zero ("1.2 MB", "12 MB"). The counters it renders are approximations by
// design (uncompressed content bytes, cross-feed-shared assets), so binary
// precision would be false precision.
export function formatBytes(n: number): string {
   if (n < 1000) return `${n} B`
   const units = ["KB", "MB", "GB", "TB"]
   let v = n / 1000
   let i = 0
   // Compare against the ROUNDED value: v=999.95 renders "1000.0" at one decimal,
   // so it must roll up to the next unit rather than print "1000 KB".
   while (Number(v.toFixed(1)) >= 1000 && i < units.length - 1) {
      v /= 1000
      i++
   }
   return `${v.toFixed(1).replace(/\.0$/, "")} ${units[i]}`
}

// The caught-up mark — a plain checkmark, the universal "done". One glyph for
// every scale of "nothing left here": the list's reward state (list.ts) and the
// toolbar readout's zero-unread state (app.ts) render this same string.
export const CHECK_SVG =
   '<svg viewBox="0 0 24 24" fill="none" aria-hidden="true"><path d="M5 12.5l4.5 4.5L19 7" stroke="currentColor" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round"/></svg>'

const pad2 = (n: number) => n.toString().padStart(2, "0")
export function formatDate(unix: number): string {
   const d = new Date(unix * 1000)
   return `${pad2(d.getDate())}/${pad2(d.getMonth() + 1)}/${d.getFullYear()} ${pad2(d.getHours())}:${pad2(d.getMinutes())}`
}

// Within a week counts as "close to now".
const RELATIVE_DATELINE_SEC = 7 * 86400

// The reader masthead's dateline. A recent article (fetched/published within the
// last week) leads with its compact relative age — "5h ago", "6d ago", "just now"
// — the way you read something that just arrived; an older one leads with the
// absolute date, since for an archived dispatch the real date matters more than
// "how long ago". Whichever form isn't shown becomes the hover `title`, so both
// are always one glance apart. Compact shares the list eyebrow's age vocabulary.
export function readerDateline(unix: number): { text: string; title: string } {
   const sec = ageSince(unix)
   if (sec < RELATIVE_DATELINE_SEC) {
      return { text: sec < 60 ? "just now" : `${timeAgo(unix)} ago`, title: formatDate(unix) }
   }
   return { text: formatDate(unix), title: timeAgo(unix) }
}

// The element factory the surfaces build their rows, chips and dialogs with:
// tag + class, typed by the tag. It lives here for stampSrc's reason: every
// module that builds with it (list, empty-state, dropdown, picker) already
// imports this leaf, so sharing it costs no module edge.
export function el<K extends keyof HTMLElementTagNameMap>(tag: K, className: string): HTMLElementTagNameMap[K] {
   const e = document.createElement(tag)
   e.className = className
   return e
}

// Number of source-color slots. MUST match the `.srr-row[data-src="N"]` rules in
// styles.css (light + dark). The list gives every feed a stable color from
// this ramp so the feed can be triaged by origin at a glance.
export const SRC_COLORS = 8

// Map a feed id to one of SRC_COLORS palette slots — deterministic and fully
// offline (no favicon is ever fetched, keeping the reader zero-network like the
// rest of the app). Feed ids are handed out sequentially, so a plain modulo
// gives every feed a distinct color until a store exceeds SRC_COLORS feeds;
// the double-modulo keeps a stray negative id in range.
// Paint an element with a feed's source tint, or clear it for null (no single
// feed: All, a tag, ★ Saved, a search). `[data-src]` + srcColorIndex was
// spelled out at nine sites across seven modules, every one of them already
// importing this file, and the clear beside it at two.
export function stampSrc(node: HTMLElement, feedId: number | null): void {
   if (feedId === null) delete node.dataset.src
   else node.dataset.src = String(srcColorIndex(feedId))
}

export function srcColorIndex(feedId: number): number {
   return ((feedId % SRC_COLORS) + SRC_COLORS) % SRC_COLORS
}

const DOW = ["SUN", "MON", "TUE", "WED", "THU", "FRI", "SAT"]
const MON = ["JAN", "FEB", "MAR", "APR", "MAY", "JUN", "JUL", "AUG", "SEP", "OCT", "NOV", "DEC"]

// The per-call invariants of the day label (current time + its local midnight),
// hoisted so a bulk pass (list.ts relabelDividers walks every loaded row)
// builds them once instead of twice per row.
export interface DayLabelCtx {
   nowYear: number
   midnightNow: number
}

export function dayLabelCtx(): DayLabelCtx {
   const now = new Date()
   return {
      nowYear: now.getFullYear(),
      midnightNow: new Date(now.getFullYear(), now.getMonth(), now.getDate()).getTime(),
   }
}

// A coarse day label for the list's time strata: TODAY / YESTERDAY for the near
// edge (how you think when catching up), otherwise weekday + day + month, with
// the year appended only when it isn't the current one. Local time (matches the
// per-row age). Math.round on the local-midnight difference stays correct
// across a DST hour.
export function dayLabelWith(unix: number, ctx: DayLabelCtx): string {
   const d = new Date(unix * 1000)
   const diff = Math.round(
      (ctx.midnightNow - new Date(d.getFullYear(), d.getMonth(), d.getDate()).getTime()) / 86400000,
   )
   if (diff === 0) return "TODAY"
   if (diff === 1) return "YESTERDAY"
   const base = `${DOW[d.getDay()]} ${d.getDate()} ${MON[d.getMonth()]}`
   return d.getFullYear() === ctx.nowYear ? base : `${base} ${d.getFullYear()}`
}

import { describe, it, expect, vi, beforeEach, afterEach } from "vitest"
import {
   timeAgo,
   timeAgoProse,
   isStale,
   formatBytes,
   formatDate,
   readerDateline,
   srcColorIndex,
   SRC_COLORS,
   stampSrc,
   dayLabelCtx,
   dayLabelWith,
} from "./fmt"
import { STALE_AFTER_SEC } from "./format.gen"

describe("timeAgo", () => {
   beforeEach(() => {
      vi.useFakeTimers()
      vi.setSystemTime(new Date("2025-01-15T12:00:00Z"))
   })

   afterEach(() => {
      vi.useRealTimers()
   })

   const now = Math.floor(new Date("2025-01-15T12:00:00Z").getTime() / 1000)

   // EXACT strings, not toMatch(/N/). The unit suffix is the only thing timeAgo
   // adds over timeAgoProse, and a bare digit match cannot see it — "120m" would
   // have satisfied the "2h" case and "2880m" the "2d" case, so every boundary
   // below was asserting the arithmetic it shares with the case above it.
   it.each([
      ["seconds", 30, "30s"],
      ["minutes", 120, "2m"],
      ["hours", 7200, "2h"],
      ["days", 172800, "2d"],
      ["months", 5184000, "2mo"],
      ["years", 63072000, "2y"],
      ["0 seconds ago", 0, "0s"],
      // Each boundary is the first second of the next unit.
      ["boundary 60s → minutes", 60, "1m"],
      ["boundary 3600s → hours", 3600, "1h"],
      ["boundary 86400s → days", 86400, "1d"],
      ["boundary 2592000s (30d) → months", 2592000, "1mo"],
      ["boundary 31536000s (365d) → years", 31536000, "1y"],
   ])("formats %s", (_label, ago, want) => {
      expect(timeAgo(now - ago)).toBe(want)
   })

   // ageSince clamps a future stamp to 0 rather than emitting a negative count.
   it("handles a future timestamp (negative elapsed)", () => {
      expect(timeAgo(now + 60)).toBe("0s")
   })
})

describe("formatDate", () => {
   it("formats a known timestamp correctly", () => {
      // Construct expected dynamically to avoid timezone issues
      const unix = 1705312800 // 2024-01-15 in UTC
      const d = new Date(unix * 1000)
      const pad = (n: number) => n.toString().padStart(2, "0")
      const expected = `${pad(d.getDate())}/${pad(d.getMonth() + 1)}/${d.getFullYear()} ${pad(d.getHours())}:${pad(d.getMinutes())}`
      expect(formatDate(unix)).toBe(expected)
   })

   it("zero-pads single-digit values", () => {
      // Use a timestamp and verify the format pattern
      const result = formatDate(1705312800)
      expect(result).toMatch(/^\d{2}\/\d{2}\/\d{4} \d{2}:\d{2}$/)
   })

   it("formats unix epoch (0)", () => {
      const d = new Date(0)
      const pad = (n: number) => n.toString().padStart(2, "0")
      const expected = `${pad(d.getDate())}/${pad(d.getMonth() + 1)}/${d.getFullYear()} ${pad(d.getHours())}:${pad(d.getMinutes())}`
      expect(formatDate(0)).toBe(expected)
   })
})

describe("readerDateline", () => {
   beforeEach(() => {
      vi.useFakeTimers()
      vi.setSystemTime(new Date("2025-01-15T12:00:00Z"))
   })

   afterEach(() => {
      vi.useRealTimers()
   })

   const now = Math.floor(new Date("2025-01-15T12:00:00Z").getTime() / 1000)

   it("recent article leads with compact relative age", () => {
      const unix = now - 5 * 3600 // 5 hours ago
      expect(readerDateline(unix)).toEqual({ text: "5h ago", title: formatDate(unix) })
   })

   it("under a minute reads 'just now'", () => {
      const unix = now - 30
      expect(readerDateline(unix)).toEqual({ text: "just now", title: formatDate(unix) })
   })

   it("boundary: 59s is still 'just now', 60s ticks to the first relative unit", () => {
      // Pins the sec < 60 edge from both sides (a < → <= mutation would slip past
      // the 30s/5h cases either side of it).
      expect(readerDateline(now - 59)).toEqual({ text: "just now", title: formatDate(now - 59) })
      expect(readerDateline(now - 60)).toEqual({ text: "1m ago", title: formatDate(now - 60) })
   })

   it("just under 7 days is still relative", () => {
      const unix = now - 6 * 86400 // 6 days ago
      expect(readerDateline(unix)).toEqual({ text: "6d ago", title: formatDate(unix) })
   })

   it("boundary: one second under 7 days is still relative (pins the cutover's near side)", () => {
      // The adjacent value below RELATIVE_DATELINE_SEC (604800): a shrink of the
      // window would flip this to absolute while the 6-day case above stays green.
      const unix = now - (7 * 86400 - 1)
      expect(readerDateline(unix)).toEqual({ text: "6d ago", title: formatDate(unix) })
   })

   it("boundary: exactly 7 days flips to the absolute date", () => {
      const unix = now - 7 * 86400
      expect(readerDateline(unix)).toEqual({ text: formatDate(unix), title: timeAgo(unix) })
   })

   it("old article leads with the absolute date, relative age on hover", () => {
      const unix = now - 30 * 86400 // ~1 month ago
      expect(readerDateline(unix)).toEqual({ text: formatDate(unix), title: timeAgo(unix) })
   })

   it("future timestamp clamps to 'just now'", () => {
      const unix = now + 3600
      expect(readerDateline(unix)).toEqual({ text: "just now", title: formatDate(unix) })
   })
})

describe("formatBytes", () => {
   it("shows raw bytes below 1000", () => {
      expect(formatBytes(0)).toBe("0 B")
      expect(formatBytes(999)).toBe("999 B")
   })

   it("uses decimal units with one decimal, dropped when zero", () => {
      expect(formatBytes(1000)).toBe("1 KB")
      expect(formatBytes(1234)).toBe("1.2 KB")
      expect(formatBytes(1_000_000)).toBe("1 MB")
      expect(formatBytes(12_345_678)).toBe("12.3 MB")
      expect(formatBytes(2_500_000_000)).toBe("2.5 GB")
   })

   it("clamps at TB for absurd values", () => {
      expect(formatBytes(25_000_000_000_000)).toBe("25 TB")
   })
})

describe("srcColorIndex", () => {
   it("is deterministic for a given feed id", () => {
      expect(srcColorIndex(3)).toBe(srcColorIndex(3))
   })

   it("always lands in [0, SRC_COLORS)", () => {
      for (const id of [0, 1, 7, 8, 42, 255, 1000]) {
         const i = srcColorIndex(id)
         expect(i).toBeGreaterThanOrEqual(0)
         expect(i).toBeLessThan(SRC_COLORS)
      }
   })

   it("gives sequential feed ids distinct colors until the ramp wraps", () => {
      const slots = Array.from({ length: SRC_COLORS }, (_, id) => srcColorIndex(id))
      expect(new Set(slots).size).toBe(SRC_COLORS)
   })

   it("wraps modulo SRC_COLORS", () => {
      expect(srcColorIndex(SRC_COLORS)).toBe(srcColorIndex(0))
      expect(srcColorIndex(SRC_COLORS + 2)).toBe(srcColorIndex(2))
   })

   it("never returns a negative slot for a negative id", () => {
      expect(srcColorIndex(-1)).toBeGreaterThanOrEqual(0)
      expect(srcColorIndex(-1)).toBeLessThan(SRC_COLORS)
   })
})

describe("stampSrc", () => {
   it("tints a node with its feed's slot, id 0 included, and null clears the tint", () => {
      const n = document.createElement("span")
      stampSrc(n, SRC_COLORS + 2)
      expect(n.dataset.src).toBe(String(srcColorIndex(2)))
      stampSrc(n, null)
      expect(n.dataset.src).toBeUndefined()
      expect(n.hasAttribute("data-src")).toBe(false)
      stampSrc(n, 0)
      expect(n.dataset.src).toBe(String(srcColorIndex(0)))
   })
})

describe("dayLabelWith", () => {
   const at = (y: number, m: number, d: number) => Math.floor(new Date(y, m, d, 12, 0, 0).getTime() / 1000)

   it("labels today and yesterday relatively", () => {
      const now = new Date()
      const today = at(now.getFullYear(), now.getMonth(), now.getDate())
      const yesterday = at(now.getFullYear(), now.getMonth(), now.getDate() - 1)
      expect(dayLabelWith(today, dayLabelCtx())).toBe("TODAY")
      expect(dayLabelWith(yesterday, dayLabelCtx())).toBe("YESTERDAY")
   })

   it("labels an older date with weekday, day, month and the year", () => {
      // 9 Jun 2020 was a Tuesday; year shown because it isn't the current year.
      expect(dayLabelWith(at(2020, 5, 9), dayLabelCtx())).toBe("TUE 9 JUN 2020")
   })
})

describe("timeAgoProse", () => {
   beforeEach(() => {
      vi.useFakeTimers()
      vi.setSystemTime(new Date("2025-01-15T12:00:00Z"))
   })

   afterEach(() => {
      vi.useRealTimers()
   })

   const now = Math.floor(new Date("2025-01-15T12:00:00Z").getTime() / 1000)

   it("returns 'just now' for 0 seconds ago", () => {
      expect(timeAgoProse(now)).toBe("just now")
   })

   it("returns 'just now' for a few seconds ago", () => {
      expect(timeAgoProse(now - 45)).toBe("just now")
   })

   it("returns '1 minute ago' for exactly 60 seconds", () => {
      expect(timeAgoProse(now - 60)).toBe("1 minute ago")
   })

   it("returns '2 minutes ago' for 2 minutes (plural)", () => {
      expect(timeAgoProse(now - 120)).toBe("2 minutes ago")
   })

   it("returns '1 hour ago' for exactly 1 hour (singular)", () => {
      expect(timeAgoProse(now - 3600)).toBe("1 hour ago")
   })

   it("returns '2 hours ago' for 2 hours (plural)", () => {
      expect(timeAgoProse(now - 7200)).toBe("2 hours ago")
   })

   it("returns '1 day ago' for exactly 1 day (singular)", () => {
      expect(timeAgoProse(now - 86400)).toBe("1 day ago")
   })

   it("returns '2 days ago' for 2 days (plural)", () => {
      expect(timeAgoProse(now - 172800)).toBe("2 days ago")
   })

   it("returns '1 month ago' for 30 days (singular)", () => {
      expect(timeAgoProse(now - 2592000)).toBe("1 month ago")
   })

   it("returns '2 months ago' for 60 days (plural)", () => {
      expect(timeAgoProse(now - 5184000)).toBe("2 months ago")
   })

   it("returns '1 year ago' for 365 days (singular)", () => {
      expect(timeAgoProse(now - 31536000)).toBe("1 year ago")
   })

   it("returns '2 years ago' for 2 years (plural)", () => {
      expect(timeAgoProse(now - 63072000)).toBe("2 years ago")
   })

   it("handles future timestamp (treats as just now)", () => {
      expect(timeAgoProse(now + 60)).toBe("just now")
   })
})

describe("isStale", () => {
   beforeEach(() => {
      vi.useFakeTimers()
      vi.setSystemTime(new Date("2025-01-15T12:00:00Z"))
   })

   afterEach(() => {
      vi.useRealTimers()
   })

   const now = Math.floor(new Date("2025-01-15T12:00:00Z").getTime() / 1000)
   // STALE_AFTER_SEC = 3 * 86400 = 259200

   it("returns false for 0 (absent fetched_at)", () => {
      expect(isStale(0)).toBe(false)
   })

   it("returns false for a recent timestamp (just now)", () => {
      expect(isStale(now - 60)).toBe(false)
   })

   it("returns false for 2 days ago (below threshold)", () => {
      expect(isStale(now - 2 * 86400)).toBe(false)
   })

   it("returns true at exactly the 3-day threshold", () => {
      expect(isStale(now - 3 * 86400)).toBe(true)
   })

   it("returns true for 4 days ago (above threshold)", () => {
      expect(isStale(now - 4 * 86400)).toBe(true)
   })

   // D115: the threshold is drr_feed_health's warn line, which gen-ts emits
   // from mcp_health.go, so the status footer and the MCP tool flag alike.
   it("flips at the backend's STALE_AFTER_SEC, to the second", () => {
      expect(isStale(now - STALE_AFTER_SEC + 1)).toBe(false)
      expect(isStale(now - STALE_AFTER_SEC)).toBe(true)
   })
})

describe("formatBytes unit-boundary rounding", () => {
   it("rolls to the next unit when rounding would render 1000 of the lower unit", () => {
      expect(formatBytes(999_999)).toBe("1 MB")
      expect(formatBytes(999_950)).toBe("1 MB")
      expect(formatBytes(999_950_000)).toBe("1 GB")
   })

   it("does not roll below the rounding boundary", () => {
      expect(formatBytes(999_499)).toBe("999.5 KB")
   })
})

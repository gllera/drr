// row-parts.ts: the row parts the lane sheet and Settings › Feeds share
// (D206). The link carries its value and a folded haystack, and a
// feed's health grade rides the title tint, the tooltip and the accessible
// name: the fetch error when there is one, else the stale-by-age sentence.

import { describe, expect, it } from "vitest"
import type { Feed } from "./data"
import { STALE_AFTER_SEC, STALE_CRIT_SEC } from "./format.gen"
import { link, markGrade, rowMatches, staleNote } from "./row-parts"
import { fold } from "./search"

const feed = (over: Partial<Feed>): Feed => ({
   id: 4,
   title: "Weekly",
   url: "https://weekly.example.com/rss",
   tag: "",
   nt: false,
   exp: 0,
   wm: 0,
   ferr: "",
   last_ok: 0,
   fail_streak: 0,
   last_new: 0,
   cb: 0,
   ab: 0,
   total: 0,
   unread: 0,
   ut: [0, 0, 0, 0, 0],
   ...over,
})
const ago = (sec: number) => Math.floor(Date.now() / 1000) - sec

describe("link", () => {
   it("carries its value, its title and a folded haystack of every term", () => {
      const a = link("0", "Ámbito", "srr-feed-row", "Ámbito", "news")
      expect(a.dataset.value).toBe("0")
      expect(a.querySelector(".srr-row-title")!.textContent).toBe("Ámbito")
      expect(rowMatches(a, fold("ambito"))).toBe(true)
      expect(rowMatches(a, fold("news"))).toBe(true)
      expect(rowMatches(a, fold("sport"))).toBe(false)
   })
})

describe("staleNote and markGrade", () => {
   it("names the stale-by-age state: may be stale (warn), may be unavailable (crit)", () => {
      expect(staleNote("warn")).toBe("feed may be stale")
      expect(staleNote("crit")).toBe("feed may be unavailable")
   })

   it("an old last-ok and no ferr: the grade's tint and the stale sentence on the tooltip and the name", () => {
      const warn = link("4", "Weekly", "srr-feed-row")
      markGrade(warn, feed({ last_ok: ago(STALE_AFTER_SEC + 3600) }))
      expect(warn.dataset.grade).toBe("warn")
      expect(warn.title).toBe("feed may be stale")
      expect(warn.getAttribute("aria-label")).toBe("Weekly — feed may be stale")

      const crit = link("4", "Weekly", "srr-feed-row")
      markGrade(crit, feed({ last_ok: ago(STALE_CRIT_SEC + 3600) }))
      expect(crit.dataset.grade).toBe("crit")
      expect(crit.title).toBe("feed may be unavailable")
      expect(crit.getAttribute("aria-label")).toBe("Weekly — feed may be unavailable")
   })

   it("a fetch error wins over the age; a healthy feed is left unmarked", () => {
      const bad = link("4", "Weekly", "srr-feed-row")
      markGrade(bad, feed({ ferr: "boom 503", last_ok: ago(STALE_AFTER_SEC + 3600) }))
      expect(bad.title).toBe("boom 503")
      expect(bad.getAttribute("aria-label")).toBe("Weekly — feed error: boom 503")

      const ok = link("4", "Weekly", "srr-feed-row")
      markGrade(ok, feed({ last_ok: ago(60) }))
      expect(ok.dataset.grade).toBeUndefined()
      expect(ok.hasAttribute("title")).toBe(false)
      expect(ok.hasAttribute("aria-label")).toBe(false)
   })
})

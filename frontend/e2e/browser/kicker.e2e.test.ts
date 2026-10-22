import { mkdtempSync, rmSync, writeFileSync } from "node:fs"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { afterAll, beforeAll, beforeEach, describe, expect, it } from "vitest"
import type { Browser, Page } from "puppeteer"

import { startDrr, type DrrServe } from "../drr-serve"
import { feedServer, type FeedServer } from "../harness"
import { pubDate, rssFeed, type FeedItem } from "../fixtures"
import { clickRow, launchBrowser, waitList, waitReader } from "./helpers"
import { api, frames, openPage, waitControlsStill } from "./kit"

// The article's actions on a touch screen (D97 addendum 2, the follow-up
// addendum 3): Keep unread and ★ sit on the kicker's line, right above the
// headline, and the whole masthead is the permalink. A finger lands below
// what it aims at, so a target that ends just under its glyph sends the miss
// to the link, and the link leaves the app. On a coarse pointer each is a
// square 48px target centred on its glyph, from 24px above it down to the
// headline's top edge, and the kicker's room for them is theirs to its last
// pixel; the headline keeps the full width and stays the link's, the actions
// never reach into it. A titleless feed's targets stop above the prose.
let baseUrl = ""

const HEADLINE =
   "A long headline that runs over several lines on a phone as real ones do, " +
   "with short words so each of its lines is filled up to the column's edge"
const PROSE_LINK = "the first line of the post is a link"
const wire: FeedItem[] = [
   {
      title: HEADLINE,
      link: "http://example.com/wire/0",
      guid: "wire-0",
      pubDate: pubDate(10),
      content: "<p>wire body</p>",
   },
]
const micro: FeedItem[] = [
   {
      title: "micro title 0",
      link: "http://example.com/micro/0",
      guid: "micro-0",
      pubDate: pubDate(5),
      content: `<p><a href="http://example.com/elsewhere">${PROSE_LINK}, and it runs right across the column</a></p>`,
   },
]

const PHONE = { width: 390, height: 844, hasTouch: true, isMobile: true }

// What sits under a point of the page: K (Keep unread), S (★), L (the
// permalink), C (a link in the article's prose), - (anything else).
type Hit = "K" | "S" | "L" | "C" | "-"

interface Corner {
   keep: { left: number; right: number; top: number; bottom: number; w: number }
   save: { left: number; right: number; top: number; bottom: number; w: number }
   glyphs: { keep: { x: number; y: number }; save: { x: number; y: number } }
   kickerMid: number
   kickerRight: number
   kickerPad: number
   dateRight: number
}

const corner = (p: Page): Promise<Corner> =>
   p.evaluate(() => {
      const r = (s: string) => document.querySelector(s)!.getBoundingClientRect()
      const box = (b: DOMRect) => ({ left: b.left, right: b.right, top: b.top, bottom: b.bottom, w: b.width })
      const mid = (b: DOMRect) => ({ x: b.left + b.width / 2, y: b.top + b.height / 2 })
      const kicker = r(".srr-kicker")
      return {
         keep: box(r(".srr-keep-unread")),
         save: box(r(".srr-save")),
         glyphs: { keep: mid(r(".srr-keep-unread-icon")), save: mid(r(".srr-save-icon")) },
         kickerMid: kicker.top + kicker.height / 2,
         kickerRight: kicker.right,
         kickerPad: parseFloat(getComputedStyle(document.querySelector(".srr-kicker")!).paddingRight),
         dateRight: r(".srr-date").right,
      }
   })

const hitsAt = (p: Page, pts: ReadonlyArray<readonly [number, number]>): Promise<Hit[]> =>
   p.evaluate(
      (ps) =>
         ps.map(([x, y]) => {
            const e = document.elementFromPoint(x, y)
            if (e?.closest(".srr-keep-unread")) return "K"
            if (e?.closest(".srr-save")) return "S"
            if (e?.closest(".srr-title-row")) return "L"
            if (e?.closest(".srr-content a")) return "C"
            return "-"
         }),
      pts,
   ) as Promise<Hit[]>

// Points over a box, every `step` px, its edges inset by 1px.
const grid = (b: { left: number; right: number; top: number; bottom: number }, step = 4) => {
   const pts: [number, number][] = []
   for (let y = b.top + 1; y < b.bottom - 1; y += step)
      for (let x = b.left + 1; x < b.right - 1; x += step) pts.push([x, y])
   return pts
}

describe("browser: the article's actions on a touch screen", () => {
   let d: DrrServe
   let feeds: FeedServer
   let browser: Browser

   beforeAll(async () => {
      feeds = await feedServer({
         "/wire.xml": rssFeed("Wire", wire),
         "/micro.xml": rssFeed("Micro", micro),
      })
      d = await startDrr()
      baseUrl = d.baseUrl
      await d.drr("feed", "add", "-t", "Wire", "-u", `${feeds.url}/wire.xml`)
      const applyDir = mkdtempSync(join(tmpdir(), "drr-kicker-apply-"))
      const applyFile = join(applyDir, "micro.json")
      writeFileSync(applyFile, JSON.stringify({ title: "Micro", url: `${feeds.url}/micro.xml`, no_title: true }))
      await d.drr("feed", "apply", "-f", applyFile)
      rmSync(applyDir, { recursive: true, force: true })
      await d.drr("fetch")
      browser = await launchBrowser()
   })

   // Reading marks articles read and ★ saves them, on the server every case shares.
   beforeEach(() => api(d).reset())

   afterAll(async () => {
      await browser?.close()
      await d?.stop()
      await feeds?.close()
   })

   const openArticle = async (title: string) => {
      const [p, close] = await openPage(browser, `${baseUrl}#!`, { viewport: PHONE, wait: waitList })
      await clickRow(p, title)
      await waitReader(p)
      await waitControlsStill(p)
      await frames(p, 3)
      return [p, close] as const
   }

   it("centres a 48px target on each glyph, down to the headline's top and never into it", async () => {
      const [p, close] = await openArticle(HEADLINE)
      try {
         const c = await corner(p)
         const t = await p.evaluate(() => {
            const h = document.querySelector(".srr-title")!
            const range = document.createRange()
            range.selectNodeContents(h)
            return {
               top: h.getBoundingClientRect().top,
               lines: [...range.getClientRects()].map((q) => ({ top: q.top, bottom: q.bottom, right: q.right })),
            }
         })
         expect([c.keep.w, c.save.w], "48px wide").toEqual([48, 48])
         expect(c.keep.right, "Keep unread · ★, side by side").toBeCloseTo(c.save.left, 0)
         expect(c.save.right, "★ at the column's right edge").toBeCloseTo(c.kickerRight, 0)
         expect(c.dateRight, "the date clear of the actions").toBeLessThanOrEqual(c.keep.left)
         expect(c.kickerPad, "the kicker's room is the targets' exactly").toBeCloseTo(c.save.right - c.keep.left, 0)
         for (const g of [c.glyphs.keep, c.glyphs.save])
            expect(g.y, "the glyph on the kicker's line").toBeCloseTo(c.kickerMid, 0)
         expect(c.keep.top, "the target starts 24px above the glyph").toBeCloseTo(c.glyphs.keep.y - 24, 0)
         expect(c.save.bottom, "the target ends at the headline's top").toBeCloseTo(t.top, 0)
         expect(c.save.bottom, "and never below it").toBeLessThanOrEqual(t.top + 0.5)

         // Every point of the targets' box is one of the two buttons.
         const zone = { left: c.keep.left, right: c.save.right, top: c.keep.top, bottom: c.save.bottom }
         const hits = await hitsAt(p, grid(zone))
         expect(
            hits.filter((h) => h !== "K" && h !== "S"),
            "nothing but the buttons over the actions",
         ).toEqual([])

         // The headline keeps the full width: its first line runs on under the
         // actions' columns, and its text there is the permalink's.
         const l0 = t.lines[0]
         expect(l0.right, "the headline's first line is not cut short").toBeGreaterThan(zone.left)
         expect(await hitsAt(p, [[l0.right - 6, (l0.top + l0.bottom) / 2]])).toEqual(["L"])

         // A finger that lands low or wide of a glyph still presses its button.
         const near = (g: { x: number; y: number }) =>
            [-20, 0, 20].flatMap((dx) => [-20, 0, 12, 20].map((dy) => [g.x + dx, g.y + dy] as const))
         expect(await hitsAt(p, near(c.glyphs.keep))).toEqual(Array(12).fill("K"))
         expect(await hitsAt(p, near(c.glyphs.save))).toEqual(Array(12).fill("S"))

         // Real taps, 20px under each glyph: Keep unread presses, ★ saves, and
         // the page never leaves the article.
         const url = p.url()
         await p.touchscreen.tap(c.glyphs.keep.x, c.glyphs.keep.y + 20)
         await p.waitForFunction(
            () => document.querySelector(".srr-keep-unread")?.getAttribute("aria-pressed") === "true",
            { timeout: 20_000 },
         )
         await p.touchscreen.tap(c.glyphs.save.x + 12, c.glyphs.save.y + 20)
         await p.waitForFunction(() => document.querySelector(".srr-save")?.classList.contains("srr-saved"), {
            timeout: 20_000,
         })
         expect(p.url(), "still on the article").toBe(url)
      } finally {
         await close()
      }
   })

   it("stops a titleless feed's targets above the article's prose", async () => {
      const [p, close] = await openArticle("micro title 0")
      try {
         expect(await p.$eval(".srr-reader", (e) => e.classList.contains("srr-reader-titleless"))).toBe(true)
         const c = await corner(p)
         const prose = await p.evaluate(() => {
            const a = document.querySelector(".srr-content a")!
            const first = a.getClientRects()[0]
            return { top: a.getBoundingClientRect().top, right: first.right, mid: (first.top + first.bottom) / 2 }
         })
         expect([c.keep.w, c.save.w], "48px wide").toEqual([48, 48])
         expect(c.save.bottom, "the targets end above the prose").toBeLessThanOrEqual(prose.top)
         const zone = { left: c.keep.left, right: c.save.right, top: c.keep.top, bottom: c.save.bottom }
         expect((await hitsAt(p, grid(zone))).filter((h) => h !== "K" && h !== "S")).toEqual([])
         // Low taps are the buttons', and the prose's own link right under
         // them is still the prose's.
         const low = (g: { x: number; y: number }) => [[g.x, g.y + 15] as const]
         expect(await hitsAt(p, [...low(c.glyphs.keep), ...low(c.glyphs.save)])).toEqual(["K", "S"])
         expect(prose.right, "the prose's first line runs under the actions").toBeGreaterThan(c.keep.left)
         expect(await hitsAt(p, [[prose.right - 4, prose.mid]])).toEqual(["C"])
      } finally {
         await close()
      }
   })
})

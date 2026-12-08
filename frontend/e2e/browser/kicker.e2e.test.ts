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

// The article's actions on a touch screen (D97 addendum 2 and 3, D132):
// Keep unread, ★ and ↗ Open original sit on the kicker's line, the kicker
// right on the headline (0.4rem), and the headline is plain text: the ↗ is
// the article's one permalink. A finger lands below what it aims at; a miss
// now lands on text and does nothing, where it used to open the original and
// leave the app. On a coarse pointer each action is a square 48px target
// centred on its glyph, from 24px above it down to the headline's top edge,
// never into it, and the kicker's room for them is theirs to its last pixel.
// The kicker is the source alone: the dateline is the byline's, under the
// headline (D225). A titleless feed's targets reach 1rem under the
// kicker's line, into its byline's, which takes the hidden headline's place
// and keeps their room, and end above the prose.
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

// What sits under a point of the page: K (Keep unread), S (★), O (↗ Open
// original), T (the headline, plain text), L (any other link in the
// masthead: there must be none), C (a link in the article's prose), - (else).
type Hit = "K" | "S" | "O" | "T" | "L" | "C" | "-"

type Box = { left: number; right: number; top: number; bottom: number; w: number }
type Pt = { x: number; y: number }
interface Corner {
   keep: Box
   save: Box
   open: Box
   glyphs: { keep: Pt; save: Pt; open: Pt }
   kickerMid: number
   kickerRight: number
   kickerBottom: number
   kickerPad: number
   sourceRight: number
   bylineTop: number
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
         open: box(r(".srr-open-original")),
         glyphs: {
            keep: mid(r(".srr-keep-unread-icon")),
            save: mid(r(".srr-save-icon")),
            open: mid(r(".srr-open-original-icon")),
         },
         kickerMid: kicker.top + kicker.height / 2,
         kickerRight: kicker.right,
         kickerBottom: kicker.bottom,
         kickerPad: parseFloat(getComputedStyle(document.querySelector(".srr-kicker")!).paddingRight),
         sourceRight: r(".srr-source").right,
         bylineTop: r(".srr-masthead .srr-byline").top,
      }
   })

const hitsAt = (p: Page, pts: ReadonlyArray<readonly [number, number]>): Promise<Hit[]> =>
   p.evaluate(
      (ps) =>
         ps.map(([x, y]) => {
            const e = document.elementFromPoint(x, y)
            if (e?.closest(".srr-keep-unread")) return "K"
            if (e?.closest(".srr-save")) return "S"
            if (e?.closest(".srr-open-original")) return "O"
            if (e?.closest(".srr-masthead a, .srr-masthead [href]")) return "L"
            if (e?.closest(".srr-title")) return "T"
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

const ours = (h: Hit) => h === "K" || h === "S" || h === "O"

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

   const openArticle = async (title: string, viewport = PHONE) => {
      const [p, close] = await openPage(browser, `${baseUrl}#!`, { viewport, wait: waitList })
      await clickRow(p, title)
      await waitReader(p)
      await waitControlsStill(p)
      await frames(p, 3)
      return [p, close] as const
   }

   it("centres a 48px target on each of the three, down to the plain headline's top and never into it", async () => {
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
               links: document.querySelectorAll(".srr-masthead a").length,
               open: document.querySelector(".srr-open-original")!.getAttribute("href"),
            }
         })
         expect([c.keep.w, c.save.w, c.open.w], "48px wide").toEqual([48, 48, 48])
         expect(c.keep.right, "Keep unread · ★, side by side").toBeCloseTo(c.save.left, 0)
         expect(c.save.right, "★ · ↗, side by side").toBeCloseTo(c.open.left, 0)
         expect(c.open.right, "↗ at the column's right edge").toBeCloseTo(c.kickerRight, 0)
         expect(c.sourceRight, "the source clear of the actions").toBeLessThanOrEqual(c.keep.left)
         expect(c.kickerPad, "the kicker's room is the targets' exactly").toBeCloseTo(c.open.right - c.keep.left, 0)
         for (const g of [c.glyphs.keep, c.glyphs.save, c.glyphs.open])
            expect(g.y, "the glyph on the kicker's line").toBeCloseTo(c.kickerMid, 0)
         expect(t.top - c.kickerBottom, "the kicker right on the headline").toBeCloseTo(6.4, 0)
         expect(c.keep.top, "the target starts 24px above the glyph").toBeCloseTo(c.glyphs.keep.y - 24, 0)
         expect(c.open.bottom, "the target ends at the headline's top").toBeCloseTo(t.top, 0)
         expect(c.open.bottom, "and never below it").toBeLessThanOrEqual(t.top + 0.5)

         // The ↗ is the masthead's one link, the article's.
         expect([t.links, t.open]).toEqual([1, "http://example.com/wire/0"])

         // Every point of the targets' box is one of the three.
         const zone = { left: c.keep.left, right: c.open.right, top: c.keep.top, bottom: c.open.bottom }
         expect(
            (await hitsAt(p, grid(zone))).filter((h) => !ours(h)),
            "nothing but the actions over the actions",
         ).toEqual([])

         // The headline keeps the full width and is text: its first line runs on
         // under the actions' columns, and a point on it is the headline's.
         const l0 = t.lines[0]
         expect(l0.right, "the headline's first line is not cut short").toBeGreaterThan(zone.left)
         expect(await hitsAt(p, [[l0.right - 6, (l0.top + l0.bottom) / 2]])).toEqual(["T"])

         // A finger that lands a little low or wide of a glyph presses its
         // button; one that lands lower meets the headline, which is text.
         const near = (g: Pt) => [-20, 0, 20].flatMap((dx) => [-20, 0, 10].map((dy) => [g.x + dx, g.y + dy] as const))
         expect(await hitsAt(p, near(c.glyphs.keep))).toEqual(Array(9).fill("K"))
         expect(await hitsAt(p, near(c.glyphs.save))).toEqual(Array(9).fill("S"))
         expect(await hitsAt(p, near(c.glyphs.open))).toEqual(Array(9).fill("O"))
         const low = (g: Pt) => [g.x, l0.top + (l0.bottom - l0.top) / 2] as const
         expect(await hitsAt(p, [low(c.glyphs.keep), low(c.glyphs.save)])).toEqual(["T", "T"])

         // Real taps. A miss into the headline does nothing and leaves nobody;
         // a tap 10px under each glyph presses Keep unread and ★.
         const url = p.url()
         const pages = (await browser.pages()).length
         await p.touchscreen.tap(...low(c.glyphs.save))
         await frames(p, 4)
         expect(await p.$eval(".srr-save", (e) => e.classList.contains("srr-saved")), "a miss saves nothing").toBe(
            false,
         )
         expect([p.url(), (await browser.pages()).length], "a miss leaves nobody").toEqual([url, pages])
         await p.touchscreen.tap(c.glyphs.keep.x, c.glyphs.keep.y + 10)
         await p.waitForFunction(
            () => document.querySelector(".srr-keep-unread")?.getAttribute("aria-pressed") === "true",
            { timeout: 20_000 },
         )
         await p.touchscreen.tap(c.glyphs.save.x + 12, c.glyphs.save.y + 10)
         await p.waitForFunction(() => document.querySelector(".srr-save")?.classList.contains("srr-saved"), {
            timeout: 20_000,
         })
         expect(p.url(), "still on the article").toBe(url)
      } finally {
         await close()
      }
   })

   // A titleless feed's targets reach 1rem under the kicker's line, as they did
   // before the byline (D225): into the right end of the byline's line,
   // which keeps their columns clear, so its date and dots never run under
   // them, and above the prose. The widest byline is an old article's full
   // date and a must read's three dots, painted here as paintMasthead paints
   // them (this suite has no sorter), down to the narrowest phone.
   for (const width of [320, 360, PHONE.width]) {
      it(`reaches a titleless feed's targets 1rem under the kicker's line, clear of its byline and above its prose, at ${width}px`, async () => {
         const [p, close] = await openArticle("micro title 0", { ...PHONE, width })
         try {
            expect(await p.$eval(".srr-reader", (e) => e.classList.contains("srr-reader-titleless"))).toBe(true)
            const byline = await p.evaluate(() => {
               const tier = document.querySelector<HTMLElement>(".srr-masthead .srr-byline-tier")!
               tier.replaceChildren(
                  ...[0, 1, 2].map(() => Object.assign(document.createElement("i"), { className: "on" })),
               )
               tier.hidden = false
               const date = document.querySelector<HTMLElement>(".srr-masthead .srr-date")!
               return {
                  date: date.textContent,
                  right: Math.max(date.getBoundingClientRect().right, tier.getBoundingClientRect().right),
                  lines: Math.round(tier.getBoundingClientRect().top - date.getBoundingClientRect().top),
               }
            })
            const c = await corner(p)
            const prose = await p.evaluate(() => {
               const a = document.querySelector(".srr-content a")!
               const first = a.getClientRects()[0]
               return { top: a.getBoundingClientRect().top, right: first.right, mid: (first.top + first.bottom) / 2 }
            })
            expect([c.keep.w, c.save.w, c.open.w], "48px wide").toEqual([48, 48, 48])
            expect(c.open.bottom - c.kickerBottom, "the targets end 1rem under the kicker's line").toBeCloseTo(16, 0)
            expect(c.open.bottom, "into the byline's line").toBeGreaterThan(c.bylineTop)
            expect(c.open.bottom, "the targets end above the prose").toBeLessThanOrEqual(prose.top)
            expect(byline.date, "the widest dateline, a full date").toMatch(/^\d\d\/\d\d\/\d{4} \d\d:\d\d$/)
            expect(byline.right, "the byline's date and dots clear of the targets").toBeLessThanOrEqual(c.keep.left)
            // Its dots go under the date only where the two do not fit beside
            // the targets (an old article's full date and a tier, at 320px).
            if (width >= 360) expect(byline.lines, "on one line").toBe(0)
            const zone = { left: c.keep.left, right: c.open.right, top: c.keep.top, bottom: c.open.bottom }
            expect((await hitsAt(p, grid(zone))).filter((h) => !ours(h))).toEqual([])
            // Low taps are the buttons', and the prose's own link right under
            // them is still the prose's.
            const low = (g: Pt, dy: number) => [g.x, g.y + dy] as const
            for (const dy of [15, 22])
               expect(
                  await hitsAt(p, [low(c.glyphs.keep, dy), low(c.glyphs.save, dy), low(c.glyphs.open, dy)]),
               ).toEqual(["K", "S", "O"])
            expect(prose.right, "the prose's first line runs under the actions").toBeGreaterThan(c.keep.left)
            expect(await hitsAt(p, [[prose.right - 4, prose.mid]])).toEqual(["C"])
         } finally {
            await close()
         }
      })
   }
})

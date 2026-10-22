import { mkdtempSync, rmSync, writeFileSync } from "node:fs"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { afterAll, beforeAll, beforeEach, describe, expect, it } from "vitest"
import type { Browser, Page } from "puppeteer"

import { startDrr, type DrrServe } from "../drr-serve"
import { feedServer, type FeedServer } from "../harness"
import { nItems, pubDate, rssFeed, type FeedItem } from "../fixtures"
import { clickRow, launchBrowser, waitList, waitReader, withPage } from "./helpers"
import { $controlsTop, api, frames, openPage, waitControlsStill } from "./kit"

// Titleless feeds (Telegram-style: the title duplicates the content lead). A
// feed flagged `nt` in /api/state makes the reader HIDE the <h1>; its source · date
// kicker stays, and the ↗ beside it is the permalink (D132). The list still
// uses the title as its row label. Ported from srr's titleless.e2e at
// drr-fork-point (plan 5k).

// The per-file proxy's origin (drr-serve.ts, D38), assigned in beforeAll.
let baseUrl = ""

// micro = the titleless feed (newest, startIdx 30 → top of the list). news =
// an ordinary feed for contrast.
const micro = nItems(1, "micro", 30)
// long = a microblog post whose title is its whole opening paragraph, the case
// the list's two-line title clamp exists for — and the case where a search term
// can sit past those two lines (the last word here).
const LONG_TITLE =
   "A microblog post whose title is simply its own opening paragraph, running well past " +
   "the two lines a list row has room for before it finally gets around to the zeppelin"
const long: FeedItem = {
   title: LONG_TITLE,
   link: "http://example.com/micro/long",
   guid: "micro-long",
   pubDate: pubDate(31),
   content: `<p>${LONG_TITLE}</p>`,
}
const news = nItems(1, "news", 0)
// wall = a titleless article TALLER than the viewport: many paragraphs, no
// media, so its full height is laid out the instant it renders. Focusing a
// partially-visible element taller than the scrollport aligns its top edge with
// the viewport top (CSSOM "nearest"), so a bare el.content.focus() after
// scrollReaderTop() scrolls the masthead off and compacts the floating
// controls (body.srr-reader-compact, D97).
const wall: FeedItem[] = [
   {
      title: "wall title 0",
      link: "http://example.com/wall/0",
      guid: "wall-0",
      pubDate: pubDate(60),
      content: Array.from({ length: 80 }, (_, i) => `<p>wall line ${i}</p>`).join(""),
   },
]

const $hasTitleless = (p: Page) => p.$eval(".srr-reader", (e) => e.classList.contains("srr-reader-titleless"))
// offsetParent is null for a display:none element → a robust "is it visible".
const $titleVisible = (p: Page) => p.$eval(".srr-title", (e) => (e as HTMLElement).offsetParent !== null)
// The headline row is plain text and the ↗ on the kicker line is the permalink
// (D132). For a titleless feed the <h1> hides but the row (its source · date
// kicker) stays visible.
const $rowVisible = (p: Page) => p.$eval(".srr-title-row", (e) => (e as HTMLElement).offsetParent !== null)
const $rowHref = (p: Page) => p.$eval(".srr-open-original", (e) => e.getAttribute("href"))
const $titleText = (p: Page) => p.$eval(".srr-title", (e) => e.textContent)
const $deskVisible = (p: Page) => p.$eval(".srr-desk", (e) => (e as HTMLElement).offsetParent !== null)
const $deskText = (p: Page) => p.$eval(".srr-desk", (e) => e.textContent)

// Click the list row whose title matches (rows are <a> with intercepted clicks).
describe("browser: titleless feeds (reader hides the duplicate heading)", () => {
   let d: DrrServe
   let feeds: FeedServer
   let browser: Browser

   beforeAll(async () => {
      feeds = await feedServer({
         "/micro.xml": rssFeed("Micro", [...micro, long]),
         "/news.xml": rssFeed("News", news),
         "/wall.xml": rssFeed("Wall", wall),
      })
      d = await startDrr()
      baseUrl = d.baseUrl

      // The titleless feeds are created via `feed apply` (offline) with no_title:true;
      // micro also carries a tag (the reader desk reads the feed's tag).
      const applyDir = mkdtempSync(join(tmpdir(), "drr-titleless-apply-"))
      const applyFile = join(applyDir, "micro.json")
      writeFileSync(
         applyFile,
         JSON.stringify({ title: "Micro", url: `${feeds.url}/micro.xml`, no_title: true, tag: "updates" }),
      )
      await d.drr("feed", "apply", "-f", applyFile)
      const wallFile = join(applyDir, "wall.json")
      writeFileSync(wallFile, JSON.stringify({ title: "Wall", url: `${feeds.url}/wall.xml`, no_title: true }))
      await d.drr("feed", "apply", "-f", wallFile)
      // News is left untagged → its desk stays empty/hidden.
      await d.drr("feed", "add", "-t", "News", "-u", `${feeds.url}/news.xml`)
      await d.drr("fetch")
      rmSync(applyDir, { recursive: true, force: true })

      browser = await launchBrowser()
   })

   // Reading marks articles read on the server, which every case shares.
   beforeEach(() => api(d).reset())

   afterAll(async () => {
      await browser?.close()
      await d?.stop()
      await feeds?.close()
   })

   const open = () => openPage(browser, baseUrl, { wait: waitList })

   it("hides the heading and keeps the ↗ permalink for a titleless feed", async () => {
      const [page, close] = await open()
      try {
         await clickRow(page, "micro title 0")
         await waitReader(page)
         // The reader is flagged titleless: the <h1> heading is hidden…
         expect(await $hasTitleless(page)).toBe(true)
         expect(await $titleVisible(page)).toBe(false)
         // …the masthead row (its source · date kicker) stays, and the ↗ beside
         // it points at the article link.
         expect(await $rowVisible(page)).toBe(true)
         expect(await $rowHref(page)).toBe("http://example.com/micro/0")
         // The desk shows the feed's tag (as a hashtag) above the byline.
         expect(await $deskVisible(page)).toBe(true)
         expect(await $deskText(page)).toBe("#updates")
         // The article's actions stay on the kicker's line (D97 addendum 2),
         // right of the date, outside the permalink, and a click there is theirs.
         const m = await page.evaluate(() => {
            const r = (s: string) => document.querySelector(s)!.getBoundingClientRect()
            const kicker = r(".srr-kicker")
            const mid = (b: DOMRect) => Math.round(b.top + b.height / 2)
            const keep = r(".srr-keep-unread")
            const save = r(".srr-save")
            const hit = (b: DOMRect) => document.elementFromPoint(b.left + b.width / 2, b.top + b.height / 2)
            return {
               mids: [mid(kicker), mid(r(".srr-keep-unread-icon")), mid(r(".srr-save-icon"))],
               order: r(".srr-date").right <= keep.left && keep.right <= save.left,
               inLink: !!document.querySelector(".srr-title-row :is(.srr-keep-unread, .srr-save)"),
               hits: [!!hit(keep)?.closest(".srr-keep-unread"), !!hit(save)?.closest(".srr-save")],
            }
         })
         expect(new Set(m.mids).size, `on the kicker's line (${m.mids})`).toBe(1)
         expect(m).toMatchObject({ order: true, inLink: false, hits: [true, true] })
      } finally {
         await close()
      }
   })

   it("lands a taller-than-viewport titleless article at the top with the controls full size", async () => {
      const [page, close] = await open()
      try {
         await clickRow(page, "wall title 0")
         await waitReader(page)
         // The article must be tall enough that focusing it CAN scroll — the
         // regression's precondition (content bottom below the viewport).
         const tall = await page.evaluate(
            () => document.querySelector(".srr-content")!.getBoundingClientRect().bottom > window.innerHeight,
         )
         expect(tall).toBe(true)
         // Let the render's focus and any scroll event it queued land.
         await page.evaluate(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))))
         // The reader lands at the very top (masthead visible)…
         expect(await page.evaluate(() => window.scrollY)).toBe(0)
         // …and the phantom downward scroll hasn't compacted the reader's
         // floating controls (D97): back still floats beside the lane.
         const compact = await page.evaluate(() => document.body.classList.contains("srr-reader-compact"))
         expect(compact).toBe(false)
      } finally {
         await close()
      }
   })

   // Review focus 2 (D97): an article's last line scrolls fully clear of the
   // floating capsules — on the phone, where the window scrolls the reader
   // under the whole row (back · lane · Next), and in split, under the
   // reading group. The wall is taller than either viewport, so its end is
   // reached only by scrolling, and without the reader's bottom reserve its
   // last line would end under the capsules. At the end the controls are full
   // size again (the last stretch restores them): the band at its tallest.
   it("an article's last line scrolls clear of the floating controls, on the phone and in split", async () => {
      const passes = [
         { viewport: { width: 420, height: 800 }, scope: ".srr-toolbar" },
         { viewport: { width: 1280, height: 800 }, scope: ".srr-tb-reader" },
      ]
      for (const { viewport, scope } of passes) {
         await api(d).reset() // the pass before read the wall, and the list shows unread only
         const [page, close] = await openPage(browser, baseUrl, { viewport, wait: waitList })
         try {
            await clickRow(page, "wall title 0")
            await waitReader(page)
            await page.evaluate(() => window.scrollTo(0, document.scrollingElement!.scrollHeight))
            await frames(page, 4)
            // Full size at the end (no compact class), and their restore played out.
            await page.waitForFunction(() => !document.body.classList.contains("srr-reader-compact"), {
               timeout: 20_000,
            })
            await waitControlsStill(page)
            const m = await page.evaluate(() => ({
               y: scrollY,
               max: document.scrollingElement!.scrollHeight - innerHeight,
               last: document.querySelector(".srr-content")!.lastElementChild!.getBoundingClientRect().bottom,
            }))
            expect(m.y, `scrolled at ${viewport.width}px`).toBeGreaterThan(0)
            expect(Math.abs(m.y - m.max), `at the end at ${viewport.width}px`).toBeLessThanOrEqual(1)
            const top = await $controlsTop(page, scope)
            expect(top, `the capsules measured at ${viewport.width}px`).toBeLessThan(viewport.height)
            expect(m.last, `the last line (${m.last}) clear of the capsules (${top})`).toBeLessThanOrEqual(top + 0.5)
         } finally {
            await close()
         }
      }
   })

   // The list clamps every title to two lines, but a search hit's <mark> is the
   // only thing on screen that says WHY the row matched — so a hit whose term sits
   // past line two must not have it clipped away. Phone width, where two lines
   // hold the least. The search is entered by hash, the path where the bar's
   // body.srr-searching only arrives after the build has measured its rows.
   it("search shows a long title's matched term past the two-line clamp", async () => {
      await withPage(browser, async (page) => {
         await page.setViewport({ width: 375, height: 800 })
         await page.goto(baseUrl, { waitUntil: "load" })
         await waitList(page)
         // The ordinary list keeps the clamp: the long title overflows its box.
         const overflows = await page.$$eval(
            ".srr-list a.srr-row .srr-row-title",
            (els, t) => {
               const e = els.find((x) => x.textContent === t)!
               return e.scrollHeight > e.clientHeight
            },
            LONG_TITLE,
         )
         expect(overflows).toBe(true)

         await page.goto(`${baseUrl}#!q%3Azeppelin`, { waitUntil: "load" })
         await page.waitForSelector(".srr-list a.srr-row .srr-row-title mark", { timeout: 20000 })
         await waitList(page)
         const box = await page.$eval(".srr-list a.srr-row .srr-row-title mark", (m) => {
            const row = m.closest("a.srr-row") as HTMLElement
            const title = m.closest(".srr-row-title")!.getBoundingClientRect()
            const mark = m.getBoundingClientRect()
            const cs = getComputedStyle(row)
            const chrome = ["paddingTop", "paddingBottom", "borderTopWidth", "borderBottomWidth"] as const
            return {
               text: m.textContent,
               markTop: mark.top,
               markBottom: mark.bottom,
               titleTop: title.top,
               titleBottom: title.bottom,
               rowBottom: row.getBoundingClientRect().bottom,
               // What pinHeights reserved for the row when it was skipped, against
               // the content box it really renders at.
               pinned: parseFloat(row.style.getPropertyValue("contain-intrinsic-size").split(" ").pop() ?? ""),
               content: row.offsetHeight - chrome.reduce((n, k) => n + parseFloat(cs[k]), 0),
            }
         })
         expect(box.text).toBe("zeppelin")
         // Inside the title's own (overflow-clipping) box, and so inside the row.
         expect(box.markTop).toBeGreaterThanOrEqual(box.titleTop)
         expect(box.markBottom).toBeLessThanOrEqual(box.titleBottom)
         expect(box.markBottom).toBeLessThanOrEqual(box.rowBottom)
         // A search row is as tall as its title, so its reserved height must be
         // the one it renders at: a mismatch is the offscreen-row correction that
         // shoves the viewport when the row scrolls back in (see pinHeights).
         expect(box.pinned).toBeCloseTo(box.content, 0)
      })
   })

   it("keeps the heading AND offers the ↗ permalink for an ordinary feed", async () => {
      const [page, close] = await open()
      try {
         await clickRow(page, "news title 0")
         await waitReader(page)
         expect(await $hasTitleless(page)).toBe(false)
         expect(await $titleVisible(page)).toBe(true)
         expect(await $titleText(page)).toBe("news title 0")
         // The ↗ is there on ordinary feeds too, pointing at the article.
         expect(await $rowHref(page)).toBe("http://example.com/news/0")
         // News is untagged → the desk stays hidden.
         expect(await $deskVisible(page)).toBe(false)
      } finally {
         await close()
      }
   })
})

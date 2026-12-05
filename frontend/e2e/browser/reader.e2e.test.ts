// The reader's UX over the read API, in headless Chrome against `drr serve`
// (ported from srr's reader.e2e at drr-fork-point; plan 5k, step-5 design
// §13.4). It proves the build, app.ts's render, hash routing (list home and
// reader drill-down), the keyboard, the list's anchoring and selection, search
// and ★ Saved — end to end, over the real handlers.
//
// What changed from srr: a lane opens at the SERVER's first unread (at=
// first_unread), not at a device frontier; the boot asks for the state and one
// list page and nothing else (srr's "db.gz head, no data/ pack" case); a search
// walks its hits in the order the server answered (D31; newest first, D87: →
// is the next older match); ★ Saved and the read flags live on the server.
// srr's service-worker cases are offline.e2e's and instance.e2e's now (plan
// 5k.5); the pin cases went with the filter pins (D34).
import type { Browser, Page } from "puppeteer"
import { afterAll, beforeAll, beforeEach, describe, expect, it } from "vitest"

import { startDrr, type DrrServe } from "../drr-serve"
import { nItems, pubDate, rssFeed } from "../fixtures"
import { feedServer, type FeedServer } from "../harness"
import { $rowTitles, $rowTop, launchBrowser, waitList, waitReader, waitTitle, withPage } from "./helpers"
import {
   $controlsTop,
   api,
   drain,
   fetchInTurn,
   mark,
   openLaneSheet,
   openPage,
   openSettings,
   since,
   sleep,
   waitFlag,
} from "./kit"

// Tagged 6-article store. Feeds seeded in turn (fetchInTurn, D75) → ids: news0,news1 (0,1)
// · tech0,tech1 (2,3) · sport0,sport1 (4,5). Latest = sport1.
const news = nItems(2, "news", 0)
const tech = nItems(2, "tech", 10)
const sport = nItems(2, "sport", 20)

const $title = (p: Page) => p.$eval(".srr-title", (e) => e.textContent)
const $content = (p: Page) => p.$eval(".srr-content", (e) => e.textContent ?? "")
// The article's permalink: the ↗ on the kicker line (D132); the headline row is text.
const $link = (p: Page) => p.$eval(".srr-open-original", (e) => e.getAttribute("href"))
const $nextDisabled = (p: Page) => p.$eval(".srr-next", (e) => (e as HTMLButtonElement).disabled)
const $popupOpen = (p: Page) => p.$eval(".srr-popup", (e) => (e as HTMLDialogElement).open)

// Title of the list's currently selected (highlighted) row, or null if none.
const $currentTitle = (p: Page) =>
   p.$$eval(".srr-list a.srr-row", (els) => {
      const row = els.find((e) => e.classList.contains("srr-row-current"))
      return row?.querySelector(".srr-row-title")?.textContent ?? null
   })
// Wait until the selected (.srr-row-current) row's title matches.
const waitCurrent = (p: Page, t: string) =>
   p.waitForFunction(
      (want) => {
         const row = [...document.querySelectorAll(".srr-list a.srr-row")].find((e) =>
            e.classList.contains("srr-row-current"),
         )
         return (row?.querySelector(".srr-row-title")?.textContent ?? null) === want
      },
      { timeout: 20000 },
      t,
   )

// The app has booted into EITHER surface (used where the surface is irrelevant).
const waitBoot = (p: Page) =>
   p.waitForFunction(
      () =>
         (document.querySelector(".srr-title")?.textContent?.length ?? 0) > 0 ||
         (document.querySelector(".srr-list a.srr-row") != null &&
            document.querySelector(".srr-list a.srr-row.srr-row-skeleton") == null),
      { timeout: 20000 },
   )

// Open the lane sheet and press its ★ (the saved lane as a toggle, D83):
// the panel stays open, so close it before reading the list underneath.
async function pickSaved(page: Page): Promise<void> {
   await openLaneSheet(page)
   await page.waitForSelector(".srr-picker .srr-picker-saved:not([hidden])", { timeout: 20000 })
   await page.click(".srr-picker .srr-picker-saved")
   await page.waitForFunction(
      () => document.querySelector(".srr-picker-saved")?.getAttribute("aria-pressed") === "true",
      {
         timeout: 20000,
      },
   )
   await page.keyboard.press("Escape")
   await page.waitForFunction(() => (document.querySelector(".srr-picker") as HTMLElement).hidden)
   await waitList(page)
}

describe("browser: the reader over the read API", () => {
   let d: DrrServe
   let feeds: FeedServer
   let browser: Browser

   beforeAll(async () => {
      d = await startDrr()
      feeds = await feedServer({
         "/news.xml": rssFeed("News", news),
         "/tech.xml": rssFeed("Tech", tech),
         "/sport.xml": rssFeed("Sport", sport),
      })
      await d.drr("feed", "add", "-t", "News", "-g", "world", "-u", `${feeds.url}/news.xml`)
      await d.drr("feed", "add", "-t", "Tech", "-g", "world", "-u", `${feeds.url}/tech.xml`)
      await d.drr("feed", "add", "-t", "Sport", "-g", "play", "-u", `${feeds.url}/sport.xml`)
      await fetchInTurn(d, 3)
      browser = await launchBrowser()
   })

   // Reading marks articles read on the server, which every case shares.
   beforeEach(() => api(d).reset())

   afterAll(async () => {
      await browser?.close()
      await d?.stop()
      await feeds?.close()
   })

   const open = (hash = "") => openPage(browser, d.baseUrl + hash, { wait: waitBoot })

   it("boots into the list, newest-first", async () => {
      const [page, close] = await open()
      try {
         await waitList(page)
         // The list IS home: no article is shown until a row is tapped.
         expect(await page.$eval(".srr-reader", (e) => (e as HTMLElement).hidden)).toBe(true)
         expect(await $rowTitles(page)).toEqual([
            "sport title 1",
            "sport title 0",
            "tech title 1",
            "tech title 0",
            "news title 1",
            "news title 0",
         ])
         // Nothing read on the server → every row unread.
         expect(
            await page.$$eval(".srr-list a.srr-row", (els) => els.every((e) => e.classList.contains("srr-row-unread"))),
         ).toBe(true)
      } finally {
         await close()
      }
   })

   it("opens an article from the list, navigates with the keyboard, and returns", async () => {
      const [page, close] = await open()
      try {
         await waitList(page)
         // Tap the top row (latest) → reader.
         await page.click(".srr-list a.srr-row")
         await waitReader(page)
         expect(await $title(page)).toBe("sport title 1")
         expect(await $content(page)).toContain("sport body 1")
         expect(await $link(page)).toBe("http://example.com/sport/1")
         expect(await $popupOpen(page)).toBe(false)

         await page.keyboard.press("ArrowLeft")
         await waitTitle(page, "sport title 0")
         await page.keyboard.press("ArrowLeft")
         await waitTitle(page, "tech title 1")

         // Back to the list via the back capsule.
         await page.click(".srr-back")
         await waitList(page)
         expect(await page.$eval(".srr-reader", (e) => (e as HTMLElement).hidden)).toBe(true)
      } finally {
         await close()
      }
   })

   // On the LIST, the same A/D and ←/→ keys that step prev/next in the reader move
   // the highlighted SELECTION (.srr-row-current) through the feed WITHOUT opening
   // it: A/← to the older neighbor (the row below, newest-first), D/→ to the newer
   // (the row above) — so the same key reaches the same article on both surfaces.
   it("steps the list selection with the reader's prev/next keys", async () => {
      const [page, close] = await open()
      try {
         await page.setViewport({ width: 500, height: 600 }) // tall enough for all 6 rows
         await waitList(page)
         // [ALL] opens at its first unread — nothing read, so the oldest article.
         await waitCurrent(page, "news title 0")

         // D / → step to the NEWER neighbor (up the newest-first list).
         await page.keyboard.press("d")
         await waitCurrent(page, "news title 1")
         await page.keyboard.press("ArrowRight")
         await waitCurrent(page, "tech title 0")

         // A / ← step back to the OLDER neighbor (down).
         await page.keyboard.press("ArrowLeft")
         await waitCurrent(page, "news title 1")
         await page.keyboard.press("a")
         await waitCurrent(page, "news title 0")

         // Exactly one row is ever highlighted, and the reader never opened.
         expect(await page.$$eval(".srr-list a.srr-row-current", (e) => e.length)).toBe(1)
         expect(await page.$eval(".srr-reader", (e) => (e as HTMLElement).hidden)).toBe(true)
      } finally {
         await close()
      }
   })

   // Stepping the selection DOWN (older) must keep the highlighted row clear of
   // the floating controls at the bottom of the viewport (D97) — otherwise the
   // row you just selected is parked behind the capsules and you can't see it.
   it("keeps the downward-stepped selection above the floating controls", async () => {
      const [page, close] = await open()
      try {
         // Short viewport so stepping to the oldest row must scroll the list and
         // could collide with the capsules.
         await page.setViewport({ width: 500, height: 320 })
         await waitList(page)
         await waitCurrent(page, "news title 0") // opens at the first unread, selected
         // Climb to the newest, then step back DOWN to the oldest so the final
         // downward step has to scroll the list toward the capsules.
         for (let i = 0; i < 5; i++) await page.keyboard.press("d") // newer ×5 → the newest row
         await waitCurrent(page, "sport title 1")
         for (let i = 0; i < 5; i++) await page.keyboard.press("a") // older ×5 → the oldest row
         await waitCurrent(page, "news title 0")
         // The selected row sits ENTIRELY above the capsules' top edge. The
         // layer (.srr-toolbar) is invisible and its phone segments have no box,
         // so the edge is the capsules' own ($controlsTop).
         const r = await page.evaluate(() => {
            const row = [...document.querySelectorAll(".srr-list a.srr-row")].find((e) =>
               e.classList.contains("srr-row-current"),
            )!
            const b = row.getBoundingClientRect()
            return { top: b.top, bottom: b.bottom }
         })
         const top = await $controlsTop(page)
         expect(top, "the capsules measured").toBeLessThan(320)
         expect(r.top, "the row on screen").toBeGreaterThanOrEqual(0)
         expect(r.bottom, `the row (${r.bottom}) above the capsules (${top})`).toBeLessThanOrEqual(top + 0.5)
      } finally {
         await close()
      }
   })

   // Stepping past the start/end of the list can't move — instead the current row
   // gets a directional "bump" so the boundary is clear, not a dropped key.
   it("bumps the current row when stepping past the oldest end", async () => {
      const [page, close] = await open()
      try {
         await waitList(page)
         await waitCurrent(page, "news title 0") // opens at the oldest end, selected
         // Already at the oldest — one more older step can't advance; the row takes the down-bump cue.
         await page.keyboard.press("a")
         await page.waitForFunction(
            () => {
               const row = [...document.querySelectorAll(".srr-list a.srr-row")].find((e) =>
                  e.classList.contains("srr-row-current"),
               )
               return !!row && row.classList.contains("srr-row-bump-down")
            },
            { timeout: 5000 },
         )
         expect(await $currentTitle(page)).toBe("news title 0") // selection held at the edge
      } finally {
         await close()
      }
   })

   // The list is a bidirectional infinite window anchored at the reader's
   // position: returning from the reader drops you back at the article you were
   // reading — CENTERED in the viewport and highlighted (.srr-row-current) — with
   // newer ("next") articles loaded ABOVE it and older ones below.
   it("centers + highlights the article you were reading, newer above / older below", async () => {
      const [page, close] = await open()
      try {
         // A short viewport so this 6-row store is taller than the fold — only
         // then is there room above AND below the anchor to actually center it.
         await page.setViewport({ width: 500, height: 140 })
         await waitList(page)
         await page.click(".srr-list a.srr-row") // top row = sport title 1 (newest)
         await waitReader(page)
         expect(await $title(page)).toBe("sport title 1")
         // Step older (prev) into the middle of the feed.
         await page.keyboard.press("ArrowLeft")
         await waitTitle(page, "sport title 0")
         await page.keyboard.press("ArrowLeft")
         await waitTitle(page, "tech title 1")
         await page.keyboard.press("ArrowLeft")
         await waitTitle(page, "tech title 0")

         // Return to the list — it re-anchors at the article we were reading,
         // centered in the viewport (the row's midpoint near the viewport center).
         await page.click(".srr-back")
         await waitList(page)
         await page.waitForFunction(
            () => {
               const row = [...document.querySelectorAll(".srr-list a.srr-row")].find(
                  (e) => e.querySelector(".srr-row-title")?.textContent === "tech title 0",
               )
               if (!row) return false
               const r = row.getBoundingClientRect()
               return Math.abs(r.top + r.height / 2 - window.innerHeight / 2) <= 3
            },
            { timeout: 20000 },
         )
         // The anchored row carries the current-article highlight.
         const anchorIsCurrent = await page.$$eval(".srr-list a.srr-row", (els) => {
            const row = els.find((e) => e.querySelector(".srr-row-title")?.textContent === "tech title 0")
            return row?.classList.contains("srr-row-current") ?? false
         })
         expect(anchorIsCurrent).toBe(true)
         // Newer ("next") articles are loaded ABOVE the anchor...
         const anchorTop = (await $rowTop(page, "tech title 0"))!
         expect(await $rowTop(page, "sport title 1")).toBeLessThan(anchorTop)
         expect(await $rowTop(page, "tech title 1")).toBeLessThan(anchorTop)
         // ...and older ones are BELOW it.
         expect(await $rowTop(page, "news title 0")).toBeGreaterThan(anchorTop)
      } finally {
         await close()
      }
   })

   // A lane opens at the SERVER's first unread (at=first_unread, spec §4.2):
   // with news title 0 read elsewhere, "world" opens at news title 1 — not at
   // its oldest article — and selects it. The unread-only view holds only the
   // unread three.
   it("a lane opens at its first unread on the server, selected", async () => {
      await api(d).read([0], true)
      const at = mark(d)
      const [page, close] = await open("#!world")
      try {
         await waitList(page)
         await waitCurrent(page, "news title 1")
         expect(await $rowTitles(page)).toEqual(["tech title 1", "tech title 0", "news title 1"])
         expect(since(d, at, /^GET \/api\/list\?lane=t%3Aworld&unread=1&at=first_unread&i=[0-9a-f]+$/)).toHaveLength(1)
         // The selected row is fully on screen: under the top edge and clear of
         // the capsules' top edge (D97).
         const r = await page.evaluate(() => {
            const row = [...document.querySelectorAll(".srr-list a.srr-row")].find((e) =>
               e.classList.contains("srr-row-current"),
            )!
            const b = row.getBoundingClientRect()
            return { top: b.top, bottom: b.bottom }
         })
         const top = await $controlsTop(page)
         expect(Number.isFinite(top), "the capsules measured").toBe(true)
         expect(r.top).toBeGreaterThanOrEqual(0)
         expect(r.bottom, `the row (${r.bottom}) above the capsules (${top})`).toBeLessThanOrEqual(top + 0.5)
      } finally {
         await close()
      }
   })

   it("deep-links to an article id (reader)", async () => {
      const [page, close] = await open("#2")
      try {
         await waitReader(page)
         await waitTitle(page, "tech title 0")
         expect(await $content(page)).toContain("tech body 0")
         expect(await $link(page)).toBe("http://example.com/tech/0")
      } finally {
         await close()
      }
   })

   it("deep-links to a filtered list (#!tag)", async () => {
      const [page, close] = await open("#!world")
      try {
         await waitList(page)
         // world = News + Tech, newest-first; Sport excluded.
         expect(await $rowTitles(page)).toEqual(["tech title 1", "tech title 0", "news title 1", "news title 0"])
      } finally {
         await close()
      }
   })

   it("filters to a tag and traverses only that subset in the reader", async () => {
      const [page, close] = await open("#0!world")
      try {
         await waitReader(page)
         await waitTitle(page, "news title 0")
         const titles = [await $title(page)]
         while (!(await $nextDisabled(page))) {
            const before = await $title(page)
            await page.keyboard.press("ArrowRight")
            await page.waitForFunction(
               (b) => document.querySelector(".srr-title")?.textContent !== b,
               { timeout: 20000 },
               before,
            )
            titles.push(await $title(page))
         }
         expect(titles).toEqual(["news title 0", "news title 1", "tech title 0", "tech title 1"])
      } finally {
         await close()
      }
   })

   // Search drives the MAIN list (no dropdown): `/` opens the pinned bar, the
   // query rides in the #!q:… hash, and the hits render as ordinary rows in the
   // SERVER's order — newest first (D31, D87). This asserts "the server's
   // order is the display order". The reader then walks the hits in that
   // order: → is the next older match.
   it("search renders the server's hits in its order, and the reader walks them in that order", async () => {
      const [page, close] = await open()
      try {
         await waitList(page)
         await page.keyboard.press("/")
         await page.waitForFunction(() => document.body.classList.contains("srr-searching"), { timeout: 20000 })
         expect(await page.$eval(".srr-searchbar .srr-search-icon", (e) => e.tagName)).toBe("SPAN")
         await page.type(".srr-search-input", "tech")
         await page.waitForFunction(
            () => {
               const t = [...document.querySelectorAll(".srr-list a.srr-row .srr-row-title")].map((e) => e.textContent)
               return t.length === 2 && t.every((x) => (x ?? "").includes("tech"))
            },
            { timeout: 20000 },
         )
         const hits = (
            await api(d).list([
               ["lane", "search"],
               ["q", "tech"],
               ["unread", "0"],
               ["at", "newest"],
            ])
         ).cards.map((c) => c.t)
         expect(await $rowTitles(page)).toEqual(hits)
         expect(await page.evaluate(() => location.hash)).toContain("q")
         // Tapping the newest match opens the reader; → steps to the next one.
         await page.click(".srr-list a.srr-row")
         await waitReader(page)
         expect(await $title(page)).toBe(hits[0])
         await page.keyboard.press("ArrowRight")
         await waitTitle(page, hits[1])
      } finally {
         await close()
      }
   })

   // The boot asks for the state and the landing page — nothing else — and an
   // article is requested when it is opened (srr's "rows from the db.gz head,
   // no data/ pack until a row is opened", on the read API).
   it("a list boot asks for the state and one page only; opening a row asks for that article", async () => {
      const at = mark(d)
      const [page, close] = await openPage(browser, d.baseUrl, { wait: waitList })
      try {
         const apiCalls = () =>
            since(d, at, /^\w+ \/api\//).map((e) => `${e.method} ${e.url.replace(/[?&]i=[0-9a-f]+$/, "")}`)
         expect(apiCalls()).toEqual(["GET /api/state", "GET /api/list?lane=all&unread=1&at=first_unread"])
         await page.click(".srr-list a.srr-row")
         await waitReader(page)
         expect(await $title(page)).toBe("sport title 1")
         expect(apiCalls()).toContain("GET /api/article/5")
      } finally {
         await close()
      }
   })

   // ★ Saved lives on the server: the reader's ★ toggle queues POST /api/saved,
   // the "★ Saved" lane shows exactly that set, and a reload re-enters it from
   // the #!~saved hash with the set the server holds.
   it("saves an article, lists it under ★ Saved, and persists across reload", async () => {
      const [page, close] = await open()
      try {
         await waitList(page)
         await page.click(".srr-list a.srr-row")
         await waitReader(page)
         expect(await $title(page)).toBe("sport title 1")
         await page.keyboard.press("b")
         await page.waitForFunction(() => document.querySelector(".srr-save")?.classList.contains("srr-saved"), {
            timeout: 20000,
         })
         expect(await page.$eval(".srr-save", (e) => e.getAttribute("aria-pressed"))).toBe("true")
         await drain(page)
         expect((await api(d).state()).saved).toEqual([5])

         await page.click(".srr-back")
         await waitList(page)
         await pickSaved(page)
         expect(await page.$eval(".srr-picker", (e) => (e as HTMLElement).hidden)).toBe(true)
         await page.waitForFunction(() => document.querySelectorAll(".srr-list a.srr-row").length === 1, {
            timeout: 20000,
         })
         expect(await $rowTitles(page)).toEqual(["sport title 1"])
         expect(await page.$eval(".srr-list a.srr-row", (e) => e.classList.contains("srr-row-saved"))).toBe(true)
         expect(await page.evaluate(() => location.hash)).toBe("#!~saved")

         await page.reload({ waitUntil: "load" })
         await waitList(page)
         await page.waitForFunction(() => document.querySelectorAll(".srr-list a.srr-row").length === 1, {
            timeout: 20000,
         })
         expect(await $rowTitles(page)).toEqual(["sport title 1"])
      } finally {
         await close()
      }
   })

   // The article's actions on its kicker line (D97 addendum 2), right of the
   // date: Keep unread, ★ and the ↗ permalink (D132), the kicker sitting
   // right on the headline, which is plain text. Keep unread is the article's read flag as
   // a toggle: the landing read it, a press keeps it unread on the server
   // (once the outbox flushes) and reads pressed, a press again reads it. ★
   // beside it saves the article, and the ★ Saved lane lists it.
   it("Keep unread, ★ and ↗ on the kicker line: kept unread on the server, read again, and saved", async () => {
      const [page, close] = await open()
      const keepPressed = (want: string) =>
         page.waitForFunction(
            (w) => document.querySelector(".srr-keep-unread")?.getAttribute("aria-pressed") === w,
            { timeout: 20000 },
            want,
         )
      try {
         await waitList(page)
         await page.click(".srr-list a.srr-row")
         await waitReader(page)
         expect(await $title(page)).toBe("sport title 1")
         const id = await api(d).idOf("sport title 1")
         await drain(page)
         await waitFlag(d, id, true) // the landing read it
         await keepPressed("false")
         expect(await page.$eval(".srr-keep-unread", (e) => (e as HTMLButtonElement).disabled)).toBe(false)
         const g = await page.evaluate(() => {
            const r = (s: string) => document.querySelector(s)!.getBoundingClientRect()
            const mid = (b: DOMRect) => Math.round(b.top + b.height / 2)
            const [kicker, keep, save, open] = [
               ".srr-kicker",
               ".srr-keep-unread",
               ".srr-save",
               ".srr-open-original",
            ].map(r)
            const icons = [".srr-keep-unread-icon", ".srr-save-icon", ".srr-open-original-icon"].map(r)
            const title = r(".srr-title")
            const below = (b: DOMRect, i: DOMRect) =>
               document.elementFromPoint(i.left + i.width / 2, i.top + i.height / 2 + 12)
            return {
               mids: [mid(kicker), ...icons.map(mid)],
               glyphs: [".srr-keep-unread-icon", ".srr-save-icon", ".srr-open-original-icon"].map((q) =>
                  Math.round(parseFloat(getComputedStyle(document.querySelector(q)!).width)),
               ),
               cols: [keep, save, open].map((b) => Math.round(b.width)),
               above: Math.round(icons[0].top + icons[0].height / 2 - keep.top),
               bottom: Math.round((open.bottom - title.top) * 10) / 10,
               order: r(".srr-date").right <= keep.left && keep.right <= save.left && save.right <= open.left,
               right: Math.round(kicker.right - open.right),
               belowTitle: Math.max(keep.bottom, save.bottom, open.bottom) <= title.top + 0.5,
               gap: Math.round((title.top - kicker.bottom) * 10) / 10,
               inLink: !!document.querySelector("a.srr-title-row, .srr-title-row :is(a, button)"),
               open: document.querySelector(".srr-open-original")!.getAttribute("href"),
               // A click 12px under each glyph is still its button's.
               low: [
                  !!below(keep, icons[0])?.closest(".srr-keep-unread"),
                  !!below(save, icons[1])?.closest(".srr-save"),
                  !!below(open, icons[2])?.closest(".srr-open-original"),
               ],
            }
         })
         // A computer's actions are no smaller than a phone's glyphs (D132): 20px
         // icons on the kicker's line, each in a 40px column from 20px above the
         // glyph down to the headline's top, never into it.
         expect(new Set(g.mids).size, `on the kicker's line (${g.mids})`).toBe(1)
         expect(g.glyphs, "20px glyphs").toEqual([20, 20, 20])
         expect(g.cols, "40px columns").toEqual([40, 40, 40])
         expect(g.above, "20px above the glyph").toBe(20)
         expect(g.bottom, "ending at the headline's top").toBeCloseTo(0, 0)
         expect(g).toMatchObject({ order: true, right: 0, belowTitle: true, inLink: false, low: [true, true, true] })
         expect(g.gap, "the kicker right on the headline").toBeCloseTo(6.4, 0)
         expect(g.open).toBe("http://example.com/sport/1")
         // The pointer over one tints a 30px circle round its glyph, clear of the headline.
         await page.hover(".srr-save-icon")
         const tint = await page.waitForFunction(
            () => {
               const svg = document.querySelector(".srr-save-icon")!
               const bg = getComputedStyle(svg).backgroundColor
               if (bg === "rgba(0, 0, 0, 0)" || bg === "transparent") return null
               const b = svg.getBoundingClientRect()
               return {
                  w: Math.round(b.width),
                  h: Math.round(b.height),
                  clear: b.bottom <= document.querySelector(".srr-title")!.getBoundingClientRect().top,
               }
            },
            { timeout: 5000 },
         )
         expect(await tint.jsonValue()).toEqual({ w: 30, h: 30, clear: true })

         await page.click(".srr-keep-unread")
         await keepPressed("true")
         await drain(page)
         await waitFlag(d, id, false)

         await page.click(".srr-keep-unread")
         await keepPressed("false")
         await drain(page)
         await waitFlag(d, id, true)

         await page.click(".srr-save")
         await page.waitForFunction(() => document.querySelector(".srr-save")?.classList.contains("srr-saved"), {
            timeout: 20000,
         })
         expect(await page.$eval(".srr-save", (e) => e.getAttribute("aria-pressed"))).toBe("true")
         await drain(page)
         expect((await api(d).state()).saved).toEqual([id])
         await page.click(".srr-back")
         await waitList(page)
         await pickSaved(page)
         await page.waitForFunction(() => document.querySelectorAll(".srr-list a.srr-row").length === 1, {
            timeout: 20000,
         })
         expect(await $rowTitles(page)).toEqual(["sport title 1"])
      } finally {
         await close()
      }
   })

   // ★ Saved is a save-ordered queue (spec §4.2, §5.3): a new save appends, so
   // the list reads in SAVE order, newest save on top — not by article id.
   it("orders the ★ Saved view by save time (appended), not by id", async () => {
      const [page, close] = await open()
      try {
         await waitList(page)
         await page.click(".srr-list a.srr-row") // the newest article, first
         await waitReader(page)
         expect(await $title(page)).toBe("sport title 1")
         await page.keyboard.press("b")
         await page.waitForFunction(() => document.querySelector(".srr-save")?.classList.contains("srr-saved"), {
            timeout: 20000,
         })
         await page.click(".srr-back")
         await waitList(page)

         const rows = await page.$$(".srr-list a.srr-row") // the oldest article, second
         await rows[rows.length - 1].click()
         await waitReader(page)
         expect(await $title(page)).toBe("news title 0")
         await page.keyboard.press("b")
         await page.waitForFunction(() => document.querySelector(".srr-save")?.classList.contains("srr-saved"), {
            timeout: 20000,
         })

         await page.click(".srr-back")
         await waitList(page)
         await pickSaved(page)
         await page.waitForFunction(() => document.querySelectorAll(".srr-list a.srr-row").length === 2, {
            timeout: 20000,
         })
         expect(await $rowTitles(page)).toEqual(["news title 0", "sport title 1"])
         await drain(page)
         expect((await api(d).state()).saved).toEqual([5, 0])
      } finally {
         await close()
      }
   })

   // ★ is a modifier on the lane (D84): pressed on a feed lane it opens THAT
   // lane's saved set — the hash `#!~saved+<feed id>`, the lane capsule "★ <feed>",
   // the list only that feed's saves, the other feeds' left out — and pressed
   // again it returns to the lane it scoped. The panel stays open across both
   // presses (D83), so the list is read with it closed.
   it("★ on a feed lane scopes the saved set to that feed, and again returns to the lane", async () => {
      await api(d).save(5, true) // sport title 1 (feed 2)
      await api(d).save(0, true) // news title 0 (feed 0)
      const [page, close] = await open("#!2") // the Sport lane
      try {
         await waitList(page)
         expect(await page.$eval(".srr-lane-label", (e) => e.textContent)).toBe("Sport")
         await openLaneSheet(page)
         await page.waitForSelector(".srr-picker .srr-picker-saved:not([hidden])", { timeout: 20000 })
         await page.click(".srr-picker .srr-picker-saved")
         await page.waitForFunction(
            () => document.querySelector(".srr-picker-saved")?.getAttribute("aria-pressed") === "true",
            { timeout: 20000 },
         )
         expect(await page.evaluate(() => location.hash)).toBe("#!~saved+2")
         expect(await page.$eval(".srr-picker", (e) => (e as HTMLElement).hidden)).toBe(false)
         expect(await page.$eval(".srr-lane-label", (e) => e.textContent)).toBe("★ Sport")
         await page.keyboard.press("Escape")
         await page.waitForFunction(() => (document.querySelector(".srr-picker") as HTMLElement).hidden)
         await waitList(page)
         await page.waitForFunction(() => document.querySelectorAll(".srr-list a.srr-row").length === 1, {
            timeout: 20000,
         })
         expect(await $rowTitles(page)).toEqual(["sport title 1"]) // news title 0 is saved, but not Sport's

         // ★ again: back on the scope, the plain Sport lane.
         await openLaneSheet(page)
         await page.waitForSelector(".srr-picker .srr-picker-saved:not([hidden])", { timeout: 20000 })
         await page.click(".srr-picker .srr-picker-saved")
         await page.waitForFunction(
            () => document.querySelector(".srr-picker-saved")?.getAttribute("aria-pressed") === "false",
            { timeout: 20000 },
         )
         expect(await page.evaluate(() => location.hash)).toBe("#!2")
         expect(await page.$eval(".srr-lane-label", (e) => e.textContent)).toBe("Sport")
         await page.keyboard.press("Escape")
         await page.waitForFunction(() => (document.querySelector(".srr-picker") as HTMLElement).hidden)
         await waitList(page)
         await page.waitForFunction(() => document.querySelectorAll(".srr-list a.srr-row").length === 2, {
            timeout: 20000,
         })
         expect(await $rowTitles(page)).toEqual(["sport title 1", "sport title 0"])
      } finally {
         await close()
      }
   })

   // Installability: a linked, valid web app manifest plus the SW's fetch handler
   // are what make the reader an installable PWA. This checks the manifest contract
   // (name, deployment-relative start_url, standalone, 192+512+maskable icons) and
   // that every icon — and the apple-touch-icon for iOS — actually resolves.
   it("exposes a valid, installable web app manifest", async () => {
      const [page, close] = await open()
      try {
         const href = await page.$eval("link[rel=manifest]", (l) => (l as HTMLLinkElement).href)
         const manifest = await page.evaluate(async (u) => (await fetch(u)).json(), href)

         expect(manifest.name).toBeTruthy()
         expect(manifest.display).toBe("standalone")
         // start_url/scope are deployment-relative so the bundle works under any path.
         expect(manifest.start_url).toBe(".")
         expect(manifest.scope).toBe(".")

         // At least a 512 "any" and a 512 "maskable" icon — Chrome's install bar.
         const icons = manifest.icons as { src: string; sizes: string; purpose?: string }[]
         expect(icons.some((i) => i.sizes.includes("512") && (i.purpose ?? "any").includes("any"))).toBe(true)
         expect(icons.some((i) => (i.purpose ?? "").includes("maskable"))).toBe(true)

         // Shortcut urls resolve against the MANIFEST's url, land on the same
         // document start_url does, and keep a non-empty fragment (an empty one
         // collapses and boots wherever the user last was).
         const appUrl = new URL(manifest.start_url as string, href)
         const shortcuts = manifest.shortcuts as { name: string; url: string }[]
         expect(shortcuts.length).toBeGreaterThan(0)
         for (const s of shortcuts) {
            expect(new URL(s.url, href).pathname).toBe(appUrl.pathname)
            expect(new URL(s.url, href).hash).not.toBe("")
         }
         expect(shortcuts.some((s) => new URL(s.url, href).hash.includes("~saved"))).toBe(true)

         // Every icon src (resolved against the manifest URL) must actually load,
         // plus the iOS apple-touch-icon.
         const appleHref = await page.$eval("link[rel=apple-touch-icon]", (l) => (l as HTMLLinkElement).href)
         const urls = [...new Set(icons.map((i) => new URL(i.src, href).href)), appleHref]
         const statuses = await page.evaluate(
            (list) => Promise.all(list.map((u) => fetch(u).then((r) => r.status))),
            urls,
         )
         expect(statuses.every((s) => s === 200)).toBe(true)
      } finally {
         await close()
      }
   })

   // srr's flip of unread-only from the filter picker paged the whole archive
   // through a runaway pump; the drr list paints from the window 30 at a time,
   // and the flip, from Settings › Reading's Show read (D206), must
   // still rebuild a window near that batch, never 100 rows.
   // It adds a 100-article feed (ids 6-105, feed 3) to the shared dir and removes it after.
   it("keeps the rerender window bounded when unread-only is toggled from Settings › Reading", async () => {
      feeds.set("/bulk.xml", rssFeed("Bulk", nItems(100, "bulk", 100)))
      await d.drr("feed", "add", "-t", "Bulk", "-u", `${feeds.url}/bulk.xml`)
      await d.drr("fetch")

      try {
         await withPage(browser, async (page) => {
            await page.goto(`${d.baseUrl}#!3`, { waitUntil: "load" })
            await waitList(page)
            // The Bulk lane opens at its first unread: its oldest article.
            await waitCurrent(page, "bulk title 0")
            await openSettings(page, "reading")
            await page.waitForSelector("dialog.srr-settings .srr-set-showread", { visible: true })
            expect(await page.$eval(".srr-list", (e) => (e as HTMLElement).hidden)).toBe(false)
            // Flip "Show read" — the surface beneath rerenders in place.
            await page.click("dialog.srr-settings .srr-set-showread")
            // Give a runaway pump ample time to page the whole lane if it regressed.
            await sleep(1500)
            const rows = await page.$$eval(".srr-list a.srr-row", (els) => els.length)
            expect(rows).toBeGreaterThan(0) // it DID rerender (initial batch loaded)
            expect(rows).toBeLessThanOrEqual(45) // ~BATCH, NOT all 100
         })
      } finally {
         await d.drr("feed", "rm", "3", "--force") // the other cases' six-article dir again
      }
   })
})

// D159: a digest edition links each story to the reader's article route,
// `./#<id>`, and a tap opens that article in this page (sanitize.ts
// routeContentUrl keeps the link, handleRouteClick writes the hash). A store of
// its own, so the six-article store above keeps its lists: Stories (feed 0) is
// fetched first (ids 0, 1), then the Digest item (id 2). Its link is empty, as
// a digest edition's is, so the writer leaves the relative refs as written.
describe("browser: a digest story link (D159)", () => {
   let d: DrrServe
   let feeds: FeedServer
   let browser: Browser

   beforeAll(async () => {
      d = await startDrr()
      feeds = await feedServer({
         "/stories.xml": rssFeed("Stories", nItems(2, "story", 0)),
         "/digest.xml": rssFeed("Digest", [
            {
               title: "digest edition",
               link: "",
               guid: "digest-0",
               pubDate: pubDate(10),
               content: '<p>digest body</p><p><a href="./#1">story title 1</a> · <a href="./#0">story title 0</a></p>',
            },
         ]),
      })
      await d.drr("feed", "add", "-t", "Stories", "-u", `${feeds.url}/stories.xml`)
      await d.drr("feed", "add", "-t", "Digest", "-u", `${feeds.url}/digest.xml`)
      await fetchInTurn(d, 2)
      // The premise, stated: the stored edition carries the route as written
      // (#minify drops the quotes).
      expect(((await api(d).article(2)).body as { c: string }).c).toContain("href=./#1>")
      browser = await launchBrowser()
   })

   afterAll(async () => {
      await browser?.close()
      await d?.stop()
      await feeds?.close()
   })

   it("a digest story link opens that article in place (reader)", async () => {
      const [page, close] = await openPage(browser, d.baseUrl + "#2", { wait: waitBoot })
      try {
         await waitReader(page)
         await waitTitle(page, "digest edition")
         // Kept as the base + #id, in this tab rather than <base target=_blank>'s new one.
         const link = ".srr-content a"
         expect(await page.$eval(link, (e) => [e.getAttribute("href"), e.getAttribute("target")])).toEqual([
            d.baseUrl + "#1",
            "_self",
         ])
         // A marker the page keeps only while it is not reloaded, and whether
         // the click reached the window already claimed: the reader's handler
         // writes the hash, not the browser's own fragment navigation.
         type Probe = { __same?: number; __claimed?: boolean }
         await page.evaluate(() => {
            const w = window as unknown as Probe
            w.__same = 1
            window.addEventListener("click", (e) => (w.__claimed = e.defaultPrevented))
         })
         await page.click(link)
         await waitTitle(page, "story title 1")
         expect(await $content(page)).toContain("story body 1")
         expect(await page.evaluate(() => location.hash)).toBe("#1")
         expect(await page.evaluate(() => (window as unknown as Probe).__same)).toBe(1)
         expect(await page.evaluate(() => (window as unknown as Probe).__claimed)).toBe(true)
         expect(await page.browserContext().pages()).toHaveLength(1)
         // Back returns to the edition.
         await page.evaluate(() => history.back())
         await waitTitle(page, "digest edition")
         expect(await page.evaluate(() => location.hash)).toBe("#2")
      } finally {
         await close()
      }
   })
})

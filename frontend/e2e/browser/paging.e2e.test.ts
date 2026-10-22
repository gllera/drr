// The lane window's paging in the list (spec §5.2, §5.3; step-5 design §6.2,
// §6.3, §8.1, §13.4 "paging.e2e"; RDR-07, RDR-28). Pages of 100 cards are
// painted 30 at a time; a page is requested only when the painted rows reach
// the window's edge; a #pos far from what is resident opens a disjoint range,
// which merges with the rest as you page toward it; and a fetch commit landing
// between two page requests is picked up by paging NEWER — the viewport stays
// where it was and the arrivals pill counts what came in above it. On a phone
// the floating controls stay compact through the page-ins and trims of a
// steady scroll down (D97 follow-up).
//
// Show read is on and every article is read, so the lane opens at its newest
// card (first_unread falls back to newest) with a known resident range: the
// newest 100 ids, 150-249 over the 250 articles the file starts with. The
// commit case adds five, so the other cases read the top from the state.
import type { Browser, Page } from "puppeteer"
import { afterAll, afterEach, beforeAll, beforeEach, describe, expect, it } from "vitest"

import { startDrr, type DrrServe } from "../drr-serve"
import { nItems, rssFeed } from "../fixtures"
import { feedServer, type FeedServer } from "../harness"
import { $rowTop, launchBrowser, waitList, waitReader, waitTitle } from "./helpers"
import { $rowIds, api, frames, mark, openPage, settled, since, waitLogged } from "./kit"

const N = 250
const LIST = /^GET \/api\/list\?lane=all&unread=0&/

// Consecutive descending ids: what one contiguous range paints.
const contiguous = (ids: number[]) => ids.every((id, k) => k === 0 || id === ids[k - 1] - 1)

describe("browser: lane window paging in the list", () => {
   let d: DrrServe
   let feeds: FeedServer
   let browser: Browser

   const open = () =>
      openPage(browser, `${d.baseUrl}#!`, {
         viewport: { width: 500, height: 700 },
         storage: { "srr-unread-only": "0" },
         wait: waitList,
      })
   // Scroll the window by `dy` until `done()` holds; at most `max` steps.
   const scrollUntil = async (p: Page, dy: number, done: () => Promise<boolean>, max = 80) => {
      for (let k = 0; k < max; k++) {
         if (await done()) return
         await p.evaluate((y) => window.scrollBy(0, y), dy)
         await frames(p, 2)
      }
      throw new Error("scrolled as far as allowed without getting there")
   }

   beforeAll(async () => {
      d = await startDrr()
      feeds = await feedServer({ "/p.xml": rssFeed("Pages", nItems(N, "pages")) })
      await d.drr("feed", "add", "-t", "Pages", "-u", `${feeds.url}/p.xml`)
      await d.drr("fetch")
      browser = await launchBrowser()
   })

   beforeEach(async () => {
      const ids = (await api(d).cards()).map((c) => c.id)
      await api(d).read(ids, true)
   })
   afterEach(() => d.proxy.reset())

   afterAll(async () => {
      await browser?.close()
      await d?.stop()
      await feeds?.close()
   })

   it("pages before= only once the painted rows reach the resident edge, and the rows stay contiguous", async () => {
      const top = (await api(d).state()).last_id
      const at = mark(d)
      const [p, close] = await open()
      try {
         expect((await $rowIds(p))[0]).toBe(top)
         expect(since(d, at, LIST).map((e) => e.url.split("&i=")[0])).toEqual([
            "/api/list?lane=all&unread=0&at=first_unread",
         ])
         // Painted past the first batch but still inside the window (30 rows a
         // batch; the window holds 100): no page asked for yet.
         await scrollUntil(p, 600, async () => (await $rowIds(p)).includes(top - 60))
         expect(since(d, at, LIST).map((e) => e.url.split("&i=")[0])).toEqual([
            "/api/list?lane=all&unread=0&at=first_unread",
         ])
         await scrollUntil(p, 600, async () => (await $rowIds(p)).includes(top - 130))
         const pages = since(d, at, LIST).map((e) => e.url.split("&i=")[0])
         // The one page asked for so far starts exactly at the resident edge.
         expect(pages).toEqual([
            "/api/list?lane=all&unread=0&at=first_unread",
            `/api/list?lane=all&unread=0&before=${top - 99}`,
         ])
         expect(contiguous(await $rowIds(p))).toBe(true)
      } finally {
         await close()
      }
   })

   it("a #pos far away opens a disjoint range, which merges with the first as you page up to it", async () => {
      const top = (await api(d).state()).last_id
      const [p, close] = await open()
      try {
         const at = mark(d)
         await p.evaluate(() => (location.hash = "#20"))
         await waitReader(p)
         await waitTitle(p, "pages title 20")
         expect(since(d, at, LIST).map((e) => e.url.split("&i=")[0])).toEqual(["/api/list?lane=all&unread=0&at=20"])
         await settled(p)
         await p.click(".srr-back")
         await waitList(p)
         expect(await $rowIds(p)).toContain(20)

         // Up from 0-99: one after=99 page (100-199) reaches the resident
         // newest 100, so the rest of the way up is painted with no request.
         await scrollUntil(p, -600, async () => (await $rowIds(p)).includes(top))
         expect(since(d, at, LIST).map((e) => e.url.split("&i=")[0])).toEqual([
            "/api/list?lane=all&unread=0&at=20",
            "/api/list?lane=all&unread=0&after=99",
         ])
         expect(contiguous(await $rowIds(p))).toBe(true)
      } finally {
         await close()
      }
   })

   it("a commit landing between two page requests pages newer without moving the viewport, and the pill counts it", async () => {
      const top = (await api(d).state()).last_id
      const [p, close] = await open()
      try {
         // Hold the next page BEFORE the list asks for it, then scroll to it.
         const at = mark(d)
         const held = d.proxy.hold(/^GET \/api\/list\?lane=all&unread=0&before=/)
         await p.evaluate(() => window.scrollBy(0, 2000))
         await scrollUntil(p, 600, async () => since(d, at, new RegExp(`&before=${top - 99}&`)).length > 0)

         // The commit: five new articles (unread), while that page waits.
         feeds.set("/p.xml", rssFeed("Pages", nItems(top + 6, "pages")))
         await d.drr("fetch")
         await frames(p, 2)
         // A row on screen now, to hold still across what follows.
         const title = await p.$$eval(".srr-list a.srr-row", (els) => {
            const row = els.find((e) => {
               const r = e.getBoundingClientRect()
               return r.top >= 0 && r.bottom <= innerHeight
            })
            return row?.querySelector(".srr-row-title")?.textContent ?? ""
         })
         const before = await $rowTop(p, title)
         expect(before, "no row on screen to hold still").not.toBeNull()

         // Released, the page answers from the store as it is now: a gen above
         // the reader's, so the reader polls, adopts it and pages newer.
         held.release()
         await waitLogged(d, at, new RegExp(`^GET /api/list\\?lane=all&unread=0&after=${top}&`))
         await p.waitForFunction(
            () => document.querySelector(".srr-new-pill .srr-new-pill-label")?.textContent === "5 new",
            { timeout: 20_000 },
         )
         const after = await $rowTop(p, title)
         expect(Math.abs(after! - before!)).toBeLessThanOrEqual(15)
         // The held page was absorbed too: the rows below run on past it.
         await scrollUntil(p, 600, async () => (await $rowIds(p)).includes(top - 150))
         expect(contiguous(await $rowIds(p))).toBe(true)
         // And the arrivals are above, newest first, once you go there.
         await scrollUntil(p, -600, async () => (await $rowIds(p))[0] === top + 5)
         expect((await $rowIds(p)).slice(0, 6)).toEqual([top + 5, top + 4, top + 3, top + 2, top + 1, top])
      } finally {
         await close()
      }
   })

   // RDR-07: the pill counts the unread lane members above the viewport — the
   // ones this window never loaded included (the range's newer_unread) — not
   // only arrivals. Nothing arrives here at all, and the count still runs
   // past the 100 cards the window holds.
   it("the arrivals pill counts the unread above the viewport, the unloaded ones included", async () => {
      await api(d).reset()
      const top = (await api(d).state()).last_id
      const [p, close] = await openPage(browser, `${d.baseUrl}#!`, {
         viewport: { width: 500, height: 700 },
         wait: waitList,
      })
      try {
         // Unread-only (the default): the lane opens at its first unread, id 0,
         // with ids 0-99 resident and newer_unread counting the rest.
         expect(await $rowIds(p)).toContain(0)
         const pill = await p.waitForFunction(
            () => document.querySelector(".srr-new-pill .srr-new-pill-label")?.textContent ?? null,
            { timeout: 20_000 },
         )
         const n = Number(/^(\d+) new$/.exec((await pill.jsonValue()) ?? "")?.[1])
         expect(n).toBeGreaterThan(150)
         expect(n).toBeLessThanOrEqual(top)
      } finally {
         await close()
      }
   })

   // The phone list's floating controls compact on a steady scroll down and
   // stay compact across its page-ins (D97 follow-up). Once the DOM window
   // holds its row budget, every page-in trims rows off the top and scrolls
   // back by what it removed, and a network page lands the same way: such a
   // compensation keeps the viewport still, so it rebases the controls'
   // baseline and leaves their class, and its own queued scroll event reads
   // zero delta. It used to reset them, every 30 rows or so.
   it("a steady scroll down a long phone list stays compact across its page-ins and trims", async () => {
      const top = (await api(d).state()).last_id
      const [p, close] = await openPage(browser, `${d.baseUrl}#!`, {
         viewport: { width: 390, height: 844 },
         storage: { "srr-unread-only": "0" },
         wait: waitList,
      })
      try {
         // Every time the list's class goes off, with where the page stood.
         await p.evaluate(() => {
            const C = "srr-list-compact"
            const has = (v: string | null) => (v ?? "").split(/\s+/).includes(C)
            const w = window as unknown as { __offs: string[] }
            w.__offs = []
            new MutationObserver((recs) =>
               recs.forEach((r, i) => {
                  const now = i + 1 < recs.length ? recs[i + 1].oldValue : document.body.className
                  if (!has(r.oldValue) || has(now)) return
                  const rows = document.querySelectorAll<HTMLElement>(".srr-list a.srr-row")
                  const toEnd = document.documentElement.scrollHeight - (scrollY + innerHeight)
                  // Within 80 px of the end (RESTORE_NEAR_END, gestures.ts) the
                  // controls legitimately restore: a slow page can get the scroll there.
                  if (toEnd < 80) return
                  w.__offs.push(
                     `y ${Math.round(scrollY)}, ${Math.round(toEnd)}px to the end, top row ${rows[0]?.dataset.chron}`,
                  )
               }),
            ).observe(document.body, { attributes: true, attributeFilter: ["class"], attributeOldValue: true })
         })
         const compact = () => p.evaluate(() => document.body.classList.contains("srr-list-compact"))
         // Down to the oldest resident page's rows and past them: at least four
         // trims of the top, and the before= pages the window needs on the way.
         await scrollUntil(p, 120, async () => (await $rowIds(p)).includes(top - 200), 400)
         expect(await compact()).toBe(true)
         expect((await $rowIds(p))[0], "rows were trimmed off the top").toBeLessThan(top - 100)
         expect(await p.evaluate(() => (window as unknown as { __offs: string[] }).__offs)).toEqual([])
      } finally {
         await close()
      }
   })
})

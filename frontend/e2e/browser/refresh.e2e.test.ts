// Live content sync in the real SPA (ported from srr's refresh.e2e at
// drr-fork-point; plan 5k). A second fetch cycle commits while a page is
// open; one of refresh.ts's real triggers fires (the `online` event —
// unthrottled, unlike re-focus); the poll adopts the higher `gen` and the view
// pages newer (spec §5.2, design §6.3) — no reload, no jump. The second case
// drives the one manual trigger, the list's pull-to-refresh gesture, through
// real Chrome touch input; the third grows the split list pane while the
// reader has focus.
//
// The arrivals pill counts the unread lane members above the viewport
// (RDR-07), not only fresh arrivals: an unread article already scrolled off
// the top counts too, which srr's pill never did. The first and third cases
// read every article first, so the arrival is the one unread member up there.
import type { Browser } from "puppeteer"
import { afterAll, beforeAll, describe, expect, it } from "vitest"

import { startDrr, type DrrServe } from "../drr-serve"
import { nItems, rssFeed } from "../fixtures"
import { feedServer, type FeedServer } from "../harness"
import { $rowTitles, $rowTop, launchBrowser, waitList, waitReader, waitTitle } from "./helpers"
import { api, mark, openPage, waitLogged } from "./kit"

declare global {
   interface Window {
      __srrStamp?: number
   }
}

const items = nItems(3, "live")

describe("browser: in-place refresh via a background trigger", () => {
   let d: DrrServe
   let browser: Browser
   let feeds: FeedServer

   beforeAll(async () => {
      d = await startDrr()
      feeds = await feedServer({ "/live.xml": rssFeed("Live", items.slice(0, 2)) })
      await d.drr("feed", "add", "-t", "Live", "-u", `${feeds.url}/live.xml`)
      await d.drr("fetch")
      browser = await launchBrowser()
   })

   afterAll(async () => {
      await browser?.close()
      await d?.stop()
      await feeds?.close()
   })

   it("a tab picks up a new fetch cycle without reloading, the viewport held, the arrival counted", async () => {
      // Both articles read and Show read on: the lane opens at its newest card
      // (first_unread falls back to newest), at the top, and the only unread
      // member above the viewport afterwards is the arrival itself.
      await api(d).read([0, 1], true)
      const [p, close] = await openPage(browser, `${d.baseUrl}#`, {
         viewport: { width: 500, height: 200 },
         storage: { "srr-unread-only": "0" },
         wait: waitList,
      })
      try {
         await p.evaluate(() => (window.__srrStamp = 1))
         expect(await $rowTitles(p)).toEqual(["live title 1", "live title 0"])

         // The third item lands as a second fetch cycle — nothing is adopted yet.
         feeds.set("/live.xml", rssFeed("Live", items))
         await d.drr("fetch")
         const beforeTop1 = await $rowTop(p, "live title 1")
         expect(beforeTop1).not.toBeNull()

         // Regained connectivity: refresh.ts flushes the outbox and polls the
         // state; the new gen is adopted and the view pages newer (after=1).
         const at = mark(d)
         await p.evaluate(() => window.dispatchEvent(new Event("online")))
         await waitLogged(d, at, /^GET \/api\/list\?lane=all&unread=0&after=1&i=[0-9a-f]+$/)
         await p.waitForFunction(
            () =>
               [...document.querySelectorAll(".srr-list a.srr-row .srr-row-title")].some(
                  (e) => e.textContent === "live title 2",
               ),
            { timeout: 20_000 },
         )

         expect(await p.evaluate(() => window.__srrStamp)).toBe(1) // no reload anywhere

         // The viewport did not jump, though it was parked at scroll 0 with the
         // top terminus above the rows: the prepend compensation pins what was on
         // screen (±15px of font/sub-pixel rounding; a row is ~80px here), and
         // the arrival takes the terminus's place above them.
         const top1After = await $rowTop(p, "live title 1")
         expect(top1After).not.toBeNull()
         expect(Math.abs(top1After! - beforeTop1!)).toBeLessThanOrEqual(15)

         // Silent is not unsignalled: once the arrival lies above the viewport,
         // the pill counts it (RDR-07). Parked at the top it is still on screen,
         // so the list scrolls past it first.
         await p.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight))
         await p.waitForFunction(
            () => document.querySelector(".srr-new-pill .srr-new-pill-label")?.textContent === "1 new",
            { timeout: 20_000 },
         )

         // Scrolling to the top reveals the arrival above the old rows, and
         // reaching the top retires the pill: nothing unread lies above any more.
         await p.evaluate(() => window.scrollTo(0, 0))
         await p.waitForFunction(() => window.scrollY === 0, { timeout: 20_000 })
         expect(await $rowTitles(p)).toEqual(["live title 2", "live title 1", "live title 0"])
         await p.waitForFunction(() => !document.querySelector(".srr-new-pill"), { timeout: 20_000 })

         // Deep navigation reaches it too: last_id grew to 2.
         await p.evaluate(() => (location.hash = "#2"))
         await waitTitle(p, items[2].title)
      } finally {
         await close()
      }
   })

   // The manual trigger (RDR11), through real touch input. What headless cannot
   // reproduce is the browser's own overscroll, so the CSS guard that
   // suppresses it is asserted through the computed style instead.
   it("the list's pull-to-refresh gesture adopts a new cycle, and the reader keeps native overscroll", async () => {
      await api(d).reset()
      const [p, close] = await openPage(browser, `${d.baseUrl}#`, {
         viewport: { width: 500, height: 900, hasTouch: true },
         wait: waitList,
      })
      try {
         await p.evaluate(() => (window.__srrStamp = 1))

         const listOverscroll = await p.evaluate(() => getComputedStyle(document.documentElement).overscrollBehaviorY)
         expect(listOverscroll).toBe("contain")

         // A fourth article lands in the store while the tab sits on the list.
         feeds.set("/live.xml", rssFeed("Live", nItems(4, "live")))
         await d.drr("fetch")

         // Pull: start inside the list, drag down past the 72px trigger in
         // steps (Chrome coalesces touchmoves), release.
         const from = await p.evaluate(() => {
            const r = document.querySelector(".srr-list")!.getBoundingClientRect()
            return { x: r.x + r.width / 2, y: r.y + 8, top: window.scrollY }
         })
         expect(from.top).toBe(0)
         const touch = await p.touchscreen.touchStart(from.x, from.y)
         for (const dy of [30, 60, 90, 120]) await touch.move(from.x, from.y + dy)
         await touch.end()
         await p.waitForSelector(".srr-pull.srr-pull-busy", { timeout: 20_000 })

         await p.waitForFunction(
            () =>
               [...document.querySelectorAll(".srr-list a.srr-row .srr-row-title")].some(
                  (e) => e.textContent === "live title 3",
               ),
            { timeout: 20_000 },
         )
         expect(await p.evaluate(() => window.__srrStamp)).toBe(1)

         // The reader is NOT the pull's surface, so it keeps the browser's own
         // overscroll gesture — in an installed PWA that is its only reload.
         await p.evaluate(() => (location.hash = "#0"))
         await waitReader(p)
         const readerOverscroll = await p.evaluate(() => getComputedStyle(document.documentElement).overscrollBehaviorY)
         expect(readerOverscroll).toBe("auto")
      } finally {
         await close()
      }
   })

   // SPLIT: the pane is on screen WHILE you read, so the list half of the
   // refresh is owed even when the reader has focus: a whole fetch cycle must
   // not land with the always-visible pane showing neither a new row nor the
   // pill. A long lane, so the pane sits well away from its top.
   it("grows the split list pane from a store refresh while the reader has focus", async () => {
      // Serve it BEFORE adding it: `feed add` probes the URL to resolve the feed.
      feeds.set("/long.xml", rssFeed("Long", nItems(25, "long", 0, 100)))
      await d.drr("feed", "add", "-t", "Long", "-u", `${feeds.url}/long.xml`)
      await d.drr("fetch") // ids 4-28
      // Every article read and Show read on, as in the first case. The pill
      // counts the unread members above the viewport (RDR-07): with the whole
      // lane unread, the rows above #4 would show it before any fetch. Read,
      // the only unread member above can be the arrival.
      await api(d).reset()
      const ids = (await api(d).cards()).map((c) => c.id)
      await api(d).read(ids, true)

      const [p, close] = await openPage(browser, `${d.baseUrl}#`, {
         viewport: { width: 1280, height: 700 },
         storage: { "srr-unread-only": "0" },
         wait: waitList,
      })
      try {
         await p.evaluate(() => (window.__srrStamp = 1))
         expect(await p.evaluate(() => document.body.classList.contains("srr-split"))).toBe(true)

         // Read an article well down the lane: the READER surface with the pane
         // anchored on it — the normal split state.
         await p.evaluate(() => (location.hash = "#4"))
         await waitReader(p)
         await p.waitForFunction(() => !document.body.classList.contains("srr-view-list"), { timeout: 20_000 })
         const rowsBefore = await p.evaluate(() => document.querySelectorAll(".srr-list a.srr-row").length)
         expect(await p.evaluate(() => document.querySelector(".srr-list")!.scrollTop)).toBeGreaterThan(800)
         expect(await p.$(".srr-new-pill")).toBeNull() // nothing unread above the pane's viewport yet

         feeds.set("/live.xml", rssFeed("Live", nItems(5, "live")))
         await d.drr("fetch") // id 29
         await p.evaluate(() => window.dispatchEvent(new Event("online")))

         // The pane picked the arrival up without leaving the reader…
         await p.waitForFunction(
            (n) => document.querySelectorAll(".srr-list a.srr-row").length > n,
            { timeout: 20_000 },
            rowsBefore,
         )
         // …and said so: the arrival is the one unread member above the fold.
         await p.waitForFunction(
            () => document.querySelector(".srr-new-pill .srr-new-pill-label")?.textContent === "1 new",
            { timeout: 20_000 },
         )
         expect(await p.evaluate(() => window.__srrStamp)).toBe(1)
         expect(await p.evaluate(() => location.hash.startsWith("#4"))).toBe(true)
      } finally {
         await close()
      }
   })
})

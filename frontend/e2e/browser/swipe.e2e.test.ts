// Row swipe actions driven with REAL Chrome touch input (ported from srr's
// swipe.e2e at drr-fork-point; plan 5k): a one-finger horizontal drag on a
// list row — left toggles read, right toggles ★ Saved — in EVERY lane (spec
// §5.2: read flags are global; design §8.1). The gesture arrives through a
// registration (gestures.setRowSwipe, called by list.setup), which a mocked
// module graph cannot vouch for, so every case asserts the OUTCOME of a real
// drag: the server's flag and ★ Saved, the row's state, and that the swipe
// did not also open the reader.
//
// What changed from srr: the ← swipe marks that ONE article (srr raised a
// per-feed frontier, reading everything older too), and it works in ★ Saved,
// a search and a watch lane as well as an ordered lane.
import type { Browser, Page } from "puppeteer"
import { afterAll, beforeAll, beforeEach, describe, expect, it } from "vitest"

import { startDrr, type DrrServe } from "../drr-serve"
import { nItems, rssFeed } from "../fixtures"
import { feedServer, type FeedServer } from "../harness"
import { launchBrowser, waitList } from "./helpers"
import { api, openPage, swipeRow, waitFlag } from "./kit"

const items = nItems(4, "swipe") // ids 0-3: "swipe title 0" … "swipe title 3"

const $unread = (p: Page) =>
   p.$$eval(".srr-list a.srr-row", (els) => els.map((e) => e.classList.contains("srr-row-unread")))
const waitUnread = (p: Page, title: string, unread: boolean) =>
   p.waitForFunction(
      (t, u) => {
         const row = [...document.querySelectorAll(".srr-list a.srr-row")].find(
            (e) => e.querySelector(".srr-row-title")?.textContent === t,
         )
         return !!row && row.classList.contains("srr-row-unread") === u
      },
      { timeout: 20_000 },
      title,
      unread,
   )
const listShown = (p: Page) => p.evaluate(() => !(document.querySelector(".srr-list") as HTMLElement).hidden)

describe("browser: row swipe actions", () => {
   let d: DrrServe
   let browser: Browser
   let feeds: FeedServer

   // Tall enough that a 4-row store never scrolls: a page with no scroll
   // reserve cannot drift mid-gesture, and a vertical drag at the top would
   // engage the pull instead. Show read on, so a row read by a swipe stays.
   const open = (hash: string) =>
      openPage(browser, `${d.baseUrl}${hash}`, {
         viewport: { width: 500, height: 900, hasTouch: true },
         storage: { "srr-unread-only": "0" },
         wait: waitList,
      })

   beforeAll(async () => {
      d = await startDrr()
      feeds = await feedServer({ "/swipe.xml": rssFeed("Swipe", items) })
      await d.drr("feed", "add", "-t", "Swipe", "-u", `${feeds.url}/swipe.xml`)
      // The watch rule exists before the fetch: a rule is never backfilled.
      await d.drr("watch", "set", "odd", "title=/[13]$/")
      await d.drr("fetch")
      expect((await api(d).state()).watch.odd.total).toBe(2)
      browser = await launchBrowser()
   })

   beforeEach(() => api(d).reset())

   afterAll(async () => {
      await browser?.close()
      await d?.stop()
      await feeds?.close()
   })

   // One ordered flow, as srr's was: the read toggle's reversibility is a
   // SEQUENCE (mark read, then swipe back).
   it("swiping a row acts on that row only: read, back to unread, ★ saved — and never opens the reader", async () => {
      const [p, close] = await open("#")
      try {
         expect(await $unread(p)).toEqual([true, true, true, true])

         // ← on the second-newest row (id 2): that article, and nothing older.
         await swipeRow(p, "swipe title 2", -110)
         await waitUnread(p, "swipe title 2", false)
         expect(await $unread(p)).toEqual([true, false, true, true])
         await waitFlag(d, 2, true)
         expect([...(await api(d).flags())].filter(([, r]) => r).map(([id]) => id)).toEqual([2])
         expect(await listShown(p)).toBe(true) // the finger-lift did not open the reader

         // ← on the same row again: unread again, on the server too.
         await swipeRow(p, "swipe title 2", -110)
         await waitUnread(p, "swipe title 2", true)
         await waitFlag(d, 2, false)

         // → on the newest row: ★ Saved, in place.
         await swipeRow(p, "swipe title 3", 110)
         await p.waitForFunction(() => !!document.querySelector(".srr-list a.srr-row.srr-row-saved"), {
            timeout: 20_000,
         })
         expect(await p.$eval(".srr-list a.srr-row .srr-row-star", (e) => e.getAttribute("aria-pressed"))).toBe("true")
         expect(await listShown(p)).toBe(true)
         await p.waitForFunction(() => localStorage.getItem("drr-outbox") === null, { timeout: 20_000 })
         expect((await api(d).state()).saved).toEqual([3])

         // A VERTICAL drag on a row is a scroll, never a row action.
         const flagsBefore = [...(await api(d).flags())]
         const from = await p.evaluate(() => {
            const r = document.querySelectorAll(".srr-list a.srr-row")[2].getBoundingClientRect()
            return { x: r.x + r.width / 2, y: r.y + r.height / 2 }
         })
         const touch = await p.touchscreen.touchStart(from.x, from.y)
         for (const dy of [30, 60, 90]) await touch.move(from.x + 12, from.y - dy)
         await touch.end()
         await new Promise((r) => setTimeout(r, 1500)) // past the outbox's idle flush
         expect([...(await api(d).flags())]).toEqual(flagsBefore)
         expect((await api(d).state()).saved).toEqual([3])

         // A plain TAP still opens the reader.
         const tap = await p.evaluate(() => {
            const r = document.querySelectorAll(".srr-list a.srr-row")[0].getBoundingClientRect()
            return { x: r.x + r.width / 2, y: r.y + r.height / 2 }
         })
         await p.touchscreen.tap(tap.x, tap.y)
         await p.waitForFunction(() => !!location.hash.match(/^#\d/), { timeout: 20_000 })
      } finally {
         await close()
      }
   })

   // The ← swipe toggles the GLOBAL read flag from any lane: a set lane (★
   // Saved, a search) and a watch lane are no exception (design §7.4, RDR-22).
   for (const [lane, hash, title] of [
      ["★ Saved", "#!~saved", "swipe title 1"],
      ["a search", "#!q%3Aswipe", "swipe title 1"],
      ["a watch lane", "#!w%3Aodd", "swipe title 1"],
   ] as const)
      it(`the ← swipe toggles read in ${lane}`, async () => {
         if (lane === "★ Saved") for (const id of [1, 2]) await api(d).save(id, true)
         const [p, close] = await open(hash)
         try {
            await waitUnread(p, title, true)
            await swipeRow(p, title, -110)
            await waitUnread(p, title, false)
            await waitFlag(d, 1, true)
            await swipeRow(p, title, -110)
            await waitUnread(p, title, true)
            await waitFlag(d, 1, false)
            expect(await listShown(p)).toBe(true)
         } finally {
            await close()
         }
      })
})

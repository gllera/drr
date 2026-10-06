// The split view's two panes when the list pane is built OUTSIDE a list
// command (ported from srr's split-resting.e2e at drr-fork-point; plan 5k): a
// window widened across the breakpoint, a boot onto a caught-up lane, and a
// search deep link. Each case is one fresh browser context over the same data
// dir.
//
// What changed from srr: the resting pane is the lane's landing article, shown
// unmarked (D33), not srr's "Not started" panel; "caught up" is the server's
// read state, not a device frontier; and the narrow-store-switch case went
// with multi-store (spec §2.5).
import type { Browser, Page } from "puppeteer"
import { afterAll, beforeAll, beforeEach, describe, expect, it } from "vitest"

import { startDrr, type DrrServe } from "../drr-serve"
import { nItems, rssFeed } from "../fixtures"
import { feedServer, type FeedServer } from "../harness"
import { launchBrowser, waitList, waitReader } from "./helpers"
import { api, drain, openPage } from "./kit"

const splitSettled = (p: Page) =>
   p.waitForFunction(
      () => document.body.classList.contains("srr-split") && !document.body.classList.contains("srr-loading"),
      { timeout: 20_000 },
   )

describe("split view — panes built outside a list command", () => {
   let d: DrrServe
   let feeds: FeedServer
   let browser: Browser

   beforeAll(async () => {
      d = await startDrr()
      feeds = await feedServer({ "/news.xml": rssFeed("News", nItems(40, "news", 0, 0)) })
      await d.drr("feed", "add", "-t", "News", "-u", `${feeds.url}/news.xml`)
      await d.drr("fetch")
      browser = await launchBrowser()
   })

   beforeEach(() => api(d).reset())

   afterAll(async () => {
      await browser?.close()
      await d?.stop()
      await feeds?.close()
   })

   it("widening the narrow list paints the resting pane beside it: the landing article, unmarked", async () => {
      const [page, close] = await openPage(browser, `${d.baseUrl}#!`, {
         viewport: { width: 420, height: 900 },
         wait: waitList,
      })
      try {
         await page.setViewport({ width: 1280, height: 900 })
         await splitSettled(page)
         // The lane's landing — all's first unread, the oldest — not a placeholder.
         await page.waitForFunction(() => document.querySelector(".srr-title")?.textContent === "news title 0", {
            timeout: 20_000,
         })
         expect(await page.$eval(".srr-reader", (e) => e.classList.contains("srr-reader-empty"))).toBe(false)
         expect(await page.$eval(".srr-next", (b) => (b as HTMLButtonElement).disabled)).toBe(false)
         await drain(page)
         expect((await api(d).flags()).get(0)).toBe(false)
      } finally {
         await close()
      }
   })

   it("a split boot onto a caught-up lane still builds the list pane beside the placeholder", async () => {
      // Everything read on the server and unread-only on: the resting pane has
      // no landing article (restingState's caught-up placeholder, design §7.5),
      // and the list pane must still be built beside it, its caught-up state
      // and all.
      await api(d).read(
         (await api(d).cards()).map((c) => c.id),
         true,
      )
      const [page, close] = await openPage(browser, `${d.baseUrl}#!`, {
         viewport: { width: 1280, height: 900 },
         storage: { "srr-unread-only": "1" },
      })
      try {
         await page.waitForFunction(
            () => document.querySelector(".srr-reader")?.classList.contains("srr-reader-empty"),
            { timeout: 20_000 },
         )
         await page.waitForFunction(() => document.querySelector(".srr-list")!.childElementCount > 0, {
            timeout: 10_000,
         })
         expect(await page.$eval(".srr-list", (e) => !!e.querySelector(".srr-caughtup"))).toBe(true)
      } finally {
         await close()
      }
   })

   it("a search deep link booted at split shows the pane's search bar", async () => {
      const [page, close] = await openPage(browser, `${d.baseUrl}#31!q%3Atitle%201`, {
         viewport: { width: 1280, height: 900 },
         storage: { "srr-unread-only": "0" },
      })
      try {
         await waitReader(page)
         await waitList(page)
         await page.waitForFunction(() => document.body.classList.contains("srr-searching"), { timeout: 10_000 })
      } finally {
         await close()
      }
   })
})

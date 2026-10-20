// The split view's two panes when the list pane is built OUTSIDE a list
// command (ported from srr's split-resting.e2e at drr-fork-point; plan 5k): a
// window widened across the breakpoint, a boot onto a caught-up lane, and a
// search deep link. Each case is one fresh browser context over the same data
// dir.
//
// What changed from srr: the resting pane is the not-started placeholder
// (spec 2026-10-19 §5-§6, D79) — the lane's label over its unread backlog,
// Next armed — painted by an effect, never landed, so nothing is marked until
// a row is opened; "caught up" is the server's read state, not a device
// frontier; and the narrow-store-switch case went with multi-store (spec §2.5).
import type { Browser, Page } from "puppeteer"
import { afterAll, beforeAll, beforeEach, describe, expect, it } from "vitest"

import { startDrr, type DrrServe } from "../drr-serve"
import { nItems, rssFeed } from "../fixtures"
import { feedServer, type FeedServer } from "../harness"
import { launchBrowser, waitList } from "./helpers"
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
      feeds = await feedServer({ "/news.xml": rssFeed("News", nItems(40, "news", 0)) })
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

   it("widening the narrow list paints the resting pane beside it: the placeholder, nothing marked", async () => {
      const [page, close] = await openPage(browser, `${d.baseUrl}#!`, {
         viewport: { width: 420, height: 900 },
         wait: waitList,
      })
      try {
         await page.setViewport({ width: 1280, height: 900 })
         await splitSettled(page)
         // The not-started placeholder for all: its 40 unread in the copy, Next
         // armed, no article shown — so the lane's landing stays unread.
         await page.waitForFunction(
            () => document.querySelector(".srr-reader")?.classList.contains("srr-reader-empty") === true,
            { timeout: 20_000 },
         )
         expect(await page.$eval(".srr-reader .srr-empty-eyebrow", (e) => e.textContent)).toBe("All")
         expect(await page.$eval(".srr-reader .srr-empty-msg", (e) => e.textContent)).toBe(
            "40 unread. Tap Next to start reading.",
         )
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
         // "news title 31" is no match for "title 1". A search lists only its
         // matches (operator decision 2026-10-20, amending D88): the at=31 page
         // places the matches around it, and the reader shows the article the
         // link names without a row for it.
         await page.waitForFunction(() => document.querySelector(".srr-title")?.textContent === "news title 31", {
            timeout: 20_000,
         })
         await waitList(page)
         await page.waitForFunction(() => document.body.classList.contains("srr-searching"), { timeout: 10_000 })
         const titles = await page.$$eval(".srr-list a.srr-row .srr-row-title", (els) => els.map((e) => e.textContent))
         expect(titles).toEqual(["news title 1"]) // no row for 31; "1" is a short last word, a whole word (spec §4.3)
         // Next is the newest match, the top of the list.
         await page.waitForFunction(() => document.querySelector<HTMLButtonElement>(".srr-next")?.disabled === false, {
            timeout: 20_000,
         })
         expect(await page.$eval(".srr-prev", (b) => (b as HTMLButtonElement).disabled)).toBe(true)
         await page.evaluate(() => document.querySelector<HTMLButtonElement>(".srr-next")?.click())
         await page.waitForFunction(() => document.querySelector(".srr-title")?.textContent === "news title 1", {
            timeout: 20_000,
         })
      } finally {
         await close()
      }
   })
})

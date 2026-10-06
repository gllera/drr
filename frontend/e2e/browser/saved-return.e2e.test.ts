// The narrow ★ Saved return in real Chrome (ported from srr's saved-return.e2e
// at drr-fork-point; plan 5k): back from the reader, the list re-centres on
// the article you were reading. In ★ Saved a row un-saved from the reader
// leaves the list on that return — and when it sat ABOVE the article, its
// removal after the centring scroll moved the article up by one row height.
// Only real layout shows that (jsdom rows have no height).
//
// ★ Saved lives on the server (spec §5.3): the saves are made through the API
// in save order, and the lane lists them last save on top.
import type { Browser } from "puppeteer"
import { afterAll, beforeAll, beforeEach, describe, expect, it } from "vitest"

import { startDrr, type DrrServe } from "../drr-serve"
import { nItems, rssFeed } from "../fixtures"
import { feedServer, type FeedServer } from "../harness"
import { launchBrowser, waitList, waitReader } from "./helpers"
import { api, drain, frames, openPage, settled } from "./kit"

describe("★ Saved return (narrow)", () => {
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

   // Saves 5..30, in that order: the lane lists 30 at the top, 5 at the bottom.
   beforeEach(async () => {
      await api(d).reset()
      for (let id = 5; id <= 30; id++) await api(d).save(id, true)
   })

   afterAll(async () => {
      await browser?.close()
      await d?.stop()
      await feeds?.close()
   })

   // Open 18, un-save it (b), step to the older save 17 (←), go back (Escape):
   // row 18 — above 17 in the list — is dropped, and 17 must still sit centred.
   it("centres the article after dropping a row un-saved above it", async () => {
      const [page, close] = await openPage(browser, `${d.baseUrl}#!~saved`, {
         viewport: { width: 420, height: 900 },
         storage: { "srr-unread-only": "0" },
         wait: waitList,
      })
      try {
         await page.evaluate(() =>
            (document.querySelector('.srr-list a.srr-row[data-chron="18"]') as HTMLElement).click(),
         )
         await waitReader(page)
         await page.waitForFunction(() => location.hash.startsWith("#18"), { timeout: 20_000 })
         await settled(page)
         await page.keyboard.press("b")
         await page.waitForFunction(() => !document.querySelector(".srr-save")?.classList.contains("srr-saved"))
         await page.keyboard.press("ArrowLeft")
         await page.waitForFunction(() => location.hash.startsWith("#17"), { timeout: 20_000 })
         await settled(page)
         await frames(page)
         await page.keyboard.press("Escape")
         await page.waitForFunction(
            () =>
               !(document.querySelector(".srr-list") as HTMLElement).hidden &&
               !!document.querySelector('.srr-list a.srr-row[data-chron="17"]') &&
               !document.querySelector('.srr-list a.srr-row[data-chron="18"]'),
            { timeout: 20_000 },
         )
         await frames(page, 5)
         const m = await page.evaluate(() => {
            const r = (
               document.querySelector('.srr-list a.srr-row[data-chron="17"]') as HTMLElement
            ).getBoundingClientRect()
            return { offCenter: Math.round(r.top + r.height / 2 - innerHeight / 2), rowH: Math.round(r.height) }
         })
         expect(m.rowH).toBeGreaterThan(20) // a real row, so one row's shift is unmistakable
         expect(Math.abs(m.offCenter)).toBeLessThan(m.rowH / 4)
         // The un-save reached the server; the rest of the queue is untouched.
         await drain(page)
         const saved = (await api(d).state()).saved
         expect(saved).not.toContain(18)
         expect(saved).toHaveLength(25)
      } finally {
         await close()
      }
   })
})

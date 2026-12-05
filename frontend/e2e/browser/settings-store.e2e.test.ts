// Settings › Store & data (D206) in a real browser over a real
// `drr serve`: Fetch all from the section logs each feed, and the Duplicate
// window is set, noticed and still there after a reload.
import type { Browser, Page } from "puppeteer"
import { afterAll, beforeAll, describe, expect, it } from "vitest"

import { startDrr, type DrrServe } from "../drr-serve"
import { nItems, rssFeed } from "../fixtures"
import { feedServer, type FeedServer } from "../harness"
import { launchBrowser, waitList } from "./helpers"
import { fetchInTurn, openPage, openSettings } from "./kit"

const SECTION = 'dialog.srr-settings .srr-settings-section[data-section="store"]'

describe("browser: Settings › Store & data", () => {
   let d: DrrServe
   let feeds: FeedServer
   let browser: Browser

   beforeAll(async () => {
      feeds = await feedServer({
         "/a.xml": rssFeed("Alpha", nItems(2, "alpha")),
         "/b.xml": rssFeed("Beta", nItems(2, "beta")),
      })
      d = await startDrr()
      await d.drr("feed", "add", "-t", "Alpha", "-g", "one", "-u", `${feeds.url}/a.xml`)
      await d.drr("feed", "add", "-t", "Beta", "-g", "two", "-u", `${feeds.url}/b.xml`)
      await fetchInTurn(d, 2)
      browser = await launchBrowser()
   })

   afterAll(async () => {
      await browser?.close()
      await d?.stop()
      await feeds?.close()
   })

   const open = async (): Promise<[Page, () => Promise<void>]> => {
      const [page, close] = await openPage(browser, d.baseUrl, {
         viewport: { width: 1280, height: 800 },
         wait: waitList,
      })
      await openSettings(page, "store")
      await page.waitForSelector(`${SECTION} section.panel`)
      return [page, close]
   }

   it("Fetch all from Store & data logs each feed", async () => {
      const [page, close] = await open()
      try {
         await page.evaluate((s) => {
            ;[...document.querySelectorAll<HTMLButtonElement>(`${s} button`)]
               .find((b) => b.textContent === "Fetch all")!
               .click()
         }, SECTION)
         await page.waitForFunction(
            (s) => document.querySelector(`${s} pre.log`)?.textContent?.includes("done."),
            { timeout: 30_000 },
            SECTION,
         )
         const log = await page.$eval(`${SECTION} pre.log`, (e) => e.textContent ?? "")
         expect(log).toMatch(/#0 Alpha: \d+ new/)
         expect(log).toMatch(/#1 Beta: \d+ new/)
      } finally {
         await close()
      }
   })

   it("set the Duplicate window and see it after a reload", async () => {
      const [page, close] = await open()
      try {
         await page.$eval(`${SECTION} input.dedup-in`, (e) => ((e as HTMLInputElement).value = ""))
         await page.type(`${SECTION} input.dedup-in`, "21")
         await page.evaluate((s) => {
            ;[...document.querySelectorAll<HTMLButtonElement>(`${s} button`)]
               .find((b) => b.textContent === "Save")!
               .click()
         }, SECTION)
         await page.waitForFunction(() => document.body.textContent?.includes("Duplicate window set to 21 days"), {
            timeout: 20_000,
         })
         await page.reload()
         await waitList(page)
         await openSettings(page, "store")
         await page.waitForSelector(`${SECTION} input.dedup-in`)
         expect(await page.$eval(`${SECTION} input.dedup-in`, (e) => (e as HTMLInputElement).value)).toBe("21")
      } finally {
         await close()
      }
   })
})

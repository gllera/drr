// Settings › Store & data (D206) in a real browser over a real
// `drr serve`: Fetch all from the section logs each feed; `#settings/store/fetch`
// shows the Fetch all panel and starts nothing, whether loaded cold, set on
// the location from script (as another window's navigation does) or reloaded
// (D221); only Feeds' "Fetch all…" starts one run, once, and Back
// and Forward after it start none; the Duplicate window is set, noticed (over the page's foot, which
// does not move) and still there after a reload, which reopens the section;
// and Feeds' "Fetch all…", a move started inside a section, leaves the focus
// on the page's heading.
import type { Browser, Page } from "puppeteer"
import { afterAll, beforeAll, describe, expect, it } from "vitest"

import { startDrr, type DrrServe } from "../drr-serve"
import { nItems, rssFeed } from "../fixtures"
import { feedServer, type FeedServer } from "../harness"
import { launchBrowser, waitList } from "./helpers"
import { fetchInTurn, mark, openPage, openSettings, since, sleep, waitSettingsAt } from "./kit"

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
      await ready(page)
      return [page, close]
   }
   // The section and its overview-fed panels (the Duplicate window among
   // them), which join once the snapshot is in hand.
   const ready = (page: Page) => page.waitForSelector(`${SECTION} input.dedup-in`)
   const logOf = (page: Page) => page.$eval(`${SECTION} pre.log`, (e) => e.textContent ?? "")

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
         const bodyHeight = () =>
            page.$eval("dialog.srr-settings .srr-settings-body", (e) => e.getBoundingClientRect().height)
         const before = await bodyHeight()
         await page.evaluate((s) => {
            ;[...document.querySelectorAll<HTMLButtonElement>(`${s} button`)]
               .find((b) => b.textContent === "Save")!
               .click()
         }, SECTION)
         await page.waitForFunction(() => document.body.textContent?.includes("Duplicate window set to 21 days"), {
            timeout: 20_000,
         })
         // The notice lies over the page's foot, inside the viewport: the page
         // under it neither shrinks nor moves (D206).
         const strip = await page.$eval("dialog.srr-settings > .srr-mdlg-notice", (e) => {
            const r = e.getBoundingClientRect()
            return { position: getComputedStyle(e).position, inside: r.bottom <= innerHeight && r.left >= 0 }
         })
         expect(strip).toEqual({ position: "fixed", inside: true })
         expect(await bodyHeight()).toBe(before)
         await page.reload()
         await waitList(page)
         await waitSettingsAt(page, "store")
         await ready(page)
         expect(await page.$eval(`${SECTION} input.dedup-in`, (e) => (e as HTMLInputElement).value)).toBe("21")
      } finally {
         await close()
      }
   })

   const FETCH = /^POST \/api\/fetch/

   it("a cold load of #settings/store/fetch shows the Fetch all panel and starts no run, and neither does a reload", async () => {
      const at = mark(d)
      const [page, close] = await openPage(browser, `${d.baseUrl}/#settings/store/fetch`, {
         viewport: { width: 1280, height: 800 },
      })
      try {
         await ready(page)
         expect(await page.$(`${SECTION} pre.log`)).not.toBeNull()
         expect(await page.evaluate(() => location.hash)).toBe("#settings/store/fetch")
         await page.reload({ waitUntil: "load" })
         await waitList(page)
         await ready(page)
         await sleep(500) // a run would have posted by now
         expect(await logOf(page)).toBe("")
         expect(since(d, at, FETCH)).toHaveLength(0)
      } finally {
         await close()
      }
   })

   it("setting location.hash to #settings/store/fetch from script, as a page that opened the reader would, starts no run", async () => {
      const at = mark(d)
      const [page, close] = await openPage(browser, d.baseUrl, {
         viewport: { width: 1280, height: 800 },
         wait: waitList,
      })
      try {
         await page.evaluate(() => {
            location.hash = "#settings/store/fetch"
         })
         await ready(page)
         await page.evaluate(() => {
            location.hash = "#settings"
         })
         // A different section is mounted, so the next arrival is a fresh mount.
         await page.waitForSelector('dialog.srr-settings .srr-settings-section[data-section="reading"]')
         await page.evaluate(() => {
            location.hash = "#settings/store/fetch"
         })
         await ready(page)
         await sleep(500)
         expect(await logOf(page)).toBe("")
         expect(since(d, at, FETCH)).toHaveLength(0)
      } finally {
         await close()
      }
   })

   // D206: a control inside a section that opens another goes with the view
   // it leaves, so on a desktop too the page's heading takes the focus, never
   // <body>. Feeds' "Fetch all…" is that control since Reading's profile hint
   // went with its list filters (D207).
   it("Feeds' Fetch all… starts one run, shows its log and opens Store & data with the focus on the page's heading", async () => {
      const at = mark(d)
      const [page, close] = await openPage(browser, d.baseUrl, {
         viewport: { width: 1280, height: 800 },
         wait: waitList,
      })
      try {
         await openSettings(page, "feeds")
         await page.click("dialog.srr-settings .srr-feeds-fetchall")
         await waitSettingsAt(page, "store")
         expect(
            await page.evaluate(() => {
               const a = document.activeElement
               return { heading: a?.classList.contains("srr-settings-heading"), text: a?.textContent }
            }),
         ).toEqual({ heading: true, text: "Store & data" })
         // The run it started ends before the page goes.
         await page.waitForFunction(
            (s) => document.querySelector(`${s} pre.log`)?.textContent?.includes("done."),
            { timeout: 30_000 },
            SECTION,
         )
         expect(since(d, at, FETCH)).toHaveLength(1)
         expect(await logOf(page)).toMatch(/#0 Alpha: \d+ new/)
         // The entry is settled: Back and Forward over it start no second run.
         await page.goBack()
         await waitSettingsAt(page, "feeds")
         await page.goForward()
         await waitSettingsAt(page, "store")
         await sleep(500)
         expect(since(d, at, FETCH)).toHaveLength(1)
      } finally {
         await close()
      }
   })
})

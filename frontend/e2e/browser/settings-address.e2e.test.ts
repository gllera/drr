// The Settings page's addresses and Back (D206) in a real
// browser, over a real `drr serve`: a reload on `#settings/recipes` boots the
// reader on its stored article and opens Recipes over it, the entries Settings
// pushed surviving the reload; Back walks back through what was opened, from
// Categories to Reading, then closes Settings onto the reader as it was (its
// list scroll, srr-hash and URL untouched: nothing re-routed); and
// `#settings/feeds/<id>` deep-links a feed's editor. The page's own moves are
// settings.e2e.test.ts's; the sections' content is each section's suite.
import type { Browser, Page } from "puppeteer"
import { afterAll, beforeAll, describe, expect, it } from "vitest"

import { startDrr, type DrrServe } from "../drr-serve"
import { nItems, rssFeed } from "../fixtures"
import { feedServer, type FeedServer } from "../harness"
import { launchBrowser, waitList, waitTitle } from "./helpers"
import { api, fetchInTurn, openPage, openSettings } from "./kit"

const PAGE = "dialog.srr-settings"
const DESKTOP = { width: 1280, height: 800 }
const atSection = (p: Page, id: string) =>
   p.waitForSelector(`${PAGE}[open] .srr-settings-section[data-section="${id}"]`)
const waitClosed = (p: Page) => p.waitForFunction((s) => document.querySelector(s) === null, { timeout: 20_000 }, PAGE)
const heading = (p: Page) => p.$eval(`${PAGE} .srr-settings-heading`, (e) => e.textContent)
// What a reload or a step back must leave as it was: the URL's hash, the
// reader's stored position, and the list pane's scroll.
const where = (p: Page) =>
   p.evaluate(() => ({
      hash: location.hash,
      stored: localStorage.getItem("srr-hash"),
      scroll: document.querySelector(".srr-list")!.scrollTop,
   }))

describe("browser: Settings addresses and Back", () => {
   let d: DrrServe
   let feeds: FeedServer
   let browser: Browser

   beforeAll(async () => {
      // Enough rows for the list pane to scroll.
      feeds = await feedServer({ "/news.xml": rssFeed("News", nItems(40, "news")) })
      d = await startDrr()
      await d.drr("feed", "add", "-t", "News", "-g", "world", "-u", `${feeds.url}/news.xml`)
      await fetchInTurn(d, 1)
      browser = await launchBrowser()
   })

   afterAll(async () => {
      await browser?.close()
      await d?.stop()
      await feeds?.close()
   })

   it("reload on #settings/recipes opens Recipes over the reader at its stored article", async () => {
      const id = await api(d).idOf("news title 7")
      const [page, close] = await openPage(browser, `${d.baseUrl}/#${id}`, { viewport: DESKTOP })
      try {
         await waitTitle(page, "news title 7")
         await openSettings(page, "recipes")
         expect(await page.evaluate(() => location.hash)).toBe("#settings/recipes")
         await page.reload({ waitUntil: "load" })
         await atSection(page, "recipes")
         expect(await heading(page)).toBe("Recipes")
         // The address stays; the reader beneath is on its stored article, which
         // a settings address never replaced.
         expect(await page.evaluate(() => location.hash)).toBe("#settings/recipes")
         expect(await page.evaluate(() => localStorage.getItem("srr-hash"))).toBe(`#${id}`)
         await waitTitle(page, "news title 7")
         // The entries the visit pushed before the reload are still Settings':
         // Back goes to Reading, then to the reader.
         await page.goBack()
         await atSection(page, "reading")
         await page.goBack()
         await waitClosed(page)
         expect(await page.evaluate(() => location.hash)).toBe(`#${id}`)
         expect(await page.$eval(".srr-title", (e) => e.textContent)).toBe("news title 7")
      } finally {
         await close()
      }
   })

   it("Back from Categories returns to Reading, then Back closes Settings with the list scroll and srr-hash unchanged", async () => {
      const [page, close] = await openPage(browser, d.baseUrl, { viewport: DESKTOP, wait: waitList })
      try {
         await page.evaluate(() => {
            const l = document.querySelector(".srr-list")!
            l.scrollTop = Math.min(500, l.scrollHeight - l.clientHeight)
         })
         await page.evaluate(
            () => new Promise<void>((r) => requestAnimationFrame(() => requestAnimationFrame(() => r()))),
         )
         const before = await where(page)
         expect(before.scroll).toBeGreaterThan(0)
         await openSettings(page)
         await atSection(page, "reading")
         await page.click(`${PAGE} .srr-settings-row[data-section="categories"]`)
         await atSection(page, "categories")
         expect(await page.evaluate(() => location.hash)).toBe("#settings/categories")
         await page.goBack()
         await atSection(page, "reading")
         expect(await heading(page)).toBe("Reading")
         expect(await page.evaluate(() => location.hash)).toBe("#settings/reading")
         await page.goBack()
         await waitClosed(page)
         // Nothing re-routed: give a stray route the frames it would take.
         await page.evaluate(() => new Promise<void>((r) => setTimeout(r, 300)))
         expect(await where(page)).toEqual(before)
      } finally {
         await close()
      }
   })

   it("#settings/feeds/<id> deep-links a feed's editor", async () => {
      const [page, close] = await openPage(browser, `${d.baseUrl}/#settings/feeds/0`, { viewport: DESKTOP })
      try {
         await atSection(page, "feeds")
         const title = `${PAGE} .srr-settings-section[data-section="feeds"] #srr-feed-title`
         await page.waitForSelector(title)
         expect(await page.$eval(title, (e) => (e as HTMLInputElement).value)).toBe("News")
         expect(await page.$eval(`${PAGE} #srr-feed-url`, (e) => (e as HTMLInputElement).value)).toBe(
            `${feeds.url}/news.xml`,
         )
         expect(await page.evaluate(() => location.hash)).toBe("#settings/feeds/0")
         // A bookmark's entry went to the reader, beneath the address: Back
         // closes Settings onto the reader's list.
         await page.goBack()
         await waitClosed(page)
         await waitList(page)
         expect(await page.evaluate(() => location.hash.startsWith("#settings"))).toBe(false)
      } finally {
         await close()
      }
   })
})

// The full-page Settings view (D206) in a real browser, over a
// real `drr serve`: it opens from ···'s Settings… as a top-layer page that
// fills the viewport (not a box), Escape closes it with the focus back on ···,
// `?` opens it at Shortcuts, and on a phone (390×844) it opens on the section
// list, a section replaces the list, and the header's arrow goes up a level at
// a time before it closes. The sections' own content is each section's suite.
import type { Browser, Page } from "puppeteer"
import { afterAll, beforeAll, describe, expect, it } from "vitest"

import { startDrr, type DrrServe } from "../drr-serve"
import { nItems, rssFeed } from "../fixtures"
import { feedServer, type FeedServer } from "../harness"
import { launchBrowser, waitList } from "./helpers"
import { fetchInTurn, openPage, openSettings } from "./kit"

const PAGE = "dialog.srr-settings"
const shown = (p: Page, sel: string) =>
   p.$eval(sel, (e) => (e as HTMLElement).checkVisibility({ visibilityProperty: true }))
const waitClosed = (p: Page) => p.waitForFunction((s) => document.querySelector(s) === null, { timeout: 20_000 }, PAGE)

describe("browser: the Settings page", () => {
   let d: DrrServe
   let feeds: FeedServer
   let browser: Browser

   beforeAll(async () => {
      feeds = await feedServer({ "/news.xml": rssFeed("News", nItems(3, "news")) })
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

   const desktop = () => openPage(browser, d.baseUrl, { viewport: { width: 1280, height: 800 }, wait: waitList })

   it("opens from the menu over the reader and fills the viewport", async () => {
      const [page, close] = await desktop()
      try {
         await openSettings(page)
         const geo = await page.$eval(PAGE, (e) => {
            const r = e.getBoundingClientRect()
            return {
               rect: [r.x, r.y, r.width, r.height],
               viewport: [0, 0, window.innerWidth, window.innerHeight],
               modal: e.matches(":modal"),
               label: e.getAttribute("aria-label"),
            }
         })
         expect(geo.rect).toEqual(geo.viewport)
         expect(geo.modal).toBe(true)
         expect(geo.label).toBe("Settings")
         // A desktop: the section list beside Reading, and Back to reading.
         expect(await shown(page, `${PAGE} .srr-settings-nav`)).toBe(true)
         expect(await shown(page, `${PAGE} .srr-settings-section[data-section="reading"]`)).toBe(true)
         expect(await shown(page, `${PAGE} .srr-settings-done`)).toBe(true)
         expect(await shown(page, `${PAGE} .srr-settings-back`)).toBe(false)
         // The menu footer's readout rides the header: empty while healthy, with
         // no last-fetch age and no build version (D220).
         expect(await page.$eval(`${PAGE} .srr-settings-status`, (e) => e.textContent)).toBe("")
         // A row moves to its section.
         await page.click(`${PAGE} .srr-settings-row[data-section="feeds"]`)
         await page.waitForSelector(`${PAGE} .srr-settings-section[data-section="feeds"]`)
         expect(await page.$eval(`${PAGE} .srr-settings-heading`, (e) => e.textContent)).toBe("Feeds")
      } finally {
         await close()
      }
   })

   it("Escape closes it and focus returns to ···", async () => {
      const [page, close] = await desktop()
      try {
         await openSettings(page, "feeds")
         await page.keyboard.press("Escape")
         await waitClosed(page)
         expect(await page.evaluate(() => document.activeElement?.matches("button.srr-settings") ?? false)).toBe(true)
         // The reader's keymap is back: nothing of Settings is left.
         expect(await page.$$(PAGE)).toHaveLength(0)
      } finally {
         await close()
      }
   })

   it("? opens Settings at Shortcuts", async () => {
      const [page, close] = await desktop()
      try {
         await page.keyboard.press("?")
         await page.waitForSelector(`${PAGE}[open] .srr-settings-section[data-section="shortcuts"] .srr-keys-group`)
         expect(await page.$eval(`${PAGE} .srr-settings-heading`, (e) => e.textContent)).toBe("Shortcuts")
         expect(
            await page.$eval(`${PAGE} .srr-settings-row[data-section="shortcuts"]`, (e) =>
               e.getAttribute("aria-current"),
            ),
         ).toBe("page")
         // The old card is not what opened.
         expect(await page.$$("dialog.srr-keys-dialog")).toHaveLength(0)
      } finally {
         await close()
      }
   })

   it("at 390x844 it opens on the section list and the arrow goes up", async () => {
      const [page, close] = await openPage(browser, d.baseUrl, {
         viewport: { width: 390, height: 844 },
         wait: waitList,
      })
      try {
         await openSettings(page)
         const rect = await page.$eval(PAGE, (e) => {
            const r = e.getBoundingClientRect()
            return [r.width, r.height, window.innerWidth, window.innerHeight]
         })
         expect(rect.slice(0, 2)).toEqual(rect.slice(2))
         // The list alone, each row with its second line.
         expect(await shown(page, `${PAGE} .srr-settings-nav`)).toBe(true)
         expect(await shown(page, `${PAGE} .srr-settings-main`)).toBe(false)
         expect(await shown(page, `${PAGE} .srr-settings-row[data-section="feeds"] .srr-settings-sub`)).toBe(true)
         const back = `${PAGE} .srr-settings-back`
         expect(await shown(page, back)).toBe(true)
         expect(await page.$eval(back, (e) => e.getAttribute("aria-label"))).toBe("Back to reading")
         // A section replaces the list.
         await page.click(`${PAGE} .srr-settings-row[data-section="feeds"]`)
         await page.waitForSelector(`${PAGE} .srr-settings-section[data-section="feeds"]`)
         expect(await shown(page, `${PAGE} .srr-settings-nav`)).toBe(false)
         expect(await shown(page, `${PAGE} .srr-settings-section[data-section="feeds"]`)).toBe(true)
         expect(await page.$eval(back, (e) => e.getAttribute("aria-label"))).toBe("Back")
         // The arrow: up to the list, then closed.
         await page.click(back)
         await page.waitForFunction(
            (s) => document.querySelector(`${s} .srr-settings-section`) === null,
            { timeout: 20_000 },
            PAGE,
         )
         expect(await shown(page, `${PAGE} .srr-settings-nav`)).toBe(true)
         await page.click(back)
         await waitClosed(page)
      } finally {
         await close()
      }
   })
})

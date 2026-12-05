// Settings › Reading (D206) in a real browser, over a real
// `drr serve`: it holds Article text and Media alone (Show read, the relevance
// threshold and the list switch are the lane sheet's, D207); the
// controls apply at once, and what they store survives a reload — the text
// size through an article's computed font-size, the image proxy and the
// player speed through the section drawn again. The image proxy's Save keeps
// the focus.
import type { Browser, Page } from "puppeteer"
import { afterAll, beforeAll, describe, expect, it } from "vitest"

import { startDrr, type DrrServe } from "../drr-serve"
import { nItems, rssFeed } from "../fixtures"
import { feedServer, type FeedServer } from "../harness"
import { $rowTitles, clickRow, launchBrowser, waitList, waitReader } from "./helpers"
import { api, openPage, openSettings, waitSettingsAt } from "./kit"

const PAGE = "dialog.srr-settings"
const items = nItems(3, "reading") // ids 0-2

const waitClosed = (p: Page) => p.waitForFunction((s) => document.querySelector(s) === null, { timeout: 20_000 }, PAGE)
const closeSettings = async (p: Page) => {
   await p.click(`${PAGE} .srr-settings-done`)
   await waitClosed(p)
}
const radio = (name: string, value: string) => `${PAGE} input[name="${name}"][value="${value}"]`

describe("browser: Settings › Reading", () => {
   let d: DrrServe
   let feeds: FeedServer
   let browser: Browser

   const desktop = (storage: Record<string, string> = {}) =>
      openPage(browser, d.baseUrl, { viewport: { width: 1280, height: 800 }, storage, wait: waitList })

   beforeAll(async () => {
      feeds = await feedServer({ "/reading.xml": rssFeed("Reading", items) })
      d = await startDrr()
      await d.drr("feed", "add", "-t", "Reading", "-u", `${feeds.url}/reading.xml`)
      await d.drr("fetch")
      browser = await launchBrowser()
   })

   afterAll(async () => {
      await browser?.close()
      await d?.stop()
      await feeds?.close()
   })

   // D207: the list filters live on the lane sheet alone, so
   // Reading is the device's text and media and nothing else.
   it("holds Article text and Media alone: no list filter is drawn there", async () => {
      const [p, close] = await desktop()
      try {
         await openSettings(p, "reading")
         const host = `${PAGE} .srr-settings-section[data-section="reading"]`
         await p.waitForSelector(`${host} .srr-set-group`)
         expect(
            await p.$$eval(`${host} .srr-set-group > .srr-set-caption`, (es) => es.map((e) => e.textContent)),
         ).toEqual(["Article text", "Media"])
         for (const sel of [".srr-set-showread", 'input[name="srr-set-tier"]', 'input[name="srr-set-lanes"]'])
            expect(await p.$(`${host} ${sel}`), sel).toBeNull()
      } finally {
         await close()
      }
   })

   it("a larger text size changes the article's computed font-size", async () => {
      await api(d).reset()
      const [p, close] = await desktop()
      try {
         await openSettings(p, "reading")
         await p.click(radio("srr-reading-size", "4"))
         await closeSettings(p)
         const [title] = (await $rowTitles(p)) as string[]
         await clickRow(p, title)
         await waitReader(p)
         const px = await p.evaluate(() => ({
            prose: parseFloat(getComputedStyle(document.querySelector(".srr-content")!).fontSize),
            root: parseFloat(getComputedStyle(document.documentElement).fontSize),
         }))
         expect(px.prose).toBeCloseTo(1.4 * px.root, 1)
      } finally {
         await close()
      }
   })

   it("the image proxy survives a reload", async () => {
      const [p, close] = await desktop()
      try {
         await openSettings(p, "reading")
         await p.type(`${PAGE} .srr-imgproxy-input`, "ftp://nope.example/")
         await p.click(`${PAGE} .srr-imgproxy-save`)
         await p.waitForSelector(`${PAGE} .srr-imgproxy-error:not([hidden])`)
         expect(await p.evaluate(() => localStorage.getItem("srr-img-proxy"))).toBeNull()
         await p.$eval(`${PAGE} .srr-imgproxy-input`, (e) => ((e as HTMLInputElement).value = ""))
         await p.type(`${PAGE} .srr-imgproxy-input`, "proxy.example/?url=")
         await p.click(`${PAGE} .srr-imgproxy-save`)
         await p.waitForFunction(() => localStorage.getItem("srr-img-proxy") === "https://proxy.example/?url=")
         // The same Save keeps the focus, and the rejected Save's line is gone.
         expect(
            await p.evaluate((s) => {
               const save = document.querySelector(`${s} .srr-imgproxy-save`)
               return {
                  focused: save !== null && document.activeElement === save,
                  error: document.querySelector<HTMLElement>(`${s} .srr-imgproxy-error`)!.hidden,
               }
            }, PAGE),
         ).toEqual({ focused: true, error: true })

         // A reload on the address reopens Settings there (D206).
         await p.reload({ waitUntil: "load" })
         await waitList(p)
         await waitSettingsAt(p, "reading")
         expect(await p.$eval(`${PAGE} .srr-imgproxy-input`, (e) => (e as HTMLInputElement).value)).toBe(
            "https://proxy.example/?url=",
         )
      } finally {
         await close()
      }
   })

   it("the speed choice survives a reload", async () => {
      const [p, close] = await desktop()
      try {
         await openSettings(p, "reading")
         await p.click(radio("srr-set-rate", "1.5"))
         expect(await p.evaluate(() => localStorage.getItem("srr-player-rate"))).toBe("1.5")

         await p.reload({ waitUntil: "load" })
         await waitList(p)
         await waitSettingsAt(p, "reading")
         expect(await p.$eval(radio("srr-set-rate", "1.5"), (e) => (e as HTMLInputElement).checked)).toBe(true)
      } finally {
         await close()
      }
   })
})

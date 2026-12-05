// Settings › Reading (D206) in a real browser, over a real
// `drr serve`: the controls apply at once, and what they store survives a
// reload — Show read through the list, the text size through an article's
// computed font-size, the image proxy and the player speed through the
// section drawn again. A move started inside the section (the profile hint's
// Categories link) leaves the focus on the page's heading, and Save keeps it.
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

   it("Show read off hides a read row once Settings closes", async () => {
      await api(d).reset()
      await api(d).read([0], true)
      const [p, close] = await desktop({ "srr-unread-only": "0" })
      try {
         expect(await $rowTitles(p)).toHaveLength(3) // show read: the read row is listed
         await openSettings(p, "reading")
         const sw = `${PAGE} .srr-set-showread`
         expect(await p.$eval(sw, (e) => e.getAttribute("aria-checked"))).toBe("true")
         await p.click(sw)
         expect(await p.$eval(sw, (e) => e.getAttribute("aria-checked"))).toBe("false")
         await closeSettings(p)
         await p.waitForFunction(() => document.querySelectorAll(".srr-list a.srr-row").length === 2, {
            timeout: 20_000,
         })
         expect(await p.evaluate(() => localStorage.getItem("srr-unread-only"))).toBe("1")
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

   // D206: the link goes with the section it leaves, so on a
   // desktop too the page's heading takes the focus, never <body>.
   it("the profile hint's Categories link opens Categories with the focus on the page's heading", async () => {
      const [p, close] = await desktop()
      try {
         await openSettings(p, "reading")
         await p.click(`${PAGE} .srr-set-hint button`)
         await waitSettingsAt(p, "categories")
         expect(
            await p.evaluate(() => {
               const a = document.activeElement
               return { heading: a?.classList.contains("srr-settings-heading"), text: a?.textContent }
            }),
         ).toEqual({ heading: true, text: "Categories" })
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

// Reader edge states through the real UI (ported from srr's readeredge.e2e at
// drr-fork-point; plan 5k). The dead edges: the newest article reads an
// explicit "0" next pill, a disabled next and the margin bell on a step into
// the wall instead of a silent no-op; the oldest is the same on the left.
//
// srr's "Not started" placeholder is gone with the frontier (spec §5.2): a
// lane picked from the reader lands on its first unread article (a resume
// landing), whatever was read before — the case that replaces it below.
import type { Browser, Page } from "puppeteer"
import { afterAll, beforeAll, beforeEach, describe, expect, it } from "vitest"

import { startDrr, type DrrServe } from "../drr-serve"
import { nItems, rssFeed } from "../fixtures"
import { feedServer, type FeedServer } from "../harness"
import { launchBrowser, waitReader, waitTitle } from "./helpers"
import { $pill, api, fetchInTurn, openPage, settled, waitPill } from "./kit"

// Feeds seeded in turn (fetchInTurn, D75) → ids 0,1 = news (feed 0) · 2,3 = sport (feed 1, newest).
const news = nItems(2, "news", 0)
const sport = nItems(2, "sport", 10)

// The bell class is transient (240ms): record it with an observer armed
// BEFORE the keypress instead of racing a poll against it.
async function armBell(p: Page, cls: string): Promise<void> {
   await p.evaluate((c) => {
      const reader = document.querySelector(".srr-reader")!
      new MutationObserver(() => {
         if (reader.classList.contains(c)) (window as unknown as { __bell: boolean }).__bell = true
      }).observe(reader, { attributes: true, attributeFilter: ["class"] })
   }, cls)
}
const waitBell = (p: Page) => p.waitForFunction(() => (window as unknown as { __bell?: boolean }).__bell === true)

describe("browser: reader edge states", () => {
   let d: DrrServe
   let feeds: FeedServer
   let browser: Browser

   beforeAll(async () => {
      d = await startDrr()
      feeds = await feedServer({
         "/news.xml": rssFeed("News", news),
         "/sport.xml": rssFeed("Sport", sport),
      })
      await d.drr("feed", "add", "-t", "News", "-u", `${feeds.url}/news.xml`)
      await d.drr("feed", "add", "-t", "Sport", "-u", `${feeds.url}/sport.xml`)
      await fetchInTurn(d, 2)
      browser = await launchBrowser()
   })

   beforeEach(() => api(d).reset())

   afterAll(async () => {
      await browser?.close()
      await d?.stop()
      await feeds?.close()
   })

   it("a lane picked from the reader lands on its first unread, never on a placeholder", async () => {
      // Deep-link into the reader filtered to news (#0!0); sport's articles
      // stay unread (a #pos at boot is a resume landing).
      const [page, close] = await openPage(browser, `${d.baseUrl}#0!0`, { wait: waitReader })
      try {
         await settled(page)
         await page.click(".srr-filter")
         await page.waitForSelector('.srr-picker [data-value="1"]')
         await page.click('.srr-picker [data-value="1"]')
         await waitTitle(page, "sport title 0")
         expect(await page.$eval(".srr-reader", (e) => e.classList.contains("srr-reader-empty"))).toBe(false)
         // The rest of the lane is ahead: the next pill counts it, Next is armed.
         await waitPill(page, "1")
         expect(await page.$eval(".srr-next", (e) => (e as HTMLButtonElement).disabled)).toBe(false)
         await settled(page)
         await page.keyboard.press("ArrowRight")
         await waitTitle(page, "sport title 1")
         await waitPill(page, "0")
      } finally {
         await close()
      }
   })

   it("the newest article is a dead edge: explicit 0 pill, disabled next, margin bell on a step", async () => {
      const [page, close] = await openPage(browser, `${d.baseUrl}#3`, { wait: waitReader }) // the newest id
      try {
         expect(await page.$eval(".srr-title", (e) => e.textContent)).toBe("sport title 1")
         await waitPill(page, "0")
         expect(await $pill(page)).toBe("0") // the last article reads an explicit 0
         expect(await page.$eval(".srr-next", (e) => (e as HTMLButtonElement).disabled)).toBe(true)

         await armBell(page, "srr-bell-right")
         await page.keyboard.press("ArrowRight")
         await waitBell(page)
         // The dead-edge step never navigated anywhere.
         expect(await page.$eval(".srr-title", (e) => e.textContent)).toBe("sport title 1")
      } finally {
         await close()
      }
   })

   it("the oldest article is a dead edge on the left: disabled prev, the left bell on a step", async () => {
      const [page, close] = await openPage(browser, `${d.baseUrl}#0`, { wait: waitReader })
      try {
         expect(await page.$eval(".srr-title", (e) => e.textContent)).toBe("news title 0")
         await page.waitForFunction(() => (document.querySelector(".srr-prev") as HTMLButtonElement).disabled, {
            timeout: 20_000,
         })
         await armBell(page, "srr-bell-left")
         await page.keyboard.press("ArrowLeft")
         await waitBell(page)
         expect(await page.$eval(".srr-title", (e) => e.textContent)).toBe("news title 0")
      } finally {
         await close()
      }
   })
})

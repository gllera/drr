// Reader edge states through the real UI (ported from srr's readeredge.e2e at
// drr-fork-point; plan 5k). The dead edges: the newest article reads an
// explicit "0" next pill, a disabled next and the margin bell on a step into
// the wall instead of a silent no-op; the oldest is the same on the left.
//
// The not-started placeholder is back, keyed off the server's read state
// instead of srr's device frontier (spec 2026-10-19 §5, D79): a lane picked
// from the reader lands on it — no article, the lane's label over its unread
// backlog, Next armed — and the first article is shown, and marked, one step
// later. The first case below pins that entry and the two steps from it.
//
// A Show-read flip under an open article is an explicit entry with no landing:
// the arrows and the pill re-derive over the new view as a synchronous
// projection (D126), which opens that view itself in the single-surface
// reader and places an article the unread view does not list. The last case
// pins both, through the real lane sheet.
import type { Browser, Page } from "puppeteer"
import { afterAll, beforeAll, beforeEach, describe, expect, it } from "vitest"

import { startDrr, type DrrServe } from "../drr-serve"
import { nItems, rssFeed } from "../fixtures"
import { feedServer, type FeedServer } from "../harness"
import { launchBrowser, waitReader, waitTitle } from "./helpers"
import { $pill, api, fetchInTurn, mark, openLaneSheet, openPage, openSettings, settled, since, waitPill } from "./kit"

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

   it("a lane picked from the reader lands on the not-started placeholder, armed with its backlog", async () => {
      // Deep-link into the reader filtered to news (#0!0): news title 0 is
      // shown, and so marked; sport's two articles stay unread.
      const [page, close] = await openPage(browser, `${d.baseUrl}#0!0`, { wait: waitReader })
      try {
         await settled(page)
         await openLaneSheet(page)
         await page.waitForSelector('.srr-picker [data-value="1"]')
         await page.click('.srr-picker [data-value="1"]')
         // The placeholder: no article, the lane's backlog in the copy and the
         // pill, Next armed.
         await page.waitForFunction(
            () => document.querySelector(".srr-reader")?.classList.contains("srr-reader-empty") === true,
            { timeout: 20_000 },
         )
         expect(await page.$eval(".srr-reader .srr-empty-msg", (e) => e.textContent)).toBe(
            "2 unread. Tap Next to start reading.",
         )
         await waitPill(page, "2")
         expect(await page.$eval(".srr-next", (e) => (e as HTMLButtonElement).disabled)).toBe(false)
         // → from the placeholder opens the lane's first unread; the pill counts
         // down as each article is shown.
         await settled(page)
         await page.keyboard.press("ArrowRight")
         await waitTitle(page, "sport title 0")
         await waitPill(page, "1")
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

   it("a Show-read flip under an open article re-arms ‹ and Next over the new view, with no landing", async () => {
      await api(d).read([0], true) // news title 0 read; 2 and 3 (sport) unread
      const [page, close] = await openPage(browser, `${d.baseUrl}#1`, {
         wait: waitReader,
         storage: { "srr-unread-only": "1" },
      })
      // The arrows as the DOM shows them: disabled ‹, disabled Next, the pill.
      const arrows = (want: [boolean, boolean, string]) =>
         page.waitForFunction(
            (w) =>
               (document.querySelector(".srr-prev") as HTMLButtonElement).disabled === w[0] &&
               (document.querySelector(".srr-next") as HTMLButtonElement).disabled === w[1] &&
               document.querySelector(".srr-next-count")?.textContent === w[2],
            { timeout: 20_000 },
            want,
         )
      // Settings › Reading's Show read (D206). A phone's reader
      // floats no ···, so Settings opens from the keyboard's ? (at Shortcuts),
      // and Escape goes up to the section list, for Reading. Then Settings
      // closed: Escape up to the section list again, and again closes the page.
      const toSections = async () => {
         await page.keyboard.press("Escape")
         await page.waitForSelector("dialog.srr-settings .srr-settings-nav:not([hidden])")
      }
      const flipShowRead = async () => {
         await page.keyboard.press("?")
         await page.waitForSelector('dialog.srr-settings[open] .srr-settings-section[data-section="shortcuts"]')
         await toSections()
         await openSettings(page, "reading")
         await page.click("dialog.srr-settings .srr-set-showread")
         await toSections()
         await page.keyboard.press("Escape")
         await page.waitForFunction(() => !document.querySelector("dialog.srr-settings"), { timeout: 20_000 })
      }
      try {
         // news title 1, shown and so read. The unread view lists 2 and 3 and
         // its at-card: nothing unread below 1, so no ‹; two unread ahead.
         await settled(page)
         expect(await page.$eval(".srr-title", (e) => e.textContent)).toBe("news title 1")
         await arrows([true, false, "2"])

         // Show read on: the view that lists every article opens with no
         // landing, and 0 is below 1 in it.
         await flipShowRead()
         await arrows([false, false, "2"])

         // Show read off: the new unread view does not list 1 (read now). Its
         // at=1 page places it, and the count comes back once that page landed.
         const at = mark(d)
         await flipShowRead()
         await arrows([true, false, "2"])
         expect(since(d, at, /^GET \/api\/list\?lane=all&unread=1&at=1&/)).toHaveLength(1)
         expect(await page.evaluate(() => location.hash)).toBe("#1") // no landing anywhere
         expect(await page.$eval(".srr-title", (e) => e.textContent)).toBe("news title 1")

         // → steps on from 1's place in the lane: the next unread, not a jump.
         await page.keyboard.press("ArrowRight")
         await waitTitle(page, "sport title 0")
      } finally {
         await close()
      }
   })
})

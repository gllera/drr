// The per-row read toggle (list.ts toggleRowRead), driven with a REAL mouse:
// the desktop path to "mark unread" under the ★, where the ← swipe is touch
// input and `u` the keyboard's. A hover tool: unseen on a row at rest, shown
// under the pointer, and a click acts on that row alone — the row's state, the
// server's flag — without opening the reader. The stylesheet's hover rule and
// the (pointer: coarse) query are what a mocked DOM cannot vouch for, so this
// suite reads the computed styles in Chrome.
import type { Browser, Page } from "puppeteer"
import { afterAll, beforeAll, beforeEach, describe, expect, it } from "vitest"

import { startDrr, type DrrServe } from "../drr-serve"
import { nItems, rssFeed } from "../fixtures"
import { feedServer, type FeedServer } from "../harness"
import { launchBrowser, waitList } from "./helpers"
import { api, openPage, waitFlag } from "./kit"

const items = nItems(4, "rowread") // ids 0-3

const $unread = (p: Page) =>
   p.$$eval(".srr-list a.srr-row", (els) => els.map((e) => e.classList.contains("srr-row-unread")))
const listShown = (p: Page) => p.evaluate(() => !(document.querySelector(".srr-list") as HTMLElement).hidden)
// The toggle of the row whose title matches: its opacity as computed, its label.
const $toggle = (p: Page, title: string) =>
   p.evaluate((t) => {
      const row = [...document.querySelectorAll(".srr-list a.srr-row")].find(
         (e) => e.querySelector(".srr-row-title")?.textContent === t,
      )
      const el = row?.querySelector<HTMLElement>(".srr-row-read")
      if (!el) return null
      const cs = getComputedStyle(el)
      const r = el.getBoundingClientRect()
      return {
         opacity: cs.opacity,
         display: cs.display,
         label: el.getAttribute("aria-label"),
         x: r.x + r.width / 2,
         y: r.y + r.height / 2,
      }
   }, title)
const waitUnread = (p: Page, title: string, unread: boolean) =>
   p.waitForFunction(
      (t, u) => {
         const row = [...document.querySelectorAll(".srr-list a.srr-row")].find(
            (e) => e.querySelector(".srr-row-title")?.textContent === t,
         )
         return !!row && row.classList.contains("srr-row-unread") === u
      },
      { timeout: 20_000 },
      title,
      unread,
   )

describe("browser: the row read toggle", () => {
   let d: DrrServe
   let browser: Browser
   let feeds: FeedServer

   // A desktop page: a fine pointer that hovers, no touch. Show read on, so a
   // row marked read stays.
   const open = (hash: string, o: { hasTouch?: boolean } = {}) =>
      openPage(browser, `${d.baseUrl}${hash}`, {
         viewport: { width: 1100, height: 900, hasTouch: o.hasTouch ?? false },
         storage: { "srr-unread-only": "0" },
         wait: waitList,
      })

   beforeAll(async () => {
      d = await startDrr()
      feeds = await feedServer({ "/rowread.xml": rssFeed("Rowread", items) })
      await d.drr("feed", "add", "-t", "Rowread", "-u", `${feeds.url}/rowread.xml`)
      await d.drr("fetch")
      browser = await launchBrowser()
   })

   beforeEach(() => api(d).reset())

   afterAll(async () => {
      await browser?.close()
      await d?.stop()
      await feeds?.close()
   })

   it("appears under the pointer, and a click marks that row read, then unread again — never opening the reader", async () => {
      const [p, close] = await open("#")
      try {
         expect(await $unread(p)).toEqual([true, true, true, true])
         // At rest: present, labelled by the act on offer, unseen.
         const rest = await $toggle(p, "rowread title 2")
         expect(rest).not.toBeNull()
         expect(rest!.display).not.toBe("none")
         expect(rest!.opacity).toBe("0")
         expect(rest!.label).toBe("Mark read")

         // Under the pointer: shown.
         await p.mouse.move(rest!.x, rest!.y)
         await p.waitForFunction(
            () => {
               const el = document.querySelectorAll(".srr-list a.srr-row .srr-row-read")[1]
               return el !== undefined && getComputedStyle(el).opacity === "1"
            },
            { timeout: 5_000 },
         )
         await p.screenshot({ path: process.env.ROWREAD_SHOT ?? "/dev/null" })

         // A click: that article read, on the server too; the list stays.
         await p.mouse.click(rest!.x, rest!.y)
         await waitUnread(p, "rowread title 2", false)
         expect(await $unread(p)).toEqual([true, false, true, true])
         expect((await $toggle(p, "rowread title 2"))!.label).toBe("Mark unread")
         await waitFlag(d, 2, true)
         expect([...(await api(d).flags())].filter(([, r]) => r).map(([id]) => id)).toEqual([2])
         expect(await listShown(p)).toBe(true)

         // Again: unread, on the server too.
         await p.mouse.click(rest!.x, rest!.y)
         await waitUnread(p, "rowread title 2", true)
         await waitFlag(d, 2, false)
         expect(await listShown(p)).toBe(true)

         // A click on the row's title still opens the reader.
         const title = await p.evaluate(() => {
            const r = document.querySelectorAll(".srr-list a.srr-row .srr-row-title")[0].getBoundingClientRect()
            return { x: r.x + r.width / 2, y: r.y + r.height / 2 }
         })
         await p.mouse.click(title.x, title.y)
         await p.waitForFunction(() => !!location.hash.match(/^#\d/), { timeout: 20_000 })
      } finally {
         await close()
      }
   })

   it("is not there on a touch screen: the ← swipe is that path", async () => {
      const [p, close] = await open("#", { hasTouch: true })
      try {
         // Puppeteer's hasTouch viewport reports a coarse primary pointer.
         expect(await p.evaluate(() => matchMedia("(pointer: coarse)").matches)).toBe(true)
         expect((await $toggle(p, "rowread title 2"))!.display).toBe("none")
      } finally {
         await close()
      }
   })
})

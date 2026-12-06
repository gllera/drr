// ＋ New entry in the configuration editor (D216), driven through the real Settings ›
// Configuration on Chrome's own mouse and keyboard: a click on `feeds` shows the section, a click
// on the path row's ＋ New entry adds a feed with its required members empty and enters it, the
// caret after `title: `; typing a title, then a URL on the next line, leaves the live check at "No
// errors · 1 change", and Review lists the feed as added.
import type { Browser, Page } from "puppeteer"
import { afterAll, beforeAll, describe, expect, it } from "vitest"

import { startDrr, type DrrServe } from "../drr-serve"
import { nItems, rssFeed } from "../fixtures"
import { feedServer, type FeedServer } from "../harness"
import { BOX, CONFIG, clickConfigButton, marginDrawn } from "./config-kit"
import { launchBrowser, waitList } from "./helpers"
import { frames, openPage, openSettings } from "./kit"

const PATH = `${CONFIG} nav.srr-config-path`
const ADD = `${PATH} button.srr-config-new`
const SAID = `${CONFIG} .srr-config-editor .srr-config-announce`
const STATUS = `${CONFIG} .srr-config-edit > .row > .srr-config-status`

describe("browser: ＋ New entry (D216)", () => {
   let d: DrrServe
   let feeds: FeedServer
   let browser: Browser

   beforeAll(async () => {
      d = await startDrr()
      feeds = await feedServer({ "/a.xml": rssFeed("Ofertas", nItems(2, "a")) })
      await d.drr("feed", "add", "-t", "Ofertas", "-u", `${feeds.url}/a.xml`)
      await d.drr("fetch", "-i", "0")
      browser = await launchBrowser()
   })

   afterAll(async () => {
      await browser?.close()
      await d?.stop()
      await feeds?.close()
   })

   const boxValue = (p: Page) => p.$eval(BOX, (e) => (e as HTMLTextAreaElement).value)
   const pathText = (p: Page) =>
      p.$eval(PATH, (e) => [...e.querySelectorAll(".srr-config-step")].map((s) => s.textContent).join(" › "))
   // The centre of `find` on the painted row of the box's line starting `start`, in the viewport.
   const centreOf = (p: Page, start: string, find: string) =>
      p.evaluate(
         (cfg, s, f) => {
            const row = [...document.querySelectorAll(`${cfg} .srr-config-paint-row`)].find((r) =>
               r.textContent!.startsWith(s),
            )
            if (row === undefined) throw new Error(`no painted row starting ${s}`)
            const at = row.textContent!.indexOf(f)
            const r = document.createRange()
            const walk = document.createTreeWalker(row, NodeFilter.SHOW_TEXT)
            let o = 0
            for (let t = walk.nextNode() as Text | null; t !== null; t = walk.nextNode() as Text | null) {
               if (at >= o && at < o + t.length) r.setStart(t, at - o)
               if (at + f.length > o && at + f.length <= o + t.length) {
                  r.setEnd(t, at + f.length - o)
                  break
               }
               o += t.length
            }
            const q = r.getBoundingClientRect()
            return [(q.left + q.right) / 2, (q.top + q.bottom) / 2] as [number, number]
         },
         CONFIG,
         start,
         find,
      )

   it("adds a feed with its required members, and Review lists it as added", async () => {
      const [page, close] = await openPage(browser, d.baseUrl, {
         viewport: { width: 1280, height: 800 },
         wait: waitList,
      })
      try {
         await openSettings(page, "config")
         await marginDrawn(page)
         await frames(page)
         expect(await page.$(ADD)).toBeNull()
         await page.mouse.click(...(await centreOf(page, "feeds:", "feeds")))
         await frames(page)
         expect(await pathText(page)).toBe("Configuration › feeds")

         await page.click(ADD)
         await frames(page)
         expect(await pathText(page)).toBe("Configuration › feeds › new")
         expect(await boxValue(page)).toBe("  - title: \n    url: ")
         expect(await page.$eval(BOX, (e) => e === document.activeElement)).toBe(true)

         await page.keyboard.type("Fresh")
         await page.keyboard.press("ArrowDown")
         await page.keyboard.press("End")
         await page.keyboard.type("https://example.com/new.xml")
         await page.waitForFunction(
            (s) => document.querySelector(s)?.textContent === "No errors · 1 change",
            { timeout: 20_000 },
            STATUS,
         )
         expect(await page.$eval(SAID, (e) => e.textContent)).toBe("No errors")
         expect(await boxValue(page)).toBe("  - title: Fresh\n    url: https://example.com/new.xml")

         await clickConfigButton(page, "Review changes")
         await page.waitForSelector(`${CONFIG} .srr-config-list`)
         const lines = await page.$$eval(`${CONFIG} .srr-config-list > li > .line`, (all) =>
            all.map((l) => l.textContent!),
         )
         expect(lines).toHaveLength(1)
         expect(lines[0]).toMatch(/^\+ .*Fresh/)
      } finally {
         await close()
      }
   })
})

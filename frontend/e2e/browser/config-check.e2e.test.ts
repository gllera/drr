// The configuration editor's live check (D214), driven through the real Settings ›
// Configuration against a real `drr serve`: typed into a feed's entry, a recipe the store does not
// have is reported by the review route after the pause, as Review would report it; the status line
// left of Review says "1 error", its button lists the error with its `line N` link, and the line the
// error names carries a mark (the margin's marker, its title the message; the underline is the
// paint's, config-paint.e2e.test.ts's). The server names an entry's error at the entry's first line (`- id: 0`): folding the
// entry keeps that line in view, so the mark stays on its row; folding the block that holds the entry
// moves the mark to that fold's ⋯ hint. The recipe line removed, the check finds no error and the
// one change left (the title), and the marks go. Only the error count is announced: a visually
// hidden polite region says "1 error", then "No errors"; the status line is no live region.
import type { Browser, Page } from "puppeteer"
import { afterAll, beforeAll, describe, expect, it } from "vitest"

import { startDrr, type DrrServe } from "../drr-serve"
import { nItems, rssFeed } from "../fixtures"
import { feedServer, type FeedServer } from "../harness"
import { BOX, CONFIG, clickArrow, hintAt, marginDrawn, rowOf, selectIn } from "./config-kit"
import { launchBrowser, waitList } from "./helpers"
import { mark, openPage, openSettings, since } from "./kit"

const STATUS = `${CONFIG} .srr-config-edit > .row > .srr-config-status`
const SAID = `${CONFIG} .srr-config-editor .srr-config-announce`

describe("browser: the configuration editor's live check (D214)", () => {
   let d: DrrServe
   let feeds: FeedServer
   let browser: Browser

   beforeAll(async () => {
      d = await startDrr()
      feeds = await feedServer({ "/a.xml": rssFeed("Alpha", nItems(2, "a")) })
      await d.drr("feed", "add", "-t", "Alpha", "-u", `${feeds.url}/a.xml`)
      await d.drr("fetch", "-i", "0")
      browser = await launchBrowser()
   })

   afterAll(async () => {
      await browser?.close()
      await d?.stop()
      await feeds?.close()
   })

   const status = (p: Page) => p.$eval(STATUS, (e) => e.textContent)
   const waitStatus = (p: Page, text: string) =>
      p.waitForFunction((s, t) => document.querySelector(s)?.textContent === t, { timeout: 20_000 }, STATUS, text)
   // Each margin marker: its row's document line (1-based) and its title.
   const markers = (p: Page) =>
      p.$$eval(`${CONFIG} .srr-config-row > .srr-config-mark`, (ms) =>
         ms.map((m) => [Number(m.parentElement!.getAttribute("data-line")), m.getAttribute("title")]),
      )
   const markedHints = (p: Page) =>
      p.$$eval(`${CONFIG} .srr-config-fold-hint.srr-config-marked`, (hs) =>
         hs.map((h) => [Number(h.getAttribute("data-line")), h.getAttribute("title")]),
      )

   it("an unknown recipe typed into a feed is marked at the line the error names, and through folds", async () => {
      const [page, close] = await openPage(browser, d.baseUrl, {
         viewport: { width: 1280, height: 800 },
         wait: waitList,
      })
      try {
         await openSettings(page, "config")
         await page.waitForSelector(`${CONFIG} .srr-config-editor`)
         await marginDrawn(page)
         // The status line: left of Review on the edit row, empty while the text is the opened one; the
         // error count's polite region, visually hidden, beside it in the editor.
         expect(await page.$eval(STATUS, (e) => e.hasAttribute("aria-live"))).toBe(false)
         expect(
            await page.$eval(SAID, (e) => {
               const r = e.getBoundingClientRect()
               return [e.getAttribute("aria-live"), e.textContent, r.width <= 1 && r.height <= 1]
            }),
         ).toEqual(["polite", "", true])
         const place = await page.$eval(STATUS, (e) => {
            const s = e.getBoundingClientRect()
            const r = e.nextElementSibling!.getBoundingClientRect()
            return { left: s.right <= r.left, review: e.nextElementSibling!.textContent, row: s.top < r.bottom }
         })
         expect(place).toEqual({ left: true, review: "Review changes", row: true })
         expect(await status(page)).toBe("")
         const at = mark(d)

         // The feed's entry opened, its title changed and a recipe line typed under it.
         const id0 = await rowOf(page, "  - id: 0")
         expect(id0).toBeGreaterThan(0)
         await clickArrow(page, id0)
         await selectIn(page, "    title: Alpha\n", "    title: Alpha".length, 0)
         await page.keyboard.type(" Checked")
         // Enter keeps the line's indentation (D216).
         await page.keyboard.press("Enter")
         await page.keyboard.type("recipe: nope")
         expect(await page.$eval(BOX, (e) => (e as HTMLTextAreaElement).value)).toContain(
            "  - id: 0\n    title: Alpha Checked\n    recipe: nope\n    url: ",
         )

         // After the pause: one error, its button listing it at the line the server names.
         await waitStatus(page, "1 error")
         expect(await page.$eval(SAID, (e) => e.textContent)).toBe("1 error")
         expect(since(d, at, /^POST \/api\/config\/plan$/).length).toBeGreaterThanOrEqual(1)
         await page.click(`${STATUS} button`)
         await page.waitForSelector(`${CONFIG} .srr-config-errors button.srr-config-line`)
         const listed = await page.$$eval(`${CONFIG} .srr-config-errors > li`, (ls) => ls.map((l) => l.textContent))
         expect(listed).toHaveLength(1)
         const m = /^line (\d+): (.*recipe "nope" does not exist.*)$/.exec(listed[0] ?? "")
         expect(m).not.toBeNull()
         const [line, message] = [Number(m![1]), m![2]]
         // The entry's first line, as the server reports an entry's errors.
         expect(line).toBe(
            await page.$eval(`${CONFIG} .srr-config-row[data-row="${id0}"]`, (e) =>
               Number(e.getAttribute("data-line")),
            ),
         )
         expect(await markers(page)).toEqual([[line, message]])
         expect(await markedHints(page)).toEqual([])

         // The entry folded: its first line still shows, and keeps the mark on its row.
         await clickArrow(page, id0)
         expect(await hintAt(page, id0)).toBe("⋯ Alpha Checked")
         expect(await markers(page)).toEqual([[line, message]])
         expect(await markedHints(page)).toEqual([])

         // The block holding it folded: the mark moves to that fold's ⋯ hint.
         const feedsRow = await rowOf(page, "feeds:")
         expect(feedsRow).toBeGreaterThan(0)
         const feedsLine = await page.$eval(`${CONFIG} .srr-config-row[data-row="${feedsRow}"]`, (e) =>
            Number(e.getAttribute("data-line")),
         )
         await clickArrow(page, feedsRow)
         expect(await rowOf(page, "  - id: 0")).toBe(-1)
         expect(await markers(page)).toEqual([])
         expect(await markedHints(page)).toEqual([[feedsLine, message]])
         expect(await status(page)).toBe("1 error") // folding changes no text: nothing checked again

         // Unfolded down to the recipe line, and the line removed: no error, the title's one change.
         await clickArrow(page, feedsRow)
         await clickArrow(page, await rowOf(page, "  - id: 0"))
         await selectIn(page, "\n    recipe: nope\n", 0, "\n    recipe: nope".length)
         await page.keyboard.press("Backspace")
         expect(await page.$eval(BOX, (e) => (e as HTMLTextAreaElement).value)).toContain(
            "  - id: 0\n    title: Alpha Checked\n    url: ",
         )
         await waitStatus(page, "No errors · 1 change")
         expect(await page.$eval(SAID, (e) => e.textContent)).toBe("No errors")
         // The list the button opened goes with the error.
         expect(await page.$$(`${CONFIG} .srr-config-errors > li`)).toHaveLength(0)
         expect(await markers(page)).toEqual([])
         expect(await markedHints(page)).toEqual([])
         // Only read: nothing was applied.
         expect(since(d, at, /^POST \/api\/config\/apply$/)).toHaveLength(0)
      } finally {
         await close()
      }
   })
})

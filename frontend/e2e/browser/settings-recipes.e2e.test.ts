// Settings › Recipes (D206) in a real browser, over a real `drr
// serve`: the table with `default`, a recipe created in the editor that
// replaces the table, edited and deleted through the confirm, each Save or
// Delete back at the table with the focus on a button of it.
import type { Browser, Page } from "puppeteer"
import { afterAll, beforeAll, describe, expect, it } from "vitest"

import { startDrr, type DrrServe } from "../drr-serve"
import { nItems, rssFeed } from "../fixtures"
import { feedServer, type FeedServer } from "../harness"
import { launchBrowser, waitList } from "./helpers"
import { fetchInTurn, mark, openPage, openSettings, since } from "./kit"

const SECTION = 'dialog.srr-settings .srr-settings-section[data-section="recipes"]'
const names = (p: Page) =>
   p.$$eval(`${SECTION} table tbody tr td:first-child span.chip`, (els) => els.map((e) => e.textContent))
const clickText = (p: Page, text: string) =>
   p.evaluate(
      (sel, t) => {
         const b = [...document.querySelectorAll<HTMLButtonElement>(`${sel} button`)].find((x) => x.textContent === t)
         if (!b) throw new Error(`no button ${t}`)
         b.click()
      },
      SECTION,
      text,
   )
const waitTable = (p: Page) => p.waitForSelector(`${SECTION} table`, { timeout: 20_000 })
const waitEditor = (p: Page) => p.waitForSelector(`${SECTION} .recipe-editor`, { timeout: 20_000 })
const focusedLabel = (p: Page) =>
   p.evaluate(() => {
      const a = document.activeElement
      return a?.getAttribute("aria-label") ?? a?.textContent ?? null
   })

describe("browser: Settings › Recipes", () => {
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

   it("create, edit and delete a recipe in Settings › Recipes", async () => {
      const [page, close] = await openPage(browser, d.baseUrl, {
         viewport: { width: 1280, height: 800 },
         wait: waitList,
      })
      try {
         await openSettings(page, "recipes")
         await waitTable(page)
         expect(await names(page)).toEqual(["default"])
         expect(await page.$(`${SECTION} .preview-panel`)).not.toBeNull()

         // Create: the editor replaces the table.
         await clickText(page, "+ New recipe")
         await waitEditor(page)
         expect(await page.$(`${SECTION} table`)).toBeNull()
         await page.type(`${SECTION} input[name=name]`, "clean")
         await clickText(page, "+ step")
         await page.waitForSelector(`${SECTION} div.steps .step input`)
         await page.type(`${SECTION} div.steps .step input`, "#sanitize")
         let at = mark(d)
         await clickText(page, "Save")
         await waitTable(page)
         await page.waitForFunction(
            (sel) =>
               [...document.querySelectorAll(`${sel} table tbody tr`)].some(
                  (tr) =>
                     tr.querySelector("td span.chip")?.textContent === "clean" &&
                     tr.querySelector("div.pipe span.tok")?.textContent === "#sanitize",
               ),
            { timeout: 20_000 },
            SECTION,
         )
         expect(await names(page)).toEqual(["default", "clean"])
         expect(since(d, at, /^PUT \/api\/recipes\/clean$/)).toHaveLength(1)
         await page.waitForFunction(() => document.activeElement?.getAttribute("aria-label") === "Edit")
         expect(
            await page.evaluate(() => document.activeElement?.closest("tr")?.querySelector("td")?.textContent),
         ).toBe("clean")

         // Edit: default has no Delete; clean gains a step.
         await page.click(`${SECTION} tbody tr:nth-child(1) td.actions button`)
         await waitEditor(page)
         expect(await page.$(`${SECTION} button.delete-left`)).toBeNull()
         await clickText(page, "Cancel")
         await waitTable(page)
         await page.waitForFunction(() => document.activeElement?.getAttribute("aria-label") === "Edit")

         await page.click(`${SECTION} tbody tr:nth-child(2) td.actions button`)
         await waitEditor(page)
         expect(await page.$eval(`${SECTION} input[name=name]`, (e) => (e as HTMLInputElement).value)).toBe("clean")
         await clickText(page, "+ step")
         await page.waitForSelector(`${SECTION} div.steps .step:nth-child(2) input`)
         await page.type(`${SECTION} div.steps .step:nth-child(2) input`, "#embed")
         at = mark(d)
         await clickText(page, "Save")
         await waitTable(page)
         await page.waitForFunction(
            (sel) =>
               [...document.querySelectorAll(`${sel} tbody tr`)].some(
                  (tr) => tr.querySelectorAll("div.pipe span.tok").length === 2,
               ),
            { timeout: 20_000 },
            SECTION,
         )
         expect(since(d, at, /^PUT \/api\/recipes\/clean$/)).toHaveLength(1)

         // Delete, through the confirm.
         await page.click(`${SECTION} tbody tr:nth-child(2) td.actions button`)
         await waitEditor(page)
         at = mark(d)
         await clickText(page, "Delete")
         await page.waitForSelector("dialog.confirm-dialog[open]")
         await page.click("dialog.confirm-dialog button.btn.danger")
         await waitTable(page)
         await page.waitForFunction(
            (sel) => document.querySelectorAll(`${sel} table tbody tr`).length === 1,
            { timeout: 20_000 },
            SECTION,
         )
         expect(await names(page)).toEqual(["default"])
         expect(since(d, at, /^DELETE \/api\/recipes\/clean$/)).toHaveLength(1)
         expect(await focusedLabel(page)).not.toBeNull()
      } finally {
         await close()
      }
   })
})

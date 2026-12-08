// Settings › Feeds (D206) in a real browser over a real `drr
// serve`: the lane sheet's Manage face moved into the Settings page, with the
// feed editor, Add feed and a tag's rollup drawn in place of the list. A save
// re-titles the row in the list (the refresh it asks for), and the lane sheet
// follows once Settings closes; an add lists its feed; a delete asks first,
// and its Cancel keeps both the feed and the editor; a tag's caption opens
// the tag card's grids, whose way back lands on the caption.
//
// One data dir for the file (D38): feeds 0 ("Alpha") and 1 ("Delta") under
// "world", fetched; each case touches its own feed (0 renamed, a new one
// added from its URL, 1 deleted, the tag read).
import type { Page } from "puppeteer"
import type { Browser } from "puppeteer"
import { afterAll, beforeAll, describe, expect, it } from "vitest"

import { startDrr, type DrrServe } from "../drr-serve"
import { nItems, pubDate, rssFeed } from "../fixtures"
import { feedServer, type FeedServer } from "../harness"
import { launchBrowser, waitList } from "./helpers"
import { api, fetchInTurn, mark, openLaneSheet, openPage, openSettings, since, waitLogged } from "./kit"

const PAGE = "dialog.srr-settings"
const HOST = `${PAGE} .srr-settings-section[data-section="feeds"]`
const EDITOR = `${HOST} .feed-editor`

// An RSS 2.0 document with a <channel>: the add case reads the feed's title
// off the wire (POST /api/resolve), which fixtures.ts's rssFeed() leaves out.
const rss2 = (title: string) =>
   `<?xml version="1.0" encoding="UTF-8"?>\n<rss version="2.0"><channel><title>${title}</title>` +
   `<link>http://example.com</link><description>${title} feed</description>` +
   `<item><title>${title} 0</title><link>http://example.com/${title}/0</link>` +
   `<guid isPermaLink="false">${title}-0</guid><pubDate>${pubDate(10)}</pubDate>` +
   `<description>${title} 0</description></item></channel></rss>`

// The list's row of feed `id`: its title alone, or null when it has none.
const rowTitle = (p: Page, id: number) =>
   p.evaluate(
      (sel) => document.querySelector(sel)?.querySelector(".srr-row-title")?.textContent ?? null,
      `${HOST} a.srr-manage-row[data-value="${id}"]`,
   )
const waitRowTitle = (p: Page, id: number, want: string | null) =>
   p.waitForFunction(
      (sel, w) => (document.querySelector(sel)?.querySelector(".srr-row-title")?.textContent ?? null) === w,
      { timeout: 20_000 },
      `${HOST} a.srr-manage-row[data-value="${id}"]`,
      want,
   )
// The editor in place, headed `title` ("Edit feed #0", "Add feed").
const waitEditor = (p: Page, title: string) =>
   p.waitForFunction(
      (sel, t) => document.querySelector(`${sel} .card-head h3`)?.textContent === t,
      { timeout: 20_000 },
      EDITOR,
      title,
   )
const waitListShown = (p: Page) =>
   p.waitForFunction((sel) => document.querySelector(`${sel} .srr-feeds-list`) !== null, { timeout: 20_000 }, HOST)
// Click the button labelled `label` inside `scope`; throws when there is none.
const clickButton = (p: Page, scope: string, label: string) =>
   p.evaluate(
      (s, l) => {
         const btn = [...document.querySelectorAll<HTMLButtonElement>(`${s} button`)].find((b) => b.textContent === l)
         if (!btn) throw new Error(`${s} has no "${l}" button`)
         btn.click()
      },
      scope,
      label,
   )
const focused = (p: Page, sel: string) => p.evaluate((s) => document.activeElement?.matches(s) ?? false, sel)

describe("browser: Settings › Feeds", () => {
   let d: DrrServe
   let feeds: FeedServer
   let browser: Browser

   beforeAll(async () => {
      feeds = await feedServer({
         "/a.xml": rssFeed("Alpha", nItems(2, "a")),
         "/d.xml": rssFeed("Delta", nItems(1, "d")),
         "/b.xml": { body: rss2("Beta"), type: "application/rss+xml" },
      })
      d = await startDrr()
      await d.drr("feed", "add", "-t", "Alpha", "-g", "world", "-u", `${feeds.url}/a.xml`) // feed 0
      await d.drr("feed", "add", "-t", "Delta", "-g", "world", "-u", `${feeds.url}/d.xml`) // feed 1
      await fetchInTurn(d, 2)
      browser = await launchBrowser()
   })

   afterAll(async () => {
      await browser?.close()
      await d?.stop()
      await feeds?.close()
   })

   const open = () => openPage(browser, d.baseUrl, { viewport: { width: 1280, height: 800 }, wait: waitList })

   it("edit a feed's title from Settings › Feeds and see it in the list and the lane sheet", async () => {
      const [page, close] = await open()
      try {
         await openSettings(page, "feeds")
         // The Manage face's list: the caption, both feeds under it, the head.
         expect(await page.$$eval(`${HOST} .srr-manage-caption`, (es) => es.map((e) => e.textContent))).toEqual([
            "world",
         ])
         expect(await rowTitle(page, 0)).toBe("Alpha")
         expect(await page.$eval(`${HOST} .srr-feeds-count`, (e) => e.textContent)).toBe("2 feeds")

         await page.click(`${HOST} a.srr-manage-row[data-value="0"]`)
         await waitEditor(page, "Edit feed #0")
         // The editor replaced the list, Health and Fetch now included.
         expect(await page.$(`${HOST} .srr-feeds-list`)).toBeNull()
         expect(await page.$eval(`${EDITOR} #srr-feed-title`, (e) => (e as HTMLInputElement).value)).toBe("Alpha")
         expect(await page.$(`${EDITOR} .card-head .srr-feed-status`)).not.toBeNull()
         expect(await page.$$eval(`${EDITOR} > .row > button`, (bs) => bs.map((b) => b.textContent))).toEqual([
            "Delete",
            "Preview",
            "Fetch now",
            "Cancel",
            "Save",
         ])

         await page.$eval(`${EDITOR} #srr-feed-title`, (e) => ((e as HTMLInputElement).value = ""))
         await page.type(`${EDITOR} #srr-feed-title`, "Alpha Prime")
         const at = mark(d)
         await clickButton(page, EDITOR, "Save")
         await waitListShown(page)
         expect(await focused(page, `${HOST} a.srr-manage-row[data-value="0"]`)).toBe(true)
         await waitRowTitle(page, 0, "Alpha Prime")
         expect(since(d, at, /^PUT \/api\/feeds\/0$/)).toHaveLength(1)
         expect((await api(d).state()).feeds["0"].title).toBe("Alpha Prime")
         await page.waitForFunction(
            (s) => document.querySelector(`${s} .srr-mdlg-notice`)?.textContent === "Updated Alpha Prime",
            { timeout: 20_000 },
            PAGE,
         )

         // Settings closes (Escape from the list), and the lane sheet has it.
         await page.keyboard.press("Escape")
         await page.waitForFunction((s) => document.querySelector(s) === null, { timeout: 20_000 }, PAGE)
         await openLaneSheet(page)
         expect(await page.$eval('.srr-picker-filter a[data-value="0"] .srr-row-title', (e) => e.textContent)).toBe(
            "Alpha Prime",
         )
      } finally {
         await close()
      }
   })

   it("add a feed", async () => {
      const [page, close] = await open()
      try {
         await openSettings(page, "feeds")
         await clickButton(page, `${HOST} .srr-feeds-head`, "Add feed…")
         await waitEditor(page, "Add feed")
         expect(await focused(page, `${EDITOR} #srr-feed-url`)).toBe(true)
         await page.type(`${EDITOR} #srr-feed-url`, `${feeds.url}/b.xml`)
         const at = mark(d)
         await page.keyboard.press("Enter")
         await waitLogged(d, at, /^POST \/api\/resolve$/)
         await page.waitForFunction(
            (sel) => document.querySelector<HTMLInputElement>(`${sel} #srr-feed-title`)?.value === "Beta",
            { timeout: 20_000 },
            EDITOR,
         )
         await clickButton(page, EDITOR, "Add feed")
         await waitListShown(page)
         const added = Object.entries((await api(d).state()).feeds).find(([, f]) => f.title === "Beta")
         expect(added).toBeDefined()
         const id = Number(added![0])
         expect(since(d, at, /^POST \/api\/feeds$/)).toHaveLength(1)
         // The refresh lists it, and the focus moves to its row.
         await waitRowTitle(page, id, "Beta")
         await page.waitForFunction(
            (sel) => document.activeElement?.matches(sel) ?? false,
            { timeout: 20_000 },
            `${HOST} a.srr-manage-row[data-value="${id}"]`,
         )
      } finally {
         await close()
      }
   })

   it("delete a feed after the confirm", async () => {
      const [page, close] = await open()
      try {
         await openSettings(page, "feeds")
         await page.click(`${HOST} a.srr-manage-row[data-value="1"]`)
         await waitEditor(page, "Edit feed #1")
         const before = mark(d)
         // Cancel in the confirm keeps the feed and the editor.
         await clickButton(page, EDITOR, "Delete")
         await page.waitForSelector("dialog.srr-mdlg.confirm-dialog[open]")
         expect(await page.$eval("dialog.confirm-dialog .confirm-msg", (e) => e.textContent)).toContain('"Delta"')
         await clickButton(page, "dialog.confirm-dialog", "Cancel")
         await page.waitForFunction(() => document.querySelector("dialog.confirm-dialog") === null, {
            timeout: 20_000,
         })
         expect(await page.$(EDITOR)).not.toBeNull()
         expect(since(d, before, /^DELETE /)).toEqual([])
         // The confirm's Delete removes it: back on the list, the row goes.
         await clickButton(page, EDITOR, "Delete")
         await page.waitForSelector("dialog.srr-mdlg.confirm-dialog[open]")
         await clickButton(page, "dialog.confirm-dialog", "Delete")
         await waitListShown(page)
         await waitRowTitle(page, 1, null)
         expect(since(d, before, /^DELETE \/api\/feeds\/1$/)).toHaveLength(1)
         expect((await api(d).state()).feeds["1"]).toBeUndefined()
      } finally {
         await close()
      }
   })

   it("a tag caption opens its rollup", async () => {
      const [page, close] = await open()
      try {
         await openSettings(page, "feeds")
         await page.click(`${HOST} a.srr-manage-caption[data-value="world"]`)
         await page.waitForSelector(`${HOST} .srr-feeds-tag`)
         expect(await page.$eval(`${HOST} .srr-feeds-tag h3`, (e) => e.textContent)).toBe("world")
         const grid = await page.$$eval(`${HOST} .srr-info-grid dt`, (dts) =>
            Object.fromEntries(dts.map((dt) => [dt.textContent, dt.nextElementSibling?.textContent])),
         )
         const world = Object.values((await api(d).state()).feeds).filter((f) => f.tag === "world")
         expect(grid["Feeds"]).toBe(String(world.length))
         expect(grid["Articles"]).toBe(String(world.reduce((n, f) => n + f.total, 0)))
         expect(await page.$(`${HOST} .srr-feeds-list`)).toBeNull()
         // Its way back lands on the caption it came from.
         await clickButton(page, `${HOST} .srr-feeds-tag`, "Back to feeds")
         await waitListShown(page)
         expect(await focused(page, `${HOST} a.srr-manage-caption[data-value="world"]`)).toBe(true)
      } finally {
         await close()
      }
   })

   // The editor at the page's size (D208): from 42rem of editor
   // width a field's name stands in a column beside its control, on the
   // control's first line; the footer stays at the window's bottom while the
   // fields scroll under it; and a field scrolled into view from below stops
   // above the footer, never under it (the scroller's scroll-padding).
   it("the editor's fields sit beside their names, and its footer stays in view without hiding a field scrolled to", async () => {
      const [page, close] = await open()
      try {
         await openSettings(page, "feeds")
         await page.click(`${HOST} a.srr-manage-row[data-value="0"]`)
         await waitEditor(page, "Edit feed #0")
         await page.click(`${EDITOR} details.adv > summary`)
         const row = await page.$eval(EDITOR, (ed) => {
            const label = ed.querySelector("label[for=srr-feed-title]")!.getBoundingClientRect()
            const box = ed.querySelector("#srr-feed-title")!.getBoundingClientRect()
            return { beside: label.right < box.left, level: label.top > box.top && label.bottom < box.bottom }
         })
         expect(row).toEqual({ beside: true, level: true })
         // Scrolled to the top, the footer is already on screen, Save hit-testable.
         const save = () =>
            page.$eval(EDITOR, (ed) => {
               const btn = [...ed.querySelectorAll<HTMLButtonElement>(":scope > .row > button")].find(
                  (b) => b.textContent === "Save",
               )!
               const r = btn.getBoundingClientRect()
               return {
                  inView: r.top >= 0 && r.bottom <= window.innerHeight,
                  hit: document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2) === btn,
               }
            })
         expect(await save()).toEqual({ inView: true, hit: true })
         // A field in the middle of the fold, scrolled into view from below to
         // the nearest edge (how Safari and Firefox bring a focused field into
         // view, and how a click's scroll lands: Chrome's focus() centres
         // instead), stops clear of the footer.
         for (const id of ["srr-feed-summarize", "srr-feed-expire"]) {
            const clear = await page.$eval(
               EDITOR,
               (ed, i) => {
                  ed.closest(".srr-settings-main")!.scrollTop = 0
                  const el = ed.querySelector(`#${i}`)!
                  el.scrollIntoView({ block: "nearest" })
                  const r = el.getBoundingClientRect()
                  const foot = ed.querySelector(":scope > .row")!.getBoundingClientRect()
                  return {
                     above: r.bottom <= foot.top,
                     hit: document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2) === el,
                  }
               },
               id,
            )
            expect(clear, id).toEqual({ above: true, hit: true })
         }
         expect(await save()).toEqual({ inView: true, hit: true })
      } finally {
         await close()
      }
   })
})

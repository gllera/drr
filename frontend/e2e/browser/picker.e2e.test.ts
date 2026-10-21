// The lane sheet (the filter picker as a bottom sheet, D97) and the mark menu,
// driven through the real UI (ported from srr's picker.e2e at drr-fork-point;
// plan 5k; design §8.3, plan 5i's 5i-c and 5i-d). Open the sheet from the lane
// capsule at half height and close it each way (a pick, the dimmed scrim,
// Escape — focus back on the capsule), with ★ keeping it open; pick a feed row
// / a tag header / the strip's All and watch the list re-filter; enter the
// picker's Manage face from the settings menu, at full height, and open the
// feed card (the editor with its Health and Content sections, D82), the tag
// card and the store card from its rows; open the settings menu from ···;
// badge every row from the state —
// a watch rule's badge is its UNREAD hits (spec §5.2); and drive mark all
// read + its undo from the next pill's context menu (srr's "Mark unread from
// here" is gone, spec §5.2).
import type { Browser, Page } from "puppeteer"
import { afterAll, beforeAll, beforeEach, describe, expect, it } from "vitest"

import { startDrr, type DrrServe } from "../drr-serve"
import { nItems, rssFeed } from "../fixtures"
import { feedServer, type FeedServer } from "../harness"
import { $rowTitles, clickRow, launchBrowser, waitList, waitReader } from "./helpers"
import {
   api,
   clickMenuItem,
   clickSnackbarAction,
   drain,
   fetchInTurn,
   mark,
   openLaneSheet,
   openPage,
   since,
   sleep,
   waitPill,
   waitSheet,
   waitSheetClosed,
   waitSnackbar,
} from "./kit"

// Feeds seeded in turn (fetchInTurn, D75) → ids 0,1 = news (feed 0, tag "world") · 2,3 = sport (feed 1).
const news = nItems(2, "news", 0)
const sport = nItems(2, "sport", 10)

// Open the sheet from the lane capsule and pick a row by its data-value (feed
// id / tag), or "" for All — the strip's title button (D83), not a row.
const pickFilter = async (p: Page, value: string) => {
   await openLaneSheet(p)
   const sel = value === "" ? ".srr-picker .srr-picker-all" : `.srr-picker [data-value="${value}"]`
   await p.waitForSelector(sel)
   await p.click(sel)
}

// The Manage face has one way in (D82): the settings menu's "Manage feeds…"
// row, off ···. It opens at full height (spec §3.5); this resolves once its
// rows are up and the sheet has stopped rising.
const openManage = async (p: Page) => {
   await p.click(".srr-settings")
   await p.waitForSelector(".srr-ctxmenu")
   expect(await clickMenuItem(p, "Manage feeds…")).toBe(true)
   await p.waitForSelector(".srr-picker.srr-picker-managemode a.srr-manage-row")
   await waitSheet(p, "full")
}

// The focused element's class, or null when nothing is focused.
const $focused = (p: Page) => p.evaluate(() => (document.activeElement as HTMLElement | null)?.className ?? null)

// The feed card is the editor, a native <dialog> (D82).
const FEED_CARD = "dialog.srr-mdlg.feed-editor[open]"
const waitFeedCard = (p: Page, title: string) =>
   p.waitForFunction(
      (sel, t) => document.querySelector(sel)?.querySelector("h3")?.textContent === t,
      { timeout: 20_000 },
      FEED_CARD,
      title,
   )
const waitFeedCardGone = (p: Page) =>
   p.waitForFunction(() => !document.querySelector("dialog.srr-mdlg.feed-editor"), { timeout: 20_000 })
// The card's readouts in document order (D85), in edit mode: the status block
// in the head beside the title, the content line, then the notes block.
const cardReadouts = (p: Page) =>
   p.$$eval(
      `${FEED_CARD} > .card-head > h3 + div.srr-feed-status, ${FEED_CARD} > p.srr-info-content, ${FEED_CARD} > div.srr-status-notes`,
      (els) =>
         els.map((e) =>
            e.matches(".srr-feed-status") ? "status" : e.matches(".srr-info-content") ? "content" : "notes",
         ),
   )

const waitRowTitles = (p: Page, want: string[]) =>
   p.waitForFunction(
      (w) =>
         JSON.stringify(
            [...document.querySelectorAll(".srr-list a.srr-row .srr-row-title")].map((e) => e.textContent),
         ) === JSON.stringify(w),
      {},
      want,
   )

// A picker row's unread badge ("×N"), or null when it shows none.
const badge = (p: Page, sel: string) =>
   p.evaluate((s) => document.querySelector(s)?.querySelector(".srr-unread")?.textContent ?? null, sel)

describe("browser: filter picker & mark menu", () => {
   let d: DrrServe
   let feeds: FeedServer
   let browser: Browser

   beforeAll(async () => {
      d = await startDrr()
      feeds = await feedServer({
         "/news.xml": rssFeed("News", news),
         "/sport.xml": rssFeed("Sport", sport),
      })
      await d.drr("feed", "add", "-t", "News", "-g", "world", "-u", `${feeds.url}/news.xml`)
      await d.drr("feed", "add", "-t", "Sport", "-u", `${feeds.url}/sport.xml`)
      // A rule set before the fetch (rules are never backfilled): it hits the
      // two titles ending in 1, ids 1 and 3. (A match spec is space-separated
      // key=value conditions, so its regexes hold no space.)
      await d.drr("watch", "set", "ones", "title=/1$/")
      await fetchInTurn(d, 2)
      expect((await api(d).state()).watch.ones).toMatchObject({ total: 2, unread: 2 })
      browser = await launchBrowser()
   })

   beforeEach(() => api(d).reset())

   afterAll(async () => {
      await browser?.close()
      await d?.stop()
      await feeds?.close()
   })

   const open = () => openPage(browser, d.baseUrl, { wait: waitList })

   it("picks a feed from the picker, then returns via the title's All", async () => {
      const [page, close] = await open()
      try {
         expect((await $rowTitles(page)).length).toBe(4)

         await pickFilter(page, "1") // Sport's feed id
         expect(await page.$eval(".srr-picker", (e) => (e as HTMLElement).hidden)).toBe(true)
         await waitRowTitles(page, ["sport title 1", "sport title 0"])
         expect(await page.$eval(".srr-lane-label", (e) => e.textContent)).toBe("Sport")

         await pickFilter(page, "") // the title's All
         await waitRowTitles(page, ["sport title 1", "sport title 0", "news title 1", "news title 0"])
      } finally {
         await close()
      }
   })

   it("picks a tag header and filters to its member feeds", async () => {
      const [page, close] = await open()
      try {
         await pickFilter(page, "world")
         await waitRowTitles(page, ["news title 1", "news title 0"])
         expect(await page.$eval(".srr-lane-label", (e) => e.textContent)).toBe("world")
      } finally {
         await close()
      }
   })

   // The lane sheet (D97, spec §3.5): a tap on the lane capsule's name raises it
   // from the bottom at HALF height over the dimmed page, the list first and its
   // controls strip (the title, ★, Show read, then the search) on its bottom
   // edge, under the thumb. Escape closes it without picking, and the focus
   // goes back to the capsule that opened it.
   it("the lane capsule raises the sheet at half height; Escape closes it, focus back on the capsule", async () => {
      const [page, close] = await open()
      try {
         await openLaneSheet(page)
         const g = await page.evaluate(() => {
            const r = (s: string) => document.querySelector(s)!.getBoundingClientRect()
            const root = r(".srr-picker")
            const sheet = r(".srr-picker-sheet")
            return {
               vh: innerHeight,
               vw: innerWidth,
               root: { top: root.top, bottom: root.bottom, left: root.left, right: root.right },
               sheet: { top: sheet.top, bottom: sheet.bottom, height: sheet.height },
               scrollBottom: r(".srr-picker-scroll").bottom,
               stripTop: r(".srr-picker-head").top,
               searchBottom: r(".srr-picker-search").bottom,
               scrim: getComputedStyle(document.querySelector(".srr-picker")!).backgroundColor,
            }
         })
         // The scrim is the whole viewport, and it dims (a non-transparent fill).
         expect(g.root).toEqual({ top: 0, bottom: g.vh, left: 0, right: g.vw })
         expect(g.scrim).not.toBe("rgba(0, 0, 0, 0)")
         // The panel sits on the bottom edge at roughly half the viewport.
         expect(Math.abs(g.sheet.bottom - g.vh), `sheet bottom (${JSON.stringify(g)})`).toBeLessThanOrEqual(1)
         expect(g.sheet.height / g.vh, "half detent").toBeGreaterThan(0.4)
         expect(g.sheet.height / g.vh, "half detent").toBeLessThan(0.7)
         // The list above, the strip below it, the search the strip's last row.
         expect(g.stripTop).toBeGreaterThanOrEqual(g.scrollBottom - 0.5)
         expect(g.searchBottom).toBeLessThanOrEqual(g.sheet.bottom + 0.5)
         // The focus is inside the sheet. Headless Chrome reports `pointer: none`
         // without touch emulation, and Puppeteer cannot emulate `pointer`, so
         // this is the not-fine branch: the list's scroller, never a row. A
         // fine pointer's search focus is picker.test.ts's to pin.
         expect(await $focused(page)).toBe("srr-picker-scroll")

         await page.keyboard.press("Escape")
         await waitSheetClosed(page)
         expect(await $focused(page)).toBe("srr-lane-name")
         expect((await $rowTitles(page)).length).toBe(4) // nothing picked
      } finally {
         await close()
      }
   })

   // A phone on its side (~390px tall): half of that would leave about one row
   // between the grip and the strip, so the half detent is the full one. The
   // grip still moves the sheet between its two detents, which are one height
   // here, so a drag down closes it from either: never a drag that settles
   // where it started.
   it("on a short viewport the half detent is full height, and a drag down from full closes", async () => {
      const [page, close] = await openPage(browser, d.baseUrl, {
         viewport: { width: 844, height: 390 },
         wait: waitList,
      })
      const sheetTop = () => page.$eval(".srr-picker-sheet", (e) => e.getBoundingClientRect().top)
      const dragGrip = async (dy: number) => {
         const g = await page.$eval(".srr-picker-grip", (e) => {
            const r = e.getBoundingClientRect()
            return { x: r.left + 40, y: r.top + r.height / 2 }
         })
         await page.mouse.move(g.x, g.y)
         await page.mouse.down()
         await page.mouse.move(g.x, g.y + dy, { steps: 8 })
         await page.mouse.up()
      }
      try {
         await openLaneSheet(page)
         expect(await sheetTop(), "half is the full detent's 12px top margin").toBeLessThanOrEqual(12.5)
         await dragGrip(-150)
         await waitSheet(page, "full")
         expect(await sheetTop(), "full: the same height").toBeLessThanOrEqual(12.5)
         await dragGrip(150)
         await waitSheetClosed(page)
      } finally {
         await close()
      }
   })

   // ★ is a modifier with the sheet staying open (D83, as Show read); a tap on
   // the dimmed area around the sheet closes it, and that tap is the scrim's
   // alone: the list row painted under it is never opened. A real TOUCH tap,
   // on a touch page, right over a row's centre: the risk is the synthetic
   // click a tap ends with, which would land on the row if the scrim let go
   // before it. Then the same tap with the sheet shut opens that row — the
   // point really is a live row, so the first tap's silence means something.
   it("★ keeps the sheet open; a touch tap on the scrim closes it and never reaches the row under it", async () => {
      await api(d).save(0, true) // ★ shows only while something is saved
      const [page, close] = await openPage(browser, d.baseUrl, {
         viewport: { width: 500, height: 900, hasTouch: true },
         wait: waitList,
      })
      try {
         await openLaneSheet(page)
         await page.tap(".srr-picker .srr-picker-saved")
         await page.waitForFunction(
            () => document.querySelector(".srr-picker-saved")?.getAttribute("aria-pressed") === "true",
            { timeout: 20_000 },
         )
         expect(await page.evaluate(() => location.hash)).toBe("#!~saved")
         await waitSheet(page, "half") // still up, at the same height
         await waitRowTitles(page, ["news title 0"]) // the saved lane, beneath the sheet

         // The row's centre, in the top half the sheet leaves dimmed: the scrim's.
         const at = await page.evaluate(() => {
            const r = document.querySelector(".srr-list a.srr-row")!.getBoundingClientRect()
            return {
               x: r.left + r.width / 2,
               y: r.top + r.height / 2,
               sheetTop: document.querySelector(".srr-picker-sheet")!.getBoundingClientRect().top,
            }
         })
         expect(at.y, "the row's centre above the sheet").toBeLessThan(at.sheetTop)
         expect(
            await page.evaluate((p) => document.elementFromPoint(p.x, p.y)?.matches("section.srr-picker"), at),
            "the point is the scrim's",
         ).toBe(true)
         await page.touchscreen.tap(at.x, at.y)
         await waitSheetClosed(page)
         expect(await $focused(page)).toBe("srr-lane-name")
         await sleep(500) // a click that leaked through would be opening the row by now
         expect(await page.evaluate(() => document.body.classList.contains("srr-view-list"))).toBe(true)
         expect(await page.$eval(".srr-reader", (e) => (e as HTMLElement).hidden)).toBe(true)
         expect(await page.evaluate(() => location.hash)).toBe("#!~saved")

         // Positive control: the same tap, the sheet shut, opens the row.
         await page.touchscreen.tap(at.x, at.y)
         await waitReader(page)
         expect(await page.$eval(".srr-title", (e) => e.textContent)).toBe("news title 0")
      } finally {
         await close()
      }
   })

   // D82: the Manage face is the picker with the row tap re-meant — a feed row
   // opens the one feed card (the editor, with the status block, Content line and notes)
   // instead of picking the filter. Escape closes the card alone; the picker
   // stays on the Manage face beneath it, and a second Escape closes that.
   it("the Manage face routes a row tap to the feed card instead of filtering", async () => {
      const [page, close] = await open()
      try {
         await openManage(page)
         // FULL height (spec §3.5): the window less a small top margin.
         const top = await page.$eval(".srr-picker-sheet", (e) => e.getBoundingClientRect().top)
         expect(top, "full detent's top margin").toBeGreaterThanOrEqual(0)
         expect(top, "full detent's top margin").toBeLessThanOrEqual(24)
         expect(await page.$eval(".srr-picker-title-manage", (e) => e.textContent)).toBe("Manage feeds")
         expect(await page.$eval(".srr-picker-add", (e) => (e as HTMLElement).hidden)).toBe(false)
         expect(await page.$eval(".srr-picker-showread", (e) => (e as HTMLElement).hidden)).toBe(true)
         expect(await page.$(".srr-picker-info")).toBeNull()
         expect(await page.$(".srr-picker-manage")).toBeNull()

         await page.click('.srr-picker a.srr-manage-row[data-value="1"]')
         await waitFeedCard(page, "Edit feed #1")
         expect(await page.$eval(`${FEED_CARD} #f_title`, (e) => (e as HTMLInputElement).value)).toBe("Sport")
         expect(await cardReadouts(page)).toEqual(["status", "content", "notes"])
         // "Fetch now" is a footer button, right after Preview.
         expect(await page.$eval(`${FEED_CARD} .row .srr-info-fetch`, (e) => e.textContent)).toBe("Fetch now")
         expect(await page.$$eval(`${FEED_CARD} > .row > button`, (bs) => bs.map((b) => b.textContent))).toEqual([
            "Delete",
            "Preview",
            "Fetch now",
            "Cancel",
            "Save",
         ])
         expect(await page.$(`${FEED_CARD} .srr-info-edit`)).toBeNull()
         // A Manage-face tap must NOT have picked the filter.
         expect((await $rowTitles(page)).length).toBe(4)

         await page.keyboard.press("Escape")
         await waitFeedCardGone(page)
         expect(await page.$eval(".srr-picker", (e) => (e as HTMLElement).hidden)).toBe(false)
         expect(await page.$eval(".srr-picker", (e) => e.classList.contains("srr-picker-managemode"))).toBe(true)
         await page.keyboard.press("Escape")
         await waitSheetClosed(page)
         // The face's opener was ··· (its menu hands the focus back before the
         // row's action runs), so that is where the focus goes home to.
         expect(await $focused(page)).toBe("srr-settings")
      } finally {
         await close()
      }
   })

   // The Manage face's two other cards (D82) are native modal <dialog>s above
   // the sheet, like the feed card (D127): a tag caption opens the tag's
   // rollup card, the strip's title the store card with Fetch all and
   // Maintenance…. Neither picks, and closing one leaves the sheet open.
   it("a tag caption opens the tag card and the strip's title the store card, above the sheet, with no filter picked", async () => {
      // The open card is modal and is what a press at its middle hits — the
      // top layer, not the sheet beneath it.
      const $onTop = (p: Page) =>
         p.$eval("dialog.srr-info-dialog[open]", (d) => {
            const r = d.querySelector(".srr-info-card")!.getBoundingClientRect()
            const hit = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2)
            return d.matches(":modal") && !!hit && d.contains(hit)
         })
      const [page, close] = await open()
      try {
         await openManage(page)
         await page.click('.srr-picker a.srr-manage-caption[data-value="world"]')
         await page.waitForSelector("dialog.srr-info-dialog[open]")
         expect(await page.$eval(".srr-info-title", (e) => e.textContent)).toBe("world")
         expect(await page.$eval(".srr-info-body", (e) => e.textContent)).toContain("Articles")
         expect(await $onTop(page)).toBe(true)
         expect((await $rowTitles(page)).length).toBe(4)
         await page.click(".srr-info-close")
         await page.waitForFunction(() => !document.querySelector("dialog.srr-info-dialog"))

         expect(await page.$(".srr-picker a.srr-manage-all")).toBeNull()
         await page.click(".srr-picker .srr-picker-title-manage") // the title is the store card's button
         await page.waitForSelector("dialog.srr-info-dialog[open]")
         expect(await page.$eval(".srr-info-title", (e) => e.textContent)).toBe("All feeds")
         expect(await page.$("dialog.srr-info-dialog .srr-info-actions .srr-info-fetchall")).not.toBeNull()
         expect(await page.$("dialog.srr-info-dialog .srr-info-maint")).not.toBeNull()
         expect(await $onTop(page)).toBe(true)
         expect((await $rowTitles(page)).length).toBe(4)
         // Escape closes the card alone: the sheet beneath stays up.
         await page.keyboard.press("Escape")
         await page.waitForFunction(() => !document.querySelector("dialog.srr-info-dialog"))
         expect(await page.$eval(".srr-picker", (e) => (e as HTMLElement).hidden)).toBe(false)
      } finally {
         await close()
      }
   })

   it("opens the settings menu from ··· with the status footer", async () => {
      const [page, close] = await open()
      try {
         await page.click(".srr-settings")
         await page.waitForSelector(".srr-ctxmenu")
         // The menu must OUTLIVE the boot, not just appear: any scroll under an
         // open menu dismisses it, and waitList hands over a LANDED list.
         await sleep(500)
         expect(await page.$(".srr-ctxmenu"), "the boot's landing scroll dismissed the menu").not.toBeNull()
         const labels = await page.$$eval(".srr-ctxmenu-item", (els) => els.map((e) => e.textContent))
         expect(labels).toContain("Search articles…")
         expect(labels).toContain("Manage feeds…")
         expect(labels).not.toContain("Sync…")
         expect(labels).not.toContain("Stores…")
         // The status footer carries the build's version label (5i-b: "drr …").
         expect(await page.$eval(".srr-status-version", (e) => e.textContent)).toMatch(/^drr /)
         await page.keyboard.press("Escape")
         await page.waitForFunction(() => !document.querySelector(".srr-ctxmenu"))
      } finally {
         await close()
      }
   })

   // Every badge is read from the resident state (design §5.1, 5i-c): feeds
   // from their unread counts, the tag header from its feeds, the title from all
   // of them, and a watch rule from its UNREAD hits — not srr's total hits. A
   // mark moves them through the mark response.
   it("badges every row from the state, a watch rule with its unread hits, and follows a mark", async () => {
      const [page, close] = await open()
      try {
         await openLaneSheet(page)
         expect(await page.$eval(".srr-picker-all-count", (e) => e.textContent)).toBe("×4")
         expect(await badge(page, '.srr-picker-filter a[data-value="0"]')).toBe("×2")
         expect(await badge(page, '.srr-picker-filter a[data-value="1"]')).toBe("×2")
         expect(await badge(page, ".srr-watch-group [data-value='w:ones']")).toBe("×2")
         await page.keyboard.press("Escape")

         // Read one of the rule's hits (id 3, sport title 1) by opening it.
         await clickRow(page, "sport title 1")
         await waitReader(page)
         await drain(page)
         await openLaneSheet(page)
         await page.waitForFunction(
            () =>
               document.querySelector(".srr-watch-group [data-value='w:ones']")?.querySelector(".srr-unread")
                  ?.textContent === "×1",
            { timeout: 20_000 },
         )
         expect(await page.$eval(".srr-picker-all-count", (e) => e.textContent)).toBe("×3")
         expect(await badge(page, '.srr-picker-filter a[data-value="1"]')).toBe("×1")
      } finally {
         await close()
      }
   })

   it("marks all read and undoes it via the next pill's context menu", async () => {
      const [page, close] = await open()
      try {
         // Open the OLDEST article: a reading landing (it marks itself), with
         // the three unread articles above it counted by the next pill.
         await clickRow(page, "news title 0")
         await waitReader(page)
         await waitPill(page, "3")

         // Right-click the next pill → the mark menu (its only anchor).
         await page.click(".srr-next", { button: "right" })
         await page.waitForSelector(".srr-ctxmenu")
         expect(await page.$$eval(".srr-ctxmenu-item", (els) => els.map((e) => e.textContent))).toEqual([
            "Mark all read",
            "Mark unread",
         ])
         await clickMenuItem(page, "Mark all read")
         await waitSnackbar(page, "Marked as read")
         await waitPill(page, "0")

         // Undo restores what the lane had before the mark.
         await clickSnackbarAction(page)
         await waitPill(page, "3")
         await drain(page)
         const read = [...(await api(d).flags())].filter(([, r]) => r).map(([id]) => id)
         expect(read).toEqual([0]) // the opened article stays read; the rest are unread again
      } finally {
         await close()
      }
   })

   // The saved face (D84): while the lane is a saved lane the Filter face lists
   // only the feeds with a saved article, badged with saved counts (a tag's the
   // sum, every group open), no WATCH group and no "Show read"; the title's
   // count is the saved total and the title wears the tint on the plain queue.
   // A row tap opens that feed's saved set with ★ still pressed and the row
   // tinted; the title tap returns to the plain queue.
   it("the saved face lists the feeds with saves, and a row tap scopes the saved set", async () => {
      await api(d).save(0, true) // news title 0 (feed 0, tag world)
      await api(d).save(2, true) // sport title 0 (feed 1)
      await api(d).save(3, true) // sport title 1 (feed 1)
      const [page, close] = await open()
      try {
         await openLaneSheet(page)
         expect(await page.$eval(".srr-picker-showread", (e) => (e as HTMLElement).hidden)).toBe(false)
         expect(await page.$(".srr-picker .srr-watch-group")).not.toBeNull()
         await page.click(".srr-picker .srr-picker-saved")
         await page.waitForFunction(
            () => document.querySelector(".srr-picker-saved")?.getAttribute("aria-pressed") === "true",
            { timeout: 20_000 },
         )
         expect(await page.evaluate(() => location.hash)).toBe("#!~saved")
         expect(await page.$eval(".srr-picker", (e) => (e as HTMLElement).hidden)).toBe(false)
         expect(await page.$eval(".srr-lane-label", (e) => e.textContent)).toBe("★ Saved")
         // The header: the saved total on the title, tinted (no scope), Show read gone.
         expect(await page.$eval(".srr-picker-all-count", (e) => e.textContent)).toBe("×3")
         expect(await page.$eval(".srr-picker-all", (e) => e.classList.contains("srr-active"))).toBe(true)
         expect(await page.$eval(".srr-picker-showread", (e) => (e as HTMLElement).hidden)).toBe(true)
         // The rows: the world tag (News's) and both feeds, saved counts, no WATCH.
         expect(
            await page.$$eval(".srr-picker-filter [data-value]", (els) =>
               els.map((e) => [(e as HTMLElement).dataset.value, e.querySelector(".srr-unread")?.textContent ?? null]),
            ),
         ).toEqual([
            ["world", "×1"],
            ["0", "×1"],
            ["1", "×2"],
         ])
         expect(await page.$(".srr-picker .srr-watch-group")).toBeNull()
         expect(await page.$(".srr-picker .srr-tag-group.srr-tag-collapsed")).toBeNull()
         expect(await page.$$eval(".srr-picker-filter .srr-active", (els) => els.length)).toBe(0)

         // A row tap: Sport's saved set, the panel closed, ★ still pressed.
         await page.click('.srr-picker a.srr-feed-row[data-value="1"]')
         await page.waitForFunction(() => (document.querySelector(".srr-picker") as HTMLElement).hidden)
         expect(await page.evaluate(() => location.hash)).toBe("#!~saved+1")
         await waitRowTitles(page, ["sport title 1", "sport title 0"])
         expect(await page.$eval(".srr-lane-label", (e) => e.textContent)).toBe("★ Sport")
         await openLaneSheet(page)
         expect(await page.$eval(".srr-picker-saved", (e) => e.getAttribute("aria-pressed"))).toBe("true")
         expect(await page.$eval(".srr-picker-all", (e) => e.classList.contains("srr-active"))).toBe(false)
         expect(
            await page.$$eval(".srr-picker-filter .srr-active", (els) =>
               els.map((e) => (e as HTMLElement).dataset.value),
            ),
         ).toEqual(["1"])
         expect(await page.$eval(".srr-picker-showread", (e) => (e as HTMLElement).hidden)).toBe(true)

         // The title tap: the plain queue again.
         await page.click(".srr-picker .srr-picker-all")
         await page.waitForFunction(() => (document.querySelector(".srr-picker") as HTMLElement).hidden)
         expect(await page.evaluate(() => location.hash)).toBe("#!~saved")
         await waitRowTitles(page, ["sport title 1", "sport title 0", "news title 0"])
         expect(await page.$eval(".srr-lane-label", (e) => e.textContent)).toBe("★ Saved")
         await openLaneSheet(page)
         expect(await page.$eval(".srr-picker-saved", (e) => e.getAttribute("aria-pressed"))).toBe("true")
         expect(await page.$eval(".srr-picker-all", (e) => e.classList.contains("srr-active"))).toBe(true)
         expect(await page.$$eval(".srr-picker-filter .srr-active", (els) => els.length)).toBe(0)
      } finally {
         await close()
      }
   })

   // Spec §3.2: the feed card's "Fetch now" (a footer button) POSTs
   // /api/fetch?id= and follows the stream into the card's status block and
   // notes; `done` asks for a refresh, and
   // the Filter face's badges repaint from the new state. The fixture grows
   // BEFORE the click, so this fetch is the first to see the item. On Sport
   // (feed 1): "sport title 2" misses the `ones` rule. Last in the file on
   // purpose: the article it adds stays in the store, and every case above
   // counts four.
   it("Fetch now on the feed card streams and the counts follow", async () => {
      expect((await api(d).state()).feeds["1"]).toMatchObject({ total: 2, unread: 2 })
      const [page, close] = await open()
      try {
         await openManage(page)
         await page.click('.srr-picker a.srr-manage-row[data-value="1"]')
         await waitFeedCard(page, "Edit feed #1")
         expect(await page.$eval(`${FEED_CARD} .row .srr-info-fetch`, (e) => e.textContent)).toBe("Fetch now")
         expect(await page.$(`${FEED_CARD} .srr-info-new`)).toBeNull()

         feeds.set("/sport.xml", rssFeed("Sport", nItems(3, "sport", 10)))
         const at = mark(d)
         await page.click(`${FEED_CARD} .srr-info-fetch`)
         await page.waitForFunction(
            (sel) => document.querySelector(`${sel} .srr-info-new`)?.textContent === "1 new article",
            { timeout: 60_000 },
            FEED_CARD,
         )
         // The stream ended: the button is usable again.
         await page.waitForFunction(
            (sel) => {
               const b = document.querySelector(`${sel} .srr-info-fetch`) as HTMLButtonElement | null
               return !!b && b.textContent === "Fetch now" && !b.disabled
            },
            {},
            FEED_CARD,
         )
         expect(since(d, at, /^POST \/api\/fetch\?id=1(&|$)/).length).toBe(1)
         expect((await api(d).state()).feeds["1"]).toMatchObject({ total: 3, unread: 3 })

         // Cancel closes the card; the picker beneath stays, on the Manage face.
         await page.evaluate((sel) => {
            const btn = [...document.querySelectorAll<HTMLButtonElement>(`${sel} button`)].find(
               (b) => b.textContent === "Cancel",
            )
            if (!btn) throw new Error("feed card has no Cancel button")
            btn.click()
         }, FEED_CARD)
         await waitFeedCardGone(page)
         expect(await page.$eval(".srr-picker", (e) => (e as HTMLElement).hidden)).toBe(false)

         // The refresh the card asked for reaches the Filter face: close the
         // Manage face and open the sheet from the lane capsule.
         await page.keyboard.press("Escape")
         await page.waitForFunction(() => (document.querySelector(".srr-picker") as HTMLElement | null)?.hidden)
         await openLaneSheet(page)
         expect(await page.$eval(".srr-picker-all", (e) => e.firstChild!.textContent)).toBe("Feeds")
         await page.waitForFunction(
            () =>
               document.querySelector('.srr-picker-filter a[data-value="1"]')?.querySelector(".srr-unread")
                  ?.textContent === "×3",
            { timeout: 20_000 },
         )
         expect(await page.$eval(".srr-picker-all-count", (e) => e.textContent)).toBe("×5")
         expect(await badge(page, '.srr-picker-filter a[data-value="0"]')).toBe("×2")
      } finally {
         await close()
      }
   })
})

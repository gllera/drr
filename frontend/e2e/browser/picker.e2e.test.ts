// The filter picker overlay and the mark menu, driven through the real UI
// (ported from srr's picker.e2e at drr-fork-point; plan 5k; design §8.3,
// plan 5i's 5i-c and 5i-d). Pick a feed row / a tag header / the title's All
// and watch the list re-filter; enter the picker's Manage face from the
// settings menu and open the feed card (the editor with its Health and
// Content sections, D82), the tag card and the store card from its rows; open
// the settings menu from the readout; badge every row from the state —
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
   openPage,
   since,
   sleep,
   waitPill,
   waitSnackbar,
} from "./kit"

// Feeds seeded in turn (fetchInTurn, D75) → ids 0,1 = news (feed 0, tag "world") · 2,3 = sport (feed 1).
const news = nItems(2, "news", 0)
const sport = nItems(2, "sport", 10)

const waitPicker = (p: Page) =>
   p.waitForFunction(() => {
      const el = document.querySelector(".srr-picker") as HTMLElement | null
      return !!el && !el.hidden
   })

// Open the picker and pick a row by its data-value (feed id / tag), or "" for
// All — the header's title button (D83), not a row.
const pickFilter = async (p: Page, value: string) => {
   await p.click(".srr-filter")
   await waitPicker(p)
   const sel = value === "" ? ".srr-picker .srr-picker-all" : `.srr-picker [data-value="${value}"]`
   await p.waitForSelector(sel)
   await p.click(sel)
}

// The Manage face has one way in (D82): the settings menu's "Manage feeds…"
// row, off the now-viewing readout. Resolves once its rows are up.
const openManage = async (p: Page) => {
   await p.click(".srr-feed")
   await p.waitForSelector(".srr-ctxmenu")
   expect(await clickMenuItem(p, "Manage feeds…")).toBe(true)
   await waitPicker(p)
   await p.waitForSelector(".srr-picker.srr-picker-managemode a.srr-manage-row")
}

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
         expect(await page.$eval(".srr-feed-name", (e) => e.textContent)).toBe("Sport")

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
         expect(await page.$eval(".srr-feed-name", (e) => e.textContent)).toBe("world")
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
         await page.waitForFunction(() => (document.querySelector(".srr-picker") as HTMLElement | null)?.hidden)
      } finally {
         await close()
      }
   })

   // The Manage face's two other cards stay on the reader's .srr-info-dialog
   // overlay (D82): a tag caption opens the tag's rollup card, the header's ⓘ
   // the store card with Fetch all and Maintenance…. Neither picks.
   it("a tag caption opens the tag card and the header's ⓘ the store card, with no filter picked", async () => {
      const [page, close] = await open()
      try {
         await openManage(page)
         await page.click('.srr-picker a.srr-manage-caption[data-value="world"]')
         await page.waitForSelector(".srr-info-dialog.srr-open") // shown via the srr-open class
         expect(await page.$eval(".srr-info-title", (e) => e.textContent)).toBe("world")
         expect(await page.$eval(".srr-info-body", (e) => e.textContent)).toContain("Articles")
         expect((await $rowTitles(page)).length).toBe(4)
         await page.click(".srr-info-close")
         await page.waitForFunction(() => !document.querySelector(".srr-info-dialog.srr-open"))

         expect(await page.$(".srr-picker a.srr-manage-all")).toBeNull()
         await page.click(".srr-picker .srr-picker-title-manage") // the title is the store card's button
         await page.waitForSelector(".srr-info-dialog.srr-open")
         expect(await page.$eval(".srr-info-title", (e) => e.textContent)).toBe("All feeds")
         expect(await page.$(".srr-info-dialog .srr-info-actions .srr-info-fetchall")).not.toBeNull()
         expect(await page.$(".srr-info-dialog .srr-info-maint")).not.toBeNull()
         expect((await $rowTitles(page)).length).toBe(4)
         await page.click(".srr-info-close")
         await page.waitForFunction(() => !document.querySelector(".srr-info-dialog.srr-open"))
         expect(await page.$eval(".srr-picker", (e) => (e as HTMLElement).hidden)).toBe(false)
      } finally {
         await close()
      }
   })

   it("opens the settings menu from the readout with the status footer", async () => {
      const [page, close] = await open()
      try {
         await page.click(".srr-feed")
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
         await page.click(".srr-filter")
         await waitPicker(page)
         expect(await page.$eval(".srr-picker-all-count", (e) => e.textContent)).toBe("×4")
         expect(await badge(page, '.srr-picker-filter a[data-value="0"]')).toBe("×2")
         expect(await badge(page, '.srr-picker-filter a[data-value="1"]')).toBe("×2")
         expect(await badge(page, ".srr-watch-group [data-value='w:ones']")).toBe("×2")
         await page.keyboard.press("Escape")

         // Read one of the rule's hits (id 3, sport title 1) by opening it.
         await clickRow(page, "sport title 1")
         await waitReader(page)
         await drain(page)
         await page.click(".srr-filter")
         await waitPicker(page)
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
         await page.click(".srr-filter")
         await waitPicker(page)
         expect(await page.$eval(".srr-picker-showread", (e) => (e as HTMLElement).hidden)).toBe(false)
         expect(await page.$(".srr-picker .srr-watch-group")).not.toBeNull()
         await page.click(".srr-picker .srr-picker-saved")
         await page.waitForFunction(
            () => document.querySelector(".srr-picker-saved")?.getAttribute("aria-pressed") === "true",
            { timeout: 20_000 },
         )
         expect(await page.evaluate(() => location.hash)).toBe("#!~saved")
         expect(await page.$eval(".srr-picker", (e) => (e as HTMLElement).hidden)).toBe(false)
         expect(await page.$eval(".srr-feed-name", (e) => e.textContent)).toBe("★ Saved")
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
         expect(await page.$eval(".srr-feed-name", (e) => e.textContent)).toBe("★ Sport")
         await page.click(".srr-filter")
         await waitPicker(page)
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
         expect(await page.$eval(".srr-feed-name", (e) => e.textContent)).toBe("★ Saved")
         await page.click(".srr-filter")
         await waitPicker(page)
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
         // Manage face and open the picker from the toolbar.
         await page.keyboard.press("Escape")
         await page.waitForFunction(() => (document.querySelector(".srr-picker") as HTMLElement | null)?.hidden)
         await page.click(".srr-filter")
         await waitPicker(page)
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

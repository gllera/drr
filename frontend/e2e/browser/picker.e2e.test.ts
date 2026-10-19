// The filter picker overlay and the mark menu, driven through the real UI
// (ported from srr's picker.e2e at drr-fork-point; plan 5k; design §8.3,
// plan 5i's 5i-c and 5i-d). Pick a feed row / a tag header / the [ALL] chip
// and watch the list re-filter; open a feed's stats card in Info mode; open
// the settings menu from the readout; badge every row from the state —
// a watch rule's badge is its UNREAD hits (spec §5.2), its card shows
// Matches and Coverage; and drive mark all read + its undo from the next
// pill's context menu (srr's "Mark unread from here" is gone, spec §5.2).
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
   quiet,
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

// Open the picker and pick a row by its data-value (feed id / tag / "" = [ALL]).
const pickFilter = async (p: Page, value: string) => {
   await p.click(".srr-filter")
   await waitPicker(p)
   await p.waitForSelector(`.srr-picker [data-value="${value}"]`)
   await p.click(`.srr-picker [data-value="${value}"]`)
}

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

   it("picks a feed from the picker, then returns via the [ALL] scope chip", async () => {
      const [page, close] = await open()
      try {
         expect((await $rowTitles(page)).length).toBe(4)

         await pickFilter(page, "1") // Sport's feed id
         expect(await page.$eval(".srr-picker", (e) => (e as HTMLElement).hidden)).toBe(true)
         await waitRowTitles(page, ["sport title 1", "sport title 0"])
         expect(await page.$eval(".srr-feed-name", (e) => e.textContent)).toBe("Sport")

         await pickFilter(page, "") // the [ALL] scope chip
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

   it("Info mode routes a row tap to the feed's stats card instead of filtering", async () => {
      const [page, close] = await open()
      try {
         await page.click(".srr-filter")
         await waitPicker(page)
         await page.click(".srr-picker-info")
         expect(await page.$eval(".srr-picker-info", (e) => e.getAttribute("aria-pressed"))).toBe("true")

         await page.click('.srr-picker [data-value="1"]')
         await page.waitForSelector(".srr-info-dialog.srr-open") // shown via the srr-open class
         expect(await page.$eval(".srr-info-title", (e) => e.textContent)).toBe("Sport")
         expect(await page.$eval(".srr-info-body", (e) => e.textContent)).toContain("Articles")
         // A stats-mode tap must NOT have picked the filter.
         expect((await $rowTitles(page)).length).toBe(4)

         await page.click(".srr-info-close")
         await page.waitForFunction(() => !document.querySelector(".srr-info-dialog.srr-open"))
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
   // from their unread counts, the tag header from its feeds, [ALL] from all
   // of them, and a watch rule from its UNREAD hits — not srr's total hits. A
   // mark moves them through the mark response.
   it("badges every row from the state, a watch rule with its unread hits, and follows a mark", async () => {
      const [page, close] = await open()
      try {
         await page.click(".srr-filter")
         await waitPicker(page)
         expect(await badge(page, '.srr-picker-filter a[data-value=""]')).toBe("×4")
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
         expect(await badge(page, '.srr-picker-filter a[data-value=""]')).toBe("×3")
         expect(await badge(page, '.srr-picker-filter a[data-value="1"]')).toBe("×1")
      } finally {
         await close()
      }
   })

   it("a watch rule's info card shows Matches and Coverage, with no card load", async () => {
      const [page, close] = await open()
      try {
         await page.click(".srr-filter")
         await waitPicker(page)
         await page.click(".srr-picker-info")
         const at = mark(d)
         await page.click(".srr-watch-group [data-value='w:ones']")
         await page.waitForSelector(".srr-info-dialog.srr-open")
         const body = await page.$eval(".srr-info-body", (e) => e.textContent ?? "")
         expect(body).toContain("Matches")
         expect(body).toContain("2")
         expect(body).toContain("Coverage")
         expect(body).toMatch(/now/)
         // The card is the state's: the lane's cards are never asked for.
         await quiet(d)
         expect(since(d, at, /^GET \/api\/(list\?lane=w(%3A|:)ones|article\/)/)).toEqual([])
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

   // Spec §3.2: the feed card's "Fetch now" POSTs /api/fetch?id= and follows
   // the stream into the card; `done` asks for a refresh, and the open picker's
   // badges repaint from the new state. The fixture grows BEFORE the click, so
   // this fetch is the first to see the item. On Sport (feed 1): untagged, so
   // its row is not folded under a collapsed tag group, and "sport title 2"
   // misses the `ones` rule. Last in the file on purpose: the article it adds
   // stays in the store, and every case above counts four.
   it("Fetch now on a feed card streams and the counts follow", async () => {
      expect((await api(d).state()).feeds["1"]).toMatchObject({ total: 2, unread: 2 })
      const [page, close] = await open()
      try {
         await page.click(".srr-filter")
         await waitPicker(page)
         await page.click(".srr-picker-info")
         await page.click('.srr-picker [data-value="1"]')
         await page.waitForSelector(".srr-info-dialog.srr-open")
         expect(await page.$eval(".srr-info-title", (e) => e.textContent)).toBe("Sport")
         expect(await page.$eval(".srr-info-actions .srr-info-fetch", (e) => e.textContent)).toBe("Fetch now")
         expect(await page.$eval(".srr-info-actions .srr-info-manage", (e) => (e as HTMLAnchorElement).href)).toBe(
            `${d.baseUrl}admin.html#feeds/1`,
         )
         expect(await page.$(".srr-info-new")).toBeNull()

         feeds.set("/sport.xml", rssFeed("Sport", nItems(3, "sport", 10)))
         const at = mark(d)
         await page.click(".srr-info-fetch")
         await page.waitForFunction(() => document.querySelector(".srr-info-new")?.textContent === "1 new article", {
            timeout: 60_000,
         })
         // The stream ended: the button is usable again.
         await page.waitForFunction(() => {
            const b = document.querySelector(".srr-info-fetch") as HTMLButtonElement | null
            return !!b && b.textContent === "Fetch now" && !b.disabled
         })
         expect(since(d, at, /^POST \/api\/fetch\?id=1(&|$)/).length).toBe(1)
         expect((await api(d).state()).feeds["1"]).toMatchObject({ total: 3, unread: 3 })

         // The refresh the card asked for repaints the picker underneath.
         await page.waitForFunction(
            () =>
               document.querySelector('.srr-picker-filter a[data-value="1"]')?.querySelector(".srr-unread")
                  ?.textContent === "×3",
            { timeout: 20_000 },
         )
         expect(await badge(page, '.srr-picker-filter a[data-value=""]')).toBe("×5")
         expect(await badge(page, '.srr-picker-filter a[data-value="0"]')).toBe("×2")

         await page.click(".srr-info-close")
         await page.waitForFunction(() => !document.querySelector(".srr-info-dialog.srr-open"))
      } finally {
         await close()
      }
   })
})

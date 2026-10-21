// Shown means read (spec 2026-10-19 §2, §4; D79): every landing that shows an
// article's body marks it read at once — a restored #pos, ←/→, e, a list row,
// Next from the placeholder. There is no landing that shows without marking.
// A lane entry from the reader shows no article: it lands on the not-started
// placeholder (cursor −1, Next armed with the lane's backlog), and so does the
// split view's resting pane, which never lands on its own; the first article
// is one step away and is marked when it is shown. Moving the cursor without
// showing a body (the list's highlight, a surface flip) marks nothing.
//
// Every assertion is the SERVER's flag (kit api(d).flags()), read after the
// page's outbox has drained: a mark is a POST, never a localStorage write.
import type { Browser, Page } from "puppeteer"
import { afterAll, beforeAll, beforeEach, describe, expect, it } from "vitest"

import { startDrr, type DrrServe } from "../drr-serve"
import { nItems, rssFeed } from "../fixtures"
import { feedServer, type FeedServer } from "../harness"
import { clickRow, launchBrowser, waitList, waitReader, waitTitle } from "./helpers"
import { api, drain, fetchInTurn, openLaneSheet, openPage, settled, waitPill } from "./kit"

// Feeds seeded in turn (fetchInTurn, D75): ids 0-5 = alpha (feed 0), 6-9 = beta (feed 1).
const alpha = nItems(6, "alpha", 0)
const beta = nItems(4, "beta", 10)

// The reader is resting on the not-started placeholder: no body, no title.
const waitPlaceholder = (p: Page) =>
   p.waitForFunction(() => document.querySelector(".srr-reader")?.classList.contains("srr-reader-empty") === true, {
      timeout: 20_000,
   })
const $empty = (p: Page) =>
   p.evaluate(() => ({
      eyebrow: document.querySelector(".srr-reader .srr-empty-eyebrow")?.textContent ?? null,
      msg: document.querySelector(".srr-reader .srr-empty-msg")?.textContent ?? null,
      next: (document.querySelector(".srr-next") as HTMLButtonElement).disabled,
   }))

describe("browser: shown means read", () => {
   let d: DrrServe
   let feeds: FeedServer
   let browser: Browser

   // The read ids among `ids`, as the server holds them once the page's outbox
   // has delivered everything it queued. drain() fires nothing and so starts no
   // refresh poll, whose hold on the app mutex would drop the next key or
   // click (kit.ts): an input may follow it at once.
   const readOf = async (p: Page, ids: number[]): Promise<number[]> => {
      await drain(p)
      const f = await api(d).flags()
      return ids.filter((id) => f.get(id) === true)
   }
   const step = async (p: Page, key: "ArrowRight" | "ArrowLeft" | "e", title: string) => {
      await settled(p)
      await p.keyboard.press(key)
      await waitTitle(p, title)
   }

   beforeAll(async () => {
      d = await startDrr()
      feeds = await feedServer({ "/a.xml": rssFeed("Alpha", alpha), "/b.xml": rssFeed("Beta", beta) })
      await d.drr("feed", "add", "-t", "Alpha", "-u", `${feeds.url}/a.xml`)
      await d.drr("feed", "add", "-t", "Beta", "-u", `${feeds.url}/b.xml`)
      await fetchInTurn(d, 2)
      expect((await api(d).cards()).map((c) => c.t)).toEqual([
         ...alpha.map((i) => i.title),
         ...beta.map((i) => i.title),
      ])
      browser = await launchBrowser()
   })

   beforeEach(() => api(d).reset())

   afterAll(async () => {
      await browser?.close()
      await d?.stop()
      await feeds?.close()
   })

   const ALL = [...Array(10).keys()]

   it("a pick from the reader shows the placeholder and marks nothing; Next shows beta's first and marks it", async () => {
      const [p, close] = await openPage(browser, `${d.baseUrl}#1`, { wait: waitReader })
      try {
         await waitTitle(p, "alpha title 1")
         // A restored #pos shows the article: marked at once.
         expect(await readOf(p, ALL)).toEqual([1])
         // Pick Beta from the READER surface: nav.switchFilter, a lane entry —
         // the not-started placeholder, armed with beta's whole backlog.
         await settled(p)
         await openLaneSheet(p)
         await p.waitForSelector('.srr-picker [data-value="1"]', { timeout: 20_000 })
         await p.click('.srr-picker [data-value="1"]')
         await waitPlaceholder(p)
         await waitPill(p, "4")
         expect(await $empty(p)).toEqual({ eyebrow: "Beta", msg: "4 unread. Tap Next to start reading.", next: false })
         expect(await readOf(p, ALL)).toEqual([1])

         // → from the placeholder (cursor −1) resolves the lane's landing, beta's
         // first unread: shown, so marked. 1 stays read from the #pos.
         await step(p, "ArrowRight", "beta title 0")
         expect(await readOf(p, ALL)).toEqual([1, 6])
      } finally {
         await close()
      }
   })

   it("← then → marks each article as it is shown", async () => {
      const [p, close] = await openPage(browser, `${d.baseUrl}#3`, { wait: waitReader })
      try {
         await waitTitle(p, "alpha title 3")
         expect(await readOf(p, ALL)).toEqual([3])
         await step(p, "ArrowLeft", "alpha title 2")
         expect(await readOf(p, ALL)).toEqual([2, 3])
         // Back onto 3: read already, so nothing is queued again (a re-read
         // never marks).
         await step(p, "ArrowRight", "alpha title 3")
         expect(await readOf(p, ALL)).toEqual([2, 3])
         expect(await readOf(p, [4, 5])).toEqual([])
      } finally {
         await close()
      }
   })

   it("e marks the newest it shows and nothing in between", async () => {
      const [p, close] = await openPage(browser, `${d.baseUrl}#0`, { wait: waitReader })
      try {
         await waitTitle(p, "alpha title 0")
         expect(await readOf(p, ALL)).toEqual([0])
         await step(p, "e", "beta title 3") // the lane's newest: shown, so marked
         expect(await readOf(p, ALL)).toEqual([0, 9])
      } finally {
         await close()
      }
   })

   it("opening a list row marks it", async () => {
      const [p, close] = await openPage(browser, `${d.baseUrl}#!`, { wait: waitList })
      try {
         await clickRow(p, "alpha title 2")
         await waitTitle(p, "alpha title 2")
         expect(await readOf(p, ALL)).toEqual([2])
      } finally {
         await close()
      }
   })

   it("single surface: closing the reader keeps the article read; a later row marks itself only", async () => {
      const [p, close] = await openPage(browser, `${d.baseUrl}#2`, {
         viewport: { width: 420, height: 900 },
         wait: waitReader,
      })
      try {
         await waitTitle(p, "alpha title 2")
         expect(await readOf(p, ALL)).toEqual([2])
         await settled(p)
         await p.click(".srr-back")
         await waitList(p)
         // Closing the reader is a surface flip: the mark stands, nothing new.
         expect(await readOf(p, ALL)).toEqual([2])
         // A later row marks itself, and only itself: no forward-read marking.
         await clickRow(p, "alpha title 4")
         await waitTitle(p, "alpha title 4")
         expect(await readOf(p, ALL)).toEqual([2, 4])
      } finally {
         await close()
      }
   })

   it("under split the pane rests on the placeholder, and the first open shows and marks the highlighted row", async () => {
      const [p, close] = await openPage(browser, `${d.baseUrl}#!`, {
         viewport: { width: 1280, height: 900 },
         wait: waitList,
      })
      try {
         await p.waitForFunction(() => document.body.classList.contains("srr-split"), { timeout: 20_000 })
         // The resting pane IS the not-started placeholder (spec §6): no article,
         // Next armed with all's backlog, nothing landed and nothing marked.
         await waitPlaceholder(p)
         await waitPill(p, "10")
         expect(await $empty(p)).toEqual({ eyebrow: "All", msg: "10 unread. Tap Next to start reading.", next: false })
         // The list's rebuild seats the cursor on the lane's anchor, its first unread.
         await p.waitForFunction(
            () => document.querySelector(".srr-row-current .srr-row-title")?.textContent === "alpha title 0",
            { timeout: 20_000 },
         )
         expect(await readOf(p, ALL)).toEqual([])

         // Escape from the list is enterReader (spec §4: "shows and marks"): the
         // pane holds no article, so the highlighted row is opened — a landing
         // that shows its body, and so marks it. Not a focus-only re-entry: that
         // path needs the pane to be mounted on the row already.
         await settled(p)
         await p.keyboard.press("Escape")
         await p.waitForFunction(() => !document.body.classList.contains("srr-view-list"), { timeout: 20_000 })
         await waitTitle(p, "alpha title 0")
         expect(await readOf(p, ALL)).toEqual([0])

         await step(p, "ArrowRight", "alpha title 1")
         expect(await readOf(p, ALL)).toEqual([0, 1])
      } finally {
         await close()
      }
   })
})

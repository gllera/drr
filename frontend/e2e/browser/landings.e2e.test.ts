// Reading landings mark; resume landings do not (spec §5.2; step-5 design §7.3,
// §13.4 "landings.e2e"; D33, RDR-08, RDR-09). A resume landing — a lane
// switch's landing, a #pos restored at boot, the split view's resting pane —
// shows the article without marking it, and the next READING landing in the
// same view on a later member marks it too. An earlier member does not, a lane
// switch drops it, and closing the reader keeps it pending: on a phone the
// list is reachable only by closing the reader, so "open a later row" is the
// one way that mark can happen there.
//
// Every assertion is the SERVER's flag (kit api(d).flags()), read after the
// page's outbox has drained: a mark is a POST, never a localStorage write.
import type { Browser, Page } from "puppeteer"
import { afterAll, beforeAll, beforeEach, describe, expect, it } from "vitest"

import { startDrr, type DrrServe } from "../drr-serve"
import { nItems, rssFeed } from "../fixtures"
import { feedServer, type FeedServer } from "../harness"
import { clickRow, launchBrowser, waitList, waitReader, waitTitle } from "./helpers"
import { api, drain, fetchInTurn, openPage, settled } from "./kit"

// Feeds seeded in turn (fetchInTurn, D75): ids 0-5 = alpha (feed 0), 6-9 = beta (feed 1).
const alpha = nItems(6, "alpha", 0)
const beta = nItems(4, "beta", 10)

describe("browser: reading and resume landings", () => {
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

   it("a lane pick lands unmarked; → then marks the next article and the resume-landed one", async () => {
      const [p, close] = await openPage(browser, `${d.baseUrl}#1`, { wait: waitReader })
      try {
         await waitTitle(p, "alpha title 1") // a #pos restored at boot: resume
         // Pick Beta from the READER surface: nav.switchFilter, a resume landing
         // on the lane's first unread.
         await settled(p)
         await p.click(".srr-filter")
         await p.waitForSelector('.srr-picker [data-value="1"]', { timeout: 20_000 })
         await p.click('.srr-picker [data-value="1"]')
         await waitTitle(p, "beta title 0")
         expect(await readOf(p, ALL)).toEqual([])

         await step(p, "ArrowRight", "beta title 1")
         // 7 is the reading landing; 6 was the resume landing it lands later
         // than. 1 was pending in the previous view, which the pick dropped.
         expect(await readOf(p, ALL)).toEqual([6, 7])
      } finally {
         await close()
      }
   })

   it("← then → does not mark the resume-landed article early", async () => {
      const [p, close] = await openPage(browser, `${d.baseUrl}#3`, { wait: waitReader })
      try {
         await waitTitle(p, "alpha title 3")
         await step(p, "ArrowLeft", "alpha title 2")
         // A reading landing on an EARLIER member: it marks itself only.
         expect(await readOf(p, ALL)).toEqual([2])
         await step(p, "ArrowRight", "alpha title 3")
         expect(await readOf(p, ALL)).toEqual([2, 3])
         expect(await readOf(p, [4, 5])).toEqual([])
      } finally {
         await close()
      }
   })

   it("skipping ahead marks where it lands and the resume-landed article, never the middle", async () => {
      const [p, close] = await openPage(browser, `${d.baseUrl}#0`, { wait: waitReader })
      try {
         await waitTitle(p, "alpha title 0")
         await step(p, "e", "beta title 3") // the lane's newest: a reading landing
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

   it("single surface: a #pos landing survives closing the reader, and a later row then marks it", async () => {
      const [p, close] = await openPage(browser, `${d.baseUrl}#2`, {
         viewport: { width: 420, height: 900 },
         wait: waitReader,
      })
      try {
         await waitTitle(p, "alpha title 2")
         expect(await readOf(p, ALL)).toEqual([])
         await settled(p)
         await p.click(".srr-back")
         await waitList(p)
         // Closing the reader does not mark it…
         expect(await readOf(p, ALL)).toEqual([])
         // …and opening a LATER row is the next reading landing in this view.
         await clickRow(p, "alpha title 4")
         await waitTitle(p, "alpha title 4")
         expect(await readOf(p, ALL)).toEqual([2, 4])
      } finally {
         await close()
      }
   })

   it("under split the resting pane shows the landing article unmarked, and Escape into it marks nothing (D33)", async () => {
      const [p, close] = await openPage(browser, `${d.baseUrl}#!`, {
         viewport: { width: 1280, height: 900 },
         wait: waitList,
      })
      try {
         await p.waitForFunction(() => document.body.classList.contains("srr-split"), { timeout: 20_000 })
         // The lane's landing article (all's first unread), not a placeholder.
         await waitTitle(p, "alpha title 0")
         expect(await p.$eval(".srr-reader", (e) => e.classList.contains("srr-reader-empty"))).toBe(false)
         expect(await readOf(p, ALL)).toEqual([])

         await settled(p)
         await p.keyboard.press("Escape") // into the pane already showing it: focus only
         await p.waitForFunction(() => !document.body.classList.contains("srr-view-list"), { timeout: 20_000 })
         expect(await readOf(p, ALL)).toEqual([])

         await step(p, "ArrowRight", "alpha title 1")
         expect(await readOf(p, ALL)).toEqual([0, 1])
      } finally {
         await close()
      }
   })
})

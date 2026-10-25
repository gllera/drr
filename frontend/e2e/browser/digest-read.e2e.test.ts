import { afterAll, beforeAll, beforeEach, describe, expect, it } from "vitest"
import type { Browser, Page } from "puppeteer"
import axe from "axe-core"

import { startDrr, type DrrServe } from "../drr-serve"
import { feedServer, setDigestWindow, type FeedServer } from "../harness"
import { pubDate, rssFeed } from "../fixtures"
import { clickRow, launchBrowser, waitList, waitTitle } from "./helpers"
import { api, clickSnackbarAction, drain, mark, openPage, since, sleep, waitFlag, waitSnackbar } from "./kit"

// D167: a digest edition's "Mark the N articles of this digest read",
// in a real browser over a real serve. The edition's member carries its
// window as "dw" (written straight into the member, harness setDigestWindow:
// what writes it is the backend's digest commit). The action follows the
// body; Enter on it marks exactly the window read in one POST /api/read, the
// title's unread count follows, the button shows it done and a second press
// posts nothing; the snackbar's Undo restores only what the press changed (an
// article read before stays read) and offers the action again. An article
// without "dw" shows no action.

let baseUrl = ""

declare global {
   interface Window {
      axe: typeof axe
   }
}

const ONE = "window one"
const TWO = "window two"
const THREE = "window three"
const OUTSIDE = "outside the window"
const EDITION = "Digest of the day"
const OFFER = "Mark the 3 articles of this digest read"
const DONE = "Marked the 3 articles of this digest read"

// Read articles stay in the lane, so the edition's row is there after it is read.
const SHOW_READ = { "srr-unread-only": "0" }
const BUTTON = ".srr-content .srr-digest-read-btn"

const $action = (p: Page) =>
   p.$eval(BUTTON, (b) => ({ text: b.textContent, disabled: b.getAttribute("aria-disabled") }))
const waitAction = (p: Page, text: string) =>
   p.waitForFunction((s, t) => document.querySelector(s)?.textContent === t, { timeout: 20_000 }, BUTTON, text)
const waitDocTitle = (p: Page, title: string) =>
   p.waitForFunction((t) => document.title === t, { timeout: 20_000 }, title)

describe("browser: a digest edition's action (D167)", () => {
   let d: DrrServe
   let feeds: FeedServer
   let browser: Browser
   const ids: Record<string, number> = {}

   beforeAll(async () => {
      feeds = await feedServer({})
      feeds.set(
         "/news.xml",
         rssFeed(
            "News",
            [ONE, TWO, THREE, OUTSIDE].map((t, i) => ({
               title: t,
               link: `http://example.com/news/${i}`,
               guid: `news-${i}`,
               pubDate: pubDate(i),
               content: `<p>The story of ${t}.</p>`,
            })),
         ),
      )
      feeds.set(
         "/digest.xml",
         rssFeed("Digest", [
            {
               title: EDITION,
               link: "http://example.com/digest/0",
               guid: "digest-0",
               pubDate: pubDate(10),
               content: "<p>Today's stories, in one page.</p>",
            },
         ]),
      )
      d = await startDrr()
      baseUrl = d.baseUrl
      await d.drr("feed", "add", "-t", "News", "-u", `${feeds.url}/news.xml`)
      await d.drr("feed", "add", "-t", "Digest", "-u", `${feeds.url}/digest.xml`)
      await d.drr("fetch")
      for (const t of [ONE, TWO, THREE, OUTSIDE, EDITION]) ids[t] = await api(d).idOf(t)
      // Before any page asks for it: an article's answer is cached as immutable.
      await setDigestWindow(d.dir, ids[EDITION], [ids[THREE], ids[ONE], ids[TWO]])
      expect(await d.drr("store", "check")).toMatch(/^store check: ok/m)
      browser = await launchBrowser()
   })

   beforeEach(() => api(d).reset())

   afterAll(async () => {
      await browser?.close()
      await d?.stop()
      await feeds?.close()
   })

   it("marks exactly the window read from the keyboard, once; Undo restores only what it changed", async () => {
      await api(d).read([ids[TWO]], true) // read before the press: the Undo leaves it read
      const [p, close] = await openPage(browser, baseUrl, { wait: waitList, storage: SHOW_READ })
      try {
         await clickRow(p, EDITION)
         await waitTitle(p, EDITION)
         await waitFlag(d, ids[EDITION], true) // the landing's own mark
         await drain(p)
         await waitAction(p, OFFER)
         expect(await $action(p)).toEqual({ text: OFFER, disabled: null })
         // ONE, THREE and OUTSIDE are unread.
         await waitDocTitle(p, `(3) drr - ${EDITION}`)

         const at = mark(d)
         await p.focus(BUTTON)
         await p.keyboard.press("Enter")
         await waitAction(p, DONE)
         expect(await $action(p)).toEqual({ text: DONE, disabled: "true" })
         await waitSnackbar(p, "Marked as read")
         await waitFlag(d, ids[ONE], true)
         await waitFlag(d, ids[THREE], true)
         await drain(p)
         const flags = await api(d).flags()
         expect([ONE, TWO, THREE, OUTSIDE].map((t) => flags.get(ids[t]))).toEqual([true, true, true, false])
         expect(since(d, at, /^POST \/api\/read\?/)).toHaveLength(1)
         await waitDocTitle(p, `(1) drr - ${EDITION}`)

         // Done: a second press posts nothing.
         await p.keyboard.press("Enter")
         await p.click(BUTTON)
         await sleep(1500) // past the outbox's idle flush
         await drain(p)
         expect(since(d, at, /^POST \/api\/read/)).toHaveLength(1)

         // Undo: what the press changed goes back to unread; TWO, read before, stays read.
         await clickSnackbarAction(p)
         await waitFlag(d, ids[ONE], false)
         await waitFlag(d, ids[THREE], false)
         await drain(p)
         const after = await api(d).flags()
         expect([ONE, TWO, THREE, OUTSIDE].map((t) => after.get(ids[t]))).toEqual([false, true, false, false])
         await waitAction(p, OFFER)
         expect(await $action(p)).toEqual({ text: OFFER, disabled: null })
         await waitDocTitle(p, `(3) drr - ${EDITION}`)
      } finally {
         await close()
      }
   })

   it("an article without a window has no action", async () => {
      const [p, close] = await openPage(browser, baseUrl, { wait: waitList, storage: SHOW_READ })
      try {
         await clickRow(p, ONE)
         await waitTitle(p, ONE)
         await p.waitForFunction((t) => document.querySelector(".srr-content")?.textContent?.includes(t), {}, ONE)
         expect(await p.$(".srr-digest-read")).toBeNull()
      } finally {
         await close()
      }
   })

   // Hand-built chrome inside the article: axe over the content host, offered
   // and done, once the arrival's fade has settled (axe samples computed
   // colours). Serious and critical findings fail, as in a11y.e2e.test.ts.
   it("passes axe offered and done", async () => {
      const [p, close] = await openPage(browser, baseUrl, { wait: waitList, storage: SHOW_READ })
      try {
         await clickRow(p, EDITION)
         await waitTitle(p, EDITION)
         await waitAction(p, OFFER)
         await p.evaluate(axe.source)
         const blocking = async () => {
            await p.waitForFunction(() => getComputedStyle(document.querySelector(".srr-content")!).opacity === "1")
            const res = (await p.evaluate(() =>
               window.axe.run(".srr-content", { resultTypes: ["violations"] }),
            )) as axe.AxeResults
            return res.violations
               .filter((v) => v.impact === "serious" || v.impact === "critical")
               .map((v) => `${v.id}: ${v.nodes.map((n) => n.target.join(" ")).join(" | ")}`)
         }
         expect(await blocking()).toEqual([])
         await p.click(BUTTON)
         await waitAction(p, DONE)
         expect(await blocking()).toEqual([])
      } finally {
         await close()
      }
   })
})

import { afterAll, beforeAll, beforeEach, describe, expect, it } from "vitest"
import { createServer, type Server } from "node:http"
import type { AddressInfo } from "node:net"
import type { Browser, Page } from "puppeteer"

import { startDrr, type DrrServe } from "../drr-serve"
import { feedServer, setSummary, type FeedServer } from "../harness"
import { pubDate, rssFeed } from "../fixtures"
import { clickRow, launchBrowser, waitList, waitTitle } from "./helpers"
import { api, frames, openPage } from "./kit"

// D172, spec §12: an article with "pe" (the reason #readability could
// not use its page) shows the page-error line above its summary and, after the
// Summary toggle, above its body, and the headline stays where it is: the line
// sits inside the content, below the masthead, so it never moves, reflows or
// pads the headline (the operator's rule). The item right under the line keeps
// the flush top it has as the content's first child, so the line's gap is the
// same over a summary pane as over a body (styles.css, the page-error block).
//
// One feed through #readability: two items whose pages answer 403 keep the
// feed's text and store a "pe" (one is given a summary, harness setSummary;
// the other's body opens on a subhead, whose own top margin would show), and
// one whose page answers stores the page and no "pe".

const READABLE = "Readable story" // oldest: its page answers
const BLOCKED = "Blocked story" // its page answers 403; summarized
const BARE = "Blocked subhead" // newest: its page answers 403; no summary

const PAGE =
   `<!doctype html><html><head><title>${READABLE}</title></head><body><nav><a href="/">Home</a></nav>` +
   `<article><h1>${READABLE}</h1>` +
   `<p>The readable story is here in full on its own page, with every paragraph the source carries, so the reader has text enough to extract.</p>` +
   `<p>A second paragraph of the readable story adds more of its words, and a few more again, so that nothing about it reads as a teaser.</p>` +
   `<p>The third and last paragraph closes the story with one more sentence of plain text about nothing in particular.</p>` +
   `</article></body></html>`

const SHOW_READ = { "srr-unread-only": "0" }

interface Box {
   top: number
   left: number
   height: number
}

// The headline's box, the h1 in the masthead's title row.
const $headline = (p: Page): Promise<Box> =>
   p.$eval(".srr-masthead .srr-title-row h1", (h) => {
      const r = h.getBoundingClientRect()
      return { top: r.top, left: r.left, height: r.height }
   })

// Where the page-error line is against what follows it: whether it is the
// content's first child and on screen, and the gap from its bottom to the top
// of the first content element under it, in the shown pane or, for an
// article with no summary, right after it. null when there is no line.
interface Line {
   first: boolean
   shown: boolean
   above: boolean // its bottom is at or above the top of what follows
   gap: number
}
const $line = (p: Page): Promise<Line | null> =>
   p.evaluate(() => {
      const host = document.querySelector(".srr-content")!
      const line = host.querySelector<HTMLElement>(".srr-page-error")
      if (!line) return null
      const pane = host.querySelector<HTMLElement>(".srr-pane:not([hidden])")
      const next = (pane ? pane.firstElementChild : line.nextElementSibling) as HTMLElement
      const l = line.getBoundingClientRect()
      const n = (pane ?? next).getBoundingClientRect()
      return {
         first: host.firstElementChild === line,
         shown: l.height > 0,
         above: l.bottom <= n.top,
         gap: Math.round((next.getBoundingClientRect().top - l.bottom) * 100) / 100,
      }
   })

// Which pane shows: "summary", "original", or null for an article without one.
const $pane = (p: Page) =>
   p.evaluate(() => document.querySelector<HTMLElement>(".srr-content .srr-pane:not([hidden])")?.dataset.pane ?? null)

// The article on screen, its arrival's fade played out (the content's opacity
// and transform transition), so nothing measured is mid-flight.
const landed = async (p: Page, title: string, text: string) => {
   await waitTitle(p, title)
   await p.waitForFunction(
      (t) => {
         const c = document.querySelector<HTMLElement>(".srr-content")
         if (!c?.textContent?.includes(t)) return false
         const s = getComputedStyle(c)
         return s.opacity === "1" && (s.transform === "none" || s.transform === "matrix(1, 0, 0, 1, 0, 0)")
      },
      { timeout: 20_000 },
      text,
   )
   await frames(p, 2)
}

const key = async (p: Page, k: string) => {
   await p.keyboard.press(k as Parameters<Page["keyboard"]["press"]>[0])
   await frames(p, 2)
}

describe("browser: the page-error line (D172)", () => {
   let d: DrrServe
   let feeds: FeedServer
   let pages: Server
   let browser: Browser

   beforeAll(async () => {
      // The items' pages: one answers, the others refuse with 403.
      pages = createServer((req, res) => {
         if (req.url === "/story") {
            res.setHeader("Content-Type", "text/html; charset=utf-8")
            res.end(PAGE)
            return
         }
         res.statusCode = 403
         res.setHeader("Content-Type", "text/html; charset=utf-8")
         res.end("<!doctype html><title>Forbidden</title><p>Forbidden</p>")
      })
      await new Promise<void>((rs) => pages.listen(0, "127.0.0.1", () => rs()))
      const at = `http://127.0.0.1:${(pages.address() as AddressInfo).port}`
      feeds = await feedServer({})
      feeds.set(
         "/notes.xml",
         rssFeed("Notes", [
            {
               title: READABLE,
               link: `${at}/story`,
               guid: "notes-0",
               pubDate: pubDate(0),
               content: "<p>The feed's teaser of the readable story.</p>",
            },
            {
               title: BLOCKED,
               link: `${at}/blocked/1`,
               guid: "notes-1",
               pubDate: pubDate(1),
               content: "<p>The feed's own text of the blocked story, all the reader has of it.</p>",
            },
            {
               title: BARE,
               link: `${at}/blocked/2`,
               guid: "notes-2",
               pubDate: pubDate(2),
               content: "<h2>A subhead first</h2><p>The feed's own text of the blocked subhead story.</p>",
            },
         ]),
      )
      d = await startDrr()
      await d.drr("feed", "add", "-t", "Notes", "-u", `${feeds.url}/notes.xml`, "-p", "#readability", "-p", "#default")
      await d.drr("fetch")
      // Written before any page asks for it: an article's answer is immutable.
      await setSummary(
         d.dir,
         await api(d).idOf(BLOCKED),
         `<section data-drr="summary"><p data-drr="lead">The summary of the blocked story.</p></section>`,
      )
      browser = await launchBrowser()
   })

   beforeEach(() => api(d).reset())

   afterAll(async () => {
      await browser?.close()
      await d?.stop()
      await feeds?.close()
      pages?.closeAllConnections()
      await new Promise<void>((rs) => (pages ? pages.close(() => rs()) : rs()))
   })

   it("shows the line above the summary and the body, keeps the headline in place, and gaps it alike", async () => {
      const [p, close] = await openPage(browser, d.baseUrl, { wait: waitList, storage: SHOW_READ })
      try {
         // The article whose page answered: no line, and the headline's box.
         await clickRow(p, READABLE)
         await landed(p, READABLE, "third and last paragraph")
         expect(await $line(p)).toBeNull()
         const plain = await $headline(p)

         // The article with "pe" and a summary opens on its summary, the line
         // above it.
         await key(p, "d")
         await landed(p, BLOCKED, "The summary of the blocked story.")
         expect(await $pane(p)).toBe("summary")
         const onSummary = await $line(p)
         expect(onSummary).toMatchObject({ first: true, shown: true, above: true })
         expect(await p.$eval(".srr-page-error", (e) => e.textContent)).toContain("Couldn't fetch the page (HTTP 403)")
         expect(await $headline(p)).toEqual(plain)

         // `r` shows the body: the line still above it, the headline unmoved.
         await key(p, "r")
         expect(await $pane(p)).toBe("original")
         const onBody = await $line(p)
         expect(onBody).toMatchObject({ first: true, shown: true, above: true })
         expect(await $headline(p)).toEqual(plain)
         await key(p, "r")
         expect(await $pane(p)).toBe("summary")
         expect(await $headline(p)).toEqual(plain)

         // An article with "pe" and no summary: its body opens on a subhead,
         // which sits as flush under the line as a pane's first element does.
         await key(p, "d")
         await landed(p, BARE, "A subhead first")
         expect(await $pane(p)).toBeNull()
         const bare = await $line(p)
         expect(bare).toMatchObject({ first: true, shown: true, above: true })
         expect(await $headline(p)).toEqual(plain)

         expect(onSummary!.gap).toBeGreaterThan(0)
         expect([onBody!.gap, bare!.gap]).toEqual([onSummary!.gap, onSummary!.gap])
      } finally {
         await close()
      }
   })
})

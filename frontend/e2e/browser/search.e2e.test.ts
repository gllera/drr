// Search on the read API (spec §4.3, §5.3; step-5 design §6.6, §9, §13.4
// "search.e2e"; RDR-21, RDR-31, plan 5i's 5i-g). The 3-letter rule asks the
// server nothing; the highlight marks non-last and short words whole and a last
// word of 3+ letters as a word prefix; a truncated answer shows the note for
// the generated SEARCH_RANK_WINDOW; a superseded keystroke's request is
// aborted; the server's 503 timeout is a note in the bar, never the error
// popup; and the input caps a query at 1,024 UTF-8 bytes.
//
// D65 (the production ranking) is pending: nothing here asserts a rank. The
// rows are compared with the server's own answer, in its order, and the
// truncation note is computed from the constant the build carries — so every
// case holds under the exact ranking and under the bounded one.
import type { Browser, Page } from "puppeteer"
import { afterAll, afterEach, beforeAll, describe, expect, it } from "vitest"

import { SEARCH_RANK_WINDOW } from "../../src/js/format.gen"
import { truncationNote } from "../../src/js/search"
import { startDrr, type DrrServe } from "../drr-serve"
import { nItems, pubDate, rssFeed, type FeedItem } from "../fixtures"
import { feedServer, type FeedServer } from "../harness"
import { $rowTitles, launchBrowser, waitList } from "./helpers"
import { api, fetchInTurn, mark, openPage, since, sleep, waitLogged } from "./kit"

const TITLES = [
   "Cartas de la constitución",
   "Delante de la consola",
   "Las conservas de la abuela",
   "Una consola sin de ni la",
   "de la nada", // no word starting "con": not a hit for "de la con"
   "Recetas con arroz", // "con", but neither "de" nor "la": not a hit either
]
const words: FeedItem[] = TITLES.map((t, i) => ({
   title: t,
   link: `http://example.com/w/${i}`,
   guid: `w-${i}`,
   pubDate: pubDate(i),
   content: `<p>${t}</p>`,
}))

const SEARCH = /^GET \/api\/list\?lane=search&/
const $note = (p: Page) =>
   p.evaluate(() => {
      const n = document.querySelector<HTMLElement>(".srr-search-note")
      return n && !n.hidden ? (n.textContent ?? "") : null
   })
const waitNote = (p: Page, text: string) =>
   p.waitForFunction(
      (t) => {
         const n = document.querySelector<HTMLElement>(".srr-search-note")
         return !!n && !n.hidden && n.textContent === t
      },
      { timeout: 20_000 },
      text,
   )
// Type a query as the bar receives it: the value, then one input event.
const query = (p: Page, q: string) =>
   p.$eval(
      ".srr-search-input",
      (el, v) => {
         ;(el as HTMLInputElement).value = v
         el.dispatchEvent(new Event("input", { bubbles: true }))
      },
      q,
   )
// Each row's title and the texts of its <mark>s, in the list's order.
const $marks = (p: Page) =>
   p.$$eval(".srr-list a.srr-row .srr-row-title", (els) =>
      els.map((e) => ({ t: e.textContent, m: [...e.querySelectorAll("mark")].map((m) => m.textContent) })),
   )

describe("browser: search on the read API", () => {
   let d: DrrServe
   let feeds: FeedServer
   let browser: Browser

   // The list with the search bar open, ready for a query.
   const openSearch = async () => {
      const [p, close] = await openPage(browser, `${d.baseUrl}#!`, { wait: waitList })
      await p.keyboard.press("/")
      await p.waitForFunction(() => document.body.classList.contains("srr-searching"), { timeout: 20_000 })
      return [p, close] as const
   }
   const server = async (q: string) =>
      (
         await api(d).list([
            ["lane", "search"],
            ["q", q],
         ])
      ).cards.map((c) => c.t)

   beforeAll(async () => {
      d = await startDrr()
      feeds = await feedServer({
         "/w.xml": rssFeed("Words", words),
         "/z.xml": rssFeed("Zeta", nItems(510, "zeta", 100)),
      })
      await d.drr("feed", "add", "-t", "Words", "-u", `${feeds.url}/w.xml`)
      await d.drr("feed", "add", "-t", "Zeta", "-u", `${feeds.url}/z.xml`)
      await fetchInTurn(d, 2)
      browser = await launchBrowser()
   })

   afterEach(() => d.proxy.reset())

   afterAll(async () => {
      await browser?.close()
      await d?.stop()
      await feeds?.close()
   })

   it("under the 3-letter rule says so and asks the server nothing", async () => {
      const [p, close] = await openSearch()
      try {
         const at = mark(d)
         await query(p, "de")
         await waitNote(p, "Type at least 3 letters")
         await sleep(600) // past the 200 ms debounce
         expect(since(d, at, SEARCH)).toEqual([])
      } finally {
         await close()
      }
   })

   it("highlights de and la as whole words and con as a word prefix, in the server's order", async () => {
      const [p, close] = await openSearch()
      try {
         await query(p, "de la con")
         const hits = await server("de la con")
         expect([...hits].sort()).toEqual([
            "Cartas de la constitución",
            "Delante de la consola",
            "Las conservas de la abuela",
            "Una consola sin de ni la",
         ])
         await p.waitForFunction((n) => document.querySelectorAll(".srr-list a.srr-row").length === n, {}, hits.length)
         expect(await $rowTitles(p)).toEqual(hits)
         // A search is rank-ordered (D31): its termini say so (5g-e).
         expect(await p.$eval(".srr-list .srr-wire-top", (e) => e.textContent)).toBe("BEST MATCH")
         expect(await p.$eval(".srr-list .srr-wire-end", (e) => e.textContent)).toBe("END OF RESULTS")
         const marks = Object.fromEntries((await $marks(p)).map((r) => [r.t, r.m]))
         expect(marks).toEqual({
            "Cartas de la constitución": ["de", "la", "con"],
            // "De" opens "Delante" but is no whole word; "la" ends "consola" but starts nothing.
            "Delante de la consola": ["de", "la", "con"],
            // "Las" is not "la": short words match whole words only.
            "Las conservas de la abuela": ["con", "de", "la"],
            "Una consola sin de ni la": ["con", "de", "la"],
         })
      } finally {
         await close()
      }
   })

   it("a truncated answer shows the note for the build's SEARCH_RANK_WINDOW", async () => {
      const [p, close] = await openSearch()
      try {
         await query(p, "zeta")
         await waitNote(p, truncationNote(SEARCH_RANK_WINDOW))
         const answer = await api(d).list([
            ["lane", "search"],
            ["q", "zeta"],
         ])
         expect([answer.truncated, answer.cards.length]).toEqual([true, 500])
         expect(await $rowTitles(p)).toEqual(answer.cards.slice(0, (await $rowTitles(p)).length).map((c) => c.t))
      } finally {
         await close()
      }
   })

   it("aborts a superseded keystroke's request, and shows only the newer query's hits", async () => {
      const [p, close] = await openSearch()
      try {
         const aborted: string[] = []
         p.on("requestfailed", (r) => {
            if (r.url().includes("q=cartas")) aborted.push(r.failure()?.errorText ?? "")
         })
         const at = mark(d)
         const held = d.proxy.hold(/^GET \/api\/list\?lane=search&q=cartas&/)
         await query(p, "cartas")
         await waitLogged(d, at, /q=cartas&/)
         await query(p, "delante")
         await p.waitForFunction(
            () =>
               JSON.stringify(
                  [...document.querySelectorAll(".srr-list a.srr-row .srr-row-title")].map((e) => e.textContent),
               ) === JSON.stringify(["Delante de la consola"]),
            { timeout: 20_000 },
         )
         for (let k = 0; k < 100 && aborted.length === 0; k++) await sleep(50)
         expect(aborted.length, "the superseded request was not aborted").toBeGreaterThan(0)
         expect(aborted[0]).toMatch(/ABORTED/)
         held.release()
         await sleep(500)
         expect(await $rowTitles(p)).toEqual(["Delante de la consola"]) // the late answer changes nothing
      } finally {
         await close()
      }
   })

   it("the server's search timeout is a note in the bar, never the error popup", async () => {
      const [p, close] = await openSearch()
      try {
         d.proxy.fail(/^GET \/api\/list\?lane=search&q=abuela&/, { status: 503, body: '{"error":"timeout"}' })
         await query(p, "abuela")
         await waitNote(p, "Search took too long — try a longer word")
         expect(await p.$eval(".srr-popup", (e) => e.classList.contains("srr-open"))).toBe(false)
      } finally {
         await close()
      }
   })

   it("a hand-edited hash over 1,024 bytes asks the server nothing and says so", async () => {
      const at = mark(d)
      const [p, close] = await openPage(browser, `${d.baseUrl}#!q%3A${encodeURIComponent("é".repeat(600))}`)
      try {
         await waitNote(p, "That query is too long — shorten it")
         await sleep(600)
         expect(since(d, at, SEARCH)).toEqual([])
         expect(await p.$eval(".srr-popup", (e) => e.classList.contains("srr-open"))).toBe(false)
      } finally {
         await close()
      }
   })

   it("caps a query at 1,024 UTF-8 bytes before it reaches the hash and the server", async () => {
      const [p, close] = await openSearch()
      try {
         const at = mark(d)
         await query(p, "é".repeat(600)) // 1,200 bytes
         const [req] = await waitLogged(d, at, SEARCH)
         const q = new URLSearchParams(req.url.split("?")[1]).get("q") ?? ""
         expect(new TextEncoder().encode(q).length).toBe(1024)
         expect(q).toBe("é".repeat(512))
         expect(await p.$eval(".srr-search-input", (e) => (e as HTMLInputElement).value)).toBe("é".repeat(512))
         const hashQ = await p.evaluate(() => decodeURIComponent(location.hash).replace(/^#!q:/, ""))
         expect(new TextEncoder().encode(hashQ).length).toBeLessThanOrEqual(1024)
         await sleep(300)
         expect(since(d, at, SEARCH).map((e) => e.status)).not.toContain(400)
         expect(await $note(p)).not.toBe("That query is too long — shorten it")
      } finally {
         await close()
      }
   })
})

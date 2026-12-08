// The relevance threshold end to end (D189): a real `drr serve`
// whose sorter talks to a Node fake of POST /v1/messages that files every
// article under one branch and scores it by its title's first letter ("must"
// for M, "skip" for S, "maybe" for the rest). With a relevance profile set by
// the CLI, the startup sorting round scores the feed, and the state says so
// (rprof, the feed's unread buckets). In the reader the T key steps the
// threshold strictest first, and so does the lane sheet's threshold button,
// its one home (D207): All → Must read → Worth reading: pressed,
// the list beneath it shows only the must rows and the All count is theirs,
// and the capsule repeats the dots. Mark all as read then marks what the
// threshold shows and nothing it hides, and the threshold survives a reload.
// On a phone the sheet's strip holds its five controls on one row with no
// horizontal overflow. Then a profile edit and the
// CLI's sort in a second process score an older article must, below the
// lane's top: the reader's state refresh sees tgen move and reopens the lane,
// which lists it, and Mark all as read reads it and no hidden article.
import { rmSync, writeFileSync } from "node:fs"
import { createServer, type Server } from "node:http"
import type { AddressInfo } from "node:net"
import { join } from "node:path"

import type { Browser, Page } from "puppeteer"
import { afterAll, beforeAll, describe, expect, it } from "vitest"

import { startDrr, type DrrServe } from "../drr-serve"
import { nItems, rssFeed, type FeedItem } from "../fixtures"
import { feedServer, makeDataDir, setSummary, type FeedServer } from "../harness"
import { launchBrowser, waitList } from "./helpers"
import {
   api,
   clickMenuItem,
   drain,
   fetchInTurn,
   openLaneSheet,
   openPage,
   waitFlag,
   waitSheetClosed,
   waitSnackbar,
   waitState,
   type StateFeedLike,
   type StateLike,
} from "./kit"

// Oldest first, so ids 0..4 in this order: "Weather report" (3) sits below
// "Market rally" (4), the threshold lane's top.
const TITLES = ["Mars landing", "Sports roundup", "Sale today", "Weather report", "Market rally"]
const MUST = ["Mars landing", "Market rally"]

const items: FeedItem[] = nItems(TITLES.length, "wire", 0).map((it, i) => ({ ...it, title: TITLES[i] }))

// The state with the relevance fields this suite reads: whether a profile is
// set, and a feed's unread buckets [unscored, skip, maybe, read, must].
type Tiered = StateLike & { rprof?: boolean; feeds: Record<string, StateFeedLike & { ut?: number[] }> }

interface Fake {
   url: string
   promote: string // a title prefix scored must as well as "M", "" for none
   close(): Promise<void>
}

// The Messages API as the sorter sees it: one user text block holding the JSON
// array of articles; the answer is a text block holding {"results": [...]},
// each with the tier a profile makes the schema require.
async function fakeMessages(): Promise<Fake> {
   const fake: Fake = { url: "", promote: "", close: async () => {} }
   const srv: Server = createServer((req, res) => {
      const chunks: Buffer[] = []
      req.on("data", (c: Buffer) => chunks.push(c))
      req.on("end", () => {
         if (req.method !== "POST" || req.url !== "/v1/messages") {
            res.writeHead(404).end()
            return
         }
         let arts: Array<{ id: number; title: string }>
         try {
            const body = JSON.parse(Buffer.concat(chunks).toString()) as {
               messages: Array<{ content: Array<{ text: string }> }>
            }
            arts = JSON.parse(body.messages[0].content[0].text) as Array<{ id: number; title: string }>
         } catch {
            res.writeHead(400).end()
            return
         }
         const must = (t: string) => t.startsWith("M") || (fake.promote !== "" && t.startsWith(fake.promote))
         const tier = (t: string) => (must(t) ? "must" : t.startsWith("S") ? "skip" : "maybe")
         const results = arts.map((a) => ({ id: a.id, paths: ["news"], tier: tier(a.title) }))
         res.writeHead(200, { "Content-Type": "application/json" })
         res.end(
            JSON.stringify({
               id: "msg_fake",
               type: "message",
               role: "assistant",
               model: "claude-haiku-5-5",
               content: [{ type: "text", text: JSON.stringify({ results }) }],
               stop_reason: "end_turn",
               stop_sequence: null,
               usage: { input_tokens: 10, output_tokens: 10 },
            }),
         )
      })
   })
   await new Promise<void>((rs) => srv.listen(0, "127.0.0.1", () => rs()))
   fake.url = `http://127.0.0.1:${(srv.address() as AddressInfo).port}`
   fake.close = () => new Promise<void>((rs) => srv.close(() => rs()))
   return fake
}

const same = (a: readonly unknown[] | undefined, b: readonly unknown[]) =>
   a !== undefined && a.length === b.length && a.every((x, i) => x === b[i])

// The threshold button's [hidden, aria-pressed, aria-label, filled dots].
const $tierBtn = (p: Page) =>
   p.$eval(".srr-picker-tier", (b) => [
      (b as HTMLButtonElement).hidden,
      b.getAttribute("aria-pressed"),
      b.getAttribute("aria-label"),
      b.querySelectorAll(".srr-tier > i.on").length,
   ])

// The list's titles are exactly `want`, in any order.
const waitRows = (p: Page, want: readonly string[]) =>
   p.waitForFunction(
      (w) => {
         const t = [...document.querySelectorAll(".srr-list a.srr-row .srr-row-title")].map((e) => e.textContent)
         return t.length === w.length && w.every((x) => t.includes(x))
      },
      { timeout: 20_000 },
      want,
   )

describe("browser: the relevance threshold", () => {
   let dir: string
   let d: DrrServe
   let browser: Browser
   let feeds: FeedServer
   let fake: Fake

   beforeAll(async () => {
      dir = makeDataDir()
      const key = join(dir, "categorize.key")
      writeFileSync(key, "sk-ant-test-key\n", { mode: 0o600 })
      fake = await fakeMessages()
      feeds = await feedServer({ "/wire.xml": rssFeed("Wire Desk", items) })
      d = await startDrr({ dir, env: { DRR_CATEGORIZE_KEY_FILE: key, DRR_CATEGORIZE_BASE_URL: fake.url } })
      await d.drr("category", "add", "news", "Everything on the wire")
      await d.drr("feed", "add", "-t", "Wire Desk", "-u", `${feeds.url}/wire.xml`)
      // Categorizing is opt-in (D138): the tree claims the feed, so it is sorted
      // and, with a profile set, scored.
      await d.drr("category", "sources", "--feeds=0")
      await d.drr("category", "profile", "set", "I follow M things")
      await fetchInTurn(d, 1)
      // The CLI's writes do not wake serve's sorter: a restart runs its startup round.
      await d.restart()
      // Unread by tier: no unscored, two skip, one maybe, no read, two must.
      await waitState<Tiered>(d, "scored", (s) => s.rprof === true && same(s.feeds["0"]?.ut, [0, 2, 1, 0, 2]))
      // A must article with a summary, so its byline shows the dots and the
      // Summary toggle (D225). Written before anything serves it.
      const mars = (await api(d).cards()).find((c) => c.t === "Mars landing")!
      await setSummary(dir, mars.id, "<p>Mars, in short.</p>")
      browser = await launchBrowser()
   })

   afterAll(async () => {
      await browser?.close()
      await d?.stop()
      await feeds?.close()
      await fake?.close()
      if (dir) rmSync(dir, { recursive: true, force: true })
   })

   // The dots on the cards and the open article's byline, and the T key (D189).
   it("paints each row's tier, the open article's byline, and steps the threshold with T", async () => {
      const [p, close] = await openPage(browser, `${d.baseUrl}#`, {
         storage: { "srr-unread-only": "1" },
         wait: waitList,
      })
      try {
         await waitRows(p, TITLES)
         // A row's filled dots: must three, maybe one, skip none (all three drawn).
         const dotsOf = (title: string) =>
            p.$$eval(
               ".srr-list a.srr-row",
               (rows, t) => {
                  const row = rows.find((r) => r.querySelector(".srr-row-title")?.textContent === t)
                  const tier = row?.querySelector(".srr-row-head > .srr-row-tier")
                  return [tier?.querySelectorAll("i").length, tier?.querySelectorAll("i.on").length]
               },
               title,
            )
         expect(await dotsOf("Mars landing")).toEqual([3, 3])
         expect(await dotsOf("Market rally")).toEqual([3, 3])
         expect(await dotsOf("Weather report")).toEqual([3, 1])
         expect(await dotsOf("Sports roundup")).toEqual([3, 0])

         // The open article's byline repeats its card's dots.
         await p.evaluate(() => {
            const row = [...document.querySelectorAll<HTMLElement>(".srr-list a.srr-row")].find(
               (r) => r.querySelector(".srr-row-title")?.textContent === "Mars landing",
            )
            row?.click()
         })
         await p.waitForFunction(() => document.querySelector(".srr-title")?.textContent === "Mars landing", {
            timeout: 20_000,
         })
         await p.waitForFunction(
            () => document.querySelectorAll(".srr-masthead .srr-byline-tier:not([hidden]) i.on").length === 3,
            { timeout: 20_000 },
         )
         // D225: under the headline, the filled dots alone right after
         // the dateline and a faint "·", clear of the Summary toggle at the
         // line's right end, all on its glyph's line. This is a computer's
         // window; the rule has no breakpoint, so a phone's is the same. The
         // kicker above holds the source alone.
         const g = await p.evaluate(() => {
            const r = (s: string) => document.querySelector(s)!.getBoundingClientRect()
            const mid = (b: DOMRect) => b.top + b.height / 2
            const b = r(".srr-masthead .srr-byline")
            const tier = document.querySelector(".srr-masthead .srr-byline-tier")!
            const dots = tier.getBoundingClientRect()
            const date = r(".srr-masthead .srr-date")
            const glyph = r(".srr-summary-toggle-icon")
            return {
               drawn: tier.querySelectorAll("i").length,
               sep: getComputedStyle(tier, "::before").content,
               after: dots.left - date.right,
               left: dots.right < glyph.left,
               line: [Math.abs(mid(dots) - mid(b)), Math.abs(mid(glyph) - mid(b))].every((dy) => dy <= 1),
               under: dots.top >= r(".srr-title").bottom,
               kicker: document.querySelector(".srr-kicker")!.querySelector(".srr-tier, .srr-date") === null,
            }
         })
         expect(g.after, "the dots follow the dateline").toBeGreaterThan(0)
         expect(g.after, "right after it").toBeLessThan(12)
         expect(g).toMatchObject({ drawn: 3, sep: '"·"', left: true, line: true, under: true, kicker: true })

         // Opening it read it: put it back unread, so the next case sees all five.
         await p.keyboard.press("u")
         await drain(p)
         const mars = (await api(d).cards()).find((c) => c.t === "Mars landing")!
         await waitFlag(d, mars.id, false)

         // T steps the threshold on the surface the focus is on, strictest first
         // (D194), and four presses come back around to All.
         await p.keyboard.press("t")
         await p.waitForFunction(() => localStorage.getItem("drr-min-tier") === "3", { timeout: 20_000 })
         for (let i = 0; i < 3; i++) await p.keyboard.press("t")
         await p.waitForFunction(() => localStorage.getItem("drr-min-tier") === "0", { timeout: 20_000 })

         // 1–4 set it outright, most relevant first (D219): 1 is
         // must, 2 read and above, 3 maybe and above, 4 every article.
         for (const [key, tier] of [
            ["2", "2"],
            ["1", "3"],
            ["3", "1"],
            ["4", "0"],
         ]) {
            await p.keyboard.press(key)
            await p.waitForFunction((t) => localStorage.getItem("drr-min-tier") === t, { timeout: 20_000 }, tier)
         }
      } finally {
         await close()
      }
   })

   it("steps the threshold in the lane sheet, lists and counts only what it shows, marks only that, and keeps it", async () => {
      const [p, close] = await openPage(browser, `${d.baseUrl}#`, {
         storage: { "srr-unread-only": "1" },
         wait: waitList,
      })
      try {
         await waitRows(p, TITLES)
         await openLaneSheet(p)
         expect(await $tierBtn(p)).toEqual([false, "false", "Relevance: all articles", 0])

         // All → Must read → Worth reading: the sheet stays open, and the lane
         // beneath it is entered again with tier=2.
         await p.click(".srr-picker-tier")
         await p.waitForFunction(() => localStorage.getItem("drr-min-tier") === "3", { timeout: 20_000 })
         await p.click(".srr-picker-tier")
         await p.waitForFunction(() => localStorage.getItem("drr-min-tier") === "2", { timeout: 20_000 })
         expect(await $tierBtn(p)).toEqual([false, "true", "Relevance: Worth reading and above", 2])
         expect(await p.$eval(".srr-picker", (e) => (e as HTMLElement).hidden)).toBe(false)
         await waitRows(p, MUST)
         expect(await p.$eval(".srr-picker-all-count", (e) => e.textContent)).toBe("×2")

         await p.keyboard.press("Escape")
         await waitSheetClosed(p)
         // The re-entered lane's anchored build has landed: its settle scans the
         // viewport, which is what notes the newest row shown (mark all read's
         // upto) and so offers the lane mark.
         await waitList(p)
         // The capsule repeats the dots and says the threshold.
         expect(await p.$eval(".srr-lane-track > .srr-tier", (e) => e.querySelectorAll("i.on").length)).toBe(2)
         expect(await p.$eval(".srr-lane-name", (e) => e.getAttribute("aria-label"))).toBe(
            "Lane: All, Relevance: Worth reading and above. Tap for every feed and tag",
         )

         // Mark all as read marks what the threshold shows: the skip and maybe
         // articles stay unread on the server.
         await p.click(".srr-settings")
         await p.waitForSelector(".srr-ctxmenu")
         expect(await clickMenuItem(p, "Mark all as read")).toBe(true)
         await waitSnackbar(p, "Marked as read")
         await waitState<Tiered>(
            d,
            "marked",
            (s) => s.feeds["0"].unread === 3 && same(s.feeds["0"].ut, [0, 2, 1, 0, 0]),
         )
         const flags = await api(d).flags()
         const cards = await api(d).cards()
         const readOf = (t: string) => flags.get(cards.find((c) => c.t === t)?.id ?? -1)
         expect(TITLES.map(readOf)).toEqual([true, false, false, false, true])

         // The threshold is the device's: a reload keeps it, and the lane at
         // it has no unread left, so the booted list's empty state is the signal.
         await p.reload({ waitUntil: "load" })
         await p.waitForSelector(".srr-list .srr-empty-msg")
         expect(await p.evaluate(() => localStorage.getItem("drr-min-tier"))).toBe("2")
         expect(await p.$eval(".srr-lane-track > .srr-tier", (e) => e.querySelectorAll("i.on").length)).toBe(2)
         await openLaneSheet(p)
         expect(await $tierBtn(p)).toEqual([false, "true", "Relevance: Worth reading and above", 2])
         expect(await p.$eval(".srr-picker-all-count", (e) => e.textContent)).toBe("")
      } finally {
         await close()
      }
   })

   // D189: a tier written below the top of a lane shown under a
   // threshold is invisible to a newer page; the state's tgen moves with it,
   // and the reader reopens the lane. Mark all as read, whose upto is the
   // newest row shown, then reads only what the lane lists.
   it("an older article scored must after the lane opened shows on refresh, and Mark all as read reads it alone", async () => {
      const [p, close] = await openPage(browser, `${d.baseUrl}#`, {
         storage: { "srr-unread-only": "0", "drr-min-tier": "2" }, // the read must rows stay listed
         wait: waitList,
      })
      try {
         await waitRows(p, MUST)
         const cards = await api(d).cards()
         const idOf = (t: string) => cards.find((c) => c.t === t)?.id ?? -1
         expect(idOf("Weather report")).toBeLessThan(idOf("Market rally")) // below the lane's top

         // A profile edit makes the window's articles candidates again; the
         // CLI's sort, a second process, scores the maybe article must.
         fake.promote = "W"
         await d.drr("category", "profile", "set", "I follow M and W things")
         const key = join(dir, "categorize.key")
         await d.drr(
            "category",
            "sort",
            "--since",
            "1d",
            "--categorize-key-file",
            key,
            "--categorize-base-url",
            fake.url,
         )
         await waitState<Tiered>(d, "re-scored", (s) => same(s.feeds["0"]?.ut, [0, 2, 0, 0, 1]))

         await p.evaluate(() => window.dispatchEvent(new Event("online")))
         await waitRows(p, [...MUST, "Weather report"])

         await p.click(".srr-settings")
         await p.waitForSelector(".srr-ctxmenu")
         expect(await clickMenuItem(p, "Mark all as read")).toBe(true)
         await waitSnackbar(p, "Marked as read")
         await waitState<Tiered>(
            d,
            "marked",
            (s) => s.feeds["0"].unread === 2 && same(s.feeds["0"].ut, [0, 2, 0, 0, 0]),
         )
         const flags = await api(d).flags()
         // Nothing shown is left unread; the two skip articles, hidden, stay unread.
         expect(TITLES.map((t) => flags.get(idOf(t)))).toEqual([true, false, false, true, true])
      } finally {
         await close()
      }
   })

   // D207: the three list filters are back beside All and ★, so a
   // phone's strip carries five controls. With a profile (the threshold), a
   // tree (the switch) and a saved article (★), all five show on the strip's
   // first row, at the coarse pointer's targets, and nothing runs past the
   // screen's edge: on a 390px phone, a 360px one (a common Android width) and
   // a 320px one, with All wearing the widest count its cap writes (×999+).
   it.each([390, 360, 320])(
      "on a %ipx phone the sheet's strip holds All, Show read, the threshold, ★ and the switch on one row, with no overflow",
      async (width) => {
         const id = await api(d).idOf("Mars landing")
         await api(d).save(id, true)
         const [p, close] = await openPage(browser, `${d.baseUrl}#`, {
            viewport: { width, height: 844, hasTouch: true },
            wait: waitList,
         })
         try {
            expect(await p.evaluate(() => matchMedia("(pointer: coarse)").matches)).toBe(true)
            await openLaneSheet(p)
            await p.evaluate(() => {
               document.querySelector(".srr-picker-all-count")!.textContent = "×999+"
            })
            const strip = await p.evaluate(() => {
               const sels = [
                  ".srr-picker-all",
                  ".srr-picker-showread",
                  ".srr-picker-tier",
                  ".srr-picker-saved",
                  ".srr-picker-mode",
               ]
               const boxes = sels.map((s) => document.querySelector<HTMLElement>(s)!.getBoundingClientRect())
               return {
                  shown: boxes.map((b) => b.width > 0 && b.height > 0),
                  leftToRight: boxes.every((b, i) => i === 0 || b.left >= boxes[i - 1].right),
                  oneRow: Math.max(...boxes.map((b) => b.top)) < Math.min(...boxes.map((b) => b.bottom)),
                  inside: boxes.every((b) => b.left >= 0 && b.right <= innerWidth),
                  noOverflow: document.documentElement.scrollWidth <= innerWidth,
               }
            })
            expect(strip).toEqual({
               shown: [true, true, true, true, true],
               leftToRight: true,
               oneRow: true,
               inside: true,
               noOverflow: true,
            })
         } finally {
            await close()
            await api(d).save(id, false)
         }
      },
   )
})

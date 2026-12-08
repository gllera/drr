import { mkdtempSync, rmSync, writeFileSync } from "node:fs"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { afterAll, beforeAll, beforeEach, describe, expect, it } from "vitest"
import type { Browser, Page } from "puppeteer"
import axe from "axe-core"

import { startDrr, type DrrServe } from "../drr-serve"
import { feedServer, setSummary, type FeedServer } from "../harness"
import { pubDate, rssFeed } from "../fixtures"
import { clickRow, launchBrowser, waitList, waitReader, waitTitle } from "./helpers"
import { api, drain, frames, openPage, sleep, waitFlag } from "./kit"

// D156: the reader's Summary | Original switch, in a real browser over
// a real serve. The switch is the Summary toggle (D168), at the right
// end of the byline under the headline (D225): a column from the
// headline's bottom to the prose's top. A summarized article opens on its summary,
// the toggle pressed; the toggle (a click, or `r`) shows the original; every
// article opens on Summary again, the pager's pre-rendered neighbour included;
// an article without a summary shows no toggle; and the
// toggle changes nothing else (the landing's mark, ★, Keep unread, ↗). The
// summaries are written straight into the members (harness setSummary): what
// writes them is the backend's.

let baseUrl = ""

declare global {
   interface Window {
      axe: typeof axe
   }
}

// Taller than the viewport, so a flip that kept the scroll offset would land
// mid-summary rather than at a clamped 0.
const card = (lead: string) =>
   `<section data-drr="summary"><p data-drr="lead">${lead}</p>` +
   `<ul data-drr="points">${Array.from({ length: 30 }, (_, i) => `<li>Point ${i + 1}</li>`).join("")}</ul>` +
   `<table data-drr="figures"><tr><th>Memory</th><td>32 GB</td></tr></table>` +
   `<ol data-drr="steps"><li data-drr="step">Run it<pre data-drr="code"><code>go build ./...</code></pre></li></ol>` +
   `</section>`

// Oldest to newest: the step keys walk them in this order (→ is newer).
const ONE = "brief one"
const TWO = "brief two"
const THREE = "brief three"
const RTL = "brief rtl"
// A titleless feed's post (the <h1> hidden, D225) and an untitled
// article in an ordinary feed (an empty <h1>), both summarized and older than
// the briefs, so the step keys never walk onto them.
const MICRO = "brief micro"
const UNTITLED = ""
const body = (t: string) =>
   `<p>The original of ${t}, long enough to read as an article, <a href="http://example.com/more">with a link</a>.</p>` +
   `<p>${"More of the original. ".repeat(300)}</p>`
const RTL_TEXT = "تتغير طريقة القراءة عندما ينتقل النص من الورق إلى الشاشة."

// What the reader's surface shows: the byline's Summary toggle (its
// aria-pressed, or null while it is not displayed) and which panes are
// rendered (a hidden pane has no box), read in one evaluate.
interface View {
   pressed: string | null
   summary: boolean // the summary pane is on screen
   original: boolean // the original pane is on screen
   text: string // the visible content's text
}
// `sel` names the content host: the reader's own is the first `.srr-content` in
// the document (the pager appends its page to <body>), the preview's
// ".srr-pager-page .srr-content".
const $view = (p: Page, sel = ".srr-content"): Promise<View> =>
   p.evaluate((r) => {
      const host = document.querySelector(r)!
      const shown = (name: string) => {
         const pane = host.querySelector<HTMLElement>(`.srr-pane[data-pane="${name}"]`)
         return !!pane && !pane.hidden && pane.getBoundingClientRect().height > 0
      }
      // The pager's preview page has no actions: this is the reader's toggle.
      const toggle = document.querySelector<HTMLElement>(".srr-summary-toggle")!
      return {
         pressed: getComputedStyle(toggle).display === "none" ? null : toggle.getAttribute("aria-pressed"),
         summary: shown("summary"),
         original: shown("original"),
         text: (host as HTMLElement).innerText,
      }
   }, sel)

const onSummary = (p: Page) =>
   p.waitForFunction(
      () => {
         const pane = document
            .querySelector(".srr-content")
            ?.querySelector<HTMLElement>('.srr-pane[data-pane="summary"]')
         return !!pane && !pane.hidden
      },
      { timeout: 20_000 },
   )

// Read articles stay in the lane, so the step keys walk all three both ways.
const SHOW_READ = { "srr-unread-only": "0" }

const key = async (p: Page, k: string) => {
   await p.keyboard.press(k as Parameters<Page["keyboard"]["press"]>[0])
   await frames(p, 2)
}

describe("browser: the Summary | Original switch (D156)", () => {
   let d: DrrServe
   let feeds: FeedServer
   let browser: Browser
   const ids: Record<string, number> = {}

   beforeAll(async () => {
      feeds = await feedServer({})
      feeds.set(
         "/briefs.xml",
         rssFeed(
            "Briefs",
            [ONE, TWO, THREE].map((t, i) => ({
               title: t,
               link: `http://example.com/briefs/${i}`,
               guid: `briefs-${i}`,
               pubDate: pubDate(i),
               content: body(t),
            })),
         ),
      )
      feeds.set(
         "/rtl.xml",
         rssFeed("RTL", [
            {
               title: RTL,
               link: "http://example.com/rtl/0",
               guid: "rtl-0",
               pubDate: pubDate(-10),
               content: `<p>${RTL_TEXT}</p>`,
            },
         ]),
      )
      for (const [path, title, i] of [
         ["/micro.xml", MICRO, -20],
         ["/untitled.xml", UNTITLED, -30],
      ] as const)
         feeds.set(
            path,
            rssFeed(path.slice(1, -4), [
               {
                  title,
                  link: `http://example.com${path}/0`,
                  guid: `${path}-0`,
                  pubDate: pubDate(i),
                  content: body(path),
               },
            ]),
         )
      d = await startDrr()
      baseUrl = d.baseUrl
      await d.drr("feed", "add", "-t", "Briefs", "-u", `${feeds.url}/briefs.xml`)
      await d.drr("feed", "add", "-t", "RTL", "-u", `${feeds.url}/rtl.xml`)
      await d.drr("feed", "add", "-t", "Untitled", "-u", `${feeds.url}/untitled.xml`)
      const applyDir = mkdtempSync(join(tmpdir(), "drr-summary-apply-"))
      try {
         const applyFile = join(applyDir, "micro.json")
         writeFileSync(applyFile, JSON.stringify({ title: "Micro", url: `${feeds.url}/micro.xml`, no_title: true }))
         await d.drr("feed", "apply", "-f", applyFile)
      } finally {
         rmSync(applyDir, { recursive: true, force: true })
      }
      await d.drr("fetch")
      for (const t of [ONE, TWO, THREE, RTL, MICRO, UNTITLED]) ids[t] = await api(d).idOf(t)
      // ONE and TWO are summarized, THREE is not. Written before any page asks
      // for them: an article's answer is cached as immutable.
      await setSummary(d.dir, ids[ONE], card(`Lead of ${ONE}.`))
      await setSummary(d.dir, ids[TWO], card(`Lead of ${TWO}.`))
      await setSummary(d.dir, ids[RTL], `<section data-drr="summary"><p data-drr="lead">${RTL_TEXT}</p></section>`)
      await setSummary(d.dir, ids[MICRO], card(`Lead of ${MICRO}.`))
      await setSummary(d.dir, ids[UNTITLED], card("Lead of the untitled."))
      expect(await d.drr("store", "check")).toMatch(/^store check: ok/m)
      browser = await launchBrowser()
   })

   beforeEach(() => api(d).reset())

   afterAll(async () => {
      await browser?.close()
      await d?.stop()
      await feeds?.close()
   })

   it("opens on Summary; a click and `r` switch; every article opens on Summary again; no summary, no toggle", async () => {
      const [p, close] = await openPage(browser, baseUrl, { wait: waitList, storage: SHOW_READ })
      try {
         await clickRow(p, TWO)
         await waitReader(p)
         await waitTitle(p, TWO)
         await onSummary(p)
         let v = await $view(p)
         expect(v.pressed).toBe("true")
         expect([v.summary, v.original]).toEqual([true, false])
         // The summary pane is the card alone: no label (D170).
         expect(await p.$(".srr-content .srr-sum-label")).toBeNull()
         expect(v.text).toContain(`Lead of ${TWO}.`)
         expect(v.text).not.toContain(`The original of ${TWO}`)

         // A click on the toggle shows the article as it is without a summary.
         await p.click(".srr-summary-toggle")
         await frames(p, 2)
         v = await $view(p)
         expect(v.pressed).toBe("false")
         expect([v.summary, v.original]).toEqual([false, true])
         expect(v.text).toContain(`The original of ${TWO}`)
         expect(v.text).not.toContain(`Lead of ${TWO}.`)
         expect(await p.$eval(".srr-title", (e) => e.textContent)).toBe(TWO)

         // `r` flips back, and again. Pressed deep in the original, with the
         // toggle scrolled off the top, it lands the summary at the top; with
         // the focus on a link in the original, the focus moves to the toggle.
         await p.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight))
         await frames(p, 2)
         expect(await p.$eval(".srr-summary-toggle", (e) => e.getBoundingClientRect().top)).toBeLessThan(0)
         await p.$eval('.srr-pane[data-pane="original"] a', (a) => (a as HTMLElement).focus({ preventScroll: true }))
         await key(p, "r")
         v = await $view(p)
         expect([v.pressed, v.summary, v.original]).toEqual(["true", true, false])
         expect(await p.evaluate(() => window.scrollY)).toBe(0)
         expect(await p.evaluate(() => document.activeElement?.className)).toBe("srr-summary-toggle")
         await key(p, "r")
         v = await $view(p)
         expect([v.pressed, v.summary, v.original]).toEqual(["false", false, true])

         // Left on Original, step to the older neighbour (summarized): it opens on
         // Summary. Leave it on Original too, and step back: TWO opens on Summary.
         await key(p, "a")
         await waitTitle(p, ONE)
         await onSummary(p)
         expect((await $view(p)).pressed).toBe("true")
         await key(p, "r")
         expect((await $view(p)).pressed).toBe("false")
         await key(p, "d")
         await waitTitle(p, TWO)
         await onSummary(p)
         v = await $view(p)
         expect([v.pressed, v.summary, v.original]).toEqual(["true", true, false])

         // The newest has no summary: no toggle, no pane, the original as today;
         // `r` there is a quiet no-op.
         await key(p, "d")
         await waitTitle(p, THREE)
         await p.waitForFunction((t) => document.querySelector(".srr-content")?.textContent?.includes(t), {}, THREE)
         const plain = await p.$eval(".srr-content", (c) => ({
            panes: c.querySelectorAll(".srr-pane").length,
            first: c.firstElementChild?.tagName,
         }))
         expect([(await $view(p)).pressed, plain]).toEqual([null, { panes: 0, first: "P" }])
         await key(p, "r")
         expect((await $view(p)).pressed).toBeNull()
         expect(await p.$eval(".srr-title", (e) => e.textContent)).toBe(THREE)
      } finally {
         await close()
      }
   })

   it("leaves the landing's mark, ★, Keep unread and ↗ as they were", async () => {
      const [p, close] = await openPage(browser, baseUrl, { wait: waitList, storage: SHOW_READ })
      try {
         await clickRow(p, ONE)
         await waitTitle(p, ONE)
         await onSummary(p)
         // The landing marks it read, on Summary as on any article.
         await waitFlag(d, ids[ONE], true)
         // Switching panes is not a landing, and moves no read state.
         await p.click(".srr-summary-toggle")
         await key(p, "r")
         expect((await $view(p)).pressed).toBe("true")
         await drain(p)
         expect((await api(d).flags()).get(ids[ONE])).toBe(true)
         // ↗ is the article's permalink, whatever pane shows.
         expect(await p.$eval(".srr-open-original", (a) => a.getAttribute("href"))).toBe("http://example.com/briefs/0")
         // ★ saves it on the server.
         await p.click(".srr-save")
         await p.waitForFunction(() => document.querySelector(".srr-save")?.classList.contains("srr-saved"), {
            timeout: 20_000,
         })
         await drain(p)
         expect((await api(d).state()).saved).toContain(ids[ONE])
         // Keep unread marks it unread on the server.
         await p.click(".srr-keep-unread")
         await p.waitForFunction(
            () => document.querySelector(".srr-keep-unread")?.getAttribute("aria-pressed") === "true",
            { timeout: 20_000 },
         )
         await waitFlag(d, ids[ONE], false)
         // And the view is still the summary the article opened on.
         expect((await $view(p)).pressed).toBe("true")
      } finally {
         await close()
      }
   })

   // Axe over the article's actions (the toggle among them) and the content
   // host, on each pane, once the arrival's fade has settled (axe samples
   // computed colours). Serious and critical findings fail, as in
   // a11y.e2e.test.ts; the kicker's and the byline's text is --muted, a deliberate chrome
   // token that suite defers, so it is not in this scope.
   it("passes axe on both panes", async () => {
      const [p, close] = await openPage(browser, baseUrl, { wait: waitList, storage: SHOW_READ })
      try {
         await clickRow(p, TWO)
         await waitTitle(p, TWO)
         await onSummary(p)
         await p.evaluate(axe.source)
         const blocking = async () => {
            await p.waitForFunction(() => getComputedStyle(document.querySelector(".srr-content")!).opacity === "1")
            const res = (await p.evaluate(() =>
               window.axe.run(
                  { include: [[".srr-article-actions"], [".srr-summary-toggle"], [".srr-content"]] },
                  { resultTypes: ["violations"] },
               ),
            )) as axe.AxeResults
            return res.violations
               .filter((v) => v.impact === "serious" || v.impact === "critical")
               .map((v) => `${v.id}: ${v.nodes.map((n) => n.target.join(" ")).join(" | ")}`)
         }
         expect(await blocking()).toEqual([])
         await key(p, "r")
         expect((await $view(p)).pressed).toBe("false")
         expect(await blocking()).toEqual([])
      } finally {
         await close()
      }
   })

   // D225: the toggle is laid over the byline's right end, which keeps
   // its column clear: from the headline's bottom to the prose's top, its glyph
   // on the byline's line, every point of the column the toggle's. A computer's
   // column is 40px, a finger's 48px, as the kicker's actions are.
   for (const [name, viewport, col] of [
      ["a computer", undefined, 40],
      ["a phone", { width: 390, height: 844, hasTouch: true, isMobile: true }, 48],
   ] as const) {
      it(`lays the Summary toggle over the byline's right end, under the headline, on ${name}`, async () => {
         const [p, close] = await openPage(browser, baseUrl, { wait: waitList, storage: SHOW_READ, viewport })
         try {
            await clickRow(p, TWO)
            await waitTitle(p, TWO)
            await onSummary(p)
            const g = await p.evaluate(() => {
               const r = (s: string) => document.querySelector(s)!.getBoundingClientRect()
               const mid = (b: DOMRect) => b.top + b.height / 2
               const byline = document.querySelector<HTMLElement>(".srr-masthead .srr-byline")!
               const b = byline.getBoundingClientRect()
               const t = r(".srr-summary-toggle")
               const inToggle: boolean[] = []
               for (let y = t.top + 1; y < t.bottom - 1; y += 4)
                  for (let x = t.left + 1; x < t.right - 1; x += 4)
                     inToggle.push(!!document.elementFromPoint(x, y)?.closest(".srr-summary-toggle"))
               return {
                  w: t.width,
                  pad: parseFloat(getComputedStyle(byline).paddingRight),
                  right: t.right - b.right,
                  top: t.top - r(".srr-title").bottom,
                  bottom: t.bottom - r(".srr-content").top,
                  glyph: Math.abs(mid(r(".srr-summary-toggle-icon")) - mid(b)),
                  date: r(".srr-masthead .srr-date").right <= t.left,
                  inToggle: inToggle.every(Boolean),
               }
            })
            expect(g.w, "its column").toBe(col)
            expect(g.pad, "the byline's room for it is its column").toBeCloseTo(col, 0)
            expect(g.right, "at the byline's right end").toBeCloseTo(0, 0)
            expect(g.top, "from the headline's bottom").toBeCloseTo(0, 0)
            expect(g.bottom, "to the prose's top, never into it").toBeLessThanOrEqual(0.5)
            expect(g.glyph, "its glyph on the byline's line").toBeLessThanOrEqual(1)
            expect(g).toMatchObject({ date: true, inToggle: true })
         } finally {
            await close()
         }
      })
   }

   // D225: the toggle's column takes nothing of ↗'s above it, whatever
   // the headline: a titled article, a titleless feed's (its <h1> hidden, the
   // byline right under the kicker) and an untitled one (an empty <h1>, which
   // the kicker's and the byline's margins collapse through). Every point of
   // ↗'s column, down to its last pixel, is ↗'s (the toggle's glyph and the
   // 5px halo round it included), the first point under it (or under the
   // headline) is the toggle's, and the toggle's glyph is centred on the
   // byline's line.
   for (const [name, viewport] of [
      ["a computer", undefined],
      ["a phone", { width: 390, height: 844, hasTouch: true, isMobile: true }],
   ] as const) {
      it(`leaves ↗'s column whole above the Summary toggle, titled, titleless or untitled, on ${name}`, async () => {
         for (const [t, lead] of [
            [TWO, `Lead of ${TWO}.`],
            [MICRO, `Lead of ${MICRO}.`],
            [UNTITLED, "Lead of the untitled."],
         ] as const) {
            const [p, close] = await openPage(browser, `${baseUrl}#${ids[t]}`, { storage: SHOW_READ, viewport })
            try {
               await p.waitForFunction(
                  (l) =>
                     document.querySelector(".srr-reader.srr-reader-summarized:not([hidden])") !== null &&
                     (document.querySelector(".srr-content") as HTMLElement | null)?.innerText.includes(l),
                  { timeout: 20_000 },
                  lead,
               )
               await frames(p, 2)
               const g = await p.evaluate(() => {
                  const r = (s: string) => document.querySelector(s)!.getBoundingClientRect()
                  const mid = (b: DOMRect) => b.top + b.height / 2
                  const open = r(".srr-open-original")
                  const toggle = r(".srr-summary-toggle")
                  const hit = (x: number, y: number) => {
                     const e = document.elementFromPoint(x, y)
                     return e?.closest(".srr-open-original") ? "O" : e?.closest(".srr-summary-toggle") ? "S" : "-"
                  }
                  const xs: number[] = []
                  for (let x = open.left + 1; x < open.right - 1; x += 3) xs.push(x)
                  return {
                     low: [0.25, 1, 2, 3, 4, 5, 6].flatMap((dy) => xs.map((x) => hit(x, open.bottom - dy))),
                     under: xs.map((x) => hit(x, Math.max(open.bottom, toggle.top) + 1)),
                     glyph: Math.abs(mid(r(".srr-summary-toggle-icon")) - mid(r(".srr-masthead .srr-byline"))),
                     ends: open.bottom - r(".srr-kicker").bottom,
                     titleless: document.querySelector(".srr-reader")!.classList.contains("srr-reader-titleless"),
                  }
               })
               const what = `${JSON.stringify(t)} (titleless: ${g.titleless})`
               expect
                  .soft(
                     g.low.filter((h) => h !== "O"),
                     `↗'s lowest pixels are ↗'s, ${what}`,
                  )
                  .toEqual([])
               expect
                  .soft(
                     g.under.filter((h) => h !== "S"),
                     `the toggle's column starts under it, ${what}`,
                  )
                  .toEqual([])
               expect.soft(g.glyph, `the toggle's glyph on the byline's line, ${what}`).toBeLessThan(0.5)
               // A titleless feed's targets reach 1rem under the kicker's line,
               // but not over a Summary toggle: ↗'s ends --kicker-gap under it.
               expect.soft(g.ends, `↗'s column ends 0.4rem under the kicker's line, ${what}`).toBeCloseTo(6.4, 0)
            } finally {
               await close()
            }
         }
      })
   }

   it("keeps a right-to-left article right to left: no reader chrome in the host is its first strong character", async () => {
      const [p, close] = await openPage(browser, baseUrl, { wait: waitList, storage: SHOW_READ })
      try {
         await clickRow(p, RTL)
         await waitTitle(p, RTL)
         await onSummary(p)
         const dir = await p.$eval(
            ".srr-content",
            (c) => getComputedStyle(c.querySelector('.srr-pane[data-pane="summary"]')!).direction,
         )
         expect(dir).toBe("rtl")
      } finally {
         await close()
      }
   })

   it("opens the pager's neighbour on Summary while the article on screen shows Original", async () => {
      // A touch viewport (set before the load), or nothing here can dispatch a touch.
      const [p, close] = await openPage(browser, `${baseUrl}#`, {
         wait: waitList,
         storage: SHOW_READ,
         viewport: { width: 500, height: 900, hasTouch: true },
      })
      try {
         await clickRow(p, TWO)
         await waitTitle(p, TWO)
         await onSummary(p)
         await p.waitForFunction(() => !(document.querySelector(".srr-prev") as HTMLButtonElement).disabled, {
            timeout: 20_000,
         })
         await p.tap(".srr-summary-toggle")
         await frames(p, 2)
         expect((await $view(p)).pressed).toBe("false")

         // A slow rightward drag on the original's prose (dx > 0 is "prev", the
         // older ONE): hold it while the neighbour's page is filled and look at it.
         const at = await p.$eval('.srr-content .srr-pane[data-pane="original"] p', (e) => {
            const r = e.getBoundingClientRect()
            return { x: Math.round(r.left + 20), y: Math.round(r.top + 10) }
         })
         const touch = await p.touchscreen.touchStart(at.x, at.y)
         for (const s of [0.2, 0.5, 0.8, 1]) {
            await sleep(150)
            await touch.move(at.x + 300 * s, at.y)
         }
         await p.waitForFunction(() => document.querySelector(".srr-pager-page.srr-pager-filled") !== null, {
            timeout: 20_000,
         })
         const preview = await $view(p, ".srr-pager-page .srr-content")
         expect([preview.summary, preview.original]).toEqual([true, false])
         expect(preview.text).toContain(`Lead of ${ONE}.`)
         // The preview's byline reserves the toggle's column as the reader's
         // does (D225), and both kickers the three actions' alone, so
         // the commit handoff moves nothing.
         const room = await p.evaluate(() => {
            const pad = (s: string) => parseFloat(getComputedStyle(document.querySelector(s)!).paddingRight)
            return {
               kickers: [pad(".srr-masthead .srr-kicker"), pad(".srr-pager-page .srr-kicker")],
               bylines: [pad(".srr-masthead .srr-byline"), pad(".srr-pager-page .srr-byline")],
               col: document.querySelector(".srr-keep-unread")!.getBoundingClientRect().width,
            }
         })
         expect(room.kickers).toEqual([3 * room.col, 3 * room.col])
         expect(room.bylines).toEqual([room.col, room.col])
         // The article under the finger is still on Original.
         expect((await $view(p)).pressed).toBe("false")
         await touch.end()

         // The commit lands ONE on Summary, as the preview showed it.
         await waitTitle(p, ONE)
         await onSummary(p)
         const v = await $view(p)
         expect([v.pressed, v.summary, v.original]).toEqual(["true", true, false])
      } finally {
         await close()
      }
   })
})

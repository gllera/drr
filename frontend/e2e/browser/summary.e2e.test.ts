import { afterAll, beforeAll, beforeEach, describe, expect, it } from "vitest"
import type { Browser, Page } from "puppeteer"
import axe from "axe-core"

import { startDrr, type DrrServe } from "../drr-serve"
import { feedServer, setSummary, type FeedServer } from "../harness"
import { pubDate, rssFeed } from "../fixtures"
import { clickRow, launchBrowser, waitList, waitReader, waitTitle } from "./helpers"
import { api, drain, frames, openPage, sleep, waitFlag } from "./kit"

// D156: the reader's Summary | Original switch, in a real browser over
// a real serve. A summarized article opens on its summary; the switch (a click,
// or `r`) shows the original; every article opens on Summary again, the
// pager's pre-rendered neighbour included (Review Focus 4); an article without
// a summary has no switch; and the switch changes nothing else (the landing's
// mark, ★, Keep unread, ↗). The summaries are written straight into the
// members (harness setSummary): what writes them is the backend's.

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
const body = (t: string) =>
   `<p>The original of ${t}, long enough to read as an article, <a href="http://example.com/more">with a link</a>.</p>` +
   `<p>${"More of the original. ".repeat(300)}</p>`
const RTL_TEXT = "تتغير طريقة القراءة عندما ينتقل النص من الورق إلى الشاشة."

// What the reader's surface shows: the switch's selected tab and which panes
// are rendered (a hidden pane has no box), read in one evaluate.
interface View {
   tabs: string[]
   selected: string | null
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
      return {
         tabs: [...host.querySelectorAll('[role="tab"]')].map((t) => t.textContent ?? ""),
         selected: host.querySelector('[role="tab"][aria-selected="true"]')?.textContent ?? null,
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
      d = await startDrr()
      baseUrl = d.baseUrl
      await d.drr("feed", "add", "-t", "Briefs", "-u", `${feeds.url}/briefs.xml`)
      await d.drr("feed", "add", "-t", "RTL", "-u", `${feeds.url}/rtl.xml`)
      await d.drr("fetch")
      for (const t of [ONE, TWO, THREE, RTL]) ids[t] = await api(d).idOf(t)
      // ONE and TWO are summarized, THREE is not. Written before any page asks
      // for them: an article's answer is cached as immutable.
      await setSummary(d.dir, ids[ONE], card(`Lead of ${ONE}.`))
      await setSummary(d.dir, ids[TWO], card(`Lead of ${TWO}.`))
      await setSummary(d.dir, ids[RTL], `<section data-drr="summary"><p data-drr="lead">${RTL_TEXT}</p></section>`)
      expect(await d.drr("store", "check")).toMatch(/^store check: ok/m)
      browser = await launchBrowser()
   })

   beforeEach(() => api(d).reset())

   afterAll(async () => {
      await browser?.close()
      await d?.stop()
      await feeds?.close()
   })

   it("opens on Summary; a click and `r` switch; every article opens on Summary again; no summary, no switch", async () => {
      const [p, close] = await openPage(browser, baseUrl, { wait: waitList, storage: SHOW_READ })
      try {
         await clickRow(p, TWO)
         await waitReader(p)
         await waitTitle(p, TWO)
         await onSummary(p)
         let v = await $view(p)
         expect(v.tabs).toEqual(["Summary", "Original"])
         expect(v.selected).toBe("Summary")
         expect([v.summary, v.original]).toEqual([true, false])
         expect(v.text).toContain(`Lead of ${TWO}.`)
         expect(v.text).not.toContain(`The original of ${TWO}`)

         // A click on Original shows the article as it is without a summary.
         await p.click('.srr-content [role="tab"]:nth-child(2)')
         await frames(p, 2)
         v = await $view(p)
         expect(v.selected).toBe("Original")
         expect([v.summary, v.original]).toEqual([false, true])
         expect(v.text).toContain(`The original of ${TWO}`)
         expect(v.text).not.toContain(`Lead of ${TWO}.`)

         // The focused tab owns ←/→: they move between the tabs, never the
         // article (the keymap's ← would step to ONE and mark it read).
         const $focused = () => p.evaluate(() => document.activeElement?.textContent ?? "")
         expect(await $focused()).toBe("Original")
         await key(p, "ArrowLeft")
         v = await $view(p)
         expect([v.selected, v.summary, v.original, await $focused()]).toEqual(["Summary", true, false, "Summary"])
         await key(p, "ArrowRight")
         expect([(await $view(p)).selected, await $focused()]).toEqual(["Original", "Original"])
         await sleep(300)
         expect(await p.$eval(".srr-title", (e) => e.textContent)).toBe(TWO)

         // `r` flips back, and again. Pressed deep in the original, with the
         // switch scrolled off the top, it lands the summary at the top; with
         // the focus on a link in the original, the focus moves to the tab.
         await p.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight))
         await frames(p, 2)
         expect(await p.$eval(".srr-sumswitch", (e) => e.getBoundingClientRect().top)).toBeLessThan(0)
         await p.$eval('.srr-pane[data-pane="original"] a', (a) => (a as HTMLElement).focus({ preventScroll: true }))
         await key(p, "r")
         v = await $view(p)
         expect([v.selected, v.summary, v.original]).toEqual(["Summary", true, false])
         expect(await p.evaluate(() => window.scrollY)).toBe(0)
         expect(await $focused()).toBe("Summary")
         await key(p, "r")
         v = await $view(p)
         expect([v.selected, v.summary, v.original]).toEqual(["Original", false, true])

         // Left on Original, step to the older neighbour (summarized): it opens on
         // Summary. Leave it on Original too, and step back: TWO opens on Summary.
         await key(p, "a")
         await waitTitle(p, ONE)
         await onSummary(p)
         expect((await $view(p)).selected).toBe("Summary")
         await key(p, "r")
         expect((await $view(p)).selected).toBe("Original")
         await key(p, "d")
         await waitTitle(p, TWO)
         await onSummary(p)
         v = await $view(p)
         expect([v.selected, v.summary, v.original]).toEqual(["Summary", true, false])

         // The newest has no summary: no switch, no pane, the original as today;
         // `r` there is a quiet no-op.
         await key(p, "d")
         await waitTitle(p, THREE)
         await p.waitForFunction((t) => document.querySelector(".srr-content")?.textContent?.includes(t), {}, THREE)
         const plain = await p.$eval(".srr-content", (c) => ({
            switch: c.querySelector(".srr-sumswitch") !== null,
            panes: c.querySelectorAll(".srr-pane").length,
            first: c.firstElementChild?.tagName,
         }))
         expect(plain).toEqual({ switch: false, panes: 0, first: "P" })
         await key(p, "r")
         expect(await p.$eval(".srr-content", (c) => c.querySelector(".srr-sumswitch"))).toBeNull()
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
         await p.click('.srr-content [role="tab"]:nth-child(2)')
         await key(p, "r")
         expect((await $view(p)).selected).toBe("Summary")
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
         expect((await $view(p)).selected).toBe("Summary")
      } finally {
         await close()
      }
   })

   // The switch is hand-written ARIA (a tablist, its tabs, their panels): axe
   // over the content host, on each pane, once the arrival's fade has settled
   // (axe samples computed colours). Serious and critical findings fail, as in
   // a11y.e2e.test.ts.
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
               window.axe.run(".srr-content", { resultTypes: ["violations"] }),
            )) as axe.AxeResults
            return res.violations
               .filter((v) => v.impact === "serious" || v.impact === "critical")
               .map((v) => `${v.id}: ${v.nodes.map((n) => n.target.join(" ")).join(" | ")}`)
         }
         expect(await blocking()).toEqual([])
         await key(p, "r")
         expect((await $view(p)).selected).toBe("Original")
         expect(await blocking()).toEqual([])
      } finally {
         await close()
      }
   })

   it("keeps a right-to-left article right to left: the switch's labels are not its first strong character", async () => {
      const [p, close] = await openPage(browser, baseUrl, { wait: waitList, storage: SHOW_READ })
      try {
         await clickRow(p, RTL)
         await waitTitle(p, RTL)
         await onSummary(p)
         const dirs = await p.$eval(".srr-content", (c) => ({
            pane: getComputedStyle(c.querySelector('.srr-pane[data-pane="summary"]')!).direction,
            switch: getComputedStyle(c.querySelector(".srr-sumswitch")!).direction,
         }))
         expect(dirs).toEqual({ pane: "rtl", switch: "ltr" })
      } finally {
         await close()
      }
   })

   it("opens the pager's neighbour on Summary while the article on screen shows Original (Review Focus 4)", async () => {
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
         await p.tap('.srr-content [role="tab"]:nth-child(2)')
         await frames(p, 2)
         expect((await $view(p)).selected).toBe("Original")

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
         expect(preview.selected).toBe("Summary")
         expect([preview.summary, preview.original]).toEqual([true, false])
         expect(preview.text).toContain(`Lead of ${ONE}.`)
         // The article under the finger is still on Original.
         expect((await $view(p)).selected).toBe("Original")
         await touch.end()

         // The commit lands ONE on Summary, as the preview showed it.
         await waitTitle(p, ONE)
         await onSummary(p)
         const v = await $view(p)
         expect([v.selected, v.summary, v.original]).toEqual(["Summary", true, false])
      } finally {
         await close()
      }
   })
})

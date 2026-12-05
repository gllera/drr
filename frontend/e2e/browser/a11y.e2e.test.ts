import { afterAll, beforeAll, beforeEach, describe, expect, it } from "vitest"
import type { Browser, Page } from "puppeteer"
import axe from "axe-core"

import { startDrr, type DrrServe } from "../drr-serve"
import { feedServer, type FeedServer } from "../harness"
import { pubDate, rssFeed, type FeedItem } from "../fixtures"
import { launchBrowser, waitList, waitReader } from "./helpers"
import { api, fetchInTurn, openLaneSheet, openPage, waitSheet, waitSheetClosed } from "./kit"

// Automated a11y (axe-core) over the REAL built SPA — the regression net the
// hand-maintained ARIA never had. The reader's roles, `aria-pressed` toggles,
// `aria-keyshortcuts` and focus traps are all written by hand across app.ts /
// picker.ts / dropdown.ts / list.ts, and nothing failed when one of them
// regressed.
//
// Covers the surfaces frontend/CLAUDE.md describes — the two views (list,
// reader), the two popups over the list (the picker on both its faces, the
// settings menu) and the feed card over the picker. The popups matter most:
// they own the focus traps and nearly every `aria-pressed` in the app, so they
// are where a hand-edited ARIA attribute breaks first.
//
// axe runs against the whole document rather than the surface's own subtree,
// deliberately: with a popup up, what a screen reader meets is the popup AND
// whatever the app left exposed behind it, and a subtree scan would hide
// exactly that class of bug (a missing `aria-hidden`, a duplicate id across
// overlay and list).
//
// Ported from srr's a11y.e2e at drr-fork-point (plan 5k): one drr serve per
// file.

// The per-file proxy's origin (drr-serve.ts, D38), assigned in beforeAll.
let baseUrl = ""

declare global {
   interface Window {
      axe: typeof axe
   }
}

// Impacts that FAIL. axe's minor/moderate findings here are advisory for an app
// of this shape — `region` (the floating controls' popups render outside a landmark) and
// `page-has-heading-one` (the reader's <h1> IS the article title, so the list
// legitimately has none) — and gating on them would bury a real serious/critical
// regression in permanent noise.
const BLOCKING: ReadonlySet<string> = new Set(["serious", "critical"])

// Rules NOT enforced, each with the reason. Anything added here must name the
// rule, why it cannot be fixed in place, and what would fix it — an unexplained
// entry silently lowers the bar for every future change.
const DEFERRED: Record<string, string> = {
   // Every instance traces to two DELIBERATE design decisions in tokens.css,
   // neither of which a test may quietly overrule:
   //
   //  1. `--muted: #8a8780` (3.42:1 on --bg) is documented in tokens.css as
   //     "metadata / chrome only — intentionally below AA for body text", with
   //     `--fg-2` as the >=4.5:1 sibling for anything that IS body text. It
   //     carries the datelines, ages, day dividers, unread counts and status
   //     footer.
   //  2. The per-source OKLCH ramp and --accent render on 13%-tint backgrounds
   //     mixed from the SAME hue (.srr-row-current, .srr-picker-all), landing at
   //     3.8-4.2:1. The ramp is deliberately uniform ("every slot shares one
   //     lightness + chroma", tokens.css), so clearing it means re-tuning all 8
   //     hues darker — a design-system change, not a test fix.
   //
   // Not a blanket shrug: the app already ships an @media (prefers-contrast:
   // more) accommodation that raises --muted to #555, and under it these
   // surfaces measure clean except the ramp/accent tints above (verified with
   // CDP Emulation.setEmulatedMedia while writing this suite). Removing this
   // entry is a tokens.css decision — start by giving --accent and the source
   // ramp high-contrast values in that media block.
   "color-contrast": "deliberate tokens.css contrast choices — see the comment above",
}

const item = (prefix: string, i: number, startIdx: number, content: string): FeedItem => ({
   title: `${prefix} title ${i}`,
   link: `http://example.com/${prefix}/${i}`,
   guid: `${prefix}-${i}`,
   pubDate: pubDate(startIdx + i),
   content,
})

// Real prose shapes, so the reader audit sees the elements the sanitizer
// actually emits (headings, lists, quotes, code, an inline link) rather than
// the one-line filler the sibling suites use.
const prose =
   `<p>Lead paragraph with an <a href="http://example.com/deep">inline link</a> and <b>bold</b> text.</p>` +
   `<h2>A subheading</h2>` +
   `<ul><li>first</li><li>second</li></ul>` +
   `<blockquote><p>A pull quote.</p></blockquote>` +
   `<pre><code>const x = 1</code></pre>`

const news = [item("news", 0, 0, prose), item("news", 1, 1, prose)]
const sport = [item("sport", 0, 10, prose), item("sport", 1, 11, prose)]

// axe.source is the whole library as a string — inject it once per page, then
// drive it in-page.
async function runAxe(page: Page): Promise<axe.Result[]> {
   if (!(await page.evaluate(() => typeof window.axe !== "undefined"))) await page.evaluate(axe.source)
   const res = (await page.evaluate(async () =>
      window.axe.run(document, { resultTypes: ["violations"] }),
   )) as axe.AxeResults
   return res.violations
}

// One readable line per violation — rule id, impact, what it means, and the
// offending node targets. A bare "expected 3 to be 0" tells a CI reader nothing.
const MAX_NODES = 6
const summarize = (v: axe.Result): string => {
   const shown = v.nodes.slice(0, MAX_NODES).map((n) => n.target.join(" "))
   const more = v.nodes.length > MAX_NODES ? ` (+${v.nodes.length - MAX_NODES} more)` : ""
   return `[${v.impact}] ${v.id}: ${v.help} → ${shown.join(" | ")}${more} — ${v.helpUrl}`
}

async function audit(page: Page, surface: string) {
   const blocking = (await runAxe(page)).filter((v) => v.impact && BLOCKING.has(v.impact) && !(v.id in DEFERRED))
   expect(
      blocking.map(summarize),
      `${surface}: axe found blocking a11y violations (impact serious/critical; ` +
         `deferred rules: ${Object.keys(DEFERRED).join(", ")})`,
   ).toEqual([])
}

// .srr-content fades in over 0.25s on every navigation. axe samples COMPUTED
// colors, so scanning mid-transition reads the prose at partial opacity and
// reports the whole article as ~1.2:1 contrast — a pure test artifact. Settle
// the fade before auditing the reader.
const waitContentSettled = (p: Page) =>
   p.waitForFunction(() => {
      const el = document.querySelector(".srr-content")
      return !!el && getComputedStyle(el).opacity === "1"
   })

describe("browser: a11y (axe-core)", () => {
   let d: DrrServe
   let feeds: FeedServer
   let browser: Browser

   beforeAll(async () => {
      feeds = await feedServer({
         "/news.xml": rssFeed("News", news),
         "/sport.xml": rssFeed("Sport", sport),
      })
      d = await startDrr()
      baseUrl = d.baseUrl
      await d.drr("feed", "add", "-t", "News", "-g", "world", "-u", `${feeds.url}/news.xml`)
      await d.drr("feed", "add", "-t", "Sport", "-u", `${feeds.url}/sport.xml`)
      await fetchInTurn(d, 2)
      browser = await launchBrowser()
   })

   // Reading marks articles read on the server, which every case shares.
   beforeEach(() => api(d).reset())

   afterAll(async () => {
      await browser?.close()
      await d?.stop()
      await feeds?.close()
   })

   const open = () => openPage(browser, baseUrl, { wait: waitList })

   it("the list surface has no serious/critical violations", async () => {
      const [page, close] = await open()
      try {
         await audit(page, "list")
      } finally {
         await close()
      }
   })

   it("the reader surface has no serious/critical violations", async () => {
      const [page, close] = await open()
      try {
         await page.evaluate(() => (document.querySelector(".srr-list a.srr-row") as HTMLElement | null)?.click())
         await waitReader(page)
         await waitContentSettled(page)
         await audit(page, "reader")
      } finally {
         await close()
      }
   })

   // The lane sheet's Filter face (D97): the modal dialog over its dimmed
   // scrim. Audited once the rise has played out — the panel fades in from
   // opacity 0, and axe samples computed colours.
   it("the lane sheet (Filter face) has no serious/critical violations", async () => {
      const [page, close] = await open()
      try {
         await openLaneSheet(page)
         await audit(page, "lane sheet (Filter face)")
         await page.keyboard.press("Escape")
         await waitSheetClosed(page)
      } finally {
         await close()
      }
   })

   // The picker's other face (D82): a different row set in the same sheet —
   // the strip's "Manage feeds" title (the store card), plain tag captions, one
   // row per feed with its host — entered from the settings menu, the only way
   // in. Its rows are links, so the keyboard reaches them in order; Enter on a
   // feed row opens the feed card, a native modal <dialog> (the editor with
   // Health and Content), which must hold the focus.
   it("the picker's Manage face and the feed card have no serious/critical violations", async () => {
      const [page, close] = await open()
      try {
         await page.click(".srr-settings")
         await page.waitForSelector(".srr-ctxmenu")
         const clicked = await page.evaluate(() => {
            const row = [...document.querySelectorAll<HTMLElement>(".srr-ctxmenu [role=menuitem]")].find(
               (e) => e.textContent === "Manage feeds…",
            )
            row?.click()
            return !!row
         })
         expect(clicked).toBe(true)
         await page.waitForSelector(".srr-picker.srr-picker-managemode a.srr-manage-row")
         await waitSheet(page, "full")
         await audit(page, "picker (Manage face)")

         // Focus order is the sheet's visual order, top to bottom (D97): ⌄ in
         // the grip row, then the list — the "world" caption → News (feed 0) →
         // Sport (feed 1) — then the controls strip on the sheet's bottom edge:
         // the "Manage feeds" title → Add feed… → the search box. The inert
         // "Untagged" caption is no tab stop, nor is the list's scroller (focusable
         // by script alone). The sheet is modal: Tab past the search wraps to ⌄,
         // and Shift+Tab from ⌄ back to the search.
         const active = () =>
            page.evaluate(() => {
               const a = document.activeElement as HTMLElement | null
               return a ? `${a.className}|${a.dataset.value ?? "-"}` : null
            })
         await page.focus(".srr-picker-close")
         expect(await active()).toBe("srr-picker-close|-")
         const forward = [
            "srr-tag-header srr-manage-caption|world",
            "srr-tag-item srr-feed-row srr-manage-row|0",
            "srr-feed-row srr-manage-row|1",
            "srr-picker-title-manage|-",
            "srr-picker-add|-",
            "srr-picker-search-input|-",
            "srr-picker-close|-", // wrapped
         ]
         for (const want of forward) {
            await page.keyboard.press("Tab")
            expect(await active(), `Tab to ${want}`).toBe(want)
         }
         // …and back the other way, from ⌄ round to Sport's row.
         const backward = [
            "srr-picker-search-input|-", // wrapped
            "srr-picker-add|-",
            "srr-picker-title-manage|-",
            "srr-feed-row srr-manage-row|1",
         ]
         await page.keyboard.down("Shift")
         for (const want of backward) {
            await page.keyboard.press("Tab")
            expect(await active(), `Shift+Tab to ${want}`).toBe(want)
         }
         await page.keyboard.up("Shift")

         await page.keyboard.press("Enter")
         await page.waitForFunction(
            () =>
               document.querySelector("dialog.srr-mdlg.feed-editor[open]")?.querySelector("h3")?.textContent ===
               "Edit feed #1",
            { timeout: 20_000 },
         )
         // Modal, and holding the focus: the picker beneath is inert to it.
         expect(
            await page.evaluate(() => {
               const dlg = document.querySelector<HTMLDialogElement>("dialog.srr-mdlg.feed-editor[open]")!
               return { modal: dlg.matches(":modal"), focusInside: dlg.contains(document.activeElement) }
            }),
         ).toEqual({ modal: true, focusInside: true })
         await audit(page, "feed card")
         await page.keyboard.press("Escape")
         await page.waitForFunction(() => !document.querySelector("dialog.srr-mdlg.feed-editor"))
         expect(await page.$eval(".srr-picker", (e) => (e as HTMLElement).hidden)).toBe(false)
      } finally {
         await close()
      }
   })

   it("the settings menu has no serious/critical violations", async () => {
      const [page, close] = await open()
      try {
         await page.click(".srr-settings")
         await page.waitForSelector(".srr-ctxmenu")
         await audit(page, "settings menu")
      } finally {
         await close()
      }
   })

   // RDR10 — `?` opens the Settings page at Shortcuts (D206): a
   // <dialog> built entirely in JS (no index.html skeleton to eyeball), its
   // header, section list and the keys listing, so its roles and names have no
   // other reviewer.
   it("the Settings page at Shortcuts (the ? key) has no serious/critical violations", async () => {
      const [page, close] = await open()
      try {
         await page.keyboard.press("?")
         await page.waitForSelector(
            'dialog.srr-settings[open] .srr-settings-section[data-section="shortcuts"] .srr-keys-group',
         )
         await audit(page, "settings page (shortcuts)")
      } finally {
         await close()
      }
   })

   // The reading-preferences dialog: JS-built like the shortcuts card, and its
   // segmented controls are visually-folded radios whose names and grouping
   // (fieldset/legend) only an automated pass reviews. Opened through the
   // settings menu, the way a user reaches it.
   it("the reading-preferences dialog has no serious/critical violations", async () => {
      const [page, close] = await open()
      try {
         await page.click(".srr-settings")
         await page.waitForSelector(".srr-ctxmenu")
         const clicked = await page.evaluate(() => {
            const row = [...document.querySelectorAll<HTMLElement>(".srr-ctxmenu [role=menuitem]")].find(
               (e) => e.textContent === "Reading…",
            )
            row?.click()
            return !!row
         })
         expect(clicked).toBe(true)
         await page.waitForSelector("dialog.srr-reading-dialog[open]")
         await audit(page, "reading dialog")
      } finally {
         await close()
      }
   })

   // Split view is a different a11y surface, not a wider one: both panes are on
   // screen at once, each pane floats its own row of capsules, and the resize grip is a
   // focusable role=separator — which axe holds to `aria-required-attr`
   // (aria-valuenow), NOT to any accessible-name rule. Worth knowing before
   // reaching for DEFERRED: axe has no name rule for separator at all, so a grip
   // finding here is about its VALUE, and the name is on the two cases below only
   // because nothing else in the suite would notice it going missing.
   //
   // The reload is not a convenience. `open()` navigates at puppeteer's default
   // viewport, which is BELOW the 1000px breakpoint, so the page boots in the
   // single-surface layout; and setViewport lands the resize before the
   // matchMedia change split.ts listens on, so the class arrives a turn later.
   // Waiting on body.srr-split — not on the viewport number — is what makes the
   // audit see the layout it names.
   const openSplit = async (): Promise<[Page, () => Promise<void>]> => {
      const [page, close] = await open()
      await page.setViewport({ width: 1600, height: 900 })
      await page.reload({ waitUntil: "load" })
      await page.waitForFunction(() => document.body.classList.contains("srr-split"))
      await waitList(page)
      return [page, close]
   }

   it("split view with the pane open has no serious/critical violations", async () => {
      const [page, close] = await openSplit()
      try {
         await audit(page, "split (pane open)")
      } finally {
         await close()
      }
   })

   // The hidden pane is its own audit because the CHROME changes state, not just
   // the layout: the toggle flips to aria-expanded="false" and renames itself,
   // and the rail restates its template around a zero reserve. Both were
   // mutation-checked — a bogus aria-expanded value reds THIS case and leaves the
   // open one green. What it does NOT prove is the rows leaving the a11y tree:
   // deleting `visibility: hidden` from the hidden rule keeps every case green
   // here (axe does not police merely-offscreen content), and the assertion that
   // covers that is pane.e2e.test.ts's tab walk.
   it("split view with the pane hidden has no serious/critical violations", async () => {
      const [page, close] = await openSplit()
      try {
         await page.click(".srr-pane-toggle")
         await page.waitForFunction(() => document.body.classList.contains("srr-pane-hidden"))
         await audit(page, "split (pane hidden)")
      } finally {
         await close()
      }
   })
})

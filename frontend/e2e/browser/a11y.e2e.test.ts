import { afterAll, beforeAll, beforeEach, describe, expect, it } from "vitest"
import type { Browser, Page } from "puppeteer"
import axe from "axe-core"

import { startDrr, type DrrServe } from "../drr-serve"
import { feedServer, type FeedServer } from "../harness"
import { pubDate, rssFeed, type FeedItem } from "../fixtures"
import { launchBrowser, waitList, waitReader } from "./helpers"
import { api, fetchInTurn, openLaneSheet, openPage, openSettings, waitSheetClosed } from "./kit"

// Automated a11y (axe-core) over the REAL built SPA — the regression net the
// hand-maintained ARIA never had. The reader's roles, `aria-pressed` toggles,
// `aria-keyshortcuts` and focus traps are all written by hand across app.ts /
// picker.ts / dropdown.ts / list.ts, and nothing failed when one of them
// regressed.
//
// Covers the surfaces frontend/CLAUDE.md describes — the two views (list,
// reader), the two popups over the list (the lane sheet, the settings menu)
// and the Settings page (D206) at Reading, Shortcuts and Feeds,
// with the feed card drawn in place of Feeds' list. The popups matter most:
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

   // High contrast raises the secondary inks (tokens.css) in both themes. Its dark
   // block sets the same :root tokens as the dark theme's block, at the same
   // specificity, so it must come after it in source order: written before it,
   // it lost, and dark high contrast kept the dark theme's low-contrast inks.
   // The selection, --faint elsewhere, has its own color there, or the lifted
   // --faint would leave selected text under 3:1.
   it("high contrast raises the secondary inks in the dark theme as in the light", async () => {
      const [page, close] = await open()
      const TOKENS = ["--fg-2", "--muted", "--faint", "--border"]
      // Each token's color, --bg's, --fg's and the selection's, as computed rgb channels.
      const read = () =>
         page.evaluate((names: string[]) => {
            const probe = document.createElement("div")
            document.body.append(probe)
            const channels = (css: string) => (css.match(/[\d.]+/g) ?? []).slice(0, 3).map(Number)
            const rgb = (name: string) => {
               probe.style.color = `var(${name})`
               return channels(getComputedStyle(probe).color)
            }
            const out = {
               bg: rgb("--bg"),
               fg: rgb("--fg"),
               inks: names.map(rgb),
               selection: channels(getComputedStyle(document.body, "::selection").backgroundColor),
            }
            probe.remove()
            return out
         }, TOKENS)
      const lum = (c: number[]) => {
         const [r, g, b] = c.map((v) => {
            const s = v / 255
            return s <= 0.03928 ? s / 12.92 : ((s + 0.055) / 1.055) ** 2.4
         })
         return 0.2126 * r + 0.7152 * g + 0.0722 * b
      }
      const ratio = (a: number[], b: number[]) => {
         const [x, y] = [lum(a), lum(b)].sort((p, q) => q - p)
         return (x + 0.05) / (y + 0.05)
      }
      try {
         const seen: Record<string, Awaited<ReturnType<typeof read>>> = {}
         for (const scheme of ["light", "dark"])
            for (const contrast of ["no-preference", "more"]) {
               await page.emulateMediaFeatures([
                  { name: "prefers-color-scheme", value: scheme },
                  { name: "prefers-contrast", value: contrast },
               ])
               const theme = `${scheme}/${contrast}`
               seen[theme] = await read()
               // Selected text stays legible in every theme (the selection is --faint but in dark high contrast).
               expect(ratio(seen[theme].fg, seen[theme].selection), `${theme} selected text`).toBeGreaterThanOrEqual(
                  4.5,
               )
            }
         for (const scheme of ["light", "dark"]) {
            const plain = seen[`${scheme}/no-preference`]
            const more = seen[`${scheme}/more`]
            expect(more.bg, `${scheme} --bg`).toEqual(plain.bg)
            TOKENS.forEach((t, i) => expect(more.inks[i], `${scheme} ${t}`).not.toEqual(plain.inks[i]))
            // The two inks that carry text reach 7:1 (WCAG AAA) on the page under high contrast.
            expect(ratio(more.inks[0], more.bg), `${scheme} --fg-2`).toBeGreaterThanOrEqual(7)
            expect(ratio(more.inks[1], more.bg), `${scheme} --muted`).toBeGreaterThanOrEqual(7)
         }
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

   // Settings › Feeds (D206), the Manage face's list moved into
   // the Settings page: its head, plain tag captions, one row per feed with
   // its host. Its rows are links, so the keyboard reaches them; Enter on a
   // feed row draws the feed card (the editor with Health and Content) in
   // place of the list, and the focus goes into it, inside the modal page.
   it("Settings › Feeds and the feed card have no serious/critical violations", async () => {
      const [page, close] = await open()
      try {
         await openSettings(page, "feeds")
         const FEEDS = 'dialog.srr-settings[open] .srr-settings-section[data-section="feeds"]'
         await page.waitForSelector(`${FEEDS} a.srr-manage-row[data-value="1"]`)
         await audit(page, "settings page (feeds)")

         await page.focus(`${FEEDS} a.srr-manage-row[data-value="1"]`)
         await page.keyboard.press("Enter")
         await page.waitForFunction(
            (s) => document.querySelector(`${s} div.feed-editor .card-head h3`)?.textContent === "Edit feed #1",
            { timeout: 20_000 },
            FEEDS,
         )
         // Modal, and holding the focus: the reader beneath is inert to it.
         expect(
            await page.evaluate((s) => {
               const dlg = document.querySelector<HTMLDialogElement>("dialog.srr-settings[open]")!
               const ed = document.querySelector(`${s} div.feed-editor`)!
               return { modal: dlg.matches(":modal"), focusInside: ed.contains(document.activeElement) }
            }, FEEDS),
         ).toEqual({ modal: true, focusInside: true })
         await audit(page, "feed card")
      } finally {
         await close()
      }
   })

   // The keyboard's way through the Settings page (D206), the
   // Manage face's Tab-order pin moved here: on a desktop, from the header's
   // "Back to reading" through the section list, top to bottom (the server's
   // group first, D211), into the open section (Feeds: its head, the find box, then the list's captions and
   // rows in order). The page's heading takes the focus only by script
   // (tabindex -1), and the inert "Untagged" caption is no tab stop. Shift+Tab
   // walks the same way back.
   it("Settings' Tab order runs from the header through the section list into the open section", async () => {
      const [page, close] = await openPage(browser, baseUrl, { viewport: { width: 1280, height: 800 }, wait: waitList })
      try {
         await openSettings(page, "feeds")
         const FEEDS = 'dialog.srr-settings[open] .srr-settings-section[data-section="feeds"]'
         await page.waitForSelector(`${FEEDS} a.srr-manage-row[data-value="1"]`)
         const active = () =>
            page.evaluate(() => {
               const a = document.activeElement as HTMLElement | null
               if (a === null) return null
               const key = a.dataset.section ?? a.dataset.value ?? a.textContent?.trim() ?? ""
               return `${a.className}|${key}`
            })
         await page.focus("dialog.srr-settings .srr-settings-done")
         expect(await active()).toBe("srr-settings-done|Back to reading")
         const forward = [
            "srr-settings-row|feeds",
            "srr-settings-row|categories",
            "srr-settings-row|recipes",
            "srr-settings-row|store",
            "srr-settings-row|config",
            "srr-settings-row|reading",
            "srr-settings-row|shortcuts",
            "btn srr-feeds-fetchall|Fetch all…",
            "btn primary srr-feeds-add|Add feed…",
            "srr-feeds-find|",
            "srr-tag-header srr-manage-caption|world",
            "srr-tag-item srr-feed-row srr-manage-row|0",
            "srr-feed-row srr-manage-row|1",
         ]
         for (const want of forward) {
            await page.keyboard.press("Tab")
            expect(await active(), `Tab to ${want}`).toBe(want)
         }
         const backward = [
            "srr-tag-item srr-feed-row srr-manage-row|0",
            "srr-tag-header srr-manage-caption|world",
            "srr-feeds-find|",
            "btn primary srr-feeds-add|Add feed…",
            "btn srr-feeds-fetchall|Fetch all…",
            "srr-settings-row|shortcuts",
         ]
         await page.keyboard.down("Shift")
         for (const want of backward) {
            await page.keyboard.press("Tab")
            expect(await active(), `Shift+Tab to ${want}`).toBe(want)
         }
         await page.keyboard.up("Shift")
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

   // Settings › Reading (D206): JS-built like Shortcuts, and its
   // segmented controls are visually-folded radios whose names and grouping
   // (fieldset/legend) only an automated pass reviews. Opened through the
   // settings menu's Settings…, the way a user reaches it.
   it("Settings › Reading has no serious/critical violations", async () => {
      const [page, close] = await open()
      try {
         await openSettings(page, "reading")
         await page.waitForSelector('dialog.srr-settings[open] .srr-settings-section[data-section="reading"] fieldset')
         await audit(page, "settings page (reading)")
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

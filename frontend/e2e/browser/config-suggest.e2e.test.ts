// The configuration editor's suggestions (D214), driven through the real Settings ›
// Configuration, where config.ts mounts the popup over its folding editor with the generated schema and
// steps, on Chrome's own keyboard: typing `- #st` in a pipe offers #strip, and Enter writes it quoted with
// the caret before the closing quote, one undo step; the list sits below the caret's row (above it at
// the box's bottom edge) and shows at most 8 rows; with the popup closed, Enter and Tab are the
// editing keys' (config-keys.ts, D216: a line break at the line's indentation, an
// indentation) and Escape is the page's (it asks "Discard your changes?" for edited text), while
// Escape on the open popup closes it alone; typing a new tag where the document's tags match opens it
// with no active option, so Enter is still a line break until ↓ picks one; a feed offer's long URL is cut
// with an ellipsis and its id · title stays visible beside it, and typing part of a title finds the feed;
// a key's doc is the card's, unseen in its row but in the option's accessible name (D217);
// and its text reads at >=4.5:1 in light, dark and both high-contrast themes (emulated: the design
// harness has no Configuration state).
//
// The section's document is replaced by each case's through the box (a whole-value input, which the
// editor diffs and applies as one edit, with every fold open first).
import type { Browser, Page } from "puppeteer"
import { afterAll, beforeAll, describe, expect, it } from "vitest"

import { startDrr, type DrrServe } from "../drr-serve"
import { nItems, rssFeed } from "../fixtures"
import { feedServer, type FeedServer } from "../harness"
import { BOX, CONFIG, chord, clickConfigButton, marginDrawn } from "./config-kit"
import { launchBrowser, waitList } from "./helpers"
import { frames, openPage, openSettings } from "./kit"

const PAGE = "dialog.srr-settings[open]"
const LIST = `${CONFIG} ul.srr-config-suggest`

const DOC = [
   "version: 1",
   "recipes:",
   "  default:",
   "    pipe:",
   "      - '#strip'",
   "transforms:",
   "  deals: |",
   "    use: rewrite",
   "feeds:",
   "  - id: 0",
   "    title: Alpha",
   "    url: https://a.example.com/rss",
   "    tag: english",
   "    pipe:",
   "    - '#strip'",
   "",
].join("\n")

// The section's document replaced by `text`: every fold opened, then the box's whole value set and
// one input sent, as a browser's edit.
async function setText(p: Page, text: string): Promise<void> {
   await clickConfigButton(p, "Expand all")
   await p.$eval(
      BOX,
      (e, t) => {
         const box = e as HTMLTextAreaElement
         box.value = t
         box.dispatchEvent(new Event("input", { bubbles: true }))
         box.scrollTop = 0
         box.scrollLeft = 0
      },
      text,
   )
   await frames(p)
   expect(await p.$eval(BOX, (e) => (e as HTMLTextAreaElement).value)).toBe(text)
}

// The focus in the box with the caret at the end of its last line that is `line`.
const endOf = (p: Page, line: string) =>
   p.$eval(
      BOX,
      (e, l) => {
         const box = e as HTMLTextAreaElement
         const i = ("\n" + box.value).lastIndexOf("\n" + l + "\n")
         if (i < 0) throw new Error(`the box has no line "${l}"`)
         box.focus()
         box.setSelectionRange(i + l.length, i + l.length)
      },
      line,
   )
// The box's line at the caret, the caret marked ‸.
const caretLine = (p: Page) =>
   p.$eval(BOX, (e) => {
      const box = e as HTMLTextAreaElement
      const v = box.value
      const at = box.selectionEnd
      const a = v.lastIndexOf("\n", at - 1) + 1
      const b = v.indexOf("\n", at)
      return v.slice(a, at) + "‸" + v.slice(at, b < 0 ? v.length : b)
   })
const shown = async (p: Page) => (await p.$(`${LIST}:not([hidden])`)) !== null
const labels = (p: Page) =>
   p.$$eval(`${LIST} [role="option"] .srr-config-suggest-label`, (ls) => ls.map((l) => l.textContent))

describe("browser: the configuration editor's suggestions (D214)", () => {
   let d: DrrServe
   let feeds: FeedServer
   let browser: Browser

   beforeAll(async () => {
      d = await startDrr()
      feeds = await feedServer({ "/a.xml": rssFeed("Alpha", nItems(2, "a")) })
      await d.drr("feed", "add", "-t", "Alpha", "-u", `${feeds.url}/a.xml`)
      await d.drr("fetch", "-i", "0")
      browser = await launchBrowser()
   })

   afterAll(async () => {
      await browser?.close()
      await d?.stop()
      await feeds?.close()
   })

   // Settings › Configuration open on a desktop, holding `text`.
   const openConfig = async (text = DOC): Promise<[Page, () => Promise<void>]> => {
      const [page, close] = await openPage(browser, d.baseUrl, {
         viewport: { width: 1280, height: 800 },
         wait: waitList,
      })
      await openSettings(page, "config")
      await marginDrawn(page)
      await setText(page, text)
      return [page, close]
   }

   it("typing - #st in a pipe offers #strip, and Enter writes it quoted with the caret before '", async () => {
      const [page, close] = await openConfig()
      try {
         await endOf(page, "    - '#strip'")
         // Enter continues the list (D216).
         await page.keyboard.press("Enter")
         expect(await caretLine(page)).toBe("    - ‸")
         expect(await shown(page)).toBe(false)
         await page.keyboard.type("#st")
         await page.waitForSelector(`${LIST}:not([hidden])`)
         expect(await labels(page)).toEqual(["#strip"])
         // The box points at the active option of the listbox it controls.
         const aria = await page.$eval(BOX, (e) => ({
            expanded: e.getAttribute("aria-expanded"),
            controls: e.getAttribute("aria-controls"),
            active: e.getAttribute("aria-activedescendant"),
         }))
         const list = await page.$eval(LIST, (e) => ({ id: e.id, role: e.getAttribute("role") }))
         expect(list.role).toBe("listbox")
         expect(aria.expanded).toBe("true")
         expect(aria.controls).toBe(list.id)
         expect(await page.$eval(`#${aria.active}`, (e) => [e.getAttribute("role"), e.textContent])).toEqual([
            "option",
            expect.stringMatching(/^#strip/),
         ])
         await page.keyboard.press("Enter")
         expect(await caretLine(page)).toBe("    - '#strip ‸'")
         expect(await shown(page)).toBe(false)
         expect(await page.$eval(BOX, (e) => e.getAttribute("aria-expanded"))).toBe("false")
         // One undo step takes it back to what was typed.
         await chord(page, ["Control"], "KeyZ")
         expect(await caretLine(page)).toBe("    - #st‸")
      } finally {
         await close()
      }
   })

   it("the list sits under the caret's row, shows at most 8 rows, and opens above it at the bottom edge", async () => {
      // Many feeds, so the last line is at the box's bottom edge once the caret is there.
      const many = [DOC.trimEnd()]
      for (let i = 1; i < 60; i++)
         many.push(`  - id: ${i}`, `    title: Feed ${i}`, `    url: https://f${i}.example.com/rss`, "    pipe:")
      const [page, close] = await openConfig(many.join("\n") + "\n    - '#strip'\n")
      try {
         // Near the top: below the caret's row.
         await endOf(page, "      - '#strip'")
         await page.keyboard.press("Enter")
         await page.keyboard.type("#")
         await page.waitForSelector(`${LIST}:not([hidden])`)
         const geo = () =>
            page.evaluate(
               (l, b, c) => {
                  const list = document.querySelector<HTMLElement>(l)!
                  const rows = [...list.querySelectorAll<HTMLElement>('[role="option"]')]
                  const active = list.querySelector<HTMLElement>('[aria-selected="true"]')!
                  // The caret's row, read off the margin: the row whose line the caret is on.
                  const box = document.querySelector<HTMLTextAreaElement>(b)!
                  const row = box.value.slice(0, box.selectionEnd).split("\n").length - 1
                  const m = document.querySelector(`${c} .srr-config-row[data-row="${row}"]`)!.getBoundingClientRect()
                  return {
                     list: list.getBoundingClientRect().toJSON() as DOMRect,
                     rowH: rows[0].getBoundingClientRect().height,
                     n: rows.length,
                     client: list.clientHeight,
                     scroll: list.scrollHeight,
                     active: active.getBoundingClientRect().toJSON() as DOMRect,
                     caret: { top: m.top, bottom: m.bottom },
                     box: box.getBoundingClientRect().toJSON() as DOMRect,
                  }
               },
               LIST,
               BOX,
               CONFIG,
            )
         let g = await geo()
         expect(g.n).toBeGreaterThan(8)
         expect(Math.abs(g.list.top - g.caret.bottom)).toBeLessThanOrEqual(1)
         // Eight rows show (within the list's padding and border), the rest scroll.
         expect(g.client).toBeGreaterThanOrEqual(8 * g.rowH - 1)
         expect(g.client).toBeLessThan(9 * g.rowH)
         expect(g.scroll).toBeGreaterThan(g.client)
         // ↑ from the first wraps to the last, scrolled into the list's view.
         await page.keyboard.press("ArrowUp")
         g = await geo()
         expect(g.active.top).toBeGreaterThanOrEqual(g.list.top)
         expect(g.active.bottom).toBeLessThanOrEqual(g.list.bottom)
         await page.keyboard.press("Escape")
         expect(await shown(page)).toBe(false)

         // At the bottom edge: above the caret's row, inside the box.
         await endOf(page, "    - '#strip'")
         await page.keyboard.press("Enter")
         await page.keyboard.type("#")
         await page.waitForSelector(`${LIST}:not([hidden])`)
         g = await geo()
         expect(g.caret.bottom).toBeGreaterThan(g.box.bottom - 3 * g.rowH)
         expect(Math.abs(g.list.bottom - g.caret.top)).toBeLessThanOrEqual(1)
         expect(g.list.top).toBeGreaterThanOrEqual(g.box.top)
      } finally {
         await close()
      }
   })

   it("closed popup leaves Enter Tab Escape to the editor and the page", async () => {
      const [page, close] = await openConfig()
      try {
         // A title takes any text: typing offers nothing.
         await endOf(page, "    title: Alpha")
         await page.keyboard.type("x")
         expect(await shown(page)).toBe(false)
         // Enter is a line break, at the line's indentation (D216).
         await page.keyboard.press("Enter")
         expect(await page.$eval(BOX, (e) => (e as HTMLTextAreaElement).value)).toContain(
            "    title: Alphax\n    \n    url: ",
         )
         // Tab indents, the focus kept in the box.
         await page.keyboard.press("Tab")
         expect(await caretLine(page)).toBe("      ‸")
         expect(await page.evaluate((b) => document.activeElement === document.querySelector(b), BOX)).toBe(true)
         // Escape is the page's: the text is edited, so it asks first.
         await endOf(page, "    title: Alphax")
         await page.keyboard.press("Escape")
         await page.waitForSelector(`${CONFIG} .srr-config-discard:not([hidden])`)
         await clickConfigButton(page, "Keep editing")
         await page.waitForSelector(`${CONFIG} .srr-config-discard`, { hidden: true })

         // Escape on the open popup closes it alone: no question, the page stays.
         await endOf(page, "    tag: english")
         await page.keyboard.press("Enter")
         await page.keyboard.type("re")
         await page.waitForSelector(`${LIST}:not([hidden])`)
         expect(await labels(page)).toContain("recipe")
         await page.keyboard.press("Escape")
         expect(await shown(page)).toBe(false)
         await frames(page)
         expect(await page.$(`${CONFIG} .srr-config-discard:not([hidden])`)).toBeNull()
         expect(await page.$eval(PAGE, (e) => (e as HTMLDialogElement).open)).toBe(true)
         expect(await caretLine(page)).toBe("    re‸")
         // Tab on the open popup takes the offer: the focus stays.
         await page.keyboard.type("c")
         await page.waitForSelector(`${LIST}:not([hidden])`)
         await page.keyboard.press("Tab")
         expect(await caretLine(page)).toBe("    recipe: ‸")
         expect(await page.evaluate((b) => document.activeElement === document.querySelector(b), BOX)).toBe(true)
         // A value nothing offers: Enter is a line break again.
         await page.keyboard.type("x")
         expect(await shown(page)).toBe(false)
         await page.keyboard.press("Enter")
         expect(await page.$eval(BOX, (e) => (e as HTMLTextAreaElement).value)).toContain("    recipe: x\n    \n")
      } finally {
         await close()
      }
   })

   it("a new tag where the document's tags match: Enter is a line break until ↓ picks one", async () => {
      // Two more feeds tagged ai/agents and email, and a new one whose tag is being written.
      const more = [
         DOC.trimEnd(),
         "  - title: Beta",
         "    url: https://b.example.com/rss",
         "    tag: ai/agents",
         "  - title: Gamma",
         "    url: https://c.example.com/rss",
         "    tag: email",
         "  - title: Delta",
         "    url: https://d.example.com/rss",
         "    tag:",
         "",
      ]
      const [page, close] = await openConfig(more.join("\n"))
      try {
         await endOf(page, "    tag:")
         await page.keyboard.type(" ai")
         await page.waitForSelector(`${LIST}:not([hidden])`)
         expect(await labels(page)).toEqual(["ai/agents", "email"])
         // Nothing is picked: no active option, so Enter is the editor's and writes the tag typed.
         expect(await page.$(`${LIST} [aria-selected="true"]`)).toBeNull()
         expect(await page.$eval(BOX, (e) => e.hasAttribute("aria-activedescendant"))).toBe(false)
         await page.keyboard.press("Enter")
         expect(await shown(page)).toBe(false)
         expect(await page.$eval(BOX, (e) => (e as HTMLTextAreaElement).value)).toContain("    tag: ai\n    \n")
         // ↓ picks the first, and Enter takes it then: the line break undone first, one step.
         await chord(page, ["Control"], "KeyZ")
         expect(await caretLine(page)).toBe("    tag: ai‸")
         await page.keyboard.type("/")
         await page.waitForSelector(`${LIST}:not([hidden])`)
         expect(await labels(page)).toEqual(["ai/agents"])
         await page.keyboard.press("ArrowDown")
         expect(await page.$eval(BOX, (e) => e.getAttribute("aria-activedescendant"))).toMatch(/-0$/)
         await page.keyboard.press("Enter")
         expect(await caretLine(page)).toBe("    tag: ai/agents‸")
      } finally {
         await close()
      }
   })

   it("a feed offer's id · title stays visible beside a long URL, a title finds it, and a key's doc is unseen", async () => {
      // A channel feed's URL runs past the list's width.
      const long = "https://videos.example.com/feeds/videos.xml?channel_id=UC0123456789abcdefghijkl"
      const doc = [
         "version: 1",
         "categories:",
         "  - path: Tech",
         "    feeds:",
         "      - https://a.example.com/rss",
         "feeds:",
         "  - id: 0",
         "    title: Alpha",
         "    url: https://a.example.com/rss",
         "  - id: 7",
         "    title: Hacker News",
         `    url: ${long}`,
         "",
      ]
      const [page, close] = await openConfig(doc.join("\n"))
      // The one row's label and detail: their boxes, and whether each shows its whole text.
      const row = () =>
         page.$eval(LIST, (l) => {
            const opts = l.querySelectorAll('[role="option"]')
            const r = opts[opts.length - 1]
            const part = (cls: string) => {
               const e = r.querySelector<HTMLElement>(`.srr-config-suggest-${cls}`)!
               const b = e.getBoundingClientRect()
               return { left: b.left, right: b.right, width: b.width, cut: e.scrollWidth > e.clientWidth + 1 }
            }
            const label = r.querySelector<HTMLElement>(".srr-config-suggest-label")!
            return {
               n: opts.length,
               list: l.getBoundingClientRect().right,
               label: part("label"),
               detail: part("detail"),
               text: r.querySelector(".srr-config-suggest-detail")!.textContent,
               ellipsis: getComputedStyle(label).textOverflow,
            }
         })
      try {
         await endOf(page, "      - https://a.example.com/rss")
         // Enter continues the list (D216).
         await page.keyboard.press("Enter")
         await page.keyboard.type("https://vid")
         await page.waitForSelector(`${LIST}:not([hidden])`)
         let g = await row()
         expect(g.n).toBe(1)
         expect(g.text).toBe("7 · Hacker News")
         // The URL is cut with an ellipsis; the detail shows whole, inside the list, right of it.
         expect(g.label.cut).toBe(true)
         expect(g.ellipsis).toBe("ellipsis")
         expect(g.detail.cut).toBe(false)
         expect(g.detail.width).toBeGreaterThan(0)
         expect(g.detail.left).toBeGreaterThanOrEqual(g.label.right)
         expect(g.detail.right).toBeLessThanOrEqual(g.list)
         // Part of a title finds the feed, though its URL does not hold it.
         for (let i = 0; i < "https://vid".length; i++) await page.keyboard.press("Backspace")
         await page.keyboard.type("hacker")
         await page.waitForSelector(`${LIST}:not([hidden])`)
         expect(await labels(page)).toEqual([long])
         g = await row()
         expect(g.detail.cut).toBe(false)
         await page.keyboard.press("Enter")
         expect(await caretLine(page)).toBe(`      - ${long}‸`)
         // A key's doc is the card's, beside the list: its row draws the name alone, no detail, and
         // keeps the doc, unseen, in the option's accessible name (D217).
         await endOf(page, "    title: Hacker News")
         await page.keyboard.press("Enter")
         await page.keyboard.type("exp")
         await page.waitForSelector(`${LIST}:not([hidden])`)
         const key = await page.$eval(LIST, (l) => {
            const o = l.querySelector<HTMLElement>('[role="option"]')!
            const label = o.querySelector<HTMLElement>(".srr-config-suggest-label")!
            const doc = o.querySelector<HTMLElement>(".srr-config-suggest-doc")!
            const b = doc.getBoundingClientRect()
            return {
               detail: o.querySelector(".srr-config-suggest-detail") !== null,
               doc: doc.textContent!,
               seen: b.width > 1 || b.height > 1 || getComputedStyle(doc).clipPath === "none",
               labelCut: label.scrollWidth > label.clientWidth + 1,
            }
         })
         expect(key.detail).toBe(false)
         expect(key.doc.length).toBeGreaterThan(0)
         expect(key.seen).toBe(false)
         expect(key.labelCut).toBe(false)
         const option = (await page.$(`${LIST} [role="option"]`))!
         const ax = await page.accessibility.snapshot({ root: option, interestingOnly: false })
         expect(ax?.name).toBe(`expire_days ${key.doc}`)
      } finally {
         await close()
      }
   })

   it("its text reads at >=4.5:1 in light, dark and high contrast", async () => {
      const [page, close] = await openConfig(
         [
            "version: 1",
            "categories:",
            "  - path: Tech",
            "    feeds:",
            "      - https://a.example.com/rss",
            "feeds:",
            "  - id: 0",
            "    title: Alpha",
            "    url: https://a.example.com/rss",
            "  - id: 7",
            "    title: Beta",
            "    url: https://b.example.com/rss",
            "",
         ].join("\n"),
      )
      try {
         // Feed offers, each with its id and title as detail (a key's doc is not drawn: D217).
         await endOf(page, "      - https://a.example.com/rss")
         await page.keyboard.press("Enter")
         await page.keyboard.type("https")
         await page.waitForSelector(`${LIST}:not([hidden])`)
         expect(await labels(page)).toHaveLength(2)
         const colors = () =>
            page.evaluate((l) => {
               const c = document.createElement("canvas").getContext("2d")!
               // A color as sRGB bytes, painted over `under` (a see-through tint composited on it).
               const rgb = (color: string, under?: string): number[] => {
                  c.clearRect(0, 0, 1, 1)
                  if (under) {
                     c.fillStyle = under
                     c.fillRect(0, 0, 1, 1)
                  }
                  c.fillStyle = color
                  c.fillRect(0, 0, 1, 1)
                  return [...c.getImageData(0, 0, 1, 1).data.slice(0, 3)]
               }
               const list = document.querySelector<HTMLElement>(l)!
               const bg = getComputedStyle(list).backgroundColor
               const rows = [...list.querySelectorAll<HTMLElement>('[role="option"]')]
               const on = rows.find((r) => r.getAttribute("aria-selected") === "true")!
               const off = rows.find((r) => r.getAttribute("aria-selected") === "false")!
               const ink = (r: HTMLElement, cls: string) =>
                  rgb(getComputedStyle(r.querySelector(`.srr-config-suggest-${cls}`)!).color)
               return {
                  bg: rgb(bg),
                  activeBg: rgb(getComputedStyle(on).backgroundColor, bg),
                  label: ink(off, "label"),
                  detail: ink(off, "detail"),
                  activeLabel: ink(on, "label"),
                  activeDetail: ink(on, "detail"),
               }
            }, LIST)
         const lum = (rgb: number[]) => {
            const [r, g, b] = rgb.map((v) => {
               const x = v / 255
               return x <= 0.04045 ? x / 12.92 : ((x + 0.055) / 1.055) ** 2.4
            })
            return 0.2126 * r + 0.7152 * g + 0.0722 * b
         }
         const ratio = (a: number[], b: number[]) => {
            const [x, y] = [lum(a), lum(b)].sort((p, q) => q - p)
            return (x + 0.05) / (y + 0.05)
         }
         const seen: number[][] = []
         for (const [scheme, contrast] of [
            ["light", "no-preference"],
            ["dark", "no-preference"],
            ["light", "more"],
            ["dark", "more"],
         ] as const) {
            const theme = `${scheme}/${contrast}`
            await page.emulateMediaFeatures([
               { name: "prefers-color-scheme", value: scheme },
               { name: "prefers-contrast", value: contrast },
            ])
            await frames(page)
            const t = await colors()
            seen.push(t.bg)
            expect(ratio(t.label, t.bg), `${theme} label`).toBeGreaterThanOrEqual(4.5)
            expect(ratio(t.detail, t.bg), `${theme} detail`).toBeGreaterThanOrEqual(4.5)
            expect(ratio(t.activeLabel, t.activeBg), `${theme} active label`).toBeGreaterThanOrEqual(4.5)
            expect(ratio(t.activeDetail, t.activeBg), `${theme} active detail`).toBeGreaterThanOrEqual(4.5)
            // The active row stands out from the others.
            expect(t.activeBg, theme).not.toEqual(t.bg)
         }
         expect(seen[1]).not.toEqual(seen[0])
      } finally {
         await close()
      }
   })
})

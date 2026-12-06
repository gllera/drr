// The configuration editor's documentation card (D214), driven through the real Settings ›
// Configuration, where config.ts mounts the card over its folding editor with the generated schema and
// steps and hands it the popup's highlighted offer, on Chrome's own mouse and keyboard: resting the
// pointer on expire_days shows its kind and its doc from the generated table, inside the box and clear
// of its word and of the caret's row (the caret on the next line, so the card goes above the word), and
// the box describes itself by it; moving off the word hides it, and the space past a line's end, the
// margin and a folded line's ⋯ hint show nothing; Ctrl+Shift+Space shows the step's card at the caret,
// under its row, and a key hides it; Escape on a keyboard or hover card hides it and Settings stays, with
// nothing asked, while Escape with no card is the page's as before; with the popup open, the card sits
// beside the list, inside the box and off the caret's row, and follows the highlighted offer until the
// popup closes.
//
// The section's document is replaced by each case's through the box (a whole-value input, which the
// editor diffs and applies as one edit, with every fold open first). A word's place on screen is read
// off its painted row (config-paint.ts), which sits on the box's glyphs to half a pixel.
import type { Browser, Page } from "puppeteer"
import { afterAll, beforeAll, describe, expect, it } from "vitest"

import { CONFIG_SCHEMA, CONFIG_STEPS } from "../../src/js/config-schema.gen"
import { nodeAt } from "../../src/js/manage/config-schema"
import { startDrr, type DrrServe } from "../drr-serve"
import { nItems, rssFeed } from "../fixtures"
import { feedServer, type FeedServer } from "../harness"
import { BOX, CONFIG, chord, clickConfigButton, marginDrawn } from "./config-kit"
import { launchBrowser, waitList } from "./helpers"
import { frames, openPage, openSettings, sleep } from "./kit"

const PAGE = "dialog.srr-settings[open]"
const CARD = `${CONFIG} .srr-config-card`
const LIST = `${CONFIG} ul.srr-config-suggest`
// Longer than the hover delay (500 ms), for a rest that must show nothing.
const PAST_REST = 900

const LINES = [
   "version: 1",
   "recipes:",
   "  default:",
   "    pipe:",
   "      - '#strip'",
   "feeds:",
   "  - id: 0",
   "    title: Alpha",
   "    url: https://a.example.com/rss",
   "    expire_days: 30",
   "    tag: english",
   "    pipe:",
   "    - '#strip'",
   "",
]
const DOC = LINES.join("\n")
const feedDoc = (k: string) => nodeAt(CONFIG_SCHEMA, ["feeds", 0, k])?.doc
const feedNode = (k: string) => nodeAt(CONFIG_SCHEMA, ["feeds", 0, k])!
const stepDoc = (name: string) => CONFIG_STEPS.find((s) => s.name === name)!

// A transform's spec, for the tall-card case: the caret ends on `f` on the last line, where Ctrl+Space
// offers the spec's keys that start with it.
const SPEC_LINES = ["version: 1", "transforms:", "  deals: |", "    use: rewrite", "    f", "feeds:", ""]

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

// The focus in the box with the caret at character `at` of the first `word` on 0-based line l (every
// line shown).
const caretIn = (p: Page, l: number, word: string, at: number) =>
   p.$eval(
      BOX,
      (e, o) => {
         const box = e as HTMLTextAreaElement
         box.focus()
         box.setSelectionRange(o, o)
      },
      LINES.slice(0, l).join("\n").length + (l > 0 ? 1 : 0) + LINES[l].indexOf(word) + at,
   )

interface Box {
   left: number
   right: number
   top: number
   bottom: number
}
// The viewport box of the first `word` on 0-based line l, as painted.
const wordBox = (p: Page, l: number, word: string) =>
   p.evaluate(
      (s, line, w) => {
         const row = document.querySelector(`${s} .srr-config-paint-row[data-line="${line + 1}"]`)
         if (row === null) throw new Error(`line ${line} is not painted`)
         const at = row.textContent!.indexOf(w)
         if (at < 0) throw new Error(`line ${line} has no "${w}"`)
         const r = document.createRange()
         const walk = document.createTreeWalker(row, NodeFilter.SHOW_TEXT)
         let o = 0
         let started = false
         for (let n = walk.nextNode(); n !== null; n = walk.nextNode()) {
            const t = n as Text
            if (!started && at < o + t.length) {
               r.setStart(t, at - o)
               started = true
            }
            if (started && at + w.length <= o + t.length) {
               r.setEnd(t, at + w.length - o)
               break
            }
            o += t.length
         }
         const q = r.getBoundingClientRect()
         return { left: q.left, right: q.right, top: q.top, bottom: q.bottom }
      },
      CONFIG,
      l,
      word,
   )
const mid = (b: Box): [number, number] => [(b.left + b.right) / 2, (b.top + b.bottom) / 2]

// The card (null while hidden), the box's client area, the caret's row (off the margin: the row whose
// line the caret is on) and the box's description ids.
const look = (p: Page) =>
   p.evaluate(
      (c, b, s) => {
         const card = document.querySelector<HTMLElement>(c)!
         const box = document.querySelector<HTMLTextAreaElement>(b)!
         const r = box.getBoundingClientRect()
         const left = r.left + box.clientLeft
         const top = r.top + box.clientTop
         const row = box.value.slice(0, box.selectionEnd).split("\n").length - 1
         const m = document.querySelector(`${s} .srr-config-row[data-row="${row}"]`)!.getBoundingClientRect()
         const text = (cls: string) => card.querySelector(`.srr-config-card-${cls}`)?.textContent ?? null
         return {
            card: card.hidden ? null : (card.getBoundingClientRect().toJSON() as DOMRect),
            id: card.id,
            role: card.getAttribute("role"),
            name: text("name"),
            kind: text("kind"),
            doc: text("doc"),
            view: { left, top, right: left + box.clientWidth, bottom: top + box.clientHeight },
            caret: { left: m.left, right: m.right, top: m.top, bottom: m.bottom },
            described: (box.getAttribute("aria-describedby") ?? "").split(" "),
         }
      },
      CARD,
      BOX,
      CONFIG,
   )
// A labelled line's text (null while the card has none of that class).
const lineText = (p: Page, cls: string) =>
   p.evaluate((c, k) => document.querySelector(`${c} .srr-config-card-${k}`)?.textContent ?? null, CARD, cls)
const hidden = async (p: Page) => (await look(p)).card === null
// a lies inside b, and a and b do not overlap vertically or horizontally (half a pixel of rounding).
const within = (a: Box, b: Box) =>
   a.left >= b.left - 0.5 && a.right <= b.right + 0.5 && a.top >= b.top - 0.5 && a.bottom <= b.bottom + 0.5
const apartV = (a: Box, b: Box) => a.bottom <= b.top + 0.5 || a.top >= b.bottom - 0.5
const apartH = (a: Box, b: Box) => a.right <= b.left + 0.5 || a.left >= b.right - 0.5

describe("browser: the configuration editor's documentation card (D214)", () => {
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

   it("hovering expire_days shows its doc from the table, inside the box and never over the caret's line", async () => {
      const [page, close] = await openConfig()
      try {
         // The caret on the line under expire_days: a card under its word would cover the caret's line.
         await caretIn(page, 10, "english", 0)
         const word = await wordBox(page, 9, "expire_days")
         await page.mouse.move(...mid(word))
         await page.waitForSelector(`${CARD}:not([hidden])`, { timeout: 3_000 })
         const g = await look(page)
         expect(g.role).toBe("tooltip")
         expect(g.name).toBe("expire_days")
         expect(g.kind).toBe("whole number")
         expect(g.doc).toBe(feedDoc("expire_days"))
         expect(g.doc).toMatch(/\S/)
         // Its labelled lines (D218): the text from the generated schema, the label in the
         // secondary ink and the value in the primary.
         const expire = feedNode("expire_days")
         expect(expire.default).toMatch(/\S/)
         expect(expire.limits).toMatch(/\S/)
         expect(await lineText(page, "default")).toBe(`Default: ${expire.default}`)
         expect(await lineText(page, "limits")).toBe(`Limits: ${expire.limits}`)
         const ink = await page.evaluate((c) => {
            const line = document.querySelector(`${c} .srr-config-card-default`)!
            const label = getComputedStyle(line.querySelector(".srr-config-card-label")!).color
            return { label, line: getComputedStyle(line).color }
         }, CARD)
         expect(ink.label).not.toBe(ink.line)
         expect(within(g.card!, g.view), "inside the box").toBe(true)
         expect(apartV(g.card!, g.caret), "off the caret's line").toBe(true)
         expect(apartV(g.card!, word), "off its word").toBe(true)
         // Above its word: the caret's line is under it.
         expect(g.card!.bottom).toBeLessThanOrEqual(word.top + 0.5)
         expect(g.described).toContain(g.id)
         expect(g.described).toHaveLength(2)

         // Moving off the word (onto its value) hides it.
         const value = await wordBox(page, 9, "30")
         await page.mouse.move(...mid(value))
         await page.waitForSelector(CARD, { hidden: true })
         expect((await look(page)).described).not.toContain(g.id)
      } finally {
         await close()
      }
   })

   it("past a line's end, the margin and a folded line's ⋯ hint show nothing", async () => {
      const [page, close] = await openConfig()
      try {
         const end = await wordBox(page, 9, "30")
         await page.mouse.move(end.right + 40, (end.top + end.bottom) / 2)
         await sleep(PAST_REST)
         expect(await hidden(page)).toBe(true)
         // The margin row of the same line.
         const num = await page.$eval(`${CONFIG} .srr-config-row[data-line="10"]`, (e) => {
            const r = e.getBoundingClientRect()
            return [r.left + r.width / 2, r.top + r.height / 2] as [number, number]
         })
         await page.mouse.move(...num)
         await sleep(PAST_REST)
         expect(await hidden(page)).toBe(true)
         // Every block folded: the feeds' ⋯ hint, after its line's key.
         await clickConfigButton(page, "Collapse all")
         await frames(page)
         const hint = await page.$eval(`${CONFIG} .srr-config-fold-hint`, (e) => {
            const r = e.getBoundingClientRect()
            return [r.left + r.width / 2, r.top + r.height / 2] as [number, number]
         })
         await page.mouse.move(...hint)
         await sleep(PAST_REST)
         expect(await hidden(page)).toBe(true)
         // A key beside them does show (the rest works here).
         const key = await wordBox(page, 0, "version")
         await page.mouse.move(...mid(key))
         await page.waitForSelector(`${CARD}:not([hidden])`, { timeout: 3_000 })
      } finally {
         await close()
      }
   })

   it("Ctrl+Shift+Space shows the step's card at the caret, under its row; a key hides it", async () => {
      const [page, close] = await openConfig()
      try {
         await caretIn(page, 4, "#strip", 3)
         await chord(page, ["Control", "Shift"], "Space")
         await page.waitForSelector(`${CARD}:not([hidden])`, { timeout: 3_000 })
         const g = await look(page)
         expect(g.name).toBe("#strip")
         expect(g.doc).toBe(CONFIG_STEPS.find((s) => s.name === "#strip")!.doc)
         expect(within(g.card!, g.view), "inside the box").toBe(true)
         expect(g.card!.top).toBeGreaterThanOrEqual(g.caret.bottom - 0.5)
         // The chord typed nothing.
         expect(await page.$eval(BOX, (e) => (e as HTMLTextAreaElement).value)).toBe(DOC)
         await page.keyboard.press("End")
         await page.waitForSelector(CARD, { hidden: true })
      } finally {
         await close()
      }
   })

   it("Escape on a card hides it and stays in Settings; with none, Escape is the page's", async () => {
      const [page, close] = await openConfig()
      const settingsOpen = () => page.evaluate((s) => document.querySelector(s) !== null, PAGE)
      const asked = async () => (await page.$(`${CONFIG} .srr-config-discard:not([hidden])`)) !== null
      try {
         // A keyboard card, then Escape: the card goes, the page stays and asks nothing.
         await caretIn(page, 4, "#strip", 3)
         await chord(page, ["Control", "Shift"], "Space")
         await page.waitForSelector(`${CARD}:not([hidden])`, { timeout: 3_000 })
         await page.keyboard.press("Escape")
         await page.waitForSelector(CARD, { hidden: true })
         await frames(page)
         expect(await settingsOpen()).toBe(true)
         expect(await asked()).toBe(false)
         // A hover card, the same.
         await page.mouse.move(...mid(await wordBox(page, 9, "expire_days")))
         await page.waitForSelector(`${CARD}:not([hidden])`, { timeout: 3_000 })
         await page.keyboard.press("Escape")
         await page.waitForSelector(CARD, { hidden: true })
         await frames(page)
         expect(await settingsOpen()).toBe(true)
         expect(await asked()).toBe(false)
         // No card: Escape is the page's, as before (the text is edited, so it asks first).
         await page.keyboard.press("Escape")
         await page.waitForSelector(`${CONFIG} .srr-config-discard:not([hidden])`)
         await clickConfigButton(page, "Keep editing")
         expect(await settingsOpen()).toBe(true)
      } finally {
         await close()
      }
   })

   it("with the popup open, the card follows the highlighted suggestion, beside the list", async () => {
      const [page, close] = await openConfig()
      try {
         await caretIn(page, 7, "Alpha", 5)
         // Enter keeps the line's indentation (D216).
         await page.keyboard.press("Enter")
         await page.keyboard.type("e")
         await page.waitForSelector(`${LIST}:not([hidden])`)
         const at = () =>
            page.evaluate((l) => {
               const list = document.querySelector<HTMLElement>(l)!
               const active = list.querySelector('[aria-selected="true"] .srr-config-suggest-label')!.textContent
               return { list: list.getBoundingClientRect().toJSON() as DOMRect, active }
            }, LIST)
         let a = await at()
         let g = await look(page)
         expect(g.name).toBe(a.active)
         expect(g.doc).toBe(feedDoc(a.active!))
         expect(within(g.card!, g.view), "inside the box").toBe(true)
         expect(apartH(g.card!, a.list), "beside the list").toBe(true)
         expect(apartV(g.card!, g.caret), "off the caret's line").toBe(true)
         expect(g.described).toContain(g.id)

         const first = a.active
         await page.keyboard.press("ArrowDown")
         a = await at()
         expect(a.active).not.toBe(first)
         g = await look(page)
         expect(g.name).toBe(a.active)
         expect(g.doc).toBe(feedDoc(a.active!))
         expect(apartH(g.card!, a.list), "beside the list").toBe(true)

         await page.keyboard.press("Escape")
         await page.waitForSelector(`${LIST}`, { hidden: true })
         expect(await hidden(page)).toBe(true)
      } finally {
         await close()
      }
   })

   it("a step's card shows its parameters and its example in the monospace font", async () => {
      const [page, close] = await openConfig()
      try {
         await caretIn(page, 4, "#strip", 3)
         await chord(page, ["Control", "Shift"], "Space")
         await page.waitForSelector(`${CARD}:not([hidden])`, { timeout: 3_000 })
         const strip = stepDoc("#strip")
         expect(strip.params).toMatch(/\S/)
         expect(strip.example).toMatch(/\S/)
         expect(await lineText(page, "params")).toBe(`Params: ${strip.params}`)
         expect(await lineText(page, "example")).toBe(`Example: ${strip.example}`)
         const fonts = await page.evaluate(
            (c, b) => {
               const code = document.querySelector(`${c} .srr-config-card-example code.srr-config-card-code`)!
               const doc = document.querySelector(`${c} .srr-config-card-doc`)!
               return {
                  code: getComputedStyle(code).fontFamily,
                  box: getComputedStyle(document.querySelector(b)!).fontFamily,
                  codeSize: getComputedStyle(code).fontSize,
                  docSize: getComputedStyle(doc).fontSize,
                  params: document.querySelector(`${c} .srr-config-card-params code`) !== null,
               }
            },
            CARD,
            BOX,
         )
         expect(fonts.code).toBe(fonts.box)
         // The params are prose, not code (only the example is monospace).
         expect(fonts.params).toBe(false)
         expect(parseFloat(fonts.codeSize)).toBeLessThanOrEqual(parseFloat(fonts.docSize))
      } finally {
         await close()
      }
   })

   it("a tall card in a short editor keeps its head and doc, drops lines from the end", async () => {
      const [page, close] = await openConfig(SPEC_LINES.join("\n"))
      try {
         const openSpec = async () => {
            await page.$eval(BOX, (e) => {
               const t = e as HTMLTextAreaElement
               t.focus()
               const at = t.value.indexOf("    f\n") + 5
               t.setSelectionRange(at, at)
            })
            await chord(page, ["Control"], "Space")
            await page.waitForSelector(`${LIST}:not([hidden])`)
            await page.waitForSelector(`${CARD}:not([hidden])`, { timeout: 3_000 })
         }
         const classes = () =>
            page.$$eval(`${CARD} > p`, (ps) => ps.map((q) => q.className.replace("srr-config-card-", "")))
         const fields = nodeAt(CONFIG_SCHEMA, ["transforms", "x", "fields"])!
         expect(fields.limits).toMatch(/\S/)
         expect(fields.example).toMatch(/\S/)

         // In the tall editor the whole card shows: its height is what the short one cannot give.
         await openSpec()
         const full = await look(page)
         expect(await classes()).toEqual(["head", "doc", "limits", "example"])
         const fullH = full.card!.bottom - full.card!.top
         await page.keyboard.press("Escape")
         await page.waitForSelector(LIST, { hidden: true })

         // The box's height follows the page's (to about 8 rows, its least being a little over 10).
         await page.setViewport({ width: 1280, height: 500 })
         await frames(page)
         await openSpec()
         const g = await look(page)
         const kept = await classes()
         expect(g.name).toBe("fields")
         expect(g.doc).toBe(fields.doc)
         expect(kept.slice(0, 2)).toEqual(["head", "doc"])
         expect(kept.at(-1), "the Example goes first").not.toBe("example")
         // The room the box leaves above and under the caret's row is less than the whole card.
         const room = Math.max(g.caret.top - g.view.top, g.view.bottom - g.caret.bottom)
         expect(fullH, "the whole card does not fit").toBeGreaterThan(room)
         const h = g.card!.bottom - g.card!.top
         expect(h).toBeLessThanOrEqual(room + 0.5)
         expect(within(g.card!, g.view), "inside the box").toBe(true)
         expect(apartV(g.card!, g.caret), "off the caret's line").toBe(true)
         expect(g.described).toContain(g.id)
      } finally {
         await close()
      }
   })
})

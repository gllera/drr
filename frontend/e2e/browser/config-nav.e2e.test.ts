// The configuration editor's navigation (D215), driven through the real Settings ›
// Configuration, where config.ts mounts it over the folding editor in place of D214's value box, on
// Chrome's own mouse and keyboard: a click on a field's name shows its section alone, a click on a list
// entry's dash shows the entry, and Escape climbs back to the root as it was, the caret on the entry it
// left on the way, no byte changed; a feed's title holding 🔥 opens raw in the box's place, comes back
// plain when left, and one Ctrl+Z restores it; a transform's spec opens in a nested folding editor whose
// `prompt` opens in turn, and the path's root step writes both levels back, the spec as a literal block
// with no other byte changed, one Ctrl+Z restoring the document; the hover gives a door the pointer
// cursor and its underline (the door's highlight), and a value's text neither; a drag from a field's
// name selects and an Alt+click places the caret, neither moving; Review with a value open lists its
// change; and a line typed after a section's last line stays in view and lands in the document right
// after that line.
//
// Every click lands on a glyph where the paint draws it (its row, whose glyphs sit on the box's to half
// a pixel: config-paint.e2e.test.ts), in the level on show. The document is read whole through the
// editor's own copy (a copy of every row carries the folded lines too), at the root: in a section the
// box holds the section alone.
import { writeFileSync } from "node:fs"
import { join } from "node:path"
import type { Browser, Page } from "puppeteer"
import { afterAll, beforeAll, describe, expect, it } from "vitest"

import { startDrr, type DrrServe } from "../drr-serve"
import { nItems, rssFeed } from "../fixtures"
import { feedServer, type FeedServer } from "../harness"
import { BOX, CONFIG, chord, clickConfigButton, marginDrawn } from "./config-kit"
import { launchBrowser, waitList } from "./helpers"
import { frames, openPage, openSettings } from "./kit"

const SPEC = [
   "prompt: |",
   "  Read the post.",
   "  List every offer in it.",
   "fields:",
   "  product: text",
   "template: |",
   "  <p>{{.product}}</p>",
   "",
].join("\n")

// The level on show in the navigation's field: the document's editor, or a value opened over it.
const SHOWN = `${CONFIG} .srr-config-field > :not([hidden])`
const PATH = `${CONFIG} nav.srr-config-path`
// A raw value opened in the box's place, and a spec's nested editor.
const VALUE = `${CONFIG} .srr-config-field textarea.srr-config-value-text`
const NESTED = `${CONFIG} .srr-config-field > .srr-config-value .srr-config-editor textarea.srr-config-text`

// The whole document, through the editor's copy of every row.
const readDoc = (p: Page) =>
   p.$eval(BOX, (e) => {
      const t = e as HTMLTextAreaElement
      const [a, b] = [t.selectionStart, t.selectionEnd]
      t.setSelectionRange(0, t.value.length)
      const ev = new ClipboardEvent("copy", { clipboardData: new DataTransfer(), bubbles: true, cancelable: true })
      t.dispatchEvent(ev)
      t.setSelectionRange(a, b)
      return ev.clipboardData!.getData("text/plain")
   })
const boxValue = (p: Page, sel = BOX) => p.$eval(sel, (e) => (e as HTMLTextAreaElement).value)
const selection = (p: Page) =>
   p.$eval(BOX, (e) => {
      const t = e as HTMLTextAreaElement
      return { from: t.selectionStart, to: t.selectionEnd, text: t.value.slice(t.selectionStart, t.selectionEnd) }
   })
// The path's steps, as it reads.
const pathText = (p: Page) =>
   p.$eval(PATH, (e) => [...e.querySelectorAll(".srr-config-step")].map((s) => s.textContent).join(" › "))
// In textarea `sel` (the last that matches), the focus and `len` characters selected from `from` past
// the start of its first `find`.
const selectAt = (p: Page, sel: string, find: string, from: number, len: number) =>
   p.evaluate(
      (s, f, a, n) => {
         const all = document.querySelectorAll<HTMLTextAreaElement>(s)
         const t = all[all.length - 1]
         const i = t.value.indexOf(f)
         if (i < 0) throw new Error(`no "${f}" in ${s}`)
         t.focus()
         t.setSelectionRange(i + a, i + a + n)
      },
      sel,
      find,
      from,
      len,
   )

interface Box {
   left: number
   right: number
   top: number
   bottom: number
}
// The viewport box of `len` characters from `from` past the first `find` on 0-based line l of the level
// on show, as painted.
const glyphs = (p: Page, l: number, find: string, from: number, len = 1) =>
   p.evaluate(
      (s, line, f, a, n) => {
         const row = document.querySelector(`${s} .srr-config-paint-row[data-line="${line + 1}"]`)
         if (row === null) throw new Error(`line ${line} is not painted`)
         const at = row.textContent!.indexOf(f)
         if (at < 0) throw new Error(`line ${line} has no "${f}"`)
         const [start, end] = [at + a, at + a + n]
         const r = document.createRange()
         const walk = document.createTreeWalker(row, NodeFilter.SHOW_TEXT)
         let o = 0
         for (let t = walk.nextNode() as Text | null; t !== null; t = walk.nextNode() as Text | null) {
            if (start >= o && start < o + t.length) r.setStart(t, start - o)
            if (end > o && end <= o + t.length) {
               r.setEnd(t, end - o)
               break
            }
            o += t.length
         }
         const q = r.getBoundingClientRect()
         return { left: q.left, right: q.right, top: q.top, bottom: q.bottom }
      },
      SHOWN,
      l,
      find,
      from,
      len,
   )
const mid = (b: Box): [number, number] => [(b.left + b.right) / 2, (b.top + b.bottom) / 2]
// A quarter in from a glyph's left edge: a caret placed there goes before it.
const leftOf = (b: Box): [number, number] => [b.left + (b.right - b.left) / 4, (b.top + b.bottom) / 2]
// A real mouse click on the path's step `name`.
const clickStep = async (p: Page, name: string) => {
   const at = await p.$$eval(
      `${PATH} button.srr-config-step`,
      (all, n) => {
         const b = all.find((x) => x.textContent === n)
         if (b === undefined) throw new Error(`no step button "${n}"`)
         const r = b.getBoundingClientRect()
         return [r.left + r.width / 2, r.top + r.height / 2] as [number, number]
      },
      name,
   )
   await p.mouse.click(...at)
}
// The painted row of 0-based line l in the level on show (null when not drawn): its text, and whether it
// lies within its box's client area.
const rowInView = (p: Page, l: number) =>
   p.evaluate(
      (s, line) => {
         const row = document.querySelector(`${s} .srr-config-paint-row[data-line="${line + 1}"]`)
         const box = document.querySelector<HTMLTextAreaElement>(`${s} textarea.srr-config-text`)
         if (row === null || box === null) return null
         const r = row.getBoundingClientRect()
         const top = box.getBoundingClientRect().top + box.clientTop
         return { text: row.textContent, inView: r.top >= top && r.bottom <= top + box.clientHeight }
      },
      SHOWN,
      l,
   )
// The box's computed cursor, and the ranges in the door's highlight (the hover's underline).
const hoverLook = (p: Page) =>
   p.$eval(BOX, (e) => ({
      cursor: getComputedStyle(e).cursor,
      doors: CSS.highlights.get("srr-config-door")?.size ?? -1,
   }))

describe("browser: the configuration editor's navigation (D215)", () => {
   let d: DrrServe
   let feeds: FeedServer
   let browser: Browser

   beforeAll(async () => {
      d = await startDrr()
      feeds = await feedServer({
         "/a.xml": rssFeed("Ofertas", nItems(2, "a")),
         "/b.xml": rssFeed("Second", nItems(2, "b")),
      })
      await d.drr("feed", "add", "-t", "Ofertas 🔥", "-u", `${feeds.url}/a.xml`)
      await d.drr("feed", "add", "-t", "Second", "-u", `${feeds.url}/b.xml`)
      await d.drr("fetch", "-i", "0")
      const spec = join(d.dir, "deals.yaml")
      writeFileSync(spec, SPEC)
      await d.drr("transform", "set", "deals", "-f", spec)
      browser = await launchBrowser()
   })

   afterAll(async () => {
      await browser?.close()
      await d?.stop()
      await feeds?.close()
   })

   // Settings › Configuration open on a desktop, its rows drawn; the document, and its lines.
   const openConfig = async (): Promise<[Page, () => Promise<void>, string, string[]]> => {
      const [page, close] = await openPage(browser, d.baseUrl, {
         viewport: { width: 1280, height: 800 },
         wait: waitList,
      })
      await openSettings(page, "config")
      await marginDrawn(page)
      await frames(page)
      const doc = await readDoc(page)
      return [page, close, doc, doc.split("\n")]
   }

   it("a field's name shows its section, a dash its entry, and Escape climbs back (D215)", async () => {
      const [page, close, doc, lines] = await openConfig()
      try {
         const before = await boxValue(page)
         expect(await pathText(page)).toBe("Configuration")

         await page.mouse.click(...mid(await glyphs(page, lines.indexOf("feeds:"), "feeds", 2)))
         await frames(page)
         expect(await boxValue(page)).toMatch(/^feeds:\n/)
         expect(await pathText(page)).toBe("Configuration › feeds")

         const entry = lines.indexOf("  - id: 0")
         await page.mouse.click(...mid(await glyphs(page, entry, "-", 0)))
         await frames(page)
         expect(await pathText(page)).toBe("Configuration › feeds › 0 Ofertas 🔥")
         expect(await boxValue(page)).toBe(lines.slice(entry, entry + 3).join("\n"))

         await page.keyboard.press("Escape")
         expect(await pathText(page)).toBe("Configuration › feeds")
         // The place kept: the caret on the entry it left, folded again.
         const shown = await boxValue(page)
         const left = await selection(page)
         expect(left.from).toBe(shown.indexOf("  - id: 0\n"))
         expect(left.to).toBe(left.from)
         await page.keyboard.press("Escape")
         await frames(page)
         expect(await pathText(page)).toBe("Configuration")
         expect(await boxValue(page)).toBe(before)
         expect(await readDoc(page)).toBe(doc)
      } finally {
         await close()
      }
   })

   it("a title with 🔥 opens raw, comes back plain, and one Ctrl+Z restores it (D215)", async () => {
      const [page, close, doc, lines] = await openConfig()
      try {
         expect(doc).toContain("    title: Ofertas 🔥\n")
         await clickConfigButton(page, "Expand all")
         await frames(page)
         await page.mouse.click(...mid(await glyphs(page, lines.indexOf("    title: Ofertas 🔥"), "title", 2)))
         await page.waitForSelector(VALUE)
         expect(await boxValue(page, VALUE)).toBe("Ofertas 🔥")
         expect(await pathText(page)).toBe("Configuration › feeds › 0 Ofertas 🔥 › title")
         expect(await page.$eval(VALUE, (e) => e === document.activeElement)).toBe(true)

         await page.keyboard.press("End")
         await page.keyboard.type(" hoy")
         await page.keyboard.press("Escape")
         await frames(page)
         expect(await page.$(VALUE)).toBeNull()
         expect(await pathText(page)).toBe("Configuration")
         expect(await readDoc(page)).toBe(doc.replace("    title: Ofertas 🔥\n", "    title: Ofertas 🔥 hoy\n"))

         await chord(page, ["Control"], "z")
         await frames(page)
         expect(await readDoc(page)).toBe(doc)
      } finally {
         await close()
      }
   })

   it("a spec opens nested, its prompt opens in turn, and the root step writes both back (D215)", async () => {
      const [page, close, doc, lines] = await openConfig()
      try {
         const head = "  deals: |\n    prompt: |\n      Read the post.\n      List every offer in it.\n"
         expect(doc).toContain(head)
         await page.mouse.click(...mid(await glyphs(page, lines.indexOf("  deals: |"), "deals", 2)))
         await page.waitForSelector(NESTED)
         // A nested folding editor shows in the document editor's place, in the navigation's field.
         expect(
            await page.$eval(
               SHOWN,
               (e) => e.matches(".srr-config-value") && e.querySelector(".srr-config-editor textarea") !== null,
            ),
         ).toBe(true)
         expect(await boxValue(page, NESTED)).toBe(SPEC)
         expect(await pathText(page)).toBe("Configuration › transforms › deals")
         await page.waitForSelector(`${SHOWN} .srr-config-paint-row[data-line="1"]`)
         await frames(page)

         await page.mouse.click(...mid(await glyphs(page, 0, "prompt", 2)))
         await page.waitForSelector(VALUE)
         expect(await boxValue(page, VALUE)).toBe("Read the post.\nList every offer in it.\n")
         expect(await pathText(page)).toBe("Configuration › transforms › deals › prompt")
         await selectAt(page, VALUE, "every offer", 0, "every offer".length)
         await page.keyboard.type("each deal")

         await clickStep(page, "Configuration")
         await frames(page)
         expect(await page.$(VALUE)).toBeNull()
         expect(await page.$(NESTED)).toBeNull()
         expect(await pathText(page)).toBe("Configuration")
         const after = await readDoc(page)
         expect(after).toBe(doc.replace("      List every offer in it.\n", "      List each deal in it.\n"))
         expect(after).toContain(head.replace("every offer", "each deal"))

         await chord(page, ["Control"], "z")
         await frames(page)
         expect(await readDoc(page)).toBe(doc)
      } finally {
         await close()
      }
   })

   it("the hover gives a door the pointer and its underline, and a value's text neither (D215)", async () => {
      const [page, close, , lines] = await openConfig()
      try {
         await page.mouse.move(...mid(await glyphs(page, lines.indexOf("feeds:"), "feeds", 2)))
         await frames(page)
         expect(await hoverLook(page)).toEqual({ cursor: "pointer", doors: 1 })
         await page.mouse.move(...mid(await glyphs(page, lines.indexOf("version: 1"), "1", 0)))
         await frames(page)
         expect(await hoverLook(page)).toEqual({ cursor: "text", doors: 0 })
      } finally {
         await close()
      }
   })

   it("a drag from a field's name selects, and an Alt+click places the caret in a name (D215)", async () => {
      const [page, close, doc, lines] = await openConfig()
      try {
         const before = await boxValue(page)
         const v = lines.indexOf("version: 1")
         expect(lines[v + 1]).toBe("recipes:")
         await page.mouse.move(...leftOf(await glyphs(page, v, "version", 2)))
         await page.mouse.down()
         await page.mouse.move(...leftOf(await glyphs(page, v + 1, "recipes", 2)), { steps: 8 })
         await page.mouse.up()
         await frames(page)
         expect((await selection(page)).text).toBe("rsion: 1\nre")
         expect(await pathText(page)).toBe("Configuration")
         expect(await boxValue(page)).toBe(before)

         const at = before.indexOf("\nfeeds:") + 1
         await page.keyboard.down("Alt")
         await page.mouse.click(...leftOf(await glyphs(page, lines.indexOf("feeds:"), "feeds", 2)))
         await page.keyboard.up("Alt")
         await frames(page)
         expect(await selection(page)).toEqual({ from: at + 2, to: at + 2, text: "" })
         expect(await pathText(page)).toBe("Configuration")
         expect(await boxValue(page)).toBe(before)
         expect(await readDoc(page)).toBe(doc)
      } finally {
         await close()
      }
   })

   it("Review with a value open lists its change (D215)", async () => {
      const [page, close, , lines] = await openConfig()
      try {
         await clickConfigButton(page, "Expand all")
         await frames(page)
         await page.mouse.click(...mid(await glyphs(page, lines.indexOf("    title: Second"), "title", 2)))
         await page.waitForSelector(VALUE)
         await selectAt(page, VALUE, "Second", 0, "Second".length)
         await page.keyboard.type("Third")
         await clickConfigButton(page, "Review changes")
         await page.waitForSelector(`${CONFIG} .srr-config-list`)
         expect(
            await page.$$eval(`${CONFIG} .srr-config-list > li > .line`, (all) => all.map((l) => l.textContent)),
         ).toEqual(['~ feed 1 "Third"  title: Second → Third'])
      } finally {
         await close()
      }
   })

   it("a line typed after a section's last line stays in view and lands right after it (D215)", async () => {
      const [page, close, doc, lines] = await openConfig()
      try {
         const entry = lines.indexOf("  - id: 0")
         await page.mouse.click(...mid(await glyphs(page, entry, "-", 0)))
         await frames(page)
         expect(await pathText(page)).toBe("Configuration › feeds › 0 Ofertas 🔥")
         const last = lines[entry + 2]
         expect(last).toMatch(/^ {4}url: /)
         expect(await boxValue(page)).toBe(lines.slice(entry, entry + 3).join("\n"))

         await chord(page, ["Control"], "End")
         // Enter keeps the line's indentation (D216).
         await page.keyboard.press("Enter")
         await page.keyboard.type("x")
         await frames(page)
         expect(await boxValue(page)).toBe([...lines.slice(entry, entry + 3), "    x"].join("\n"))
         expect(await pathText(page)).toBe("Configuration › feeds › 0 Ofertas 🔥")
         // In view: its painted row lies within the box's client area.
         expect(await rowInView(page, entry + 3)).toEqual({ text: "    x", inView: true })

         await clickStep(page, "Configuration")
         await frames(page)
         expect(await readDoc(page)).toBe(doc.replace(`${last}\n`, `${last}\n    x\n`))
      } finally {
         await close()
      }
   })
})

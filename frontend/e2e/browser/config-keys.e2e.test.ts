// The configuration editor's editing keys (D216), driven through the real Settings ›
// Configuration, where config.ts mounts them over its folding editor, on Chrome's own keyboard:
// Enter at the end of feeds:' last entry, folded, continues the list after its hidden lines; Tab
// and Shift+Tab indent and outdent a two-line selection; Ctrl+/ twice gives the document back byte
// for byte; Alt+Down on a folded feed swaps it with the next, both staying folded, and the document
// holds them swapped; Ctrl+M makes Tab move the focus out of the box, a note saying so beside the
// status line; in an opened transform's spec, Enter keeps the indentation and Tab indents (the
// final review's F1); and one Ctrl+Z after each key gives the text back.
//
// The document is read whole through the editor's own copy (a copy of every row carries the folded
// lines too).
import { writeFileSync } from "node:fs"
import { join } from "node:path"
import type { Browser, Page } from "puppeteer"
import { afterAll, beforeAll, describe, expect, it } from "vitest"

import { startDrr, type DrrServe } from "../drr-serve"
import { nItems, rssFeed } from "../fixtures"
import { feedServer, type FeedServer } from "../harness"
import { BOX, CONFIG, arrowAt, chord, clickConfigButton, marginDrawn, rowOf, selectIn } from "./config-kit"
import { launchBrowser, waitList } from "./helpers"
import { frames, openPage, openSettings } from "./kit"

const NOTE = `${CONFIG} .srr-config-edit > .row > .srr-config-tabnote > .srr-config-tabnote-text`
// An opened spec's nested editor's box, and the spec (a transform's YAML).
const NESTED = `${CONFIG} .srr-config-field > .srr-config-value .srr-config-editor textarea.srr-config-text`
const SPEC = [
   "prompt: |",
   "  Read the post.",
   "fields:",
   "  product: text",
   "template: |",
   "  <p>{{.product}}</p>",
   "",
].join("\n")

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
const boxValue = (p: Page) => p.$eval(BOX, (e) => (e as HTMLTextAreaElement).value)
const selected = (p: Page) =>
   p.$eval(BOX, (e) => {
      const t = e as HTMLTextAreaElement
      return t.value.slice(t.selectionStart, t.selectionEnd)
   })
const boxFocused = (p: Page) => p.$eval(BOX, (e) => e === document.activeElement)
const undo = async (p: Page) => {
   await chord(p, ["Control"], "KeyZ")
   await frames(p)
}

describe("browser: the configuration editor's editing keys (D216)", () => {
   let d: DrrServe
   let feeds: FeedServer
   let browser: Browser

   beforeAll(async () => {
      d = await startDrr()
      feeds = await feedServer({
         "/a.xml": rssFeed("First", nItems(2, "a")),
         "/b.xml": rssFeed("Second", nItems(2, "b")),
      })
      await d.drr("feed", "add", "-t", "First", "-u", `${feeds.url}/a.xml`)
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

   // Settings › Configuration open on a desktop, its rows drawn; the document, its lines, and each
   // feed's entry as [first, last] lines.
   const openConfig = async (): Promise<[Page, () => Promise<void>, string, string[], [number, number][]]> => {
      const [page, close] = await openPage(browser, d.baseUrl, {
         viewport: { width: 1280, height: 800 },
         wait: waitList,
      })
      await openSettings(page, "config")
      await marginDrawn(page)
      await frames(page)
      const doc = await readDoc(page)
      const lines = doc.split("\n")
      const entry = (head: string): [number, number] => {
         const a = lines.indexOf(head)
         expect(a).toBeGreaterThan(0)
         let b = a
         while (b + 1 < lines.length && lines[b + 1].startsWith("    ")) b++
         return [a, b]
      }
      return [page, close, doc, lines, [entry("  - id: 0"), entry("  - id: 1")]]
   }

   it("Enter at a folded last entry's end continues the list after its hidden lines; Ctrl+Z takes it back", async () => {
      const [page, close, doc, lines, [, second]] = await openConfig()
      try {
         // feeds:' last entry is folded: its row ends with the entry's first line.
         const row = await rowOf(page, "  - id: 1")
         expect(await arrowAt(page, row)).toBe("▸")
         await selectIn(page, "  - id: 1\n", "  - id: 1".length, 0)
         await page.keyboard.press("Enter")
         await frames(page)
         const last = lines[second[1]]
         expect(await readDoc(page)).toBe(doc.replace(`${last}\n`, `${last}\n  - \n`))
         // The new line shows right under the folded entry, which stays folded; the caret at its
         // end.
         const box = (await boxValue(page)).split("\n")
         expect(box[row + 1]).toBe("  - ")
         expect(await arrowAt(page, row)).toBe("▸")
         await page.keyboard.type("title: Third")
         expect(await readDoc(page)).toBe(doc.replace(`${last}\n`, `${last}\n  - title: Third\n`))
         await undo(page)
         await undo(page)
         expect(await readDoc(page)).toBe(doc)
      } finally {
         await close()
      }
   })

   it("Tab and Shift+Tab indent and outdent a two-line selection, each one undo step", async () => {
      const [page, close, doc, lines, [, second]] = await openConfig()
      try {
         await clickConfigButton(page, "Expand all")
         await frames(page)
         const two = lines.slice(second[0] + 1, second[0] + 3)
         expect(two[0]).toBe("    title: Second")
         const block = two.join("\n")
         const indented = two.map((l) => "  " + l).join("\n")
         await selectIn(page, block, 0, block.length)
         await page.keyboard.press("Tab")
         expect(await readDoc(page)).toBe(doc.replace(block, indented))
         // The selection grew over the new indentation, and the focus stayed.
         expect(await selected(page)).toBe(indented)
         expect(await boxFocused(page)).toBe(true)
         await chord(page, ["Shift"], "Tab")
         expect(await readDoc(page)).toBe(doc)
         expect(await boxFocused(page)).toBe(true)
         // Each was one step: an undo gives back the indented text, a second the document.
         await undo(page)
         expect(await readDoc(page)).toBe(doc.replace(block, indented))
         await undo(page)
         expect(await readDoc(page)).toBe(doc)
      } finally {
         await close()
      }
   })

   it("Ctrl+/ twice gives the document back byte for byte", async () => {
      const [page, close, doc, lines, [, second]] = await openConfig()
      try {
         await clickConfigButton(page, "Expand all")
         await frames(page)
         const block = lines.slice(second[0], second[1] + 1).join("\n")
         await selectIn(page, block, 0, block.length)
         await chord(page, ["Control"], "Slash")
         const commented = lines
            .slice(second[0], second[1] + 1)
            .map((l) => "  # " + l.slice(2))
            .join("\n")
         expect(await readDoc(page)).toBe(doc.replace(block, commented))
         await undo(page)
         expect(await readDoc(page)).toBe(doc)
         await selectIn(page, block, 0, block.length)
         await chord(page, ["Control"], "Slash")
         await chord(page, ["Control"], "Slash")
         // The text Review would post is the text opened.
         expect(await readDoc(page)).toBe(doc)
      } finally {
         await close()
      }
   })

   it("Alt+Down swaps a folded feed with the next, both staying folded", async () => {
      const [page, close, doc, lines, [first, second]] = await openConfig()
      try {
         const row = await rowOf(page, "  - id: 0")
         expect(await rowOf(page, "  - id: 1")).toBe(row + 1)
         await selectIn(page, "  - id: 0\n", 4, 0)
         await chord(page, ["Alt"], "ArrowDown")
         await frames(page)
         const a = lines.slice(first[0], first[1] + 1).join("\n")
         const b = lines.slice(second[0], second[1] + 1).join("\n")
         expect(first[1] + 1).toBe(second[0])
         expect(await readDoc(page)).toBe(doc.replace(`${a}\n${b}`, `${b}\n${a}`))
         // Both folded, in their new order, the caret following the moved entry.
         expect(await rowOf(page, "  - id: 1")).toBe(row)
         expect(await rowOf(page, "  - id: 0")).toBe(row + 1)
         expect([await arrowAt(page, row), await arrowAt(page, row + 1)]).toEqual(["▸", "▸"])
         const caret = await page.$eval(BOX, (e) => {
            const t = e as HTMLTextAreaElement
            return t.value.slice(t.value.lastIndexOf("\n", t.selectionEnd - 1) + 1, t.selectionEnd)
         })
         expect(caret).toBe("  - ")
         await undo(page)
         expect(await readDoc(page)).toBe(doc)
         expect([await arrowAt(page, row), await arrowAt(page, row + 1)]).toEqual(["▸", "▸"])
         expect(await rowOf(page, "  - id: 0")).toBe(row)
      } finally {
         await close()
      }
   })

   it("in an opened transform's spec, Enter keeps the indentation and Tab indents (D216)", async () => {
      const [page, close, doc] = await openConfig()
      // The nested box: its value, and the caret `at` characters past the start of its first
      // `find`.
      const specValue = () => page.$eval(NESTED, (e) => (e as HTMLTextAreaElement).value)
      const caretInSpec = (find: string, at: number) =>
         page.$eval(
            NESTED,
            (e, f, a) => {
               const t = e as HTMLTextAreaElement
               const i = t.value.indexOf(f)
               if (i < 0) throw new Error(`the spec has no "${f}"`)
               t.focus()
               t.setSelectionRange(i + a, i + a)
            },
            find,
            at,
         )
      try {
         await clickConfigButton(page, "Expand all")
         await frames(page)
         // F2 on the transform's line opens its spec in a nested editor.
         await selectIn(page, "  deals: |", 3, 0)
         await page.keyboard.press("F2")
         await page.waitForSelector(NESTED)
         await frames(page)
         expect(await specValue()).toBe(SPEC)
         const product = "  product: text"
         await caretInSpec(product, product.length)
         await page.keyboard.press("Enter")
         await page.keyboard.type("price: text")
         expect(await specValue()).toBe(SPEC.replace(`${product}\n`, `${product}\n  price: text\n`))
         await undo(page)
         await undo(page)
         expect(await specValue()).toBe(SPEC)
         await caretInSpec(product, 0)
         await page.keyboard.press("Tab")
         expect(await specValue()).toBe(SPEC.replace(product, `  ${product}`))
         expect(await page.$eval(NESTED, (e) => e === document.activeElement)).toBe(true)
         await undo(page)
         expect(await specValue()).toBe(SPEC)
         // Left unchanged, the spec writes nothing.
         await page.keyboard.press("Escape")
         await frames(page)
         expect(await page.$(NESTED)).toBeNull()
         expect(await readDoc(page)).toBe(doc)
      } finally {
         await close()
      }
   })

   it("Ctrl+M makes Tab move the focus out of the box, a note saying so; again, Tab indents", async () => {
      const [page, close, doc] = await openConfig()
      try {
         expect(await page.$eval(NOTE, (e) => (e as HTMLElement).hidden)).toBe(true)
         await selectIn(page, "  - id: 0\n", 0, 0)
         await chord(page, ["Control"], "KeyM")
         expect(await page.$eval(NOTE, (e) => [(e as HTMLElement).hidden, e.textContent])).toEqual([
            false,
            "Tab moves focus (Ctrl+M)",
         ])
         // The note shows left of the status line, on its row.
         const place = await page.$eval(NOTE, (e) => {
            const n = e.getBoundingClientRect()
            const s = document.querySelector(".srr-config-edit > .row > .srr-config-status")!.getBoundingClientRect()
            return { width: n.width > 0, left: n.right <= s.left, row: n.top < s.bottom && s.top < n.bottom }
         })
         expect(place).toEqual({ width: true, left: true, row: true })
         await page.keyboard.press("Tab")
         expect(await boxFocused(page)).toBe(false)
         expect(await readDoc(page)).toBe(doc)
         // Back in the box, Ctrl+M again: Tab indents, and the focus stays.
         await selectIn(page, "  - id: 0\n", 0, 0)
         await chord(page, ["Control"], "KeyM")
         expect(await page.$eval(NOTE, (e) => (e as HTMLElement).hidden)).toBe(true)
         await page.keyboard.press("Tab")
         expect(await boxFocused(page)).toBe(true)
         expect(await readDoc(page)).not.toBe(doc)
         await undo(page)
         expect(await readDoc(page)).toBe(doc)
      } finally {
         await close()
      }
   })
})

// The configuration editor's value box (D214), driven through the real Settings ›
// Configuration, where config.ts mounts it over the folding editor: F2 on a transform folded in its
// entry opens its spec in a nested folding editor, F2 there opens the prompt's box over it, and each
// Done writes one level back, the spec into the document as a literal block with no other byte
// changed; Ctrl+Z restores the document byte for byte, the transform folded again. A feed's title
// holding 🔥, edited in the box, comes back plain, and the ✎ sits past the line's last glyph.
//
// The document is read whole through the editor's own copy (a copy of every row carries the folded
// lines too), so the folds stay as they are.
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

const BOXES = "dialog.srr-config-box[open]"
const NESTED = `${BOXES} textarea.srr-config-text`
const TEXT = `${BOXES} textarea.srr-config-box-text`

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
const boxCount = (p: Page, n: number) =>
   p.waitForFunction((s, k) => document.querySelectorAll(s).length === k, { timeout: 5_000 }, BOXES, n)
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

describe("browser: the configuration editor's value box (D214)", () => {
   let d: DrrServe
   let feeds: FeedServer
   let browser: Browser

   beforeAll(async () => {
      d = await startDrr()
      feeds = await feedServer({ "/a.xml": rssFeed("Ofertas", nItems(2, "a")) })
      await d.drr("feed", "add", "-t", "Ofertas 🔥", "-u", `${feeds.url}/a.xml`)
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

   // Settings › Configuration open on a desktop, its rows drawn.
   const openConfig = async (): Promise<[Page, () => Promise<void>]> => {
      const [page, close] = await openPage(browser, d.baseUrl, {
         viewport: { width: 1280, height: 800 },
         wait: waitList,
      })
      await openSettings(page, "config")
      await marginDrawn(page)
      await frames(page)
      return [page, close]
   }

   it("box over a folded block, undo", async () => {
      const [page, close] = await openConfig()
      const before = await readDoc(page)
      const head = "  deals: |\n    prompt: |\n      Read the post.\n      List every offer in it.\n"
      expect(before).toContain(head)
      // The transform is folded in its entry.
      const row = await rowOf(page, "  deals: |")
      expect(row).toBeGreaterThan(0)
      expect(await arrowAt(page, row)).toBe("▸")
      expect(await page.$eval(BOX, (e) => (e as HTMLTextAreaElement).value)).not.toContain("Read the post.")

      await selectIn(page, "  deals: |", 4, 0)
      await page.keyboard.press("F2")
      await page.waitForSelector(NESTED)
      expect(await page.$eval(BOXES, (e) => e.getAttribute("aria-label"))).toBe("transforms › deals")
      expect(await page.$eval(NESTED, (e) => (e as HTMLTextAreaElement).value)).toBe(SPEC)
      // Colored over the spec's schema: a painted row in the box whose key is a range of the key highlight.
      await page.waitForFunction(
         (s) =>
            [...(CSS.highlights.get("srr-syn-key") ?? [])].some((r) => {
               const row = r.startContainer.parentElement?.closest(".srr-config-paint-row")
               return row?.closest(s) != null && (r.startContainer as Text).data.startsWith("prompt", r.startOffset)
            }),
         { timeout: 5_000 },
         BOXES,
      )

      // F2 on the prompt opens its box over the spec.
      await selectAt(page, NESTED, "prompt: |", 2, 0)
      await page.keyboard.press("F2")
      await boxCount(page, 2)
      expect(await page.$eval(TEXT, (e) => (e as HTMLTextAreaElement).value)).toBe(
         "Read the post.\nList every offer in it.\n",
      )
      expect(await page.$$eval(BOXES, (all) => all.at(-1)!.getAttribute("aria-label"))).toBe(
         "transforms › deals › prompt",
      )
      await selectAt(page, TEXT, "every offer", 0, "every offer".length)
      await page.keyboard.type("each deal")
      await chord(page, ["Control"], "Enter")
      await boxCount(page, 1)
      expect(await page.$eval(NESTED, (e) => (e as HTMLTextAreaElement).value)).toBe(
         SPEC.replace("every offer", "each deal"),
      )
      expect(await readDoc(page)).toBe(before)

      // The nested editor's Done writes the spec into the document, as a literal block.
      await chord(page, ["Control"], "Enter")
      await boxCount(page, 0)
      const after = await readDoc(page)
      expect(after).toBe(before.replace("      List every offer in it.\n", "      List each deal in it.\n"))
      expect(after).toContain(head.replace("every offer", "each deal"))
      expect(await page.evaluate(() => document.activeElement?.matches("textarea.srr-config-text"))).toBe(true)

      // Ctrl+Z: the document as it was, byte for byte, the transform folded again.
      await chord(page, ["Control"], "z")
      await frames(page)
      expect(await readDoc(page)).toBe(before)
      expect(await arrowAt(page, await rowOf(page, "  deals: |"))).toBe("▸")
      await close()
   })

   it("a title with 🔥 comes back plain", async () => {
      const [page, close] = await openConfig()
      const before = await readDoc(page)
      expect(before).toContain("    title: Ofertas 🔥\n")
      await clickConfigButton(page, "Expand all")
      await frames(page)
      await selectIn(page, "title: Ofertas 🔥", 0, 0)
      await frames(page)
      // The ✎ past the line's last glyph (the emoji's full width), on its row.
      const at = await page.evaluate((s) => {
         const pen = document.querySelector(`${s} .srr-config-pen-line:not([hidden]) .srr-config-pen`)
         const line = [...document.querySelectorAll(`${s} .srr-config-paint-row`)].find((r) =>
            r.textContent!.startsWith("    title: Ofertas"),
         )
         if (!pen || !line) return null
         const p = pen.getBoundingClientRect()
         // The row's last glyph's end: the row is its indentation's span and one text node.
         const text = document.createRange()
         text.selectNodeContents(line)
         const r = line.getBoundingClientRect()
         return {
            left: p.left,
            top: p.top + p.height / 2,
            end: text.getBoundingClientRect().right,
            rowTop: r.top,
            rowBottom: r.bottom,
         }
      }, CONFIG)
      expect(at).not.toBeNull()
      expect(at!.left).toBeGreaterThan(at!.end)
      expect(at!.left).toBeLessThan(at!.end + 20)
      expect(at!.top).toBeGreaterThan(at!.rowTop)
      expect(at!.top).toBeLessThan(at!.rowBottom)

      await page.keyboard.press("F2")
      await page.waitForSelector(TEXT)
      expect(await page.$eval(BOXES, (e) => e.getAttribute("aria-label"))).toBe("feeds › 0 Ofertas 🔥 › title")
      expect(await page.$eval(TEXT, (e) => (e as HTMLTextAreaElement).value)).toBe("Ofertas 🔥")
      await selectAt(page, TEXT, "🔥", 2, 0)
      await page.keyboard.type(" hoy")
      await chord(page, ["Control"], "Enter")
      await boxCount(page, 0)
      expect(await readDoc(page)).toBe(before.replace("    title: Ofertas 🔥\n", "    title: Ofertas 🔥 hoy\n"))
      await close()
   })
})

// The configuration editor's colors (D214), driven through the real Settings ›
// Configuration, where config.ts mounts the paint layer under its folding editor's box: the painted
// glyphs sit on the box's own to half a pixel (an Alt+click half a pixel either side of a painted
// glyph's middle puts the caret before it and after it; wide glyphs, emoji, italics, a tab and a long
// line included, with the box scrolled both ways and to the long line's end); a composition shows the
// box's own text and hides the paint until it commits; the self-check turns colors off when the
// paint is shifted off the text, or its characters are wider than the box's though its origin
// agrees, and on again once it is back; the paint's text properties are the box's, a weight and a
// style the box inherits included; a mark's underline is --err under every token, never a token's
// color, and leaves the indentation out (the pixels the mark changes); every kind's color, in light,
// dark and both high-contrast themes (emulated: the design harness has no Configuration state), is
// not the body ink and is >=4.5:1 on the page and on the editor (punctuation aside); and the line
// reader reads a 1,000-line live-shaped document in under 2 ms in Chrome (6 ms on a CI runner, D235).
//
// The mark's case paints its own editor (mountEditor) with the paint module (loadModule), so it can
// set marks; the section's own paint has no marks until the live check feeds them.
//
// The section's document is replaced by each case's through the box (a whole-value input, which the
// editor diffs and applies as one edit, with every fold open first).
import type { Browser, Page } from "puppeteer"
import { afterAll, beforeAll, describe, expect, it } from "vitest"

import type { FoldEditor } from "../../src/js/manage/config-editor"
import type { Paint } from "../../src/js/manage/config-paint"
import type { SchemaNode } from "../../src/js/manage/config-schema"
import type { Syntax } from "../../src/js/manage/config-syntax"
import { startDrr, type DrrServe } from "../drr-serve"
import { nItems, rssFeed } from "../fixtures"
import { feedServer, type FeedServer } from "../harness"
import { BOX, CONFIG, clickConfigButton, loadModule, marginDrawn, mountEditor, type EditorWindow } from "./config-kit"
import { launchBrowser, waitList } from "./helpers"
import { frames, openPage, openSettings } from "./kit"

const EDITOR = `${CONFIG} .srr-config-editor`
const PAINT = `${CONFIG} .srr-config-paint`
const KINDS = ["key", "string", "number", "bool", "comment", "punct", "step", "error"] as const

// The document offset where 0-based line l of `lines` starts.
const lineStart = (lines: string[], l: number) => lines.slice(0, l).join("\n").length + (l > 0 ? 1 : 0)

// The section's document replaced by `text`: every fold opened, then the box's whole value set and
// one input sent, as a browser's edit; the paint drawn again.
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

// A document shaped like the operator's (about 1,000 lines): the header, recipes, a transform's spec,
// the profile, a category tree with descriptions, its sources, and feeds with their steps.
function liveDoc(): string {
   const out = [
      "# drr configuration. Edit and save; drr shows the changes before applying them.",
      "# Remove an entry to delete it. Ids are the store's; a new entry has none.",
      "version: 1",
      "dedup_days: 30",
      "recipes:",
      "  default:",
      "    ingest: '#feed'",
      "    pipe:",
      "      - '#strip'",
      "  pages:",
      "    pipe:",
      "      - '#readability source=content'",
      "      - '#strip max=30'",
      "transforms:",
      "  deals: |",
      "    use: rewrite",
      "    prompt: >-",
      "      Read the post and list every offer in it: the product, its price, the old price",
      "      when the post gives one, and the shop. Leave out anything that is not an offer.",
      "    fields:",
      "      product: text",
      "      price: text",
      "      old_price: text",
      "      shop: text",
      "    template: |",
      '      <p data-drr="product">{{product}}</p>',
      '      <p data-drr="price">{{price}} <s>{{old_price}}</s></p>',
      "    title: '{{product}} · {{price}}'",
      "    dedup: [product, price]",
      "relevance_profile: >-",
      "  I read about AI and its practice, software, security and science; deals only when",
      "  they are big. 🔥 Skip sports and celebrities.",
   ]
   out.push("categories:")
   for (let i = 0; i < 40; i++)
      out.push(
         `  - id: ${i}`,
         `    path: Topic ${i}/Sub ${i % 5}`,
         "    description: >-",
         `      Articles about topic ${i}: its news, its releases and its people; not the deals on it.`,
         ...(i % 4 === 0 ? ["    closed: true", "    tags: [english, spanish]"] : []),
      )
   out.push("category_sources:", "  tags:", "    - english", "    - spanish", "  feeds: []")
   out.push("feeds:")
   for (let i = 0; out.length < 1000; i++)
      out.push(
         `  - id: ${i}`,
         i % 7 === 0 ? `    title: Ofertas ${i} 🔥 日本` : `    title: Feed ${i}`,
         `    url: https://f${i}.example.com/rss`,
         `    tag: ${i % 2 === 0 ? "english" : "spanish"}`,
         "    pipe:",
         "    - '#strip'",
         ...(i % 3 === 0 ? ["    - '#ai name=deals'", "    summarize: true"] : []),
         `    check_minutes: ${i % 5 === 0 ? 60 : 0}`,
         "    # moved here from the old reader",
      )
   return out.join("\n") + "\n"
}

describe("browser: the configuration editor's colors (D214)", () => {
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

   // Settings › Configuration open on a desktop, its rows painted.
   const openConfig = async (): Promise<[Page, () => Promise<void>]> => {
      const [page, close] = await openPage(browser, d.baseUrl, {
         viewport: { width: 1280, height: 800 },
         wait: waitList,
      })
      await openSettings(page, "config")
      await page.waitForSelector(`${PAINT} .srr-config-paint-row`)
      await marginDrawn(page)
      await frames(page)
      return [page, close]
   }

   it("glyphs line up", async () => {
      const [page, close] = await openConfig()
      const block = [
         "block:",
         "  title: Fire 🔥 and 日本 text, 🔥🔥 日本語 x 'quoted' #not end",
         // A tab in a comment (legal there and in a value): the rows lay it out at the box's tab-size.
         "  # a note with 🔥 and 日本\tin italics: 日本🔥 x and more words here",
         "  flow: [" + Array.from({ length: 12 }, () => "alpha, 12, true, 'q 🔥', 日本, null, 3.5").join(", ") + "]",
      ]
      const lines = [
         ...Array.from({ length: 24 }, (_, i) => `k${i}: ${i % 2 === 0 ? "true" : `v ${i}`}`),
         ...block,
         ...Array.from({ length: 40 }, (_, i) => `z${i}: ${i}`),
      ]
      expect([...block[3]].length).toBeGreaterThanOrEqual(300)
      const text = lines.join("\n") + "\n"
      // Each code point of painted line `line` (0-based): its offset in the line, its box in the
      // viewport, and where an independent span in the box's font, upright, puts its left edge.
      const painted = (line: number) =>
         page.evaluate(
            (s, n) => {
               const row = document.querySelector(`${s} .srr-config-paint-row[data-line="${n + 1}"]`)!
               const box = document.querySelector<HTMLTextAreaElement>(`${s} textarea.srr-config-text`)!
               const cs = getComputedStyle(box)
               const probe = document.createElement("span")
               for (const k of [
                  "fontFamily",
                  "fontSize",
                  "fontWeight",
                  "letterSpacing",
                  "fontVariantLigatures",
                  "tabSize",
               ] as const)
                  probe.style[k] = cs[k]
               probe.style.whiteSpace = "pre"
               probe.style.position = "absolute"
               document.body.append(probe)
               const width = (t: string) => {
                  probe.textContent = t
                  return probe.getBoundingClientRect().width
               }
               const b = box.getBoundingClientRect()
               const start = b.left + box.clientLeft + parseFloat(cs.paddingLeft) - box.scrollLeft
               const out: { o: number; len: number; left: number; w: number; y: number; at: number }[] = []
               const line = row.textContent!
               let o = 0
               const walk = document.createTreeWalker(row, NodeFilter.SHOW_TEXT)
               for (let n = walk.nextNode(); n !== null; n = walk.nextNode()) {
                  const t = n as Text
                  for (let i = 0; i < t.length;) {
                     const len = (t.data.codePointAt(i) ?? 0) > 0xffff ? 2 : 1
                     const r = document.createRange()
                     r.setStart(t, i)
                     r.setEnd(t, i + len)
                     const q = r.getBoundingClientRect()
                     out.push({
                        o,
                        len,
                        left: q.left,
                        w: q.width,
                        y: q.top + q.height / 2,
                        at: start + width(line.slice(0, o)),
                     })
                     i += len
                     o += len
                  }
               }
               probe.remove()
               const view = { from: b.left + box.clientLeft, to: b.left + box.clientLeft + box.clientWidth }
               return { line, out, view }
            },
            CONFIG,
            line,
         )
      const caret = () => page.$eval(BOX, (e) => (e as HTMLTextAreaElement).selectionStart)
      const scrolls = () =>
         page.$eval(BOX, (e) => [(e as HTMLTextAreaElement).scrollTop, (e as HTMLTextAreaElement).scrollLeft])
      // The characters clicked, across the passes.
      const clicked = new Set<string>()
      // Each character of painted line l wholly in view: where the box's font puts it, and the box's
      // own layout at it.
      const pass = async (l: number) => {
         const m = await painted(l)
         expect(m.line).toBe(lines[l])
         const shown = m.out.filter((c) => c.left >= m.view.from && c.left + c.w <= m.view.to)
         expect(shown.length, lines[l]).toBeGreaterThan(30)
         for (const c of shown) {
            const ch = m.line.slice(c.o, c.o + c.len)
            const what = `line ${l}: ${JSON.stringify(ch)} at ${c.o}`
            // Where the box's font puts it, to half a pixel (a comment's italics and a tab included).
            expect(Math.abs(c.left - c.at), what).toBeLessThanOrEqual(0.5)
            // The box's own layout agrees to half a pixel: a click half a pixel left of the painted
            // glyph's middle puts the caret before it, half a pixel right of it after it, so the box's
            // glyph is within half a pixel of the painted one. With Alt held: a plain click on a field's
            // name opens it (config-nav.ts, D215), and Alt+click places the caret there.
            const mid = c.left + c.w / 2
            await page.keyboard.down("Alt")
            try {
               await page.mouse.click(mid - 0.5, c.y)
               expect((await caret()) - lineStart(lines, l), `${what}, left of its middle`).toBe(c.o)
               await page.mouse.click(mid + 0.5, c.y)
               expect((await caret()) - lineStart(lines, l), `${what}, right of its middle`).toBe(c.o + c.len)
            } finally {
               await page.keyboard.up("Alt")
            }
            clicked.add(ch)
         }
         return shown
      }
      try {
         await setText(page, text)
         // Down past the first rows, and sideways by a part of a character, so rows and glyphs are cut.
         const at = await page.$eval(BOX, (e) => {
            const box = e as HTMLTextAreaElement
            const lh = parseFloat(getComputedStyle(box).fontSize) * 1.45
            box.scrollTop = Math.round(17.3 * lh)
            box.scrollLeft = 37
            return [box.scrollTop, box.scrollLeft]
         })
         expect(at[0]).toBeGreaterThan(0)
         expect(at[1]).toBe(37)
         await frames(page)
         for (let l = 25; l <= 27; l++) await pass(l)
         expect(await scrolls()).toEqual(at)
         // Sideways to the long line's end: its last characters, hundreds of columns in.
         const end = await page.$eval(BOX, (e) => {
            const box = e as HTMLTextAreaElement
            box.scrollLeft = box.scrollWidth
            return [box.scrollTop, box.scrollLeft]
         })
         expect(end[1]).toBeGreaterThan(1000)
         await frames(page)
         const tail = await pass(27)
         // To its last characters: the last, "]", may end a fraction of a pixel past the client area
         // (the box's scroll width is its start padding and the line, in whole pixels).
         expect(lines[27].length - (tail.at(-1)!.o + tail.at(-1)!.len)).toBeLessThanOrEqual(1)
         expect(await scrolls()).toEqual(end)
         // Wide glyphs, emoji and the tab were among the characters clicked.
         for (const ch of ["🔥", "日", "本", "\t"]) expect(clicked, JSON.stringify(ch)).toContain(ch)
         // The colors are the document's highlights, on the rows' text: line 25's key, its value and its comment.
         const kinds = await page.evaluate((s) => {
            const row = document.querySelector(`${s} .srr-config-paint-row[data-line="26"]`)!
            const of = (k: string) =>
               [...(CSS.highlights.get(`srr-syn-${k}`) ?? [])]
                  .filter((r) => row.contains(r.startContainer))
                  .map((r) => (r.startContainer as Text).data.slice(r.startOffset, r.endOffset))
            return { key: of("key"), string: of("string"), comment: of("comment") }
         }, CONFIG)
         expect(kinds).toEqual({ key: ["title"], string: [lines[25].slice(9, -8)], comment: ["#not end"] })
         expect(await page.$eval(EDITOR, (e) => e.classList.contains("srr-config-plain"))).toBe(false)
      } finally {
         await close()
      }
   })

   it("the paint's text properties are the box's, those the box inherits included", async () => {
      const [page, close] = await openConfig()
      // Every computed property a line's layout depends on, of the box and of a paint row.
      const props = () =>
         page.evaluate((s) => {
            const keys = [
               "fontFamily",
               "fontSize",
               "fontWeight",
               "fontStyle",
               "fontStretch",
               "fontKerning",
               "fontVariantLigatures",
               "fontFeatureSettings",
               "fontVariationSettings",
               "lineHeight",
               "letterSpacing",
               "wordSpacing",
               "textTransform",
               "textIndent",
               "textAlign",
               "textRendering",
               "textShadow",
               "tabSize",
               "whiteSpace",
               "direction",
               // Not unicode-bidi: a row is a div, isolate by the UA, which on a block container is
               // normal's (only plaintext acts there).
            ] as const
            const of = (e: Element) => {
               const cs = getComputedStyle(e)
               return Object.fromEntries(keys.map((k) => [k, cs[k]]))
            }
            return {
               box: of(document.querySelector(`${s} textarea.srr-config-text`)!),
               row: of(document.querySelector(`${s} .srr-config-paint-row`)!),
            }
         }, CONFIG)
      try {
         const plain = await props()
         expect(plain.row).toEqual(plain.box)
         // A weight and a style the box inherits (font: inherit): the paint inherits them too.
         await page.$eval(`${CONFIG} .srr-config-main`, (e) => {
            const sheet = new CSSStyleSheet()
            sheet.replaceSync(".srr-test-heavy { font-weight: 700; font-style: oblique 10deg; }")
            document.adoptedStyleSheets = [...document.adoptedStyleSheets, sheet]
            e.classList.add("srr-test-heavy")
         })
         const heavy = await props()
         expect(heavy.box.fontWeight).toBe("700")
         expect(heavy.row).toEqual(heavy.box)
      } finally {
         await close()
      }
   })

   it("composition shows its text", async () => {
      const [page, close] = await openConfig()
      const shown = () =>
         page.evaluate(
            (s, p) => ({
               composing: document.querySelector(`${s} .srr-config-editor`)!.classList.contains("srr-config-composing"),
               plain: document.querySelector(`${s} .srr-config-editor`)!.classList.contains("srr-config-plain"),
               color: getComputedStyle(document.querySelector(`${s} textarea.srr-config-text`)!).color,
               paint: getComputedStyle(document.querySelector(p)!).visibility,
            }),
            CONFIG,
            PAINT,
         )
      try {
         await setText(page, "a: 1\nname: x\nc: 3\n")
         const colored = { composing: false, plain: false, color: "rgba(0, 0, 0, 0)", paint: "visible" }
         expect(await shown()).toEqual(colored)
         await page.$eval(BOX, (e) => {
            const box = e as HTMLTextAreaElement
            box.focus()
            box.setSelectionRange(12, 12) // after "name: x"
         })
         const cdp = await page.createCDPSession()
         await cdp.send("Input.imeSetComposition", { text: "日本", selectionStart: 2, selectionEnd: 2 })
         await frames(page)
         const during = await shown()
         expect(during.composing).toBe(true)
         expect(during.color).not.toBe("rgba(0, 0, 0, 0)")
         expect(during.paint).toBe("hidden")
         // A resize during it: the self-check waits (the box holds text the document has not yet).
         await page.setViewport({ width: 1200, height: 760 })
         await frames(page)
         expect((await shown()).plain).toBe(false)
         await cdp.send("Input.insertText", { text: "日本" })
         await frames(page)
         expect(await shown()).toEqual(colored)
         expect(await page.$eval(BOX, (e) => (e as HTMLTextAreaElement).value)).toBe("a: 1\nname: x日本\nc: 3\n")
         expect(await page.$eval(`${PAINT} .srr-config-paint-row[data-line="2"]`, (e) => e.textContent)).toBe(
            "name: x日本",
         )
         await cdp.detach()
      } finally {
         await close()
      }
   })

   it("colors switch off when the paint is offset", async () => {
      const [page, close] = await openConfig()
      const state = () =>
         page.evaluate(
            (s, p) => ({
               plain: document.querySelector(`${s} .srr-config-editor`)!.classList.contains("srr-config-plain"),
               color: getComputedStyle(document.querySelector(`${s} textarea.srr-config-text`)!).color,
               paint: getComputedStyle(document.querySelector(p)!).visibility,
            }),
            CONFIG,
            PAINT,
         )
      // The test-only faults: a class on the paint, its rule in a stylesheet the case builds. The
      // shift moves the whole layer 2 px; the widening spaces its characters 0.1 px apart, so its
      // origin stays where the box's is.
      const fault = (cls: "srr-test-shift" | "srr-test-wide", on: boolean) =>
         page.$eval(
            PAINT,
            (e, cls, on) => {
               if (!document.adoptedStyleSheets.some((s) => s.cssRules[0]?.cssText.startsWith(".srr-test-shift"))) {
                  const sheet = new CSSStyleSheet()
                  sheet.replaceSync(
                     ".srr-test-shift { translate: 2px 0; } .srr-test-wide .srr-config-paint-row { letter-spacing: 0.1px; }",
                  )
                  document.adoptedStyleSheets = [...document.adoptedStyleSheets, sheet]
               }
               e.classList.toggle(cls, on)
            },
            cls,
            on,
         )
      const shift = (on: boolean) => fault("srr-test-shift", on)
      try {
         await setText(page, "a: 1\nb: two words\nc: [x, 3]\n")
         await page.$eval(BOX, (e) => {
            const box = e as HTMLTextAreaElement
            box.focus()
            box.setSelectionRange(12, 12) // inside "two words"
         })
         // Aligned at mount: colors on.
         expect(await state()).toEqual({ plain: false, color: "rgba(0, 0, 0, 0)", paint: "visible" })
         await shift(true)
         await page.setViewport({ width: 1200, height: 760 })
         await page.waitForFunction(
            (s) => document.querySelector(s)!.classList.contains("srr-config-plain"),
            { timeout: 5_000 },
            EDITOR,
         )
         const off = await state()
         expect(off.color).not.toBe("rgba(0, 0, 0, 0)")
         expect(off.paint).toBe("hidden")
         // Back on the text: the next resize turns colors on again.
         await shift(false)
         await page.setViewport({ width: 1280, height: 800 })
         await page.waitForFunction(
            (s) => !document.querySelector(s)!.classList.contains("srr-config-plain"),
            { timeout: 5_000 },
            EDITOR,
         )
         expect(await state()).toEqual({ plain: false, color: "rgba(0, 0, 0, 0)", paint: "visible" })
         // Characters wider than the box's, the caret at the origin, where they agree: the column
         // (the run "b: two words", 1.2 px long at its end) turns colors off all the same.
         await page.$eval(BOX, (e) => (e as HTMLTextAreaElement).setSelectionRange(0, 0))
         await fault("srr-test-wide", true)
         await page.setViewport({ width: 1200, height: 760 })
         await page.waitForFunction(
            (s) => document.querySelector(s)!.classList.contains("srr-config-plain"),
            { timeout: 5_000 },
            EDITOR,
         )
         expect((await state()).paint).toBe("hidden")
         await fault("srr-test-wide", false)
         await page.setViewport({ width: 1280, height: 800 })
         await page.waitForFunction(
            (s) => !document.querySelector(s)!.classList.contains("srr-config-plain"),
            { timeout: 5_000 },
            EDITOR,
         )
         expect(await state()).toEqual({ plain: false, color: "rgba(0, 0, 0, 0)", paint: "visible" })
      } finally {
         await close()
      }
   })

   it("a mark's underline is the error color, over the token colors", async () => {
      const [page, close] = await openConfig()
      // Line 1 holds punctuation, a key and a string, and no descender: the band under its glyphs is
      // the underline's alone. A paint of the paint module over an editor the case reaches, so the
      // case can set its marks.
      const text = "feeds:\n  - title: Fresh deals here\n"
      const ROW = `${CONFIG} .srr-config-paint-row[data-line="2"]`
      type PaintWindow = EditorWindow & {
         drrConfigPaint: { paintLayer(ed: FoldEditor, schema: SchemaNode): Paint }
         drrSchema: { CONFIG_SCHEMA: SchemaNode }
         configPaint: Paint
      }
      // The row's pixels, as sRGB bytes, in a clip around it (the box blurred: no caret).
      const shot = async () => {
         const r = await page.$eval(ROW, (e) => {
            const b = e.getBoundingClientRect()
            return {
               x: Math.floor(b.left) - 4,
               y: Math.floor(b.top),
               w: Math.ceil(b.width) + 8,
               h: Math.ceil(b.height) + 2,
            }
         })
         const b64 = await page.screenshot({ clip: { x: r.x, y: r.y, width: r.w, height: r.h }, encoding: "base64" })
         const px = await page.evaluate(async (b) => {
            const bytes = Uint8Array.from(atob(b), (c) => c.charCodeAt(0))
            const bmp = await createImageBitmap(new Blob([bytes], { type: "image/png" }))
            const c = new OffscreenCanvas(bmp.width, bmp.height).getContext("2d")!
            c.drawImage(bmp, 0, 0)
            return { w: bmp.width, h: bmp.height, data: [...c.getImageData(0, 0, bmp.width, bmp.height).data] }
         }, b64)
         return { ...px, x: r.x }
      }
      try {
         await mountEditor(page, text)
         await loadModule(page, "manage/config-paint.ts", "drrConfigPaint")
         await loadModule(page, "config-schema.gen.ts", "drrSchema")
         await page.evaluate(() => {
            const w = window as unknown as PaintWindow
            w.configEditor.expandAll()
            w.configPaint = w.drrConfigPaint.paintLayer(w.configEditor, w.drrSchema.CONFIG_SCHEMA)
            ;(document.activeElement as HTMLElement | null)?.blur()
         })
         await frames(page)
         // The colors, as sRGB bytes (a canvas resolves any color syntax), each kind's tokens'
         // horizontal extents on the row, and where the indentation ends.
         const at = await page.evaluate((row) => {
            const c = document.createElement("canvas").getContext("2d")!
            const rgb = (color: string): number[] => {
               // An empty value would leave the last fill in place.
               if (color === "") throw new Error("no color")
               c.clearRect(0, 0, 1, 1)
               c.fillStyle = color
               c.fillRect(0, 0, 1, 1)
               return [...c.getImageData(0, 0, 1, 1).data.slice(0, 3)]
            }
            const e = document.querySelector(row)!
            const kinds: Record<string, number[]> = {}
            const spans: [string, number, number][] = []
            for (const k of ["key", "string", "punct"]) {
               kinds[k] = rgb(getComputedStyle(e, `::highlight(srr-syn-${k})`).color)
               for (const s of CSS.highlights.get(`srr-syn-${k}`) ?? []) {
                  // The row's tokens: not its indentation's range.
                  if (!e.contains(s.startContainer) || s.startContainer.parentElement!.matches(".srr-config-lead"))
                     continue
                  const r = document.createRange()
                  r.setStart(s.startContainer, s.startOffset)
                  r.setEnd(s.endContainer, s.endOffset)
                  const b = r.getBoundingClientRect()
                  spans.push([k, b.left, b.right])
               }
            }
            return {
               // --err is the management dialogs' token (dialog.srr-mdlg), read where the row has it.
               err: rgb(getComputedStyle(e).getPropertyValue("--err").trim()),
               bg: rgb(getComputedStyle(e.closest(".srr-config-paint")!).backgroundColor),
               kinds,
               spans,
               first: e.querySelector(".srr-config-lead")!.getBoundingClientRect().right,
            }
         }, ROW)
         expect(at.spans.map(([k]) => k).sort()).toEqual(["key", "punct", "punct", "string"])
         for (const [k, c] of Object.entries(at.kinds)) expect(at.err, k).not.toEqual(c)
         const before = await shot()
         await page.evaluate(() =>
            (window as unknown as PaintWindow).configPaint.setMarks([{ line: 1, message: "bad" }]),
         )
         await frames(page)
         const after = await shot()
         expect([after.w, after.h, after.x]).toEqual([before.w, before.h, before.x])
         // Each pixel the mark changed, as the color it is a blend of with the background: the one of
         // --err and the token colors that explains it best, when it is more color than background.
         const cands = { err: at.err, ...at.kinds }
         const seen: { x: number; as: string }[] = []
         for (let i = 0; i < after.data.length; i += 4) {
            const p = after.data.slice(i, i + 3)
            const q = before.data.slice(i, i + 3)
            if (p.reduce((n, v, j) => n + Math.abs(v - q[j]), 0) < 24) continue
            let best = { as: "", res: Infinity, a: 0 }
            for (const [as, c] of Object.entries(cands)) {
               const d = c.map((v, j) => v - at.bg[j])
               const o = p.map((v, j) => v - at.bg[j])
               const a = Math.max(
                  0,
                  Math.min(1, o.reduce((n, v, j) => n + v * d[j], 0) / d.reduce((n, v) => n + v * v, 0)),
               )
               const res = Math.hypot(...o.map((v, j) => v - a * d[j]))
               if (res < best.res) best = { as, res, a }
            }
            if (best.a >= 0.35) seen.push({ x: after.x + ((i / 4) % after.w) + 0.5, as: best.as })
         }
         const count = (as: string) => seen.filter((s) => s.as === as).length
         // The underline is --err, under every token, none of it a token's color; the indentation
         // has none.
         expect({ key: count("key"), string: count("string"), punct: count("punct") }).toEqual({
            key: 0,
            string: 0,
            punct: 0,
         })
         expect(count("err")).toBeGreaterThan(20)
         for (const [k, l, r] of at.spans)
            expect(
               seen.some((s) => s.as === "err" && s.x >= l && s.x <= r),
               `under ${k} ${l}..${r}`,
            ).toBe(true)
         expect(Math.min(...seen.map((s) => s.x))).toBeGreaterThanOrEqual(at.first - 1)
         // Taken off: the row as it was.
         await page.evaluate(() => (window as unknown as PaintWindow).configPaint.setMarks([]))
         await frames(page)
         expect((await shot()).data).toEqual(before.data)
      } finally {
         await close()
      }
   })

   it("dark and contrast", async () => {
      const [page, close] = await openConfig()
      // Each kind's color on a paint row (its highlight's) and style (a span of its class, as a
      // comment's), the body ink, the page's and the editor's backgrounds, as sRGB bytes (a canvas
      // resolves any color syntax).
      const colors = () =>
         page.evaluate(
            (p, kinds) => {
               const c = document.createElement("canvas").getContext("2d")!
               const rgb = (color: string): number[] => {
                  c.clearRect(0, 0, 1, 1)
                  c.fillStyle = color
                  c.fillRect(0, 0, 1, 1)
                  return [...c.getImageData(0, 0, 1, 1).data.slice(0, 3)]
               }
               const paint = document.querySelector(p)!
               const row = paint.querySelector(".srr-config-paint-row")!
               const root = getComputedStyle(document.documentElement)
               const out: Record<string, { rgb: number[]; italic: boolean }> = {}
               for (const k of kinds) {
                  const s = document.createElement("span")
                  s.className = `srr-syn-${k}`
                  s.textContent = "x"
                  row.append(s)
                  out[k] = {
                     rgb: rgb(getComputedStyle(row, `::highlight(srr-syn-${k})`).color),
                     italic: getComputedStyle(s).fontStyle === "italic",
                  }
                  s.remove()
               }
               return {
                  kinds: out,
                  fg: rgb(root.getPropertyValue("--fg").trim()),
                  bg: rgb(root.getPropertyValue("--bg").trim()),
                  editor: rgb(getComputedStyle(paint).backgroundColor),
               }
            },
            PAINT,
            KINDS,
         )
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
      const themes = [
         ["light", "no-preference"],
         ["dark", "no-preference"],
         ["light", "more"],
         ["dark", "more"],
      ] as const
      const seen: Record<string, Awaited<ReturnType<typeof colors>>> = {}
      try {
         for (const [scheme, contrast] of themes) {
            const theme = `${scheme}/${contrast}`
            await page.emulateMediaFeatures([
               { name: "prefers-color-scheme", value: scheme },
               { name: "prefers-contrast", value: contrast },
            ])
            await frames(page)
            const t = await colors()
            seen[theme] = t
            for (const k of KINDS) {
               const what = `${theme} ${k}`
               const { rgb, italic } = t.kinds[k]
               // An error is plain text: the body ink. Every other kind is a color of its own.
               if (k === "error") expect(rgb, what).toEqual(t.fg)
               else expect(rgb, what).not.toEqual(t.fg)
               if (k !== "punct") {
                  expect(ratio(rgb, t.bg), `${what} on --bg`).toBeGreaterThanOrEqual(4.5)
                  expect(ratio(rgb, t.editor), `${what} on the editor`).toBeGreaterThanOrEqual(4.5)
               }
               expect(italic, what).toBe(k === "comment")
            }
         }
         // Each theme has its own colors: dark is not light, and high contrast moves every kind in both.
         expect(seen["dark/no-preference"].bg).not.toEqual(seen["light/no-preference"].bg)
         for (const k of KINDS.filter((k) => k !== "error")) {
            expect(seen["dark/no-preference"].kinds[k].rgb, k).not.toEqual(seen["light/no-preference"].kinds[k].rgb)
            expect(seen["light/more"].kinds[k].rgb, k).not.toEqual(seen["light/no-preference"].kinds[k].rgb)
            expect(seen["dark/more"].kinds[k].rgb, k).not.toEqual(seen["dark/no-preference"].kinds[k].rgb)
         }
      } finally {
         await close()
      }
   })

   it("scan speed", async () => {
      const [page, close] = await openConfig()
      const text = liveDoc()
      expect(text.split("\n").length).toBeGreaterThanOrEqual(1000)
      try {
         await loadModule(page, "manage/config-syntax.ts", "drrSyntax")
         await loadModule(page, "config-schema.gen.ts", "drrSchema")
         const runs = await page.evaluate((t) => {
            const w = window as unknown as {
               drrSyntax: { scan(text: string, schema: SchemaNode): Syntax }
               drrSchema: { CONFIG_SCHEMA: SchemaNode }
            }
            const { scan } = w.drrSyntax
            const schema = w.drrSchema.CONFIG_SCHEMA
            for (let i = 0; i < 5; i++) scan(t, schema)
            const out: number[] = []
            for (let i = 0; i < 20; i++) {
               const t0 = performance.now()
               const s = scan(t, schema)
               out.push(performance.now() - t0)
               if (s.lines.length < 1000) throw new Error("the scan lost lines")
            }
            return out.sort((a, b) => a - b)
         }, text)
         // 2 ms in the merge gate, which runs locally. A CI runner (CI set, as GitHub Actions sets
         // it) measured the same scan about 3 times slower, so there the budget is 6 ms (D235).
         const budget = process.env.CI ? 6 : 2
         expect((runs[9] + runs[10]) / 2).toBeLessThan(budget) // the median of 20
      } finally {
         await close()
      }
   })
})

// manage/config-outline-view.ts — the Configuration dialog's outline view
// (D205): the document as collapsible blocks over the partition
// in config-outline.ts. A section is a details; a collection holds its head as
// a read-only pre and one details per entry, an about or scalar section holds
// its single box directly. Every block starts closed.
//
// A box (a textarea) is created lazily, when its block first opens; text()
// reads the model, so an entry never opened needs none. Typing updates the
// model's text for that entry, the box's rows, the summaries and the box's
// name (aria-label: "<section>: <entry summary>", or a section box's summary),
// then calls onInput: it never re-splits the document and never replaces a
// node, so a large document stays as responsive as a small one. Only load()
// re-splits, and it restores the open blocks by key ("<section>" /
// "<section>/<entry>").
//
// reveal(line) goes to a line of the text as it is now. anchor(line) resolves
// a line now to its entry and the line in it, and goes there later however
// the other entries grew meanwhile (an error's line, counted in the text a
// Review posted); once a re-split has dropped that entry it goes to the
// document's line, as reveal does. Either selects the line, or with select
// false puts the caret at its start, so typing replaces nothing. openWhere
// opens every block whose text a test matches (a merged text's conflict
// notes), its section too.
import { entrySummary, joinDoc, locateLine, sectionSummary, splitDoc } from "./config-outline"
import type { Outline, OutlineEntry, OutlineSection } from "./config-outline"
import { h } from "./kit"

export interface OutlineView {
   el: HTMLElement
   text(): string
   load(text: string): void
   setReadOnly(ro: boolean): void
   expandAll(): void
   collapseAll(): void
   reveal(line: number, select?: boolean): boolean
   anchor(line: number): ((select: boolean) => void) | null
   openWhere(match: (text: string) => boolean): void
   focus(): void
}

interface Block {
   key: string
   el: HTMLDetailsElement
   box: HTMLTextAreaElement | null
   ensure(): void
}

// A box's visual lines: a final newline leaves one more (empty) line for the caret.
const visualRows = (text: string): number => Math.max(1, text.split("\n").length)

// The pixel height of one line of a box: its computed line height, else the font size times 1.45, else 16.
function lineHeightOf(box: HTMLElement): number {
   const cs = getComputedStyle(box)
   const lh = parseFloat(cs.lineHeight)
   if (lh > 0) return lh
   const fs = parseFloat(cs.fontSize)
   return fs > 0 ? fs * 1.45 : 16
}

export function outlineView(onInput: () => void): OutlineView {
   const el = h("div", { class: "srr-config-outline" })
   const openKeys = new Set<string>()
   let model: Outline = { sections: [] }
   let readOnly = false
   let blocks = new Map<HTMLDetailsElement, Block>()
   // The blocks of the current split, by section index then entry index (-1: the section's own box).
   let secBlocks: Block[] = []
   let entBlocks: Block[][] = []

   function openBlock(b: Block): void {
      b.el.open = true
      openKeys.add(b.key)
      b.ensure()
   }

   function makeBlock(key: string, summary: HTMLElement, cls: string, fill: (b: Block) => void): Block {
      const el = h("details", { class: cls, "data-key": key.slice(key.lastIndexOf("/") + 1) }, summary)
      const b: Block = { key, el, box: null, ensure: () => fill(b) }
      blocks.set(el, b)
      el.addEventListener("toggle", () => {
         if (blocks.get(el) !== b) return
         if (el.open) {
            openKeys.add(key)
            b.ensure()
         } else openKeys.delete(key)
      })
      return b
   }

   // The box of one entry, created once; its input handler is the whole edit path. refresh repaints the
   // summaries the entry's text shows in and returns the box's name.
   function makeBox(e: OutlineEntry, b: Block, refresh: () => string): void {
      if (b.box) return
      const box = h("textarea", {
         class: "srr-config-box",
         rows: visualRows(e.text),
         spellcheck: false,
         autocapitalize: "off",
         wrap: "off",
      })
      box.value = e.text
      box.readOnly = readOnly
      box.setAttribute("aria-label", refresh())
      box.addEventListener("input", () => {
         e.text = box.value
         box.rows = visualRows(e.text)
         box.setAttribute("aria-label", refresh())
         onInput()
      })
      b.box = box
      b.el.append(box)
   }

   function build(): void {
      blocks = new Map()
      secBlocks = []
      entBlocks = []
      const kids: Node[] = []
      model.sections.forEach((s: OutlineSection) => {
         const sumEl = h("summary")
         const refreshSec = (): string => {
            const t = sectionSummary(s)
            sumEl.textContent = t
            return t
         }
         const sb = makeBlock(s.key, sumEl, "srr-config-sec", (b) => {
            if (s.kind !== "collection") makeBox(s.entries[0], b, refreshSec)
         })
         secBlocks.push(sb)
         const eb: Block[] = []
         entBlocks.push(eb)
         if (s.kind === "collection") {
            sb.el.append(h("pre", { class: "srr-config-head" }, s.head))
            for (const e of s.entries) {
               const label = h("span", { class: "label" })
               const detail = h("span", { class: "detail" })
               const paint = (): string => {
                  const sm = entrySummary(s, e)
                  label.textContent = sm.label
                  detail.textContent = sm.detail
                  return `${s.key}: ${sm.label}`
               }
               paint()
               const b = makeBlock(`${s.key}/${e.key}`, h("summary", null, label, detail), "srr-config-entry", (bb) =>
                  makeBox(e, bb, () => {
                     refreshSec()
                     return paint()
                  }),
               )
               eb.push(b)
               sb.el.append(b.el)
            }
         }
         // Once per section, after its entries: its count reads every entry.
         refreshSec()
         kids.push(sb.el)
      })
      el.replaceChildren(...kids)
      for (const b of blocks.values()) if (openKeys.has(b.key)) openBlock(b)
   }

   function open(si: number, ei: number): Block {
      openBlock(secBlocks[si])
      if (ei < 0 || model.sections[si].kind !== "collection") return secBlocks[si]
      openBlock(entBlocks[si][ei])
      return entBlocks[si][ei]
   }

   function setAll(on: boolean): void {
      if (on) for (const b of blocks.values()) openBlock(b)
      else {
         for (const b of blocks.values()) b.el.open = false
         openKeys.clear()
      }
   }

   function reveal(line: number, select = true): boolean {
      const at = locateLine(model, line)
      if (!at) return false
      show(at.section, at.entry, at.line, select)
      return true
   }

   function anchor(line: number): ((select: boolean) => void) | null {
      const at = locateLine(model, line)
      if (!at) return null
      const s = model.sections[at.section]
      const e = at.entry < 0 ? null : s.entries[at.entry]
      return (select) => {
         const si = model.sections.indexOf(s)
         const ei = e === null ? -1 : s.entries.indexOf(e)
         if (si < 0 || (e !== null && ei < 0)) reveal(line, select)
         else show(si, ei, at.line, select)
      }
   }

   // show opens the blocks holding line n of section si's entry ei (-1: its head) and goes to that line.
   function show(si: number, ei: number, n: number, select: boolean): void {
      const s = model.sections[si]
      const b = open(si, ei < 0 && s.kind !== "collection" ? 0 : ei)
      if (ei < 0 && s.kind === "collection") {
         b.el.querySelector<HTMLElement>(":scope > pre.srr-config-head")?.scrollIntoView?.({ block: "nearest" })
         return
      }
      const box = b.box
      if (!box) return
      const text = box.value
      let start = 0
      for (let k = n - 1; k > 0 && start >= 0; k--) {
         const nl = text.indexOf("\n", start)
         start = nl < 0 ? -1 : nl + 1
      }
      if (start < 0) start = text.length // the box has fewer lines now: its end
      let end = text.indexOf("\n", start)
      if (end < 0) end = text.length
      if (end > start && text[end - 1] === "\r") end--
      box.focus({ preventScroll: true })
      box.setSelectionRange(start, select ? end : start)
      // The outline is the scroll container: put the line's top in the middle of it.
      const pad = parseFloat(getComputedStyle(box).paddingTop) || 0
      const top =
         box.getBoundingClientRect().top -
         el.getBoundingClientRect().top +
         el.scrollTop +
         pad +
         (n - 1) * lineHeightOf(box)
      el.scrollTop = Math.max(0, top - el.clientHeight / 2)
   }

   function openWhere(match: (text: string) => boolean): void {
      model.sections.forEach((s, si) => {
         if (s.kind !== "collection") {
            if (match(s.entries[0].text)) openBlock(secBlocks[si])
            return
         }
         if (match(s.head)) openBlock(secBlocks[si])
         s.entries.forEach((e, ei) => {
            if (match(e.text)) open(si, ei)
         })
      })
   }

   return {
      el,
      text: () => joinDoc(model),
      load(text) {
         model = splitDoc(text)
         build()
      },
      setReadOnly(ro) {
         readOnly = ro
         for (const b of blocks.values()) if (b.box) b.box.readOnly = ro
      },
      expandAll: () => setAll(true),
      collapseAll: () => setAll(false),
      reveal,
      anchor,
      openWhere,
      focus() {
         const shown = [...el.querySelectorAll<HTMLTextAreaElement>("textarea")].find((t) => {
            for (let p = t.parentElement; p && p !== el; p = p.parentElement) {
               if (p instanceof HTMLDetailsElement && !p.open) return false
            }
            return true
         })
         if (shown) shown.focus()
         else el.querySelector("summary")?.focus()
      },
   }
}

// manage/config-outline-view.ts — the Configuration dialog's outline view
// (D205): the document as collapsible blocks over the partition
// in config-outline.ts. A section is a details; a collection holds its head as
// a read-only pre and one details per entry, an about or scalar section holds
// its single box directly. Every block starts closed.
//
// A box (a textarea) is created lazily, when its block first opens; text()
// reads the model, so an entry never opened needs none. Typing updates the
// model's text for that entry, the box's rows and the summaries, then calls
// onInput: it never re-splits the document and never replaces a node, so a
// large document stays as responsive as a small one. Only load() re-splits,
// and it restores the open blocks by key ("<section>" / "<section>/<entry>").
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
   reveal(line: number): boolean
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

   // The box of one entry, created once; its input handler is the whole edit path.
   function makeBox(e: OutlineEntry, b: Block, refresh: () => void): void {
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
      box.addEventListener("input", () => {
         e.text = box.value
         box.rows = visualRows(e.text)
         refresh()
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
         const sumEl = h("summary", null, sectionSummary(s))
         const refreshSec = () => {
            sumEl.textContent = sectionSummary(s)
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
               const refresh = () => {
                  const sm = entrySummary(s, e)
                  label.textContent = sm.label
                  detail.textContent = sm.detail
                  refreshSec()
               }
               refresh()
               const b = makeBlock(`${s.key}/${e.key}`, h("summary", null, label, detail), "srr-config-entry", (bb) =>
                  makeBox(e, bb, refresh),
               )
               eb.push(b)
               sb.el.append(b.el)
            }
         }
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

   function reveal(line: number): boolean {
      const at = locateLine(model, line)
      if (!at) return false
      const s = model.sections[at.section]
      const b = open(at.section, at.entry < 0 && s.kind !== "collection" ? 0 : at.entry)
      if (at.entry < 0 && s.kind === "collection") {
         b.el.querySelector<HTMLElement>(":scope > pre.srr-config-head")?.scrollIntoView?.({ block: "nearest" })
         return true
      }
      const box = b.box
      if (!box) return true
      const text = box.value
      let start = 0
      for (let n = at.line - 1; n > 0; n--) start = text.indexOf("\n", start) + 1
      let end = text.indexOf("\n", start)
      if (end < 0) end = text.length
      if (end > start && text[end - 1] === "\r") end--
      box.focus({ preventScroll: true })
      box.setSelectionRange(start, end)
      // The outline is the scroll container: put the line's top in the middle of it.
      const pad = parseFloat(getComputedStyle(box).paddingTop) || 0
      const top =
         box.getBoundingClientRect().top -
         el.getBoundingClientRect().top +
         el.scrollTop +
         pad +
         (at.line - 1) * lineHeightOf(box)
      el.scrollTop = Math.max(0, top - el.clientHeight / 2)
      return true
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

// manage/config-value-box.ts — the configuration editor's value box (D214): one text value
// of the document edited raw, in a dialog over the Settings page, and written back as YAML that reads as
// exactly that value.
//
// Opening: F2 in the editor's box (no modifier), or a press on the ✎ drawn at the end of the caret's
// line, when the caret's line holds a text value: the value scalar readScalar finds on the line
// (config-scalar.ts: a mapping value or a list item, wherever on its line the caret is; a block's or a
// quoted value's later line has it too), whose schema node (nodeAt over the line reader's path at the
// scalar's start, config-syntax.ts) is a text; a member the schema does not know is a text when YAML
// reads it as one (quoted, a block, or a plain scalar the reader takes for a string or a step). A key
// that opens a collection, a comment, a number, a yes/no and a blank line open nothing, and nothing
// opens while the box is read-only or composing. The dialog (dialog.ts, `srr-mdlg srr-config-box`) is
// titled with the value's path in words, `feeds › 12 Foo › pipe › 4`: a key as itself, a list item by
// the values of its node's `label` members in the document (`new` in place of the first when the item
// has none: an entry still to be created), else by its 1-based index.
//
// Inside: a textarea holding the raw value (no quotes, no escapes, no indentation). A node with `prose`
// wraps; any other does not (wrap=off), in the editor's monospace font. A node holding YAML (`yaml`: a
// transform's spec) opens instead in a second folding editor (config-editor.ts) with its own colors
// (config-paint.ts) and documentation cards (config-docs-view.ts, over the steps passed in) over that
// node's schema, and its own value box, mounted here again with the path so far as its title's prefix:
// F2 there opens a box for an inner value (a prompt, a template) over this one, whose Done writes into
// the nested editor, as one step of its history, and the nested editor's Done writes the whole spec into
// the document. It has no suggestions; its box's description names F2 and Ctrl+Shift+Space. Done (the
// button, Ctrl/Cmd+Enter) writes the value back and closes; Cancel and Escape (dialog.ts's dismiss) close
// and write nothing, but an Escape that dismisses a card in the nested editor is the card's alone. Focus
// goes back to the editor's box (dialog.ts).
//
// Write-back: placeScalar (config-scalar.ts) gives the text for the scalar's span, in the style the
// value needs (prose folded within 100 columns, as the server folds it), the comment of its line kept,
// and the editor's replace writes it as one undoable step, through the fold model, whatever folded
// lines the span holds (D209: only this explicit action, and a suggestion taken, may replace hidden
// lines). An unchanged value writes nothing: the value as the textarea showed it or as the nested editor
// loaded it. Neither does a document that moved while the box was up (nothing edits it under a modal
// dialog, but a load could). The box never writes a value that would not read back as typed: before
// writing, readScalar reads the edited document at the scalar's start, and when it finds no value or
// another one (a quoted value before a line whose leading whitespace holds a tab, which yaml.v3 refuses),
// Done writes nothing and the box stays open with a message under the field
// (div.formerr.srr-config-box-err, role alert) saying so. Nor does it write a value holding a carriage
// return (a double-quoted "\r"), which the textarea and the nested editor turn into a line break, so an
// edit anywhere in it would change that character too: such a value opens read-only, the message saying
// why already under the field, and its Done writes nothing.
//
// The ✎: span.srr-config-fold-line.srr-config-pen-line in the editor's overlay, laid out as a fold
// hint's line is (manage.css): a hidden copy of the caret's row's text, then, when the row is a folded
// line, a hidden copy of its ⋯ hint, then span.srr-config-pen one character after, the only part that
// takes the pointer; so the layout puts the ✎ after the row's last glyph, wide ones included. It sits at
// the row's place (padTop + row × lh, padLeft, less the box's scroll: the geometry the margin's rows
// use) and follows the caret, every change, draw and placement; it hides with no text value at the
// caret, while read-only and during a composition. It is a span, not a button: the overlay is
// aria-hidden, and F2 is the keyboard's way in. A press on it keeps the focus in the box.
//
// No member of the document is named here: what a value is (text, prose, YAML, its label members)
// comes from the schema passed in.

import { closeDialog, openDialog } from "../dialog"
import { docsView } from "./config-docs-view"
import { foldEditor, type FoldEditor } from "./config-editor"
import { paintLayer, type Paint } from "./config-paint"
import { placeScalar, readScalar, type Scalar } from "./config-scalar"
import { nodeAt, type SchemaNode, type StepDoc } from "./config-schema"
import { pathAt, tokenAt, type Seg, type Syntax } from "./config-syntax"
import { h } from "./kit"

const SEP = " › "
// Done's message when the value would not read back as typed where it stands.
const DECLINED = "This value cannot be written here as typed. Edit it in the text instead."
// The message a value holding a carriage return opens with: the field would write it as a line break.
const CR_DECLINED =
   "This value holds a carriage return, which the box would write as a line break. Edit it in the text instead."
// The nested editor's keys, after the folding's in its box's description: its own boxes and its cards.
const NESTED_KEYS =
   "F2 edits the value at the cursor in a box; Ctrl+Shift+Space says what the field at the cursor does."

// The text value at the caret: its scalar in the text it was read from, its node and its path.
interface Target {
   text: string
   sc: Scalar
   node: SchemaNode | null
   path: Seg[]
}

export function valueBox(ed: FoldEditor, paint: Paint, schema: SchemaNode, steps: StepDoc[]): { dispose(): void } {
   return mount(ed, paint, schema, steps, [])
}

// Whether a scalar is text: its node's kind, or with no node, how YAML reads it.
function isText(syn: Syntax, sc: Scalar, node: SchemaNode | null): boolean {
   if (node !== null) return node.kind === "text"
   if (sc.style !== "plain") return true
   const k = tokenAt(syn, sc.from)?.kind
   return k === "string" || k === "step"
}

// The textarea's rows: the value's lines (prose: about 80 characters a line) and one more, from 4 to 20.
function rowsFor(value: string, prose: boolean): number {
   const lines = prose ? Math.ceil(value.length / 80) : value.split("\n").length
   return Math.min(20, Math.max(4, lines + 1))
}

const samePath = (a: Seg[], b: Seg[]): boolean => a.length === b.length && a.every((s, i) => s === b[i])

// The value of the member at `path` (a list item's member), read on the first line with that path (its
// key's line), or null when the item has none.
function memberValue(syn: Syntax, path: Seg[]): string | null {
   for (const L of syn.lines) if (samePath(L.path, path)) return readScalar(syn.text, L.start)?.value ?? null
   return null
}

// A path in words: a key as itself, a list item by its label members' values, else its 1-based index.
function words(syn: Syntax, schema: SchemaNode, path: Seg[]): string[] {
   const out: string[] = []
   let n: SchemaNode | null = schema
   for (let i = 0; i < path.length; i++) {
      const seg = path[i]
      if (typeof seg === "string") out.push(seg)
      else {
         const list: SchemaNode | null = n?.yaml ?? n
         const label = list?.kind === "list" ? list.item?.label : undefined
         if (label === undefined || label.length === 0) out.push(String(seg + 1))
         else {
            const at = path.slice(0, i + 1)
            const vals = label.map((m) => memberValue(syn, [...at, m]))
            out.push([vals[0] ?? "new", ...vals.slice(1).filter((v) => v !== null)].join(" "))
         }
      }
      n = n === null ? null : nodeAt(n, [seg])
   }
   return out
}

function mount(
   ed: FoldEditor,
   paint: Paint,
   schema: SchemaNode,
   steps: StepDoc[],
   prefix: string[],
): { dispose(): void } {
   let open: HTMLDialogElement | null = null
   let composing = false
   let disposed = false
   // The ✎'s box row.
   let row = 0

   function target(): Target | null {
      if (disposed || composing || ed.box.readOnly) return null
      const text = ed.text()
      const sc = readScalar(text, ed.caret())
      if (sc === null) return null
      const syn = paint.syntax()
      const path = pathAt(syn, sc.from)
      const node = nodeAt(schema, path)
      return isText(syn, sc, node) ? { text, sc, node, path } : null
   }

   function openBox(): boolean {
      if (open !== null) return false
      const t = target()
      if (t === null) return false
      const title = [...prefix, ...words(paint.syntax(), schema, t.path)]
      const label = title.join(SEP)
      const prose = t.node?.prose === true
      const yaml = t.node?.yaml
      // A carriage return the field would turn into a line break: shown read-only, never written.
      const cr = t.sc.value.includes("\r")
      let read: () => string
      let shown: string
      let field: HTMLElement
      let teardown = (): void => {}
      if (yaml !== undefined) {
         const inner = foldEditor()
         inner.load(t.sc.value)
         inner.box.setAttribute("aria-label", label)
         inner.describe(NESTED_KEYS)
         inner.setReadOnly(cr)
         const innerPaint = paintLayer(inner, yaml)
         const innerDocs = docsView(inner, innerPaint, yaml, steps)
         const innerBox = mount(inner, innerPaint, yaml, steps, title)
         read = () => inner.text()
         shown = inner.text()
         field = inner.el
         teardown = () => {
            innerBox.dispose()
            innerDocs.dispose()
            innerPaint.dispose()
            inner.dispose()
         }
      } else {
         const ta = h("textarea", {
            class: prose ? "srr-config-box-text srr-config-box-prose" : "srr-config-box-text",
            wrap: prose ? "soft" : "off",
            rows: rowsFor(t.sc.value, prose),
            spellcheck: prose ? "true" : "false",
            autocapitalize: "off",
            autocomplete: "off",
            "aria-label": label,
         })
         ta.value = t.sc.value
         ta.readOnly = cr
         read = () => ta.value
         shown = ta.value
         field = ta
      }
      let d: HTMLDialogElement | null = null
      const err = h("div", { class: "formerr srr-config-box-err", role: "alert" }, cr ? CR_DECLINED : "")
      const done = (): void => {
         if (d === null) return
         if (cr) {
            err.textContent = CR_DECLINED
            return
         }
         const value = read()
         const e = value === shown || ed.text() !== t.text ? null : placeScalar(t.text, t.sc, value, prose)
         if (e !== null) {
            const out = t.text.slice(0, e.from) + e.text + t.text.slice(e.to)
            if (readScalar(out, t.sc.from)?.value !== value) {
               err.textContent = DECLINED
               return
            }
         }
         closeDialog(d)
         if (e !== null) ed.replace(e.from, e.to, e.text)
      }
      const cancel = (): void => {
         if (d !== null) closeDialog(d)
      }
      const buttons = h(
         "div",
         { class: "row" },
         h("button", { class: "btn", type: "button", onclick: cancel }, "Cancel"),
         h("button", { class: "btn primary", type: "button", onclick: done }, "Done"),
      )
      d = openDialog(
         "srr-mdlg srr-config-box" + (yaml !== undefined ? " srr-config-box-yaml" : ""),
         [h("h3", null, label), field, err, buttons],
         {
            label,
            onClose: () => {
               open = null
               d = null
               teardown()
            },
         },
      )
      open = d
      d.addEventListener("keydown", (e) => {
         if (e.key !== "Enter" || !(e.ctrlKey || e.metaKey) || e.altKey || e.shiftKey || e.isComposing) return
         e.preventDefault()
         done()
      })
      ;(field instanceof HTMLTextAreaElement ? field : field.querySelector("textarea"))?.focus()
      return true
   }

   const onKey = (e: KeyboardEvent): void => {
      if (e.key !== "F2" || e.ctrlKey || e.metaKey || e.altKey || e.shiftKey || e.isComposing) return
      if (openBox()) e.preventDefault()
   }
   ed.box.addEventListener("keydown", onKey)

   const penText = h("span", { class: "srr-config-fold-text" })
   const penSkip = h("span", { class: "srr-config-fold-text srr-config-pen-skip" })
   const pen = h(
      "span",
      {
         class: "srr-config-pen",
         title: "Edit this value (F2)",
         onmousedown: (e: Event) => e.preventDefault(),
         onclick: () => openBox(),
      },
      "✎",
   )
   const penLine = h("span", { class: "srr-config-fold-line srr-config-pen-line" }, penText, penSkip, pen)
   penLine.hidden = true
   ed.overlay.append(penLine)

   function place(): void {
      if (penLine.hidden) return
      const { lh, padTop, padLeft } = ed.geometry()
      penLine.style.top = `${padTop + row * lh - ed.box.scrollTop}px`
      penLine.style.left = `${padLeft - ed.box.scrollLeft}px`
   }

   // The ✎ on the caret's row, or hidden.
   function update(): void {
      if (target() === null) {
         penLine.hidden = true
         return
      }
      const v = ed.box.value
      const p = ed.box.selectionEnd
      const start = v.lastIndexOf("\n", p - 1) + 1
      const end = v.indexOf("\n", p)
      row = 0
      for (let i = v.indexOf("\n"); i >= 0 && i < start; i = v.indexOf("\n", i + 1)) row++
      penText.textContent = v.slice(start, end < 0 ? v.length : end)
      // A folded line's row ends in its ⋯ hint: the hint of the fold hiding the line after it.
      const line = ed.rowLine(row)
      penSkip.textContent = line >= 0 ? (ed.hintOf(line + 1)?.textContent ?? "") : ""
      penLine.hidden = false
      place()
   }

   const off = [
      ed.onCaret(update),
      ed.onChange(update),
      ed.onDraw(update),
      ed.onPlace(place),
      ed.onComposition((on) => {
         composing = on
         update()
      }),
   ]

   return {
      dispose(): void {
         if (disposed) return
         disposed = true
         for (const u of off) u()
         ed.box.removeEventListener("keydown", onKey)
         penLine.remove()
         if (open !== null) closeDialog(open)
      },
   }
}

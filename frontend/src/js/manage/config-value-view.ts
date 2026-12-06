// manage/config-value-view.ts — the configuration editor's value view (D215): one text value of
// the document opened in place of the editor, edited raw and written back as YAML that reads as exactly
// that value. It carries D214's value box without its dialog: the view has no buttons, no title, no keys
// of its own and no way in or out. Opening it, leaving it, its keys and its path are the navigation's
// (config-nav.ts); the view is the field and commit().
//
// The target (ValueTarget): the value's scalar in the parent's text as it is when the view opens
// (readScalar, config-scalar.ts) and its schema node (null for a member the schema does not know). The
// parent is the FoldEditor the value was read from; the view keeps its text as it opened.
//
// The DOM: div.srr-config-value holding the field, then div.formerr.srr-config-value-err[role=alert],
// empty while there is nothing to say. The field is a textarea.srr-config-value-text holding the raw
// value (no quotes, no escapes, no indentation), aria-label the path in words the caller passes. A node
// with `prose` adds .srr-config-value-prose and wraps (wrap=soft, spellcheck on); any other does not
// (wrap=off, spellcheck off). Every node gets autocapitalize=off and autocomplete=off. The textarea has no
// rows: it fills the pane its owner gives it (the CSS is the navigation's). A node holding YAML (`yaml`: a
// transform's spec) opens instead a nested folding editor (config-editor.ts) loaded with the value, its
// box's aria-label the same, colored over that node's schema (config-paint.ts) with its documentation
// cards (config-docs-view.ts, over the steps passed in). It has no suggestions, and no value view of its
// own: the navigation mounts its doors, and the editing keys (config-keys.ts, D216). The view's `nested` is
// that editor, its paint and its schema (the node's `yaml`), null for a raw value.
//
// commit() is the only write. The result is "unchanged", "written" or "refused":
//   - A value holding a carriage return (a double-quoted "\r") opens read-only, the message already under
//     the field, because the field turns it into a line break and an edit anywhere in it would change
//     that character too. commit() on it is "refused" and writes nothing.
//   - A value equal to what the field opened with, or a parent whose text moved since the target was
//     read, is "unchanged": nothing is written. Navigating changes no byte.
//   - Otherwise placeScalar (config-scalar.ts) gives the text for the scalar's span, in the style the
//     value needs (prose folded within 100 columns, as the server folds it), the comment of its line
//     kept. The view never writes a value that would not read back as typed: when readScalar over the
//     edited text finds no value or another one at the scalar's start (a quoted value before a line
//     whose leading whitespace holds a tab, which yaml.v3 refuses), nothing is written, the result is
//     "refused" and the message says so.
//   - Else the parent's replace writes it as one undoable step, through its fold model (D209: only this
//     explicit action may replace hidden lines), and the result is "written". The view is then spent: the
//     navigation disposes it, and a second commit() writes nothing. A replace that wrote nothing (the
//     parent read-only, as during a Review, or composing) leaves the parent's text as it was: the result is
//     "refused", the view stays open with the message that it could not be written now, and a later
//     commit() tries again.
// The message clears on the next input in the field. pending() is whether the field holds now what it
// did not open with (a nested editor: its text()).
//
// No member of the document is named here: what a value is (text, prose, YAML) comes from the schema.

import { docsView, type DocsView } from "./config-docs-view"
import { entryName } from "./config-doors"
import { foldEditor, type FoldEditor } from "./config-editor"
import { paintLayer, type Paint } from "./config-paint"
import { placeScalar, readScalar, type Scalar } from "./config-scalar"
import type { SchemaNode, StepDoc } from "./config-schema"
import { h } from "./kit"

// The value's scalar in the parent's text, and its node.
export interface ValueTarget {
   sc: Scalar
   node: SchemaNode | null
}
export type Commit = "unchanged" | "written" | "refused"
// A value holding YAML's nested editor, its colors and the schema it is read with.
export interface Nested {
   editor: FoldEditor
   paint: Paint
   schema: SchemaNode
}
export interface ValueView {
   el: HTMLElement
   nested: Nested | null // null for a raw value
   focus(): void
   pending(): boolean
   commit(): Commit
   dispose(): void
}

// The message when the value would not read back as typed where it stands.
const DECLINED = "This value cannot be written here as typed. Edit it in the text instead."
// The message when the parent takes no write now (read-only during a Review, or composing).
const NOT_NOW = "This value could not be written now. Try again."
// The message a value holding a carriage return opens with: the field would write it as a line break.
const CR_DECLINED =
   "This value holds a carriage return, which the field would write as a line break. Edit it in the text instead."

export function valueView(into: FoldEditor, t: ValueTarget, o: { label: string; steps: StepDoc[] }): ValueView {
   // The parent's text as the value opened.
   const opened = into.text()
   const prose = t.node?.prose === true
   const yaml = t.node?.yaml
   const cr = t.sc.value.includes("\r")
   const err = h("div", { class: "formerr srr-config-value-err", role: "alert" }, cr ? CR_DECLINED : "")
   let read: () => string
   let shown: string
   let field: HTMLElement
   let focus: () => void
   let nested: Nested | null = null
   let docs: DocsView | null = null
   let off = (): void => {}
   if (yaml !== undefined) {
      // A folded entry's hint names it by the spec's schema labels, read on the paint's scan, which
      // the first load's hints read: the paint is mounted before it.
      const inner = foldEditor({ entryName: (l) => entryName(paint.syntax(), yaml, l, inner.regionEnd(l)) })
      const paint = paintLayer(inner, yaml)
      inner.load(t.sc.value)
      inner.box.setAttribute("aria-label", o.label)
      inner.setReadOnly(cr)
      docs = docsView(inner, paint, yaml, o.steps)
      nested = { editor: inner, paint, schema: yaml }
      read = () => inner.text()
      shown = inner.text()
      field = inner.el
      focus = () => inner.focus()
      off = inner.onChange(() => {
         err.textContent = ""
      })
   } else {
      const ta = h("textarea", {
         class: prose ? "srr-config-value-text srr-config-value-prose" : "srr-config-value-text",
         wrap: prose ? "soft" : "off",
         spellcheck: prose ? "true" : "false",
         autocapitalize: "off",
         autocomplete: "off",
         "aria-label": o.label,
      })
      ta.value = t.sc.value
      ta.readOnly = cr
      ta.addEventListener("input", () => {
         err.textContent = ""
      })
      read = () => ta.value
      shown = ta.value
      field = ta
      focus = () => ta.focus()
   }
   const el = h("div", { class: "srr-config-value" }, field, err)
   let spent = false
   let disposed = false

   return {
      el,
      nested,
      focus,
      pending: () => read() !== shown,
      commit(): Commit {
         if (cr) {
            err.textContent = CR_DECLINED
            return "refused"
         }
         const value = read()
         if (spent || value === shown || into.text() !== opened) return "unchanged"
         const e = placeScalar(opened, t.sc, value, prose)
         // Reached when the field differs from what it opened with but the scalar already reads the
         // same: nothing to write.
         if (e === null) return "unchanged"
         const out = opened.slice(0, e.from) + e.text + opened.slice(e.to)
         if (readScalar(out, t.sc.from)?.value !== value) {
            err.textContent = DECLINED
            return "refused"
         }
         // replace writes nothing while the parent is read-only or composing: the value stays.
         if (!into.replace(e.from, e.to, e.text)) {
            err.textContent = NOT_NOW
            return "refused"
         }
         spent = true
         return "written"
      },
      dispose(): void {
         if (disposed) return
         disposed = true
         off()
         docs?.dispose()
         nested?.paint.dispose()
         nested?.editor.dispose()
      },
   }
}

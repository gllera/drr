// manage/config-keys.test.ts — the configuration editor's editing keys (D216). keyEdit
// is pure: each case builds a document, its selection, its folds and the section on show from a
// literal, the regions read by the editor's own model (config-fold.ts), and checks the edit or the
// text after it. editingKeys runs over a real folding editor in a real dialog (dialog.ts), with the
// real suggestion list where it matters, its keys dispatched as a browser's keydown: what it writes
// goes through the editor's edit(), one undo step each, and a key claimed before it, a composition
// and read-only leave it be; Ctrl+M switches Tab between indenting and moving the focus, the device
// keeping the mode.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"

import { closeDialog, openDialog } from "../dialog"
import { foldEditor, type FoldEditor } from "./config-editor"
import { FoldModel } from "./config-fold"
import { editingKeys, keyEdit, type Doc, type Edit } from "./config-keys"
import { paintLayer } from "./config-paint"
import { suggestView } from "./config-suggest-view"
import { DOC } from "../testkit/config-doc"
import { SCHEMA, STEPS } from "../testkit/config-schema"
import { shimDialog } from "../testkit/dialog"
import { key, typeText } from "../testkit/textarea"

// A Doc over text with [a, b] selected (a caret when b is left out), the 0-based lines `folded`
// folded, and, with `scope`, the section that line heads on show (D215).
function docOf(text: string, a: number, b = a, o: { folded?: number[]; scope?: number } = {}): Doc {
   const m = new FoldModel(text)
   if (o.scope !== undefined) m.setScope(o.scope)
   for (const l of o.folded ?? []) expect(m.fold(l)).toBe(true)
   return { text, sel: [a, b], folded: m.foldedLines(), regionEnd: (l) => m.regionEnd(l), span: m.scope() }
}
// The text after an edit.
const after = (d: Doc, e: Edit): string => d.text.slice(0, e.from) + e.text + d.text.slice(e.to)
// The offset of `find` in text, plus off.
const at = (text: string, find: string, off = 0): number => {
   const i = text.indexOf(find)
   if (i < 0) throw new Error(`no "${find}"`)
   return i + off
}
// The edit a key makes, which must be one.
const edit = (k: Parameters<typeof keyEdit>[0], d: Doc): Edit => {
   const e = keyEdit(k, d)
   expect(e).not.toBeNull()
   return e!
}
// The selected text after an edit.
const picked = (d: Doc, e: Edit): string => after(d, e).slice(e.sel[0], e.sel[1])

describe("Enter", () => {
   it("Enter keeps the indentation", () => {
      const t = "a:\n  b: 1"
      const d = docOf(t, t.length)
      const e = edit("enter", d)
      expect(after(d, e)).toBe("a:\n  b: 1\n  ")
      expect(e.sel).toEqual([t.length + 3, t.length + 3])
      expect(e.fold).toEqual([])
   })

   it("Enter after a key opening a block goes one level deeper", () => {
      const d = docOf("feeds:", 6)
      expect(after(d, edit("enter", d))).toBe("feeds:\n  ")
      // Under a list entry's dash, deeper than the key; after a block scalar's header too.
      const t = "x:\n  - pipe:"
      const d2 = docOf(t, t.length)
      expect(after(d2, edit("enter", d2))).toBe("x:\n  - pipe:\n      ")
      const t3 = "  prompt: |-"
      const d3 = docOf(t3, t3.length)
      expect(after(d3, edit("enter", d3))).toBe("  prompt: |-\n    ")
      // A key with its value is no block.
      const t4 = "  url: https://a.example.com/rss"
      const d4 = docOf(t4, t4.length)
      expect(after(d4, edit("enter", d4))).toBe(t4 + "\n  ")
   })

   it("Enter continues a list entry", () => {
      const t = "x:\n  - a: 1"
      const d = docOf(t, t.length)
      const e = edit("enter", d)
      expect(after(d, e)).toBe("x:\n  - a: 1\n  - ")
      expect(e.sel).toEqual([t.length + 5, t.length + 5])
   })

   it("Enter on a lone dash ends the list", () => {
      const d = docOf("x:\n  - ", 7)
      const e = edit("enter", d)
      expect(after(d, e)).toBe("x:\n")
      expect(e.sel).toEqual([3, 3])
      // A nested list ends at its parent's indentation.
      const t = "x:\n  y:\n    -"
      const d2 = docOf(t, t.length)
      const e2 = edit("enter", d2)
      expect(after(d2, e2)).toBe("x:\n  y:\n  ")
      expect(e2.sel).toEqual([10, 10])
   })

   it("Enter at a folded line's end goes after its hidden lines", () => {
      const t = "f:\n  - id: 0\n    t: a\n  - id: 1"
      const d = docOf(t, at(t, "  - id: 0", 9), undefined, { folded: [1] })
      const e = edit("enter", d)
      const end = at(t, "    t: a", 8)
      expect([e.from, e.to, e.text]).toEqual([end, end, "\n  - "])
      expect(after(d, e)).toBe("f:\n  - id: 0\n    t: a\n  - \n  - id: 1")
      expect(e.sel).toEqual([end + 5, end + 5])
      expect(e.fold).toEqual([1])
   })

   // The ruling (D216): inside a line Enter splits it, the moved text at the line's
   // indentation; a dash is continued, and a block opened, only at the line's end.
   it("Enter inside a line splits it at the line's indentation", () => {
      const t = "  - title: Alpha Beta"
      const d = docOf(t, at(t, "Beta"))
      const e = edit("enter", d)
      expect(after(d, e)).toBe("  - title: Alpha \n  Beta")
      expect(e.sel).toEqual([at(t, "Beta") + 3, at(t, "Beta") + 3])
      // A selection is replaced.
      const d2 = docOf(t, at(t, "Alpha"), at(t, "Beta"))
      expect(after(d2, edit("enter", d2))).toBe("  - title: \n  Beta")
   })

   // At the end of an expanded entry's head, Enter adds a member: the line goes before the members,
   // at the first one's indentation, no dash (D216). A dash line heading no region
   // continues the list.
   it("Enter at an open region's head adds a member at its indentation, no dash", () => {
      const t = "feeds:\n  - id: 0\n    title: A\n  - id: 1"
      const end = at(t, "  - id: 0", 9)
      const d = docOf(t, end)
      const e = edit("enter", d)
      expect(after(d, e)).toBe("feeds:\n  - id: 0\n    \n    title: A\n  - id: 1")
      expect(e.sel).toEqual([end + 5, end + 5])
      expect(e.fold).toEqual([])
      const t2 = "x:\n  - a: 1\n  - b: 2"
      const d2 = docOf(t2, at(t2, "  - a: 1", 8))
      expect(after(d2, edit("enter", d2))).toBe("x:\n  - a: 1\n  - \n  - b: 2")
   })

   // The end row (the empty row under a hidden last line, config-fold.ts) is a line after the text:
   // Enter starts one more, as the box's own line break does there.
   it("Enter on the end row starts a line after the hidden last line", () => {
      const t = "f:\n  - id: 0\n    t: a"
      const d = docOf(t, t.length, undefined, { folded: [1] })
      const e = edit("enter", d)
      expect(after(d, e)).toBe(t + "\n\n")
      expect(e.sel).toEqual([t.length + 2, t.length + 2])
   })
})

describe("Tab and Shift+Tab", () => {
   it("Tab indents the lines a selection touches", () => {
      const t = "a:\nb: 1\nc: 2\nd: 3"
      const d = docOf(t, at(t, "b: 1", 1), at(t, "c: 2", 2))
      const e = edit("indent", d)
      expect(after(d, e)).toBe("a:\n  b: 1\n  c: 2\nd: 3")
      // The same characters stay selected: the indentation in between grows the selection.
      expect(picked(d, e)).toBe(": 1\n  c:")
      // A selection from a line's start grows over its new indentation.
      const d2 = docOf(t, at(t, "b: 1"), at(t, "c: 2", 4))
      const e2 = edit("indent", d2)
      expect(picked(d2, e2)).toBe("  b: 1\n  c: 2")
      // A whole line is indented, not replaced; a selection ending at a line's start leaves that
      // line.
      const d3 = docOf(t, at(t, "b: 1"), at(t, "b: 1", 4))
      expect(after(d3, edit("indent", d3))).toBe("a:\n  b: 1\nc: 2\nd: 3")
      const d4 = docOf(t, at(t, "b: 1"), at(t, "c: 2"))
      expect(after(d4, edit("indent", d4))).toBe("a:\n  b: 1\nc: 2\nd: 3")
      // A blank line gains nothing.
      const t5 = "a\n\nb"
      const d5 = docOf(t5, 0, t5.length)
      expect(after(d5, edit("indent", d5))).toBe("  a\n\n  b")
   })

   it("Tab with a caret inserts spaces to the next stop", () => {
      const d = docOf("abc", 3)
      const e = edit("indent", d)
      expect(after(d, e)).toBe("abc ")
      expect(e.sel).toEqual([4, 4])
      const d2 = docOf("ab", 2)
      expect(after(d2, edit("indent", d2))).toBe("ab  ")
      // A selection inside one line is replaced by them, from its start's column.
      const d3 = docOf("abcd", 1, 3)
      const e3 = edit("indent", d3)
      expect(after(d3, e3)).toBe("a d")
      expect(e3.sel).toEqual([2, 2])
      // Never a tab character.
      expect(e3.text).not.toContain("\t")
   })

   it("Shift+Tab outdents by up to 2 spaces", () => {
      const d = docOf("   a", 4)
      const e = edit("outdent", d)
      expect(after(d, e)).toBe(" a")
      expect(e.sel).toEqual([2, 2])
      expect(keyEdit("outdent", docOf("a", 1))).toBeNull()
      // A caret in the indentation goes to the line's start.
      const d2 = docOf("    a", 1)
      const e2 = edit("outdent", d2)
      expect(after(d2, e2)).toBe("  a")
      expect(e2.sel).toEqual([0, 0])
      // A selection outdents every line it touches.
      const t = "    a\n b\nc"
      const d3 = docOf(t, 0, t.length)
      expect(after(d3, edit("outdent", d3))).toBe("  a\nb\nc")
   })

   // The end row is under a hidden last line: there is no line of its own to outdent.
   it("Shift+Tab on the end row writes nothing", () => {
      const t = "f:\n  - id: 0\n    t: a"
      expect(keyEdit("outdent", docOf(t, t.length, undefined, { folded: [1] }))).toBeNull()
      // In a section, both entries folded, the caret at its end.
      const s = "feeds:\n  - id: 0\n    title: A\n  - id: 1\n    title: B\n"
      const span = docOf(s, 0, undefined, { folded: [1, 3], scope: 0 }).span!
      expect(s.slice(span.to - "    title: B".length, span.to)).toBe("    title: B")
      expect(keyEdit("outdent", docOf(s, span.to, undefined, { folded: [1, 3], scope: 0 }))).toBeNull()
   })

   it("indents a folded line's hidden lines", () => {
      const t = "l:\n  - a: 1\n    x: 2\n  - b: 3"
      const head = at(t, "  - a: 1")
      const d = docOf(t, head, head + 8, { folded: [1] })
      const e = edit("indent", d)
      expect(after(d, e)).toBe("l:\n    - a: 1\n      x: 2\n  - b: 3")
      expect(e.fold).toEqual([1])
      // Shift+Tab with the caret on it takes them too: the entry keeps its shape.
      const t2 = "l:\n    - a: 1\n      x: 2\n  - b: 3"
      const d2 = docOf(t2, at(t2, "- a: 1", 6), undefined, { folded: [1] })
      const e2 = edit("outdent", d2)
      expect(after(d2, e2)).toBe(t)
      expect(e2.fold).toEqual([1])
   })
})

describe("Ctrl+/", () => {
   it("Ctrl+/ comments at the least indentation", () => {
      const t = "  a: 1\n    b: 2"
      const d = docOf(t, 0, t.length)
      const e = edit("comment", d)
      expect(after(d, e)).toBe("  # a: 1\n  #   b: 2")
      const t2 = after(d, e)
      // The whole text stays selected, so a second Ctrl+/ takes the same lines back, byte for byte.
      expect(e.sel).toEqual([0, t2.length])
      const d2 = docOf(t2, e.sel[0], e.sel[1])
      expect(after(d2, edit("comment", d2))).toBe(t)
      // A caret's line alone; a blank line among them is left as it is.
      const t3 = "a: 1\n\nb: 2"
      const d3 = docOf(t3, 1)
      const e3 = edit("comment", d3)
      expect(after(d3, e3)).toBe("# a: 1\n\nb: 2")
      expect(e3.sel).toEqual([3, 3])
      const d4 = docOf(t3, 0, t3.length)
      expect(after(d4, edit("comment", d4))).toBe("# a: 1\n\n# b: 2")
      expect(keyEdit("comment", docOf("a\n\nb", 2))).toBeNull()
   })

   it("Ctrl+/ uncomments # without a space too", () => {
      const d = docOf("  #a", 4)
      const e = edit("comment", d)
      expect(after(d, e)).toBe("  a")
      expect(e.sel).toEqual([3, 3])
      // A comment among lines that are not is commented again.
      const t = "  # a\n  b"
      const d2 = docOf(t, 0, t.length)
      expect(after(d2, edit("comment", d2))).toBe("  # # a\n  # b")
   })
})

describe("Alt+Up and Alt+Down", () => {
   it("Alt+Down swaps an entry with its next sibling, children and the comment above included", () => {
      const t = "l:\n  # c\n  - a: 1\n    x: 2\n  - b: 3"
      const caret = at(t, "- a", 2)
      const d = docOf(t, caret)
      const e = edit("down", d)
      const out = "l:\n  - b: 3\n  # c\n  - a: 1\n    x: 2"
      expect(after(d, e)).toBe(out)
      expect(e.sel).toEqual([at(out, "- a", 2), at(out, "- a", 2)])
      // Alt+Up moves it back.
      const d2 = docOf(out, e.sel[0])
      expect(after(d2, edit("up", d2))).toBe(t)
      // A selection moves the entries its lines touch.
      const t3 = "l:\n  - a\n  - b\n  - c"
      const d3 = docOf(t3, at(t3, "a"), at(t3, "b", 1))
      const e3 = edit("down", d3)
      expect(after(d3, e3)).toBe("l:\n  - c\n  - a\n  - b")
      expect(picked(d3, e3)).toBe("a\n  - b")
   })

   it("Alt+Up at the first sibling and Alt+Down at the last return null, and never cross the parent", () => {
      const t = "a:\n  x: 1\n  y: 2\nb:\n  z: 3"
      expect(keyEdit("up", docOf(t, at(t, "x")))).toBeNull()
      expect(keyEdit("down", docOf(t, at(t, "z")))).toBeNull()
      // A child at the end of its parent's region: b is a's sibling, never y's.
      expect(keyEdit("down", docOf(t, at(t, "y")))).toBeNull()
      expect(keyEdit("up", docOf(t, at(t, "z")))).toBeNull()
      // A blank line between two siblings stays between them.
      const t2 = "a: 1\n\nb: 2"
      const d2 = docOf(t2, 0)
      expect(after(d2, edit("down", d2))).toBe("b: 2\n\na: 1")
      // A blank line, or a comment no entry takes, moves nothing.
      expect(keyEdit("down", docOf(t2, 5))).toBeNull()
   })

   // An indentless sequence (a key's items at its own indentation, as the document writes a feed's
   // pipe) moves with its key, and its items never pass the key.
   it("an indentless sequence moves with its key, and its items stay under it", () => {
      const t = "f:\n  url: u\n  pipe:\n  - a\n  - b\n  tag: x"
      const d = docOf(t, at(t, "url"))
      expect(after(d, edit("down", d))).toBe("f:\n  pipe:\n  - a\n  - b\n  url: u\n  tag: x")
      const d2 = docOf(t, at(t, "tag"))
      expect(after(d2, edit("up", d2))).toBe("f:\n  url: u\n  tag: x\n  pipe:\n  - a\n  - b")
      expect(keyEdit("up", docOf(t, at(t, "- a")))).toBeNull()
      expect(keyEdit("down", docOf(t, at(t, "- b")))).toBeNull()
      const d3 = docOf(t, at(t, "- b"))
      expect(after(d3, edit("up", d3))).toBe("f:\n  url: u\n  pipe:\n  - b\n  - a\n  tag: x")
   })

   it("moves folded entries folded", () => {
      const t = "l:\n  - a: 1\n    x: 2\n  - b: 3\n    y: 4\n    z: 5"
      const d = docOf(t, at(t, "  - a: 1", 8), undefined, { folded: [1, 3] })
      const e = edit("down", d)
      const out = "l:\n  - b: 3\n    y: 4\n    z: 5\n  - a: 1\n    x: 2"
      expect(after(d, e)).toBe(out)
      expect([...e.fold].sort((x, y) => x - y)).toEqual([1, 4])
      // The caret follows the moved head, at its end.
      expect(e.sel).toEqual([at(out, "  - a: 1", 8), at(out, "  - a: 1", 8)])
   })
})

describe("the section on show (D215)", () => {
   it("keeps every key inside the section on show", () => {
      // The fixture's feed 0 (lines 30–34), shown alone; feed 12 (36) folded outside it.
      const lines = DOC.split("\n")
      const scoped = (a: number, b = a) => docOf(DOC, a, b, { scope: 30, folded: [36] })
      const d0 = scoped(0)
      const span = d0.span!
      expect(DOC.slice(span.from, span.to)).toBe(lines.slice(30, 35).join("\n"))
      const inside = (e: Edit | null): void => {
         if (e === null) return
         expect(e.from).toBeGreaterThanOrEqual(span.from)
         expect(e.to).toBeLessThanOrEqual(span.to)
      }
      // Alt+Down on the feed's last member (its pipe, with its items) and on its last line:
      // nothing.
      const pipe = span.to - lines[34].length - 1 - lines[33].length
      expect(keyEdit("down", scoped(pipe + 4))).toBeNull()
      expect(keyEdit("down", scoped(span.to))).toBeNull()
      // Alt+Up and Alt+Down on the head: its neighbours are outside the section.
      expect(keyEdit("up", scoped(span.from))).toBeNull()
      expect(keyEdit("down", scoped(span.from))).toBeNull()
      // Shift+Tab on the head line, and Tab and Ctrl+/ on the whole section, touch it alone.
      const out = edit("outdent", scoped(span.from + 3))
      inside(out)
      expect(after(d0, out).slice(span.from, span.to - 2)).toBe(["- id: 0", ...lines.slice(31, 35)].join("\n"))
      inside(edit("indent", scoped(span.from, span.to)))
      inside(edit("outdent", scoped(span.from, span.to)))
      inside(edit("comment", scoped(span.from, span.to)))
      inside(edit("down", scoped(at(DOC, "    title: Alpha"))))
      // Enter at the section's end: its line lands inside, at the section's end.
      const e = edit("enter", scoped(span.to))
      inside(e)
      expect([e.from, e.to, e.text]).toEqual([span.to, span.to, "\n    - "])
   })
})

describe("editingKeys", () => {
   shimDialog()
   const TEXT = ["feeds:", "  - id: 0", "    title: Alpha", "  - id: 1", "    title: Beta", "  # a note", ""].join("\n")
   let ed: FoldEditor
   let keys: ReturnType<typeof editingKeys>
   let dlg: HTMLDialogElement
   const mount = (): void => {
      ed = foldEditor()
      ed.load(TEXT)
      ed.expandAll()
      dlg = openDialog("srr-mdlg", [ed.el])
      keys = editingKeys(ed)
      dlg.append(keys.note)
      ed.focus()
   }
   beforeEach(() => localStorage.clear())
   afterEach(() => {
      keys.dispose()
      ed.dispose()
      closeDialog(dlg)
      dlg.remove()
      localStorage.clear()
   })
   // The caret at the end of the box's line `line`, or `off` into it.
   const caretAt = (line: string, off = line.length): void => {
      const i = ("\n" + ed.box.value).indexOf("\n" + line + "\n")
      if (i < 0) throw new Error(`no line "${line}"`)
      ed.box.setSelectionRange(i + off, i + off)
   }
   // A keydown on the box: true when nothing claimed it.
   const press = (k: string, more: KeyboardEventInit = {}): boolean => key(ed.box, { key: k, ...more })
   const ctrlZ = (): boolean => press("z", { code: "KeyZ", ctrlKey: true })
   const label = () => keys.note.querySelector<HTMLElement>(".srr-config-tabnote-text")!
   const said = () => keys.note.querySelector<HTMLElement>("[aria-live]")!
   // A box's accessible description: the text of each element its aria-describedby names.
   const description = (e: FoldEditor): string =>
      (e.box.getAttribute("aria-describedby") ?? "")
         .split(/\s+/)
         .filter((id) => id !== "")
         .map((id) => document.getElementById(id)?.textContent ?? "")
         .join(" ")

   it("Enter, Tab, Ctrl+/ and Alt+Down act through edit, each one undo step", () => {
      mount()
      const spy = vi.spyOn(ed, "edit")
      const steps: [() => boolean, string][] = [
         [
            () => (caretAt("    title: Alpha"), press("Enter", { code: "Enter" })),
            TEXT.replace("    title: Alpha\n", "    title: Alpha\n    \n"),
         ],
         [() => (caretAt("  - id: 1", 0), press("Tab", { code: "Tab" })), TEXT.replace("  - id: 1", "    - id: 1")],
         [
            () => (caretAt("    title: Beta"), press("/", { code: "Slash", ctrlKey: true })),
            TEXT.replace("    title: Beta", "    # title: Beta"),
         ],
         [
            () => (caretAt("  - id: 0", 3), press("ArrowDown", { code: "ArrowDown", altKey: true })),
            ["feeds:", "  - id: 1", "    title: Beta", "  - id: 0", "    title: Alpha", "  # a note", ""].join("\n"),
         ],
      ]
      for (const [act, want] of steps) {
         spy.mockClear()
         expect(act()).toBe(false) // claimed
         expect(ed.text()).toBe(want)
         expect(spy).toHaveBeenCalledTimes(1)
         expect(ctrlZ()).toBe(false)
         expect(ed.text()).toBe(TEXT)
      }
      // Each was one step: nothing is left to undo.
      expect(ctrlZ()).toBe(false)
      expect(ed.text()).toBe(TEXT)
      // A key with nothing to write is still claimed: Alt+Up on the first entry.
      caretAt("  - id: 0", 3)
      expect(press("ArrowUp", { code: "ArrowUp", altKey: true })).toBe(false)
      expect(ed.text()).toBe(TEXT)
   })

   it("leaves Enter and Tab to the suggestion list", () => {
      mount()
      // A key claimed on the way down (as the list claims its keys, in the capture phase).
      const claim = (e: KeyboardEvent): void => e.preventDefault()
      ed.el.addEventListener("keydown", claim, { capture: true })
      for (const k of ["Enter", "Tab"]) {
         caretAt("    title: Alpha")
         expect(press(k, { code: k })).toBe(false)
         expect(ed.text()).toBe(TEXT)
      }
      ed.el.removeEventListener("keydown", claim, { capture: true })
      // The real list, open on a step's `#`: Enter and Tab take its offer, and write no line or
      // spaces.
      const paint = paintLayer(ed, SCHEMA)
      const list = suggestView(ed, paint, SCHEMA, STEPS)
      try {
         for (const k of ["Enter", "Tab"]) {
            ed.load("recipes:\n  default:\n    pipe:\n      - '#strip'\n")
            ed.expandAll()
            caretAt("      - '#strip'")
            typeText(ed.box, "\n      - #st")
            const typed = ed.text()
            expect(ed.overlay.querySelector<HTMLElement>(".srr-config-suggest")!.hidden).toBe(false)
            expect(press(k, { code: k })).toBe(false)
            expect(ed.text()).toBe(typed.replace("- #st", "- '#strip '"))
         }
      } finally {
         list.dispose()
         paint.dispose()
      }
   })

   it("acts on nothing while composing or read-only", () => {
      mount()
      const all: [string, KeyboardEventInit][] = [
         ["Enter", { code: "Enter" }],
         ["Tab", { code: "Tab" }],
         ["Tab", { code: "Tab", shiftKey: true }],
         ["/", { code: "Slash", ctrlKey: true }],
         ["ArrowDown", { code: "ArrowDown", altKey: true }],
         ["m", { code: "KeyM", ctrlKey: true }],
      ]
      const none = (more: KeyboardEventInit = {}): void => {
         for (const [k, init] of all) {
            caretAt("    title: Alpha")
            expect(press(k, { ...init, ...more })).toBe(true)
            expect(ed.text()).toBe(TEXT)
         }
         expect(label().hidden).toBe(true)
         expect(localStorage.getItem("drr-config-tab")).toBeNull()
      }
      // A keydown the IME marks as composing, and any key between compositionstart and its end.
      none({ isComposing: true })
      ed.box.dispatchEvent(new CompositionEvent("compositionstart", { bubbles: true, data: "" }))
      none()
      ed.box.dispatchEvent(new CompositionEvent("compositionend", { bubbles: true, data: "" }))
      ed.setReadOnly(true)
      none()
      ed.setReadOnly(false)
      caretAt("    title: Alpha")
      expect(press("Enter", { code: "Enter" })).toBe(false)
   })

   it("Ctrl+M switches the mode", () => {
      mount()
      expect(keys.note.matches("span.srr-config-tabnote")).toBe(true)
      expect(label().hidden).toBe(true)
      expect(said().getAttribute("aria-live")).toBe("polite")
      expect(said().textContent).toBe("")
      expect(press("m", { code: "KeyM", ctrlKey: true })).toBe(false)
      // Tab now moves the focus: the browser's, nothing written.
      caretAt("  - id: 1", 0)
      expect(press("Tab", { code: "Tab" })).toBe(true)
      expect(press("Tab", { code: "Tab", shiftKey: true })).toBe(true)
      expect(ed.text()).toBe(TEXT)
      expect(label().hidden).toBe(false)
      expect(label().textContent).toBe("Tab moves focus (Ctrl+M)")
      expect(said().textContent).toBe("Tab moves the focus")
      expect(localStorage.getItem("drr-config-tab")).toBe("focus")
      // The other keys stay.
      caretAt("    title: Alpha")
      expect(press("Enter", { code: "Enter" })).toBe(false)
      ctrlZ()
      // Again: Tab indents, and the key is gone.
      expect(press("m", { code: "KeyM", ctrlKey: true })).toBe(false)
      caretAt("  - id: 1", 0)
      expect(press("Tab", { code: "Tab" })).toBe(false)
      expect(ed.text()).toBe(TEXT.replace("  - id: 1", "    - id: 1"))
      expect(label().hidden).toBe(true)
      expect(said().textContent).toBe("Tab indents")
      expect(localStorage.getItem("drr-config-tab")).toBeNull()
   })

   it("the mode is read on mount from storage", () => {
      localStorage.setItem("drr-config-tab", "focus")
      mount()
      expect(label().hidden).toBe(false)
      caretAt("  - id: 1", 0)
      expect(press("Tab", { code: "Tab" })).toBe(true)
      expect(ed.text()).toBe(TEXT)
      // Nothing announced: no switch happened.
      expect(said().textContent).toBe("")
   })

   // The final review's F4: the end row (the row under a hidden last line) is no hidden line, so an
   // undo or a redo that puts the caret back there opens no fold over it.
   it("an undo of Enter on the end row leaves the last entry folded (D216)", () => {
      mount()
      const doc = "x: 1\nfeeds:\n  - id: 0\n    title: Alpha\n  - id: 1\n    title: Beta\n"
      const endRow = (): void => ed.box.setSelectionRange(ed.box.value.length, ed.box.value.length)
      const onEndRow = (): void => {
         expect(ed.box.selectionStart).toBe(ed.box.value.length)
         expect(ed.box.selectionEnd).toBe(ed.box.value.length)
      }
      // In feeds, its entries folded: the last one's hides the span's last line.
      ed.load(doc)
      ed.enter(1)
      expect(ed.folded()).toEqual([3, 5])
      const view = ed.box.value
      expect(view).toBe("feeds:\n  - id: 0\n  - id: 1\n")
      endRow()
      expect(press("Enter", { code: "Enter" })).toBe(false)
      expect(ed.text()).toBe(doc.replace("Beta\n", "Beta\n\n\n"))
      expect(ed.folded()).toEqual([3, 5])
      expect(ctrlZ()).toBe(false)
      expect(ed.text()).toBe(doc)
      expect(ed.folded()).toEqual([3, 5])
      expect(ed.box.value).toBe(view)
      onEndRow()
      expect(press("Z", { code: "KeyZ", ctrlKey: true, shiftKey: true })).toBe(false)
      expect(ed.text()).toBe(doc.replace("Beta\n", "Beta\n\n\n"))
      expect(ed.folded()).toEqual([3, 5])
      // At the root, a document whose last line a fold hides.
      ed.load("a: 1\nb:\n  c: 1")
      ed.collapseAll()
      expect(ed.box.value).toBe("a: 1\nb:\n")
      endRow()
      expect(press("Enter", { code: "Enter" })).toBe(false)
      expect(ctrlZ()).toBe(false)
      expect(ed.text()).toBe("a: 1\nb:\n  c: 1")
      expect(ed.folded()).toEqual([2])
      onEndRow()
   })

   // The final review's F6: a screen reader hears the mode where it hears the keys.
   it("the box's description says Tab moves the focus while it does (D216)", () => {
      localStorage.setItem("drr-config-tab", "focus")
      mount()
      expect(description(ed)).toContain("Tab moves focus (Ctrl+M)")
      expect(press("m", { code: "KeyM", ctrlKey: true })).toBe(false)
      expect(description(ed)).not.toContain("Tab moves focus")
      expect(press("m", { code: "KeyM", ctrlKey: true })).toBe(false)
      expect(description(ed)).toContain("Tab moves focus (Ctrl+M)")
   })

   // The final review's F1: mount() puts the same keys on another editor (an opened spec's), with
   // one Tab mode and one note.
   it("mount() gives another editor the keys, one Tab mode for both (D216)", () => {
      mount()
      const other = foldEditor()
      other.load("a:\n  b: 1\n")
      dlg.append(other.el)
      const unmount = keys.mount(other)
      try {
         other.box.setSelectionRange(other.box.value.length - 1, other.box.value.length - 1)
         expect(key(other.box, { key: "Enter", code: "Enter" })).toBe(false)
         expect(other.text()).toBe("a:\n  b: 1\n  \n")
         // Ctrl+M in the other box switches both, and the one note says so.
         expect(key(other.box, { key: "m", code: "KeyM", ctrlKey: true })).toBe(false)
         expect(label().hidden).toBe(false)
         expect(said().textContent).toBe("Tab moves the focus")
         expect(description(other)).toContain("Tab moves focus (Ctrl+M)")
         expect(description(ed)).toContain("Tab moves focus (Ctrl+M)")
         caretAt("  - id: 1", 0)
         expect(press("Tab", { code: "Tab" })).toBe(true)
         expect(ed.text()).toBe(TEXT)
         // And back from the document's box: the other box indents again.
         expect(press("m", { code: "KeyM", ctrlKey: true })).toBe(false)
         expect(description(other)).not.toContain("Tab moves focus")
         other.box.setSelectionRange(0, 0)
         expect(key(other.box, { key: "Tab", code: "Tab" })).toBe(false)
         expect(other.text()).toBe("  a:\n  b: 1\n  \n")
      } finally {
         unmount()
      }
      // Unmounted, the other box has no keys.
      expect(key(other.box, { key: "Tab", code: "Tab" })).toBe(true)
      other.dispose()
   })

   it("macOS keys", () => {
      Object.defineProperty(navigator, "platform", { configurable: true, get: () => "MacIntel" })
      try {
         mount()
         expect(label().textContent).toBe("Tab moves focus (Ctrl+Shift+M)")
         caretAt("    title: Beta")
         // Ctrl+/ is not the Mac's; Cmd+/ comments.
         expect(press("/", { code: "Slash", ctrlKey: true })).toBe(true)
         expect(ed.text()).toBe(TEXT)
         expect(press("/", { code: "Slash", metaKey: true })).toBe(false)
         expect(ed.text()).toBe(TEXT.replace("    title: Beta", "    # title: Beta"))
         // Ctrl+M is not the Mac's; Ctrl+Shift+M switches.
         expect(press("m", { code: "KeyM", ctrlKey: true })).toBe(true)
         expect(localStorage.getItem("drr-config-tab")).toBeNull()
         expect(press("M", { code: "KeyM", ctrlKey: true, shiftKey: true })).toBe(false)
         expect(localStorage.getItem("drr-config-tab")).toBe("focus")
      } finally {
         delete (navigator as { platform?: string }).platform
      }
      expect(navigator.platform).not.toBe("MacIntel")
   })
})

// The browser suite's kit for Settings › Configuration (D204) and its folding editor (D209): the
// section's selectors and the helpers that drive the editor, shared by the files that open it.
//
// mountEditor() puts a fresh editor in the section in place of the section's own, built from the
// editor module itself (D214): the reader's bundle exposes no editor, and a case that
// calls the editor's hooks (posAt, caretBox, …) needs one it can reach. The test process bundles
// config-editor.ts with its imports (vite, already the test runner's), the page evaluates it
// (DevTools evaluation, which the page's CSP does not govern), and the editor, mounted where the
// section's was, lays out under the page's own CSS. The case reaches it as window.configEditor.
// loadModule() evaluates any other module of src/js the same way, as a global of its exports.
import { fileURLToPath } from "node:url"
import type { KeyInput, Page } from "puppeteer"
import { build } from "vite"

import type { FoldEditor } from "../../src/js/manage/config-editor"
import { frames } from "./kit"

// Settings › Configuration: the section's host, which carries the old
// dialog's class `config`.
export const CONFIG = "dialog.srr-settings[open] section.srr-settings-section.config"
// Click the button labelled `label` in the Configuration section.
export const clickConfigButton = (p: Page, label: string) =>
   p.evaluate(
      (s, l) => {
         const btn = [...document.querySelectorAll<HTMLButtonElement>(`${s} button`)].find((b) => b.textContent === l)
         if (!btn) throw new Error(`the Configuration section has no "${l}" button`)
         btn.click()
      },
      CONFIG,
      label,
   )
// The folding editor (D209): its one box, which shows the document
// minus its folded lines; the box row whose line is `text` (-1 when none);
// box row `row`'s margin arrow ("▸" folded, "▾" open, "" none) and its fold
// hint ("⋯ <title>"), null when the row draws none.
export const BOX = `${CONFIG} textarea.srr-config-text`
export const rowOf = (p: Page, text: string) =>
   p.$eval(BOX, (e, t) => (e as HTMLTextAreaElement).value.split("\n").indexOf(t), text)
export const arrowAt = (p: Page, row: number) =>
   p.evaluate(
      (s, r) => document.querySelector(`${s} .srr-config-row[data-row="${r}"] .srr-config-arrow`)?.textContent ?? null,
      CONFIG,
      row,
   )
export const hintAt = (p: Page, row: number) =>
   p.evaluate(
      (s, r) => document.querySelector(`${s} .srr-config-fold-hint[data-row="${r}"]`)?.textContent ?? null,
      CONFIG,
      row,
   )
// The margin's rows drawn: the editor draws them once its box has a size (its
// ResizeObserver; a box with no height draws none), in the rendering step
// before the first paint, so a case that reads the margin first waits for them.
export const marginDrawn = (p: Page) => p.waitForSelector(`${CONFIG} .srr-config-editor .srr-config-row`)
// The focus in the box, and `len` characters selected from `from` past the
// start of the box's first `find`.
export const selectIn = (p: Page, find: string, from: number, len: number) =>
   p.$eval(
      BOX,
      (e, f, a, n) => {
         const t = e as HTMLTextAreaElement
         const i = t.value.indexOf(f)
         if (i < 0) throw new Error(`the box has no "${f}"`)
         t.focus()
         t.setSelectionRange(i + a, i + a + n)
      },
      find,
      from,
      len,
   )
// A mouse click on box row `row`'s arrow. The editor draws its rows anew on
// every redraw (its first ResizeObserver callback included, just after it
// mounts), so the click goes to where the arrow is once the frames settle,
// not to an element handle a redraw may have replaced.
export const clickArrow = async (p: Page, row: number) => {
   await frames(p)
   const at = await p.$eval(`${CONFIG} .srr-config-row[data-row="${row}"] .srr-config-arrow`, (e) => {
      const r = e.getBoundingClientRect()
      return { x: r.left + r.width / 2, y: r.top + r.height / 2 }
   })
   await p.mouse.click(at.x, at.y)
}
// `key` pressed on the real keyboard with `mods` held.
export const chord = async (p: Page, mods: KeyInput[], key: KeyInput) => {
   for (const m of mods) await p.keyboard.down(m)
   await p.keyboard.press(key)
   for (const m of [...mods].reverse()) await p.keyboard.up(m)
}

// A module of src/js (its path from there) and what it imports, as a script defining the global
// `name` (the module's exports), built once per file and global name (the name is in the script).
// Only what the module uses is kept (for the editor, kit.ts's h, not the dialogs and the API behind
// kit's other exports).
const bundled = new Map<string, Promise<string>>()
const moduleScript = (path: string, name: string): Promise<string> => {
   const key = JSON.stringify([path, name])
   let code = bundled.get(key)
   if (code === undefined) {
      code = build({
         configFile: false,
         logLevel: "silent",
         build: {
            write: false,
            minify: false,
            lib: {
               entry: fileURLToPath(new URL(`../../src/js/${path}`, import.meta.url)),
               formats: ["iife"],
               name,
            },
            rolldownOptions: { treeshake: { moduleSideEffects: false } },
         },
      }).then((out) => {
         const first = Array.isArray(out) ? out[0] : out
         if (!("output" in first)) throw new Error(`the bundle of ${path} came back as a watcher`)
         return first.output[0].code
      })
      bundled.set(key, code)
   }
   return code
}
const editorScript = () => moduleScript("manage/config-editor.ts", "drrConfigEditor")

// The page's global `name` holding the exports of src/js/`path` (the line reader, the generated
// schema: D214), for a case that runs a module the bundle does not expose.
export async function loadModule(p: Page, path: string, name: string): Promise<void> {
   await p.evaluate(await moduleScript(path, name))
}

// The page's editor for the hooks: window.configEditor.
export type EditorWindow = Window & { configEditor: FoldEditor }

// A fresh editor holding `text`, mounted in the open Configuration section in place of its own
// (which the section keeps, unshown), with its margin drawn.
export async function mountEditor(p: Page, text: string): Promise<void> {
   await p.evaluate(await editorScript())
   await p.evaluate(
      (s, t) => {
         const w = window as unknown as EditorWindow & { drrConfigEditor: { foldEditor(): FoldEditor } }
         const ed = w.drrConfigEditor.foldEditor()
         ed.load(t)
         const own = document.querySelector(`${s} .srr-config-editor`)
         if (own === null) throw new Error("the Configuration section has no editor")
         own.replaceWith(ed.el)
         w.configEditor = ed
      },
      CONFIG,
      text,
   )
   await p.waitForFunction(
      () => (window as unknown as EditorWindow).configEditor.el.querySelector(".srr-config-row") !== null,
      { timeout: 5_000 },
   )
   await frames(p)
}

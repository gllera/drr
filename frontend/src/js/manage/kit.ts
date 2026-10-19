// manage/kit.ts — the dialog kit the management surfaces are built from:
// admin/dom.ts's element and icon primitives, admin/ui.ts's modal and form
// helpers, re-homed in the reader. The dialogs are native <dialog>s opened
// with showModal (Part B plan, call 4), NOT the reader's .srr-dialog overlay:
// they stack (a confirm over the editor, a preview over Recipes), the browser
// traps focus and makes the rest of the page inert, and their keys stop at
// the dialog — Escape is claimed (preventDefault, so app.ts's keymap stands
// down; the picker beneath stays open) and closes the dialog alone, every
// other keydown stops propagating. Each open builds a fresh element and the
// close removes it: nothing is memoized, nothing leaks. Their CSS is
// manage.css, scoped under dialog.srr-mdlg with admin's class names kept.
//
// Nothing here writes a model atom: a mutation ends in overview.mutated(),
// which asks the reader for a refresh through refresh.ts's own writer.

import { errText, mapi, onSessionExpired } from "./api"
import { mutated } from "./overview"
import type { Recipe } from "./types"

type Attrs = Record<string, unknown>
type Kid = Node | string

// h(tag, attrs, ...kids) builds an element. `class` sets className, an `on*`
// key adds an event listener, a boolean sets the PROPERTY (never the
// attribute: setAttribute("checked", "false") checks the box), anything else
// is a plain attribute, skipped when null/undefined. "" = no child, which
// keeps :empty selectors honest. The generic return type gives
// element-specific properties (.value, .checked, .open, …) without a cast.
export function h<K extends keyof HTMLElementTagNameMap>(
   tag: K,
   attrs?: Attrs | null,
   ...kids: Kid[]
): HTMLElementTagNameMap[K] {
   const e = document.createElement(tag)
   for (const [k, v] of Object.entries(attrs || {})) {
      if (k === "class") e.className = String(v)
      else if (k.startsWith("on")) e.addEventListener(k.slice(2), v as EventListener)
      else if (typeof v === "boolean") (e as unknown as Record<string, unknown>)[k] = v
      else if (v !== null && v !== undefined) e.setAttribute(k, String(v))
   }
   for (const kid of kids) if (kid !== "") e.append(kid)
   return e
}

const SVGNS = "http://www.w3.org/2000/svg"

export type IconName = "edit" | "delete" | "fetch" | "preview"

// icon(name) is a 16px SVG referencing the `#srr-i-<name>` symbol of the
// sprite in index.html's skeleton. The stroke presentation attributes ride the
// outer <svg> and inherit into the <use>d shapes (currentColor picks up the
// button's text color); no viewBox here — the symbol carries its own.
export function icon(name: IconName): SVGSVGElement {
   const svg = document.createElementNS(SVGNS, "svg")
   svg.setAttribute("class", "icon")
   svg.setAttribute("width", "16")
   svg.setAttribute("height", "16")
   svg.setAttribute("fill", "none")
   svg.setAttribute("stroke", "currentColor")
   svg.setAttribute("stroke-width", "2")
   svg.setAttribute("stroke-linecap", "round")
   svg.setAttribute("stroke-linejoin", "round")
   svg.setAttribute("aria-hidden", "true")
   const use = document.createElementNS(SVGNS, "use")
   use.setAttribute("href", "#srr-i-" + name)
   svg.append(use)
   return svg
}

// An icon button whose tooltip and accessible name are the SAME string — one
// label, so the eye and a screen reader never read two different things.
export function iconBtn(
   name: IconName,
   label: string,
   onclick: (e: Event) => void,
   cls = "btn icon",
): HTMLButtonElement {
   return h("button", { class: cls, title: label, "aria-label": label, onclick }, icon(name))
}

// relTime renders a unix-seconds timestamp as a coarse "how long ago" readout
// ("3h ago"); 0 = "never". Coarse on purpose — exact instants ride titles.
// `nowSec` is for the pure callers (health.ts); the default is the clock.
export function relTime(sec: number, nowSec = Date.now() / 1000): string {
   if (!sec) return "never"
   const s = Math.max(0, Math.floor(nowSec - sec))
   if (s < 60) return "just now"
   if (s < 3600) return Math.floor(s / 60) + "m ago"
   if (s < 86400) return Math.floor(s / 3600) + "h ago"
   if (s < 604800) return Math.floor(s / 86400) + "d ago"
   return Math.floor(s / 604800) + "w ago"
}

// The outcome notice (admin's banner). With no management dialog open it is
// the reader's snackbar, which app.ts points `setNotice` at; while one is
// open, the snackbar sits beneath the dialog (a modal dialog is in the top
// layer and the rest of the page is inert), so the notice renders as a strip
// at the foot of the topmost open dialog instead, for NOTICE_MS.
const NOTICE_MS = 4000
let appNotice: (text: string) => void = () => {}
export const notice: { show: (text: string) => void } = {
   show: (text) => {
      const top = topDialog()
      if (!top) return appNotice(text)
      let strip = top.querySelector<HTMLElement>(":scope > .srr-mdlg-notice")
      if (!strip) {
         strip = h("div", { class: "srr-mdlg-notice", role: "status" })
         top.append(strip)
      }
      strip.textContent = text
      clearTimeout(Number(strip.dataset.timer))
      strip.dataset.timer = String(window.setTimeout(() => strip.remove(), NOTICE_MS))
   },
}

export function setNotice(show: (text: string) => void): void {
   appNotice = show
}

// The open management dialogs, bottom to top. While any is open a
// capture-phase keydown listener on the document guards the keys that do not
// land inside the top dialog — focus drops to <body> when a chip or step the
// user was on is rebuilt, or after a click on the dialog's padding — so they
// never reach app.ts's keymap or the picker beneath: Escape closes the top
// dialog, anything else stops.
const openDialogs: HTMLDialogElement[] = []

// The topmost open dialog, or null. A dialog whose element left the document
// without a close event (a test's body reset, a caller's remove()) is forgotten
// on the way, so the stack never outlives what is on screen.
function topDialog(): HTMLDialogElement | null {
   for (let i = openDialogs.length - 1; i >= 0; i--) if (!openDialogs[i].isConnected) forget(openDialogs[i])
   return openDialogs[openDialogs.length - 1] ?? null
}

function onDocumentKey(e: KeyboardEvent): void {
   const top = topDialog()
   if (!top || top.contains(e.target as Node)) return
   e.stopPropagation()
   if (e.key === "Escape") {
      e.preventDefault()
      closeDialog(top)
   }
}

function forget(d: HTMLDialogElement): void {
   const i = openDialogs.indexOf(d)
   if (i >= 0) openDialogs.splice(i, 1)
   if (openDialogs.length === 0) document.removeEventListener("keydown", onDocumentKey, true)
}

// Every open dialog, top first: a management call that found the session
// expired closes them all, so the reload prompt api.ts raised is reachable.
export function closeAllDialogs(): void {
   for (const d of [...openDialogs].reverse()) closeDialog(d)
}
onSessionExpired.push(closeAllDialogs)

// openDialog builds a fresh <dialog class="srr-mdlg <cls>"> with `kids`,
// appends it to the body and shows it modal. Escape closes it (claimed:
// preventDefault + stopPropagation, so neither app.ts's keymap nor the picker
// beneath hears it); every other keydown stops at the dialog, and the
// document guard above covers a key that misses the dialog. However it
// closes — closeDialog, the browser's own cancel (a back gesture), a caller's
// dlg.close() — the `close` event removes the element.
export function openDialog(cls: string, ...kids: Node[]): HTMLDialogElement {
   const d = h("dialog", { class: "srr-mdlg " + cls }, ...kids)
   d.addEventListener("keydown", (e) => {
      e.stopPropagation()
      if (e.key === "Escape") {
         e.preventDefault()
         closeDialog(d)
      }
   })
   d.addEventListener("close", () => {
      forget(d)
      d.remove()
   })
   if (openDialogs.length === 0) document.addEventListener("keydown", onDocumentKey, true)
   openDialogs.push(d)
   document.body.append(d)
   d.showModal()
   return d
}

// closeDialog closes and removes; a second call is a no-op.
export function closeDialog(d: HTMLDialogElement): void {
   forget(d)
   if (d.open) d.close()
   d.remove()
}

export function dialogTitle(text: string): HTMLHeadingElement {
   return h("h3", {}, text)
}

// confirmDialog is the modal confirm (never window.confirm). It stacks above
// whatever dialog is open. Resolves true on the verb button ("Delete" unless
// another is given), false on Cancel, Escape or the browser's own cancel.
export function confirmDialog(question: string, verb = "Delete"): Promise<boolean> {
   return new Promise((resolve) => {
      let settled = false
      // Hoisted: it closes over `dlg`, which the buttons it wires are built before.
      function done(ok: boolean): void {
         if (settled) return
         settled = true
         closeDialog(dlg)
         resolve(ok)
      }
      const confirmBtn = h("button", { class: "btn danger", onclick: () => done(true) }, verb)
      const dlg = openDialog(
         "confirm-dialog",
         h("p", { class: "confirm-msg" }, question),
         h("div", { class: "row" }, h("button", { class: "btn", onclick: () => done(false) }, "Cancel"), confirmBtn),
      )
      dlg.addEventListener("close", () => done(false))
      confirmBtn.focus()
   })
}

// confirmDelete is the shared confirm → DELETE → refresh → notice flow of
// every delete action. True once the delete landed; false when declined or
// failed (the failure is noticed — in the editor the delete came from, when
// `from` names it, since that dialog is the top one once the confirm closed).
// A landed delete closes `from` before the notice, so the notice lands in the
// dialog beneath it (the Recipes table, say) or in the app, not in an editor
// about to go.
export async function confirmDelete(
   question: string,
   path: string,
   okMsg: string,
   from?: HTMLDialogElement,
): Promise<boolean> {
   if (!(await confirmDialog(question))) return false
   try {
      await mapi("DELETE", path)
   } catch (e) {
      notice.show(errText(e))
      return false
   }
   if (from) closeDialog(from)
   await settle(okMsg)
   return true
}

// dialogRow builds the modal footer: Cancel + Save on the right, plus — when
// an onDelete is given (an existing, deletable item) — a Delete button on the
// left. onDelete resolves true on a confirmed delete, and the dialog closes.
export function dialogRow(
   dlg: HTMLDialogElement,
   saveBtn: HTMLElement,
   onDelete?: (() => Promise<boolean>) | null,
): HTMLElement {
   const kids: Node[] = []
   if (onDelete) {
      kids.push(
         h(
            "button",
            {
               class: "btn danger delete-left",
               onclick: async () => {
                  if (await onDelete()) closeDialog(dlg)
               },
            },
            "Delete",
         ),
      )
   }
   kids.push(h("button", { class: "btn", onclick: () => closeDialog(dlg) }, "Cancel"), saveBtn)
   return h("div", { class: "row" }, ...kids)
}

// saveDialog is the shared try / refresh / close / notice / catch of every
// modal's Save. Validation and the request body stay in the caller. True once
// saved and closed; false when the dialog stays open showing errText in its
// error box (a 409 while the fetch loop holds the lock, a validation 400, an
// expired session beside the reload prompt).
export async function saveDialog(
   dlg: HTMLDialogElement,
   errBox: HTMLElement,
   doApi: () => Promise<unknown>,
   okMsg: string,
): Promise<boolean> {
   try {
      await doApi()
   } catch (e) {
      errBox.textContent = errText(e)
      return false
   }
   closeDialog(dlg)
   await settle(okMsg)
   return true
}

// After a write landed: the refresh request and the re-read, then the notice.
// A failed re-read (a blip after the write) is not a failed write — reporting
// it as one would invite a second Save that duplicates an add or trips over
// the URL claim — so the notice says what landed and what did not.
async function settle(okMsg: string): Promise<void> {
   try {
      await mutated()
      notice.show(okMsg)
   } catch (e) {
      notice.show(`${okMsg} — the feed list could not be re-read: ${errText(e)}`)
   }
}

// A data table from its header row and its body rows: a string header is a
// plain <th>, an element rides as-is.
export function dataTable(headers: (string | HTMLElement)[], rows: HTMLElement[]): HTMLTableElement {
   const table = h(
      "table",
      {},
      h("thead", {}, h("tr", {}, ...headers.map((x) => (typeof x === "string" ? h("th", {}, x) : x)))),
   )
   table.append(h("tbody", {}, ...rows))
   return table
}

interface StepsOpts {
   placeholder?: string
   emptyNote?: string
   hint?: string
}

// stepsEditor renders an editable pipeline-step list (one input per step,
// remove buttons, "+ step") into the returned box, mutating `steps` in place.
// Shared by the recipe editor and the feed editor's pipe override.
export function stepsEditor(steps: string[], opts?: StepsOpts): HTMLElement {
   const o = opts || {}
   const box = h("div", { class: "steps" })
   function draw(): void {
      box.replaceChildren()
      steps.forEach((s, i) => {
         const inp = h("input", {
            value: s,
            placeholder: o.placeholder || null,
            oninput: (e: Event) => (steps[i] = (e.target as HTMLInputElement).value),
         })
         box.append(
            h(
               "div",
               { class: "step" },
               inp,
               iconBtn("delete", "Remove step", () => {
                  steps.splice(i, 1)
                  draw()
               }),
            ),
         )
      })
      const addBtn = h(
         "button",
         {
            class: "btn",
            onclick: () => {
               steps.push("")
               draw()
               // NOT `.step:last-of-type`: draw() appends the step rows and then
               // a div.foot, and :last-of-type keys on the TAG.
               const inputs = box.querySelectorAll<HTMLInputElement>(".step input")
               inputs[inputs.length - 1]?.focus()
            },
         },
         "+ step",
      )
      box.append(
         h(
            "div",
            { class: "foot" },
            addBtn,
            !steps.length && o.emptyNote ? h("span", { class: "muted" }, o.emptyNote) : "",
         ),
      )
      if (steps.length && o.hint) box.append(h("p", { class: "hint" }, o.hint))
   }
   draw()
   return box
}

// pipeTokens renders a recipe's pipe steps as connected wire tokens (mono
// chips joined by → arrows); a built-in #mod gets the signal tint. Empty pipe
// → em dash.
export function pipeTokens(pipe?: string[]): HTMLElement {
   const steps = pipe || []
   if (!steps.length) return h("span", { class: "muted" }, "—")
   const kids: Node[] = []
   steps.forEach((s, i) => {
      if (i) kids.push(h("span", { class: "arrow" }, "→"))
      kids.push(h("span", { class: "tok" + (s.startsWith("#") ? " builtin" : "") }, s))
   })
   return h("div", { class: "pipe" }, ...kids)
}

// overrideChip marks a feed carrying feed-level {ingest, pipe, secrets}
// overrides on top of its recipe; the tooltip says which axis. "" (renders as
// nothing) when the feed has none. The three axes are the ones the feed
// editor folds behind Advanced: a feed whose only override is its secret
// grant still wears the badge, or saved config hides silently.
export function overrideChip(f: { ingest?: string; pipe?: string[]; secrets?: string[] }): HTMLElement | string {
   const axes = [f.ingest && "ingest", (f.pipe || []).length && "pipe", (f.secrets || []).length && "secrets"].filter(
      Boolean,
   )
   if (!axes.length) return ""
   return h("span", { class: "chip recipe", title: "feed-level " + axes.join(" + ") + " override" }, "override")
}

// splitScopes parses a comma/space-separated secret-scope input into the
// string[] the API takes — trimmed, empties dropped. Both editors' bodies are
// full-replace, so the field always ships.
export function splitScopes(value: string): string[] {
   return value
      .split(/[\s,]+/)
      .map((s) => s.trim())
      .filter(Boolean)
}

// appendRecipeOptions fills a <select> with recipe-name options from the
// recipes map (skipping the implicit "default"), marking `selected` chosen.
export function appendRecipeOptions(sel: HTMLSelectElement, selected: string, recipes: Record<string, Recipe>): void {
   for (const n of Object.keys(recipes).sort()) {
      if (n === "default") continue
      const o = h("option", { value: n }, n)
      if (n === selected) o.selected = true
      sel.append(o)
   }
}

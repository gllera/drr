// manage/kit.ts — the dialog kit the management surfaces are built from:
// admin/dom.ts's element and icon primitives, admin/ui.ts's modal and form
// helpers, re-homed in the reader. The dialogs open through the reader's one
// modal mechanism (dialog.ts, D127): native <dialog>s shown with
// showModal that stack (a confirm over the editor, a
// preview over Recipes), keep the rest of the page inert, and keep their keys
// — Escape is claimed and closes the top dialog alone, so app.ts's keymap
// stands down and the picker beneath stays open; every other keydown stops
// at the dialog. Each open builds a fresh element and the close removes it:
// nothing is memoized, nothing leaks. Their CSS is manage.css, scoped under
// dialog.srr-mdlg with admin's class names kept. A management dialog has no
// light dismiss: a press outside a form must not throw away what was typed.
//
// Nothing here writes a model atom: a mutation ends in overview.mutated(),
// which asks the reader for a refresh through refresh.ts's own writer.

import { ApiError } from "../api"
import * as dialog from "../dialog"
import { errText, LONG_TIMEOUT_MS, mapi } from "./api"
import { loadOverview, mutated } from "./overview"
import type { OverviewView, Recipe } from "./types"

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
// at the foot of the topmost open management dialog instead, for NOTICE_MS —
// the management dialog's even when the error popup has opened above it,
// where the strip waits for the popup to go.
const NOTICE_MS = 4000
let appNotice: (text: string) => void = () => {}
export const notice: { show: (text: string) => void } = {
   show: (text) => {
      const top = dialog.topDialog("dialog.srr-mdlg")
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

// loadOverviewOrNotice is the dialog openers' read of the snapshot: a failed
// read (the session, the lock) is noticed and null comes back, so the caller
// opens nothing.
export async function loadOverviewOrNotice(): Promise<OverviewView | null> {
   try {
      return await loadOverview()
   } catch (e) {
      notice.show(errText(e))
      return null
   }
}

// openDialog opens a fresh <dialog class="srr-mdlg <cls>"> holding `kids`
// through dialog.ts's openDialog: shown modal, Escape claimed, every other
// keydown stopped at it, removed however it closes (closeDialog, the
// browser's own cancel — a back gesture — or a caller's dlg.close()).
export function openDialog(cls: string, ...kids: Node[]): HTMLDialogElement {
   return dialog.openDialog("srr-mdlg " + cls, kids)
}

// closeDialog closes and removes; a second call is a no-op.
export const closeDialog = dialog.closeDialog

// A Closer is what a form leaves by on Cancel, a Save or a confirmed Delete:
// the dialog it sits in, or, for an editor drawn in place (a Settings
// section's sub-view, D206), the function that leaves it. The
// kit calls it at most once per Cancel, Save or Delete: a Delete from
// dialogRow whose onDelete leaves through confirmDelete's `from` (the same
// closer) is not left a second time (`deleting`, below). A Save's or a
// Delete's call comes after the request's round trip, when the operator may
// have moved on: a function closer must then do nothing, which a Settings
// section's ctx.closer() guarantees (settings/types.ts).
export type Closer = HTMLDialogElement | (() => void)

// The Deletes dialogRow has in flight, each with the closer its form leaves
// by and whether confirmDelete, given that closer as `from`, has left it
// already. A record lives for one Delete click, so a Cancel or another Delete
// on the same closer meanwhile is unaffected.
const deleting = new Set<{ closer: Closer; left: boolean }>()

// closeWith leaves by `c`: closes the dialog, or calls the function.
export function closeWith(c: Closer): void {
   if (typeof c === "function") c()
   else closeDialog(c)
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
// every delete action; `what` names the item as the notices say it ("Deleted
// <what>"). True once the delete landed; false when declined or failed (the
// failure is noticed — in the editor the delete came from, when `from` names
// it, since that dialog is the top one once the confirm closed). A landed
// delete closes `from` before the notice, so the notice lands in the dialog
// beneath it (the Recipes table, say) or in the app, not in an editor about
// to go; an editor in place (a function closer) is left the same way.
//
// A feed's or a branch's deletion runs in batched sessions (D77) that the
// server finishes even when the client goes away (D50), so a large one is
// given LONG_TIMEOUT_MS, and a timeout is no failure: the outcome is unknown.
// The view is re-read and the notice says the delete may still be finishing;
// the editor stays, and a later Delete that finds the item gone (a 404)
// reads as already gone and leaves as a landed one does.
export async function confirmDelete(question: string, path: string, what: string, from?: Closer): Promise<boolean> {
   if (!(await confirmDialog(question))) return false
   let okMsg = "Deleted " + what
   try {
      await mapi("DELETE", path, undefined, undefined, { timeoutMs: LONG_TIMEOUT_MS })
   } catch (e) {
      if (e instanceof ApiError && e.kind === "timeout") {
         await settle(`Deleting ${what} timed out here: it may still be finishing`)
         return false
      }
      if (!(e instanceof ApiError && e.kind === "http" && e.status === 404)) {
         notice.show(errText(e))
         return false
      }
      okMsg = "Already gone: " + what
   }
   if (from !== undefined) {
      closeWith(from)
      for (const d of deleting) if (d.closer === from) d.left = true
   }
   await settle(okMsg)
   return true
}

// dialogRow builds the modal footer: Cancel + Save on the right, plus — when
// an onDelete is given (an existing, deletable item) — a Delete button on the
// left. onDelete resolves true on a confirmed delete, and the dialog closes
// (given a function closer, the editor in place is left), unless onDelete's
// confirmDelete has left it already through `from`: once per Delete.
export function dialogRow(dlg: Closer, saveBtn: HTMLElement, onDelete?: (() => Promise<boolean>) | null): HTMLElement {
   const kids: Node[] = []
   if (onDelete) {
      kids.push(
         h(
            "button",
            {
               class: "btn danger delete-left",
               onclick: async () => {
                  const d = { closer: dlg, left: false }
                  deleting.add(d)
                  try {
                     if ((await onDelete()) && !d.left) closeWith(dlg)
                  } finally {
                     deleting.delete(d)
                  }
               },
            },
            "Delete",
         ),
      )
   }
   kids.push(h("button", { class: "btn", onclick: () => closeWith(dlg) }, "Cancel"), saveBtn)
   return h("div", { class: "row" }, ...kids)
}

// saveDialog is the shared try / refresh / close / notice / catch of every
// modal's Save. Validation and the request body stay in the caller. True once
// saved and closed (a function closer called); false when the form stays open
// showing errText in its error box (a 409 while the fetch loop holds the
// lock, a validation 400, an expired session beside the reload prompt). The
// operator may have moved on while the request was out (Escape, another
// section): the form is gone and its box with it, so the failure is noticed
// instead, naming `what`, the item, as a landed Save's notice would have
// said it landed.
export async function saveDialog(
   dlg: Closer,
   errBox: HTMLElement,
   doApi: () => Promise<unknown>,
   okMsg: string,
   what: string,
): Promise<boolean> {
   try {
      await doApi()
   } catch (e) {
      errBox.textContent = errText(e)
      if (!errBox.isConnected) notice.show(`Could not save ${what}: ${errText(e)}`)
      return false
   }
   closeWith(dlg)
   await settle(okMsg)
   return true
}

// unchangedSince guards a Save that sends every field of an item from the
// snapshot its form opened on (D231): a change made
// meanwhile (another tab, MCP, the configuration editor) would be silently
// reverted. It re-reads the snapshot, as the form loaded it, and reads the
// item there with `read` (undefined: the store no longer has it). True when
// that equals `opened`, what `read` gave on the snapshot the form opened on,
// so the Save may go. Else nothing is sent: the form keeps what was typed and
// its box says what moved (`says.changed`, or `says.gone` for an item gone),
// with a Reload that draws the form again from the new snapshot, dropping
// the edits, when the host gives `reload`. A failed re-read fails the Save.
// A form the operator has left meanwhile is noticed, naming `what`, as
// saveDialog does.
//
// What remains: the re-read and the write are two requests, so a change
// landing between them is still overwritten. Closing that window takes a
// base the server checks on the write, as the configuration's apply has
// (D204), which the item routes do not take.
export async function unchangedSince<T>(
   errBox: HTMLElement,
   what: string,
   opened: T,
   read: (snap: OverviewView) => T | undefined,
   says: { changed: string; gone?: string },
   reload?: () => void,
): Promise<boolean> {
   let why: string
   let moved = false
   try {
      const now = read(await loadOverview())
      if (JSON.stringify(now) === JSON.stringify(opened)) return true
      moved = true
      why = now === undefined && says.gone !== undefined ? says.gone : says.changed
   } catch (e) {
      why = errText(e)
   }
   if (!errBox.isConnected) {
      notice.show(`Could not save ${what}: ${why.charAt(0).toLowerCase()}${why.slice(1)}`)
      return false
   }
   errBox.replaceChildren(why)
   if (moved && reload !== undefined) {
      const title = "Draw the form again as the store has it now, dropping your edits"
      errBox.append(" ", h("button", { type: "button", class: "btn stale-reload", title, onclick: reload }, "Reload"))
   }
   return false
}

// After a write landed: the refresh request and the re-read, then the notice.
// A failed re-read (a blip after the write) is not a failed write — reporting
// it as one would invite a second Save that duplicates an add or trips over
// the URL claim — so the notice says what landed and what did not.
export async function settle(okMsg: string): Promise<void> {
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

// recipeNames is the snapshot's recipe names sorted, without the implicit
// `default`: the editor's chips, the Recipes table and the two <select>s all
// list recipes in this one order.
export function recipeNames(recipes: Record<string, Recipe>): string[] {
   return Object.keys(recipes)
      .filter((n) => n !== "default")
      .sort()
}

// appendRecipeOptions fills a <select> with recipe-name options from the
// recipes map (skipping the implicit "default"), marking `selected` chosen.
export function appendRecipeOptions(sel: HTMLSelectElement, selected: string, recipes: Record<string, Recipe>): void {
   for (const n of recipeNames(recipes)) {
      const o = h("option", { value: n }, n)
      if (n === selected) o.selected = true
      sel.append(o)
   }
}

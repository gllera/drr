// settings/recipes.ts — the Recipes section (D206): what the
// Recipes dialog held, moved into the page. The top is the recipe table
// (`default` first), "+ New recipe" and the preview panel; a recipe's editor
// opens in place at sub `<name>` (the shell has decoded it) or `new`, in the
// table's stead, and leaves through ctx.closer(): Save, Cancel and a
// confirmed Delete are back at the table, the focus on the row's Edit button
// (on "+ New recipe" for a new recipe's Cancel, or a row that is gone).
// A recipe named `new` or starting `recipe:` would collide with the New
// form's sub or read as the escape: its sub is `recipe:<name>` (the Edit
// buttons write it; any other sub is the name itself). An unknown name shows
// the table and a notice. The editor opens with its first field focused. The table redraws whenever
// a snapshot is adopted, and only the table: the preview panel keeps its
// inputs (previewState holds the url and the recipe). A Save over a recipe
// changed since the editor opened sends nothing; the editor's Reload draws
// its sub-view again from the snapshot the check read (D231).

import { h, loadOverviewOrNotice, notice } from "../manage/kit"
import { overview, watch } from "../manage/overview"
import { previewPanel, recipeEditorKids, recipesTable } from "../manage/recipes"
import type { SectionCtx, SectionView } from "./types"

const NEW = "new"
const ESC = "recipe:"
const subOf = (name: string): string => (name === NEW || name.startsWith(ESC) ? ESC + name : name)
const nameOfSub = (sub: string): string => (sub.startsWith(ESC) ? sub.slice(ESC.length) : sub)

export function mount(host: HTMLElement, ctx: SectionCtx): SectionView {
   host.classList.add("recipes")
   let visit = 0 // bumped by every show: a late snapshot read draws nothing
   let atTop = false
   let fresh = true
   // Where the focus belongs once the table is up: a recipe's row (its Edit
   // button), or null for "+ New recipe". Undefined = nothing to restore.
   let pending: string | null | undefined
   let applying = false
   // The recipes there were when the New form opened: a row beyond them, once
   // it is saved, is the one to focus.
   let before: Set<string> | null = null
   const tableBox = h("div", { class: "recipes-table" })
   const panel = previewPanel()
   const newBtn = h("button", { class: "btn primary", onclick: () => open(NEW, null) }, "+ New recipe")
   const top = h("div", {}, h("div", { class: "toolbar" }, newBtn), tableBox, panel.el)

   // The operator moving the focus themselves, in the table's view, ends the restore.
   top.addEventListener("focusin", () => {
      if (!applying) pending = undefined
   })

   function open(sub: string, name: string | null): void {
      pending = name
      ctx.go(sub)
   }

   function restoreFocus(): void {
      if (pending === undefined) return
      const rows = [...tableBox.querySelectorAll<HTMLTableRowElement>("tbody tr")]
      const nameOf = (r: HTMLTableRowElement): string => r.querySelector("td")?.textContent ?? ""
      const known = before
      const row =
         pending === null ? known && rows.find((r) => !known.has(nameOf(r))) : rows.find((r) => nameOf(r) === pending)
      applying = true
      try {
         ;(row?.querySelector<HTMLButtonElement>("td.actions button") ?? newBtn).focus()
      } finally {
         applying = false
      }
   }

   function draw(): void {
      const recipes = overview()?.recipes ?? {}
      tableBox.replaceChildren(recipesTable(recipes, (name) => open(subOf(name), name)))
      panel.refill(recipes)
   }

   const unwatch = watch((ev) => {
      if (ev === "adopted" && atTop) {
         draw()
         restoreFocus()
      }
   })

   async function show(sub: string | null): Promise<void> {
      const mine = ++visit
      atTop = false
      // Made now, in the visit of this sub-view: a late Save or Delete moves nothing.
      const closer = ctx.closer()
      // The first visit reads afresh; moves after it use the last snapshot
      // (an adopted one redraws the table anyway).
      const snap = (fresh ? null : overview()) ?? (await loadOverviewOrNotice())
      fresh = false
      if (mine !== visit) return
      if (snap === null) {
         host.replaceChildren(h("p", { class: "muted" }, "The recipes could not be read."))
         return
      }
      const recipes = snap.recipes
      let missing: string | undefined
      const editing = sub === null || sub === NEW ? null : nameOfSub(sub)
      if (sub === NEW || (editing !== null && Object.hasOwn(recipes, editing))) {
         // Leaving the editor returns the focus to where it came from.
         pending ??= editing
         before = editing === null ? new Set(Object.keys(recipes)) : null
         const kids = recipeEditorKids(editing, recipes, closer, () => void show(sub))
         const ed = h("div", { class: "recipe-editor" }, ...kids)
         host.replaceChildren(ed)
         ed.querySelector<HTMLInputElement>("input:not(:disabled)")?.focus()
         return
      }
      if (editing !== null) missing = editing
      atTop = true
      host.replaceChildren(top)
      draw()
      if (missing !== undefined) notice.show("No recipe named " + missing)
      restoreFocus()
   }

   return {
      show: (sub) => void show(sub),
      dispose: unwatch,
   }
}

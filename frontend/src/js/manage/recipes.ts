// manage/recipes.ts — the Recipes dialog (the settings menu's "Recipes…"):
// the recipe table, the create/edit recipe editor, and the "preview a recipe
// against a URL" panel (whose url and recipe persist across opens through
// previewState). admin/recipes.ts over the manage kit (admin-integration
// design §4.5): a native <dialog>, read from the lazily loaded overview
// snapshot, every write through mapi and the kit's saveDialog /
// confirmDelete (each ending in overview.mutated(), so the reader refreshes
// and the snapshot is re-read), no model atom written here.
//
// The table is sorted with `default` pinned first — it is the recipe every
// other one inherits from, and the implicit one every feed without a recipe
// runs — then the rest by name. While the dialog is open, a save or a delete
// from the editor redraws its table (and the preview panel's recipe select)
// from the new snapshot: the dialog watches the overview for as long as it is
// open and redraws when a snapshot is adopted.

import { mapi } from "./api"
import {
   appendRecipeOptions,
   type Closer,
   closeDialog,
   confirmDelete,
   dataTable,
   dialogRow,
   h,
   iconBtn,
   loadOverviewOrNotice,
   openDialog,
   pipeTokens,
   recipeNames,
   saveDialog,
   splitScopes,
   stepsEditor,
} from "./kit"
import { overview, watch } from "./overview"
import { previewState, renderPreviewInto } from "./preview"
import type { Recipe } from "./types"

// recipesTable is the recipe table (the Settings section draws it too): each
// row's Edit button calls onEdit with the recipe.
export function recipesTable(
   recipes: Record<string, Recipe>,
   onEdit: (name: string, rcp: Recipe) => void,
): HTMLTableElement {
   const body: HTMLElement[] = []
   // `default` first when the snapshot has one, then the rest alphabetically.
   const names = recipeNames(recipes)
   if ("default" in recipes) names.unshift("default")
   for (const name of names) {
      const rcp = recipes[name]
      body.push(
         h(
            "tr",
            {},
            h("td", {}, h("span", { class: "chip" }, name)),
            h("td", {}, rcp.ingest ? h("span", { class: "chip" }, rcp.ingest) : h("span", { class: "muted" }, "#feed")),
            h("td", {}, pipeTokens(rcp.pipe)),
            h("td", {}, ...(rcp.secrets || []).map((s) => h("span", { class: "chip" }, s))),
            h(
               "td",
               { class: "actions" },
               iconBtn("edit", "Edit", () => onEdit(name, rcp)),
            ),
         ),
      )
   }
   return dataTable(["name", "ingest", "pipe", "secrets", ""], body)
}

// showRecipesDialog reads the snapshot (a failure is noticed and nothing
// opens), then opens the dialog: the title, the "+ New recipe" toolbar, the
// table, the preview panel and a Close row.
export async function showRecipesDialog(): Promise<void> {
   if ((await loadOverviewOrNotice()) === null) return
   const tableBox = h("div", { class: "recipes-table" })
   const panel = previewPanel()
   function draw(): void {
      const recipes = overview()?.recipes ?? {}
      tableBox.replaceChildren(recipesTable(recipes, openRecipeEditor))
      panel.refill(recipes)
   }
   const dlg = openDialog(
      "recipes srr-mdlg-lg",
      h("h3", {}, "Recipes"),
      h(
         "div",
         { class: "toolbar" },
         h("button", { class: "btn primary", onclick: () => openRecipeEditor(null, null) }, "+ New recipe"),
      ),
      tableBox,
      panel.el,
      h("div", { class: "row" }, h("button", { class: "btn", onclick: () => closeDialog(dlg) }, "Close")),
   )
   draw()
   // The dialog redraws whenever a snapshot is adopted (an editor's save or
   // delete re-reads it), for as long as it is open.
   const unwatch = watch((ev) => {
      if (ev === "adopted") draw()
   })
   dlg.addEventListener("close", unwatch)
}

async function deleteRecipe(name: string, from: Closer): Promise<boolean> {
   return confirmDelete(
      `Delete recipe "${name}"?`,
      "/api/recipes/" + encodeURIComponent(name),
      "Deleted recipe " + name,
      from,
   )
}

// recipeEditorKids builds the recipe editor's form: on `name` and its recipe
// (the name read-only), or, with name null, the New recipe form. Save PUTs the
// full-replace body {ingest, pipe, secrets} — the secret grant always ships
// as an array, or a save would wipe it — and leaves through `closer` alone;
// Delete (every recipe but `default`) confirms, DELETEs and leaves the same
// way. The Settings section draws the kids in place (closer = its
// ctx.closer()); the old dialog draws them in a <dialog> (closer = the dialog).
export function recipeEditorKids(name: string | null, rcp: Recipe | null, closer: Closer): Node[] {
   const isEdit = name !== null
   const nameIn = h("input", { id: "r_name", name: "name", value: name ?? "", disabled: isEdit })
   const ingestIn = h("input", {
      id: "r_ingest",
      name: "ingest",
      value: rcp?.ingest ?? "",
      placeholder: "#feed (default)",
   })
   const steps = rcp?.pipe ? [...rcp.pipe] : []
   const stepsBox = stepsEditor(steps, {
      placeholder: "#sanitize or a shell command",
      emptyNote:
         name === "default" ? "no steps — articles pass through unchanged" : "inherits the default recipe's pipe",
   })
   // Secret scopes granted to the recipe's external commands: names from
   // drr.yaml's secrets section, comma-separated. Must round-trip — the PUT
   // body is full-replace, so omitting it would wipe the grant on every save.
   const secretsIn = h("input", {
      id: "r_secrets",
      name: "secrets",
      value: (rcp?.secrets ?? []).join(", "),
      placeholder: "no secrets (scope names, comma-separated)",
   })
   const err = h("div", { class: "formerr" })

   const save = h(
      "button",
      {
         class: "btn primary",
         onclick: async () => {
            err.textContent = ""
            const nm = (name ?? nameIn.value).trim()
            if (!nm) {
               err.textContent = "name required"
               return
            }
            const body = {
               ingest: ingestIn.value.trim(),
               pipe: steps.map((s) => s.trim()).filter(Boolean),
               secrets: splitScopes(secretsIn.value),
            }
            await saveDialog(
               closer,
               err,
               () => mapi("PUT", "/api/recipes/" + encodeURIComponent(nm), body),
               (isEdit ? "Updated " : "Created ") + "recipe " + nm,
            )
         },
      },
      "Save",
   )

   return [
      h("h3", {}, isEdit ? "Edit recipe" : "New recipe"),
      h("label", { for: "r_name" }, "Name"),
      nameIn,
      h("label", { for: "r_ingest" }, "Ingest (blank = inherit default)"),
      ingestIn,
      h("label", {}, "Pipe steps"),
      stepsBox,
      h("label", { for: "r_secrets" }, "Secret scopes"),
      secretsIn,
      h(
         "p",
         { class: "hint" },
         "drr.yaml secret scopes granted to this recipe's external commands. Blank = no secrets.",
      ),
      err,
      dialogRow(closer, save, isEdit && name !== "default" ? () => deleteRecipe(name, closer) : null),
   ]
}

// openRecipeEditor opens the editor in its own dialog (the Recipes dialog's
// door, until it goes); either way the open Recipes dialog, if any, redraws
// when the re-read snapshot is adopted.
export function openRecipeEditor(name: string | null, rcp: Recipe | null): void {
   const dlg = openDialog("recipe-editor")
   dlg.append(...recipeEditorKids(name, rcp, dlg))
}

export interface PreviewPanel {
   el: HTMLElement
   // Refill the recipe select from a (new) recipes map. A previewState.recipe
   // that no longer exists falls back to the select's first option, default.
   refill: (recipes: Record<string, Recipe>) => void
}

// previewPanel builds the "preview a recipe against a URL" section: the URL
// input and recipe select (both remembered in previewState), the Preview
// button and its output box.
export function previewPanel(): PreviewPanel {
   const url = h("input", {
      type: "url",
      class: "preview-url",
      placeholder: "https://example.com/feed",
      value: previewState.url,
      oninput: (e: Event) => (previewState.url = (e.target as HTMLInputElement).value),
   })
   const recipeSel = h("select", {
      onchange: (e: Event) => (previewState.recipe = (e.target as HTMLSelectElement).value),
   })
   const out = h("div", {})
   const go = h(
      "button",
      { class: "btn", onclick: () => void renderPreviewInto(out, url.value, recipeSel.value) },
      "Preview",
   )
   const el = h(
      "div",
      { class: "preview-panel" },
      h("h3", { class: "section-head" }, "Preview a recipe against a URL"),
      h("div", { class: "toolbar" }, url, recipeSel, go),
      out,
   )
   return {
      el,
      refill(recipes) {
         recipeSel.replaceChildren(h("option", { value: "default" }, "default"))
         appendRecipeOptions(recipeSel, previewState.recipe, recipes)
         previewState.recipe = recipeSel.value
      },
   }
}

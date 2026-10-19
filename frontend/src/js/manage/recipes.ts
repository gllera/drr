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
// from the new snapshot: the editor holds the open dialog's draw() closure,
// and the dialog's close lets go of it.

import { errText, mapi } from "./api"
import {
   appendRecipeOptions,
   closeDialog,
   confirmDelete,
   dataTable,
   dialogRow,
   h,
   iconBtn,
   notice,
   openDialog,
   pipeTokens,
   saveDialog,
   splitScopes,
   stepsEditor,
} from "./kit"
import { loadOverview, overview } from "./overview"
import { previewState, renderPreviewInto } from "./preview"
import type { Recipe } from "./types"

// The open Recipes dialog's redraw, or null when none is open. The editor
// calls it after a save or a delete landed (the snapshot is re-read by then).
let redraw: (() => void) | null = null

// recipeNames sorts the snapshot's recipe names: `default` first, then the
// rest alphabetically.
function recipeNames(recipes: Record<string, Recipe>): string[] {
   const names = Object.keys(recipes)
      .filter((n) => n !== "default")
      .sort()
   if ("default" in recipes) names.unshift("default")
   return names
}

function recipesTable(recipes: Record<string, Recipe>): HTMLTableElement {
   const body: HTMLElement[] = []
   for (const name of recipeNames(recipes)) {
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
               iconBtn("edit", "Edit", () => openRecipeEditor(name, rcp)),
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
   try {
      await loadOverview()
   } catch (e) {
      notice.show(errText(e))
      return
   }
   const tableBox = h("div", { class: "recipes-table" })
   const panel = previewPanel()
   function draw(): void {
      const recipes = overview()?.recipes ?? {}
      tableBox.replaceChildren(recipesTable(recipes))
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
   redraw = draw
   dlg.addEventListener("close", () => {
      if (redraw === draw) redraw = null
   })
}

async function deleteRecipe(name: string, from: HTMLDialogElement): Promise<boolean> {
   return confirmDelete(
      `Delete recipe "${name}"?`,
      "/api/recipes/" + encodeURIComponent(name),
      "Deleted recipe " + name,
      from,
   )
}

// openRecipeEditor opens the recipe editor: on `name` and its recipe (the
// name read-only), or, with name null, the New recipe form. Save PUTs the
// full-replace body {ingest, pipe, secrets} — the secret grant always ships
// as an array, or a save would wipe it — and closes the editor alone; Delete
// (every recipe but `default`) confirms, DELETEs and closes it. Either way
// the open Recipes dialog, if any, redraws from the re-read snapshot.
export function openRecipeEditor(name: string | null, rcp: Recipe | null): void {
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
            const ok = await saveDialog(
               dlg,
               err,
               () => mapi("PUT", "/api/recipes/" + encodeURIComponent(nm), body),
               (isEdit ? "Updated " : "Created ") + "recipe " + nm,
            )
            if (ok) redraw?.()
         },
      },
      "Save",
   )

   const dlg = openDialog(
      "recipe-editor",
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
   )
   dlg.append(
      dialogRow(
         dlg,
         save,
         isEdit && name !== "default"
            ? async () => {
                 const ok = await deleteRecipe(name, dlg)
                 if (ok) redraw?.()
                 return ok
              }
            : null,
      ),
   )
}

interface PreviewPanel {
   el: HTMLElement
   // Refill the recipe select from a (new) recipes map. A previewState.recipe
   // that no longer exists falls back to the select's first option, default.
   refill: (recipes: Record<string, Recipe>) => void
}

// previewPanel builds the "preview a recipe against a URL" section: the URL
// input and recipe select (both remembered in previewState), the Preview
// button and its output box.
function previewPanel(): PreviewPanel {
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

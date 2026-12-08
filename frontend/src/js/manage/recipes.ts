// manage/recipes.ts — the Recipes builders Settings › Recipes draws
// (settings/recipes.ts, D206): the recipe table, the create/edit
// recipe editor, and the "preview a recipe against a URL" panel (whose url
// and recipe persist across visits through previewState). admin/recipes.ts
// over the manage kit (admin-integration design §4.5): drawn from the lazily
// loaded overview snapshot the section reads, every write through mapi and
// the kit's saveDialog / confirmDelete (each ending in overview.mutated(), so
// the reader refreshes and the snapshot is re-read), no model atom written
// here.
//
// The table is sorted with `default` pinned first — it is the recipe every
// other one inherits from, and the implicit one every feed without a recipe
// runs — then the rest by name.

import { mapi } from "./api"
import {
   appendRecipeOptions,
   type Closer,
   confirmDelete,
   dataTable,
   dialogRow,
   h,
   iconBtn,
   pipeTokens,
   recipeNames,
   saveDialog,
   splitScopes,
   stepsEditor,
   unchangedSince,
} from "./kit"
import { previewState, renderPreviewInto } from "./preview"
import type { Recipe } from "./types"

// recipesTable is the recipe table: each row's Edit button calls onEdit with
// the recipe.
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

async function deleteRecipe(name: string, from: Closer): Promise<boolean> {
   return confirmDelete(`Delete recipe "${name}"?`, "/api/recipes/" + encodeURIComponent(name), "recipe " + name, from)
}

// A recipe as a Save sends it, absent fields at their defaults: what the
// stale check compares (D231).
function recipeFields(r: Recipe): Required<Recipe> {
   return { ingest: r.ingest ?? "", pipe: r.pipe ?? [], secrets: r.secrets ?? [] }
}

// recipeEditorKids builds the recipe editor's form: on `name` and its recipe
// in `recipes`, the snapshot's map (the name read-only), or, with name null,
// the New recipe form. Save PUTs the full-replace body {ingest, pipe,
// secrets} — the secret grant always ships as an array, or a save would wipe
// it — and leaves through `closer` alone; Delete (every recipe but `default`)
// confirms, DELETEs and leaves the same way. The PUT creates and replaces
// alike, so the New form refuses a name `recipes` already has: saving it
// would replace that recipe for every feed on it. Save first re-reads the
// snapshot and sends nothing over a recipe changed or deleted since the form
// opened, or, for New, one created meanwhile (D231): the form
// keeps what was typed, and an edit's offers `reload`, the host's way to draw
// it again from the store. The Settings section draws the kids in place
// (closer = its ctx.closer()).
export function recipeEditorKids(
   name: string | null,
   recipes: Record<string, Recipe>,
   closer: Closer,
   reload?: () => void,
): Node[] {
   const isEdit = name !== null
   const rcp = isEdit ? recipes[name] : null
   const nameIn = h("input", { id: "srr-recipe-name", name: "name", value: name ?? "", disabled: isEdit })
   const ingestIn = h("input", {
      id: "srr-recipe-ingest",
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
      id: "srr-recipe-secrets",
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
            const exists = `recipe ${nm} already exists: edit that recipe instead`
            if (!isEdit && Object.hasOwn(recipes, nm)) {
               err.textContent = exists
               return
            }
            const fresh = await unchangedSince(
               err,
               "recipe " + nm,
               rcp === null ? undefined : recipeFields(rcp),
               (snap) => (Object.hasOwn(snap.recipes, nm) ? recipeFields(snap.recipes[nm]) : undefined),
               isEdit
                  ? {
                       changed: "This recipe changed since you opened it.",
                       gone: "This recipe was deleted since you opened it.",
                    }
                  : { changed: exists },
               isEdit ? reload : undefined,
            )
            if (!fresh) return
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
               "recipe " + nm,
            )
         },
      },
      "Save",
   )

   return [
      h("h3", {}, isEdit ? "Edit recipe" : "New recipe"),
      h("label", { for: "srr-recipe-name" }, "Name"),
      nameIn,
      h("label", { for: "srr-recipe-ingest" }, "Ingest (blank = inherit default)"),
      ingestIn,
      h("label", {}, "Pipe steps"),
      stepsBox,
      h("label", { for: "srr-recipe-secrets" }, "Secret scopes"),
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

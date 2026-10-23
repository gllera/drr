// manage/categories.ts — the Categories dialog (the settings menu's
// "Categories…"): the operator's topic tree, depth first and indented, each
// branch with its article count, to add, rename, re-describe, reorder (↑/↓
// among siblings) and delete branches, plus the sorter's status line
// (design §6.5). After recipes.ts's shape: read from the lazily loaded
// overview snapshot, every write through mapi and the kit's saveDialog /
// confirmDelete (each ending in overview.mutated()), the dialog redrawing
// from the re-read snapshot, no model atom written here.
//
// The server validates a name (1–64 bytes trimmed, no "/" or control
// characters, unique among siblings ignoring case) and a description (≤ 600
// code points, trimmed); the editor pre-checks the cheap ones for a better message, and
// shows the server's own error as is for the rest.

import { errText, mapi } from "./api"
import {
   closeDialog,
   confirmDelete,
   dataTable,
   dialogRow,
   h,
   iconBtn,
   notice,
   openDialog,
   relTime,
   saveDialog,
} from "./kit"
import { loadOverview, mutated, overview } from "./overview"
import type { CategoryView, FeedListView, SortingView } from "./types"

const NAME_MAX_BYTES = 64
const DESCRIPTION_MAX = 600

// The open dialog's redraw, or null when none is open (the editor calls it
// after a save landed).
let redraw: (() => void) | null = null

// sortingSummary is the one-line sorter health: "off" without a sorter;
// "ok · last sorted <time ago>" when healthy; else the config error or the
// last error, with the unsortable count. The store card shows it too.
export function sortingSummary(s: SortingView): string {
   if (!s.enabled) return "off"
   const unsortable = s.unsortable > 0 ? ` · ${s.unsortable} unsortable` : ""
   const error = s.config_error || (s.failures > 0 ? s.last_error || "failing" : "")
   if (error) return error + unsortable
   return (s.last_ok ? `ok · last sorted ${relTime(s.last_ok)}` : "ok · not sorted yet") + unsortable
}

// The branch's depth, from its parent chain (a missing parent ends it).
function depthOf(c: CategoryView, byId: Map<number, CategoryView>): number {
   let depth = 0
   for (let p = byId.get(c.parent); p && depth < 64; p = byId.get(p.parent)) depth++
   return depth
}

function sortingStatus(s: SortingView): HTMLElement {
   const box = h("div", { class: "sorting-status" }, h("h3", { class: "section-head" }, "Sorting"))
   const line = (text: string) => box.append(h("p", { class: "hint" }, text))
   line(sortingSummary(s))
   if (s.enabled) {
      line(`model ${s.model || "—"} · last sorted ${relTime(s.last_ok)} · last failure ${relTime(s.last_failure)}`)
      line(`${s.calls} calls · ${s.input_tokens} input tokens · ${s.output_tokens} output tokens`)
   }
   return box
}

// The muted line under a branch's name, "tags: a, b · feeds: X, Y", "" when
// the branch claims nothing (D137). A feed the snapshot lacks shows as #id.
function sourcesLine(c: CategoryView, feedTitles: Map<number, string>): string {
   const parts: string[] = []
   if (c.tags.length > 0) parts.push("tags: " + c.tags.join(", "))
   if (c.feeds.length > 0) parts.push("feeds: " + c.feeds.map((id) => feedTitles.get(id) ?? "#" + id).join(", "))
   return parts.join(" · ")
}

// The branch's path, names joined by "/" from the top level down.
function pathOf(c: CategoryView, byId: Map<number, CategoryView>): string {
   const names = [c.name]
   for (let p = byId.get(c.parent); p && names.length < 64; p = byId.get(p.parent)) names.unshift(p.name)
   return names.join("/")
}

function categoriesTable(cats: CategoryView[], feeds: FeedListView[]): HTMLTableElement {
   const feedTitles = new Map(feeds.map((f) => [f.id, f.title]))
   const byId = new Map(cats.map((c) => [c.id, c]))
   const body: HTMLElement[] = []
   for (const c of cats) {
      const depth = depthOf(c, byId)
      const sibs = cats.filter((x) => x.parent === c.parent)
      const at = sibs.indexOf(c)
      const move = (label: string, glyph: string, to: number) =>
         h(
            "button",
            {
               class: "btn icon",
               title: label,
               "aria-label": label,
               disabled: to < 0 || to >= sibs.length,
               onclick: () => void moveTo(c, to),
            },
            glyph,
         )
      const name = h("td", { class: "branch" }, c.name)
      const line = sourcesLine(c, feedTitles)
      if (line) name.append(h("div", { class: "sources muted" }, line))
      name.style.paddingLeft = `${0.6 + depth * 1.4}em`
      const tr = h(
         "tr",
         {},
         name,
         h("td", {}, String(c.total)),
         h("td", { class: "muted" }, c.description),
         h(
            "td",
            { class: "actions" },
            move("Move up", "↑", at - 1),
            move("Move down", "↓", at + 1),
            iconBtn("edit", "Edit", () => openCategoryEditor(c)),
            iconBtn("delete", "Delete", () => void deleteBranch(c)),
         ),
      )
      tr.dataset.depth = String(depth)
      body.push(tr)
   }
   return dataTable(["branch", "articles", "description", ""], body)
}

// moveTo puts a branch at place `to` among its siblings in one PUT: pos is a
// place, and the server renumbers the siblings around the moved branch
// (D136), so a move is one write, never a pair that could half land.
async function moveTo(c: CategoryView, to: number): Promise<void> {
   try {
      await mapi("PUT", "/api/categories/" + c.id, { pos: to })
   } catch (e) {
      notice.show(errText(e))
   }
   // Whether or not the write landed, show what the server now holds.
   try {
      await mutated()
   } catch (e) {
      notice.show(errText(e))
   }
   redraw?.()
}

async function deleteBranch(c: CategoryView, from?: HTMLDialogElement): Promise<boolean> {
   const ok = await confirmDelete(
      `Delete "${c.name}" and its sub-branches? ${c.total} articles leave this lane.`,
      "/api/categories/" + c.id,
      "Deleted branch " + c.name,
      from,
   )
   if (ok) redraw?.()
   return ok
}

// showCategoriesDialog reads the snapshot (a failure is noticed and nothing
// opens), then opens the dialog: the title, the Add branch toolbar, the tree
// and the sorting status.
export async function showCategoriesDialog(): Promise<void> {
   try {
      await loadOverview()
   } catch (e) {
      notice.show(errText(e))
      return
   }
   const tableBox = h("div", { class: "categories-table" })
   const statusBox = h("div", {})
   function draw(): void {
      const snap = overview()
      tableBox.replaceChildren(categoriesTable(snap?.categories ?? [], snap?.feeds ?? []))
      if (snap?.sorting) statusBox.replaceChildren(sortingStatus(snap.sorting))
   }
   const dlg = openDialog(
      "categories srr-mdlg-lg",
      h("h3", {}, "Categories"),
      h(
         "div",
         { class: "toolbar" },
         h("button", { class: "btn primary", onclick: () => openCategoryEditor(null) }, "Add branch"),
      ),
      tableBox,
      statusBox,
      h("div", { class: "row" }, h("button", { class: "btn", onclick: () => closeDialog(dlg) }, "Close")),
   )
   draw()
   redraw = draw
   dlg.addEventListener("close", () => {
      if (redraw === draw) redraw = null
   })
}

// The pre-check: a message for what the server would refuse, "" when fine.
function checkName(name: string): string {
   if (!name) return "name required"
   if (new TextEncoder().encode(name).length > NAME_MAX_BYTES) return `name is over ${NAME_MAX_BYTES} bytes`
   if (name.includes("/")) return 'name cannot contain "/"'
   // eslint-disable-next-line no-control-regex
   if (/[\u0000-\u001f\u007f]/.test(name)) return "name cannot contain control characters"
   return ""
}

// openCategoryEditor opens the editor: on a branch (name and description), or,
// with null, the New branch form with a parent select (top level, then every
// branch, indented). A save redraws the open Categories dialog.
function openCategoryEditor(c: CategoryView | null): void {
   const cats = overview()?.categories ?? []
   const byId = new Map(cats.map((x) => [x.id, x]))
   const nameIn = h("input", { id: "c_name", name: "name", value: c?.name ?? "", maxlength: "200" })
   // Up to DESCRIPTION_MAX characters of instructions to the sorter: a few
   // lines of text, not a one-line field.
   const descIn = h("textarea", { id: "c_desc", name: "description", rows: "4" })
   descIn.value = c?.description ?? ""
   const parentSel = h("select", { id: "c_parent", name: "parent" })
   parentSel.append(h("option", { value: "-1" }, "(top level)"))
   for (const x of cats) parentSel.append(h("option", { value: String(x.id) }, "  ".repeat(depthOf(x, byId)) + x.name))
   const err = h("div", { class: "formerr" })

   // The sources (D137): this branch's tags and feeds, picked from every
   // tag and feed the store has. What another branch holds is disabled and
   // titled with its path; what this one holds is never disabled. The untagged
   // bucket is no source. Held names the store no longer lists stay offered, so
   // they can be let go.
   const snap = overview()
   const tagSet = new Set(c?.tags ?? [])
   const feedSet = new Set(c?.feeds ?? [])
   const tagHolder = new Map<string, string>()
   const feedHolder = new Map<number, string>()
   for (const x of cats) {
      if (x.id === c?.id) continue
      for (const t of x.tags) tagHolder.set(t, pathOf(x, byId))
      for (const f of x.feeds) feedHolder.set(f, pathOf(x, byId))
   }
   const tagNames = (snap?.tags ?? []).map((t) => t.tag).filter((t) => t !== "")
   for (const t of tagSet) if (!tagNames.includes(t)) tagNames.push(t)
   const tagChips = h("div", { class: "tag-chips sources-tags", role: "group", "aria-label": "Tag sources" })
   // Built once: a click toggles its own chip in place, so the others (and the
   // keyboard focus on the clicked one) stay untouched.
   tagChips.replaceChildren(
      ...tagNames.map((t) => {
         const by = tagSet.has(t) ? undefined : tagHolder.get(t)
         const chip = h(
            "button",
            {
               type: "button",
               class: `chip choice${tagSet.has(t) ? " active" : ""}`,
               "aria-pressed": String(tagSet.has(t)),
               disabled: by !== undefined,
               title: by !== undefined ? "source of " + by : null,
               onclick: () => {
                  if (tagSet.has(t)) tagSet.delete(t)
                  else tagSet.add(t)
                  chip.classList.toggle("active", tagSet.has(t))
                  chip.setAttribute("aria-pressed", String(tagSet.has(t)))
               },
            },
            t,
         )
         return chip
      }),
   )
   const feedList = h("div", { class: "sources-feeds" })
   for (const f of snap?.feeds ?? []) {
      const by = feedSet.has(f.id) ? undefined : feedHolder.get(f.id)
      const box = h("input", {
         type: "checkbox",
         checked: feedSet.has(f.id),
         disabled: by !== undefined,
         title: by !== undefined ? "source of " + by : null,
         onchange: () => {
            if (box.checked) feedSet.add(f.id)
            else feedSet.delete(f.id)
         },
      })
      feedList.append(h("label", { class: "check", title: box.title || null }, box, f.title))
   }

   const save = h(
      "button",
      {
         class: "btn primary",
         onclick: async () => {
            err.textContent = ""
            const name = nameIn.value.trim()
            const description = descIn.value.trim()
            // Code points, as the server counts the trimmed description
            // (a rune count), not UTF-16 units: an emoji is one character.
            const bad =
               checkName(name) ||
               ([...description].length > DESCRIPTION_MAX ? `description is over ${DESCRIPTION_MAX} characters` : "")
            if (bad) {
               err.textContent = bad
               return
            }
            const ok = await saveDialog(
               dlg,
               err,
               () =>
                  c
                     ? mapi("PUT", "/api/categories/" + c.id, {
                          name,
                          description,
                          tags: [...tagSet],
                          feeds: [...feedSet],
                       })
                     : mapi("POST", "/api/categories", {
                          parent: Number(parentSel.value),
                          name,
                          description,
                          tags: [...tagSet],
                          feeds: [...feedSet],
                       }),
               (c ? "Updated branch " : "Added branch ") + name,
            )
            if (ok) redraw?.()
         },
      },
      "Save",
   )

   const dlg = openDialog(
      "category-editor",
      h("h3", {}, c ? "Edit branch" : "New branch"),
      ...(c ? [] : [h("label", { for: "c_parent" }, "Parent"), parentSel]),
      h("label", { for: "c_name" }, "Name"),
      nameIn,
      h("label", { for: "c_desc" }, "Description (tells the sorter what belongs here)"),
      descIn,
      h("h4", { class: "section-head" }, "Sources"),
      h("p", { class: "hint" }, "Tags and feeds whose articles are sorted only within this branch."),
      tagChips,
      feedList,
      err,
   )
   dlg.append(dialogRow(dlg, save, c ? () => deleteBranch(c, dlg) : null))
}

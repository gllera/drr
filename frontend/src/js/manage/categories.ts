// manage/categories.ts — the Categories view: Settings › Categories
// (settings/categories.ts, D206). Its top is one list (D139):
// the sorter's status line, the relevance profile box, then the Whole tree row
// (the tree's own sources, D138), the branches depth first and indented, and
// a read-only No category row with its count. Siblings come in
// the overview's order, which the server makes alphabetical; the view never
// orders them and never sends `pos`. Each row but No category has two
// buttons: Sources (n), n the tags plus feeds the row claims, and ＋, a new
// branch under it (top level on Whole tree). A branch's name opens Edit (name,
// description, Delete); ＋ opens the same form without Delete and with no
// parent field, since the row decides where the branch goes. With no source
// claimed anywhere, a line under the Whole tree row reads "no sources: nothing
// is sorted" (the root row shows no count: no article number belongs to the
// tree as a whole, D139).
//
// Sub-views. Edit, Add and the Sources picker are drawn in place of the top,
// each at its own sub-view, which the row control that opens it carries as
// data-sub: `<id>` a branch's Edit, `new:<parentId>` and `new:tree` an Add
// under a branch or at the top level, `sources:<id>` and `sources:tree` the
// Sources picker. Their Save, Cancel and confirmed Delete leave through the
// nav's closer, made when the sub-view is drawn: the kit calls it after a
// request's round trip, and it moves nothing once the operator has moved on.
// Back on the top, the focus goes to the control that opened the sub-view
// left (after a delete, to the parent's name, else a sibling's, else Whole
// tree's ＋, never to the page), and a redraw from a re-read snapshot keeps
// it on the same control in the new rows. A row's button never opens a
// sub-view over stale rows: a dropped snapshot is read again, and the rows
// redrawn, first. An address naming a branch the store lacks shows the top,
// and a notice says so. A branch's delete still asks in a confirm dialog over
// the page.
//
// One Sources picker serves the tree and every branch (D137, D138's pickers
// folded into one): a sentence on what the sources mean, the chosen tags and
// feeds as chips removable with ✕, and one search box whose suggestions are
// the store's tags (with their feed counts) and feeds (with their tag),
// matched by the search fold (case and accents ignored), stepped with the arrow
// keys and added with Enter or a click. A source another holder has is listed
// greyed with `in <path>` (or `in the whole tree`) and can be picked neither
// way; when every match is held, the live note under the list says so. The
// picks live in the picker until Save, which sends both full lists (and, for a
// branch, its closed checkbox, D141) (`PUT
// /api/categories/{id}` for a branch, `PUT /api/category-sources` for the
// tree); Cancel discards them. Save first re-reads the snapshot and sends
// nothing when the row's sources changed since the picker opened; the picks
// stay, and Reload draws the picker again (D231).
//
// After recipes.ts's shape: read from the lazily loaded overview snapshot,
// every write through mapi and the kit's saveDialog / confirmDelete (each
// ending in overview.mutated()), the top redrawn from every snapshot adopted
// while the view is mounted, no model atom written here. The server validates
// a name (1–64 bytes trimmed, no "/" or control characters, unique among
// siblings ignoring case) and a description (≤ 600 code points, trimmed); the
// editor pre-checks the cheap ones for a better message, and shows the
// server's own error as is for the rest.

import { fold } from "../search"
import type { SectionCtx, SectionView } from "../settings/types"
import { TIER_NAMES, tierDots } from "../tier"
import { errText, mapi } from "./api"
import {
   confirmDelete,
   dialogRow,
   h,
   icon,
   loadOverviewOrNotice,
   notice,
   relTime,
   saveDialog,
   settle,
   type Closer,
   unchangedSince,
} from "./kit"
import { loadOverview, overview, watch } from "./overview"
import type { CategoryView, OverviewView, SortingView } from "./types"

const PROFILE_MAX = 2000
const PROFILE_HINT =
   "What you follow, and your situation, so the model can tell what affects you. Saving a new profile re-scores the last 7 days; clearing it keeps the scores."
const TIER_OPTIONS: ReadonlyArray<readonly [string, string]> = [
   ["none", "None"],
   ["skip", "Skip"],
   ["maybe", "Maybe"],
   ["read", "Read"],
   ["must", "Must"],
]
const NAME_MAX_BYTES = 64
const DESCRIPTION_MAX = 600
// The suggestion list's length; past it a note counts the rest (D139).
const SUGGEST_MAX = 12

const DESC_HINT = "Claude reads this description to decide which articles belong in this branch."
const BRANCH_EXPLAIN =
   "Articles of these tags and feeds are sorted only inside this branch. Anything no source claims is never sorted."
const TREE_EXPLAIN =
   "Articles of these tags and feeds are sorted anywhere in the tree. Anything no source claims is never sorted."
const TIER_HINT = "Fixes the tier of every article filed here, instead of the model's score."
const CLOSED_LABEL = "Only articles from these sources"
const CLOSED_HINT = "Claude won't file other articles in this branch, even when they fit its description."
const NOTHING_SORTED = "no sources: nothing is sorted"

// The moves the view makes, its section's: to a sub-view (null: the top), and
// the Closer a form drawn in place leaves by, bound to the sub-view on screen
// when it is made.
type CategoriesNav = Pick<SectionCtx, "go" | "closer">

// A row control's press: open `sub` on the row's branch (null: the tree).
type Open = (c: CategoryView | null, sub: string) => void

// sortingSummary is the one-line sorter health: "off" without a sorter; "off ·
// no sources" with one but nothing claimed anywhere (noSources, D138);
// "ok · last sorted <time ago>" when healthy; else the config error or the
// last error, with the unsortable count. The store rollup shows it too. With
// noSources a config error or a failing round shows as "<error> · no sources".
export function sortingSummary(s: SortingView, noSources = false): string {
   if (!s.enabled) return "off"
   const error = s.config_error || (s.failures > 0 ? s.last_error || "failing" : "")
   // D138: a sorter with nothing claimed sorts nothing.
   // A config error stays visible: it is why nothing would be sorted either way.
   // So does a failing round: with no sources it can only be a failing release,
   // and the status must not say "off" while one repeats.
   if (noSources) return error ? error + " · no sources" : "off · no sources"
   const unsortable = s.unsortable > 0 ? ` · ${s.unsortable} unsortable` : ""
   if (error) return error + unsortable
   return (s.last_ok ? `ok · last sorted ${relTime(s.last_ok)}` : "ok · not sorted yet") + unsortable
}

// noSourcesAnywhere: the tree and every branch claim nothing (D138).
export function noSourcesAnywhere(snap: OverviewView | null | undefined): boolean {
   const t = snap?.tree_sources
   if (t && (t.tags.length > 0 || t.feeds.length > 0)) return false
   return !(snap?.categories ?? []).some((c) => c.tags.length > 0 || c.feeds.length > 0)
}

// The tail of the status line (D189): "no profile" without one, else
// the last 7 days by tier, most relevant first, as percentages of the scored
// articles, then the unscored count. Nothing when nothing is there to say.
// breakdown is [unscored, skip, maybe, read, must].
export function relevanceSummary(r: OverviewView["relevance"] | undefined): string {
   if (!r) return ""
   if (r.profile === "") return "no profile"
   const [unscored, ...tiers] = r.breakdown
   const scored = tiers.reduce((a, b) => a + b, 0)
   const parts: string[] = []
   if (scored > 0) {
      for (let t = tiers.length - 1; t >= 0; t--) {
         parts.push(`${TIER_NAMES[t]} ${Math.round((tiers[t] * 100) / scored)} %`)
      }
   }
   if (unscored > 0) parts.push(`${unscored} unscored`)
   return parts.join(" · ")
}

// The status line at the top, "Sorting: <summary>" with the relevance tail,
// and with a sorter its model and usage as one muted line.
function sortingStatus(s: SortingView, noSources: boolean, r?: OverviewView["relevance"]): HTMLElement {
   const tail = relevanceSummary(r)
   const box = h(
      "div",
      { class: "sorting-status" },
      h("p", { class: "status-line" }, "Sorting: " + sortingSummary(s, noSources) + (tail ? " · " + tail : "")),
   )
   if (s.enabled) {
      box.append(
         h(
            "p",
            { class: "hint" },
            `model ${s.model || "—"} · last sorted ${relTime(s.last_ok)} · last failure ${relTime(s.last_failure)} · ` +
               `${s.calls} calls · ${s.input_tokens} input tokens · ${s.output_tokens} output tokens`,
         ),
      )
   }
   return box
}

// The branch's place: its depth and its path (names joined by "/" from the
// top level down), from one walk of its parent chain (a missing parent ends
// it, as does the 64-step guard against a corrupt snapshot).
function placeOf(c: CategoryView, byId: Map<number, CategoryView>): Place {
   const names = [c.name]
   for (let p = byId.get(c.parent); p && names.length < 64; p = byId.get(p.parent)) names.push(p.name)
   return { depth: names.length - 1, path: names.reverse().join("/") }
}

// Every branch's depth and path by id, walked once per snapshot and memoized
// on it (a re-read is a new object), as data.ts memoizes the reader's tree:
// the list, the editor's "Under …" and the Sources picker's holders all read
// it. Empty without a snapshot.
type Place = { depth: number; path: string }
const placeMemo = new WeakMap<OverviewView, ReadonlyMap<number, Place>>()
function places(snap: OverviewView | null): ReadonlyMap<number, Place> {
   if (snap === null) return new Map()
   const hit = placeMemo.get(snap)
   if (hit !== undefined) return hit
   const byId = new Map(snap.categories.map((c) => [c.id, c]))
   const out = new Map<number, Place>()
   for (const c of snap.categories) out.set(c.id, placeOf(c, byId))
   placeMemo.set(snap, out)
   return out
}

// The Sources button's label: the count of what the row claims, plain when none.
// A closed branch (D141) adds " · closed": the sprite has no lock.
function sourcesLabel(tags: string[], feeds: number[], closed = false): string {
   const n = tags.length + feeds.length
   return (n > 0 ? `Sources (${n})` : "Sources") + (closed ? " · closed" : "")
}

// A row's Sources and ＋ buttons. Each carries the sub-view it opens as
// data-sub, by which the return to the top finds it again; `what` names the
// row, `claims` is what it holds, and `holder` is the branch whose Sources it
// opens and under which ＋ adds (null: the tree's, and the top level).
function rowActions(
   what: string,
   claims: { tags: string[]; feeds: number[] },
   holder: CategoryView | null,
   open: Open,
): HTMLElement {
   const id = holder === null ? "tree" : String(holder.id)
   const addLabel = holder === null ? "Add a top-level branch" : "Add a branch under " + what
   return h(
      "td",
      { class: "actions" },
      h(
         "button",
         {
            type: "button",
            class: "btn sources-btn",
            "data-sub": "sources:" + id,
            title: "Sources of " + what,
            onclick: () => open(holder, "sources:" + id),
         },
         sourcesLabel(claims.tags, claims.feeds, holder?.closed === true),
      ),
      h(
         "button",
         {
            type: "button",
            class: "btn add-btn",
            "data-sub": "new:" + id,
            title: addLabel,
            "aria-label": addLabel,
            onclick: () => open(holder, "new:" + id),
         },
         "＋",
      ),
   )
}

// The sub-view whose control takes the focus once `c` is deleted: its
// parent's name, else the name of the sibling that takes its place, else of
// the one before it, else Whole tree's ＋ (the tree is empty).
function focusAfterDelete(c: CategoryView): string {
   if (c.parent !== -1) return String(c.parent)
   const tops = (overview()?.categories ?? []).filter((x) => x.parent === -1)
   const at = tops.findIndex((x) => x.id === c.id)
   const next = at < 0 ? undefined : (tops[at + 1] ?? tops[at - 1])
   return next !== undefined ? String(next.id) : "new:tree"
}

function categoryList(snap: OverviewView, open: Open): HTMLTableElement {
   const cats = snap.categories
   const at = places(snap)
   const tree = snap.tree_sources ?? { tags: [], feeds: [] }
   // The name cell's level: manage.css steps it in by --depth (the Whole tree
   // and No category rows 0, a top-level branch 1).
   const indent = (td: HTMLElement, level: number) => {
      td.style.setProperty("--depth", String(level))
      return td
   }
   const body: HTMLElement[] = [
      h(
         "tr",
         { class: "root", "data-row": "root" },
         indent(h("td", { class: "name" }, "Whole tree"), 0),
         h("td", { class: "total" }),
         rowActions("the whole tree", tree, null, open),
      ),
   ]
   // Nothing claimed anywhere: a full-width line of its own under the Whole
   // tree row, which a phone's width cannot squeeze into a column.
   if (noSourcesAnywhere(snap)) {
      body.push(
         h("tr", { class: "note-row" }, h("td", { colspan: "3" }, h("span", { class: "empty-note" }, NOTHING_SORTED))),
      )
   }
   for (const c of cats) {
      const { depth, path } = at.get(c.id)!
      const id = String(c.id)
      const name = h(
         "button",
         {
            type: "button",
            class: "branch-name",
            "data-sub": id,
            title: "Edit " + path,
            "aria-label": "Edit " + path,
            onclick: () => open(c, id),
         },
         c.name,
         icon("edit"),
      )
      body.push(
         h(
            "tr",
            { class: "branch", "data-row": "branch", "data-id": id, "data-depth": String(depth) },
            indent(h("td", { class: "name" }, name, ...tierMark(c)), depth + 1),
            h("td", { class: "total" }, c.total.toLocaleString()),
            rowActions(path, c, c, open),
         ),
      )
   }
   body.push(
      h(
         "tr",
         { class: "none", "data-row": "none" },
         indent(h("td", { class: "name" }, "No category"), 0),
         h("td", { class: "total" }, snap.uncategorized.total.toLocaleString()),
         h("td", { class: "actions" }),
      ),
   )
   return h("table", { class: "cat-tree", "aria-label": "Category tree" }, h("tbody", {}, ...body))
}

// The dots of a branch's fixed tier, after its name (D189); none for
// a branch without one. Skip is tier 0: three hollow dots, not no dots.
function tierMark(c: CategoryView): HTMLElement[] {
   const t = c.tier === null || c.tier === undefined ? -1 : TIER_NAMES.indexOf(c.tier as (typeof TIER_NAMES)[number])
   return t === -1 ? [] : [tierDots(t)]
}

// The profile box (D189): what the operator follows, saved whole.
// Built once per view, so a redraw never eats what is being typed; counts
// code points as the server does and shows the server's refusal as the forms do.
function profileBox(initial: string): HTMLElement {
   const ta = h("textarea", {
      id: "srr-cat-profile",
      name: "profile",
      rows: "4",
      "aria-describedby": "srr-cat-profile-hint",
   })
   ta.value = initial
   const err = h("div", { class: "formerr" })
   const save = h(
      "button",
      {
         class: "btn",
         onclick: async () => {
            err.textContent = ""
            const profile = ta.value.trim()
            if (Array.from(profile).length > PROFILE_MAX) {
               err.textContent = `profile is over ${PROFILE_MAX} characters`
               return
            }
            try {
               await mapi("PUT", "/api/relevance-profile", { profile })
            } catch (e) {
               err.textContent = errText(e)
               return
            }
            ta.value = profile
            await settle("Updated the relevance profile")
         },
      },
      "Save",
   )
   return h(
      "div",
      { class: "profile-box" },
      h("label", { for: "srr-cat-profile" }, "Profile"),
      ta,
      h("p", { class: "hint", id: "srr-cat-profile-hint" }, PROFILE_HINT),
      err,
      h("div", { class: "row" }, save),
   )
}

// A sub-view's address, read: what it opens, and on which branch (null: the
// tree, for `new:tree` and `sources:tree`); undefined when it is none of them.
type Target = { kind: "edit"; id: number } | { kind: "new" | "sources"; id: number | null }
function readSub(sub: string): Target | undefined {
   const m = /^(?:(new|sources):)?(tree|\d+)$/.exec(sub)
   if (m === null) return undefined
   const id = m[2] === "tree" ? null : Number(m[2])
   if (id !== null && !Number.isSafeInteger(id)) return undefined
   if (m[1] === "new" || m[1] === "sources") return { kind: m[1], id }
   return id === null ? undefined : { kind: "edit", id }
}

// A form drawn in place of the top: its element, and what takes the focus.
interface Form {
   el: HTMLElement
   focus(): void
}

// categoriesView draws the Categories view into `host` (the Settings
// section's) and moves through `nav`: show(sub) draws
// the top or a sub-view (header comment), reading the snapshot first when it
// is not there (a failure is noticed and nothing is drawn). From mount to
// dispose the view hears the overview: a dropped snapshot is read again (a
// save's own re-read shares that read; a failure there is the save's
// notice), and every adopted one redraws the top, kept even while a form is
// in its place. A failed read keeps the rows shown, not an empty tree
// claiming nothing is sorted.
export function categoriesView(host: HTMLElement, nav: CategoriesNav): SectionView {
   const statusBox = h("div", {})
   const listBox = h("div", {})
   const top = h("div", {}, statusBox, listBox)
   // The profile box, made at the first draw from that snapshot's profile.
   let profile: HTMLElement | null = null
   // The sub-view on screen (null: the top), and the count of shows: a show
   // that waits for the snapshot draws only while it is the last one.
   let at: string | null = null
   let shows = 0
   // A landed delete's choice of the control the return to the top focuses,
   // in place of the one that opened the sub-view left.
   let focusNext: string | null = null
   let live = true

   // The top's control that opens `sub`, if the rows have one.
   const control = (sub: string): HTMLElement | undefined =>
      [...listBox.querySelectorAll<HTMLElement>("[data-sub]")].find((b) => b.dataset.sub === sub)

   // The status line and the rows from `snap`, the focus kept on the same
   // control in the new rows when it was in the old ones.
   function draw(snap: OverviewView): void {
      const was = document.activeElement
      const keep = was instanceof HTMLElement && listBox.contains(was) ? was.dataset.sub : undefined
      if (profile === null) {
         profile = profileBox(snap.relevance?.profile ?? "")
         statusBox.after(profile)
      }
      statusBox.replaceChildren(
         snap.sorting ? sortingStatus(snap.sorting, noSourcesAnywhere(snap), snap.relevance) : "",
      )
      listBox.replaceChildren(categoryList(snap, (c, sub) => void fromRow(c, sub)))
      if (keep !== undefined) control(keep)?.focus()
   }

   // The top in the host, drawn from `snap` (null: the rows it had), and the
   // focus on the control that opened `left`, the sub-view just left.
   function showTop(snap: OverviewView | null, left: string | null): void {
      if (top.parentNode !== host) host.replaceChildren(top)
      if (snap !== null) draw(snap)
      const sub = focusNext ?? left
      focusNext = null
      if (sub !== null) control(sub)?.focus()
   }

   function render(snap: OverviewView, sub: string | null, left: string | null): void {
      if (sub === null) return showTop(snap, left)
      // A delete's choice of focus is for the return to the top it leaves by.
      focusNext = null
      const t = readSub(sub)
      if (t === undefined) return showTop(snap, null)
      const c = t.id === null ? null : snap.categories.find((x) => x.id === t.id)
      if (c === undefined) {
         showTop(snap, null)
         notice.show(`No branch with id ${t.id}`)
         return
      }
      const leave = nav.closer()
      let form: Form
      if (t.kind === "sources") form = sourcesForm(snap, c, leave, () => view.show(sub))
      else if (t.kind === "new") form = branchForm(snap, c === null ? -1 : c.id, null, leave, null)
      else if (c !== null)
         form = branchForm(
            snap,
            c.parent,
            c,
            leave,
            () => deleteBranch(c, leave),
            () => view.show(sub),
         )
      else return showTop(snap, null)
      host.replaceChildren(form.el)
      form.focus()
   }

   // A row control's press runs on the row's branch as the current snapshot
   // has it. The view hears the overview, so it has redrawn from every
   // snapshot adopted; when the snapshot is dropped (a write whose re-read
   // failed, or a Fetch all that invalidated it) and its own read has not
   // landed, it is read again here first, so no sub-view opens over stale
   // rows. A failed read is noticed and opens nothing; so does a branch the
   // snapshot no longer has, and a view left meanwhile.
   async function fromRow(c: CategoryView | null, sub: string): Promise<void> {
      if (overview() === null) {
         if ((await loadOverviewOrNotice()) === null) return
         if (!live || at !== null) return
      }
      const now = overview()
      if (c !== null && now !== null && !now.categories.some((x) => x.id === c.id)) {
         notice.show(`Branch "${c.name}" is no longer in the tree`)
         return
      }
      nav.go(sub)
   }

   // The confirm, then the DELETE; the landed delete leaves through `leave`,
   // whose return to the top focuses the control focusAfterDelete names
   // (decided now, while the snapshot still has the branch's siblings).
   async function deleteBranch(c: CategoryView, leave: () => void): Promise<boolean> {
      focusNext = focusAfterDelete(c)
      let landed = false
      try {
         landed = await confirmDelete(
            `Delete "${c.name}" and its sub-branches? ${c.total.toLocaleString()} articles leave this lane.`,
            "/api/categories/" + c.id,
            "branch " + c.name,
            leave,
         )
         return landed
      } finally {
         if (!landed) focusNext = null
      }
   }

   const unwatch = watch((ev) => {
      if (ev === "invalidated") {
         loadOverview().catch(() => {})
         return
      }
      const snap = overview()
      if (snap !== null) draw(snap)
   })

   const view: SectionView = {
      show: (sub) => {
         if (!live) return
         const left = at
         at = sub
         const ticket = ++shows
         const snap = overview()
         if (snap !== null) return render(snap, sub, left)
         // No snapshot: a top drawn before shows the rows it had while the
         // watch reads it again; anything else waits for a read.
         if (sub === null && profile !== null) return showTop(null, left)
         void loadOverviewOrNotice().then((read) => {
            if (read !== null && live && ticket === shows) render(read, sub, left)
         })
      },
      dispose: () => {
         live = false
         unwatch()
      },
   }
   return view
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

// What branchForm's Edit may send of `c`, as a snapshot holds it: the stale
// check's comparison (D231). The tier is in it because the
// form sends one changed against the tier it opened on.
function editedFields(c: CategoryView): { name: string; description: string; tier: string | null } {
   return { name: c.name, description: c.description, tier: c.tier ?? null }
}

// branchForm is Edit on a branch (name, description, tier, Delete) or, with
// c null, Add under `parent` (-1 the top level): the same form without
// Delete, saying where the branch goes. Edit saves the texts (and a changed
// tier) only; the sources are the Sources picker's. Since the texts go whole,
// Edit's Save first re-reads the snapshot and sends nothing when the branch's
// name, description or tier changed since the form opened, or the branch is
// gone (D231): the typed texts stay, and `reload` draws the
// form again from the store. Save, Cancel and a confirmed Delete leave by
// `leave`.
function branchForm(
   snap: OverviewView,
   parent: number,
   c: CategoryView | null,
   leave: Closer,
   onDelete: (() => Promise<boolean>) | null,
   reload?: () => void,
): Form {
   const under = places(snap).get(parent)
   const nameIn = h("input", { id: "srr-cat-name", name: "name", value: c?.name ?? "", maxlength: "200" })
   // Up to DESCRIPTION_MAX characters of instructions to the sorter: a few
   // lines of text, not a one-line field.
   const descIn = h("textarea", {
      id: "srr-cat-desc",
      name: "description",
      rows: "4",
      "aria-describedby": "srr-cat-desc-hint",
   })
   descIn.value = c?.description ?? ""
   // The branch's fixed relevance tier (D189); sent only when changed. Skip
   // is a tier like the others: "none" alone means no fixed tier.
   const tierSel = h(
      "select",
      { id: "srr-cat-tier", name: "tier" },
      ...TIER_OPTIONS.map(([v, label]) => h("option", { value: v }, label)),
   )
   const tierWas = c?.tier ?? "none"
   tierSel.value = tierWas
   const err = h("div", { class: "formerr" })
   const where = under !== undefined ? "Under " + under.path : "At the top level"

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
            const tier = tierSel.value !== tierWas ? { tier: tierSel.value } : {}
            if (c !== null) {
               const fresh = await unchangedSince(
                  err,
                  "branch " + name,
                  editedFields(c),
                  (now) => {
                     const x = now.categories.find((b) => b.id === c.id)
                     return x === undefined ? undefined : editedFields(x)
                  },
                  {
                     changed: "This branch changed since you opened it.",
                     gone: "This branch was deleted since you opened it.",
                  },
                  reload,
               )
               if (!fresh) return
            }
            await saveDialog(
               leave,
               err,
               () =>
                  c !== null
                     ? mapi("PUT", "/api/categories/" + c.id, { name, description, ...tier })
                     : mapi("POST", "/api/categories", { parent, name, description, tags: [], feeds: [], ...tier }),
               (c !== null ? "Updated branch " : "Added branch ") + name,
               "branch " + name,
            )
         },
      },
      "Save",
   )

   const el = h(
      "div",
      { class: "category-editor" },
      h("h3", {}, c !== null ? "Edit branch" : "New branch"),
      ...(c !== null ? [] : [h("p", { class: "hint where" }, where)]),
      h("label", { for: "srr-cat-name" }, "Name"),
      nameIn,
      h("label", { for: "srr-cat-desc" }, "Description"),
      descIn,
      h("p", { class: "hint desc-hint", id: "srr-cat-desc-hint" }, DESC_HINT),
      h("label", { for: "srr-cat-tier" }, "Relevance tier"),
      tierSel,
      h("p", { class: "hint tier-hint" }, TIER_HINT),
      err,
      dialogRow(leave, save, onDelete),
   )
   return { el, focus: () => nameIn.focus() }
}

// The note under the suggestions: nothing when closed; that nothing matches;
// that every match is held, and where when there is one; or how many matches
// the cap leaves out.
function suggestNote(open: boolean, found: Offer[]): string {
   if (!open) return ""
   if (found.length === 0) return "No tag or feed matches."
   if (found.every((o) => o.by !== undefined)) {
      return found.length === 1
         ? `${found[0].label} is a source of ${found[0].by}`
         : "Every match is a source elsewhere"
   }
   return found.length > SUGGEST_MAX ? `${found.length - SUGGEST_MAX} more: keep typing` : ""
}

// One source the store offers: a named tag or a feed, with what the
// suggestion says of it and, when another holder has it, that holder.
type Offer = { key: string; label: string; folded: string; meta: string; by: string | undefined } & (
   { kind: "tag"; tag: string } | { kind: "feed"; feed: number }
)

interface SourcesPicker {
   el: HTMLElement
   input: HTMLInputElement
}

let pickerSeq = 0

// sourcesPicker builds the chips and the search box of the Sources picker over
// `tags` and `feeds`, which it edits in place: they are the selection. The
// offers are every named tag (the untagged bucket is no source) and every
// feed, minus what is chosen; `holder` names the holder of what another one
// has ("t:<tag>" / "f:<id>" → its path, or "the whole tree"), and such an
// offer is listed greyed and never picked. A chosen source the store no
// longer lists is still a chip, so it can be let go.
function sourcesPicker(
   snap: OverviewView | null,
   tags: string[],
   feeds: number[],
   holder: Map<string, string>,
): SourcesPicker {
   const feedTitle = new Map((snap?.feeds ?? []).map((f) => [f.id, f.title]))
   const plural = (n: number, one: string) => `${n} ${one}${n === 1 ? "" : "s"}`
   const offers: Offer[] = [
      ...(snap?.tags ?? [])
         .filter((t) => t.tag !== "")
         .map((t): Offer => {
            const key = "t:" + t.tag
            const meta = "tag · " + plural(t.feeds, "feed")
            return { kind: "tag", tag: t.tag, key, label: t.tag, folded: fold(t.tag), meta, by: holder.get(key) }
         }),
      ...(snap?.feeds ?? []).map((f): Offer => {
         const key = "f:" + f.id
         const meta = f.tag ? "feed · " + f.tag : "feed"
         return { kind: "feed", feed: f.id, key, label: f.title, folded: fold(f.title), meta, by: holder.get(key) }
      }),
   ]
   const listId = `srr-source-suggest-${++pickerSeq}`
   const chipBox = h("div", { class: "source-chips", role: "list", "aria-label": "Chosen sources" })
   const none = h("p", { class: "muted none-chosen" }, "No tags or feeds yet.")
   const input = h("input", {
      type: "search",
      class: "source-search",
      placeholder: "Add a tag or feed…",
      "aria-label": "Add a tag or feed",
      role: "combobox",
      "aria-autocomplete": "list",
      "aria-expanded": "false",
      "aria-controls": listId,
      autocomplete: "off",
   })
   const list = h("ul", { class: "source-suggest", id: listId, role: "listbox", "aria-label": "Suggestions" })
   // A live region, always in place (an empty one takes no room), so a screen
   // reader hears why nothing can be picked.
   const note = h("p", { class: "hint suggest-note", "aria-live": "polite" })
   let open = false
   let shown: Offer[] = []
   let at = -1

   function chip(kind: "tag" | "feed", label: string, i: number): HTMLElement {
      return h(
         "span",
         { class: `chip source ${kind}`, role: "listitem" },
         h("span", { class: "kind" }, kind),
         h("span", { class: "label" }, label),
         h(
            "button",
            {
               type: "button",
               class: "chip-x",
               title: `Remove ${kind} ${label}`,
               "aria-label": `Remove ${kind} ${label}`,
               onclick: () => removeAt(i),
            },
            "✕",
         ),
      )
   }

   function drawChips(): void {
      chipBox.replaceChildren(
         ...tags.map((t, i) => chip("tag", t, i)),
         ...feeds.map((f, i) => chip("feed", feedTitle.get(f) ?? "#" + f, tags.length + i)),
      )
      none.hidden = tags.length + feeds.length > 0
   }

   // ✕ on the i-th chip (tags first, then feeds): the focus goes to the ✕
   // now in its place, else the one before it, else the search box.
   function removeAt(i: number): void {
      if (i < tags.length) tags.splice(i, 1)
      else feeds.splice(i - tags.length, 1)
      drawChips()
      if (open) drawList()
      const xs = chipBox.querySelectorAll<HTMLButtonElement>("button.chip-x")
      ;(xs[Math.min(i, xs.length - 1)] ?? input).focus()
   }

   const pickable = (i: number) => i >= 0 && i < shown.length && shown[i].by === undefined

   function setActive(i: number): void {
      at = i
      const items = list.querySelectorAll<HTMLElement>("li[role=option]")
      items.forEach((li, j) => li.setAttribute("aria-selected", String(j === i)))
      if (i >= 0) {
         input.setAttribute("aria-activedescendant", items[i].id)
         items[i].scrollIntoView?.({ block: "nearest" })
      } else input.removeAttribute("aria-activedescendant")
   }

   // The arrows step to the next pickable offer that way, and stay put at the end.
   function step(dir: 1 | -1): void {
      for (let i = at + dir; i >= 0 && i < shown.length; i += dir) {
         if (pickable(i)) return setActive(i)
      }
   }

   function drawList(): void {
      const q = fold(input.value)
      const chosen = new Set([...tags.map((t) => "t:" + t), ...feeds.map((f) => "f:" + f)])
      const found = open ? offers.filter((o) => !chosen.has(o.key) && o.folded.includes(q)) : []
      shown = found.slice(0, SUGGEST_MAX)
      list.replaceChildren(
         ...shown.map((o, i) =>
            h(
               "li",
               {
                  id: `${listId}-${i}`,
                  role: "option",
                  class: o.by !== undefined ? "held" : "",
                  "data-kind": o.kind,
                  "aria-selected": "false",
                  "aria-disabled": o.by !== undefined ? "true" : null,
                  // Keep the focus in the search box.
                  onmousedown: (e: Event) => e.preventDefault(),
                  onclick: () => pick(i),
               },
               h("span", { class: "label" }, o.label),
               h("span", { class: "meta" }, o.meta),
               o.by !== undefined ? h("span", { class: "held-by" }, "in " + o.by) : "",
            ),
         ),
      )
      list.hidden = shown.length === 0
      input.setAttribute("aria-expanded", String(shown.length > 0))
      note.textContent = suggestNote(open, found)
      at = -1
      step(1)
      if (at < 0) setActive(-1)
   }

   function pick(i: number): void {
      if (!pickable(i)) return
      const o = shown[i]
      if (o.kind === "tag") tags.push(o.tag)
      else feeds.push(o.feed)
      input.value = ""
      open = false
      drawChips()
      drawList()
      input.focus()
   }

   input.addEventListener("input", () => {
      open = fold(input.value) !== ""
      drawList()
   })
   input.addEventListener("keydown", (e) => {
      if (e.key === "ArrowDown") {
         e.preventDefault()
         // On a closed list it opens one: everything, when nothing is typed.
         if (open) step(1)
         else {
            open = true
            drawList()
         }
      } else if (e.key === "ArrowUp") {
         e.preventDefault()
         step(-1)
      } else if (e.key === "Enter") {
         e.preventDefault()
         pick(at)
      } else if (e.key === "Escape" && open) {
         // The open list closes first; the next Escape leaves the picker.
         e.preventDefault()
         e.stopPropagation()
         open = false
         drawList()
      }
   })
   input.addEventListener("blur", () => {
      if (!open) return
      open = false
      drawList()
   })

   drawChips()
   drawList()
   return {
      el: h("div", { class: "sources-picker" }, chipBox, none, h("div", { class: "source-find" }, input, list, note)),
      input,
   }
}

// What the Sources picker of `c` (null: the tree) sends, as `snap` holds it:
// the stale check's comparison (D231). Undefined when the
// snapshot no longer has the branch.
function claimsOf(
   snap: OverviewView,
   c: CategoryView | null,
): { tags: string[]; feeds: number[]; closed?: boolean } | undefined {
   if (c === null) {
      const t = snap.tree_sources ?? { tags: [], feeds: [] }
      return { tags: t.tags, feeds: t.feeds }
   }
   const now = snap.categories.find((x) => x.id === c.id)
   return now === undefined ? undefined : { tags: now.tags, feeds: now.feeds, closed: now.closed }
}

// sourcesForm is the Sources picker of a branch, or of the whole tree with
// null (D138): what a source of another holder is, the picker over a copy of
// the row's lists, and Save sending both lists whole. Save and Cancel leave
// by `leave`. Since the lists go whole, Save first re-reads the snapshot and
// sends nothing when the row's sources (or a branch's closed flag) changed
// since the picker opened (D231): the picks stay, and
// `reload` draws the picker again from the store.
function sourcesForm(snap: OverviewView, c: CategoryView | null, leave: Closer, reload: () => void): Form {
   const cats = snap.categories
   const at = places(snap)
   // The branch's path; `c` and every `x` below come from this snapshot
   // (the view resolves the sub-view's branch there).
   const pathIn = (x: CategoryView): string => at.get(x.id)?.path ?? x.name
   const tree = snap.tree_sources ?? { tags: [], feeds: [] }
   const holder = new Map<string, string>()
   if (c !== null) {
      for (const t of tree.tags) holder.set("t:" + t, "the whole tree")
      for (const f of tree.feeds) holder.set("f:" + f, "the whole tree")
   }
   for (const x of cats) {
      if (c !== null && x.id === c.id) continue
      const path = pathIn(x)
      for (const t of x.tags) holder.set("t:" + t, path)
      for (const f of x.feeds) holder.set("f:" + f, path)
   }
   const tags = [...(c === null ? tree.tags : c.tags)]
   const feeds = [...(c === null ? tree.feeds : c.feeds)]
   const picker = sourcesPicker(snap, tags, feeds, holder)
   const what = c === null ? "the whole tree" : pathIn(c)
   const closedBox = h("input", {
      type: "checkbox",
      class: "closed-box",
      id: "srr-cat-closed",
      "aria-describedby": "srr-cat-closed-hint",
   })
   closedBox.checked = c?.closed === true
   const err = h("div", { class: "formerr" })
   const save = h(
      "button",
      {
         class: "btn primary",
         onclick: async () => {
            err.textContent = ""
            const body = { tags: [...tags], feeds: [...feeds] }
            // A branch sends its closed flag with both lists (D141).
            const put = c === null ? body : { ...body, closed: closedBox.checked }
            const fresh = await unchangedSince(
               err,
               "the sources of " + what,
               claimsOf(snap, c),
               (now) => claimsOf(now, c),
               {
                  changed: "These sources changed since you opened them.",
                  gone: "This branch was deleted since you opened its sources.",
               },
               reload,
            )
            if (!fresh) return
            await saveDialog(
               leave,
               err,
               () =>
                  c === null ? mapi("PUT", "/api/category-sources", body) : mapi("PUT", "/api/categories/" + c.id, put),
               "Updated the sources of " + what,
               "the sources of " + what,
            )
         },
      },
      "Save",
   )
   const el = h(
      "div",
      { class: "category-sources" },
      h("h3", {}, "Sources of " + what),
      h("p", { class: "hint sources-explain" }, c === null ? TREE_EXPLAIN : BRANCH_EXPLAIN),
      picker.el,
      ...(c === null
         ? []
         : [
              h("label", { class: "check closed-label", for: "srr-cat-closed" }, closedBox, CLOSED_LABEL),
              h("p", { class: "hint closed-hint", id: "srr-cat-closed-hint" }, CLOSED_HINT),
           ]),
      err,
      dialogRow(leave, save),
   )
   return { el, focus: () => picker.input.focus() }
}

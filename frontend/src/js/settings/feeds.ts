// settings/feeds.ts — the Feeds section (D206): every feed, its
// editor and Add feed, which lived on the lane sheet's Manage face and its
// dialogs.
//
// The top (sub null): the head — the count, "Fetch all…" (Store & data's
// `fetch` sub-view, where this button alone starts the one run and the log
// shows: there is no second run here) and "Add feed…" — then the "Find a
// feed…" box over the Manage face's list (feed-list.ts). The list is drawn
// from the resident state and drawn again whenever it moves (model.stateRev, the input the lane
// sheet's rows follow), which is how a saved, added or deleted feed reaches
// it: a save ends in overview.mutated(), whose refresh the state answers.
// The redraw keeps the find box's query and the focused row (by its value,
// else the row now at its place).
//
// The sub-views replace the list:
//   - `<id>`: the feed's editor (manage/feed-editor.ts's buildFeedEditor,
//     its Health and Content readouts included), feed 0 included;
//   - `new`: Add feed, the same editor empty;
//   - `tag:<tag>`: the tag's rollup, the tag card's grids
//     (manage/group-card.ts's buildGroupInfo) with a way back.
// Both editors read the overview snapshot first (its tags and recipes), as
// the dialog's doors did; a failed read is noticed and the list stays. An id
// the snapshot lacks (or one not spelled canonically, "007"), or a tag no
// feed carries, shows the list and a notice, in place: the section never
// moves itself to correct an address, so Back can never bounce off one. A
// list drawn again over one the focus was in keeps it on the same control.
//
// Leaving a sub-view. The editor leaves by ctx.closer(), made in show():
// Cancel, a landed Save and a confirmed Delete go back to the list (the kit's
// notice says what happened), as Escape, Back and the arrow do. Back on the
// list, the focus goes to the row of the feed edited, the tag's caption, or
// "Add feed…" after Add was left without a feed; an added feed's row once the
// refresh lists it, unless the operator has moved the focus meanwhile. Moving
// on, however it happens, disposes the editor, which aborts a "Fetch now" in
// flight, as closing the dialog did. Feed editors have no leave check:
// leaving one discards its form, as Escape on the dialog did. An edit's Save
// over a feed changed since the editor opened sends nothing, and the editor's
// Reload draws this sub-view again from a new read (D231).
//
// Nothing here writes a model atom.

import * as data from "../data"
import { buildFeedEditor, type FeedEditor } from "../manage/feed-editor"
import { buildGroupInfo } from "../manage/group-card"
import { h, loadOverviewOrNotice, notice } from "../manage/kit"
import { feedView } from "../manage/overview"
import type { FeedListView } from "../manage/types"
import * as model from "../model"
import * as nav from "../nav"
import { isPosInt } from "../route"
import { onChange } from "../signals"
import { feedRows, findRows } from "./feed-list"
import { openFetchAll } from "./store"
import type { SectionCtx, SectionView } from "./types"

// Where the focus goes when the list is next drawn: a feed's row, a tag's
// caption, or the Add feed… button.
type Spot = { feed: number } | { tag: string } | "add"

// The list's parts while it is on screen.
interface ListView {
   rows: HTMLElement
   count: HTMLElement
   add: HTMLButtonElement
   find: HTMLInputElement
   empty: HTMLElement
}

export function mount(host: HTMLElement, ctx: SectionCtx): SectionView {
   // Bumped by every show and by dispose: a snapshot read that answers after
   // the section moved on draws nothing.
   let seq = 0
   let list: ListView | null = null
   let editor: FeedEditor | null = null
   // The find box's text, kept across a visit to an editor.
   let query = ""
   let spot: Spot | null = null
   // An added feed's row, owed the focus once the state lists it: held while
   // the focus waits on "Add feed…".
   let owed: number | null = null

   const stop = onChange(
      () => model.stateRev(),
      () => {
         if (list !== null) fillRows(list)
      },
   )

   function leaveEditor(): void {
      editor?.dispose()
      editor = null
   }

   // The focusable rows (the feed rows and the tag captions), in order, as
   // the find box leaves them.
   function stops(v: ListView): HTMLElement[] {
      return [...v.rows.querySelectorAll<HTMLElement>("a[data-value]")].filter(
         (a) => a.closest(".srr-qhidden") === null,
      )
   }

   function rowOf(v: ListView, s: Exclude<Spot, "add">): HTMLElement | null {
      const cls = "feed" in s ? "srr-manage-row" : "srr-manage-caption"
      const value = "feed" in s ? String(s.feed) : s.tag
      return stops(v).find((a) => a.classList.contains(cls) && a.dataset.value === value) ?? null
   }

   // The rows from the resident state, the find box re-applied, the count.
   // A row that had the focus keeps it, or the row now in its place does.
   function fillRows(v: ListView): void {
      const active = document.activeElement
      const had = active instanceof HTMLElement && v.rows.contains(active) ? active : null
      const at = had === null ? -1 : stops(v).indexOf(had)
      v.rows.replaceChildren(feedRows())
      const n = Object.keys(data.db.feeds).length
      v.count.textContent = `${n} feed${n === 1 ? "" : "s"}`
      applyFind(v)
      if (had !== null) {
         const s: Spot = had.classList.contains("srr-manage-caption")
            ? { tag: had.dataset.value! }
            : { feed: Number(had.dataset.value) }
         const now = stops(v)
         ;(rowOf(v, s) ?? now[Math.min(at, now.length - 1)] ?? v.find).focus()
      } else if (owed !== null) {
         if (document.activeElement !== v.add) owed = null
         else {
            const row = rowOf(v, { feed: owed })
            if (row !== null) {
               owed = null
               row.focus()
            }
         }
      }
   }

   function applyFind(v: ListView): void {
      const hits = findRows(v.rows, query)
      const on = query.trim() !== ""
      v.empty.hidden = !on || hits > 0
      v.empty.textContent = on ? `No feeds or tags match “${query.trim()}”` : ""
   }

   function drawList(): void {
      // A list drawn over one the focus is in (an editor's read that failed,
      // an id the store lacks, both answered while the list stayed live)
      // keeps the focus on the same control in the new one.
      const active = document.activeElement
      const had = active instanceof HTMLElement && host.contains(active) ? active : null
      const count = h("span", { class: "srr-feeds-count" })
      const fetchAll = h(
         "button",
         { type: "button", class: "btn srr-feeds-fetchall", onclick: () => openFetchAll(ctx) },
         "Fetch all…",
      )
      const add = h(
         "button",
         { type: "button", class: "btn primary srr-feeds-add", onclick: () => ctx.go("new") },
         "Add feed…",
      )
      const find = h("input", {
         type: "search",
         class: "srr-feeds-find",
         placeholder: "Find a feed…",
         "aria-label": "Find a feed",
         autocomplete: "off",
         enterkeyhint: "done",
      })
      find.value = query
      const rows = h("div", { class: "srr-feeds-list" })
      const empty = h("p", { class: "srr-feeds-empty", role: "status", hidden: true })
      const v: ListView = { rows, count, add, find, empty }
      find.addEventListener("input", () => {
         query = find.value
         applyFind(v)
      })
      // Escape with a query clears it, as it did in the sheet; an empty box
      // lets it through to the page (up a level).
      find.addEventListener("keydown", (e) => {
         if (e.key !== "Escape" || find.value === "") return
         e.preventDefault()
         e.stopPropagation()
         find.value = query = ""
         applyFind(v)
      })
      // A row tap opens its sub-view: a feed's editor, a tag's rollup. The
      // inert "Untagged" caption carries no data-value.
      rows.addEventListener("click", (e) => {
         const a = (e.target as HTMLElement).closest<HTMLElement>("a[data-value]")
         if (a === null) return
         e.preventDefault()
         const value = a.dataset.value!
         ctx.go(a.classList.contains("srr-manage-caption") ? `tag:${value}` : value)
      })
      host.replaceChildren(h("div", { class: "srr-feeds-head" }, count, fetchAll, add), find, rows, empty)
      list = v
      fillRows(v)
      place(v)
      if (had !== null && !host.contains(document.activeElement)) refocus(v, had, fetchAll)
   }

   // The control in the list just drawn that stands where `old` stood: the
   // same row or caption (else the find box), Add feed…, Fetch all….
   function refocus(v: ListView, old: HTMLElement, fetchAll: HTMLButtonElement): void {
      if (old.dataset.value !== undefined) {
         const s: Spot = old.classList.contains("srr-manage-caption")
            ? { tag: old.dataset.value }
            : { feed: Number(old.dataset.value) }
         return (rowOf(v, s) ?? v.find).focus()
      }
      if (old.classList.contains("srr-feeds-add")) return v.add.focus()
      if (old.classList.contains("srr-feeds-fetchall")) return fetchAll.focus()
      v.find.focus()
   }

   // Back on the list from a sub-view: the focus on its spot. An added feed's
   // row the state does not list yet is owed it (fillRows pays); a tag gone
   // meanwhile leaves it on the find box.
   function place(v: ListView): void {
      const s = spot
      spot = null
      if (s === null) return
      if (s === "add") return v.add.focus()
      const row = rowOf(v, s)
      if (row !== null) return row.focus()
      if ("feed" in s) {
         owed = s.feed
         v.add.focus()
      } else v.find.focus()
   }

   async function openEditor(sub: string, leave: () => void, my: number): Promise<void> {
      const snap = await loadOverviewOrNotice()
      if (my !== seq) return
      if (snap === null) return drawList()
      let f: FeedListView | null = null
      if (sub !== "new") {
         // A canonical id only (route.ts's rule: 0, or no leading zero), so
         // "007" names no feed and its row is never feed 7's.
         f = isPosInt(sub) ? feedView(Number(sub)) : null
         if (f === null) {
            drawList()
            notice.show(`No feed with id ${sub}`)
            return
         }
      }
      spot = f === null ? "add" : { feed: f.id }
      // Reload, offered when the feed changed since the editor opened
      // (D231), draws this sub-view again from a new read.
      editor = buildFeedEditor(
         f,
         leave,
         (id) => (spot = { feed: id }),
         () => view.show(sub),
      )
      host.replaceChildren(editor.el)
      editor.focus()
   }

   function drawTag(tag: string, leave: () => void): void {
      const group = data.groupFeedsByTag(true).tagged.get(tag)
      if (group === undefined || group.length === 0) {
         drawList()
         notice.show(`No feed is tagged ${tag}`)
         return
      }
      spot = { tag }
      const back = h("button", { type: "button", class: "btn", onclick: leave }, "Back to feeds")
      const body = h("div", { class: "srr-info-body" })
      body.append(buildGroupInfo(group, false, nav.tagUnread(tag)))
      host.replaceChildren(
         h("div", { class: "srr-feeds-tag" }, h("div", { class: "card-head" }, h("h3", {}, tag), back), body),
      )
      back.focus()
   }

   const view: SectionView = {
      show(sub) {
         const my = ++seq
         leaveEditor()
         list = null
         owed = null
         if (sub === null) return drawList()
         const leave = ctx.closer()
         if (sub.startsWith("tag:")) return drawTag(sub.slice("tag:".length), leave)
         // An editor waits for the snapshot; meanwhile the list stays, live
         // (a tap elsewhere wins), and anything else goes.
         if (host.querySelector(".srr-feeds-list") === null) host.replaceChildren()
         void openEditor(sub, leave, my)
      },
      dispose() {
         seq++
         leaveEditor()
         list = null
         stop()
      },
   }
   return view
}

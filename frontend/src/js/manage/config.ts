// manage/config.ts — the Configuration editor (D204; the config
// editor design's "Part 2"), drawn into a host (drawConfig): the Settings
// page's Configuration section (settings/config.ts, D206), and
// until that door goes, the dialog the store card's "Configuration…" opens
// (showConfigDialog, below). The store's
// whole configuration (the dedup default, transforms, recipes, watch rules,
// the relevance profile, the category tree, feeds and the tree's sources) as
// the one YAML document `drr store edit` opens, in monospaced text boxes
// (below), desktop-first. Review changes posts {base, yaml} to
// POST /api/config/plan and shows the full change list in the same host,
// worded as the terminal's (backend config_plan.go renderPlan), so both
// surfaces say the same: every field before → after, a long text's line diff
// in a <pre>, each deletion with its cost in .srr-config-del (deleting means
// deleting), the side effects (a paid re-sort, a watch rule that matches only
// from now on, a URL change that keeps its seen history) as notes. Apply posts
// that list's fingerprint with the same base and text; the server plans again
// and applies only an equal list.
//
// The base is the client's, so the server keeps no edit state. It is the
// document the box's text was edited from: GET's, until Back to editing after
// a conflict loads the plan's merged text, whose base is the plan's (the store
// as the plan read it). It never moves on its own: paired with the operator's
// own text, the plan's base would read every change made elsewhere during the
// edit as the operator's (a feed added in the reader, as a deletion).
//
// A conflict (a field the operator and the store both changed) hides Apply
// until it is resolved in the merged text. A store that moved under Apply
// answers 409 with the new list, shown with a notice and confirmed again;
// deletions that ran before it moved stand, are named, and refresh the reader.
// Errors (400) go back to the text and list above it, each at its line; a
// busy store (a 409 with no list) or another failure is shown where the
// operator is, the text kept, to retry. Every server text is set as text, never
// parsed as markup. A successful apply ends in overview.mutated() through the
// kit's settle; this module writes no model atom.
//
// Nothing leaves edited text without asking (ruling R26). The editor's leave
// check is asked before its host goes (D206: the Settings page
// asks it before every move, and shows the page again and asks when the
// browser closes it on its own; the dialog asks it on Escape, the browser's
// cancel, Close and a forced close). While the text differs from what GET
// loaded it asks "Discard your changes?" in the host (Discard / Keep editing,
// never a native confirm) and answers with the operator: Keep editing keeps
// the text and the place, and so does Escape on the question, a Review's list
// arriving and an Apply. While an Apply is in flight it answers no at once
// (Apply reads "Applying…"), and an outcome that finds the host gone (the page
// tore it down) goes through the notice, deletions named. While a Review is in
// flight the text is read-only, so the list shown is the text's.
//
// The editor fills its host (the dialog's srr-mdlg-full, D205; the section's
// height, settings.css): its title row on top, the active pane taking the
// rest with its buttons at the bottom, and
// each error's `line N` a link to that line in the active view. N is counted
// in the text the Review posted, so in the outline the link holds on to the
// entry it fell in (the view's anchor) and a line typed in another entry does
// not move it; and once the active view's text differs from the posted one
// the link puts the caret at the line's start instead of selecting it, so
// typing a fix never replaces a line the edits moved there.
//
// The text has two views (D205). The outline, the default, is
// the document as collapsible sections and entries, each entry its own box
// (config-outline-view.ts over config-outline.ts's line partition, which
// joins back byte for byte); Whole text is the one textarea. The title row's
// switch, "Outline | Whole text", joins the boxes into the whole text or
// splits it again (open blocks kept by key), and the device keeps the choice
// (CONFIG_VIEW_KEY); Expand all and Collapse all sit beside it while the
// outline is on show. The active view's text, current(), is what Review posts
// and what the leave check compares with GET's; a replaced text (GET's, a
// merged one) goes into both views. While a Review or an Apply is in flight
// the switch and the expand buttons are disabled, and during a Review every
// box is read-only too. Back to editing after a conflict opens every outline
// block holding one of the merged text's conflict notes (the header's
// included), so no note waits in a closed block.

import { ApiError } from "../api"
import * as dialog from "../dialog"
import { CONFIG_VIEW_KEY } from "../keys"
import { lsGet, lsSet } from "../storage"
import { errText, LONG_TIMEOUT_MS, mapi } from "./api"
import { outlineView } from "./config-outline-view"
import { closeDialog, h, notice, settle } from "./kit"
import { mutated } from "./overview"
import type {
   ConfigAppliedView,
   ConfigChangeView,
   ConfigConflict,
   ConfigDocView,
   ConfigErrorsView,
   ConfigFieldChange,
   ConfigPlanView,
} from "./types"

const MOVED = "The configuration changed while you were editing. Review the changes again."
// A conflict note in a merged text: the comment line the backend writes above
// what conflicts, or in the header (config_plan.go conflictNote), indented as
// the line under it.
const CONFLICT_NOTE = /^ *# conflict: /m

// The editor drawn into a host, as its owner sees it.
export interface ConfigEditor {
   // Asked before the host goes (R26): true at once while nothing would be
   // lost; while the text is edited, the question "Discard your changes?" in
   // the host, answered by the operator (Keep editing: false, the text and the
   // place kept; Discard: true); false at once while an Apply is in flight.
   // Asked again while its question is up, it is the same answer.
   leaveCheck(): Promise<boolean>
   // Whether going now would lose something: edited text, or an Apply in flight.
   holds(): boolean
   // The focus to the text: the whole text, or the outline box the operator
   // was last in.
   focus(): void
   // The host is going: the beforeunload guard goes, a question still up is
   // Keep editing, and an outcome that lands later goes through the notice.
   dispose(): void
}

export interface ConfigEditorOpts {
   // An Apply landed: the guard is off already, and the notice and mutated()
   // follow. The dialog closes; the section shows the applied document.
   applied: () => void
   // The dialog's: a title in the title row, and a Close left of Review
   // changes. The Settings page has its own heading and its own way out.
   title?: string
   close?: () => void
}

// showConfigDialog reads the document, then opens the editor in a dialog that
// fills the page, headed Configuration, with a Close (the store card's
// Configuration…, until the Settings page's section replaces that door,
// D206). A failed read (the session, the lock) is noticed and
// nothing opens: the card's button fires and forgets. Escape, the browser's
// cancel and Close ask the editor's leave check, and so does a close the
// browser forces while the editor holds something, after showing the dialog
// again; an Apply that lands closes it.
export async function showConfigDialog(): Promise<void> {
   let doc: ConfigDocView
   try {
      doc = await mapi<ConfigDocView>("GET", "/api/config")
   } catch (e) {
      notice.show(errText(e))
      return
   }
   let leaving = false
   const leave = (): void => {
      leaving = true
      ed.dispose()
      closeDialog(dlg)
   }
   const ask = async (): Promise<void> => {
      if (await ed.leaveCheck()) leave()
   }
   const opts: dialog.DialogOpts = {
      dismiss: () => void ask(),
      onClose: () => {
         if (leaving || !ed.holds()) {
            ed.dispose()
            return
         }
         dialog.showDialog(dlg, opts)
         void ask()
      },
   }
   const dlg = dialog.openDialog("srr-mdlg config srr-mdlg-full", [], opts)
   const ed = drawConfig(dlg, doc.yaml, { applied: leave, title: "Configuration", close: () => void ask() })
   ed.focus()
}

// drawConfig draws the editor on `opened` (GET /api/config's document) into
// `host`, in place of its children.
export function drawConfig(host: HTMLElement, opened: string, o: ConfigEditorOpts): ConfigEditor {
   // The document the box's text was edited from; the text and base of the
   // list on show, and the list itself, whose fingerprint Apply confirms.
   let base = opened
   let reviewed = { base: "", yaml: "" }
   let shown: ConfigPlanView | null = null
   // The guard is off: the text was discarded or applied, or the host went.
   let released = false
   let disposed = false
   // An Apply in flight: the leave check answers no until it answers.
   let applying = false
   // The leave check's question, while it is up.
   let asked: { answer: Promise<boolean>; resolve: (ok: boolean) => void } | null = null
   // The active view: the outline, unless the device chose Whole text.
   let outlineShown = lsGet(CONFIG_VIEW_KEY) !== "text"
   // The outline box the operator was last in, which the focus goes back to.
   let lastBox: HTMLTextAreaElement | null = null

   const errList = h("ul", { class: "formerr srr-config-errors", role: "alert" })
   const text = h("textarea", {
      class: "srr-config-text",
      spellcheck: "false",
      autocapitalize: "off",
      autocomplete: "off",
      "aria-label": "Configuration document (YAML)",
   })
   // No input hook: the leave check and beforeunload read current() when
   // they ask (edited()), and nothing else follows the typing.
   const outline = outlineView(() => {})
   outline.el.addEventListener("focusin", (e) => {
      if (e.target instanceof HTMLTextAreaElement && e.target.classList.contains("srr-config-box")) lastBox = e.target
   })
   replaceText(opened)
   const reviewBtn = h("button", { class: "btn primary" }, "Review changes")
   const editRow = h("div", { class: "row" }, reviewBtn)
   if (o.close !== undefined) {
      const closeBtn = h("button", { class: "btn" }, "Close")
      closeBtn.addEventListener("click", o.close)
      editRow.prepend(closeBtn)
   }
   const editPane = h("div", { class: "srr-config-edit" }, errList, outline.el, text, editRow)
   const reviewPane = h("div", { class: "srr-config-review", hidden: true })
   // Above both panes: the deletions an apply ran before the store moved,
   // until the next review or apply.
   const deletedLine = h("p", { class: "srr-config-deleted", role: "status", hidden: true })
   // The leave check's question, above both panes too (R26).
   const keepBtn = h("button", { class: "btn" }, "Keep editing")
   const discardBtn = h("button", { class: "btn danger" }, "Discard")
   const discardBar = h(
      "div",
      { class: "srr-config-discard", hidden: true },
      h("p", { role: "alert" }, "Discard your changes?"),
      h("div", { class: "row" }, keepBtn, discardBtn),
   )
   // The title row: the view switch, and Expand all and Collapse all for the
   // outline (after the dialog's title).
   const outlineBtn = h("button", { class: "btn" }, "Outline")
   const textBtn = h("button", { class: "btn" }, "Whole text")
   const expandBtn = h("button", { class: "btn" }, "Expand all")
   const collapseBtn = h("button", { class: "btn" }, "Collapse all")
   const fold = h("div", { class: "srr-config-fold" }, expandBtn, collapseBtn)
   const top = h(
      "div",
      { class: "srr-config-top" },
      h("div", { class: "srr-config-view", role: "group", "aria-label": "View" }, outlineBtn, textBtn),
      fold,
   )
   if (o.title !== undefined) top.prepend(h("h3", {}, o.title))
   showView()
   host.replaceChildren(top, discardBar, deletedLine, editPane, reviewPane)
   // Escape on the question is Keep editing, and goes no further: the page
   // (or the dialog) waits for this answer and must not ask again. Caught on
   // the way down, before the dialog's own Escape (dialog.ts, on the dialog,
   // which is the host itself in showConfigDialog's case) asks the question.
   const keys = new AbortController()
   host.addEventListener(
      "keydown",
      (e) => {
         if (e.key !== "Escape" || asked === null) return
         e.preventDefault()
         e.stopPropagation()
         keepEditing()
      },
      { capture: true, signal: keys.signal },
   )
   window.addEventListener("beforeunload", onBeforeUnload)
   keepBtn.addEventListener("click", keepEditing)
   discardBtn.addEventListener("click", () => answer(true))
   reviewBtn.addEventListener("click", () => void review())
   outlineBtn.addEventListener("click", () => setView(true))
   textBtn.addEventListener("click", () => setView(false))
   expandBtn.addEventListener("click", () => outline.expandAll())
   collapseBtn.addEventListener("click", () => outline.collapseAll())

   return {
      leaveCheck,
      holds,
      focus: focusText,
      dispose: () => {
         disposed = true
         keys.abort()
         if (asked !== null) answer(false)
         release()
      },
   }

   // The active view's text: what Review posts.
   function current(): string {
      return outlineShown ? outline.text() : text.value
   }

   // replaceText puts a text in place of the one being edited, in both views.
   function replaceText(t: string): void {
      text.value = t
      outline.load(t)
   }

   // setView switches to the outline or the whole text, carrying the edits
   // over: the boxes joined into the whole text, or the whole text split again
   // (the open blocks kept), and remembers the choice on this device.
   function setView(toOutline: boolean): void {
      if (toOutline === outlineShown) return
      if (toOutline) outline.load(text.value)
      else text.value = outline.text()
      outlineShown = toOutline
      lsSet(CONFIG_VIEW_KEY, toOutline ? "outline" : "text")
      showView()
   }

   // showView shows the active view, presses its half of the switch, and shows
   // Expand all and Collapse all while the outline is on show (not the list).
   function showView(): void {
      outline.el.hidden = !outlineShown
      text.hidden = outlineShown
      outlineBtn.setAttribute("aria-pressed", String(outlineShown))
      textBtn.setAttribute("aria-pressed", String(!outlineShown))
      fold.hidden = !outlineShown || editPane.hidden
   }

   // While a Review or an Apply is in flight the view stays as it is.
   function lockView(on: boolean): void {
      outlineBtn.disabled = textBtn.disabled = expandBtn.disabled = collapseBtn.disabled = on
   }

   // focusText gives the focus back to the text (Keep editing, Back to
   // editing, the owner's focus()): the whole text, or in the outline the box
   // the operator was last in, its selection as the browser kept it, while it
   // is on show; else (a re-split replaced it, its block was closed) the
   // outline's own pick: its first open box, or its first summary.
   function focusText(): void {
      if (!outlineShown) text.focus()
      else if (lastBox !== null && boxShown(lastBox)) lastBox.focus()
      else outline.focus()
   }

   // boxShown: the box is still the outline's, and every block holding it is open.
   function boxShown(b: HTMLTextAreaElement): boolean {
      if (!outline.el.contains(b)) return false
      for (let p = b.parentElement; p !== null && p !== outline.el; p = p.parentElement)
         if (p instanceof HTMLDetailsElement && !p.open) return false
      return true
   }

   // Whether going now would lose text: the active view's differs from what
   // GET loaded (a merged text loaded after a conflict holds the operator's
   // changes, so it counts).
   function edited(): boolean {
      return current() !== opened
   }

   function holds(): boolean {
      return !released && (applying || edited())
   }

   // gone: the host left the page (disposed, or torn down with it), so an
   // outcome has nowhere to show.
   function gone(): boolean {
      return disposed || !host.isConnected
   }

   function leaveCheck(): Promise<boolean> {
      if (released) return Promise.resolve(true)
      if (applying) return Promise.resolve(false)
      if (!edited()) return Promise.resolve(true)
      if (asked === null) {
         let resolve!: (ok: boolean) => void
         const q = new Promise<boolean>((r) => (resolve = r))
         asked = { answer: q, resolve }
         discardBar.hidden = false
         keepBtn.focus()
      }
      return asked.answer
   }

   // answer takes the question down with the answer: Discard (true) lets the
   // text go, and the guard with it; no (false) keeps both. The list
   // arriving, a Review and an Apply answer no without moving the focus.
   function answer(ok: boolean): void {
      discardBar.hidden = true
      const a = asked
      asked = null
      if (ok) release()
      a?.resolve(ok)
   }

   function keepEditing(): void {
      answer(false)
      if (reviewPane.hidden) focusText()
      else reviewPane.querySelector<HTMLButtonElement>(".row .btn")?.focus()
   }

   // A reload, a closed tab or a navigation away would lose the edited text,
   // or the outcome of an Apply in flight (the apply itself runs on, on the
   // server): while the editor is on the page with either, the browser asks
   // first (fix wave F3). The guard goes once the text is discarded or
   // applied, or the host goes (dispose); a host the page tore down guards
   // nothing and removes it here.
   function onBeforeUnload(e: BeforeUnloadEvent): void {
      if (gone()) {
         release()
         return
      }
      if (!holds()) return
      e.preventDefault()
      e.returnValue = true // the older browsers' way to ask
   }

   function release(): void {
      released = true
      window.removeEventListener("beforeunload", onBeforeUnload)
   }

   // goToLine selects line n, without its newline, or with select false puts
   // the caret at its start, and scrolls it into view: in the outline,
   // opening the section and the entry that hold it (go, the line's anchor
   // when the outline was on show with the errors, else line n of its text
   // now); in the whole text, focusing it.
   function goToLine(n: number, go: ((select: boolean) => void) | null, select: boolean): void {
      if (outlineShown) {
         if (go !== null) go(select)
         else outline.reveal(n, select)
         return
      }
      const rows = text.value.split("\n")
      if (n < 1 || n > rows.length) return
      let start = 0
      for (let i = 0; i < n - 1; i++) start += rows[i].length + 1
      text.focus()
      text.setSelectionRange(start, select ? start + rows[n - 1].length : start)
      const lh = parseFloat(getComputedStyle(text).lineHeight)
      const px = Number.isFinite(lh) ? lh : 16
      text.scrollTop = Math.max(0, (n - 1) * px - text.clientHeight / 2)
   }

   // showErrors lists the errors of posted, the text a Review or an Apply
   // sent, which is the active view's text as they arrive.
   function showErrors(lines: ErrLine[], posted = ""): void {
      errList.replaceChildren(
         ...lines.map((l) => {
            if (l.line <= 0) return h("li", {}, l.message)
            const link = h("button", { class: "srr-config-line", type: "button" }, `line ${l.line}`)
            const go = outlineShown ? outline.anchor(l.line) : null
            link.addEventListener("click", () => goToLine(l.line, go, current() === posted))
            return h("li", {}, link, `: ${l.message}`)
         }),
      )
   }

   function showDeleted(labels: string[]): void {
      deletedLine.hidden = labels.length === 0
      deletedLine.textContent = labels.length === 0 ? "" : "Deleted before the apply stopped: " + deletedText(labels)
   }

   function editing(): void {
      reviewPane.hidden = true
      editPane.hidden = false
      showView()
      focusText()
   }

   async function review(): Promise<void> {
      const req = { base, yaml: current() }
      reviewBtn.disabled = true
      text.readOnly = true // the list shown is this text's
      outline.setReadOnly(true)
      lockView(true)
      answer(false)
      showErrors([])
      showDeleted([])
      try {
         const p = await mapi<ConfigPlanView>("POST", "/api/config/plan", req)
         reviewed = req
         showList(p, false)
      } catch (e) {
         showErrors(errorLines(e), req.yaml)
      } finally {
         reviewBtn.disabled = false
         text.readOnly = false
         outline.setReadOnly(false)
         lockView(false)
      }
   }

   // showList shows p, a plan or the apply's 409 (moved), in place of the text.
   function showList(p: ConfigPlanView, moved: boolean): void {
      shown = p
      answer(false) // a question asked while the list was on its way
      const conflicts = p.conflicts ?? []
      const kids: Node[] = []
      if (moved) kids.push(h("p", { class: "srr-config-moved", role: "status" }, MOVED))
      kids.push(h("p", { class: "srr-config-count" }, countText(p.changes.length, conflicts.length)))
      if (conflicts.length > 0)
         kids.push(
            h(
               "p",
               { class: "hint" },
               "Back to editing opens the configuration as the store has it now, with your changes in it: each conflict keeps your value, with the store's in a comment above it.",
            ),
         )
      kids.push(h("ul", { class: "srr-config-list" }, ...p.changes.map(changeItem), ...conflicts.map(conflictItem)))
      const err = h("div", { class: "formerr" })
      const back = h("button", { class: "btn" }, "Back to editing")
      back.addEventListener("click", () => {
         // The merged text pairs with the plan's base: the two move together.
         if (conflicts.length > 0 && p.merged !== undefined) {
            replaceText(p.merged)
            base = p.base
            outline.openWhere((t) => CONFLICT_NOTE.test(t))
         }
         editing()
      })
      const row = h("div", { class: "row" }, back)
      if (conflicts.length === 0 && p.changes.length > 0) {
         const applyBtn = h("button", { class: "btn primary" }, "Apply")
         applyBtn.addEventListener("click", () => void apply(applyBtn, back, err))
         row.append(applyBtn)
      }
      kids.push(err, row)
      reviewPane.replaceChildren(...kids)
      editPane.hidden = true
      reviewPane.hidden = false
      showView()
      // Not Apply: an Enter must never confirm a list nobody read.
      back.focus()
   }

   async function apply(applyBtn: HTMLButtonElement, back: HTMLButtonElement, err: HTMLElement): Promise<void> {
      if (shown === null) return
      applyBtn.disabled = back.disabled = true
      applyBtn.textContent = "Applying…"
      applying = true
      lockView(true)
      answer(false)
      err.textContent = ""
      showDeleted([])
      let r: ConfigAppliedView
      try {
         // Feed deletions run in batched sessions (D77): a large one runs long.
         r = await mapi<ConfigAppliedView>(
            "POST",
            "/api/config/apply",
            { base: reviewed.base, yaml: reviewed.yaml, plan: shown.plan },
            undefined,
            { timeoutMs: LONG_TIMEOUT_MS },
         )
      } catch (e) {
         applying = false
         applyBtn.textContent = "Apply"
         applyBtn.disabled = back.disabled = false
         lockView(false)
         refused(e, err)
         return
      }
      applying = false
      release()
      o.applied()
      await settle(`Applied ${counted(r.deleted + r.applied, "change", "changes")}`)
   }

   // refused shows why an apply wrote nothing more: the new list (a 409 with
   // changes: the store moved), the errors at their lines in the text (400),
   // or the failure's sentence with the list kept, to retry (a busy store's
   // 409, which has no changes, a 500, any other). Whatever stopped it, the
   // deletions that ran before stand: named, and the reader refreshed (a
   // failed re-read leaves the line saying what happened).
   function refused(e: unknown, err: HTMLElement): void {
      const body = errorBody(e)
      const deleted = isRecord(body) && Array.isArray(body.deleted) ? body.deleted.map(String) : []
      if (deleted.length > 0) {
         showDeleted(deleted)
         mutated().catch(() => {})
      }
      const status = e instanceof ApiError ? e.status : 0
      if (gone()) {
         // Nowhere to show it: the page tore the host down meanwhile.
         const why =
            status === 409 && isPlanView(body)
               ? "it changed while you were editing"
               : status === 400 && isErrorsView(body)
                 ? errorLines(e).map(errorText).join("; ")
                 : errText(e)
         notice.show(
            deleted.length > 0
               ? `Deleted before the apply stopped: ${deletedText(deleted)}. The other changes were not applied: ${why}`
               : `The configuration was not applied: ${why}`,
         )
         return
      }
      if (status === 409 && isPlanView(body)) showList(body, true)
      else if (status === 400 && isErrorsView(body)) {
         showErrors(errorLines(e), reviewed.yaml)
         editing()
      } else err.textContent = errText(e)
   }
}

// ── The list, as the terminal writes it (backend config_plan.go) ─────────────

// The list kinds and the field that names an entry (docKinds' label): the
// subject names it, so an addition does not list it again.
const LABEL_FIELD = new Map([
   ["feed", "title"],
   ["category", "path"],
])
// The kinds whose one field is the item (docKinds' shapeValue).
const VALUE_KINDS = new Set(["dedup_days", "relevance_profile"])
// A field's value the store keeps as none (docKinds' defaults), shown for an
// absent one.
const DEFAULTS = new Map([
   ["category.closed", "false"],
   ["category.tier", '"none"'],
   ["relevance_profile.relevance_profile", '""'],
])
const EFFECTS = new Map([
   ["resort", "⟳ re-sorts the last 7 days of articles (paid)"],
   ["watch-restart", "matches only from now on"],
   ["seen-kept", "(seen history kept)"],
])

// changeItem is one change: its line (the op, the subject, each field's
// values, the name of each long text it changes, a removal's cost, then the
// side effects), and under it each long text's line diff.
function changeItem(c: ConfigChangeView): HTMLLIElement {
   const values: HTMLElement[] = []
   const texts: HTMLElement[] = []
   const diffs: HTMLElement[] = []
   for (const f of c.fields ?? []) {
      if (c.op === "+" && f.name === LABEL_FIELD.get(c.kind)) continue
      if (f.diff !== undefined) {
         texts.push(span("field", f.name + ":"))
         diffs.push(diffPre(f.diff))
      } else values.push(span("field", `${f.name}: ${fieldValues(c.kind, f, c.op)}`))
   }
   const line = h("div", { class: "line" }, span("op", c.op))
   let parts = [...values, ...texts]
   if (VALUE_KINDS.has(c.kind)) {
      line.append(" ")
      joinInto(line, parts, "  ")
      parts = []
   } else line.append(" ", span("subject", subject(c.kind, c.key, c.label)))
   if (c.cost !== undefined) parts.push(span("cost", costText(c)))
   for (const p of parts) line.append("  ", p)
   const notes = (c.effects ?? []).map((e) => span("note", EFFECTS.get(e) ?? e))
   if (notes.length > 0) {
      line.append("   ")
      joinInto(line, notes, "  ")
   }
   return h(
      "li",
      { class: "srr-config-change" + (c.op === "-" ? " srr-config-del" : ""), "data-op": c.op },
      line,
      ...diffs,
   )
}

// conflictItem is one conflict: the field's two values, or for a whole item
// (removed on one side and changed on the other, or added on both) that the
// two differ.
function conflictItem(c: ConfigConflict): HTMLLIElement {
   const subj = subject(c.kind, c.key, c.label)
   let rest: string
   if (c.field === "") rest = `${subj}: yours and the store's differ: edit to resolve`
   else {
      const values = `yours ${planValue(c.kind, c.field, c.mine)}, the store now ${planValue(c.kind, c.field, c.store)}`
      rest = VALUE_KINDS.has(c.kind)
         ? `${c.field}: ${values}: edit to resolve`
         : `${subj}  ${c.field}: ${values}: edit to resolve`
   }
   return h(
      "li",
      { class: "srr-config-conflict", "data-op": "!" },
      h("div", { class: "line" }, span("op", "!"), " " + rest),
   )
}

function span(cls: string, text: string): HTMLSpanElement {
   return h("span", { class: cls }, text)
}

function joinInto(parent: HTMLElement, kids: Node[], sep: string): void {
   kids.forEach((k, i) => (i === 0 ? parent.append(k) : parent.append(sep, k)))
}

// A long text's line diff, its hunk heads and its added and removed lines
// each a span the CSS tints; the <pre>'s text is the diff as sent.
function diffPre(diff: string): HTMLPreElement {
   const pre = h("pre", { class: "diff" })
   for (const l of diff.split(/(?<=\n)/)) {
      if (l === "") continue
      const cls = l.startsWith("@@") ? "hunk" : l.startsWith("+") ? "add" : l.startsWith("-") ? "rem" : ""
      pre.append(cls === "" ? l : span(cls, l))
   }
   return pre
}

function countText(changes: number, conflicts: number): string {
   const parts: string[] = []
   if (changes > 0) parts.push(counted(changes, "change", "changes"))
   if (conflicts > 0) parts.push(counted(conflicts, "conflict", "conflicts"))
   return parts.length > 0 ? parts.join(", ") : "No changes"
}

// subject names an item: a feed or a branch by its id and its title or path
// (a new one by the latter alone), another item by its name, a single item by
// its kind.
function subject(kind: string, key: string, label: string): string {
   if (LABEL_FIELD.has(kind))
      return key.startsWith("new:") ? `${kind} ${quote(label)}` : `${kind} ${key} ${quote(label)}`
   return key === "" ? kind : `${kind} ${displayText(key, false)}`
}

// fieldValues is a field's values in a change: after alone for an addition,
// else before → after.
function fieldValues(kind: string, f: ConfigFieldChange, op: string): string {
   if (op === "+") return planValue(kind, f.name, f.after)
   return `${planValue(kind, f.name, f.before)} → ${planValue(kind, f.name, f.after)}`
}

// planValue is a field's value, compact JSON or "" when absent, as the list
// shows it: a text as it is, a list of texts joined by commas, anything else
// as JSON. An absent value is the kind's default where it has one (closed:
// false), else (none).
function planValue(kind: string, name: string, v: string): string {
   if (v === "") {
      const d = DEFAULTS.get(`${kind}.${name}`)
      if (d === undefined) return "(none)"
      v = d
   }
   let x: unknown
   try {
      x = JSON.parse(v)
   } catch {
      return visible(v)
   }
   if (typeof x === "string") return displayText(x, false)
   if (Array.isArray(x) && x.every((s) => typeof s === "string"))
      return x.map((s: string) => displayText(s, true)).join(", ")
   // An object or a mixed list: minimal escapes (a "<" as itself).
   if (typeof x === "object" && x !== null) return visible(JSON.stringify(x))
   return v
}

// costText is what a removal loses.
function costText(c: ConfigChangeView): string {
   const k = c.cost!
   if (c.kind === "category")
      return `${counted(k.branches, "sub-branch", "sub-branches")}, ${counted(k.filed, "article", "articles")} filed (the articles stay)`
   return `${counted(k.articles, "article", "articles")}, ${groupDigits(k.saved)} saved: deleted for good`
}

// counted is n with digit groups, then one or many.
function counted(n: number, one: string, many: string): string {
   return n === 1 ? `1 ${one}` : `${groupDigits(n)} ${many}`
}

function groupDigits(n: number): string {
   return String(n).replace(/\B(?=(\d{3})+(?!\d))/g, ",")
}

// A character that, shown as it is, can move or hide text: a control or
// format character (U+202E reverses what follows) or a line or paragraph
// separator (backend hidesText). The list is what the operator confirms, so
// the operator's text must not rearrange a line of it.
const HIDES = /[\p{Cc}\p{Cf}\p{Zl}\p{Zp}]/u
const HIDES_ALL = /[\p{Cc}\p{Cf}\p{Zl}\p{Zp}]/gu

// visible writes each such character as its \u escape.
function visible(s: string): string {
   return s.replace(HIDES_ALL, (m) =>
      Array.from({ length: m.length }, (_, i) => "\\u" + m.charCodeAt(i).toString(16).padStart(4, "0")).join(""),
   )
}

function quote(s: string): string {
   return visible(JSON.stringify(s))
}

// displayText is a text as the list shows it: as it is, or quoted when bare
// it would read as something else (empty, edged with spaces, (none), in a
// list holding a comma) or when it holds a character that hides text.
function displayText(s: string, inList: boolean): string {
   if (s === "" || s === "(none)" || s.trim() !== s || HIDES.test(s) || (inList && s.includes(","))) return quote(s)
   return s
}

// ── The answers' shapes ──────────────────────────────────────────────────────

// deletedText is the labels of the feeds and branches an apply deleted
// before it stopped, as the list writes texts.
function deletedText(labels: string[]): string {
   return labels.map((l) => displayText(l, true)).join(", ")
}

// One error: its line (0: none) and message.
interface ErrLine {
   line: number
   message: string
}

// errorLines is a failed plan's or apply's errors, each with its line (a
// message alone at line 0), or the failure's one sentence.
function errorLines(e: unknown): ErrLine[] {
   const body = errorBody(e)
   if (isErrorsView(body) && body.errors.length > 0)
      return body.errors.map((x) => ({ line: x.line, message: x.message }))
   return [{ line: 0, message: errText(e) }]
}

// errorText is an error as one sentence: `line N: message`, or the message.
function errorText(l: ErrLine): string {
   return l.line > 0 ? `line ${l.line}: ${l.message}` : l.message
}

// A non-2xx answer's JSON body (api.ts keeps it on the error), else undefined.
function errorBody(e: unknown): unknown {
   return e instanceof ApiError && e.kind === "http" ? e.body : undefined
}

function isRecord(b: unknown): b is Record<string, unknown> {
   return typeof b === "object" && b !== null && !Array.isArray(b)
}

function isPlanView(b: unknown): b is ConfigPlanView {
   return isRecord(b) && Array.isArray(b.changes) && typeof b.plan === "string" && typeof b.base === "string"
}

function isErrorsView(b: unknown): b is ConfigErrorsView {
   return isRecord(b) && Array.isArray(b.errors)
}

// manage/config.ts — the Configuration editor (D204; the config
// editor design's "Part 2"), drawn into a host (drawConfig): the Settings
// page's Configuration section (settings/config.ts, D206). The
// store's whole configuration (the dedup default, transforms, recipes, watch rules,
// the relevance profile, the category tree, feeds and the tree's sources) as
// the one YAML document `drr store edit` opens, in a folding text box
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
// browser closes it on its own). It writes an open value back first, so the
// question sees it (a value that cannot be written stays open, and the check
// asks). While the text differs from what GET
// loaded it asks "Discard your changes?" in the host (Discard / Keep editing,
// never a native confirm) and answers with the operator: Keep editing keeps
// the text and the place (an open value the check wrote back is closed by
// then: the place is the one it was opened from; one it could not write
// stays open), and so does Escape on the question, a Review's list arriving
// and an Apply. While an Apply is in flight it answers no at once
// (Apply reads "Applying…"), and an outcome that finds the host gone (the page
// tore it down) goes through the notice, deletions named. While a Review is in
// flight the text is read-only, so the list shown is the text's.
//
// The editor fills its host (the section's height, settings.css; the full-page
// layout is D205's): its title row on top (the navigation's path, then Expand
// all and Collapse all, their titles naming the fold keys; all three hidden
// while the list shows), the edit pane taking the rest with its buttons at the
// bottom, and each error's `line N` a link to that line.
//
// The text is one folding editor (config-editor.ts, D209): a
// textarea showing the document minus its folded lines, with line numbers,
// fold arrows and its own undo history. The document opens with every entry
// folded; Expand all and Collapse all open or fold every block. Folding hides
// lines and changes no byte: the editor's text(), the whole document, is what
// Review posts and what the leave check compares with what the editor held
// after its first load (GET's text, its line breaks normalized). While a
// Review or an Apply is in flight Expand all and Collapse all are disabled,
// and during a Review the box is read-only too (it still folds). Its text is
// drawn in color by token kind (config-paint.ts, over the generated schema;
// D214), a layer under the box that edits nothing; typing
// (or Ctrl+Space) offers the keys, values and steps the place takes in a
// popup at the caret (config-suggest-view.ts). A field's or a step's card
// says what it does, on hover, on Ctrl+Shift+Space and beside the popup's
// highlighted offer (config-docs-view.ts). The document is moved through like
// a directory (config-nav.ts, D215): a click on a field's name, or
// on a list entry's dash, shows that section alone or opens that value raw in
// the box's place (a transform's spec in a nested folding editor), its path in
// the title row; F2 opens what is at the cursor and Escape climbs. Expand all
// and Collapse all act on the editor on show (the document's, or an opened
// spec's), and are disabled while a raw value shows. An opened value is
// written back as one undoable edit when it is left; Review writes it first
// and posts nothing when it cannot be written, and an error's link closes it
// before it moves. The editing keys (config-keys.ts, D216) work the
// text, and an opened spec's (the navigation mounts them there, one Tab mode for
// both), as a code editor does: Enter keeps the indentation and continues a list,
// Tab and Shift+Tab indent and outdent, Ctrl+/ comments, Alt+Up and Alt+Down
// move an entry; Ctrl+M switches Tab to moving the focus, and a note left of
// the check's status line says so while it does. The box's description names
// the doors and the keys (F2, Escape, Ctrl+Space, Ctrl+Shift+Space, then the
// editing keys) after the fold keys. While it is edited the text is checked
// too (config-check.ts): 800 ms after a change it is posted to the review
// route as Review posts it, the errors' lines are marked, and a status line
// left of Review says what the server found; the check is held while a Review
// or an Apply is in flight and while the list shows, and the "N errors"
// button lists them above the text as Review's are.
//
// An error's `line N` is counted in the text the Review posted. Its link
// unfolds down to that line and selects it (the editor's anchor(line), taken
// when the errors arrive, which follows the line through later edits); once
// the text differs from the posted one the link puts the caret at the line's
// start instead of selecting it, so typing a fix never replaces a line the
// edits moved there. Back to editing after a conflict loads the merged text
// and opens every fold hiding one of its conflict notes (the header's
// included), so no note waits in a folded block.

import { ApiError } from "../api"
import { errText, LONG_TIMEOUT_MS, mapi } from "./api"
import { CONFIG_SCHEMA, CONFIG_STEPS } from "../config-schema.gen"
import { liveCheck } from "./config-check"
import { docsView } from "./config-docs-view"
import { foldEditor } from "./config-editor"
import { editingKeys, keysSentence } from "./config-keys"
import { navigate } from "./config-nav"
import { paintLayer } from "./config-paint"
import { suggestView } from "./config-suggest-view"
import { h, notice, settle } from "./kit"
import { mutated } from "./overview"
import type {
   ConfigAppliedView,
   ConfigChangeView,
   ConfigConflict,
   ConfigErrorsView,
   ConfigFieldChange,
   ConfigPlanView,
} from "./types"

const MOVED = "The configuration changed while you were editing. Review the changes again."
// The doors and the assists' keys, after the folding's in the box's description, then the editing
// keys' (config-keys.ts's keysSentence, this platform's keys) (D214, D215, D216): a door
// is a click on the text, the cards are aria-hidden, the popup opens on typing, and nothing on
// screen names the editing keys, so a keyboard learns them here.
const ASSIST_KEYS =
   "Click a field's name, or the dash of a list entry, to open it: a section shows alone, a value opens as " +
   "plain text. Alt+click places the cursor instead. F2 opens what is at the cursor, and Escape goes back " +
   "up a level; Ctrl+Space suggests what goes there; Ctrl+Shift+Space says what the field at the cursor does."
// A conflict note in a merged text: the comment line the backend writes above
// what conflicts, or in the header (config_plan.go conflictNote), indented as
// the line under it.
const CONFLICT_NOTE = /^ *# conflict: /m

// The editor drawn into a host, as its owner sees it.
export interface ConfigEditor {
   // Asked before the host goes (R26): false at once while an Apply is in
   // flight; else, an open value written back first, true at once while
   // nothing would be lost, and while the text is edited the question "Discard
   // your changes?" in the host, answered by the operator (Keep editing:
   // false, the text and the place kept, the place being the one a written
   // value was opened from; Discard: true). Asked again while its question is
   // up, it is the same answer.
   leaveCheck(): Promise<boolean>
   // The focus to the editor.
   focus(): void
   // The host is going: the beforeunload guard goes, a question still up is
   // Keep editing, and an outcome that lands later goes through the notice.
   dispose(): void
}

export interface ConfigEditorOpts {
   // An Apply landed: the guard is off already, and the notice and mutated()
   // follow. The section shows the applied document.
   applied: () => void
   // Open the document again from the server, as opening Configuration does
   // (the section reads GET /api/config and redraws). Offered in place of Apply
   // once an apply's outcome is unknown.
   reload: () => void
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
   // A Review or an Apply in flight: Expand all and Collapse all are disabled.
   let locked = false
   // The leave check's question, while it is up.
   let asked: { answer: Promise<boolean>; resolve: (ok: boolean) => void } | null = null

   const errList = h("ul", { class: "formerr srr-config-errors", role: "alert" })
   const ed = foldEditor()
   ed.load(opened)
   // The editor's text after its first load: GET's, its line breaks normalized;
   // known before the views over the editor mount, the live check among them.
   const loaded = ed.text()
   // Its text in color by token kind (D214).
   const paint = paintLayer(ed, CONFIG_SCHEMA)
   // Suggestions at the caret: keys, values and steps (D214).
   const suggestions = suggestView(ed, paint, CONFIG_SCHEMA, CONFIG_STEPS)
   // What a field or a step does: on hover, on Ctrl+Shift+Space, and beside
   // the highlighted suggestion (D214).
   const docs = docsView(ed, paint, CONFIG_SCHEMA, CONFIG_STEPS)
   suggestions.onHighlight(docs.show)
   // The navigation: a section shown alone, a value opened in the box's place, the path
   // (D215).
   // An opened spec's nested editor gets the editing keys too, with the document's Tab mode.
   const nav = navigate(ed, paint, {
      schema: CONFIG_SCHEMA,
      steps: CONFIG_STEPS,
      root: "Configuration",
      keys: (inner) => editKeys.mount(inner),
   })
   // The editing keys (D216): Enter, Tab, Ctrl+/ and Alt+arrows. Mounted after the
   // navigation, so the suggestions, the cards and the navigation claim their keys first.
   const editKeys = editingKeys(ed)
   // The doors and the keys, which nothing on screen names, in the box's description.
   ed.describe(`${ASSIST_KEYS} ${keysSentence()}`)
   // The text checked while it is edited, its status line left of Review (D214).
   const check = liveCheck({
      ed,
      paint,
      base: () => base,
      opened: () => loaded,
      post: (req) => mapi<ConfigPlanView>("POST", "/api/config/plan", req),
      listErrors: showErrors,
   })
   const reviewBtn = h("button", { class: "btn primary" }, "Review changes")
   // The Tab note (Ctrl+M: Tab moves the focus) beside the check's status line.
   const editRow = h("div", { class: "row" }, editKeys.note, check.el, reviewBtn)
   const editPane = h("div", { class: "srr-config-edit" }, errList, nav.field, editRow)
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
   // The title row: the path, then Expand all and Collapse all, while the editor
   // is on show. Their titles name the fold keys, which nothing else on screen
   // shows.
   const expandBtn = h(
      "button",
      { class: "btn", title: "Unfold every block. Ctrl+Shift+] (Cmd+Alt+] on a Mac) unfolds the block at the cursor." },
      "Expand all",
   )
   const collapseBtn = h(
      "button",
      { class: "btn", title: "Fold every block. Ctrl+Shift+[ (Cmd+Alt+[ on a Mac) folds the block at the cursor." },
      "Collapse all",
   )
   const fold = h("div", { class: "srr-config-fold" }, expandBtn, collapseBtn)
   const top = h("div", { class: "srr-config-top" }, nav.el, fold)
   showView()
   host.replaceChildren(top, discardBar, deletedLine, editPane, reviewPane)
   // Escape on the question is Keep editing, and goes no further: the page
   // waits for this answer and must not ask again. Caught on the way down,
   // before the page's own Escape (dialog.ts, on the page's dialog) asks the
   // question.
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
   // They fold the editor on show: the document's, or an opened spec's.
   expandBtn.addEventListener("click", () => nav.editor()?.expandAll())
   collapseBtn.addEventListener("click", () => nav.editor()?.collapseAll())
   nav.onMove(foldButtons)

   return {
      leaveCheck,
      focus: focusText,
      dispose: () => {
         disposed = true
         keys.abort()
         suggestions.dispose()
         docs.dispose()
         nav.dispose()
         editKeys.dispose()
         check.dispose()
         paint.dispose()
         ed.dispose()
         if (asked !== null) answer(false)
         release()
      },
   }

   // The document: what Review posts.
   function current(): string {
      return ed.text()
   }

   // replaceText puts a text in place of the one being edited.
   function replaceText(t: string): void {
      ed.load(t)
   }

   // showView hides the path, Expand all and Collapse all while the list shows.
   function showView(): void {
      nav.el.hidden = fold.hidden = editPane.hidden
   }

   // While a Review or an Apply is in flight the buttons stay as they are.
   function lockView(on: boolean): void {
      locked = on
      foldButtons()
      nav.lock(on)
   }

   // Expand all and Collapse all: disabled while locked, and while a raw value
   // shows, which has nothing to fold.
   function foldButtons(): void {
      expandBtn.disabled = collapseBtn.disabled = locked || nav.editor() === null
   }

   // focusText gives the focus back to the editor (Keep editing, Back to
   // editing, the owner's focus()), its selection as it was: the editor on
   // show, or the raw value open in its place (one the leave check could not
   // write back stays open).
   function focusText(): void {
      nav.focus()
   }

   // Whether going now would lose text: the document differs from what the
   // editor first loaded (a merged text loaded after a conflict holds the operator's
   // changes, so it counts).
   function edited(): boolean {
      return current() !== loaded
   }

   // An open value that differs from what it opened with is text too.
   function holds(): boolean {
      return !released && (applying || edited() || nav.pending())
   }

   // gone: the host left the page (disposed, or torn down with it), so an
   // outcome has nowhere to show.
   function gone(): boolean {
      return disposed || !host.isConnected
   }

   function leaveCheck(): Promise<boolean> {
      if (released) return Promise.resolve(true)
      if (applying) return Promise.resolve(false)
      // An open value is written back first, so the question sees it; one that
      // cannot be written stays open, and the question is asked.
      if (nav.closeValues() && !edited()) return Promise.resolve(true)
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

   // showErrors lists the errors of posted, the text a Review or an Apply
   // sent, which is the document as they arrive.
   function showErrors(lines: ErrLine[], posted = ""): void {
      errList.replaceChildren(
         ...lines.map((l) => {
            if (l.line <= 0) return h("li", {}, l.message)
            const link = h("button", { class: "srr-config-line", type: "button" }, `line ${l.line}`)
            const go = ed.anchor(l.line)
            // An open value is left first (written back, or kept with its message).
            link.addEventListener("click", () => {
               if (nav.closeValues()) go(ed.text() === posted)
            })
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
      check.pause(false)
      focusText()
   }

   async function review(): Promise<void> {
      // An open value is written back first; one that cannot be stays open with
      // its message, and nothing is posted.
      if (!nav.closeValues()) return
      const req = { base, yaml: current() }
      reviewBtn.disabled = true
      ed.setReadOnly(true) // the list shown is this text's
      check.pause(true) // until the list goes, or the errors come back to the text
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
         ed.setReadOnly(false)
         check.pause(!reviewPane.hidden)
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
            ed.openNotes((t) => CONFLICT_NOTE.test(t))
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
         if (refused(e, err) && !gone()) {
            // The outcome is unknown: the list on show may already be written,
            // or be written by the apply still running, so no Apply is offered
            // on it. Reload shows what the store holds (the text, if edited,
            // is asked about first, as leaving always is).
            const reload = h("button", { class: "btn primary" }, "Reload configuration")
            reload.addEventListener("click", () => {
               void leaveCheck().then((ok) => {
                  if (!ok) return
                  release()
                  o.reload()
               })
            })
            applyBtn.replaceWith(reload)
            reload.focus() // the pressed Apply left the page
         }
         return
      }
      applying = false
      release()
      o.applied()
      await settle(`Applied ${counted(r.deleted + r.applied, "change", "changes")}`)
   }

   // refused shows why an apply stopped: the new list (a 409 with
   // changes: the store moved), the errors at their lines in the text (400),
   // or the failure's sentence with the list kept, to retry (a busy store's
   // 409, which has no changes, a 500, any other). Whatever stopped it, the
   // deletions that ran before stand: named, and the reader refreshed (a
   // failed re-read leaves the line saying what happened). It answers whether
   // the outcome is unknown: no answer of drr's own (a network failure,
   // LONG_TIMEOUT_MS, a proxy's non-JSON 5xx, a 2xx that could not be read).
   // The server runs the apply on to its end without its client
   // (postConfigApply), so then it may still be running, have finished or have
   // stopped part way, and nothing here knows which. The reader and overview
   // are refreshed in case it landed, and the caller offers a reload in place
   // of Apply: pressing Apply again would plan the old list against a store
   // that may already hold it (an empty list, or errors blaming a feed the
   // apply itself added), and while the first apply runs it could run the old
   // list a second time beside it.
   function refused(e: unknown, err: HTMLElement): boolean {
      const body = errorBody(e)
      const deleted = isRecord(body) && Array.isArray(body.deleted) ? body.deleted.map(String) : []
      if (deleted.length > 0) {
         showDeleted(deleted)
         mutated().catch(() => {})
      }
      const status = e instanceof ApiError ? e.status : 0
      if (outcomeUnknown(e)) {
         mutated().catch(() => {})
         const why = errText(e)
         if (gone()) notice.show(`${NO_ANSWER} Reopen Configuration to see what the store holds. (${why})`)
         else err.textContent = `${NO_ANSWER} Reload the configuration to see what the store holds. (${why})`
         return true
      }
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
         return false
      }
      if (status === 409 && isPlanView(body)) showList(body, true)
      else if (status === 400 && isErrorsView(body)) {
         showErrors(errorLines(e), reviewed.yaml)
         editing()
      } else err.textContent = errText(e)
      return false
   }
}

// NO_ANSWER is what an apply with no answer of drr's own says: what is known.
// The caller adds where to look.
const NO_ANSWER =
   "No answer from the server: the apply may still be running, may have finished, or may have stopped part way."

// outcomeUnknown is whether e is no verdict of drr's on the apply: nothing
// arrived (network, timeout), a 5xx whose body is not drr's JSON (a reverse
// proxy's 502 or 504, whose timeout is shorter than a large deletion), or a
// 2xx the client failed to read (the apply landed, its answer did not).
function outcomeUnknown(e: unknown): boolean {
   if (!(e instanceof ApiError) || e.kind === "session") return false
   if (e.kind === "network" || e.kind === "timeout") return true
   if (e.status >= 200 && e.status < 300) return true
   return e.kind === "http" && e.status >= 500 && e.body === undefined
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

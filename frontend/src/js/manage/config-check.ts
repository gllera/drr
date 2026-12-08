// manage/config-check.ts — the configuration editor's live check (D214): while the
// operator edits, the text is checked by the server, as Review checks it, and the errors' lines are
// marked in the editor, so a mistake shows while typing and not only after Review.
//
// When: 800 ms after the last change (ed.onChange: an edit, an undo, a redo, a replace, a load),
// when the text differs from the opened document and from the last text checked, the check held by
// no Review or Apply (pause), and the editor on the page. One check at a time: a text whose pause
// ends while one is in flight waits for its answer, a newer one replacing it, and is posted then
// (or at the end of its own pause, if a change came since). A text back to the opened document
// clears the status and the marks at once and checks nothing.
//
// What: the text and the editor's base posted to the review route (POST /api/config/plan, through
// post), which is read-only and calls no paid API; Review and Apply are unchanged and stay the gate.
// The answer is read as Review reads it: a plan (200) has no errors, its changes counted, or
// conflicts; a 400 lists the errors, each at its 1-based line of the text posted (0: no line known),
// or is one error, its message alone; anything else is no check (offline, the session expired, the
// store busy: the route's 409, a timeout, another failure's sentence).
//
// Stale answers: a check held (pause(true): a Review or an Apply starts, or the review pane shows)
// or whose text went back to the opened one is dropped, its answer, whenever it lands, setting
// nothing; the newer text is posted without waiting for it. Only the newest check's answer is shown.
//
// Marks: a check tracks every line of the text it posts (ed.track), so its answer's lines map to
// where those lines are now, whatever was edited during the flight. Its answer keeps the lines its
// errors name and releases the others; a check dropped or failed releases them all, and an answer
// releases those of the errors it replaces, so the edits stop paying for them at once. An error at
// a line past the posted text's last line marks that last line; one at line 0 is listed only. The
// marks go to the paint (setMarks: 0-based lines) and follow their lines through every later change,
// undo and redo included, until the next answer replaces them; a marked line deleted takes its mark
// with it (the paint is told only when a mark moves). A failed check keeps the marks found before it.
//
// The status line (el), left of Review: empty, `Checking…`, `No errors · 3 changes` (`1 change`,
// or `No errors` for a plan with nothing to apply), `2 errors` (`1 error`), a button that lists the
// errors above the text (listErrors: config.ts's showErrors, the `line N` links Review's errors
// have, at the lines' places now, a deleted line's error without one, with the text posted, so a
// link selects its line only while the text is still that one; a list it opened is a snapshot,
// never drawn again by an answer, and the first change after it clears it, once, so it never
// names a fixed error beside a newer status; a Review lists its own there), `Conflicts with
// changes made elsewhere: Review to resolve`, or `Not checked: <reason>`. Its text changes only
// when the state or the count does: an edit or a mark moving writes nothing to it, and a state is
// written once, not again while it holds. It is no live region: only a change in the error count
// is announced (the assists design), by a visually hidden p.srr-config-announce[aria-live=polite] in the
// editor beside its own description, which says `N errors`, `1 error` or `No errors` (an answer
// with none, conflicts included, or the text back to the opened one after errors) when the count
// differs from the one it said last; never `Checking…`, the change count or a check that failed.
//
// The module names no member of the document: what an error says is the server's.
//
// errorLines(e) reads a refused plan's or apply's errors for Review and Apply (config.ts) as for the
// check: a 400's list, each at its 1-based line (0: none), or the failure's one sentence at line 0. The
// status line's counts and the change list's are worded by the same counted().

import { ApiError } from "../api"
import { errText } from "./api"
import type { FoldEditor, Tracked } from "./config-editor"
import type { Mark, Paint } from "./config-paint"
import { h } from "./kit"
import type { ConfigError, ConfigErrorsView, ConfigPlanView } from "./types"

export interface CheckOpts {
   ed: FoldEditor
   paint: Paint
   base: () => string // the document the text was edited from, as Review posts it
   opened: string // the text the editor opened: never checked
   post: (req: { base: string; yaml: string }) => Promise<ConfigPlanView>
   listErrors: (lines: ConfigError[], posted: string) => void // config.ts's showErrors
}

export interface LiveCheck {
   el: HTMLElement // the status line
   pause(on: boolean): void // hold the check (a Review or an Apply in flight, the review pane shown)
   dispose(): void
}

const DELAY_MS = 800

// The status line's states.
type State = "" | "checking" | "ok" | "errors" | "conflicts" | "failed"

// An error of the answer shown, its line followed: at.line() is its 0-based line now, -1 once
// deleted; null for an error with no line.
interface Found {
   message: string
   at: Tracked | null
}

// The check in flight: its text, and each of its lines followed.
interface Flight {
   text: string
   lines: Tracked[]
}

const releaseAll = (ts: Iterable<Tracked | null>): void => {
   for (const t of ts) t?.release()
}

export function liveCheck(o: CheckOpts): LiveCheck {
   const { ed, paint, opened } = o
   const btn = h("button", { class: "srr-config-status-errors", type: "button" })
   const el = h("div", { class: "srr-config-status" })
   // The error count, for a screen reader: visually hidden, beside the editor's own description.
   const region = h("p", { class: "srr-config-announce", "aria-live": "polite" })
   ed.el.append(region)
   // The count it says (null: none said yet).
   let saidCount: number | null = null
   let state: State = ""
   let shownText = ""
   // The answer shown: its status; the text it was for (null: none, or the check failed, so the
   // next pause checks again); its errors, and the text they were found in (kept by a failure).
   let answered: [State, string] = ["", ""]
   let checkedText: string | null = null
   let found: Found[] = []
   let posted = ""
   // The marks the paint holds.
   let marked: Mark[] = []
   let flight: Flight | null = null
   let timer: ReturnType<typeof setTimeout> | null = null
   // A pause ended while a check was in flight: post the newest text once it answers.
   let waiting = false
   // The errors listed above the text are the button's: the next change clears them.
   let listing = false
   let held = false
   let disposed = false

   btn.addEventListener("click", () => {
      listing = true
      o.listErrors(shownErrors(), posted)
   })
   const off = ed.onChange(changed)

   return {
      el,
      pause(on: boolean): void {
         if (disposed || on === held) return
         held = on
         if (on) {
            // A Review lists its own errors there now.
            listing = false
            stopTimer()
            abandon()
         } else schedule()
      },
      dispose(): void {
         disposed = true
         off()
         stopTimer()
         releaseAll(flight?.lines ?? [])
         flight = null
         drop()
         region.remove()
      },
   }

   function show(s: State, text: string): void {
      if (s === state && text === shownText) return
      state = s
      shownText = text
      if (s === "errors") {
         btn.textContent = text
         if (btn.parentNode !== el || el.childNodes.length !== 1) el.replaceChildren(btn)
      } else el.textContent = text
   }

   function stopTimer(): void {
      if (timer !== null) clearTimeout(timer)
      timer = null
   }

   // The check in flight is dropped: its answer will set nothing, and the status shows the last
   // answer's again.
   function abandon(): void {
      waiting = false
      if (flight === null) return
      releaseAll(flight.lines)
      flight = null
      show(...answered)
   }

   // The marks of the answer shown, at their lines now; the paint is told when they moved.
   function remark(): void {
      const now: Mark[] = []
      for (const f of found) {
         const line = f.at?.line() ?? -1
         if (line >= 0) now.push({ line, message: f.message })
      }
      if (
         now.length === marked.length &&
         now.every((m, i) => m.line === marked[i].line && m.message === marked[i].message)
      )
         return
      marked = now
      paint.setMarks(now)
   }

   // The errors of the answer shown, as listErrors lists them: each at its 1-based line now, 0 for
   // one with no line or whose line was deleted.
   function shownErrors(): ConfigError[] {
      return found.map((f) => ({ line: (f.at?.line() ?? -1) + 1, message: f.message }))
   }

   function changed(): void {
      if (disposed) return
      unlist()
      remark()
      stopTimer()
      if (ed.text() === opened) {
         // Nothing to check: the store's own document.
         answered = ["", ""]
         checkedText = null
         drop()
         abandon()
         remark()
         show(...answered)
         if (saidCount !== null) say(0)
         return
      }
      schedule()
   }

   function schedule(): void {
      stopTimer()
      if (held || disposed) return
      const t = ed.text()
      if (t === opened || t === checkedText) return
      timer = setTimeout(due, DELAY_MS)
   }

   function due(): void {
      timer = null
      if (held || disposed || !ed.el.isConnected) return
      const t = ed.text()
      if (t === opened || t === checkedText || t === flight?.text) return
      if (flight !== null) {
         waiting = true
         return
      }
      send(t)
   }

   function send(text: string): void {
      let n = 1
      for (let i = text.indexOf("\n"); i >= 0; i = text.indexOf("\n", i + 1)) n++
      const f: Flight = { text, lines: Array.from({ length: n }, (_, i) => ed.track(i)) }
      flight = f
      show("checking", "Checking…")
      o.post({ base: o.base(), yaml: text }).then(
         (p) => land(f, () => planned(f, p)),
         (e: unknown) => land(f, () => refused(f, e)),
      )
   }

   // An answer landed: shown if its check is still the newest, then the waiting text posted.
   function land(f: Flight, take: () => void): void {
      if (disposed || flight !== f) return
      flight = null
      take()
      if (waiting) {
         waiting = false
         if (timer === null) due()
      }
   }

   function planned(f: Flight, p: ConfigPlanView): void {
      const n = p.changes.length
      // A plan, conflicts or not, is a text with no errors.
      if ((p.conflicts?.length ?? 0) > 0)
         answer(f, ["conflicts", "Conflicts with changes made elsewhere: Review to resolve"], [])
      else answer(f, ["ok", n === 0 ? "No errors" : `No errors · ${counted(n, "change", "changes")}`], [])
      say(0)
   }

   function refused(f: Flight, e: unknown): void {
      const errs = invalid(e)
      if (errs !== null) {
         answer(f, ["errors", counted(errs.length, "error", "errors")], errs)
         say(errs.length)
         return
      }
      // No check: the marks found before stay, and the text is checked again after its next change.
      releaseAll(f.lines)
      answered = ["failed", `Not checked: ${reason(e)}`]
      checkedText = null
      show(...answered)
   }

   // An answer for f's text: its status, and its errors marked at their lines now (a line past the
   // text's last: the last line).
   function answer(f: Flight, status: [State, string], errs: ConfigError[]): void {
      answered = status
      checkedText = posted = f.text
      const last = f.lines.length
      drop()
      found = errs.map((x) => ({
         message: x.message,
         at: Number.isInteger(x.line) && x.line > 0 ? f.lines[Math.min(x.line, last) - 1] : null,
      }))
      const named = new Set(found.map((x) => x.at))
      releaseAll(f.lines.filter((t) => !named.has(t)))
      remark()
      show(...answered)
   }

   // The region says the error count when it differs from the one it said last.
   function say(n: number): void {
      if (n === saidCount) return
      saidCount = n
      region.textContent = n === 0 ? "No errors" : counted(n, "error", "errors")
   }

   // The errors shown go, their lines no longer followed.
   function drop(): void {
      releaseAll(found.map((x) => x.at))
      found = []
   }

   // A list the button opened goes, once: the text it was listed for changed.
   function unlist(): void {
      if (!listing) return
      listing = false
      o.listErrors([], "")
   }
}

// The errors of a refused check, or null when it is no answer on the text: a 400's, as Review lists them.
function invalid(e: unknown): ConfigError[] | null {
   return e instanceof ApiError && e.kind === "http" && e.status === 400 ? errorLines(e) : null
}

// A failed plan's or apply's errors, each with its line (a message alone at line 0), or the failure's one
// sentence. The body is the server's JSON, read as such: a line that is no number is 0.
export function errorLines(e: unknown): ConfigError[] {
   const body = errorBody(e)
   if (isErrorsView(body) && body.errors.length > 0)
      return body.errors.map((x: { line?: unknown; message?: unknown }) => ({
         line: typeof x.line === "number" ? x.line : 0,
         message: String(x.message ?? ""),
      }))
   return [{ line: 0, message: errText(e) }]
}

// A non-2xx answer's JSON body (api.ts keeps it on the error), else undefined.
export function errorBody(e: unknown): unknown {
   return e instanceof ApiError && e.kind === "http" ? e.body : undefined
}

export function isRecord(b: unknown): b is Record<string, unknown> {
   return typeof b === "object" && b !== null && !Array.isArray(b)
}

export function isErrorsView(b: unknown): b is ConfigErrorsView {
   return isRecord(b) && Array.isArray(b.errors)
}

// Why a check got no answer on the text.
function reason(e: unknown): string {
   if (e instanceof ApiError) {
      if (e.kind === "network") return "offline"
      if (e.kind === "session") return "session expired"
      if (e.kind === "timeout") return "no answer"
      if (e.kind === "http" && e.status === 409) return "store busy"
   }
   return errText(e)
}

// n with digit groups, then one or many.
export function counted(n: number, one: string, many: string): string {
   return n === 1 ? `1 ${one}` : `${groupDigits(n)} ${many}`
}

// n with its digits in groups of three: 1,234.
export function groupDigits(n: number): string {
   return n.toLocaleString("en-US")
}

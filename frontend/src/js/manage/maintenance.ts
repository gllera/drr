// manage/maintenance.ts — the Maintenance panels (admin-integration design
// §4.5), exported as builders for Settings › Store & data (D206).
// Six panels: Fetch (the per-feed log over the one "Fetch all" runner,
// manage/fetch.ts), OPML (the import review sheet and the two export
// downloads), Duplicate window (the store-wide dedup horizon, which a feed's
// own Duplicate window overrides), Generation (read-only, D26), Store check (D25,
// read-only: the repair is the operator's `drr store check --repair`) and
// About (the server's version from the overview, the reader's from the build). Opened lazily on the overview
// snapshot; never redrawn in place, which would wipe the streamed logs. This
// module writes no model atom: the import's apply ends in saveDialog's
// mutated(), the fetch cycle's refresh is the runner's.

import { VERSION } from "../base"
import { ApiError, apiRequest } from "../api"
import { errText, mapi, LONG_TIMEOUT_MS } from "./api"
import { fetchAll, fetchAllCancel, fetchAllEnded, fetchAllQueued, fetchAllRunning } from "./fetch"
import { appendRecipeOptions, dialogRow, h, notice, openDialog, saveDialog } from "./kit"
import { loadOverview, overview } from "./overview"
import type { ImportDryRun, ImportFeed, InspectResult, OverviewView } from "./types"

// The two export downloads are the one navigation a management surface makes
// (Global Constraints: an effect never navigates). Behind a wrapper so a test
// can spy on it — jsdom's location.assign is not stubbable.
export const nav = { assign: (u: string) => location.assign(u) }

export function panel(title: string, ...kids: Node[]): HTMLElement {
   return h("section", { class: "panel" }, h("h3", {}, title), ...kids)
}

// Fetch always covers every feed. The cycle runs under the server's fetch
// loop, not the request (D104): Cancel only stops this stream, and the
// cycle runs on, committing, to its end; one started after a Cancel waits on
// the server for the cycle still running, then runs its own. One runner at a
// time: a second "Fetch all" while a stream is read is refused in place.
// stop() (the section left) is not a Cancel: the panel writes nothing more,
// but the stream is still read to its end, so "a cycle is running" holds for
// as long as the server's does, and a visit back at Store & data's `fetch`
// says so instead of queueing a second cycle behind it (D206). A
// panel drawn while a cycle runs says so (its log is the old panel's, not
// shown), can Cancel it through the runner's own controller, and offers Fetch
// all once that cycle has ended.
export interface FetchPanel {
   el: HTMLElement
   log: HTMLElement
   // The button's own action: one run, or "a fetch is already running" and nothing started.
   run(): Promise<void>
   // Write nothing more (the stream is read on to its end, silently).
   stop(): void
}

const IDLE_TEXT = "Idle — press Fetch all to stream the fetch log."
const ELSEWHERE_TEXT = "A fetch is running (started earlier); its log is not shown here."
// What a cancel left, as far as the client knows. Cancel only stops watching
// (D104), and the server's cycle runs on; but a request still queued behind
// another cycle is bounded by the request, so it may have been dropped.
const stoppedText = (queued: boolean): string =>
   queued
      ? "stopped watching. The fetch was queued behind another cycle: that cycle runs on to its end, and this one only if it had already started."
      : "stopped watching: a cycle that had started runs on to its end on the server."

export function fetchPanel(): FetchPanel {
   const log = h("pre", {
      class: "log",
      "data-placeholder": fetchAllRunning() ? ELSEWHERE_TEXT : IDLE_TEXT,
   })
   let stopped = false
   let watching = false
   let ownRun = false
   // Set by the one Cancel listener while watching: whether the request was
   // still queued at the click (null: not cancelled).
   let cancelledQueued: boolean | null = null
   const write = (line: string): void => {
      if (!stopped) log.textContent += line + "\n"
   }
   // Cancel works on the runner's stream, so it serves the panel that started
   // it and one watching a cycle another panel started alike.
   const cancelBtn = h(
      "button",
      {
         class: "btn",
         hidden: !fetchAllRunning(),
         onclick: () => {
            if (watching) cancelledQueued ??= fetchAllQueued()
            fetchAllCancel()
         },
      },
      "Cancel",
   )
   const fetchBtn = h("button", { class: "btn primary", disabled: fetchAllRunning(), onclick: run }, "Fetch all")

   // watch is the state of a panel over a cycle it did not start (drawn while
   // one runs, or asked to run while one does: Feeds' "Fetch all…"): the
   // placeholder says so, Cancel is there, and the end brings it back to idle.
   function watch(): void {
      if (watching) return
      watching = true
      log.textContent = ""
      log.setAttribute("data-placeholder", ELSEWHERE_TEXT)
      fetchBtn.disabled = true
      cancelBtn.hidden = false
      cancelledQueued = null
      void fetchAllEnded().then(() => {
         watching = false
         if (stopped || fetchAllRunning()) return
         log.setAttribute("data-placeholder", IDLE_TEXT)
         if (cancelledQueued !== null) write(stoppedText(cancelledQueued))
         cancelBtn.hidden = true
         fetchBtn.disabled = false
      })
   }

   async function run(): Promise<void> {
      // This panel's own cycle is in progress (a repeated link to Fetch): its
      // live log stands.
      if (ownRun) return
      if (fetchAllRunning()) {
         watch()
         return
      }
      log.textContent = ""
      fetchBtn.disabled = true
      cancelBtn.hidden = false
      ownRun = true
      try {
         const r = await fetchAll({
            onFeed: (p) => write(`#${p.id} ${p.title}: ${p.error ? "ERROR " + p.error : p.new + " new"}`),
         })
         write(r.error === "" ? "done." : r.error === "cancelled" ? stoppedText(r.queued) : "stream error: " + r.error)
      } catch (e) {
         // A pre-stream failure: the lock's 409, an expired session; a Cancel
         // before the stream opened is an abort.
         write(e instanceof ApiError && e.kind === "abort" ? stoppedText(false) : errText(e))
      } finally {
         ownRun = false
         fetchBtn.disabled = false
         cancelBtn.hidden = true
      }
   }
   if (fetchAllRunning()) watch()
   return {
      el: panel("Fetch", h("div", { class: "toolbar" }, fetchBtn, cancelBtn), log),
      log,
      run,
      stop: () => {
         stopped = true
      },
   }
}

// OPML — the feed set as a portable document. Import is a two-step flow: a dry
// run first, then the review sheet. Export has two shapes: OPML 2.0 (the feed
// set) and the lossless whole-configuration JSON document.
export function opmlPanel(): HTMLElement {
   const importInput = h("input", {
      type: "file",
      hidden: true,
      accept: ".opml,.xml,text/xml",
      onchange: async (e: Event) => {
         const input = e.target as HTMLInputElement
         const file = input.files?.[0]
         input.value = ""
         if (!file) return
         notice.show("Resolving OPML feeds…")
         try {
            const xml = await file.text()
            const dry = await mapi<ImportDryRun>("POST", "/api/import?dry_run=1", xml, "application/xml", {
               timeoutMs: LONG_TIMEOUT_MS,
            })
            await openImportReview(dry)
         } catch (err) {
            notice.show(errText(err))
         }
      },
   })
   return panel(
      "OPML",
      h(
         "div",
         { class: "toolbar" },
         h("button", { class: "btn", onclick: () => importInput.click() }, "Import OPML"),
         importInput,
         h("button", { class: "btn", onclick: () => nav.assign("/api/export") }, "Export OPML"),
         h("button", { class: "btn", onclick: () => nav.assign("/api/export?format=json") }, "Export config (JSON)"),
      ),
      h(
         "p",
         { class: "hint" },
         "Import opens a review sheet — pick and edit each feed before anything is written. Export OPML downloads every feed as OPML 2.0; Export config downloads the lossless whole-configuration JSON.",
      ),
   )
}

// No `on` flag: the checkbox IS the state. A mirrored boolean meant two
// sources of truth for one control, and a future row affordance that wrote
// only one would import the wrong set with nothing failing loudly — the count
// readout would just disagree with the boxes.
interface ImportRow {
   known: boolean
   duplicate: boolean
   url: string
   error: string
   check: HTMLInputElement
   title: HTMLInputElement
   tag: HTMLInputElement
   recipe: HTMLSelectElement
   el?: HTMLElement
}

// openImportReview is the OPML review sheet, stacked over Maintenance: every
// OPML feed is an editable row — include-checkbox, title, tag, recipe — so the
// operator prunes and adjusts the set before anything is written. A subscribed
// URL starts unchecked; an unresolvable one is a row too (a different recipe
// may resolve it), unchecked with its error inline, and so is a duplicate (an
// entry resolving to the feed an earlier entry brings in), labelled as such
// rather than as unresolved. Import commits the checked rows via
// /api/feeds/apply. The snapshot may have been dropped by a fetch cycle since
// the dialog opened; it is re-read then.
async function openImportReview(dry: ImportDryRun): Promise<void> {
   const ov = overview() ?? (await loadOverview())
   const subscribed = new Set(ov.feeds.map((f) => f.url))
   const err = h("div", { class: "formerr" })
   const counts = h("div", { class: "count" })
   const master = h("input", { type: "checkbox" })
   const importBtn = h("button", { class: "btn primary" }, "Import")

   const rows: ImportRow[] = [...(dry.feeds || []), ...(dry.skipped || [])].map((f: ImportFeed) => {
      const known = subscribed.has(f.url)
      const recipe = h("select", { class: "imp-recipe" }, h("option", { value: "" }, "default"))
      appendRecipeOptions(recipe, f.recipe || "", ov.recipes)
      return {
         known,
         duplicate: !!f.duplicate,
         url: f.url,
         error: f.error || "",
         check: h("input", { type: "checkbox", checked: !known && !f.error }),
         title: h("input", { class: "imp-title", value: f.title || "", placeholder: "title (required)" }),
         tag: h("input", { class: "imp-tag", value: f.tag || "", placeholder: "tag" }),
         recipe,
      }
   })

   // The chosen rows, read off the checkboxes themselves.
   const chosen = (): ImportRow[] => rows.filter((r) => r.check.checked)

   function syncHeader(): void {
      const n = chosen().length
      const unres = rows.filter((r) => r.error && !r.duplicate).length
      const dups = rows.filter((r) => r.duplicate).length
      counts.textContent =
         `${n} of ${rows.length} selected` +
         (unres ? ` · ${unres} unresolved` : "") +
         (dups ? ` · ${dups} duplicate${dups === 1 ? "" : "s"}` : "")
      importBtn.textContent = n ? `Import ${n} feed${n === 1 ? "" : "s"}` : "Import"
      importBtn.disabled = n === 0
      master.checked = n > 0 && n === rows.length
      master.indeterminate = n > 0 && n < rows.length
   }

   const list = h("div", { class: "import-review" })
   for (const r of rows) {
      r.el = h(
         "div",
         { class: "import-row" + (r.check.checked ? "" : " off") },
         r.check,
         r.title,
         r.tag,
         r.recipe,
         h(
            "div",
            { class: "import-url" },
            r.known ? h("span", { class: "dup" }, "subscribed") : "",
            r.duplicate
               ? h("span", { class: "dup" }, "duplicate")
               : r.error
                 ? h("span", { class: "unres" }, "unresolved")
                 : "",
            h("span", { class: "muted" }, r.url + (r.error ? " — " + r.error : "")),
         ),
      )
      r.check.addEventListener("change", () => {
         r.el!.classList.toggle("off", !r.check.checked)
         syncHeader()
      })
      list.append(r.el)
   }
   master.addEventListener("change", () => {
      for (const r of rows) {
         r.check.checked = master.checked
         r.el!.classList.toggle("off", !r.check.checked)
      }
      syncHeader()
   })

   const kids: Node[] = [h("h3", {}, "Import OPML"), counts]
   if (rows.length) kids.push(h("label", { class: "check" }, master, "select all"), list)
   else kids.push(h("div", { class: "muted" }, "Nothing to import."))
   syncHeader()
   kids.push(err)
   const dlg = openDialog("import-dialog srr-mdlg-lg", ...kids)
   dlg.append(dialogRow(dlg, importBtn, null))

   importBtn.addEventListener("click", async () => {
      const sel = chosen()
      const blank = sel.find((r) => !r.title.value.trim())
      if (blank) {
         err.textContent = "every selected feed needs a title"
         blank.title.focus()
         return
      }
      const body = sel.map((r) => ({
         title: r.title.value.trim(),
         url: r.url,
         tag: r.tag.value.trim(),
         recipe: r.recipe.value,
      }))
      importBtn.disabled = true
      try {
         await saveDialog(
            dlg,
            err,
            () => mapi("POST", "/api/feeds/apply", body),
            `Imported ${body.length} feed${body.length === 1 ? "" : "s"}`,
            `the ${body.length} feed${body.length === 1 ? "" : "s"} to import`,
         )
      } finally {
         importBtn.disabled = false
      }
   })
}

// Duplicate window — the store-wide default dedup horizon (the fallback for
// feeds whose own Duplicate window, the feed editor's field, is 0). No off switch
// here (min 0, 0 resets to default).
export function dedupPanel(ov: OverviewView): HTMLElement {
   const dedupIn = h("input", {
      class: "dedup-in",
      type: "number",
      min: "0",
      max: "36500",
      step: "1",
      value: String(ov.dedup_days || ""),
   })
   const dedupSave = h(
      "button",
      {
         class: "btn",
         onclick: async () => {
            const days = Math.max(0, Math.min(36500, Math.floor(Number(dedupIn.value) || 0)))
            dedupSave.disabled = true
            try {
               const r = await mapi<{ dedup_days: number }>("PUT", "/api/dedup", { days })
               const snap = overview()
               if (snap) snap.dedup_days = r.dedup_days
               dedupIn.value = String(r.dedup_days) // re-show the effective default after a 0 reset
               notice.show("Duplicate window set to " + r.dedup_days + " days")
            } catch (e) {
               notice.show(errText(e))
            } finally {
               dedupSave.disabled = false
            }
         },
      },
      "Save",
   )
   return panel(
      "Duplicate window",
      h(
         "div",
         { class: "toolbar" },
         h("span", {}, "Store default"),
         h("div", { class: "inline-field" }, dedupIn, h("span", { class: "unit" }, "days")),
         dedupSave,
      ),
      h(
         "p",
         { class: "hint" },
         "Used by every feed whose own Duplicate window (in the feed editor) is 0 days. A feed's own Duplicate window overrides it: a positive number of days, or -1 to turn it off for that feed. 0 here resets to the built-in default.",
      ),
   )
}

// Store generation (read-only: the change counter, D26).
export function generationPanel(ov: OverviewView): HTMLElement {
   return panel(
      "Generation",
      h("div", { class: "toolbar" }, h("span", { class: "gen-readout" }, "gen ", h("b", {}, String(ov.gen ?? 0)))),
      h(
         "p",
         { class: "hint" },
         "The store's change counter: it moves whenever articles are added or deleted, a feed is added, removed or renamed, or a watch rule changes.",
      ),
   )
}

// Store check (POST /api/store/check, D25): read-only, never repairs. A failure
// to run the check at all lands in the catch, like any other failure.
export function storeCheckPanel(): { el: HTMLElement; stop(): void } {
   let ctl: AbortController | null = null
   const out = h("pre", { class: "log", "data-placeholder": "No report yet — check the store." })
   const runCheck = async () => {
      ctl?.abort()
      const mine = (ctl = new AbortController())
      out.textContent = "running…"
      try {
         const r = (
            await apiRequest<InspectResult>("POST", "/api/store/check", undefined, {
               timeoutMs: LONG_TIMEOUT_MS,
               signal: mine.signal,
            })
         ).body as InspectResult
         if (mine.signal.aborted) return
         out.textContent = (r.ok ? "" : "FAILED: " + (r.error || "") + "\n\n") + r.report
      } catch (e) {
         if (!mine.signal.aborted) out.textContent = errText(e)
      }
   }
   return {
      el: panel(
         "Store check",
         h("div", { class: "toolbar" }, h("button", { class: "btn", onclick: runCheck }, "Check store")),
         out,
      ),
      stop: () => ctl?.abort(),
   }
}

// About: the server's version (the overview's) beside the reader's (the
// build's label) — the pair a bug report wants.
export function aboutPanel(ov: OverviewView): HTMLElement {
   return panel(
      "About",
      h(
         "div",
         { class: "toolbar" },
         h("span", { class: "gen-readout" }, "server ", h("b", {}, ov.version)),
         h("span", { class: "gen-readout" }, "reader ", h("b", {}, VERSION)),
      ),
   )
}

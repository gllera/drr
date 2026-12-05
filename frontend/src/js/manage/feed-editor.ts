// manage/feed-editor.ts — the feed editor, which is the one feed card (D82):
// admin's add / edit feed modal (admin/feeds.ts's openFeedModal) over the
// kit. buildFeedEditor builds it as an element its host shows: Settings ›
// Feeds draws it in place of its list (settings/feeds.ts, D206),
// and openFeedEditor, with its editFeed / addFeed doors from the picker's
// Manage face, opens it as a native <dialog> above the picker
// (admin-integration design §4.1, §4.6) until those doors go. The tag chips
// ("untagged", the vocabulary, a bare "+" chip named "New tag" opening the
// name box) and the recipe chips come from the overview snapshot, which the
// host reads first; the save is a full-replace PUT / POST through saveDialog,
// so every override rides the body; Delete confirms first; Preview opens the
// sandboxed preview above the editor. Cancel, a landed Save and a confirmed
// Delete leave the editor through the host's `leave`. In edit mode the card's
// head carries the status block and the content line built by feed-health.ts
// from the resident state's feed, and "Fetch now" sits in the footer; the
// host's dispose (the dialog's close, the section moving on) aborts a fetch
// in flight. Nothing here writes a model atom: a saved mutation ends in
// overview.mutated(), which asks the reader for a refresh — how the picker
// and the Feeds section learn of a renamed or added feed.

import * as data from "../data"
import { errText, mapi, PROBE_TIMEOUT_MS } from "./api"
import { buildFeedContent, buildFeedHealth } from "./feed-health"
import {
   closeDialog,
   confirmDelete,
   dialogRow,
   h,
   loadOverviewOrNotice,
   notice,
   openDialog,
   recipeNames,
   saveDialog,
   splitScopes,
   stepsEditor,
} from "./kit"
import { feedView, overview } from "./overview"
import { openPreviewDialog } from "./preview"
import type { FeedListView, ResolveResult } from "./types"

// deleteConfirmQuestion is the delete dialog's question. Deleting a feed
// deletes every article it stored, ★ Saved ones included (spec §3.5), so the
// question says how many of each.
export function deleteConfirmQuestion(f: FeedListView): string {
   const n = f.total.toLocaleString()
   const arts = f.total === 1 ? "article" : "articles"
   const saved = f.saved > 0 ? ` (${f.saved.toLocaleString()} ★ Saved)` : ""
   return `Delete feed "${f.title}" and its ${n} stored ${arts}${saved}?`
}

function deleteFeed(f: FeedListView, from: () => void): Promise<boolean> {
   return confirmDelete(deleteConfirmQuestion(f), `/api/feeds/${f.id}`, "Deleted " + f.title, from)
}

// The editable fields, with the defaults an add starts from.
interface FeedFields {
   title: string
   url: string
   tag?: string
   recipe?: string
   ingest?: string
   pipe?: string[]
   secrets?: string[]
   no_title?: boolean
   expire_days?: number
   dedup_days?: number
   dedup_title?: boolean
   check_minutes?: number
   summarize?: boolean
}

// checkLabel names a "Check at most every" gap for its chip: whole hours as
// `N h`, anything else in minutes (D135).
export function checkLabel(min: number): string {
   return min % 60 === 0 ? `${min / 60} h` : `${min} min`
}

// A single-choice chip group drawn into `box`: one `chip <cls>` button per
// option, exactly one always active (aria-pressed). Picking another redraws
// the group, then runs `onPick`. The options are read per draw, so a list that
// depends on the value (the check chips' extra one) follows it. Answers the
// current value.
function choiceChips<T>(
   box: HTMLElement,
   cls: string,
   initial: T,
   options: (cur: T) => readonly T[],
   label: (o: T) => string,
   onPick: () => void,
): () => T {
   let cur = initial
   const draw = (): void => {
      box.replaceChildren()
      for (const o of options(cur)) {
         const active = cur === o
         box.append(
            h(
               "button",
               {
                  type: "button",
                  class: `chip ${cls}` + (active ? " active" : ""),
                  "aria-pressed": active ? "true" : "false",
                  onclick: () => {
                     if (cur === o) return
                     cur = o
                     draw()
                     onPick()
                  },
               },
               label(o),
            ),
         )
      }
   }
   draw()
   return () => cur
}

// checkChip is the same gap as the Advanced fold's summary chip.
export function checkChip(min: number): string {
   return min % 60 === 0 ? `every ${min / 60}h` : `every ${min}m`
}

// The built editor: its element (div.feed-editor, the card's parts as its
// children), focus() for its first field, and dispose(), which its host calls
// however the editor goes: it aborts a "Fetch now" in flight.
export interface FeedEditor {
   el: HTMLElement
   focus(): void
   dispose(): void
}

// buildFeedEditor is both halves of feed CRUD. Add mode (f null) is URL-first:
// paste a site or feed URL and checkURL reads the wire's own label (POST
// /api/resolve). Edit mode keeps the familiar title-first order; the same
// probe runs on a repointed URL. Tags and recipes come from overview(), so
// the host loads the snapshot first. Field ids are admin's (f_title, f_url,
// f_tag, …). `leave` is the kit's Closer the form leaves by: Cancel, a landed
// Save and a confirmed Delete call it, once each (a Settings section's
// ctx.closer(), the dialog wrapper's close). `onSaved`, when given, hears the
// saved feed's id just before a Save leaves: an add learns its new id from
// the answer, so its host can find the new row (D206).
export function buildFeedEditor(f: FeedListView | null, leave: () => void, onSaved?: (id: number) => void): FeedEditor {
   const isEdit = f !== null
   const snap = overview()
   const tagNames = (snap?.tags ?? []).map((t) => t.tag).filter((t) => t !== "")
   const recipeList = recipeNames(snap?.recipes ?? {})
   const v: FeedFields = f ?? { title: "", url: "" }
   const title = h("input", { id: "f_title", value: v.title, placeholder: isEdit ? null : "auto-filled from the feed" })
   const url = h("input", { id: "f_url", value: v.url, placeholder: "https://example.com/ — site or feed URL" })
   // The tag is picked from chips: "untagged" first, then the existing
   // vocabulary, then a bare "+" (accessible name "New tag"), which opens the box for a name that
   // is not a chip yet (the box is hidden otherwise, so a chip tap never
   // writes into a field). `tagVal` is the truth the save reads; a feed whose
   // tag the snapshot does not list opens with the box up and that name in it.
   let tagVal = v.tag || ""
   let minting = tagVal !== "" && !tagNames.includes(tagVal)
   const tag = h("input", { id: "f_tag", value: minting ? tagVal : "", placeholder: "new tag name", hidden: !minting })
   const tagChips = h("div", { class: "tag-chips", role: "group", "aria-label": "Tag" })
   function drawTagChips(): void {
      tagChips.replaceChildren()
      const chip = (label: string, active: boolean, cls: string, onclick: () => void, name?: string) =>
         h(
            "button",
            {
               type: "button",
               class: `chip choice${cls}${active ? " active" : ""}`,
               "aria-pressed": String(active),
               "aria-label": name ?? null,
               title: name ?? null,
               onclick,
            },
            label,
         )
      const pick = (t: string) => () => {
         tagVal = t
         minting = false
         tag.hidden = true
         tag.value = ""
         drawTagChips()
      }
      tagChips.append(chip("untagged", !minting && tagVal === "", " none", pick("")))
      for (const t of tagNames) tagChips.append(chip(t, !minting && tagVal === t, "", pick(t)))
      tagChips.append(
         chip(
            "+",
            minting,
            " new",
            () => {
               if (minting) return
               minting = true
               tagVal = tag.value.trim()
               tag.hidden = false
               drawTagChips()
               tag.focus()
            },
            "New tag",
         ),
      )
   }
   drawTagChips()
   tag.addEventListener("input", () => {
      tagVal = tag.value.trim()
   })
   // Recipes are a closed set, so the picker is chips alone — one chip per
   // recipe, `default` first, exactly one always active. Picking one re-probes.
   const recipeChips = h("div", { class: "tag-chips" })
   const recipeVal = choiceChips(
      recipeChips,
      "recipe choice",
      v.recipe || "",
      () => ["", ...recipeList],
      (n) => n || "default",
      () => {
         if (url.value.trim()) void checkURL(true)
      },
   )
   // "Check at most every" (D135): 0 = drr decides, plus the presets. A
   // stored value that is no preset shows as one extra active chip until
   // another is picked, so an untouched save keeps it.
   const checkChips = h("div", { class: "tag-chips", role: "group", "aria-label": "Check at most every" })
   const presets = [0, 60, 360, 1440]
   const checkVal = choiceChips(
      checkChips,
      "choice check",
      v.check_minutes ?? 0,
      (cur) => (presets.includes(cur) ? presets : [...presets, cur]),
      (m) => (m === 0 ? "drr decides" : checkLabel(m)),
      () => drawAdvChips(),
   )
   // Feed-level {ingest, pipe} overrides: rarely used, but they must round-trip
   // — the save body is full-replace, so omitting them would wipe an override.
   const ingestIn = h("input", { id: "f_ingest", value: v.ingest || "", placeholder: "inherits the recipe's ingest" })
   const pipeSteps = [...(v.pipe || [])]
   const pipeBox = stepsEditor(pipeSteps, {
      placeholder: "#sanitize or a shell command",
      emptyNote: "using the recipe's pipe",
      hint: "Replaces the recipe's pipe. #default expands to it.",
   })
   // Feed-level secret-scope grant override (scope names from drr.yaml's
   // secrets section, comma-separated). Round-trips like ingest/pipe — the
   // save body is full-replace, so omitting it would wipe the grant.
   const secretsIn = h("input", {
      id: "f_secrets",
      value: (v.secrets || []).join(", "),
      placeholder: "inherits the recipe's grant",
   })
   const noTitle = h("input", { id: "f_notitle", type: "checkbox" })
   noTitle.checked = !!v.no_title
   const expire = h("input", {
      id: "f_expire",
      type: "number",
      min: "0",
      max: "36500",
      step: "1",
      value: v.expire_days ? String(v.expire_days) : "",
      placeholder: "0",
   })
   // Dedup pool overrides. dedup_days: 0 inherits the store default, a
   // positive N sets this feed's horizon, -1 disables the pool for it.
   const dedupDays = h("input", {
      id: "f_dedup",
      type: "number",
      min: "-1",
      max: "36500",
      step: "1",
      value: v.dedup_days ? String(v.dedup_days) : "",
      placeholder: "0",
   })
   const summarize = h("input", { id: "f_summarize", type: "checkbox" })
   summarize.checked = !!v.summarize // D156
   summarize.addEventListener("change", () => drawAdvChips())
   const dedupTitle = h("input", { id: "f_deduptitle", type: "checkbox" })
   dedupTitle.checked = !!v.dedup_title
   // Clamped; empty/NaN → 0 (inherit). Shared by save + the summary chips. The
   // two ranges differ deliberately (expiry has no "off" below zero).
   const expireVal = (): number => Math.max(0, Math.floor(Number(expire.value) || 0))
   const dedupVal = (): number => Math.max(-1, Math.min(36500, Math.floor(Number(dedupDays.value) || 0)))
   const err = h("div", { class: "formerr" })
   const status = h("div", { class: "resolve-status" })

   // checkURL probes the URL through the chosen recipe. Advisory only: a failed
   // probe reports in the status line but never blocks Save. Value-memoized.
   let probing = false
   let probed = ""
   async function checkURL(force: boolean): Promise<void> {
      const u = url.value.trim()
      if (!u || probing || (!force && u === probed)) return
      probing = true
      status.replaceChildren(h("span", { class: "muted" }, "reading feed…"))
      try {
         // The probe simulates the feed's own fetch, so it carries the feed-level
         // secret grant too (SEC5 is fail-closed: without it the server resolves
         // the RECIPE's grant alone and an external ingest needing its own
         // credentials probes as an auth failure). A POST with a JSON body, never
         // a query string: the probe runs the ingest it is handed, so serve
         // answers no GET of it.
         const r = await mapi<ResolveResult>(
            "POST",
            "/api/resolve",
            {
               url: u,
               recipe: recipeVal(),
               ingest: ingestIn.value.trim(),
               secrets: splitScopes(secretsIn.value),
            },
            undefined,
            { timeoutMs: PROBE_TIMEOUT_MS },
         )
         if (url.value.trim() !== u) return // field changed while probing — stale result
         if (r.url && r.url !== u) url.value = r.url // homepage → its discovered feed
         probed = url.value.trim()
         if (!title.value.trim() && r.title) title.value = r.title
         status.replaceChildren(
            h("i", { class: "dot green" }),
            h("span", {}, `${r.items} item${r.items === 1 ? "" : "s"}${r.title ? " · " + r.title : ""}`),
         )
      } catch (e) {
         if (url.value.trim() === u) {
            probed = u // a dead URL isn't re-hammered on every blur; Enter retries
            status.replaceChildren(h("span", { class: "bad" }, errText(e)))
         }
      } finally {
         probing = false
      }
   }
   url.addEventListener("change", () => void checkURL(false)) // blur with a modified value
   url.addEventListener("paste", () => setTimeout(() => void checkURL(false), 0)) // pasted value lands next tick
   url.addEventListener("keydown", (e: KeyboardEvent) => {
      if (e.key === "Enter") {
         e.preventDefault()
         void checkURL(true)
      }
   })
   ingestIn.addEventListener("change", () => {
      if (url.value.trim()) void checkURL(true)
   })
   // The grant decides what the probe can authenticate as, so editing it
   // re-probes like the ingest field does — FORCED, because checkURL's `probed`
   // memo is keyed on the URL alone and an unforced retry would no-op.
   secretsIn.addEventListener("change", () => {
      if (url.value.trim()) void checkURL(true)
   })

   const save = h(
      "button",
      {
         class: "btn primary",
         onclick: async () => {
            if (!url.value.trim()) {
               err.textContent = "a URL is required"
               url.focus()
               return
            }
            const body = {
               title: title.value.trim(),
               url: url.value.trim(),
               tag: tagVal,
               recipe: recipeVal(),
               ingest: ingestIn.value.trim(),
               pipe: pipeSteps.map((s) => s.trim()).filter(Boolean),
               secrets: splitScopes(secretsIn.value),
               no_title: noTitle.checked,
               expire_days: expireVal(),
               dedup_days: dedupVal(),
               dedup_title: dedupTitle.checked,
               check_minutes: checkVal(),
               summarize: summarize.checked,
            }
            save.disabled = true // save re-resolves the URL server-side — it can take a moment
            // The id the save landed on, heard before the leave: the feed's own,
            // or the one the add's answer (the stored feed) carries.
            const put = async () => {
               if (f) {
                  await mapi("PUT", `/api/feeds/${f.id}`, body)
                  onSaved?.(f.id)
                  return
               }
               const r = await mapi<Partial<FeedListView> | null>("POST", "/api/feeds", body)
               if (typeof r?.id === "number") onSaved?.(r.id)
            }
            try {
               await saveDialog(leave, err, put, (f ? "Updated " : "Added ") + body.title)
            } finally {
               save.disabled = false
            }
         },
      },
      isEdit ? "Save" : "Add feed",
   )

   // The advanced fold: overrides, retention and display flags live behind a
   // native <details>. It opens itself when anything inside is non-default; while
   // closed the summary wears one chip per value set.
   const advValues = (): string[] => {
      const days = expireVal()
      const dd = dedupVal()
      return [
         ingestIn.value.trim() && "ingest",
         pipeSteps.some((s) => s.trim()) && "pipe",
         splitScopes(secretsIn.value).length > 0 && "secrets",
         checkVal() > 0 && checkChip(checkVal()),
         summarize.checked && "summarize",
         days > 0 && `expire ${days}d`,
         dd === -1 ? "dedup off" : dd > 0 && `dedup ${dd}d`,
         dedupTitle.checked && "dedup title",
         noTitle.checked && "no titles",
      ].filter(Boolean) as string[]
   }
   const advChips = h("span", { class: "adv-chips" })
   const drawAdvChips = () => advChips.replaceChildren(...advValues().map((t) => h("span", { class: "chip" }, t)))
   drawAdvChips()
   const checkField = (input: HTMLInputElement, label: string, hint: string) =>
      h("div", { class: "field" }, h("label", { class: "check" }, input, label), h("p", { class: "hint" }, hint))
   const adv = h(
      "details",
      { class: "adv", ontoggle: drawAdvChips },
      h("summary", {}, "Advanced", advChips),
      h("label", { for: "f_ingest" }, "Ingest"),
      ingestIn,
      h("p", { class: "hint" }, "Only this feed. #feed or a shell command."),
      h("label", {}, "Pipe"),
      pipeBox,
      h("label", { for: "f_secrets" }, "Secret scopes"),
      secretsIn,
      h("p", { class: "hint" }, "Only this feed. drr.yaml scopes its external commands may see."),
      h(
         "div",
         { class: "field" },
         h("label", {}, "Check at most every"),
         checkChips,
         h("p", { class: "hint" }, "drr decides is the usual schedule. Fetch all and Fetch now still check at once."),
      ),
      checkField(
         summarize,
         "Summarize new articles",
         "Each new article gets an AI summary, shown first in the reader.",
      ),
      h(
         "div",
         { class: "field-duo" },
         h(
            "div",
            { class: "field" },
            h("label", { for: "f_expire" }, "Expire after"),
            h("div", { class: "inline-field" }, expire, h("span", { class: "unit" }, "days")),
            h("p", { class: "hint" }, "0 keeps articles forever."),
         ),
         h(
            "div",
            { class: "field" },
            h("label", { for: "f_dedup" }, "Dedup pool"),
            h("div", { class: "inline-field" }, dedupDays, h("span", { class: "unit" }, "days")),
            h("p", { class: "hint" }, "0 = store default; -1 disables it here."),
         ),
      ),
      h(
         "div",
         { class: "field-duo" },
         checkField(noTitle, "Hide article titles", "For microblog feeds without real titles."),
         checkField(dedupTitle, "Also dedup by title", "A re-post with a new guid but the same headline."),
      ),
   )
   if (advValues().length) adv.open = true

   // The feed card's other half (D82): the Health and Content sections, read
   // from the resident state's feed — the vitals the reader already holds —
   // and the snapshot's past-week count (D169).
   // Only in edit mode, and only while the state lists the feed (a feed added
   // since the last refresh has no row there yet: the editor still opens).
   const ch: data.Feed | undefined = f ? data.db.feeds[f.id] : undefined
   const health = ch ? buildFeedHealth(ch) : null
   // The card's head: the title with the status block right-aligned on the
   // same row, the content line under them, then the fetch notes (the error
   // box, "N new articles") — so the feed's state reads before its fields.
   const head = h("div", { class: "card-head" }, h("h3", {}, f ? `Edit feed #${f.id}` : "Add feed"))
   const readouts: Node[] = []
   if (health && ch) {
      head.append(health.sec)
      readouts.push(buildFeedContent(ch, f?.past_week), health.notes)
   }

   const urlField = [h("label", { for: "f_url" }, "URL"), url, status]
   const titleField = [h("label", { for: "f_title" }, "Title"), title]
   // Tag and Recipe share one row (two columns, one under 480px, like the
   // Advanced fold's pairs): the tag field with its chips on the left, the
   // recipe chips on the right.
   const tagRecipe = h(
      "div",
      { class: "field-duo" },
      h("div", { class: "field" }, h("label", { for: "f_tag" }, "Tag"), tagChips, tag),
      h("div", { class: "field" }, h("label", {}, "Recipe"), recipeChips),
   )
   const el = h(
      "div",
      { class: "feed-editor" },
      head,
      ...readouts,
      ...(isEdit ? [...titleField, ...urlField] : [...urlField, ...titleField]),
      tagRecipe,
      adv,
      err,
   )
   // The footer: Delete on the left, then Preview (the preview runs the SAVED
   // feed, as admin's row action did) and Fetch now beside it in edit mode,
   // Cancel + Save on the right. The Delete's confirm leaves by the same
   // `leave` as the row, so the kit leaves once.
   const row = dialogRow(leave, save, f ? () => deleteFeed(f, leave) : null)
   if (f) {
      const preview = h("button", { class: "btn", onclick: () => openPreviewDialog(f) }, "Preview")
      row.children[0].after(preview)
      if (health) preview.after(health.fetchBtn)
   }
   el.append(row)
   return {
      el,
      focus: () => (isEdit ? title : url).focus(),
      // A "Fetch now" stream dies with the editor, however it goes.
      dispose: () => health?.abort(),
   }
}

// openFeedEditor opens the editor as a dialog (the Manage face's door, until
// Settings › Feeds replaces it): the editor's parts are the dialog's own
// children, its leave closes the dialog, and the dialog's close, however it
// comes, disposes it.
export function openFeedEditor(f: FeedListView | null): HTMLDialogElement {
   let dlg: HTMLDialogElement | null = null
   const ed = buildFeedEditor(f, () => {
      if (dlg !== null) closeDialog(dlg)
   })
   dlg = openDialog("feed-editor srr-mdlg-md", ...ed.el.childNodes)
   dlg.addEventListener("close", ed.dispose)
   ed.focus()
   return dlg
}

// editFeed opens the editor for a feed id (feed 0 included, D5) over a fresh
// snapshot. A missing id and a failed read are noticed, not thrown: the
// callers are click handlers.
export async function editFeed(id: number): Promise<void> {
   if ((await loadOverviewOrNotice()) === null) return
   const f = feedView(id)
   if (f === null) {
      notice.show(`No feed with id ${id}`)
      return
   }
   openFeedEditor(f)
}

// addFeed opens the empty editor over a fresh snapshot (its tag and recipe
// chips come from there).
export async function addFeed(): Promise<void> {
   if ((await loadOverviewOrNotice()) === null) return
   openFeedEditor(null)
}

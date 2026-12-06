// settings/config.ts — the Configuration section (D206): the
// store's whole configuration as one YAML document, the editor the store
// card's Configuration dialog was (manage/config.ts, D204, D205), moved into
// the page: the folding editor (config-editor.ts, D209), Expand all and Collapse all, the
// folded text, Review changes, the change list and Apply, the error
// links and the conflict notes. The page draws the heading and the way out,
// so the editor comes without its title and its Close. The host carries the
// dialog's class `config`, so manage.css's rules match, and settings.css's
// config region gives it the page's height, which the active pane fills.
//
// show() reads the document (GET /api/config) and draws the editor on it. It
// runs once after mount, and again only after a move the leave check let
// through, so it never draws over text the operator kept. A failed read says
// why, with Try again.
//
// The leave check is the editor's (R26): with the text unchanged it lets the
// page move at once; edited, it asks "Discard your changes?" in the section
// (Keep editing stays, the text and the place kept; Discard goes); with an
// Apply in flight it stays. The page asks it before every move and shows
// itself again to ask when the browser closes it. The editor keeps the
// beforeunload guard while the text is edited or an Apply runs, and drops it
// once the text is discarded or applied, or the section goes (dispose). An
// Apply that lands ends in mutated() (the editor's settle) and the section
// reads the applied document again: the store's own export of it.

import { errText, mapi } from "../manage/api"
import { drawConfig, type ConfigEditor } from "../manage/config"
import { h } from "../manage/kit"
import type { ConfigDocView } from "../manage/types"
import type { SectionView } from "./types"

// The section moves nothing itself, so it takes no ctx.
export function mount(host: HTMLElement): SectionView {
   host.classList.add("config")
   let editor: ConfigEditor | null = null
   let disposed = false
   // Counts the reads: only the latest one draws.
   let reads = 0

   // load reads the document and draws the editor on it in place of what the
   // host shows; after an Apply (focus true) the focus goes into it, unless it
   // moved on outside the section meanwhile.
   async function load(focus: boolean): Promise<void> {
      const n = ++reads
      editor?.dispose()
      editor = null
      let doc: ConfigDocView
      try {
         doc = await mapi<ConfigDocView>("GET", "/api/config")
      } catch (e) {
         if (!disposed && n === reads) failed(errText(e))
         return
      }
      if (disposed || n !== reads) return
      const at = document.activeElement
      editor = drawConfig(host, doc.yaml, { applied: () => void load(true), reload: () => void load(false) })
      if (focus && (at === null || at === document.body || !at.isConnected || host.contains(at))) editor.focus()
   }

   function failed(why: string): void {
      const retry = h("button", { class: "btn" }, "Try again")
      retry.addEventListener("click", () => void load(false))
      host.replaceChildren(
         h(
            "div",
            { class: "srr-settings-config-failed" },
            h("p", { class: "formerr" }, why),
            h("div", { class: "row" }, retry),
         ),
      )
   }

   return {
      show: () => void load(false),
      dispose: () => {
         disposed = true
         editor?.dispose()
         editor = null
      },
      leaveCheck: () => editor?.leaveCheck() ?? Promise.resolve(true),
   }
}

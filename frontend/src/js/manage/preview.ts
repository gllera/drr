// manage/preview.ts — the article preview, shared by the feed editor's
// Preview (a dialog over the editor) and the Recipes dialog's
// preview-against-URL panel. previewState keeps the panel's hand-typed
// url/recipe across opens. Each previewed body rides a sandboxed inert
// iframe (srcdoc), so a recipe that omits #sanitize cannot run feed-supplied
// JS on the reader's origin (inert under the reader CSP too: no frame-src
// restriction, sandbox="").

import { errText, LONG_TIMEOUT_MS, mapi, PROBE_TIMEOUT_MS } from "./api"
import { PACK_BASE } from "../base"
import { linkHref } from "../sanitize"
import { closeDialog, h, openDialog, overrideChip } from "./kit"
import type { FeedListView, PreviewArticle } from "./types"

export const previewState = { url: "", recipe: "default" }

// renderPreviewInto renders /api/preview articles for url+recipe into `out`
// (loading line → article list). The feed editor also passes the feed's
// {pipe, ingest, secrets} overrides so the preview matches what a fetch would
// run — all three, because the secret grant is fail-closed: omit it and the
// probe resolves the RECIPE's grant alone, so an external-ingest feed whose
// credentials come from its own grant previews as an auth failure or 0 items
// while its real fetch cycle is fine.
export async function renderPreviewInto(
   out: HTMLElement,
   url: string,
   recipe: string,
   pipe?: string[],
   ingest?: string,
   secrets?: string[],
): Promise<void> {
   out.replaceChildren(h("div", { class: "muted" }, "loading…"))
   try {
      // A POST with a JSON body, never a query string: the probe runs the
      // ingest and pipe it is handed, so serve answers no GET of it (unset
      // overrides drop out of the JSON and mean "the recipe's").
      const arts = await mapi<PreviewArticle[]>(
         "POST",
         "/api/preview",
         { url, recipe, pipe, ingest, secrets },
         undefined,
         {
            timeoutMs: isDigestPreview(url, ingest) ? LONG_TIMEOUT_MS : PROBE_TIMEOUT_MS,
         },
      )
      out.replaceChildren(h("div", { class: "muted" }, `${arts.length} articles`))
      for (const a of arts) {
         // The item's link is feed content: the reader's link filter, as the
         // article view applies it; no safe href renders the title as text.
         const href = a.link ? linkHref(a.link, PACK_BASE) : null
         out.append(
            h(
               "article",
               { class: "preview" },
               h(
                  "h4",
                  {},
                  href !== null ? h("a", { href, target: "_blank", rel: "noopener" }, a.title || "") : a.title || "",
               ),
               // Empty sandbox = scripts, inline event handlers and javascript:
               // URLs all disabled; the srcdoc document renders the HTML inert.
               h("iframe", { class: "preview-frame", sandbox: "", srcdoc: a.content }),
            ),
         )
      }
   } catch (e) {
      out.replaceChildren(h("div", { class: "muted" }, errText(e)))
   }
}

// isDigestPreview: the preview runs #digest, one live Claude API call the
// server lets run digest-timeout (5 min by default), past PROBE_TIMEOUT_MS. A
// digest: URL runs only under #digest, the feed's own ingest or its recipe's,
// which this side may not know (D159).
function isDigestPreview(url: string, ingest?: string): boolean {
   return ingest?.trim() === "#digest" || url.trim().startsWith("digest:")
}

// openPreviewDialog previews a feed's URL through its effective recipe and
// its own overrides, in a dialog above whatever is open.
export function openPreviewDialog(f: FeedListView): void {
   const out = h("div", { class: "preview-out" })
   const dlg = openDialog(
      "preview-dialog srr-mdlg-xl",
      h(
         "h3",
         {},
         "Preview — " + f.title,
         " ",
         h("span", { class: "chip recipe", title: "recipe" }, f.recipe || "default"),
         " ",
         overrideChip(f),
      ),
      out,
      h("div", { class: "row" }, h("button", { class: "btn", onclick: () => closeDialog(dlg) }, "Close")),
   )
   void renderPreviewInto(out, f.url, f.recipe || "default", f.pipe, f.ingest, f.secrets)
}

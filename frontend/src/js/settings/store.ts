// settings/store.ts — the Store & data section (D206): what the
// store card's rollup and the Maintenance dialog held, on the page, in order:
// the rollup, Fetch all with its log, the Duplicate window, OPML and the config
// export, the store check, the generation and the versions. The panels are
// manage/maintenance.ts's builders; the rollup is group-card.ts's.
//
// One Fetch all run and one view of it, here: the sub-view `fetch` shows the
// Fetch all panel and scrolls to its log, and starts a run only when the
// reader itself asked for one in this page (D221): Feeds' "Fetch
// all…" calls openFetchAll, which marks that one move. Any other arrival at
// `#settings/store/fetch` (a cold load, a bookmark, a typed address, a
// fragment another window set, Back, Forward, a reload) opens the same panel
// and runs nothing; the panel's own button starts one. An address is no
// consent: a page on another origin can navigate the reader to any address,
// and a run starts every stored command and hits every upstream. The
// button's arrival settles the entry at the section's top (ctx.settle)
// whether its run starts or is refused as already running, so the address
// left in history names no action. A move back to the top
// keeps the section mounted, so the logs stay. dispose() writes nothing more:
// the store check is abandoned, and a Fetch all's stream is still read to its
// end, silently, so a cycle counts as running while the server's runs (D104:
// it runs on to its end) and a visit back at `fetch` says "a fetch is already
// running" instead of starting a second one. The overview-fed panels
// (Duplicate window, generation, versions) join their slots once the snapshot
// is in hand.

import * as data from "../data"
import * as nav from "../nav"
import { buildGroupInfo } from "../manage/group-card"
import { h, loadOverviewOrNotice } from "../manage/kit"
import { aboutPanel, dedupPanel, fetchPanel, generationPanel, opmlPanel, storeCheckPanel } from "../manage/maintenance"
import type { SectionCtx, SectionView } from "./types"

// The reader's own Fetch all… button (Feeds): opens Store & data at `fetch`
// and marks that move, and only that one, as asking for a run. The mark is
// read by show() inside the move, and cleared here whatever came of it, so an
// address that arrives later never finds it set.
let asked = false
export function openFetchAll(ctx: SectionCtx): void {
   asked = true
   try {
      ctx.open("store", "fetch")
   } finally {
      asked = false
   }
}

export function mount(host: HTMLElement, ctx: SectionCtx): SectionView {
   host.classList.add("maintenance")
   let disposed = false

   // The store's rollup (group-card.ts), boxed like the panels below it (its
   // groups spaced by .srr-info-body, as the tag's rollup in Feeds); Fetch all
   // is the first panel under it.
   const rollup = h(
      "div",
      { class: "panel srr-store-rollup srr-info-body" },
      buildGroupInfo(Object.values(data.db.feeds), true, nav.allUnread()),
   )

   const fetchP = fetchPanel()
   const check = storeCheckPanel()
   const dedupSlot = h("div", {})
   const genSlot = h("div", {})
   const aboutSlot = h("div", {})
   host.replaceChildren(rollup, fetchP.el, dedupSlot, opmlPanel(), check.el, genSlot, aboutSlot)

   void loadOverviewOrNotice().then((ov) => {
      if (disposed || ov === null) return
      dedupSlot.replaceWith(dedupPanel(ov))
      genSlot.replaceWith(generationPanel(ov))
      aboutSlot.replaceWith(aboutPanel(ov))
   })

   return {
      show: (sub) => {
         if (sub !== "fetch") return
         if (asked) {
            // run() starts the stream, or refuses, before its first await.
            void fetchP.run()
            ctx.settle(null)
         }
         fetchP.el.scrollIntoView?.({ block: "start" })
      },
      dispose: () => {
         disposed = true
         fetchP.stop()
         check.stop()
      },
   }
}

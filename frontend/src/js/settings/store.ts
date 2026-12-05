// settings/store.ts — the Store & data section (D206): today's
// store card rollup and Maintenance panels moved onto the page, in this order:
// the rollup, Fetch all with its log, the Duplicate window, OPML and the config
// export, the store check, the generation and the versions. The panels are
// manage/maintenance.ts's builders; the rollup is group-card.ts's.
//
// One Fetch all run and one view of it, here: the sub-view `fetch` (Feeds'
// "Fetch all…") starts a run on arrival, or says one is already running, and
// scrolls to the log. A move back to the top keeps the section mounted, so the
// logs stay. dispose() stops watching both streams (the server's cycle runs on,
// D104) and writes nothing. The overview-fed panels (Duplicate window,
// generation, versions) join their slots once the snapshot is in hand.

import * as data from "../data"
import * as nav from "../nav"
import { buildGroupInfo } from "../manage/group-card"
import { h, loadOverviewOrNotice } from "../manage/kit"
import { aboutPanel, dedupPanel, fetchPanel, generationPanel, opmlPanel, storeCheckPanel } from "../manage/maintenance"
import type { SectionView } from "./types"

export function mount(host: HTMLElement): SectionView {
   host.classList.add("maintenance")
   let disposed = false

   // The store card's body without its actions row: Fetch all is the panel
   // below, and Maintenance… and Configuration… are sections of this page.
   const rollup = h(
      "div",
      { class: "srr-store-rollup" },
      buildGroupInfo(Object.values(data.db.feeds), true, nav.allUnread()),
   )
   rollup.querySelector(".srr-info-actions")?.remove()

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
         void fetchP.run()
         fetchP.el.scrollIntoView?.({ block: "start" })
      },
      dispose: () => {
         disposed = true
         fetchP.stop()
         check.stop()
      },
   }
}

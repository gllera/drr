// settings/reading.ts — the Reading section (D206): this device's
// reading settings in two groups, every control applying at once (no Save).
//
//   Article text  the Reading card's fieldsets, preview and Reset, over
//                 reading.ts (srr-reading).
//   Media         the image proxy (the Image proxy card's body, drawn here) and
//                 the player speed (srr-player-rate, through the engine).
//
// The list filters (Show read, the relevance threshold, the list switch) are
// not here: they act on the list being read, so they live on the lane sheet
// alone (picker.ts, D207).
//
// show() redraws from what is stored, so a visit never shows stale state.

import { IMG_PROXY_DESC, btn, imgProxyBody, readingFieldsets, segmented } from "../dropdown"
import { el } from "../fmt"
import { DEFAULTS, setPrefs } from "../reading"
import { RATES, readRate } from "../player/state"
import { setRate } from "../player/engine"
import type { SectionView } from "./types"

// One captioned group of controls.
function group(caption: string, ...rows: Node[]): HTMLElement {
   const g = el("section", "srr-set-group")
   const h = el("h3", "srr-set-caption")
   h.textContent = caption
   g.append(h, ...rows)
   return g
}

function textGroup(): HTMLElement {
   const { frag, sync } = readingFieldsets()
   const actions = el("div", "srr-reading-actions")
   actions.append(
      btn("srr-dialog-btn srr-reading-reset", "Reset reading preferences", "Reset", () => {
         setPrefs({ ...DEFAULTS })
         sync()
      }),
   )
   return group("Article text", frag, actions)
}

function mediaGroup(): HTMLElement {
   const desc = el("p", "srr-imgproxy-desc")
   desc.textContent = IMG_PROXY_DESC
   const proxy = el("div", "srr-imgproxy-body")
   proxy.append(imgProxyBody())
   const speed = segmented(
      "Player speed",
      "srr-set-rate",
      RATES.map((r): [number, string] => [r, `${r}×`]),
      readRate(),
      setRate,
   )
   const proxyBox = el("div", "srr-set-imgproxy")
   const legend = el("h4", "srr-set-sub")
   legend.textContent = "Image proxy"
   proxyBox.append(legend, desc, proxy)
   return group("Media", proxyBox, speed)
}

export function mount(host: HTMLElement): SectionView {
   host.classList.add("srr-set-reading")
   return {
      show: () => host.replaceChildren(textGroup(), mediaGroup()),
      dispose: () => {},
   }
}

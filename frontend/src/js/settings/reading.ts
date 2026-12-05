// settings/reading.ts — the Reading section (D206): this device's
// reading settings in three groups, every control applying at once (no Save).
//
//   Article list  Show read articles, List lanes by, Relevance threshold: the
//                 lane sheet's own three controls, written through ctx.hooks
//                 (app.ts's writes plus its reconciliation) and read from nav
//                 each time the section is shown. Two of them hang on the
//                 server's state (List lanes by shows once a tree exists, the
//                 threshold needs a profile, rprof), so the group follows
//                 model.stateRev while mounted, as Feeds does, and is drawn
//                 again when either moves: a profile saved in Categories
//                 turns the threshold on here, however soon the operator
//                 comes back. The focus stays on the same control.
//   Article text  the Reading card's fieldsets, preview and Reset, over
//                 reading.ts (srr-reading).
//   Media         the image proxy (the Image proxy card's body, drawn here) and
//                 the player speed (srr-player-rate, through the engine).
//
// show() redraws from what is stored, so a visit never shows stale state.

import * as data from "../data"
import { IMG_PROXY_DESC, btn, imgProxyBody, readingFieldsets } from "../dropdown"
import { el } from "../fmt"
import * as model from "../model"
import * as nav from "../nav"
import { DEFAULTS, setPrefs } from "../reading"
import { RATES, readRate } from "../player/state"
import { setRate } from "../player/engine"
import { onChange } from "../signals"
import type { SectionCtx, SectionView } from "./types"

// One captioned group of controls.
function group(caption: string, ...rows: Node[]): HTMLElement {
   const g = el("section", "srr-set-group")
   const h = el("h3", "srr-set-caption")
   h.textContent = caption
   g.append(h, ...rows)
   return g
}

// A segmented radio group in the Reading card's look: a fieldset named by its
// legend, one option per entry, the current one checked. A pick calls onPick.
function segmented<T extends string | number>(
   legend: string,
   name: string,
   options: ReadonlyArray<[T, string]>,
   current: T,
   onPick: (v: T) => void,
   disabled = false,
): HTMLFieldSetElement {
   const fs = el("fieldset", "srr-reading-group")
   const lg = document.createElement("legend")
   lg.textContent = legend
   const seg = el("div", "srr-reading-seg")
   for (const [value, label] of options) {
      const lab = el("label", "srr-reading-opt")
      const input = document.createElement("input")
      input.type = "radio"
      input.name = name
      input.value = String(value)
      input.checked = value === current
      input.disabled = disabled
      input.addEventListener("change", () => {
         if (input.checked) onPick(value)
      })
      const span = document.createElement("span")
      span.textContent = label
      lab.append(input, span)
      seg.append(lab)
   }
   fs.append(lg, seg)
   return fs
}

const LANE_MODES: ReadonlyArray<["tags" | "tree", string]> = [
   ["tags", "Feeds and tags"],
   ["tree", "Categories"],
]
const THRESHOLDS: ReadonlyArray<[number, string]> = [
   [0, "All"],
   [1, "Maybe+"],
   [2, "Read+"],
   [3, "Must"],
]

function showReadRow(ctx: SectionCtx): HTMLElement {
   const row = el("div", "srr-set-row")
   const b = document.createElement("button")
   b.type = "button"
   b.className = "srr-set-switch srr-set-showread"
   b.setAttribute("role", "switch")
   const paint = (on: boolean) => b.setAttribute("aria-checked", String(on))
   paint(!nav.isUnreadOnly())
   const label = el("span", "srr-set-switch-label")
   label.textContent = "Show read articles"
   const knob = el("span", "srr-set-switch-knob")
   knob.setAttribute("aria-hidden", "true")
   b.append(label, knob)
   b.addEventListener("click", () => {
      const on = b.getAttribute("aria-checked") !== "true"
      paint(on)
      ctx.hooks.setShowRead(on)
   })
   row.append(b)
   return row
}

function listGroup(ctx: SectionCtx): HTMLElement {
   const rows: Node[] = [showReadRow(ctx)]
   // The lane sheet's rule: with no tree there is nothing to switch to, unless
   // the mode is on (the way back).
   const cats = nav.isCategoryMode()
   if (cats || data.categories().length > 0) {
      rows.push(
         segmented("List lanes by", "srr-set-lanes", LANE_MODES, cats ? "tree" : "tags", (v) =>
            ctx.hooks.setCategoryMode(v === "tree"),
         ),
      )
   }
   const profile = data.db.rprof
   rows.push(
      segmented(
         "Relevance threshold",
         "srr-set-tier",
         THRESHOLDS,
         nav.minTier(),
         (v) => ctx.hooks.setMinTier(v),
         !profile,
      ),
   )
   if (!profile) {
      const hint = el("p", "srr-set-hint")
      const link = btn("srr-set-link", "Open Categories", "Categories", () => ctx.open("categories"))
      hint.append("Set a relevance profile in ", link)
      rows.push(hint)
   }
   return group("Article list", ...rows)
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

// What the Article list group is drawn from that the server's state moves.
const listKey = (): string => `${data.db.rprof}|${data.categories().length > 0}`

// The control in `next` that stands where `old` stood in the group it
// replaces: the same radio, the switch, the hint's link; a link gone with its
// hint (a profile set) hands over to the threshold it was about.
function sameControl(next: HTMLElement, old: HTMLElement): HTMLElement | null {
   if (old instanceof HTMLInputElement)
      return next.querySelector(`input[name="${old.name}"][value="${old.value}"]`)
   if (old.classList.contains("srr-set-showread")) return next.querySelector(".srr-set-showread")
   return next.querySelector(".srr-set-hint button") ?? next.querySelector('input[name="srr-set-tier"]:checked')
}

export function mount(host: HTMLElement, ctx: SectionCtx): SectionView {
   host.classList.add("srr-set-reading")
   let list: HTMLElement | null = null
   let drawn = ""
   const stop = onChange(
      () => model.stateRev(),
      () => {
         if (list === null || listKey() === drawn) return
         const old = list
         const active = document.activeElement
         const had = active instanceof HTMLElement && old.contains(active) ? active : null
         list = listGroup(ctx)
         drawn = listKey()
         old.replaceWith(list)
         if (had !== null) sameControl(list, had)?.focus()
      },
   )
   return {
      show: () => {
         list = listGroup(ctx)
         drawn = listKey()
         host.replaceChildren(list, textGroup(), mediaGroup())
      },
      dispose: () => {
         list = null
         stop()
      },
   }
}

// settings/reading.ts: the Reading section (D206). The reader's
// state (nav, data) is stood in for, its adoption being model.stateRev moving
// as state.ts moves it; the text size, the image proxy and the player speed
// run on their real modules over localStorage.

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import * as model from "../model"
import { mount } from "./reading"
import type { SectionCtx, SectionView } from "./types"

const reader = vi.hoisted(() => ({ unreadOnly: true, cats: false, tier: 0, rprof: false, tree: 0 }))
vi.mock("../data", () => ({
   db: {
      get rprof() {
         return reader.rprof
      },
   },
   categories: () => new Array(reader.tree),
}))
vi.mock("../nav", () => ({
   isUnreadOnly: () => reader.unreadOnly,
   isCategoryMode: () => reader.cats,
   minTier: () => (reader.rprof ? reader.tier : 0),
}))

const hooks = { setShowRead: vi.fn(), setCategoryMode: vi.fn(), setMinTier: vi.fn() }
const ctx: SectionCtx = { hooks, go: vi.fn(), open: vi.fn(), closer: () => () => {}, settle: vi.fn() }

let host: HTMLElement
let view: SectionView | undefined
const draw = () => {
   view?.dispose()
   host = document.createElement("section")
   document.body.replaceChildren(host)
   view = mount(host, ctx)
   view.show(null)
}
const q = <T extends Element>(sel: string) => host.querySelector<T>(sel)!
const radio = (name: string, value: string) => q<HTMLInputElement>(`input[name="${name}"][value="${value}"]`)

beforeEach(() => {
   localStorage.clear()
   document.documentElement.removeAttribute("style")
   Object.assign(reader, { unreadOnly: true, cats: false, tier: 0, rprof: false, tree: 0 })
   vi.clearAllMocks()
   draw()
})

afterEach(() => view?.dispose())

// A state adoption.
const adopt = () => model.stateRev.update((n) => n + 1)

describe("the Reading section", () => {
   it("Show read articles reflects srr-unread-only and calls hooks.setShowRead", () => {
      const sw = () => q<HTMLButtonElement>(".srr-set-showread")
      expect(sw().getAttribute("aria-checked")).toBe("false") // unread-only: read articles hidden
      sw().click()
      expect(hooks.setShowRead).toHaveBeenLastCalledWith(true)
      expect(sw().getAttribute("aria-checked")).toBe("true")
      sw().click()
      expect(hooks.setShowRead).toHaveBeenLastCalledWith(false)
      reader.unreadOnly = false
      draw()
      expect(sw().getAttribute("aria-checked")).toBe("true")
   })

   it("List lanes by shows only when a tree exists or the mode is on, and calls hooks.setCategoryMode", () => {
      expect(host.querySelector('input[name="srr-set-lanes"]')).toBeNull()
      reader.tree = 2
      draw()
      expect(radio("srr-set-lanes", "tags").checked).toBe(true)
      radio("srr-set-lanes", "tree").click()
      expect(hooks.setCategoryMode).toHaveBeenLastCalledWith(true)
      reader.tree = 0
      reader.cats = true // no tree, but the mode is on: the way back stays
      draw()
      expect(radio("srr-set-lanes", "tree").checked).toBe(true)
      radio("srr-set-lanes", "tags").click()
      expect(hooks.setCategoryMode).toHaveBeenLastCalledWith(false)
   })

   it("the threshold shows All pressed for a stored 0, writes 0..3 through hooks.setMinTier, and is disabled with the profile hint linking to Categories while rprof is false", () => {
      // No profile: disabled, All checked, the hint's link opens Categories.
      expect(radio("srr-set-tier", "0").checked).toBe(true)
      expect(host.querySelectorAll<HTMLInputElement>('input[name="srr-set-tier"]:disabled')).toHaveLength(4)
      expect(q(".srr-set-hint").textContent).toBe("Set a relevance profile in Categories")
      expect(ctx.open).not.toHaveBeenCalled() // never during mount
      q<HTMLButtonElement>(".srr-set-hint button").click()
      expect(ctx.open).toHaveBeenCalledWith("categories")

      reader.rprof = true
      draw()
      expect(host.querySelector(".srr-set-hint")).toBeNull()
      expect(radio("srr-set-tier", "0").checked).toBe(true)
      for (const t of [3, 1, 2, 0]) {
         radio("srr-set-tier", String(t)).click()
         expect(hooks.setMinTier).toHaveBeenLastCalledWith(t)
      }
      reader.tier = 2
      draw()
      expect(radio("srr-set-tier", "2").checked).toBe(true)
   })

   // D206: a profile saved in Categories (or a tree made)
   // reaches the open section through the state, with no second visit.
   it("follows the state while mounted: a profile turns the threshold on, a tree shows List lanes by, and the focus stays", () => {
      const group = () => q(".srr-set-group")
      const before = group()
      adopt() // nothing it reads moved: not drawn again
      expect(group()).toBe(before)

      q<HTMLButtonElement>(".srr-set-hint button").focus()
      reader.rprof = true
      adopt()
      expect(host.querySelectorAll<HTMLInputElement>('input[name="srr-set-tier"]:disabled')).toHaveLength(0)
      expect(host.querySelector(".srr-set-hint")).toBeNull()
      // The link went with its hint: the threshold it was about has the focus.
      expect(document.activeElement).toBe(radio("srr-set-tier", "0"))

      radio("srr-set-tier", "2").focus()
      reader.tree = 1
      adopt()
      expect(radio("srr-set-lanes", "tags").checked).toBe(true)
      expect(document.activeElement).toBe(radio("srr-set-tier", "2"))
      // The other groups are left as they are.
      expect(host.querySelectorAll(".srr-set-group")).toHaveLength(3)

      view!.dispose()
      reader.rprof = false
      adopt()
      expect(host.querySelector(".srr-set-hint")).toBeNull() // disposed: no longer following
   })

   it("a text-size pick applies at once (srr-reading, --prose-size) and Reset restores DEFAULTS", () => {
      expect(q(".srr-reading-preview")).not.toBeNull()
      radio("srr-reading-size", "4").click()
      expect(JSON.parse(localStorage.getItem("srr-reading")!).size).toBe(4)
      expect(document.documentElement.style.getPropertyValue("--prose-size")).toBe("1.4rem")
      q<HTMLButtonElement>(".srr-reading-reset").click()
      expect(localStorage.getItem("srr-reading")).toBeNull()
      expect(document.documentElement.style.getPropertyValue("--prose-size")).toBe("")
      expect(radio("srr-reading-size", "1").checked).toBe(true)
   })

   it("image proxy: an invalid prefix shows the error and stores nothing; Save normalizes and stores; Disable clears", () => {
      const input = q<HTMLInputElement>(".srr-imgproxy-input")
      const error = q<HTMLElement>(".srr-imgproxy-error")
      expect(error.hidden).toBe(true)
      expect(host.querySelector(".srr-imgproxy-cancel")).toBeNull() // the page stays: no Cancel
      expect(q<HTMLButtonElement>(".srr-imgproxy-clear").hidden).toBe(true) // nothing to disable yet
      input.value = "ftp://proxy.example/"
      q<HTMLButtonElement>(".srr-imgproxy-save").click()
      expect(error.hidden).toBe(false)
      expect(input.classList.contains("srr-input-invalid")).toBe(true)
      expect(localStorage.getItem("srr-img-proxy")).toBeNull()

      input.value = "proxy.example/?url="
      input.dispatchEvent(new Event("input"))
      expect(error.hidden).toBe(true)
      q<HTMLButtonElement>(".srr-imgproxy-save").click()
      expect(localStorage.getItem("srr-img-proxy")).toBe("https://proxy.example/?url=")
      expect(input.value).toBe("https://proxy.example/?url=")

      q<HTMLButtonElement>(".srr-imgproxy-clear").click()
      expect(localStorage.getItem("srr-img-proxy") ?? "").toBe("")
      expect(input.value).toBe("")
      expect(q<HTMLButtonElement>(".srr-imgproxy-clear").hidden).toBe(true)
   })

   it("player speed writes srr-player-rate with nothing playing", () => {
      expect(radio("srr-set-rate", "1").checked).toBe(true)
      radio("srr-set-rate", "1.5").click()
      expect(localStorage.getItem("srr-player-rate")).toBe("1.5")
      draw()
      expect(radio("srr-set-rate", "1.5").checked).toBe(true)
   })
})

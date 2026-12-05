// settings/reading.ts: the Reading section (D206), two groups since
// D207: Article text and Media. The text size, the image proxy
// and the player speed run on their real modules over localStorage.

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import { mount } from "./reading"
import type { SectionCtx, SectionView } from "./types"

const ctx: SectionCtx = { go: vi.fn(), open: vi.fn(), closer: () => () => {}, settle: vi.fn() }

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
   vi.clearAllMocks()
   draw()
})

afterEach(() => view?.dispose())

describe("the Reading section", () => {
   // The list filters (Show read, the relevance threshold, the list switch)
   // are the lane sheet's alone (D207): Reading draws none of them.
   it("holds Article text and Media alone, and no list filter", () => {
      expect([...host.querySelectorAll(".srr-set-group > .srr-set-caption")].map((h) => h.textContent)).toEqual([
         "Article text",
         "Media",
      ])
      for (const sel of [".srr-set-showread", 'input[name="srr-set-tier"]', 'input[name="srr-set-lanes"]'])
         expect(host.querySelector(sel), sel).toBeNull()
      expect(ctx.open).not.toHaveBeenCalled()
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

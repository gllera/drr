import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import { SEARCH_RANK_WINDOW } from "./format.gen"
import { truncationNote } from "./search"

// search-ui.ts owns the pinned search bar: its notes, its 1,024-byte cap, the
// scope a query takes and the keys that enter and leave it (step-5 design §8.3,
// §9). nav is mocked — a lane's note and scope are nav's (5f) — and the bar's
// own DOM is real. app.test.ts keeps the wiring: the bar re-synced by app's
// effects through the real module.
const nav = vi.hoisted(() => ({
   SEARCH_PREFIX: "q:",
   isSearchFilter: vi.fn(() => false),
   searchQuery: vi.fn(() => ""),
   searchScope: vi.fn(() => ""),
   searchNote: vi.fn((): "" | "short" | "long" | "timeout" | "truncated" => ""),
   getCurrentFilterKey: vi.fn(() => ""),
   isOrderedLane: vi.fn(() => true),
   filterLabel: vi.fn((key: string) => (key === "" ? "All" : `Lane ${key}`)),
   applyFilter: vi.fn(),
}))
vi.mock("./nav", () => nav)
const surface = vi.hoisted(() => ({ listMounted: true }))
vi.mock("./layout", () => ({ layout: () => ({ listMounted: surface.listMounted }) }))
vi.mock("./pane", () => ({ togglePane: vi.fn() }))
vi.mock("./split", () => ({ isSplit: () => false }))

const SKELETON =
   `<div class="srr-searchbar"><input class="srr-search-input" />` +
   `<button class="srr-search-clear"></button><div class="srr-search-note" hidden></div></div>`

const deps = { selectTokens: vi.fn<(tokens: string[]) => Promise<void>>(async () => {}), commitListHash: vi.fn() }
let ui: typeof import("./search-ui")
const input = () => document.querySelector(".srr-search-input") as HTMLInputElement
const note = () => document.querySelector(".srr-search-note") as HTMLElement
const type = (v: string) => {
   input().value = v
   input().dispatchEvent(new Event("input", { bubbles: true }))
}
const enter = () =>
   input().dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }))
const bytes = (s: string) => new TextEncoder().encode(s).length

beforeEach(async () => {
   // els.ts resolves its refs at module load: seed the bar first.
   document.body.innerHTML = SKELETON
   vi.resetModules()
   vi.clearAllMocks()
   surface.listMounted = true
   nav.isSearchFilter.mockReturnValue(false)
   nav.searchQuery.mockReturnValue("")
   nav.searchScope.mockReturnValue("")
   nav.searchNote.mockReturnValue("")
   nav.getCurrentFilterKey.mockReturnValue("")
   nav.isOrderedLane.mockReturnValue(true)
   ui = await import("./search-ui")
   ui.setup(deps)
})
afterEach(() => {
   ui.clearSearchDebounce()
   vi.useRealTimers()
})

describe("the bar's note is the view's note, as copy (RDR-31)", () => {
   const show = (q: string, n: "" | "short" | "long" | "timeout" | "truncated") => {
      nav.isSearchFilter.mockReturnValue(true)
      nav.searchQuery.mockReturnValue(q)
      nav.searchNote.mockReturnValue(n)
      ui.syncSearchBar()
   }

   it("under the 3-letter rule: 'Type at least 3 letters'", () => {
      show("de la", "short")
      expect(note().textContent).toBe("Type at least 3 letters")
      expect(note().hidden).toBe(false)
   })

   it("a truncated result: the search leaf's note over the generated ranking window", () => {
      show("climate", "truncated")
      expect(note().textContent).toBe(truncationNote(SEARCH_RANK_WINDOW))
      expect(note().textContent).toContain("Showing the 500 best matches")
      expect(note().hidden).toBe(false)
   })

   it("a hand-edited query over 1,024 bytes: 'That query is too long — shorten it'", () => {
      show("x".repeat(1100), "long")
      expect(note().textContent).toBe("That query is too long — shorten it")
   })

   it("the server's search deadline (503 timeout): 'Search took too long — try a longer word'", () => {
      show("con", "timeout")
      expect(note().textContent).toBe("Search took too long — try a longer word")
   })

   it("no note: the line hides — and an empty bar says nothing before the first key", () => {
      show("climate", "")
      expect(note().hidden).toBe(true)
      show("", "short") // `/` just opened the bar: no query yet
      expect(note().textContent).toBe("")
      expect(note().hidden).toBe(true)
   })

   it("never shows srr's static-engine copy", () => {
      for (const n of ["short", "truncated"] as const) {
         show("ab", n)
         expect(note().textContent).not.toContain("recent")
      }
   })

   it("hides the note when the lane is not a search", () => {
      show("climate", "truncated")
      nav.isSearchFilter.mockReturnValue(false)
      ui.syncSearchBar()
      expect(note().hidden).toBe(true)
   })
})

describe("the 1,024-byte cap (D57)", () => {
   it("keeps a query of exactly 1,024 bytes whole", () => {
      const q = "é".repeat(512) // 2 bytes each
      type(q)
      expect(input().value).toBe(q)
      expect(bytes(input().value)).toBe(1024)
   })

   it("cuts a typed or pasted query to the longest whole-code-point prefix that fits", () => {
      type("é".repeat(513)) // 1,026 bytes
      expect(input().value).toBe("é".repeat(512))
      type("a".repeat(1023) + "€") // 1,023 + 3: the euro sign does not fit, and is not split
      expect(input().value).toBe("a".repeat(1023))
      type("a".repeat(1022) + "😀b") // 1,022 + 4: the emoji does not fit either
      expect(input().value).toBe("a".repeat(1022))
      expect(bytes(input().value)).toBeLessThanOrEqual(1024)
   })

   it("never lets an over-long value reach the hash, even one no input event capped", () => {
      nav.isSearchFilter.mockReturnValue(true)
      input().value = "x".repeat(2000) // e.g. seeded from a hand-edited #!q: hash
      enter()
      expect(nav.applyFilter).toHaveBeenCalledWith(["q:" + "x".repeat(1024)])
      expect(deps.commitListHash).toHaveBeenCalledWith(false)
   })

   it("the debounced keystroke applies the capped query", () => {
      vi.useFakeTimers()
      nav.isSearchFilter.mockReturnValue(true)
      type("é".repeat(600))
      vi.advanceTimersByTime(200)
      expect(nav.applyFilter).toHaveBeenCalledWith(["q:" + "é".repeat(512)])
   })
})

describe("the scope a query takes", () => {
   it("enters search scoped to the ordered lane in view — a watch rule included", async () => {
      nav.getCurrentFilterKey.mockReturnValue("w:hot")
      await ui.enterSearch()
      expect(deps.selectTokens).toHaveBeenCalledWith(["q:", "w:hot"])
   })

   it("enters search scoped to a feed or a tag the same way", async () => {
      nav.getCurrentFilterKey.mockReturnValue("7")
      await ui.enterSearch()
      nav.getCurrentFilterKey.mockReturnValue("tech")
      await ui.enterSearch()
      expect(deps.selectTokens.mock.calls).toEqual([[["q:", "7"]], [["q:", "tech"]]])
   })

   it("searches everything from [ALL] and from a set lane (★ Saved)", async () => {
      await ui.enterSearch() // [ALL]: key ""
      nav.getCurrentFilterKey.mockReturnValue("~saved")
      nav.isOrderedLane.mockReturnValue(false)
      await ui.enterSearch()
      expect(deps.selectTokens.mock.calls).toEqual([[["q:"]], [["q:"]]])
   })

   it("enters with no availability check: the server always searches (design §8.3)", async () => {
      // nav's mock has no searchAvailable at all: calling it would throw.
      expect("searchAvailable" in nav).toBe(false)
      await ui.enterSearch()
      expect(deps.selectTokens).toHaveBeenCalledTimes(1)
      expect(document.activeElement).toBe(input())
   })

   it("already searching, re-entry keeps the query and its scope, and leaving returns to the scope", async () => {
      nav.isSearchFilter.mockReturnValue(true)
      nav.searchQuery.mockReturnValue("climate")
      nav.searchScope.mockReturnValue("w:hot")
      await ui.enterSearch()
      expect(deps.selectTokens).toHaveBeenLastCalledWith(["q:climate", "w:hot"])
      input().dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }))
      expect(deps.selectTokens).toHaveBeenLastCalledWith(["w:hot"])
   })

   it("names a scope in the placeholder and the accessible name", () => {
      nav.isSearchFilter.mockReturnValue(true)
      nav.searchScope.mockReturnValue("w:hot")
      ui.syncSearchBar()
      expect(input().placeholder).toBe("Search titles in Lane w:hot…")
      expect(input().getAttribute("aria-label")).toBe("Search article titles in Lane w:hot")
   })
})

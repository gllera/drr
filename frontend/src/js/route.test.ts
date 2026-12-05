// @vitest-environment node
// No DOM: this suite is pure logic, so it skips jsdom construction (~0.7s/file).
import { afterEach, describe, expect, it, vi } from "vitest"
import type { LaneSpec } from "./core-types"
import {
   CATEGORY_PREFIX,
   feedIdOf,
   hashPos,
   isPosInt,
   laneOf,
   parseHashTokens,
   settingsHash,
   settingsOf,
   SETTINGS_POS,
   tokensSuffix,
   updateHash,
} from "./route"

// route.ts is the `#pos[!tokens]` grammar and the token → lane map (step-5
// design §7.1). nav's suite drives the WRITE side (updateHash's
// pushState/replaceState strings) through the nav facade; the split itself,
// the canonical position, and laneOf are pinned here.

describe("hashPos — the position half", () => {
   it("returns the whole hash when there is no ! segment", () => {
      expect(hashPos("12")).toBe("12")
      expect(hashPos("")).toBe("")
   })

   it("returns everything before the first !", () => {
      expect(hashPos("12!tech")).toBe("12")
      expect(hashPos("12!tech+5")).toBe("12")
      // A search token carries its own `!`-free colons, but a tag could hold a
      // second `!`: only the FIRST one splits.
      expect(hashPos("12!a!b")).toBe("12")
   })

   it("returns '' for a list hash (no position)", () => {
      expect(hashPos("!tech")).toBe("")
      expect(hashPos("!")).toBe("")
   })

   it("passes a foreign hash through verbatim, so the caller can reject it", () => {
      // app.ts's boot guard classifies through this: a non-integer position is a
      // hash drr did not write (an OAuth fragment, an anchor link).
      expect(hashPos("access_token=abc")).toBe("access_token=abc")
      expect(Number.isFinite(Number(hashPos("section-2")))).toBe(false)
   })
})

describe("parseHashTokens — the token half", () => {
   it("is empty when there is no ! segment", () => {
      expect(parseHashTokens("12")).toEqual([])
      expect(parseHashTokens("")).toEqual([])
   })

   it("splits the ! segment on + and drops empty slots", () => {
      expect(parseHashTokens("12!tech")).toEqual(["tech"])
      expect(parseHashTokens("12!tech+5")).toEqual(["tech", "5"])
      expect(parseHashTokens("!5")).toEqual(["5"])
      expect(parseHashTokens("12!")).toEqual([])
      expect(parseHashTokens("12!tech++5")).toEqual(["tech", "5"])
   })

   it("decodes each token", () => {
      expect(parseHashTokens("12!%23news")).toEqual(["#news"])
      expect(parseHashTokens("12!q%3Aclimate")).toEqual(["q:climate"])
      // %2B decodes back to a literal + INSIDE a token — the escape that lets
      // `+` double as the separator.
      expect(parseHashTokens("12!q%3Ac%2B%2B")).toEqual(["q:c++"])
   })

   it("passes a malformed %-escape through verbatim rather than throwing", () => {
      // decodeURIComponent would throw here; navigation must not crash on a
      // hand-edited or truncated link.
      expect(parseHashTokens("12!%E0%A4%A")).toEqual(["%E0%A4%A"])
      expect(parseHashTokens("12!good+%ZZ")).toEqual(["good", "%ZZ"])
   })
})

describe("tokensSuffix ↔ parseHashTokens round-trip", () => {
   it("survives a literal + and the other separators in a token", () => {
      for (const token of ["q:c++", "a+b", "#tag", "tag with spaces", "q:100%"]) {
         expect(parseHashTokens("7" + tokensSuffix([token]))).toEqual([token])
      }
   })

   it("survives multiple tokens", () => {
      const tokens = ["tech", "q:a+b", "5"]
      expect(parseHashTokens("7" + tokensSuffix(tokens))).toEqual(tokens)
   })

   it("emits nothing for an empty token list ([ALL])", () => {
      expect(tokensSuffix([])).toBe("")
   })

   it("spells every token bare: drr has one store, so no @mid prefix (D37)", () => {
      expect(tokensSuffix(["tech", "5"])).toBe("!tech+5")
      expect(tokensSuffix(["~saved"])).toBe("!~saved")
   })
})

describe("isPosInt — only what D57 accepts as an id (§7.1)", () => {
   it("accepts 0 and canonical digit runs up to 2^53 − 1", () => {
      for (const p of ["0", "7", "10", "123456", "9007199254740991"]) expect(isPosInt(p)).toBe(true)
   })

   it("refuses a sign, a leading zero, a fraction, an exponent, blanks and anything past 2^53 − 1", () => {
      for (const p of [
         "",
         "-5",
         "-0",
         "+5",
         "007",
         "00",
         "1.5",
         "1e3",
         " 5",
         "5 ",
         "0x10",
         "9007199254740992",
         "12345678901234567",
      ])
         expect(isPosInt(p)).toBe(false)
   })
})

describe("feedIdOf — a feed token is exactly a digit run", () => {
   it("reads digit runs, leading zeros included, and nothing else", () => {
      expect(feedIdOf("0")).toBe(0)
      expect(feedIdOf("007")).toBe(7)
      for (const t of ["1e3", "1.5", " 12", "-1", "news", ""]) expect(feedIdOf(t)).toBe(null)
   })
})

describe("laneOf — hash tokens to a lane (§7.1, RDR-24)", () => {
   const KNOWN = new Set(["f:0", "f:7", "t:news", "t:quiet", "w:apple", "c:0", "c:3", "c:none"])
   const known = (api: string): boolean => KNOWN.has(api)
   const all: LaneSpec = { kind: "ordered", token: "all" }

   it("maps no tokens to all and ~saved to the saved lane (its scope present, null)", () => {
      expect(laneOf([], known)).toEqual(all)
      expect(laneOf(["~saved"], known)).toEqual({ kind: "saved", token: "saved", scope: null })
   })

   it("scopes ~saved to its one companion when that is a feed or a tag the state lists (D84)", () => {
      const saved = { kind: "saved", token: "saved" }
      expect(laneOf(["~saved", "7"], known)).toEqual({ ...saved, scope: "f:7" })
      expect(laneOf(["~saved", "0"], known)).toEqual({ ...saved, scope: "f:0" })
      expect(laneOf(["~saved", "news"], known)).toEqual({ ...saved, scope: "t:news" })
      expect(laneOf(["~saved", "quiet"], known)).toEqual({ ...saved, scope: "t:quiet" }) // known, empty: still a scope
      expect(laneOf(["news", "~saved"], known)).toEqual({ ...saved, scope: "t:news" }) // either order
   })

   it("reads ~saved with a watch rule, a dead lane or a second ~saved as the plain saved queue", () => {
      const plain = { kind: "saved", token: "saved", scope: null }
      expect(laneOf(["~saved", "w:apple"], known)).toEqual(plain) // a rule is no scope: which saves it hit is unknown
      expect(laneOf(["~saved", "9"], known)).toEqual(plain)
      expect(laneOf(["~saved", "gone"], known)).toEqual(plain)
      expect(laneOf(["~saved", "w:pear"], known)).toEqual(plain)
      expect(laneOf(["~saved", "~saved"], known)).toEqual(plain)
   })

   it("maps ~saved with two companions to all, as any union (D37)", () => {
      expect(laneOf(["~saved", "7", "news"], known)).toEqual(all)
   })

   it("maps a digit run to its canonical f: token, id 0 included", () => {
      expect(laneOf(["0"], known)).toEqual({ kind: "ordered", token: "f:0" })
      expect(laneOf(["7"], known)).toEqual({ kind: "ordered", token: "f:7" })
      expect(laneOf(["007"], known)).toEqual({ kind: "ordered", token: "f:7" })
   })

   it("maps a tag to t: and a watch token to itself", () => {
      expect(laneOf(["news"], known)).toEqual({ kind: "ordered", token: "t:news" })
      expect(laneOf(["quiet"], known)).toEqual({ kind: "ordered", token: "t:quiet" })
      expect(laneOf(["w:apple"], known)).toEqual({ kind: "ordered", token: "w:apple" })
   })

   // A category lane (D136) is spelled in the hash as the API
   // spells it, c:<id> or c:none, like a watch lane. laneOf takes no mode: a
   // live branch opens its lane whether the device shows categories or tags,
   // and a deleted one lands on all, as a dead feed does (the categories
   // plan's Review Focus 5; nav's suite drives it through a hash).
   it("maps a category token to itself when known, whatever the category mode, and a dead one to all", () => {
      expect(CATEGORY_PREFIX).toBe("c:")
      expect(laneOf(["c:3"], known)).toEqual({ kind: "ordered", token: "c:3" })
      expect(laneOf(["c:0"], known)).toEqual({ kind: "ordered", token: "c:0" }) // id 0 is a branch
      expect(laneOf(["c:none"], known)).toEqual({ kind: "ordered", token: "c:none" })
      expect(laneOf(["c:9"], known)).toEqual(all) // deleted
      expect(laneOf(["c:3"], () => false)).toEqual(all)
      const asked: string[] = []
      laneOf(["c:3"], (t) => (asked.push(t), true))
      expect(asked).toEqual(["c:3"]) // never t:c:3
   })

   it("reads ~saved with a category as the plain saved queue: a branch is no ★ Saved scope", () => {
      const plain = { kind: "saved", token: "saved", scope: null }
      expect(laneOf(["~saved", "c:3"], known)).toEqual(plain)
      expect(laneOf(["c:none", "~saved"], known)).toEqual(plain)
   })

   it("scopes a query to a category lane, as to any ordered lane other than all", () => {
      expect(laneOf(["q:climate", "c:3"], known)).toEqual({
         kind: "search",
         token: "search",
         q: "climate",
         scope: "c:3",
      })
      expect(laneOf(["c:none", "q:x"], known)).toMatchObject({ kind: "search", scope: "c:none" })
      expect(laneOf(["q:x", "c:9"], known)).toMatchObject({ kind: "search", scope: null }) // a dead branch
   })

   it("maps a dead lane (a token known() rejects) to all", () => {
      expect(laneOf(["9"], known)).toEqual(all)
      expect(laneOf(["gone"], known)).toEqual(all)
      expect(laneOf(["w:pear"], known)).toEqual(all)
      expect(laneOf(["@2:news"], known)).toEqual(all) // a legacy peer-store token is a dead tag
   })

   it("asks known() the API token, never the hash token", () => {
      const asked: string[] = []
      laneOf(["7"], (t) => (asked.push(t), true))
      laneOf(["news"], (t) => (asked.push(t), true))
      laneOf(["w:apple"], (t) => (asked.push(t), true))
      expect(asked).toEqual(["f:7", "t:news", "w:apple"])
   })

   it("maps a multi-token union to all (D37)", () => {
      expect(laneOf(["news", "7"], known)).toEqual(all)
      expect(laneOf(["news", "7", "q:x"], known)).toEqual(all)
   })

   it("maps a query to search, its one companion to the scope when it is an ordered lane other than all", () => {
      expect(laneOf(["q:climate"], known)).toEqual({ kind: "search", token: "search", q: "climate", scope: null })
      expect(laneOf(["q:climate", "news"], known)).toEqual({
         kind: "search",
         token: "search",
         q: "climate",
         scope: "t:news",
      })
      expect(laneOf(["0", "q:c++"], known)).toEqual({ kind: "search", token: "search", q: "c++", scope: "f:0" })
      expect(laneOf(["q:x", "w:apple"], known)).toMatchObject({ scope: "w:apple" })
      expect(laneOf(["q:"], known)).toEqual({ kind: "search", token: "search", q: "", scope: null })
   })

   it("searches everything when the companion is a set lane, a dead lane or another query", () => {
      expect(laneOf(["q:x", "~saved"], known)).toMatchObject({ kind: "search", scope: null })
      expect(laneOf(["~saved", "q:x"], known)).toMatchObject({ kind: "search", scope: null }) // a query wins the pair
      expect(laneOf(["q:x", "gone"], known)).toMatchObject({ kind: "search", scope: null })
      expect(laneOf(["q:x", "q:y"], known)).toMatchObject({ kind: "search", q: "x", scope: null })
   })
})

// The Settings page's addresses (D206): `#settings`,
// `#settings/<section>` and `#settings/<section>/<sub>`, a reserved position
// the reader's grammar never names (a position is a canonical id; a lane is
// named after the `!`).
describe("settingsOf — the Settings page's addresses", () => {
   it("reads #settings, a section and a URI-encoded sub", () => {
      expect(SETTINGS_POS).toBe("settings")
      expect(settingsOf("settings")).toEqual({ section: null, sub: null })
      expect(settingsOf("settings/recipes")).toEqual({ section: "recipes", sub: null })
      expect(settingsOf("settings/feeds/0")).toEqual({ section: "feeds", sub: "0" })
      expect(settingsOf("settings/feeds/tag%3Anews")).toEqual({ section: "feeds", sub: "tag:news" })
      // A sub is the section's, slashes and all.
      expect(settingsOf("settings/recipes/a%2Fb/c")).toEqual({ section: "recipes", sub: "a/b/c" })
   })

   it("an unknown section is Settings with no section; a malformed escape is no sub", () => {
      expect(settingsOf("settings/nope")).toEqual({ section: null, sub: null })
      expect(settingsOf("settings/nope/7")).toEqual({ section: null, sub: null })
      expect(settingsOf("settings/")).toEqual({ section: null, sub: null })
      expect(settingsOf("settings/feeds/")).toEqual({ section: "feeds", sub: null })
      expect(settingsOf("settings/feeds/%E0%A4%A")).toEqual({ section: "feeds", sub: null })
   })

   it("is null for every reader hash and foreign fragment", () => {
      for (const h of ["", "12", "12!news", "!~saved", "!settings", "settingsx", "settingsx/feeds", "access_token=x"])
         expect(settingsOf(h)).toBeNull()
   })

   it("takes the position only: `!tokens` after it are no part of an address", () => {
      expect(settingsOf("settings!~saved")).toEqual({ section: null, sub: null })
      expect(settingsOf("settings/feeds/7!news")).toEqual({ section: "feeds", sub: "7" })
   })
})

describe("settingsHash — the address of a place", () => {
   it("writes #settings, a section, and a sub URI-encoded, its `!` too, so settingsOf reads it back", () => {
      expect(settingsHash(null)).toBe("#settings")
      expect(settingsHash(null, "x")).toBe("#settings")
      expect(settingsHash("store")).toBe("#settings/store")
      expect(settingsHash("feeds", "0")).toBe("#settings/feeds/0")
      expect(settingsHash("feeds", "tag:news")).toBe("#settings/feeds/tag%3Anews")
      for (const sub of ["0", "new", "tag:news", "sources:tree", "a b/c!d+e%f"])
         expect(settingsOf(settingsHash("recipes", sub).substring(1))).toEqual({ section: "recipes", sub })
   })
})

describe("updateHash — the reader's hash writer", () => {
   afterEach(() => vi.unstubAllGlobals())
   const stub = (hash: string) => {
      const h = { pushState: vi.fn(), replaceState: vi.fn() }
      vi.stubGlobal("location", { hash })
      vi.stubGlobal("history", h)
      return h
   }

   it("writes `#pos!tokens`, pushed or replaced", () => {
      const h = stub("#3")
      updateHash(7, ["news"])
      updateHash(-1, [], true)
      expect(h.pushState).toHaveBeenCalledWith(null, "", "#7!news")
      expect(h.replaceState).toHaveBeenCalledWith(null, "", "#")
   })

   // A landing that ends under Settings (one in flight when it opened, a
   // placeholder a reader setting re-derives, the boot under a reloaded
   // Settings page) leaves Settings' history entries alone: the reader's
   // position stays in the entry beneath them (D206).
   it("writes nothing while the URL holds a Settings address", () => {
      const h = stub("#settings/reading")
      updateHash(7, ["news"])
      updateHash(-1, [], true)
      expect(h.pushState).not.toHaveBeenCalled()
      expect(h.replaceState).not.toHaveBeenCalled()
   })
})

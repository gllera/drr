// @vitest-environment node
// No DOM: this suite is pure logic, so it skips jsdom construction (~0.7s/file).
// search.ts is a leaf (RDR-29), so it is imported for real with no mock of the
// data layer; the static engine's cases are in search-static.test.ts.
import { readFileSync } from "node:fs"
import { dirname, join } from "node:path"
import { fileURLToPath } from "node:url"
import { describe, expect, it } from "vitest"

import * as search from "./search"

describe("search.ts is a leaf (RDR-29)", () => {
   // The fake server, the vectors tests, the list and the picker import it with
   // no mock: one import of the data layer here would put its module-load fetch
   // back into every one of them. Any quote style counts as an import.
   it("imports nothing but the format constants", () => {
      const src = readFileSync(join(dirname(fileURLToPath(import.meta.url)), "search.ts"), "utf8")
      const specs = [...src.matchAll(/\bfrom\s+["'`]([^"'`]+)["'`]|\bimport\s*\(?\s*["'`]([^"'`]+)["'`]/g)].map(
         (m) => m[1] ?? m[2],
      )
      expect(specs).toEqual(["./format.legacy"])
   })
})

describe("fold", () => {
   // The same vector table as backend TestFoldSearchText — the two
   // implementations are a byte-for-byte contract.
   it.each([
      ["", ""],
      ["Hello, World!", "hello world"],
      ["  --foo__bar  42  ", "foo bar 42"],
      ["don't", "don t"],
      ["Café Éclair", "cafe eclair"],
      ["éclair", "eclair"],
      ["İstanbul", "istanbul"],
      ["STRAẞE", "straße"],
      ["ΓΛΩΣΣΑΣ", "γλωσσασ"],
      ["γλώσσας", "γλωσσασ"],
      ["日本語のニュース", "日本語のニュース"],
      ["...a...", "a"],
      ["ﬁle", "ﬁle"], // NFD (not NFKD) leaves the ﬁ ligature intact
      ["foo😀bar", "foo bar"], // emoji is neither letter nor number → a separator
      ["́abc", "abc"], // an orphan combining mark (Mn) is stripped
      ["٤٢", "٤٢"], // Arabic-Indic digits are \p{N}, kept as a word
   ])("fold(%j) = %j", (input, want) => {
      expect(search.fold(input)).toBe(want)
   })
})

// RDR8 — the fold→raw offset mapping behind the list's <mark>s. The fold is not
// length-preserving, so these cases pin that a match found in folded space comes
// back as the RAW characters it came from, and that a query word can never mark
// text it did not match.
describe("matchSpans", () => {
   const marked = (title: string, query: string) => search.matchSpans(title, query).map(([s, e]) => title.slice(s, e))

   it("returns the raw slices the folded match came from", () => {
      expect(marked("Climate talks in Berlin", "climate berlin")).toEqual(["Climate", "Berlin"])
   })

   it("maps back across characters the fold changed length on", () => {
      // NFD expands é into e+U+0301 and the mark is then stripped, so the folded
      // offsets run ahead of the raw ones from that point on.
      expect(marked("Café Éclair au chocolat", "eclair chocolat")).toEqual(["Éclair", "chocolat"])
      expect(marked("İstanbul today", "istanbul")).toEqual(["İstanbul"])
      expect(marked("STRAẞE map", "straße")).toEqual(["STRAẞE"])
      // Final sigma: the query folds ς→σ, so it must still find the raw word.
      expect(marked("γλώσσας today", "γλωσσας")).toEqual(["γλώσσας"])
   })

   it("maps back across astral code points (surrogate pairs)", () => {
      // The emoji folds to a separator, so the words either side stay separate
      // and the offsets after it are 2 code units ahead of the folded ones.
      expect(marked("𝐀lpha 😀 beta", "beta")).toEqual(["beta"])
   })

   it("matches inside a word, not just at its start (the scan's own substring rule)", () => {
      expect(marked("Unclimatic weather", "climat")).toEqual(["climat"])
   })

   it("merges overlapping matches instead of nesting them", () => {
      expect(marked("banana", "ban ana")).toEqual(["banana"])
   })

   it("returns nothing for an empty query, an empty title, or no match", () => {
      expect(search.matchSpans("Climate", "")).toEqual([])
      expect(search.matchSpans("", "climate")).toEqual([])
      expect(search.matchSpans("Climate", "zzz")).toEqual([])
      // A query of pure separators folds to no words at all.
      expect(search.matchSpans("Climate", "  --  ")).toEqual([])
   })

   it("never marks across a word gap — the separator collapse is not a match site", () => {
      // "a b" folds to "a b"; the single folded space stands for "  --  " in the
      // raw text, and no query word contains a space, so nothing can match it.
      expect(search.matchSpans("a  --  b", "a b")).toEqual([
         [0, 1],
         [7, 8],
      ])
   })
})

describe("shortQuery", () => {
   it("is true only when no folded word reaches SEARCH_GRAM runes", () => {
      expect(search.shortQuery("ab")).toBe(true)
      expect(search.shortQuery("ab cd")).toBe(true)
      expect(search.shortQuery("abc")).toBe(false)
      expect(search.shortQuery("ab cde")).toBe(false)
      expect(search.shortQuery("日本")).toBe(true)
      expect(search.shortQuery("日本語")).toBe(false)
      expect(search.shortQuery("  ")).toBe(true)
   })
})

// @vitest-environment node
// The 3-letter rule's shared vectors: backend/engine/testdata/search-vectors.json
// is the table the Go side (engine.TestBuildMatchVectors) checks BuildMatch
// against (spec §4.3; step-3 design §8, Review Focus #6; D68 fixes its shape).
// A row whose match is null is a query the server refuses with a 400, which the
// reader must never send. A match ending in `*` is one whose last word the index
// matches as a prefix, which is the word the list highlights as a prefix. The
// quoted words are the folded words the index looks up. All three count or
// fold the same way on both sides, so each is pinned here against Go's answer.
import { readFileSync } from "node:fs"
import { dirname, join } from "node:path"
import { fileURLToPath } from "node:url"
import { describe, expect, it } from "vitest"

// search.ts is a leaf (RDR-29): imported for real, with no mock.
import { fold, matchSpans, queryWords, shortQuery } from "./search"

interface SearchVector {
   q: string
   match: string | null
}

const here = dirname(fileURLToPath(import.meta.url))
const doc = JSON.parse(readFileSync(join(here, "../../../backend/engine/testdata/search-vectors.json"), "utf8")) as {
   vectors: SearchVector[]
}
const rows = doc.vectors.map((v): [string, string | null] => [v.q, v.match])
const matched = rows.filter((r): r is [string, string] => r[1] !== null)

// The words BuildMatch quotes, in order: each "…" in the match, "" unescaped to ".
const quotedWords = (match: string): string[] =>
   [...match.matchAll(/"((?:[^"]|"")*)"/g)].map((m) => m[1].replace(/""/g, '"'))

describe("search vectors shared with the Go engine", () => {
   it("has the table", () => {
      expect(rows.length).toBeGreaterThanOrEqual(20)
   })

   it.each(rows)("shortQuery(%j) is true exactly when BuildMatch gives %j", (q, match) => {
      expect(shortQuery(q)).toBe(match === null)
   })

   // A one-word title made of the query's last folded word plus "zz" can match
   // that word only as a prefix, never as a whole word. So the title is marked
   // exactly when the highlight rule treats the last word as a prefix, which
   // must be exactly when BuildMatch gives it a `*`.
   it.each(rows)("matchSpans prefixes the last word of %j exactly when BuildMatch gives %j a *", (q, match) => {
      const words = fold(q).split(" ")
      const marked = matchSpans(`${words[words.length - 1]}zz`, q).length > 0
      expect(marked).toBe(match?.endsWith("*") ?? false)
   })

   // The same word count is not enough: a fold divergence on one of the table's
   // own inputs would keep every length, and so both assertions above, intact.
   it.each(matched)("queryWords(%j) are the words BuildMatch quotes in %j", (q, match) => {
      expect(queryWords(q)).toEqual(quotedWords(match))
   })
})

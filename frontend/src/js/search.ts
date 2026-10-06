// search.ts — the pure half of title search: the fold, the highlight spans and
// the short-query rule. A LEAF (RDR-29): it imports nothing but the format
// constants, so the fake server, the vectors tests, the list and the picker
// import it without the data layer. The static bloom/shard engine lives in
// search-static.ts until step 5j.2 deletes it.
import { SEARCH_GRAM } from "./format.legacy"

// fold mirrors the backend's foldSearchText (db_meta.go) byte-for-byte —
// the parity is enforced by the e2e contract test. Whole-string passes (a
// shard parse folds 5k titles, so per-rune regex calls add up): NFD before
// lowercasing neutralizes the Go-simple vs JS-full case-mapping divergences
// (İ, ẞ); ς→σ patches JS's only other context-sensitive mapping, the final
// sigma toLowerCase produces; everything that isn't a letter or number
// separates words, single-space joined.
const SEP = /[^\p{L}\p{N}]+/u
const MARKS = /\p{Mn}+/gu
// The per-CHARACTER half of the fold, shared with foldTrace below. Both passes
// must agree code point for code point — foldTrace verifies its own output
// against fold() and degrades to no highlighting when they disagree — so the
// transform they share is written once rather than mirrored.
const foldChars = (s: string): string => s.normalize("NFD").replace(MARKS, "").toLowerCase().replaceAll("ς", "σ")

export function fold(s: string): string {
   return foldChars(s)
      .split(SEP)
      .filter((w) => w.length > 0)
      .join(" ")
}

// ── Term highlighting (RDR8) ─────────────────────────────────────────────────
// The list marks the matched terms inside a search row's title, and the match
// has to be computed on the SAME fold the hit was — matching the raw title
// would miss every case/accent difference the fold exists to erase, so the
// highlight would disagree with the hit that put the row on screen.
//
// Folding is NOT length-preserving: NFD expands, combining marks vanish,
// separator runs collapse to a single space, and a few code points lowercase to
// a different width. A folded offset therefore says nothing about a raw one.
// foldTrace re-folds the title ONE CODE POINT AT A TIME, recording the raw
// range each folded code UNIT came from, and then verifies its output against
// fold() itself: identical strings mean the per-character walk took the same
// path as the whole-string one, so the mapping is sound. Anything else (a
// normalization or case corner where the two passes legitimately differ —
// canonical reordering across a non-Mn mark is the realistic one) returns null
// and the caller renders the title unmarked. Highlighting is a hint; being
// silently wrong about WHICH characters matched is worse than not marking.
const SEP_ONE = /[^\p{L}\p{N}]/u

interface FoldTrace {
   folded: string
   from: number[] // raw index where the code point behind folded[k] starts
   to: number[] // ...and where it ends (exclusive)
}

function foldTrace(raw: string): FoldTrace | null {
   const out: string[] = []
   const from: number[] = []
   const to: number[] = []
   let pendingGap = false // a separator run seen since the last emitted character
   let i = 0
   for (const cp of raw) {
      const start = i
      i += cp.length
      const f = foldChars(cp)
      for (const c of f) {
         if (SEP_ONE.test(c)) {
            pendingGap = true
            continue
         }
         // The split/filter/join in fold() collapses a separator run to one
         // space and drops it at either end — hence the "something emitted
         // already" guard, and no trailing flush.
         if (pendingGap && out.length > 0) {
            out.push(" ")
            from.push(start)
            to.push(start)
         }
         pendingGap = false
         out.push(c)
         // One from/to entry per code UNIT, because the offsets indexOf hands
         // back below are code-unit offsets into the joined string.
         for (let k = 0; k < c.length; k++) {
            from.push(start)
            to.push(i)
         }
      }
   }
   const folded = out.join("")
   return folded === fold(raw) ? { folded, from, to } : null
}

// One-slot memo: the list folds the SAME query once per rendered row, the row
// fill re-runs on every refresh(), shortQuery runs on every keystroke and
// search() on every debounced query — all four ask the same question of the same
// string, so it is folded and split once.
let wordsMemo: { q: string; words: string[] } | null = null
export function queryWords(query: string): string[] {
   if (wordsMemo?.q !== query) {
      wordsMemo = {
         q: query,
         words: fold(query)
            .split(" ")
            .filter((w) => w.length > 0),
      }
   }
   return wordsMemo.words
}

// The RAW-string ranges a search row should <mark> for `query` — every
// occurrence of every query word, merged where they overlap so a stretch gets
// one mark rather than nested ones. Empty when the query is empty, when nothing
// matches, or when the fold mapping could not be verified (above).
export function matchSpans(title: string, query: string): Array<[number, number]> {
   if (!title || !query) return []
   const words = queryWords(query)
   if (words.length === 0) return []
   const tr = foldTrace(title)
   if (!tr) return []
   const hits: Array<[number, number]> = []
   for (const w of words)
      for (let at = tr.folded.indexOf(w); at !== -1; at = tr.folded.indexOf(w, at + 1))
         hits.push([tr.from[at], tr.to[at + w.length - 1]])
   hits.sort((a, b) => a[0] - b[0] || a[1] - b[1])
   const merged: Array<[number, number]> = []
   for (const [s, e] of hits) {
      const last = merged[merged.length - 1]
      if (last && s <= last[1]) last[1] = Math.max(last[1], e)
      else merged.push([s, e])
   }
   return merged
}

// shortQuery reports whether q has no word long enough to feed the blooms —
// such a query can't prune shards, so search() scans only the latest tail
// (the UI shows a hint instead of silently downloading the whole archive).
export function shortQuery(q: string): boolean {
   return !queryWords(q).some((w) => [...w].length >= SEARCH_GRAM)
}

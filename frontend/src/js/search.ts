// search.ts — the pure half of title search: the fold, the 3-letter rule, the
// highlight spans and the search bar's notes. A LEAF (RDR-29): it imports nothing
// but the generated format constants, so the fake server, the vectors tests, the
// list and the picker import it without the data layer. Search itself is the
// server's (GET /api/list?lane=search, spec §4.3).
import { SEARCH_CAP, SEARCH_MIN_RUNES } from "./format.gen"

// fold mirrors the engine's Fold (backend/engine/fold.go) byte for byte:
// fold.vectors.test.ts checks it against the table the Go side checks too. The
// FTS index stores the server's fold and the highlight runs over this one, so
// the two must agree (spec §4.3). NFD before lowercasing neutralizes the
// Go-simple vs JS-full case-mapping divergences (İ, ẞ); ς→σ patches JS's only
// other context-sensitive mapping, the final sigma toLowerCase produces;
// everything that isn't a letter or number separates words, single-space joined.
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

// isLong is the 3-letter rule (spec §4.3) on one folded word, in CODE POINTS:
// the unit FTS5's prefix='3' and engine.BuildMatch count, never bytes or UTF-16
// units. It decides whether a query is sent at all (shortQuery) and whether its
// last word matches as a prefix (matchSpans), as BuildMatch decides its `*`.
// Exported for the fake server (5a.2a), so the rule has one home on the client.
export function isLong(word: string): boolean {
   return [...word].length >= SEARCH_MIN_RUNES
}

// The RAW-string ranges a search row should <mark> for `query`, by the server's
// own match rule (spec §4.3, §5.3): every query word but the last, and a last
// word under SEARCH_MIN_RUNES code points, matches a WHOLE folded word; a last
// word of SEARCH_MIN_RUNES or more matches a word PREFIX. A match never starts
// inside a word. Every occurrence is marked, merged where they overlap so a
// stretch gets one mark rather than nested ones. Empty when the query is empty,
// when nothing matches, or when the fold mapping could not be verified (above).
export function matchSpans(title: string, query: string): Array<[number, number]> {
   if (!title || !query) return []
   const words = queryWords(query)
   if (words.length === 0) return []
   const tr = foldTrace(title)
   if (!tr) return []
   const lastIndex = words.length - 1
   const lastIsPrefix = isLong(words[lastIndex])
   const hits: Array<[number, number]> = []
   // fold() joins words with ONE space, so a title word starts at 0 and one past
   // every space.
   for (let at = 0; at < tr.folded.length; ) {
      const space = tr.folded.indexOf(" ", at)
      const end = space === -1 ? tr.folded.length : space
      const word = tr.folded.slice(at, end)
      for (let i = 0; i < words.length; i++) {
         const w = words[i]
         if (word === w || (i === lastIndex && lastIsPrefix && word.startsWith(w)))
            hits.push([tr.from[at], tr.to[at + w.length - 1]])
      }
      at = end + 1
   }
   hits.sort((a, b) => a[0] - b[0] || a[1] - b[1])
   const merged: Array<[number, number]> = []
   for (const [s, e] of hits) {
      const last = merged[merged.length - 1]
      if (last && s <= last[1]) last[1] = Math.max(last[1], e)
      else merged.push([s, e])
   }
   return merged
}

// shortQuery reports whether q has no word of SEARCH_MIN_RUNES code points. The
// server refuses such a query with a 400, so the reader sends nothing and the
// search bar says "Type at least 3 letters" instead (spec §4.3, §5.3).
export function shortQuery(q: string): boolean {
   return !queryWords(q).some(isLong)
}

// Why a search came back empty without matching anything, in the search bar's
// words (step-5 design §8.3), by the view's note: the query never ran (spec
// §4.3's 3-letter rule, or over D57's 1,024 bytes), or it ran out of time
// (D55's 503). The bar shows them as they are, the empty state as a sentence.
export const UNRUN_NOTES: Readonly<Record<string, string>> = {
   short: `Type at least ${SEARCH_MIN_RUNES} letters`,
   long: "That query is too long — shorten it",
   timeout: "Search took too long — try a longer word",
}

// The search bar's note for a truncated result (spec §5.3, RDR-21), passed the
// generated SEARCH_RANK_WINDOW. 0 ranks every match exactly; N > 0 ranks only
// the newest N matches (D65, pending), and then the note must say so.
export function truncationNote(rankWindow: number): string {
   const among = rankWindow > 0 ? ` among the newest ${rankWindow.toLocaleString("en")}` : ""
   return `Showing the ${SEARCH_CAP} best matches${among} — refine to narrow`
}

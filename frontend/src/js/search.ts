// Title search over the meta/ pack series.
// Each finalized shard holds META_PACK_SIZE (5,000) entries — a tenth of an
// idx pack: finalized meta/<n>.gz = bloom[SEARCH_BLOOM_BYTES] ‖ JSONL, the latest
// meta/L<seq>.gz tail is JSONL only (always scanned), and meta/s<mp>.gz
// concatenates the finalized blooms so a query fetches only shards that can
// match. Matching is AND of folded substring tests per query word — the blooms
// only prune (false positives cost one shard fetch; false negatives are
// impossible), so the Go/TS folding parity below is a recall optimization,
// not a correctness gate, except for the query side which only ever folds in TS.
import { cachedPromise, lazySlot, makeLRU, type LRU } from "./cache"
import * as data from "./data"
import { activeStore, type Store } from "./data"
import { META_PACK_SIZE, SEARCH_BLOOM_BYTES, SEARCH_BLOOM_K, SEARCH_GRAM, type IMetaWire } from "./format.legacy"
import { keyAt } from "./names"

// One search result: the shard entry plus its global position (chron =
// shard base + line index; the existing nav addressing takes over from here).
export interface ISearchHit {
   chron: number
   f: number
   w: number
   t: string
}

// The coverage gate: metaReady() checks that the finalized meta shards the
// store names, plus the tail (mt), fully cover the store — meaning every meta
// shard (finalized + tail) is present and consistent with this db.gz.
export function available(): boolean {
   return data.metaReady()
}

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
function queryWords(query: string): string[] {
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

// wordGrams mirrors eachSearchGram for a single folded word: SEARCH_GRAM-rune
// sliding windows, never spanning word gaps.
function wordGrams(word: string): string[] {
   const runes = [...word]
   const out: string[] = []
   for (let i = 0; i + SEARCH_GRAM <= runes.length; i++) out.push(runes.slice(i, i + SEARCH_GRAM).join(""))
   return out
}

// bloomBits mirrors db_meta.go bloomBits: FNV-1a-64 over the gram's UTF-8
// bytes, double-hashed as h1=low32 / h2=high32|1. The Go side reduces probe
// indices with uint32 wraparound then a power-of-two mask; 2^32 is a multiple
// of the bit count, so plain exact-integer % here lands on the same bits.
const FNV_OFFSET = 0xcbf29ce484222325n
const FNV_PRIME = 0x100000001b3n
const MASK64 = 0xffffffffffffffffn
const utf8 = new TextEncoder()
export function bloomBits(gram: string): number[] {
   let h = FNV_OFFSET
   for (const b of utf8.encode(gram)) {
      h = ((h ^ BigInt(b)) * FNV_PRIME) & MASK64
   }
   const h1 = Number(h & 0xffffffffn)
   const h2 = Number(((h >> 32n) & 0xffffffffn) | 1n)
   const out: number[] = []
   for (let i = 0; i < SEARCH_BLOOM_K; i++) out.push((h1 + i * h2) % (SEARCH_BLOOM_BYTES * 8))
   return out
}

// bloomHas takes precomputed probe indices (one bloomBits result) so a query
// hashes each gram once, not once per scanned shard.
function bloomHas(blooms: Uint8Array, shardOff: number, bits: number[]): boolean {
   for (const bit of bits) {
      if ((blooms[shardOff + (bit >> 3)] & (1 << (bit & 7))) === 0) return false
   }
   return true
}

interface Shard {
   entries: IMetaWire[]
   folded: string[] // fold(entry.t), computed once per shard
}

// The cards themselves come from data.loadMetaPack — the same parse, in the
// same per-snapshot cache, the list reads its rows from — so a shard the list
// scrolled through is never gunzipped and parsed a second time for a query.
function makeShard(entries: IMetaWire[]): Shard {
   return { entries, folded: entries.map((e) => fold(e.t ?? "")) }
}

// Everything below is lazy: nothing is fetched until the first query, so
// boot stays O(1). All three loaders follow data.ts's retry discipline —
// a rejected promise clears its slot so the next query refetches.
//
// Per-store (docs/MULTI-STORE-SPEC.md §11.1): the lazy fetch slots, LRUs and the
// delta-fold memo hang off a per-Store record, keyed in a WeakMap by the active
// Store. A query always runs against the active store — every data read below
// (storeNames, metaReady, fetchPackBytes, deltaArticles) goes through its data.*
// exports — so the partition only keeps each store's caches apart across a lane
// switch.
interface SearchState {
   loadSummary: () => Promise<Uint8Array>
   loadLatest: () => Promise<Shard>
   shardCache: LRU<Promise<Shard>, string> // keyed by object name (loadShard)
   hitCache: LRU<Promise<HitSet>, string>
   deltaShardCache: { arts: IArticle[]; shard: Shard } | null
}

function makeState(): SearchState {
   return {
      // The meta summary: every meta key comes from the snapshot's resolved name
      // list (data.storeNames, docs/MANIFEST-SPEC.md §4.5).
      loadSummary: lazySlot(async () => {
         const nf = data.numFinalizedMeta()
         const ssum = data.storeNames().ssum
         if (!ssum) throw new Error("meta summary: the store names none")
         const blooms = new Uint8Array(await data.fetchPackBytes(ssum.key, false))
         if (blooms.length !== nf * SEARCH_BLOOM_BYTES)
            throw new Error(`meta summary: ${blooms.length} bytes for ${nf} shards`)
         return blooms
      }),
      // The latest tail: the series' tail POSITION — under a legacy root that is
      // the L<tailGen> generation, not L<seq>, since a live delta chain runs seq
      // ahead of the last consolidated tail.
      loadLatest: lazySlot(() => {
         const meta = data.storeNames().meta
         if (meta.tail < 0) throw new Error("meta tail: the store names none")
         return data.loadMetaPack(meta.tail).then(makeShard)
      }),
      shardCache: makeLRU<Promise<Shard>, string>(8),
      hitCache: makeLRU<Promise<HitSet>, string>(8),
      deltaShardCache: null,
   }
}

const stateBy = new WeakMap<Store, SearchState>()
function stateOf(store: Store): SearchState {
   let s = stateBy.get(store)
   if (!s) {
      s = makeState()
      stateBy.set(store, s)
   }
   return s
}

// Keyed by the shard's object name, not its position, so the folded shards
// survive invalidate(): a name is write-once (docs/MANIFEST-SPEC.md §4), so an
// unchanged name is unchanged bytes, and a compaction's fresh stem misses.
function loadShard(st: SearchState, n: number): Promise<Shard> {
   const key = keyAt(data.storeNames().meta, n, `meta shard ${n}`)
   return cachedPromise(st.shardCache, key, () => data.loadMetaPack(n).then(makeShard))
}

// The resident delta chain projected as a synthetic Shard so the newest chrons
// (which no meta shard covers) run through matchShard like any other shard —
// one home for the fold-match / expiry-skip / hit-shaping semantics, and the
// titles fold once per snapshot rather than once per keystroke. Memoized on the
// chain array's identity (data.ts reassigns it wholesale on refresh; invalidate
// also clears it).
function deltaShard(st: SearchState): Shard {
   const arts = data.deltaArticles()
   if (st.deltaShardCache?.arts !== arts) {
      st.deltaShardCache = { arts, shard: makeShard(arts.map(data.metaCardOf)) }
   }
   return st.deltaShardCache.shard
}

// A SCOPED query (RDR8, "search within this tag"): the hits must ALSO belong to
// this feed membership — nav's own `filter.feeds` map (feed id → lower bound),
// handed over as plain data so the membership rule stays nav's. `key` identifies
// the scope inside the hit cache: one query under two scopes is two hit sets.
//
// The scope is applied DURING the scan rather than to the finished hit list,
// because the scan stops at `cap`: intersecting afterwards would let a common
// word fill the cap from other lanes and hand a narrow scope nothing at all.
export interface SearchScope {
   key: string
   feeds: ReadonlyMap<number, number>
}

function matchShard(shard: Shard, baseChron: number, words: string[], max: number, scope?: SearchScope): ISearchHit[] {
   const hits: ISearchHit[] = []
   // Newest-first within the shard, like the shard order of the outer scan —
   // the first `max` collected are exactly the `max` the consumer keeps (a
   // frequent word against a full shard would otherwise build tens of thousands
   // of hit objects per keystroke just to be discarded).
   for (let i = shard.folded.length - 1; i >= 0 && hits.length < max; i--) {
      const folded = shard.folded[i]
      if (!words.every((w) => folded.includes(w))) continue
      const e = shard.entries[i]
      const feed = data.db.feeds?.[e.f]
      // Expired articles (chron < their feed's add_idx) are logically deleted
      // everywhere else (list/nav/counts); search must not resurrect them.
      // A deleted feed keeps the status quo (tombstone render). The optional
      // chain is load-bearing: search.test.ts's mock db omits `feeds`
      // (production data.init always normalizes it).
      if (feed && baseChron + i < feed.add_idx) continue
      // The scope test mirrors nav's filter.matches feed branch — a member id
      // whose lower bound this chron clears — so a scoped query walks exactly
      // the lane the reader would.
      if (scope) {
         const bound = scope.feeds.get(e.f)
         if (bound === undefined || baseChron + i < bound) continue
      }
      hits.push({ chron: baseChron + i, f: e.f, w: e.w, t: e.t ?? "" })
   }
   return hits
}

// shortQuery reports whether q has no word long enough to feed the blooms —
// such a query can't prune shards, so search() scans only the latest tail
// (the UI shows a hint instead of silently downloading the whole archive).
export function shortQuery(q: string): boolean {
   return !queryWords(q).some((w) => [...w].length >= SEARCH_GRAM)
}

// search yields batches of hits, newest shard first (latest tail, then
// finalized nf-1..0), one batch per shard that matched, stopping once `limit`
// hits are collected. Matching is AND of folded substring tests per query
// word; candidate shards must hold every gram of every bloom-sized word. A
// missing/broken latest tail degrades to finalized-only (warn); a missing
// summary rejects — the caller decides how to surface that.
export async function* search(
   q: string,
   limit = Infinity,
   scope?: SearchScope,
): AsyncGenerator<ISearchHit[], void, void> {
   const words = queryWords(q)
   if (words.length === 0) return
   // Self-gate: a boot deep-link (#!q:…) reaches search() via nav.fromHash
   // before the interactive availability check runs. When the meta series (the
   // named shards + mt) doesn't fully cover the store, scanning a partial index
   // would give inconsistent results — yield nothing (fails safe) instead.
   if (!data.metaReady()) return

   const st = stateOf(activeStore())
   const nf = data.numFinalizedMeta()
   // wordGrams already yields nothing for words shorter than SEARCH_GRAM.
   const gramBits = words.flatMap(wordGrams).map(bloomBits)
   // Kick the summary fetch off before the latest tail is awaited: the two
   // are independent, so the first query of a session overlaps their round
   // trips (lazySlot caches both afterwards; its catch keeps an early return
   // from leaving the rejection unhandled).
   const summary = nf > 0 && gramBits.length > 0 ? st.loadSummary() : null
   let remaining = limit

   // Delta overlay: the newest chrons live in the resident chain, which no
   // meta shard covers — scan it first (newest-first, in memory, no bloom
   // needed at ≤ MAX_DELTAS small batches), via matchShard over the synthetic
   // delta shard so expiry/tombstone handling stays single-sourced.
   if (data.deltaArticles().length > 0 && remaining > 0) {
      const hits = matchShard(deltaShard(st), data.tailCovered(), words, remaining, scope)
      remaining -= hits.length
      if (hits.length > 0) yield hits
   }

   // The meta tail exists only once something was consolidated (mt > 0): an
   // all-delta store must not fetch a name that was never written — the
   // isLatest 404 path would trigger the guarded reload for a healthy store.
   if ((data.db.mt ?? 0) > 0 && remaining > 0) {
      try {
         const latest = await st.loadLatest()
         const hits = matchShard(latest, nf * META_PACK_SIZE, words, remaining, scope)
         remaining -= hits.length
         if (hits.length > 0) yield hits
      } catch (e) {
         console.warn("search: latest tail unavailable, scanning finalized shards only", e)
      }
   }

   if (!summary || remaining <= 0) return
   const blooms = await summary
   for (let p = nf - 1; p >= 0 && remaining > 0; p--) {
      if (!gramBits.every((bits) => bloomHas(blooms, p * SEARCH_BLOOM_BYTES, bits))) continue
      const hits = matchShard(await loadShard(st, p), p * META_PACK_SIZE, words, remaining, scope)
      remaining -= hits.length
      if (hits.length > 0) yield hits
   }
}

// The hit-set for one query, fully resolved and cached. Drives the pull/dedup/cap
// loop once per (query, cap) pair; subsequent calls for the same query string
// return the resolved promise from the LRU (string-keyed; 8 slots) without
// re-scanning. A rejected promise is dropped from its slot so the next call
// retries. Returns ascending-sorted chrons so nav's setLeft/setRight work directly.
export interface HitSet {
   chrons: number[]
   truncated: boolean
   cards: Map<number, import("./format.legacy").IMetaWire>
}

// `cap` must be constant per query key: the cache is keyed on the query (plus
// the scope key, RDR8) and ignores `cap` on a hit, so a varying cap for the same
// query would silently return the first cap's result. nav always passes the
// fixed SEARCH_CAP.
export function loadHits(query: string, cap: number, scope?: SearchScope): Promise<HitSet> {
   // Two scopes over one query are two hit sets, so the scope key joins the
   // cache key. An unscoped query keeps the bare query as its key — byte-identical
   // caching for the case that existed before scoping did.
   const key = scope ? JSON.stringify([query, scope.key]) : query
   return cachedPromise(stateOf(activeStore()).hitCache, key, async () => {
      const chrons: number[] = []
      const cards = new Map<number, import("./format.legacy").IMetaWire>()
      let truncated = false
      if (query) {
         outer: for await (const batch of search(query, cap + 1, scope)) {
            for (const h of batch) {
               if (chrons.length >= cap) {
                  truncated = true
                  break outer
               }
               if (!cards.has(h.chron)) {
                  chrons.push(h.chron)
                  // The scan already parsed this shard entry's {f,w,t}; keep it so
                  // renderSearch builds rows without re-reading the meta packs.
                  cards.set(h.chron, { f: h.f, w: h.w, t: h.t })
               }
            }
         }
      }
      chrons.sort((a, b) => a - b)
      return { chrons, truncated, cards }
   })
}

// Drop the per-snapshot reads so the next query re-reads the refreshed store:
// the latest tail and bloom summary are generation-named (stale after a
// refresh), and the hit sets and the delta fold were computed against the old
// snapshot. The folded finalized shards carry over — loadShard keys them by
// write-once object name, so only a changed name re-reads. Refetches ride the SW
// cache. Called by refresh.ts after data.refresh() adopts a new snapshot. Caller
// contract: while a q: filter is active this alone is not enough — nav.ts keeps
// its own snapshot (searchSorted/searchLoadedFor), so pair with nav's
// resetSearchStream() + a SearchLane.prepare() re-run (nav/lane-search.ts).
export function invalidate(): void {
   const store = activeStore()
   const fresh = makeState()
   const old = stateBy.get(store)
   if (old) fresh.shardCache = old.shardCache
   stateBy.set(store, fresh)
}

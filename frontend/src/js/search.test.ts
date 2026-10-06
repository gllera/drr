// @vitest-environment node
// No DOM: this suite is pure logic, so it skips jsdom construction (~0.7s/file).
import { beforeEach, describe, expect, it, vi } from "vitest"

import { META_PACK_SIZE, SEARCH_BLOOM_BYTES, SEARCH_BLOOM_K, SEARCH_GRAM } from "./format.legacy"

// search.ts holds lazy fetch slots (summary/latest/shard LRU) as module
// state, so every test gets a fresh instance via resetModules + dynamic
// import (the dropdown.test.ts pattern).
const mockData = vi.hoisted(() => {
   const data = {
      db: {} as Record<string, unknown>,
      fetchPackBytes: vi.fn<(path: string, isLatest: boolean) => Promise<ArrayBuffer>>(),
      // Same formula as the real data.ts export, driven by the mock db.
      numFinalizedMeta: () => {
         const total = (data.db.total_art as number) ?? 0
         return total > 0 ? Math.floor((total - 1) / META_PACK_SIZE) : 0
      },
      metaReady: () => {
         const total = (data.db.total_art as number) ?? 0
         if (total === 0) return false
         const mp = (data.db.mp as number) ?? 0
         return (
            mp === data.numFinalizedMeta() &&
            mp * META_PACK_SIZE + ((data.db.mt as number) ?? 0) + ((data.db.na as number) ?? 0) === total
         )
      },
      // Delta-chain accessors (same formulas as the real exports, driven by
      // the mock db; the resident chain itself defaults empty — the delta
      // overlay tests seed deltaArts).
      deltaArts: [] as { f: number; a: number; p?: number; t?: string }[],
      tailCovered: () => ((data.db.total_art as number) ?? 0) - ((data.db.na as number) ?? 0),
      // The resolved store names search.ts fetches through (data.ts's real
      // export). Driven by the mock db with the LEGACY derivation, which is
      // exactly what legacyNames() produces for these synthetic stores.
      storeNames: () => {
         const total = (data.db.total_art as number) ?? 0
         const tg = ((data.db.seq as number) ?? 0) - ((data.db.nd as number) ?? 0)
         const tc = total - ((data.db.na as number) ?? 0)
         const mp = (data.db.mp as number) ?? 0
         const keys: string[] = []
         for (let n = 0; n < mp; n++) keys.push(`meta/${n}.gz`)
         let tail = -1
         if (tc > 0) {
            tail = keys.length
            keys.push(`meta/L${tg}.gz`)
         }
         return { meta: { keys, tail }, ssum: mp > 0 ? { key: `meta/s${mp}.gz`, covers: mp } : null }
      },
      deltaArticles: () => data.deltaArts,
      parseJsonl: <T>(buf: ArrayBuffer | Uint8Array): T[] => {
         const text = new TextDecoder().decode(buf)
         const out: T[] = []
         for (const line of text.split("\n")) {
            if (line) out.push(JSON.parse(line) as T)
         }
         return out
      },
      // The real loadMetaPack over this mock's names and bytes (uncached here:
      // search.ts's own shard slots are what these cases count fetches through).
      loadMetaPack: async (n: number) => {
         const meta = data.storeNames().meta
         const key = meta.keys[n]
         if (!key) throw new Error(`meta shard ${n}: the store names no object at position ${n}`)
         const isLatest = n === meta.tail
         const buf = await data.fetchPackBytes(key, isLatest)
         if (isLatest) return data.parseJsonl<IMetaWire>(buf)
         if (buf.byteLength < 4096) {
            console.warn(`meta shard ${n}: truncated (${buf.byteLength} < 4096 bytes)`)
            return []
         }
         return data.parseJsonl<IMetaWire>(new Uint8Array(buf, 4096))
      },
      // search.ts keys its per-store lazy state (summary/latest/shard/hit slots)
      // in a WeakMap by the Store activeStore() returns; the mock namespace has a
      // stable identity, so it is a fine stand-in for that single store.
      activeStore: () => data,
   }
   return data
})
vi.mock("./data", () => mockData)

type SearchMod = typeof import("./search")
let search: SearchMod

// In-memory store served by the fetchPackBytes mock: path → decompressed
// bytes (the real fetchPackBytes gunzips before returning).
let store: Record<string, Uint8Array>

function entryBytes(titles: (string | undefined)[], feedId = 1): Uint8Array {
   const lines = titles.map((t) => JSON.stringify(t === undefined ? { f: feedId, w: 1000 } : { f: feedId, w: 1000, t }))
   return new TextEncoder().encode(lines.join("\n") + "\n")
}

// Builds a bloom the way the backend does, via the module's own primitives —
// true Go↔TS parity is the e2e contract test's job; this pins the TS side's
// internal consistency (probe math, masking, gram extraction).
function bloomOf(titles: (string | undefined)[]): Uint8Array {
   const bloom = new Uint8Array(SEARCH_BLOOM_BYTES)
   for (const t of titles) {
      for (const word of search.fold(t ?? "").split(" ")) {
         const runes = [...word]
         for (let i = 0; i + SEARCH_GRAM <= runes.length; i++) {
            for (const bit of search.bloomBits(runes.slice(i, i + SEARCH_GRAM).join(""))) {
               bloom[bit >> 3] |= 1 << (bit & 7)
            }
         }
      }
   }
   return bloom
}

function concat(...parts: Uint8Array[]): Uint8Array {
   const out = new Uint8Array(parts.reduce((n, p) => n + p.length, 0))
   let off = 0
   for (const p of parts) {
      out.set(p, off)
      off += p.length
   }
   return out
}

async function collect(gen: AsyncGenerator<import("./search").ISearchHit[]>) {
   const out: import("./search").ISearchHit[][] = []
   for await (const batch of gen) out.push(batch)
   return out
}

beforeEach(async () => {
   vi.resetModules()
   search = await import("./search")
   store = {}
   mockData.fetchPackBytes.mockReset()
   mockData.fetchPackBytes.mockImplementation(async (path: string) => {
      const bytes = store[path]
      if (!bytes) throw new Error(`pack fetch failed: 404 ${path}`)
      // Fresh copy so byteOffset is 0 and tests can't share buffers.
      return bytes.slice().buffer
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

describe("bloomBits", () => {
   it("matches the backend's probe vectors (cross-language parity pin)", () => {
      // The same literals are asserted against the Go bloomBits in
      // backend/db_meta_test.go TestBloomBitsVectors.
      expect(search.bloomBits("abc")).toEqual([22347, 31076, 7037, 15766, 24495, 456, 9185])
      expect(search.bloomBits("ukr")).toEqual([1353, 5218, 9083, 12948, 16813, 20678, 24543])
      expect(search.bloomBits("日本語")).toEqual([28551, 21052, 13553, 6054, 31323, 23824, 16325])
      expect(search.bloomBits("niñ")).toEqual([9728, 25531, 8566, 24369, 7404, 23207, 6242])
      expect(search.bloomBits("42a")).toEqual([1574, 28479, 22616, 16753, 10890, 5027, 31932])
   })

   it("derives SEARCH_BLOOM_K deterministic in-range indices", () => {
      const bits = search.bloomBits("abc")
      expect(bits).toHaveLength(SEARCH_BLOOM_K)
      expect(search.bloomBits("abc")).toEqual(bits)
      for (const b of bits) {
         expect(b).toBeGreaterThanOrEqual(0)
         expect(b).toBeLessThan(SEARCH_BLOOM_BYTES * 8)
         expect(Number.isInteger(b)).toBe(true)
      }
      expect(search.bloomBits("abd")).not.toEqual(bits)
   })
})

describe("available", () => {
   it("gates on metaReady() (mp + mt fully cover the store)", () => {
      mockData.db = { total_art: 0 }
      expect(search.available()).toBe(false)
      // Small store (no finalized shards), meta-aware backend: mp=0, mt=total_art.
      mockData.db = { total_art: 10, mp: 0, mt: 10 }
      expect(search.available()).toBe(true)
      // Small store, pre-meta backend: both fields absent.
      mockData.db = { total_art: 10 }
      expect(search.available()).toBe(false)
      // Finalized coverage complete / lagging.
      mockData.db = { total_art: META_PACK_SIZE + 1, mp: 1, mt: 1 }
      expect(search.available()).toBe(true)
      mockData.db = { total_art: 2 * META_PACK_SIZE + 1, mp: 1, mt: 1 }
      expect(search.available()).toBe(false)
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

describe("search", () => {
   // Two finalized shards + latest tail. Shards hold 3 entries each — the
   // reader never validates shard length, chron math comes from
   // META_PACK_SIZE bases alone.
   const shard0 = ["Alpha ancient", "Café Niño", "unrelated thing"]
   const shard1 = ["Alpha middle", "Boring row", undefined]
   const latest = ["Alpha latest", "Final entry"]

   beforeEach(() => {
      mockData.db = { total_art: 2 * META_PACK_SIZE + latest.length, seq: 7, mp: 2, mt: latest.length }
      store["meta/0.gz"] = concat(bloomOf(shard0), entryBytes(shard0))
      store["meta/1.gz"] = concat(bloomOf(shard1), entryBytes(shard1))
      store["meta/L7.gz"] = entryBytes(latest)
      store["meta/s2.gz"] = concat(bloomOf(shard0), bloomOf(shard1))
   })

   it("yields newest-first batches with shard-based chron addressing", async () => {
      const batches = await collect(search.search("alpha"))
      expect(batches.map((b) => b.map((h) => h.chron))).toEqual([
         [2 * META_PACK_SIZE], // latest tail
         [META_PACK_SIZE], // shard 1
         [0], // shard 0
      ])
      expect(batches[0][0]).toMatchObject({ t: "Alpha latest", f: 1, w: 1000 })
   })

   it("ANDs every query word", async () => {
      const batches = await collect(search.search("alpha middle"))
      expect(batches.flat().map((h) => h.t)).toEqual(["Alpha middle"])
   })

   it("matches across folding (case, diacritics)", async () => {
      const batches = await collect(search.search("CAFE nino"))
      expect(batches.flat().map((h) => h.chron)).toEqual([1])
   })

   it("yields nothing and fetches nothing when metaReady() is false", async () => {
      // A boot deep-link (#!q:…) can reach search() before availability is
      // checked; mp lagging its finalized-shard count makes metaReady() false.
      mockData.db = { total_art: 2 * META_PACK_SIZE + 2, seq: 7, mp: 1, mt: 2 }
      mockData.fetchPackBytes.mockClear()
      const batches = await collect(search.search("alpha"))
      expect(batches).toEqual([])
      expect(mockData.fetchPackBytes).not.toHaveBeenCalled()
   })

   it("warns (and yields no bogus hits) for a truncated finalized shard", async () => {
      // A finalized shard shorter than its bloom header is corrupt; slicing off
      // the bloom bytes would silently drop its hits — surface it via warn.
      store["meta/0.gz"] = new Uint8Array(10) // < SEARCH_BLOOM_BYTES
      const warn = vi.spyOn(console, "warn").mockImplementation(() => {})
      const batches = await collect(search.search("alpha"))
      expect(batches.flat().every((h) => h.chron !== 0)).toBe(true)
      expect(warn).toHaveBeenCalled()
      warn.mockRestore()
   })

   it("prunes shards via the summary blooms without fetching them", async () => {
      const batches = await collect(search.search("zzzqqq"))
      expect(batches).toEqual([])
      const fetched = mockData.fetchPackBytes.mock.calls.map((c) => c[0])
      expect(fetched).not.toContain("meta/0.gz")
      expect(fetched).not.toContain("meta/1.gz")
   })

   it("scans only the latest tail for short queries", async () => {
      // "al" substring-matches both tail titles ("Alpha…", "Final…"), newest first.
      const batches = await collect(search.search("al"))
      expect(batches.flat().map((h) => h.t)).toEqual(["Final entry", "Alpha latest"])
      const fetched = mockData.fetchPackBytes.mock.calls.map((c) => c[0])
      expect(fetched).toEqual(["meta/L7.gz"])
   })

   it("degrades to finalized shards when the latest tail is missing", async () => {
      delete store["meta/L7.gz"]
      const warn = vi.spyOn(console, "warn").mockImplementation(() => {})
      const batches = await collect(search.search("alpha"))
      expect(batches.map((b) => b.map((h) => h.chron))).toEqual([[META_PACK_SIZE], [0]])
      expect(warn).toHaveBeenCalled()
      warn.mockRestore()
   })

   it("rejects when the summary is missing (caller surfaces it)", async () => {
      delete store["meta/s2.gz"]
      await expect(collect(search.search("alpha"))).rejects.toThrow()
   })

   it("fetches each shard and the summary once across queries", async () => {
      await collect(search.search("alpha"))
      await collect(search.search("alpha"))
      const fetched = mockData.fetchPackBytes.mock.calls.map((c) => c[0])
      expect(fetched.filter((p) => p === "meta/s2.gz")).toHaveLength(1)
      expect(fetched.filter((p) => p === "meta/0.gz")).toHaveLength(1)
   })

   it("treats untitled entries as unmatchable", async () => {
      const batches = await collect(search.search("boring"))
      expect(batches.flat().map((h) => h.chron)).toEqual([META_PACK_SIZE + 1])
   })

   it("stops at limit", async () => {
      // "alpha" matches one title in each shard; limit 2 never reaches shard 0.
      const capped = await collect(search.search("alpha", 2))
      expect(capped.flat().map((h) => h.chron)).toEqual([2 * META_PACK_SIZE, META_PACK_SIZE])
   })

   it("fetches latest meta tail with isLatest=true; summary and finalized shards with false", async () => {
      // CONTRACT BUG 1 / bug #7: the latest tail is generation-named (L<seq>.gz) and
      // can be GC'd when the tab holds a stale db.gz.  A 404 on it must trigger the
      // guarded location.reload() self-heal, which only fires when isLatest=true.
      // The summary and finalized shards are never GC'd, so they must stay false.
      await collect(search.search("alpha"))
      const calls = mockData.fetchPackBytes.mock.calls
      // Build a path→isLatest map from all recorded calls.
      const isLatestByPath: Record<string, boolean> = {}
      for (const [path, isLatest] of calls) isLatestByPath[path] = isLatest
      expect(isLatestByPath["meta/L7.gz"]).toBe(true) // latest tail — must self-heal on 404
      expect(isLatestByPath["meta/s2.gz"]).toBe(false) // bloom summary — write-once, never GC'd
      expect(isLatestByPath["meta/0.gz"]).toBe(false) // finalized shard — immutable
      expect(isLatestByPath["meta/1.gz"]).toBe(false) // finalized shard — immutable
   })

   it("filters hits expired by their feed's add_idx", async () => {
      // Every fixture entry belongs to feed 1. Expiring everything below
      // shard 1 (add_idx = META_PACK_SIZE) must drop shard-0 hits while
      // shard-1 and latest-tail hits survive.
      mockData.db.feeds = { 1: { add_idx: META_PACK_SIZE } }
      const batches = await collect(search.search("alpha"))
      expect(batches.flat().map((h) => h.chron)).toEqual([2 * META_PACK_SIZE, META_PACK_SIZE])
   })

   it("keeps hits whose feed record is gone (deleted-feed tombstone)", async () => {
      // No feeds record at all (the suite default) — deleted-feed hits keep
      // the status quo and still render with the tombstone title.
      const batches = await collect(search.search("alpha"))
      expect(batches.flat()).toHaveLength(3)
   })

   // RDR8 — a scope narrows the scan itself, so the cap is spent inside the lane
   // instead of being filled from other lanes and leaving it empty.
   describe("scoped scan", () => {
      const scope = (feeds: [number, number][]) => ({ key: JSON.stringify(feeds), feeds: new Map(feeds) })

      beforeEach(() => {
         // Re-lay shard 1 so its "Alpha middle" belongs to feed 2 — the whole
         // point of a scope is that hits differ by feed. Same titles, so the
         // bloom (title-only) is unchanged.
         store["meta/1.gz"] = concat(bloomOf(shard1), entryBytes([shard1[0]], 2), entryBytes(shard1.slice(1), 1))
      })

      it("keeps only hits whose feed is in the scope", async () => {
         const inTwo = await collect(search.search("alpha", Infinity, scope([[2, 0]])))
         expect(inTwo.flat().map((h) => h.chron)).toEqual([META_PACK_SIZE])
         const inOne = await collect(search.search("alpha", Infinity, scope([[1, 0]])))
         expect(inOne.flat().map((h) => h.chron)).toEqual([2 * META_PACK_SIZE, 0])
      })

      it("honors the scope member's lower bound, like filter.matches does", async () => {
         const hits = await collect(search.search("alpha", Infinity, scope([[1, META_PACK_SIZE]])))
         expect(hits.flat().map((h) => h.chron)).toEqual([2 * META_PACK_SIZE]) // chron 0 is below the bound
      })

      it("an empty scope map finds nothing (a lane that resolved to no feeds)", async () => {
         expect((await collect(search.search("alpha", Infinity, scope([])))).flat()).toEqual([])
      })

      it("loadHits caches per (query, scope) — one query under two scopes is two hit sets", async () => {
         const one = await search.loadHits("alpha", 500, scope([[1, 0]]))
         const two = await search.loadHits("alpha", 500, scope([[2, 0]]))
         expect(one.chrons).toEqual([0, 2 * META_PACK_SIZE])
         expect(two.chrons).toEqual([META_PACK_SIZE])
         // The unscoped key is still the bare query — untouched by scoping.
         expect((await search.loadHits("alpha", 500)).chrons).toEqual([0, META_PACK_SIZE, 2 * META_PACK_SIZE])
      })
   })

   it("invalidate() drops the cached tail/summary/hits but keeps the finalized shards, keyed by name", async () => {
      const first = await search.loadHits("alpha", 500)
      const before = mockData.fetchPackBytes.mock.calls.length
      await search.loadHits("alpha", 500) // cached — no new fetches
      expect(mockData.fetchPackBytes.mock.calls.length).toBe(before)
      search.invalidate()
      const second = await search.loadHits("alpha", 500)
      // The generation-named tail and summary are re-read; a finalized shard's
      // name is write-once, so its folded parse carries over.
      const reread = mockData.fetchPackBytes.mock.calls.slice(before).map((c) => c[0])
      expect(reread.sort()).toEqual(["meta/L7.gz", "meta/s2.gz"])
      // The unchanged store yields the same hit set — invalidation drops caches,
      // never the results.
      expect(second.chrons).toEqual(first.chrons)
      expect(second.cards).toEqual(first.cards)
   })

   it("a finalized shard under a fresh name (a compaction) misses the carried-over shards", async () => {
      await search.loadHits("alpha", 500)
      const before = mockData.fetchPackBytes.mock.calls.length
      const names = mockData.storeNames
      store["meta/9.gz"] = store["meta/1.gz"]
      const spy = vi.spyOn(mockData, "storeNames").mockImplementation(() => {
         const n = names()
         n.meta.keys[1] = "meta/9.gz"
         return n
      })
      try {
         search.invalidate()
         await search.loadHits("alpha", 500)
         const reread = mockData.fetchPackBytes.mock.calls.slice(before).map((c) => c[0])
         expect(reread.sort()).toEqual(["meta/9.gz", "meta/L7.gz", "meta/s2.gz"])
      } finally {
         spy.mockRestore()
      }
   })
})

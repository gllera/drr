// @vitest-environment node
// No DOM: this suite is pure logic, so it skips jsdom construction (~0.7s/file).
import { describe, expect, it } from "vitest"

import { DB_FORMAT_VERSION } from "./format.legacy"
import {
   bootWarmNames,
   expandSeries,
   keyAt,
   legacyNames,
   listedNames,
   manifestNames,
   type IManifestWire,
} from "./names"

// The name resolver is the seam the manifest indirection hangs on
// (docs/MANIFEST-SPEC.md §4.5): both root shapes must resolve to the SAME
// key at the same position, or the reader would address one store's chrons
// through another store's names.

const manifest = (names: Record<string, unknown>, over: Partial<IManifestWire> = {}): IManifestWire => ({
   v: DB_FORMAT_VERSION,
   m: 7,
   fetched_at: 100,
   total_art: 0,
   names,
   feeds: {},
   ...over,
})

describe("expandSeries", () => {
   it("expands a contiguous run from position 0", () => {
      expect(expandSeries({ r: [[0, 3]] }, "idx")).toEqual({
         keys: ["idx/0.gz", "idx/1.gz", "idx/2.gz"],
         tail: -1,
      })
   })

   it("pads the positions below the base (data/0 was never written)", () => {
      expect(expandSeries({ b: 1, r: [[1, 2]] }, "data")).toEqual({
         keys: ["", "data/1.gz", "data/2.gz"],
         tail: -1,
      })
   })

   it("places the tail at the position the manifest states", () => {
      const list = expandSeries({ b: 1, r: [[1, 3]], l: 3 }, "data")
      expect(list.tail).toBe(3)
      expect(list.keys[list.tail]).toBe("data/3.gz")
   })

   it("rejects a tail position the list does not name", () => {
      expect(() => expandSeries({ b: 1, r: [[1, 2]], l: 9 }, "data")).toThrow(/tail position 9/)
   })

   it("expands several runs in order (a rebuilt position keeps its slot)", () => {
      expect(
         expandSeries(
            {
               r: [
                  [0, 2],
                  [1900, 1],
               ],
            },
            "idx",
         ).keys,
      ).toEqual(["idx/0.gz", "idx/1.gz", "idx/1900.gz"])
   })

   it("an empty row is an empty series, not a crash", () => {
      expect(expandSeries({}, "meta")).toEqual({ keys: [], tail: -1 })
   })
})

describe("keyAt", () => {
   it("returns the listed key", () => {
      expect(keyAt({ keys: ["idx/0.gz"], tail: -1 }, 0, "idx pack 0")).toBe("idx/0.gz")
   })

   it("fails loudly on an unlisted position — there is no computed-name fallback", () => {
      expect(() => keyAt({ keys: ["idx/0.gz"], tail: -1 }, 1, "idx tail")).toThrow(/idx tail.*position 1/)
   })

   it("fails loudly on a base-padded slot", () => {
      expect(() => keyAt({ keys: ["", "data/1.gz"], tail: -1 }, 0, "data pack 0")).toThrow(/position 0/)
   })
})

describe("manifestNames", () => {
   it("reads series by name out of the flat map, plus the singletons", () => {
      const n = manifestNames(
         manifest({
            idx: { r: [[0, 3]], l: 2 },
            data: { b: 1, r: [[1, 2]], l: 2 },
            meta: { r: [[0, 5]], l: 4 },
            deltas: { s: "data", r: [10, 11] },
            seen: { s: "seen", stem: 1 },
            hsum: { s: "idx", stem: 8, covers: 2 },
            ssum: { s: "meta", stem: 9, covers: 4 },
         }),
      )
      expect(n.idx).toEqual({ keys: ["idx/0.gz", "idx/1.gz", "idx/2.gz"], tail: 2 })
      expect(n.data).toEqual({ keys: ["", "data/1.gz", "data/2.gz"], tail: 2 })
      expect(n.meta.tail).toBe(4)
      // Each singleton carries its OWN series, so nothing here hard-codes
      // which directory a summary or a delta segment lives in (§4.6).
      expect(n.deltas).toEqual(["data/10.gz", "data/11.gz"])
      expect(n.hsum).toEqual({ key: "idx/8.gz", covers: 2 })
      expect(n.ssum).toEqual({ key: "meta/9.gz", covers: 4 })
   })

   it("tolerates a series the manifest does not carry (ARC6: nothing assumes three)", () => {
      const n = manifestNames(manifest({ idx: { r: [[0, 1]] } }))
      expect(n.idx.keys).toEqual(["idx/0.gz"])
      expect(n.data).toEqual({ keys: [], tail: -1 })
      expect(n.meta).toEqual({ keys: [], tail: -1 })
      expect(n.deltas).toEqual([])
      expect(n.hsum).toBeNull()
      expect(n.ssum).toBeNull()
   })

   it("never mistakes a singleton key for a series", () => {
      const n = manifestNames(manifest({ deltas: { s: "data", r: [3] }, seen: { s: "seen", stem: 0 } }))
      expect(n.deltas).toEqual(["data/3.gz"])
      // "seen" and "deltas" must not have leaked into a series list.
      expect(n.idx.keys).toEqual([])
   })

   it("rejects a manifest with no names object", () => {
      expect(() => manifestNames({ ...manifest({}), names: undefined as unknown as Record<string, unknown> })).toThrow(
         /no names object/,
      )
   })
})

// The service worker's periodic warm (PWA5) caches exactly this set before it
// lets a newer root become the cached one. Getting it wrong is not a slow boot
// but a BROKEN one: a cached root whose generation's objects were never fetched
// cannot be served offline at all. So the membership is pinned here.
describe("listedNames — the service worker's keep-set", () => {
   // The regression this exists for: the keep-set used to spell out
   // idx/data/meta/deltas/hsum/ssum, so the `watch` series (FMT5) would have
   // been evicted on every manifest adoption. Deriving it from the map means a
   // series nobody has written yet is still kept.
   it("lists every object of every series, including ones it has never heard of", () => {
      const keys = listedNames(
         manifest({
            idx: { b: 0, r: [[0, 2]], l: 1 },
            data: { b: 0, r: [[5, 1]], l: 0 },
            watch: { b: 0, r: [[9, 2]], l: 1 },
            deltas: { s: "data", r: [11, 12] },
            hsum: { s: "idx", stem: 88, covers: 2 },
            seen: { s: "seen", stem: 441 },
            next: { idx: 3, data: 13 },
         }),
      )
      expect(keys).toEqual(expect.arrayContaining(["idx/0.gz", "idx/1.gz", "data/5.gz", "watch/9.gz", "watch/10.gz"]))
      // Singletons resolve against their OWN series, and the delta chain expands.
      expect(keys).toEqual(expect.arrayContaining(["data/11.gz", "data/12.gz", "idx/88.gz", "seen/441.gz"]))
      // `next` is a counter map, not names — it must contribute no keys.
      expect(keys.some((k) => k.startsWith("next/"))).toBe(false)
   })

   it("skips positions below a series base rather than emitting empty keys", () => {
      const keys = listedNames(manifest({ meta: { b: 3, r: [[20, 1]], l: 3 } }))
      expect(keys).toEqual(["meta/20.gz"])
   })

   it("throws when the manifest carries no names object", () => {
      expect(() => listedNames({ ...manifest({}), names: undefined as unknown as Record<string, unknown> })).toThrow(
         /no names object/,
      )
   })
})

describe("bootWarmNames", () => {
   const names = (over: Record<string, unknown> = {}) =>
      manifestNames(
         manifest({
            idx: { r: [[0, 3]], l: 2 },
            data: { b: 1, r: [[1, 4]], l: 4 },
            meta: { r: [[0, 5]], l: 4 },
            deltas: { s: "data", r: [10, 11] },
            hsum: { s: "idx", stem: 8, covers: 2 },
            ssum: { s: "meta", stem: 9, covers: 4 },
            ...over,
         }),
      )

   it("takes every series' tail, the delta chain and the idx summary", () => {
      expect(bootWarmNames(names())).toEqual([
         "idx/2.gz",
         "data/4.gz",
         "meta/4.gz",
         "data/10.gz",
         "data/11.gz",
         "idx/8.gz",
      ])
   })

   // The regression this generalization exists for, one level up from
   // listedNames': "every series' tail" must MEAN every series. Spelled as
   // [idx, data, meta], a series this build has never heard of is never warmed,
   // and the next offline launch boots a generation missing it.
   it("warms the tail of a series it has never heard of", () => {
      expect(bootWarmNames(names({ watch: { r: [[9, 2]], l: 1 } }))).toContain("watch/10.gz")
   })

   it("leaves the bloom summary out — search is a foreground feature", () => {
      // ssum is 4 KB per finalized shard; a background wake does not spend that.
      expect(bootWarmNames(names())).not.toContain("meta/9.gz")
   })

   it("an all-delta store contributes its chain and no tails", () => {
      // A series with no tail names nothing rather than a guaranteed 404.
      const n = names({ idx: { r: [[0, 1]] }, data: { b: 1, r: [[1, 1]] }, meta: { r: [[0, 1]] } })
      expect(bootWarmNames(n)).toEqual(["data/10.gz", "data/11.gz", "idx/8.gz"])
   })

   it("an empty store warms nothing", () => {
      expect(bootWarmNames(manifestNames(manifest({})))).toEqual([])
   })

   it("takes a lagging summary too — small, live, and simply unused until it catches up", () => {
      expect(bootWarmNames(names({ hsum: { s: "idx", stem: 8, covers: 0 } }))).toContain("idx/8.gz")
   })
})

describe("legacyNames — the pre-cutover derivation", () => {
   // A store whose writer has not migrated it yet still carries the counters
   // its names were derived from. The reader keeps deriving them, and resolves
   // into the same StoreNames shape every fetch site indexes.

   it("an all-delta store names no tail", () => {
      const legacy = legacyNames({ total_art: 2, seq: 1, nd: 1, na: 2, next_pid: 0 })
      expect(legacy.idx.tail).toBe(-1)
      expect(legacy.data.tail).toBe(-1)
      expect(legacy.meta.tail).toBe(-1)
      expect(legacy.deltas).toEqual(["data/d1.gz"])
   })

   it("a consolidated store names one tail per series", () => {
      const legacy = legacyNames({ total_art: 2, seq: 1, nd: 0, na: 0, next_pid: 1 })
      expect(legacy.data.tail).toBe(1) // == next_pid
      expect(legacy.idx.tail).toBe(0) // == numFinalizedIdx
      expect(legacy.meta.tail).toBe(0) // == mp
      expect(legacy.idx.keys[legacy.idx.tail]).toBe("idx/L1.gz")
   })

   it("legacy tails sit at numFinalizedIdx / next_pid / mp", () => {
      const n = legacyNames({ total_art: 120_000, seq: 12, nd: 2, na: 30, next_pid: 5, hdrs: 2, mp: 23 })
      expect(n.idx.tail).toBe(2)
      expect(n.idx.keys[n.idx.tail]).toBe("idx/L10.gz")
      expect(n.data.tail).toBe(5)
      expect(n.data.keys[n.data.tail]).toBe("data/L10.gz")
      expect(n.meta.tail).toBe(23)
      expect(n.meta.keys[n.meta.tail]).toBe("meta/L10.gz")
      expect(n.deltas).toEqual(["data/d11.gz", "data/d12.gz"])
      expect(n.hsum).toEqual({ key: "idx/h2.gz", covers: 2 })
      expect(n.ssum).toEqual({ key: "meta/s23.gz", covers: 23 })
   })

   it("an empty store names nothing", () => {
      const idx = { keys: [], tail: -1 }
      const data = { keys: [""], tail: -1 }
      const meta = { keys: [], tail: -1 }
      expect(legacyNames({ total_art: 0, seq: 0, next_pid: 1 })).toEqual({
         // The generic map every "for every series" operation walks; the three
         // named fields are aliases into it.
         series: new Map([
            ["idx", idx],
            ["data", data],
            ["meta", meta],
         ]),
         idx,
         data,
         meta,
         deltas: [],
         hsum: null,
         ssum: null,
      })
   })
})

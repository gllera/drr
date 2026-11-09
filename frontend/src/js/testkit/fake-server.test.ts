import { afterEach, describe, expect, it, vi } from "vitest"
import { apiGet } from "../api"
import { API_VERSION, type IStateWire } from "../format.gen"
import { MAX_ID, FakeServer, buildMatch, type NewArticle } from "./fake-server"
import type { Cursor } from "../core-types"

// Twelve articles, ids 0..11: feed 0 (tag "news") owns the even ids, feed 1
// (tag "news", titleless) the odd ones, feed 2 (no tag) none. Ids 2, 5, 8 and
// 9 are read; 3 and 7 hit the watch rule "apple"; 4 then 1 are ★ Saved.
function fixture(): FakeServer {
   const s = new FakeServer()
      .feed(0, { tag: "news" })
      .feed(1, { tag: "news", nt: true })
      .feed(2)
      .rule("apple", 1_600_000_000)
   const cards: NewArticle[] = []
   for (let id = 0; id < 12; id++)
      cards.push({
         f: id % 2,
         t: id % 2 === 1 ? "" : `Story ${id} about concerts`,
         read: [2, 5, 8, 9].includes(id),
         hits: id === 3 || id === 7 ? ["apple"] : [],
         saved: id === 4 ? 1 : id === 1 ? 2 : null,
      })
   s.commit(cards)
   return s
}

const ids = (p: { cards: Array<{ id: number }> }): number[] => p.cards.map((c) => c.id)

// The body as JSON when it is labelled JSON, else the text (null when empty).
async function read(res: Response) {
   const text = await res.text()
   const isJson = (res.headers.get("Content-Type") ?? "").startsWith("application/json")
   return {
      status: res.status,
      headers: res.headers,
      json: text === "" ? null : isJson ? (JSON.parse(text) as unknown) : text,
   }
}

const get = async (s: FakeServer, url: string, headers: Record<string, string> = {}) =>
   read(await s.fetch(url, { headers }))

const post = async (s: FakeServer, url: string, body: string, ct = "application/json") =>
   read(await s.fetch(url, { method: "POST", headers: { "Content-Type": ct }, body }))

afterEach(() => {
   vi.unstubAllGlobals()
})

describe("GET /api/state", () => {
   it("counts total and unread per feed and rule, lists ★ Saved in save order, and stamps the ETag", async () => {
      const s = fixture()
      const r = await get(s, "/api/state")
      expect(r.status).toBe(200)
      expect(r.headers.get("ETag")).toBe(`"inst-1.2.1.1700000001.0"`)
      expect(r.headers.get("Cache-Control")).toBe("no-cache")
      expect(r.json).toMatchObject({
         v: API_VERSION,
         instance: "inst-1",
         gen: 2,
         rgen: 1,
         fetched_at: 1_700_000_001,
         last_id: 11,
         saved: [4, 1],
         watch: { apple: { total: 2, unread: 2, since: 1_600_000_000 } },
      })
      const st = r.json as { feeds: Record<string, { total: number; unread: number; nt: boolean; tag: string }> }
      expect(st.feeds[0]).toMatchObject({ total: 6, unread: 4, tag: "news", nt: false })
      expect(st.feeds[1]).toMatchObject({ total: 6, unread: 4, nt: true })
      expect(st.feeds[2]).toMatchObject({ total: 0, unread: 0, tag: "" })
   })

   it("answers 304 to a matching If-None-Match (exact, W/, a list, *) and 200 otherwise", async () => {
      const s = fixture()
      const tag = s.etag()
      for (const h of [tag, `W/${tag}`, `"x", ${tag}`, "*"]) {
         const r = await get(s, "/api/state", { "If-None-Match": h })
         expect(r.status).toBe(304)
         expect(r.headers.get("ETag")).toBe(tag)
         expect(r.json).toBeNull()
      }
      expect((await get(s, "/api/state", { "If-None-Match": '"stale"' })).status).toBe(200)
      expect(s.requests.at(-1)).toEqual({ method: "GET", url: "/api/state", ifNoneMatch: '"stale"' })
   })

   it("moves the ETag on a commit, a mark and a new instance", () => {
      const s = fixture()
      const t0 = s.etag()
      s.commit([{ f: 0 }])
      const t1 = s.etag()
      s.markRead([0], true)
      const t2 = s.etag()
      s.reimport()
      expect(new Set([t0, t1, t2, s.etag()]).size).toBe(4)
   })
})

describe("ordered lanes (spec §4.2, step-3 design §3.3)", () => {
   it("at=newest and at=oldest", () => {
      const s = fixture()
      expect(s.list({ lane: "all", unread: false, cursor: { at: "newest" }, limit: 1 })).toMatchObject({
         cards: [{ id: 11 }],
         at: { id: 11 },
         more_older: true,
         more_newer: false,
         newer_unread: 0,
      })
      const p = s.list({ lane: "all", unread: false, cursor: { at: "oldest" } })
      expect(ids(p)).toEqual([11, 10, 9, 8, 7, 6, 5, 4, 3, 2, 1, 0])
      expect(p).toMatchObject({ at: { id: 0 }, more_older: false, more_newer: false, newer_unread: 0 })
   })

   it("fills ceil(limit/2) at or below the anchor and the rest above, the other side filling a shortfall", () => {
      const s = fixture()
      const page = (at: number, limit: number) => {
         const p = s.list({ lane: "all", unread: false, cursor: { at }, limit })
         return { ids: ids(p), more_older: p.more_older, more_newer: p.more_newer }
      }
      expect(page(5, 4)).toEqual({ ids: [7, 6, 5, 4], more_older: true, more_newer: true })
      expect(page(10, 4)).toEqual({ ids: [11, 10, 9, 8], more_older: true, more_newer: false })
      expect(page(1, 4)).toEqual({ ids: [3, 2, 1, 0], more_older: false, more_newer: true })
      expect(page(6, 5)).toEqual({ ids: [8, 7, 6, 5, 4], more_older: true, more_newer: true })
   })

   it("at=first_unread is the lowest unread member, else newest; newer_unread counts unread above whatever the filter", () => {
      const s = fixture()
      s.markRead([0, 1], true)
      const p = s.list({ lane: "all", unread: false, cursor: { at: "first_unread" }, limit: 1 })
      expect(p).toMatchObject({ cards: [{ id: 3 }], at: { id: 3 }, newer_unread: 5 })
      s.markLane("all", 11)
      expect(s.list({ lane: "all", unread: true, cursor: { at: "first_unread" } })).toMatchObject({
         cards: [],
         at: null,
         newer_unread: 0,
      })
   })

   it("an at= anchor that is not a member still comes back as `at` (a #pos, an article read since)", () => {
      const s = fixture()
      const p = s.list({ lane: "all", unread: true, cursor: { at: 5 }, limit: 4 })
      expect(p).toMatchObject({ at: { id: 5, read: true } })
      expect(ids(p)).toEqual([7, 6, 4, 3])
      expect(s.list({ lane: "f:0", unread: false, cursor: { at: 3 }, limit: 2 })).toMatchObject({
         at: { id: 3, f: 1 },
      })
   })

   it("`at` is null for an id with no row, and for a token naming nothing even when the id has a row (D56)", () => {
      const s = fixture()
      s.delete([6])
      expect(s.list({ lane: "all", unread: false, cursor: { at: 6 }, limit: 2 })).toMatchObject({ at: null })
      expect(s.list({ lane: "f:99", unread: false, cursor: { at: 3 } })).toEqual({
         gen: 3,
         rgen: 1,
         cards: [],
         at: null,
         more_older: false,
         more_newer: false,
         newer_unread: 0,
      })
      expect(s.list({ lane: "t:none", unread: false, cursor: { at: 3 } })).toMatchObject({ at: null })
      expect(s.list({ lane: "w:none", unread: false, cursor: { at: 3 } })).toMatchObject({ at: null })
   })

   it("before= carries neither at nor newer_unread; after= carries newer_unread only (D56)", () => {
      const s = fixture()
      const b = s.list({ lane: "all", unread: false, cursor: { before: 4 } })
      expect(b).toEqual({ gen: 2, rgen: 1, cards: b.cards, more_older: false, more_newer: true })
      expect(ids(b)).toEqual([3, 2, 1, 0])
      const a = s.list({ lane: "all", unread: false, cursor: { after: 8 } })
      expect(a).toEqual({ gen: 2, rgen: 1, cards: a.cards, more_older: true, more_newer: false, newer_unread: 0 })
      expect(ids(a)).toEqual([11, 10, 9])
      const a2 = s.list({ lane: "all", unread: false, cursor: { after: 2 }, limit: 1 })
      expect(a2).toMatchObject({ cards: [{ id: 3 }], more_newer: true, newer_unread: 5 })
   })

   it("empty pages: both more flags false, newer_unread 0, id 0 a valid cursor", () => {
      const s = fixture()
      expect(s.list({ lane: "all", unread: false, cursor: { before: 0 } })).toMatchObject({
         cards: [],
         more_older: false,
         more_newer: false,
      })
      expect(s.list({ lane: "all", unread: false, cursor: { after: 11 } })).toMatchObject({
         cards: [],
         more_newer: false,
         newer_unread: 0,
      })
      expect(s.list({ lane: "all", unread: false, cursor: { at: 0 }, limit: 1 })).toMatchObject({
         cards: [{ id: 0 }],
         at: { id: 0 },
      })
   })

   it("caps newer_unread at NEWER_UNREAD_CAP", () => {
      const s = new FakeServer().feed(0)
      s.commit(Array.from({ length: 1_002 }, () => ({ f: 0 })))
      expect(s.list({ lane: "all", unread: false, cursor: { at: "oldest" }, limit: 1 })).toMatchObject({
         newer_unread: 1_000,
      })
   })

   it("t:, f: and w: lanes, filtered by unread", () => {
      const s = fixture()
      expect(ids(s.list({ lane: "t:news", unread: true, cursor: { at: "newest" } }))).toEqual([
         11, 10, 7, 6, 4, 3, 1, 0,
      ])
      expect(ids(s.list({ lane: "f:1", unread: false, cursor: { at: "newest" } }))).toEqual([11, 9, 7, 5, 3, 1])
      expect(ids(s.list({ lane: "w:apple", unread: false, cursor: { at: "newest" } }))).toEqual([7, 3])
      expect(ids(s.list({ lane: "f:2", unread: false, cursor: { at: "newest" } }))).toEqual([])
   })
})

describe("set lanes", () => {
   it("saved: save order, the first SAVED_CAP, truncated beyond", () => {
      const s = fixture()
      expect(s.saved()).toMatchObject({ cards: [{ id: 4 }, { id: 1 }], truncated: false })
      const big = new FakeServer().feed(0)
      big.commit(Array.from({ length: 1_001 }, (_, k) => ({ f: 0, saved: 1_001 - k })))
      const p = big.saved()
      expect(p.cards).toHaveLength(1_000)
      expect(p.cards[0].id).toBe(1_000)
      expect(p.truncated).toBe(true)
   })

   it("search: whole words, the last word of 3+ letters a prefix, scope inside, newest first (D88)", () => {
      const s = fixture()
      const q = (text: string, scope: string | null, cursor: Cursor = { at: "newest" }): number[] =>
         ids(s.list({ lane: "search", search: { q: text, scope }, unread: false, cursor }))
      expect(buildMatch("de la")).toBeNull()
      expect(buildMatch("de la con")).toEqual({ words: ["de", "la", "con"], prefix: true })
      expect(buildMatch("concerts de")).toEqual({ words: ["concerts", "de"], prefix: false })
      expect(q("conc", null)).toEqual([10, 8, 6, 4, 2, 0])
      expect(q("about conc", null)).toEqual([10, 8, 6, 4, 2, 0])
      expect(q("conc about", null)).toEqual([])
      expect(q("STORY 4", "t:news")).toEqual([4])
      expect(q("story", "f:1")).toEqual([])
   })

   it("search pages by before= and after= keysets over the matches only", () => {
      const s = new FakeServer().feed(0)
      s.commit(Array.from({ length: 6 }, (_, k) => ({ f: 0, t: k % 2 === 0 ? "concert" : "other" })))
      const req = (cursor: Cursor, limit: number) =>
         s.list({ lane: "search", search: { q: "concert", scope: null }, unread: false, cursor, limit })
      const first = req({ at: "newest" }, 2) as { cards: Array<{ id: number }>; more_older: boolean }
      expect(first.cards.map((c) => c.id)).toEqual([4, 2])
      expect(first.more_older).toBe(true)
      const older = req({ before: 2 }, 2) as { cards: Array<{ id: number }>; more_older: boolean }
      expect(older.cards.map((c) => c.id)).toEqual([0])
      expect(older.more_older).toBe(false)
      const newer = req({ after: 0 }, 1) as { cards: Array<{ id: number }>; more_newer: boolean }
      expect(newer.cards.map((c) => c.id)).toEqual([2])
      expect(newer.more_newer).toBe(true)
   })

   it("the typed search path rejects what getList rejects: a long query, a first_unread anchor", () => {
      const s = fixture()
      const req = (q: string, cursor: Cursor) => () =>
         s.list({ lane: "search", search: { q, scope: null }, unread: false, cursor })
      expect(req("a".repeat(1_025), { at: "newest" })).toThrow()
      expect(req("conc", { at: "first_unread" })).toThrow()
      expect(req("conc", { at: "newest" })).not.toThrow()
   })

   it("search answers a lane page over HTTP and refuses what the server refuses (D88)", async () => {
      const s = fixture()
      const ok = await get(s, "/api/list?lane=search&q=conc&unread=0&at=newest&limit=2&i=inst-1")
      expect(ok.status).toBe(200)
      expect(ids(ok.json as { cards: Array<{ id: number }> })).toEqual([10, 8])
      for (const q of [
         "lane=search&q=conc",
         "lane=search&q=conc&unread=1&at=newest",
         "lane=search&q=conc&at=first_unread",
         "lane=search&q=conc&at=newest&before=3",
         "lane=search&q=conc&at=newest&limit=0",
         "lane=search&q=de&at=newest",
         "lane=search&q=conc&scope=saved&at=newest",
      ])
         expect([q, (await get(s, `/api/list?${q}&i=inst-1`)).status]).toEqual([q, 400])
   })
})

describe("marks (D52, D64)", () => {
   it("POST /api/read: changed lists only flips; the counts of every feed and rule a named id with a row touches", () => {
      const s = fixture()
      const r = s.markRead([3, 2, 99], true)
      // Every article of the fixture is unscored: each count is its first bucket (D189).
      expect(r).toEqual({
         rgen: 2,
         changed: [3],
         unread: { 0: 4, 1: 3 },
         ut: { 0: [4, 0, 0, 0, 0], 1: [3, 0, 0, 0, 0] },
         watch: { apple: 1 },
         wut: { apple: [1, 0, 0, 0, 0] },
         cat: {},
         cut: {},
      })
      expect(s.markRead([], false)).toEqual({
         rgen: 3,
         changed: [],
         unread: {},
         ut: {},
         watch: {},
         wut: {},
         cat: {},
         cut: {},
      })
   })

   it("POST /api/read/lane: every unread member ≤ upto; every feed's and rule's count; an unknown token is a no-op", () => {
      const s = fixture()
      expect(s.markLane("w:apple", 6)).toEqual({
         rgen: 2,
         changed: [3],
         unread: { 0: 4, 1: 3, 2: 0 },
         ut: { 0: [4, 0, 0, 0, 0], 1: [3, 0, 0, 0, 0], 2: [0, 0, 0, 0, 0] },
         watch: { apple: 1 },
         wut: { apple: [1, 0, 0, 0, 0] },
         cat: { [-1]: 0 }, // every live branch and No category, which always exists
         cut: { [-1]: [0, 0, 0, 0, 0] },
      })
      expect(s.markLane("f:0", 4)).toMatchObject({ changed: [0, 4], unread: { 0: 2 } })
      expect(s.markLane("t:nothing", 11)).toMatchObject({ rgen: 4, changed: [] })
   })

   it("POST /api/saved: appends, keeps the place of a re-save, unsaves; a save of no row writes nothing", () => {
      const s = fixture()
      expect(s.setSaved(0, true)).toEqual({ rgen: 2 })
      expect(s.setSaved(4, true)).toEqual({ rgen: 3 })
      expect(s.state().saved).toEqual([4, 1, 0])
      expect(s.setSaved(1, false)).toEqual({ rgen: 4 })
      expect(s.setSaved(99, false)).toEqual({ rgen: 5 })
      expect(s.setSaved(99, true)).toBeNull()
      expect(s.rgen).toBe(5)
      expect(s.state().saved).toEqual([4, 0])
   })
})

describe("the HTTP layer", () => {
   const I = "i=inst-1"

   it("serves an ordered page, a set lane and an article, with D59's cache headers", async () => {
      const s = fixture()
      const p = await get(s, `/api/list?lane=all&unread=0&at=first_unread&limit=2&${I}`)
      expect(p.status).toBe(200)
      expect(p.headers.get("Cache-Control")).toBe("no-store")
      expect(p.json).toMatchObject({ cards: [{ id: 1 }, { id: 0 }], at: { id: 0 } })
      expect((await get(s, `/api/list?lane=saved&at=7&unread=9&${I}`)).json).toMatchObject({ truncated: false })
      const a = await get(s, `/api/article/0?${I}`)
      expect(a.status).toBe(200)
      expect(a.headers.get("Cache-Control")).toBe("private, max-age=31536000, immutable")
      expect(a.json).toEqual({ f: 0, a: 1_700_000_001, t: "Story 0 about concerts", c: "" })
   })

   it("answers 410 for a gone id at or below last_id, 404 above it, 400 for a non-canonical id", async () => {
      const s = fixture()
      s.delete([0])
      expect(await get(s, `/api/article/0?${I}`)).toMatchObject({ status: 410, json: { error: "gone" } })
      expect(await get(s, `/api/article/12?${I}`)).toMatchObject({ status: 404, json: { error: "not found" } })
      for (const bad of ["007", "-1", "x", String(MAX_ID + 1)])
         expect((await get(s, `/api/article/${bad}?${I}`)).status).toBe(400)
   })

   it("checks i before anything else: missing 400, a replaced instance 412 even with a text/plain body", async () => {
      const s = fixture()
      expect((await get(s, "/api/list?lane=all&at=newest")).status).toBe(400)
      expect(await get(s, "/api/list?lane=all&at=newest&i=old")).toMatchObject({
         status: 412,
         json: { error: "instance" },
      })
      expect((await post(s, "/api/read?i=old", "ids=1", "text/plain")).status).toBe(412)
      expect(s.rgen).toBe(1)
   })

   it("refuses the request grammar D57 refuses", async () => {
      const s = fixture()
      for (const q of [
         "lane=all",
         "lane=all&at=newest&before=3",
         "lane=all&at=007",
         "lane=f:007&at=newest",
         "lane=bogus&at=newest",
         "lane=all&at=newest&unread=2",
         "lane=all&at=newest&limit=0",
         "lane=all&at=newest&limit=101",
         `lane=all&before=${MAX_ID + 1}`,
         "lane=search&q=de%20la&at=newest",
         `lane=search&q=${"a".repeat(1_025)}&at=newest`,
         "lane=search&q=concert&scope=saved&at=newest",
      ])
         expect([q, (await get(s, `/api/list?${q}&${I}`)).status]).toEqual([q, 400])
      expect((await get(s, `/api/list?lane=search&q=${"a".repeat(1_024)}&at=newest&${I}`)).status).toBe(200)
   })

   it("POST bodies: 415 unless labelled JSON, 400 when malformed, trailing or missing a field, 413 over 8 MiB", async () => {
      const s = fixture()
      expect((await post(s, `/api/read?${I}`, '{"ids":[1],"read":true}', "text/plain")).status).toBe(415)
      expect(
         (await post(s, `/api/read?${I}`, '{"ids":[1],"read":true}', "application/json; charset=utf-8")).status,
      ).toBe(200)
      for (const b of ['{"ids":[1]}', '{"read":true}', '{"ids":null,"read":true}', '{"ids":[1],"read":true}x', "{"])
         expect([b, (await post(s, `/api/read?${I}`, b)).status]).toEqual([b, 400])
      expect((await post(s, `/api/read/lane?${I}`, '{"lane":"saved","upto":3}')).status).toBe(400)
      expect((await post(s, `/api/read/lane?${I}`, '{"lane":"all"}')).status).toBe(400)
      expect((await post(s, `/api/saved?${I}`, '{"id":99,"saved":true}')).status).toBe(404)
      const big = `{"ids":[${"1,".repeat(4_200_000)}1],"read":true}`
      expect((await post(s, `/api/read?${I}`, big)).status).toBe(413)
   })

   it("answers 405 on a wrong method and 404 on an unknown route", async () => {
      const s = fixture()
      expect((await post(s, `/api/state`, "{}")).status).toBe(405)
      expect((await post(s, `/api/list?${I}`, "{}")).status).toBe(405)
      expect((await get(s, `/api/read?${I}`)).status).toBe(405)
      expect((await get(s, `/api/nothing?${I}`)).status).toBe(404)
   })
})

describe("the fetch adapter", () => {
   it("resolves a relative URL, logs every request with its parsed body and keepalive", async () => {
      const s = fixture()
      await s.fetch("/api/read?i=inst-1", {
         method: "POST",
         headers: { "Content-Type": "application/json" },
         body: '{"ids":[0],"read":true}',
         keepalive: true,
      })
      expect(s.requests).toEqual([
         { method: "POST", url: "/api/read?i=inst-1", body: { ids: [0], read: true }, keepalive: true },
      ])
   })

   it("failNext: a status, a content type and a redirect, for the given number of matching requests", async () => {
      const s = fixture()
      s.failNext(/^GET \/api\/list\?/, { status: 409, body: '{"error":"busy"}' }, 2)
      s.failNext(/^GET \/api\/state/, { status: 200, contentType: "text/html", body: "<html>", redirected: true })
      expect((await get(s, `/api/list?lane=saved&i=inst-1`)).status).toBe(409)
      expect((await get(s, `/api/list?lane=saved&i=inst-1`)).status).toBe(409)
      expect((await get(s, `/api/list?lane=saved&i=inst-1`)).status).toBe(200)
      const r = await s.fetch("/api/state")
      expect([r.status, r.redirected, r.headers.get("Content-Type")]).toEqual([200, true, "text/html"])
   })

   it("a network fault rejects; a hang answers headers and errors its body when the request aborts", async () => {
      const s = fixture()
      s.failNext(/state/, { network: true })
      await expect(s.fetch("/api/state")).rejects.toThrow(TypeError)
      s.failNext(/state/, { hang: true })
      const ctrl = new AbortController()
      const res = await s.fetch("/api/state", { signal: ctrl.signal })
      const body = res.text()
      ctrl.abort()
      await expect(body).rejects.toBeDefined()
   })

   it("drives the real transport: a hung body times out at API_TIMEOUT_MS", async () => {
      vi.useFakeTimers()
      const s = fixture()
      vi.stubGlobal("fetch", s.fetch)
      s.failNext(/state/, { hang: true })
      const p = apiGet("/api/state", [], { i: null }).catch((e: unknown) => e)
      await vi.advanceTimersByTimeAsync(30_000)
      expect(await p).toMatchObject({ kind: "timeout" })
      vi.useRealTimers()
   })

   it("hold: matching requests wait for release and are answered from the store as it is then", async () => {
      const s = fixture()
      const h = s.hold(/^GET \/api\/list/)
      const pending = s.fetch("/api/list?lane=all&at=newest&limit=1&i=inst-1")
      s.commit([{ f: 0 }])
      h.release()
      const page = (await (await pending).json()) as { cards: Array<{ id: number }> }
      expect(page.cards[0].id).toBe(12)
      const h2 = s.hold(/^GET \/api\/list/)
      const ctrl = new AbortController()
      const aborted = s.fetch("/api/list?lane=saved&i=inst-1", { signal: ctrl.signal })
      ctrl.abort()
      await expect(aborted).rejects.toBeDefined()
      h2.release()
   })
})

describe("staged writes and the dump", () => {
   it("commit allocates from last_id + 1 (the first id is 0) and bumps gen and fetched_at once", () => {
      const s = new FakeServer().feed(0)
      expect(s.commit([{ f: 0 }, { f: 0 }])).toEqual([0, 1])
      expect([s.gen, s.fetchedAt, s.lastId]).toEqual([2, 1_700_000_001, 1])
      s.delete([1])
      expect(s.commit([{ f: 0 }])).toEqual([2])
   })

   it("reimport changes the instance and restarts the counters", () => {
      const s = fixture()
      s.markRead([0], true)
      s.reimport()
      expect([s.instance, s.gen, s.rgen]).toEqual(["inst-2", 1, 1])
   })

   it("fromDump rebuilds the same store", () => {
      const s = fixture()
      const st = s.state()
      const d = FakeServer.fromDump({
         instance: s.instance,
         gen: s.gen,
         rgen: s.rgen,
         fetched_at: s.fetchedAt,
         last_id: s.lastId,
         feeds: Object.fromEntries([...s.feeds].map(([id, f]) => [String(id), f])),
         watch: Object.fromEntries(s.watch),
         categories: Object.fromEntries([...s.categories].map(([id, c]) => [String(id), c])),
         articles: s.articles,
      })
      expect(d.state()).toEqual(st)
      expect(d.etag()).toBe(s.etag())
   })
})

// The category lanes (D136): offers (0) holds shoes (1). Over the
// fixture, 0 and 6 sit in shoes (so in offers), 4 in offers alone, 2 and 10 in
// No category; the rest were never sorted, which is no category lane at all.
describe("categories (D136)", () => {
   function sorted(): FakeServer {
      const s = fixture().category(0, "offers").category(1, "shoes", 0)
      s.sort([
         { id: 0, cats: [1] },
         { id: 6, cats: [1] },
         { id: 4, cats: [0] },
         { id: 2, cats: [] },
         { id: 10, cats: [] },
      ])
      return s
   }

   it("the state counts every live branch, and No category apart; csort and cgen are the fake's", () => {
      const s = sorted()
      const st = s.state()
      expect(st.categories).toEqual({
         0: { name: "offers", parent: -1, pos: 0, total: 3, unread: 3, ut: [3, 0, 0, 0, 0] },
         1: { name: "shoes", parent: 0, pos: 0, total: 2, unread: 2, ut: [2, 0, 0, 0, 0] },
      })
      expect(st.uncategorized).toEqual({ total: 2, unread: 1, ut: [1, 0, 0, 0, 0] }) // 2 is read
      expect([st.csort, st.cgen]).toEqual([false, 0])
      const before = s.etag()
      s.csort = true
      expect(s.state().csort).toBe(true)
      // The ETag's last part is csort, as the real handler's (D136).
      expect([before.endsWith('.0"'), s.etag()]).toEqual([true, before.replace(/\.0"$/, '.1"')])
   })

   it("a sort records the named branches with their ancestors, none as No category, a deleted one not at all", () => {
      const s = sorted()
      expect(s.articles.find((a) => a.id === 0)?.cats).toEqual([0, 1])
      expect(s.articles.find((a) => a.id === 2)?.cats).toEqual([-1])
      expect(s.articles.find((a) => a.id === 3)?.cats).toEqual([]) // never sorted
      s.sort([{ id: 3, cats: [7] }]) // no such branch: what is left is none
      expect(s.articles.find((a) => a.id === 3)?.cats).toEqual([-1])
   })

   it("a sort bumps gen when it changes hits, and cgen only when a changed id is at or below the top", () => {
      const s = fixture().category(0, "offers")
      const at = () => [s.gen, s.cgen]
      const g = s.gen
      s.sort([{ id: 5, cats: [0] }]) // the first hits: nothing lies below a top yet
      expect(at()).toEqual([g + 1, 0])
      s.sort([
         { id: 9, cats: [0] },
         { id: 8, cats: [] },
      ]) // newer than every sorted article
      expect(at()).toEqual([g + 2, 0])
      s.sort([{ id: 9, cats: [0] }]) // the same hits again: no write at all
      expect(at()).toEqual([g + 2, 0])
      s.sort([{ id: 7, cats: [0] }]) // below the top, 9
      expect(at()).toEqual([g + 3, 1])
      s.sort([{ id: 9, cats: [] }]) // the top itself counts (<=)
      expect(at()).toEqual([g + 4, 2])
   })

   // D189: a verdict's tier, when it carries one, is written like
   // the real ApplySorts writes it; tgen moves once per sort that changed a
   // tier, at any id, and gen with it; one that changes none leaves both.
   it("a sort's tiers move tgen at any id, and gen with it; unchanged tiers and hit-only changes do not", () => {
      const s = fixture().category(0, "offers")
      const at = () => [s.gen, s.cgen, s.tgen]
      const g = s.gen
      expect(s.state().tgen).toBe(0)
      s.sort([{ id: 5, cats: [0], tier: 2 }]) // the first hits and a tier
      expect(at()).toEqual([g + 1, 0, 1])
      expect(s.articles.find((a) => a.id === 5)?.tier).toBe(2)
      s.sort([{ id: 5, cats: [0], tier: 2 }]) // the same hits and tier: no write
      expect(at()).toEqual([g + 1, 0, 1])
      s.sort([{ id: 9, cats: [0] }]) // hits alone, above the top
      expect(at()).toEqual([g + 2, 0, 1])
      s.sort([{ id: 9, cats: [0], tier: 0 }]) // the top's tier, skip: a value
      expect(at()).toEqual([g + 3, 0, 2])
      s.sort([{ id: 9, cats: [0] }]) // no tier: the stored one stays
      expect([...at(), s.articles.find((a) => a.id === 9)?.tier]).toEqual([g + 3, 0, 2, 0])
      expect(s.state().tgen).toBe(2)
   })

   it("pages c:<id> and c:none by their members; a branch the state does not list is an empty lane", () => {
      const s = sorted()
      expect(ids(s.list({ lane: "c:1", unread: false, cursor: { at: "newest" } }))).toEqual([6, 0])
      expect(ids(s.list({ lane: "c:0", unread: false, cursor: { at: "newest" } }))).toEqual([6, 4, 0])
      expect(ids(s.list({ lane: "c:none", unread: false, cursor: { at: "newest" } }))).toEqual([10, 2])
      expect(ids(s.list({ lane: "c:none", unread: true, cursor: { at: "newest" } }))).toEqual([10])
      expect(s.list({ lane: "c:7", unread: false, cursor: { at: 4 } })).toMatchObject({ cards: [], at: null })
      expect(s.list({ lane: "c:1", unread: false, cursor: { at: 4 } })).toMatchObject({ at: { id: 4 } }) // a non-member's card
   })

   it("marks: an id mark answers the branches its rows sit in, a lane mark every live branch and No category", () => {
      const s = sorted()
      expect(s.markRead([0, 2, 99], true)).toMatchObject({ changed: [0], cat: { [-1]: 1, 0: 2, 1: 1 } })
      expect(s.markRead([3], true)).toMatchObject({ cat: {} }) // never sorted
      expect(s.markLane("c:1", 6)).toMatchObject({ changed: [6], cat: { [-1]: 1, 0: 1, 1: 0 } })
      expect(s.markLane("c:none", 11)).toMatchObject({ changed: [10], cat: { [-1]: 0, 0: 1, 1: 0 } })
      expect(s.markLane("c:7", 11)).toMatchObject({ changed: [] })
   })

   it("over HTTP: c: lanes, lane marks and search scopes; a malformed c: token is a 400", async () => {
      const s = sorted()
      const i = "&i=inst-1"
      expect((await get(s, `/api/list?lane=c%3A0&at=newest${i}`)).json).toMatchObject({
         cards: [{ id: 6 }, { id: 4 }, { id: 0 }],
      })
      expect((await get(s, `/api/list?lane=search&q=story&scope=c%3A1&at=newest${i}`)).json).toMatchObject({
         cards: [{ id: 6 }, { id: 0 }],
      })
      for (const t of ["c%3A", "c%3A-1", "c%3A007", "c%3ANONE", "c%3Aoffers"])
         expect((await get(s, `/api/list?lane=${t}&at=newest${i}`)).status, t).toBe(400)
      const r = await post(s, `/api/read/lane?i=inst-1`, JSON.stringify({ lane: "c:none", upto: 11 }))
      expect(r).toMatchObject({ status: 200, json: { changed: [10], cat: { [-1]: 0 } } })
   })
})

// Relevance tiers (D189): seven articles of feed 0, ids 0..6, of
// tiers unscored, 0, 1, 2, 3, unscored and 2; the rule "apple" hits 3 and 4;
// 5 and 6 are read.
describe("relevance tiers (D189)", () => {
   function tiered(): FakeServer {
      const s = new FakeServer().feed(0, { tag: "news" }).rule("apple", 1_600_000_000)
      s.commit([
         { f: 0, t: "zero" },
         { f: 0, t: "one", tier: 0 },
         { f: 0, t: "two", tier: 1 },
         { f: 0, t: "apple three", tier: 2, hits: ["apple"] },
         { f: 0, t: "apple four", tier: 3, hits: ["apple"] },
         { f: 0, t: "five", tier: null, read: true },
         { f: 0, t: "six", tier: 2, read: true },
      ])
      return s
   }
   const newest: Cursor = { at: "newest" }

   it("page() with a tier holds only the members at or above it, never an unscored one; 0 is no filter", () => {
      const s = tiered()
      const page = (tier: number, unread = false, cursor = newest, limit?: number) =>
         s.list({ lane: "all", unread, cursor, tier, limit })
      expect(ids(page(2))).toEqual([6, 4, 3])
      expect(ids(page(3))).toEqual([4])
      expect(ids(page(1))).toEqual([6, 4, 3, 2])
      expect(ids(page(0))).toEqual([6, 5, 4, 3, 2, 1, 0])
      expect(ids(page(2, true))).toEqual([4, 3])
      // newer_unread, the more flags and first_unread are the filtered lane's.
      expect(page(2, false, { at: 3 }, 1)).toMatchObject({ cards: [{ id: 3 }], newer_unread: 1, more_newer: true })
      expect(page(3, false, { at: "first_unread" })).toMatchObject({ at: { id: 4 }, more_older: false })
      expect(page(1, false, { before: 3 })).toMatchObject({ cards: [{ id: 2 }], more_older: false })
      // A search takes the threshold like an ordered lane (D88).
      expect(ids(s.list({ lane: "search", search: { q: "apple" }, unread: false, cursor: newest, tier: 3 }))).toEqual([
         4,
      ])
   })

   it("every card carries its tier, null when unscored and 0 for skip", () => {
      const cards = tiered().list({ lane: "all", unread: false, cursor: newest }).cards
      expect(cards.map((c) => [c.id, c.tier])).toEqual([
         [6, 2],
         [5, null],
         [4, 3],
         [3, 2],
         [2, 1],
         [1, 0],
         [0, null],
      ])
   })

   it("the state counts the unread buckets [unscored, skip, maybe, read, must] and says whether a profile is set", () => {
      const s = tiered().category(0, "tech")
      s.sort([
         { id: 0, cats: [0] },
         { id: 3, cats: [0] },
         { id: 1, cats: [] },
      ])
      const st = s.state()
      expect(st.feeds[0]).toMatchObject({ unread: 5, ut: [1, 1, 1, 1, 1] })
      expect(st.watch.apple).toMatchObject({ unread: 2, ut: [0, 0, 0, 1, 1] })
      expect(st.categories[0]).toMatchObject({ unread: 2, ut: [1, 0, 0, 1, 0] })
      expect(st.uncategorized).toEqual({ total: 1, unread: 1, ut: [0, 1, 0, 0, 0] })
      expect(st.rprof).toBe(false)
      s.setProfile("I follow example things")
      expect(s.state().rprof).toBe(true)
   })

   it("setting and clearing the profile each move gen, so the state's ETag moves with rprof; the same value moves neither", async () => {
      const s = tiered()
      const get = async (tag: string): Promise<[number, string, boolean | undefined]> => {
         const res = await s.fetch(`/api/state`, { headers: { "If-None-Match": tag } })
         const rprof = res.status === 200 ? ((await res.json()) as IStateWire).rprof : undefined
         return [res.status, res.headers.get("ETag") ?? "", rprof]
      }
      const t0 = s.etag()
      s.setProfile("  I follow example things ")
      const [c1, t1, r1] = await get(t0)
      expect([c1, t1 !== t0, r1]).toEqual([200, true, true])
      s.setProfile("I follow example things") // the same value, trimmed
      expect(await get(t1)).toEqual([304, t1, undefined])
      s.setProfile("")
      const [c2, t2, r2] = await get(t1)
      expect([c2, t2 !== t1, r2]).toEqual([200, true, false])
      s.setProfile(" ") // clearing again
      expect(await get(t2)).toEqual([304, t2, undefined])
   })

   it("a lane mark under a threshold marks only what the lane shows; marks answer every count's buckets", () => {
      const s = tiered()
      expect(s.markLane("all", 6, 2)).toEqual({
         rgen: 2,
         changed: [3, 4],
         unread: { 0: 3 },
         ut: { 0: [1, 1, 1, 0, 0] },
         watch: { apple: 0 },
         wut: { apple: [0, 0, 0, 0, 0] },
         cat: { [-1]: 0 },
         cut: { [-1]: [0, 0, 0, 0, 0] },
      })
      expect(s.markRead([2, 3], false)).toMatchObject({
         changed: [3], // 2, under the threshold, was never marked
         ut: { 0: [1, 1, 1, 1, 0] },
         wut: { apple: [0, 0, 0, 1, 0] },
         cut: {},
      })
      expect(s.markLane("all", 6, 0)).toMatchObject({ changed: [0, 1, 2, 3], ut: { 0: [0, 0, 0, 0, 0] } })
   })

   it("over HTTP: tier= after unread, the saved lane's refusal, the lane mark's tier, both messages verbatim", async () => {
      const s = tiered()
      const I = "i=inst-1"
      expect((await get(s, `/api/list?lane=all&unread=1&tier=2&at=newest&${I}`)).json).toMatchObject({
         cards: [
            { id: 4, tier: 3 },
            { id: 3, tier: 2 },
         ],
      })
      expect((await get(s, `/api/list?lane=all&tier=0&at=newest&limit=1&${I}`)).json).toMatchObject({
         cards: [{ id: 6 }],
      })
      expect((await get(s, `/api/list?lane=search&q=apple&tier=3&at=newest&${I}`)).json).toMatchObject({
         cards: [{ id: 4 }],
      })
      for (const [q, error] of [
         ["lane=all&at=newest&tier=4", 'tier must be 0 to 3, not "4"'],
         ["lane=all&at=newest&tier=01", 'tier must be 0 to 3, not "01"'],
         ["lane=all&at=newest&tier=%2B1", 'tier must be 0 to 3, not "+1"'],
         ["lane=all&at=newest&tier=x", 'tier must be 0 to 3, not "x"'],
         ["lane=all&at=newest&tier=", 'tier must be 0 to 3, not ""'],
         ["lane=search&q=apple&at=newest&tier=-1", 'tier must be 0 to 3, not "-1"'],
         ["lane=saved&tier=1", "the saved lane takes no tier"],
         ["lane=saved&tier=0", "the saved lane takes no tier"],
      ])
         expect([q, await get(s, `/api/list?${q}&${I}`)]).toMatchObject([q, { status: 400, json: { error } }])
      for (const [tier, error] of [
         [4, 'tier must be 0 to 3, not "4"'],
         [-1, 'tier must be 0 to 3, not "-1"'],
      ] as const)
         expect(await post(s, `/api/read/lane?${I}`, JSON.stringify({ lane: "all", upto: 6, tier }))).toMatchObject({
            status: 400,
            json: { error },
         })
      expect(s.rgen).toBe(1) // a refused tier wrote nothing
      expect(await post(s, `/api/read/lane?${I}`, '{"lane":"all","upto":6,"tier":2}')).toMatchObject({
         status: 200,
         json: { changed: [3, 4] },
      })
   })
})

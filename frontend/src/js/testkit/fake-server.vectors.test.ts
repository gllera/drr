// @vitest-environment node
// The API vectors (RDR-15): backend/testdata/api-vectors.json holds a store
// dump and an ordered request script whose answers backend/api_vectors_test.go
// recorded from the REAL handlers. The fake server loads the dump and must
// answer the same script the same way, so the two implementations of spec §4.2
// cannot drift apart: a fake that disagrees with the server would make every
// client-core test that runs over it vacuous (step-5 design §15 #18).
import { readFileSync } from "node:fs"
import { dirname, join } from "node:path"
import { fileURLToPath } from "node:url"
import { describe, expect, it } from "vitest"
import { FakeServer, type ApiVectorsStore } from "./fake-server"

interface VectorRequest {
   method: string
   url: string
   headers?: Record<string, string>
   body?: string
   status: number
   compare?: "set" // a search answer: BM25 cannot be faked, so membership and truncated only
   etag?: string
   response?: unknown
}

const here = dirname(fileURLToPath(import.meta.url))
const vectors = JSON.parse(readFileSync(join(here, "../../../../backend/testdata/api-vectors.json"), "utf8")) as {
   comment: string
   store: ApiVectorsStore
   script: VectorRequest[]
}

// The error bodies the spec fixes literally (spec §4.3, §4.4); every other
// error is compared by status alone — its message is the handler's prose and
// the reader never branches on it.
const FIXED_ERRORS = new Set([412, 503])

function asSet(v: unknown): unknown {
   const p = v as { gen: number; rgen: number; truncated: boolean; cards: Array<{ id: number }> }
   return { gen: p.gen, rgen: p.rgen, truncated: p.truncated, cards: [...p.cards].sort((a, b) => a.id - b.id) }
}

describe("the fake server against the real handlers' vectors", () => {
   it("has the script", () => {
      expect(vectors.script.length).toBeGreaterThanOrEqual(50)
      expect(vectors.store.articles.some((a) => a.id === 0)).toBe(true) // id 0 is a real id (D42)
   })

   it("answers every request in order as the real handlers did: status, ETag and body", async () => {
      const s = FakeServer.fromDump(vectors.store)
      for (const [k, r] of vectors.script.entries()) {
         const at = `#${k} ${r.method} ${r.url}`
         const res = await s.fetch(r.url, { method: r.method, headers: r.headers, body: r.body })
         const text = await res.text()
         expect({ at, status: res.status }).toEqual({ at, status: r.status })
         if (r.etag !== undefined) expect({ at, etag: res.headers.get("ETag") }).toEqual({ at, etag: r.etag })
         if (r.response === undefined || (r.status >= 300 && !FIXED_ERRORS.has(r.status))) continue
         const got: unknown = JSON.parse(text)
         if (r.compare === "set") expect({ at, got: asSet(got) }).toEqual({ at, got: asSet(r.response) })
         else expect({ at, got }).toEqual({ at, got: r.response })
      }
   })
})

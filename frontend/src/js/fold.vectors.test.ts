// @vitest-environment node
// The fold contract's shared vectors: backend/engine/testdata/fold-vectors.json
// is the table the Go side (engine.TestFoldVectors) checks Fold against too.
// The FTS index stores the server's fold and the reader highlights with its
// own, so the two must agree on every row.
import { readFileSync } from "node:fs"
import { dirname, join } from "node:path"
import { fileURLToPath } from "node:url"
import { describe, expect, it, vi } from "vitest"

// search.ts imports the static data layer; fold() needs none of it.
vi.mock("./data", () => ({ activeStore: () => ({}) }))

import { fold } from "./search"

interface FoldVector {
   in: string
   want: string
}

const here = dirname(fileURLToPath(import.meta.url))
const vectors = JSON.parse(
   readFileSync(join(here, "../../../backend/engine/testdata/fold-vectors.json"), "utf8"),
) as FoldVector[]

describe("fold vectors shared with the Go engine", () => {
   it("has the table", () => {
      expect(vectors.length).toBeGreaterThanOrEqual(16)
   })
   it.each(vectors.map((v) => [v.in, v.want]))("fold(%j) = %j", (input, want) => {
      expect(fold(input)).toBe(want)
   })
})

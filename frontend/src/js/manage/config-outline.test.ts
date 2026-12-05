// manage/config-outline.test.ts — the configuration outline's line partition
// (D205): the byte-for-byte round trip, the cut into sections and
// entries, the summaries and the line locator.
import { describe, expect, it } from "vitest"
import { entrySummary, joinDoc, lineCount, locateLine, sectionSummary, splitDoc } from "./config-outline"
import type { Outline } from "./config-outline"

const DOC = [
   "# drr configuration",
   "# edited with `drr store edit`",
   "# one document",
   "",
   "version: 1",
   "recipes:",
   "  default:",
   "    ingest: rss",
   '    pipe: ""',
   "  X:",
   "    ingest: rss",
   "transforms:",
   "  deals: |",
   "    # Output",
   "    - one",
   "    key: value",
   "categories:",
   "  - id: 3",
   "    path: AI/Agents",
   "  - path: Science",
   "# was: 'old profile'",
   "relevance_profile: 'It''s me'",
   "category_sources:",
   "  tags:",
   "    - ai",
   "  feeds:",
   "    - 1",
   "feeds:",
   "  - id: 0",
   "    title: Alpha",
   "    url: https://a.example.com/feed",
   "  # was: Beta old",
   "  - id: 12",
   '    title: "Beta \\"B\\""',
   "  - title: Gamma",
   "    url: https://g.example.com/rss",
   "",
].join("\n")

const sec = (text: string, key: string) => splitDoc(text).sections.find((s) => s.key === key)!
const keys = (text: string, key: string) => sec(text, key).entries.map((e) => e.key)

function mulberry32(seed: number): () => number {
   return () => {
      seed = (seed + 0x6d2b79f5) | 0
      let t = Math.imul(seed ^ (seed >>> 15), 1 | seed)
      t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t
      return ((t ^ (t >>> 14)) >>> 0) / 4294967296
   }
}

describe("round trip", () => {
   it("round-trips DOC and every cut of it", () => {
      for (let i = 0; i <= DOC.length; i++) {
         expect(joinDoc(splitDoc(DOC.slice(0, i)))).toBe(DOC.slice(0, i))
         expect(joinDoc(splitDoc(DOC.slice(i)))).toBe(DOC.slice(i))
      }
   })

   it("round-trips arbitrary text", () => {
      const fixed = ["", "\n", "a", "a\r\nb:\r\n  - x\r\n", "x: 1", "# only\n# comments\n", "---\nfoo: 1\n"]
      for (const t of fixed) expect(joinDoc(splitDoc(t))).toBe(t)
      expect(splitDoc("").sections).toEqual([])

      const rnd = mulberry32(20261204)
      const alphabet = " -#:\n\r'\"ab1"
      for (let n = 0; n < 500; n++) {
         let t = DOC
         const at = Math.floor(rnd() * t.length)
         const len = 1 + Math.floor(rnd() * 20)
         if (rnd() < 0.5) {
            let ins = ""
            for (let k = 0; k < len; k++) ins += alphabet[Math.floor(rnd() * alphabet.length)]
            t = t.slice(0, at) + ins + t.slice(at)
         } else {
            t = t.slice(0, at) + t.slice(at + len)
         }
         expect(joinDoc(splitDoc(t))).toBe(t)
      }

      const big = ["version: 1", "feeds:"]
      for (let i = 0; i < 2000; i++) {
         big.push(
            `  - id: ${i}`,
            `    title: Feed ${i}`,
            `    url: https://f${i}.example.com/rss`,
            "    tags:",
            "      - x",
         )
      }
      const bigText = big.join("\n") + "\n"
      expect(lineCount(bigText)).toBe(10002)
      const o = splitDoc(bigText)
      expect(joinDoc(o)).toBe(bigText)
      expect(o.sections[1].entries).toHaveLength(2000)
   })
})

describe("splitDoc", () => {
   it("splits DOC into its sections and entries", () => {
      const o = splitDoc(DOC)
      expect(o.sections.map((s) => s.key)).toEqual([
         "#about",
         "version",
         "recipes",
         "transforms",
         "categories",
         "relevance_profile",
         "category_sources",
         "feeds",
      ])
      expect(o.sections.map((s) => s.kind)).toEqual([
         "about",
         "scalar",
         "collection",
         "collection",
         "collection",
         "scalar",
         "collection",
         "collection",
      ])
      expect(sec(DOC, "feeds").list).toBe(true)
      expect(keys(DOC, "feeds")).toEqual(["id:0", "id:12", "#1"])
      expect(sec(DOC, "recipes").list).toBe(false)
      expect(keys(DOC, "recipes")).toEqual(["default", "X"])
      expect(keys(DOC, "categories")).toEqual(["id:3", "#1"])
      expect(keys(DOC, "category_sources")).toEqual(["tags", "feeds"])
      expect(sec(DOC, "feeds").head).toBe("feeds:\n")
   })

   it("keeps a block scalar's look-alike lines in its entry", () => {
      const t = sec(DOC, "transforms")
      expect(t.entries.map((e) => e.key)).toEqual(["deals"])
      for (const l of ["# Output", "- one", "key: value"]) expect(t.entries[0].text).toContain(l)
   })

   it("gives a comment run to what follows it", () => {
      expect(sec(DOC, "feeds").entries[1].text.startsWith("  # was: Beta old\n  - id: 12")).toBe(true)
      expect(sec(DOC, "relevance_profile").entries[0].text.startsWith("# was: 'old profile'\n")).toBe(true)
      expect(sec(DOC, "categories").entries[1].text).toBe("  - path: Science\n")
   })

   it("makes a #lead entry of lines before the first entry", () => {
      expect(keys("m:\n    # stray\n  a: 1\n  b: 2\n", "m")).toEqual(["#lead", "a", "b"])
      expect(keys("m:\n  a: 1\n    deep\n  b: 2\n", "m")).toEqual(["a", "b"])
      expect(keys("l:\n  - a\n  # c\n  - b\n", "l")).toEqual(["#1", "#2"])
   })

   it("CRLF text splits as LF text does", () => {
      const crlf = DOC.replaceAll("\n", "\r\n")
      const a = splitDoc(DOC)
      const b = splitDoc(crlf)
      expect(b.sections.map((s) => [s.key, s.kind, s.list, s.entries.map((e) => e.key)])).toEqual(
         a.sections.map((s) => [s.key, s.kind, s.list, s.entries.map((e) => e.key)]),
      )
      expect(joinDoc(b)).toBe(crlf)
   })

   it("splits text without a final newline", () => {
      const t = DOC.trimEnd()
      expect(keys(t, "feeds")).toEqual(["id:0", "id:12", "#1"])
      expect(joinDoc(splitDoc(t))).toBe(t)
   })
})

describe("summaries", () => {
   const feeds = sec(DOC, "feeds")
   it("summarizes entries and sections", () => {
      expect(entrySummary(feeds, feeds.entries[0])).toEqual({ label: "0 Alpha", detail: "https://a.example.com/feed" })
      expect(entrySummary(feeds, feeds.entries[1]).label).toBe('12 Beta "B"')
      expect(entrySummary(feeds, feeds.entries[2])).toEqual({
         label: "new Gamma",
         detail: "https://g.example.com/rss",
      })
      const cats = sec(DOC, "categories")
      expect(entrySummary(cats, cats.entries[0]).label).toBe("3 AI/Agents")
      const rec = sec(DOC, "recipes")
      expect(entrySummary(rec, rec.entries[0])).toEqual({ label: "default", detail: "" })
      expect(sectionSummary(feeds)).toBe("feeds (3)")
      expect(sectionSummary(sec(DOC, "relevance_profile"))).toBe("relevance_profile: It's me")
      expect(sectionSummary(sec(DOC, "version"))).toBe("version: 1")
      expect(sectionSummary(sec(DOC, "#about"))).toBe("About this document")
      const tr = sec(DOC, "transforms")
      expect(entrySummary(tr, tr.entries[0])).toEqual({ label: "deals", detail: "" })
   })

   it("cuts a long title to 80 characters ending in an ellipsis", () => {
      const t = `feeds:\n  - id: 1\n    title: ${"x".repeat(200)}\n`
      const s = sec(t, "feeds")
      const label = entrySummary(s, s.entries[0]).label
      expect([...label]).toHaveLength(80)
      expect(label.endsWith("…")).toBe(true)
   })

   it("an entry holding only whitespace reads (empty) and leaves the section's count", () => {
      const o = splitDoc(DOC)
      const f = o.sections.find((s) => s.key === "feeds")!
      f.entries[1].text = "  \n\n"
      expect(entrySummary(f, f.entries[1])).toEqual({ label: "(empty)", detail: "" })
      expect(sectionSummary(f)).toBe("feeds (2)")
      f.entries[2].text = ""
      expect(entrySummary(f, f.entries[2])).toEqual({ label: "(empty)", detail: "" })
      expect(sectionSummary(f)).toBe("feeds (1)")
      const r = o.sections.find((s) => s.key === "recipes")!
      r.entries[0].text = " \t\n"
      expect(entrySummary(r, r.entries[0])).toEqual({ label: "(empty)", detail: "" })
      expect(sectionSummary(r)).toBe("recipes (1)")
   })

   it("describes a block scalar by its first line and a lead entry by name", () => {
      const p = sec("relevance_profile: |\n  I like Go\n  and Rust\n", "relevance_profile")
      expect(sectionSummary(p)).toBe("relevance_profile: I like Go")
      const m = sec("m:\n    # stray\n  a: 1\n", "m")
      expect(m.entries[0].key).toBe("#lead")
      expect(entrySummary(m, m.entries[0]).label).toBe("(before the first entry)")
      expect(sectionSummary(m)).toBe("m (1)")
      expect(entrySummary(m, m.entries[1])).toEqual({ label: "a", detail: "1" })
   })
})

describe("locateLine", () => {
   const lineOf = (text: string, needle: string) => text.split("\n").findIndex((l) => l.includes(needle)) + 1

   it("locates a line over the current texts", () => {
      const o = splitDoc(DOC)
      const fi = o.sections.findIndex((s) => s.key === "feeds")
      expect(locateLine(o, lineOf(DOC, "url: https://a.example.com/feed"))).toEqual({
         section: fi,
         entry: 0,
         line: 3,
      })
      expect(locateLine(o, lineOf(DOC, "feeds:\n") || DOC.split("\n").lastIndexOf("feeds:") + 1)).toEqual({
         section: fi,
         entry: -1,
         line: 1,
      })
      expect(locateLine(o, 1000)).toBeNull()
      expect(locateLine(o, 0)).toBeNull()

      const ri = o.sections.findIndex((s) => s.key === "recipes")
      const target = lineOf(DOC, "url: https://a.example.com/feed")
      o.sections[ri].entries[0].text += "    extra: 1\n    more: 2\n"
      expect(locateLine(o, target + 2)).toEqual({ section: fi, entry: 0, line: 3 })
   })
})

// A box can lose its final newline (a paste without one, a Backspace on its
// last empty line): joinDoc then ends it with one when a non-empty piece
// follows, so the next block never continues its last line, and locateLine
// counts the lines the same way.
describe("a piece without a final newline (D205)", () => {
   const pieceOf = (o: Outline, at: { section: number; entry: number }): string =>
      at.entry < 0 ? o.sections[at.section].head : o.sections[at.section].entries[at.entry].text
   // Every line of the joined text is, whole, the line locateLine names in its piece.
   function agrees(o: Outline): void {
      const joined = joinDoc(o)
      const rows = joined.split("\n")
      const n = lineCount(joined)
      for (let i = 1; i <= n; i++) {
         const at = locateLine(o, i)
         expect(at, `line ${i}`).not.toBeNull()
         expect(pieceOf(o, at!).split("\n")[at!.line - 1], `line ${i}`).toBe(rows[i - 1])
      }
      expect(locateLine(o, n + 1)).toBeNull()
   }
   const find = (o: Outline, key: string) => o.sections.find((s) => s.key === key)!

   it("a middle entry ends with a newline before the next entry", () => {
      const o = splitDoc(DOC)
      find(o, "feeds").entries[0].text = "  - id: 0\n    title: Alpha"
      const joined = joinDoc(o)
      expect(joined).toBe(DOC.replace("    title: Alpha\n    url: https://a.example.com/feed\n", "    title: Alpha\n"))
      expect(joined).toContain("    title: Alpha\n  # was: Beta old\n  - id: 12\n")
      agrees(o)
   })

   it("a section's last entry ends with a newline before the next section", () => {
      const o = splitDoc(DOC)
      find(o, "transforms").entries[0].text = "  deals: |\n    New prompt from clipboard"
      find(o, "relevance_profile").entries[0].text = "relevance_profile: |\n  Me"
      const joined = joinDoc(o)
      expect(joined).toContain("  deals: |\n    New prompt from clipboard\ncategories:\n")
      expect(joined).toContain("relevance_profile: |\n  Me\ncategory_sources:\n")
      expect(splitDoc(joined).sections.map((s) => s.key)).toEqual(o.sections.map((s) => s.key))
      agrees(o)
   })

   it("an empty piece between changes nothing: the next non-empty one starts its own line", () => {
      const o = splitDoc(DOC)
      const feeds = find(o, "feeds")
      feeds.entries[0].text = "  - id: 0"
      feeds.entries[1].text = ""
      expect(joinDoc(o).endsWith("  - id: 0\n  - title: Gamma\n    url: https://g.example.com/rss\n")).toBe(true)
      agrees(o)
   })

   it("the document's last non-empty piece is joined as it is", () => {
      const o = splitDoc(DOC)
      const feeds = find(o, "feeds")
      feeds.entries[2].text = "  - title: Gamma"
      expect(joinDoc(o).endsWith('    title: "Beta \\"B\\""\n  - title: Gamma')).toBe(true)
      agrees(o)
      feeds.entries[2].text = ""
      feeds.entries[1].text = "  - id: 12"
      expect(joinDoc(o).endsWith("    url: https://a.example.com/feed\n  - id: 12")).toBe(true)
      agrees(o)
   })

   it("locateLine agrees with joinDoc over random cuts of the pieces", () => {
      const rnd = mulberry32(4)
      for (let n = 0; n < 200; n++) {
         const o = splitDoc(DOC)
         for (const s of o.sections) {
            for (const e of s.entries) {
               const r = rnd()
               if (r < 0.2) e.text = ""
               else if (r < 0.5) e.text = e.text.replace(/\n$/, "")
               else if (r < 0.6) e.text = " \t"
            }
         }
         agrees(o)
      }
   })
})

describe("lineCount", () => {
   it("counts lines", () => {
      expect(lineCount("")).toBe(0)
      expect(lineCount("a")).toBe(1)
      expect(lineCount("a\n")).toBe(1)
      expect(lineCount("a\nb")).toBe(2)
   })
})

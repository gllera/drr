import { describe, expect, it } from "vitest"
import { FoldModel, columns, diffText } from "./config-fold"
import { DOC, ENTRY_FOLDS, ENTRY_ROWS, REGIONS, bigDoc, naiveProjection, naiveRegions } from "../testkit/config-doc"

// D209: the fold model.

const m = (t = DOC) => new FoldModel(t)
const regionsOf = (x: FoldModel) => {
   const r = new Map<number, number>()
   for (let l = 0; l < x.lineCount(); l++) if (x.regionEnd(l) >= 0) r.set(l, x.regionEnd(l))
   return r
}
// The box offset of row r of the projection.
const rowStart = (x: FoldModel, r: number): number => {
   const rows = x.rows()
   let off = 0
   const p = x.projection()
   for (let i = 0; i < r; i++) off = p.indexOf("\n", off) + 1
   expect(rows.length).toBeGreaterThan(r)
   return off
}

describe("lines", () => {
   it("counts and splits lines", () => {
      expect(m("").lineCount()).toBe(1)
      expect(m("a\n").lineCount()).toBe(2)
      expect(m("a").lineCount()).toBe(1)
      expect(m("a\r\nb").lineText(0)).toBe("a\r")
      const x = m("ab\ncd\n")
      expect(x.lineStart(1)).toBe(3)
      expect(x.lineOf(2)).toBe(0)
      expect(x.lineOf(3)).toBe(1)
      expect(x.lineOf(6)).toBe(2)
   })
})

describe("regions", () => {
   it("follow indentation, as VS Code folds YAML", () => {
      expect(regionsOf(m())).toEqual(REGIONS)
      expect(naiveRegions(DOC)).toEqual(REGIONS)
   })
   it("are the same over CRLF and without a final newline", () => {
      expect(regionsOf(m(DOC.replaceAll("\n", "\r\n")))).toEqual(REGIONS)
      expect(regionsOf(m(DOC.slice(0, -1)))).toEqual(REGIONS)
   })
   it("small cases", () => {
      expect(regionsOf(m("a:\n\tb: 1\n"))).toEqual(new Map([[0, 1]]))
      expect(regionsOf(m("a:\n  # c\n"))).toEqual(new Map([[0, 1]]))
      expect(regionsOf(m("a:\n  b\n\n\nc: 1\n"))).toEqual(new Map([[0, 1]]))
      expect(regionsOf(m("pipe:\n- x\n"))).toEqual(new Map())
   })
})

describe("folds", () => {
   it("the open state folds every entry", () => {
      const x = m()
      x.foldEntries()
      expect(x.foldedLines()).toEqual(ENTRY_FOLDS)
   })
   it("are independent", () => {
      const x = m()
      x.foldEntries()
      expect(x.fold(29)).toBe(true)
      x.unfold(29)
      expect(x.foldedLines()).toEqual(ENTRY_FOLDS)
      expect(x.fold(3)).toBe(false)
      expect(x.foldedLines()).toEqual(ENTRY_FOLDS)
   })
   it("foldAll and unfoldAll", () => {
      const x = m()
      x.foldAll()
      expect(x.foldedLines()).toEqual([...REGIONS.keys()])
      x.unfoldAll()
      expect(x.foldedLines()).toEqual([])
   })
   it("unfoldHiding opens every fold above a line", () => {
      const x = m()
      x.fold(29)
      x.fold(30)
      x.unfoldHiding(32)
      expect(x.folded(29)).toBe(false)
      expect(x.folded(30)).toBe(false)
   })
   it("innermostUnfolded", () => {
      const x = m()
      expect(x.innermostUnfolded(32)).toBe(30)
      x.fold(30)
      expect(x.innermostUnfolded(30)).toBe(29)
      expect(x.innermostUnfolded(12)).toBe(11)
      expect(x.innermostUnfolded(3)).toBe(-1)
   })
   it("unfoldNotes opens the fold hiding a note and the entry right under one", () => {
      const x = m()
      x.foldEntries()
      x.unfoldNotes((l) => /^ *# conflict: /.test(l))
      expect(x.foldedLines()).toEqual(ENTRY_FOLDS.filter((l) => l !== 36))
      const lines = DOC.split("\n")
      lines.splice(32, 0, '    # conflict: the store now has "https://c.example.com/rss"')
      const y = m(lines.join("\n"))
      y.foldEntries()
      y.unfoldNotes((l) => /^ *# conflict: /.test(l))
      expect(y.folded(30)).toBe(false)
   })
})

describe("the projection", () => {
   it("hides the folded lines", () => {
      const x = m()
      expect(x.projection()).toBe(DOC)
      x.foldEntries()
      expect(x.rows()).toEqual(ENTRY_ROWS)
      expect(x.projection()).toBe(naiveProjection(DOC, ENTRY_FOLDS))
   })
   it("matches the naive projection over every fold set of nested folds", () => {
      const x = m()
      x.foldAll()
      expect(x.projection()).toBe(naiveProjection(DOC, [...REGIONS.keys()]))
      x.unfold(29)
      expect(x.projection()).toBe(
         naiveProjection(
            DOC,
            [...REGIONS.keys()].filter((l) => l !== 29),
         ),
      )
   })
   it("maps a folded run to the position after it, or before it with bias before", () => {
      const x = m()
      x.foldEntries()
      const rs = (r: number) => rowStart(x, r)
      expect(x.boxToDoc(rs(17))).toBe(x.lineStart(35))
      expect(x.boxToDoc(rs(17), "before")).toBe(x.lineStart(31))
      expect(x.boxToDoc(rs(16) + 9)).toBe(x.lineStart(30) + 9)
      expect(x.runBefore(rs(17))).toBe(30)
      expect(x.runBefore(rs(16))).toBe(-1)
      expect(x.lineEndFold(rs(16) + 9)).toBe(30)
      expect(x.lineEndFold(rs(16) + 3)).toBe(-1)
      expect(x.docToBox(x.lineStart(32) + 3)).toBe(rs(16) + 9)
      expect(x.docToBox(x.lineStart(35))).toBe(rs(17))
   })
   it("has an end row after a hidden end", () => {
      const x = m("a:\n  b\n  c")
      x.fold(0)
      expect(x.projection()).toBe("a:\n")
      expect(x.rows()).toEqual([0, -1])
      expect(x.boxToDoc(3)).toBe(10)
      expect(x.boxToDoc(3, "before")).toBe(3)
      expect(x.runBefore(3)).toBe(0)
      // The end row is a row of its own, though its offset maps to the hidden last line.
      expect([0, 2, 3, 9].map((p) => x.rowAt(p))).toEqual([0, 0, 1, 1])
   })
   it("gives the row of a box offset", () => {
      const x = m()
      x.foldEntries()
      const rs = (r: number) => rowStart(x, r)
      expect(x.rowAt(0)).toBe(0)
      expect(x.rowAt(rs(16))).toBe(16)
      expect(x.rowAt(rs(17) - 1)).toBe(16)
      expect(x.rowAt(rs(17))).toBe(17)
      expect(x.rowAt(x.projection().length + 5)).toBe(x.rows().length - 1)
   })
})

describe("against the naive oracles", () => {
   it("agrees on random documents", () => {
      let seed = 20261205
      const rnd = () => {
         seed = (seed * 1664525 + 1013904223) >>> 0
         return seed / 4294967296
      }
      const bits = ["  ", "- ", "# ", "a:", " b", "\t", "\n", "\n", "\r\n", "x"]
      for (let n = 0; n < 300; n++) {
         let t = ""
         for (let i = rnd() * 60; i > 0; i--) t += bits[Math.floor(rnd() * bits.length)]
         const x = m(t)
         expect(regionsOf(x)).toEqual(naiveRegions(t))
         const starts = [...naiveRegions(t).keys()].filter(() => rnd() < 0.5)
         for (const f of starts) x.fold(f)
         expect(x.projection()).toBe(naiveProjection(t, starts))
         const len = x.projection().length
         for (let p = 0; p <= len; p++) {
            const d = x.boxToDoc(p)
            expect(d).toBeGreaterThanOrEqual(0)
            expect(d).toBeLessThanOrEqual(t.length)
            if (!(p === len && x.rows().includes(-1))) expect(x.docToBox(d)).toBe(p)
         }
      }
   })
})

describe("hints", () => {
   it("name a folded entry and count a folded section", () => {
      const x = m()
      x.foldEntries()
      expect(x.hint(30)).toBe("Alpha")
      expect(x.hint(36)).toBe('Beta "B"')
      expect(x.hint(20)).toBe("AI/Agents")
      expect(x.hint(39)).toBe("")
      expect(x.hint(22)).toBe("")
      expect(x.hint(5)).toBe("")
      expect(x.hint(11)).toBe("")
      x.foldAll()
      expect(x.hint(4)).toBe("(1)")
      expect(x.hint(9)).toBe("(1)")
      expect(x.hint(19)).toBe("(2)")
      expect(x.hint(24)).toBe("(2)")
      expect(x.hint(29)).toBe("(3)")
   })
   it("cuts a long title", () => {
      const x = m(`l:\n  - id: 1\n    title: ${"x".repeat(100)}\n`)
      expect(x.hint(1)).toBe("x".repeat(79) + "…")
   })
})

describe("columns", () => {
   it("counts code points with tab stops of 2", () => {
      expect(columns("  - id: 0")).toBe(9)
      expect(columns("\tx")).toBe(3)
      expect(columns("a\tb")).toBe(3)
      expect(columns("é🎉")).toBe(2)
   })
})

// mulberry32: a seeded PRNG, so a failing seed replays.
function mulberry32(seed: number): () => number {
   return () => {
      seed = (seed + 0x6d2b79f5) | 0
      let t = Math.imul(seed ^ (seed >>> 15), 1 | seed)
      t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t
      return ((t ^ (t >>> 14)) >>> 0) / 4294967296
   }
}

describe("edits through folds", () => {
   const entries = () => {
      const x = m()
      x.foldEntries()
      return x
   }

   it("diffText places a repeated character where the caret was", () => {
      expect(diffText("aa", "a", { start: 1, end: 1 }, true)).toEqual({ from: 0, to: 1, text: "" })
      expect(diffText("aa", "a", { start: 1, end: 1 })).toEqual({ from: 1, to: 2, text: "" })
      expect(diffText("aa", "aaa", { start: 1, end: 1 })).toEqual({ from: 1, to: 1, text: "a" })
      expect(diffText("ab", "ab")).toEqual({ from: 2, to: 2, text: "" })
      expect(diffText("abc", "aXc")).toEqual({ from: 1, to: 2, text: "X" })
      expect(diffText("abcd", "aXd", { start: 1, end: 3 })).toEqual({ from: 1, to: 3, text: "X" })
   })

   it("typing on a folded line's text keeps the fold", () => {
      const x = entries()
      const p = rowStart(x, 16) + 9
      x.apply(x.boxChange(p, p, "0"))
      expect(x.lineText(30)).toBe("  - id: 00")
      expect(x.folded(30)).toBe(true)
   })

   it("Enter at the end of a folded line opens it", () => {
      const x = entries()
      const p = rowStart(x, 16) + 9
      x.apply(x.boxChange(p, p, "\n"))
      expect(x.folded(30)).toBe(false)
      expect(x.folded(31)).toBe(false)
      expect(x.projection()).toContain("    title: Alpha\n")
   })

   it("an insertion at the run position goes after the folded lines", () => {
      const x = entries()
      const p = rowStart(x, 17)
      const c = x.boxChange(p, p, "x")
      expect(c).toEqual({ from: x.lineStart(35), to: x.lineStart(35), text: "x" })
      x.apply(c)
      expect(x.folded(30)).toBe(true)
      expect(x.lineText(35)).toBe("x  # conflict: the store removed this entry")
   })

   it("a selection holding a folded line with its line break takes the block", () => {
      const x = entries()
      const c = x.boxChange(rowStart(x, 16), rowStart(x, 17), "")
      expect(c).toEqual({ from: x.lineStart(30), to: x.lineStart(35), text: "" })
      x.apply(c)
      expect(x.text).not.toContain("title: Alpha")
      expect(x.foldedLines()).toEqual([5, 10, 20, 22, 25, 27, 31, 34])
   })

   it("Delete on the line break alone at the end of a folded line takes the block and joins the next line", () => {
      const x = entries()
      const c = x.boxChange(rowStart(x, 16) + 9, rowStart(x, 17), "")
      expect(c).toEqual({ from: x.lineStart(31) - 1, to: x.lineStart(35), text: "" })
      x.apply(c)
      expect(x.lineText(30)).toBe("  - id: 0  # conflict: the store removed this entry")
      expect(x.folded(30)).toBe(false)
   })

   it("with endBias before, only the line break goes, and the fold opens", () => {
      const x = entries()
      const nl = x.lineStart(31) - 1
      const c = x.boxChange(rowStart(x, 16) + 9, rowStart(x, 17), "", "before")
      expect(c).toEqual({ from: nl, to: nl + 1, text: "" })
      x.apply(c)
      expect(x.lineText(30)).toBe("  - id: 0    title: Alpha")
      expect(x.folded(30)).toBe(false)
      expect(x.text).toBe(DOC.slice(0, nl) + DOC.slice(nl + 1))
   })

   it("an edit that moves the next line's indent into the region opens the fold", () => {
      const x = entries()
      const p = rowStart(x, 17)
      x.apply(x.boxChange(p, p, "    "))
      expect(x.folded(30)).toBe(false)
   })

   // Folds that must be KEPT (final review, D209): a removal ending at S1, the folded
   // line's line break, does not touch the fold.
   it("a Backspace at the end of a folded line's text keeps the fold", () => {
      const x = entries()
      const s1 = x.lineStart(31) - 1
      x.apply({ from: s1 - 1, to: s1, text: "" })
      expect(x.lineText(30)).toBe("  - id: ")
      expect(x.folded(30)).toBe(true)
      expect(x.projection()).not.toContain("title: Alpha")
      expect(x.foldedLines()).toEqual(ENTRY_FOLDS)
   })

   it("a removal above a fold shifts it and keeps it", () => {
      const x = entries()
      x.apply({ from: x.lineStart(3), to: x.lineStart(4), text: "" })
      expect(x.foldedLines()).toEqual(ENTRY_FOLDS.map((l) => l - 1))
      expect(x.lineText(29)).toBe("  - id: 0")
      expect(x.projection()).not.toContain("title: Alpha")
   })

   it("folds shift with lines inserted above them", () => {
      const x = entries()
      x.apply(x.boxChange(0, 0, "# x\n"))
      expect(x.foldedLines()).toEqual(ENTRY_FOLDS.map((l) => l + 1))
   })

   it("a change inside a hidden run (an undo) opens every fold hiding it, and no other", () => {
      const x = entries()
      x.fold(29)
      const p = x.lineStart(31) + 4
      x.apply({ from: p, to: p, text: "X" })
      expect(x.folded(29)).toBe(false)
      expect(x.folded(30)).toBe(false)
      expect(x.folded(36)).toBe(true)
      expect(x.folded(39)).toBe(true)
   })

   it("apply returns the inverse", () => {
      const x = entries()
      const c = x.boxChange(rowStart(x, 16) + 4, rowStart(x, 18), "z\n")
      const inv = x.apply(c)
      const once = x.text
      expect(x.apply(inv)).toEqual(c)
      expect(x.text).toBe(DOC)
      x.apply(c)
      expect(x.text).toBe(once)
   })

   it("apply refuses a change outside the text", () => {
      const x = m("abc")
      expect(() => x.apply({ from: -1, to: 0, text: "" })).toThrow(RangeError)
      expect(() => x.apply({ from: 2, to: 1, text: "" })).toThrow(RangeError)
      expect(() => x.apply({ from: 0, to: 4, text: "" })).toThrow(RangeError)
      expect(x.text).toBe("abc")
   })

   it("anchors follow their line", () => {
      const x = entries()
      const a = x.anchor(x.lineStart(36))
      x.apply(x.boxChange(0, 0, "a\nb\n"))
      expect(a.pos).toBe(x.lineStart(38))
      const at = a.pos
      x.apply({ from: at, to: at, text: "q" })
      expect(a.pos).toBe(at + 1)
      const from = a.pos - 3
      x.apply({ from, to: a.pos + 2, text: "" })
      expect(a.pos).toBe(from)
      expect(a.live).toBe(true)
      x.load(DOC)
      expect(a.live).toBe(false)
      const pos = a.pos
      x.apply({ from: 0, to: 0, text: "zz" })
      expect(a.pos).toBe(pos)
   })

   it("on the end row, typed text goes on a new line after the hidden last line", () => {
      const x = m("a:\n  b\n  c")
      x.fold(0)
      const c = x.boxChange(3, 3, "x")
      expect(c).toEqual({ from: 10, to: 10, text: "\nx" })
      x.apply(c)
      expect(x.text).toBe("a:\n  b\n  c\nx")
      expect(x.folded(0)).toBe(true)
      expect(x.projection()).toBe("a:\nx")
   })

   it("random edits, folds and undos keep the invariants", () => {
      const texts = ["", "x", "\n", "  ", "- id: 9\n", "    title: T\n"]
      // What each fold hides: its hidden lines, the last one without its line break.
      const runs = (x: FoldModel): string[] =>
         x.foldedLines().map((f) => {
            const after = x.regionEnd(f) + 1
            return x.text.slice(x.lineStart(f + 1), after < x.lineCount() ? x.lineStart(after) - 1 : x.text.length)
         })
      const bases = [DOC, DOC.slice(0, -1), DOC.replaceAll("\n", "\r\n")]
      for (const seed of [1, 2, 3, 4, 5]) {
         const rnd = mulberry32(seed)
         const pick = (n: number) => Math.floor(rnd() * n)
         for (const base of bases) {
            const x = m(base)
            x.foldEntries()
            for (let step = 0; step < 2000; step++) {
               const ctx = `seed ${seed}, base ${bases.indexOf(base)}, step ${step}`
               // A document worn down by removals is read again, so the folds keep mattering.
               if (x.text.length < base.length / 3) {
                  x.load(base)
                  x.foldEntries()
               }
               const k = rnd()
               if (k < 0.2) {
                  const l = pick(x.lineCount())
                  if (rnd() < 0.5) x.fold(l)
                  else x.unfold(l)
               } else if (k < 0.24) {
                  const op = pick(3)
                  if (op === 0) x.foldAll()
                  else if (op === 1) x.unfoldAll()
                  else x.foldEntries()
               } else if (k < 0.34) {
                  // A document change, as an undo or redo replays one: it may fall inside a hidden
                  // run, and then every fold hiding it opens.
                  const hidden = runs(x)
                  const from = pick(x.text.length + 1)
                  const to = Math.min(x.text.length, from + pick(6))
                  x.apply({ from, to, text: texts[pick(texts.length)] })
                  if (x.foldedLines().length === hidden.length) expect(runs(x), ctx).toEqual(hidden)
               } else {
                  const before = x.projection()
                  const hidden = runs(x)
                  // One change in twenty starts at the box's end, where an end row may be.
                  const from = rnd() < 0.05 ? before.length : pick(before.length + 1)
                  const r = rnd()
                  const to =
                     r < 0.4
                        ? from
                        : r < 0.9
                          ? Math.min(before.length, from + pick(12))
                          : from + pick(before.length - from + 1)
                  const text = texts[pick(texts.length)]
                  const bias = rnd() < 0.5 ? "after" : "before"
                  const folds = x.foldedLines().length
                  const c = x.boxChange(from, to, text, bias)
                  const prev = x.text
                  const inv = x.apply(c)
                  expect(x.text, ctx).toBe(prev.slice(0, c.from) + c.text + prev.slice(c.to))
                  // The box mirror: the previous projection with the box change applied (or, after
                  // the inverse, the previous projection). apply never adds a fold, so a fold count
                  // that did not fall means every fold survived, renamed or not, and each still
                  // hides what it hid.
                  let mirror = before.slice(0, from) + text + before.slice(to)
                  if (rnd() < 0.2) {
                     x.apply(inv)
                     expect(x.text, ctx).toBe(prev)
                     mirror = before
                  }
                  if (x.foldedLines().length === folds) {
                     expect(x.projection(), ctx).toBe(mirror)
                     expect(runs(x), ctx).toEqual(hidden)
                  }
               }
               const t = x.text
               const p = x.projection()
               expect(p, ctx).toBe(naiveProjection(t, x.foldedLines()))
               for (const f of x.foldedLines()) expect(x.regionEnd(f), ctx).toBeGreaterThanOrEqual(0)
               const endRow = x.rows()[x.rows().length - 1] === -1
               for (let q = 0; q <= p.length; q++) {
                  if (endRow && q === p.length) continue
                  if (x.docToBox(x.boxToDoc(q)) !== q) expect(x.docToBox(x.boxToDoc(q)), `${ctx}, box ${q}`).toBe(q)
               }
            }
         }
      }
   }, 300_000)

   it("4,000 feeds stay linear", () => {
      const doc = bigDoc(4000)
      const x = new FoldModel()
      const time = (f: () => void): number => {
         const t0 = performance.now()
         f()
         return performance.now() - t0
      }
      const times = {
         load: time(() => {
            x.load(doc)
            x.projection()
         }),
         foldEntries: time(() => {
            x.foldEntries()
            x.projection()
         }),
         foldAll: time(() => {
            x.foldAll()
            x.projection()
         }),
         unfoldAll: time(() => {
            x.unfoldAll()
            x.projection()
         }),
      }
      for (const [op, ms] of Object.entries(times)) expect(ms, `${op}: ${ms} ms`).toBeLessThan(1000)
      x.foldEntries()
      const rnd = mulberry32(4000)
      const edits = time(() => {
         for (let i = 0; i < 100; i++) {
            const rows = x.rows()
            const line = rows[Math.floor(rnd() * rows.length)]
            const p = x.docToBox(x.lineStart(line)) + Math.min(4, x.lineText(line).length)
            x.apply(x.boxChange(p, p, "x"))
            x.projection()
         }
      })
      expect(edits, `100 edits: ${edits} ms`).toBeLessThan(5000)
   }, 60_000)
})

// D215: the scope, one section of the document shown alone.
describe("the scope", () => {
   const SCOPED = [
      "version: 1", // 0
      "feeds:", // 1
      "  - id: 1", // 2: the item scoped below
      "    title: One",
      "    url: https://one.example.com/rss", // 4
      "  - id: 2", // 5
      "    title: Two",
      "    url: https://two.example.com/rss", // 7
      "categories:", // 8
      "  - id: 3", // 9
      "    path: AI",
      "", // 11
   ].join("\n")
   const lines = SCOPED.split("\n")
   const ITEM = 2

   it("a scope shows its head line and its region alone", () => {
      const x = m(SCOPED)
      x.fold(ITEM)
      x.setScope(ITEM)
      expect(x.folded(ITEM)).toBe(false)
      expect(x.projection()).toBe(lines.slice(2, 5).join("\n"))
      expect(x.rows()).toEqual([2, 3, 4])
      expect(x.rows()).not.toContain(-1)
      const s = x.scope()!
      expect(s).toEqual({ from: x.lineStart(2), to: x.lineStart(4) + lines[4].length })
      expect(x.boxToDoc(0)).toBe(s.from)
      expect(x.boxToDoc(x.projection().length)).toBe(s.to)
      expect(x.rowAt(x.projection().length)).toBe(2)
      // A section: its head line and every line of its region (the item, which its own entry
      // unfolded, folded again as its scope went).
      x.setScope(1)
      expect(x.projection()).toBe([lines[1], lines[2], ...lines.slice(5, 8)].join("\n"))
      // A line with no region is a section of one line.
      x.setScope(3)
      expect(x.projection()).toBe(lines[3])
      // A line out of range changes nothing.
      x.setScope(99)
      x.setScope(-1)
      expect(x.scope()).toEqual({ from: x.lineStart(3), to: x.lineStart(3) + lines[3].length })
   })

   it("a scope's regions end at its last line", () => {
      const x = m(SCOPED)
      x.fold(9)
      x.setScope(ITEM)
      const { to } = x.scope()!
      x.apply({ from: to, to, text: "\nfoo:" })
      expect(x.projection()).toBe(lines.slice(2, 5).join("\n") + "\nfoo:")
      const s = x.scope()!
      const [a, b] = [x.lineOf(s.from), x.lineOf(s.to)]
      expect([a, b]).toEqual([2, 5])
      for (let l = a; l <= b; l++) expect(x.regionEnd(l)).toBeLessThanOrEqual(b)
      // Clipped, foo: holds no line after it; the head ends where foo: closes it.
      expect(x.regionEnd(5)).toBe(-1)
      expect(x.regionEnd(2)).toBe(4)
      // The lines outside keep their regions: feeds: ends where foo: closes it, the item after it its own.
      expect(x.regionEnd(1)).toBe(4)
      expect(x.regionEnd(6)).toBe(8)
      x.foldAll()
      expect(x.folded(ITEM)).toBe(false)
      expect(x.foldedLines()).toEqual([10])
      x.unfoldAll()
      expect(x.foldedLines()).toEqual([10])
      x.clearScope()
      expect(x.scope()).toBeNull()
      expect(x.foldedLines()).toEqual([10])
      // Unclipped again, foo: holds the second item.
      expect(x.regionEnd(5)).toBe(8)
   })

   it("Collapse all folds the span's regions but the head's; Expand all opens the span's alone", () => {
      const x = m(SCOPED)
      x.fold(9)
      x.setScope(1)
      x.foldAll()
      expect(x.foldedLines()).toEqual([2, 5, 9])
      expect(x.projection()).toBe(["feeds:", "  - id: 1", "  - id: 2", ""].join("\n"))
      x.unfoldAll()
      expect(x.foldedLines()).toEqual([9])
      expect(x.projection()).toBe(lines.slice(1, 8).join("\n"))
   })

   it("edits inside the span move its ends", () => {
      const x = m(SCOPED)
      x.setScope(ITEM)
      const item = lines.slice(2, 5).join("\n")
      let s = x.scope()!
      x.apply({ from: s.to, to: s.to, text: "\n  - x" })
      expect(x.projection()).toBe(item + "\n  - x")
      expect(x.scope()).toEqual({ from: s.from, to: s.to + 6 })
      s = x.scope()!
      x.apply({ from: s.from, to: s.from, text: "# c\n" })
      expect(x.scope()).toEqual({ from: s.from, to: s.to + 4 })
      expect(x.projection()).toBe("# c\n" + item + "\n  - x")
      s = x.scope()!
      const before = x.text
      const inv = x.apply({ from: s.from, to: s.to, text: "" })
      expect(x.scope()).toEqual({ from: s.from, to: s.from })
      expect(x.projection()).toBe("")
      expect(x.rows()).toEqual([2])
      expect(x.boxToDoc(0)).toBe(s.from)
      expect(x.text).toBe(before.slice(0, s.from) + before.slice(s.to))
      // An insertion into the empty span lands inside it: the inverse gives the span back.
      x.apply(inv)
      expect(x.text).toBe(before)
      expect(x.scope()).toEqual(s)
   })

   it("a change outside the span drops the scope", () => {
      const x = m(SCOPED)
      x.setScope(ITEM)
      x.apply({ from: 0, to: 0, text: "x" })
      expect(x.scope()).toBeNull()
      expect(x.projection()).toBe(x.text)
      // One that crosses an end drops it too.
      x.setScope(ITEM)
      const { to } = x.scope()!
      x.apply({ from: to, to: to + 1, text: "" })
      expect(x.scope()).toBeNull()
   })

   it("load drops the scope", () => {
      const x = m(SCOPED)
      x.setScope(ITEM)
      x.load(SCOPED)
      expect(x.scope()).toBeNull()
      expect(x.projection()).toBe(SCOPED)
   })

   it("docToBox clamps an offset outside the span", () => {
      const x = m(SCOPED)
      x.setScope(ITEM)
      const len = x.projection().length
      expect(x.docToBox(0)).toBe(0)
      expect(x.docToBox(x.lineStart(ITEM) - 1)).toBe(0)
      expect(x.docToBox(x.lineStart(6))).toBe(len)
      expect(x.docToBox(x.text.length)).toBe(len)
      expect(x.docToBox(x.lineStart(3) + 4)).toBe(lines[2].length + 1 + 4)
   })

   // The box ends where the span does: a span whose last line a fold hides ends with an end row, as a
   // document whose last line is hidden does, mapped to the span's end.
   it("a fold hiding the span's last line leaves an end row that maps to the span's end", () => {
      const x = m(SCOPED)
      x.setScope(1)
      x.fold(5)
      const s = x.scope()!
      expect(x.projection()).toBe(lines.slice(1, 6).join("\n") + "\n")
      expect(x.rows()).toEqual([1, 2, 3, 4, 5, -1])
      const end = x.projection().length
      expect(x.boxToDoc(end)).toBe(s.to)
      expect(x.boxToDoc(end, "before")).toBe(x.lineStart(6))
      expect(x.runBefore(end)).toBe(5)
      // Typed on the end row, text goes on a new line after the hidden one, inside the span.
      const c = x.boxChange(end, end, "x")
      expect(c).toEqual({ from: s.to, to: s.to, text: "\nx" })
      x.apply(c)
      expect(x.folded(5)).toBe(true)
      expect(x.projection()).toBe(lines.slice(1, 6).join("\n") + "\nx")
      expect(x.scope()).toEqual({ from: s.from, to: s.to + 2 })
      // A selection of the whole box takes the whole span.
      const all = x.projection().length
      const before = x.text
      const span = x.scope()!
      x.apply(x.boxChange(0, all, ""))
      expect(x.text).toBe(before.slice(0, span.from) + before.slice(span.to))
   })

   it("a fold whose region changes when the scope goes opens", () => {
      const x = m(SCOPED)
      x.setScope(ITEM)
      // The head dedented: clipped, its region still ends at the span's last line.
      x.apply({ from: x.lineStart(ITEM), to: x.lineStart(ITEM) + 2, text: "" })
      expect(x.regionEnd(ITEM)).toBe(4)
      expect(x.fold(ITEM)).toBe(true)
      x.fold(9)
      x.clearScope()
      expect(x.regionEnd(ITEM)).toBe(7)
      expect(x.folded(ITEM)).toBe(false)
      expect(x.folded(9)).toBe(true)
   })

   // A change outside the span drops the scope first: the folds meet it as with no scope (D209's
   // touched rule, the run's end E past its closing line break).
   it("a change that drops the scope meets the folds as with no scope", () => {
      const text = "a:\n  b:\n    c: 1\nfoo: x\n"
      const folds = (scoped: boolean): number[] => {
         const x = m(text)
         if (scoped) x.setScope(0)
         x.fold(1)
         // An undo of "\nfoo: x" typed at the root after the span's last line: a removal from its end.
         const to = x.lineStart(2) + "    c: 1".length
         x.apply({ from: to, to: to + "\nfoo: x".length, text: "" })
         expect(x.scope()).toBeNull()
         return x.foldedLines()
      }
      expect(folds(false)).toEqual([])
      expect(folds(true)).toEqual([])
   })

   // D209's touched rule holds for an outside fold too: one that holds the span opens on an edit
   // inside it, so the edited lines show once the scope goes; one that does not stays folded.
   it("an edit inside the span opens an outside fold that holds it, and no other", () => {
      const x = m(SCOPED)
      x.fold(1)
      x.fold(9)
      x.setScope(ITEM)
      expect(x.projection()).toBe(lines.slice(2, 5).join("\n"))
      expect(x.foldedLines()).toEqual([1, 9])
      const p = x.lineStart(3) + 4
      x.apply({ from: p, to: p, text: "x" })
      expect(x.scope()).not.toBeNull()
      expect(x.foldedLines()).toEqual([9])
      x.clearScope()
      expect(x.projection()).toContain("    xtitle: One\n")
   })

   // Leaving a section folds again the head line its own entry unfolded, so the view returns as it
   // was (D215).
   it("the scope's going folds again the head its setScope unfolded", () => {
      const x = m(SCOPED)
      x.fold(ITEM)
      x.setScope(ITEM)
      expect(x.folded(ITEM)).toBe(false)
      x.clearScope()
      expect(x.foldedLines()).toEqual([ITEM])
      // Another section set directly ends this one: the parent entered from the item folds it.
      x.setScope(ITEM)
      x.setScope(1)
      expect(x.scope()).toEqual({ from: x.lineStart(1), to: x.lineStart(7) + lines[7].length })
      expect(x.foldedLines()).toEqual([ITEM])
      // The parent was open before its entry: it stays open.
      x.clearScope()
      expect(x.foldedLines()).toEqual([ITEM])
      // The same line again keeps the record: the head still folds when the scope goes.
      x.setScope(ITEM)
      x.setScope(ITEM)
      x.clearScope()
      expect(x.foldedLines()).toEqual([ITEM])
   })

   it("a head the operator had open stays open, and one that no longer starts a region stays unfolded", () => {
      const x = m(SCOPED)
      x.setScope(ITEM)
      x.clearScope()
      expect(x.foldedLines()).toEqual([])
      // Its region emptied inside the scope: nothing to fold.
      x.fold(ITEM)
      x.setScope(ITEM)
      x.apply({ from: x.lineStart(3) - 1, to: x.scope()!.to, text: "" })
      expect(x.regionEnd(ITEM)).toBe(-1)
      x.clearScope()
      expect(x.foldedLines()).toEqual([])
   })

   // Leaving refolds the head only when nothing inside the span changed since setScope, so an edit made
   // in the entry itself shows once the scope goes, as one made a level deeper does (D215).
   it("a change inside the span keeps the head open when the scope goes; none refolds it", () => {
      const x = m(SCOPED)
      x.fold(ITEM)
      x.setScope(ITEM)
      const p = x.lineStart(3) + 4
      x.apply({ from: p, to: p, text: "x" })
      expect(x.scope()).not.toBeNull()
      x.clearScope()
      expect(x.foldedLines()).toEqual([])
      expect(x.projection()).toContain("    xtitle: One\n")
      // Its undo, inside the span too, marks it as well: the text as it was, the head still open.
      x.fold(ITEM)
      x.setScope(ITEM)
      const was = x.text
      const inv = x.apply({ from: p, to: p, text: "y" })
      x.apply(inv)
      expect(x.text).toBe(was)
      x.clearScope()
      expect(x.foldedLines()).toEqual([])
      // Entered again with no change, the head folds again as it went.
      x.fold(ITEM)
      x.setScope(ITEM)
      x.clearScope()
      expect(x.foldedLines()).toEqual([ITEM])
      // A setScope of another line ends it the same way: changed, the head stays open.
      x.setScope(ITEM)
      x.apply({ from: p, to: p, text: "z" })
      x.setScope(1)
      expect(x.folded(ITEM)).toBe(false)
   })

   it("a scope dropped by a change refolds nothing: the change shows", () => {
      const x = m(SCOPED)
      x.fold(ITEM)
      x.setScope(ITEM)
      x.apply({ from: 0, to: 0, text: "x" })
      expect(x.scope()).toBeNull()
      expect(x.foldedLines()).toEqual([])
      // Nor does a load, nor a later clearScope with no scope.
      x.fold(ITEM)
      x.setScope(ITEM)
      x.load(SCOPED)
      x.clearScope()
      expect(x.foldedLines()).toEqual([])
   })

   // A fold outside the span hides nothing while the scope lasts and stays folded for when it goes: a
   // line shown under the scope opens only the span's folds over it (D215).
   it("unfoldHiding opens the span's folds alone", () => {
      const x = m(SCOPED)
      x.fold(1)
      x.setScope(ITEM)
      x.fold(ITEM)
      x.unfoldHiding(3)
      expect(x.foldedLines()).toEqual([1])
      x.clearScope()
      expect(x.foldedLines()).toEqual([1])
      // With no scope, every fold over the line opens, as before.
      x.fold(ITEM)
      x.unfoldHiding(3)
      expect(x.foldedLines()).toEqual([])
   })

   it("innermostUnfolded looks no higher than the span's head", () => {
      const x = m(SCOPED)
      x.setScope(ITEM)
      expect(x.innermostUnfolded(3)).toBe(2)
      x.fold(2)
      expect(x.innermostUnfolded(2)).toBe(-1)
   })

   it("random edits and folds under a scope: the box is the span's projection, and maps inside it", () => {
      const texts = ["", "x", "\n", "  ", "- id: 9\n", "    title: T\n", "k:"]
      for (const seed of [11, 12, 13]) {
         const rnd = mulberry32(seed)
         const pick = (n: number) => Math.floor(rnd() * n)
         for (const base of [DOC, DOC.slice(0, -1)]) {
            const x = m(base)
            x.foldEntries()
            for (let step = 0; step < 1500; step++) {
               const ctx = `seed ${seed}, step ${step}`
               if (x.text.length < base.length / 3) {
                  x.load(base)
                  x.foldEntries()
               }
               if (x.scope() === null || rnd() < 0.03) x.setScope(pick(x.lineCount()))
               const k = rnd()
               if (k < 0.2) {
                  const l = pick(x.lineCount())
                  if (rnd() < 0.5) x.fold(l)
                  else x.unfold(l)
               } else if (k < 0.25) {
                  if (rnd() < 0.5) x.foldAll()
                  else x.unfoldAll()
               } else if (k < 0.3) {
                  // A document change anywhere, as an undo replays one: outside the span it drops the scope.
                  const from = pick(x.text.length + 1)
                  x.apply({ from, to: Math.min(x.text.length, from + pick(6)), text: texts[pick(texts.length)] })
               } else {
                  const before = x.projection()
                  const from = rnd() < 0.1 ? before.length : pick(before.length + 1)
                  const to = rnd() < 0.4 ? from : Math.min(before.length, from + pick(12))
                  const text = texts[pick(texts.length)]
                  const folds = x.foldedLines().length
                  x.apply(x.boxChange(from, to, text, rnd() < 0.5 ? "after" : "before"))
                  expect(x.scope(), ctx).not.toBeNull()
                  if (x.foldedLines().length === folds)
                     expect(x.projection(), ctx).toBe(before.slice(0, from) + text + before.slice(to))
               }
               const s = x.scope()
               if (s === null) {
                  expect(x.projection(), ctx).toBe(naiveProjection(x.text, x.foldedLines()))
                  continue
               }
               const [a, b] = [x.lineOf(s.from), x.lineOf(s.to)]
               expect(s.from, ctx).toBe(x.lineStart(a))
               expect(s.to, ctx).toBe(x.lineStart(b) + x.lineText(b).length)
               const span = x.text.slice(s.from, s.to)
               const inSpan = x.foldedLines().filter((l) => a <= l && l <= b)
               expect(x.projection(), ctx).toBe(
                  naiveProjection(
                     span,
                     inSpan.map((l) => l - a),
                  ),
               )
               const regions = new Map<number, number>()
               for (let l = a; l <= b; l++) if (x.regionEnd(l) >= 0) regions.set(l - a, x.regionEnd(l) - a)
               expect(regions, ctx).toEqual(naiveRegions(span))
               for (const f of x.foldedLines()) expect(x.regionEnd(f), ctx).toBeGreaterThanOrEqual(0)
               const p = x.projection()
               const endRow = x.rows()[x.rows().length - 1] === -1
               for (let q = 0; q <= p.length; q++) {
                  const d = x.boxToDoc(q)
                  if (d < s.from || d > s.to) expect.unreachable(`${ctx}: box ${q} maps to ${d}, outside the span`)
                  if (endRow && q === p.length) continue
                  if (x.docToBox(d) !== q) expect(x.docToBox(d), `${ctx}, box ${q}`).toBe(q)
               }
            }
         }
      }
   }, 300_000)
})

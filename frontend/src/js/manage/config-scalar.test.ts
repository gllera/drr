// @vitest-environment node
// manage/config-scalar.test.ts — an opened value's scalar codec (D214), pinned to yaml.v3 both
// ways. readScalar reads every form backend/testdata/config-scalar-vectors.json holds (yaml.v3's own
// writing of a corpus of values, in each style it keeps, and docToYAML's), at the form's line and column
// and anywhere on the scalar's lines. writeScalar's text, at indents 2 and 4, prose on and off, reads back
// here as its value, and is written to backend/testdata/config-scalar-written.json, which
// TestConfigScalarWritten reads back with yaml.v3: this test fails when the writer's output and the file
// differ (UPDATE_SCALAR_WRITTEN=1 rewrites the file). The file also holds placeScalar's write-back of each
// value in documents whose lines around the value a written block could take in (CONTEXTS), so yaml.v3
// judges those too. A round trip over 2,000 random strings of YAML's awkward characters, the writer's
// style choices, and placeScalar's write-back (the comment beside the value kept, no line after it taken
// in, no other byte touched).
import { readFileSync, writeFileSync } from "node:fs"
import { dirname, join } from "node:path"
import { fileURLToPath } from "node:url"
import { describe, expect, it } from "vitest"

import { FOLD_WIDTH, placeScalar, readScalar, writeScalar, type Style } from "./config-scalar"

interface Form {
   style: Style
   yaml: string
   line: number // 1-based
   column: number // 0-based, in code points
}
interface Vector {
   value: string
   forms: Form[]
}
interface Written {
   value: string
   indent: number
   prose: boolean
   yaml: string
   context?: string
}

// The surroundings of k's value that a block written over it could take in, or that end such a block, each
// the value's form before and the lines after it, at the key's indentation p (the block's lines start two
// columns right of it): a comment or blanks as deep as the block's lines, a blank line (which keep chomping
// takes in), a shallower comment and blanks no deeper than the block's lines (which end it), a
// header comment glued to its block, a line comment, and lines whose leading whitespace holds a tab.
const CONTEXTS: [string, (p: string) => [string, string]][] = [
   ["deep-comment", (p) => ["'x'", `${p}  # note\n`]],
   ["deep-blank", (p) => ["x", `${p}   \n`]],
   ["indent-blank", (p) => ["x", `${p}  \n`]],
   ["blank-line", () => ["x", "\n"]],
   ["shallow-comment", (p) => ["x", `${p} # note\n`]],
   ["glued-header", (p) => [`|#c\n${p}  x`, ""]],
   ["line-comment", () => ["x # c", ""]],
   // A line whose leading whitespace holds a tab, valid only after a plain value: no block is written over
   // it, and a one-line write it breaks (anything but plain) the box declines.
   ["tab-blank", (p) => ["x", `${p}  \t\n`]],
   ["tab-comment", (p) => ["x", `${p}  \t# c\n`]],
   ["tab-shallow", (p) => ["x", `${p} \t# c\n`]],
]

const here = dirname(fileURLToPath(import.meta.url))
const testdata = join(here, "../../../../backend/testdata")
const WRITTEN = join(testdata, "config-scalar-written.json")
const vectors = JSON.parse(readFileSync(join(testdata, "config-scalar-vectors.json"), "utf8")) as Vector[]

// The offset of the 1-based line's code-point column.
function offsetOf(text: string, line: number, column: number): number {
   let at = 0
   for (let l = 1; l < line; l++) at = text.indexOf("\n", at) + 1
   for (let c = 0; c < column; c++) at += (text.codePointAt(at) ?? 0) > 0xffff ? 2 : 1
   return at
}
const lineStarts = (text: string): number[] => {
   const out = [0]
   for (let i = text.indexOf("\n"); i >= 0; i = text.indexOf("\n", i + 1)) out.push(i + 1)
   return out
}
const indentOf = (text: string, ls: number): number => /^ */.exec(text.slice(ls))![0].length

// A document holding the written text as the value of k, whose block lines start at `indent`: k at
// indent - 2 (the writer's contract), and a sibling z after it, which the value must not take in.
function docOf(text: string, indent: number): { doc: string; at: number } {
   const pad = " ".repeat(indent - 2)
   const head = (indent > 2 ? "a:\n" : "") + pad + "k: "
   return { doc: `${head}${text}\n${pad}z: end\n`, at: head.length }
}

// Writes value at indent and reads it back from a document: its value, span and sibling.
function roundTrip(value: string, indent: number, prose: boolean): string {
   const out = writeScalar(value, { indent, prose })
   const { doc, at } = docOf(out, indent)
   const what = JSON.stringify({ value, indent, prose, out })
   const sc = readScalar(doc, at)
   expect(sc, what).not.toBeNull()
   expect(sc!.value, what).toBe(value)
   expect([sc!.from, sc!.to], what).toEqual([at, at + out.length])
   expect(readScalar(doc, doc.lastIndexOf("z: end"))?.value, what).toBe("end")
   return doc
}

// A seeded generator (mulberry32), so the random corpus is the same on every run.
function rng(seed: number): () => number {
   let a = seed
   return () => {
      a = (a + 0x6d2b79f5) | 0
      let t = Math.imul(a ^ (a >>> 15), 1 | a)
      t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t
      return ((t ^ (t >>> 14)) >>> 0) / 4294967296
   }
}

describe("readScalar", () => {
   it("reads every vector", () => {
      expect(vectors.length).toBeGreaterThanOrEqual(70)
      let forms = 0
      for (const v of vectors) {
         for (const f of v.forms) {
            const what = JSON.stringify(f)
            const pos = offsetOf(f.yaml, f.line, f.column)
            const sc = readScalar(f.yaml, pos)
            expect(sc, what).not.toBeNull()
            expect(sc!.value, what).toBe(v.value)
            expect(sc!.style, what).toBe(f.style)
            // [from, to) covers the scalar: from its first character; past it only blank lines, and the
            // document cut at `to` reads the same value.
            expect(sc!.from, what).toBe(pos)
            expect(f.yaml.slice(sc!.to).trim(), what).toBe("")
            expect(readScalar(f.yaml.slice(0, sc!.to) + "\n", pos)?.value, what).toBe(v.value)
            // Any position on its first line reads it, and so does the start of each later line of it
            // that is blank or indented deeper than the first (a quoted scalar's line indented no deeper,
            // which yaml.v3 also accepts, is read only from its first line).
            const starts = lineStarts(f.yaml)
            const first = starts[f.line - 1]
            expect(readScalar(f.yaml, first)?.from, what).toBe(pos)
            for (const ls of starts) {
               if (ls <= first || ls > sc!.to) continue
               const blank = f.yaml.slice(ls, f.yaml.indexOf("\n", ls)).trim() === ""
               if (blank || indentOf(f.yaml, ls) > indentOf(f.yaml, first))
                  expect(readScalar(f.yaml, ls)?.from, `${what} line at ${ls}`).toBe(pos)
            }
            forms++
         }
      }
      expect(forms).toBeGreaterThanOrEqual(300)
   })

   it("reads a plain value whose next lines' leading whitespace holds a tab, which it takes in as blanks", () => {
      expect(readScalar("k: x\n  \t\nz: end\n", 0)?.value).toBe("x")
      expect(readScalar("k: x\n \t# c\nz: end\n", 0)?.value).toBe("x")
      // A tab past the next line of content is that line's matter.
      expect(readScalar("k: 'a'\nz: 1\n\t\n", 0)?.value).toBe("a")
   })

   it("reads the value on the line, wherever the position is on it", () => {
      const doc = ["feeds:", "  - id: 12", "    title: 'Foo ''x'''  # a note", "    pipe:", "    - '#strip'", ""].join(
         "\n",
      )
      for (let p = doc.indexOf("    title"); p <= doc.indexOf("    pipe:") - 1; p++)
         expect(readScalar(doc, p)).toEqual({
            from: doc.indexOf("'Foo"),
            to: doc.indexOf("  # a"),
            value: "Foo 'x'",
            style: "single",
         })
      expect(readScalar(doc, doc.indexOf("12"))?.value).toBe("12")
      expect(readScalar(doc, doc.indexOf("'#strip'"))?.value).toBe("#strip")
   })

   it("is null for a key, a comment, a collection and what it cannot read", () => {
      const nulls = [
         "feeds:\n  - id: 1\n",
         "k: # a note\n",
         "# a note\n",
         "k: [a, b]\n",
         "k: {a: 1}\n",
         "k: &a x\n",
         "k: *a\n",
         "k: !!str x\n",
         "k: 'open\n",
         'k: "bad \\q"\n',
         "k: |0\n  x\n",
         "k: | x\n  y\n",
         "k: 'a' junk\n",
         "k: 'a'# no blank\n",
         "k: a: b\n",
         "k: 'a'\n  \t\nz: 1\n", // a tab leads a line after a quoted value: yaml.v3 cannot start a token
         'k: "a"\n \t# c\nz: 1\n',
         "k: 'a'\n\n\tz: 1\n",
         "k:\n\t- x\n",
         "- \n",
         "",
      ]
      for (const doc of nulls) expect(readScalar(doc, 0), JSON.stringify(doc)).toBeNull()
   })

   it("reads a value's later lines as that value, the outermost block's when blocks nest", () => {
      const doc = [
         "transforms:", // 0
         "  deals: |", // 1
         "    use: rewrite",
         "    prompt: >-", // 3
         "      Read the post",
         "",
         "      and list the offers.",
         "    fields:",
         "      product: text",
         "watch:", // 9
         "  big: plain words",
         "    that go on # and a note",
         "  # a note",
         "",
      ].join("\n")
      const lines = lineStarts(doc)
      const deals = readScalar(doc, lines[1])!
      expect(deals.style).toBe("literal")
      expect(deals.value).toBe(
         "use: rewrite\nprompt: >-\n  Read the post\n\n  and list the offers.\nfields:\n  product: text\n",
      )
      for (let l = 1; l <= 8; l++) expect(readScalar(doc, lines[l]), `line ${l}`).toEqual(deals)
      expect(readScalar(doc, lines[0])).toBeNull()
      expect(readScalar(doc, lines[9])).toBeNull()
      const big = {
         from: doc.indexOf("plain words"),
         to: doc.indexOf(" # and"),
         value: "plain words that go on",
         style: "plain",
      }
      expect(readScalar(doc, lines[10])).toEqual(big)
      expect(readScalar(doc, lines[11])).toEqual(big)
      expect(readScalar(doc, lines[12])).toBeNull()
      // In the spec itself, the prompt.
      const spec = deals.value
      expect(readScalar(spec, spec.indexOf("Read"))?.value).toBe("Read the post\nand list the offers.")
   })
})

describe("writeScalar", () => {
   it("writes what reads back", () => {
      const written: Written[] = []
      for (const v of vectors)
         for (const indent of [2, 4])
            for (const prose of [false, true])
               written.push({ value: v.value, indent, prose, yaml: roundTrip(v.value, indent, prose) })
      // Each value written back by placeScalar over each context, at indent 2 or 4, prose on or off, in turn.
      const placed: { w: Written; at: number; after: string }[] = []
      const declined: string[] = []
      for (const [c, [context, around]] of CONTEXTS.entries()) {
         for (const [i, v] of vectors.entries()) {
            const indent = (i + c) % 2 === 0 ? 2 : 4
            const prose = Math.floor(i / 2) % 2 === 1
            const pad = " ".repeat(indent - 2)
            const [form, after] = around(pad)
            const head = (indent > 2 ? "a:\n" : "") + pad + "k: "
            const doc = `${head}${form}\n${after}${pad}z: end\n`
            const sc = readScalar(doc, head.length)
            expect(sc, doc).not.toBeNull()
            const e = placeScalar(doc, sc!, v.value, prose)
            if (e === null) continue
            const yaml = doc.slice(0, e.from) + e.text + doc.slice(e.to)
            // What the box declines (the value does not read back), it never writes: not in the file.
            if (readScalar(yaml, head.length)?.value !== v.value) {
               declined.push(`${context} ${JSON.stringify(yaml)}`)
               continue
            }
            const w = { value: v.value, indent, prose, yaml, context }
            written.push(w)
            placed.push({ w, at: head.length, after: `${after}${pad}z: end\n` })
         }
      }
      expect(placed.length).toBeGreaterThan(500)
      // Only a tab context declines a value, and there some value is written too.
      expect(declined.filter((d) => !d.startsWith("tab-"))).toEqual([])
      for (const tab of ["tab-blank", "tab-comment", "tab-shallow"]) {
         expect(
            declined.some((d) => d.startsWith(tab + " ")),
            `${tab}: a value declined`,
         ).toBe(true)
         expect(
            placed.some(({ w }) => w.context === tab),
            `${tab}: a value written`,
         ).toBe(true)
      }
      const want = JSON.stringify(written, null, 2) + "\n"
      if (process.env.UPDATE_SCALAR_WRITTEN === "1") writeFileSync(WRITTEN, want)
      // The value reads back, and the lines after it are still there, not taken in.
      for (const { w, at, after } of placed) {
         expect(readScalar(w.yaml, at)?.value, JSON.stringify(w)).toBe(w.value)
         expect(w.yaml.endsWith(after), JSON.stringify(w)).toBe(true)
      }
      // yaml.v3 reads the file back (backend TestConfigScalarWritten); it must be this writer's.
      expect(readFileSync(WRITTEN, "utf8"), "stale: run UPDATE_SCALAR_WRITTEN=1 npx vitest run config-scalar").toBe(
         want,
      )
   })

   it("style choice", () => {
      const w = (v: string, prose = false, indent = 4) => writeScalar(v, { indent, prose })
      expect(w("Foo 🔥")).toBe("Foo 🔥")
      expect(w("12 Foo")).toBe("12 Foo")
      expect(w("/feeds/rss")).toBe("/feeds/rss")
      for (const v of [
         "#strip x",
         "yes",
         "No",
         "12",
         "1e3",
         "0x10",
         "null",
         "2001-01-01",
         "2001-01-01 10:00",
         "",
         " x",
         "x ",
         "a: b",
         "a #b",
         "a:",
         "- x",
         "🔥",
      ])
         expect(w(v), v).toBe(`'${v}'`)
      expect(w("it's #1")).toBe("'it''s #1'")
      expect(w("a\nb\n")).toBe("|\n    a\n    b")
      expect(w("a\nb")).toBe("|-\n    a\n    b")
      expect(w("a\nb\n\n")).toBe("|+\n    a\n    b\n")
      expect(w("\n")).toBe("|+\n")
      expect(w("  lead\nx")).toBe("|2-\n      lead\n    x")
      expect(w("\n  lead\n")).toBe("|2\n\n      lead")
      expect(w("\x01")).toBe('"\\u0001"')
      expect(w('tab\there "q" \\ \u2028 \ufeff')).toBe('"tab\\there \\"q\\" \\\\ \\u2028 \\uFEFF"')
      expect(w("a\tb\nc")).toBe('"a\\tb\\nc"')
      // Prose: folded >- within the fold width when it runs past it, else as any text.
      const words = Array.from(
         { length: 30 },
         (_, i) => ["the", "reader", "sorts", "articles", "into", "branches"][i % 6],
      )
      const prose = words.join(" ")
      expect(prose.split(" ").length).toBe(30)
      for (const indent of [2, 4, 6]) {
         const out = w(prose, true, indent)
         expect(out.startsWith(">-\n")).toBe(true)
         const lines = out.split("\n").slice(1)
         expect(lines.length).toBeGreaterThan(1)
         for (const l of lines) {
            expect([...l].length).toBeLessThanOrEqual(FOLD_WIDTH)
            expect(l.startsWith(" ".repeat(indent)) && l[indent] !== " ").toBe(true)
         }
         expect(lines.map((l) => l.slice(indent)).join(" ")).toBe(prose)
      }
      expect(w(prose)).toBe(prose) // not prose: one line
      expect(w("short prose", true)).toBe("short prose")
      expect(w("yes " + prose, true).startsWith(">-\n")).toBe(true) // a block is never a bool
      expect(w(prose + "\nmore", true).startsWith("|-\n")).toBe(true) // line breaks: literal first
   })

   it("round-trips 2,000 random strings", () => {
      const alphabet = [..."a #:'\"\\|>-\n\t🔥", "\u00a0", "\u2028"]
      const next = rng(0x5eed)
      for (let n = 0; n < 2000; n++) {
         let v = ""
         const len = Math.floor(next() * 14)
         for (let i = 0; i < len; i++) v += alphabet[Math.floor(next() * alphabet.length)]
         roundTrip(v, next() < 0.5 ? 2 : 4, next() < 0.5)
      }
   })
})

describe("placeScalar", () => {
   const place = (doc: string, at: string, value: string, prose = false): string => {
      const sc = readScalar(doc, doc.indexOf(at))!
      const e = placeScalar(doc, sc, value, prose)
      return e === null ? doc : doc.slice(0, e.from) + e.text + doc.slice(e.to)
   }

   it("writes nothing for the value already there", () => {
      const doc = "k: 'x'\n"
      expect(placeScalar(doc, readScalar(doc, 0)!, "x", false)).toBeNull()
   })

   it("keeps the comment beside the value", () => {
      const doc = "k: x  # why\nz: 1\n"
      expect(place(doc, "k:", "a\nb")).toBe("k: |-  # why\n  a\n  b\nz: 1\n")
      expect(place(doc, "k:", "fine")).toBe("k: fine  # why\nz: 1\n")
      const blk = "- | # why\n  a\n- z\n"
      expect(place(blk, "- |", "b")).toBe("- b # why\n- z\n")
      expect(place(blk, "- |", "b\nc\n")).toBe("- | # why\n  b\n  c\n- z\n")
   })

   it("ends a block at the document's end with a line break", () => {
      expect(place("k: x", "k:", "a\n")).toBe("k: |\n  a\n")
      expect(place("k: |-\n  a", "k:", "b")).toBe("k: b")
   })

   it("keeps a header comment glued to its block a comment", () => {
      const doc = "k: |#c\n  x\nz: 1\n"
      expect(place(doc, "k:", "b")).toBe("k: b #c\nz: 1\n")
      expect(place(doc, "k:", "#b")).toBe("k: '#b' #c\nz: 1\n")
      expect(place(doc, "k:", "b\nc")).toBe("k: |- #c\n  b\n  c\nz: 1\n")
   })

   it("never writes a block that would take in the lines after it", () => {
      // A comment as deep as the block's lines, or blanks deeper: quoted, the lines kept.
      expect(place("k: 'x'\n  # note\nz: end\n", "k:", "a\nb")).toBe('k: "a\\nb"\n  # note\nz: end\n')
      const item = "feeds:\n  - title: Foo\n      # old\n    url: u\n"
      expect(place(item, "Foo", "two\nlines")).toBe('feeds:\n  - title: "two\\nlines"\n      # old\n    url: u\n')
      expect(place("k: x\n   \nz: end\n", "k:", "a\n")).toBe('k: "a\\n"\n   \nz: end\n')
      expect(place("k: x\n  # a\n\n   # b\nz: end\n", "k:", "a\n")).toBe('k: "a\\n"\n  # a\n\n   # b\nz: end\n')
      // Prose with no line break goes on one line instead of folded.
      const long = Array.from({ length: 30 }, () => "word").join(" ")
      expect(place("k: x\n  # note\nz: end\n", "k:", long, true)).toBe(`k: ${long}\n  # note\nz: end\n`)
      // A shallower comment, and blanks no deeper than the block's lines, end the block: it is written.
      expect(place("a:\n  k: x\n   # note\n  z: end\n", "k:", "a\nb")).toBe(
         "a:\n  k: |-\n    a\n    b\n   # note\n  z: end\n",
      )
      expect(place("k: x\n  \nz: end\n", "k:", "a\n")).toBe("k: |\n  a\n  \nz: end\n")
      expect(place("k: x\n # a\n  # b\nz: end\n", "k:", "a\n")).toBe("k: |\n  a\n # a\n  # b\nz: end\n")
   })

   it("never writes a block over a line whose leading whitespace holds a tab", () => {
      // A block took the line in as text: yaml.v3 read "a\nb\n\t", with no error.
      const blank = "k: x\n  \t\nz: end\n"
      const two = place(blank, "k:", "a\nb")
      expect(two).toBe('k: "a\\nb"\n  \t\nz: end\n')
      // Quoted, the line breaks the document (no token starts with a tab): the reader refuses it, so the
      // box declines the write.
      expect(readScalar(two, 0)).toBeNull()
      // Long prose on one line, plain, takes the line in as blanks, as the plain value before did.
      const long = Array.from({ length: 30 }, () => "word").join(" ")
      expect(place(blank, "k:", long, true)).toBe(`k: ${long}\n  \t\nz: end\n`)
      expect(readScalar(place(blank, "k:", long, true), 0)?.value).toBe(long)
      // A comment whose indentation holds a tab: the same.
      expect(place("k: x\n  \t# c\nz: end\n", "k:", "a\nb")).toBe('k: "a\\nb"\n  \t# c\nz: end\n')
      const nested = place("a:\n  k: x\n   \t# c\n  z: end\n", "k:", "a\nb")
      expect(nested).toBe('a:\n  k: "a\\nb"\n   \t# c\n  z: end\n')
      expect(readScalar(nested, nested.indexOf("k:"))).toBeNull()
      const quoted = place("k: x\n  \t# c\nz: end\n", "k:", "#needs quote")
      expect(quoted).toBe("k: '#needs quote'\n  \t# c\nz: end\n")
      expect(readScalar(quoted, 0)).toBeNull()
      expect(place("k: x\n  \t# c\nz: end\n", "k:", "fine")).toBe("k: fine\n  \t# c\nz: end\n")
   })

   it("quotes a keep-chomped value that blank lines after it would join", () => {
      expect(place("k: x\n\nz: 1\n", "k:", "a\n\n")).toBe('k: "a\\n\\n"\n\nz: 1\n')
      expect(place("k: x\nz: 1\n", "k:", "a\n\n")).toBe("k: |+\n  a\n\nz: 1\n")
      expect(place("k: x\n", "k:", "a\n\n")).toBe("k: |+\n  a\n\n")
   })

   it("folds prose at the value's indentation", () => {
      const long = Array.from({ length: 30 }, () => "word").join(" ")
      const doc = "categories:\n  - path: p\n    description: short\n"
      const out = place(doc, "short", long, true)
      expect(out.startsWith("categories:\n  - path: p\n    description: >-\n      word word")).toBe(true)
      expect(readScalar(out, out.indexOf(">-"))?.value).toBe(long)
   })

   it("changes no byte outside the scalar and its line's comment", () => {
      // What follows the value: a comment at column 0; a deep comment, which a block written at the value's
      // indentation would take in; a deep line of blanks, the same.
      const tails = [
         "# after\ntail: 1\n",
         `${" ".repeat(10)}# deep\n# after\ntail: 1\n`,
         `${" ".repeat(12)}\ntail: 1\n`,
         "  \t\ntail: 1\n",
         " \t# tab\ntail: 1\n",
      ]
      let n = 0
      for (const [i, v] of vectors.entries()) {
         for (const [t, f] of v.forms.flatMap((f) => tails.map((t) => [t, f] as const))) {
            const doc = `${f.yaml}${t}`
            const pos = offsetOf(doc, f.line, f.column)
            const sc = readScalar(doc, pos)
            // After a quoted value, or under a block shallower than its lines, a tab line breaks the document.
            if (sc === null) {
               expect(t, doc).toContain("\t")
               continue
            }
            for (const k of [1, 17, 41]) {
               const value = vectors[(i + k) % vectors.length].value
               const e = placeScalar(doc, sc, value, k === 41)
               if (e === null) continue
               const what = JSON.stringify({ doc, value })
               expect(e.from, what).toBe(sc.from)
               const lineEnd = doc.indexOf("\n", sc.to)
               expect([sc.to, lineEnd], what).toContain(e.to)
               const out = doc.slice(0, e.from) + e.text + doc.slice(e.to)
               // A value that does not read back the box declines; that happens only before a tab line.
               const back = readScalar(out, pos)?.value
               if (back === undefined && t.includes("\t")) continue
               expect(back, what).toBe(value)
               expect(out.endsWith(doc.slice(lineEnd)), what).toBe(true)
               // The comment after the value on its last line, when the span took it in, is in the text.
               if (e.to === lineEnd) expect(e.text, what).toContain(doc.slice(sc.to, lineEnd))
               n++
            }
         }
      }
      expect(n).toBeGreaterThan(3000)
   })
})

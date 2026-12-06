import { describe, expect, it } from "vitest"
import { lineAt, pathAt, scan, tokenAt, type Syntax } from "./config-syntax"
import type { SchemaNode } from "./config-schema"
import { SCHEMA } from "../testkit/config-schema"
import { DOC, bigDoc } from "../testkit/config-doc"

// D214: the configuration editor's line reader.

const toks = (s: Syntax, line?: number) =>
   (line === undefined ? s.lines : [s.lines[line]]).flatMap((l) =>
      l.tokens.map((t) => [s.text.slice(t.from, t.to), t.kind]),
   )
const pathOf = (s: Syntax, line: number) => s.lines[line].path

// The first broken invariant of scan(text), or "" when they all hold: every line is read, its
// tokens lie on it in order without overlap, and each non-space character is in one of them.
function broken(text: string, schema: SchemaNode = SCHEMA): string {
   const s = scan(text, schema)
   const lines = text.split("\n")
   if (s.text !== text) return "the text"
   if (s.lines.length !== lines.length) return `${s.lines.length} lines, not ${lines.length}`
   let start = 0
   for (let i = 0; i < lines.length; i++) {
      const l = s.lines[i]
      const end = start + lines[i].length
      if (l.start !== start) return `line ${i} starts at ${l.start}, not ${start}`
      let pos = start
      for (const t of l.tokens) {
         if (t.from < pos || t.to <= t.from || t.to > end) return `line ${i}: token ${t.from}-${t.to} ${t.kind}`
         if (/\S/.test(text.slice(pos, t.from)))
            return `line ${i}: ${JSON.stringify(text.slice(pos, t.from))} uncovered`
         pos = t.to
      }
      if (/\S/.test(text.slice(pos, end))) return `line ${i}: ${JSON.stringify(text.slice(pos, end))} uncovered`
      start = end + 1
   }
   return ""
}

// mulberry32: the fuzz is the same on every run.
function random(seed: number): () => number {
   return () => {
      seed = (seed + 0x6d2b79f5) | 0
      let t = Math.imul(seed ^ (seed >>> 15), 1 | seed)
      t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t
      return ((t ^ (t >>> 14)) >>> 0) / 4294967296
   }
}

const FEED = "feeds:\n  - id: 12\n    title: Foo 🔥\n    no_title: true\n    pipe:\n      - '#strip max=30'\n"

describe("tokens", () => {
   it("kinds of a feed entry", () => {
      expect(toks(scan(FEED, SCHEMA))).toEqual([
         ["feeds", "key"],
         [":", "punct"],
         ["-", "punct"],
         ["id", "key"],
         [":", "punct"],
         ["12", "number"],
         ["title", "key"],
         [":", "punct"],
         ["Foo 🔥", "string"],
         ["no_title", "key"],
         [":", "punct"],
         ["true", "bool"],
         ["pipe", "key"],
         [":", "punct"],
         ["-", "punct"],
         ["'", "punct"],
         ["#strip", "step"],
         [" max=30", "string"],
         ["'", "punct"],
      ])
   })
   it("a double-quoted step splits the same way, and an ingest is a step too", () => {
      const s = scan('feeds:\n  - ingest: "#feed"\n    pipe:\n    - "#ai name=deals"\n    - plain\n', SCHEMA)
      expect(toks(s, 1)).toEqual([
         ["-", "punct"],
         ["ingest", "key"],
         [":", "punct"],
         ['"', "punct"],
         ["#feed", "step"],
         ['"', "punct"],
      ])
      expect(toks(s, 3)).toEqual([
         ["-", "punct"],
         ['"', "punct"],
         ["#ai", "step"],
         [" name=deals", "string"],
         ['"', "punct"],
      ])
      expect(toks(s, 4)).toEqual([
         ["-", "punct"],
         ["plain", "string"],
      ])
   })
   it("an unquoted step is a step, though YAML reads a comment; elsewhere # is a comment", () => {
      const s = scan(
         "feeds:\n  - pipe:\n    - #strip max=30\n    ingest: #feed # c\n    secrets:\n    - #x\n    tag: [#a, b]\n  - pipe: [#embed, x]\n",
         SCHEMA,
      )
      expect(toks(s, 2)).toEqual([
         ["-", "punct"],
         ["#strip", "step"],
         [" max=30", "string"],
      ])
      expect(toks(s, 3)).toEqual([
         ["ingest", "key"],
         [":", "punct"],
         ["#feed", "step"],
         ["# c", "comment"],
      ])
      expect(toks(s, 5)).toEqual([
         ["-", "punct"],
         ["#x", "comment"],
      ])
      // A tag is no step: # cannot start a flow's scalar, and the item reads on after it.
      expect(toks(s, 6).slice(3, 5)).toEqual([
         ["#", "error"],
         ["a", "string"],
      ])
      expect(toks(s, 7)).toEqual([
         ["-", "punct"],
         ["pipe", "key"],
         [":", "punct"],
         ["[", "punct"],
         ["#embed", "step"],
         [",", "punct"],
         ["x", "string"],
         ["]", "punct"],
      ])
   })
   it("a # and a blank is a comment where a step belongs too; a lone # is a step being typed", () => {
      const s = scan("feeds:\n  - ingest: # note\n    pipe:\n    - # disabled\n    - #  \n    - '# note'\n", SCHEMA)
      expect(toks(s, 1).slice(1)).toEqual([
         ["ingest", "key"],
         [":", "punct"],
         ["# note", "comment"],
      ])
      expect(toks(s, 3)).toEqual([
         ["-", "punct"],
         ["# disabled", "comment"],
      ])
      expect(pathOf(s, 3)).toEqual(["feeds", 0, "pipe", 0])
      expect(toks(s, 4)).toEqual([
         ["-", "punct"],
         ["#", "step"],
      ])
      expect(pathOf(s, 4)).toEqual(["feeds", 0, "pipe", 1])
      expect(toks(s, 5)).toEqual([
         ["-", "punct"],
         ["'", "punct"],
         ["# note", "string"],
         ["'", "punct"],
      ])
      // In a flow: a # and a blank cannot start its scalar; a # before a comma is a lone one.
      const f = scan("feeds:\n  - pipe: [#, x, #strip]\n  - pipe: [ # c\n", SCHEMA)
      expect(toks(f, 1).slice(3)).toEqual([
         ["[", "punct"],
         ["#", "step"],
         [",", "punct"],
         ["x", "string"],
         [",", "punct"],
         ["#strip", "step"],
         ["]", "punct"],
      ])
      expect(toks(f, 2).slice(3)).toEqual([
         ["[", "punct"],
         ["# c", "comment"],
      ])
   })
   it("plain scalars take the kind YAML reads them as", () => {
      const s = scan(
         [
            "a: -1.5e3",
            "b: 0x1F",
            "c: .inf",
            "d: null",
            "e: ~",
            "f: False",
            "g: yes",
            "h: 2026-12-06",
            "i: '12'",
            "j: 12abc",
            "k: +7",
         ].join("\n"),
         SCHEMA,
      )
      expect(s.lines.map((l) => l.tokens[2].kind)).toEqual([
         "number",
         "number",
         "number",
         "bool",
         "bool",
         "bool",
         "string",
         "string",
         "punct",
         "string",
         "number",
      ])
   })
   it("a quoted key", () => {
      const s = scan("recipes:\n  'yes':\n    ingest: rss\n  \"12\": {}\n", SCHEMA)
      expect(toks(s, 1)).toEqual([
         ["'", "punct"],
         ["yes", "key"],
         ["'", "punct"],
         [":", "punct"],
      ])
      expect(pathOf(s, 2)).toEqual(["recipes", "yes", "ingest"])
      expect(pathOf(s, 3)).toEqual(["recipes", "12"])
   })
})

describe("paths", () => {
   it("paths", () => {
      const s = scan(FEED, SCHEMA)
      expect(pathOf(s, 0)).toEqual(["feeds"])
      expect(pathOf(s, 1)).toEqual(["feeds", 0, "id"])
      expect(pathOf(s, 2)).toEqual(["feeds", 0, "title"])
      expect(pathOf(s, 4)).toEqual(["feeds", 0, "pipe"])
      expect(pathOf(s, 5)).toEqual(["feeds", 0, "pipe", 0])
   })
   it("over the live-shaped document", () => {
      const s = scan(DOC, SCHEMA)
      expect(pathOf(s, 0)).toEqual([])
      expect(pathOf(s, 3)).toEqual(["version"])
      expect(pathOf(s, 8)).toEqual(["recipes", "default", "pipe", 0])
      expect(pathOf(s, 11)).toEqual(["transforms", "deals", "prompt"])
      expect(pathOf(s, 13)).toEqual(["transforms", "deals", "prompt"])
      expect(pathOf(s, 21)).toEqual(["categories", 0, "path"])
      expect(pathOf(s, 22)).toEqual(["categories", 1, "path"])
      expect(pathOf(s, 26)).toEqual(["category_sources", "tags", 0])
      expect(pathOf(s, 28)).toEqual(["category_sources", "feeds", 0])
      expect(pathOf(s, 34)).toEqual(["feeds", 0, "pipe", 0]) // an indentless sequence
      expect(pathOf(s, 35)).toEqual(["feeds"]) // a comment between two entries
      expect(pathOf(s, 36)).toEqual(["feeds", 1, "id"])
      expect(pathOf(s, 37)).toEqual(["feeds", 1, "title"])
      expect(pathOf(s, 39)).toEqual(["feeds", 2, "title"])
      expect(pathOf(s, 41)).toEqual([])
      expect(toks(s, 37)).toEqual([
         ["title", "key"],
         [":", "punct"],
         ['"', "punct"],
         ['Beta \\"B\\"', "string"],
         ['"', "punct"],
      ])
   })
   it("nested sequences count their own items", () => {
      const s = scan("a:\n  - - x\n    - y\n  - - z\n", SCHEMA)
      expect(pathOf(s, 1)).toEqual(["a", 0, 0])
      expect(pathOf(s, 2)).toEqual(["a", 0, 1])
      expect(pathOf(s, 3)).toEqual(["a", 1, 0])
   })
})

describe("blocks", () => {
   it("blocks", () => {
      const s = scan("categories:\n  - path: a\n    description: >-\n      one two\n      three\n", SCHEMA)
      expect(toks(s, 2)).toEqual([
         ["description", "key"],
         [":", "punct"],
         [">-", "punct"],
      ])
      for (const line of [3, 4]) {
         expect(s.lines[line].tokens).toHaveLength(1)
         expect(s.lines[line].tokens[0].kind).toBe("string")
         expect(pathOf(s, line)).toEqual(["categories", 0, "description"])
      }
      expect(toks(s, 3)).toEqual([["one two", "string"]])
   })
   it("a block's text is text, whatever it looks like", () => {
      const s = scan("relevance_profile: |2- # c\n  key: v\n  - x\n  # not a comment\nversion: 1\n", SCHEMA)
      expect(toks(s, 0)).toEqual([
         ["relevance_profile", "key"],
         [":", "punct"],
         ["|2-", "punct"],
         ["# c", "comment"],
      ])
      expect(toks(s, 1)).toEqual([["key: v", "string"]])
      expect(toks(s, 2)).toEqual([["- x", "string"]])
      expect(toks(s, 3)).toEqual([["# not a comment", "string"]])
      expect(pathOf(s, 3)).toEqual(["relevance_profile"])
      expect(toks(s, 4)).toEqual([
         ["version", "key"],
         [":", "punct"],
         ["1", "number"],
      ])
   })
   it("a list item's block", () => {
      const s = scan("feeds:\n  - pipe:\n    - |\n      #strip\n    - '#embed'\n", SCHEMA)
      expect(toks(s, 3)).toEqual([["#strip", "string"]])
      expect(pathOf(s, 3)).toEqual(["feeds", 0, "pipe", 0])
      expect(pathOf(s, 4)).toEqual(["feeds", 0, "pipe", 1])
   })
   it("blank lines inside a block are its own, the ones after it the container's at their column", () => {
      const s = scan("categories:\n  - path: a\n    description: |\n      one\n\n      two\n\n    \n", SCHEMA)
      expect(pathOf(s, 4)).toEqual(["categories", 0, "description"])
      expect(pathOf(s, 6)).toEqual([])
      expect(pathOf(s, 7)).toEqual(["categories", 0])
      expect(pathOf(s, 8)).toEqual([])
   })
   it("transform spec is YAML", () => {
      const s = scan("transforms:\n  deals: |\n    prompt: |\n      Hi\n    use: summary\n", SCHEMA)
      expect(toks(s, 1)).toEqual([
         ["deals", "key"],
         [":", "punct"],
         ["|", "punct"],
      ])
      expect(toks(s, 2)).toEqual([
         ["prompt", "key"],
         [":", "punct"],
         ["|", "punct"],
      ])
      expect(pathOf(s, 2)).toEqual(["transforms", "deals", "prompt"])
      expect(toks(s, 3)).toEqual([["Hi", "string"]])
      expect(pathOf(s, 3)).toEqual(["transforms", "deals", "prompt"])
      expect(toks(s, 4)).toEqual([
         ["use", "key"],
         [":", "punct"],
         ["summary", "string"],
      ])
      expect(pathOf(s, 4)).toEqual(["transforms", "deals", "use"])
   })
   it("the document resumes after a spec, and a block without yaml stays text", () => {
      const s = scan(
         "transforms:\n  deals: |\n    fields:\n      price: text\n\n    use: digest\nwatch:\n  w: |\n    use: x\nversion: 1\n",
         SCHEMA,
      )
      expect(pathOf(s, 3)).toEqual(["transforms", "deals", "fields", "price"])
      expect(pathOf(s, 4)).toEqual(["transforms", "deals"])
      expect(pathOf(s, 5)).toEqual(["transforms", "deals", "use"])
      expect(toks(s, 8)).toEqual([["use: x", "string"]])
      expect(pathOf(s, 8)).toEqual(["watch", "w"])
      expect(pathOf(s, 9)).toEqual(["version"])
   })
   it("a spec's trailing blank lines are the spec's at their column, however it ends", () => {
      // Closed by the document's next member: the blank line is where fields' next entry is typed.
      for (const next of ["categories:", "    use: x"]) {
         const s = scan(`transforms:\n  deals: |\n    fields:\n      price: text\n      \n${next}\n`, SCHEMA)
         expect(pathOf(s, 4), next).toEqual(["transforms", "deals", "fields"])
      }
      expect(pathOf(scan("transforms:\n  deals: |\n    a: b\n      \ncategories:\n", SCHEMA), 3)).toEqual([
         "transforms",
         "deals",
         "a",
      ])
      // Closed by the document's end, a block inside the spec included; shallower blanks are the document's.
      const s = scan("transforms:\n  deals: |\n    prompt: |\n      Hi\n      \n    \n  ", SCHEMA)
      expect(pathOf(s, 4)).toEqual(["transforms", "deals", "prompt"])
      expect(pathOf(s, 5)).toEqual(["transforms", "deals"])
      expect(pathOf(s, 6)).toEqual(["transforms"])
      const end = scan("transforms:\n  deals: |\n    prompt: |\n      Hi\n      ", SCHEMA)
      expect(pathAt(end, end.text.length)).toEqual(["transforms", "deals", "prompt"])
   })
})

describe("hints, not names", () => {
   it("hints, not names", () => {
      // A copy of the fixture whose feed has its steps under another name: the reader follows the schema.
      const renamed = structuredClone(SCHEMA)
      const feed = renamed.fields!.feeds.item!
      feed.fields = Object.fromEntries(Object.entries(feed.fields!).map(([k, v]) => [k === "pipe" ? "steps2" : k, v]))
      const text = "feeds:\n  - steps2:\n      - '#strip'\n    pipe:\n      - '#strip'\n"
      const kindOf = (s: Syntax, line: number) => s.lines[line].tokens.find((t) => s.text[t.from] === "#")?.kind
      expect(kindOf(scan(text, renamed), 2)).toBe("step")
      expect(kindOf(scan(text, renamed), 4)).toBe("string")
      expect(kindOf(scan(text, SCHEMA), 2)).toBe("string")
      expect(kindOf(scan(text, SCHEMA), 4)).toBe("step")
   })
})

describe("comments", () => {
   it("comments", () => {
      const s = scan(
         "feeds:\n  # conflict: x\n  - title: v # tail\n    url: 'a # b'\n    tag: \"c # d\"\n    recipe: e#f\n",
         SCHEMA,
      )
      expect(toks(s, 1)).toEqual([["# conflict: x", "comment"]])
      expect(toks(s, 2)).toEqual([
         ["-", "punct"],
         ["title", "key"],
         [":", "punct"],
         ["v", "string"],
         ["# tail", "comment"],
      ])
      expect(toks(s, 3)).toEqual([
         ["url", "key"],
         [":", "punct"],
         ["'", "punct"],
         ["a # b", "string"],
         ["'", "punct"],
      ])
      expect(toks(s, 4)).toEqual([
         ["tag", "key"],
         [":", "punct"],
         ['"', "punct"],
         ["c # d", "string"],
         ['"', "punct"],
      ])
      expect(toks(s, 5)).toEqual([
         ["recipe", "key"],
         [":", "punct"],
         ["e#f", "string"],
      ])
   })
})

describe("flow", () => {
   it("flow", () => {
      const s = scan("category_sources:\n  tags: []\n  feeds: [a, 'b', 12]\nversion: {}\n", SCHEMA)
      expect(toks(s, 1)).toEqual([
         ["tags", "key"],
         [":", "punct"],
         ["[", "punct"],
         ["]", "punct"],
      ])
      expect(toks(s, 2)).toEqual([
         ["feeds", "key"],
         [":", "punct"],
         ["[", "punct"],
         ["a", "string"],
         [",", "punct"],
         ["'", "punct"],
         ["b", "string"],
         ["'", "punct"],
         [",", "punct"],
         ["12", "number"],
         ["]", "punct"],
      ])
      expect(toks(s, 3)).toEqual([
         ["version", "key"],
         [":", "punct"],
         ["{", "punct"],
         ["}", "punct"],
      ])
      expect(pathOf(s, 2)).toEqual(["category_sources", "feeds"])
   })
   it("a flow list's items take its item's hints", () => {
      const s = scan("feeds:\n  - pipe: ['#strip', \"#ai name=x\", plain]\n", SCHEMA)
      expect(toks(s, 1).slice(3)).toEqual([
         ["[", "punct"],
         ["'", "punct"],
         ["#strip", "step"],
         ["'", "punct"],
         [",", "punct"],
         ['"', "punct"],
         ["#ai", "step"],
         [" name=x", "string"],
         ['"', "punct"],
         [",", "punct"],
         ["plain", "string"],
         ["]", "punct"],
      ])
   })
   it("a flow mapping, and a flow over two lines", () => {
      const s = scan('x: {a: 1, "b": c}\ny: [a,\n  b] # c\nz: 1\n', SCHEMA)
      expect(toks(s, 0)).toEqual([
         ["x", "key"],
         [":", "punct"],
         ["{", "punct"],
         ["a", "key"],
         [":", "punct"],
         ["1", "number"],
         [",", "punct"],
         ['"', "punct"],
         ["b", "key"],
         ['"', "punct"],
         [":", "punct"],
         ["c", "string"],
         ["}", "punct"],
      ])
      expect(toks(s, 2)).toEqual([
         ["b", "string"],
         ["]", "punct"],
         ["# c", "comment"],
      ])
      expect(pathOf(s, 2)).toEqual(["y"])
      expect(pathOf(s, 3)).toEqual(["z"])
   })
})

describe("what the reader cannot place", () => {
   it("is error text, and the lines after it read on", () => {
      const s = scan("feeds:\n  - title: a\n    tit\n\t- b\n  ]\n    url: 'x' y\n    tag: a: b\n", SCHEMA)
      expect(toks(s, 2)).toEqual([["tit", "error"]])
      expect(pathOf(s, 2)).toEqual(["feeds", 0])
      expect(toks(s, 3)).toEqual([
         ["-", "error"],
         ["b", "error"],
      ])
      expect(toks(s, 4)).toEqual([["]", "error"]])
      expect(pathOf(s, 4)).toEqual(["feeds"])
      expect(toks(s, 5)).toEqual([
         ["url", "key"],
         [":", "punct"],
         ["'", "punct"],
         ["x", "string"],
         ["'", "punct"],
         ["y", "error"],
      ])
      expect(pathOf(s, 5)).toEqual(["feeds", 0, "url"])
      expect(toks(s, 6)).toEqual([
         ["tag", "key"],
         [":", "punct"],
         ["a:", "error"],
         ["b", "error"],
      ])
   })
   it("a quote left open runs on over the lines indented under it", () => {
      const s = scan('feeds:\n  - title: "a\n      b" # c\n    url: "x\n    tag: t\n', SCHEMA)
      expect(toks(s, 2)).toEqual([
         ["b", "string"],
         ['"', "punct"],
         ["# c", "comment"],
      ])
      expect(pathOf(s, 2)).toEqual(["feeds", 0, "title"])
      expect(toks(s, 4)).toEqual([
         ["tag", "key"],
         [":", "punct"],
         ["t", "string"],
      ])
      expect(pathOf(s, 4)).toEqual(["feeds", 0, "tag"])
   })
   it("a plain value goes on over the lines indented under it", () => {
      const s = scan("feeds:\n  - title: a\n      b\n    url: x\n", SCHEMA)
      expect(toks(s, 2)).toEqual([["b", "string"]])
      expect(pathOf(s, 2)).toEqual(["feeds", 0, "title"])
      expect(pathOf(s, 3)).toEqual(["feeds", 0, "url"])
   })
})

describe("positions", () => {
   const text = "feeds:\n  - id: 12\n    tags: [a, b]\n    \n"
   const s = scan(text, SCHEMA)
   const at = (needle: string, d = 0) => text.indexOf(needle) + d
   it("lineAt", () => {
      expect(lineAt(s, 0)).toBe(0)
      expect(lineAt(s, 6)).toBe(0) // the line break ends its line
      expect(lineAt(s, 7)).toBe(1)
      expect(lineAt(s, at("tags"))).toBe(2)
      expect(lineAt(s, text.length)).toBe(4)
   })
   it("tokenAt", () => {
      const kindAt = (pos: number) => {
         const t = tokenAt(s, pos)
         return t && [text.slice(t.from, t.to), t.kind]
      }
      expect(kindAt(at("id"))).toEqual(["id", "key"])
      expect(kindAt(at("id", 1))).toEqual(["id", "key"])
      expect(kindAt(at("id", 2))).toEqual([":", "punct"]) // containing wins over ending
      expect(kindAt(at("12", 2))).toEqual(["12", "number"]) // ending at pos
      expect(kindAt(at("- ", 1))).toEqual(["-", "punct"])
      expect(kindAt(7)).toBeNull()
      expect(kindAt(text.length)).toBeNull()
   })
   it("pathAt", () => {
      expect(pathAt(s, at("feeds"))).toEqual(["feeds"])
      expect(pathAt(s, 7)).toEqual(["feeds"]) // the indentation
      expect(pathAt(s, at("- "))).toEqual(["feeds", 0])
      expect(pathAt(s, at("id"))).toEqual(["feeds", 0, "id"])
      expect(pathAt(s, at("12"))).toEqual(["feeds", 0, "id"])
      expect(pathAt(s, at("tags"))).toEqual(["feeds", 0, "tags"])
      expect(pathAt(s, at("["))).toEqual(["feeds", 0, "tags"])
      expect(pathAt(s, at("a,"))).toEqual(["feeds", 0, "tags", 0])
      expect(pathAt(s, at("b]"))).toEqual(["feeds", 0, "tags", 1])
      expect(pathAt(s, at("]", 1))).toEqual(["feeds", 0, "tags"])
      expect(pathAt(s, at("    \n", 4))).toEqual(["feeds", 0]) // a new line's indentation
      expect(pathAt(s, text.length)).toEqual([])
   })
   it("pathAt in a flow mapping and in a spec", () => {
      const t2 = "x: {a: 1, b: 2}\ntransforms:\n  deals: |\n    use: summary\n"
      const s2 = scan(t2, SCHEMA)
      expect(pathAt(s2, t2.indexOf("1"))).toEqual(["x", "a"])
      expect(pathAt(s2, t2.indexOf("b:"))).toEqual(["x", "b"])
      expect(pathAt(s2, t2.indexOf(", b") + 1)).toEqual(["x"])
      expect(pathAt(s2, t2.indexOf("summary"))).toEqual(["transforms", "deals", "use"])
      expect(pathAt(s2, t2.indexOf("|"))).toEqual(["transforms", "deals"])
   })
})

describe("robustness", () => {
   it("scan never throws and covers every non-space character", () => {
      const lines = DOC.split("\n")
      expect(broken(DOC)).toBe("")
      for (let i = 0; i < lines.length; i++) {
         expect(broken(lines[i]), lines[i]).toBe("")
         const head = lines.slice(0, i + 1).join("\n")
         expect(broken(head), head).toBe("")
      }
      expect(broken(bigDoc(200))).toBe("")
      const alphabet = [..."-:#'\"|>[]{}\t ab1🔥\n"]
      const next = random(209)
      for (let n = 0; n < 2000; n++) {
         let text = ""
         const len = Math.floor(next() * 48)
         for (let i = 0; i < len; i++) text += alphabet[Math.floor(next() * alphabet.length)]
         expect(broken(text), JSON.stringify(text)).toBe("")
      }
   })
   it("a line of thousands of dashes reads without recursing", () => {
      // 5,000 overflowed a recursion per dash on the reviewer's stack; 50,000 overflows it on any.
      for (const n of [5000, 50000]) {
         const deep = "- ".repeat(n) + "x"
         expect(broken(deep)).toBe("")
         expect(broken("- ".repeat(n))).toBe("")
         const s = scan(deep, SCHEMA)
         expect(s.lines[0].path).toHaveLength(n)
         expect(s.lines[0].tokens).toHaveLength(n + 1)
      }
   })
   it("speed", () => {
      const text = bigDoc(143)
      expect(text.split("\n").length).toBeGreaterThanOrEqual(1000)
      scan(text, SCHEMA)
      const runs: number[] = []
      for (let i = 0; i < 15; i++) {
         const t0 = performance.now()
         scan(text, SCHEMA)
         runs.push(performance.now() - t0)
      }
      runs.sort((a, b) => a - b)
      expect(runs[7]).toBeLessThan(20) // the median of 15
   })
})

// manage/config-suggest.test.ts — what the configuration editor's suggestions offer at a place
// (D214), over the fixture schema shaped like the real document: a record's members not
// yet present at a key position; a node's fixed values, a yes/no's true and false, and the names a
// reference may point at, read from the open document by the schema's `source` hints; the steps at a
// step's `#`, written quoted; nothing inside a comment or a block scalar's text; filter's order; and
// a new field offered with no code change. ‸ marks the caret in each document.
import { describe, expect, it } from "vitest"

import type { SchemaNode, StepDoc } from "./config-schema"
import { filter, suggest, type Ask, type Offer } from "./config-suggest"
import { scan } from "./config-syntax"
import { SCHEMA, STEPS } from "../testkit/config-schema"

const DOC = [
   "version: 1", // 0
   "recipes:",
   "  default:",
   "    ingest: '#feed'",
   "    pipe:",
   "      - '#strip'", // 5
   "  pages:",
   "    pipe:",
   "      - '#readability'",
   "transforms:",
   "  deals: |", // 10
   "    use: rewrite",
   "    prompt: >-",
   "      Read the post",
   "      and list its offers.",
   "    fields:", // 15
   "      product: text",
   "  summary: |",
   "    use: summary",
   "categories:",
   "  - id: 3", // 20
   "    path: AI",
   "    description: >-",
   "      Articles about AI.",
   "",
   "      Not the deals on it.", // 25
   "    tags: [english]",
   "    tier: must",
   "category_sources:",
   "  tags:",
   "    - english", // 30
   "  feeds: []",
   "feeds:",
   "  - id: 0",
   "    title: Alpha",
   "    url: https://a.example.com/rss", // 35
   "    tag: english",
   "    pipe:",
   "    - '#strip'",
   "  # moved here from the old reader",
   "  - id: 12", // 40
   "    title: 'Beta: the second'",
   "    url: https://b.example.com/rss",
   "    tag: spanish",
   "  - url: https://c.example.com/rss",
   "    tag: english", // 45
   "",
]

const FEED = SCHEMA.fields!.feeds.item!
const BRANCH = SCHEMA.fields!.categories.item!

// DOC with line i replaced by `lines` (none: removed), or with them put in before it (put).
const at = (i: number, ...lines: string[]): string => [...DOC.slice(0, i), ...lines, ...DOC.slice(i + 1)].join("\n")
const put = (i: number, ...lines: string[]): string => [...DOC.slice(0, i), ...lines, ...DOC.slice(i)].join("\n")

// The ask at the caret ‸ of text.
function ask(text: string, explicit = false, schema: SchemaNode = SCHEMA): { a: Ask | null; pos: number; t: string } {
   const pos = text.indexOf("‸")
   expect(pos).toBeGreaterThanOrEqual(0)
   const t = text.replace("‸", "")
   return { a: suggest(scan(t, schema), pos, explicit, schema, STEPS), pos, t }
}
const labels = (a: Ask | null): string[] | null => a && a.offers.map((o) => o.label)
const offer = (a: Ask | null, label: string): Offer => {
   const o = a?.offers.find((x) => x.label === label)
   if (!o) throw new Error(`no offer "${label}" in ${JSON.stringify(labels(a))}`)
   return o
}
// The text after taking an offer: [from, to) replaced by its insert, with the caret marked ‸.
const take = (r: { a: Ask | null; t: string }, label: string): string => {
   const o = offer(r.a, label)
   const { from, to } = r.a!
   return r.t.slice(0, from) + o.insert.slice(0, o.caret) + "‸" + o.insert.slice(o.caret) + r.t.slice(to)
}
const lineOf = (text: string): string => {
   const p = text.indexOf("‸")
   return text.slice(text.lastIndexOf("\n", p) + 1, (text.indexOf("\n", p) + 1 || text.length + 1) - 1)
}

describe("suggest: keys", () => {
   // Feed 0 holds id, title, url, tag and its steps: the other members, in the schema's order.
   const missing = [
      "recipe",
      "ingest",
      "secrets",
      "no_title",
      "expire_days",
      "dedup_days",
      "dedup_title",
      "check_minutes",
      "summarize",
   ]

   it("at a new line's indent inside a record: its members not present, each with its doc", () => {
      const r = ask(put(37, "    ti‸"))
      expect(labels(r.a)).toEqual(missing)
      expect(r.a!.from).toBe(r.pos - 2)
      expect(r.a!.to).toBe(r.pos)
      for (const o of r.a!.offers) {
         expect(o.insert).toBe(`${o.label}: `)
         expect(o.caret).toBe(o.insert.length)
         expect(o.node).toBe(FEED.fields![o.label])
         expect(o.detail).toBe(FEED.fields![o.label].doc)
         expect(o.step).toBeNull()
      }
      expect(lineOf(take(r, "recipe"))).toBe("    recipe: ‸")
   })

   it("an empty indent offers them on Ctrl+Space only", () => {
      expect(ask(put(37, "    ‸")).a).toBeNull()
      const r = ask(put(37, "    ‸"), true)
      expect(labels(r.a)).toEqual(missing)
      expect([r.a!.from, r.a!.to]).toEqual([r.pos, r.pos])
   })

   it("after a dash in a list of records: the item's members", () => {
      const all = Object.keys(FEED.fields!)
      expect(labels(ask(put(46, "  - ‸"), true).a)).toEqual(all)
      const r = ask(put(46, "  - ti‸"))
      expect(labels(r.a)).toEqual(all)
      expect(lineOf(take(r, "title"))).toBe("  - title: ‸")
      // A dash typed is not a word: nothing yet.
      expect(ask(put(46, "  - ‸")).a).toBeNull()
   })

   it("on an existing key: its siblings and itself, the key alone replaced", () => {
      const r = ask(at(34, "    ti‸tle: Alpha"), true)
      expect(labels(r.a)).toEqual(["title", ...missing])
      expect(lineOf(take(r, "recipe"))).toBe("    recipe‸: Alpha")
   })

   it("at the root, and inside a transform's spec, read as YAML", () => {
      expect(labels(ask(put(1, "‸"), true).a)).toEqual(["dedup_days", "watch", "relevance_profile"])
      const spec = ask(put(19, "    t‸"))
      expect(labels(spec.a)).toEqual(["prompt", "fields", "template", "title", "dedup"])
      expect(spec.a!.offers[0].node).toBe(SCHEMA.fields!.transforms.item!.yaml!.fields!.prompt)
   })

   it("nothing where a key takes any name, or where a line holds more than the word", () => {
      // A map's keys (recipes, a transform's fields) are the operator's names.
      expect(ask(put(6, "  ‸"), true).a).toBeNull()
      expect(ask(put(17, "      ‸"), true).a).toBeNull()
      // A list's own column takes items, not keys.
      expect(ask(put(46, "  ‸"), true).a).toBeNull()
      // The caret before a line's text.
      expect(ask(at(34, "  ‸  title: Alpha"), true).a).toBeNull()
   })
})

describe("suggest: values", () => {
   it("after the key of a node with values: those values", () => {
      const tiers = ["skip", "maybe", "read", "must", "none"]
      const r = ask(at(27, "    tier: ‸"))
      expect(labels(r.a)).toEqual(tiers)
      expect([r.a!.from, r.a!.to]).toEqual([r.pos, r.pos])
      for (const o of r.a!.offers) {
         expect(o.insert).toBe(o.label)
         expect(o.caret).toBe(o.label.length)
         expect(o.node).toBe(BRANCH.fields!.tier)
         expect(o.step).toBeNull()
      }
      const typed = ask(at(27, "    tier: ma‸"))
      expect(labels(typed.a)).toEqual(tiers)
      expect(typed.a!.from).toBe(typed.pos - 2)
      expect(lineOf(take(typed, "maybe"))).toBe("    tier: maybe‸")
      // In a transform's spec too.
      expect(labels(ask(at(18, "    use: ‸")).a)).toEqual(["rewrite", "summary", "digest"])
   })

   it("right after the colon: on Ctrl+Space, with the blank written", () => {
      expect(ask(at(27, "    tier:‸")).a).toBeNull()
      const r = ask(at(27, "    tier:‸"), true)
      expect(lineOf(take(r, "must"))).toBe("    tier: must‸")
   })

   it("inside quotes: the value and its closing quote", () => {
      const r = ask(at(27, "    tier: 'm‸"))
      expect(lineOf(take(r, "must"))).toBe("    tier: 'must'‸")
      const closed = ask(at(27, "    tier: 'm‸'"))
      expect(lineOf(take(closed, "must"))).toBe("    tier: 'must‸'")
   })

   it("a yes/no offers true and false", () => {
      expect(labels(ask(put(27, "    closed: ‸")).a)).toEqual(["true", "false"])
      const r = ask(put(37, "    no_title: t‸"))
      expect(labels(r.a)).toEqual(["true", "false"])
      expect(r.a!.offers[0].node).toBe(FEED.fields!.no_title)
   })

   it("nothing for a text with no choices, a number, a list's own value or a spec's", () => {
      expect(ask(at(34, "    title: Al‸pha"), true).a).toBeNull()
      expect(ask(put(37, "    expire_days: ‸"), true).a).toBeNull()
      expect(ask(at(37, "    pipe: ‸"), true).a).toBeNull()
      expect(ask(at(17, "  summary: ‸"), true).a).toBeNull()
      // A transform's fields: a name, then a type or a mapping; nothing offered.
      expect(ask(at(16, "      product: ‸"), true).a).toBeNull()
      // A member the schema does not know.
      expect(ask(put(37, "    bogus: ‸"), true).a).toBeNull()
   })
})

describe("suggest: references, read from the document", () => {
   it("recipe: the keys of the map marked source recipe", () => {
      const r = ask(put(37, "    recipe: ‸"))
      expect(labels(r.a)).toEqual(["default", "pages"])
      expect(r.a!.offers.map((o) => o.detail)).toEqual(["", ""])
      expect(r.a!.offers[0].node).toBe(FEED.fields!.recipe)
   })

   it("transform: the keys of the map marked source transform", () => {
      const schema = structuredClone(SCHEMA)
      schema.fields!.feeds.item!.fields!.x_use = { kind: "text", doc: "A transform.", ref: "transform" }
      expect(labels(ask(put(37, "    x_use: ‸"), false, schema).a)).toEqual(["deals", "summary"])
   })

   it("tag: every value under a node marked source tag, deduplicated, with no detail", () => {
      const tags = ["english", "spanish"]
      expect(labels(ask(put(46, "  - tag: ‸")).a)).toEqual(tags)
      // A source that is itself a reference of its kind is a shared name, not its item's identity: the
      // feed holding it lends it no label.
      expect(ask(put(46, "  - tag: ‸")).a!.offers.map((o) => [o.label, o.detail])).toEqual([
         ["english", ""],
         ["spanish", ""],
      ])
      expect(ask(at(26, "    tags: [english, ‸]"), true).a!.offers.map((o) => o.detail)).toEqual(["", ""])
      // A branch's flow list and the tree's block list of tag references.
      const flow = ask(at(26, "    tags: [english, s‸]"))
      expect(labels(flow.a)).toEqual(tags)
      expect(flow.a!.from).toBe(flow.pos - 1)
      expect(labels(ask(at(26, "    tags: [english, ‸]"), true).a)).toEqual(tags)
      expect(labels(ask(put(31, "    - e‸")).a)).toEqual(tags)
      // A flow list over several lines: its later line's item.
      expect(labels(ask(at(26, "    tags: [english,", "      s‸]")).a)).toEqual(tags)
   })

   it("free: a node that is the source of its own ref kind may take a new name; any other place may not", () => {
      // A feed's tag: source and ref of tag, so a name the document lacks is a new tag.
      expect(ask(put(46, "  - tag: ‸")).a!.free).toBe(true)
      expect(ask(put(46, "  - tag: e‸")).a!.free).toBe(true)
      // A reference alone (a branch's tags, a feed's recipe), fixed values, steps and keys: no.
      expect(ask(at(26, "    tags: [english, s‸]")).a!.free).toBe(false)
      expect(ask(put(37, "    recipe: ‸")).a!.free).toBe(false)
      expect(ask(at(27, "    tier: m‸")).a!.free).toBe(false)
      expect(ask(put(6, "      - #‸")).a!.free).toBe(false)
      expect(ask(put(37, "    re‸")).a!.free).toBe(false)
      // Read from the schema alone: any node marked so is free.
      const schema = structuredClone(SCHEMA)
      schema.fields!.feeds.item!.fields!.recipe.source = "recipe"
      expect(ask(put(37, "    recipe: ‸"), false, schema).a!.free).toBe(true)
   })

   it("a value that would read as another type is quoted", () => {
      const text = at(43, "    tag: 'true'", "  - tag: ‸")
      const r = ask(text)
      expect(labels(r.a)).toEqual(["english", "true"])
      expect(lineOf(take(r, "true"))).toBe("  - tag: 'true'‸")
      expect(lineOf(take(r, "english"))).toBe("  - tag: english‸")
   })

   it("feed: every value of the node marked source feed, its item's label values as detail", () => {
      const r = ask(at(31, "  feeds: [‸]"), true)
      expect(r.a!.offers.map((o) => [o.label, o.detail])).toEqual([
         ["https://a.example.com/rss", "0 · Alpha"],
         ["https://b.example.com/rss", "12 · Beta: the second"],
         ["https://c.example.com/rss", ""],
      ])
      expect(lineOf(take(r, "https://b.example.com/rss"))).toBe("  feeds: [https://b.example.com/rss‸]")
      expect(labels(ask(at(31, "  feeds:", "    - h‸")).a)).toHaveLength(3)
   })

   it("feed: a label is read as the codec reads it: its escapes decoded, a folded title whole", () => {
      const lines = [...DOC]
      lines[31] = "  feeds: [‸]"
      lines[41] = '    title: "Caf\\u00e9\\tBar"'
      lines.splice(34, 1, "    title: >-", "      Alpha", "      and more")
      const r = ask(lines.join("\n"), true)
      expect(r.a!.offers.map((o) => o.detail)).toEqual(["0 · Alpha and more", "12 · Café\tBar", ""])
   })

   it("feed: typing part of a title finds the feed by its detail, after the URLs that hold it", () => {
      const r = ask(at(31, "  feeds:", "    - sec‸"))
      // Suggest offers every feed; the popup filters by what is typed, the detail last.
      expect(filter(r.a!.offers, "sec").map((o) => o.label)).toEqual(["https://b.example.com/rss"])
      expect(filter(r.a!.offers, "ALPHA").map((o) => o.label)).toEqual(["https://a.example.com/rss"])
      expect(filter(r.a!.offers, "b.ex").map((o) => o.label)).toEqual(["https://b.example.com/rss"])
      // A key's or a step's detail is its doc, which typing never searches.
      const keys = ask(put(37, "    x‸"), true)
      expect(filter(keys.a!.offers, FEED.fields!.recipe.doc!.slice(4, 12))).toEqual([])
      const steps = ask(put(6, "      - #‸"))
      const doc = STEPS.find((s) => s.name === "#strip")!.doc
      expect(filter(steps.a!.offers, doc.slice(8, 16))).toEqual([])
   })
})

// The pipe steps, with #ai once more for each transform (its generated arg names a transform).
const pipeSteps = ["#ai", "#ai name=deals", "#ai name=summary", "#embed", "#readability", "#strip"]

describe("suggest: steps", () => {
   it("at - # under a step node: every step plus #ai name=<t> for each transform, written quoted", () => {
      const r = ask(put(6, "      - #‸"))
      expect(labels(r.a)).toEqual(pipeSteps)
      expect([r.a!.from, r.a!.to]).toEqual([r.pos - 1, r.pos])
      const strip = offer(r.a, "#strip")
      expect(strip.insert).toBe("'#strip '")
      expect(strip.caret).toBe(strip.insert.length - 1)
      expect(strip.step).toBe(STEPS.find((s) => s.name === "#strip"))
      expect(strip.detail).toBe(strip.step!.doc)
      expect(strip.node).toBeNull()
      expect(lineOf(take(r, "#strip"))).toBe("      - '#strip ‸'")
      const ai = offer(r.a, "#ai name=deals")
      expect(ai.step).toBe(STEPS.find((s) => s.name === "#ai"))
      expect(lineOf(take(r, "#ai name=deals"))).toBe("      - '#ai name=deals ‸'")
   })

   it("with the quote typed: the name and the closing quote", () => {
      const r = ask(put(39, "    - '#st‸"))
      expect(labels(r.a)).toEqual(pipeSteps)
      expect([r.a!.from, r.a!.to]).toEqual([r.pos - 3, r.pos])
      expect(offer(r.a, "#strip").insert).toBe("#strip '")
      expect(lineOf(take(r, "#strip"))).toBe("    - '#strip ‸'")
      expect(lineOf(take(ask(put(39, "    - '#st‸'")), "#strip"))).toBe("    - '#strip ‸'")
      expect(lineOf(take(ask(put(39, "    - '#st‸ max=3'"), true), "#strip"))).toBe("    - '#strip‸ max=3'")
      // A flow list of steps.
      expect(lineOf(take(ask(at(37, "    pipe: ['#strip', '#r‸']")), "#readability"))).toBe(
         "    pipe: ['#strip', '#readability ‸']",
      )
   })

   it("an ingest offers the ingest steps", () => {
      const r = ask(at(3, "    ingest: #‸"))
      expect(labels(r.a)).toEqual(["#digest", "#feed"])
      expect(lineOf(take(r, "#feed"))).toBe("    ingest: '#feed ‸'")
   })

   it("without a # only on Ctrl+Space, the word replaced", () => {
      expect(ask(put(6, "      - st‸")).a).toBeNull()
      const r = ask(put(6, "      - st‸"), true)
      expect(labels(r.a)).toEqual(pipeSteps)
      expect(lineOf(take(r, "#strip"))).toBe("      - '#strip ‸'")
      expect(labels(ask(put(6, "      - ‸"), true).a)).toEqual(pipeSteps)
      // An unquoted step's arguments go inside the quotes.
      expect(lineOf(take(ask(put(6, "      - #st‸ max=3"), true), "#strip"))).toBe("      - '#strip max=3‸'")
   })
})

// The step parameters that name an entry come from the generated steps (StepDoc.arg), never from here.
describe("suggest: a step's parameter that names an entry (D214)", () => {
   // The offers at a recipe's `- #`, over these steps.
   const at6 = (steps: StepDoc[]): string[] | null => {
      const text = put(6, "      - #‸")
      const pos = text.indexOf("‸")
      return labels(suggest(scan(text.replace("‸", ""), SCHEMA), pos, false, SCHEMA, steps))
   }

   it("a step whose arg names a ref kind is offered once more for each name of that kind", () => {
      const x: StepDoc = { name: "#x", doc: "A new step.", ingest: false, arg: { name: "use", ref: "recipe" } }
      expect(at6([...STEPS, x])).toEqual([...pipeSteps, "#x", "#x use=default", "#x use=pages"])
   })

   it("a step without one is offered alone, whatever its name", () => {
      const plain = STEPS.map((s): StepDoc => ({ name: s.name, doc: s.doc, ingest: s.ingest }))
      expect(at6(plain)).toEqual(["#ai", "#embed", "#readability", "#strip"])
   })
})

describe("suggest: nothing", () => {
   it("inside a comment, explicit or not", () => {
      for (const explicit of [false, true]) {
         expect(ask(at(39, "  # moved‸ here from the old reader"), explicit).a).toBeNull()
         expect(ask(at(27, "    tier: must # ma‸"), explicit).a).toBeNull()
         // `- # off` is a comment where a step goes.
         expect(ask(put(6, "      - # of‸"), explicit).a).toBeNull()
      }
   })

   it("inside a block scalar's text, explicit or not", () => {
      for (const explicit of [false, true]) {
         expect(ask(at(23, "      Articles a‸bout AI."), explicit).a).toBeNull()
         expect(ask(at(23, "      Articles about AI.‸"), explicit).a).toBeNull()
         // Its blank line, with more of the block after it.
         expect(ask(at(24, "      ‸"), explicit).a).toBeNull()
         // A spec's prose, inside the transform's YAML.
         expect(ask(at(13, "      Read the po‸st"), explicit).a).toBeNull()
         // The block's header.
         expect(ask(at(22, "    description: >-‸"), explicit).a).toBeNull()
      }
   })
})

describe("filter", () => {
   const o = (label: string): Offer => ({
      label,
      insert: label,
      caret: label.length,
      detail: "",
      byDetail: false,
      node: null,
      step: null,
   })
   const of = (typed: string, ...ls: string[]): string[] => filter(ls.map(o), typed).map((x) => x.label)

   it("is case-insensitive: prefixes first, then substrings, each in the given order", () => {
      expect(of("st", "b-st", "st-a", "x", "ST-b", "aSt")).toEqual(["st-a", "ST-b", "b-st", "aSt"])
      expect(of("", "b", "a")).toEqual(["b", "a"])
      expect(of("zz", "a", "b")).toEqual([])
      expect(of("#S", "#strip", "#ai name=s", "#sanitize")).toEqual(["#strip", "#sanitize"])
   })

   it("then, last, the offers whose detail names their item and holds it; a doc detail never", () => {
      const feed = (label: string, detail: string): Offer => ({ ...o(label), detail, byDetail: true })
      const doc = (label: string, detail: string): Offer => ({ ...o(label), detail, byDetail: false })
      const got = filter(
         [
            feed("https://n.example.com/rss", "3 · Hacker News"),
            doc("tag", "The hacker's tag."),
            feed("https://hack.example.com/", "4 · Other"),
            feed("hacker/x", ""),
         ],
         "HACK",
      )
      expect(got.map((x) => x.label)).toEqual(["hacker/x", "https://hack.example.com/", "https://n.example.com/rss"])
   })
})

describe("a new field needs nothing here (D214)", () => {
   it("a member added to the schema is offered with its doc, and its values", () => {
      const schema = structuredClone(SCHEMA)
      const fields = schema.fields!.feeds.item!.fields!
      fields.x_new = { kind: "int", doc: "A new whole number." }
      fields.x_pick = { kind: "text", doc: "A new choice.", values: ["one", "two"] }
      const keys = ask(put(37, "    x‸"), false, schema)
      expect(offer(keys.a, "x_new").detail).toBe("A new whole number.")
      expect(offer(keys.a, "x_new").node).toBe(fields.x_new)
      expect(labels(ask(put(37, "    x_pick: ‸"), false, schema).a)).toEqual(["one", "two"])
   })
})

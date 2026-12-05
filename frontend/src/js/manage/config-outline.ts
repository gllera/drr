// manage/config-outline.ts — the Configuration dialog's outline model
// (D205): a pure, DOM-free cut of the configuration document
// into top-level sections and, inside a collection, entries, so the dialog can
// show one collapsible block per section and per entry.
//
// The invariant is a partition: joinDoc(splitDoc(t)) === t for every string t,
// byte for byte (CRLF, a missing final newline and odd input included). Every
// line lands in exactly one piece (a section's head or one of its entries).
// Nothing is dropped, added or normalised.
//
// A box can lose its final newline (a paste without one, a Backspace on its
// last, empty line), which splitDoc never leaves on a piece another follows.
// So joinDoc ends a non-empty piece that lacks one with "\n" when a later piece
// is non-empty: the next block starts its own line instead of continuing the
// box's last one, and the text Review posts is the blocks as shown. The last
// non-empty piece is joined as it is. locateLine counts lines the same way.
//
// It never parses YAML. It only decides where a block begins and ends, from
// each line's indent and its first characters, in one linear pass over the
// lines; the server is the only parser. That is why a block scalar's
// look-alike lines (`# Heading`, `- item`, `key: value` at a deeper indent)
// stay in their entry: they are never at the entry indent. Section bounds are
// computed first (a top line and the column-0 comment run above it), then the
// entries are cut inside each section, so a comment run belongs to what
// follows it.

export interface OutlineEntry {
   key: string
   text: string
}
export interface OutlineSection {
   key: string // the top-level key ("feeds"), or "#about" for the lines before the first section
   kind: "about" | "collection" | "scalar"
   list: boolean // a collection whose entries are "- " items (false: a map of keys)
   head: string // collection: its comment run plus the key line (read-only in the view); "" otherwise
   entries: OutlineEntry[] // about and scalar: exactly one entry holding all the section's lines
}
export interface Outline {
   sections: OutlineSection[]
}
export interface Summary {
   label: string
   detail: string
}

const ABOUT = "#about"
const LEAD = "#lead"
const MAX = 80
const COLLECTION_TOP = /^[^\s#:-][^:]*:[ \t]*(#.*)?\r?\n?$/
const ID_LINE = /^\s*(-\s+)?id:\s*(\S.*?)\s*$/
const FIELD_LINE = /^[ \t]*(?:-[ \t]+)?(id|title|path|name|url):[ \t]*(.*?)\s*$/
const BLOCK_INDICATOR = /^[|>][+\-\d]{0,2}$/

const splitLines = (t: string): string[] => t.match(/[^\n]*\n|[^\n]+/g) ?? []
const isBlank = (l: string): boolean => l.trim() === ""
// A whole entry's text that holds only whitespace: an emptied box. It stops at the first other character.
const isBlankText = (t: string): boolean => !/\S/.test(t)
const isComment = (l: string): boolean => l.trim().startsWith("#")
const indentOf = (l: string): number => /^[ \t]*/.exec(l)![0].length
const isDash = (l: string): boolean => {
   const t = l.trim()
   return t === "-" || t.startsWith("- ")
}
const isTop = (l: string): boolean => !isBlank(l) && !" \t#-".includes(l[0])
const isContent = (l: string): boolean => !isBlank(l) && !isComment(l)

function unquote(s: string): string {
   const t = s.trim()
   if (t.length >= 2 && t.startsWith("'") && t.endsWith("'")) return t.slice(1, -1).replaceAll("''", "'")
   if (t.length >= 2 && t.startsWith('"') && t.endsWith('"')) return t.slice(1, -1).replaceAll('\\"', '"')
   return t
}

function cut(s: string): string {
   const cs = Array.from(s)
   return cs.length > MAX ? cs.slice(0, MAX - 1).join("") + "…" : s
}

const keyOf = (line: string): string => {
   const i = line.indexOf(":")
   return unquote(i < 0 ? line : line.slice(0, i))
}

export function splitDoc(text: string): Outline {
   const lines = splitLines(text)
   const tops: number[] = []
   for (let i = 0; i < lines.length; i++) if (isTop(lines[i])) tops.push(i)
   const sections: OutlineSection[] = []
   const aboutEnd = tops.length ? tops[0] : lines.length
   if (aboutEnd > 0) {
      sections.push({
         key: ABOUT,
         kind: "about",
         list: false,
         head: "",
         entries: [{ key: ABOUT, text: lines.slice(0, aboutEnd).join("") }],
      })
   }
   // A section after the first starts at the column-0 comment run above its top line.
   const starts = tops.map((t, k) => {
      let s = t
      if (k > 0) while (s - 1 > tops[k - 1] && lines[s - 1][0] === "#") s--
      return s
   })
   for (let k = 0; k < tops.length; k++) {
      const end = k + 1 < tops.length ? starts[k + 1] : lines.length
      sections.push(cutSection(lines.slice(starts[k], end), tops[k] - starts[k]))
   }
   return { sections }
}

function cutSection(sl: string[], topIdx: number): OutlineSection {
   const key = keyOf(sl[topIdx])
   const body = sl.slice(topIdx + 1)
   const collection = COLLECTION_TOP.test(sl[topIdx]) && body.some((l) => indentOf(l) > 0 && isContent(l))
   if (!collection) {
      return { key, kind: "scalar", list: false, head: "", entries: [{ key, text: sl.join("") }] }
   }
   const first = body.find((l) => indentOf(l) > 0 && isContent(l))!
   const itemIndent = indentOf(first)
   const list = isDash(first)
   const starts: number[] = []
   body.forEach((l, i) => {
      if (isContent(l) && indentOf(l) === itemIndent && (!list || isDash(l))) starts.push(i)
   })
   // An entry begins at the comment run (indent <= itemIndent) directly above its start line.
   const begins = starts.map((s) => {
      let b = s
      while (b > 0 && isComment(body[b - 1]) && indentOf(body[b - 1]) <= itemIndent) b--
      return b
   })
   const entries: OutlineEntry[] = []
   if (begins[0] > 0) entries.push({ key: LEAD, text: body.slice(0, begins[0]).join("") })
   let anon = 0
   for (let j = 0; j < starts.length; j++) {
      const eLines = body.slice(begins[j], j + 1 < begins.length ? begins[j + 1] : body.length)
      const startAt = starts[j] - begins[j]
      let ekey: string
      if (list) {
         const idLine = eLines.find((l) => indentOf(l) <= itemIndent + 2 && ID_LINE.test(l))
         ekey = idLine ? "id:" + ID_LINE.exec(idLine)![2] : "#" + ++anon
      } else {
         ekey = keyOf(eLines[startAt])
      }
      entries.push({ key: ekey, text: eLines.join("") })
   }
   return { key, kind: "collection", list, head: sl.slice(0, topIdx + 1).join(""), entries }
}

// The pieces in document order: each section's head, then its entries' texts.
function* pieces(o: Outline): Generator<string> {
   for (const s of o.sections) {
      yield s.head
      for (const e of s.entries) yield e.text
   }
}

export function joinDoc(o: Outline): string {
   let out = ""
   for (const p of pieces(o)) {
      if (p === "") continue
      if (out !== "" && !out.endsWith("\n")) out += "\n" // the piece before lost its final newline
      out += p
   }
   return out
}

export function lineCount(text: string): number {
   let n = 0
   for (let i = text.indexOf("\n"); i >= 0; i = text.indexOf("\n", i + 1)) n++
   return text !== "" && !text.endsWith("\n") ? n + 1 : n
}

function isBlockOrEmpty(v: string): boolean {
   return v === "" || BLOCK_INDICATOR.test(v)
}

export function entrySummary(s: OutlineSection, e: OutlineEntry): Summary {
   if (s.kind === "about") return { label: "About this document", detail: "" }
   if (isBlankText(e.text)) return { label: "(empty)", detail: "" }
   if (e.key === LEAD && s.kind === "collection") return { label: "(before the first entry)", detail: "" }
   const lines = splitLines(e.text)
   const at = lines.findIndex(isContent)
   const startLine = at < 0 ? "" : lines[at]
   if (s.kind === "scalar") {
      const i = startLine.indexOf(":")
      let v = i < 0 ? "" : unquote(startLine.slice(i + 1))
      if (isBlockOrEmpty(v)) v = (lines.slice(at + 1).find((l) => !isBlank(l)) ?? "").trim()
      return { label: cut(e.key), detail: cut(v) }
   }
   if (!s.list) {
      const i = startLine.indexOf(":")
      const rest = i < 0 ? "" : startLine.slice(i + 1).trim()
      return { label: cut(e.key), detail: isBlockOrEmpty(rest) ? "" : cut(rest) }
   }
   const itemIndent = indentOf(startLine)
   const f: Record<string, string> = {}
   lines.forEach((l, i) => {
      if (i !== at && !(isContent(l) && indentOf(l) === itemIndent + 2)) return
      const m = FIELD_LINE.exec(l)
      if (m && !(m[1] in f)) f[m[1]] = unquote(m[2])
   })
   const name = f.title || f.path || f.name || startLine.trim()
   const id = f.id
   return { label: cut(id !== undefined && id !== "" ? `${id} ${name}` : `new ${name}`), detail: cut(f.url ?? "") }
}

export function sectionSummary(s: OutlineSection): string {
   if (s.kind === "about") return "About this document"
   if (s.kind === "collection")
      return cut(`${s.key} (${s.entries.filter((e) => e.key !== LEAD && !isBlankText(e.text)).length})`)
   const d = entrySummary(s, s.entries[0]).detail
   return cut(d === "" ? s.key : `${s.key}: ${d}`)
}

export function locateLine(o: Outline, line: number): { section: number; entry: number; line: number } | null {
   // next: the document line the next piece's first character lands on. Every piece's lines are whole
   // lines of the joined text: one without a final newline gets one from joinDoc when a piece follows.
   let next = 1
   const hit = (piece: string): number => {
      const n = lineCount(piece)
      const at = line >= next && line < next + n ? line - next + 1 : 0
      next += n
      return at
   }
   for (let si = 0; si < o.sections.length; si++) {
      const s = o.sections[si]
      let at = hit(s.head)
      if (at) return { section: si, entry: -1, line: at }
      for (let ei = 0; ei < s.entries.length; ei++) {
         at = hit(s.entries[ei].text)
         if (at) return { section: si, entry: ei, line: at }
      }
   }
   return null
}

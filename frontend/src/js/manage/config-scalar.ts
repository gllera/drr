// manage/config-scalar.ts — the YAML scalar codec of an opened value (config-value-view.ts; D214): it
// reads the text value on a line of the configuration document, in any of YAML's five styles, and writes a
// value back as YAML that reads as exactly that value. DOM-free, and naming no member of the document.
// The scanner rules are ported from libyaml through yaml.v3 (MIT; the notice is licenses/libyaml.txt).
//
// readScalar(text, pos) is the value scalar on pos's line: a mapping value (`key: v`, after any `- `) or
// a list item (`- v`), wherever on the line pos is, key and indentation included. It reads plain, single-
// and double-quoted (every escape yaml.v3 reads) and literal and folded block scalars with their
// indicators, over every line they run on, as yaml.v3's scanner does (scannerc.go, ported rule for rule:
// the folding of line breaks, the chomping, a block's indentation found from its first non-empty line or
// given by its indicator, relative to the column of the scalar's key or dash). A line a scalar goes on
// over (a block's content, a quoted or plain value's later line) has that scalar too, and when blocks
// nest (a transform's spec is YAML inside a literal block) the outermost one is the line's: inside a
// block, what looks like YAML is the block's text. (A quoted scalar's later line indented no deeper than
// its first, which yaml.v3 accepts, has it only from its first line.) Null for a line that holds no
// scalar value: a key that opens a collection, a comment, a flow collection ([…], {…}), an anchor, an
// alias or a tag, and a malformed scalar (an unclosed quote, an unknown escape, a tab in a block's
// indentation, text after the value that is not a comment, a quoted value followed by a line whose
// leading whitespace holds a tab, which yaml.v3 refuses), so the box never writes over half of a value.
// Line breaks are "\n" (the editor normalizes "\r"); U+0085, U+2028 and U+2029, which yaml.v3 also takes
// for breaks, are read as text (the writer escapes them). valueOn(text, ls) is readScalar's step for one
// line: the scalar whose value starts on the line at ls, read without the lines above it, so it does not
// know whether an outer scalar covers that line.
//
// A Scalar's [from, to) is the scalar's own text: from its first character (a quote, the | or > of a
// block, a plain value's first character) to the end of its last line that holds the value: past the
// closing quote, at a plain value's last non-blank, at the end of a block's last content line, or with
// keep chomping (|+) its last trailing empty line. A block's header comment is inside the span; a
// comment after a one-line value is not.
//
// writeScalar(value, ctx) is the text for [from, to), the contract being "reads back as the same
// string" (not docToYAML's exact bytes), the value editor design's Write-back rule, in this order:
//   - a value with a line break: a literal block, its chomping (- none, clip one, + more, or a value of
//     line breaks only) and, when its first non-empty line starts with a space, an indentation indicator;
//   - prose (ctx.prose) that yamlFoldable admits and that runs past the fold width at ctx.indent: a folded
//     >- block cut at single spaces within FOLD_WIDTH columns (backend config_yaml.go's yamlFoldable and
//     yamlWrap, D210's rule; the server folds by the key's whole line, which the writer does not see);
//   - plain, when a conservative test passes (plainOK);
//   - single-quoted, when every character is one YAML writes as itself;
//   - double-quoted with JSON's escapes (and \uXXXX for the rest), else.
// A block's lines start at ctx.indent, which is two columns right of the scalar's key or dash (STEP, the
// document's indent), so the indentation indicator, when one is needed, is STEP. The document's own line
// break after the scalar ends the text's last line, so the text ends with a line break only under keep
// chomping, whose trailing empty lines it keeps (at indent 2, "a\n\n" is written `|+\n  a\n`, its last
// line empty).
//
// placeScalar(text, sc, value, prose) is the edit that writes a value over sc in the document: the
// writer's text at the scalar's indentation, the comment beside the scalar kept with it (a block's header
// comment stays on the new block's header or follows a value written on one line; the comment after a
// value's last line moves onto a new block's header, else stays where it is; a header comment glued to
// its indicator gets a blank before it), a line break added when a block ends the document without one,
// and, instead of a block that would take in a line after it (a comment as deep as its lines, blanks
// deeper, a blank line under keep chomping, a line whose leading whitespace holds a tab: takesIn), the
// value on one line, double-quoted when it has line breaks. No byte outside the scalar's span and that
// comment changes. Null when the value is sc's. The edit may still not read back as the value (a quoted
// value before a line whose leading whitespace holds a tab breaks the document): an opened value reads it
// back before writing it, and declines what does not.
//
// The backend pins the codec both ways: backend/testdata/config-scalar-vectors.json (yaml.v3's forms of
// a corpus of values, which readScalar must read) and backend/testdata/config-scalar-written.json (this
// writer's forms, written by config-scalar.test.ts, which yaml.v3 must read back: TestConfigScalarWritten).

export type Style = "plain" | "single" | "double" | "literal" | "folded"

export interface Scalar {
   from: number
   to: number
   value: string
   style: Style
}

// indent: the column a block's lines start at (STEP right of the scalar's key or dash).
export interface WriteCtx {
   indent: number
   prose: boolean
}

// The width a folded prose block is cut within (backend yamlFoldWidth, D210).
export const FOLD_WIDTH = 100
// The document's indent: a block's lines sit this far right of the scalar's key or dash.
const STEP = 2

// The exported character codes, skipBlanks, plainStart and closeQuote are the YAML character rules
// the line reader (config-syntax.ts) and the doors (config-doors.ts) share, so the colors and this
// codec agree on where a quoted scalar ends and what may start a plain one.
export const SP = 32
export const TAB = 9
const NL = 10
export const HASH = 35
export const DASH = 45
export const COLON = 58
export const SQ = 39
export const DQ = 34
const BSL = 92
export const PIPE = 124
export const GT = 62

// The characters that cannot start a plain scalar (YAML's c-indicator; - ? : can, before a non-blank).
const INDICATORS = ",[]{}#&*!|>'\"%@`"

const isBlank = (c: number): boolean => c === SP || c === TAB
// A blank, a line break or the end of the text (NaN past it).
const blankz = (t: string, i: number): boolean => i >= t.length || isBlank(t.charCodeAt(i)) || t.charCodeAt(i) === NL
const lineStart = (t: string, pos: number): number => (pos <= 0 ? 0 : t.lastIndexOf("\n", pos - 1) + 1)
function lineEnd(t: string, pos: number): number {
   const e = t.indexOf("\n", pos)
   return e < 0 ? t.length : e
}
export function skipBlanks(t: string, i: number, end: number): number {
   while (i < end && isBlank(t.charCodeAt(i))) i++
   return i
}
// A document marker (--- or ...) at a line's start, which ends a plain scalar and is an error in a quoted one.
const marker = (t: string, i: number): boolean =>
   (i === 0 || t.charCodeAt(i - 1) === NL) && (t.startsWith("---", i) || t.startsWith("...", i)) && blankz(t, i + 3)

// Whether a plain scalar may start at i, the text read as ending at end: not at a blank or a line break,
// and - ? : only before a non-blank.
export function plainStart(t: string, i: number, end = t.length): boolean {
   const c = t.charCodeAt(i)
   if (i >= end || isBlank(c) || c === NL) return false
   if (c === DASH || c === COLON || c === 63) {
      // 63 is "?"
      const d = t.charCodeAt(i + 1)
      return !(i + 1 >= end || isBlank(d) || d === NL)
   }
   return !INDICATORS.includes(t[i])
}

// The closing quote of a quoted scalar whose inside starts at from, or -1 when its line ends first (at
// end): "\x" escapes in double quotes, '' is one quote in single ones.
export function closeQuote(t: string, from: number, end: number, q: number): number {
   for (let j = from; j < end; j++) {
      const c = t.charCodeAt(j)
      if (q === DQ && c === BSL) j++
      else if (c === q) {
         if (q === SQ && j + 1 < end && t.charCodeAt(j + 1) === SQ) j++
         else return j
      }
   }
   return -1
}

// Past the ":" of the key at i (plain or quoted, ending at ": " or ":" at the line's end); -1 when i
// starts no key.
function keyEnd(t: string, i: number, end: number): number {
   const q = t.charCodeAt(i)
   if (q === SQ || q === DQ) {
      const c = closeQuote(t, i + 1, end, q)
      if (c < 0) return -1
      const j = skipBlanks(t, c + 1, end)
      return t.charCodeAt(j) === COLON && (j + 1 >= end || isBlank(t.charCodeAt(j + 1))) ? j + 1 : -1
   }
   if (!plainStart(t, i)) return -1
   for (let j = i; j < end; j++) {
      const c = t.charCodeAt(j)
      if (c === COLON && (j + 1 >= end || isBlank(t.charCodeAt(j + 1)))) return j + 1
      if (c === HASH && j > i && isBlank(t.charCodeAt(j - 1))) return -1
   }
   return -1
}

// The line from ls up to its value: the column of the value's key or dash (its parent's indentation, which
// a block's indentation indicator and a plain value's later lines count from) and where the value starts;
// null when the line holds no value (blank, a comment, a key opening a collection, a scalar where a key
// belongs).
function valueStart(t: string, ls: number): { parent: number; at: number } | null {
   const end = lineEnd(t, ls)
   let i = ls
   while (i < end && t.charCodeAt(i) === SP) i++
   let parent = -1
   while (i < end && t.charCodeAt(i) === DASH && (i + 1 >= end || isBlank(t.charCodeAt(i + 1)))) {
      parent = i - ls
      i = skipBlanks(t, i + 1, end)
   }
   if (i >= end) return null
   const k = keyEnd(t, i, end)
   if (k >= 0) {
      parent = i - ls
      i = skipBlanks(t, k, end)
      if (i >= end) return null
   } else if (parent < 0) return null
   return { parent, at: i }
}

// Whether a quoted or plain scalar ending at `to` ends its line: blanks, or a comment after a blank.
function endsLine(t: string, to: number): boolean {
   const e = lineEnd(t, to)
   const k = skipBlanks(t, to, e)
   return k >= e || (k > to && t.charCodeAt(k) === HASH)
}

// Whether a line from ls to the first line of content, that one included, has a tab in its leading
// whitespace. After a quoted scalar that is an error (yaml.v3: "found character that cannot start any
// token"): only a plain scalar's trailing blanks and a block's lines may hold one there.
function tabLeads(t: string, ls: number): boolean {
   for (; ls < t.length; ls = lineEnd(t, ls) + 1) {
      let i = ls
      while (t.charCodeAt(i) === SP) i++
      if (t.charCodeAt(i) === TAB) return true
      if (i < lineEnd(t, ls) && t.charCodeAt(i) !== HASH) return false
   }
   return false
}

// The scalar whose value starts on the line at ls.
export function valueOn(t: string, ls: number): Scalar | null {
   const v = valueStart(t, ls)
   if (v === null) return null
   const c = t.charCodeAt(v.at)
   if (c === PIPE || c === GT) return block(t, v.at, v.parent, c === PIPE)
   if (c === SQ || c === DQ) {
      const sc = quoted(t, v.at, c === SQ)
      return sc !== null && endsLine(t, sc.to) && !tabLeads(t, lineEnd(t, sc.to) + 1) ? sc : null
   }
   const sc = plainStart(t, v.at) ? plain(t, v.at, v.parent) : null
   return sc !== null && endsLine(t, sc.to) ? sc : null
}

// A block scalar from its indicator at i (yaml_parser_scan_block_scalar).
function block(t: string, i: number, parent: number, literal: boolean): Scalar | null {
   const end = lineEnd(t, i)
   const digit = (j: number): number => {
      const c = t.charCodeAt(j)
      return c >= 48 && c <= 57 ? c - 48 : -1
   }
   let j = i + 1
   let chomp = 0
   let inc = -1
   const sign = (k: number): number => (t[k] === "+" ? 1 : t[k] === "-" ? -1 : 0)
   if (sign(j) !== 0) {
      chomp = sign(j++)
      if (digit(j) >= 0) inc = digit(j++)
   } else if (digit(j) >= 0) {
      inc = digit(j++)
      if (sign(j) !== 0) chomp = sign(j++)
   }
   if (inc === 0) return null // an indentation indicator of 0
   const k = skipBlanks(t, j, end)
   if (k < end && t.charCodeAt(k) !== HASH) return null // the header line holds more than a comment
   let indent = inc > 0 ? parent + inc : 0 // 0: found from the first non-empty line
   let pos = end < t.length ? end + 1 : end
   let to = end // the end of the scalar's last line: the header's until a content line
   let lastBreak = -1
   let trailing = ""
   let col = 0
   // The empty lines and the next line's indentation; false at a tab where indentation belongs.
   const breaks = (): boolean => {
      let max = 0
      for (;;) {
         const ls = pos
         while ((indent === 0 || pos - ls < indent) && t.charCodeAt(pos) === SP) pos++
         col = pos - ls
         if (col > max) max = col
         if ((indent === 0 || col < indent) && t.charCodeAt(pos) === TAB) return false
         if (t.charCodeAt(pos) !== NL) break
         trailing += "\n"
         lastBreak = pos++
      }
      if (indent === 0) indent = Math.max(max, parent + 1, 1)
      return true
   }
   let s = ""
   let lead = ""
   let leadBlank = false
   if (!breaks()) return null
   while (col === indent && pos < t.length) {
      const trailBlank = isBlank(t.charCodeAt(pos))
      if (!literal && lead === "\n" && !leadBlank && !trailBlank) {
         if (trailing === "") s += " "
      } else s += lead
      lead = ""
      s += trailing
      trailing = ""
      leadBlank = trailBlank
      const e = lineEnd(t, pos)
      s += t.slice(pos, e)
      to = pos = e
      if (pos < t.length) {
         lead = "\n"
         pos++
      }
      if (!breaks()) return null
   }
   if (chomp !== -1) s += lead
   if (chomp === 1 && trailing !== "") {
      s += trailing
      to = lastBreak
   }
   return { from: i, to, value: s, style: literal ? "literal" : "folded" }
}

const ESCAPES: Record<string, string> = {
   "0": "\0",
   a: "\x07",
   b: "\b",
   t: "\t",
   "\t": "\t",
   n: "\n",
   v: "\v",
   f: "\f",
   r: "\r",
   e: "\x1b",
   " ": " ",
   '"': '"',
   "'": "'",
   "\\": "\\",
   N: "\u0085",
   _: " ",
   L: " ",
   P: " ",
}
const HEX_LEN: Record<string, number> = { x: 2, u: 4, U: 8 }
const HEX = /^[0-9a-fA-F]+$/

// A quoted scalar from its opening quote at i (yaml_parser_scan_flow_scalar): its line breaks fold, a
// line's edge blanks go, '' is a quote in single quotes, and a double-quoted one reads every escape.
function quoted(t: string, i: number, single: boolean): Scalar | null {
   const q = single ? SQ : DQ
   let pos = i + 1
   let s = ""
   for (;;) {
      if (marker(t, pos) || pos >= t.length) return null
      let leadingBlanks = false
      while (!blankz(t, pos)) {
         const c = t.charCodeAt(pos)
         if (single && c === SQ && t.charCodeAt(pos + 1) === SQ) {
            s += "'"
            pos += 2
         } else if (c === q) break
         else if (!single && c === BSL && t.charCodeAt(pos + 1) === NL) {
            pos += 2 // an escaped line break: the lines join with nothing between
            leadingBlanks = true
            break
         } else if (!single && c === BSL) {
            const e = t[pos + 1]
            const n = HEX_LEN[e]
            if (n !== undefined) {
               const hex = t.slice(pos + 2, pos + 2 + n)
               if (hex.length !== n || !HEX.test(hex)) return null
               const cp = parseInt(hex, 16)
               if ((cp >= 0xd800 && cp <= 0xdfff) || cp > 0x10ffff) return null
               s += String.fromCodePoint(cp)
               pos += 2 + n
            } else if (e !== undefined && Object.hasOwn(ESCAPES, e)) {
               s += ESCAPES[e]
               pos += 2
            } else return null
         } else {
            const n = (t.codePointAt(pos) ?? 0) > 0xffff ? 2 : 1
            s += t.slice(pos, pos + n)
            pos += n
         }
      }
      if (pos >= t.length) return null
      if (t.charCodeAt(pos) === q) break
      let ws = ""
      let lead = ""
      let trail = ""
      for (let c = t.charCodeAt(pos); isBlank(c) || c === NL; c = t.charCodeAt(pos)) {
         if (isBlank(c)) {
            if (!leadingBlanks) ws += t[pos]
         } else if (!leadingBlanks) {
            ws = ""
            lead = "\n"
            leadingBlanks = true
         } else trail += "\n"
         pos++
      }
      if (leadingBlanks) s += lead === "\n" ? (trail === "" ? " " : trail) : lead + trail
      else s += ws
   }
   return { from: i, to: pos + 1, value: s, style: single ? "single" : "double" }
}

// A plain scalar from i (yaml_parser_scan_plain_scalar): it ends at " #", at ": ", or at a line indented
// no deeper than its parent; its later lines join as a folded block's do.
function plain(t: string, i: number, parent: number): Scalar | null {
   const indent = parent + 1
   let pos = i
   let ls = lineStart(t, i)
   let s = ""
   let to = i
   let ws = ""
   let lead = ""
   let trail = ""
   let leadingBlanks = false
   for (;;) {
      if (marker(t, pos) || t.charCodeAt(pos) === HASH) break
      while (!blankz(t, pos)) {
         if (t.charCodeAt(pos) === COLON && blankz(t, pos + 1)) break
         if (leadingBlanks) {
            s += lead === "\n" ? (trail === "" ? " " : trail) : lead + trail
            lead = trail = ""
            leadingBlanks = false
         } else {
            s += ws
         }
         ws = ""
         const n = (t.codePointAt(pos) ?? 0) > 0xffff ? 2 : 1
         s += t.slice(pos, pos + n)
         to = pos += n
      }
      const c0 = t.charCodeAt(pos)
      if (!(isBlank(c0) || c0 === NL)) break
      for (let c = c0; isBlank(c) || c === NL; c = t.charCodeAt(pos)) {
         if (isBlank(c)) {
            if (leadingBlanks && pos - ls < indent && c === TAB) return null
            if (!leadingBlanks) ws += t[pos]
         } else {
            if (!leadingBlanks) {
               ws = ""
               lead = "\n"
               leadingBlanks = true
            } else trail += "\n"
            ls = pos + 1
         }
         pos++
      }
      if (pos - ls < indent) break
   }
   return { from: i, to, value: s, style: "plain" }
}

function indentOf(t: string, ls: number): { n: number; blank: boolean } {
   const end = lineEnd(t, ls)
   let i = ls
   while (i < end && t.charCodeAt(i) === SP) i++
   return { n: i - ls, blank: skipBlanks(t, i, end) >= end }
}

export function readScalar(text: string, pos: number): Scalar | null {
   pos = Math.max(0, Math.min(pos, text.length))
   const line = lineStart(text, pos)
   let best: Scalar | null = null
   let min = Infinity
   // pos's line, then each line above that is less indented than every non-blank line below it to pos's
   // (the only lines a scalar covering pos's line can start on), to the first at column 0. The outermost
   // scalar that covers pos's line is its value.
   for (let ls = line; ; ls = lineStart(text, ls - 1)) {
      const ind = indentOf(text, ls)
      if (!ind.blank && (ls === line || ind.n < min)) {
         min = ind.n
         const sc = valueOn(text, ls)
         if (sc !== null && sc.to >= line) best = sc
         if (ind.n === 0) break
      }
      if (ls === 0) break
   }
   return best
}

// --- the writer ---------------------------------------------------------------------------------------

// A character YAML writes as itself in any style (yaml.v3's is_printable, less the line breaks U+0085,
// U+2028 and U+2029 and the BOM): not a control character.
function printable(c: number): boolean {
   return (
      (c >= 0x20 && c <= 0x7e) ||
      (c >= 0xa0 && c <= 0xd7ff && c !== 0x2028 && c !== 0x2029) ||
      (c >= 0xe000 && c <= 0xfffd && c !== 0xfeff) ||
      (c >= 0x10000 && c <= 0x10ffff)
   )
}

// Every character printable, line breaks aside.
function allPrintable(v: string): boolean {
   for (const ch of v) {
      const c = ch.codePointAt(0) ?? 0
      if (c !== NL && !printable(c)) return false
   }
   return true
}

// The words YAML 1.1 or 1.2 reads as a bool or a null, in any case.
const WORDS = /^(?:y|yes|n|no|true|false|on|off|null)$/i
// A date or a timestamp's start (yaml.v3 tries 2006-1-2, with a time after a T, t or space).
const DATE = /^\d{4}-\d\d?-\d\d?(?:[Tt ]|$)/

// The conservative plain test (the value editor design's Write-back rule): a first character that is a letter, a digit
// or "/", no edge blank, no ": ", " #" or final ":", and nothing YAML could read as a bool, a null, a
// number or a date (a value led by a digit is plain only with a space in it and no date at its start).
function plainOK(v: string): boolean {
   if (!/^[\p{L}0-9/]/u.test(v) || /^\s|\s$/u.test(v)) return false
   if (v.includes(": ") || v.includes(" #") || v.endsWith(":") || WORDS.test(v)) return false
   return !(/^[0-9]/.test(v) && (!v.includes(" ") || DATE.test(v)))
}

const cpLen = (s: string): number => {
   let n = 0
   for (let i = 0; i < s.length; i++) {
      const c = s.charCodeAt(i)
      if (c < 0xdc00 || c > 0xdfff || i === 0 || s.charCodeAt(i - 1) < 0xd800 || s.charCodeAt(i - 1) > 0xdbff) n++
   }
   return n
}

// yamlFoldable: one line, no edge space, a single space between two non-spaces, every character printable.
function foldable(s: string): boolean {
   if (s === "" || s[0] === " " || s[s.length - 1] === " ") return false
   let breakable = false
   for (let i = 0; i < s.length; i++) {
      if (s[i] === " ") breakable ||= s[i - 1] !== " " && s[i + 1] !== " "
   }
   for (const ch of s) {
      const c = ch.codePointAt(0) ?? 0
      if (c !== SP && !printable(c)) return false
   }
   return breakable
}

// yamlWrap: s cut at single spaces between two non-spaces into lines of at most width code points,
// greedily; a word longer than width is a line of its own.
function wrap(s: string, width: number): string[] {
   const words: string[] = []
   let from = 0
   for (let i = 1; i + 1 < s.length; i++) {
      if (s[i] === " " && s[i - 1] !== " " && s[i + 1] !== " ") {
         words.push(s.slice(from, i))
         from = i + 1
      }
   }
   words.push(s.slice(from))
   const lines: string[] = []
   let line = ""
   let n = 0
   for (const w of words) {
      const wn = cpLen(w)
      if (n > 0 && n + 1 + wn > width) {
         lines.push(line)
         line = ""
         n = 0
      }
      if (n > 0) {
         line += " "
         n++
      }
      line += w
      n += wn
   }
   lines.push(line)
   return lines
}

function literal(v: string, indent: number): string {
   let trail = 0
   while (trail < v.length && v.charCodeAt(v.length - 1 - trail) === NL) trail++
   // The last line break is the document's, after the block's last line.
   const lines = (trail > 0 ? v.slice(0, -1) : v).split("\n")
   const first = lines.find((l) => l !== "")
   // Clip keeps one line break only after a content line; a value of line breaks only keeps them all.
   const chomp = trail === 0 ? "-" : trail === 1 && first !== undefined ? "" : "+"
   const digit = first !== undefined && first.charCodeAt(0) === SP ? String(STEP) : ""
   const pad = " ".repeat(indent)
   return `|${digit}${chomp}\n` + lines.map((l) => (l === "" ? "" : pad + l)).join("\n")
}

// v single-quoted: each quote doubled.
export function single(v: string): string {
   return `'${v.replaceAll("'", "''")}'`
}

const JSON_ESCAPES: Record<string, string> = {
   '"': '\\"',
   "\\": "\\\\",
   "\n": "\\n",
   "\r": "\\r",
   "\t": "\\t",
   "\b": "\\b",
   "\f": "\\f",
}

function double(v: string): string {
   let out = '"'
   for (const ch of v) {
      const c = ch.codePointAt(0) ?? 0
      out += JSON_ESCAPES[ch] ?? (printable(c) ? ch : `\\u${c.toString(16).toUpperCase().padStart(4, "0")}`)
   }
   return out + '"'
}

export function writeScalar(value: string, ctx: WriteCtx): string {
   const printables = allPrintable(value)
   if (value.includes("\n")) return printables ? literal(value, ctx.indent) : double(value)
   if (ctx.prose && foldable(value) && ctx.indent + cpLen(value) > FOLD_WIDTH) {
      const pad = " ".repeat(ctx.indent)
      return (
         ">-\n" +
         wrap(value, FOLD_WIDTH - ctx.indent)
            .map((l) => pad + l)
            .join("\n")
      )
   }
   if (printables && plainOK(value)) return value
   return printables ? single(value) : double(value)
}

// --- the write-back ------------------------------------------------------------------------------------

export interface ScalarEdit {
   from: number
   to: number
   text: string
}

// The column of the key or dash the value at `from` follows on its line (the line starts at ls).
function parentColumn(t: string, ls: number, from: number): number {
   let i = ls
   while (t.charCodeAt(i) === SP) i++
   let col = i - ls
   while (i < from && t.charCodeAt(i) === DASH && isBlank(t.charCodeAt(i + 1))) {
      col = i - ls
      i = skipBlanks(t, i + 1, from)
   }
   return i < from ? i - ls : col
}

const isBlockText = (s: string): boolean => s.charCodeAt(0) === PIPE || s.charCodeAt(0) === GT

// Whether a block written where a line ends (end), its lines at column `indent`, would take in a line
// after it, as yaml.v3's scanner reads a block: a comment as deep as the block's lines is block text, and
// so is a line of blanks deeper than them, or with keep chomping any line of blanks; the first line of
// content or comment shallower than the block's lines ends it, and with it the search. A line whose
// leading whitespace holds a tab (valid after a plain value only) counts too: past the block's column a
// block takes it in as text, before it the document breaks. Written on one line instead, the value is
// plain, which takes the line in as blanks as the value before did, or quoted, which breaks the document
// there; the reader then refuses it (tabLeads), so an opened value declines the write.
function takesIn(t: string, end: number, indent: number, keep: boolean): boolean {
   for (let ls = end + 1; ls < t.length; ls = lineEnd(t, ls) + 1) {
      const le = lineEnd(t, ls)
      let i = ls
      while (i < le && t.charCodeAt(i) === SP) i++
      if (t.charCodeAt(i) === TAB) return true
      if (i < le) return i - ls >= indent
      if (keep || i - ls > indent) return true
   }
   return false
}

export function placeScalar(text: string, sc: Scalar, value: string, prose: boolean): ScalarEdit | null {
   if (value === sc.value) return null
   const parent = parentColumn(text, lineStart(text, sc.from), sc.from)
   let out = writeScalar(value, { indent: parent + STEP, prose })
   // The end of the scalar's last line (a block's span ends there already).
   const end = lineEnd(text, sc.to)
   // A block that would take in a line after it: the value on one line instead, quoted when it has line
   // breaks. A block with no line of text (line breaks only) takes its indentation from the lines after
   // it, from one column right of its key or dash.
   if (isBlockText(out)) {
      const indent = /^\n*$/.test(value) ? parent + 1 : parent + STEP
      if (takesIn(text, end, indent, /^[|>][0-9]?\+/.test(out)))
         out = value.includes("\n") ? double(value) : writeScalar(value, { indent: parent + STEP, prose: false })
   }
   // A block's header comment, inside the span; a blank before it, which a header may go without and a
   // value may not.
   let note = ""
   if (sc.style === "literal" || sc.style === "folded") {
      const he = lineEnd(text, sc.from)
      const head = /^[|>][-+0-9]*/.exec(text.slice(sc.from, he))?.[0] ?? ""
      note = text.slice(sc.from + head.length, he)
      if (note !== "" && !isBlank(note.charCodeAt(0))) note = " " + note
   }
   // On one line: a block's header comment after it; a one-line value's comment stays where it is.
   if (!isBlockText(out)) return { from: sc.from, to: sc.to, text: out + note }
   // A block: the comment of the value's first line on its header, so its lines end theirs (a one-line
   // value's comment is taken into the span), and a line break after it at the document's end.
   if (note === "") note = text.slice(sc.to, end)
   const nl = out.indexOf("\n")
   out = out.slice(0, nl) + note + out.slice(nl)
   if (end === text.length) out += "\n"
   return { from: sc.from, to: end, text: out }
}

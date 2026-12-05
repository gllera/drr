// Hash routing — the `#pos[!tokens]` grammar, in one place, and the one map
// from hash tokens to a lane (step-5 design §7.1). Pure string work over the
// token list: nav passes its tokens (and cursor) in, app.ts's route() and its
// boot foreign-hash guard classify through the parse half. drr has one store,
// so srr's `@mid` half of the grammar is gone (D37); `pos` is the article id.
// One position is reserved: `settings`, the Settings page's addresses (below).
import type { LaneSpec } from "./core-types"
import type { SectionId } from "./settings/types"

// The reserved hash tokens: ★ Saved (alone, or with one companion, the feed or
// tag it is scoped to, D84), a title query (`q:<query>`, with at most one
// companion, its scope), a keyword-watch lane (`w:<rule>`), a category lane
// (`c:<id>`, or `c:none` for "No category", D136). Anything else is
// a feed id (a digit run) or a tag; a tag never spells `w:` or `c:` (the
// backend's validateTag allows [a-z0-9_] only).
export const SAVED_TOKEN = "~saved"
export const SEARCH_PREFIX = "q:"
export const WATCH_PREFIX = "w:"
export const CATEGORY_PREFIX = "c:"

const encTok = (t: string): string => encodeURIComponent(t)

// The `!tokens` hash suffix for the given filter tokens ("" when there are none)
// — shared by updateHash (reader `#pos!tokens`) and the list surface
// (`#!tokens`, no pos). `+` joins tokens, and a literal `+` inside one (e.g. a
// search query "c++") survives that join because encodeURIComponent escapes it
// to %2B, and decodeURIComponent restores it after the split on the read side.
export function tokensSuffix(tokens: readonly string[]): string {
   return tokens.length > 0 ? "!" + tokens.map(encTok).join("+") : ""
}

// The position part of a `#pos[!tokens]` hash — everything before the first
// `!` (the whole hash when there is none). "" means no position (a list hash);
// a canonical id (isPosInt) routes to the reader; anything else is a foreign
// hash (app.ts's boot guard drops those). parseHashTokens below is the suffix half.
export function hashPos(hash: string): string {
   const bang = hash.indexOf("!")
   return bang === -1 ? hash : hash.substring(0, bang)
}

// Is a hashPos() result a reader position? Only what D57 accepts as an id: 0
// or a digit run without a leading zero, at most 2^53 − 1. Anything else (−5,
// 007, a 17-digit number) is no position, so the hash lands on its lane like a
// foreign fragment, instead of reaching the server as a 400 (§7.1).
const CANONICAL = /^(0|[1-9][0-9]*)$/
export function isPosInt(posStr: string): boolean {
   return CANONICAL.test(posStr) && Number(posStr) <= Number.MAX_SAFE_INTEGER
}

// Is this filter token a feed id? Returns the id, or null for a tag/meta token.
// One classifier for the whole token grammar: a feed token is exactly a digit
// run (String(id)), so a tag that merely LOOKS numeric to Number() — "1e3",
// "1.5", " 12 " — stays a tag everywhere.
export function feedIdOf(token: string): number | null {
   return /^\d+$/.test(token) ? Number(token) : null
}

// Parse the `!tokens` segment of a hash into an array of decoded token strings.
// Called by both app.ts route() (the list path) and nav (the reader path). A
// malformed %-escape passes through verbatim rather than crashing navigation.
export function parseHashTokens(hash: string): string[] {
   const bang = hash.indexOf("!")
   if (bang === -1) return []
   return hash
      .substring(bang + 1)
      .split("+")
      .filter((t) => t.length > 0)
      .map((t) => {
         try {
            return decodeURIComponent(t)
         } catch {
            return t
         }
      })
}

const ALL: LaneSpec = { kind: "ordered", token: "all" }

// The lane a hash's tokens name (§7.1, RDR-24). `known` is data.hasLane: an
// ordered token it rejects is a dead lane and maps to all (spec §5.1), while a
// known feed or tag with no articles stays scoped to itself (its empty state).
// A multi-token union (srr's URL-only filters) maps to all (D37). A query keeps
// at most one companion, its scope, which must be an ordered lane other than
// all; a set lane or an unknown scope searches everything. ★ Saved keeps at
// most one companion too, its scope (D84): a feed or a tag the state lists. A
// watch rule is no scope (the reader cannot tell which saved ids a rule hit),
// nor is a category, for the same reason, nor a dead lane or a second
// `~saved`: those read as the plain saved queue. A category token, like a watch
// token, is its own API token, and no mode decides it: a live branch opens its
// lane whether the device lists categories or tags (D136).
export function laneOf(tokens: readonly string[], known: (apiToken: string) => boolean): LaneSpec {
   const q = tokens.findIndex((t) => t.startsWith(SEARCH_PREFIX))
   if (q >= 0 && tokens.length <= 2) {
      const rest = tokens.filter((_, i) => i !== q)
      const s = rest.length === 1 ? laneOf(rest, known) : ALL
      const scope = s.kind === "ordered" && s.token !== "all" ? s.token : null
      return { kind: "search", token: "search", q: tokens[q].slice(SEARCH_PREFIX.length), scope }
   }
   const sv = tokens.indexOf(SAVED_TOKEN)
   if (sv >= 0 && tokens.length <= 2) {
      const rest = tokens.filter((_, i) => i !== sv)
      const s = rest.length === 1 ? laneOf(rest, known) : ALL
      const scoped =
         s.kind === "ordered" &&
         s.token !== "all" &&
         !s.token.startsWith(WATCH_PREFIX) &&
         !s.token.startsWith(CATEGORY_PREFIX)
      return { kind: "saved", token: "saved", scope: scoped ? s.token : null }
   }
   if (tokens.length !== 1) return ALL
   const t = tokens[0]
   const id = feedIdOf(t)
   const api = id !== null ? `f:${id}` : t.startsWith(WATCH_PREFIX) || t.startsWith(CATEGORY_PREFIX) ? t : `t:${t}`
   return known(api) ? { kind: "ordered", token: api } : ALL
}

// Write the reader's cursor + filter into the fragment. `pos` < 0 (no article on
// screen — the placeholder states) emits the filter alone. Nothing while the
// URL holds a Settings address (D206): those entries are the
// page's, and the reader's position stays in the entry beneath them. That is
// a landing that ends under Settings — one in flight when it opened, a
// placeholder re-derived by a reader setting, the boot under a reloaded
// Settings page — leaving Settings' history as it is.
export function updateHash(pos: number, tokens: readonly string[], replace = false) {
   if (settingsOf(location.hash.substring(1)) !== null) return
   const hash = pos >= 0 ? `#${pos}${tokensSuffix(tokens)}` : `#${tokensSuffix(tokens)}`
   history[replace ? "replaceState" : "pushState"](null, "", hash)
}

// ── The Settings page's addresses (D206) ───────────────────────
// `#settings`, `#settings/<section>` and `#settings/<section>/<sub>`: the
// full-page Settings view's (settings/page.ts), never the reader's. Its
// position is reserved: a reader position is a canonical id (isPosInt) and a
// lane is named only after the `!`, so neither ever spells it. A <sub> is its
// section's own (a feed id, `new`, `tag:<tag>`, …), URI-encoded, its `!` too,
// so an address the page writes is one position with no `!tokens`; a
// hand-written one that has some keeps its position and drops them. app.ts's
// route() hands an address to the page; the boot routes the reader to its
// stored position first (srr-hash, never an address).
export const SETTINGS_POS = "settings"

// Every section id, once: a Record, so a SectionId missing here fails the
// typecheck.
const SECTION_IDS: Record<SectionId, true> = {
   reading: true,
   shortcuts: true,
   feeds: true,
   categories: true,
   recipes: true,
   store: true,
   config: true,
}

export interface SettingsAddress {
   section: SectionId | null
   sub: string | null
}

// The Settings address a hash (no leading `#`) names, or null for any other
// hash. An unknown section is Settings with no section (its sub dropped); a
// <sub> that does not decode (a malformed %-escape) is none.
export function settingsOf(hash: string): SettingsAddress | null {
   const pos = hashPos(hash)
   if (pos !== SETTINGS_POS && !pos.startsWith(SETTINGS_POS + "/")) return null
   const [, section = "", ...rest] = pos.split("/")
   if (!Object.hasOwn(SECTION_IDS, section)) return { section: null, sub: null }
   const raw = rest.join("/")
   let sub: string | null = null
   if (raw !== "")
      try {
         sub = decodeURIComponent(raw)
      } catch {
         sub = null
      }
   return { section: section as SectionId, sub }
}

// The address of a place in Settings (section null: none, the phone's section
// list), with its `#`; settingsOf reads it back.
export function settingsHash(section: SectionId | null, sub: string | null = null): string {
   if (section === null) return `#${SETTINGS_POS}`
   const tail = sub === null ? "" : "/" + encodeURIComponent(sub).replaceAll("!", "%21")
   return `#${SETTINGS_POS}/${section}${tail}`
}

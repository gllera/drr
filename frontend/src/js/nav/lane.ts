// nav/lane.ts — what nav knows about a lane before its view is open: the hash
// tokens that name it, the filter key the picker and the hash use, its label,
// and the LaneSpec the window opens (step-5 design §7.1). Every ordering
// question is the view's (nav/window.ts); route.ts owns the token grammar.
import type { LaneSpec } from "../core-types"
import * as data from "../data"
import { CATEGORY_PREFIX, feedIdOf, SAVED_TOKEN, SEARCH_PREFIX, WATCH_PREFIX } from "../route"
import type { Edge, LaneView, SearchNote, WindowCard } from "./window"

export { CATEGORY_PREFIX, SEARCH_PREFIX, WATCH_PREFIX }

// A lane: its hash tokens (as the hash spells them; [] for all, a dead lane or
// a union, which all map to all), the filter key (keyOf below), and the spec
// route.laneOf gave them.
export interface Lane {
   readonly tokens: readonly string[]
   readonly key: string
   readonly spec: LaneSpec
}

// getCurrentFilterKey()'s answer: the single token; SAVED_TOKEN for a scoped
// saved lane too (D84: every `key === SAVED_TOKEN` gate — the ★ pressed, the
// save ghost, mark-all-read absent — holds over the scoped set); else ""
// ([ALL], and the two-token scoped query — a `~saved` beside a query is a
// search's dead companion, route.laneOf, never this key).
export function keyOf(tokens: readonly string[]): string {
   if (tokens.length === 1) return tokens[0]
   if (tokens.length === 2 && tokens.includes(SAVED_TOKEN) && !tokens.some((t) => t.startsWith(SEARCH_PREFIX)))
      return SAVED_TOKEN
   return ""
}

// A `w:<rule>` key names a watch lane only while the state lists that rule (a
// tag can never spell `w:`: the backend's validateTag allows [a-z0-9_] only).
export function isWatchKey(key: string): boolean {
   return key.startsWith(WATCH_PREFIX) && data.hasLane(key)
}

// A `c:<id>` or `c:none` key names a category lane only while the state lists
// that branch; `c:none`, "No category", always (D136).
export function isCategoryKey(key: string): boolean {
   return key.startsWith(CATEGORY_PREFIX) && data.hasLane(key)
}

// The branch a category key names, −1 for `c:none`: for a key isCategoryKey
// accepts.
export function categoryIdOf(key: string): number {
   const name = key.slice(CATEGORY_PREFIX.length)
   return name === "none" ? -1 : Number(name)
}

// A filter key's human label — total over every key shape nav produces, so no
// surface prints a raw feed id or a raw `q:` token.
export function labelFor(key: string): string {
   if (key === "") return "All"
   if (key === SAVED_TOKEN) return "★ Saved"
   if (key.startsWith(SEARCH_PREFIX)) {
      const q = key.slice(SEARCH_PREFIX.length)
      return q ? `Search: ${q}` : "Search"
   }
   if (isWatchKey(key)) return key.slice(WATCH_PREFIX.length)
   if (isCategoryKey(key)) return data.categoryLabel(categoryIdOf(key))
   const id = feedIdOf(key)
   return id !== null ? data.feedTitle(id) : key
}

// The view of a lane no command has opened yet (boot, or right after an
// explicit entry): a LaneView over nothing, so nav.view() is total. It holds no
// card and never pages; opening the lane replaces it.
export function emptyView(spec: LaneSpec): LaneView {
   const none = (): number => -1
   return {
      spec,
      unread: false,
      tier: 0,
      key: "",
      dividers: spec.kind !== "saved",
      note: "" as SearchNote,
      card: (): WindowCard | undefined => undefined,
      isMember: () => false,
      highestMember: none,
      effectiveRead: () => false,
      back: none,
      forward: none,
      step: (): Promise<number> => Promise.resolve(-1),
      compare: () => 0,
      jump: (): Promise<boolean> => Promise.resolve(false),
      landing: none,
      ahead: () => 0,
      lookahead: (): number[] => [],
      inLane: () => false,
      noteShown: () => {},
      newestShown: none,
      seed: none,
      rows: (): number[] => [],
      edge: (): Edge => "end",
      page: (): Promise<number> => Promise.resolve(0),
      arrivals: () => 0,
      pageNewer: (): Promise<number> => Promise.resolve(0),
      ensureMargin: () => {},
      fillCards: (): Promise<number> => Promise.resolve(0),
      resident: (): WindowCard[] => [],
   }
}

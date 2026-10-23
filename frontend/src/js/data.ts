// data.ts — the facade every surface imports for the resident state (spec §5.1;
// step-5 design §4.5). The state, its adoption rules, boot and the request
// wrappers live in state.ts; this module re-exports what the surfaces call and
// adds pure projections over the resident /api/state. It fetches nothing at
// import, and nothing here keeps state of its own but the two memos below (the
// category tree and the picker's grouping), which are keyed on the state object
// state.ts replaces on every adoption.
import type { ICountsWire, IWatchStateWire } from "./format.gen"
import * as state from "./state"
import type { Feed, State } from "./state"

export { db, init, bootDone, refresh, fetchState, adoptState, onRefreshWanted, instance, loadArticle } from "./state"
export { TooNewError, GoneError, InstanceChangedError } from "./state"
export type { Feed, State, PageReq, Cursor, Anchor, Page, BootLanding } from "./state"

// A feed's title for display. A deleted feed's articles can still be on
// screen (a ★ Saved card, a 410 tombstone), so a missing feed renders as a
// tombstone instead of crashing (srr's rendering contract).
export function feedTitle(id: number): string {
   return state.db.feeds[id]?.title ?? "[DELETED]"
}

// The unix second of the last fetch cycle (0 before boot).
export function lastFetchedAt(): number {
   return state.db.fetched_at
}

// The highest article id the store ever allocated, −1 on an empty store (D42):
// the list's growth signal (D36).
export function lastId(): number {
   return state.db.last_id
}

// Every live article, summed over the feeds (D36): the empty-store and
// caught-up states. Never last_id + 1: ids are not dense once anything expired.
export function totalArticles(): number {
   let n = 0
   for (const f of Object.values(state.db.feeds)) n += f.total
   return n
}

// Does an ordered API token name something the state lists (route.laneOf's
// `known`, spec §5.1)? A feed or tag with no articles is still a lane: it
// renders its empty state rather than falling back to all. The feeds and
// categories maps are keyed by canonical decimal ids, so a non-canonical `f:`
// or `c:` (00, -1) is no key. "No category" (`c:none`) is always a lane
// (D136).
export function hasLane(token: string): boolean {
   if (token === "all") return true
   const colon = token.indexOf(":")
   const kind = token.slice(0, colon + 1)
   const name = token.slice(colon + 1)
   if (kind === "f:") return Object.hasOwn(state.db.feeds, name)
   if (kind === "t:") return name !== "" && Object.values(state.db.feeds).some((f) => f.tag === name)
   if (kind === "w:") return Object.hasOwn(state.db.watch, name)
   if (kind === "c:") return name === "none" || Object.hasOwn(state.db.categories, name)
   return false
}

// The watch rules the state lists (spec §5.1's shape: total, unread, since).
export function watchRules(): Readonly<Record<string, IWatchStateWire>> {
   return state.db.watch
}

// ── Categories (D136) ─────────────────────────────────────────────
// The state lists the live branches by id (parent −1: top level) and "No
// category" apart, as `uncategorized`; −1 is that sentinel's id wherever a
// branch id is expected (a mark response's `cat`, categoryLabel).

// One branch of the tree as the sheet lists it: depth first, `depth` 0 at the
// top level.
export interface CategoryNode {
   readonly id: number
   readonly parent: number // −1: top level
   readonly name: string
   readonly depth: number
}

// The tree, memoized on the state object like the picker's grouping: names,
// parents and positions only change with a replacement (an edit bumps gen).
const trees = new WeakMap<State, readonly CategoryNode[]>()

// The live branches depth first, siblings by position (then id). A branch
// whose parent the state does not list is unreachable, and left out: deleting
// a branch deletes its whole subtree.
export function categories(): readonly CategoryNode[] {
   const db = state.db
   const hit = trees.get(db)
   if (hit !== undefined) return hit
   const children = new Map<number, Array<{ id: number; pos: number }>>()
   for (const [key, c] of Object.entries(db.categories)) {
      let kids = children.get(c.parent)
      if (kids === undefined) children.set(c.parent, (kids = []))
      kids.push({ id: Number(key), pos: c.pos })
   }
   const out: CategoryNode[] = []
   const walk = (parent: number, depth: number): void => {
      const kids = children.get(parent) ?? []
      kids.sort((a, b) => a.pos - b.pos || a.id - b.id)
      for (const { id } of kids) {
         out.push({ id, parent, name: db.categories[id].name, depth })
         walk(id, depth + 1)
      }
   }
   walk(-1, 0)
   trees.set(db, out)
   return out
}

// A branch's label: a top-level branch's name; a deeper one's parent's name
// and its own ("offers › home", so two branches of one name read apart); −1
// is "No category". A branch the state does not list renders as a tombstone,
// as a deleted feed does.
export function categoryLabel(id: number): string {
   if (id === -1) return "No category"
   const c = state.db.categories[id]
   if (c === undefined) return "[DELETED]"
   const parent = c.parent === -1 ? undefined : state.db.categories[c.parent]
   return parent === undefined ? c.name : `${parent.name} › ${c.name}`
}

// The "No category" lane's counts: the articles the classifier looked at and
// filed under no branch.
export function uncategorized(): Readonly<ICountsWire> {
   return state.db.uncategorized
}

// Whether a sorter runs in the serving process (an API key is configured).
export function categorySorting(): boolean {
   return state.db.csort
}

// The category-membership generation: it moves when a write changed a
// category lane below its top, which nav's reopen follows.
export function categoryGen(): number {
   return state.db.cgen
}

type GroupResult = { tagged: Map<string, Feed[]>; sortedTags: string[]; untagged: Feed[] }

// The picker's grouping, memoized on the state object: titles, tags and totals
// only change with a replacement, which is a new object (§4.2); an in-place
// adoption moves counts and health and keeps the grouping.
const groups = new WeakMap<State, { active?: GroupResult; all?: GroupResult }>()

export function groupFeedsByTag(includeEmpty = false): GroupResult {
   const db = state.db
   let memo = groups.get(db)
   if (memo === undefined) groups.set(db, (memo = {}))
   const key = includeEmpty ? "all" : "active"
   const hit = memo[key]
   if (hit !== undefined) return hit
   const tagged = new Map<string, Feed[]>()
   const untagged: Feed[] = []
   const feeds = Object.values(db.feeds)
      .filter((f) => includeEmpty || f.total > 0)
      .sort((a, b) => (a.title < b.title ? -1 : 1))
   for (const f of feeds) {
      if (f.tag) {
         let group = tagged.get(f.tag)
         if (group === undefined) tagged.set(f.tag, (group = []))
         group.push(f)
      } else untagged.push(f)
   }
   return (memo[key] = { tagged, sortedTags: [...tagged.keys()].sort(), untagged })
}

// data.ts — the facade every surface imports for the resident state (spec §5.1;
// step-5 design §4.5). The state, its adoption rules, boot and the request
// wrappers live in state.ts; this module re-exports what the surfaces call and
// adds pure projections over the resident /api/state. It fetches nothing at
// import, and nothing here keeps state of its own but the one memo below, which
// is keyed on the state object state.ts replaces on every adoption.
import type { IWatchStateWire } from "./format.gen"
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
// renders its empty state rather than falling back to all. The feeds map is
// keyed by canonical decimal ids, so a non-canonical `f:` (00, -1) is no key.
export function hasLane(token: string): boolean {
   if (token === "all") return true
   const colon = token.indexOf(":")
   const kind = token.slice(0, colon + 1)
   const name = token.slice(colon + 1)
   if (kind === "f:") return Object.hasOwn(state.db.feeds, name)
   if (kind === "t:") return name !== "" && Object.values(state.db.feeds).some((f) => f.tag === name)
   if (kind === "w:") return Object.hasOwn(state.db.watch, name)
   return false
}

// The watch rules the state lists (spec §5.1's shape: total, unread, since).
export function watchRules(): Readonly<Record<string, IWatchStateWire>> {
   return state.db.watch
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

// core-types.ts — the request and window types the client core shares, in a
// types-only leaf, so nav/window.ts (5b) builds and tests before the modules
// nav wires into it exist (step-5 design §2.2, §6.1).
import type { IListAtWire, IListPageWire, ISetLaneWire } from "./format.gen"

// Where an ordered-lane page is anchored (spec §4.2): a named anchor or an id.
export type Anchor = "newest" | "oldest" | "first_unread" | number

// Exactly one cursor per ordered-lane request (D57).
export type Cursor = { at: Anchor } | { before: number } | { after: number }

export interface PageReq {
   lane: string // an ORDERED API token: all | f:<id> | t:<tag> | w:<rule> | c:<id> | c:none; or "search" (D88)
   search?: { q: string; scope: string | null } // present iff lane === "search"; unread is false then
   unread: boolean
   tier?: number // the relevance threshold, 1..3; absent or 0 = none (D189). Never on ★ Saved
   cursor: Cursor
   limit?: 1 // only a ★ Saved row's card lookup sets it (RDR-14); pages use the server default (100)
}

// One ordered-lane page: at= answers IListAtWire, before=/after= IListPageWire (D56).
export type Page = IListAtWire | IListPageWire

// What a lane view is opened over (§6.1).
export interface LaneSpec {
   kind: "ordered" | "saved" | "search"
   token: string // ordered: all | f:<id> | t:<tag> | w:<rule> | c:<id> | c:none; "saved"; "search"
   q?: string // search
   scope?: string | null // search: an ordered token, or null; saved: f:<id> | t:<tag>, or null (D84)
}

// What the client knows about one article's read flag beyond the card it holds
// (§5.1). rgen = the server rgen this knowledge is valid for: Infinity while the
// change sits in the outbox, the response's rgen once acknowledged. prev = the
// finite entry a queued one replaced, restored when the write is dropped.
export interface Flag {
   read: boolean
   rgen: number
   prev?: Flag
}

// Everything nav/window.ts needs from modules it does not import (§6.1). Every
// member is required: nav wires the real ones (5f.4); window tests wire the
// fake server's typed entry points and a stub overlay, so 5b needs only 5a.1
// and 5a.2a.
export interface WindowDeps {
   listPage(r: PageReq, o?: { deadline?: number; signal?: AbortSignal }): Promise<Page> // state.listPage
   listSaved(o?: { deadline?: number }): Promise<ISetLaneWire> // state.listSaved
   effectiveRead(card: { id: number; read: boolean }, pageRgen: number): boolean // readstate.effectiveRead
   ownMarksAbove(id: number, since: number, inLane: (id: number, feed: number) => boolean): number // readstate
   clock(): number // outbox.clock
   feedTag(feed: number): string | undefined // data.db.feeds[feed]?.tag: the t: lane's feed test (PROPOSED 5b-c)
   savedFeed(id: number): number // saved.savedFeed: a saved article's feed id, −1 unknown — the scoped saved lane's filter (D84)
}

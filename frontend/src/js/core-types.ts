// core-types.ts — the request and window types the client core shares, in a
// types-only leaf, so nav/window.ts (5b) builds and tests before the modules
// nav wires into it exist (step-5 design §2.2, §6.1). 5a.2a adds `Page` and
// `WindowDeps`, which name the generated wire types.

// Where an ordered-lane page is anchored (spec §4.2): a named anchor or an id.
export type Anchor = "newest" | "oldest" | "first_unread" | number

// Exactly one cursor per ordered-lane request (D57).
export type Cursor = { at: Anchor } | { before: number } | { after: number }

export interface PageReq {
   lane: string // an ORDERED API token: all | f:<id> | t:<tag> | w:<rule>
   unread: boolean
   cursor: Cursor
   limit?: 1 // only a ★ Saved row's card lookup sets it (RDR-14); pages use the server default (100)
}

// What a lane view is opened over (§6.1).
export interface LaneSpec {
   kind: "ordered" | "saved" | "search"
   token: string // ordered: all | f:<id> | t:<tag> | w:<rule>; "saved"; "search"
   q?: string // search
   scope?: string | null // search: an ordered token, or null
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

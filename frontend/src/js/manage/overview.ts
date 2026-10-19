// manage/overview.ts — the whole-store snapshot (GET /api/overview: feeds
// with their recipe / ingest / pipe / secrets / dedup / saved count, the
// recipes map, the generation) every management surface renders from
// (admin-integration design §4.2). Read LAZILY, when a surface opens, never at
// boot: the reader's own state stays lean. The discipline is admin/store.ts's
// single-read snapshot: one read at a time, shared by whoever asks while it
// is in flight, and every mutation ends in mutated() — the reader is asked
// for a refresh (refresh.requestRefresh: how the picker learns of a renamed or
// added feed, through its own writer) and the snapshot is re-read. This module
// writes no model atom.

import * as refresh from "../refresh"
import { mapi } from "./api"
import type { FeedListView, OverviewView } from "./types"

let snap: OverviewView | null = null
let inflight: Promise<OverviewView> | null = null
// Bumped by invalidate(): a read that began before it answers a question the
// store has moved past, so its result is not adopted and the caller reads again.
let gen = 0

// The last snapshot read, or null before the first read / after invalidate().
export function overview(): OverviewView | null {
   return snap
}

// A fresh read of the snapshot. Concurrent callers share the one in flight;
// a later call reads again (the store moves under the fetch loop).
export function loadOverview(): Promise<OverviewView> {
   if (inflight !== null) return inflight
   const g = gen
   const p = mapi<OverviewView>("GET", "/api/overview")
      .then((v) => {
         if (g !== gen) return loadOverview() // invalidated while in flight: this answer is stale
         snap = v
         return v
      })
      .finally(() => {
         if (inflight === p) inflight = null
      })
   inflight = p
   return p
}

// Forget the snapshot: the next overview() is null until a load lands. The
// fetch runner calls it when a cycle ends (feed health and counts moved).
export function invalidate(): void {
   snap = null
   gen++
   inflight = null
}

// The snapshot's row for a feed id (feed 0 included, D5), or null when the
// snapshot is absent or lacks it.
export function feedView(id: number): FeedListView | null {
   return snap?.feeds.find((f) => f.id === id) ?? null
}

// After a mutation: ask the reader to adopt the new gen, then re-read.
export function mutated(): Promise<OverviewView> {
   refresh.requestRefresh()
   invalidate() // a read already in flight predates the write
   return loadOverview()
}

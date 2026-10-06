// The reader's module surfaces once the strangler is done (step-5 design §7.8,
// §11): nav, the data facade, saved, route and pin-ui export none of the compat
// shims wave 3 left behind, and keep what design §7.8 and decisions 5f-a/5f-b
// kept. A runtime check over the real modules' namespaces, so a shim brought
// back by a merge fails here even where nothing calls it (tsc only catches a
// caller). Types and parameters are tsc's to check.
import { describe, expect, it } from "vitest"
import * as data from "./data"
import * as nav from "./nav"
import * as pinUI from "./pin-ui"
import * as route from "./route"
import * as saved from "./saved"

const NAV_SHIMS = [
   "feedLeft",
   "feedRight",
   "lanePeek",
   "laneChronOrdered",
   "filterFeeds",
   "unreadCounts",
   "tagUnreadFromCounts",
   "isRowUnread",
   "getSeenMap",
   "publishSeen",
   "pruneSeen",
   "markAllRead",
   "markUnreadFrom",
   "pendingFrontierUndo",
   "frontierUndoSize",
   "markFrontierUndoOffered",
   "undoFrontierMove",
   "clearFrontierUndo",
   "bumpFrontierEpoch",
   "searchAvailable",
   "searchCard",
   "watchLaneCount",
   "resolveMountToken",
   "parseHashMount",
]

describe("the strangler's compat surface is gone (design §7.8, §11)", () => {
   it("nav exports none of the compat shims", () => {
      expect(NAV_SHIMS.filter((name) => name in nav)).toEqual([])
   })

   it("nav keeps isStaleLanding (5f-b), applyFilter (5f-a), the pager's neighbours and the marks", () => {
      for (const name of [
         "isStaleLanding",
         "applyFilter",
         "neighborOlder",
         "neighborNewer",
         "markRead",
         "markCurrentUnread",
         "canMarkLaneRead",
         "markLaneRead",
         "searchNote",
         "searchShort",
         "searchTruncated",
      ])
         expect([name, typeof (nav as Record<string, unknown>)[name]]).toEqual([name, "function"])
   })

   it("the facade has no activeStore, saved no isSavedIn, route no parseHashMount (RDR-23)", () => {
      expect(["activeStore" in data, "isSavedIn" in saved, "parseHashMount" in route]).toEqual([false, false, false])
   })

   it("pin-ui exports the saved-asset pinning alone (D34; 5i-e's inert exports are gone)", () => {
      expect(Object.keys(pinUI).sort()).toEqual(["initSavedAssets"])
   })
})

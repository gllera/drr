// pin-ui.ts — the page half of the service worker's pin protocol: the ★-Saved
// asset pinning (D34) and the storage-persistence request it earns.
//
// drr's worker keeps a reduced, asset-only PINNED bucket for the assets of
// ★ Saved articles, exempt from its 500-entry asset bound (D34). This module
// fills and drains it: a save made on this device pins the article's
// self-hosted media, an un-save releases what no other saved article still
// shows, and the registry (pin.ts) remembers which keys each saved article
// pinned. The worker resolves each posted name against `base` and keeps only
// this origin's /assets/<key> (sw-policy pinUrls); it never replies.
//
// srr's filter pins ("Download for offline") are gone with the static packs
// they cached (spec §5.5). The registry's foreign scopes — srr's filter pins and
// `~saved:<id>` scopes, and every other instance's ★ Saved scopes — are released
// by the boot and by every instance change (sweepForeignScopes, 5i-m).
import { PACK_BASE } from "./base"
import * as data from "./data"
import * as model from "./model"
import { listPins, pinFilter, unpinFilter } from "./pin"
import { extractAssetKeys } from "./sanitize"
import { isSaved, SAVED_TOKEN } from "./saved"
import { onChange } from "./signals"

// Drop one pin scope from the registry and return the names that are now
// genuinely unreferenced. The subtraction is the point: an asset two saved
// articles both show must NOT be deleted while the other still needs it.
function dropPinScope(key: string): string[] {
   const pins = listPins()
   const names = pins.get(key)?.names ?? []
   const stillNeeded = new Set<string>()
   for (const [k, entry] of pins) if (k !== key) for (const n of entry.names) stillNeeded.add(n)
   unpinFilter(key)
   return names.filter((n) => !stillNeeded.has(n))
}

// PWA2 — ask the browser to make this origin's storage persistent, the first
// time the user does something that means "keep these bytes".
//
// The worker's PINNED bucket is exempt from drr's OWN eviction, which is all
// the eviction drr controls: under storage pressure the browser can still evict
// the whole origin, taking every saved article's media with it. One call
// converts the pinning from best-effort to durable, and it is a save that earns
// it — asking on boot would be a prompt for something the user has not asked
// for yet. Fire-and-forget: a refusal (or a browser with no such API) leaves
// today's behaviour exactly as it was.
let persistenceAsked = false

function requestPersistentStorage(): void {
   if (persistenceAsked) return
   persistenceAsked = true
   void navigator.storage
      ?.persist?.()
      .then((granted) => console.info(granted ? "storage: persistent" : "storage: best-effort (not granted)"))
      .catch(() => {})
}

// FMT2a — a ★-saved article's self-hosted media, pinned for as long as it is
// saved. Its text survives offline in the worker's articles cache, where ★ Saved
// is exempt from the bound (spec §5.4); its images and video do not, because
// expiry deletes the assets/ objects once the feed's retention window passes and
// the worker's asset bound evicts them. So the device that saved it pins them.
//
// One registry scope per saved article, so releasing one never touches an asset
// another saved article still shows. The scope names the instance as well as
// the id (RDR-30): after a re-import or a restored drr.db the same id names
// another article, and a scope keyed by the id alone would be taken over by
// that article's save, leaving the old one's names pinned with nothing left to
// release them. A gone instance's scopes stay registered — their names still
// count as needed — until the next sweep (sweepForeignScopes, below).
function savedPinKey(inst: string, id: number): string {
   return `${SAVED_TOKEN}:${inst}:${id}`
}

async function syncSavedAssets(id: number, saved: boolean): Promise<void> {
   const controller = navigator.serviceWorker?.controller
   if (!controller) return // dev / harness / insecure context — the SW is inert
   // An id names an article of ONE instance (RDR-30): note the one the toggle
   // was made under, before the load's await.
   const inst = data.instance()
   const key = savedPinKey(inst, id)
   // drr has one store, served at the page's root (RDR-18): every name resolves
   // against PACK_BASE.
   const base = PACK_BASE.href
   if (!saved) {
      const toDelete = dropPinScope(key)
      if (toDelete.length) controller.postMessage({ type: "unpin", names: toDelete, base })
      return
   }
   // Warm for the article on screen; one request when the save came from a
   // list row instead.
   const article = await data.loadArticle(id)
   // Re-check, after the await:
   //  - the instance: a re-import or a restored drr.db in between means the id
   //    now names another article, whose media this save never asked for;
   //  - the set: the un-save path is SYNCHRONOUS, so a star tapped twice over a
   //    cold article runs it to completion inside this await and finds no
   //    registry entry to release yet. Pinning after that would leave an
   //    un-saved article's media in PINNED — a bucket the asset bound never
   //    touches and only a matching unpin clears — with a registry entry that
   //    also makes those names read as "still needed" when another saved
   //    article's scope is released.
   if (data.instance() !== inst || !isSaved(id)) return
   const names = extractAssetKeys(article.c)
   if (names.length === 0) return
   pinFilter(key, names)
   controller.postMessage({ type: "pin", names, base })
   requestPersistentStorage()
}

// The scopes this device keeps: the ★ Saved scopes of the live instance.
// Every other scope is foreign: it names assets no live save asked for — a gone
// instance's scopes (savedPinKey registers them and never releases them), srr's
// `~saved:<id>` scopes and its filter pins (5i-m).
function isLiveScope(key: string, inst: string): boolean {
   return key.startsWith(`${SAVED_TOKEN}:${inst}:`)
}

// Release the registry's foreign scopes, one at a time through dropPinScope's
// subtraction, so a name a live scope still shows stays pinned and a name only
// foreign scopes share is released by the last of them. Only with a worker to
// tell: a scope dropped without its unpin would strand its names in PINNED for
// good, so with no controller the sweep waits for a later boot. And only once
// boot has installed an instance ("" before it).
function sweepForeignScopes(inst: string): void {
   const controller = navigator.serviceWorker?.controller
   if (!controller || inst === "") return
   const names = new Set<string>()
   for (const key of listPins().keys()) if (!isLiveScope(key, inst)) for (const n of dropPinScope(key)) names.add(n)
   if (names.size) controller.postMessage({ type: "unpin", names: [...names], base: PACK_BASE.href })
}

// Release the live scopes whose article left the saved set without a
// toggle made here: an un-save made on another device arrives as an adopted
// state (or a queued op replayed over it), which never writes savedToggle, so
// its pins would otherwise live as long as the instance. Only a LEAVER is
// released: a save made elsewhere pins nothing (no registry entry, no loop).
// Before boot has installed an instance ("") there is nothing to compare.
function releaseUnsaved(inst: string, saved: readonly number[]): void {
   const controller = navigator.serviceWorker?.controller
   if (!controller || inst === "") return
   const prefix = `${SAVED_TOKEN}:${inst}:`
   const live = new Set(saved)
   const names = new Set<string>()
   for (const key of listPins().keys()) {
      if (!key.startsWith(prefix)) continue
      if (!live.has(Number(key.slice(prefix.length)))) for (const n of dropPinScope(key)) names.add(n)
   }
   if (names.size) controller.postMessage({ type: "unpin", names: [...names], base: PACK_BASE.href })
}

// FMT2a as a response to the ★ toggle (model.savedToggle, written only by
// saved.toggleSaved): the article that joined the set gets its assets pinned,
// one that left gets them released. Every save and un-save — the reader's star,
// a row's star, a row swipe — is that one write, so this one subscription
// answers them all. It is a response to a WRITE made here, not a projection of
// the set: a state adopted from the server (a save made on another device),
// another tab's write and the boot publish replace the whole set and pin
// nothing — they never touch this atom, so there is no set diff to suppress.
// (The atom's `chron` field carries the article id.) app.ts calls this once
// data.init has installed the instance, so the boot's sweep runs here; every
// later instance change (a re-import, a restored drr.db) sweeps again, against
// the new instance.
export function initSavedAssets(): () => void {
   sweepForeignScopes(data.instance())
   const stopSweep = onChange(
      () => model.instance(),
      (inst) => sweepForeignScopes(inst),
   )
   const stopUnsaved = onChange(
      () => [model.instance(), model.saved()] as const,
      // An instance change is the sweep's (the set it was adopted with is the
      // new instance's, and an id names another article): only a set that
      // changed under the SAME instance releases.
      ([inst, saved], [prevInst]) => {
         if (inst === prevInst) releaseUnsaved(inst, saved)
      },
      (a, b) => a[0] === b[0] && a[1] === b[1],
   )
   const stopToggle = onChange(
      () => model.savedToggle(),
      (t) => {
         // Failures are silent: a save must never fail on account of an optional cache write.
         if (t) void syncSavedAssets(t.chron, t.on).catch(() => {})
      },
   )
   return () => {
      stopSweep()
      stopUnsaved()
      stopToggle()
   }
}

// player/persist.ts — the `srr-player` localStorage blob: writing it, clearing
// it, and reading it back VALIDATED (it is untrusted input on a path that ends
// in a src the browser will fetch). Which episode to claim from it is the
// engine's business (engine.ts restorePersisted); this module only speaks the
// shape.
import { PACK_BASE } from "../base"
import * as data from "../data"
import { routeContentUrl } from "../fmt"
import { HOME_MID, playerStateKey } from "../keys"
import { lsJson, lsSet } from "../storage"
import { arrayEqual, diffed } from "../signals"
import { active, cursor, entryKey, mediaKind, QUEUE_MAX, queue, RATES, ratePref, type QueueEntry } from "./state"

// What survives a reload. `src`/`kind`/`title`/`feedId` ride along so the player
// can render at boot with ZERO pack fetches, preserving the reader's O(1) boot.
// A blob may be active-only (pre-playlist builds wrote just that), active+queue,
// or queue-only (`{queue}` with no src field at all) — restore treats the two
// halves independently. drr has one store and so one key — the home spelling,
// `srr-player` (step 5j collapses keys.ts's builder into a constant) — and the
// blob names the instance (`i`) its entries belong to, since an id is only
// unique within one (RDR-30). Its entries drop `mid`: `i` is theirs.
const PLAYER_KEY = playerStateKey(HOME_MID)
type SavedEntry = Omit<QueueEntry, "mid">
interface Persisted extends SavedEntry {
   i: string
   time: number
   rate: number
   queue?: SavedEntry[]
   // The current entry's position in `queue` while nothing plays (the READY
   // state); with an episode playing, the head's own `chron`/`index` name it.
   c?: number
}

// timeupdate fires ~4x/second; persisting that often would write ~14k times an
// hour for a value nobody reads until the next boot.
const SAVE_INTERVAL_MS = 5000
let lastSave = 0

export function save(): void {
   const a = active()
   // The blob records the RESIDENT instance (RDR-30): its entries are the ones
   // whose ids name articles here. An episode or an entry of another instance
   // — one an instance change left in the bar — stays in-memory only, never the
   // blob's head: a reload would restore the resident queue, and the title
   // button drops the foreign rest. Before boot has installed a state there is
   // no instance to record, so nothing is written.
   const inst = data.instance()
   if (inst === "") return
   const mine = queue().filter((e) => e.mid === inst)
   const qlist = mine.map((e) => ({
      chron: e.chron,
      index: e.index,
      src: e.src,
      kind: e.kind,
      title: e.title,
      feedId: e.feedId,
   }))
   const c = mine.findIndex((e) => entryKey(e) === cursor())
   let head: Omit<Persisted, "queue" | "i"> | null = null
   if (a && a.mid === inst) {
      const m = a.media
      head = {
         chron: a.chron,
         index: a.index,
         time: m.currentTime,
         rate: m.playbackRate,
         src: m.getAttribute("src") ?? "",
         kind: mediaKind(m),
         title: a.title,
         feedId: a.feedId,
      }
      // A position of 0 is indistinguishable from "never played", and `src` is
      // what makes the entry restorable at all.
      if (!head.src || head.time <= 0) head = null
   }
   if (!head && !qlist.length) return clearSaved()
   const state = {
      i: inst,
      ...(head ?? {}),
      ...(qlist.length ? { queue: qlist } : {}),
      ...(!head && c >= 0 ? { c } : {}),
   }
   // A full or blocked localStorage must never break playback — lsSet swallows.
   lsSet(PLAYER_KEY, JSON.stringify(state))
   lastSave = Date.now()
}

// The rate-limited save a timeupdate asks for — a throttle, not a projection,
// which is why it is a call and not the persist effect.
export function saveSoon(): void {
   if (Date.now() - lastSave >= SAVE_INTERVAL_MS) save()
}

// Writes made inside quietly() persist nothing: the boot restore, whose claim
// has no position yet (metadata still loading reads as time 0, which save()
// treats as "never played" and would drop the episode from the blob).
let quiet = 0
export function quietly(fn: () => void): void {
   quiet++
   try {
      fn()
   } finally {
      quiet--
   }
}

// The persist effect: the blob follows the STATE it records — the queue and the
// speed. Not the first run (that is the empty boot state — persisting it would
// wipe the blob before restorePersisted reads it), and not a claim on its own
// (see quietly). The POSITION is event-driven instead: engine.ts saves on every
// play/pause event (the moment worth capturing) and saveSoon throttles the
// timeupdates between — moments, not a projection of state.
export function watchPersist(): () => void {
   return diffed(
      () => [queue(), cursor(), ratePref()] as const,
      () => {
         if (!quiet) save()
      },
      { equals: arrayEqual },
   )
}

export function clearSaved(): void {
   lsSet(PLAYER_KEY, null)
}

// The persisted `src` comes back from localStorage, which makes it UNTRUSTED
// input on a path that ends in an assignment the browser will fetch. It gets the
// same treatment article content gets in fmt.ts, by the same function
// (routeContentUrl): an http(s) src on the page's server — drr's one store —
// must be exactly base + an asset key — which is also what save() persists from a
// rendered element — a third-party one is whatever the feed carried, the same
// trust level as any <audio src> the sanitizer already lets through, and
// nothing else plays (no javascript:/data:/vbscript:/file:, no other scheme).
//
// The rule is fmt's rather than restated here, because a restatement had already
// drifted on the case that matters: it skipped a protocol-relative "//host" and
// returned a foreign origin verbatim. That is the kind of shape this function
// exists to catch, since its input is the untrusted srr-player localStorage blob.
export function safeSrc(raw: string, base: URL): string | null {
   const r = routeContentUrl(raw, base)
   return r.kind === "asset" || r.kind === "external" ? r.href : null
}

// The restorable halves of the blob, every field validated against PACK_BASE.
// `head` is the interrupted episode (null when there is none worth offering
// back); `queue` is the entries that survived validation, capped. A blob written
// under another instance than `instance` restores nothing — both halves come
// back empty, and restore clears it (RDR-30).
export interface SavedState {
   queue: QueueEntry[] | null
   // The READY cursor's index into `queue` (only meaningful without a head).
   cursor: number | null
   head: (SavedEntry & { time: number; rate: number | null }) | null
}

export function readSaved(instance: string): SavedState | null {
   const saved = lsJson(PLAYER_KEY) as Persisted | undefined
   if (!saved || typeof saved !== "object") return null
   if (saved.i !== instance) return { queue: null, head: null, cursor: null }
   const q = Array.isArray(saved.queue)
      ? saved.queue
           .filter(
              (e) =>
                 !!e &&
                 typeof e.src === "string" &&
                 safeSrc(e.src, PACK_BASE) !== null &&
                 typeof e.chron === "number" &&
                 e.chron >= 0 &&
                 typeof e.index === "number" &&
                 e.index >= 0 &&
                 (e.kind === "audio" || e.kind === "video"),
           )
           .slice(0, QUEUE_MAX)
           .map((e) => ({
              mid: instance,
              chron: e.chron,
              index: e.index,
              src: e.src,
              kind: e.kind,
              title: typeof e.title === "string" ? e.title : "",
              feedId: typeof e.feedId === "number" ? e.feedId : 0,
           }))
      : null
   const src = typeof saved.src === "string" ? safeSrc(saved.src, PACK_BASE) : null
   const head =
      src && saved.chron >= 0 && saved.time > 0
         ? {
              src,
              chron: saved.chron,
              index: typeof saved.index === "number" ? saved.index : 0,
              time: saved.time,
              rate: RATES.includes(saved.rate) ? saved.rate : null,
              kind: saved.kind === "video" ? ("video" as const) : ("audio" as const),
              title: typeof saved.title === "string" ? saved.title : "",
              feedId: typeof saved.feedId === "number" ? saved.feedId : 0,
           }
         : null
   const cur = typeof saved.c === "number" && Number.isInteger(saved.c) && saved.c >= 0 ? saved.c : null
   return { queue: q, head, cursor: cur }
}

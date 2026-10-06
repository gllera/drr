// Pin registry — localStorage map of scope key → {names, ts}: which asset keys
// each ★-Saved article's scope pinned in the service worker's PINNED bucket
// (pin-ui.ts, D34). One registry, under PINS_KEY: drr has one store per origin
// (spec §2.5). Tolerant: any parse error yields an empty registry rather than
// throwing.

import { PINS_KEY } from "./keys"
import { lsJson, lsSet } from "./storage"

export interface PinEntry {
   names: string[]
   ts: number
}

function loadRegistry(): Map<string, PinEntry> {
   const obj = lsJson(PINS_KEY)
   const map = new Map<string, PinEntry>()
   if (typeof obj !== "object" || obj === null || Array.isArray(obj)) return map
   for (const [k, v] of Object.entries(obj as Record<string, unknown>)) {
      if (
         typeof v === "object" &&
         v !== null &&
         !Array.isArray(v) &&
         Array.isArray((v as Record<string, unknown>).names) &&
         typeof (v as Record<string, unknown>).ts === "number"
      ) {
         map.set(k, v as PinEntry)
      }
   }
   return map
}

// Best-effort: a quota error drops the write (lsSet swallows it).
function saveRegistry(map: Map<string, PinEntry>): void {
   lsSet(PINS_KEY, JSON.stringify(Object.fromEntries(map)))
}

export function pinFilter(key: string, names: string[]): void {
   const map = loadRegistry()
   map.set(key, { names, ts: Date.now() })
   saveRegistry(map)
}

export function unpinFilter(key: string): void {
   const map = loadRegistry()
   map.delete(key)
   saveRegistry(map)
}

export function listPins(): Map<string, PinEntry> {
   return loadRegistry()
}

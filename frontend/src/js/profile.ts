// profile.ts — the backup: the device preferences, exported and restored.
//
// The BACKUP (exportPrefs / importPrefs, the Backup / Restore dialog) carries
// the device preferences only: srr-unread-only and srr-img-proxy. drr keeps the
// read state and ★ Saved on the server (spec §5.2), so there is nothing else on
// a device worth carrying to another one (step-5 design §8.2). srr's v1/v2
// profile blob — seen, saved, their stamps and the mount table — went with
// sync.ts; importPrefs still takes an srr file for its preferences.
//
// This module reads/writes localStorage directly via keys.ts (a side-effect-free
// constants module) rather than importing nav.ts or sanitize.ts, which keeps it
// unit-testable without a running server.

import { IMG_PROXY_KEY, UNREAD_ONLY_KEY } from "./keys"
import * as model from "./model"
import { lsGet, lsSet } from "./storage"
import { isValidHttpish, normalizeHttpish } from "./urlish"

// ── The backup: preferences only ──────────────────────────────────────────────
// v3, so an srr build's restore refuses it instead of misreading it, and so a
// drr restore can tell its own file from an srr one.
export const PREFS_VERSION = 3

export function exportPrefs(): string {
   return JSON.stringify({
      v: PREFS_VERSION,
      unreadOnly: lsGet(UNREAD_ONLY_KEY) === "1",
      imgProxy: lsGet(IMG_PROXY_KEY),
   })
}

// Restore a backup's preferences: this file (v3), or an srr backup (v1/v2),
// whose read state and saved set are ignored. Nothing is written unless the
// blob validates. Announced through model.profileRev, which nav follows (a
// restored unread-only flips the lane).
export function importPrefs(json: string): { ok: boolean; error?: string } {
   let blob: unknown
   try {
      blob = JSON.parse(json)
   } catch {
      return { ok: false, error: "Invalid JSON" }
   }
   if (typeof blob !== "object" || blob === null || Array.isArray(blob)) {
      return { ok: false, error: "Expected a JSON object" }
   }
   const obj = blob as Record<string, unknown>
   if (obj["v"] !== 1 && obj["v"] !== 2 && obj["v"] !== PREFS_VERSION) {
      return { ok: false, error: `Unsupported backup version: ${obj["v"]}` }
   }
   applyPrefs(obj)
   model.profileRev.update((n) => n + 1)
   return { ok: true }
}

// The two preferences, each validated on its own: a bad value is skipped and
// the other still applies.
function applyPrefs(obj: Record<string, unknown>): void {
   try {
      if (typeof obj["unreadOnly"] === "boolean") {
         // Store the off state explicitly ("0"), not by clearing the key — an
         // absent key is the first-run unread-only default (app.ts), so a
         // restored "off" must persist as "0" to override it.
         lsSet(UNREAD_ONLY_KEY, obj["unreadOnly"] ? "1" : "0")
      }
   } catch {}
   try {
      // The urlish helpers, not sanitize.ts's proxy wrappers: importing sanitize.ts
      // pulls base.ts's module-load side effect and would break this module's
      // unit-testability. trailingSlash=true — an imported proxy value is a
      // prefix, same rule as the settings UI.
      const proxy = obj["imgProxy"]
      if (typeof proxy === "string" && isValidHttpish(proxy)) {
         lsSet(IMG_PROXY_KEY, normalizeHttpish(proxy, true))
      }
   } catch {}
}

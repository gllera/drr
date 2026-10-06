// model.ts — every piece of state a surface derives from, as signals
// (docs/superpowers/specs/2026-09-15-frontend-state-store-design.md). ATOMS
// ONLY: no logic, and no import of data/nav/seen or any surface — those modules
// WRITE into this one, each writing only the atoms it owns. The ownership table
// is docs/superpowers/plans/2026-09-15-frontend-architecture-trio-index.md §3
// (and frontend/docs/ARCHITECTURE.md), enforced by model.test.ts: always write
// through `import * as model from "./model"` as `model.<atom>.set(…)`.
import { HOME_MID } from "./keys"
import { arrayEqual, shallowEqual, signal } from "./signals"

export interface Cursor {
   chron: number
   feedId: number
}

// The settings footer's sync readout; sync.ts re-exports it as SyncState.
export interface SyncStatus {
   on: boolean
   okAt: number
   error: string
}

export type Focus = "list" | "reader"

// ── What is on screen ─────────────────────────────────────────────────────────
export const cursor = signal<Cursor>({ chron: -1, feedId: -1 }, (a, b) => a.chron === b.chron && a.feedId === b.feedId)
// Bumped once per landing nav commits (resolve/resolveNoMatch), inside the
// landing's own batch — a list command's cursor seed and nav.select are not
// landings. effects.ts records the chrome inputs a landing committed off it.
export const landed = signal(0)
// The lane's identity; nav derives its membership.
export const laneTokens = signal<readonly string[]>([], arrayEqual)
export const unreadOnly = signal(false)
export const activeMid = signal<string>(HOME_MID)

// ── Device state (the VALUE after each write; localStorage stays the store) ────
export const seen = signal<Readonly<Record<string, number>>>({}, shallowEqual)
export const saved = signal<readonly number[]>([], arrayEqual) // insertion order, as srr-saved stores it
// The last ★ toggle made on THIS device (saved.toggleSaved): the one kind of
// saved-set write pin-ui pins. A publish that replaces the set wholesale (boot,
// a store switch, a profile merge, another tab) never writes it.
export const savedToggle = signal<{ chron: number; on: boolean } | null>(null)
// Bumped only by a filter-scoped bulk frontier move (D1) — never by ordinary reading.
export const frontierEpoch = signal(0)
// Bumped by a profile merge that changed local state / moved the mount table (S14).
export const profileRev = signal(0)
export const profileMountsRev = signal(0)

// ── The store ─────────────────────────────────────────────────────────────────
// Bumped after nav and search reconciled to an adopted snapshot (D2).
export const snapshot = signal(0)
export const storeGrown = signal(0)
export const mountsRev = signal(0)

// ── Layout inputs (wired by the Layout plan) ──────────────────────────────────
export const split = signal(false)
export const focus = signal<Focus>("list")
export const paneHidden = signal(false)
export const readerPainted = signal(false)
// A command that ends in a surface paint is in flight (D3, S16).
export const rendering = signal(false)
// split.ts's print-time value for body.srr-split (Chrome re-evaluates the split
// breakpoint against the page box while printing): the class follows this while
// it is set, and the screen-truth model.split otherwise. null = not printing;
// cleared when printing ends (afterprint, or any crossing delivered outside
// print media). A VALUE rather than a flag, so layout.ts stays the one writer
// of the class and a write to any other layout input mid-print re-stamps it
// from here rather than from model.split.
export const printSplit = signal<boolean | null>(null)

// ── The read API's client core (step-5 design §8.4) ───────────────────────────
// All six are added in one commit so no later lane edits this file for them.
// The /api/state instance the resident state belongs to; "" until boot installs one.
export const instance = signal("")
// Bumped whenever state.ts adopts a state or applies counts, saved, health or fetched_at.
export const stateRev = signal(0)
// Bumped on every change of readstate.ts's read-flag overlay.
export const readRev = signal(0)
// Bumped whenever a lane window absorbs a page (nav/window.ts).
export const windowRev = signal(0)
// Bumped by every explicit lane entry (nav.ts); a view's identity includes it.
export const laneEpoch = signal(0)
// Set by api.ts when a response proves the session expired (app.ts prompts a reload).
export const sessionExpired = signal(false)

// ── Status the settings footer reads ──────────────────────────────────────────
export const syncStatus = signal<SyncStatus>({ on: false, okAt: 0, error: "" }, shallowEqual)
export const refreshError = signal("")

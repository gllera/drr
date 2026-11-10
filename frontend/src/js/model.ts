// model.ts — every piece of state a surface derives from, as signals
// (docs/superpowers/specs/2026-09-15-frontend-state-store-design.md). ATOMS
// ONLY: no logic, and no import of data/nav/state or any surface — those
// modules WRITE into this one, each writing only the atoms it owns. The
// ownership table is model.test.ts's OWNERS (step-5 design §8.4), which
// enforces it: always write through `import * as model from "./model"` as
// `model.<atom>.set(…)`.
import { arrayEqual, signal } from "./signals"

export interface Cursor {
   chron: number
   feedId: number
}

export type Focus = "list" | "reader"

// ── What is on screen ─────────────────────────────────────────────────────────
export const cursor = signal<Cursor>({ chron: -1, feedId: -1 }, (a, b) => a.chron === b.chron && a.feedId === b.feedId)
// The lane's identity; nav derives its membership.
export const laneTokens = signal<readonly string[]>([], arrayEqual)
export const unreadOnly = signal(false)
// The device's category mode (nav.ts, D136): the lane sheet and the
// rotation list the category tree instead of tags and feeds.
export const categoryMode = signal(false)
// The device's relevance threshold as stored, 0..3 (nav.ts, D189):
// the lowest tier the lanes show. It is in effect only while the state has a
// profile (readstate.threshold); 0 shows every article.
export const minTier = signal(0)

// ── ★ Saved ───────────────────────────────────────────────────────────────────
// The saved list in save order: the state's, with this device's queued ops
// replayed on top (saved.ts publishSaved, step-5 design §5.4).
export const saved = signal<readonly number[]>([], arrayEqual)
// The last ★ toggle made on THIS device (saved.toggleSaved): the one kind of
// saved-set write pin-ui pins. A publish that replaces the set wholesale (boot,
// an adopted state, another tab's write) never writes it.
export const savedToggle = signal<{ chron: number; on: boolean } | null>(null)

// ── The store ─────────────────────────────────────────────────────────────────
// Bumped after nav and search reconciled to an adopted snapshot (D2).
export const snapshot = signal(0)
export const storeGrown = signal(0)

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
// Bumped by every explicit lane entry (nav.ts), and by a category lane's reopen
// on a cgen move (D136); a view's identity includes it.
export const laneEpoch = signal(0)
// Bumped when the active lane's view has opened (nav.ts): nav.view() answers
// from it from then on, where an entry left a view over nothing. The page the
// open absorbed moved windowRev before nav held the view, so the synchronous
// readers of nav.view() (the readerChrome effect) re-run off this (D126).
export const viewOpened = signal(0)
// Set by api.ts when a response proves the session expired (app.ts prompts a reload).
export const sessionExpired = signal(false)

// ── Status the settings footer reads ──────────────────────────────────────────
export const refreshError = signal("")
// The message of a newer API version a poll met ("" = none); app.ts shows the boot's Reload
// prompt on it (D88, operator decision 2026-10-20).
export const readerOutdated = signal("")

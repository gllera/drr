// manage/health.ts — the store's own heartbeat (admin's Feeds-tab pulse,
// now the store card's alarm: Part B plan, call 2). Pure: the clock is a
// parameter, so the grade is testable at any age.

import { relTime } from "./kit"

// How old the store-wide fetched_at may get before the alarm. The fetch loop
// normally cycles every few minutes, so hours of silence mean the loop itself
// is down.
export const PULSE_AMBER_S = 6 * 3600
export const PULSE_RED_S = 24 * 3600

export type Pulse = "ok" | "amber" | "red"

// storePulse grades the age of the last committed fetch. A never-fetched
// store with feeds is red (the loop has never run); an empty store is silent.
export function storePulse(fetchedAt: number, feedCount: number, nowSec = Date.now() / 1000): Pulse {
   if (!fetchedAt) return feedCount > 0 ? "red" : "ok"
   const age = nowSec - fetchedAt
   return age >= PULSE_RED_S ? "red" : age >= PULSE_AMBER_S ? "amber" : "ok"
}

// The alarm's sentence, admin's pulse strip's.
export function pulseMessage(fetchedAt: number, nowSec = Date.now() / 1000): string {
   return fetchedAt
      ? `last fetch ${relTime(fetchedAt, nowSec)} — fetch loop may be down`
      : "store never fetched — fetch loop may be down"
}

// manage/health.ts: the store-pulse grade admin's Feeds tab raised, now the
// store card's alarm (Part B plan, call 2). Pure: the clock is a parameter.

import { describe, expect, it } from "vitest"
import { PULSE_AMBER_S, PULSE_RED_S, pulseMessage, storePulse } from "./health"

const NOW = 1_800_000_000

describe("storePulse", () => {
   it("a never-fetched store is red when it has feeds and ok when it is empty", () => {
      expect(storePulse(0, 3, NOW)).toBe("red")
      expect(storePulse(0, 0, NOW)).toBe("ok")
   })

   it("grades the age of the last fetch: 5 h ok, 7 h amber, 25 h red", () => {
      expect(storePulse(NOW - 5 * 3600, 1, NOW)).toBe("ok")
      expect(storePulse(NOW - 7 * 3600, 1, NOW)).toBe("amber")
      expect(storePulse(NOW - 25 * 3600, 1, NOW)).toBe("red")
   })

   it("turns at exactly the thresholds", () => {
      expect(PULSE_AMBER_S).toBe(6 * 3600)
      expect(PULSE_RED_S).toBe(24 * 3600)
      expect(storePulse(NOW - PULSE_AMBER_S + 1, 1, NOW)).toBe("ok")
      expect(storePulse(NOW - PULSE_AMBER_S, 1, NOW)).toBe("amber")
      expect(storePulse(NOW - PULSE_RED_S, 1, NOW)).toBe("red")
   })

   it("defaults the clock to now", () => {
      expect(storePulse(Math.floor(Date.now() / 1000), 1)).toBe("ok")
   })
})

describe("pulseMessage", () => {
   it("names a never-fetched store", () => {
      expect(pulseMessage(0, NOW)).toBe("store never fetched — fetch loop may be down")
   })

   it("names the age of the last fetch otherwise", () => {
      expect(pulseMessage(NOW - 7 * 3600, NOW)).toBe("last fetch 7h ago — fetch loop may be down")
      expect(pulseMessage(NOW - 3 * 86400, NOW)).toBe("last fetch 3d ago — fetch loop may be down")
   })
})

// tier.ts: the relevance tiers' names, labels, dots and bucket sums
// (D189). Tier 0 is skip, a value like any other; null is unscored.
import { describe, expect, it } from "vitest"
import { atOrAbove, effectiveThreshold, shownAt, thresholdLabel, TIER_NAMES, tierDots, tierLabel } from "./tier"

const dots = (t: number | null) => {
   const s = tierDots(t)
   return { s, all: s.querySelectorAll(":scope > i").length, on: s.querySelectorAll(":scope > i.on").length }
}

describe("tier names and labels", () => {
   it("names the four tiers skip..must and labels each for people", () => {
      expect(TIER_NAMES).toEqual(["skip", "maybe", "read", "must"])
      expect([0, 1, 2, 3].map(tierLabel)).toEqual(["Skip", "Maybe", "Worth reading", "Must read"])
   })

   it("names a threshold as the lane sheet's button and the lane capsule say it", () => {
      expect([0, 1, 2, 3].map(thresholdLabel)).toEqual([
         "Relevance: all articles",
         "Relevance: Maybe and above",
         "Relevance: Worth reading and above",
         "Relevance: Must read and above",
      ])
   })
})

describe("tierDots", () => {
   it("fills the first t of three dots and names the tier", () => {
      const { s, all, on } = dots(2)
      expect([s.tagName, s.className, s.hidden, all, on]).toEqual(["SPAN", "srr-tier", false, 3, 2])
      expect(s.getAttribute("aria-label")).toBe("Worth reading")
      expect(s.getAttribute("role")).toBe("img") // an aria-label on a bare span names nothing
      expect([...s.querySelectorAll("i")].map((i) => i.className)).toEqual(["on", "on", ""])
   })

   it("skip is three hollow dots, must three filled: tier 0 is a tier, not unscored", () => {
      expect([dots(0).all, dots(0).on, dots(0).s.hidden]).toEqual([3, 0, false])
      expect(dots(0).s.getAttribute("aria-label")).toBe("Skip")
      expect([dots(3).on, dots(1).on]).toEqual([3, 1])
   })

   it("an unscored card's dots are hidden, so a caller can append them blindly", () => {
      const { s, on } = dots(null)
      expect([s.className, s.hidden, on]).toEqual(["srr-tier", true, 0])
      expect(s.hasAttribute("aria-label")).toBe(false)
   })
})

describe("the threshold arithmetic", () => {
   it("atOrAbove sums the unread buckets [unscored, skip, maybe, read, must] at or above a threshold", () => {
      const ut = [2, 1, 1, 1, 1]
      expect([0, 1, 2, 3].map((t) => atOrAbove(ut, t))).toEqual([6, 3, 2, 1]) // 0 is every bucket, unscored too
      expect(atOrAbove(undefined, 2)).toBe(0) // a server without buckets
   })

   it("effectiveThreshold: the stored one while a profile is set, else 0 whatever is stored", () => {
      expect([0, 1, 2, 3].map((t) => effectiveThreshold(true, t))).toEqual([0, 1, 2, 3])
      expect([0, 1, 2, 3].map((t) => effectiveThreshold(false, t))).toEqual([0, 0, 0, 0])
   })

   it("shownAt: everything at 0; above it only a scored tier at or above it", () => {
      expect([shownAt(null, 0), shownAt(0, 0)]).toEqual([true, true])
      expect([shownAt(null, 1), shownAt(0, 1), shownAt(1, 1), shownAt(3, 2), shownAt(1, 2)]).toEqual([
         false,
         false,
         true,
         true,
         false,
      ])
   })
})

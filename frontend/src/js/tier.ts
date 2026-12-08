// tier.ts — the relevance tiers in the reader (D189): their names
// and labels, the three-dot glyph every surface shows a tier with, and the
// threshold arithmetic over the state's unread buckets. A tier is 0..3 (skip,
// maybe, read, must); null is unscored, never a tier, and tier 0 is a value:
// compare against null, never test a tier for truthiness. A threshold is
// 0..3 too, where 0 shows every article (unscored included) and 1..3 only the
// scored ones at or above it. A leaf: no import, so any surface can take it.

// The four tiers in order, as the wire and the CLI name them.
export const TIER_NAMES = ["skip", "maybe", "read", "must"] as const

// The highest tier, and the highest threshold.
export const TIER_MUST = TIER_NAMES.length - 1

// What a person reads for each tier: the dots' accessible name and the
// threshold button's level.
const LABELS = ["Skip", "Maybe", "Worth reading", "Must read"] as const

export function tierLabel(t: number): string {
   return LABELS[t] ?? ""
}

// What a threshold is called where the reader names it: the lane sheet's
// button and the lane capsule's accessible name.
export function thresholdLabel(t: number): string {
   return t > 0 ? `Relevance: ${tierLabel(t)} and above` : "Relevance: all articles"
}

// The glyph: three dots, the first `t` filled (skip three hollow, must three
// filled), named by the tier; the article's byline keeps the filled ones
// alone (article-view.paintMasthead). role=img, so the name belongs to the glyph (an
// aria-label on a bare span names nothing). An unscored card's glyph is
// hidden, so a caller appends it blindly.
export function tierDots(t: number | null): HTMLElement {
   const span = document.createElement("span")
   span.className = "srr-tier"
   for (let i = 0; i < TIER_MUST; i++) {
      const dot = document.createElement("i")
      if (t !== null && i < t) dot.className = "on"
      span.appendChild(dot)
   }
   if (t === null) span.hidden = true
   else {
      span.setAttribute("role", "img")
      span.setAttribute("aria-label", tierLabel(t))
   }
   return span
}

// The threshold in effect: the device's stored one while the state says a
// profile is set (rprof), else 0, whatever is stored. The one rule the
// badges (readstate.threshold) and the lane's re-entry (nav) both apply.
export function effectiveThreshold(rprof: boolean, stored: number): number {
   return rprof ? stored : 0
}

// Whether an article of tier `tier` shows under the threshold `min`.
export function shownAt(tier: number | null, min: number): boolean {
   return min === 0 || (tier !== null && tier >= min)
}

// The unread articles a threshold shows, from the state's buckets
// [unscored, skip, maybe, read, must]: every bucket at 0, the tiers at or
// above it otherwise. 0 for a server that sends no buckets.
export function atOrAbove(ut: readonly number[] | undefined, min: number): number {
   if (ut === undefined) return 0
   let n = 0
   for (let k = min === 0 ? 0 : min + 1; k < ut.length; k++) n += ut[k]
   return n
}

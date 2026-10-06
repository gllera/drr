// nav/make-lane.ts — the ONE place a token list becomes a lane (step-5 design
// §7.1): route.laneOf over the resident state's lanes (data.hasLane), so a dead
// feed, tag or rule falls back to all while a known feed or tag with no
// articles stays scoped to itself (its empty state).
import * as data from "../data"
import { laneOf } from "../route"
import { keyOf, type Lane } from "./lane"

export function makeLane(tokens: readonly string[]): Lane {
   const spec = laneOf(tokens, data.hasLane)
   // all — whether named, dead or a union — is spelled by no token at all.
   const canon = spec.kind === "ordered" && spec.token === "all" ? [] : [...tokens]
   return { tokens: canon, key: keyOf(canon), spec }
}

// Two lanes are the same lane when the hash spells them the same.
export function sameLane(a: Lane, b: Lane): boolean {
   return a.tokens.length === b.tokens.length && a.tokens.every((t, i) => t === b.tokens[i])
}

// timing.ts — every bound app.ts's stuck-mutex reclaim depends on, in ONE leaf
// module, so the coupling is a test (timing.test.ts) rather than a comment
// (D35, RDR-03). A leaf: it imports nothing and no test mocks it, so app.ts and
// pager.ts read real values even where a test replaces ./data or ./nav.
// EDGE_MARGIN (5 cards) is not a time; it lives in nav/window.ts.

// One API request, armed over the request AND the body read (spec §5.1).
export const API_TIMEOUT_MS = 30_000
// The longest a first_unread list or a poll waits for the outbox to drain (D35).
export const DRAIN_WAIT_MS = 10_000
// One nav command's whole network chain: each request it makes is timed at
// min(API_TIMEOUT_MS, deadline − now) against this one budget.
export const LANDING_BUDGET_MS = 45_000
// app.ts's stale-mutex reclaim: a hold older than this is a wedged await, not
// live work, because every await a holder makes is bounded by the values above.
export const BUSY_STUCK_MS = 60_000
// The pager's parked-commit bound (pager.ts commitStep).
export const COMMIT_WAIT_MS = 15_000
// The outbox's idle trigger: one flush this long after the last record (spec §5.4).
export const IDLE_FLUSH_MS = 1_000

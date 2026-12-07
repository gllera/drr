// Shared vitest atoms, single-sourced so the layer configs don't copy-paste
// them. Each layer mergeConfig's its own include/timeouts on top.

// The build-time defines parcel/transformer-define.js substitutes, with fixed
// test values: DRR_VERSION is base.ts's VERSION (the About panel's reader version
// label). No define names a store any more (base.ts, D66-rdr-18).
export const buildDefines = { DRR_VERSION: JSON.stringify("test") }

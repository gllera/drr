// The localStorage/sessionStorage key-name hub, side-effect-free (no imports).
// Every persisted key lives here (finding ENG5): a literal elsewhere is a key
// no reader of this file knows exists.
//
// drr has one store per origin (spec §2.5), so every key is a plain constant.
// srr namespaced its device state per mounted store (`srr-seen@<mid>`); the
// three per-store keys that survive are the home store's spelling, which is
// what a single-store srr device always used (step-5 design §8.5). The surviving
// srr-* names keep their prefix (RDR-17); new keys take drr-.

// The ★ Saved asset-pin registry (pin.ts): which asset keys each saved
// article's scope pinned in the service worker's PINNED bucket (D34).
export const PINS_KEY = "srr-pins"
// RDR16 podcast mini-player: the persisted episode and playlist
// (player/persist.ts), stamped with the instance its ids belong to (RDR-30).
export const PLAYER_KEY = "srr-player"
// RDR9 picker favorites: the feed ids pinned into the filter picker's
// "★ Favorites" lane.
export const FAVORITES_KEY = "srr-favorites"

export const UNREAD_ONLY_KEY = "srr-unread-only"
export const IMG_PROXY_KEY = "srr-img-proxy"
// The device's one reading cursor (the surface hash). Moved here — ENG5.
export const HASH_KEY = "srr-hash"
// RDR16 podcast mini-player: the device's preferred playback rate.
export const PLAYER_RATE_KEY = "srr-player-rate"
// The version of the SHAPE of this device's stored state (finding ENG6) — the
// boot gate and its migration ladder live in schema.ts. It is not a property of
// any content but of the layout every key in this file describes.
export const SCHEMA_KEY = "srr-schema"
// Split-view (desktop) layout preferences: a pane width is a property of THIS
// SCREEN, so they are deliberately absent from the backup (profile.ts) —
// carrying a 27" monitor's 560px pane onto a laptop is a worse default than the
// clamp pane.ts applies on every read.
export const PANE_WIDTH_KEY = "srr-pane-w"
export const PANE_HIDDEN_KEY = "srr-pane-hidden"
// The reader's typography preferences (reading.ts). Outside the backup for the
// same reason as the pane width: text size and column width belong to this
// screen.
export const READING_KEY = "srr-reading"
// The read API's client core (step 5). The outbox's queue (outbox.ts), exactly
// spec §5.4's shape, and the last /api/state instance this device saw
// (state.ts), which lets boot send the landing list beside the state.
export const OUTBOX_KEY = "drr-outbox"
export const INSTANCE_KEY = "drr-instance"

// The localStorage/sessionStorage key-name hub, side-effect-free (no imports).
// Every persisted key lives here (finding ENG5): a literal elsewhere is a key
// no reader of this file knows exists.
//
// drr has one store per origin (spec §2.5), so every key is a plain constant.
// srr namespaced its device state per mounted store (`srr-seen@<mid>`); the
// two per-store keys that survive are the home store's spelling, which is
// what a single-store srr device always used (step-5 design §8.5). The surviving
// srr-* names keep their prefix (RDR-17); new keys take drr-.

// The ★ Saved asset-pin registry (pin.ts): which asset keys each saved
// article's scope pinned in the service worker's PINNED bucket (D34).
export const PINS_KEY = "srr-pins"
// RDR16 podcast mini-player: the persisted episode and playlist
// (player/persist.ts), stamped with the instance its ids belong to (RDR-30).
export const PLAYER_KEY = "srr-player"

export const UNREAD_ONLY_KEY = "srr-unread-only"
export const IMG_PROXY_KEY = "srr-img-proxy"
// The device's category mode (nav.ts): the lane sheet and the lane rotation list
// the category tree instead of tags and feeds ("1"/"0").
export const CATEGORY_MODE_KEY = "drr-category-mode"
// The device's relevance threshold (nav.ts, D189): "0".."3", the
// lowest tier the lanes show; 0 shows every article.
export const MIN_TIER_KEY = "drr-min-tier"
// The device's one reading cursor (the surface hash). Moved here — ENG5.
export const HASH_KEY = "srr-hash"
// RDR16 podcast mini-player: the device's preferred playback rate.
export const PLAYER_RATE_KEY = "srr-player-rate"
// Split-view (desktop) layout preferences: a pane width is a property of THIS
// SCREEN, and pane.ts clamps it to the screen on every read.
export const PANE_WIDTH_KEY = "srr-pane-w"
export const PANE_HIDDEN_KEY = "srr-pane-hidden"
// The reader's typography preferences (reading.ts): like the pane width, text
// size and column width belong to this screen.
export const READING_KEY = "srr-reading"
// The read API's client core (step 5). The outbox's queue (outbox.ts), exactly
// spec §5.4's shape, and the last /api/state instance this device saw
// (state.ts), which lets boot send the landing list beside the state.
export const OUTBOX_KEY = "drr-outbox"
export const INSTANCE_KEY = "drr-instance"
// The configuration editor's Tab (manage/config-keys.ts, D216): "focus" while Tab moves
// the focus out of the box (Ctrl+M switches it); absent while Tab indents.
export const CONFIG_TAB_KEY = "drr-config-tab"

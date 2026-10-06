// Pure request grammar the service worker's policy (sw-policy.ts) routes by.
// Kept out of sw.ts so it can be imported WITHOUT the worker global scope.
import { ASSET_KEY_SRC } from "./asset-key"

// Content-hash assets (the key grammar lives in the asset-key leaf). RE_ASSET
// matches a key at the END of a path; sw-policy.classify also requires the key
// to start it, because drr serves /assets/ at its root (RDR-18).
export const RE_ASSET = new RegExp(`/${ASSET_KEY_SRC}$`, "i")
export const RE_SHELL_HASHED = /\.[0-9a-f]{8,}\.(?:js|css)$/i // Parcel content-hashed bundles

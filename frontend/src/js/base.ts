// base.ts — the one store's root, and the build's version label.
//
// PACK_BASE is the URL every relative asset key in an article resolves
// against: the origin's root, where drr serve answers /assets/ beside the
// reader and the API (RDR-18; step-5 design §2.1). It comes from the page's
// own URL, never from the build, so no build environment and no stray
// `cdn-url:` in a config file can point a bundle's media at another origin
// (D66-rdr-18). Computed once at module load; sanitize.ts is the sanitizer's home
// and no neutral owner, which is why it lives here.
export const PACK_BASE = new URL("/", window.location.href)

// The build's version label (the settings-menu status footer + anything else that wants to
// name the running build): transformer-define.js inlines DRR_VERSION from the
// $VERSION env — `make build-fe`'s git describe, the tag in release.yml's build
// jobs — else "dev". Exported
// from base.ts because this is the one module the define transformer already
// covers (.parcelrc lists transformers per file).
export const VERSION = DRR_VERSION

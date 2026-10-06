// Boot smoke: assert the PRODUCTION bundle would actually boot — the gap that
// let a dead build pass `make verify` and ship.
//
// The build-time define transformer (parcel/transformer-define.js) must
// substitute SRR_CDN_URL and process.env.NODE_ENV with string literals in the
// emitted JS. Parcel 2.16.4 once silently dropped both (it tree-shook the
// side-effect-only runtime entry and left process.env un-inlined), so the
// deployed app threw "SRR_CDN_URL is not defined" / "process is not defined" on
// boot and never rendered — while lint, format, unit tests and `parcel build`
// all stayed green. This is the cheap, Chrome-free guard that closes that gap:
// if either bare token survives into the entry bundle, the boot is dead.
//
// We check only the bundle index.html actually loads (Parcel doesn't clean
// dist/, so orphaned bundles from earlier builds accumulate and must be
// ignored). Runs after build-fe (Makefile `smoke-fe`, in verify-fe); npm runs
// it in frontend/, so the build output is one level up at ../dist/drrf.
import { existsSync, readFileSync } from "node:fs"
import { join } from "node:path"

const DIST = join(process.cwd(), "..", "dist", "drrf")
const indexPath = join(DIST, "index.html")

let html
try {
   html = readFileSync(indexPath, "utf8")
} catch {
   console.error(`boot-smoke: no build output at ${indexPath} — run 'make build-fe' first`)
   process.exit(1)
}

// The .js bundles index.html loads via <script src=…> (quotes optional — Parcel
// minifies them away). Basenames only; checking just these skips stale orphans.
const refs = [...new Set([...html.matchAll(/\bsrc=["']?([^"'\s>]+\.js)/g)].map((m) => m[1].split("/").pop()))]
if (refs.length === 0) {
   console.error(`boot-smoke: ${indexPath} loads no .js bundle — build looks broken`)
   process.exit(1)
}

// Bare tokens that MUST have been replaced by literals at build time. Their
// survival means the define transformer didn't run on that asset.
const FORBIDDEN = [
   ["SRR_CDN_URL", "CDN base global was not inlined — boot throws ReferenceError"],
   ["SRR_VERSION", "version global was not inlined — the settings-menu footer throws ReferenceError"],
   ["process.env.NODE_ENV", "NODE_ENV was not inlined — boot throws 'process is not defined'"],
]

let failed = false
for (const ref of refs) {
   const file = join(DIST, ref)
   if (!existsSync(file)) {
      console.error(`boot-smoke: index.html loads ${ref}, but it is missing from the build`)
      failed = true
      continue
   }
   const code = readFileSync(file, "utf8")
   for (const [token, why] of FORBIDDEN) {
      if (code.includes(token)) {
         console.error(`boot-smoke: ${ref} still references \`${token}\` — ${why}`)
         failed = true
      }
   }
}

// The document-level referrer policy must survive into the built page: <video>
// has no referrerpolicy attribute (unlike <img>, handled in fmt.ts), so this
// meta is the only thing keeping the reader's origin out of media requests —
// video.twimg.com 403s any non-Twitter Referer (measured 2026-07-05), so
// losing the tag silently breaks X video playback while everything else stays
// green. Attr order/quoting tolerant: htmlnano may rewrite both.
const referrerMeta = [...html.matchAll(/<meta\b[^>]*>/g)].some(
   (m) => /\bname=["']?referrer\b/.test(m[0]) && /\bcontent=["']?no-referrer\b/.test(m[0]),
)
if (!referrerMeta) {
   console.error(
      'boot-smoke: index.html lost <meta name="referrer" content="no-referrer"> — cross-origin <video> (X/Twitter CDN) 403s on hotlink-protected hosts without it',
   )
   failed = true
}

// The boot request's preload (spec §5.1, "Boot"; step-5 design §11): exactly
// one <link rel=preload> for /api/state, as=fetch, WITH crossorigin. Without
// that attribute the preload is a no-cors request, which api.ts's cors fetch
// never reuses — the boot would pay for /api/state twice. No db.gz preload may
// survive: there has been no db.gz since step 2. Attribute order and quoting
// tolerant, like the referrer check: htmlnano may rewrite both.
const preloads = [...html.matchAll(/<link\b[^>]*>/g)].map((m) => m[0]).filter((t) => /\brel=["']?preload\b/.test(t))
const statePreloads = preloads.filter((t) => /\bhref=["']?\/api\/state(?=["'\s>])/.test(t))
if (
   statePreloads.length !== 1 ||
   !/\bas=["']?fetch\b/.test(statePreloads[0]) ||
   !/\bcrossorigin\b/.test(statePreloads[0])
) {
   console.error(
      `boot-smoke: index.html needs exactly one <link rel=preload href=/api/state as=fetch crossorigin>; found ${JSON.stringify(statePreloads)}`,
   )
   failed = true
}
if (preloads.some((t) => t.includes("db.gz"))) {
   console.error(
      "boot-smoke: index.html still preloads db.gz — the static store is gone; the boot request is /api/state",
   )
   failed = true
}

// The admin page ships in the same bundle (drr serve is API-only). It must be
// present and every bundle it loads must exist — a missing admin.html means the
// second Parcel build never ran or the first one's wipe took it.
const adminPath = join(DIST, "admin.html")
if (!existsSync(adminPath)) {
   console.error(`boot-smoke: no ${adminPath} — the admin build did not run`)
   failed = true
} else {
   const adminHtml = readFileSync(adminPath, "utf8")
   const adminRefs = [...adminHtml.matchAll(/\b(?:src|href)=["']?([^"'\s>]+\.(?:js|css))/g)].map((m) =>
      m[1].split("/").pop(),
   )
   if (adminRefs.length === 0) {
      console.error("boot-smoke: admin.html loads no bundle")
      failed = true
   }
   for (const ref of adminRefs) {
      if (!existsSync(join(DIST, ref))) {
         console.error(`boot-smoke: admin.html loads ${ref}, but it is missing from the build`)
         failed = true
      }
   }
   if (!/http-equiv=["']?Content-Security-Policy/i.test(adminHtml)) {
      console.error("boot-smoke: admin.html lost its CSP meta — it shares an origin with the reader and the API")
      failed = true
   }
}

if (failed) process.exit(1)
console.log(
   `boot-smoke: OK — ${refs.length} loaded bundle(s) inlined all build-time defines + referrer meta + /api/state preload present`,
)

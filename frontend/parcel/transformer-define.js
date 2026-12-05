const { Transformer } = require("@parcel/plugin")

// Build-time defines for the app's own source. Parcel 2.16.4 reliably does
// NEITHER of these here, so we substitute literals ourselves:
//
//  - DRR_VERSION → the build's version label: VERSION from the environment,
//    which `make build-fe` sets to the Makefile's VERSION (git describe, the
//    label the binary carries) and CI to the release tag (release.yml, both
//    build jobs); a bare `npm run build` says "dev".
//
//  - process.env.NODE_ENV → the build's NODE_ENV ("production" under
//    `parcel build`, "development" under `parcel serve`). Parcel leaves this
//    reference un-inlined, so it throws "process is not defined" at runtime —
//    which crashed app.ts right before its NODE_ENV-gated service-worker
//    registration, silently killing the whole offline/PWA path.
//
// No define names a store or a CDN: the reader's pack base is its own origin's
// root (base.ts, D66-rdr-18), so the build bakes in no URL at all.
const nodeEnv = process.env.NODE_ENV || "production"
const version = process.env.VERSION || "dev"

// One row per define, substituted in order. `replaceAll` with a STRING pattern
// is literal, so the dots in process.env.NODE_ENV match themselves.
const DEFINES = [
   ["DRR_VERSION", version],
   ["process.env.NODE_ENV", nodeEnv],
]

module.exports = new Transformer({
   async transform({ asset }) {
      let code = await asset.getCode()
      let changed = false
      for (const [name, value] of DEFINES) {
         if (!code.includes(name)) continue
         code = code.replaceAll(name, JSON.stringify(value))
         changed = true
      }
      if (changed) asset.setCode(code)
      return [asset]
   },
})

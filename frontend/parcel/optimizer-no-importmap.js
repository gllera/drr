const { Optimizer } = require("@parcel/plugin")

// Parcel 2.16's HTML packager writes an inline <script type="importmap"> into
// index.html whenever the targets support import.meta.resolve: one entry per
// JS bundle, keyed by bundle id (the service worker's, here). drr sets its own
// CSP, `script-src 'self'`, which forbids every inline script, an import map
// included: the browser refused it on every boot and logged a CSP violation.
// Nothing reads it: the bundle resolves the service worker by a RELATIVE
// specifier (import.meta.resolve("./sw.<hash>.js"), app.ts's
// `new URL("../sw.ts", import.meta.url)`), which needs no map, so the reader
// ran without it all along. This drops it, so the page holds no inline script
// and the CSP has nothing to refuse. e2e/boot-smoke.mjs fails a build whose
// index.html keeps an inline script, or whose bundle resolves a bare
// specifier that only a map could serve; boot.e2e.test.ts checks that a boot
// breaks no CSP rule.
const IMPORT_MAP = /<script\b[^>]*\btype=["']?importmap["']?[^>]*>[\s\S]*?<\/script>/gi

module.exports = new Optimizer({
   async optimize({ contents, bundle }) {
      if (bundle.type !== "html") return { contents }
      return { contents: contents.toString().replace(IMPORT_MAP, "") }
   },
})

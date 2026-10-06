// Dev-server only. Parcel's reporter-dev-server applies this file as connect
// middleware BEFORE its own request handler (`applyProxyTable(app)` then
// `app.use(finalHandler)`), so everything below runs in front of Parcel. Read
// ONLY by `parcel serve`; `parcel build` ignores it, so production output is
// unaffected.
//
// 1. drr serve's routes — /api/* and the self-hosted /assets/* (spec §3.6) —
//    are forwarded to a local `drr serve` (default 127.0.0.1:8089, override
//    with DRR_SERVE_ADDR; `make dev-fe DRR_DATA=<dir>` starts one). The Host
//    header is rewritten to the loopback address so serve's hostGuard accepts
//    it, exactly like the production reverse proxy. The dev bundle's base is
//    the page's own origin, so the reader's asset URLs land here too.
//
// 2. GET /design.json is the design harness's target file (design.ts), served
//    from $DRR_DESIGN_DIR — the fixture data dir the generator wrote it into
//    (`make design`). Without it the page gets a 404 and shows no curated
//    states, which is what design.ts expects of a missing file.
//
// 3. Parcel's dev server has no default document at the bare root: it serves
//    bundles by name, so `GET /` returns 403 while `/index.html` works. A
//    bare-root request is rewritten to `/index.html` in place (no redirect; the
//    URL stays http://localhost:1234/). Parcel reads req.originalUrl || req.url
//    when routing, so both are set.
const http = require("node:http")
const { readFile } = require("node:fs")
const { join } = require("node:path")

const API = process.env.DRR_SERVE_ADDR || "127.0.0.1:8089"
// API.split(":") breaks on an IPv6 literal ("[::1]:8089") and on a bare
// ":8089" (port-only, host defaulting to loopback) — split on the LAST colon
// instead, and strip the brackets an IPv6 host is wrapped in.
const splitAt = API.lastIndexOf(":")
let apiHost = splitAt === -1 ? API : API.slice(0, splitAt)
// No colon at all (host-only, e.g. a bare "127.0.0.1") means no port was
// given either — default it to 8089 rather than falling through to
// Number("") = 0, which would try to dial port 0.
const apiPort = splitAt === -1 ? "8089" : API.slice(splitAt + 1) || "8089"
apiHost = apiHost.replace(/^\[|\]$/g, "") || "127.0.0.1"
// serve's hostGuard accepts localhost/127.0.0.1/::1 with ANY port, so a
// loopback Host built from the parsed port always passes — unlike forwarding
// DRR_SERVE_ADDR's raw value, which for a port-only ":8089" would send the
// literal Host ":8089" and get rejected as non-loopback.
const proxyHost = `localhost:${apiPort}`

// The path prefixes drr serve answers (and Parcel never does: its bundles are
// flat files at the root).
const FORWARD = ["/api/", "/assets/"]
const DESIGN_DIR = process.env.DRR_DESIGN_DIR || ""

function forward(req, res) {
   const up = http.request(
      {
         host: apiHost,
         port: Number(apiPort),
         method: req.method,
         path: req.url,
         headers: { ...req.headers, host: proxyHost },
      },
      (r) => {
         res.writeHead(r.statusCode || 502, r.headers)
         // serve dying mid-response (e.g. restarted during a streamed
         // /api/fetch) must break the page's response, not leave it open.
         r.on("error", () => res.destroy())
         r.pipe(res)
      },
   )
   up.on("error", (e) => {
      if (res.headersSent) return res.destroy()
      res.statusCode = 502
      res.end(`dev proxy: no drr serve at ${API} (${e.message})`)
   })
   // A client disconnect (e.g. the admin page cancelling a streamed
   // /api/fetch) must cancel the upstream request too, or drr serve keeps
   // running the whole cycle it can no longer report on.
   res.on("close", () => up.destroy())
   req.pipe(up)
}

function designJson(res) {
   const notFound = (why) => {
      res.statusCode = 404
      res.setHeader("Content-Type", "text/plain; charset=utf-8")
      res.end(`dev proxy: no design.json (${why})`)
   }
   if (!DESIGN_DIR) return notFound("DRR_DESIGN_DIR is not set; `make design` sets it")
   readFile(join(DESIGN_DIR, "design.json"), (err, body) => {
      if (err) return notFound(err.code || err.message)
      res.setHeader("Content-Type", "application/json")
      res.setHeader("Cache-Control", "no-store")
      res.end(body)
   })
}

module.exports = function (app) {
   app.use((req, res, next) => {
      if (FORWARD.some((p) => req.url.startsWith(p))) return forward(req, res)
      if (req.url.split("?")[0] === "/design.json") return designJson(res)
      if (req.url === "/" || req.url === "") {
         req.url = "/index.html"
         req.originalUrl = "/index.html"
      }
      next()
   })
}

// @vitest-environment node
//
// frontend/.proxyrc.js — the dev server's front door (make dev-fe, make
// design). It is the only thing between the dev page and `drr serve`, so a
// route it fails to forward, or forwards with a Host serve's hostGuard
// refuses, breaks every image or every API call of a dev session while the
// production build stays green. Mounted here on a plain http server, in front
// of a recording upstream that stands in for serve.
import { mkdtempSync, rmSync, writeFileSync } from "node:fs"
import { createServer, type IncomingMessage, type Server, type ServerResponse } from "node:http"
import { createRequire } from "node:module"
import type { AddressInfo } from "node:net"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { afterAll, afterEach, beforeAll, describe, expect, it } from "vitest"

const require = createRequire(import.meta.url)
const PROXYRC = require.resolve("../.proxyrc.js")

type Middleware = (req: IncomingMessage, res: ServerResponse, next: () => void) => void

interface Seen {
   method: string
   url: string
   host: string
   body: string
}

const listen = (s: Server) =>
   new Promise<number>((rs) => s.listen(0, "127.0.0.1", () => rs((s.address() as AddressInfo).port)))
const close = (s: Server) =>
   new Promise<void>((rs) => {
      s.closeAllConnections()
      s.close(() => rs())
   })

// Load .proxyrc.js afresh under `env` (it reads its environment at load, as
// Parcel loads it once per dev-server start) and mount it on a server whose
// `next` stands for Parcel: it answers 299 with the URL it was handed.
async function mount(env: Record<string, string | undefined>): Promise<{ base: string; server: Server }> {
   const saved = {
      DRR_SERVE_ADDR: process.env.DRR_SERVE_ADDR,
      DRR_DESIGN_DIR: process.env.DRR_DESIGN_DIR,
   }
   for (const [k, v] of Object.entries(env)) {
      if (v === undefined) delete process.env[k]
      else process.env[k] = v
   }
   delete require.cache[PROXYRC]
   let mw: Middleware | undefined
   ;(require(PROXYRC) as (app: { use(m: Middleware): void }) => void)({
      use: (m) => (mw = m),
   })
   for (const [k, v] of Object.entries(saved)) {
      if (v === undefined) delete process.env[k]
      else process.env[k] = v
   }
   const server = createServer((req, res) =>
      mw!(req, res, () => {
         res.statusCode = 299
         res.end(`parcel:${req.url}`)
      }),
   )
   return { base: `http://127.0.0.1:${await listen(server)}`, server }
}

describe(".proxyrc.js (the dev proxy in front of drr serve)", () => {
   let upstream: Server
   let upPort: number
   const seen: Seen[] = []
   let upstreamClosed: Promise<void> = Promise.resolve()
   let designDir: string
   const servers: Server[] = []

   beforeAll(async () => {
      upstream = createServer((req, res) => {
         const chunks: Buffer[] = []
         req.on("data", (c: Buffer) => chunks.push(c))
         req.on("end", () => {
            seen.push({
               method: req.method!,
               url: req.url!,
               host: req.headers.host!,
               body: Buffer.concat(chunks).toString(),
            })
            if (req.url === "/api/stream") {
               // Never ends, like a long /api/fetch stream: only the client can stop it.
               upstreamClosed = new Promise((rs) => res.on("close", () => rs()))
               res.writeHead(200, { "Content-Type": "text/event-stream" })
               res.write("event: start\n\n")
               return
            }
            if (req.url === "/api/cut") {
               // serve dying mid-response: the status and a first chunk, then a reset.
               res.writeHead(200, { "Content-Type": "text/event-stream" })
               res.write("event: start\n\n")
               setTimeout(() => req.socket.destroy(), 50)
               return
            }
            res.writeHead(201, {
               "Content-Type": "image/png",
               "X-Upstream": "drr",
            })
            res.end(Buffer.from([0x89, 0x50, 0x4e, 0x47]))
         })
      })
      upPort = await listen(upstream)
      designDir = mkdtempSync(join(tmpdir(), "drr-proxyrc-"))
      writeFileSync(join(designDir, "design.json"), '{"sampleTag":"topics"}')
   })

   afterEach(async () => {
      seen.length = 0
      for (const s of servers.splice(0)) await close(s)
   })

   afterAll(async () => {
      await close(upstream)
      rmSync(designDir, { recursive: true, force: true })
   })

   const dev = async (env: Record<string, string | undefined> = {}) => {
      const m = await mount({
         DRR_SERVE_ADDR: `127.0.0.1:${upPort}`,
         DRR_DESIGN_DIR: designDir,
         ...env,
      })
      servers.push(m.server)
      return m.base
   }

   it("forwards /api/* and /assets/* to serve with a loopback Host, method, query and body intact", async () => {
      const base = await dev()
      const a = await fetch(`${base}/assets/ab/0123456789abcdef.png`)
      expect(a.status).toBe(201)
      expect(a.headers.get("x-upstream")).toBe("drr")
      expect(a.headers.get("content-type")).toBe("image/png")
      expect([...new Uint8Array(await a.arrayBuffer())]).toEqual([0x89, 0x50, 0x4e, 0x47])
      const p = await fetch(`${base}/api/read?i=abc`, {
         method: "POST",
         body: '{"ids":[0],"read":true}',
      })
      expect(p.status).toBe(201)
      expect(seen).toEqual([
         {
            method: "GET",
            url: "/assets/ab/0123456789abcdef.png",
            host: `localhost:${upPort}`,
            body: "",
         },
         {
            method: "POST",
            url: "/api/read?i=abc",
            host: `localhost:${upPort}`,
            body: '{"ids":[0],"read":true}',
         },
      ])
   })

   it("leaves everything else to Parcel, and rewrites only the bare root", async () => {
      const base = await dev()
      for (const [path, parcelSaw] of [
         ["/", "/index.html"],
         ["/index.html", "/index.html"],
         ["/frontend.js", "/frontend.js"],
         ["/apix", "/apix"],
         ["/assetsx/a.png", "/assetsx/a.png"],
         ["/x/assets/a.png", "/x/assets/a.png"],
         ["/x/design.json", "/x/design.json"],
      ]) {
         const r = await fetch(base + path)
         expect([path, r.status, await r.text()]).toEqual([path, 299, `parcel:${parcelSaw}`])
      }
      expect(seen).toEqual([])
   })

   it("serves /design.json from DRR_DESIGN_DIR, uncached", async () => {
      const base = await dev()
      for (const path of ["/design.json", "/design.json?t=1"]) {
         const r = await fetch(base + path)
         expect(r.status).toBe(200)
         expect(r.headers.get("content-type")).toBe("application/json")
         expect(r.headers.get("cache-control")).toBe("no-store")
         expect(await r.json()).toEqual({ sampleTag: "topics" })
      }
   })

   it("answers /design.json 404 without DRR_DESIGN_DIR, or when the dir has none", async () => {
      const empty = mkdtempSync(join(tmpdir(), "drr-proxyrc-empty-"))
      try {
         for (const dir of [undefined, empty]) {
            const base = await dev({ DRR_DESIGN_DIR: dir })
            const r = await fetch(`${base}/design.json`)
            expect(r.status).toBe(404)
            expect(await r.text()).toMatch(/^dev proxy: no design\.json/)
         }
      } finally {
         rmSync(empty, { recursive: true, force: true })
      }
   })

   it("answers 502 naming the address when no serve listens there", async () => {
      const gone = createServer()
      const port = await listen(gone)
      await close(gone)
      const base = await dev({ DRR_SERVE_ADDR: `:${port}` }) // port-only: the host defaults to loopback
      const r = await fetch(`${base}/api/state`)
      expect(r.status).toBe(502)
      expect(await r.text()).toMatch(new RegExp(`^dev proxy: no drr serve at :${port} `))
   })

   it("cancels the upstream request when the client goes away", async () => {
      const base = await dev()
      const ac = new AbortController()
      const r = await fetch(`${base}/api/stream`, { signal: ac.signal })
      expect(r.status).toBe(200)
      ac.abort()
      await upstreamClosed // hangs (and times out) if the proxy kept serve's stream open
   })

   it("breaks the client's response when serve dies mid-response, rather than leave it open", async () => {
      const base = await dev()
      const r = await fetch(`${base}/api/cut`)
      expect(r.status).toBe(200)
      await expect(r.text()).rejects.toThrow() // hangs (and times out) if the proxy never ends it
   })
})

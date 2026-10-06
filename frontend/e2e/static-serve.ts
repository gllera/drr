// A tiny static file server for the design screenshotter (design/shoot.e2e.test.ts):
// it serves a built app dir at / and proxies drr serve's routes — /api/ and the
// self-hosted /assets/ — to a `drr serve`, so the harness page and its data
// share one origin, as in production. It carries the path-traversal guard and
// the Connection: close workaround (without it server.close() stalls on
// Chrome's keep-alive sockets).
import { createReadStream, existsSync, statSync } from "node:fs"
import { createServer, request, type Server, type ServerResponse } from "node:http"
import type { AddressInfo } from "node:net"
import { extname, join, normalize } from "node:path"

export const MIME: Record<string, string> = {
   ".html": "text/html; charset=utf-8",
   ".js": "text/javascript; charset=utf-8",
   ".mjs": "text/javascript; charset=utf-8",
   ".css": "text/css; charset=utf-8",
   ".svg": "image/svg+xml",
   ".png": "image/png",
   ".json": "application/json",
   ".webmanifest": "application/manifest+json",
   ".ico": "image/x-icon",
}

// The path prefixes drr serve answers.
const PROXIED = ["/api/", "/assets/"]

function serveFile(res: ServerResponse, baseDir: string, rel: string) {
   const file = join(baseDir, normalize(rel).replace(/^(\.\.([/\\]|$))+/, ""))
   if (!file.startsWith(baseDir) || !existsSync(file) || !statSync(file).isFile()) {
      res.statusCode = 404
      res.end("not found")
      return
   }
   res.setHeader("Content-Type", MIME[extname(file)] ?? "application/octet-stream")
   createReadStream(file).pipe(res)
}

export interface StaticServer {
   server: Server
   baseUrl: string // no trailing slash
}

// Serve appDir at / (defaulting `/` to indexFile) and proxy /api/* and
// /assets/* to the loopback port apiPort.
export async function startStaticServer(opts: {
   appDir: string
   apiPort: number
   indexFile?: string
}): Promise<StaticServer> {
   const indexFile = opts.indexFile ?? "index.html"
   const server = createServer((req, res) => {
      res.setHeader("Connection", "close") // avoid keep-alive sockets that stall server.close()
      const url = req.url || "/"
      if (PROXIED.some((p) => url.startsWith(p))) {
         // A loopback Host, as frontend/.proxyrc.js sends, so serve's hostGuard
         // accepts the proxied request.
         const up = request(
            {
               host: "127.0.0.1",
               port: opts.apiPort,
               method: req.method,
               path: url,
               headers: { ...req.headers, host: `localhost:${opts.apiPort}` },
            },
            (r) => {
               res.writeHead(r.statusCode || 502, r.headers)
               r.on("error", () => res.destroy()) // serve died mid-response: break it, never hang
               r.pipe(res)
            },
         )
         up.on("error", () => {
            if (res.headersSent) {
               res.destroy()
               return
            }
            res.statusCode = 502
            res.end("api proxy error")
         })
         res.on("close", () => up.destroy()) // a client disconnect cancels the upstream request
         req.pipe(up)
         return
      }
      let p = decodeURIComponent(url.split("?")[0])
      if (p === "/") p = "/" + indexFile
      serveFile(res, opts.appDir, p.slice(1))
   })
   await new Promise<void>((rs) => server.listen(0, "127.0.0.1", () => rs()))
   return { server, baseUrl: `http://127.0.0.1:${(server.address() as AddressInfo).port}` }
}

// Close the server, dropping keep-alive sockets first so close() doesn't hang.
export async function stopStaticServer(server: Server): Promise<void> {
   server.closeAllConnections?.()
   await new Promise<void>((rs) => server.close(() => rs()))
}

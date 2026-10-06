// Shared e2e harness: build/locate the real `drr` binary, run it against a
// data dir from canned feeds, and serve those feeds over HTTP so the built-in
// `#feed` ingest can fetch them. Used by the browser (puppeteer) layer and the
// design-fixture generator.

import { execFile, execFileSync } from "node:child_process"
import { createServer, type Server } from "node:http"
import type { AddressInfo } from "node:net"
import { existsSync, mkdtempSync } from "node:fs"
import { tmpdir } from "node:os"
import { dirname, join, resolve } from "node:path"
import { fileURLToPath } from "node:url"
import { promisify } from "node:util"

const execFileAsync = promisify(execFile)

const HERE = dirname(fileURLToPath(import.meta.url)) // frontend/e2e
const REPO = resolve(HERE, "../..") // repo root

let cachedBin: string | null = null

// Resolve the drr binary. Honors $DRR_BIN (set by the Makefile, relative to the
// cwd npm runs in — i.e. frontend/); otherwise defaults to <repo>/dist/drr and
// builds it on demand so `npm run test-*` works without `make`.
export function srrBin(): string {
   if (cachedBin) return cachedBin
   const bin = process.env.DRR_BIN ? resolve(process.cwd(), process.env.DRR_BIN) : resolve(REPO, "dist/drr")
   if (!existsSync(bin)) {
      execFileSync("go", ["build", "-o", bin, "."], { cwd: resolve(REPO, "backend"), stdio: "inherit" })
   }
   cachedBin = bin
   return bin
}

// Run `srr -o <storeDir> <args...>` and return stdout. Async (execFile, not
// execFileSync) is REQUIRED: `srr fetch` reaches back to feedServer() which runs
// in this same Node process — a synchronous spawn would block the event loop and
// the feed server could never answer, so every fetch would time out. Throws on
// non-zero exit, surfacing stderr so a CLI failure is legible.
export async function srr(storeDir: string, ...args: string[]): Promise<string> {
   try {
      // feedServer() binds loopback (127.0.0.1), which the production SSRF guard
      // refuses by default; opt out via the documented flag, exactly as a real
      // localhost/LAN-feed deployment would (feed add's discovery probe and the
      // fetch loop both dial the test server).
      //
      // DRR_CONFIG_INLINE={} keeps the run hermetic: without it the binary reads
      // the HOST's ~/.config/drr/drr.yaml, whose knobs leak into the store under
      // test (a configured asset-process, e.g., transcodes every self-hosted
      // asset — .png in, .avif out — so byte/key assertions diverge from CI).
      const { stdout } = await execFileAsync(srrBin(), ["-o", storeDir, ...args], {
         env: { ...process.env, DRR_ALLOW_PRIVATE_FETCH: "1", DRR_CONFIG_INLINE: "{}" },
      })
      return stdout
   } catch (e) {
      const err = e as { stderr?: Buffer | string; stdout?: Buffer | string; message: string }
      const stderr = err.stderr ? String(err.stderr) : ""
      const stdout = err.stdout ? String(err.stdout) : ""
      throw new Error(`srr ${args.join(" ")} failed:\n${stderr}${stdout}\n${err.message}`, { cause: e })
   }
}

// Fresh temp store directory. Caller is responsible for cleanup (see afterAll).
export function makeStore(): string {
   return mkdtempSync(join(tmpdir(), "srr-e2e-"))
}

// A non-XML route (e.g. an image #selfhost downloads): explicit body + type.
export interface FeedRoute {
   body: string | Buffer
   type: string
}

export interface FeedServer {
   url: string
   // Replace/add a route's body so a second `srr fetch` sees new content.
   set(path: string, body: string | FeedRoute): void
   // Drop a route so subsequent fetches 404 (e.g. to provoke a ferr on a feed
   // that had to resolve validly at `feed add` time).
   remove(path: string): void
   close(): Promise<void>
}

// Ephemeral HTTP server (port 0) serving canned RSS XML keyed by path (a bare
// string body defaults to the RSS content type; pass a FeedRoute for anything
// else, e.g. media bytes for #selfhost). No ETag/Last-Modified, so every fetch
// is a 200 with the current body — re-fetch dedup is exercised purely through
// the backend's GUID/watermark logic.
export async function feedServer(routes: Record<string, string | FeedRoute>): Promise<FeedServer> {
   const norm = (b: string | FeedRoute): FeedRoute =>
      typeof b === "string" ? { body: b, type: "application/rss+xml; charset=utf-8" } : b
   const table: Record<string, FeedRoute> = {}
   for (const [path, body] of Object.entries(routes)) table[path] = norm(body)
   const server: Server = createServer((req, res) => {
      const path = (req.url || "/").split("?")[0]
      const route = table[path]
      if (route === undefined) {
         res.statusCode = 404
         res.end("not found")
         return
      }
      res.setHeader("Content-Type", route.type)
      res.end(route.body)
   })
   await new Promise<void>((rs) => server.listen(0, "127.0.0.1", () => rs()))
   const addr = server.address() as AddressInfo
   return {
      url: `http://127.0.0.1:${addr.port}`,
      set(path, body) {
         table[path] = norm(body)
      },
      remove(path) {
         delete table[path]
      },
      close() {
         return new Promise<void>((rs) => server.close(() => rs()))
      },
   }
}

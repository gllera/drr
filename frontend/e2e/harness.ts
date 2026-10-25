// Shared e2e harness: locate the real `drr` binary, run its CLI against a data
// dir, and serve canned feeds over HTTP so the built-in `#feed` ingest can
// fetch them. Used by the browser layer (through drr-serve.ts) and the
// design-fixture generator.

import { execFile } from "node:child_process"
import { createServer, type Server } from "node:http"
import type { AddressInfo } from "node:net"
import { accessSync, constants, mkdtempSync } from "node:fs"
import { tmpdir } from "node:os"
import { join, resolve } from "node:path"
import { promisify } from "node:util"

const execFileAsync = promisify(execFile)

// The drr settings every drr process the harness starts runs under, CLI and
// serve alike. feedServer() binds loopback, which the SSRF guard refuses by
// default, so DRR_ALLOW_PRIVATE_FETCH opts out exactly as a real LAN-feed
// deployment would. DRR_CONFIG_INLINE={} keeps the run hermetic: without it the
// binary reads the host's ~/.config/drr/drr.yaml, whose knobs (an asset
// transcode, a recipe) would leak into the data dir under test.
export const DRR_ENV = { DRR_ALLOW_PRIVATE_FETCH: "1", DRR_CONFIG_INLINE: "{}" } as const

// The whole environment of such a process: the host's, minus every DRR_*
// variable, plus DRR_ENV. The same leak as drr.yaml's, through the
// environment: an exported DRR_SERVE_INTERVAL would start a fetch loop under
// every file, DRR_FETCH_* would filter the tests' fetches, and DRR_NOTIFY or
// DRR_ASSET_PROCESS would run host commands.
export function drrEnv(): Record<string, string> {
   const env: Record<string, string> = {}
   for (const [k, v] of Object.entries(process.env)) if (v !== undefined && !k.startsWith("DRR_")) env[k] = v
   return { ...env, ...DRR_ENV }
}

// The drr binary under test: $DRR_BIN, relative to the cwd npm runs in
// (frontend/). The Makefile sets it after build-be, so the binary carries the
// reader the suite drives (-tags webui). There is deliberately no fallback
// build: an untagged `go build` embeds the stub shell, and every browser case
// would then test a page that is not the reader.
export function drrBin(): string {
   const raw = process.env.DRR_BIN
   if (!raw) throw new Error("DRR_BIN is not set: run this through make (make test-browser, make design-fixture)")
   const bin = resolve(process.cwd(), raw)
   try {
      accessSync(bin, constants.X_OK)
   } catch {
      throw new Error(`DRR_BIN ${bin} is not an executable file: run make build-be`)
   }
   return bin
}

// Run `drr -o <dir> <args...>` and return stdout. Async (execFile, not
// execFileSync) is REQUIRED: `drr fetch` reaches back to feedServer(), which
// runs in this same Node process — a synchronous spawn would block the event
// loop, the feed server could never answer, and every fetch would time out.
// Throws on a non-zero exit, with stderr, so a CLI failure is legible.
export async function drr(dir: string, ...args: string[]): Promise<string> {
   try {
      const { stdout } = await execFileAsync(drrBin(), ["-o", dir, ...args], { env: drrEnv() })
      return stdout
   } catch (e) {
      const err = e as { stderr?: Buffer | string; stdout?: Buffer | string; message: string }
      const stderr = err.stderr ? String(err.stderr) : ""
      const stdout = err.stdout ? String(err.stdout) : ""
      throw new Error(`drr ${args.join(" ")} failed:\n${stderr}${stdout}\n${err.message}`, { cause: e })
   }
}

// A fresh, empty temp data dir. The caller removes it, and only once no serve
// runs over it (D38).
export function makeDataDir(): string {
   return mkdtempSync(join(tmpdir(), "drr-e2e-"))
}

// Give article `id` a summary card, `html` (D156), as the fetch's summary
// step stores it: the reader's suites need a member that carries a summary,
// not the Claude API that writes one.
export function setSummary(dir: string, id: number, html: string): Promise<void> {
   return patchMember(dir, id, { s: html })
}

// Make article `id` a digest edition of the window `ids` (D167), its
// member's "dw" as the digest's commit stores it: the reader's suites need an
// edition, not the Message Batches API that writes one.
export function setDigestWindow(dir: string, id: number, ids: number[]): Promise<void> {
   return patchMember(dir, id, { dw: ids })
}

// Rewrite article `id`'s body member with `fields` set; the row's isize and
// its feed's cb (Σ isize) move with it, so `drr store check` stays clean.
// Safe beside a running serve (SQLite's lock), as long as the article was
// never served: its answer is cached as immutable.
//
// node:sqlite (Node 22.13+, still flagged experimental: it prints a warning
// when loaded) is imported here, on the first call, rather than at the top of
// this module, which every browser suite loads.
async function patchMember(dir: string, id: number, fields: Record<string, unknown>): Promise<void> {
   const { DatabaseSync } = await import("node:sqlite")
   const { gunzipSync, gzipSync } = await import("node:zlib")
   const db = new DatabaseSync(join(dir, "drr.db"))
   let open = false
   try {
      db.exec("PRAGMA busy_timeout = 10000")
      db.exec("BEGIN IMMEDIATE")
      open = true
      const row = db
         .prepare(
            "SELECT b.body AS body, a.isize AS isize, a.feed_id AS feed FROM bodies b JOIN articles a USING (id) WHERE id = ?",
         )
         .get(id) as { body: Uint8Array; isize: number; feed: number } | undefined
      if (row === undefined) throw new Error(`patchMember: no article ${id} in ${dir}`)
      const member = JSON.parse(gunzipSync(row.body).toString("utf8")) as Record<string, unknown>
      const json = Buffer.from(JSON.stringify({ ...member, ...fields }), "utf8")
      db.prepare("UPDATE bodies SET body = ? WHERE id = ?").run(gzipSync(json), id)
      db.prepare("UPDATE articles SET isize = ? WHERE id = ?").run(json.length, id)
      db.prepare("UPDATE feeds SET cb = cb + ? WHERE id = ?").run(json.length - row.isize, row.feed)
      db.exec("COMMIT")
      open = false
   } finally {
      if (open) db.exec("ROLLBACK")
      db.close()
   }
}

// A non-XML route (e.g. an image #selfhost downloads): explicit body + type.
export interface FeedRoute {
   body: string | Buffer
   type: string
}

export interface FeedServer {
   url: string
   // Replace/add a route's body so a second `drr fetch` sees new content.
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

// The browser layer's server (D38, RDR-16): one data dir, one `drr serve` and
// one fault-injecting proxy per test FILE. The page only ever talks to the
// proxy. Puppeteer's page-level interception never sees a request the service
// worker forwards from inside respondWith, and page.setOfflineMode leaves the
// SW's own fetches online, so faults, holds, "offline" and request timing live
// here, below the SW, where every request passes.
//
// serve starts FIRST (it creates drr.db and applies the migrations), then the
// file's CLI writes run against the same drr.db as separate processes; SQLite
// serializes them. serve runs with an explicit --interval 0 and without the
// host's DRR_* variables (harness.ts drrEnv): the tests drive every fetch
// themselves. The proxy forwards Host and Origin unchanged: both name the
// proxy's loopback origin, so serve's hostGuard (a loopback Host, a loopback
// or same-origin Origin) accepts them.
import { spawn, type ChildProcess } from "node:child_process"
import { rmSync } from "node:fs"
import { createServer, request, type IncomingMessage, type OutgoingHttpHeaders, type ServerResponse } from "node:http"
import { createServer as netServer, type AddressInfo, type Socket } from "node:net"
import { performance } from "node:perf_hooks"

import { drr, drrBin, drrEnv, makeDataDir } from "./harness"

// A canned answer in place of serve's. `body` defaults to {"error":"injected"}
// (empty for a redirect) and `contentType` to application/json.
export interface Fault {
   status: number
   contentType?: string
   body?: string
   redirectTo?: string // sets Location; pair it with a 3xx status
}

export interface ProxyLogEntry {
   method: string
   url: string // path and query, as the browser sent it
   start: number // performance.now() when the proxy received the request
   end: number // performance.now() when its response finished or broke; NaN while open
   status: number // the status sent; 0 when the response never completed
   forwarded: boolean // serve answered it (false: a fault answered, it was cut first, or serve never answered)
}

export interface FaultProxy {
   // Answer the next `times` (default 1) requests whose "METHOD /path?query"
   // matches `route` with `f`, without forwarding them.
   fail(route: RegExp, f: Fault, times?: number): void
   // Hold every matching request BEFORE it is forwarded, until release(): serve
   // answers it from the store as it is at release time (a commit between two
   // page requests). Requests arriving after release() pass.
   hold(route: RegExp): { release(): void }
   // On: reset every open connection and every new one ("offline" for the page
   // and its service worker alike; a refused connection logs nothing). Off: back.
   down(on: boolean): void
   // Drop pending faults, release every hold and come back up: one file's
   // cases share a proxy, and a failed case must not leave its fault armed.
   reset(): void
   // Every request the proxy received, in arrival order.
   readonly log: ReadonlyArray<ProxyLogEntry>
}

export interface DrrServe {
   readonly dir: string // the data dir serve runs over (and drr() writes)
   readonly baseUrl: string // the PROXY's origin, http://127.0.0.1:<port>/ — the page never talks to serve directly
   drr(...args: string[]): Promise<string> // the CLI against `dir`, a separate process
   output(): string // the running serve's stdout and stderr, the last 16 KiB
   // Stop serve; optionally swap in another data dir (a new instance, as a
   // restore is); start it again behind the same proxy, so the origin never
   // changes. A request that arrives meanwhile waits for the new serve.
   restart(o?: { dir?: string }): Promise<void>
   // Stop serve, close the proxy, then remove the data dir startDrr made —
   // never one the caller passed, and only after serve has exited. Idempotent.
   stop(): Promise<void>
   readonly proxy: FaultProxy
}

const READY_TRIES = 150 // × 100 ms
const KILL_GRACE_MS = 5_000
const OUTPUT_TAIL = 16_384
// Hop-by-hop headers belong to one connection, never to the other side's.
const HOP = ["connection", "keep-alive", "proxy-connection", "upgrade"]

// Every serve this worker process started and has not seen exit. It lives on
// globalThis because the module is evaluated again for each test file the
// worker runs, and one exit handler must cover them all. A worker that dies
// (a crash, an uncaught error) must not leave its serves running on their
// ports; their data dirs stay, since D38 never removes one under a serve that
// may still run. A worker killed by a signal runs no exit handler.
const shared = globalThis as { __drrLiveServes?: Set<ChildProcess> }
function liveServes(): Set<ChildProcess> {
   if (!shared.__drrLiveServes) {
      const live = new Set<ChildProcess>()
      shared.__drrLiveServes = live
      process.once("exit", () => {
         for (const c of live) c.kill("SIGKILL")
      })
   }
   return shared.__drrLiveServes
}

function freePort(): Promise<number> {
   return new Promise((ok, ko) => {
      const s = netServer()
      s.once("error", ko)
      s.listen(0, "127.0.0.1", () => {
         const { port } = s.address() as AddressInfo
         s.close(() => ok(port))
      })
   })
}

const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms))

interface Serve {
   child: ChildProcess
   exited: Promise<void>
   closed: Promise<void> // "close": exited, and both pipes drained, so output() is whole
   flags: { ready: boolean; stopping: boolean }
   output(): string
}

// Spawn `drr -o dir serve -a 127.0.0.1:port --interval 0` and wait until GET
// /api/state answers 200. Throws, with serve's output, when it exits first or
// never answers. Once it has answered, an exit stopServe did not ask for is
// reported with that output: a serve that dies mid-file would otherwise show
// up only as the proxy's 502s.
async function spawnServe(dir: string, port: number, env: Record<string, string>): Promise<Serve> {
   const child = spawn(drrBin(), ["-o", dir, "serve", "-a", `127.0.0.1:${port}`, "--interval", "0"], {
      env: { ...drrEnv(), ...env },
      stdio: ["ignore", "pipe", "pipe"],
   })
   const live = liveServes()
   live.add(child)
   let out = ""
   // Drain both pipes (a full pipe would block serve) and keep the tail.
   const keep = (b: Buffer) => (out = (out + b.toString()).slice(-OUTPUT_TAIL))
   child.stdout!.on("data", keep)
   child.stderr!.on("data", keep)
   const flags = { ready: false, stopping: false }
   const exited = new Promise<void>((rs) =>
      child.once("exit", (code, signal) => {
         live.delete(child)
         if (flags.ready && !flags.stopping)
            console.error(`drr serve over ${dir} exited unexpectedly (${signal ?? code}):\n${out}`)
         rs()
      }),
   )
   const closed = new Promise<void>((rs) => child.once("close", () => rs()))
   const s: Serve = { child, exited, closed, flags, output: () => out }
   for (let i = 0; i < READY_TRIES; i++) {
      if (child.exitCode !== null || child.signalCode !== null) break
      try {
         const r = await fetch(`http://127.0.0.1:${port}/api/state`)
         await r.arrayBuffer()
         if (r.status === 200) {
            flags.ready = true
            return s
         }
      } catch {
         /* not listening yet */
      }
      await sleep(100)
   }
   await stopServe(s)
   throw new Error(`drr serve on 127.0.0.1:${port} over ${dir} never answered /api/state:\n${out}`)
}

// Start serve over `dir` on a free loopback port. A port can be taken between
// freePort() and serve's bind; retry then.
async function spawnOnFreePort(dir: string, env: Record<string, string>): Promise<{ serve: Serve; port: number }> {
   for (let attempt = 0; ; attempt++) {
      const port = await freePort()
      try {
         return { serve: await spawnServe(dir, port, env), port }
      } catch (e) {
         if (attempt >= 2 || !String(e).includes("address already in use")) throw e
      }
   }
}

async function stopServe(s: Serve): Promise<void> {
   s.flags.stopping = true
   if (s.child.exitCode === null && s.child.signalCode === null) {
      s.child.kill("SIGTERM")
      const t = setTimeout(() => s.child.kill("SIGKILL"), KILL_GRACE_MS)
      await s.exited
      clearTimeout(t)
   }
   // Output can still sit in the pipes after "exit": wait for "close", so the
   // caller reads all serve wrote (spawnOnFreePort tells a bind race from a
   // failure by it). Bounded, so a process holding a pipe cannot hang a stop.
   let grace: ReturnType<typeof setTimeout> | undefined
   await Promise.race([s.closed, new Promise<void>((r) => (grace = setTimeout(r, KILL_GRACE_MS)))])
   clearTimeout(grace)
}

function withoutHop(h: IncomingMessage["headers"]): OutgoingHttpHeaders {
   const out: OutgoingHttpHeaders = { ...h }
   for (const k of HOP) delete out[k]
   return out
}

interface Hold {
   route: RegExp
   released: boolean
   done: Promise<void>
   release(): void
}

// `env` is merged over the host-scrubbed environment of every serve this
// instance starts (a restart included); the CLI (drr()) never sees it.
export async function startDrr(o: { dir?: string; env?: Record<string, string> } = {}): Promise<DrrServe> {
   const env = o.env ?? {}
   const owned = o.dir === undefined ? makeDataDir() : null
   let dir = o.dir ?? owned!
   const first = await spawnOnFreePort(dir, env).catch((e: unknown) => {
      if (owned) rmSync(owned, { recursive: true, force: true })
      throw e
   })
   let serve: Serve | null = first.serve
   let servePort = first.port

   const log: ProxyLogEntry[] = []
   const faults: Array<{ route: RegExp; fault: Fault; times: number }> = []
   const holds: Hold[] = []
   const sockets = new Set<Socket>()
   let isDown = false
   // Set while restart() swaps serves: a request waits on it rather than meet
   // a port nothing listens on.
   let restarting: Promise<void> | null = null
   let stopped = false

   const matches = (route: RegExp, key: string) => {
      route.lastIndex = 0 // a /g or /y route must not carry state between requests
      return route.test(key)
   }

   const answer = (res: ServerResponse, f: Fault) => {
      const headers: OutgoingHttpHeaders = { "Content-Type": f.contentType ?? "application/json" }
      if (f.redirectTo !== undefined) headers.Location = f.redirectTo
      res.writeHead(f.status, headers)
      res.end(f.body ?? (f.redirectTo !== undefined ? "" : '{"error":"injected"}'))
   }

   const forward = async (req: IncomingMessage, res: ServerResponse, entry: ProxyLogEntry) => {
      while (restarting) await restarting
      if (res.destroyed) return // the client went away (or down() cut it) while it waited
      const up = request(
         {
            host: "127.0.0.1",
            port: servePort,
            method: req.method,
            path: req.url,
            headers: withoutHop(req.headers),
            agent: false,
         },
         (r) => {
            entry.forwarded = true
            res.writeHead(r.statusCode ?? 502, withoutHop(r.headers))
            // serve dying mid-response reaches the page as a broken response,
            // never as one that does not end.
            r.on("error", () => res.destroy())
            r.pipe(res)
         },
      )
      up.on("error", () => {
         if (res.headersSent) {
            res.destroy()
            return
         }
         res.writeHead(502, { "Content-Type": "text/plain; charset=utf-8" })
         res.end("drr-serve proxy: serve is not answering")
      })
      res.on("close", () => up.destroy()) // a client disconnect cancels the upstream request
      req.pipe(up)
   }

   const proxyServer = createServer((req, res) => {
      const method = req.method ?? "GET"
      const url = req.url ?? "/"
      const entry: ProxyLogEntry = { method, url, start: performance.now(), end: NaN, status: 0, forwarded: false }
      log.push(entry)
      res.on("close", () => {
         entry.end = performance.now()
         entry.status = res.writableFinished ? res.statusCode : 0
      })
      const key = `${method} ${url}`
      const f = faults.find((x) => x.times > 0 && matches(x.route, key))
      if (f) {
         f.times--
         req.resume()
         answer(res, f.fault)
         return
      }
      const held = holds.filter((h) => !h.released && matches(h.route, key))
      if (held.length === 0) void forward(req, res, entry)
      else void Promise.all(held.map((h) => h.done)).then(() => forward(req, res, entry))
   })
   proxyServer.on("connection", (s: Socket) => {
      if (isDown) {
         s.resetAndDestroy()
         return
      }
      sockets.add(s)
      s.on("close", () => sockets.delete(s))
   })
   await new Promise<void>((rs) => proxyServer.listen(0, "127.0.0.1", () => rs()))
   const proxyPort = (proxyServer.address() as AddressInfo).port

   const proxy: FaultProxy = {
      fail(route, fault, times = 1) {
         faults.push({ route, fault, times })
      },
      hold(route) {
         let open!: () => void
         const h: Hold = {
            route,
            released: false,
            done: new Promise<void>((rs) => (open = rs)),
            release() {
               h.released = true
               open()
            },
         }
         holds.push(h)
         return { release: () => h.release() }
      },
      down(on) {
         isDown = on
         if (on) for (const s of sockets) s.resetAndDestroy()
      },
      reset() {
         faults.length = 0
         for (const h of holds.splice(0)) h.release()
         isDown = false
      },
      get log() {
         return log
      },
   }

   return {
      get dir() {
         return dir
      },
      baseUrl: `http://127.0.0.1:${proxyPort}/`,
      proxy,
      drr: (...args) => drr(dir, ...args),
      output: () => serve?.output() ?? "",
      async restart(r = {}) {
         let reopen!: () => void
         restarting = new Promise<void>((rs) => (reopen = rs))
         try {
            if (serve) await stopServe(serve)
            serve = null
            if (r.dir !== undefined) dir = r.dir
            // A fresh port, with startDrr's retry: another process may take the
            // old one while no serve holds it, and the page only ever sees the
            // proxy's port.
            const next = await spawnOnFreePort(dir, env)
            serve = next.serve
            servePort = next.port
         } finally {
            restarting = null
            reopen()
         }
      },
      async stop() {
         if (stopped) return
         stopped = true
         if (serve) await stopServe(serve)
         serve = null
         proxy.reset()
         proxyServer.closeAllConnections()
         await new Promise<void>((rs) => proxyServer.close(() => rs()))
         if (owned) rmSync(owned, { recursive: true, force: true })
      },
   }
}

// The browser harness's own suite: the per-file serve, its fault proxy and the
// global setup's binary check (D38, RDR-16). Every later browser file stands
// on these, so a harness that only looks right would make all of them vacuous.
// Each case starts its own serve (about 0.2 s), so no case leans on another's
// state and the file passes in any order.
import { existsSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { performance } from "node:perf_hooks"
import type { Browser } from "puppeteer"
import { afterAll, afterEach, beforeAll, describe, expect, it } from "vitest"

import { startDrr, type DrrServe } from "../drr-serve"
import { nItems, rssFeed } from "../fixtures"
import { feedServer, makeDataDir, type FeedServer } from "../harness"
import { launchBrowser, withPage } from "./helpers"
import { sleep } from "./kit"
import { shellProblem } from "./setup"

interface StateLike {
   instance: string
   last_id: number
   feeds: Record<string, { title: string }>
}

const state = async (d: DrrServe): Promise<StateLike> => (await fetch(d.baseUrl + "api/state")).json()
const titles = (s: StateLike) => Object.values(s.feeds).map((f) => f.title)

async function until(cond: () => boolean, what: string): Promise<void> {
   for (let i = 0; i < 200; i++) {
      if (cond()) return
      await sleep(25)
   }
   throw new Error(`timed out waiting for ${what}`)
}

describe("browser harness: drr serve behind the fault proxy", () => {
   let feeds: FeedServer
   let browser: Browser
   const open: DrrServe[] = []
   const dirs: string[] = []

   // A fresh serve over a fresh data dir, stopped after the case.
   const fresh = async (o?: { dir?: string }) => {
      const d = await startDrr(o)
      open.push(d)
      return d
   }
   // A serve whose data dir holds "Harness Feed" with `n` fetched articles.
   const withFeed = async (n: number) => {
      feeds.set("/h.xml", rssFeed("Harness Feed", nItems(n, "h")))
      const d = await fresh()
      await d.drr("feed", "add", "-t", "Harness Feed", "-u", `${feeds.url}/h.xml`)
      await d.drr("fetch")
      return d
   }

   beforeAll(async () => {
      feeds = await feedServer({})
      browser = await launchBrowser()
   })

   afterEach(async () => {
      for (const d of open.splice(0)) await d.stop()
   })

   afterAll(async () => {
      await browser?.close()
      await feeds?.close()
      for (const dir of dirs) rmSync(dir, { recursive: true, force: true })
   })

   it("serves a fresh data dir through the proxy, which logs what it forwarded", async () => {
      const d = await fresh()
      const s = await state(d)
      expect(s.instance).toMatch(/\S/)
      expect(s.last_id).toBe(-1)
      expect(titles(s)).toEqual([])
      expect(d.proxy.log).toHaveLength(1) // startDrr's readiness probe goes to serve, not through the proxy
      const [e] = d.proxy.log
      expect(e).toMatchObject({ method: "GET", url: "/api/state", status: 200, forwarded: true })
      expect(e.end).toBeGreaterThanOrEqual(e.start)
   })

   it("runs the CLI against the live serve's data dir (D38: serve first, then the writes)", async () => {
      const d = await withFeed(3)
      const s = await state(d)
      expect(titles(s)).toEqual(["Harness Feed"])
      expect(s.last_id).toBe(2)
   })

   it("fail answers the fault for `times` matching requests, then forwards again", async () => {
      const d = await fresh()
      d.proxy.fail(/^GET \/api\/state/, { status: 409, body: '{"error":"busy"}' }, 2)
      for (let i = 0; i < 2; i++) {
         const r = await fetch(d.baseUrl + "api/state")
         expect(r.status).toBe(409)
         expect(r.headers.get("content-type")).toBe("application/json")
         expect(await r.text()).toBe('{"error":"busy"}')
      }
      expect((await fetch(d.baseUrl + "api/state")).status).toBe(200)
      expect(d.proxy.log.map((e) => [e.status, e.forwarded])).toEqual([
         [409, false],
         [409, false],
         [200, true],
      ])
   })

   it("fail defaults to one request and an {error} body, and leaves other routes alone", async () => {
      const d = await fresh()
      d.proxy.fail(/^GET \/api\/state/, { status: 503 })
      expect((await fetch(d.baseUrl + "api/overview")).status).toBe(200)
      const r = await fetch(d.baseUrl + "api/state")
      expect(r.status).toBe(503)
      expect(await r.json()).toEqual({ error: "injected" })
      expect((await fetch(d.baseUrl + "api/state")).status).toBe(200)
   })

   it("a redirect fault composes with a login page the client then follows", async () => {
      const d = await fresh()
      d.proxy.fail(/^GET \/api\/state/, { status: 302, redirectTo: "/login" })
      d.proxy.fail(/^GET \/login$/, {
         status: 200,
         contentType: "text/html; charset=utf-8",
         body: "<html>login</html>",
      })
      const r = await fetch(d.baseUrl + "api/state")
      expect(r.redirected).toBe(true)
      expect(r.url).toBe(d.baseUrl + "login")
      expect(r.headers.get("content-type")).toBe("text/html; charset=utf-8")
      expect(await r.text()).toBe("<html>login</html>")
   })

   it("hold forwards only at release, so serve answers from the store as it is then", async () => {
      const d = await withFeed(3)
      const h = d.proxy.hold(/^GET \/api\/state/)
      const pending = state(d)
      await until(() => d.proxy.log.length === 1, "the held request to reach the proxy")
      expect(d.proxy.log[0].forwarded).toBe(false)
      feeds.set("/h.xml", rssFeed("Harness Feed", nItems(5, "h")))
      await d.drr("fetch") // a commit while the request is held
      const released = performance.now()
      h.release()
      expect((await pending).last_id).toBe(4)
      const e = d.proxy.log[0]
      expect(e.forwarded).toBe(true)
      expect(e.start).toBeLessThan(released)
      expect(e.end).toBeGreaterThanOrEqual(released)
      expect((await state(d)).last_id).toBe(4) // a request after release() is not held
   })

   it("down resets open connections and refuses new ones; down(false) restores", async () => {
      const d = await fresh()
      const h = d.proxy.hold(/^GET \/api\/state/)
      const cut = fetch(d.baseUrl + "api/state").then(
         () => "answered",
         () => "network error",
      )
      await until(() => d.proxy.log.length === 1, "the held request to reach the proxy")
      d.proxy.down(true)
      expect(await cut).toBe("network error")
      await expect(fetch(d.baseUrl + "api/state")).rejects.toThrow()
      expect(d.proxy.log).toHaveLength(1) // a refused connection carries no request
      d.proxy.down(false)
      h.release()
      expect((await fetch(d.baseUrl + "api/state")).status).toBe(200)
      expect(d.proxy.log[0]).toMatchObject({ forwarded: false, status: 0 })
   })

   it("reset drops pending faults, releases holds and comes back up", async () => {
      const d = await fresh()
      d.proxy.fail(/^GET \/api\/state/, { status: 500 }, 5)
      d.proxy.hold(/^GET \/api\/overview/)
      d.proxy.down(true)
      d.proxy.reset()
      expect((await fetch(d.baseUrl + "api/state")).status).toBe(200)
      expect((await fetch(d.baseUrl + "api/overview")).status).toBe(200)
   })

   it("restart({dir}) swaps another data dir in under the same origin, as a re-import does", async () => {
      feeds.set("/o.xml", rssFeed("Other Feed", nItems(1, "o")))
      const other = makeDataDir()
      dirs.push(other)
      const b = await fresh({ dir: other }) // in `open` too: stop() is idempotent
      await b.drr("feed", "add", "-t", "Other Feed", "-u", `${feeds.url}/o.xml`)
      await b.stop()
      expect(existsSync(join(other, "drr.db"))).toBe(true) // a caller's dir is never removed

      const d = await fresh()
      const before = await state(d)
      const first = d.dir
      const base = d.baseUrl
      await d.restart({ dir: other })
      const after = await state(d)
      expect(after.instance).not.toBe(before.instance)
      expect(titles(after)).toEqual(["Other Feed"])
      expect(d.baseUrl).toBe(base)
      expect(d.dir).toBe(other)
      expect(await d.drr("feed", "ls")).toContain("Other Feed") // the CLI follows the swap
      expect(existsSync(join(first, "drr.db"))).toBe(true) // the swapped-out dir is left alone

      await d.restart() // no dir: the same data dir, the same instance
      expect((await state(d)).instance).toBe(after.instance)
   })

   it("a request that arrives during restart waits for the new serve instead of failing", async () => {
      const other = makeDataDir()
      dirs.push(other)
      await (await fresh({ dir: other })).stop() // a second data dir, migrated
      const d = await fresh()
      const before = await state(d)
      const swapping = d.restart({ dir: other })
      const during = state(d) // sent while the old serve stops and the new one starts
      await swapping
      const swapped = performance.now()
      expect((await during).instance).not.toBe(before.instance)
      const e = d.proxy.log[1]
      expect(e).toMatchObject({ url: "/api/state", status: 200, forwarded: true })
      expect(e.start).toBeLessThan(swapped)
   })

   it("stop closes the proxy and removes the data dir startDrr made", async () => {
      const d = await startDrr()
      const dir = d.dir
      expect(existsSync(join(dir, "drr.db"))).toBe(true)
      await d.stop()
      expect(existsSync(dir)).toBe(false)
      await expect(fetch(d.baseUrl + "api/state")).rejects.toThrow()
      await d.stop() // idempotent
   })

   it("retries a bind race whose message reaches serve's pipes after the process exited", async () => {
      // A stand-in binary: it exits at once, and a child it leaves behind writes
      // the bind error on the inherited stderr half a second later, so the text
      // arrives after exitCode is set. startDrr must wait for the pipes to
      // close, read "address already in use" and retry: three spawns in all.
      const tmp = mkdtempSync(join(tmpdir(), "drr-e2e-bind-"))
      dirs.push(tmp)
      const spawns = join(tmp, "spawns")
      const fake = join(tmp, "drr")
      writeFileSync(
         fake,
         `#!/bin/sh\necho . >> '${spawns}'\n(sleep 0.5; echo 'listen tcp: bind: address already in use' >&2) &\nexit 1\n`,
         { mode: 0o755 },
      )
      const real = process.env.DRR_BIN
      process.env.DRR_BIN = fake
      try {
         await expect(startDrr()).rejects.toThrow(/address already in use/)
      } finally {
         process.env.DRR_BIN = real
      }
      expect(readFileSync(spawns, "utf8").split("\n").filter(Boolean)).toHaveLength(3)
   })

   it("drr processes ignore the host's DRR_* settings, serve's and the CLI's alike", async () => {
      // Exported on the host, each would change what a case sees: a fetch loop
      // behind the test's back, a CLI fetch narrowed to a feed that does not
      // exist, serve's fetches skipping feed 0.
      const leak = { DRR_SERVE_INTERVAL: "1s", DRR_FETCH_FEED: "7", DRR_FETCH_EXCLUDE_FEED: "0" }
      const host = Object.fromEntries(Object.keys(leak).map((k) => [k, process.env[k]]))
      Object.assign(process.env, leak)
      try {
         feeds.set("/e.xml", rssFeed("Env Feed", nItems(2, "e")))
         const d = await fresh()
         expect(d.output()).toMatch(/^drr at http:\/\/127\.0\.0\.1:\d+ /m)
         expect(d.output()).not.toContain("fetching every")
         await d.drr("feed", "add", "-t", "Env Feed", "-u", `${feeds.url}/e.xml`)
         const sse = await (await fetch(d.baseUrl + "api/fetch", { method: "POST" })).text()
         expect(sse).toContain("event: done")
         expect((await state(d)).last_id).toBe(1) // serve's fetch skipped nothing
         feeds.set("/e.xml", rssFeed("Env Feed", nItems(3, "e")))
         await d.drr("fetch")
         expect((await state(d)).last_id).toBe(2) // nor did the CLI's
      } finally {
         for (const [k, v] of Object.entries(host)) {
            if (v === undefined) delete process.env[k]
            else process.env[k] = v
         }
      }
   })

   it("the page reaches serve only through the proxy, and down is a network error to it", async () => {
      const d = await fresh()
      await withPage(browser, async (p) => {
         await p.setBypassServiceWorker(true) // whatever a service worker caches, this asks the network
         // A shell file with no reader code (the icons are content-hashed; the manifest keeps its name).
         await p.goto(d.baseUrl + "manifest.webmanifest", { waitUntil: "load" })
         expect(d.proxy.log.find((e) => e.url === "/manifest.webmanifest")).toMatchObject({
            status: 200,
            forwarded: true,
         })
         const probe = () =>
            p.evaluate(() =>
               fetch("/api/state").then(
                  (r) => `status ${r.status}`,
                  () => "network error",
               ),
            )
         d.proxy.down(true)
         expect(await probe()).toBe("network error")
         d.proxy.down(false)
         expect(await probe()).toBe("status 200")
      })
   })
})

describe("global setup: the binary under test", () => {
   it("refuses the stub shell, a page with no bundle and a development bundle", () => {
      expect(shellProblem('<head><meta name="drr-webui" content="stub"></head>', null)).toMatch(/stub/)
      expect(shellProblem("<html></html>", null)).toMatch(/no frontend/)
      expect(shellProblem("<html></html>", "navigator.serviceWorker?.getRegistrations()")).toMatch(/development/)
      // Another .register( call (a FinalizationRegistry, say) is not the SW's.
      expect(shellProblem("<html></html>", "new FinalizationRegistry(f).register(o,1)")).toMatch(/development/)
      expect(shellProblem("<html></html>", "navigator.serviceWorker?.register(new URL(y),{type:'module'})")).toBeNull()
      expect(shellProblem("<html></html>", "n.serviceWorker.register(u)")).toBeNull()
   })
})

// Light offline (spec §5.4; step-5 design §10, §13.4 "offline.e2e"; D34,
// RDR-11, RDR-25) through the real service worker in Chrome. "Offline" is the
// fault proxy refusing every connection (kit: d.proxy.down) — below the
// worker, where its own fetches pass too (RDR-16): Puppeteer's offline mode
// would leave them online. So "served from the worker" is proved by the
// proxy's log: nothing that happened while it was down reached serve.
//
//   - after one visit the worker serves the shell, the state, the cached list
//     and a viewed article;
//   - a ★ Saved article the worker pre-cached reads offline, though this
//     device never opened it;
//   - a save made on this device pins the article's self-hosted image, which
//     then loads offline (D34). Only that write pins: a state adopted from the
//     server pins nothing (plan 5i.4, pin-ui.initSavedAssets);
//   - a mark made offline stays queued and is delivered by the next trigger;
//     so is one a 409 answered;
//   - a redirect to a login page is never cached — not as the shell, not as
//     the state, not as an asset — and raises the session prompt;
//   - an /api/export navigation is never cached.
import type { Browser, Page } from "puppeteer"
import { afterAll, afterEach, beforeAll, beforeEach, describe, expect, it } from "vitest"

import { startDrr, type DrrServe } from "../drr-serve"
import { pubDate, rssFeed, type FeedItem } from "../fixtures"
import { feedServer, type FeedServer } from "../harness"
import { clickRow, launchBrowser, waitList, waitReader, waitTitle } from "./helpers"
import { $outbox, api, drain, mark, openPage, quiet, settled, since, sleep, waitController, waitLogged } from "./kit"

// A valid 1×1 PNG: what #selfhost copies into the data dir's assets/.
const PNG = Buffer.from(
   "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==",
   "base64",
)
const READ = /^POST \/api\/read\?i=[0-9a-f]+$/
// The auth proxy's sign-in page, served where a session-expired redirect lands.
const LOGIN = {
   status: 200,
   contentType: "text/html; charset=utf-8",
   body: "<!doctype html><title>Sign in</title><p id=signin>Sign in</p>",
}

// The URL `url` is cached under `cache` (an async predicate the page polls).
const waitCached = (p: Page, cache: string, url: string) =>
   p.waitForFunction(
      async (c, u) => !!(await (await caches.open(c)).match(u)),
      { timeout: 20_000, polling: 200 },
      cache,
      url,
   )
const $popup = (p: Page) =>
   p.evaluate(() => ({
      open: document.querySelector(".srr-popup")?.classList.contains("srr-open") ?? false,
      text: document.querySelector(".srr-popup-text")?.textContent ?? "",
   }))

describe("browser: light offline through the service worker", () => {
   let d: DrrServe
   let feeds: FeedServer
   let browser: Browser
   let instance = ""
   let asset = "" // article 4's self-hosted image, as its content names it

   // A visit that leaves the worker in control and its caches warm: the first
   // load installs it; the reload goes through it.
   const visit = async (hash = "#!") => {
      const [p, close] = await openPage(browser, `${d.baseUrl}${hash}`, { wait: waitList })
      await waitController(p)
      await p.reload({ waitUntil: "load" })
      await waitList(p)
      return [p, close] as const
   }

   beforeAll(async () => {
      d = await startDrr()
      feeds = await feedServer({ "/pic.png": { body: PNG, type: "image/png" } })
      const items: FeedItem[] = Array.from({ length: 6 }, (_, i) => ({
         title: `off title ${i}`,
         link: `http://example.com/off/${i}`,
         guid: `off-${i}`,
         pubDate: pubDate(i),
         content: `<p>off body ${i}</p>` + (i === 4 ? `<img src="${feeds.url}/pic.png" alt="pic">` : ""),
      }))
      feeds.set("/off.xml", rssFeed("Off", items))
      await d.drr("feed", "add", "-t", "Off", "-u", `${feeds.url}/off.xml`, "-p", "#default", "-p", "#selfhost")
      await d.drr("fetch")
      instance = (await api(d).state()).instance
      const body = (await api(d).article(4)).body as { c: string }
      asset = /assets\/[0-9a-f]{2}\/[0-9a-f]{16}\.png/.exec(body.c)?.[0] ?? ""
      expect(asset, "article 4's image was not self-hosted").not.toBe("")
      browser = await launchBrowser()
   })

   beforeEach(() => api(d).reset())
   afterEach(() => d.proxy.reset())

   afterAll(async () => {
      await browser?.close()
      await d?.stop()
      await feeds?.close()
   })

   it("after one visit serves the shell, the state, the list and a viewed article with nothing reaching serve", async () => {
      const [p, close] = await visit()
      try {
         await clickRow(p, "off title 2")
         await waitTitle(p, "off title 2")
         await waitCached(p, `drr-articles-${instance}`, `${d.baseUrl}api/article/2?i=${instance}`)
         await settled(p)
         await p.click(".srr-back")
         await waitList(p)
         await drain(p)
         // The worker's buckets are drr's five (design §10.1), and the stored
         // article is the member as served: gzip, varying on Accept-Encoding.
         const names = await p.evaluate(() => caches.keys())
         expect(names.filter((n) => !/^drr-(shell|api|assets|pinned)-v1$/.test(n))).toEqual([
            `drr-articles-${instance}`,
         ])
         expect(names).toEqual(expect.arrayContaining(["drr-shell-v1", "drr-api-v1"]))
         const stored = await p.evaluate(
            async (c, u) => {
               const hit = await (await caches.open(c)).match(u)
               return hit ? { enc: hit.headers.get("Content-Encoding"), vary: hit.headers.get("Vary") ?? "" } : null
            },
            `drr-articles-${instance}`,
            `${d.baseUrl}api/article/2?i=${instance}`,
         )
         expect(stored?.enc).toBe("gzip")
         expect(stored?.vary).toMatch(/Accept-Encoding/i)

         d.proxy.down(true)
         const at = mark(d)
         await p.reload({ waitUntil: "load" })
         await waitList(p) // the shell, the state and the list, all from the worker
         await clickRow(p, "off title 2")
         await waitReader(p)
         await waitTitle(p, "off title 2")
         expect(await p.$eval(".srr-content", (e) => e.textContent)).toContain("off body 2")
         expect((await $popup(p)).open).toBe(false)
         expect(since(d, at).filter((e) => e.forwarded)).toEqual([])
      } finally {
         d.proxy.reset()
         await close()
      }
   })

   it("a ★ Saved article the worker pre-cached reads offline, though this device never opened it", async () => {
      await api(d).save(5, true) // saved on another device: this one learns it from the state
      const [p, close] = await visit()
      try {
         // The state the reload adopted names 5 in ★ Saved: the worker
         // pre-caches its body (design §10). Its assets are not pinned — only a
         // save made on this device pins (the next case).
         await waitCached(p, `drr-articles-${instance}`, `${d.baseUrl}api/article/5?i=${instance}`)

         d.proxy.down(true)
         const at = mark(d)
         await p.evaluate(() => (location.hash = "#5"))
         await waitReader(p)
         await waitTitle(p, "off title 5")
         expect(await p.$eval(".srr-content", (e) => e.textContent)).toContain("off body 5")
         expect(since(d, at).filter((e) => e.forwarded)).toEqual([])
      } finally {
         d.proxy.reset()
         await close()
      }
   })

   it("a save made on this device pins the article's image, which then loads offline", async () => {
      const [p, close] = await visit()
      try {
         // The row's star: saved.toggleSaved, the one write pin-ui answers with
         // a pin (D34) — article 4 is saved without ever being opened.
         const starred = await p.evaluate((t) => {
            const row = [...document.querySelectorAll(".srr-list a.srr-row")].find(
               (e) => e.querySelector(".srr-row-title")?.textContent === t,
            )
            const star = row?.querySelector<HTMLElement>(".srr-row-star") ?? null
            star?.click()
            return star !== null
         }, "off title 4")
         expect(starred).toBe(true)
         await drain(p)
         expect((await api(d).state()).saved).toEqual([4])
         await waitCached(p, "drr-pinned-v1", `${d.baseUrl}${asset}`)

         d.proxy.down(true)
         const at = mark(d)
         await p.evaluate(() => (location.hash = "#4"))
         await waitReader(p)
         await waitTitle(p, "off title 4")
         await p.waitForFunction(
            () => {
               const img = document.querySelector(".srr-content img") as HTMLImageElement | null
               return !!img && img.complete && img.naturalWidth > 0
            },
            { timeout: 20_000 },
         )
         expect(since(d, at).filter((e) => e.forwarded)).toEqual([])
      } finally {
         d.proxy.reset()
         await close()
      }
   })

   it("a mark made offline stays queued, and the next online trigger delivers it", async () => {
      const [p, close] = await visit()
      try {
         await clickRow(p, "off title 1") // a reading landing: 1 is read
         await waitTitle(p, "off title 1")
         await drain(p)
         expect((await api(d).flags()).get(1)).toBe(true)

         d.proxy.down(true)
         await settled(p)
         await p.keyboard.press("u") // mark the article on screen unread, offline
         await p.waitForFunction(
            () =>
               (JSON.parse(localStorage.getItem("drr-outbox") ?? "{}") as { read?: object }).read?.["1"] !== undefined,
            { timeout: 20_000 },
         )
         await sleep(1_500) // past the idle flush, which fails and keeps it
         expect((await $outbox(p))?.read["1"]?.[0]).toBe(false)
         d.proxy.down(false)
         expect((await api(d).flags()).get(1)).toBe(true) // not delivered yet

         await drain(p, { kick: true }) // the `online` event: the outbox's own trigger
         expect((await api(d).flags()).get(1)).toBe(false)
      } finally {
         await close()
      }
   })

   it("a 409 keeps the mark queued, and the next trigger delivers it", async () => {
      const [p, close] = await visit()
      try {
         d.proxy.fail(READ, { status: 409, body: '{"error":"busy"}' })
         const at = mark(d)
         await clickRow(p, "off title 3")
         await waitTitle(p, "off title 3")
         const [busy] = await waitLogged(d, at, READ)
         await p.waitForFunction(() => localStorage.getItem("drr-outbox") !== null, { timeout: 20_000 })
         await sleep(300)
         expect([busy.status, busy.forwarded]).toEqual([409, false])
         expect((await $outbox(p))?.read["3"]?.[0]).toBe(true) // kept, not dropped
         expect((await api(d).flags()).get(3)).toBe(false)

         await drain(p, { kick: true }) // a kept mark: nothing resends it but a trigger
         expect((await api(d).flags()).get(3)).toBe(true)
      } finally {
         await close()
      }
   })

   it("a redirect to a login page is never cached as the shell, and offline the reader still boots", async () => {
      const [p, close] = await visit()
      try {
         // The auth proxy's answer to an expired session, on the document itself.
         // The login page is armed twice: the navigation to it is passthrough,
         // and with navigation preload on Chrome asks twice — the preload the
         // worker leaves unused, then its own network fetch (measured on 5d's
         // worker).
         d.proxy.fail(/^GET \/$/, { status: 302, redirectTo: "/login" })
         d.proxy.fail(/^GET \/login$/, LOGIN, 2)
         await p.reload({ waitUntil: "load" })
         await p.waitForSelector("#signin", { timeout: 20_000 })
         // The shell the worker keeps is still the reader's 200 document.
         const shell = await p.evaluate(async () => {
            const hit = await (await caches.open("drr-shell-v1")).match(new URL("/", location.href).href)
            return hit ? { status: hit.status, text: await hit.text() } : null
         })
         expect(shell?.status).toBe(200)
         expect(shell?.text).toContain("srr-list")

         d.proxy.reset()
         d.proxy.down(true)
         await p.goto(`${d.baseUrl}#!`, { waitUntil: "load" })
         await waitList(p) // the shell the worker kept is the reader's, not the login page
         expect(await p.$("#signin")).toBeNull()
      } finally {
         d.proxy.reset()
         await close()
      }
   })

   it("a redirect to a login page mid-session raises the session prompt, and the cached state stays a state", async () => {
      const [p, close] = await visit()
      try {
         d.proxy.fail(/^GET \/api\/state$/, { status: 302, redirectTo: "/login" })
         d.proxy.fail(/^GET \/login$/, LOGIN)
         await p.evaluate(() => window.dispatchEvent(new Event("online"))) // a poll
         await p.waitForFunction(() => document.querySelector(".srr-popup")?.classList.contains("srr-open"), {
            timeout: 20_000,
         })
         expect(await $popup(p)).toEqual({ open: true, text: "Your session expired — reload to sign in again" })
         const cached = await p.evaluate(async (url) => {
            const hit = await (await caches.open("drr-api-v1")).match(url)
            return hit ? ((await hit.json()) as { instance?: string }).instance : null
         }, `${d.baseUrl}api/state`)
         expect(cached).toBe(instance)
      } finally {
         d.proxy.reset()
         await close()
      }
   })

   it("an asset redirected to a login page is never cached", async () => {
      const [p, close] = await visit()
      try {
         // The expired session met by article 4's image: the worker's own fetch
         // follows the redirect to a 200 that is the login page, not the image.
         // Armed for every asset request the open may make, so none is served.
         d.proxy.fail(/^GET \/assets\//, { status: 302, redirectTo: "/login" }, 5)
         d.proxy.fail(/^GET \/login$/, LOGIN, 5)
         const at = mark(d)
         await p.evaluate(() => (location.hash = "#4"))
         await waitTitle(p, "off title 4")
         await waitLogged(d, at, /^GET \/login$/)
         await quiet(d)
         await sleep(500) // a put the worker queued after answering would have landed
         const assets = since(d, at, /^GET \/assets\//)
         expect(assets.length).toBeGreaterThan(0)
         expect(assets.every((e) => e.status === 302 && !e.forwarded)).toBe(true)
         const kept = await p.evaluate(async () => {
            const urls: string[] = []
            for (const n of ["drr-assets-v1", "drr-pinned-v1"])
               for (const r of await (await caches.open(n)).keys()) urls.push(r.url)
            return urls
         })
         expect(kept).not.toContain(`${d.baseUrl}${asset}`)
      } finally {
         d.proxy.reset()
         await close()
      }
   })

   it("an /api/export navigation is never cached", async () => {
      const [p, close] = await visit()
      try {
         const at = mark(d)
         await p.evaluate(() => {
            location.href = "/api/export" // an attachment: Chrome downloads it, the page stays
         })
         const [exp] = await waitLogged(d, at, /^GET \/api\/export$/)
         await sleep(500)
         expect(exp.forwarded).toBe(true)
         const state = await p.evaluate(async () => {
            const names = await caches.keys()
            const urls: string[] = []
            for (const n of names) for (const r of await (await caches.open(n)).keys()) urls.push(r.url)
            const shell = await (await caches.open("drr-shell-v1")).match(new URL("/", location.href).href)
            return { urls, shell: shell ? await shell.text() : "" }
         })
         expect(state.urls.filter((u) => u.includes("/api/export"))).toEqual([])
         expect(state.shell).toContain("srr-list") // still the reader's document, not the OPML
      } finally {
         await close()
      }
   })
})

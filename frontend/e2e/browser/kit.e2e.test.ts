// The kit's own suite (plan 5k, Decision 5k-a). Every scenario file asserts
// marks through api(d) and counts requests through since(): a kit that only
// looks right would make all of them vacuous. These cases need no reader at
// all — the API answers from the test process, and the page cases only read
// localStorage — so they hold whatever the embedded reader does. The page
// cases open a 404 text document on serve's origin (there is no admin page
// any more, and the reader is the one document serve ships), which runs no
// reader code: the reader's own outbox flushes and drops a foreign queue,
// which would race drain()'s timeout case. The last two open the reader,
// because what they pin is how drain() leaves it: ready for the next key.
import type { Browser } from "puppeteer"
import { afterAll, beforeAll, describe, expect, it } from "vitest"

import { startDrr, type DrrServe } from "../drr-serve"
import { nItems, rssFeed } from "../fixtures"
import { feedServer, type FeedServer } from "../harness"
import { launchBrowser, waitReader, waitTitle } from "./helpers"
import { api, drain, fetchInTurn, mark, openPage, quiet, settled, since, sleep, waitFlag, waitLogged } from "./kit"

describe("browser kit: the read API, the proxy log and the page helpers", () => {
   let d: DrrServe
   let feeds: FeedServer
   let browser: Browser

   beforeAll(async () => {
      d = await startDrr()
      feeds = await feedServer({
         "/a.xml": rssFeed("Alpha", nItems(3, "alpha", 0)),
         "/b.xml": rssFeed("Beta", nItems(2, "beta", 10)),
      })
      await d.drr("feed", "add", "-t", "Alpha", "-u", `${feeds.url}/a.xml`)
      await d.drr("feed", "add", "-t", "Beta", "-g", "bee", "-u", `${feeds.url}/b.xml`)
      await fetchInTurn(d, 2)
      browser = await launchBrowser()
   })

   afterAll(async () => {
      await browser?.close()
      await d?.stop()
      await feeds?.close()
   })

   it("reads the state, a lane page and an article of the data dir", async () => {
      const a = api(d)
      const st = await a.state()
      expect(st.last_id).toBe(4)
      expect(Object.values(st.feeds).map((f) => [f.title, f.tag, f.total, f.unread])).toEqual([
         ["Alpha", "", 3, 3],
         ["Beta", "bee", 2, 2],
      ])
      const p = await a.list([
         ["lane", "t:bee"],
         ["unread", 0],
         ["at", "newest"],
      ])
      expect(p.cards.map((c) => c.t)).toEqual(["beta title 1", "beta title 0"])
      const art = await a.article(0)
      expect(art.status).toBe(200)
      expect(art.body).toMatchObject({ f: 0, t: "alpha title 0", l: "http://example.com/alpha/0" })
      expect((await a.article(99)).status).toBe(404)
   })

   it("walks every live card in id order, and finds an id by its title (id 0 included)", async () => {
      const a = api(d)
      expect((await a.cards()).map((c) => c.id)).toEqual([0, 1, 2, 3, 4])
      expect(await a.idOf("alpha title 0")).toBe(0)
      expect(await a.idOf("beta title 1")).toBe(4)
      await expect(a.idOf("no such title")).rejects.toThrow(/no live article/)
   })

   it("pages past the 100-card limit: cards() and reset() see every live article", async () => {
      // A data dir of its own, so the 150 articles leave the shared one alone.
      const big = await startDrr()
      try {
         feeds.set("/big.xml", rssFeed("Big", nItems(150, "big")))
         await big.drr("feed", "add", "-t", "Big", "-u", `${feeds.url}/big.xml`)
         await big.drr("fetch")
         const a = api(big)
         expect((await a.cards()).map((c) => c.id)).toEqual([...Array(150).keys()])
         await a.read([0, 120, 149], true)
         expect([...(await a.flags())].filter(([, r]) => r).map(([id]) => id)).toEqual([0, 120, 149])
         await a.reset()
         expect([...(await a.flags()).values()].some((r) => r)).toBe(false)
      } finally {
         await big.stop()
      }
   })

   it("marks on the server, reports the flags, and reset() undoes reads and saves", async () => {
      const a = api(d)
      const m = await a.read([0, 3], true)
      expect([...m.changed].sort()).toEqual([0, 3])
      await a.save(2, true)
      await a.save(0, true)
      expect((await a.state()).saved).toEqual([2, 0])
      expect([...(await a.flags())]).toEqual([
         [0, true],
         [1, false],
         [2, false],
         [3, true],
         [4, false],
      ])
      await waitFlag(d, 3, true)
      await a.reset()
      expect([...(await a.flags()).values()].every((r) => !r)).toBe(true)
      expect((await a.state()).saved).toEqual([])
      await expect(waitFlag(d, 1, true, 300)).rejects.toThrow(/read=false on the server, want true/)
   })

   it("counts the proxy log by route from a mark, and waits for it", async () => {
      const at = mark(d)
      await api(d).state()
      await api(d).list([
         ["lane", "all"],
         ["unread", 1],
         ["at", "first_unread"],
      ])
      expect(since(d, at).map((e) => e.method + " " + e.url.split("?")[0])).toEqual([
         "GET /api/state",
         "GET /api/state",
         "GET /api/list",
      ])
      expect(since(d, at, /^GET \/api\/list\?lane=all&unread=1&at=first_unread&i=\w+$/)).toHaveLength(1)
      expect(since(d, at, /^POST /)).toHaveLength(0)
      const late = mark(d)
      const later = new Promise<Response>((r) => setTimeout(() => r(fetch(d.baseUrl + "api/state")), 100))
      expect(await waitLogged(d, late, /^GET \/api\/state$/)).toHaveLength(1)
      expect((await later).status).toBe(200)
      await expect(waitLogged(d, late, /^GET \/nothing/, 1, 200)).rejects.toThrow(/timed out waiting/)
   })

   it("quiet() waits for a request the proxy is holding", async () => {
      const h = d.proxy.hold(/^GET \/api\/state$/)
      const at = mark(d)
      const pending = fetch(d.baseUrl + "api/state")
      await waitLogged(d, at, /^GET \/api\/state$/)
      let done = false
      const q = quiet(d).then(() => (done = true))
      await sleep(200)
      expect(done).toBe(false)
      h.release()
      await q
      expect((await pending).status).toBe(200)
      d.proxy.reset()
   })

   it("openPage seeds localStorage before the app's first script, once", async () => {
      const [p, close] = await openPage(browser, `${d.baseUrl}nothing-here`, {
         storage: { "srr-unread-only": "0", "kit-probe": "a" },
      })
      try {
         expect(await p.evaluate(() => localStorage.getItem("kit-probe"))).toBe("a")
         await p.evaluate(() => localStorage.setItem("kit-probe", "b"))
         await p.reload({ waitUntil: "load" })
         expect(await p.evaluate(() => localStorage.getItem("kit-probe"))).toBe("b")
      } finally {
         await close()
      }
   })

   it("drain() resolves once the page's outbox key is gone, and times out while it stays", async () => {
      const [p, close] = await openPage(browser, `${d.baseUrl}nothing-here`)
      try {
         await p.evaluate(() => {
            localStorage.setItem("drr-outbox", '{"i":"x","read":{},"saved":[],"lane":[]}')
            setTimeout(() => localStorage.removeItem("drr-outbox"), 300)
         })
         await drain(p)
         await p.evaluate(() => {
            const keep = () => localStorage.setItem("drr-outbox", '{"i":"x","read":{},"saved":[],"lane":[]}')
            keep()
            setInterval(keep, 50)
         })
         await expect(drain(p, 400)).rejects.toThrow()
         await p.evaluate(() => {
            for (let k = 0; k < 10_000; k++) clearInterval(k)
            localStorage.removeItem("drr-outbox")
         })
      } finally {
         await close()
      }
   })

   // A refresh poll holds the app's navigation mutex until it has taken its
   // state answer, and app.ts's guard() drops a key that meets it. drain()
   // starts none, so the key right after it lands even when the page takes
   // every state answer a second late (found by the 5k triage).
   it("drain() starts no refresh poll: the key right after it lands, however late the page takes a state answer", async () => {
      await api(d).reset()
      const [p, close] = await openPage(browser, `${d.baseUrl}#0`, { wait: waitReader })
      try {
         await waitTitle(p, "alpha title 0")
         await p.evaluate(() => {
            const real = window.fetch
            window.fetch = async (...a: Parameters<typeof fetch>) => {
               const r = await real(...a)
               const url = a[0] instanceof Request ? a[0].url : String(a[0])
               if (new URL(url, location.href).pathname === "/api/state") await new Promise((s) => setTimeout(s, 1_000))
               return r
            }
         })
         await settled(p)
         await p.keyboard.press("ArrowRight") // a reading landing: its mark is queued
         await waitTitle(p, "alpha title 1")
         await drain(p)
         expect((await api(d).flags()).get(1)).toBe(true)
         await p.keyboard.press("ArrowRight")
         await waitTitle(p, "alpha title 2")
      } finally {
         await close()
      }
   })

   it("drain({ kick: true }) delivers a queue a failed round kept, and returns once the poll it starts has its answer", async () => {
      await api(d).reset()
      const [p, close] = await openPage(browser, `${d.baseUrl}#0`, { wait: waitReader })
      try {
         await waitTitle(p, "alpha title 0")
         d.proxy.fail(/^POST \/api\/read\?/, { status: 409, body: '{"error":"busy"}' })
         const at = mark(d)
         await settled(p)
         await p.keyboard.press("ArrowRight")
         await waitTitle(p, "alpha title 1")
         await waitLogged(d, at, /^POST \/api\/read\?/) // the idle flush meets the 409…
         await sleep(300)
         expect(await p.evaluate(() => localStorage.getItem("drr-outbox"))).not.toBeNull() // …and keeps the mark
         // The poll `online` starts takes a second to be answered.
         const held = d.proxy.hold(/^GET \/api\/state$/)
         setTimeout(() => held.release(), 1_000)
         await drain(p, { kick: true })
         await p.keyboard.press("ArrowRight")
         await waitTitle(p, "alpha title 2")
         expect((await api(d).flags()).get(1)).toBe(true)
      } finally {
         d.proxy.reset()
         await close()
      }
   })
})

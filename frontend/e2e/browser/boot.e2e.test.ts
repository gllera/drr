// The boot over the read API (spec §5.1; step-5 design §4.4, §13.4 "boot.e2e";
// plan 5h's 5h-o). With an instance persisted from an earlier visit, boot sends
// the landing list — and the article, for a #pos — BESIDE GET /api/state
// rather than after it, and the first route consumes those answers without
// asking again. Without one, the list follows the state. A #pos naming an
// article that is gone lands on its lane's not-started placeholder, a hash
// naming a lane that is gone lands on all;
// a q: hash under the 3-letter rule asks the server nothing. A boot the server
// refuses, or one whose session expired, offers a Reload that reloads.
//
// "Beside" is proved with the proxy, not with a stopwatch: GET /api/state is
// HELD, and the list and the article must reach the proxy while it is. A boot
// that awaited the state first would send nothing until the release.
import type { Browser } from "puppeteer"
import { afterAll, afterEach, beforeAll, beforeEach, describe, expect, it } from "vitest"

import { startDrr, type DrrServe } from "../drr-serve"
import { nItems, rssFeed } from "../fixtures"
import { feedServer, type FeedServer } from "../harness"
import { $rowTitles, launchBrowser, waitList, waitReader, waitTitle } from "./helpers"
import { api, fetchInTurn, mark, openPage, since, sleep, waitController, waitLogged } from "./kit"

// Feeds seeded in turn (fetchInTurn, D75): ids 0-2 = news (tag world), 3-5 = sport; 6-7 = gone, whose feed is removed
// below, so 6 answers 410 and the lane f:2 no longer exists.
const news = nItems(3, "news", 0)
const sport = nItems(3, "sport", 10)
const gone = nItems(2, "gone", 20)

const ALL_TITLES = ["sport title 2", "sport title 1", "sport title 0", "news title 2", "news title 1", "news title 0"]
const STATE = /^GET \/api\/state$/

describe("browser: boot over the read API", () => {
   let d: DrrServe
   let feeds: FeedServer
   let browser: Browser

   beforeAll(async () => {
      d = await startDrr()
      feeds = await feedServer({
         "/news.xml": rssFeed("News", news),
         "/sport.xml": rssFeed("Sport", sport),
         "/gone.xml": rssFeed("Gone", gone),
      })
      await d.drr("feed", "add", "-t", "News", "-g", "world", "-u", `${feeds.url}/news.xml`)
      await d.drr("feed", "add", "-t", "Sport", "-u", `${feeds.url}/sport.xml`)
      await d.drr("feed", "add", "-t", "Gone", "-u", `${feeds.url}/gone.xml`)
      await fetchInTurn(d, 3)
      await d.drr("feed", "rm", "2", "--force")
      // The premises, stated: six live articles, 6 and 7 allocated and gone.
      const st = await api(d).state()
      expect(st.last_id).toBe(7)
      expect(Object.keys(st.feeds)).toEqual(["0", "1"])
      expect((await api(d).article(6)).status).toBe(410)
      browser = await launchBrowser()
   })

   beforeEach(() => api(d).reset())
   afterEach(() => d.proxy.reset())

   afterAll(async () => {
      await browser?.close()
      await d?.stop()
      await feeds?.close()
   })

   // drr serves the shell with `script-src 'self'`; Parcel once wrote an inline
   // import map into it, which the browser refused on every boot (a CSP
   // violation in the console) while nothing needed it
   // (parcel/optimizer-no-importmap.js). A boot breaks no CSP rule, and the
   // service worker, resolved by a relative URL, still installs and controls.
   it("breaks no rule of the shell's CSP and still installs the service worker", async () => {
      const ctx = await browser.createBrowserContext()
      const p = await ctx.newPage()
      const logged: string[] = []
      p.on("console", (m) => {
         if (/Content Security Policy/i.test(m.text())) logged.push(m.text())
      })
      await p.evaluateOnNewDocument(() => {
         const seen: string[] = []
         ;(window as unknown as { __csp: string[] }).__csp = seen
         document.addEventListener("securitypolicyviolation", (e) =>
            seen.push(`${e.violatedDirective} ${e.blockedURI}`),
         )
      })
      try {
         await p.goto(`${d.baseUrl}#!`, { waitUntil: "load" })
         await waitList(p)
         await waitController(p)
         expect(await p.evaluate(() => (window as unknown as { __csp: string[] }).__csp)).toEqual([])
         expect(logged).toEqual([])
      } finally {
         await ctx.close()
      }
   })

   it("with a persisted instance, sends the landing list and the #pos article beside the state, which it fetches once", async () => {
      // The first visit persists the instance (drr-instance) and installs the
      // service worker, which controls every load after it.
      const [p, close] = await openPage(browser, `${d.baseUrl}#!`, { wait: waitList })
      try {
         await waitController(p)
         expect(await p.evaluate(() => localStorage.getItem("drr-instance"))).toBe((await api(d).state()).instance)
         await p.goto("about:blank")

         const at = mark(d)
         const held = d.proxy.hold(STATE)
         await p.goto(`${d.baseUrl}#4`, { waitUntil: "domcontentloaded" })
         // Both reach serve's proxy while the state is still unanswered…
         const list = await waitLogged(d, at, /^GET \/api\/list\?lane=all&unread=1&at=4&i=[0-9a-f]+$/)
         const article = await waitLogged(d, at, /^GET \/api\/article\/4\?i=[0-9a-f]+$/)
         const state = since(d, at, STATE)
         expect(state).toHaveLength(1)
         expect(Number.isNaN(state[0].end), "the state was answered before the list was sent").toBe(true)
         expect(list).toHaveLength(1)
         expect(article).toHaveLength(1)
         held.release()

         await waitReader(p)
         await waitTitle(p, "sport title 1")
         // …the first route consumed them (no second list or article request),
         // and the shell's preload WAS the boot's state request.
         expect(since(d, at, /^GET \/api\/list\?lane=all&unread=1&at=4&/)).toHaveLength(1)
         expect(since(d, at, /^GET \/api\/article\/4\?/)).toHaveLength(1)
         expect(since(d, at, STATE)).toHaveLength(1)
      } finally {
         await close()
      }
   })

   it("without a persisted instance, sends the landing list only once the state has answered", async () => {
      const at = mark(d)
      const held = d.proxy.hold(STATE)
      const [p, close] = await openPage(browser, `${d.baseUrl}#!`, { until: "domcontentloaded" })
      try {
         await waitLogged(d, at, STATE)
         await sleep(800) // ample time for a list sent beside the state to arrive
         expect(since(d, at, /^GET \/api\/list\?/)).toHaveLength(0)
         held.release()
         await waitList(p)
         const [state] = since(d, at, STATE)
         const [list] = since(d, at, /^GET \/api\/list\?lane=all&unread=1&at=first_unread&i=[0-9a-f]+$/)
         expect(list.start).toBeGreaterThanOrEqual(state.end)
         expect(await $rowTitles(p)).toEqual(ALL_TITLES)
      } finally {
         await close()
      }
   })

   it("a #pos naming an expired article lands on the lane's placeholder, with the one article request boot sent", async () => {
      const [p, close] = await openPage(browser, `${d.baseUrl}#!`, { wait: waitList })
      try {
         await p.goto("about:blank")
         const at = mark(d)
         await p.goto(`${d.baseUrl}#6`, { waitUntil: "load" })
         // A pos the lane cannot hold lands on the not-started placeholder (spec
         // 2026-10-19 §4): the reader surface, no article, all's six unread
         // armed behind Next. Nothing is shown, so nothing is marked.
         await p.waitForFunction(
            () => {
               const r = document.querySelector<HTMLElement>(".srr-reader")
               return !!r && !r.hidden && r.classList.contains("srr-reader-empty")
            },
            { timeout: 20_000 },
         )
         expect(await p.$eval(".srr-reader .srr-empty-eyebrow", (e) => e.textContent)).toBe("All")
         expect(await p.$eval(".srr-reader .srr-empty-msg", (e) => e.textContent)).toBe(
            "6 unread. Tap Next to start reading.",
         )
         // The placeholder's hash is the lane's LIST hash, never the dead pos: for
         // the unscoped lane that is `#` alone, which location.hash reads as "".
         expect(await p.evaluate(() => [location.hash, location.href.endsWith("#")])).toEqual(["", true])
         const asked = since(d, at, /^GET \/api\/article\/6\?/)
         expect(asked).toHaveLength(1) // boot's, beside the state; never asked again
         expect(asked[0].status).toBe(410)
         expect(await p.$eval(".srr-popup", (e) => (e as HTMLDialogElement).open)).toBe(false)
      } finally {
         await close()
      }
   })

   it("a hash naming a lane that is gone lands on all", async () => {
      // #!2 is the removed feed's lane; #!nosuch a tag no feed carries.
      for (const hash of ["#!2", "#!nosuch"]) {
         const [p, close] = await openPage(browser, `${d.baseUrl}${hash}`, { wait: waitList })
         try {
            expect(await $rowTitles(p), hash).toEqual(ALL_TITLES)
         } finally {
            await close()
         }
      }
   })

   it("a q: hash under the 3-letter rule asks the server for nothing and shows the note", async () => {
      const at = mark(d)
      const [p, close] = await openPage(browser, `${d.baseUrl}#!q%3Ade`)
      try {
         await p.waitForFunction(() => document.body.classList.contains("srr-searching"), { timeout: 20_000 })
         await p.waitForFunction(
            () => {
               const n = document.querySelector<HTMLElement>(".srr-search-note")
               return !!n && !n.hidden && n.textContent === "Type at least 3 letters"
            },
            { timeout: 20_000 },
         )
         expect(since(d, at, /^GET \/api\/list\?lane=search/)).toHaveLength(0)
      } finally {
         await close()
      }
   })

   it("a boot the server refuses offers a Reload that reloads", async () => {
      d.proxy.fail(STATE, { status: 500, body: '{"error":"boom"}' })
      const [p, close] = await openPage(browser, `${d.baseUrl}#!`)
      try {
         await p.waitForSelector(".srr-popup[open]", { timeout: 20_000 })
         expect(await p.$eval(".srr-popup-retry", (e) => e.textContent)).toBe("Reload")
         await p.evaluate(() => ((window as unknown as { __k?: number }).__k = 1))
         await Promise.all([p.waitForNavigation({ waitUntil: "load" }), p.click(".srr-popup-retry")])
         await waitList(p) // the fault is spent: this boot succeeds
         expect(await p.evaluate(() => (window as unknown as { __k?: number }).__k)).toBeUndefined()
      } finally {
         await close()
      }
   })

   it("a session that expired before the boot prompts once, and its Reload reloads", async () => {
      // An auth proxy's answer to an expired session: a redirect to its login page.
      d.proxy.fail(STATE, { status: 302, redirectTo: "/login" })
      d.proxy.fail(/^GET \/login$/, {
         status: 200,
         contentType: "text/html; charset=utf-8",
         body: "<!doctype html><title>Sign in</title><p>Sign in</p>",
      })
      const [p, close] = await openPage(browser, `${d.baseUrl}#!`)
      try {
         await p.waitForSelector(".srr-popup[open]", { timeout: 20_000 })
         expect(await p.$eval(".srr-popup-text", (e) => e.textContent)).toBe(
            "Your session expired — reload to sign in again",
         )
         expect(await p.$eval(".srr-popup-retry", (e) => e.textContent)).toBe("Reload")
         await p.evaluate(() => ((window as unknown as { __k?: number }).__k = 1))
         await Promise.all([p.waitForNavigation({ waitUntil: "load" }), p.click(".srr-popup-retry")])
         await waitList(p)
         expect(await p.evaluate(() => (window as unknown as { __k?: number }).__k)).toBeUndefined()
      } finally {
         await close()
      }
   })
})

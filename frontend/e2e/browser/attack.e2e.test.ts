// The reader attack corpus (spec §2.6 items 0-4, §6; step-5 design §13.4
// "attack.e2e"): feed content that would make the browser request the
// reader's own origin — the srr fix's zero-click shell execution was exactly
// `<img src="/api/preview?ingest=…">` — must make it request NOTHING there but
// the reader's own routes. Two feeds carry the payloads: one through the
// default pipeline (#sanitize, then #minify), one with #minify alone, so the
// reader's own sanitizer meets what the writer would have stripped.
//
// The items' links name the reader's origin, so the writer absolutizes their
// relative refs onto it (it resolves content against the item link at ingest):
// what reaches the reader is http://127.0.0.1:<proxy>/api/… — the page's own
// server, which sanitize.ts's routeContentUrl must drop. Every payload carries an
// `atk=` marker, so the proxy's log shows any that got through, whether the
// page or its service worker sent it; serve's own guard (403 on a non-fetch
// destination) is not what this case tests.
import type { Browser, Page } from "puppeteer"
import { afterAll, beforeAll, describe, expect, it } from "vitest"

import { startDrr, type DrrServe } from "../drr-serve"
import { HOSTILE_HTML, pubDate, rssFeed, type FeedItem } from "../fixtures"
import { feedServer, type FeedServer } from "../harness"
import { clickRow, launchBrowser, waitList, waitTitle } from "./helpers"
import { api, fetchInTurn, mark, openPage, quiet, settled, since, sleep } from "./kit"

// Paths this origin answers that the reader itself may request.
const OWN_API = /^\/api\/(state|list|article\/\d+|read|read\/lane|saved)$/
const SHELL = /^\/(index\.html|manifest\.webmanifest|[\w-]+\.[0-9a-f]{8,}\.[a-z0-9]+)?$/
const ASSET = /^\/assets\/[0-9a-f]{2}\/[0-9a-f]{16}\.[A-Za-z0-9]+$/

const corpus = (origin: string) =>
   `<p>attack body</p>` +
   `<img src="/api/preview?url=x&ingest=touch%20pwned&atk=1">` +
   `<img src="${origin}api/preview?url=x&ingest=touch%20pwned&atk=2">` +
   `<img src="/api/export?atk=3">` +
   `<a href="http://example.org/z" ping="/api/fetch?atk=4">a link that pings</a>` +
   `<form action="/api/read?atk=5" method="post"><input name="ids" value="0"><button>go</button></form>` +
   `<video poster="/api/state?atk=6" controls></video>` +
   `<img src="/assets/../drr.db?atk=7">` +
   HOSTILE_HTML

const $pwned = (p: Page) => p.evaluate(() => (window as unknown as { __pwned?: unknown }).__pwned)

describe("browser: the reader attack corpus", () => {
   let d: DrrServe
   let feeds: FeedServer
   let browser: Browser

   beforeAll(async () => {
      d = await startDrr()
      const item = (feed: string, i: number): FeedItem => ({
         title: `${feed} attack ${i}`,
         link: `${d.baseUrl}item/${feed}/${i}`,
         guid: `${feed}-${i}`,
         pubDate: pubDate(i),
         content: corpus(d.baseUrl),
      })
      feeds = await feedServer({
         "/sane.xml": rssFeed("Sanitized", [item("sane", 0)]),
         "/raw.xml": rssFeed("Raw", [item("raw", 1)]),
         "/calm.xml": rssFeed("Calm", [{ ...item("calm", 2), content: "<p>calm body</p>" }]),
      })
      await d.drr("feed", "add", "-t", "Sanitized", "-u", `${feeds.url}/sane.xml`)
      await d.drr("feed", "add", "-t", "Raw", "-u", `${feeds.url}/raw.xml`, "-p", "#minify")
      await d.drr("feed", "add", "-t", "Calm", "-u", `${feeds.url}/calm.xml`)
      await fetchInTurn(d, 3)
      // The premise, stated: the stored payloads name the reader's origin.
      const raw = (await api(d).article(1)).body as { c: string }
      expect(raw.c).toContain(`${d.baseUrl}api/preview?`)
      expect(raw.c).toContain("ping=")
      expect(raw.c).toContain("<script>")
      browser = await launchBrowser()
   })

   afterAll(async () => {
      await browser?.close()
      await d?.stop()
      await feeds?.close()
   })

   it("opening the hostile articles requests nothing on the reader's origin but its own routes", async () => {
      const at = mark(d)
      const [p, close] = await openPage(browser, `${d.baseUrl}#!`, {
         storage: { "srr-unread-only": "0" },
         wait: waitList,
      })
      try {
         // Each article in turn, so each is also the NEXT article of the one
         // before it: the neighbour prefetch routes its media first.
         for (const t of ["sane attack 0", "raw attack 1", "calm attack 2"]) {
            await clickRow(p, t)
            await waitTitle(p, t)
            await settled(p)
            if (t !== "calm attack 2") {
               // The rendered article carries none of the active payloads.
               expect(
                  await p.$$eval(
                     ".srr-content script, .srr-content form, .srr-content a[ping], .srr-content [onerror]",
                     (e) => e.length,
                  ),
               ).toBe(0)
            }
            await p.click(".srr-back")
            await waitList(p)
         }
         expect(await $pwned(p)).toBeUndefined()
         // A reload replays the boot over the same store (its prefetch included).
         await p.reload({ waitUntil: "load" })
         await waitList(p)
         await sleep(1_000) // what a late media load would need
         await quiet(d)

         const seen = since(d, at)
         const marked = seen.filter((e) => e.url.includes("atk="))
         expect(marked.map((e) => `${e.method} ${e.url}`)).toEqual([])
         const foreign = seen
            .map((e) => ({ m: e.method, path: e.url.split("?")[0] }))
            .filter(({ path }) => !OWN_API.test(path) && !SHELL.test(path) && !ASSET.test(path))
         expect(foreign).toEqual([])
         expect(await $pwned(p)).toBeUndefined()
      } finally {
         await close()
      }
   })
})

// A new instance under an open page, as a restore or a swapped data dir makes
// one (spec §4.4, §5.4; step-5 design §4.3, §13.4 "instance.e2e"; RDR-30,
// 5i-i). A second data dir is built by the SAME script with different article
// bodies — the same ids, a new instance — under its own drr serve, which is
// then stopped; restart({dir}) swaps it in under the same origin while the
// page is open. The next poll adopts the new instance, which resets every
// per-instance cache: the lane windows, the outbox (its queue names the old
// instance), the article LRU, the worker's drr-articles-<old>, drr-instance,
// and the player's persisted episode.
//
// The article at a previously viewed id must show the NEW body: the old one
// sat in the article LRU, in drr-articles-<old> and in the HTTP cache, and only
// the instance in the key keeps the reader from showing it (§15 #21).
import { rmSync } from "node:fs"
import type { Browser, Page } from "puppeteer"
import { afterAll, afterEach, beforeAll, beforeEach, describe, expect, it } from "vitest"

import { startDrr, type DrrServe } from "../drr-serve"
import { pubDate, rssFeed, wavBytes, type FeedItem } from "../fixtures"
import { feedServer, makeDataDir, type FeedServer } from "../harness"
import { AUTOPLAY, clickRow, launchBrowser, waitList, waitReader, waitTitle } from "./helpers"
import { api, drain, openPage, settled, sleep, waitController } from "./kit"

const EPISODE = "inst title 3"

// The script both data dirs are built by: four articles, ids 0-3, whose bodies
// name the build; article 3 carries an episode. The pipe self-hosts it
// (#selfhost), so drr serve answers its Range requests: the feed server answers
// none, and a fresh media element could not seek to a restored position.
const items = (build: string, wav: string): FeedItem[] =>
   Array.from({ length: 4 }, (_, i) => ({
      title: `inst title ${i}`,
      link: `http://example.com/inst/${i}`,
      guid: `inst-${i}`,
      pubDate: pubDate(i),
      content: `<p>${build} body ${i}</p>` + (i === 3 ? `<audio src="${wav}" controls></audio>` : ""),
   }))

const waitBody = (p: Page, text: string) =>
   p.waitForFunction(
      (t) => (document.querySelector(".srr-content")?.textContent ?? "").includes(t),
      { timeout: 20_000 },
      text,
   )
const $caches = (p: Page) => p.evaluate(() => caches.keys())

describe("browser: a new instance swapped in under the open page", () => {
   let d: DrrServe
   let feeds: FeedServer
   let browser: Browser
   let dirA = ""
   let dirB = ""
   let instA = ""
   let instB = ""

   beforeAll(async () => {
      feeds = await feedServer({ "/tick.wav": { body: wavBytes(120), type: "audio/wav" } })
      const wav = `${feeds.url}/tick.wav`
      feeds.set("/inst.xml", rssFeed("Inst", items("first", wav)))
      d = await startDrr()
      dirA = d.dir
      await d.drr("feed", "add", "-t", "Inst", "-u", `${feeds.url}/inst.xml`, "-p", "#default", "-p", "#selfhost")
      await d.drr("fetch")
      instA = (await api(d).state()).instance

      // The same script, other bodies, under its own serve — then stopped (D38).
      feeds.set("/inst.xml", rssFeed("Inst", items("second", wav)))
      dirB = makeDataDir()
      const b = await startDrr({ dir: dirB })
      try {
         await b.drr("feed", "add", "-t", "Inst", "-u", `${feeds.url}/inst.xml`, "-p", "#default", "-p", "#selfhost")
         await b.drr("fetch")
         instB = (await api(b).state()).instance
         expect((await api(b).article(2)).body).toMatchObject({ t: "inst title 2", c: "<p>second body 2" })
      } finally {
         await b.stop()
      }
      expect(instB).not.toBe(instA)
      expect((await api(d).article(2)).body).toMatchObject({ t: "inst title 2", c: "<p>first body 2" })
      // The player starts real playback from its chip (player.e2e's recipe).
      browser = await launchBrowser([AUTOPLAY])
   })

   // Every case starts on the first build, all unread.
   beforeEach(async () => {
      await d.restart({ dir: dirA })
      await api(d).reset()
   })
   afterEach(() => d.proxy.reset())

   afterAll(async () => {
      await browser?.close()
      await d?.stop() // removes dirA, which startDrr made; dirB is the file's own
      if (dirB) rmSync(dirB, { recursive: true, force: true })
      await feeds?.close()
   })

   it("the next poll resets the windows and the outbox, shows the new body at the same id, and drops the old caches", async () => {
      const [p, close] = await openPage(browser, `${d.baseUrl}#!`, {
         storage: { "srr-unread-only": "0" },
         wait: waitList,
      })
      try {
         await waitController(p)
         // The worker took control after the boot's GET /api/state, and it knows
         // the instance only from a state it served (design §10.2), so a body
         // fetched before its next one is never cached. A reload boots under it.
         await p.reload({ waitUntil: "load" })
         await waitList(p)
         // Read 1 under the first instance: its row greys in this window.
         await clickRow(p, "inst title 1")
         await waitTitle(p, "inst title 1")
         await settled(p)
         await p.click(".srr-back")
         await waitList(p)
         await drain(p)

         // A mark the server keeps refusing stays queued under the old instance.
         d.proxy.fail(/^POST \/api\/read\?/, { status: 409, body: '{"error":"busy"}' }, 1000)
         // View 2: its body is in the article LRU and in drr-articles-<old>.
         await clickRow(p, "inst title 2")
         await waitBody(p, "first body 2")
         await p.waitForFunction(
            async (u) => !!(await (await caches.open(u.cache)).match(u.url)),
            { timeout: 20_000, polling: 200 },
            { cache: `drr-articles-${instA}`, url: `${d.baseUrl}api/article/2?i=${instA}` },
         )
         await p.waitForFunction(() => localStorage.getItem("drr-outbox") !== null, { timeout: 20_000 })
         await sleep(1_500) // the idle flush meets the 409 and keeps the mark

         // The new instance, swapped in under the open page; then a poll.
         await d.restart({ dir: dirB })
         await p.evaluate(() => window.dispatchEvent(new Event("online")))

         // The re-route shows id 2's NEW body; the instance is the new one.
         await waitBody(p, "second body 2")
         expect(await p.evaluate(() => localStorage.getItem("drr-instance"))).toBe(instB)
         // The old queue is gone, not relabelled: it named the old instance. What
         // the outbox may hold now is the re-route's OWN mark of 2 under the new
         // instance (shown means read, D79), still queued while the 409 is armed:
         // a queue naming the new instance with nothing of the old one's entries.
         await p.waitForFunction(
            (inst) => {
               const raw = localStorage.getItem("drr-outbox")
               if (raw === null) return true
               const q = JSON.parse(raw) as { i: string; read: Record<string, unknown> }
               return q.i === inst && !("1" in q.read)
            },
            { timeout: 20_000 },
            instB,
         )
         // The worker dropped the old instance's articles after the new state.
         await p.waitForFunction(
            (old) => caches.keys().then((names) => !names.includes(old)),
            { timeout: 20_000, polling: 200 },
            `drr-articles-${instA}`,
         )
         expect(await $caches(p)).not.toContain(`drr-articles-${instA}`)

         // A fresh window: id 1, read under the old instance, is unread here.
         await settled(p)
         await p.click(".srr-back")
         await waitList(p)
         await p.waitForFunction(
            () => document.querySelector('.srr-list a.srr-row[data-chron="1"]')?.classList.contains("srr-row-unread"),
            { timeout: 20_000 },
         )
         d.proxy.reset()
         await drain(p)
         // Nothing of the old queue reached the new store: 1 stays unread. 2 is
         // the re-route's own mark under the new instance (shown means read).
         expect([...(await api(d).flags())].filter(([, r]) => r).map(([id]) => id)).toEqual([2])
      } finally {
         await close()
      }
   })

   it("a swapped data dir drops the persisted episode, and a reload restores nothing of it", async () => {
      const [p, close] = await openPage(browser, `${d.baseUrl}#!`, { wait: waitList })
      try {
         // Queue and pause the episode under the first instance.
         await clickRow(p, EPISODE)
         await waitTitle(p, EPISODE)
         await p.waitForFunction(() => !!document.querySelector(".srr-content .srr-queue-chip"), { timeout: 20_000 })
         await p.click(".srr-content .srr-queue-chip")
         await p.waitForFunction(
            () => (document.querySelector(".srr-content audio") as HTMLAudioElement | null)?.paused === false,
            { timeout: 20_000 },
         )
         await p.evaluate(() => (document.querySelector(".srr-content audio") as HTMLAudioElement).pause())
         await settled(p)
         await p.keyboard.press("Escape")
         await waitList(p)
         await p.waitForFunction(
            (i) => (JSON.parse(localStorage.getItem("srr-player") ?? "{}") as { i?: string }).i === i,
            { timeout: 20_000 },
            instA,
         )

         await d.restart({ dir: dirB })
         await p.evaluate(() => window.dispatchEvent(new Event("online")))
         await p.waitForFunction((i) => localStorage.getItem("drr-instance") === i, { timeout: 20_000 }, instB)

         // The episode belongs to the old instance: nothing restores it.
         await p.reload({ waitUntil: "load" })
         await waitList(p)
         await sleep(500)
         expect(await p.evaluate(() => !!document.querySelector(".srr-player-media audio"))).toBe(false)
         const blob = await p.evaluate(() => localStorage.getItem("srr-player"))
         if (blob !== null) expect((JSON.parse(blob) as { i?: string }).i).toBe(instB)
         // …and id 3 under the new instance is the new build's article.
         await p.evaluate(() => (location.hash = "#3"))
         await waitReader(p)
         await waitBody(p, "second body 3")
      } finally {
         await close()
      }
   })

   // The reader keeps a media element's position per article, and the key
   // names the instance (5h-g, RDR-30): after the swap, id 3 is another
   // article, and the old one's position must not land on it.
   it("a media position kept under the old instance is not restored at the same id under the new one", async () => {
      const [p, close] = await openPage(browser, `${d.baseUrl}#3`, { wait: waitReader })
      try {
         await waitBody(p, "first body 3")
         // Play the article's own audio (not queued: the reader keeps its position).
         await p.evaluate(() => (document.querySelector(".srr-content audio") as HTMLAudioElement).play())
         await p.waitForFunction(
            () => (document.querySelector(".srr-content audio") as HTMLAudioElement).currentTime > 1.5,
            { timeout: 20_000, polling: 200 },
         )
         await p.evaluate(() => (document.querySelector(".srr-content audio") as HTMLAudioElement).pause())
         const leave = async () => {
            await settled(p)
            await p.evaluate(() => (location.hash = "#2"))
            await waitTitle(p, "inst title 2")
         }
         const back = async (body: string) => {
            await settled(p)
            await p.evaluate(() => (location.hash = "#3"))
            await waitBody(p, body)
            await p.waitForFunction(
               () => ((document.querySelector(".srr-content audio") as HTMLAudioElement | null)?.readyState ?? 0) >= 1,
               { timeout: 20_000 },
            )
            await sleep(500)
            return p.evaluate(() => (document.querySelector(".srr-content audio") as HTMLAudioElement).currentTime)
         }
         await leave()
         expect(await back("first body 3"), "the position is not restored even within one instance").toBeGreaterThan(1)
         await leave()

         await d.restart({ dir: dirB })
         await p.evaluate(() => window.dispatchEvent(new Event("online")))
         await p.waitForFunction((i) => localStorage.getItem("drr-instance") === i, { timeout: 20_000 }, instB)
         await waitBody(p, "second body 2")
         expect(await back("second body 3")).toBeLessThan(0.5)
      } finally {
         await close()
      }
   })
})

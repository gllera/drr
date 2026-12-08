import { afterAll, beforeAll, beforeEach, describe, expect, it } from "vitest"
import type { Browser, Page } from "puppeteer"

import { startDrr, type DrrServe } from "../drr-serve"
import { feedServer, type FeedServer } from "../harness"
import { pubDate, rssFeed, wavBytes, type FeedItem } from "../fixtures"
import { AUTOPLAY, clickRow, launchBrowser, waitList, waitTitle } from "./helpers"
import { api, openPage } from "./kit"

// The mini-player's ONE mechanism (RDR16), in a real browser with real decoded
// audio: RELOCATION, NOT RECONSTRUCTION. Stepping to another article calls
// `el.content.replaceChildren`, which would destroy a playing <audio>; player.ts
// instead MOVES the live element into the bar with a single appendChild (an
// atomic remove+insert the spec's "removed from a Document" steps let through)
// and swaps it back with replaceWith on return. Same node, same buffer, no
// re-buffer gap.
//
// Why this layer: jsdom implements neither play() nor pause() — the unit suite
// redefines `paused` as a plain property — so nothing there can distinguish a
// relocation from a handoff that rebuilds the element and restarts the load.
// Everything below therefore asserts the OUTCOME of a real navigation on a real
// media element: node IDENTITY across the move (a dataset marker set before
// navigating — the handle survives, a rebuilt element would not), `paused` still
// false, a currentTime that did not reset, and a clock still ticking after.
//
// Never an exact time value: the assertion is always "strictly greater than the
// previous sample", which is what makes it a playback test rather than a flaky
// stopwatch.
// Ported from srr's player.e2e at drr-fork-point (plan 5k): the player is
// keyed by instance and article id (design §8.3, 5i-i).

// The per-file proxy's origin (drr-serve.ts, D38), assigned in beforeAll.
let baseUrl = ""

const EPISODE = "the episode"
const NEWER = "newer story"
const QUEUED = "queued episode"
const SHORT = "short episode"

// The marker that proves node identity across both moves. It is a `data-`
// attribute on the element itself, so it travels with the node and cannot be
// reproduced by any code path that builds a fresh <audio>.
const PROBE = "audio[data-probe='rdr16']"

interface Probe {
   time: number
   paused: boolean
   inContent: boolean
   inBar: boolean
   controls: boolean
   barShown: boolean
   readyState: number
   networkState: number
}

// One read of everything the mechanism is supposed to preserve. `inContent` /
// `inBar` are asked of the MARKED node, so "it is in the bar" and "it is the
// same element" are the same question.
const probe = (p: Page): Promise<Probe | null> =>
   p.evaluate((sel) => {
      const a = document.querySelector(sel) as HTMLAudioElement | null
      if (!a) return null
      return {
         time: a.currentTime,
         paused: a.paused,
         inContent: !!document.querySelector(`.srr-content ${sel}`),
         inBar: !!document.querySelector(`.srr-player-media ${sel}`),
         controls: a.hasAttribute("controls"),
         barShown: !(document.querySelector(".srr-player") as HTMLElement).hidden,
         readyState: a.readyState,
         networkState: a.networkState,
      }
   }, PROBE)

// Poll (≈300 ms grain) until the clock passes `from`, and answer with where it
// got to. A timeout here IS the failure: playback stopped.
async function waitAdvanced(p: Page, from: number, label: string): Promise<number> {
   const handle = await p.waitForFunction(
      (sel, t0) => {
         const a = document.querySelector(sel) as HTMLAudioElement | null
         return a && a.currentTime > t0 ? a.currentTime : false
      },
      { timeout: 20000, polling: 300 },
      PROBE,
      from,
   )
   const t = (await handle.jsonValue()) as number
   await handle.dispose()
   expect(t, `${label}: clock did not advance past ${from}`).toBeGreaterThan(from)
   return t
}

// Wait (briefly) for the marked node to land under `host`. Swallows the timeout
// on purpose: "it never got there" is a real outcome the caller asserts with a
// legible message, not an exception from a helper. Both legs settle first so a
// relocation that is merely LATE fails on the mechanism (did playback survive?)
// instead of on a race with the assertion.
const settleUnder = (p: Page, host: string) =>
   p
      .waitForFunction((sel) => !!document.querySelector(sel), { timeout: 3000 }, `${host} ${PROBE}`)
      .catch(() => undefined)

// Open an article and tap its episode's queue chip. Into an idle player that
// FIRST add plays it at once — the chip tap is the user gesture — so this waits
// for the in-content clock to move, with no play() call anywhere.
async function startFromChip(page: Page, title: string): Promise<void> {
   await clickRow(page, title)
   await waitTitle(page, title)
   await page.waitForFunction(() => !!document.querySelector(".srr-content .srr-queue-chip"), { timeout: 20000 })
   await page.click(".srr-content .srr-queue-chip")
   await page.waitForFunction(
      () => (document.querySelector(".srr-content audio") as HTMLAudioElement).currentTime > 0,
      { timeout: 20000, polling: 300 },
   )
}

// Turn a bare play() rejection into something actionable: what the element
// resolved its src to, and what that URL answers.
const srcDiagnosis = (p: Page, err: string): Promise<string> =>
   p.evaluate(async (e) => {
      const a = document.querySelector("audio[data-probe='rdr16']") as HTMLAudioElement | null
      if (!a) return `${e} (no <audio> in the article at all)`
      const answer = await fetch(a.src).then(
         async (r) => `${r.status} ${r.headers.get("content-type")} ${(await r.arrayBuffer()).byteLength}b`,
         (x: unknown) => String(x),
      )
      return `${e} — src=${a.src} answers ${answer}`
   }, err)

describe("browser: mini-player relocation keeps real audio playing", () => {
   let d: DrrServe
   let browser: Browser
   let feeds: FeedServer

   beforeAll(async () => {
      // Route table first, so the item bodies can point at the live port. The
      // audio is served BY THE FEED SERVER, at an absolute URL with a real
      // audio/wav type — which is what a podcast enclosure actually is (and
      // what `#enclosure` writes). A store-relative path is not an option here:
      // the backend resolves relative content URLs against the item's own link
      // while ingesting, long before the reader's PACK_BASE ever sees them.
      // brief.wav really is 4 seconds long: the queue test plays it to its END
      // (the server answers no Range requests, so a seek-near-the-end shortcut
      // silently clamps to the buffered edge and the episode never ends).
      feeds = await feedServer({
         "/tick.wav": { body: wavBytes(120), type: "audio/wav" },
         "/tock.wav": { body: wavBytes(120), type: "audio/wav" },
         "/brief.wav": { body: wavBytes(4), type: "audio/wav" },
      })

      const items: FeedItem[] = [
         {
            title: "older story",
            link: "http://example.com/p/0",
            guid: "p-0",
            pubDate: pubDate(0),
            content: "<p>a</p>",
         },
         {
            // #enclosure injects exactly this shape for a podcast item.
            title: EPISODE,
            link: "http://example.com/p/1",
            guid: "p-1",
            pubDate: pubDate(1),
            content: `<p>show notes</p><audio src="${feeds.url}/tick.wav" controls></audio>`,
         },
         { title: NEWER, link: "http://example.com/p/2", guid: "p-2", pubDate: pubDate(2), content: "<p>c</p>" },
         {
            title: QUEUED,
            link: "http://example.com/p/3",
            guid: "p-3",
            pubDate: pubDate(3),
            content: `<p>up next notes</p><audio src="${feeds.url}/tock.wav" controls></audio>`,
         },
         {
            title: SHORT,
            link: "http://example.com/p/4",
            guid: "p-4",
            pubDate: pubDate(4),
            content: `<p>a four-second dispatch</p><audio src="${feeds.url}/brief.wav" controls></audio>`,
         },
      ]
      feeds.set("/pod.xml", rssFeed("Pod", items))

      d = await startDrr()
      baseUrl = d.baseUrl
      await d.drr("feed", "add", "-t", "Pod", "-u", `${feeds.url}/pod.xml`)
      await d.drr("fetch")
      browser = await launchBrowser([AUTOPLAY])
   })

   // Reading marks articles read on the server, which every case shares.
   beforeEach(() => api(d).reset())

   afterAll(async () => {
      await browser?.close()
      await d?.stop()
      await feeds?.close()
   })

   // ONE ordered `it`: survival is a sequence — play, step away, step back — and
   // each step's assertions are only meaningful given the previous one's state
   // (swipe.e2e.test.ts sets the precedent).
   it("plays, survives a step to the next article inside the bar, and comes home still playing", async () => {
      const [page, close] = await openPage(browser, baseUrl, { wait: waitList })
      try {
         await clickRow(page, EPISODE)
         await waitTitle(page, EPISODE)
         await page.waitForFunction(() => !!document.querySelector(".srr-content audio"), { timeout: 20000 })

         // ── play the in-content element ────────────────────────────────────
         // The marker goes on BEFORE anything moves: from here on, every
         // assertion below is about THIS node.
         const err = await page.evaluate(async () => {
            const a = document.querySelector(".srr-content audio") as HTMLAudioElement
            a.dataset.probe = "rdr16"
            // The player takes only what is queued: queue it through its chip.
            ;(a.nextElementSibling as HTMLButtonElement).click()
            try {
               await a.play()
               return ""
            } catch (e) {
               return String(e)
            }
         })
         // A refusal here is the one failure mode with no useful default
         // message ("no supported source was found" says nothing about WHY), so
         // report the URL the element actually resolved and what that URL
         // answers — the two things that distinguish a broken fixture from a
         // broken browser. It caught the first cut of this suite: the backend
         // absolutizes relative content URLs against the ITEM LINK during
         // ingest, so a store-relative src reached the reader as
         // http://example.com/… and 404'd.
         expect(err ? await srcDiagnosis(page, err) : "", "play() was refused").toBe("")

         const started = await probe(page)
         expect(started?.inContent).toBe(true)
         expect(started?.paused).toBe(false)
         // Real decoding, not a synthetic event: the element has metadata and is
         // sourcing bytes. (A `play` Event dispatched by hand would satisfy the
         // claim path and prove nothing about playback.)
         expect(started!.readyState).toBeGreaterThanOrEqual(1)
         const t0 = await waitAdvanced(page, 0, "in content")

         // ── next: the relocation ───────────────────────────────────────────
         const before = (await probe(page))!.time
         await page.keyboard.press("ArrowRight")
         await waitTitle(page, NEWER)
         await settleUnder(page, ".srr-player-media")

         const moved = await probe(page)
         // The marked node still exists — it was MOVED, not destroyed and
         // rebuilt — and it now sits in the player's host, out of the article.
         expect(moved, "the marked <audio> is gone: relocation did not happen").not.toBeNull()
         expect(moved!.inBar).toBe(true)
         expect(moved!.inContent).toBe(false)
         // The whole point of the feature.
         expect(moved!.paused, "playback stopped across the move").toBe(false)
         // Not reset to 0, and not rewound: the same buffer kept running.
         expect(moved!.time).toBeGreaterThanOrEqual(before)
         expect(moved!.time).toBeGreaterThan(0)
         expect(moved!.readyState).toBeGreaterThanOrEqual(1)
         // Custom chrome drives it in the bar, and the bar is up because its
         // article is no longer rendered.
         expect(moved!.controls).toBe(false)
         expect(moved!.barShown).toBe(true)
         // The queue is empty here, so » must not PAINT (it keeps its slot so
         // play stays centred): the srr-player-step-void class's visibility,
         // which only a computed-style read can see.
         // The playlist lists just the episode playing now — its current
         // row — so it is not the empty state, and nothing sits under it.
         const chrome = await page.evaluate(() => ({
            next: getComputedStyle(document.querySelector(".srr-player-next")!).visibility,
            empty: getComputedStyle(document.querySelector(".srr-player-empty")!).display,
            now: document.querySelectorAll(".srr-player-list .srr-player-row-now").length,
            queued: document.querySelectorAll(".srr-player-list .srr-player-row:not(.srr-player-row-now)").length,
            count: document.querySelector(".srr-player-count")?.textContent,
         }))
         expect(chrome, "an empty queue paints playlist chrome").toEqual({
            next: "hidden",
            empty: "none",
            now: 1,
            queued: 0,
            count: "1",
         })
         // And it is still PLAYING, not merely un-paused.
         const t1 = await waitAdvanced(page, Math.max(t0, moved!.time), "in the bar")

         // ── prev: the rehome ───────────────────────────────────────────────
         await page.keyboard.press("ArrowLeft")
         await waitTitle(page, EPISODE)
         await settleUnder(page, ".srr-content")

         const home = await probe(page)
         expect(home, "the marked <audio> did not come home").not.toBeNull()
         expect(home!.inContent).toBe(true)
         expect(home!.inBar).toBe(false)
         expect(home!.paused, "playback stopped on the way home").toBe(false)
         expect(home!.time).toBeGreaterThanOrEqual(t1)
         // sanitize.ts force-sets `controls` on in-content audio; adopt dropped it for
         // the bar and rehome must put it back, or the article renders a player
         // with no way to touch it.
         expect(home!.controls).toBe(true)
         await waitAdvanced(page, home!.time, "back in content")
      } finally {
         await close()
      }
   })

   // The playlist's one mechanism jsdom cannot prove: a REAL `ended` event
   // driving a play() with no user gesture anywhere near it — the auto-advance.
   // The unit suite dispatches synthetic ended/play; only a real browser can
   // show the engine actually starts the next episode's clock.
   it("queues another article's episode via its chip and auto-advances into it on ended", async () => {
      const [page, close] = await openPage(browser, baseUrl, { wait: waitList })
      try {
         // ── the FIRST add plays: SHORT's chip starts it, no play() call ────
         await startFromChip(page, SHORT)
         // Paused so the queue can be built before its four seconds run out.
         await page.evaluate(() => (document.querySelector(".srr-content audio") as HTMLAudioElement).pause())

         // ── queue the OTHER article's episode behind it ────────────────────
         await page.keyboard.press("Escape")
         await waitList(page)
         await clickRow(page, QUEUED)
         await waitTitle(page, QUEUED)
         await page.waitForFunction(() => !!document.querySelector(".srr-content .srr-queue-chip"), { timeout: 20000 })
         await page.click(".srr-content .srr-queue-chip")
         // Only queued (something is claimed): SHORT held in the bar, counting 1.
         const queued = await page.evaluate(() => ({
            barShown: !(document.querySelector(".srr-player") as HTMLElement).hidden,
            count: document.querySelector(".srr-player-count")?.textContent,
            pressed: document.querySelector(".srr-content .srr-queue-chip")?.getAttribute("aria-pressed"),
            contentPaused: (document.querySelector(".srr-content audio") as HTMLAudioElement).paused,
         }))
         expect(queued.barShown).toBe(true)
         expect(queued.count).toBe("2") // SHORT playing (paused) + QUEUED behind it
         expect(queued.pressed).toBe("true")
         expect(queued.contentPaused).toBe(true)

         // ── back to SHORT and let it genuinely END ─────────────────────────
         // No seek shortcut: the feed server answers no Range requests, so a
         // near-the-end seek clamps to the buffered edge and never ends. Four
         // real seconds of playback is what makes the `ended` the browser's own.
         await page.keyboard.press("Escape")
         await waitList(page)
         await clickRow(page, SHORT)
         await waitTitle(page, SHORT)
         await page.waitForFunction(() => !!document.querySelector(".srr-content audio"), { timeout: 20000 })
         const err = await page.evaluate(async () => {
            const a = document.querySelector(".srr-content audio") as HTMLAudioElement
            try {
               await a.play()
               return ""
            } catch (e) {
               return String(e)
            }
         })
         expect(err, "play() was refused").toBe("")

         // ── the advance: the queued episode starts in the bar, unaided ─────
         const handle = await page
            .waitForFunction(
               () => {
                  const a = document.querySelector(".srr-player-media audio") as HTMLAudioElement | null
                  return a && !a.paused && a.src.includes("tock.wav") && a.currentTime > 0 ? a.currentTime : false
               },
               { timeout: 20000, polling: 300 },
            )
            .catch(async (e: unknown) => {
               // The advance never came: report each link of the chain — did the
               // first episode actually END, and what does the bar hold?
               const diag = await page.evaluate(() => {
                  const c = document.querySelector(".srr-content audio") as HTMLAudioElement | null
                  const b = document.querySelector(".srr-player-media audio") as HTMLAudioElement | null
                  const fmt = (a: HTMLAudioElement | null) =>
                     a
                        ? `t=${a.currentTime.toFixed(1)}/${a.duration.toFixed(1)} paused=${a.paused} ended=${a.ended} net=${a.networkState} err=${a.error?.code ?? "-"} src=${a.src.split("/").pop()}`
                        : "none"
                  return `content[${fmt(c)}] bar[${fmt(b)}] count=${document.querySelector(".srr-player-count")?.textContent}`
               })
               throw new Error(`${String(e)} — ${diag}`)
            })
         const t0 = (await handle.jsonValue()) as number
         await handle.dispose()
         const after = await page.evaluate(() => ({
            name: document.querySelector(".srr-player-name")?.textContent,
            barShown: !(document.querySelector(".srr-player") as HTMLElement).hidden,
            count: document.querySelector(".srr-player-count")?.textContent,
            queued: document.querySelectorAll(".srr-player-list .srr-player-row:not(.srr-player-row-now)").length,
            played: document.querySelectorAll(".srr-player-list .srr-player-row-played").length,
         }))
         expect(after.name).toBe(QUEUED)
         expect(after.barShown).toBe(true)
         // Nothing was consumed: SHORT stays listed (played) above the QUEUED
         // episode now playing, and the heading counts both.
         expect(after.count).toBe("2")
         expect(after.queued).toBe(1)
         expect(after.played).toBe(1)
         // Still ADVANCING, not merely unpaused — the clock keeps moving.
         await page.waitForFunction(
            (t) => (document.querySelector(".srr-player-media audio") as HTMLAudioElement).currentTime > t,
            { timeout: 20000, polling: 300 },
            t0,
         )
      } finally {
         await close()
      }
   })

   // Native media controls are shadow DOM: a key pressed on them reaches the
   // document's keymap retargeted to the <audio> host. The keymap leaves it to
   // the browser (its seek and volume steps), as it leaves a key typed in a
   // field; before, → on a focused player stepped to the next article and
   // marked it read. Only a real browser has the UA shadow root to retarget.
   it("leaves a key pressed on the focused in-article player to the player", async () => {
      const [page, close] = await openPage(browser, baseUrl, { wait: waitList })
      try {
         await clickRow(page, EPISODE)
         await waitTitle(page, EPISODE)
         await page.waitForFunction(() => !!document.querySelector(".srr-content audio"), { timeout: 20000 })
         // window's bubble listener runs after the document's keymap: it sees
         // what the keymap did with the key.
         await page.evaluate(() => {
            const w = window as unknown as { seen: Array<[string, boolean]> }
            w.seen = []
            window.addEventListener("keydown", (e) => w.seen.push([(e.target as Element).tagName, e.defaultPrevented]))
         })
         await page.focus(".srr-content audio")
         expect(await page.evaluate(() => document.activeElement?.tagName)).toBe("AUDIO")
         await page.keyboard.press("ArrowRight")
         // A step would have answered by now (the article is a local request).
         await new Promise((r) => setTimeout(r, 750))
         expect(await page.evaluate(() => (window as unknown as { seen: unknown[] }).seen)).toEqual([["AUDIO", false]])
         expect(await page.$eval(".srr-title", (h) => h.textContent)).toBe(EPISODE)
         // Positive control: the same key off the player steps.
         await page.evaluate(() => (document.activeElement as HTMLElement).blur())
         await page.keyboard.press("ArrowRight")
         await waitTitle(page, NEWER)
      } finally {
         await close()
      }
   })

   // Pure layout — jsdom has none, hence this layer. The FULL player (the
   // unfolded state) at desktop and phone widths: the transport holds one row
   // around the play button, the scrubber spans the sheet (✕ floats in the
   // corner instead of taking a column), both clocks show, the Up next list is
   // listed without any tap, and the whole sheet stays on screen.
   it("lays the full player out at desktop and phone widths, queue listed", async () => {
      const [page, close] = await openPage(browser, baseUrl, { wait: waitList })
      try {
         // An episode claimed (SHORT, adopted into the player) with another
         // queued behind it — the fullest the sheet gets.
         await startFromChip(page, SHORT)
         await page.evaluate(() => (document.querySelector(".srr-content audio") as HTMLAudioElement).pause())
         await page.keyboard.press("Escape")
         await waitList(page)
         await clickRow(page, QUEUED)
         await waitTitle(page, QUEUED)
         await page.waitForFunction(() => !!document.querySelector(".srr-content .srr-queue-chip"), {
            timeout: 20000,
         })
         await page.click(".srr-content .srr-queue-chip")
         // Folded by default: nothing floats over the article — the sheet is
         // hidden and the floating dock is the folded player.
         const folded = await page.evaluate(() => ({
            sheet: getComputedStyle(document.querySelector(".srr-player")!).visibility,
            // The view's ✕ (hide) lives in its header, hidden with it.
            handle: getComputedStyle(document.querySelector(".srr-player-close")!).visibility,
            // A grid item's inline-flex blockifies to flex, so "shown" is "not none".
            dock: getComputedStyle(document.querySelector(".srr-player-dock")!).display !== "none",
         }))
         expect(folded).toEqual({ sheet: "hidden", handle: "hidden", dock: true })
         // A tap on the dock opens the player view.
         await page.click(".srr-player-dock")

         const layout = () =>
            page.evaluate(() => {
               const bar = document.querySelector(".srr-player") as HTMLElement
               const keys = [...bar.querySelectorAll<HTMLElement>(".srr-player-controls button")]
               const seek = bar.querySelector(".srr-player-seek") as HTMLElement
               const body = bar.querySelector(".srr-player-body") as HTMLElement
               const shown = (sel: string) => getComputedStyle(bar.querySelector(sel)!).display !== "none"
               return {
                  visible: getComputedStyle(bar).visibility,
                  // Vertical CENTRES (play is taller than its neighbours, so
                  // tops differ by design), from offsetTop rather than a rect:
                  // the count PULSES when the queue grows (a scale keyframe),
                  // and a rect read mid-pop sits a pixel off.
                  keyRows: new Set(keys.map((b) => Math.round(b.offsetTop + b.offsetHeight / 2))).size,
                  seekFull: seek.offsetWidth >= body.offsetWidth - 1,
                  time: shown(".srr-player-time"),
                  duration: shown(".srr-player-duration"),
                  rows: bar.querySelectorAll(".srr-player-list .srr-player-row:not(.srr-player-row-now)").length,
                  now: bar.querySelectorAll(".srr-player-list .srr-player-row-now").length,
                  count: bar.querySelector(".srr-player-count")?.textContent,
                  top: bar.getBoundingClientRect().top,
               }
            })
         // Fill the clocks (a paused-early episode may not know its length yet).
         await page.evaluate(() => {
            ;(document.querySelector(".srr-player-time") as HTMLElement).textContent = "1:00"
            ;(document.querySelector(".srr-player-duration") as HTMLElement).textContent = "2:00"
         })

         for (const vp of [null, { width: 390, height: 844 }]) {
            if (vp) await page.setViewport(vp)
            const l = await layout()
            const at = vp ? "phone" : "desktop"
            expect(l.visible, `unfolded at ${at}`).toBe("visible")
            expect(l.keyRows, `transport wrapped at ${at}`).toBe(1)
            expect(l.seekFull, `scrubber short of the sheet at ${at}`).toBe(true)
            expect(l.time && l.duration, `a clock hidden at ${at}`).toBe(true)
            expect(l.rows, `queue not listed at ${at}`).toBe(1)
            expect(l.now, `current row missing at ${at}`).toBe(1)
            expect(l.count).toBe("2")
            expect(l.top, `sheet ran off the top at ${at}`).toBeGreaterThanOrEqual(0)
         }

         // The handle reorders with a real drag (jsdom has no layout, so this
         // is where the geometry is proven): the second row dragged above the
         // first swaps them.
         const names = () =>
            page.evaluate(() => [...document.querySelectorAll(".srr-player-row-name")].map((n) => n.textContent))
         const before = await names()
         const grips = await page.$$(".srr-player-row-grip")
         const from = (await grips[1].boundingBox())!
         const onto = (await grips[0].boundingBox())!
         const x = from.x + from.width / 2
         await page.mouse.move(x, from.y + from.height / 2)
         await page.mouse.down()
         for (let y = from.y + from.height / 2; y >= onto.y; y -= 8) await page.mouse.move(x, y)
         await page.mouse.up()
         expect(await names()).toEqual([before[1], before[0]])

         // Audio and video give the episode row the SAME height, so the
         // transport never moves when the next episode is the other kind: a
         // video plays as a 16:9 thumbnail in the cover tile's slot. Width,
         // not display, decides the host: the element must stay rendered for
         // playback to survive, the base .srr-player-media rule's argument.
         const frame = await page.evaluate(() => {
            const bar = document.querySelector(".srr-player") as HTMLElement
            const host = bar.querySelector(".srr-player-media") as HTMLElement
            const toggle = bar.querySelector(".srr-player-toggle") as HTMLElement
            const cover = bar.querySelector(".srr-player-cover") as HTMLElement
            const name = bar.querySelector(".srr-player-name") as HTMLElement
            const audio = {
               host: host.offsetWidth,
               tile: cover.offsetHeight,
               toggle: toggle.getBoundingClientRect().top,
            }
            // A one-line title must not pull the transport up either.
            const title = name.textContent
            name.textContent = "x"
            const short = toggle.getBoundingClientRect().top
            name.textContent = title
            // Stand a video in the host, as a claim relocates one.
            const v = document.createElement("video")
            host.append(v)
            bar.dataset.kind = "video"
            const video = {
               host: host.offsetWidth,
               height: host.offsetHeight,
               toggle: toggle.getBoundingClientRect().top,
               cover: getComputedStyle(cover).display,
               expand: getComputedStyle(bar.querySelector(".srr-player-expand")!).display,
            }
            v.remove()
            return { audio, short, video }
         })
         expect(frame.audio.host, "an audio episode reserves no frame").toBe(0)
         expect(frame.video.cover, "the tile gives way to the video").toBe("none")
         expect(frame.video.expand, "the thumbnail offers full screen").toBe("flex")
         expect(frame.video.height, "the thumbnail is the tile's height").toBe(frame.audio.tile)
         expect(Math.round((frame.video.host / frame.video.height) * 9), "a 16:9 thumbnail").toBe(16)
         expect(frame.video.toggle, "the transport moved between audio and video").toBe(frame.audio.toggle)
         expect(frame.short, "the transport moved with the title's length").toBe(frame.audio.toggle)
      } finally {
         await close()
      }
   })

   // The persisted episode names the instance its entries belong to (5i-i): a
   // reload restores it into the bar, and a blob written under another instance
   // — a restored drr.db, a swapped data dir — is dropped, never opened. instance.e2e
   // swaps the data dir itself under an open page.
   it("persists the episode under its instance, and drops a blob written under another", async () => {
      const [page, close] = await openPage(browser, baseUrl, { wait: waitList })
      try {
         await startFromChip(page, SHORT)
         await page.evaluate(() => (document.querySelector(".srr-content audio") as HTMLAudioElement).pause())
         await page.keyboard.press("Escape") // the list: a reload restores the bar, not the article
         await waitList(page)
         const instance = (await api(d).state()).instance
         await page.waitForFunction(
            (i) => (JSON.parse(localStorage.getItem("srr-player") ?? "{}") as { i?: string }).i === i,
            { timeout: 20000 },
            instance,
         )

         await page.reload({ waitUntil: "load" })
         await waitList(page)
         await page.waitForFunction(() => !!document.querySelector(".srr-player-media audio"), { timeout: 20000 })

         // The same blob, re-stamped with another instance before the app runs.
         await page.evaluateOnNewDocument(() => {
            const raw = localStorage.getItem("srr-player")
            if (raw === null) return
            const blob = JSON.parse(raw) as { i?: string }
            blob.i = "another-instance"
            localStorage.setItem("srr-player", JSON.stringify(blob))
         })
         await page.reload({ waitUntil: "load" })
         await waitList(page)
         await page.waitForFunction(() => localStorage.getItem("srr-player") === null, { timeout: 20000 })
         expect(await page.evaluate(() => !!document.querySelector(".srr-player-media audio"))).toBe(false)
      } finally {
         await close()
      }
   })
})

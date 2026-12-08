import { afterAll, beforeAll, beforeEach, describe, expect, it } from "vitest"
import type { Browser, Page } from "puppeteer"

import { startDrr, type DrrServe } from "../drr-serve"
import { feedServer, type FeedServer } from "../harness"
import { nItems, rssFeed, wavBytes } from "../fixtures"
import { AUTOPLAY, clickRow, launchBrowser, waitList, waitReader, waitTitle } from "./helpers"
import { api, drain, sleep } from "./kit"

// Reader swipe pager (spec 2026-07-27-reader-pager-carousel-design.md) driven
// with REAL Chrome touch input. The unit layers prove the geometry
// (gestures.test.ts) and the preview page (pager.test.ts) in isolation; what only
// this layer can vouch for is the REGISTRATION (pager.setup → gestures.setPager →
// app.pagerCommit → the nav guard) and real coalesced touch streams — the same
// argument as swipe.e2e.test.ts, which caught a silently shadowed import that
// only the running callback exposed.
//
// The second `it` is the guard on the constraint the carousel RENEGOTIATED. The
// masthead-only pane it replaced previewed no content precisely because
// reader.ts's media harvest/restore and player.ts's adoptFromContent/rehomeInto
// pair playback state to elements BY INDEX over querySelectorAll("audio,video"),
// and player.ts claims playback from ONE capture-phase `play` listener on the
// document — so a duplicate <audio>/<video> in a second surface corrupts the
// mini-player. The carousel previews real content and leans entirely on
// article-view.ts's makeMediaInert to hold that line. jsdom implements neither
// play() nor pause() (the unit suite redefines `paused` as a plain property), so
// no other layer can tell an inert stub from a live duplicate, nor a rehomed node
// from a rebuilt one. That is why this case exists here and only here.
// Ported from srr's pager.e2e at drr-fork-point (plan 5k): the neighbour
// preview's card comes from the lane window (design §8.3).

// The per-file proxy's origin (drr-serve.ts, D38), assigned in beforeAll.
let baseUrl = ""

// The podcast-carrying article and its NEWER neighbour (nItems publishes
// ascending, so item i+1 is newer than item i). The media guard opens the
// podcast, steps to the neighbour — which adopts the live element into the bar —
// and then drags BACK toward the article that owns it: the exact case that would
// build a ghost duplicate of a node currently living in .srr-player-media.
const PODCAST = "pager title 1"
const NEIGHBOR = "pager title 2"

// What the drag looked like at full extension, sampled after the last move and
// BEFORE the lift. This is what separates the three engage outcomes from each
// other, and it is why the negative stops below are not vacuous: at a dead edge
// nav would refuse to move anyway, so "the hash didn't change" alone would pass
// just as well with the resistance deleted.
interface DragPeek {
   // The reader <article>'s inline translateX: 1:1 with the finger in "page"
   // mode, damped to ±64px in "resist" mode, absent (0) when the pager declined
   // the gesture outright.
   tx: number
   // The neighbour preview PAGE is on screen — "page" mode only. Asked as the
   // compound `.srr-pager-page.srr-pager-show` on purpose: engage() builds the
   // box before the first move paints it, so the bare class would answer true for
   // a page that was never actually revealed.
   page: boolean
}

// The press-and-drag half of a gesture: origin resolution, the stepped moves,
// and NO lift. `dragReader` lifts straight away and reports the peek; the media
// guard holds the finger down so it can inspect the preview while it is on
// screen, which is the whole point of splitting this out.
//
// A horizontal drag on the reader, in steps because Chrome coalesces touchmove.
//
// `from` picks the drag ORIGIN — the article prose by default, the wide <pre>
// for the veto case — and the origin is the whole eligibility story (gestures.ts
// reads the touch's target), so this verifies with elementFromPoint that the
// point really landed where the caller meant. A prose drag that silently started
// inside the <pre> would be vetoed and assert nothing; a "veto" drag that missed
// the <pre> would page and assert nothing. Both are the classic vacuous pass.
//
// The whole path is kept inside the viewport: Chrome does not deliver a touch
// point outside it, so a drag that walked off the edge would lose its later
// moves and read as a shorter one.
//
// `slow` spaces the steps so the LAST segment's velocity is far under
// gestures.ts's FLICK_VX (0.5 px/ms) — without it four back-to-back CDP
// moves land within a few ms of each other and even an 80px drag reads as a
// flick, which commits regardless of distance.
async function holdDrag(p: Page, dx: number, opts: { from?: string; slow?: boolean } = {}): Promise<TouchHandle> {
   const sel = opts.from ?? ".srr-content"
   const wantPre = sel.includes("pre")
   const at = await p.evaluate(
      (s, d, pre) => {
         const e = document.querySelector(s)
         if (!e) throw new Error(`drag origin: no ${s}`)
         const r = e.getBoundingClientRect()
         const W = window.innerWidth
         const lo = Math.max(r.left + 8, d > 0 ? 8 : 8 - d)
         const hi = Math.min(r.right - 8, d < 0 ? W - 8 : W - 8 - d)
         if (lo > hi) throw new Error(`drag origin: dx=${d} does not fit on screen inside ${s}`)
         const x = Math.round((lo + hi) / 2)
         const y = Math.round(r.top + 10)
         const hit = document.elementFromPoint(x, y)
         if (!hit?.closest(s)) throw new Error(`drag origin: (${x},${y}) is not inside ${s}`)
         if (!!hit.closest("pre") !== pre) throw new Error(`drag origin: (${x},${y}) inside-a-<pre> is not ${pre}`)
         return { x, y }
      },
      sel,
      dx,
      wantPre,
   )
   const touch = await p.touchscreen.touchStart(at.x, at.y)
   for (const s of [0.2, 0.5, 0.8, 1]) {
      if (opts.slow) await sleep(150)
      await touch.move(at.x + dx * s, at.y)
   }
   return touch
}

// Puppeteer's own handle type, derived rather than imported so this stays pinned
// to whatever `touchStart` actually returns in the installed version.
type TouchHandle = Awaited<ReturnType<Page["touchscreen"]["touchStart"]>>

// What the drag looks like at full extension — read after the last move and
// BEFORE the lift.
const peekDrag = (p: Page): Promise<DragPeek> =>
   p.evaluate(() => {
      const t = (document.querySelector(".srr-reader") as HTMLElement).style.transform
      return {
         tx: Number(/translateX\((-?[\d.]+)px\)/.exec(t)?.[1] ?? 0),
         page: !!document.querySelector(".srr-pager-page.srr-pager-show"),
      }
   })

// Press, drag, peek, lift — the whole gesture, for the cases that only care about
// what it left behind.
async function dragReader(p: Page, dx: number, opts: { from?: string; slow?: boolean } = {}): Promise<DragPeek> {
   const touch = await holdDrag(p, dx, opts)
   const peek = await peekDrag(p)
   await touch.end()
   return peek
}

const $hash = (p: Page) => p.evaluate(() => location.hash)
const $title = (p: Page) => p.$eval(".srr-title", (e) => e.textContent)
// The reader's inline drag transform is cleared by pager.ts's rest(), so this is
// "the gesture is fully over" — and the next drag then measures a rect that is
// back where the layout put it.
const waitSettled = (p: Page) =>
   p.waitForFunction(() => !(document.querySelector(".srr-reader") as HTMLElement).style.transform, { timeout: 20_000 })

// A fresh incognito context on a TOUCH viewport, parked on the list. Not
// helpers.open(): the viewport has to carry `hasTouch` before the load, or
// nothing here can dispatch a touch at all.
async function openTouchPage(browser: Browser): Promise<[Page, () => Promise<void>]> {
   const ctx = await browser.createBrowserContext()
   const p = await ctx.newPage()
   await p.setViewport({ width: 500, height: 900, hasTouch: true })
   await p.goto(`${baseUrl}#`, { waitUntil: "load" })
   await waitList(p)
   return [
      p,
      async () => {
         await drain(p).catch(() => undefined)
         await ctx.close()
      },
   ]
}

// Open a list row BY TITLE (rows are newest-first, so an index would encode the
// fixture's ordering into every call site).
describe("browser: reader swipe pager", () => {
   let d: DrrServe
   let browser: Browser
   let feeds: FeedServer

   beforeAll(async () => {
      // Route table first, so the podcast item's body can point at the live port
      // (player.e2e.test.ts's ordering, and for its reason: the backend resolves
      // relative content URLs against the ITEM LINK during ingest, so a
      // store-relative src would reach the reader as http://example.com/… and
      // 404). Every article carries a wide <pre> (`overflow-x: auto` in
      // styles.css, so it really scrolls) after its prose, so the scrollable-veto
      // stop can start its drag inside one without caring which chron it landed
      // on; ONE of them additionally carries a podcast-shaped <audio controls>,
      // the shape #enclosure injects.
      feeds = await feedServer({ "/tick.wav": { body: wavBytes(120), type: "audio/wav" } })
      const items = nItems(4, "pager").map((it) => ({
         ...it,
         content:
            it.content +
            (it.title === PODCAST ? `<audio src="${feeds.url}/tick.wav" controls></audio>` : "") +
            `<pre>${"wide-content ".repeat(300)}</pre>`,
      }))
      feeds.set("/pager.xml", rssFeed("Pager", items))
      d = await startDrr()
      baseUrl = d.baseUrl
      await d.drr("feed", "add", "-t", "Pager", "-u", `${feeds.url}/pager.xml`)
      await d.drr("fetch")
      // The media guard starts real playback, so this suite's browser takes
      // AUTOPLAY. It cannot disturb the gesture cases either: it only permits a
      // play() something asked for, and nothing in this fixture carries `autoplay`.
      browser = await launchBrowser([AUTOPLAY])
   })

   // Reading marks articles read on the server, which every case shares.
   beforeEach(() => api(d).reset())

   afterAll(async () => {
      await browser?.close()
      await d?.stop()
      await feeds?.close()
   })

   // One ordered flow (the swipe.e2e precedent): commit, snap-back, dead edge
   // and the scrollable veto are stops on one journey through the same reader.
   it("a committed drag pages, a short one snaps back, a dead edge resists, a wide <pre> scrolls", async () => {
      const [p, close] = await openTouchPage(browser)
      try {
         // Open the newest article (rows are newest-first) from the list.
         await p.click(".srr-list a.srr-row")
         await waitReader(p)
         // showList() disables BOTH buttons, so "next disabled" alone would pass
         // before the neighbor probes have answered. prev-enabled AND
         // next-disabled is the settled newest-article state — and it is also the
         // direction mapping this suite rests on: gestures.ts reads dx > 0 as
         // "prev" and pager.ts's engage reads el.prev/el.next's disabled state,
         // so HERE a leftward drag is the dead edge and a rightward one pages.
         await p.waitForFunction(
            () => {
               const q = (s: string) => document.querySelector(s) as HTMLButtonElement
               return !q(".srr-prev").disabled && q(".srr-next").disabled
            },
            { timeout: 20_000 },
         )
         const startHash = await $hash(p)
         const startTitle = await $title(p)

         // The commit bar is a FIFTH of the SURFACE's own width (gestures.ts
         // PAGE_COMMIT_FRACTION, 0.20 since the carousel retuned it from 0.25 —
         // a quarter of a 390px phone is a long pull for a thumb pivoting from
         // the edge), and gestures reads `pagerSurface.clientWidth`, NOT the
         // viewport: at this 500px viewport the reader <article> measures 476, so
         // the bar is ~95px rather than the 100px a viewport-based reading would
         // give. Pin that both drags below straddle it with room, so a layout or
         // fraction change that moved it under 80 or over 300 fails here instead
         // of quietly voiding a stop.
         const commitPx = await p.evaluate(
            () => (document.querySelector(".srr-reader") as HTMLElement).clientWidth * 0.2,
         )
         expect(commitPx).toBeGreaterThan(88) // 80px must stay short of it
         expect(commitPx).toBeLessThan(240) // 300px must stay well past it

         // The surface's HEIGHT is a gesture concern too: gestures.ts engages
         // only on a touch that STARTS inside it, so an <article> sized to its
         // content would leave a short article a dead band underneath. Asserted
         // as the COMPUTED min-height rather than the measured box, which every
         // article in this fixture clears on its own (they each carry a 300-word
         // <pre>) and which would therefore pass with the rule deleted.
         const minH = await p.evaluate(() => {
            const v = getComputedStyle(document.querySelector(".srr-reader")!).minHeight
            return { px: parseFloat(v), vh: window.innerHeight }
         })
         expect(minH.px).toBeGreaterThan(minH.vh / 2)

         // ── dead edge: at the newest article, a leftward (next) drag resists ──
         // Deliberately the FAST drag: it lifts as a flick, the one input that
         // commits below the distance bar — and must still not, because engage()
         // answered "resist". The damped travel and the absent preview pane are
         // what actually distinguish that from "page" here: nav would refuse to
         // step past the newest article either way, so the unchanged hash below
         // is the outcome, not the mechanism.
         const dead = await dragReader(p, -300)
         expect(dead.tx).toBeLessThan(0) // toward the wall, and…
         expect(dead.tx).toBeGreaterThanOrEqual(-64) // …damped (pager.ts RESIST_MAX)
         expect(dead.page).toBe(false) // nothing to preview at a dead edge
         await sleep(400) // let any wrong commit land
         expect(await $hash(p)).toBe(startHash)
         expect(await $title(p)).toBe(startTitle)

         // ── committed rightward (prev) drag: 300px, well past the ~95px bar ───
         // `slow`, so it commits on the distance bar alone: a fast drag lifts as a
         // flick, which commits at any distance and would hide a moved bar.
         const paged = await dragReader(p, 300, { slow: true })
         expect(paged.tx).toBeGreaterThan(240) // tracks the finger 1:1, undamped
         expect(paged.page).toBe(true) // the neighbor preview page slid in
         await p.waitForFunction((h) => location.hash !== h, { timeout: 20_000 }, startHash)
         await waitSettled(p)
         // …and it is REMOVED on settle, not merely un-shown (pager.ts
         // teardownPage, called from every exit path). A leaked page is an opaque
         // full-viewport element sitting over the reader — the highest-severity
         // failure this design can have — so "gone from the DOM" is the assertion,
         // not "hidden".
         expect(await p.$(".srr-pager-page")).toBeNull()
         const prevHash = await $hash(p)
         expect(await $title(p)).not.toBe(startTitle)

         // ── short drag: 80px, short of the bar → snap back, no navigation ─────
         // `slow` is load-bearing: the flick test reads the LAST segment's
         // velocity, and a fast 80px drag commits on that alone.
         const short = await dragReader(p, 80, { slow: true })
         expect(short.tx).toBeCloseTo(80, 0) // it tracked — it just wasn't enough
         await sleep(400)
         expect(await $hash(p)).toBe(prevHash)
         await waitSettled(p)

         // ── a drag starting inside the wide <pre> is that element's scroll ────
         // Leftward, and `next` is live here (there IS a newer article), so this
         // would page if the horizontal-scrollable veto were not doing the work.
         // The pager never engages at all, so the article never moves: that, not
         // just the unchanged hash, is what a deleted veto would break.
         const vetoed = await dragReader(p, -300, { from: ".srr-content pre" })
         expect(vetoed.tx).toBe(0)
         expect(vetoed.page).toBe(false)
         await sleep(400)
         expect(await $hash(p)).toBe(prevHash)
      } finally {
         await close()
      }
   })

   // A fast reader swipes again before the previous turn has rested. For the
   // ~300ms a commit runs, el.article is parked a full width off-screen under
   // the preview cover, which is inert and pointer-events: none — so a touch
   // that starts then lands on the reader's HOST (`main`), not the article, and
   // gestures.ts's start-inside-the-surface gate dropped the whole gesture at
   // touchstart. The skip → fast-forward → retry path only ever ran for a touch
   // that had begun on the article before it slid away; for every other
   // follow-up swipe the reader simply did not move, and the reader had to
   // lift and try again once the surface was back. Only real Chrome hit-testing
   // can vouch for where that second touch lands (jsdom has no layout), which
   // is why this case lives here: pager.ts's standsIn names the host for the
   // commit's window, and the second drag below must page like the first.
   it("a drag that starts while the previous commit is still in flight pages too", async () => {
      const [p, close] = await openTouchPage(browser)
      try {
         // The OLDEST article: three newer ones lie ahead, so two leftward
         // (next) turns in a row both have a live neighbour to land on.
         await clickRow(p, "pager title 1")
         await waitReader(p)
         await p.waitForFunction(() => !(document.querySelector(".srr-next") as HTMLButtonElement).disabled, {
            timeout: 20_000,
         })
         const h0 = await $hash(p)
         // A flick: lifts at once, commits on velocity, and leaves a full
         // settle (up to 260ms) plus the step between the lift and rest().
         await (await holdDrag(p, -200)).end()
         // The second touch starts NOW — inside that window — and what is under
         // the finger is the host, not the parked article. `slow` spreads the
         // moves over ~600ms so the retry has a commit's worth of moves to
         // claim the surface with; the pin below is that it did.
         const second = await holdDrag(p, -200, { slow: true })
         const peek = await peekDrag(p)
         await second.end()
         expect(peek.tx).toBeLessThan(0) // the second drag engaged and tracked the finger
         // Two turns landed: the hash moved twice from where it started.
         await p.waitForFunction(
            (h) => {
               const n = Number(location.hash.slice(1))
               return location.hash !== h && Number.isFinite(n) && n === Number(h.slice(1)) + 2
            },
            { timeout: 20_000 },
            h0,
         )
         await waitSettled(p)
         expect(await p.$(".srr-pager-page")).toBeNull()
      } finally {
         await close()
      }
   })

   // The FEB2 regression guard (the pager design §7) — see the file header for why it can
   // only live at this layer. One ordered flow, like the case above and like
   // player.e2e.test.ts: "a playing element survived" is a sequence (play → step
   // away → drag back → commit), and each stop's assertions are only meaningful
   // given the previous one's state.
   it("previews a playing episode's article with inert stubs and rehomes the live node on commit", async () => {
      const [p, close] = await openTouchPage(browser)
      try {
         await clickRow(p, PODCAST)
         await waitTitle(p, PODCAST)
         await p.waitForFunction(() => !!document.querySelector(".srr-content audio"), { timeout: 20_000 })

         // ── play the in-content element ────────────────────────────────────
         // The marker goes on BEFORE anything moves, and it is an expando JS
         // PROPERTY rather than a data- attribute: attributes survive a
         // cloneNode, so a "restore" that copied the element would still carry
         // one and pass. A property is carried by the node and by nothing else,
         // which is exactly the claim under test — the same node kept playing.
         const err = await p.evaluate(async () => {
            const a = document.querySelector(".srr-content audio") as HTMLAudioElement
            ;(a as unknown as Record<string, unknown>).__srrLive = true
            // The player takes only what is queued: queue it through its chip.
            ;(a.nextElementSibling as HTMLButtonElement).click()
            try {
               await a.play()
               return ""
            } catch (e) {
               return String(e)
            }
         })
         expect(err, "play() was refused").toBe("")
         // Real decoding, not a synthetic event: a `play` Event dispatched by
         // hand would satisfy player.ts's claim path and prove nothing.
         await p.waitForFunction(
            () => {
               const a = document.querySelector("audio") as HTMLAudioElement | null
               return !!a && !a.paused && a.currentTime > 0
            },
            { timeout: 20_000, polling: 300 },
         )

         // ── step to the newer neighbour: the element is adopted into the bar ─
         await p.keyboard.press("ArrowRight")
         await waitTitle(p, NEIGHBOR)
         await p.waitForFunction(() => !!document.querySelector(".srr-player-media audio"), { timeout: 20_000 })
         const before = await p.evaluate(() => (document.querySelector("audio") as HTMLAudioElement).currentTime)

         // ── hold a rightward (prev) drag back toward the owning article ─────
         // Held, not lifted: the preview is only inspectable while the finger is
         // down. Waiting for `srr-pager-filled` is what makes the assertion
         // non-vacuous — the class is pager.ts's "the real content landed", and
         // without it a slow loadArticle would leave the skeleton on screen and
         // "no <audio> in the preview" would be trivially true.
         const touch = await holdDrag(p, 300)
         await p.waitForFunction(() => !!document.querySelector(".srr-pager-page.srr-pager-filled"), {
            timeout: 20_000,
         })
         const mid = await p.evaluate(() => {
            const a = document.querySelector("audio") as HTMLAudioElement | null
            return {
               audios: document.querySelectorAll("audio").length,
               inPreview: document.querySelectorAll(".srr-pager-page audio, .srr-pager-page video").length,
               inBar: !!document.querySelector(".srr-player-media audio"),
               stubs: document.querySelectorAll(".srr-pager-page .srr-media-stub").length,
               live: !!(a as unknown as Record<string, unknown> | null)?.__srrLive,
               paused: a ? a.paused : true,
            }
         })
         // THE assertion this whole case exists for: one <audio> in the document,
         // and it is the live one in the bar. Two would mean the preview built a
         // duplicate — shifting player.ts's index pairing and putting a second
         // claimant under its document-level `play` listener.
         expect(mid.audios, "a duplicate <audio> appeared in the preview").toBe(1)
         expect(mid.inPreview).toBe(0)
         expect(mid.inBar).toBe(true)
         expect(mid.live).toBe(true)
         expect(mid.paused, "playback stopped mid-drag").toBe(false)
         // The article carries exactly one <audio>, so the preview must show
         // exactly one stub: the media is REPLACED in place, not dropped (a
         // dropped element would reflow the body at the moment of the handoff).
         expect(mid.stubs).toBe(1)

         // ── commit: the live node is REHOMED, not rebuilt ───────────────────
         await touch.end()
         await waitTitle(p, PODCAST)
         await p.waitForFunction(() => !document.querySelector(".srr-pager-page"), { timeout: 20_000 })
         const after = await p.evaluate(() => {
            const a = document.querySelector(".srr-content audio") as HTMLAudioElement | null
            return {
               audios: document.querySelectorAll("audio").length,
               inContent: !!a,
               live: !!(a as unknown as Record<string, unknown> | null)?.__srrLive,
               paused: a ? a.paused : true,
               t: a ? a.currentTime : 0,
            }
         })
         expect(after.audios).toBe(1)
         expect(after.inContent).toBe(true)
         expect(after.live, "the <audio> was rebuilt, not rehomed").toBe(true)
         expect(after.paused, "playback stopped across the page turn").toBe(false)
         // Not rewound: the same buffer kept running through the whole turn.
         expect(after.t).toBeGreaterThanOrEqual(before)
         // And still PLAYING, not merely un-paused — never an exact time value,
         // which would be a flaky stopwatch rather than a playback test.
         await p.waitForFunction(
            (t0) => (document.querySelector(".srr-content audio") as HTMLAudioElement).currentTime > t0,
            { timeout: 20_000, polling: 300 },
            after.t,
         )
      } finally {
         await close()
      }
   })
})

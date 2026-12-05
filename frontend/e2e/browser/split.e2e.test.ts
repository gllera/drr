import { afterAll, beforeAll, beforeEach, describe, expect, it } from "vitest"
import type { Browser, Page } from "puppeteer"

import { startDrr, type DrrServe } from "../drr-serve"
import type { FeedServer } from "../harness"
import { launchBrowser, waitFilled, waitList, waitReader } from "./helpers"
import { api, drain, openLaneSheet, settled, sleep, waitSheetClosed } from "./kit"
import { clickRow, seedSplit, splitFeeds, visible, waitOpened, withPage } from "./split-kit"

// The two-pane split view (body.srr-split, ≥1000px), driven through the real
// SPA in real Chrome: the breakpoint stamp, the resting pane (the not-started
// placeholder, D79: no article, Next armed with the lane's backlog) on a
// list-only boot, both panes staying visible after the first open, the reader
// arrows pulling the list's cursor row along (list.followCursor), the pane's
// OWN scroll staying independent of the window (reader) scroll, and
// browser-back to a list hash (split-sync.e2e.test.ts has the file's later
// cases, D120). Like refresh/delta, the first four cases form an ordered
// open → step → scroll → back SEQUENCE over one page — that temporal
// progression IS the contract under test (a session's first open is what
// starts reading). Ported from srr's split.e2e at drr-fork-point (plan 5k):
// one drr serve per file, and the read state is the server's, reset before
// each case. The store and the helpers are split-kit.ts's.

// The per-file proxy's origin (drr-serve.ts, D38), assigned in beforeAll.
let baseUrl = ""

// A font the case below makes the page load, and the proxy route that holds it.
const HELD_FONT = "/split-e2e-held-font.woff2"
const HELD_FONT_ROUTE = /^GET \/split-e2e-held-font\.woff2$/

describe("browser: split view (two-pane desktop)", () => {
   let d: DrrServe
   let feeds: FeedServer
   let browser: Browser
   let page: Page

   beforeAll(async () => {
      feeds = await splitFeeds()
      d = await startDrr()
      baseUrl = d.baseUrl
      await seedSplit(d, feeds)
      browser = await launchBrowser()
      page = await browser.newPage()
   })

   // Reading marks articles read on the server, which every case shares.
   beforeEach(() => api(d).reset())

   afterAll(async () => {
      await browser?.close()
      await d?.stop()
      await feeds?.close()
   })

   it("activates above the breakpoint and keeps both panes visible after opening a row", async () => {
      await page.setViewport({ width: 1280, height: 900 })
      await page.goto(`${baseUrl}#!`, { waitUntil: "load" })
      await waitList(page)

      expect(await page.evaluate(() => document.body.classList.contains("srr-split"))).toBe(true)
      // The pane RESTS before the session's first open — it does not blank:
      // it shows the not-started placeholder (D79), no article, with Next
      // armed to open the lane's first unread.
      await page.waitForFunction(
         () => document.querySelector("article.srr-reader")?.classList.contains("srr-reader-empty"),
         {
            timeout: 20_000,
         },
      )
      expect(await visible(page, "article.srr-reader")).toBe(true)
      expect(await page.$eval(".srr-next", (b) => (b as HTMLButtonElement).disabled)).toBe(false)
      // A resting paint is not a navigation: the LIST keeps the keyboard.
      expect(await page.evaluate(() => document.activeElement?.closest(".srr-content") !== null)).toBe(false)

      // Open the OLDEST article — the row the list highlights — not the first
      // (newest) row: the next case steps → (newer) from here, which the newest
      // article could not.
      await clickRow(page, "news title 0")
      await waitReader(page)
      expect(await visible(page, ".srr-list")).toBe(true) // the list never left
      expect(await visible(page, "article.srr-reader")).toBe(true)
   })

   it("reader arrows step the article and the list highlight follows", async () => {
      const before = await page.evaluate(() => location.hash)
      await page.keyboard.press("ArrowRight")
      await page.waitForFunction((h) => location.hash !== h, { timeout: 20_000 }, before)
      const pos = await page.evaluate(() => location.hash.slice(1).split("!")[0])
      // The cursor row in the pane tracks the open article (list.followCursor).
      await page.waitForFunction(
         (p) => document.querySelector(".srr-row-current")?.getAttribute("data-chron") === p,
         { timeout: 20_000 },
         pos,
      )
   })

   it("window scroll (reader) leaves the list pane's scroll untouched", async () => {
      // Both scrolls must be REAL for this to assert anything: park the pane
      // off its top, then scroll the window and prove only the window moved. The
      // article has to be tall enough for the window to have somewhere to go —
      // asserted, because a short one makes the whole case vacuous (scrollBy on
      // an unscrollable document leaves 0 === 0).
      // The fixture's articles are SHORTER than the viewport, so the document has
      // nowhere to scroll and the case was vacuous (0 === 0 proves nothing about
      // independence). Give the reader column real height for the measurement —
      // the pane is already taller than any viewport at 30 rows.
      await page.evaluate(() => {
         ;(document.querySelector(".srr-content") as HTMLElement).style.minHeight = "3000px"
      })
      const pane = await page.evaluate(() => {
         const l = document.querySelector(".srr-list")!
         l.scrollTop = Math.min(300, l.scrollHeight - l.clientHeight)
         return { top: l.scrollTop, scrollH: l.scrollHeight, clientH: l.clientHeight }
      })
      expect(pane.top, `pane must be scrollable to park it (${JSON.stringify(pane)})`).toBeGreaterThan(0)
      const paneBefore = pane.top
      await page.evaluate(() => window.scrollBy(0, 400))
      const { paneAfter, scrolled } = await page.evaluate(() => ({
         paneAfter: document.querySelector(".srr-list")!.scrollTop,
         scrolled: window.scrollY,
      }))
      expect(scrolled).toBeGreaterThan(0) // the window really moved…
      expect(paneAfter).toBe(paneBefore) // …and the pane did not follow it
      await page.evaluate(() => {
         window.scrollTo(0, 0)
         document.querySelector(".srr-list")!.scrollTop = 0
         ;(document.querySelector(".srr-content") as HTMLElement).style.minHeight = ""
      })
   })

   it("browser-back to a list hash keeps the list intact (the pane keeps its article)", async () => {
      await drain(page) // the shared page's last case: nothing it marked may land later
      // Walk back through the forward steps until the hash is list-only (no
      // leading digit). Each same-document traversal settles before the next:
      // a back-to-back goBack can land while the previous route's guard still
      // holds the busy mutex, and renderListSurface DROPS on a held mutex —
      // the URL would move with no surface render behind it.
      while (await page.evaluate(() => /^#\d/.test(location.hash))) {
         const h = await page.evaluate(() => location.hash)
         await page.goBack()
         await page.waitForFunction((prev) => location.hash !== prev, { timeout: 20_000 }, h)
         await page.waitForFunction(() => !document.body.classList.contains("srr-loading"), { timeout: 20_000 })
      }
      await page.waitForFunction(() => document.body.classList.contains("srr-view-list"), { timeout: 20_000 })
      expect(await visible(page, ".srr-list")).toBe(true)
      // The committed v1 contract (app.ts showList): the pane blanks only
      // BEFORE the session's first open — after it, both panes stay live, so
      // browser-back keeps the article beside the list rather than blanking
      // it. (The plan's prose "back = undo the open" describes an unbuilt
      // variant; its own test body asserts only the list. Flip this
      // expectation if that variant ever lands.)
      expect(await page.$eval("article.srr-reader", (e) => (e as HTMLElement).hidden)).toBe(false)
   })

   it("an open right after boot is not yanked by the deferred anchor landing", async () => {
      // Land-once is armed on a fresh [ALL] boot (anchoredMid = the oldest
      // unread) and commits its centered scroll only AFTER fonts.ready + a
      // bounded settle loop. In split view the list stays visible, so the
      // reader-open cancellation (container.hidden) never trips — an immediate
      // row open used to be yanked when that stale landing parked the pane at
      // the BOOT anchor's centered position, leaving the opened row far above
      // the view. The armedChron guard makes the landing yield to followCursor:
      // the opened row must still sit inside the pane well after the settle
      // window. Fresh context — the shared page carries the ordered sequence's
      // history.
      //
      // The open must land INSIDE that deferred window, and on its own timing
      // that was two races (the split flake under load):
      // - Once fonts.ready resolves, the window is the settle loop alone, a few
      //   frames (~70 ms measured), which one CDP round trip under load
      //   outlasts: the open came after the landing. So the case holds the
      //   window open the way a slow web font does. The page starts loading a
      //   font before the app runs and the proxy holds that request, so
      //   document.fonts.ready (the first thing the landing waits on) stays
      //   pending until the open has landed. Released, the landing commits as
      //   it always would.
      // - The boot's own landing holds the navigation mutex until it has let
      //   go, and a click that meets it is dropped. A dropped open moves no
      //   cursor, so the case passed without running the guard (2 runs in 10
      //   unloaded, back when the resting pane was a landing of its own).
      //   Wait the landing out, and require the open's own article.
      await withPage(browser, async (p) => {
         const font = d.proxy.hold(HELD_FONT_ROUTE)
         try {
            await p.evaluateOnNewDocument((url: string) => {
               const f = new FontFace("split-e2e-held", `url(${url})`)
               document.fonts.add(f)
               // serve has no such font: once released, the load fails, and
               // fonts.ready resolves all the same.
               f.load().catch(() => undefined)
            }, HELD_FONT)
            await p.setViewport({ width: 1280, height: 900 })
            // The held font holds the window's load event as well.
            await p.goto(`${baseUrl}#!`, { waitUntil: "domcontentloaded" })
            // Filled, not landed: waitList would hand the page over only after the
            // landing, and an open made after it moves no cursor under an armed
            // landing — the guard would never run, and the case would still pass.
            await waitFilled(p)
            await settled(p) // the boot's landing has let go of the mutex
            // Check and open in ONE task: the anchoring mark is the premise, and
            // it is read where the click is made.
            const armed = await p.evaluate((t) => {
               const anchoring = document.querySelector(".srr-list")!.classList.contains("srr-list-anchoring")
               ;[...document.querySelectorAll<HTMLElement>(".srr-list a.srr-row")]
                  .find((e) => e.querySelector(".srr-row-title")?.textContent === t)
                  ?.click()
               return anchoring
            }, "sport title 5")
            expect(armed, "the open came after the deferred landing, so the guard went unexercised").toBe(true)
            await waitReader(p)
            await waitOpened(p, "sport title 5") // the open moved the cursor
            font.release()
            // The deferred landing commits now: srr-list-anchoring clears with it.
            await p.waitForFunction(
               () => !document.querySelector(".srr-list")!.classList.contains("srr-list-anchoring"),
               { timeout: 20_000 },
            )
            await sleep(1200) // well past the commit
            const ok = await p.evaluate(() => {
               const pane = document.querySelector<HTMLElement>(".srr-list")!
               const row = document.querySelector<HTMLElement>(".srr-row-current")
               if (!row) return false
               const r = row.getBoundingClientRect()
               return r.top >= 0 && r.bottom <= pane.clientHeight
            })
            expect(ok).toBe(true)
         } finally {
            font.release()
         }
      })
   })

   // The layout regression this suite originally shipped without. Reserving the
   // pane with body padding moves IN-FLOW content only, so every fixed bar has to
   // move its own left edge or it stays centered in the whole WINDOW: half a pane
   // width off the column it controls, and — because a viewport-centered 680px bar
   // starts at (vw − 680)/2 — painting over the pane at any width below
   // pane + 2*column. Asserted as an identity against .srr-container rather than
   // against numbers, so it holds if the pane width or the column ever changes.
   // The floating controls (D97) answer it a second way: their reading segment
   // spans pane→window edge and packs its capsules (lane · ‹ · Next, the
   // lane capsule there since the D97 addendum, ★ on the article's kicker line
   // since its addendum 2) as ONE group to its right end, 12px in from the
   // window's edge (D134), so the box measured for them below is that group,
   // held to that edge rather than to the column.
   it("aligns every fixed bar with the reader column and clears the pane", async () => {
      await withPage(browser, async (p) => {
         for (const width of [1000, 1280, 1440, 1920]) {
            await p.setViewport({ width, height: 900 })
            await p.goto(`${baseUrl}#!`, { waitUntil: "load" })
            await waitList(p)
            // Open an article so the reader column, the reading group's capsules
            // and the "Marked N read" snackbar are all live at once.
            await clickRow(p, "news title 0")
            await waitReader(p)
            await p.waitForFunction(() => !document.body.classList.contains("srr-loading"), { timeout: 20_000 })
            // Three of the four left-edge rules used to be asserted by NOTHING:
            // only the controls are up in this state, so every other bar took the
            // `continue` below and its rule could have been deleted silently.
            // Raise the other two by un-hiding them ([hidden] is the only thing
            // keeping either off screen): what is under test here is a
            // POSITIONING rule — where the box lands once it exists — not the
            // transport's or the snackbar's own show/hide logic, which their own
            // suites cover. Raising them "for real" is not available anyway:
            // headless Chromium decodes none of the fixture's media, so nothing
            // ever plays.
            await p.evaluate(() => {
               document.querySelector(".srr-player")!.removeAttribute("hidden")
               document.querySelector(".srr-snackbar")!.removeAttribute("hidden")
            })

            const m = await p.evaluate(() => {
               const box = (sel: string) => {
                  const n = document.querySelector<HTMLElement>(sel)
                  if (!n || !n.getClientRects().length) return null
                  const r = n.getBoundingClientRect()
                  return { left: Math.round(r.left), right: Math.round(r.right) }
               }
               const col = box(".srr-container")!
               const pane = box(".srr-list")!
               const bars: Record<string, { left: number; right: number } | null> = {}
               // The READING GROUP, not .srr-toolbar or .srr-tb-reader: the
               // layer spans the window, and the reading segment is a strip from
               // the pane's edge to 12px short of the window's that packs its
               // capsules to its right end (D134), so its own box asserts
               // nothing. What has to land at the window's right edge, clear of
               // the pane, is the group the strip packs — the union of the
               // capsules it shows (lane · ‹ · Next; back is the phone's) —
               // whose right edge moves if the strip's justify-content or its
               // right edge does. The list's own capsules ride the pane and are
               // asserted against it in pane.e2e.test.ts. Clearance stays
               // load-bearing for the other three, whose
               // `left: var(--split-pane-w)` is a real declaration a deletion can
               // take away: in the spine they are `left: 0; right: 0; margin: 0
               // auto`, i.e. centred on the whole window and painting over the
               // pane below ~1440px, which is the bug this width sweep was
               // written for.
               // Not .srr-player: since 2026-09-23 the player is a whole VIEW over
               // the window (the filter picker's shape), not a lane on the column
               // — asserted separately below.
               // The dock lane rides the column like the snackbar (the player's
               // folded corner circle sits at its right edge).
               const caps = [...document.querySelectorAll<HTMLElement>(".srr-tb-reader > :is(button, .srr-lane)")]
                  .map((e) => e.getBoundingClientRect())
                  .filter((r) => r.width > 1 && r.height > 1)
               bars["reading group"] =
                  caps.length === 0
                     ? null
                     : {
                          left: Math.round(Math.min(...caps.map((r) => r.left))),
                          right: Math.round(Math.max(...caps.map((r) => r.right))),
                       }
               for (const sel of [".srr-snackbar", ".srr-pin-progress", ".srr-player-dock-lane"]) bars[sel] = box(sel)
               const snack = document.querySelector(".srr-snackbar")!.getBoundingClientRect()
               return {
                  col,
                  pane,
                  bars,
                  caps: caps.length,
                  capsTop: Math.min(...caps.map((r) => r.top)),
                  capsMids: caps.map((r) => Math.round(r.top + r.height / 2)),
                  snackBottom: snack.bottom,
                  pill: box(".srr-new-pill"),
                  player: box(".srr-player"),
                  vw: innerWidth,
                  cw: document.documentElement.clientWidth,
               }
            })

            // Non-vacuity, per bar: a rule nothing measured is a rule nothing
            // asserts. Three of the four are up by construction above; only
            // .srr-pin-progress is genuinely conditional and keeps the `continue`.
            // The reading group is lane · ‹ · Next on one row (no back under split).
            expect(m.bars["reading group"], `reading group measured at ${width}px`).not.toBeNull()
            expect(m.caps, `reading group's capsules at ${width}px`).toBe(3)
            expect(new Set(m.capsMids).size, `reading group on one row at ${width}px`).toBe(1)
            // The snackbar rides the column above the capsules, never on them.
            expect(m.snackBottom, `snackbar clears the capsules at ${width}px`).toBeLessThanOrEqual(m.capsTop)
            // The player view spans the whole window at every width.
            expect(m.player, `player measured at ${width}px`).not.toBeNull()
            expect(m.player!.left, `player view left at ${width}px`).toBe(0)
            expect(m.player!.right, `player view right at ${width}px`).toBe(m.vw)
            expect(m.bars[".srr-snackbar"], `snackbar measured at ${width}px`).not.toBeNull()
            expect(m.bars[".srr-player-dock-lane"], `dock lane measured at ${width}px`).not.toBeNull()
            for (const [sel, bar] of Object.entries(m.bars)) {
               if (!bar) continue // not up in this state — nothing to place
               if (sel === "reading group") {
                  // At the window's right edge, 12px in (D134; ±1px for subpixel
                  // rounding)…
                  expect(Math.abs(m.cw - 12 - bar.right), `${sel} right inset at ${width}px`).toBeLessThanOrEqual(1)
               } else {
                  // Centred on the reader column (±1px for subpixel rounding)…
                  const barMid = (bar.left + bar.right) / 2
                  const colMid = (m.col.left + m.col.right) / 2
                  expect(Math.abs(barMid - colMid), `${sel} centre at ${width}px`).toBeLessThanOrEqual(1)
               }
               // …and never over the pane — live for the three fixed bars, and
               // for the reading group as much as its right edge is.
               expect(bar.left, `${sel} vs pane at ${width}px`).toBeGreaterThanOrEqual(m.pane.right)
            }
            // The arrivals pill is the LIST's affordance, so it goes the other
            // way: over the pane, never over the reader.
            if (m.pill) expect(m.pill.right).toBeLessThanOrEqual(m.pane.right)
         }
      })
   })

   it("hides the queue chip of a video whose bytes are gone", async () => {
      // A display:none anchor makes the corner chip's anchor() top/right invalid,
      // so the still-absolutely-positioned chip would fall back to its STATIC
      // position — a loose circle sitting on top of the prose.
      await withPage(browser, async (p) => {
         await p.setViewport({ width: 1280, height: 900 })
         await p.goto(`${baseUrl}#!`, { waitUntil: "load" })
         await waitList(p)
         await clickRow(p, "media title 0")
         await waitReader(p)
         // Wait for the media error to land, not a fixed sleep.
         await p.waitForFunction(() => !!document.querySelector(".srr-content video.srr-broken"), {
            timeout: 20_000,
         })
         const chip = await p.evaluate(() => {
            const c = document.querySelector(".srr-content .srr-queue-chip")
            // EXISTS (the queue entry stays — an `error` can be transient) but
            // paints nothing. Asserting only "not visible" would pass just as
            // happily if injectQueueChips had stopped making chips at all.
            return { present: !!c, shown: (c?.getClientRects().length ?? 0) > 0 }
         })
         expect(chip.present).toBe(true)
         expect(chip.shown).toBe(false)
         // …and the `p` key must not queue that invisible dead enclosure: with
         // the broken video the article's ONLY media, the key is a no-op rather
         // than a silent queueing of bytes that will never play.
         const queuedAfterKey = await p.evaluate(async () => {
            document.dispatchEvent(new KeyboardEvent("keydown", { key: "p", bubbles: true }))
            await new Promise((r) => setTimeout(r, 200))
            return (document.querySelector(".srr-content .srr-queue-chip") as HTMLElement)?.getAttribute("aria-pressed")
         })
         expect(queuedAfterKey).toBe("false")
      })
   })

   it("stands the pager drag down under split", async () => {
      // The reader is in normal flow, so its drag transform paints above the
      // z-auto fixed pane with nothing to clip it — the article would slide
      // straight across the list. gestures.ts declines the gesture instead.
      await withPage(browser, async (p) => {
         await p.setViewport({ width: 1280, height: 900 })
         await p.goto(`${baseUrl}#!`, { waitUntil: "load" })
         await waitList(p)
         await clickRow(p, "news title 1")
         await waitReader(p)
         const hashBefore = await p.evaluate(() => location.hash)

         const previewShown = await p.evaluate(async () => {
            const art = document.querySelector<HTMLElement>("article.srr-reader")!
            const r = art.getBoundingClientRect()
            const cx = r.left + r.width / 2
            const cy = r.top + 200
            const fire = (type: string, x: number, y: number) => {
               const t = new Touch({ identifier: 1, target: art, clientX: x, clientY: y })
               const empty = type === "touchend"
               art.dispatchEvent(
                  new TouchEvent(type, {
                     bubbles: true,
                     cancelable: true,
                     touches: empty ? [] : [t],
                     targetTouches: empty ? [] : [t],
                     changedTouches: [t],
                  }),
               )
            }
            fire("touchstart", cx, cy)
            let seen = false
            for (let d = 10; d <= 160; d += 30) {
               fire("touchmove", cx - d, cy)
               await new Promise((res) => requestAnimationFrame(res))
               if (document.querySelector(".srr-pager-page.srr-pager-show")) seen = true
            }
            fire("touchend", cx - 160, cy)
            return seen
         })
         expect(previewShown).toBe(false)
         // And the drag committed no step.
         expect(await p.evaluate(() => location.hash)).toBe(hashBefore)
      })
   })

   it("brings the reader pane along when a lane change moves the cursor", async () => {
      // The LIST-surface lane change specifically: picker.onSelect routes a pick
      // to nav.switchFilter when view is "reader" (the reader has always followed
      // there) but to selectFilter when it is "list" — and in split the reader
      // pane is still on screen with its arrows live. selectTokens calls
      // restPaneOnLaneChange (spec 2026-10-19 §6): a pane holding an article the
      // new lane does not list is repainted as the lane's placeholder and the
      // cursor is seated on the lane's anchor; without it the pane would keep
      // showing a news article while Next stepped from an invisible sport
      // position. Nothing lands, so nothing is marked.
      await withPage(browser, async (p) => {
         await p.setViewport({ width: 1280, height: 900 })
         await p.goto(`${baseUrl}#!`, { waitUntil: "load" })
         await waitList(p)
         await clickRow(p, "news title 0")
         await waitReader(p)
         // Back to the list HASH: view flips to "list" while the pane keeps its
         // article (the contract the browser-back case above pins) — the exact
         // state in which a lane change used to desync.
         await p.goBack()
         await p.waitForFunction(() => document.body.classList.contains("srr-view-list"), { timeout: 20_000 })
         await p.waitForFunction(() => !document.body.classList.contains("srr-loading"), { timeout: 20_000 })
         expect(await p.evaluate(() => document.querySelector(".srr-title")?.textContent)).toBe("news title 0")

         // Open the picker and pick the Sport lane — a disjoint chron range, so
         // the open news article cannot be a member and the cursor must move.
         await p.evaluate(() => document.querySelector<HTMLElement>(".srr-lane-name")?.click())
         // Wait for real ROWS, not the always-present overlay element.
         await p.waitForFunction(
            () =>
               [...document.querySelectorAll(".srr-picker-filter a")].some((e) => /sport/i.test(e.textContent || "")),
            { timeout: 20_000 },
         )
         await p.evaluate(() => {
            const row = [...document.querySelectorAll<HTMLElement>(".srr-picker-filter a")].find((e) =>
               /sport/i.test(e.textContent || ""),
            )
            row?.click()
         })
         // The pane must rest on SPORT's placeholder, not stay on news title 0:
         // its copy names the lane and its pill counts sport's 15 unread.
         await p.waitForFunction(
            () =>
               !!document.querySelector(".srr-reader.srr-reader-empty") &&
               document.querySelector(".srr-reader .srr-empty-eyebrow")?.textContent === "Sport",
            { timeout: 20_000 },
         )
         expect(await p.evaluate(() => document.querySelector(".srr-reader .srr-empty-msg")?.textContent)).toBe(
            "15 unread. Tap Next to start reading.",
         )
         expect(await p.evaluate(() => document.querySelector(".srr-next-count")?.textContent)).toBe("15")
         // …the list pane highlights the lane's first unread, the row Next opens…
         await p.waitForFunction(
            () => document.querySelector(".srr-list .srr-row-current .srr-row-title")?.textContent === "sport title 0",
            { timeout: 20_000 },
         )
         // …and the lane change marked nothing: news title 0 was opened (read),
         // sport title 0 was never shown.
         await drain(p)
         const f = await api(d).flags()
         expect([f.get(0), f.get(15)]).toEqual([true, false])
      })
   })

   // model.cursor is ONE cursor for two surfaces. A rebuild of the list — a Show-read
   // flip, a search keystroke — used to re-seed it from the list's own anchor
   // while the reader kept its article: the pane then highlighted one article,
   // the reader showed another, and the ‹ / Next capsules stepped from the
   // highlight (measured: Next from a displayed chron 20 landed on 25).
   it("a list rebuild leaves the cursor with the article the pane is showing", async () => {
      await withPage(browser, async (p) => {
         await p.setViewport({ width: 1280, height: 900 })
         await p.goto(`${baseUrl}#!`, { waitUntil: "load" })
         await waitList(p)
         await clickRow(p, "news title 3")
         await waitReader(p)
         const before = await p.evaluate(() => location.hash)

         // Show read ON, then OFF, from the lane sheet (D207): the
         // second flip re-anchors the list at the lane's oldest unread — a
         // different article from the one on screen.
         // A real open (the sheet up and still) and a real click on the eye,
         // whose pressed state is the proof the flip landed; the sheet is still
         // up after it (it stays open on a flip), and Escape closes it.
         const flipShowRead = async () => {
            await openLaneSheet(p)
            const was = await p.$eval(".srr-picker-showread", (e) => e.getAttribute("aria-pressed"))
            await p.click(".srr-picker-showread")
            await p.waitForFunction(
               (w) => document.querySelector(".srr-picker-showread")?.getAttribute("aria-pressed") !== w,
               { timeout: 20_000 },
               was,
            )
            expect(await p.$eval(".srr-picker", (e) => (e as HTMLElement).hidden)).toBe(false)
            await p.keyboard.press("Escape")
            await waitSheetClosed(p)
            // The flip's list rebuild has landed: rows are back and Next is live
            // again (it is disabled while the list it steps through rebuilds).
            await p.waitForFunction(
               () =>
                  !document.body.classList.contains("srr-loading") &&
                  document.querySelectorAll(".srr-list a.srr-row").length > 0 &&
                  document.querySelector<HTMLButtonElement>(".srr-next")?.disabled === false,
               { timeout: 20_000 },
            )
         }
         await flipShowRead()
         await flipShowRead()

         // The reader never moved…
         expect(await p.evaluate(() => location.hash)).toBe(before)
         // …and the step from here is the NEXT article, not a jump from wherever
         // the rebuild would have parked the cursor.
         const chron = Number(before.slice(1).split("!")[0])
         await p.evaluate(() => document.querySelector<HTMLButtonElement>(".srr-next")?.click())
         await p.waitForFunction((h) => location.hash !== h, { timeout: 20_000 }, before)
         expect(Number((await p.evaluate(() => location.hash)).slice(1).split("!")[0])).toBe(chron + 1)
      })
   })

   // Typing a query is the same rebuild from the other direction — and it used to
   // leave the ‹ / Next capsules DEAD as well as desynced, because nav's cursor had
   // moved to a hit while the reader still showed the article behind it. The
   // article is no match, older than every hit: a search lists only its matches
   // and the article is no row of it, so Next lands on the NEWEST match, the top
   // of the list (D87's behaviour, restored by D196,
   // which amends D88).
   it("keeps the reader steppable while a search query rebuilds the pane", async () => {
      await withPage(browser, async (p) => {
         await p.setViewport({ width: 1280, height: 900 })
         await p.goto(`${baseUrl}#!`, { waitUntil: "load" })
         await waitList(p)
         await clickRow(p, "news title 2")
         await waitReader(p)
         const shown = await p.evaluate(() => document.querySelector(".srr-title")?.textContent)

         await p.keyboard.press("/")
         await p.waitForFunction(() => document.body.classList.contains("srr-searching"), { timeout: 20_000 })
         await p.keyboard.type("sport")
         await p.waitForFunction(
            () => [...document.querySelectorAll(".srr-list a.srr-row")].some((r) => /sport/i.test(r.textContent || "")),
            { timeout: 20_000 },
         )
         // The pane rebuilt into the results, the reader kept its article, which
         // is no row of them…
         expect(await p.evaluate(() => document.querySelector(".srr-title")?.textContent)).toBe(shown)
         const titles = await p.$$eval(".srr-list a.srr-row .srr-row-title", (els) => els.map((e) => e.textContent))
         expect(titles).not.toContain(shown)
         expect(titles[0]).toBe("sport title 14")
         // …and Next still steps it rather than sitting inert: to the newest match.
         await p.waitForFunction(() => document.querySelector<HTMLButtonElement>(".srr-next")?.disabled === false, {
            timeout: 20_000,
         })
         const before = await p.evaluate(() => location.hash)
         await p.evaluate(() => document.querySelector<HTMLButtonElement>(".srr-next")?.click())
         await p.waitForFunction((h) => location.hash !== h, { timeout: 20_000 }, before)
         await p.waitForFunction(() => document.querySelector(".srr-title")?.textContent === "sport title 14", {
            timeout: 20_000,
         })

         // The bar reserves its OWN height in the pane: a short query adds the
         // note line, and a fixed reserve then left the bar sitting on the
         // first thing the pane shows. "ne" sends no search under the 3-letter
         // rule (design §6.6), so that is the empty state saying why (5g-f), not
         // a row.
         await p.evaluate(() => {
            const i = document.querySelector<HTMLInputElement>(".srr-search-input")!
            i.value = "ne"
            i.dispatchEvent(new Event("input", { bubbles: true }))
         })
         await p.waitForFunction(() => !document.querySelector<HTMLElement>(".srr-search-note")?.hidden, {
            timeout: 20_000,
         })
         const clearance = await p.evaluate(() => {
            const bar = document.querySelector(".srr-searchbar")!.getBoundingClientRect()
            const first = document
               .querySelector(".srr-list a.srr-row, .srr-list .srr-list-empty")
               ?.getBoundingClientRect()
            return { barBottom: Math.round(bar.bottom), firstTop: first ? Math.round(first.top) : null }
         })
         expect(clearance.firstTop, "a row or the empty state must be rendered to measure against").not.toBeNull()
         expect(clearance.firstTop!).toBeGreaterThanOrEqual(clearance.barBottom)

         // The bar rides the pane and stays up on the reader surface, so `/` has
         // to CLOSE it from there too — the list-only toggle made it a one-way
         // door under split: a pinned bar the key could no longer dismiss.
         await p.keyboard.press("/")
         await p.waitForFunction(() => !document.body.classList.contains("srr-searching"), { timeout: 20_000 })
      })
   })

   // A `#pos` deep link (a shared link, a restored session) is the one entry
   // that never goes through the list surface: route()'s numeric branch makes no
   // list call at all, and the pane is built by guard()'s followCursor instead.
   // Nothing covered that seam, so a pane that failed to build behind an open
   // article would have gone unnoticed.
   it("builds the list pane beside a #pos deep link", async () => {
      await withPage(browser, async (p) => {
         await p.setViewport({ width: 1280, height: 900 })
         await p.goto(`${baseUrl}#7`, { waitUntil: "load" })
         await waitReader(p)
         expect(await visible(p, ".srr-list")).toBe(true)
         // …with rows, and the deep-linked article marked as the cursor row.
         await p.waitForFunction(
            () => document.querySelector(".srr-list .srr-row-current")?.getAttribute("data-chron") === "7",
            { timeout: 20_000 },
         )
      })
   })

   // A breakpoint crossing must re-assert the LAYOUT without re-routing: the
   // reader keeps its article, its DOM and its scroll position (Chrome
   // re-evaluates width queries against the page box while printing, so Ctrl-P
   // fires a crossing and its undo).
   it("keeps the open article and its scroll across a breakpoint crossing", async () => {
      await withPage(browser, async (p) => {
         await p.setViewport({ width: 1280, height: 900 })
         await p.goto(`${baseUrl}#7`, { waitUntil: "load" })
         await waitReader(p)
         await p.evaluate(() => {
            ;(document.querySelector(".srr-content") as HTMLElement).style.minHeight = "3000px"
            window.scrollTo(0, 600)
         })
         const before = await p.evaluate(() => ({
            y: window.scrollY,
            hash: location.hash,
            title: document.querySelector(".srr-title")?.textContent,
         }))
         expect(before.y).toBeGreaterThan(0)
         await p.setViewport({ width: 800, height: 900 })
         await sleep(400)
         await p.setViewport({ width: 1280, height: 900 })
         await sleep(600)
         const after = await p.evaluate(() => ({
            y: window.scrollY,
            hash: location.hash,
            title: document.querySelector(".srr-title")?.textContent,
            split: document.body.classList.contains("srr-split"),
            listShown: !document.querySelector<HTMLElement>(".srr-list")!.hidden,
         }))
         expect(after.title).toBe(before.title)
         expect(after.hash).toBe(before.hash)
         expect(after.split).toBe(true)
         expect(after.listShown).toBe(true) // the pane is back, not left hidden
         expect(after.y).toBeGreaterThan(0) // …and the article did not jump to the top
      })
   })

   // The same crossing made from the LIST surface, which is where it broke. The
   // single-surface layout HIDES the article; readerLive() reads that hidden
   // flag, so on the way back the question was being asked of a pane still
   // marked hidden by the layout being left. It answered "no article here" for
   // a reader holding a perfectly good one, and the resting paint replaced it
   // with "Not started".
   it("keeps the open article — and its chrome — when the LIST surface re-enters split", async () => {
      await withPage(browser, async (p) => {
         await p.setViewport({ width: 1280, height: 900 })
         await p.goto(`${baseUrl}#!`, { waitUntil: "load" })
         await waitList(p)
         await clickRow(p, "news title 5")
         await waitReader(p)
         // Back to the LIST surface, article still beside it.
         await p.keyboard.press("Escape")
         await p.waitForFunction(() => document.body.classList.contains("srr-view-list"), { timeout: 10_000 })
         const chrome = () =>
            p.evaluate(() => ({
               title: document.querySelector(".srr-title")?.textContent,
               resting: !!document.querySelector(".srr-reader.srr-reader-empty"),
               prev: (document.querySelector(".srr-prev") as HTMLButtonElement).disabled,
               next: (document.querySelector(".srr-next") as HTMLButtonElement).disabled,
            }))
         const before = await chrome()
         expect(before.resting).toBe(false)

         await p.setViewport({ width: 800, height: 900 })
         await sleep(400)
         await p.setViewport({ width: 1280, height: 900 })
         await sleep(700)

         // Byte-for-byte the state it left with: the crossing re-asserts the
         // layout, it does not re-decide what the reader is showing.
         expect(await chrome()).toEqual(before)
      })
   })

   // Under split the reader never leaves the screen, so Escape back into it is a
   // FOCUS change. Routing it through a render tore the mounted article down and
   // scrolled it to the top: glance at the list and come back, and you had lost
   // your place in an article that was visible the whole time.
   it("re-entering the reader keeps the mounted article and its scroll", async () => {
      await withPage(browser, async (p) => {
         await p.setViewport({ width: 1280, height: 700 })
         await p.goto(`${baseUrl}#!`, { waitUntil: "load" })
         await waitList(p)
         await clickRow(p, "news title 5")
         await waitReader(p)
         // The shared fixture's articles are one line long, so give this one a
         // tall marker: it makes the reader column genuinely window-scrollable
         // AND is destroyed by a re-render (the content host's children are
         // replaced), so one node answers both halves of the contract.
         await p.evaluate(() => {
            const tall = document.createElement("div")
            tall.dataset.e2eMark = "kept"
            tall.style.height = "2000px"
            document.querySelector(".srr-content")!.append(tall)
            window.scrollTo(0, 300)
         })
         await sleep(300)
         const scrolled = await p.evaluate(() => Math.round(scrollY))
         expect(scrolled).toBeGreaterThan(0)

         await p.keyboard.press("Escape") // → the list surface
         await p.waitForFunction(() => document.body.classList.contains("srr-view-list"), { timeout: 10_000 })
         await p.keyboard.press("Escape") // → back into the reader
         await p.waitForFunction(() => !document.body.classList.contains("srr-view-list"), { timeout: 10_000 })
         await sleep(400)

         expect(
            await p.evaluate(() => ({
               kept: !!document.querySelector(".srr-content [data-e2e-mark='kept']"),
               title: document.querySelector(".srr-title")?.textContent,
               y: Math.round(scrollY),
            })),
         ).toEqual({ kept: true, title: "news title 5", y: scrolled })
      })
   })
})

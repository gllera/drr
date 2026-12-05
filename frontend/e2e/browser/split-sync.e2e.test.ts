import { afterAll, beforeAll, beforeEach, describe, expect, it } from "vitest"
import type { Browser, Page } from "puppeteer"

import { startDrr, type DrrServe } from "../drr-serve"
import type { FeedServer } from "../harness"
import { launchBrowser, waitList, waitReader } from "./helpers"
import { api, drain, frames, openLaneSheet, settled, sleep, waitFlag, waitSheetClosed } from "./kit"
import { clickRow, hitTest, seedSplit, splitFeeds, visible, waitOpened, withPage } from "./split-kit"

// The split view (body.srr-split, ≥1000px), continued: split.e2e.test.ts's later
// cases, in a file of their own so that the two halves run in parallel (D120;
// the one file was the browser suite's longest, the floor under its wall time).
// The same store (split-kit.ts), one drr serve for the file, the read state reset
// before each case, and each case in a fresh context. These keep the two panes in
// step: a re-tapped row and the row's ★ agreeing with the reader, Keep unread
// following the pane's article under a lane that does not hold it, the resting
// placeholder and Next, a lane change re-filtering the pane, the cursor handed
// back on re-entering split, printing, the narrow-viewport regression (single
// surface, exactly as before), a live viewport crossing, a new lane's
// placeholder, and the pending pill after a row swipe.

// The per-file proxy's origin (drr-serve.ts, D38), assigned in beforeAll.
let baseUrl = ""

describe("browser: split view (two-pane desktop), the panes kept in step", () => {
   let d: DrrServe
   let feeds: FeedServer
   let browser: Browser

   beforeAll(async () => {
      feeds = await splitFeeds()
      d = await startDrr()
      baseUrl = d.baseUrl
      await seedSplit(d, feeds)
      browser = await launchBrowser()
   })

   // Reading marks articles read on the server, which every case shares.
   beforeEach(() => api(d).reset())

   afterAll(async () => {
      await browser?.close()
      await d?.stop()
      await feeds?.close()
   })

   // The row tap is the same act as Escape back into the reader (split.e2e.test.ts,
   // "re-entering the reader keeps the mounted article and its scroll"), through
   // the other affordance —
   // and it went straight to nav.goTo, so tapping the row the pane was already
   // showing re-rendered the article and threw the scroll away. It must also
   // leave the URL naming the article: a focus-only re-entry that skips the hash
   // write is what makes Escape, Escape, reload land on an empty resting pane.
   it("tapping the row the pane already shows keeps its scroll, and names it in the URL", async () => {
      await withPage(browser, async (p) => {
         await p.setViewport({ width: 1280, height: 700 })
         await p.goto(`${baseUrl}#!`, { waitUntil: "load" })
         await waitList(p)
         await clickRow(p, "news title 5")
         await waitReader(p)
         // Same tall marker as that split.e2e.test.ts case: scrollable AND
         // destroyed by a re-render, so one node answers both halves.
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

         await p.keyboard.press("Escape") // → the list surface, hash drops the position
         await p.waitForFunction(() => document.body.classList.contains("srr-view-list"), { timeout: 10_000 })
         await clickRow(p, "news title 5") // …and back in through the ROW
         await p.waitForFunction(() => !document.body.classList.contains("srr-view-list"), { timeout: 10_000 })
         await sleep(400)

         expect(
            await p.evaluate(() => ({
               kept: !!document.querySelector(".srr-content [data-e2e-mark='kept']"),
               y: Math.round(scrollY),
               pos: location.hash.slice(1).split("!")[0],
               stored: (localStorage.getItem("srr-hash") ?? "").slice(1).split("!")[0],
            })),
         ).toEqual({ kept: true, y: scrolled, pos: "5", stored: "5" })
      })
   })

   // ONE saved set, TWO paints on screen at once — and each toggle path repainted
   // only its own, on the premise that the other re-derives "when you return to
   // it". Under split there is no return: the row and the reader's ★ sat asserting
   // opposite things about one article, and a second toggle composed them into a
   // state neither showed.
   it("the row's ★ and the reader's save button agree, both ways", async () => {
      await withPage(browser, async (p) => {
         await p.setViewport({ width: 1280, height: 900 })
         await p.goto(`${baseUrl}#!`, { waitUntil: "load" })
         await waitList(p)
         await clickRow(p, "news title 5")
         await waitReader(p)

         const state = () =>
            p.evaluate(() => {
               const row = document.querySelector(".srr-list a.srr-row.srr-row-current")
               return {
                  rowStar: !!row?.classList.contains("srr-row-saved"),
                  rowAria: row?.querySelector(".srr-row-star")?.getAttribute("aria-pressed") ?? null,
                  button: !!document.querySelector(".srr-save")?.classList.contains("srr-saved"),
               }
            })

         // …from the reader's button (★ on the article's kicker line, D97 addendum 2).
         await p.click(".srr-save")
         await p.waitForFunction(() => !!document.querySelector(".srr-row-current.srr-row-saved"), { timeout: 10_000 })
         expect(await state()).toEqual({ rowStar: true, rowAria: "true", button: true })

         // …and back from the row's own star. This press is a REAL coordinate
         // click, never a synthetic .click(), because it is also the only thing
         // in the suite that pins list.ts's controlsInset() under split — the
         // pane's floating capsules reserved at the bottom of the pane. "news
         // title 5" is 26th of 31 rows, so followCursor scrolls it in from below
         // and parks it flush against that reserve; drop the reserve (the
         // retired `if (isSplit()) return 0`) and the row lands UNDER the
         // capsules, where this press hits one of them instead. Verified by planting exactly
         // that: it fails here and nowhere else in the browser layer. State the
         // geometry first so that failure reads as itself.
         expect(await hitTest(p, ".srr-row-current .srr-row-star"), "the cursor row's ★ must be pressable").toBe("ok")
         await p.click(".srr-row-current .srr-row-star")
         await p.waitForFunction(() => !document.querySelector(".srr-save")?.classList.contains("srr-saved"), {
            timeout: 10_000,
         })
         expect(await state()).toEqual({ rowStar: false, rowAria: "false", button: false })
      })
   })

   // Keep unread is the read flag of the article the pane shows, whatever the
   // list's lane holds (D97 follow-up). A query it does not match, or a
   // Show-read flip, leaves the article in the reader over a view with no card
   // for it — a search never asks about a non-match, and an entered lane's view
   // is the view over nothing until it opens (D126) — and the button read it
   // as kept unread: pressed, its presses marking it read, which it already
   // was. It reads it read, a press keeps it unread on the server, a press
   // again reads it.
   describe("Keep unread follows the pane's article over a lane that does not hold it", () => {
      const waitKeep = (p: Page, pressed: boolean) =>
         p.waitForFunction(
            (w) => document.querySelector(".srr-keep-unread")?.getAttribute("aria-pressed") === w,
            { timeout: 20_000 },
            String(pressed),
         )
      const $keep = (p: Page) => p.$eval(".srr-keep-unread", (e) => e.getAttribute("aria-pressed"))
      const $title = (p: Page) => p.evaluate(() => document.querySelector(".srr-title")?.textContent)
      // Open `title` in the reader beside the pane: read on the server, the
      // toggle armed and not pressed.
      const openRead = async (p: Page, title: string): Promise<number> => {
         await p.setViewport({ width: 1280, height: 900 })
         await p.goto(`${baseUrl}#!`, { waitUntil: "load" })
         await waitList(p)
         await clickRow(p, title)
         const id = await api(d).idOf(title)
         await drain(p)
         await waitFlag(d, id, true)
         await waitKeep(p, false)
         return id
      }
      // Two presses: kept unread on the server and pressed, then read again.
      const pressTwice = async (p: Page, id: number) => {
         await p.click(".srr-keep-unread")
         await waitKeep(p, true)
         await drain(p)
         await waitFlag(d, id, false)
         await p.click(".srr-keep-unread")
         await waitKeep(p, false)
         await drain(p)
         await waitFlag(d, id, true)
      }

      it("under a query that does not match it", async () => {
         await withPage(browser, async (p) => {
            const id = await openRead(p, "news title 2")
            await p.keyboard.press("/")
            await p.waitForFunction(() => document.body.classList.contains("srr-searching"), { timeout: 20_000 })
            await p.keyboard.type("sport")
            await p.waitForFunction(
               () =>
                  [...document.querySelectorAll(".srr-list a.srr-row")].some((r) => /sport/i.test(r.textContent || "")),
               { timeout: 20_000 },
            )
            await frames(p, 5)
            expect(await $title(p)).toBe("news title 2") // the reader kept it, no row of the matches
            expect(await $keep(p)).toBe("false")
            await pressTwice(p, id)
         })
      })

      it("after a Show-read flip", async () => {
         await withPage(browser, async (p) => {
            const id = await openRead(p, "news title 3")
            // The lane sheet's Show read (D207): a real open and click, the
            // eye pressed as the proof the flip landed, then the sheet closed.
            await openLaneSheet(p)
            await p.click(".srr-picker-showread")
            await p.waitForFunction(
               () => document.querySelector(".srr-picker-showread")?.getAttribute("aria-pressed") === "true",
               { timeout: 20_000 },
            )
            await p.keyboard.press("Escape")
            await waitSheetClosed(p)
            await settled(p)
            // Show read on: the pane lists the read article it shows.
            await p.waitForFunction(
               () =>
                  [...document.querySelectorAll(".srr-list a.srr-row")].some(
                     (r) => r.querySelector(".srr-row-title")?.textContent === "news title 3",
                  ),
               { timeout: 20_000 },
            )
            await frames(p, 5)
            expect(await $title(p)).toBe("news title 3")
            expect(await $keep(p)).toBe("false")
            await pressTwice(p, id)
         })
      })
   })

   // The resting pane is the placeholder beside the row the list highlights
   // (D79), and its Next OPENS that row (app.ts startOrStepRight → enterReader)
   // — never the one after it, the bug srr's "start reading" panel once had
   // and a nav.right() from the seeded cursor would bring back.
   it("rests on the placeholder beside the highlighted row, and Next opens that row", async () => {
      await withPage(browser, async (p) => {
         await p.setViewport({ width: 1280, height: 900 })
         await p.goto(`${baseUrl}#!`, { waitUntil: "load" })
         await waitList(p)
         // A list-only boot seats the cursor on the lane's anchor and rests the
         // pane on the placeholder.
         await p.waitForFunction(() => !!document.querySelector(".srr-row-current"), { timeout: 10_000 })
         const highlighted = await p.evaluate(
            () => document.querySelector(".srr-row-current .srr-row-title")?.textContent,
         )
         expect(highlighted).toBe("news title 0")
         await p.waitForFunction(() => !!document.querySelector(".srr-reader.srr-reader-empty"), { timeout: 20_000 })

         await settled(p)
         await p.evaluate(() => (document.querySelector(".srr-next") as HTMLButtonElement).click())
         await waitOpened(p, "news title 0")
         // And from the article, Next steps on as it always did.
         await settled(p)
         await p.evaluate(() => (document.querySelector(".srr-next") as HTMLButtonElement).click())
         await p.waitForFunction(() => document.querySelector(".srr-title")?.textContent === "news title 1", {
            timeout: 20_000,
         })
      })
   })

   // A lane change made from the READER surface (nav.switchFilter) must take
   // the pane with it: srr once kept the PREVIOUS lane's rows beside a toolbar
   // readout naming the new one. Row COUNT is the discriminator: [ALL] has 31
   // here, Sport 15.
   it("re-filters the list pane when the lane changes from the reader surface", async () => {
      await withPage(browser, async (p) => {
         await p.setViewport({ width: 1280, height: 900 })
         await p.goto(`${baseUrl}#!`, { waitUntil: "load" })
         await waitList(p)
         await clickRow(p, "news title 5")
         await waitReader(p)
         const all = await p.evaluate(() => document.querySelectorAll(".srr-list a.srr-row").length)
         expect(all).toBeGreaterThan(15)

         // Pick a lane from the READER (view stays "reader": switchFilter lands
         // the pane on the picked lane's not-started placeholder).
         await p.evaluate(() => (document.querySelector(".srr-lane-name") as HTMLElement).click())
         await p.waitForFunction(() => !document.querySelector<HTMLElement>(".srr-picker")!.hidden, { timeout: 10_000 })
         await p.evaluate(() => {
            const row = [...document.querySelectorAll(".srr-picker a")].find((e) => e.textContent?.includes("Sport"))
            ;(row as HTMLElement | undefined)?.click()
         })
         await p.waitForFunction(() => location.hash.includes("!"), { timeout: 10_000 })
         await sleep(900)

         // The pane must already show the new lane — not on the next return to it.
         const after = await p.evaluate(() => ({
            view: document.body.classList.contains("srr-view-list") ? "list" : "reader",
            rows: document.querySelectorAll(".srr-list a.srr-row").length,
            titles: [...document.querySelectorAll(".srr-list .srr-row-title")].map((e) => e.textContent ?? ""),
         }))
         expect(after.view).toBe("reader")
         expect(after.rows).toBeLessThan(all)
         expect(after.titles.every((t) => t.startsWith("sport"))).toBe(true)
      })
   })

   // Below the breakpoint the list is the ONLY surface, so its rebuild
   // legitimately claims the shared cursor — a search rebuild seats it on the
   // newest hit. That claim then arrived back in split naming an article the pane
   // has never shown: the arrows stepped from an invisible row while the reader
   // showed something else. Crossing INTO split hands the cursor to the pane.
   it("hands the cursor back to the pane when re-entering split", async () => {
      await withPage(browser, async (p) => {
         await p.setViewport({ width: 1280, height: 900 })
         await p.goto(`${baseUrl}#!`, { waitUntil: "load" })
         await waitList(p)
         await clickRow(p, "news title 5")
         await waitReader(p)
         await p.keyboard.press("Escape") // list surface, article still beside it
         await p.waitForFunction(() => document.body.classList.contains("srr-view-list"), { timeout: 10_000 })
         // A query whose hits are all in the OTHER feed, so a list-side cursor
         // claim is unmistakably not the article in the pane.
         await p.keyboard.press("/")
         await p.waitForFunction(() => location.hash.includes("q%3A") || location.hash.includes("q:"), {
            timeout: 10_000,
         })
         await p.type(".srr-search-input", "sport")
         await p.waitForFunction(() => document.querySelectorAll(".srr-list a.srr-row").length > 0, { timeout: 10_000 })
         const before = await p.evaluate(() => ({
            title: document.querySelector(".srr-title")?.textContent,
            next: document.querySelector(".srr-next-count")?.textContent,
         }))

         await p.setViewport({ width: 800, height: 900 })
         await sleep(600)
         await p.setViewport({ width: 1280, height: 900 })
         await sleep(900)

         // The pane still shows its article AND its chrome still describes that
         // article's place in the hit set — not the row the narrow list seated.
         expect(
            await p.evaluate(() => ({
               title: document.querySelector(".srr-title")?.textContent,
               next: document.querySelector(".srr-next-count")?.textContent,
            })),
         ).toEqual(before)
      })
   })

   // Printing re-evaluates the breakpoint against the PAGE box: Chrome fires a
   // crossing, then — after print media has stopped matching — its undo. The
   // screen layout must come back exactly as it was, and stay.
   it("comes back from printing with the two-pane layout intact", async () => {
      await withPage(browser, async (p) => {
         await p.setViewport({ width: 1280, height: 900 })
         await p.goto(`${baseUrl}#!`, { waitUntil: "load" })
         await waitList(p)
         await p.waitForFunction(() => document.body.classList.contains("srr-split"))
         await p.pdf({ width: "600px", height: "800px" })
         await p.waitForFunction(() => document.body.classList.contains("srr-split"), { timeout: 5_000 })
         // A later layout write (focus moving to the reader) must not lose it either.
         await clickRow(p, "news title 0")
         await waitReader(p)
         expect(await p.evaluate(() => document.body.classList.contains("srr-split"))).toBe(true)
      })
   })

   it("stays single-surface below the breakpoint (regression)", async () => {
      await withPage(browser, async (p) => {
         await p.setViewport({ width: 420, height: 900 })
         await p.goto(`${baseUrl}#!`, { waitUntil: "load" })
         await waitList(p)
         expect(await p.evaluate(() => document.body.classList.contains("srr-split"))).toBe(false)

         await clickRow(p, "news title 0")
         await waitReader(p)
         // Narrow: opening the reader hides the list, exactly as before.
         expect(await visible(p, ".srr-list")).toBe(false)
      })
   })

   it("a live viewport crossing rewires both directions", async () => {
      // The breakpoint owner (split.ts) re-routes on a LIVE resize — no reload,
      // no goto. Crossing split→narrow from the reader view must land the plain
      // single-surface reader (the list hidden, its pane observer/pill torn down
      // by invalidate), and crossing back must bring both panes up with the
      // cursor row highlighted — and leave the mutex/nav live, proven by a
      // keyboard step actually advancing the hash afterwards.
      await withPage(browser, async (p) => {
         await p.setViewport({ width: 1280, height: 900 })
         await p.goto(`${baseUrl}#!`, { waitUntil: "load" })
         await waitList(p)
         await clickRow(p, "news title 0")
         await waitReader(p)
         expect(await visible(p, ".srr-list")).toBe(true)

         // Split → narrow on the live page: single surface, reader keeps the view.
         await p.setViewport({ width: 420, height: 900 })
         await p.waitForFunction(
            () => !document.body.classList.contains("srr-split") && !document.body.classList.contains("srr-loading"),
            { timeout: 20_000 },
         )
         expect(await visible(p, "article.srr-reader")).toBe(true)
         expect(await visible(p, ".srr-list")).toBe(false)

         // Narrow → split: both panes return, the pane highlights the open article.
         await p.setViewport({ width: 1280, height: 900 })
         await p.waitForFunction(
            () => document.body.classList.contains("srr-split") && !document.body.classList.contains("srr-loading"),
            { timeout: 20_000 },
         )
         await p.waitForFunction(() => !!document.querySelector(".srr-list .srr-row-current"), { timeout: 20_000 })
         expect(await visible(p, ".srr-list")).toBe(true)
         expect(await visible(p, "article.srr-reader")).toBe(true)

         // The re-route released the mutex and nav is live: a step advances.
         const before = await p.evaluate(() => Number(location.hash.slice(1).split("!")[0]))
         await p.keyboard.press("ArrowRight")
         await p.waitForFunction((b) => Number(location.hash.slice(1).split("!")[0]) > b, { timeout: 20_000 }, before)
      })
   })
   // A lane change made from the READER surface goes through nav.switchFilter,
   // a landing on the lane's not-started placeholder (spec 2026-10-19 §4, D79):
   // the pane shows no article, the list's rebuild seeds the highlight on the
   // lane's first unread, and nothing is marked. Next from that placeholder
   // opens the HIGHLIGHTED row (startOrStepRight → enterReader), not the one
   // after it — srr once blanked the pane here and skipped the first article
   // on Next, and a nav.right() from the seeded cursor would do the same.
   it("rests the pane on the new lane's placeholder; Next opens its FIRST article", async () => {
      await withPage(browser, async (p) => {
         await p.setViewport({ width: 1280, height: 900 })
         await p.goto(`${baseUrl}#!`, { waitUntil: "load" })
         await waitList(p)
         await clickRow(p, "news title 5")
         await waitReader(p)
         await p.evaluate(() => (document.querySelector(".srr-lane-name") as HTMLElement).click())
         await p.waitForFunction(() => !document.querySelector<HTMLElement>(".srr-picker")!.hidden, { timeout: 10_000 })
         await p.evaluate(() => {
            const row = [...document.querySelectorAll(".srr-picker a")].find((e) => e.textContent?.includes("Sport"))
            ;(row as HTMLElement | undefined)?.click()
         })
         // The placeholder, and the row the list highlights is the lane's first unread.
         await p.waitForFunction(() => !!document.querySelector(".srr-reader.srr-reader-empty"), { timeout: 20_000 })
         await p.waitForFunction(
            () => document.querySelector(".srr-row-current .srr-row-title")?.textContent === "sport title 0",
            { timeout: 20_000 },
         )
         // A lane change marks NOTHING: only the news row opened before is read.
         await drain(p)
         let f = await api(d).flags()
         expect([f.get(5), f.get(15), f.get(16)]).toEqual([true, false, false])

         // Next opens the FIRST article (shown, so marked)…
         await settled(p)
         await p.evaluate(() => (document.querySelector(".srr-next") as HTMLButtonElement).click())
         await waitOpened(p, "sport title 0")
         await drain(p)
         expect((await api(d).flags()).get(15)).toBe(true)
         // …and stepping on from it reaches the SECOND, not the third.
         await settled(p)
         await p.evaluate(() => (document.querySelector(".srr-next") as HTMLButtonElement).click())
         await p.waitForFunction(() => document.querySelector(".srr-title")?.textContent === "sport title 1", {
            timeout: 20_000,
         })
         await drain(p)
         f = await api(d).flags()
         expect([f.get(15), f.get(16), f.get(17)]).toEqual([true, true, false])
      })
   })

   // A row swipe's mark-read changes what the pane's next pill counts (the
   // unread above the cursor, design §6.5), but list.refresh() re-derives only
   // the ROWS. Under split there is no arrival to fix the pill, so it must
   // follow the mark itself.
   it("re-derives the reader's pending pill when a row swipe marks one read", async () => {
      await withPage(browser, async (p) => {
         await p.setViewport({ width: 1280, height: 900, hasTouch: true })
         await p.goto(`${baseUrl}#!`, { waitUntil: "load" })
         await waitList(p)
         await clickRow(p, "news title 5")
         await waitReader(p)
         const pill = () => p.evaluate(() => document.querySelector(".srr-next-count")?.textContent ?? "")
         const before = Number(await pill())
         expect(before).toBeGreaterThan(0)

         // An unread article after the cursor, so the pill counts it; the swipe
         // marks that one article (spec §5.2). Centre it first: a swipe needs
         // the row under the finger.
         const at = await p.evaluate(() => {
            const row = [...document.querySelectorAll<HTMLElement>(".srr-list a.srr-row")].find(
               (e) => e.querySelector(".srr-row-title")?.textContent === "news title 6",
            )!
            row.scrollIntoView({ block: "center" })
            const r = row.getBoundingClientRect()
            return { x: r.x + r.width / 2, y: r.y + r.height / 2, dx: r.width / 2 - 8 }
         })
         // Stepped, because Chrome coalesces touchmove — the same drag the row
         // swipe suite uses — from the row's centre to 8px inside its left edge.
         // The row arms past 35% of the pane's width (gestures.ts
         // ROW_SWIPE_FRACTION), ~133px in the 380px pane, so the release must
         // commit on DISTANCE: a shorter drag commits only as a flick, whose
         // last-segment speed is Puppeteer's round trip per move, not the test's,
         // and under load it fell below the flick threshold and the swipe
         // retracted (a 110px drag here failed 4 runs in 12 that way).
         const touch = await p.touchscreen.touchStart(at.x, at.y)
         for (const step of [0.2, 0.5, 0.8, 1]) await touch.move(at.x - at.dx * step, at.y)
         // Armed before the lift: the commit is the distance's, never a flick's.
         await p.waitForFunction(
            () =>
               [...document.querySelectorAll(".srr-list a.srr-row.srr-row-armed")].some(
                  (e) => e.querySelector(".srr-row-title")?.textContent === "news title 6",
               ),
            { timeout: 5_000 },
         )
         await touch.end()

         await p.waitForFunction(
            (b) => (document.querySelector(".srr-next-count")?.textContent ?? "") !== b,
            {
               timeout: 20_000,
            },
            String(before),
         )
         expect(Number(await pill())).toBe(before - 1)
      })
   })
})

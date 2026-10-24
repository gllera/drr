// The lane capsule (D97, spec §3.3) driven with REAL Chrome touch input: a
// swipe across the capsule steps the lane — left to the next lane of the
// rotation, right to the previous — through app.ts's onCycle, exactly as W/S
// do. lane-swipe.ts reads the capsule's own touches outside the document
// gesture machine, which a mocked module graph cannot vouch for, so every case
// asserts the OUTCOME of a real drag: the capsule's label, the list's rows,
// the reader's placeholder, and the read flags ON THE SERVER.
//
//   - on the list, the swipe re-filters the list (W/S on the list);
//   - in the reader, it lands on the new lane's not-started placeholder and
//     marks nothing (D79, W/S in the reader), and it never pages the article;
//   - a short wiggle that does not pass the commit threshold springs back: no
//     lane change, and the finger-lift does not open the sheet (review
//     focus 1); a clean tap still opens it;
//   - a drag cancels its own lift, so no click comes of it and no guard is
//     left waiting for one; a tap's lift clicks (D149);
//   - without touch, the capsule's ‹ › edges are buttons, and a horizontal
//     wheel over it steps once per gesture.
//
// The commit is 30% of the capsule's width or a flick over 0.5 px/ms
// (lane-swipe.ts). Puppeteer's touch moves land a few ms apart, so ANY drag
// here reads as fast: a drag meant to commit goes past 30% anyway, and one
// meant to spring back pauses before the lift so its velocity is stale.
import type { Browser, Page } from "puppeteer"
import { afterAll, beforeAll, beforeEach, describe, expect, it } from "vitest"

import { startDrr, type DrrServe } from "../drr-serve"
import { nItems, rssFeed } from "../fixtures"
import { feedServer, type FeedServer } from "../harness"
import { $rowTitles, launchBrowser, waitList, waitReader, waitTitle } from "./helpers"
import { api, drain, fetchInTurn, frames, openPage, settled, sleep, waitPill, waitSheet, waitSheetClosed } from "./kit"

// Feeds seeded in turn (fetchInTurn, D75) → ids 0,1 = alpha (feed 0, tag "alpha")
// · 2,3 = beta (feed 1, tag "beta", newest). The rotation is All · alpha · beta.
const alpha = nItems(2, "alpha", 0)
const beta = nItems(2, "beta", 10)
const ALL = ["beta title 1", "beta title 0", "alpha title 1", "alpha title 0"]

const $label = (p: Page) => p.$eval(".srr-lane-label", (e) => e.textContent)
const waitLabel = (p: Page, want: string) =>
   p.waitForFunction((w) => document.querySelector(".srr-lane-label")?.textContent === w, { timeout: 20_000 }, want)
const waitRows = (p: Page, want: string[]) =>
   p.waitForFunction(
      (w) =>
         JSON.stringify(
            [...document.querySelectorAll(".srr-list a.srr-row .srr-row-title")].map((e) => e.textContent),
         ) === JSON.stringify(w),
      { timeout: 20_000 },
      want,
   )
const sheetUp = (p: Page) => p.evaluate(() => !document.querySelector<HTMLElement>(".srr-picker")!.hidden)

// The lane capsule's centre and width, in viewport px.
const laneBox = (p: Page) =>
   p.$eval(".srr-lane", (e) => {
      const r = e.getBoundingClientRect()
      return { x: r.x + r.width / 2, y: r.y + r.height / 2, w: r.width }
   })

// A horizontal touch drag across the capsule, from its centre by `dx`, in
// steps (Chrome coalesces touchmove). `pauseMs` holds the finger still before
// the lift, so the release carries no flick.
async function swipeLane(p: Page, dx: number, pauseMs = 0): Promise<void> {
   const at = await laneBox(p)
   const touch = await p.touchscreen.touchStart(at.x, at.y)
   for (const f of [0.1, 0.25, 0.4, 0.55, 0.7, 0.85, 1]) await touch.move(at.x + dx * f, at.y)
   if (pauseMs > 0) await sleep(pauseMs)
   await touch.end()
}

describe("browser: the lane capsule swipe", () => {
   let d: DrrServe
   let feeds: FeedServer
   let browser: Browser

   beforeAll(async () => {
      d = await startDrr()
      feeds = await feedServer({
         "/alpha.xml": rssFeed("Alpha", alpha),
         "/beta.xml": rssFeed("Beta", beta),
      })
      await d.drr("feed", "add", "-t", "Alpha", "-g", "alpha", "-u", `${feeds.url}/alpha.xml`)
      await d.drr("feed", "add", "-t", "Beta", "-g", "beta", "-u", `${feeds.url}/beta.xml`)
      await fetchInTurn(d, 2)
      browser = await launchBrowser()
   })

   beforeEach(() => api(d).reset())

   afterAll(async () => {
      await browser?.close()
      await d?.stop()
      await feeds?.close()
   })

   // A phone (spec §3): the capsule swipes under a touch, so the viewport
   // carries hasTouch from the load (a coarse primary pointer).
   const openTouch = (hash: string, wait: (p: Page) => Promise<unknown>) =>
      openPage(browser, `${d.baseUrl}${hash}`, { viewport: { width: 500, height: 900, hasTouch: true }, wait })

   it("on the list, a swipe left steps to the next lane and re-filters; a swipe right steps back", async () => {
      const [p, close] = await openTouch("#!", waitList)
      try {
         expect(await $label(p)).toBe("All")
         expect(await $rowTitles(p)).toEqual(ALL)
         const { w } = await laneBox(p)

         // Left, past 30% of the capsule: the next lane of the rotation.
         await swipeLane(p, -0.5 * w)
         await waitLabel(p, "alpha")
         await waitRows(p, ["alpha title 1", "alpha title 0"])
         expect(await p.evaluate(() => location.hash)).toBe("#!alpha")
         expect(await sheetUp(p), "a swipe is not a tap").toBe(false)
         // Only the capsule's inside moved, and it is home again.
         expect(await p.$eval(".srr-lane-track", (e) => (e as HTMLElement).style.transform)).toBe("")
         expect(await p.$eval(".srr-lane", (e) => (e as HTMLElement).dataset.swipe ?? null)).toBe(null)

         // Right: the previous lane, All again.
         await settled(p)
         await swipeLane(p, 0.5 * w)
         await waitLabel(p, "All")
         await waitRows(p, ALL)
         // A lane change on the list marks nothing.
         await drain(p)
         expect([...(await api(d).flags()).values()].every((r) => !r)).toBe(true)
      } finally {
         await close()
      }
   })

   it("in the reader, a swipe lands on the new lane's placeholder and marks nothing", async () => {
      // beta title 0 (id 2), lane All: shown, and so marked.
      const [p, close] = await openTouch("#2", waitReader)
      try {
         await waitTitle(p, "beta title 0")
         await drain(p)
         expect([...(await api(d).flags())].filter(([, r]) => r).map(([id]) => id)).toEqual([2])
         await settled(p)

         const { w } = await laneBox(p)
         await swipeLane(p, -0.5 * w)
         await waitLabel(p, "alpha")
         // The not-started placeholder, armed with alpha's whole backlog: no
         // article shown, so none of alpha's marked — and no page turn either
         // (the pager never saw the capsule's drag).
         await p.waitForFunction(() => !!document.querySelector(".srr-reader.srr-reader-empty"), { timeout: 20_000 })
         expect(await p.$eval(".srr-reader .srr-empty-eyebrow", (e) => e.textContent)).toBe("alpha")
         expect(await p.$eval(".srr-reader .srr-empty-msg", (e) => e.textContent)).toBe(
            "2 unread. Tap Next to start reading.",
         )
         await waitPill(p, "2")
         expect(await sheetUp(p)).toBe(false)
         // …and it stays that way: nothing is marked behind the placeholder.
         await sleep(1500) // past the outbox's idle flush
         await drain(p)
         expect(await p.$eval(".srr-next-count", (e) => e.textContent)).toBe("2")
         expect([...(await api(d).flags())].filter(([, r]) => r).map(([id]) => id)).toEqual([2])
      } finally {
         await close()
      }
   })

   it("a short wiggle springs back: no lane change, and the lift does not open the sheet; a tap opens it", async () => {
      const [p, close] = await openTouch("#!", waitList)
      try {
         const at = await laneBox(p)
         const hash = await p.evaluate(() => location.hash)
         // This checks the OUTCOME (no lane change, no sheet). A ±24px move is past
         // Chrome's touch slop, so Chrome generates no click here at all; that the
         // drag cancels its lift, which stops any browser making one, is the next
         // case's (D149).
         // Past the axis slop (8px) both ways, so the capsule engages and its
         // label follows the finger, but far short of 30% — then still for
         // 200ms, so the lift is no flick.
         const touch = await p.touchscreen.touchStart(at.x, at.y)
         for (const dx of [6, 14, 24, 14, 0, -14, -24, -16]) await touch.move(at.x + dx, at.y)
         expect(await p.$eval(".srr-lane-track", (e) => (e as HTMLElement).style.transform)).not.toBe("")
         await sleep(200)
         await touch.end()
         // The name springs home (200ms), and nothing else happened.
         await p.waitForFunction(
            () => (document.querySelector(".srr-lane-track") as HTMLElement).style.transform === "",
            { timeout: 5_000 },
         )
         await sleep(300) // a leaked click would have raised the sheet by now
         expect(await sheetUp(p), "the drag's lift is not a tap").toBe(false)
         expect(await $label(p)).toBe("All")
         expect(await $rowTitles(p)).toEqual(ALL)
         expect(await p.evaluate(() => location.hash)).toBe(hash)

         // A clean tap on the name opens the sheet, at half height.
         await p.touchscreen.tap(at.x, at.y)
         await waitSheet(p, "half")
         expect(await $label(p)).toBe("All")
         await p.keyboard.press("Escape")
         await waitSheetClosed(p)
      } finally {
         await close()
      }
   })

   // D149: an engaged drag cancels its own lift (touchend's
   // preventDefault), which stops any browser generating a click from it, so
   // the capsule keeps no click guard and nothing waits for a click Chrome never
   // sends: an activation right after a swipe (assistive tech's click, with no
   // press or key before it, well inside the 400ms the old guard waited) reaches
   // the name. A tap's lift is left alone, and its click opens the sheet.
   it("a swipe's lift is cancelled and leaves no click guard behind; a tap's lift clicks (D149)", async () => {
      const [p, close] = await openTouch("#!", waitList)
      try {
         const at = await laneBox(p)
         // The browser's own clicks on the capsule (trusted, so never the
         // assistive-tech stand-in below), counted at the window in the capture
         // phase, before any listener of the lane's could stop one; and each
         // lift's fate, read at the window once the lane's listeners have run.
         await p.evaluate(() => {
            const rec = { clicks: 0, lifts: [] as boolean[] }
            Object.assign(window, { __rec: rec })
            window.addEventListener(
               "click",
               (e) => {
                  if (e.isTrusted && (e.target as Element).closest(".srr-lane")) rec.clicks++
               },
               true,
            )
            window.addEventListener("touchend", (e) => rec.lifts.push(e.defaultPrevented))
         })
         const $rec = () =>
            p.evaluate(() => (window as unknown as { __rec: { clicks: number; lifts: boolean[] } }).__rec)

         // Engaged both ways, short of 30%, then still: it springs back.
         const touch = await p.touchscreen.touchStart(at.x, at.y)
         for (const dx of [6, 14, 24, 14, 0, -14, -24, -16]) await touch.move(at.x + dx, at.y)
         await sleep(200)
         await touch.end()
         // At once, with no pointerdown or keydown first: it reaches the name.
         await p.$eval(".srr-lane-name", (e) => (e as HTMLElement).click())
         await waitSheet(p, "half")
         expect(await $label(p)).toBe("All")
         expect(await $rec(), "the drag's lift is cancelled, and makes no click").toEqual({
            clicks: 0,
            lifts: [true],
         })
         await p.keyboard.press("Escape")
         await waitSheetClosed(p)

         // A tap: its lift is the browser's to turn into the click that opens
         // the sheet.
         await p.touchscreen.tap(at.x, at.y)
         await waitSheet(p, "half")
         expect(await $rec()).toEqual({ clicks: 1, lifts: [true, false] })
         await p.keyboard.press("Escape")
         await waitSheetClosed(p)
      } finally {
         await close()
      }
   })

   // A mouse cannot swipe (spec §4): where the pointer is not coarse the
   // capsule's ‹ › edges are buttons — W and S under the mouse, through the
   // same onCycle — and a horizontal wheel (a trackpad swipe) over the capsule
   // steps one lane per gesture.
   it("without touch, the ‹ › edges and a horizontal wheel step the lane", async () => {
      const [p, close] = await openPage(browser, `${d.baseUrl}#!`, {
         viewport: { width: 500, height: 900 },
         wait: waitList,
      })
      try {
         await p.click(".srr-lane-next")
         await waitLabel(p, "alpha")
         await waitRows(p, ["alpha title 1", "alpha title 0"])
         await settled(p)
         await p.click(".srr-lane-prev")
         await waitLabel(p, "All")
         await waitRows(p, ALL)
         await settled(p)
         await p.click(".srr-lane-prev") // wraps: the rotation's last lane
         await waitLabel(p, "beta")
         await waitRows(p, ["beta title 1", "beta title 0"])
         await settled(p)

         // One wheel gesture — a burst of horizontal deltas — is one step.
         const at = await laneBox(p)
         await p.mouse.move(at.x, at.y)
         for (let i = 0; i < 4; i++) await p.mouse.wheel({ deltaX: 40 })
         await waitLabel(p, "All")
         await frames(p)
         await sleep(200)
         expect(await $label(p), "one step per gesture").toBe("All")
         await waitRows(p, ALL)
         expect(await sheetUp(p)).toBe(false)
      } finally {
         await close()
      }
   })
})

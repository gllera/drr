import { afterAll, beforeAll, describe, expect, it } from "vitest"
import type { Browser, Page } from "puppeteer"

import { startDrr, type DrrServe } from "../drr-serve"
import { feedServer, type FeedServer } from "../harness"
import { nItems, rssFeed } from "../fixtures"
import { clickRow, launchBrowser, waitList, waitTitle } from "./helpers"
import {
   $controlsTop,
   api,
   fetchInTurn,
   frames,
   openLaneSheet,
   openPage,
   sleep,
   waitControlsStill,
   waitSheetClosed,
} from "./kit"

// The desktop pane's width and visibility, driven through the real SPA in real
// Chrome. Two layers, in this order:
//   1. the CSS contract alone — every case up to the floating controls stamps the
//      class or writes the custom property BY HAND, so what is under test is
//      styles.css/tokens.css: the reserve derived on <body> from the open width
//      on <html>, and what body.srr-pane-hidden does to it. pane.ts is allowed
//      to be absent under all of it, which is why the first case removes what
//      pane.ts wrote at boot before asserting the token default.
//   2. the GRIP (the last four cases) — the real pointer/keyboard splitter,
//      dragged, double-clicked and Tab-walked with the real mouse and keyboard.
// 30 articles make the pane genuinely taller than the viewport, so the
// scroll-survival case measures a real (non-zero) scrollTop.
// The per-file proxy's origin (drr-serve.ts, D38), assigned in beforeAll.
let baseUrl = ""

const news = nItems(15, "news", 0)
const sport = nItems(15, "sport", 20)

// The px width the page actually reserves for the pane. NaN when the property
// resolves to nothing at all, which is a louder failure than a wrong number.
const reserved = (p: Page) =>
   p.evaluate(() => parseFloat(getComputedStyle(document.body).getPropertyValue("--split-pane-w")))

// Viewport-relative box of a selector — null when NOTHING MATCHES, which is not
// the same as generating no box: a display:none element matches and hands back
// an all-zero rect, so "is it laid out" is a getClientRects().length question.
// Both axes, because half a row of capsules' contract (which LINE an item
// lands on) is invisible to x alone.
const box = (p: Page, sel: string) =>
   p.evaluate((s) => {
      const n = document.querySelector(s)
      if (!n) return null
      const r = n.getBoundingClientRect()
      return { left: r.left, right: r.right, width: r.width, top: r.top, height: r.height }
   }, sel)

// Laid out at all: a display:none element generates no box.
const shown = (p: Page, sel: string) =>
   p.evaluate((s) => {
      const n = document.querySelector(s)
      return !!n && n.getClientRects().length > 0
   }, sel)

type Box = { left: number; right: number; width: number; top: number; height: number }

// The boxes of `sels`, which must be a ROW: each laid out, each starting at
// or after the previous one's right edge (left to right, no overlap), all on
// one vertical centre (±1px). A capsule wrapped onto a second line still
// orders left to right within its line, so the shared centre is what states
// "one row".
async function rowOf(p: Page, sels: string[]): Promise<Box[]> {
   const boxes: Box[] = []
   for (const s of sels) {
      expect(await shown(p, s), `${s} is laid out`).toBe(true)
      boxes.push((await box(p, s))!)
   }
   for (let i = 1; i < boxes.length; i++)
      expect(boxes[i].left, `${sels[i]} right of ${sels[i - 1]}`).toBeGreaterThanOrEqual(boxes[i - 1].right - 0.5)
   const mid = (b: Box) => b.top + b.height / 2
   for (let i = 1; i < boxes.length; i++)
      expect(Math.abs(mid(boxes[i]) - mid(boxes[0])), `${sels[i]} on ${sels[0]}'s row`).toBeLessThanOrEqual(1)
   return boxes
}

// The union of the capsules a segment shows (its buttons and the lane capsule
// with a real box — not display:none, not a compact collapse, not a 1px
// visually-hidden one): what the segment centres or places as ONE group, which
// the segment's own box (a strip, or display:contents) does not describe.
const group = (p: Page, scope: string) =>
   p.evaluate((s) => {
      const rs = [...document.querySelectorAll<HTMLElement>(`${s} > :is(button, .srr-lane)`)]
         .filter((e) => getComputedStyle(e).visibility !== "hidden")
         .map((e) => e.getBoundingClientRect())
         .filter((r) => r.width > 1 && r.height > 1)
      return {
         count: rs.length,
         left: Math.min(...rs.map((r) => r.left)),
         right: Math.max(...rs.map((r) => r.right)),
         bottom: Math.max(...rs.map((r) => r.bottom)),
      }
   }, scope)

// "ok" when a click at the selector's centre lands on it (or inside it), else
// what it lands on — the question a real coordinate click asks.
const hits = (p: Page, sel: string) =>
   p.evaluate((s) => {
      const n = document.querySelector(s)
      if (!n) return "no such element"
      const r = n.getBoundingClientRect()
      const hit = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2)
      if (!hit) return "nothing"
      return n.contains(hit) ? "ok" : `${hit.tagName.toLowerCase()}.${[...hit.classList].join(".")}`
   }, sel)

// Scroll the list to its very end — the split pane's own scroller, or the
// window on the phone — until it stops growing (a page arriving at the end
// lengthens it) and is filled, then wait for the controls to be full size (the
// last stretch restores them: no compact class) and still (their restore
// transition played out). Returns, in viewport px, the last row's bottom edge and the end of the
// list's content: the rows' container, which closes on the end-of-wire marker
// under the last row — the lowest thing the list draws, and so the edge with
// the least room to spare.
async function scrollToEnd(p: Page, scroller: "pane" | "window"): Promise<{ row: number; end: number }> {
   let still = 0
   let lastH = -1
   for (let i = 0; i < 100 && still < 3; i++) {
      const h = await p.evaluate((w) => {
         const el = w === "pane" ? document.querySelector(".srr-list")! : document.scrollingElement!
         el.scrollTop = el.scrollHeight
         return el.scrollHeight
      }, scroller)
      await frames(p, 4)
      still = h === lastH ? still + 1 : 0
      lastH = h
   }
   await waitList(p)
   // The phone's window scroller still compacts its controls; the split pane's
   // never does (its compaction scroller is gone), so only the window waits.
   if (scroller === "window") {
      await p.waitForFunction(() => !document.body.classList.contains("srr-list-compact"), { timeout: 20_000 })
   }
   await waitControlsStill(p)
   return p.evaluate(() => {
      const rows = document.querySelectorAll(".srr-list a.srr-row")
      return {
         row: rows[rows.length - 1].getBoundingClientRect().bottom,
         end: document.querySelector(".srr-list .srr-list-rows")!.getBoundingClientRect().bottom,
      }
   })
}

// The LAYOUT viewport width — the box every centred thing on the page is
// centred in — READ from the page rather than assumed to be the puppeteer
// viewport. The two are equal in this headless Chrome (overlay scrollbars),
// but html sets overflow-y: scroll, so an engine that reserves a classic
// scrollbar makes them differ and every predicted centre miss by half of it.
const clientW = (p: Page) => p.evaluate(() => document.documentElement.clientWidth)

// Walk the REAL tab order and report where it went. Focus cannot be moved by a
// synthetic KeyboardEvent, so this has to be the browser's own Tab — which is
// the whole point: `display: none` is what takes an element out of the
// sequential focus order, while every merely-invisible treatment (visibility
// aside, a zero box, opacity 0, a transform off screen) leaves the stop in
// place. A focusin listener collects the walk so the presses need no round trip
// each, and `stops` is what proves the walk happened at all — a broken harness
// would otherwise report "never focused the grip" and pass.
async function tabWalk(p: Page, sel: string, presses = 200) {
   await p.evaluate((s) => {
      type Probe = { hits: number; stops: number; off?: () => void }
      const w = window as unknown as { __tab?: Probe }
      // These suites share one document across cases, so a previous walk's
      // listener would still be live and count every stop twice.
      w.__tab?.off?.()
      const probe: Probe = { hits: 0, stops: 0 }
      const on = (e: Event) => {
         const t = e.target as Element
         probe.stops++
         if (t.matches?.(s)) probe.hits++
      }
      document.addEventListener("focusin", on, true)
      probe.off = () => document.removeEventListener("focusin", on, true)
      w.__tab = probe
      ;(document.activeElement as HTMLElement | null)?.blur()
   }, sel)
   for (let i = 0; i < presses; i++) await p.keyboard.press("Tab")
   return p.evaluate(() => (window as unknown as { __tab: { hits: number; stops: number } }).__tab)
}

const setOpen = (p: Page, v: string | null) =>
   p.evaluate((w) => {
      if (w === null) document.documentElement.style.removeProperty("--split-pane-open-w")
      else document.documentElement.style.setProperty("--split-pane-open-w", w)
   }, v)

describe("browser: split pane width + visibility", () => {
   let d: DrrServe
   let feeds: FeedServer
   let browser: Browser
   let page: Page

   beforeAll(async () => {
      feeds = await feedServer({
         "/news.xml": rssFeed("News", news),
         "/sport.xml": rssFeed("Sport", sport),
      })
      d = await startDrr()
      baseUrl = d.baseUrl
      await d.drr("feed", "add", "-t", "News", "-u", `${feeds.url}/news.xml`)
      await d.drr("feed", "add", "-t", "Sport", "-u", `${feeds.url}/sport.xml`)
      await fetchInTurn(d, 2)
      browser = await launchBrowser()
      page = await browser.newPage()
      await page.setViewport({ width: 1600, height: 900 })
   })

   afterAll(async () => {
      await browser?.close()
      await d?.stop()
      await feeds?.close()
   })

   it("reserves the default width with no JavaScript writing it", async () => {
      await page.goto(`${baseUrl}#!`, { waitUntil: "load" })
      await waitList(page)
      // With --split-pane-open-w unwritten, the tokens.css default alone must
      // carry the whole layout — the contract pane.ts is allowed to be absent
      // under (an older shell, a boot that threw before initPane). Removing the
      // property is what makes that state reachable now: initPane restores the
      // stored width at boot and so writes this same 380 inline, which would
      // otherwise leave the token default asserted by nothing.
      await setOpen(page, null)
      expect(await reserved(page)).toBe(380)
      const pane = await box(page, ".srr-list")
      expect(pane!.left).toBe(0)
      expect(pane!.width).toBe(380)
   })

   it("follows --split-pane-open-w, and the reader column recentres in the remainder", async () => {
      await setOpen(page, "500px")
      expect(await reserved(page)).toBe(500)
      expect((await box(page, ".srr-list"))!.width).toBe(500)
      // The column centres in body's content box, which body's padding-left has
      // pushed clear of the pane — so its midpoint is halfway between the pane's
      // inner edge and the window's right edge. (html's own symmetric side
      // padding cancels out of that midpoint.)
      const col = await box(page, ".srr-container")
      expect((col!.left + col!.right) / 2).toBeCloseTo((500 + (await clientW(page))) / 2, 0)
   })

   it("hidden zeroes the reserve, recentres the column in the FULL window, and takes the pane off screen", async () => {
      await page.evaluate(() => document.body.classList.add("srr-pane-hidden"))
      expect(await reserved(page)).toBe(0)
      const col = await box(page, ".srr-container")
      expect((col!.left + col!.right) / 2).toBeCloseTo((await clientW(page)) / 2, 0)
      // Moved out, not display:none'd — it still has a box, at its REAL width.
      // The width is the load-bearing half here: right <= 0 holds for a
      // display:none pane too (every rect reads zero), while only a pane still
      // LAID OUT at its true width keeps its row wrapping and the row heights
      // list.ts pinned by measuring them, so showing it again re-measures
      // nothing.
      const pane = await box(page, ".srr-list")
      expect(pane!.width).toBe(500)
      expect(pane!.left).toBe(-500)
      expect(pane!.right).toBeLessThanOrEqual(0)
      // …and out of the a11y/hit-test tree.
      expect(await page.evaluate(() => getComputedStyle(document.querySelector(".srr-list")!).visibility)).toBe(
         "hidden",
      )
   })

   it("keeps the pane's scroll position across a hide/show round trip", async () => {
      await page.evaluate(() => document.body.classList.remove("srr-pane-hidden"))
      // The list's deferred "land once" scroll commits a centred position well
      // after boot (fonts.ready plus a bounded settle loop), and it flaked this
      // case by landing between the park and the read — the round trip got
      // blamed for a scroll the app itself made. Wait past the settle window
      // (split.e2e.test.ts's own idiom) and then for the pane to have actually
      // stopped moving, so the only thing that can touch scrollTop afterwards
      // is the class toggle under test.
      await sleep(1300)
      await page.waitForFunction(
         () => {
            const w = window as unknown as { __paneY?: number; __paneStill?: number }
            const y = document.querySelector(".srr-list")!.scrollTop
            w.__paneStill = y === w.__paneY ? (w.__paneStill ?? 0) + 1 : 0
            w.__paneY = y
            return (w.__paneStill ?? 0) >= 6
         },
         { polling: 100, timeout: 20_000 },
      )

      // The promise the hidden state makes to a reader: glance away, come back,
      // and the list is where you left it. What ENFORCES it is the case above —
      // the pane stays laid out at its real width — and that is also where a
      // display:none regression is caught, because Chrome hands scrollTop back
      // even from display:none and this case would not notice. So this one pins
      // the promise, not the mechanism: a future hide that tears the pane down
      // or reflows it has something to fail.
      // Park and hide in one task (nothing can interleave between them), then
      // cross a real rendering update before measuring, so what is read is a
      // pane the engine actually laid out hidden rather than a coalesced pair
      // of class writes.
      const hidden = await page.evaluate(async () => {
         const l = document.querySelector(".srr-list")!
         l.scrollTop = Math.min(400, l.scrollHeight - l.clientHeight)
         const before = l.scrollTop
         document.body.classList.add("srr-pane-hidden")
         await new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)))
         return { before, right: l.getBoundingClientRect().right }
      })
      expect(hidden.before, "the pane must be scrollable for this to assert anything").toBeGreaterThan(0)
      expect(hidden.right, "the hidden layout must actually have happened").toBeLessThanOrEqual(0)

      const after = await page.evaluate(async () => {
         document.body.classList.remove("srr-pane-hidden")
         await new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)))
         return document.querySelector(".srr-list")!.scrollTop
      })
      expect(after).toBe(hidden.before)
   })

   it("hides the list's arrivals pill with the pane", async () => {
      await page.evaluate(() => {
         document.body.classList.add("srr-pane-hidden")
         // The pill is a .srr-list child created by list.ts on arrival; assert
         // what the RULES do to it rather than waiting for a real fetch cycle.
         const pill = document.createElement("div")
         pill.className = "srr-new-pill"
         pill.textContent = "3 new"
         document.querySelector(".srr-list")!.appendChild(pill)
      })
      // It is the LIST's affordance and its one action scrolls the pane, so it
      // goes where the pane goes: inherited visibility takes it out of the a11y
      // tree, and the pane's transform — which makes the pane the containing
      // block for its position:fixed descendants — carries its box off screen.
      const pill = await page.evaluate(() => {
         const n = document.querySelector(".srr-new-pill")!
         const r = n.getBoundingClientRect()
         return { visibility: getComputedStyle(n).visibility, right: r.right }
      })
      expect(pill.visibility).toBe("hidden")
      expect(pill.right).toBeLessThanOrEqual(0)
      await page.evaluate(() => {
         document.querySelector(".srr-new-pill")?.remove()
         document.body.classList.remove("srr-pane-hidden")
      })
   })

   it("hides the pinned search bar with the pane", async () => {
      // The bar is pane chrome (fixed over the pane's top, at the pane's width)
      // but a .srr-container child, so the pane's own offset does NOT carry it.
      // Left to the zero reserve alone it stays on screen at width 0.
      await page.evaluate(() => document.body.classList.add("srr-searching"))
      const shown = await box(page, ".srr-searchbar")
      expect(shown!.width, "the bar must be up before hiding proves anything").toBeGreaterThan(0)
      await page.evaluate(() => document.body.classList.add("srr-pane-hidden"))
      expect(await page.evaluate(() => document.querySelector(".srr-searchbar")!.getClientRects().length)).toBe(0)
      await page.evaluate(() => document.body.classList.remove("srr-searching", "srr-pane-hidden"))
   })

   it("keeps a gutter between the pane and the reading measure, and holds the fixed lanes to it", async () => {
      // A NARROW window is where this bites, not a wide one: at 1024px the
      // default 380px pane already leaves less than the 680px measure, so the
      // column takes whatever is left — flush against the pane's border on one
      // side and the page's edge on the other, with only html's own 1.5rem page
      // padding between the text and the pane. The reload below drops the
      // earlier cases' inline override, so this runs on the shipped 380px.
      await page.setViewport({ width: 1024, height: 900 })
      await page.goto(`${baseUrl}#!`, { waitUntil: "load" })
      await waitList(page)
      // Raise the snackbar: [hidden] is the only thing keeping it off screen, and
      // what is under test is where the box lands once it exists (the same move
      // split.e2e.test.ts makes for the left-edge rules). The snackbar, not the
      // player: the player is a whole view over the window now, not a lane.
      await page.evaluate(() => document.querySelector(".srr-snackbar")!.removeAttribute("hidden"))

      const m = await page.evaluate(() => {
         const b = (sel: string) => {
            const n = document.querySelector(sel)!
            const r = n.getBoundingClientRect()
            return { left: r.left, right: r.right, width: r.width }
         }
         return { pane: b(".srr-list"), col: b(".srr-container"), lane: b(".srr-snackbar") }
      })
      // The measure must not be pinned against the pane: the page padding alone
      // gives 24px, and this asserts the column clamp adds a real gutter on top.
      expect(m.col.left - m.pane.right, `column gutter (${JSON.stringify(m)})`).toBeGreaterThanOrEqual(40)
      // …and the fixed lanes ride the SAME measure. A fixed box resolves its
      // percentages against the viewport, so without a rule of its own the bar
      // spans pane→edge: wider than the column it controls and touching the
      // pane's border.
      // The snackbar is sized to its text, so it holds the measure by being
      // CENTRED on the column and inside it, never spanning pane→edge.
      expect((m.lane.left + m.lane.right) / 2, "snackbar centre vs column").toBeCloseTo(
         (m.col.left + m.col.right) / 2,
         0,
      )
      expect(m.lane.left, "snackbar inside the column (left)").toBeGreaterThanOrEqual(m.col.left - 1)
      expect(m.lane.right, "snackbar inside the column (right)").toBeLessThanOrEqual(m.col.right + 1)
   })

   // The floating controls under split (D97, spec §4, and its addendum): no
   // bar, each segment a row of capsules over the pane it acts on. The layer
   // itself spans the window bottom and takes no pointer; the pane's row is
   // the toggle · ··· alone, 12px in and 10px off the bottom of the pane; the
   // reading group (lane · ‹ · Next; ★ is on the article's kicker line, D97
   // addendum 2) sits at the window's bottom-right, 12px in and 10px off the
   // bottom, the pane's row mirrored (D134), the lane capsule at its own
   // 12–20rem width (20rem = 320px at 1600) with its ‹ › edges inside it (a
   // fine pointer: headless Chrome's is not coarse). No
   // Read pill and no back: the article is already open beside the list.
   it("floats each segment's capsules over its own pane", async () => {
      await page.setViewport({ width: 1600, height: 900 })
      await page.goto(`${baseUrl}#!`, { waitUntil: "load" })
      await waitList(page)
      // The app rewrites the hash on boot, so a goto back to `#!` is a
      // same-document navigation, NOT a reload — an earlier case's inline
      // --split-pane-open-w is still on <html>. Every number below is stated
      // against the shipped 380, so say so rather than assume a fresh document.
      await setOpen(page, null)
      await frames(page)
      await waitControlsStill(page)
      expect(await page.$eval(".srr-toolbar", (e) => getComputedStyle(e).pointerEvents)).toBe("none")
      const seg = await box(page, ".srr-tb-pane")
      expect(seg!.left, "the pane row's left inset").toBeCloseTo(12, 0)
      expect(seg!.top + seg!.height, "the pane row's bottom").toBeCloseTo(900 - 10, 0)
      const row = await rowOf(page, [".srr-pane-toggle", ".srr-settings"])
      expect(row[0].left, "the toggle at the row's left").toBeCloseTo(12, 0)
      expect(row[1].left + row[1].width, "the row ends at ···").toBeCloseTo(seg!.left + seg!.width, 0)
      expect(row[1].left + row[1].width, "the pane row inside the pane").toBeLessThanOrEqual(380 - 12 + 0.5)
      expect(
         await page.evaluate(() => !!document.querySelector(".srr-lane")!.closest(".srr-tb-reader")),
         "the lane capsule rides the reading group",
      ).toBe(true)
      expect(await shown(page, ".srr-open-reader"), "no Read pill under split").toBe(false)
      expect(await shown(page, ".srr-back"), "no back under split").toBe(false)
      const grp = await group(page, ".srr-tb-reader")
      expect(grp.count, "lane · ‹ · Next").toBe(3)
      const reading = await rowOf(page, [".srr-lane", ".srr-prev", ".srr-next"])
      expect(
         await page.evaluate(() => !document.querySelector(".srr-toolbar .srr-save")),
         "no ★ in the floating controls",
      ).toBe(true)
      expect(grp.right, "the reading group's right inset").toBeCloseTo((await clientW(page)) - 12, 0)
      expect(grp.bottom, "the reading group's bottom").toBeCloseTo(900 - 10, 0)
      expect(grp.left, "the reading group clear of the pane").toBeGreaterThanOrEqual(380)
      const lane = reading[0]
      expect(lane.width, "the lane capsule at its 20rem ceiling").toBeCloseTo(320, 0)
      for (const edge of [".srr-lane-prev", ".srr-lane-next"]) {
         expect(await shown(page, edge), `${edge} shown on a fine pointer`).toBe(true)
         const b = (await box(page, edge))!
         expect(b.left, `${edge} inside the capsule`).toBeGreaterThanOrEqual(lane.left - 0.5)
         expect(b.left + b.width, `${edge} inside the capsule`).toBeLessThanOrEqual(lane.left + lane.width + 0.5)
      }
      expect(await hits(page, ".srr-lane-name"), "the lane's name takes a click").toBe("ok")
   })

   // The narrowest column split allows: a 1000px window (the breakpoint) with
   // a 500px pane, the widest pane.ts allows there (clampPaneW: half the
   // window). The reading group is at its widest relative to its column here
   // (the lane at 24vw = 240px, over its 12rem floor, plus ‹ · Next), and it
   // must still fit in the 500px the pane leaves: at the window's right edge
   // and clear of the pane, not overflowing into it.
   it("fits the reading group in the narrowest split column, clear of the pane", async () => {
      await page.setViewport({ width: 1000, height: 900 })
      await page.waitForFunction(() => document.body.classList.contains("srr-split"), { timeout: 10_000 })
      await setOpen(page, "500px")
      await frames(page)
      await waitControlsStill(page) // the lane's width eases to the new window's
      const vw = await clientW(page)
      const grp = await group(page, ".srr-tb-reader")
      expect(grp.count, "lane · ‹ · Next").toBe(3)
      expect((await box(page, ".srr-lane"))!.width, "the lane at 24vw").toBeCloseTo(0.24 * 1000, 0)
      expect(grp.left, "the reading group clear of the pane").toBeGreaterThanOrEqual(500)
      expect(grp.right, "the reading group inside the window").toBeLessThanOrEqual(vw)
      expect(grp.right, "the reading group's right inset").toBeCloseTo(vw - 12, 0)
      await setOpen(page, null)
      await page.setViewport({ width: 1600, height: 900 })
      await frames(page)
   })

   // Hidden pane (button or L): the reading group stays at the window's
   // bottom-right, and the list's row STAYS at the bottom-left — its toggle is
   // how the list comes back. Since the lane capsule moved to the reading group
   // (D97 addendum) the row is just toggle · ···, sized to those two buttons:
   // there is no width to restate and no 40%-of-the-window cap to bind, so its
   // clearance of the reading group is a matter of its size, measured at both
   // widths with a 500px open width (the widest pane.ts allows at 1000px) —
   // at 1000px, the narrowest split window, the two come nearest each other.
   // The row's controls must be what a click at their centre lands on, and so
   // must the lane's name in the reading group.
   it("keeps the pane's capsules at the bottom-left while the pane is hidden, clear of the reading group", async () => {
      for (const width of [1600, 1000]) {
         await page.setViewport({ width, height: 900 })
         await page.waitForFunction(() => document.body.classList.contains("srr-split"), { timeout: 10_000 })
         // Let the resize re-clamp (D148) land before the injected width.
         await frames(page, 4)
         await setOpen(page, "500px")
         await page.evaluate(() => document.body.classList.add("srr-pane-hidden"))
         await frames(page)
         await waitControlsStill(page) // the lane's width eases to the new window's
         const open = await page.evaluate(() =>
            parseFloat(getComputedStyle(document.documentElement).getPropertyValue("--split-pane-open-w")),
         )
         expect(open, "the open width under test").toBe(500)
         const grp = await group(page, ".srr-tb-reader")
         expect(grp.count, `lane · ‹ · Next at ${width}px`).toBe(3)
         expect(grp.right, `reading group at the window's right at ${width}px`).toBeCloseTo(
            (await clientW(page)) - 12,
            0,
         )
         const seg = await box(page, ".srr-tb-pane")
         expect(seg!.left, `pane row at the left edge at ${width}px`).toBeCloseTo(12, 0)
         expect(seg!.top + seg!.height, `pane row at the bottom at ${width}px`).toBeCloseTo(900 - 10, 0)
         const row = await rowOf(page, [".srr-pane-toggle", ".srr-settings"])
         expect(row[1].left + row[1].width, `the row ends at ··· at ${width}px`).toBeCloseTo(seg!.left + seg!.width, 0)
         expect(seg!.left + seg!.width, `pane row vs reading group at ${width}px`).toBeLessThanOrEqual(grp.left)
         expect(await hits(page, ".srr-pane-toggle"), `the toggle is clickable at ${width}px`).toBe("ok")
         expect(await hits(page, ".srr-settings"), `··· is clickable at ${width}px`).toBe("ok")
         expect(await hits(page, ".srr-lane-name"), `the lane is clickable at ${width}px`).toBe("ok")
         await page.evaluate(() => document.body.classList.remove("srr-pane-hidden"))
      }
      await setOpen(page, null)
      await page.setViewport({ width: 1600, height: 900 })
      await frames(page)
   })

   // Compaction under split (D97 addendum): srr-reader-compact shrinks the
   // reading group to the compact lane capsule and Next, still ONE group with
   // Next on the window's right edge (each collapsed button's gap taken back,
   // D134), while srr-list-compact changes nothing in the pane's row. The classes are
   // stamped by hand: what is under test is the stylesheet, not the scroll.
   // Twice, with a mouse and on a touch screen (an iPad on its side crosses
   // the breakpoint): either way ‹ leaves the row as a 1px sliver no pointer
   // reaches, and stays in the accessibility tree.
   it("compacts the reading group to lane · Next under split, and never the pane's row", async () => {
      const [tp, close] = await openPage(browser, `${baseUrl}#!`, {
         viewport: { width: 1280, height: 900, hasTouch: true },
         wait: waitList,
      })
      try {
         await page.setViewport({ width: 1280, height: 900 })
         for (const p of [page, tp]) {
            const touch = p === tp
            await p.waitForFunction(() => document.body.classList.contains("srr-split"), { timeout: 10_000 })
            await setOpen(p, null)
            await p.evaluate(() => document.body.classList.add("srr-list-compact", "srr-reader-compact"))
            await waitControlsStill(p)
            const pane = await rowOf(p, [".srr-pane-toggle", ".srr-settings"])
            for (const b of pane) expect(b.width, `the pane's row keeps its shape (touch: ${touch})`).toBe(44)
            const grp = await group(p, ".srr-tb-reader")
            expect(grp.count, `compact: lane · Next (touch: ${touch})`).toBe(2)
            const [lane, next] = await rowOf(p, [".srr-lane", ".srr-next"])
            expect(lane.width, `the compact lane (touch: ${touch})`).toBeLessThanOrEqual(160)
            expect(lane.height, `the compact lane (touch: ${touch})`).toBe(38)
            expect(next.left - (lane.left + lane.width), `lane and Next 8px apart (touch: ${touch})`).toBeCloseTo(8, 0)
            const vw = await clientW(p)
            expect(grp.right, `the compact group's right inset (touch: ${touch})`).toBeCloseTo(vw - 12, 0)
            for (const sel of [".srr-prev"]) {
               const st = await p.$eval(sel, (e) => {
                  const cs = getComputedStyle(e)
                  return {
                     visibility: cs.visibility,
                     opacity: cs.opacity,
                     w: e.getBoundingClientRect().width,
                  }
               })
               expect(st, `${sel} collapsed (touch: ${touch})`).toEqual({ visibility: "visible", opacity: "0", w: 1 })
               expect(await hits(p, sel), `nothing lands on ${sel} (touch: ${touch})`).not.toBe("ok")
               const node = await p.accessibility.snapshot({ root: (await p.$(sel))! })
               expect(node?.role, `${sel} in the accessibility tree (touch: ${touch})`).toBe("button")
            }
            await p.evaluate(() => document.body.classList.remove("srr-list-compact", "srr-reader-compact"))
            await waitControlsStill(p)
         }
      } finally {
         await close()
         await page.setViewport({ width: 1600, height: 900 })
         await frames(page)
      }
   })

   // The compact collapse with a mouse, reached by a real scroll: in split, an
   // article scrolled down compacts the reading group, and its collapsed ‹ (a
   // 1px sliver, faded, out of the pointer's reach) is still a button in the
   // accessibility tree and still a stop in the tab order, between the lane
   // and Next as on screen; a keyboard focus brings it back into the row, full
   // size. A `visibility: hidden` collapse took it away from a desktop
   // screen-reader user. The article
   // is stretched so the window can scroll past compaction's first 50px and
   // stop short of its last 80px (gestures.ts), and a middle one is opened so
   // ‹ is not disabled at a lane's end. Its read flag is put back after.
   it("with a mouse the compact collapse keeps ‹ in the accessibility tree and the tab order", async () => {
      const title = "sport title 7"
      const [mp, close] = await openPage(browser, `${baseUrl}#!`, {
         viewport: { width: 1280, height: 900 },
         wait: waitList,
      })
      try {
         await mp.waitForFunction(() => document.body.classList.contains("srr-split"), { timeout: 10_000 })
         expect(await mp.evaluate(() => matchMedia("(pointer: coarse)").matches), "a fine pointer").toBe(false)
         await clickRow(mp, title)
         await waitTitle(mp, title)
         expect(await mp.$eval(".srr-prev", (e) => (e as HTMLButtonElement).disabled), "‹ enabled").toBe(false)
         await mp.evaluate(() => {
            ;(document.querySelector(".srr-content") as HTMLElement).style.minHeight = "4000px"
            window.scrollTo(0, 600)
         })
         await mp.waitForFunction(() => document.body.classList.contains("srr-reader-compact"), { timeout: 10_000 })
         await waitControlsStill(mp)
         expect((await group(mp, ".srr-tb-reader")).count, "compact: lane · Next").toBe(2)
         for (const sel of [".srr-prev"]) {
            const st = await mp.$eval(sel, (e) => {
               const cs = getComputedStyle(e)
               return {
                  visibility: cs.visibility,
                  opacity: cs.opacity,
                  pointer: cs.pointerEvents,
                  w: e.getBoundingClientRect().width,
               }
            })
            expect(st, `${sel} collapsed`).toEqual({ visibility: "visible", opacity: "0", pointer: "none", w: 1 })
            expect(await hits(mp, sel), `no click lands on ${sel}`).not.toBe("ok")
            const node = await mp.accessibility.snapshot({ root: (await mp.$(sel))! })
            expect(node?.role, `${sel} in the accessibility tree`).toBe("button")
         }
         // The real Tab from the compact lane's name (its ‹ › edges are gone
         // while compact): the collapsed ‹ is the next stop, back in the row
         // at 44px when focused, and Next after it.
         await mp.focus(".srr-lane-name")
         const walk: string[] = []
         for (let i = 0; i < 2; i++) {
            await mp.keyboard.press("Tab")
            const at = await mp.evaluate(() => {
               const a = document.activeElement
               if (a?.matches(".srr-prev")) return "prev"
               if (a?.matches(".srr-next")) return "next"
               return a ? `${a.tagName.toLowerCase()}.${a.className}` : "none"
            })
            walk.push(at)
            if (at === "prev") {
               await waitControlsStill(mp)
               const back = await mp.$eval(".srr-prev", (e) => ({
                  fv: e.matches(":focus-visible"),
                  w: e.getBoundingClientRect().width,
               }))
               expect(back, "a keyboard-focused ‹ is back in the row").toEqual({ fv: true, w: 44 })
            }
         }
         expect(walk, `Tab from the lane (${walk.join(" → ")})`).toEqual(["prev", "next"])
         expect(await mp.evaluate(() => document.body.classList.contains("srr-reader-compact")), "still compact").toBe(
            true,
         )
      } finally {
         await close()
         const a = api(d)
         await a.read([await a.idOf(title)], false)
      }
   })

   // The lane sheet follows its opener (D97 addendum): the lane capsule rides
   // the reading group, so under split the sheet rises over the READING
   // column, centred on it at the pane's open width — and with the pane
   // hidden, on the window. Escape closes it each time. Last, a pane opened
   // wide on a big window and kept through a resize (pane.ts re-clamps at
   // boot and on a drag or a key, never on a resize): 700px in a 1000px
   // window, wider than the 300px column it leaves. The sheet is held to that
   // column, never past the window's right edge (uncapped it would end at
   // 1400px, its strip's controls off screen).
   it("raises the lane sheet over the reading column, centred on it", async () => {
      await setOpen(page, null)
      for (const hidden of [false, true]) {
         await page.evaluate((h) => document.body.classList.toggle("srr-pane-hidden", h), hidden)
         await frames(page)
         await openLaneSheet(page)
         const m = await page.evaluate(() => {
            const r = (s: string) => document.querySelector(s)!.getBoundingClientRect()
            const sheet = r(".srr-picker-sheet")
            const col = r(".srr-container")
            return {
               sheet: { left: sheet.left, right: sheet.right, width: sheet.width },
               colMid: (col.left + col.right) / 2,
               vw: document.documentElement.clientWidth,
            }
         })
         const mid = (m.sheet.left + m.sheet.right) / 2
         expect(m.sheet.width, `the sheet at the pane's open width (hidden: ${hidden})`).toBeCloseTo(380, 0)
         expect(Math.abs(mid - m.colMid), `sheet centre vs reading column (${JSON.stringify(m)})`).toBeLessThanOrEqual(
            2,
         )
         if (hidden) expect(Math.abs(mid - m.vw / 2), "the hidden pane: centred on the window").toBeLessThanOrEqual(2)
         else expect(m.sheet.left, "clear of the pane").toBeGreaterThanOrEqual(380)
         await page.keyboard.press("Escape")
         await waitSheetClosed(page)
      }
      await page.evaluate(() => document.body.classList.remove("srr-pane-hidden"))
      // A 700px pane stored on a big window, then the window narrows to 1000:
      // the resize re-clamps it to 500 (D148), which is what keeps the
      // sheet inside the window now that its max-width is gone.
      await page.evaluate(() => localStorage.setItem("srr-pane-w", "700"))
      await page.setViewport({ width: 1000, height: 900 })
      await page.waitForFunction(() => document.body.classList.contains("srr-split"), { timeout: 10_000 })
      await page.waitForFunction(
         () => parseFloat(getComputedStyle(document.body).getPropertyValue("--split-pane-w")) === 500,
         { timeout: 10_000 },
      )
      await frames(page)
      await waitControlsStill(page)
      await openLaneSheet(page)
      const s = await page.evaluate(() => {
         const r = document.querySelector(".srr-picker-sheet")!.getBoundingClientRect()
         return { left: r.left, right: r.right, vw: innerWidth }
      })
      expect(s.right, `the sheet inside the window (${JSON.stringify(s)})`).toBeLessThanOrEqual(s.vw)
      expect(s.left, `the sheet clear of the pane (${JSON.stringify(s)})`).toBeGreaterThanOrEqual(500)
      await page.keyboard.press("Escape")
      await waitSheetClosed(page)
      await page.evaluate(() => localStorage.removeItem("srr-pane-w"))
      await setOpen(page, null)
      await page.setViewport({ width: 1600, height: 900 })
      // The resize's re-clamp (D148) rewrites the open width a frame later.
      await page.waitForFunction(
         () => parseFloat(getComputedStyle(document.body).getPropertyValue("--split-pane-w")) === 380,
         { timeout: 10_000 },
      )
      await frames(page)
   })

   it("reserves the controls' band at the bottom of the pane", async () => {
      const pad = await page.evaluate(() => getComputedStyle(document.querySelector(".srr-list")!).paddingBottom)
      expect(parseFloat(pad)).toBeGreaterThan(60)
   })

   // Review focus 2: the pane's last row — and the end-of-wire marker under it,
   // the list's lowest paint — scrolls fully clear of the pane's own capsules.
   // Scrolled to the end, the controls are full size again (the last stretch
   // restores them), so this is the band at its tallest. Without the pane's
   // bottom reserve the content would end at the window's bottom edge, under
   // the capsules.
   it("last row clears the capsules: the split pane, scrolled to its end", async () => {
      await setOpen(page, null)
      const last = await scrollToEnd(page, "pane")
      const top = await $controlsTop(page, ".srr-tb-pane")
      expect(top, "the pane's capsules measured").toBeLessThan(900)
      expect(last.row, `the last row (${last.row}) clear of the capsules (${top})`).toBeLessThanOrEqual(top + 0.5)
      expect(last.end, `the list's end (${last.end}) clear of the capsules (${top})`).toBeLessThanOrEqual(top + 0.5)
   })

   // The phone list (spec §3.1): ··· · the lane capsule · the Read pill, left to
   // right on ONE row, 10px off the screen's edges; the reader's controls take
   // no room. The x-axis alone cannot see a capsule wrapped onto a second row
   // (each row is still ordered within itself), so the shared vertical centre
   // is stated directly.
   it("floats the phone list's ··· · lane · Read on one row, below the breakpoint", async () => {
      await page.setViewport({ width: 420, height: 900 })
      await page.goto(`${baseUrl}#!`, { waitUntil: "load" })
      await page.waitForFunction(() => !document.body.classList.contains("srr-split"), { timeout: 10_000 })
      await waitList(page)
      await page.evaluate(() => window.scrollTo(0, 0)) // the top restores the controls full size
      await page.waitForFunction(() => !document.body.classList.contains("srr-list-compact"), { timeout: 20_000 })
      await waitControlsStill(page) // a restore the landing set off has played out
      const row = await rowOf(page, [".srr-settings", ".srr-lane", ".srr-open-reader"])
      expect(row[0].left, "··· at the left edge").toBeCloseTo(10, 0)
      expect(row[2].right, "Read at the right edge").toBeCloseTo(420 - 10, 0)
      expect(row[0].top + row[0].height, "the row 10px off the bottom").toBeCloseTo(900 - 10, 0)
      for (const s of [".srr-back", ".srr-prev", ".srr-next", ".srr-pane-toggle"])
         expect(await shown(page, s), `${s} takes no room on the phone list`).toBe(false)
      // The focus order is the row's: it follows the DOM, so Tab from ··· must
      // reach the lane (its ‹ on a fine pointer, else its name) before Read.
      await page.focus(".srr-settings")
      const walk: string[] = []
      for (let i = 0; i < 6 && !walk.includes("read"); i++) {
         await page.keyboard.press("Tab")
         walk.push(
            await page.evaluate(() => {
               const a = document.activeElement
               if (a?.closest(".srr-lane")) return "lane"
               if (a?.matches(".srr-open-reader")) return "read"
               return a ? `${a.tagName.toLowerCase()}.${a.className}` : "none"
            }),
         )
      }
      expect(walk[0], `Tab from ··· (${walk.join(" → ")})`).toBe("lane")
      expect(walk, `Read after the lane (${walk.join(" → ")})`).toContain("read")
   })

   // Review focus 2 on the phone: the window scrolls the list, and its last row
   // and the end-of-wire marker under it clear the capsules floating over it.
   it("last row clears the capsules: the phone list, scrolled to its end", async () => {
      const last = await scrollToEnd(page, "window")
      const top = await $controlsTop(page)
      expect(top, "the phone's capsules measured").toBeLessThan(900)
      expect(last.row, `the last row (${last.row}) clear of the capsules (${top})`).toBeLessThanOrEqual(top + 0.5)
      expect(last.end, `the list's end (${last.end}) clear of the capsules (${top})`).toBeLessThanOrEqual(top + 0.5)
   })

   // The narrow reader where the pointer is NOT coarse (a mouse in a narrow
   // window, spec §3.1: ‹ is hidden only under a touch): back · the lane
   // capsule · ‹ · Next, the phone's tightest row, four capsules on ONE row in
   // that order, back 10px from the left and Next 10px from the right — the
   // DOM's order, so the focus order is the row's. ★ is not among them: it is
   // on the article's kicker line (D97 addendum 2).
   it("floats the narrow mouse reader's back · lane · ‹ · Next on one row, in the focus order", async () => {
      await page.evaluate(() => (document.querySelector(".srr-list a.srr-row") as HTMLElement)?.click())
      await page.waitForFunction(() => !(document.querySelector(".srr-reader") as HTMLElement).hidden, {
         timeout: 20_000,
      })
      await page.waitForFunction(() => !document.body.classList.contains("srr-reader-compact"), { timeout: 20_000 })
      await waitControlsStill(page)
      const row = await rowOf(page, [".srr-back", ".srr-lane", ".srr-prev", ".srr-next"])
      expect(row[0].left, "back at the left edge").toBeCloseTo(10, 0)
      expect(row[3].right, "Next at the right edge").toBeCloseTo(420 - 10, 0)
      expect(row[1].width, "the lane capsule keeps a real width").toBeGreaterThan(60)
      for (const s of [".srr-settings", ".srr-open-reader", ".srr-pane-toggle"])
         expect(await shown(page, s), `${s} takes no room in the reader`).toBe(false)
      // The focus order is the DOM's, and the DOM's is the row's: each capsule
      // follows the one left of it in the document. Tab from back walks it —
      // the lane (its ‹ edge first, a fine pointer's), then ‹ (Next, at the
      // lane's newest end here, is disabled and no stop).
      expect(
         await page.evaluate(() =>
            [".srr-back", ".srr-lane", ".srr-prev", ".srr-next"]
               .map((s) => document.querySelector(s)!)
               .every(
                  (e, i, all) =>
                     i === 0 || !!(all[i - 1].compareDocumentPosition(e) & Node.DOCUMENT_POSITION_FOLLOWING),
               ),
         ),
         "back · lane · ‹ · Next in DOM order",
      ).toBe(true)
      await page.focus(".srr-back")
      const walk: string[] = []
      for (let i = 0; i < 5 && !walk.includes("prev"); i++) {
         await page.keyboard.press("Tab")
         const at = await page.evaluate(() => {
            const a = document.activeElement
            if (a?.closest(".srr-lane")) return "lane"
            if (a?.matches(".srr-prev")) return "prev"
            return a ? `${a.tagName.toLowerCase()}.${a.className}` : "none"
         })
         if (walk.at(-1) !== at) walk.push(at)
      }
      expect(walk, `Tab from back (${walk.join(" → ")})`).toEqual(["lane", "prev"])
      await page.setViewport({ width: 1600, height: 900 })
   })

   // The phone reader on a touch screen (spec §3.1): back · the lane capsule ·
   // Next, left to right on one row. ‹ has no visible button there — the
   // one-finger pager steps back — but it stays in the DOM and the
   // accessibility tree, visually hidden (a 1px clip), never display:none or
   // visibility:hidden, because a screen-reader user cannot drag the pager.
   // The lane's own ‹ › buttons go under a coarse pointer too: the capsule
   // swipes. A touch viewport needs its own page: hasTouch must be set before
   // the load. ★ and Keep unread are on the article's kicker line (D97
   // addendum 2), and kicker.e2e.test.ts drives their touch targets.
   it("floats the touch phone reader's back · lane · Next, ‹ visually hidden but present", async () => {
      const [tp, close] = await openPage(browser, `${baseUrl}#!`, {
         viewport: { width: 420, height: 900, hasTouch: true },
         wait: waitList,
      })
      try {
         await tp.evaluate(() => (document.querySelector(".srr-list a.srr-row") as HTMLElement)?.click())
         await tp.waitForFunction(() => !(document.querySelector(".srr-reader") as HTMLElement).hidden, {
            timeout: 20_000,
         })
         await waitControlsStill(tp)
         const row = await rowOf(tp, [".srr-back", ".srr-lane", ".srr-next"])
         expect(row[0].left, "back at the left edge").toBeCloseTo(10, 0)
         expect(row[2].right, "Next at the right edge").toBeCloseTo(420 - 10, 0)
         for (const s of [".srr-settings", ".srr-open-reader", ".srr-lane-prev", ".srr-lane-next"])
            expect(await shown(tp, s), `${s} takes no room in the touch reader`).toBe(false)
         const prev = await tp.$eval(".srr-prev", (e) => {
            const cs = getComputedStyle(e)
            const r = e.getBoundingClientRect()
            return {
               boxes: e.getClientRects().length,
               display: cs.display,
               visibility: cs.visibility,
               w: r.width,
               h: r.height,
            }
         })
         expect(prev.boxes, "‹ still generates a box").toBeGreaterThan(0)
         expect(prev.display).not.toBe("none")
         expect(prev.visibility).toBe("visible")
         expect(prev.w, "‹ visually hidden").toBeLessThanOrEqual(1)
         expect(prev.h, "‹ visually hidden").toBeLessThanOrEqual(1)
      } finally {
         await close()
      }
   })

   // Compaction on a touch screen: the phone list's ··· and the phone reader's
   // back collapse to a faded 1px sliver that no tap reaches, but never
   // leave the accessibility tree (no `visibility: hidden`), so a screen-reader
   // user deep in a list or an article keeps them; a keyboard focus brings one
   // back into the row. The compact class is stamped by hand: what is under
   // test is the stylesheet's rule, not the scroll that sets it.
   it("on a touch screen the compact collapse keeps ··· and back in the accessibility tree", async () => {
      const [tp, close] = await openPage(browser, `${baseUrl}#!`, {
         viewport: { width: 420, height: 900, hasTouch: true },
         wait: waitList,
      })
      const collapsed = async (sel: string) => {
         const s = await tp.$eval(sel, (e) => {
            const cs = getComputedStyle(e)
            return {
               visibility: cs.visibility,
               opacity: cs.opacity,
               pointer: cs.pointerEvents,
               w: e.getBoundingClientRect().width,
               h: e.getBoundingClientRect().height,
            }
         })
         expect(s, `${sel} collapsed, still in the tree`).toEqual({
            visibility: "visible",
            opacity: "0",
            pointer: "none",
            w: 1,
            h: 44,
         })
         expect(await hits(tp, sel), `no tap lands on ${sel}`).not.toBe("ok")
         const node = await tp.accessibility.snapshot({ root: (await tp.$(sel))! })
         expect(node?.role, `${sel} in the accessibility tree`).toBe("button")
      }
      try {
         await tp.evaluate(() => document.body.classList.add("srr-list-compact"))
         await waitControlsStill(tp)
         await collapsed(".srr-settings")
         await tp.evaluate(() => (document.querySelector(".srr-list a.srr-row") as HTMLElement)?.click())
         await tp.waitForFunction(() => !(document.querySelector(".srr-reader") as HTMLElement).hidden, {
            timeout: 20_000,
         })
         await tp.evaluate(() => document.body.classList.add("srr-reader-compact"))
         await waitControlsStill(tp)
         await collapsed(".srr-back")
         // A keyboard focus (a key first, so Chrome reads the focus as one)
         // brings back into the row, full size.
         await tp.keyboard.press("Shift")
         const focused = await tp.$eval(".srr-back", (e) => {
            ;(e as HTMLElement).focus()
            return e.matches(":focus-visible")
         })
         expect(focused, "back keyboard-focused").toBe(true)
         await waitControlsStill(tp)
         expect((await box(tp, ".srr-back"))!.width, "a focused back is back").toBe(44)
      } finally {
         await close()
      }
   })

   // A collapsed control stays focusable, so a mouse focus it held would ride
   // the collapse unseen (a mouse focus does not match :focus-visible, which
   // is what brings a button back into the row) and a Space would press it.
   // The compaction drops it (gestures.ts blurCollapsed). Here ‹ in the narrow
   // mouse reader: a real mouse press on it, released off it (so it focuses
   // ‹ and steps nowhere), then a scroll down the stretched article compacts
   // the reader and ‹ collapses with no focus left on it. A keyboard focus
   // stays, and keeps ‹ in the row. A middle article, so ‹ is enabled; its
   // read flag is put back after.
   it("with a mouse, a control the compaction collapses loses the focus a click gave it; a keyboard focus stays", async () => {
      const title = "sport title 7"
      const [mp, close] = await openPage(browser, `${baseUrl}#!`, {
         viewport: { width: 420, height: 900 },
         wait: waitList,
      })
      const compactAt = async (y: number) => {
         await mp.evaluate((top) => window.scrollTo(0, top), y)
         await mp.waitForFunction(() => document.body.classList.contains("srr-reader-compact"), { timeout: 10_000 })
         await waitControlsStill(mp)
      }
      const active = () =>
         mp.evaluate(() =>
            document.activeElement === document.body ? "body" : (document.activeElement?.className ?? "none"),
         )
      try {
         expect(await mp.evaluate(() => matchMedia("(pointer: coarse)").matches), "a fine pointer").toBe(false)
         await clickRow(mp, title)
         await waitTitle(mp, title)
         await mp.waitForFunction(() => !document.body.classList.contains("srr-reader-compact"), { timeout: 10_000 })
         await waitControlsStill(mp)
         expect(await mp.$eval(".srr-prev", (e) => (e as HTMLButtonElement).disabled), "‹ enabled").toBe(false)
         await mp.evaluate(() => {
            ;(document.querySelector(".srr-content") as HTMLElement).style.minHeight = "4000px"
         })
         const prev = (await box(mp, ".srr-prev"))!
         await mp.mouse.move(prev.left + prev.width / 2, prev.top + prev.height / 2)
         await mp.mouse.down()
         await mp.mouse.move(prev.left + prev.width / 2, 200, { steps: 4 })
         await mp.mouse.up()
         expect(await active(), "the press focused ‹").toBe("srr-prev")
         expect(await mp.$eval(".srr-prev", (e) => e.matches(":focus-visible")), "a mouse focus").toBe(false)
         expect(await mp.evaluate(() => document.querySelector(".srr-title")?.textContent), "no step").toBe(title)
         await compactAt(600)
         expect(await active(), "the collapsed ‹ holds no mouse focus").toBe("body")

         await mp.keyboard.press("Shift")
         const visible = await mp.$eval(".srr-prev", (e) => {
            ;(e as HTMLElement).focus()
            return e.matches(":focus-visible")
         })
         expect(visible, "‹ keyboard-focused").toBe(true)
         await waitControlsStill(mp)
         await compactAt(900)
         expect(await active(), "a keyboard focus stays on ‹").toBe("srr-prev")
         expect((await box(mp, ".srr-prev"))!.width, "…which stays in the row").toBe(44)
      } finally {
         await close()
         const a = api(d)
         await a.read([await a.idOf(title)], false)
      }
   })

   it("drags to a new width, persists it, and keeps the rows filled", async () => {
      await page.setViewport({ width: 1600, height: 900 })
      await page.goto(`${baseUrl}#!`, { waitUntil: "load" })
      // A REAL reload on a cleared localStorage (the pane width and flags; the
      // read state is the server's, and the two articles the reader cases above read
      // leave 28 unread rows to wait on). The width is restored ONCE, at boot: that
      // boot happened at 420px, where the half-viewport clamp pins the pane to
      // its 280 floor, so the grip is not where a 1600px window says it is.
      await page.evaluate(() => localStorage.clear())
      await page.reload({ waitUntil: "load" })
      await waitList(page)
      const grip = await box(page, ".srr-pane-grip")
      expect(grip).not.toBeNull()

      await page.mouse.move(grip!.left + 3, 400)
      await page.mouse.down()
      await page.mouse.move(500, 400, { steps: 12 })

      // Mid-drag, before the release: the pane already follows the pointer…
      await page.waitForFunction(
         () => parseFloat(getComputedStyle(document.body).getPropertyValue("--split-pane-w")) === 500,
         { timeout: 10_000 },
      )
      expect((await box(page, ".srr-list"))!.width).toBe(500)
      // …and has written nothing: a drag drives this once per animation frame,
      // and the persist is on release alone.
      expect(await page.evaluate(() => localStorage.getItem("srr-pane-w"))).toBe(null)

      await page.mouse.up()
      // The re-layout ran: rows are present and none is left a skeleton.
      await waitList(page)
      expect(await page.evaluate(() => localStorage.getItem("srr-pane-w"))).toBe("500")

      // …and it survives a reload. It has to be a RELOAD: the app rewrites the
      // hash on boot, so a goto back to `#!` is a same-document navigation that
      // re-runs nothing — the inline width from the drag would still be on
      // <html> and this would assert the drag over again instead of restore.
      await page.reload({ waitUntil: "load" })
      await waitList(page)
      expect(await reserved(page)).toBe(500)
   })

   it("collapses when dragged below the floor, keeping the width it had", async () => {
      await page.mouse.move(500 + 3, 400)
      await page.mouse.down()
      await page.mouse.move(180, 400, { steps: 10 })
      await page.mouse.up()
      await page.waitForFunction(() => document.body.classList.contains("srr-pane-hidden"), { timeout: 10_000 })
      expect(await reserved(page)).toBe(0)
      // The stored width is the last REAL one, not the 180 the pointer passed.
      expect(await page.evaluate(() => localStorage.getItem("srr-pane-w"))).toBe("500")
      await page.evaluate(() => {
         localStorage.clear()
         document.body.classList.remove("srr-pane-hidden")
      })
   })

   // The ceiling follows the screen, and the REASON is a gap you can measure:
   // the reading column centres in what the pane leaves, so on a 2560 monitor a
   // 380px pane parks the text ~750px away from it. End takes the pane to its
   // ceiling, and the gap has to close by most of that.
   it("lets a wide monitor's pane reach 896, closing the gap to the column", async () => {
      await page.evaluate(() => localStorage.clear())
      await page.setViewport({ width: 2560, height: 900 })
      await page.reload({ waitUntil: "load" })
      await page.waitForFunction(() => document.body.classList.contains("srr-split"), { timeout: 10_000 })
      await waitList(page)

      const gapAt = async () => {
         const pane = (await box(page, ".srr-list"))!
         const col = (await box(page, ".srr-container"))!
         return col.left - pane.right
      }
      const wide = await gapAt()
      expect(wide).toBeGreaterThan(600)

      // The grip publishes the same ceiling it enforces, so a screen reader is
      // told the real range rather than the 1600px one.
      const grip = await box(page, ".srr-pane-grip")
      await page.evaluate(() => (document.querySelector(".srr-pane-grip") as HTMLElement).focus())
      expect(await page.$eval(".srr-pane-grip", (g) => g.getAttribute("aria-valuemax"))).toBe("896")

      await page.keyboard.press("End")
      await page.waitForFunction(
         () => parseFloat(getComputedStyle(document.body).getPropertyValue("--split-pane-w")) === 896,
         { timeout: 10_000 },
      )
      await waitList(page)
      expect((await box(page, ".srr-list"))!.width).toBe(896)
      expect(await gapAt()).toBeLessThan(wide - 250)
      expect(grip).not.toBeNull()

      // …and that width does NOT follow the user down to a laptop: the ceiling
      // there is 560, and storedPaneW re-clamps on READ rather than on write.
      await page.setViewport({ width: 1600, height: 900 })
      await page.reload({ waitUntil: "load" })
      await page.waitForFunction(() => document.body.classList.contains("srr-split"), { timeout: 10_000 })
      await waitList(page)
      expect(await reserved(page)).toBe(560)
      await page.evaluate(() => localStorage.clear())
   })

   // D148: a resize re-clamps the pane live (no reload). A width
   // stored wide must narrow with the window and regrow to the stored value as
   // it widens, and what the page reserves must follow, so nothing reads a
   // width wider than the window allows.
   it("re-clamps the pane on a resize: narrows with the window, regrows to its stored width", async () => {
      await page.evaluate(() => localStorage.clear())
      await page.setViewport({ width: 2560, height: 900 })
      await page.reload({ waitUntil: "load" })
      await page.waitForFunction(() => document.body.classList.contains("srr-split"), { timeout: 10_000 })
      await waitList(page)
      await page.evaluate(() => (document.querySelector(".srr-pane-grip") as HTMLElement).focus())
      await page.keyboard.press("End")
      await page.waitForFunction(
         () => parseFloat(getComputedStyle(document.body).getPropertyValue("--split-pane-w")) === 896,
         { timeout: 10_000 },
      )
      expect(await page.evaluate(() => localStorage.getItem("srr-pane-w"))).toBe("896")
      const gripAria = () =>
         page.evaluate(() => {
            const g = document.querySelector(".srr-pane-grip")!
            return { max: g.getAttribute("aria-valuemax"), now: g.getAttribute("aria-valuenow") }
         })
      expect(await gripAria()).toEqual({ max: "896", now: "896" })

      // Narrow: 1600 allows 560. No reload — only the resize listener can move it.
      await page.setViewport({ width: 1600, height: 900 })
      await page.waitForFunction(
         () => parseFloat(getComputedStyle(document.body).getPropertyValue("--split-pane-w")) === 560,
         { timeout: 10_000 },
      )
      expect((await box(page, ".srr-list"))!.width).toBe(560)
      // The grip announces the re-clamp: its ceiling and its value both moved.
      expect(await gripAria()).toEqual({ max: "560", now: "560" })
      // The resize persisted nothing: the stored width is still the wide one.
      expect(await page.evaluate(() => localStorage.getItem("srr-pane-w"))).toBe("896")

      // Wide again: the pane is back at the stored 896.
      await page.setViewport({ width: 2560, height: 900 })
      await page.waitForFunction(
         () => parseFloat(getComputedStyle(document.body).getPropertyValue("--split-pane-w")) === 896,
         { timeout: 10_000 },
      )
      expect((await box(page, ".srr-list"))!.width).toBe(896)
      expect(await gripAria()).toEqual({ max: "896", now: "896" })
      // Leave the window as the next case expects it, the resize landed before
      // the storage is cleared.
      await page.setViewport({ width: 1600, height: 900 })
      await page.waitForFunction(
         () => parseFloat(getComputedStyle(document.body).getPropertyValue("--split-pane-w")) === 560,
         { timeout: 10_000 },
      )
      await page.evaluate(() => localStorage.clear())
   })

   // The reset gesture, through the browser's own event synthesis rather than a
   // dispatched MouseEvent — which is the only way to see it at all. The drag
   // cancels `pointerdown`, and that suppresses the compatibility `mousedown`
   // entirely (measured); `click` and `dblclick` survive it, but nothing about
   // that is obvious from the code, and a unit test firing a synthetic dblclick
   // would keep passing on the day it stopped being true.
   it("double-click on the grip resets it to the default width", async () => {
      const grip = await box(page, ".srr-pane-grip")
      expect(grip!.width).toBeGreaterThan(0)
      await page.mouse.click(grip!.left + 3, 400, { count: 2 })
      await page.waitForFunction(
         () => parseFloat(getComputedStyle(document.body).getPropertyValue("--split-pane-w")) === 380,
         { timeout: 10_000 },
      )
      expect(await page.evaluate(() => localStorage.getItem("srr-pane-w"))).toBe("380")
   })

   // The grip is in the markup at every width and pane.ts stamps tabindex="0"
   // on it unconditionally, so what keeps it off a phone is the base rule's
   // `display: none` and nothing else. A box test alone would pass on a merely
   // invisible grip that a phone's Tab still lands on — a control the user
   // cannot see, cannot use, and cannot skip.
   it("does not exist below the breakpoint: no box, and no tab stop", async () => {
      await page.setViewport({ width: 800, height: 900 })
      await page.goto(`${baseUrl}#!`, { waitUntil: "load" })
      await waitList(page)
      // Wait for the BREAKPOINT, not just the resize: the viewport override and
      // the matchMedia change that follows it are separate turns, and a goto
      // that lands inside that gap leaves body.srr-split still stamped — the
      // whole premise of this case, asserted one frame too early.
      await page.waitForFunction(() => !document.body.classList.contains("srr-split"), { timeout: 10_000 })
      // The NODE is there (a missing one would make every assertion below pass
      // vacuously) and it generates no box at all. box() above cannot say this:
      // it nulls on a missing selector, and a display:none element hands back a
      // zero rect rather than nothing.
      const rects = await page.evaluate(() => {
         const g = document.querySelector(".srr-pane-grip")
         return g ? g.getClientRects().length : -1
      })
      expect(rects).toBe(0)
      const narrow = await tabWalk(page, ".srr-pane-grip")
      expect(narrow.stops, "the walk must actually reach controls to mean anything").toBeGreaterThan(10)
      expect(narrow.hits).toBe(0)

      // …and the SAME walk finds it under split, so the zero above is a fact
      // about the breakpoint rather than about a grip nothing can ever focus.
      await page.setViewport({ width: 1600, height: 900 })
      await page.waitForFunction(() => document.body.classList.contains("srr-split"), { timeout: 10_000 })
      await waitList(page)
      const wide = await tabWalk(page, ".srr-pane-grip")
      expect(wide.hits).toBeGreaterThan(0)
   })

   // ── The hide controls ────────────────────────────────────────────────────
   // Every case below starts from a CLEARED localStorage and a REAL reload
   // rather than inheriting: the cases above leave a dragged width in storage
   // and walk the tab order. None of that is state this group means to assert
   // against.
   const fresh = async () => {
      await page.setViewport({ width: 1600, height: 900 })
      await page.evaluate(() => localStorage.clear())
      await page.goto(`${baseUrl}#!`, { waitUntil: "load" })
      await page.reload({ waitUntil: "load" })
      await page.waitForFunction(() => document.body.classList.contains("srr-split"), { timeout: 10_000 })
      await waitList(page)
   }
   const label = (p: Page) => p.$eval(".srr-pane-toggle", (b) => b.getAttribute("aria-label"))
   const expanded = (p: Page) => p.$eval(".srr-pane-toggle", (b) => b.getAttribute("aria-expanded"))

   it("hides and restores from the pane toggle, and says which it will do", async () => {
      await fresh()
      expect(await reserved(page)).toBe(380)
      expect(await label(page)).toBe("Hide list")

      await page.click(".srr-pane-toggle")
      expect(await reserved(page)).toBe(0)
      // The button is the one control that brings the list back, so it stays
      // hittable — and it stops claiming it will hide something. The NAME is the
      // whole point: the glyph deliberately does not flip, because the pane's
      // own presence already tells a sighted user which state they are in.
      expect(await label(page)).toBe("Show list")
      expect(await expanded(page)).toBe("false")

      await page.click(".srr-pane-toggle")
      expect(await reserved(page)).toBe(380)
      expect(await label(page)).toBe("Hide list")
      expect(await expanded(page)).toBe("true")
   })

   it("hides from the L key, and the pane AND its button come back that way after a reload", async () => {
      await fresh()
      await page.keyboard.press("l")
      expect(await reserved(page)).toBe(0)
      // A RELOAD, not a goto: the app rewrites the hash on boot, so a goto back
      // to `#!` is a same-document navigation that re-runs no boot at all — it
      // would re-read the state already in memory and call it "restored".
      await page.reload({ waitUntil: "load" })
      await waitList(page)
      expect(await reserved(page)).toBe(0)
      // Nothing was PRESSED to produce this state — restorePane stamped the
      // class at boot — so the button has to describe a pane it never watched
      // close.
      expect(await label(page)).toBe("Show list")
      expect(await expanded(page)).toBe("false")
      await page.keyboard.press("l")
      expect(await reserved(page)).toBe(380)
      expect(await label(page)).toBe("Hide list")
   })

   it("refuses the L key below the breakpoint, where a stored hide would strand the desktop", async () => {
      await fresh()
      await page.setViewport({ width: 800, height: 900 })
      // Wait for the BREAKPOINT, not just the resize: the viewport override and
      // the matchMedia change that follows it are separate turns, and asserting
      // in the gap tests a page that is still split.
      await page.waitForFunction(() => !document.body.classList.contains("srr-split"), { timeout: 10_000 })
      await page.keyboard.press("l")
      expect(await page.evaluate(() => document.body.classList.contains("srr-pane-hidden"))).toBe(false)
      // The STORED flag is the real damage, and it is invisible where it is
      // written: pane.ts reads it back at any viewport, so a stray `l` on a
      // phone would open the next desktop session with no list beside the
      // article and nothing on screen saying why.
      expect(await page.evaluate(() => localStorage.getItem("srr-pane-hidden"))).toBe(null)
      await page.setViewport({ width: 1600, height: 900 })
      await page.waitForFunction(() => document.body.classList.contains("srr-split"), { timeout: 10_000 })
   })

   it("un-hides for search, because the pinned bar rides the pane", async () => {
      await fresh()
      await page.click(".srr-pane-toggle")
      expect(await reserved(page)).toBe(0)
      await page.keyboard.press("/")
      await page.waitForFunction(() => document.body.classList.contains("srr-searching"), { timeout: 10_000 })
      // Without the un-hide the bar is "up" and 0px wide, off screen with the
      // pane — holding the focus enterSearch just gave it.
      expect(await reserved(page)).toBe(380)
      const bar = await box(page, ".srr-searchbar")
      const pane = await box(page, ".srr-list")
      expect(bar!.width).toBe(pane!.width)
      expect(bar!.left).toBe(0)
      // …and the button agrees about what it would do next.
      expect(await label(page)).toBe("Hide list")
      await page.keyboard.press("Escape")
   })

   it("takes the hidden pane's rows out of the tab order, not merely off screen", async () => {
      await fresh()
      await page.click(".srr-pane-toggle")
      // The obvious assertion — "the rows generate no boxes" — is FALSE here,
      // deliberately: the pane stays laid out at its real width (the hide case
      // above pins that, and it is what keeps the row heights list.ts measured
      // valid), so every row still has a rect. What takes them out of the
      // sequential focus order is the inherited `visibility: hidden`, and only
      // the browser's own Tab can see that.
      expect(await page.evaluate(() => document.querySelector(".srr-list a.srr-row")!.getClientRects().length)).toBe(1)
      const gone = await tabWalk(page, ".srr-list a.srr-row")
      expect(gone.stops, "the walk must actually reach controls to mean anything").toBeGreaterThan(10)
      expect(gone.hits).toBe(0)
      // …and the SAME walk finds them once the pane is back, so the zero above
      // is a fact about the hidden state rather than about rows nothing can
      // ever focus.
      await page.click(".srr-pane-toggle")
      const back = await tabWalk(page, ".srr-list a.srr-row")
      expect(back.hits).toBeGreaterThan(0)
   })
})

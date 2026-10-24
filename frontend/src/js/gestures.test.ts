import { readFileSync } from "node:fs"
import { dirname, join } from "node:path"
import { fileURLToPath } from "node:url"

import { describe, it, expect, vi, beforeEach, afterEach } from "vitest"

// Two halves, both driven in jsdom: the scroll-driven compaction of the floating
// controls + resetScroll, and the touch state machine (its three single-finger clients —
// pull to refresh, row swipe, reader pager — plus two-finger vertical = cycle
// filter, pinch discrimination, finger-lift re-seed, touchcancel). jsdom has no
// real Touch dispatch, but the handlers only read
// plain {clientX,clientY} off e.touches/e.changedTouches and never test
// `instanceof TouchEvent`, so a synthesized Event with those props defined
// drives the whole machine here — no browser needed.

import type { Gestures } from "./gestures"

// ONE FRESH MODULE INSTANCE PER TEST (the list.test.ts / search.test.ts /
// dropdown.test.ts pattern). setupGestures registers document + window
// listeners and hands back no teardown, so every mount leaves its set live for
// the rest of the file. Sharing ONE module instance with them meant each
// dispatched event re-drove the same state machine once per accumulated
// listener set — which is not a theoretical worry: it MASKED a mutation check
// on this very suite, a whole-file run passing while the isolated `-t` run
// correctly failed. Resetting the module orphans the old listeners instead:
// they still fire, but against their own now-detached surfaces and the previous
// test's mocks, so they can neither engage nor touch what this test asserts on.
type G = typeof import("./gestures")
let ROW_SWIPE_TRIGGER: G["ROW_SWIPE_TRIGGER"]
let ROW_SWIPE_FRACTION: G["ROW_SWIPE_FRACTION"]
let setPullRefresh: G["setPullRefresh"]
let setRowSwipe: G["setRowSwipe"]
let setPager: G["setPager"]
let setupGestures: G["setupGestures"]

const setScrollY = (y: number) => Object.defineProperty(window, "scrollY", { value: y, configurable: true })
// jsdom has no layout, so the scroll handler's at-bottom check needs explicit
// page dimensions: a viewport and a content height. Default to a tall page so
// the compaction tests are nowhere near the bottom.
const setInnerHeight = (h: number) => Object.defineProperty(window, "innerHeight", { value: h, configurable: true })
const setScrollHeight = (h: number) =>
   Object.defineProperty(document.documentElement, "scrollHeight", { value: h, configurable: true })
const scroll = () => window.dispatchEvent(new Event("scroll"))

let toolbar: HTMLElement
let listEl: HTMLElement
let rowA: HTMLElement
let g: Gestures
let onCycle: ReturnType<typeof vi.fn>
let pullRun: ReturnType<typeof vi.fn>
let rowMove: ReturnType<typeof vi.fn>
let rowAct: ReturnType<typeof vi.fn>
let readerEl: HTMLElement
let pagerEngage: ReturnType<typeof vi.fn>
let pagerMoveFn: ReturnType<typeof vi.fn>
let pagerEndFn: ReturnType<typeof vi.fn>
let pagerCancelFn: ReturnType<typeof vi.fn>
let pagerStandsIn: ReturnType<typeof vi.fn>

// The window scroll listeners the last mount's setupGestures added, removed at
// the next mount. Every other orphaned listener acts on its own detached
// surfaces, but the compaction state is the one shared <body>'s classes, and an
// orphan keeps its own baseline: since a zero-delta event toggles nothing (D97
// follow-up), the fresh listener no longer overwrites what an orphan toggled
// from a stale baseline after a reset or a rebase moved only the fresh one's.
let windowScrolls: EventListenerOrEventListenerObject[] = []

async function mount(): Promise<void> {
   for (const l of windowScrolls) window.removeEventListener("scroll", l)
   windowScrolls = []
   vi.resetModules()
   const mod = await import("./gestures")
   ROW_SWIPE_TRIGGER = mod.ROW_SWIPE_TRIGGER
   ROW_SWIPE_FRACTION = mod.ROW_SWIPE_FRACTION
   setPullRefresh = mod.setPullRefresh
   setRowSwipe = mod.setRowSwipe
   setPager = mod.setPager
   setupGestures = mod.setupGestures
   // body's own class list survives an innerHTML reset (only its children are
   // replaced), so it's cleared explicitly to keep a compact class (or the
   // surface classes a case stamps) from leaking a stale value across tests.
   document.body.className = ""
   document.body.innerHTML =
      `<nav class="srr-toolbar"></nav>` +
      `<div class="srr-list"><a class="srr-row"><span class="srr-row-title">t</span></a></div>` +
      `<article class="srr-reader"><p class="srr-reader-p">body</p></article>` +
      `<div class="srr-player"></div>`
   toolbar = document.querySelector(".srr-toolbar")!
   listEl = document.querySelector(".srr-list")!
   // jsdom has no layout: pin the list's width so the row trigger (the larger of
   // ROW_SWIPE_TRIGGER and ROW_SWIPE_FRACTION of the surface) is its 64px floor
   // here, and the +20 arithmetic below reads as "past the trigger".
   Object.defineProperty(listEl, "clientWidth", { value: 160, configurable: true })
   rowA = document.querySelector("a.srr-row")!
   onCycle = vi.fn()
   pullRun = vi.fn(async () => "")
   rowMove = vi.fn()
   rowAct = vi.fn()
   // What list.setup does at boot: hand gestures the list container + the
   // refresh cycle a committed overscroll pull runs. Re-registering also resets
   // the module-level pull state, so tests don't leak into each other.
   setPullRefresh(listEl, pullRun)
   // The row actions ride the same surface; the spec is the list's half (row
   // resolution + affordance + action), which is what the mocks stand in for.
   setRowSwipe(listEl, {
      row: (t) => (t instanceof Element ? t.closest<HTMLElement>("a.srr-row") : null),
      move: rowMove,
      end: rowAct,
   })
   readerEl = document.querySelector(".srr-reader")!
   pagerEngage = vi.fn(() => "page" as const)
   pagerMoveFn = vi.fn()
   pagerEndFn = vi.fn()
   pagerCancelFn = vi.fn()
   pagerStandsIn = vi.fn(() => false)
   // What pager.setup does at boot: hand gestures the reader surface + the
   // pane/commit spec. Re-registering also resets the module-level pager state.
   setPager(readerEl, {
      engage: pagerEngage,
      move: pagerMoveFn,
      end: pagerEndFn,
      cancel: pagerCancelFn,
      standsIn: pagerStandsIn,
   })
   const add = window.addEventListener
   window.addEventListener = function (
      this: Window,
      type: string,
      l: EventListenerOrEventListenerObject | null,
      o?: boolean | AddEventListenerOptions,
   ) {
      if (type === "scroll" && l !== null) windowScrolls.push(l)
      add.call(this, type, l, o)
   } as typeof window.addEventListener
   try {
      g = setupGestures({ onCycle })
   } finally {
      window.addEventListener = add
   }
}

beforeEach(async () => {
   setScrollY(0)
   setInnerHeight(800)
   setScrollHeight(4000) // a tall page: the compaction tests are far from the bottom
   await mount()
})

// The floating controls (D97) shrink while the content scrolls down and come
// back on the way up, at the top and near the end. The state is two body
// classes, one per surface, and nothing else: no inline transform, no class on
// the bar itself.
describe("scroll-driven compaction", () => {
   const has = (cls: string) => document.body.classList.contains(cls)
   const listCompact = () => has("srr-list-compact")
   const readerCompact = () => has("srr-reader-compact")
   const phoneList = () => document.body.classList.add("srr-view-list")

   it("compacts the phone list's controls on a downward scroll past 50px", () => {
      phoneList()
      setScrollY(120)
      scroll()
      expect(listCompact()).toBe(true)
      expect(readerCompact()).toBe(false)
   })

   it("keeps them full size within the top 50px", () => {
      phoneList()
      setScrollY(40)
      scroll()
      expect(listCompact()).toBe(false)
   })

   it("restores them on an upward scroll", () => {
      phoneList()
      setScrollY(200)
      scroll()
      expect(listCompact()).toBe(true)
      setScrollY(120) // upward
      scroll()
      expect(listCompact()).toBe(false)
   })

   it("compacts the phone reader's controls under their own class", () => {
      setScrollY(120) // no srr-view-list: the reader is the surface
      scroll()
      expect(readerCompact()).toBe(true)
      expect(listCompact()).toBe(false)
   })

   it("leaves only the showing surface's class on the phone", () => {
      setScrollY(120)
      scroll()
      expect(readerCompact()).toBe(true)
      phoneList() // back to the list, scrolled down again
      setScrollY(240)
      scroll()
      expect(listCompact()).toBe(true)
      expect(readerCompact()).toBe(false)
   })

   it("restores the controls near the end of the page (under 80px left)", () => {
      setScrollHeight(2000)
      phoneList()
      setScrollY(1000) // 200px left to scroll, going down
      scroll()
      expect(listCompact()).toBe(true)
      setScrollY(1150) // 2000 - 1150 - 800 = 50px left, still going down
      scroll()
      expect(listCompact()).toBe(false)
      setScrollY(1200) // the very end
      scroll()
      expect(listCompact()).toBe(false)
   })

   it("moves nothing inline and stamps nothing on the bar, the end of the page included", () => {
      setScrollHeight(2000)
      for (const y of [300, 1170, 1200, 900]) {
         setScrollY(y)
         scroll()
         expect(toolbar.getAttribute("style")).toBeNull()
         expect(toolbar.className).toBe("srr-toolbar")
         expect(has("srr-toolbar-hidden")).toBe(false)
      }
   })

   // Under split the window scrolls the READER (the list pane is its own
   // scroller), whatever surface holds the keyboard.
   it("under split the window scroll compacts the reading column only", () => {
      document.body.classList.add("srr-split", "srr-view-list")
      setScrollY(120)
      scroll()
      expect(readerCompact()).toBe(true)
      expect(listCompact()).toBe(false)
   })

   // Spec §4: the compaction state is PER PANE, so a list-side reset under
   // split leaves the reading column's class — and its baseline — alone. (Since
   // the D97 addendum only the reading group compacts under split; the list
   // pane's own scroll compacts nothing.)
   it("under split a list-side reset leaves the reading column compact, its baseline unmoved", () => {
      document.body.classList.add("srr-split")
      setScrollY(300)
      scroll()
      expect(readerCompact()).toBe(true)
      setScrollY(350) // the article moved on; its scroll event is still queued
      g.resetScroll("list")
      expect(readerCompact()).toBe(true)
      expect(listCompact()).toBe(false)
      // The article's own baseline was not moved: its queued event still reads
      // as the downward scroll it was (a window rebase would read zero delta).
      scroll()
      expect(readerCompact()).toBe(true)
   })

   it("under split a reader-side reset restores the reading column and rebases it", () => {
      document.body.classList.add("srr-split")
      setScrollY(300)
      scroll()
      expect(readerCompact()).toBe(true)
      setScrollY(0) // the reader's landing at the top
      g.resetScroll("reader")
      expect(readerCompact()).toBe(false)
      scroll() // the landing's queued event reads no delta
      expect(readerCompact()).toBe(false)
   })

   it("below the breakpoint any reset is a full one: one window scroll serves both surfaces", () => {
      setScrollY(300)
      scroll() // the phone reader compacts
      document.body.classList.add("srr-list-compact") // as a list left it
      g.resetScroll("list")
      expect(listCompact()).toBe(false)
      expect(readerCompact()).toBe(false)
   })
})

// A collapsed control stays focusable (D97 follow-up), so the compaction that
// collapses one drops a MOUSE focus it holds — invisible, and a Space would
// press it unseen — and leaves a keyboard focus (:focus-visible, which brings
// the button back into the row) alone. jsdom does not track focus modality, so
// each case states it on the focused button's :focus-visible.
describe("compaction blurs a mouse-focused control it collapses", () => {
   // Which controls collapse is the real styles.css's word: its compact rule,
   // the one rule that sets the --srr-collapsed marker blurCollapsed reads.
   // jsdom's own :focus-visible is a heuristic a test cannot steer, so the rule
   // goes in without its :not(:focus-visible), and the modality stays each
   // case's, stated on the button (focusAs).
   let marker: HTMLStyleElement
   beforeEach(() => {
      const whole = document.createElement("style")
      whole.textContent = readFileSync(join(dirname(fileURLToPath(import.meta.url)), "..", "styles.css"), "utf8")
      document.head.appendChild(whole)
      const rules = [...(whole.sheet as CSSStyleSheet).cssRules].filter(
         (r): r is CSSStyleRule =>
            r instanceof CSSStyleRule && r.style.getPropertyValue("--srr-collapsed").trim() === "1",
      )
      whole.remove()
      expect(rules, "one compact rule carries the marker").toHaveLength(1)
      expect(rules[0].selectorText).toContain(":not(:focus-visible)")
      marker = document.createElement("style")
      marker.textContent = `${rules[0].selectorText.replaceAll(":not(:focus-visible)", "")} { --srr-collapsed: 1 }`
      document.head.appendChild(marker)
   })
   afterEach(() => marker.remove())
   const controls = () => {
      toolbar.innerHTML =
         `<span class="srr-tb-pane"><button class="srr-pane-toggle"></button><button class="srr-settings"></button></span>` +
         `<span class="srr-tb-reader"><button class="srr-back"></button><div class="srr-lane"><button class="srr-lane-name"></button></div>` +
         `<button class="srr-open-reader"></button><button class="srr-prev"></button><button class="srr-next"></button></span>`
   }
   // Focus `sel` as a mouse click (visible: false) or a key (true) would.
   const focusAs = (sel: string, visible: boolean): HTMLButtonElement => {
      const b = toolbar.querySelector<HTMLButtonElement>(sel)!
      const real = b.matches.bind(b)
      b.matches = (q: string) => (q === ":focus-visible" ? visible : real(q))
      b.focus()
      expect(document.activeElement).toBe(b)
      return b
   }
   const scrollDown = (y = 120) => {
      setScrollY(y)
      scroll()
   }

   it("the phone list's ···: a mouse focus goes as it collapses, a keyboard focus stays", () => {
      controls()
      document.body.classList.add("srr-view-list")
      focusAs(".srr-settings", false)
      scrollDown()
      expect(document.body.classList.contains("srr-list-compact")).toBe(true)
      expect(document.activeElement).toBe(document.body)
      setScrollY(0)
      g.resetScroll()
      const kb = focusAs(".srr-settings", true)
      scrollDown(240)
      expect(document.body.classList.contains("srr-list-compact")).toBe(true)
      expect(document.activeElement).toBe(kb)
   })

   it("the phone reader's back and ‹ lose a mouse focus as they collapse; Next and the lane, which stay, keep theirs", () => {
      controls()
      for (const [sel, kept] of [
         [".srr-back", false],
         [".srr-prev", false],
         [".srr-next", true],
         [".srr-lane-name", true],
      ] as const) {
         setScrollY(0)
         g.resetScroll()
         const b = focusAs(sel, false)
         scrollDown()
         expect(document.body.classList.contains("srr-reader-compact")).toBe(true)
         expect(document.activeElement, sel).toBe(kept ? b : document.body)
      }
   })

   it("under split the reading group's ‹ loses a mouse focus; the pane's row, which never collapses, keeps one", () => {
      controls()
      document.body.classList.add("srr-split", "srr-view-list")
      focusAs(".srr-prev", false)
      scrollDown() // the window scrolls the reading column under split
      expect(document.body.classList.contains("srr-reader-compact")).toBe(true)
      expect(document.activeElement).toBe(document.body)
      let y = 120
      for (const sel of [".srr-settings", ".srr-pane-toggle"]) {
         const b = focusAs(sel, false)
         y += 200
         scrollDown(y) // the reading column compacts on; the pane's row stays
         expect(document.body.classList.contains("srr-reader-compact")).toBe(true)
         expect(document.activeElement, sel).toBe(b)
      }
   })

   it("a scroll that leaves the controls full size blurs nothing", () => {
      controls()
      document.body.classList.add("srr-view-list")
      const b = focusAs(".srr-settings", false)
      scrollDown(40) // within the top 50px
      expect(document.body.classList.contains("srr-list-compact")).toBe(false)
      expect(document.activeElement).toBe(b)
   })
})

describe("resetScroll", () => {
   it("re-baselines so a programmatic jump reads no downward delta, and restores both surfaces' controls", () => {
      setScrollY(300)
      scroll() // the reader's controls compact
      expect(document.body.classList.contains("srr-reader-compact")).toBe(true)
      document.body.classList.add("srr-list-compact") // left by the phone list
      setScrollY(600) // the programmatic jump lands lower in the document
      g.resetScroll()
      expect(document.body.classList.contains("srr-reader-compact")).toBe(false)
      expect(document.body.classList.contains("srr-list-compact")).toBe(false)
      // The queued scroll event from the jump now reads zero delta → no re-compact.
      scroll()
      expect(document.body.classList.contains("srr-reader-compact")).toBe(false)
   })

   it("a jump on the phone list still restores its controls", () => {
      document.body.classList.add("srr-view-list")
      setScrollY(300)
      scroll()
      expect(document.body.classList.contains("srr-list-compact")).toBe(true)
      setScrollY(5000) // the list's anchor positioning
      g.resetScroll("list")
      expect(document.body.classList.contains("srr-list-compact")).toBe(false)
      scroll()
      expect(document.body.classList.contains("srr-list-compact")).toBe(false)
   })
})

// A compensation is no jump (D97 follow-up): the list's trim or prepend scrolls
// by exactly what moved above the viewport, so a steady scroll down a long list
// meets one on every page-in. rebaseScroll moves the baselines and no class, and
// a zero-delta scroll event (the compensation's own, queued) toggles nothing.
describe("rebaseScroll and the zero-delta event", () => {
   const has = (cls: string) => document.body.classList.contains(cls)

   it("keeps the phone list compact across a trim's compensation, its queued event and the next step down", () => {
      setScrollHeight(40000)
      document.body.classList.add("srr-view-list")
      setScrollY(5000)
      scroll()
      expect(has("srr-list-compact")).toBe(true)
      setScrollY(3300) // rows trimmed off the top, compensated upward
      g.rebaseScroll("list")
      expect(has("srr-list-compact")).toBe(true)
      scroll() // the compensation's queued event: zero delta from the rebased baseline
      expect(has("srr-list-compact")).toBe(true)
      setScrollY(3420) // the user's next step down
      scroll()
      expect(has("srr-list-compact")).toBe(true)
      setScrollY(3300) // …and a step up still restores
      scroll()
      expect(has("srr-list-compact")).toBe(false)
   })

   it("under split a list-side rebase keeps the reading column's class and baseline", () => {
      document.body.classList.add("srr-split")
      setScrollY(300)
      scroll()
      expect(has("srr-reader-compact")).toBe(true)
      setScrollY(350) // the article moved on; its scroll event is still queued
      g.rebaseScroll("list") // the pane's trim, compensated
      expect(has("srr-reader-compact")).toBe(true)
      scroll() // the article's baseline was not moved: still the downward scroll it was
      expect(has("srr-reader-compact")).toBe(true)
   })

   it("a zero-delta scroll event leaves the class as it is", () => {
      document.body.classList.add("srr-view-list")
      setScrollY(300)
      scroll()
      expect(has("srr-list-compact")).toBe(true)
      scroll() // y === last: no scroll
      expect(has("srr-list-compact")).toBe(true)
   })

   // The other-surface clear comes before the zero-delta skip: below the
   // breakpoint the class of the surface no longer shown never outlives a
   // switch, whatever the event's delta.
   it("on the phone a zero-delta event still clears the surface no longer shown", () => {
      setScrollY(300)
      scroll() // the phone reader compacts
      expect(has("srr-reader-compact")).toBe(true)
      document.body.classList.add("srr-view-list") // back to the list, at the same offset
      scroll()
      expect(has("srr-reader-compact")).toBe(false)
   })
})

// The touch handlers live on `document` (scroll is on `window`). They read only
// `.length` and `[i].clientX/clientY` off `touches`/`changedTouches`, so a bare
// Event with those props defined drives them; `cancelable:true` lets us read
// preventDefault back off `defaultPrevented`.
type Pt = { clientX: number; clientY: number }
// `target` matters only to the pull, whose eligibility test is "did this touch
// start inside the list container?"; the swipe/cycle cases dispatch on document
// as before (and are therefore never eligible).
function dispatchTouch(type: string, touches: Pt[], changed: Pt[] = touches, target: EventTarget = document): Event {
   const e = new Event(type, { bubbles: true, cancelable: true })
   Object.defineProperty(e, "touches", { value: touches, configurable: true })
   Object.defineProperty(e, "changedTouches", { value: changed, configurable: true })
   target.dispatchEvent(e)
   return e
}
const start = (touches: Pt[]) => dispatchTouch("touchstart", touches)
const moveTo = (touches: Pt[]) => dispatchTouch("touchmove", touches)
// touchend: still-down fingers in `touches`, lifted ones in `changedTouches`
// (the swipe delta reads changedTouches[0]).
const end = (remaining: Pt[], lifted: Pt[]) => dispatchTouch("touchend", remaining, lifted)

// RDR16: a seek control is a horizontal drag identical in shape to a reader
// page turn, and the document handlers above have no target filtering — an
// in-content scrubber sits INSIDE the pager's own surface, so without the guard
// scrubbing pages the article instead of seeking.
describe("scrubber gesture guard (RDR16)", () => {
   // A drag that WOULD page the reader if it weren't declined: horizontal, past
   // the axis slop, starting on `target`. (The move is what makes these cases
   // load-bearing — the pager engages on the first move past the slop, not on
   // the lift, so a start+end pair alone would pass with no guard at all.)
   const dragFrom = (target: EventTarget) => {
      dispatchTouch("touchstart", [{ clientX: 200, clientY: 300 }], undefined, target)
      moveTo([{ clientX: 100, clientY: 300 }]) // dx = -100
      end([], [{ clientX: 100, clientY: 300 }])
   }

   // DOCUMENTATION, not regression coverage, and labelled as such so nobody
   // reads it as the latter: the bar is a SIBLING of .srr-reader (here and in
   // production), so pagerStart's own surface containment test already declines
   // it — deleting onScrubber entirely leaves this green (verified). It records
   // that the bar is exempt; the in-content cases below are what actually pin
   // the guard, and the generic outside-the-surface case is in the pager block.
   it("a touchstart inside .srr-player declines the gesture outright", () => {
      dragFrom(document.querySelector(".srr-player")!)
      expect(pagerEngage).not.toHaveBeenCalled()
      expect(pagerEndFn).not.toHaveBeenCalled()
   })

   // The half that was missing. The guard used to be a stopPropagation listener
   // bound to `.srr-player`, and its comment claimed it covered in-content media
   // too — it could not, because sanitize.ts force-sets `controls` on content audio
   // (the #enclosure podcast case) and that element is in `.srr-content`, not in
   // the bar. Scrubbing a podcast inside the article navigated away from it.
   //
   // Native media controls are shadow DOM, so a touch on the scrubber retargets
   // to the <audio>/<video> host — which is exactly what these dispatch.
   for (const tag of ["audio", "video"]) {
      it(`a touchstart on an in-content <${tag}> scrubber does not page the reader`, () => {
         const content = document.createElement("div")
         content.className = "srr-content"
         const media = document.createElement(tag)
         content.appendChild(media)
         // Mounted INSIDE the reader, where `.srr-content` really lives: that is
         // what puts it in the pager's surface and makes onScrubber the only
         // thing standing between a scrub and a page turn.
         readerEl.appendChild(content)

         dragFrom(media)
         expect(pagerEngage).not.toHaveBeenCalled()
         expect(pagerEndFn).not.toHaveBeenCalled()
      })
   }

   it("an identical drag starting outside any scrubber still pages", () => {
      dragFrom(document.querySelector(".srr-reader-p")!)
      expect(pagerEngage).toHaveBeenCalledWith("next")
      expect(pagerEndFn).toHaveBeenCalledTimes(1)
   })
})

describe("two-finger vertical cycle", () => {
   // centroid y=300, inter-finger distance=100
   const twoStart = () =>
      start([
         { clientX: 100, clientY: 300 },
         { clientX: 200, clientY: 300 },
      ])

   it("an upward two-finger pan cycles to the previous lane and blocks native scroll", () => {
      twoStart()
      const m = moveTo([
         { clientX: 100, clientY: 240 },
         { clientX: 200, clientY: 240 },
      ]) // centroid ↑ to 240, distance unchanged → dy = -60
      expect(m.defaultPrevented).toBe(true) // a claimed pan preventDefaults
      end(
         [],
         [
            { clientX: 100, clientY: 240 },
            { clientX: 200, clientY: 240 },
         ],
      )
      expect(onCycle).toHaveBeenCalledTimes(1)
      expect(onCycle).toHaveBeenCalledWith(-1)
   })

   it("a downward two-finger pan cycles to the next lane", () => {
      twoStart()
      moveTo([
         { clientX: 100, clientY: 372 },
         { clientX: 200, clientY: 372 },
      ]) // dy = +72
      end(
         [],
         [
            { clientX: 100, clientY: 372 },
            { clientX: 200, clientY: 372 },
         ],
      )
      expect(onCycle).toHaveBeenCalledTimes(1)
      expect(onCycle).toHaveBeenCalledWith(1)
   })

   it("ignores a sub-threshold two-finger pan (<50px)", () => {
      twoStart()
      moveTo([
         { clientX: 100, clientY: 270 },
         { clientX: 200, clientY: 270 },
      ]) // dy = -30
      end(
         [],
         [
            { clientX: 100, clientY: 270 },
            { clientX: 200, clientY: 270 },
         ],
      )
      expect(onCycle).not.toHaveBeenCalled()
   })

   it("treats a distance change as a pinch-zoom: no cycle, native zoom left alone", () => {
      twoStart()
      const m = moveTo([
         { clientX: 60, clientY: 300 },
         { clientX: 280, clientY: 300 },
      ]) // distance 100 → 220, Δ=120 > 25 → pinch
      expect(m.defaultPrevented).toBe(false) // must NOT block the browser's zoom
      end(
         [],
         [
            { clientX: 60, clientY: 300 },
            { clientX: 280, clientY: 300 },
         ],
      )
      expect(onCycle).not.toHaveBeenCalled()
   })

   // The a11y regression net (v4.15's open finding): cancelling the FIRST
   // two-finger touchmove suppresses the browser's native scroll/zoom for the
   // WHOLE gesture — so a machine that preventDefaults before it knows what
   // the gesture is kills native pinch-zoom app-wide, and the old
   // "stop claiming once the distance shifts" release never actually released
   // anything. The claim must wait for the first DOMINANT move (the
   // single-finger machines' engage rule); these three cases pin it from both
   // sides.
   it("never cancels an ambiguous early move — the browser's zoom must stay reachable", () => {
      twoStart()
      // 4px of distance drift vs 3px of centroid drift: nothing has said
      // anything yet, and a machine that claims here claims every pinch's
      // opening moves too.
      const m1 = moveTo([
         { clientX: 98, clientY: 303 },
         { clientX: 202, clientY: 303 },
      ])
      expect(m1.defaultPrevented).toBe(false)
      const m2 = moveTo([
         { clientX: 60, clientY: 305 },
         { clientX: 240, clientY: 305 },
      ]) // now clearly a pinch: distance 100 → 180
      expect(m2.defaultPrevented).toBe(false)
      end(
         [],
         [
            { clientX: 60, clientY: 305 },
            { clientX: 240, clientY: 305 },
         ],
      )
      expect(onCycle).not.toHaveBeenCalled()
   })

   it("an anchored-thumb pinch (one finger still) is distance-dominant: a pinch, never a cycle", () => {
      twoStart()
      // Only the right finger moves, out and slightly down: the inter-finger
      // distance grows faster than the centroid drifts, which is a pinch's
      // signature however slowly it starts. A flat distance threshold reads
      // this first move as "not a pinch yet" and cancels it — the dominance
      // test recognizes it immediately.
      const m1 = moveTo([
         { clientX: 100, clientY: 300 },
         { clientX: 215, clientY: 310 },
      ]) // Δdist ≈ 15 vs centroid dy = 5 — distance-dominant
      expect(m1.defaultPrevented).toBe(false)
      const m2 = moveTo([
         { clientX: 100, clientY: 300 },
         { clientX: 240, clientY: 330 },
      ])
      expect(m2.defaultPrevented).toBe(false)
      end(
         [],
         [
            { clientX: 100, clientY: 300 },
            { clientX: 240, clientY: 330 },
         ],
      )
      expect(onCycle).not.toHaveBeenCalled()
   })

   it("a claimed pan is a cycle for the gesture's life: late finger convergence can't unclaim it", () => {
      twoStart()
      moveTo([
         { clientX: 100, clientY: 240 },
         { clientX: 200, clientY: 240 },
      ]) // parallel, dy = -60 → claimed
      // The fingers drift 40px together while the pan continues. On a claimed
      // gesture that is wobble, not a pinch — the browser can't zoom it anyway
      // (the claim cancelled its first move), so flipping to "pinch" here only
      // swallows the cycle the pan already earned.
      moveTo([
         { clientX: 110, clientY: 230 },
         { clientX: 170, clientY: 230 },
      ]) // dy = -70, distance 100 → 60
      end(
         [],
         [
            { clientX: 110, clientY: 230 },
            { clientX: 170, clientY: 230 },
         ],
      )
      expect(onCycle).toHaveBeenCalledTimes(1)
      expect(onCycle).toHaveBeenCalledWith(-1)
   })

   it("does not fire a stale cycle when one finger lifts before the other", () => {
      twoStart()
      // The pan MUST travel past the 50px cycle threshold first: with a
      // motionless gesture twoFingerDy stays 0 and the second lift could not
      // cycle whether the re-seed happened or not, which is exactly what made
      // an earlier cut of this case vacuous.
      moveTo([
         { clientX: 100, clientY: 372 },
         { clientX: 200, clientY: 372 },
      ]) // dy = +72, a pan that WOULD cycle if the second lift settled it
      // one finger lifts, one remains at x=100 → re-seeded as a fresh single
      // gesture, so the second lift is not read as the two-finger pan's end.
      end([{ clientX: 100, clientY: 372 }], [{ clientX: 200, clientY: 372 }])
      end([], [{ clientX: 200, clientY: 372 }])
      expect(onCycle).not.toHaveBeenCalled() // no stale cycle off the two-finger dy
   })

   // Spec §3.3: the two-finger cycle never starts on a capsule (the lane
   // capsule's swipe is its own). The same pan as the cycling case above, with
   // a finger on a capsule: the landing one (the event's target) or the one
   // already down (its Touch's target).
   it("a two-finger pan with a finger on a capsule is not a cycle", () => {
      const capsule = document.createElement("button")
      capsule.className = "srr-lane-name"
      toolbar.append(capsule)
      const from = [
         { clientX: 100, clientY: 300 },
         { clientX: 200, clientY: 300 },
      ]
      const to = [
         { clientX: 100, clientY: 240 },
         { clientX: 200, clientY: 240 },
      ]
      const pans: Array<[Pt[], EventTarget]> = [
         [from, capsule],
         [[{ ...from[0], target: capsule } as Pt, from[1]], document],
      ]
      for (const [touches, target] of pans) {
         dispatchTouch("touchstart", touches, touches, target)
         expect(moveTo(to).defaultPrevented, "the browser keeps the pan").toBe(false)
         end([], to)
         expect(onCycle).not.toHaveBeenCalled()
      }
      // The control: the same pan off the capsules cycles.
      twoStart()
      moveTo(to)
      end([], to)
      expect(onCycle).toHaveBeenCalledExactlyOnceWith(-1)
   })
})

// Pull to refresh: a one-finger downward drag that STARTS inside the list
// container while the document is at the top. Everything here is the same
// synthesized-Event machinery as above, with the touch dispatched on the list
// element so `e.target` is inside the registered surface.
describe("pull to refresh", () => {
   const badge = () => document.querySelector<HTMLElement>(".srr-pull")
   const on = (el: EventTarget) => ({
      start: (y: number, x = 150) => dispatchTouch("touchstart", [{ clientX: x, clientY: y }], undefined, el),
      move: (y: number, x = 150) => dispatchTouch("touchmove", [{ clientX: x, clientY: y }], undefined, el),
      end: (y: number, x = 150) => dispatchTouch("touchend", [], [{ clientX: x, clientY: y }], el),
   })
   // The gesture as the finger performs it: down past the 72px trigger, release.
   const fullPull = (el: EventTarget = listEl) => {
      const t = on(el)
      t.start(100)
      t.move(120) // engages (past the 8px slop), still short of the trigger
      t.move(200) // 100px of travel → armed
      t.end(200)
   }

   it("runs one refresh cycle when the pull passes the threshold", () => {
      fullPull()
      expect(pullRun).toHaveBeenCalledTimes(1)
   })

   it("does nothing when the pull stops short of the threshold", () => {
      const t = on(listEl)
      t.start(100)
      t.move(140) // 40px — engaged, but never armed
      t.end(140)
      expect(pullRun).not.toHaveBeenCalled()
   })

   it("claims the gesture from the browser once engaged (no native pull-to-reload)", () => {
      const t = on(listEl)
      t.start(100)
      const m = t.move(200)
      expect(m.defaultPrevented).toBe(true)
   })

   it("stays out of an ordinary scroll: no preventDefault before it engages", () => {
      const t = on(listEl)
      t.start(100)
      const m = t.move(96) // 4px, inside the slop
      expect(m.defaultPrevented).toBe(false)
   })

   it("is inert away from the top of the list (that drag is a scroll)", () => {
      setScrollY(300)
      fullPull()
      expect(pullRun).not.toHaveBeenCalled()
      expect(badge()).toBeNull() // the affordance never even builds
   })

   it("is inert while the reader is up (the list container is hidden)", () => {
      listEl.hidden = true
      fullPull()
      expect(pullRun).not.toHaveBeenCalled()
   })

   it("is inert under an overlay — a touch starting outside the list surface", () => {
      // The filter picker and the image lightbox are separate elements laid OVER
      // the list; a touch inside one is not inside the registered surface, which
      // is how the pull honours the same exclusion as picker/lightbox.isOpen().
      const overlay = document.createElement("div")
      overlay.className = "srr-picker"
      document.body.appendChild(overlay)
      fullPull(overlay)
      expect(pullRun).not.toHaveBeenCalled()
   })

   // The PAGER half of this lock is not assertable from the list surface: the
   // reader is a sibling of the list, so pagerEligible is false from pagerStart
   // however the pull behaves — an `expect(pagerEndFn).not.toHaveBeenCalled()`
   // here passed even with touchend's consume checks removed outright
   // (verified), i.e. it read as coverage while testing nothing. What IS
   // load-bearing is the half below: a horizontal delta at the LIFT cannot take
   // the gesture back from a pull that already engaged.
   it("axis lock: a horizontal delta at the lift can't take an engaged pull away", () => {
      const t = on(listEl)
      t.start(100)
      t.move(200) // vertical: the pull takes the gesture
      t.end(200, 280) // dx=+130 > |dy|=100 — horizontal at the lift, but for the lock
      expect(pullRun).toHaveBeenCalledTimes(1)
   })

   it("axis lock: a horizontal drag vetoes the pull for good, even if it later drifts down", () => {
      const t = on(listEl)
      t.start(100)
      t.move(104, 230) // dx=80 dominates → the horizontal axis owns it from here
      t.move(220, 230) // a later downward drift must not start a pull
      t.end(110, 240) // dx=+90, |dy|=10
      expect(pullRun).not.toHaveBeenCalled()
   })

   it("a second finger hands the gesture to the two-finger machine", () => {
      const t = on(listEl)
      t.start(100)
      t.move(200) // armed
      start([
         { clientX: 100, clientY: 300 },
         { clientX: 200, clientY: 300 },
      ])
      end(
         [],
         [
            { clientX: 100, clientY: 300 },
            { clientX: 200, clientY: 300 },
         ],
      )
      expect(pullRun).not.toHaveBeenCalled()
   })

   it("touchcancel drops an engaged pull", () => {
      const t = on(listEl)
      t.start(100)
      t.move(200)
      dispatchTouch("touchcancel", [])
      t.end(200)
      expect(pullRun).not.toHaveBeenCalled()
   })

   it("re-anchors so a long scroll up doesn't arrive at the top pre-armed", () => {
      const t = on(listEl)
      setScrollY(400)
      t.start(600)
      t.move(400) // still scrolled: re-anchors, no pull
      setScrollY(0) // the list has reached its top mid-gesture
      t.move(420) // only 20px of travel counts from here
      t.end(420)
      expect(pullRun).not.toHaveBeenCalled()
   })

   it("arms, spins, then clears the affordance across the cycle", async () => {
      vi.useFakeTimers()
      try {
         let finish!: () => void
         pullRun.mockImplementation(() => new Promise<void>((r) => (finish = r)))
         const t = on(listEl)
         t.start(100)
         t.move(140)
         expect(badge()!.classList.contains("srr-pull-armed")).toBe(false)
         t.move(200)
         expect(badge()!.classList.contains("srr-pull-armed")).toBe(true)
         t.end(200)
         expect(badge()!.classList.contains("srr-pull-busy")).toBe(true)
         finish()
         // The cycle answers instantly here; the affordance still holds for its
         // minimum visible beat, then parks back off-screen.
         await vi.advanceTimersByTimeAsync(500)
         expect(badge()!.classList.contains("srr-pull-busy")).toBe(false)
         expect(badge()!.style.transform).toBe("")
      } finally {
         vi.useRealTimers()
      }
   })

   // Material's badge turns its arrow WITH the pull (Gmail's), not only at the
   // trigger: the progress is written as a custom property the stylesheet maps
   // to the rotation, so the flip the armed class makes is the end of a turn
   // the finger watched happen.
   it("writes the pull's progress for the arrow to turn with", () => {
      const t = on(listEl)
      t.start(100)
      t.move(136) // 36px: half the 72px trigger
      expect(badge()!.style.getPropertyValue("--pull")).toBe("0.5")
      t.move(300) // well past: capped at 1
      expect(badge()!.style.getPropertyValue("--pull")).toBe("1")
      t.end(300)
      expect(badge()!.style.getPropertyValue("--pull")).toBe("") // cleared with the rest
   })

   it("does not stack a second cycle while one is still running", async () => {
      vi.useFakeTimers()
      try {
         pullRun.mockImplementation(() => new Promise<void>(() => {})) // never settles
         fullPull()
         fullPull()
         expect(pullRun).toHaveBeenCalledTimes(1)
      } finally {
         vi.useRealTimers()
      }
   })
})

// Row swipe actions (RDR14): a one-finger HORIZONTAL drag that starts on a row
// of the registered surface. The mirror image of the pull above, so the cases
// mirror it too — commit, sub-threshold, the three faces of the axis lock, and
// every way a gesture can be taken away mid-drag.
describe("row swipe actions", () => {
   // The pager's fake clock: the machine measures a last-segment velocity, and a
   // synchronous dispatch would make every move an instantaneous flick. Each
   // move carries `ms` of elapsed time, one frame by default.
   beforeEach(() => {
      vi.useFakeTimers({ toFake: ["performance", "setTimeout", "clearTimeout"] })
   })
   afterEach(() => {
      vi.useRealTimers()
   })
   // A drag from (x0, y0) to (x1, y1) in one move, dispatched on `target` so the
   // spec's row resolution sees it.
   const on = (target: EventTarget = rowA) => ({
      start: (x: number, y = 300) => dispatchTouch("touchstart", [{ clientX: x, clientY: y }], undefined, target),
      move: (x: number, y = 300, ms = 16) => {
         vi.advanceTimersByTime(ms)
         return dispatchTouch("touchmove", [{ clientX: x, clientY: y }], undefined, target)
      },
      end: (x: number, y = 300) => dispatchTouch("touchend", [], [{ clientX: x, clientY: y }], target),
   })
   // Released after a considered drag — the gesture as a thumb performs it: the
   // last segment is slow (300ms), so only the DISTANCE decides the commit.
   const swipe = (dx: number, target: EventTarget = rowA) => {
      const t = on(target)
      t.start(200)
      t.move(200 + Math.sign(dx) * 20) // engaged (past the slop), short of the trigger
      t.move(200 + dx, 300, 300)
      t.end(200 + dx)
   }

   it("a left swipe past the trigger commits with dir -1", () => {
      swipe(-(ROW_SWIPE_TRIGGER + 20))
      expect(rowAct).toHaveBeenCalledTimes(1)
      expect(rowAct).toHaveBeenCalledWith(rowA, -1)
   })

   it("a right swipe past the trigger commits with dir +1", () => {
      swipe(ROW_SWIPE_TRIGGER + 20)
      expect(rowAct).toHaveBeenCalledWith(rowA, 1)
   })

   // Gmail's rule: the trigger is a share of the ROW'S width, not a fixed
   // distance, so a wide phone asks for the same proportion of travel as a
   // narrow one — the 64px is only a floor for a surface too narrow to measure.
   it("the trigger scales with the surface: 35% of its width once that beats the floor", () => {
      Object.defineProperty(listEl, "clientWidth", { value: 400, configurable: true })
      const trigger = ROW_SWIPE_FRACTION * 400 // 140
      expect(trigger).toBeGreaterThan(ROW_SWIPE_TRIGGER)
      swipe(-(trigger - 10))
      expect(rowAct).toHaveBeenLastCalledWith(rowA, 0) // short of 140: retracted
      swipe(-(trigger + 10))
      expect(rowAct).toHaveBeenLastCalledWith(rowA, -1)
   })

   it("reports armed against the width-scaled trigger, not the floor", () => {
      Object.defineProperty(listEl, "clientWidth", { value: 400, configurable: true })
      const t = on()
      t.start(200)
      t.move(200 - (ROW_SWIPE_TRIGGER + 10)) // past the floor, short of 140
      expect(rowMove).toHaveBeenLastCalledWith(rowA, -(ROW_SWIPE_TRIGGER + 10), false)
      t.move(200 - 141)
      expect(rowMove).toHaveBeenLastCalledWith(rowA, -141, true)
   })

   // ...or a flick: a fast last segment commits short of the distance, as the
   // pager's does — a thumb that flings a row across has said what it wants.
   it("a flick commits short of the trigger", () => {
      const t = on()
      t.start(200)
      t.move(180)
      t.move(150) // 30px in 16ms ≈ 1.9 px/ms, |dx| = 50 < 64
      t.end(150)
      expect(rowAct).toHaveBeenLastCalledWith(rowA, -1)
   })

   it("a fast drag that stops before the lift is a considered release, not a flick", () => {
      const t = on()
      t.start(200)
      t.move(150) // fast...
      t.move(149, 300, 300) // ...then held still: the last segment is slow
      t.end(149)
      expect(rowAct).toHaveBeenLastCalledWith(rowA, 0)
   })

   it("a flick back toward the origin commits nothing: the fling must point the drag's way", () => {
      const t = on()
      t.start(200)
      t.move(140, 300, 300) // out past the floor, slowly
      t.move(170) // then flung back: |dx| = 30, velocity against the drag
      t.end(170)
      expect(rowAct).toHaveBeenLastCalledWith(rowA, 0)
   })

   it("retracts without committing when the swipe stops short of the trigger", () => {
      const t = on()
      t.start(200)
      t.move(240, 300, 300) // engaged, never armed — and slow, so no flick either
      t.end(240)
      expect(rowAct).toHaveBeenCalledWith(rowA, 0)
   })

   it("reports live progress and flips to armed at the trigger", () => {
      const t = on()
      t.start(200)
      t.move(230)
      expect(rowMove).toHaveBeenLastCalledWith(rowA, 30, false)
      t.move(200 + ROW_SWIPE_TRIGGER)
      expect(rowMove).toHaveBeenLastCalledWith(rowA, ROW_SWIPE_TRIGGER, true)
   })

   it("claims the gesture from the scroll once engaged", () => {
      const t = on()
      t.start(200)
      const m = t.move(240)
      expect(m.defaultPrevented).toBe(true)
   })

   it("stays out of an ordinary scroll: no preventDefault inside the slop", () => {
      const t = on()
      t.start(200)
      const m = t.move(204) // 4px, inside the shared axis slop
      expect(m.defaultPrevented).toBe(false)
      expect(rowMove).not.toHaveBeenCalled()
   })

   it("axis lock: a vertical-dominant drag never becomes a row swipe (the pull takes it)", () => {
      const t = on()
      t.start(200, 100)
      t.move(210, 200) // dy=100 dominates dx=10 → the row is vetoed for good
      t.move(320, 210) // a later horizontal drift must not revive it
      t.end(320, 210)
      expect(rowMove).not.toHaveBeenCalled()
      expect(rowAct).not.toHaveBeenCalled()
      expect(pullRun).toHaveBeenCalledTimes(1) // the same gesture WAS a pull
   })

   // Same note as the pull's lift case: the reader surface is unreachable from a
   // list row (the two containers are mutually exclusive siblings), so asserting
   // the pager stayed out of it would test nothing here. The row half is what
   // there is to pin — over a drag long enough to be the pager's own shape.
   it("axis lock: a long, pager-shaped horizontal drag still commits to the row", () => {
      swipe(-(ROW_SWIPE_TRIGGER + 60))
      expect(rowAct).toHaveBeenCalledWith(rowA, -1)
   })

   it("axis lock: an engaged row swipe never becomes a pull, even drifting down", () => {
      const t = on()
      t.start(200, 100)
      t.move(280, 104) // horizontal: the row owns it
      t.move(280, 260) // a later downward drift must not start a pull
      t.end(280, 260)
      expect(pullRun).not.toHaveBeenCalled()
      expect(rowAct).toHaveBeenCalledWith(rowA, 1)
   })

   it("is inert on a touch that starts off a row (the surface's own chrome)", () => {
      swipe(-(ROW_SWIPE_TRIGGER + 20), listEl) // the container, not a row
      expect(rowMove).not.toHaveBeenCalled()
      expect(rowAct).not.toHaveBeenCalled()
   })

   it("is inert while the reader is up (the list container is hidden)", () => {
      listEl.hidden = true
      swipe(-(ROW_SWIPE_TRIGGER + 20))
      expect(rowAct).not.toHaveBeenCalled()
   })

   it("is inert under an overlay — a touch starting outside the list surface", () => {
      // Same one-test gating as the pull: the picker and the lightbox are laid
      // OVER the list, so their rows-shaped content is not inside the surface.
      const overlay = document.createElement("div")
      overlay.className = "srr-picker"
      overlay.innerHTML = '<a class="srr-row"></a>'
      document.body.appendChild(overlay)
      swipe(-(ROW_SWIPE_TRIGGER + 20), overlay.querySelector("a")!)
      expect(rowAct).not.toHaveBeenCalled()
   })

   it("touchcancel retracts an engaged swipe and leaves the lift inert", () => {
      const t = on()
      t.start(200)
      t.move(280) // armed
      dispatchTouch("touchcancel", [])
      expect(rowAct).toHaveBeenCalledWith(rowA, 0) // retracted, not committed
      t.end(280)
      expect(rowAct).toHaveBeenCalledTimes(1)
   })

   it("a second finger hands the gesture to the two-finger machine", () => {
      const t = on()
      t.start(200)
      t.move(280) // armed
      start([
         { clientX: 100, clientY: 300 },
         { clientX: 200, clientY: 300 },
      ])
      expect(rowAct).toHaveBeenCalledWith(rowA, 0) // retracted when the finger landed
      end(
         [],
         [
            { clientX: 100, clientY: 300 },
            { clientX: 200, clientY: 300 },
         ],
      )
      expect(rowAct).toHaveBeenCalledTimes(1)
   })

   // touchstart's 3+-finger branch (mode = "none" plus the three cancels) lost
   // its only cover when the one-finger-swipe describe was deleted. This is the
   // two-finger case above pointed at that branch: it fails if the branch stops
   // retracting (rowAct never called with 0) AND if it stops parking the mode
   // (the lift would then commit the swipe as -1, a second rowAct call).
   it("a third finger drops the gesture entirely", () => {
      const t = on()
      t.start(200)
      t.move(280) // engaged
      start([
         { clientX: 100, clientY: 300 },
         { clientX: 200, clientY: 300 },
         { clientX: 300, clientY: 300 },
      ])
      expect(rowAct).toHaveBeenCalledWith(rowA, 0) // retracted when the third finger landed
      t.end(280)
      expect(rowAct).toHaveBeenCalledTimes(1) // and the lift commits nothing
   })

   it("re-registration retracts an engaged swipe (the rows it tracked are gone)", () => {
      const t = on()
      t.start(200)
      t.move(280)
      setRowSwipe(listEl, { row: () => null, move: rowMove, end: rowAct })
      expect(rowAct).toHaveBeenCalledWith(rowA, 0)
      t.end(280)
      expect(rowAct).toHaveBeenCalledTimes(1)
   })
})

describe("reader pager (geometry)", () => {
   const inReader = () => document.querySelector(".srr-reader-p")!
   const pStart = (x: number, y: number) =>
      dispatchTouch("touchstart", [{ clientX: x, clientY: y }], undefined, inReader())
   const pMove = (x: number, y: number, ms = 16) => {
      vi.advanceTimersByTime(ms)
      return moveTo([{ clientX: x, clientY: y }])
   }
   const pEnd = (x: number, y: number) => end([], [{ clientX: x, clientY: y }])

   beforeEach(() => {
      vi.useFakeTimers({ toFake: ["performance", "setTimeout", "clearTimeout"] })
   })
   afterEach(() => {
      vi.useRealTimers()
   })

   it("engages past the slop, reports the side, tracks moves, and owns the scroll", () => {
      pStart(200, 300)
      const e = pMove(150, 300) // dx=-50: leftward = next
      expect(pagerEngage).toHaveBeenCalledWith("next")
      expect(pagerMoveFn).toHaveBeenCalledWith(-50)
      expect(e.defaultPrevented).toBe(true)
      pMove(120, 300)
      expect(pagerMoveFn).toHaveBeenLastCalledWith(-80)
   })

   it("a rightward drag engages as prev", () => {
      pStart(100, 300)
      pMove(160, 300)
      expect(pagerEngage).toHaveBeenCalledWith("prev")
   })

   it("stays out of an ordinary scroll: no preventDefault inside the slop", () => {
      pStart(200, 300)
      const e = pMove(204, 300) // 4px, inside the shared axis slop
      expect(e.defaultPrevented).toBe(false)
      expect(pagerEngage).not.toHaveBeenCalled()
      expect(pagerMoveFn).not.toHaveBeenCalled()
   })

   it("a vertical-dominant move vetoes the pager for the gesture's life", () => {
      pStart(200, 300)
      pMove(205, 400) // dy dominant
      pMove(80, 400) // now horizontal — too late
      expect(pagerEngage).not.toHaveBeenCalled()
      expect(pagerMoveFn).not.toHaveBeenCalled()
   })

   it("commits at 20% of the surface width, not 25%", () => {
      // jsdom: surface clientWidth is 0, so the machine falls back to
      // window.innerWidth (1024 default) — 20% is 204.8px, 25% was 256px. The
      // release below sits BETWEEN them, so this case is what discriminates the
      // two fractions; the slow last segment keeps the flick path out of it.
      pStart(500, 300)
      pMove(460, 300, 100)
      pMove(380, 300, 100)
      pMove(285, 300, 100)
      pMove(280, 300, 100) // last segment 5px/100ms = 0.05 px/ms — no flick
      pEnd(280, 300) // dx=-220
      expect(pagerEndFn).toHaveBeenCalledWith(-220, true, expect.any(Number))
   })

   it("short of the threshold and slow: no commit", () => {
      pStart(500, 300)
      pMove(450, 300, 100)
      pMove(400, 300, 100) // 50px per 100ms = 0.5... keep below: see next move
      pMove(390, 300, 100) // last segment 10px/100ms = 0.1 px/ms
      pEnd(390, 300) // dx=-110 < 204.8, vx 0.1 < 0.5
      expect(pagerEndFn).toHaveBeenCalledWith(-110, false, expect.any(Number))
   })

   it("a flick commits below the distance threshold", () => {
      pStart(500, 300)
      pMove(470, 300, 16)
      pMove(420, 300, 16) // last segment 50px/16ms ≈ 3.1 px/ms
      pEnd(420, 300) // dx=-80 < 204.8 but flicked
      expect(pagerEndFn).toHaveBeenCalledWith(-80, true, expect.any(Number))
   })

   it("resist mode never commits, whatever the distance", () => {
      pagerEngage.mockReturnValue("resist")
      pStart(500, 300)
      for (const x of [400, 200, 60]) pMove(x, 300)
      pEnd(60, 300) // dx=-440
      expect(pagerEndFn).toHaveBeenCalledWith(-440, false, expect.any(Number))
   })

   it("a surface that keeps declining gets no moves and no end", () => {
      pagerEngage.mockReturnValue("skip")
      pStart(500, 300)
      pMove(400, 300)
      pMove(300, 300)
      pEnd(300, 300)
      expect(pagerMoveFn).not.toHaveBeenCalled()
      expect(pagerEndFn).not.toHaveBeenCalled()
   })

   it("skip is a decline-for-now: the drag engages the moment the surface frees up", () => {
      // The surface answers "skip" while a prior commit is mid-flight — and the
      // pager fast-forwards that commit the moment a new drag asks (pager.ts
      // engage). Killing the whole gesture on the first ask would eat exactly
      // the follow-up flick that fast-forward exists to serve, so the decline
      // holds for ONE move and the next one asks again.
      pagerEngage.mockReturnValueOnce("skip")
      pStart(500, 300)
      pMove(400, 300) // asked, declined — the gesture stays alive
      expect(pagerMoveFn).not.toHaveBeenCalled()
      pMove(300, 300) // the commit rested in between; asked again, claimed
      expect(pagerEngage).toHaveBeenCalledTimes(2)
      expect(pagerMoveFn).toHaveBeenCalledWith(-200)
      pMove(280, 300)
      pEnd(280, 300) // dx=-220, past 20% of 1024
      expect(pagerEndFn).toHaveBeenCalledWith(-220, true, expect.any(Number))
   })

   it("a second finger cancels an engaged drag", () => {
      pStart(300, 300)
      pMove(240, 300)
      dispatchTouch("touchstart", [
         { clientX: 240, clientY: 300 },
         { clientX: 400, clientY: 300 },
      ])
      expect(pagerCancelFn).toHaveBeenCalledTimes(1)
   })

   // The pager's half of that same 3+-finger branch — the cancel added for this
   // machine, which the row case above cannot speak for.
   it("a third finger cancels an engaged drag", () => {
      pStart(300, 300)
      pMove(240, 300)
      dispatchTouch("touchstart", [
         { clientX: 240, clientY: 300 },
         { clientX: 400, clientY: 300 },
         { clientX: 500, clientY: 300 },
      ])
      expect(pagerCancelFn).toHaveBeenCalledTimes(1)
   })

   it("touchcancel cancels an engaged drag", () => {
      pStart(300, 300)
      pMove(240, 300)
      dispatchTouch("touchcancel", [])
      expect(pagerCancelFn).toHaveBeenCalledTimes(1)
   })

   // The two-finger→one-finger re-seed, the pager's half of the case the pull
   // and the cycle each own above. It is deliberately dispatched ON the reader,
   // so containment is NOT what declines it: the touchend branch re-seeds the
   // surviving finger with a NULL target, and that is the whole reason a gesture
   // that began with two fingers can never become a page turn. Without it a
   // finger left over from a pinch-zoom would engage on its next move and page
   // the article out from under the zoom.
   it("a gesture that began with two fingers never becomes a pager drag", () => {
      dispatchTouch(
         "touchstart",
         [
            { clientX: 300, clientY: 300 },
            { clientX: 400, clientY: 300 },
         ],
         undefined,
         inReader(),
      )
      // One lifts, one stays down at x=300 → re-seeded as a fresh single gesture.
      // Dispatched on the reader too (not the `end` helper's document default),
      // so `e.target` IS inside the surface: the explicit null is then the only
      // thing declining, and swapping it for `e.target` fails this case.
      dispatchTouch("touchend", [{ clientX: 300, clientY: 300 }], [{ clientX: 400, clientY: 300 }], inReader())
      pMove(120, 300) // a drag that engages on its own from a real single start
      expect(pagerEngage).not.toHaveBeenCalled()
      expect(pagerMoveFn).not.toHaveBeenCalled()
   })

   it("a touch starting OUTSIDE the surface never engages (overlays are inert structurally)", () => {
      const overlay = document.createElement("div")
      document.body.appendChild(overlay)
      dispatchTouch("touchstart", [{ clientX: 500, clientY: 300 }], undefined, overlay)
      pMove(100, 300)
      pEnd(100, 300)
      expect(pagerEngage).not.toHaveBeenCalled()
   })

   // While a commit is in flight the surface is parked off-screen under the
   // preview cover, which is inert and pointer-events: none — so a touch that
   // starts then targets what lies BENEATH the cover (the surface's parent),
   // never the surface. The surface names that stand-in, and the touch stays
   // eligible so the skip → retry path above can serve it; without this the
   // whole gesture died at touchstart and the fast-forward was unreachable
   // exactly when a fast follow-up swipe needed it.
   it("a touch on the surface's stand-in stays eligible while a commit is in flight", () => {
      pagerStandsIn.mockReturnValue(true)
      pagerEngage.mockReturnValueOnce("skip")
      dispatchTouch("touchstart", [{ clientX: 500, clientY: 300 }], undefined, document.body)
      expect(pagerStandsIn).toHaveBeenCalledWith(document.body)
      pMove(400, 300) // asked, declined — the gesture stays alive
      expect(pagerMoveFn).not.toHaveBeenCalled()
      pMove(300, 300) // the commit rested in between; asked again, claimed
      expect(pagerEngage).toHaveBeenCalledTimes(2)
      expect(pagerMoveFn).toHaveBeenCalledWith(-200)
   })

   it("the stand-in is asked, and declines, for an ordinary touch outside the surface", () => {
      const overlay = document.createElement("div")
      document.body.appendChild(overlay)
      dispatchTouch("touchstart", [{ clientX: 500, clientY: 300 }], undefined, overlay)
      pMove(100, 300)
      expect(pagerStandsIn).toHaveBeenCalledWith(overlay)
      expect(pagerEngage).not.toHaveBeenCalled()
   })

   it("a stand-in touch still obeys the vertical veto", () => {
      pagerStandsIn.mockReturnValue(true)
      dispatchTouch("touchstart", [{ clientX: 200, clientY: 300 }], undefined, document.body)
      pMove(205, 400) // dy dominant
      pMove(80, 400)
      expect(pagerEngage).not.toHaveBeenCalled()
   })

   it("a hidden surface never engages (the reader behind the list)", () => {
      readerEl.hidden = true
      pStart(500, 300)
      pMove(100, 300)
      expect(pagerEngage).not.toHaveBeenCalled()
   })

   it("a touch inside a horizontally scrollable element is that element's scroll", () => {
      const pre = document.createElement("pre")
      readerEl.appendChild(pre)
      Object.defineProperty(pre, "scrollWidth", { value: 900, configurable: true })
      Object.defineProperty(pre, "clientWidth", { value: 300, configurable: true })
      dispatchTouch("touchstart", [{ clientX: 500, clientY: 300 }], undefined, pre)
      pMove(100, 300)
      expect(pagerEngage).not.toHaveBeenCalled()
   })

   // The velocity handoff and mid-drag reversal. Nested so the pStart/pMove/pEnd
   // helpers and the fake-timer clock above are the same ones the geometry cases
   // run on — the reversal is geometry, and the velocity it hands over is the
   // same last-segment measurement the flick test already leans on.
   describe("tuning: velocity handoff + mid-drag reversal", () => {
      it("hands the signed release velocity to the surface", () => {
         pStart(500, 300)
         pMove(460, 300) // the engage move opens the segment; it measures nothing
         pMove(380, 300, 160) // -80px over 160ms = -0.5 px/ms exactly
         pEnd(380, 300)
         expect(pagerEndFn).toHaveBeenCalledWith(-120, true, -0.5)
      })

      it("re-engages the other side when the finger crosses back through the origin", () => {
         pStart(300, 300)
         pMove(240, 300) // leftward → next
         expect(pagerEngage).toHaveBeenLastCalledWith("next")
         pMove(420, 300) // back through the origin, now rightward → prev
         expect(pagerEngage).toHaveBeenLastCalledWith("prev")
         // Once only: the side is re-derived on the SIGN CHANGE, not on every
         // move, so a drag that keeps going right asks the surface nothing more.
         pMove(480, 300)
         expect(pagerEngage).toHaveBeenCalledTimes(2)
      })

      // The behaviour the reversal replaces: this release used to be reported as
      // an uncommitted drag against the side it started on. It is now a committed
      // page turn toward the side it ended on.
      it("a reversed drag commits toward the side it ended on", () => {
         pStart(300, 300)
         pMove(240, 300, 100) // engaged as next
         pMove(400, 300, 100) // reversed → prev
         pMove(555, 300, 100)
         pMove(560, 300, 100) // slow last segment: distance, not flick, decides
         pEnd(560, 300) // dx=+260, past 20% of 1024
         expect(pagerEngage).toHaveBeenLastCalledWith("prev")
         expect(pagerEndFn).toHaveBeenCalledWith(260, true, expect.any(Number))
      })

      it("a reversal short of the threshold on the new side still snaps back", () => {
         pStart(300, 300)
         pMove(240, 300, 100) // engaged as next
         pMove(340, 300, 100) // reversed → prev, but only 40px past the origin
         pMove(345, 300, 100)
         pEnd(345, 300) // dx=+45
         expect(pagerEndFn).toHaveBeenCalledWith(45, false, expect.any(Number))
      })

      // A re-engage is a real engage, so it can be declined for the same reason
      // the first one can (a prior commit still in flight) — and a declined
      // gesture is over: no more moves, and no end for the surface to settle.
      it("a skip on reversal ends the gesture, exactly as at first engage", () => {
         pStart(300, 300)
         pMove(240, 300)
         expect(pagerMoveFn).toHaveBeenCalledTimes(1)
         pagerEngage.mockReturnValue("skip")
         pMove(420, 300) // reversal asks again; the surface declines
         pMove(500, 300)
         pEnd(500, 300)
         expect(pagerMoveFn).toHaveBeenCalledTimes(1)
         expect(pagerEndFn).not.toHaveBeenCalled()
      })
   })
})

// The element-local drag the lane capsule and the player's queue rows share
// (D149): their own listeners on their own element, the machine's
// axis lock, and a lift that makes no click — an engaged drag's touchend is
// cancelled, so the element keeps no click guard; a tap's is left alone.
describe("element-local horizontal drag (bindHorizontalDrag)", () => {
   let el: HTMLElement
   let spec: {
      start: ReturnType<typeof vi.fn>
      move: ReturnType<typeof vi.fn>
      end: ReturnType<typeof vi.fn>
      cancel: ReturnType<typeof vi.fn>
   }
   let unbind: () => void
   const at = (x: number, y = 10): Pt => ({ clientX: x, clientY: y })
   // Dispatched on `el` without bubbling: the helper's listeners are the
   // element's own, and the document machines (this mount's, and the orphans
   // of earlier mounts, whose mocked specs may still answer) never see these.
   const fire = (type: string, touches: Pt[], changed: Pt[] = touches): Event => {
      const e = new Event(type, { cancelable: true })
      Object.defineProperty(e, "touches", { value: touches })
      Object.defineProperty(e, "changedTouches", { value: changed })
      el.dispatchEvent(e)
      return e
   }
   const down = (...pts: Pt[]) => fire("touchstart", pts)
   const drag = (...pts: Pt[]) => fire("touchmove", pts)
   const lift = (x: number) => fire("touchend", [], [at(x)])

   beforeEach(async () => {
      const { bindHorizontalDrag } = await import("./gestures")
      el = document.createElement("div")
      document.body.appendChild(el)
      spec = { start: vi.fn(() => true), move: vi.fn(), end: vi.fn(), cancel: vi.fn() }
      unbind = bindHorizontalDrag(el, spec)
   })
   afterEach(() => unbind())

   it("engages past the slop, owns its moves and cancels its lift; a tap's lift is left alone", () => {
      down(at(100))
      expect(drag(at(106)).defaultPrevented, "inside the slop: not yet a drag").toBe(false)
      expect(spec.move).not.toHaveBeenCalled()
      expect(drag(at(80)).defaultPrevented).toBe(true)
      expect(spec.move).toHaveBeenLastCalledWith(-20)
      expect(lift(80).defaultPrevented, "no click comes of a drag").toBe(true)
      expect(spec.end).toHaveBeenCalledExactlyOnceWith(-20)
      // A tap, and a wiggle inside the slop: the browser's to click.
      down(at(100))
      expect(lift(100).defaultPrevented).toBe(false)
      down(at(100))
      drag(at(104))
      expect(lift(104).defaultPrevented).toBe(false)
      expect(spec.end).toHaveBeenCalledOnce()
      expect(spec.start).toHaveBeenCalledTimes(3)
   })

   it("a vertical start is a scroll for the gesture's life", () => {
      down(at(100))
      expect(drag(at(102, 40)).defaultPrevented).toBe(false)
      expect(drag(at(30, 40)).defaultPrevented).toBe(false)
      expect(lift(30).defaultPrevented).toBe(false)
      expect(spec.move).not.toHaveBeenCalled()
      expect(spec.end).not.toHaveBeenCalled()
   })

   it("start's no and a second finger decline the touch; a second finger mid-drag cancels it", () => {
      spec.start.mockReturnValueOnce(false)
      down(at(100))
      expect(drag(at(60)).defaultPrevented).toBe(false)
      expect(lift(60).defaultPrevented).toBe(false)
      down(at(100), at(20))
      expect(spec.start).toHaveBeenCalledTimes(2) // asked, whatever the finger count
      expect(drag(at(60), at(20)).defaultPrevented).toBe(false)
      down(at(100))
      drag(at(60))
      expect(drag(at(50), at(20)).defaultPrevented).toBe(false)
      expect(spec.cancel).toHaveBeenCalledOnce()
      expect(lift(50).defaultPrevented).toBe(false)
      expect(spec.end).not.toHaveBeenCalled()
      expect(spec.move).toHaveBeenCalledOnce()
   })

   it("touchcancel cancels an engaged drag only, and unbind removes the listeners", () => {
      down(at(100))
      fire("touchcancel", [], [at(100)])
      expect(spec.cancel).not.toHaveBeenCalled()
      down(at(100))
      drag(at(60))
      fire("touchcancel", [], [at(60)])
      expect(spec.cancel).toHaveBeenCalledOnce()
      expect(lift(60).defaultPrevented).toBe(false)
      unbind()
      down(at(100))
      expect(drag(at(60)).defaultPrevented).toBe(false)
      expect(spec.start).toHaveBeenCalledTimes(2)
   })
})

// @vitest-environment jsdom
// The lane capsule's swipe machine (lane-swipe.ts) over the DOM contract's
// .srr-lane, with touches simulated the way gestures.test.ts does: a plain
// Event carrying touches/changedTouches.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import { bindLaneSwipe, type LanePeek, type LaneSwipeDeps } from "./lane-swipe"

type Pt = { clientX: number; clientY: number }
const pt = (x: number, y = 10): Pt => ({ clientX: x, clientY: y })

let lane: HTMLElement
let name: HTMLElement
let track: HTMLElement
let peekEl: HTMLElement
let deps: LaneSwipeDeps & { step: ReturnType<typeof vi.fn>; peek: ReturnType<typeof vi.fn> }
let reduced = false
let unbind: () => void

// Feed 10, past the palette's SRC_COLORS (8) slots: its tint is slot 2, so
// data-src reads "2" only through stampSrc, never as the raw id.
const NEXT: LanePeek = { label: "Beta", count: 32, feedId: 10 }
const PREV: LanePeek = { label: "All", count: null, feedId: null }

function touch(type: string, touches: Pt[], changed: Pt[] = touches): Event {
   const e = new Event(type, { bubbles: true, cancelable: true })
   Object.defineProperty(e, "touches", { value: touches })
   Object.defineProperty(e, "changedTouches", { value: changed })
   name.dispatchEvent(e)
   return e
}
const down = (x: number, y = 10): Event => touch("touchstart", [pt(x, y)])
const move = (x: number, y = 10): Event => touch("touchmove", [pt(x, y)])
const up = (x: number): Event => touch("touchend", [], [pt(x)])

beforeEach(() => {
   vi.useFakeTimers()
   document.body.innerHTML = `<div class="srr-lane">
      <button class="srr-lane-prev"></button>
      <button class="srr-lane-name"><span class="srr-lane-track">
         <span class="srr-lane-label">Alpha</span><span class="srr-lane-peek"></span>
      </span></button>
      <button class="srr-lane-next"></button></div>`
   lane = document.querySelector(".srr-lane")!
   name = document.querySelector(".srr-lane-name")!
   track = document.querySelector(".srr-lane-track")!
   peekEl = document.querySelector(".srr-lane-peek")!
   Object.defineProperty(lane, "offsetWidth", { value: 200, configurable: true })
   lane.getBoundingClientRect = () => ({ width: 200, height: 40, left: 0, top: 0, right: 200, bottom: 40 }) as DOMRect
   reduced = false
   deps = {
      peek: vi.fn((dir: 1 | -1) => (dir === 1 ? NEXT : PREV)),
      step: vi.fn(),
      reducedMotion: () => reduced,
   }
   unbind = bindLaneSwipe(lane, deps)
})
afterEach(() => {
   unbind()
   vi.useRealTimers()
})

describe("bindLaneSwipe", () => {
   it("follows the finger and paints the neighbour", () => {
      down(150)
      move(110)
      expect(track.style.transform).toBe("translateX(-40px)")
      expect(lane.dataset.swipe).toBe("next")
      expect(peekEl.querySelector(".srr-lane-peek-label")!.textContent).toBe("Beta")
      expect(peekEl.querySelector(".srr-lane-peek-count")!.textContent).toBe("32")
      expect(peekEl.dataset.src).toBe("2")
      move(190) // across the origin: the other neighbour
      expect(lane.dataset.swipe).toBe("prev")
      expect(peekEl.querySelector(".srr-lane-peek-count")!.textContent).toBe("")
      expect(peekEl.dataset.src).toBeUndefined()
   })

   // D150: the incoming lane's count reads as the Read pill's and the
   // picker badges do, through countBadge: none at zero, "999+" past 999.
   it("the peek's count is the pill's: none at zero, countBadge's text otherwise", () => {
      const count = () => peekEl.querySelector(".srr-lane-peek-count")!.textContent
      for (const [n, want] of [
         [0, ""],
         [7, "7"],
         [999, "999"],
         [1000, "999+"],
         [null, ""],
      ] as const) {
         deps.peek.mockReturnValue({ label: "Beta", count: n, feedId: 10 })
         down(150)
         move(110)
         expect(count(), String(n)).toBe(want)
         touch("touchcancel", [], [pt(110)])
         vi.runAllTimers()
      }
   })

   it("commits past the threshold", () => {
      down(150)
      move(80)
      up(80)
      expect(deps.step).toHaveBeenCalledExactlyOnceWith(1)
      expect(track.style.transform).toBe("")
      expect(lane.dataset.swipe).toBeUndefined()
   })

   it("swipe right steps back", () => {
      down(50)
      move(120)
      up(120)
      expect(deps.step).toHaveBeenCalledExactlyOnceWith(-1)
   })

   it("a flick commits", () => {
      down(150)
      vi.advanceTimersByTime(40)
      move(120)
      up(120)
      expect(deps.step).toHaveBeenCalledExactlyOnceWith(1)
   })

   it("springs back below the threshold", () => {
      down(150)
      vi.advanceTimersByTime(500)
      move(130)
      up(130)
      expect(deps.step).not.toHaveBeenCalled()
      vi.runAllTimers()
      expect(track.style.transform).toBe("")
      expect(lane.dataset.swipe).toBeUndefined()
   })

   it("springs back at once under reduced motion", () => {
      reduced = true
      down(150)
      vi.advanceTimersByTime(500)
      move(130)
      up(130)
      expect(track.style.transform).toBe("")
      expect(lane.dataset.swipe).toBeUndefined()
   })

   it("no neighbour springs back", () => {
      deps.peek.mockReturnValue(null)
      down(150)
      move(60)
      expect(lane.dataset.swipe).toBeUndefined()
      up(60)
      expect(deps.step).not.toHaveBeenCalled()
   })

   it("vertical drags are not claimed", () => {
      down(100)
      const e = move(105, 40)
      expect(track.style.transform).toBe("")
      expect(e.defaultPrevented).toBe(false)
      expect(touch("touchmove", [pt(60, 40)]).defaultPrevented).toBe(false)
      up(60)
      expect(deps.step).not.toHaveBeenCalled()
   })

   it("a second finger vetoes", () => {
      down(150)
      touch("touchstart", [pt(150), pt(20)])
      expect(move(80).defaultPrevented).toBe(false)
      expect(lane.dataset.swipe).toBeUndefined()
   })

   it("a second finger mid-drag springs back and steps nowhere", () => {
      down(150)
      move(60)
      expect(lane.dataset.swipe).toBe("next")
      expect(touch("touchmove", [pt(60), pt(20)]).defaultPrevented).toBe(false)
      vi.runAllTimers()
      expect(track.style.transform).toBe("")
      expect(lane.dataset.swipe).toBeUndefined()
      expect(up(60).defaultPrevented).toBe(false)
      expect(deps.step).not.toHaveBeenCalled()
   })

   it("prevents the scroll once engaged", () => {
      down(150)
      expect(move(110).defaultPrevented).toBe(true)
   })

   // D149: a drag cancels its own lift, so no browser makes a
   // click of it, and the capsule keeps no guard waiting for one: an
   // activation right after a drag (assistive tech's click, with no press or
   // key before it) reaches the name. A tap's lift is the browser's to click.
   it("a drag cancels its lift and leaves no click guard; a tap's lift is left alone", () => {
      const seen = vi.fn()
      name.addEventListener("click", seen)
      down(150)
      move(130)
      expect(up(130).defaultPrevented, "no click comes of a drag").toBe(true)
      name.click()
      expect(seen).toHaveBeenCalledOnce()
      down(100)
      expect(up(100).defaultPrevented).toBe(false)
   })

   it("a click right after a committed drag reaches the name (D149)", () => {
      const seen = vi.fn()
      name.addEventListener("click", seen)
      down(150)
      move(80)
      expect(up(80).defaultPrevented).toBe(true)
      expect(deps.step).toHaveBeenCalledExactlyOnceWith(1)
      name.click()
      expect(seen).toHaveBeenCalledOnce()
   })

   it("touchcancel springs back and steps nowhere", () => {
      down(150)
      move(60)
      expect(lane.dataset.swipe).toBe("next")
      touch("touchcancel", [], [pt(60)])
      expect(deps.step).not.toHaveBeenCalled()
      vi.runAllTimers()
      expect(track.style.transform).toBe("")
      expect(lane.dataset.swipe).toBeUndefined()
      // The cancelled gesture is over: a lift after it commits nothing either.
      up(60)
      expect(deps.step).not.toHaveBeenCalled()
   })

   it("a wiggle inside the slop is a tap", () => {
      const seen = vi.fn()
      name.addEventListener("click", seen)
      down(100)
      move(104)
      expect(up(104).defaultPrevented).toBe(false)
      name.click()
      expect(seen).toHaveBeenCalledOnce()
      expect(deps.step).not.toHaveBeenCalled()
   })

   it("wheel steps once per gesture", () => {
      const wheel = (deltaX: number, deltaY = 0): WheelEvent => {
         const e = new WheelEvent("wheel", { deltaX, deltaY, bubbles: true, cancelable: true })
         lane.dispatchEvent(e)
         return e
      }
      expect(wheel(40).defaultPrevented).toBe(true)
      vi.advanceTimersByTime(20)
      wheel(40)
      expect(deps.step).toHaveBeenCalledTimes(1)
      expect(deps.step).toHaveBeenLastCalledWith(1)
      vi.advanceTimersByTime(400)
      wheel(-40)
      expect(deps.step).toHaveBeenCalledTimes(2)
      expect(deps.step).toHaveBeenLastCalledWith(-1)
      vi.advanceTimersByTime(400)
      expect(wheel(5, 40).defaultPrevented).toBe(false)
      expect(deps.step).toHaveBeenCalledTimes(2)
   })

   it("wheel deltas in lines or pages read as pixels (Firefox's tilt and shift wheels)", () => {
      const wheel = (deltaX: number, deltaMode: number): WheelEvent => {
         const e = new WheelEvent("wheel", { deltaX, deltaMode, bubbles: true, cancelable: true })
         lane.dispatchEvent(e)
         return e
      }
      // One notch of a line-counting wheel: a delta of 1 is a line, a step.
      expect(wheel(1, WheelEvent.DOM_DELTA_LINE).defaultPrevented).toBe(true)
      expect(deps.step).toHaveBeenLastCalledWith(1)
      vi.advanceTimersByTime(400)
      wheel(-3, WheelEvent.DOM_DELTA_LINE)
      expect(deps.step).toHaveBeenLastCalledWith(-1)
      vi.advanceTimersByTime(400)
      // A fraction of a page is the same fraction of the capsule's 200px.
      expect(wheel(0.05, WheelEvent.DOM_DELTA_PAGE).defaultPrevented).toBe(false)
      vi.advanceTimersByTime(400)
      wheel(0.1, WheelEvent.DOM_DELTA_PAGE)
      expect(deps.step).toHaveBeenCalledTimes(3)
      expect(deps.step).toHaveBeenLastCalledWith(1)
      // The same raw delta in pixels is jitter, not a step.
      vi.advanceTimersByTime(400)
      expect(wheel(1, WheelEvent.DOM_DELTA_PIXEL).defaultPrevented).toBe(false)
      expect(deps.step).toHaveBeenCalledTimes(3)
   })

   it("unbind removes the listeners", () => {
      unbind()
      down(150)
      move(60)
      up(60)
      lane.dispatchEvent(new WheelEvent("wheel", { deltaX: 80, cancelable: true }))
      expect(deps.step).not.toHaveBeenCalled()
   })
})

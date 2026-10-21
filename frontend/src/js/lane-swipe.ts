// The lane capsule's swipe (floating-controls spec §3.3): drag the capsule
// sideways and the lane's name slides out while the neighbouring lane's name
// (the peek) slides in beside it; let go past a third of the capsule, or fast
// enough, and the app steps to that lane; short of that the name springs home.
// A horizontal wheel or trackpad swipe over the capsule steps once per gesture.
//
// ELEMENT-LOCAL on purpose, like the player's row swipe (player/view.ts): the
// document machine in gestures.ts owns the list and the reader surface, and the
// capsule floats outside every one of them, so a drag here can never read as a
// reader page turn, a row swipe or a pull. It borrows only that machine's axis
// lock (AXIS_SLOP, verticalDominant), so "is this horizontal?" stays one
// judgement. The module owns no lane logic: the neighbour comes from `peek`
// and the move from `step` (the app passes onCycle), so the one-writer rule on
// the lane stays where it was. It never opens the picker either: a tap reaches
// .srr-lane-name's own click listener, and a click that follows a drag's lift
// is swallowed here, in the capture phase on the lane.
import { stampSrc } from "./fmt"
import { AXIS_SLOP, verticalDominant } from "./gestures"

export interface LanePeek {
   token: string
   label: string
   count: number | null
   feedId: number | null
}

export interface LaneSwipeDeps {
   // The neighbour shown while dragging; null = nothing to go to, the drag springs back.
   peek(dir: 1 | -1): LanePeek | null
   // Commit: the app passes onCycle.
   step(dir: 1 | -1): void
   reducedMotion(): boolean
}

// How far, as a fraction of the capsule's width, a release commits.
export const LANE_COMMIT_FRACTION = 0.3
// A fling commits at any distance: the same 0.5 px/ms as the reader pager's
// PAGE_FLICK_VX (gestures.ts keeps that one private).
const FLICK_VX = 0.5
// A velocity older than this at the lift is a pause, not a fling.
const FLICK_STALE_MS = 100
// With no neighbour the name only gives a little, then holds.
const RESIST = 0.25
const SPRING_MS = 200
// How long after a drag's lift its click guard waits for a click. Chrome sends
// none after a drag past its tap slop, so a guard left armed would eat the next
// keyboard, mouse or assistive-tech activation of the lane's buttons instead.
const SWALLOW_MS = 400
// One wheel step per gesture; a burst ends after this long without events. The
// step is a line's worth, so one notch of a wheel that counts in lines steps.
const WHEEL_STEP_PX = 16
const WHEEL_QUIET_MS = 400
// A wheel's deltas in pixels: Firefox counts a tilt or shift wheel in lines
// (deltaMode 1, a delta of 1 to 3), and a wheel set to scroll by pages counts
// in pages (2), here the capsule's width.
const LINE_PX = 16

type Mode = "idle" | "drag" | "veto"

export function bindLaneSwipe(lane: HTMLElement, deps: LaneSwipeDeps): () => void {
   const track = lane.querySelector<HTMLElement>(".srr-lane-track")
   const peekEl = lane.querySelector<HTMLElement>(".srr-lane-peek")
   if (!track || !peekEl) return () => {}
   const labelEl = document.createElement("span")
   labelEl.className = "srr-lane-peek-label"
   const countEl = document.createElement("span")
   countEl.className = "srr-lane-peek-count"
   peekEl.replaceChildren(labelEl, countEl)

   let mode: Mode = "veto"
   let x0 = 0
   let y0 = 0
   let dx = 0
   // The two latest samples of the finger (position, time), for the fling.
   let px = 0
   let vx = 0
   let vt = 0
   let swallow = false
   let swallowTimer: ReturnType<typeof setTimeout> | undefined
   let springTimer: ReturnType<typeof setTimeout> | undefined
   // peek(dir) is read once per direction per gesture; `undefined` = not read yet.
   let peeks: Partial<Record<"1" | "-1", LanePeek | null>> = {}
   let shown: 1 | -1 | 0 = 0

   const peekFor = (dir: 1 | -1): LanePeek | null => {
      const k = String(dir) as "1" | "-1"
      if (!(k in peeks)) peeks[k] = deps.peek(dir)
      return peeks[k] ?? null
   }

   const paint = (dir: 1 | -1 | 0): void => {
      if (dir === shown) return
      shown = dir
      const p = dir === 0 ? null : peekFor(dir)
      if (!p) {
         delete lane.dataset.swipe
         return
      }
      lane.dataset.swipe = dir === 1 ? "next" : "prev"
      labelEl.textContent = p.label
      countEl.textContent = p.count === null ? "" : String(p.count)
      if (p.feedId === null) delete peekEl.dataset.src
      else stampSrc(peekEl, p.feedId)
   }

   const clean = (): void => {
      clearTimeout(springTimer)
      springTimer = undefined
      track.removeEventListener("transitionend", onSpringEnd)
      track.style.transition = ""
      track.style.transform = ""
      shown = 0
      delete lane.dataset.swipe
   }
   function onSpringEnd(e: Event): void {
      if (e.target === track) clean()
   }

   const disarm = (): void => {
      clearTimeout(swallowTimer)
      swallowTimer = undefined
      swallow = false
   }

   // Home: transition the name back, then drop the swipe state; at once under
   // reduced motion. The state clears when the spring ends, so the peek stays
   // beside the name for the whole slide.
   const spring = (): void => {
      if (deps.reducedMotion() || track.style.transform === "") return clean()
      track.style.transition = `transform ${SPRING_MS}ms ease-out`
      track.style.transform = ""
      track.addEventListener("transitionend", onSpringEnd)
      springTimer = setTimeout(clean, SPRING_MS + 80)
   }

   const onStart = (e: TouchEvent): void => {
      disarm()
      clean()
      peeks = {}
      if (e.touches.length !== 1) {
         mode = "veto"
         return
      }
      mode = "idle"
      dx = 0
      vx = 0
      x0 = px = e.touches[0].clientX
      y0 = e.touches[0].clientY
      vt = Date.now()
   }

   const onMove = (e: TouchEvent): void => {
      if (mode === "veto") return
      if (e.touches.length !== 1) {
         mode = "veto"
         spring()
         return
      }
      dx = e.touches[0].clientX - x0
      const dy = e.touches[0].clientY - y0
      if (mode === "idle") {
         // Vertical-dominant past the slop is a scroll for the gesture's life.
         if (verticalDominant(dx, dy)) {
            mode = "veto"
            return
         }
         if (Math.abs(dx) <= AXIS_SLOP || Math.abs(dx) <= Math.abs(dy)) return
         mode = "drag"
      }
      // An engaged swipe owns the finger.
      e.preventDefault()
      const now = Date.now()
      if (now > vt) {
         vx = (dx - px) / (now - vt)
         px = dx
         vt = now
      }
      const dir = dx < 0 ? 1 : -1
      paint(dir)
      track.style.transition = "none"
      track.style.transform = `translateX(${peekFor(dir) ? dx : dx * RESIST}px)`
   }

   const onEnd = (): void => {
      if (mode !== "drag") return
      mode = "veto"
      // A click the finger's lift may still synthesize lands on a capsule
      // button; a drag is not a tap. It comes at once if at all, so the guard
      // lapses on its own (SWALLOW_MS).
      disarm()
      swallow = true
      swallowTimer = setTimeout(disarm, SWALLOW_MS)
      const dir = dx < 0 ? 1 : -1
      const width = lane.offsetWidth || lane.getBoundingClientRect().width
      const moving = Date.now() - vt <= FLICK_STALE_MS
      const flick = moving && Math.sign(vx) === Math.sign(dx) && Math.abs(vx) >= FLICK_VX
      if (peekFor(dir) && (Math.abs(dx) >= width * LANE_COMMIT_FRACTION || flick)) {
         clean()
         deps.step(dir)
         return
      }
      spring()
   }

   const onCancel = (): void => {
      if (mode === "drag") spring()
      mode = "veto"
   }

   // A drag is not a tap: the click that follows it never reaches the buttons.
   const onClick = (e: Event): void => {
      if (!swallow) return
      disarm()
      e.preventDefault()
      e.stopPropagation()
   }
   // A new press or a key on the lane is a new activation, never the drag's
   // click. A pointerdown and not a mousedown: the compatibility mousedown a
   // touch's lift may send comes just before the very click the guard waits for,
   // while a touch's own pointerdown fires at its start, before the drag.
   const onPress = (): void => disarm()

   let burstAt = -Infinity
   let stepped = false
   const onWheel = (e: WheelEvent): void => {
      const scale =
         e.deltaMode === WheelEvent.DOM_DELTA_LINE
            ? LINE_PX
            : e.deltaMode === WheelEvent.DOM_DELTA_PAGE
              ? lane.offsetWidth || window.innerWidth
              : 1
      const deltaX = e.deltaX * scale
      if (Math.abs(deltaX) <= Math.abs(e.deltaY * scale)) return
      const now = Date.now()
      const fresh = now - burstAt >= WHEEL_QUIET_MS
      if (fresh) stepped = false
      if (fresh && Math.abs(deltaX) < WHEEL_STEP_PX) return
      burstAt = now
      e.preventDefault()
      if (stepped) return
      const dir = deltaX > 0 ? 1 : -1
      if (!deps.peek(dir)) return
      stepped = true
      deps.step(dir)
   }

   lane.addEventListener("touchstart", onStart, { passive: true })
   lane.addEventListener("touchmove", onMove, { passive: false })
   lane.addEventListener("touchend", onEnd)
   lane.addEventListener("touchcancel", onCancel)
   lane.addEventListener("click", onClick, true)
   lane.addEventListener("pointerdown", onPress, true)
   lane.addEventListener("keydown", onPress, true)
   lane.addEventListener("wheel", onWheel, { passive: false })
   return () => {
      lane.removeEventListener("touchstart", onStart)
      lane.removeEventListener("touchmove", onMove)
      lane.removeEventListener("touchend", onEnd)
      lane.removeEventListener("touchcancel", onCancel)
      lane.removeEventListener("click", onClick, true)
      lane.removeEventListener("pointerdown", onPress, true)
      lane.removeEventListener("keydown", onPress, true)
      lane.removeEventListener("wheel", onWheel)
      disarm()
      clean()
   }
}

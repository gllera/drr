// The lane capsule's swipe (floating-controls spec §3.3): drag the capsule
// sideways and the lane's name slides out while the neighbouring lane's name
// (the peek) slides in beside it; let go past a third of the capsule, or fast
// enough, and the app steps to that lane; short of that the name springs home.
// A horizontal wheel or trackpad swipe over the capsule steps once per gesture.
//
// ELEMENT-LOCAL on purpose, like the player's row swipe (player/view.ts): the
// document machine in gestures.ts owns the list and the reader surface, and the
// capsule floats outside every one of them, so a drag here can never read as a
// reader page turn, a row swipe or a pull. It borrows only that module's
// element-local drag (bindHorizontalDrag: the machine's axis lock,
// horizontalEngage, and a lift that makes no click) and its fling speed
// (FLICK_VX), so "is this horizontal?", "is this a tap?" and "is this a
// fling?" stay one judgement each. The module owns no lane logic: the neighbour comes from `peek`
// and the move from `step` (the app passes onCycle), so the one-writer rule on
// the lane stays where it was. It never opens the picker either: a tap reaches
// .srr-lane-name's own click listener, and a drag cancels its own lift, so no
// click follows it (D149).
import { countBadge, el, stampSrc } from "./fmt"
import { FLICK_VX, bindHorizontalDrag, wheelPx } from "./gestures"

export interface LanePeek {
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

// How far, as a fraction of the capsule's width, a release commits; a fling
// (gestures.ts's FLICK_VX, the reader pager's) commits at any distance.
export const LANE_COMMIT_FRACTION = 0.3
// A velocity older than this at the lift is a pause, not a fling.
const FLICK_STALE_MS = 100
// With no neighbour the name only gives a little, then holds.
const RESIST = 0.25
const SPRING_MS = 200
// One wheel step per gesture; a burst ends after this long without events. The
// step is a line's worth, so one notch of a wheel that counts in lines steps.
const WHEEL_STEP_PX = 16
const WHEEL_QUIET_MS = 400
// A wheel's deltas in pixels: Firefox counts a tilt or shift wheel in lines
// (deltaMode 1, a delta of 1 to 3), and a wheel set to scroll by pages counts
// in pages (2), here the capsule's width.
const LINE_PX = 16

export function bindLaneSwipe(lane: HTMLElement, deps: LaneSwipeDeps): () => void {
   const track = lane.querySelector<HTMLElement>(".srr-lane-track")
   const peekEl = lane.querySelector<HTMLElement>(".srr-lane-peek")
   if (!track || !peekEl) return () => {}
   const labelEl = el("span", "srr-lane-peek-label")
   const countEl = el("span", "srr-lane-peek-count")
   peekEl.replaceChildren(labelEl, countEl)

   // The two latest samples of the finger (position, time), for the fling.
   let px = 0
   let vx = 0
   let vt = 0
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
      // The Read pill's and the picker badges' rule (D150): no count at
      // zero, and countBadge's text ("999+" past 999) otherwise.
      countEl.textContent = p.count !== null && p.count > 0 ? countBadge(p.count) : ""
      stampSrc(peekEl, p.feedId)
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

   const unbindDrag = bindHorizontalDrag(lane, {
      start(e) {
         clean()
         peeks = {}
         vx = 0
         px = e.touches[0].clientX
         vt = Date.now()
         return true
      },
      move(dx) {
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
      },
      end(dx) {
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
      },
      cancel: spring,
   })

   let burstAt = -Infinity
   let stepped = false
   const onWheel = (e: WheelEvent): void => {
      const scale = wheelPx(e, LINE_PX, () => lane.offsetWidth || window.innerWidth)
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

   lane.addEventListener("wheel", onWheel, { passive: false })
   return () => {
      unbindDrag()
      lane.removeEventListener("wheel", onWheel)
      clean()
   }
}

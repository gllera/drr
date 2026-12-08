import { topDialog } from "./dialog"
import { btn, svgIcon, wrapTabFocus } from "./dropdown"
import { plainClickLink } from "./sanitize"

// ── Image lightbox (RDR7) ─────────────────────────────────────────────────────
// Content images used to be inert: a phone could pinch the whole page, and the
// desktop had no enlargement path at all — a chart or a screenshot capped at the
// prose column was simply unreadable. This is the minimal viewer that fixes it,
// and it is deliberately a MODAL in the reader's dialogs' idiom, though not a
// <dialog> (D127 leaves it its own overlay): a dimmed full-viewport
// backdrop, focus trapped inside (wrapTabFocus, the trap it shares with the
// lane sheet, since nothing makes the page behind inert), Escape and a
// backdrop press both cancel, and focus returns to whatever opened it — here
// the originating <img> itself, which is made programmatically focusable for
// exactly that purpose.
//
// Entry is ONE delegated click listener the render host registers (app.ts,
// beside handleFragmentClick): article content is replaced on every navigation,
// so per-image handlers would be re-attached thousands of times a session and
// leak with every re-render.
//
// The viewer is built lazily and reused, NOT declared in index.html, like the
// Settings page.
//
// Motion: the fade/zoom transitions are plain CSS, so the global
// prefers-reduced-motion rule in styles.css already flattens them; nothing here
// animates from JS.
//
// Touch: the viewer owns its touches the way it owns the keyboard. Its
// handlers stopPropagation so the document-level gesture machine (gestures.ts:
// filter cycle, pager, pull) never tracks a touch that belongs to the picture,
// and preventDefault (plus touch-action:none in styles.css) keeps the
// browser's native page zoom out of it — native zoom scales the scrim and the
// ✕ along with the image and leaves the PAGE zoomed after close; it is also
// not actually reachable here, since gestures.ts cancels the early two-finger
// touchmoves before its pinch heuristic can release them, which suppresses the
// native action for the rest of the gesture. So the viewer implements the
// gestures a phone expects of an image viewer itself: pinch zooms about the
// finger midpoint, a one-finger drag pans a zoomed image, and both share the
// tap toggle's translate+scale model below.
//
// Wheel: the desktop's pinch. The wheel zooms about the pointer in the same
// model (the picture point under the pointer stays under it), and the viewer
// owns the wheel the way it owns touches: the reader behind the scrim never
// scrolls under it, and ctrl+wheel — how a trackpad pinch reaches a page —
// zooms the picture, never the page.
//
// Below fitted: the wheel and the pinch also shrink the picture, down to
// MIN_ZOOM (user call 2026-10-24). Fitted stays a detent — a step back toward
// it lands on it exactly — and, shrunk as enlarged, a click restores fitted.
//
// Mouse: the desktop's one-finger drag. A primary-button drag pans a zoomed
// picture 1:1, anywhere over the overlay (the ✕ excepted), and a drag past
// TAP_SLOP is not a click: its release neither restores fitted nor dismisses.
// Pointer events, filtered to non-touch ones, since a touch is the touch
// handlers' and fires pointer events as well.

// Cap on the enlargement. A 6000px panorama scaled to its natural size inside a
// viewport-sized box is unusable — past ~4x the user wants a download, not a
// lightbox.
const MAX_ZOOM = 4
// The floor of a zoom out: a tenth of the fitted size.
const MIN_ZOOM = 0.1
// Below this ratio "enlarged" is indistinguishable from the fitted view, so the
// image counts as un-zoomable and a press just closes (the tap-to-dismiss the
// common case — an inline photo already shown near full size — wants). A pinch
// released within it of fitted, either side, snaps back to fitted for the same
// reason, and so does a wheel step back toward fitted (nearFitted).
const ZOOM_EPS = 1.02
// Finger or mouse travel past which a press stops being a tap. Its one job is
// the click a drag's release fires: a pan must not also toggle the zoom (list.ts's
// swipeClickGuard is the same idea on the rows).
const TAP_SLOP = 8
// How long after a drag's release its click may still come. No click follows
// a pinch or a touch pan at all, so the guard lapses on its own after this
// (lane-swipe.ts's swallow, the same span); a new press or a key ends it sooner.
const SWALLOW_MS = 400
// Wheel zoom is exponential, d3-zoom's tuning: Δ pixels of wheel travel scale
// the view by 2^(−Δ · WHEEL_RATE), so a notch zooms the same proportion at
// every level and a notch back undoes it. A mouse notch (~100px in Chrome) is
// ~1.15x; Firefox counts the same notch as 3 lines (deltaMode 1).
const WHEEL_RATE = 0.002
const WHEEL_LINE_PX = 25
// ctrl+wheel is a trackpad pinch, which sends many small deltas.
const WHEEL_PINCH_GAIN = 10
// No one wheel event zooms past 2^0.5 ≈ 1.41x: Ctrl held over a MOUSE wheel
// gets the pinch gain too, and a whole notch of it would be 4x at once.
const WHEEL_STEP_MAX = 0.5
// Zooming out, the clip window shrinks this long after the picture's transform
// transition ends: a timer a hair past it, pager.ts's settle, since jsdom never
// fires transitionend.
const UNZOOM_PAD_MS = 50

let overlay: HTMLElement | null = null
let stage: HTMLButtonElement | null = null
let viewImg: HTMLImageElement | null = null
let closeBtn: HTMLButtonElement | null = null

// The content <img> the viewer was opened from — focus goes back to it on close.
let origin: HTMLImageElement | null = null
let opened = false
// The view state: one translate+scale about the CENTER (never transform-origin
// percentages — pan and pinch need every writer in the same coordinates, and
// an origin-anchored scale is just translate (center − point) · (zoom − 1)).
// pan is in screen pixels, applied after the scale.
let zoom = 1
let panX = 0
let panY = 0
// The zoomed class's late removal on the way out (applyView).
let unzoomTimer: ReturnType<typeof setTimeout> | undefined

// This gesture dragged or pinched — swallow the click its release fires.
// Shared by touch and mouse; disarmed by the next press, a key, or the lapse.
let dragged = false
let swallowTimer: ReturnType<typeof setTimeout> | undefined

// ── Touch gesture state ───────────────────────────────────────────────────────
let touchMode: "none" | "pan" | "pinch" = "none"
let panStartX = 0
let panStartY = 0
let panBaseX = 0
let panBaseY = 0
let pinchDist = 0 // inter-finger distance at pinch start
let pinchZoom = 1 // zoom at pinch start
// The pinch anchor in image-plane (unscaled) coordinates from the center —
// the picture point under the fingers' midpoint, or the picture's center when
// the midpoint is off it (anchorAt) — and its offset from the midpoint, which
// it keeps as the midpoint moves: that is what makes one gesture both zoom and
// pan.
let pinchRelX = 0
let pinchRelY = 0
let pinchOffX = 0
let pinchOffY = 0

// ── Mouse drag state ──────────────────────────────────────────────────────────
// The pressed pointer, where it went down and the pan it started from.
let mouseDrag: { id: number; x0: number; y0: number; baseX: number; baseY: number } | null = null

// Is the viewer up? The gating predicate app.ts needs, the exact counterpart of
// picker.isOpen(): the reader's swipe/step handlers consult it so a gesture over
// the open viewer can't walk articles behind it. (Keyboard input is handled by
// the capture-phase trap below, not by this flag.)
export function isOpen(): boolean {
   return opened
}

function ensureOverlay(): HTMLElement {
   if (overlay) return overlay
   const d = document.createElement("div")
   d.className = "srr-lightbox"
   d.setAttribute("role", "dialog")
   d.setAttribute("aria-modal", "true")

   // The stage is a real <button> wrapping the image rather than a click-handled
   // <div>: it makes the zoom toggle keyboard-operable (Tab to it, Enter/Space
   // activates) for free, instead of inventing a bespoke key for it.
   const s = document.createElement("button")
   s.type = "button"
   s.className = "srr-lightbox-stage"
   const img = document.createElement("img")
   img.className = "srr-lightbox-img"
   img.alt = ""
   // A mouse drag over the picture is a pan: the browser's own image drag
   // would take the pointer stream (pointercancel) after a few pixels.
   img.draggable = false
   s.appendChild(img)

   const x = btn("srr-lightbox-close", "close image viewer", "", () => close())
   // ✕ at the top right (user call 2026-10-24: the player and the lane sheet
   // keep ⌄); first in the DOM, so focus opens on it and Tab reaches it first.
   x.append(svgIcon("M6 6l12 12M18 6 6 18", "srr-dismiss-icon"))

   d.append(x, s)
   // Wired once, at build time — the viewer is hidden (display:none) whenever it
   // is closed, so these can never fire between opens.
   d.addEventListener("click", (e) => {
      if (e.target === d) close() // the backdrop itself, never the card
   })
   s.addEventListener("click", onStage)
   // Capture-phase, ahead of the stage/backdrop handlers: the click a drag's
   // release fires must neither toggle the zoom nor dismiss.
   d.addEventListener(
      "click",
      (e) => {
         if (!dragged) return
         disarmClickGuard()
         e.preventDefault()
         e.stopPropagation()
      },
      true,
   )
   // Non-passive on purpose: preventDefault is what keeps the browser's own
   // scroll/zoom off a touch the viewer is handling (see the module docblock).
   d.addEventListener("touchstart", onTouchStart, { passive: false })
   d.addEventListener("touchmove", onTouchMove, { passive: false })
   d.addEventListener("touchend", onTouchEnd, { passive: true })
   d.addEventListener("touchcancel", onTouchCancel, { passive: true })
   d.addEventListener("wheel", onWheel, { passive: false })
   d.addEventListener("pointerdown", onPointerDown)
   d.addEventListener("pointermove", onPointerMove)
   d.addEventListener("pointerup", onPointerEnd)
   d.addEventListener("pointercancel", onPointerEnd)

   document.body.appendChild(d)
   overlay = d
   stage = s
   viewImg = img
   closeBtn = x
   return d
}

// How far this image COULD be enlarged: its natural width over the width the
// fitted view is actually painting, clamped to [1, MAX_ZOOM].
function zoomFactor(): number {
   const natural = viewImg?.naturalWidth ?? 0
   const shown = viewImg?.clientWidth ?? 0
   if (!natural || !shown) return 1
   return Math.min(Math.max(natural / shown, 1), MAX_ZOOM)
}

const pct = (v: number) => Math.max(0, Math.min(100, v))

// The image's fitted (layout) size — client metrics never include the
// transform, so these stay the un-zoomed box while the picture is scaled.
function fitted(): { w: number; h: number } {
   return { w: viewImg?.clientWidth ?? 0, h: viewImg?.clientHeight ?? 0 }
}

// A pan moves the picture freely, scrim showing past its edges, until its own
// edge reaches the window's center: any point of it can be brought to the
// middle of the screen, the middle always shows it, and at the farthest corner
// it still covers a quarter of the screen (user call 2026-10-24: move it
// freely, as long as a significant part stays visible). The bound used to be
// the window's edge — the picture always covered the window — so its edges
// could never be looked at from the middle.
function clampPan(v: number, size: number, k: number): number {
   const m = (size * k) / 2
   return Math.min(m, Math.max(-m, v))
}

// The stage center in client coordinates — the anchor every gesture measures
// from. The stage never carries the transform, so its rect is layout geometry
// even mid-pinch (the image's own rect is not) — and whether it hugs the
// fitted image (un-zoomed) or fills the overlay (zoomed), both boxes center on
// the same point.
function stageCenter(): { x: number; y: number } {
   const r = stage!.getBoundingClientRect()
   return { x: r.left + r.width / 2, y: r.top + r.height / 2 }
}

// The ONE view writer: every gesture sets zoom + desired pan and lands here.
function applyView(): void {
   if (!viewImg || !overlay || !stage) return
   // styles.css grows the stage to the whole overlay while zoomed (the clip
   // window must enlarge with the picture — zooming through the fitted box
   // showed a 3x image through its own small window).
   if (zoom !== 1) {
      clearTimeout(unzoomTimer)
      unzoomTimer = undefined
      overlay.classList.add("srr-lightbox-zoomed")
   } else if (overlay.classList.contains("srr-lightbox-zoomed") && unzoomTimer === undefined) {
      // Back to fitted, the window shrinks only once the picture has: dropped
      // at once, it cut the still-scaled picture's edges off in one frame and
      // only then eased it down (the last wheel notch out, measured in Chrome).
      // A picture that is not animating — already fitted, or tracking a pinch
      // with the transition off — shrinks it now. A shrink already pending is
      // left alone: the events after the one that reached fitted (a fast
      // scroll's last notches, a trackpad's momentum) change nothing the
      // picture is easing toward, and each one used to drop the window early.
      const ms = viewImg.style.transform === "" ? 0 : parseFloat(getComputedStyle(viewImg).transitionDuration) * 1000
      if (ms > 0) unzoomTimer = setTimeout(unzoomWindow, ms + UNZOOM_PAD_MS)
      else unzoomWindow()
   }
   // What a click does: restore fitted from either side, or zoom in from it.
   stage.setAttribute("aria-label", zoom > 1 ? "shrink image" : "enlarge image")
   const { w, h } = fitted()
   // Fitted is centered: no pan survives zoom 1 (a pinch squeezed under it
   // mid-gesture still computes one from the fingers).
   panX = zoom === 1 ? 0 : clampPan(panX, w, zoom)
   panY = zoom === 1 ? 0 : clampPan(panY, h, zoom)
   viewImg.style.transform = zoom === 1 ? "" : `translate(${panX}px, ${panY}px) scale(${zoom})`
}

// The clip window back to the fitted box (styles.css), now.
function unzoomWindow(): void {
   clearTimeout(unzoomTimer)
   unzoomTimer = undefined
   overlay?.classList.remove("srr-lightbox-zoomed")
}

// Apply a zoom level with its origin (percentages within the image). Origin
// matters: zooming a wide diagram always about its centre hides whichever half
// the reader was pointing at.
function setZoom(k: number, ox = 50, oy = 50): void {
   if (!viewImg || !overlay || !stage) return
   zoom = k
   const { w, h } = fitted()
   panX = k === 1 ? 0 : (0.5 - ox / 100) * w * (k - 1)
   panY = k === 1 ? 0 : (0.5 - oy / 100) * h * (k - 1)
   applyView()
}

function onStage(e: MouseEvent): void {
   // A click off the picture is a dismiss, as on a fitted picture's backdrop:
   // while not fitted the stage takes the whole overlay (styles.css), so the
   // scrim around a shrunk or panned picture is the stage (user call
   // 2026-10-24: it used to restore fitted). Only a lone click: detail 0 is a
   // keyboard activation, no pointer; and a double-click's second click lands
   // while its first one's restore is shrinking the picture, where the picture
   // no longer is.
   if (e.detail === 1 && !onPicture(e.clientX, e.clientY)) {
      close()
      return
   }
   if (zoom !== 1) {
      setZoom(1)
      return
   }
   const k = zoomFactor()
   // Nothing left to reveal — the press reads as "dismiss", which is what a tap
   // on an already-full-size image means on a phone.
   if (k <= ZOOM_EPS) {
      close()
      return
   }
   // detail 0 = a keyboard activation of the stage button: no pointer position
   // to anchor on, so centre it.
   const r = viewImg?.getBoundingClientRect()
   const point = e.detail > 0 && r && r.width > 0 && r.height > 0
   setZoom(
      k,
      point ? pct(((e.clientX - r.left) / r.width) * 100) : 50,
      point ? pct(((e.clientY - r.top) / r.height) * 100) : 50,
   )
}

// Is a client point on the picture as painted (its box carries the transform)?
function onPicture(x: number, y: number): boolean {
   const r = viewImg?.getBoundingClientRect()
   return !!r && x >= r.left && x <= r.left + r.width && y >= r.top && y <= r.top + r.height
}

// The zoom's anchor for a client point: the point itself when it is on the
// picture, so the picture point under it stays under it; off the picture, the
// picture's own center, so a zoom aimed at the scrim scales it in place instead
// of sliding it toward the pointer or away (user call 2026-10-24). The view's
// geometry, not the painted box: mid-transition the paint lags the view.
function anchorAt(x: number, y: number): { x: number; y: number } {
   const c = stageCenter()
   const { w, h } = fitted()
   const cx = c.x + panX
   const cy = c.y + panY
   const on = Math.abs(x - cx) <= (w * zoom) / 2 && Math.abs(y - cy) <= (h * zoom) / 2
   return on ? { x, y } : { x: cx, y: cy }
}

// The click guard's end: a new press, a key, the click it was for, or the lapse.
function disarmClickGuard(): void {
   clearTimeout(swallowTimer)
   swallowTimer = undefined
   dragged = false
}

// A gesture that dragged has been released: its click comes now or never.
function armClickLapse(): void {
   if (!dragged) return
   clearTimeout(swallowTimer)
   swallowTimer = setTimeout(disarmClickGuard, SWALLOW_MS)
}

// ── Touch: pinch zoom + pan ───────────────────────────────────────────────────
// All four handlers stopPropagation — the modal owns its touches exactly as
// onKey owns the keyboard, and the document-level machine in gestures.ts must
// not track (or preventDefault, or cycle the filter off) a gesture aimed at
// the picture. jsdom has no Touch constructor, so like gestures.ts these read
// only `.length` and `clientX`/`clientY` off the touch lists.

function onTouchStart(e: TouchEvent): void {
   e.stopPropagation()
   if (e.touches.length === 2) {
      // Claim the gesture from the browser NOW, at the start: releasing it
      // mid-gesture (the gestures.ts heuristic) is too late — once the first
      // touchmove is cancelled the native zoom stays suppressed anyway.
      e.preventDefault()
      beginPinch(e.touches[0], e.touches[1])
   } else if (e.touches.length === 1) {
      disarmClickGuard()
      beginPan(e.touches[0])
      if (viewImg) viewImg.style.transition = "none"
   } else {
      touchMode = "none"
   }
}

// Seed a pinch from two fingers: their distance, the zoom it starts from, and
// the anchor (anchorAt their midpoint). Two paths begin one — a second finger
// down, and a third finger lifted from a pinch it had suspended.
function beginPinch(a: Touch, b: Touch): void {
   pinchDist = Math.hypot(a.clientX - b.clientX, a.clientY - b.clientY) || 1
   pinchZoom = zoom
   const mx = (a.clientX + b.clientX) / 2
   const my = (a.clientY + b.clientY) / 2
   const p = anchorAt(mx, my)
   const c = stageCenter()
   pinchOffX = p.x - mx
   pinchOffY = p.y - my
   pinchRelX = (p.x - c.x - panX) / zoom
   pinchRelY = (p.y - c.y - panY) / zoom
   touchMode = "pinch"
   dragged = true // a pinch is never a tap
   if (viewImg) viewImg.style.transition = "none" // track the fingers 1:1
}

// Seed a one-finger pan from `t`: the finger's origin plus the pan it starts
// from. Two paths begin one — a fresh single-finger touch, and the handover
// when a pinch releases one of its two fingers — and they must seed it the same
// way or the second would jump the picture by the pan already applied.
function beginPan(t: Touch): void {
   touchMode = "pan"
   panStartX = t.clientX
   panStartY = t.clientY
   panBaseX = panX
   panBaseY = panY
}

// End of touch input: drop the gesture and hand motion back to the stylesheet,
// so the NEXT tap-zoom eases again instead of snapping.
function releaseTouch(): void {
   touchMode = "none"
   viewImg?.style.removeProperty("transition")
}

function onTouchMove(e: TouchEvent): void {
   e.stopPropagation()
   if (touchMode === "pinch" && e.touches.length === 2) {
      e.preventDefault()
      const [a, b] = [e.touches[0], e.touches[1]]
      const dist = Math.hypot(a.clientX - b.clientX, a.clientY - b.clientY)
      zoom = Math.min(Math.max(pinchZoom * (dist / pinchDist), MIN_ZOOM), MAX_ZOOM)
      // The anchor keeps its place beside the midpoint, so moving both fingers
      // pans while spreading them zooms — one gesture.
      const c = stageCenter()
      panX = (a.clientX + b.clientX) / 2 + pinchOffX - c.x - pinchRelX * zoom
      panY = (a.clientY + b.clientY) / 2 + pinchOffY - c.y - pinchRelY * zoom
      applyView()
   } else if (touchMode === "pan" && e.touches.length === 1) {
      // Own the touch even at fitted size: the reader is still there behind the
      // scrim, and a drag over a modal must not scroll it.
      e.preventDefault()
      const dx = e.touches[0].clientX - panStartX
      const dy = e.touches[0].clientY - panStartY
      if (Math.abs(dx) > TAP_SLOP || Math.abs(dy) > TAP_SLOP) dragged = true
      if (zoom === 1) return // nothing to pan
      panX = panBaseX + dx
      panY = panBaseY + dy
      applyView()
   }
}

function onTouchEnd(e: TouchEvent): void {
   e.stopPropagation()
   if (touchMode === "pinch" && e.touches.length < 2) {
      // A release a hair off fitted reads as "back to normal" — the same
      // indistinguishability call ZOOM_EPS makes for the tap toggle.
      if (nearFitted(zoom)) setZoom(1)
      // One finger stayed down: the gesture continues as a pan from here.
      if (e.touches.length === 1) beginPan(e.touches[0])
   } else if (touchMode === "none" && e.touches.length === 2) {
      // A third finger suspended the pinch (onTouchStart); back to two, it
      // resumes from the view the fingers left.
      beginPinch(e.touches[0], e.touches[1])
   }
   if (e.touches.length === 0) {
      releaseTouch()
      armClickLapse()
   }
}

function onTouchCancel(e: TouchEvent): void {
   e.stopPropagation()
   if (zoom !== 1 && nearFitted(zoom)) setZoom(1)
   releaseTouch()
   armClickLapse()
}

// Within ZOOM_EPS of fitted, either side.
function nearFitted(k: number): boolean {
   return k <= ZOOM_EPS && k >= 1 / ZOOM_EPS
}

// ── Wheel: zoom about the pointer ─────────────────────────────────────────────
// Anywhere over the overlay, the scrim included: a modal's wheel is its own.
// The CSS transition stays on, so a mouse's notches ease like the tap toggle
// and a trackpad's stream of small steps is smoothed rather than stepped.

function onWheel(e: WheelEvent): void {
   // preventDefault keeps the reader from scrolling behind the scrim and the
   // page from zooming on ctrl+wheel; stopPropagation keeps list.ts's
   // document-level wheel watch from reading this as a scroll of the list.
   e.preventDefault()
   e.stopPropagation()
   const px =
      e.deltaMode === WheelEvent.DOM_DELTA_LINE
         ? WHEEL_LINE_PX
         : e.deltaMode === WheelEvent.DOM_DELTA_PAGE
           ? window.innerHeight
           : 1
   const step = -e.deltaY * px * WHEEL_RATE * (e.ctrlKey ? WHEEL_PINCH_GAIN : 1)
   const k = Math.min(
      Math.max(zoom * 2 ** Math.min(Math.max(step, -WHEEL_STEP_MAX), WHEEL_STEP_MAX), MIN_ZOOM),
      MAX_ZOOM,
   )
   // Fitted is a detent: a step toward it that lands near it, or crosses it,
   // lands on it, the pinch's release rule. Toward it only: a trackpad's first
   // small steps away land near it too, and snapping those back would leave
   // the picture stuck at fitted.
   if ((zoom > 1 && k < zoom && k <= ZOOM_EPS) || (zoom < 1 && k > zoom && k >= 1 / ZOOM_EPS)) {
      setZoom(1)
      return
   }
   // The pinch's anchor, with the pointer for the finger midpoint.
   const c = stageCenter()
   const p = anchorAt(e.clientX, e.clientY)
   const relX = (p.x - c.x - panX) / zoom
   const relY = (p.y - c.y - panY) / zoom
   zoom = k
   panX = p.x - c.x - relX * k
   panY = p.y - c.y - relY * k
   applyView()
   // A wheel under a held button re-seeds the drag from the view it left, or
   // the next move would put back the pan the press started from.
   if (mouseDrag) mouseDrag = { ...mouseDrag, x0: e.clientX, y0: e.clientY, baseX: panX, baseY: panY }
}

// ── Mouse: drag pans a zoomed picture ─────────────────────────────────────────
// The touch pan's shape on pointer events. Tracked from the press at any zoom,
// so a drag at fitted size is not a click either (the touch rule); only a
// zoomed picture moves. Captured once past TAP_SLOP and not at the press:
// capture retargets the release's click to the overlay, which is right for a
// drag (it is swallowed) and wrong for a click on the picture (it would read as
// a backdrop press and dismiss).

function onPointerDown(e: PointerEvent): void {
   // Any press is a new activation, never an earlier drag's click — the ✕'s
   // included, and a touch's (it fires before the touchstart that may re-arm).
   disarmClickGuard()
   if (e.pointerType === "touch" || e.button !== 0) return
   // The ✕ is a button to press, not a place to grab.
   if (closeBtn?.contains(e.target as Node)) return
   // No native image drag, no selection sweeping the page behind.
   e.preventDefault()
   mouseDrag = { id: e.pointerId, x0: e.clientX, y0: e.clientY, baseX: panX, baseY: panY }
   // Track the pointer 1:1, and the stylesheet's grabbing cursor while zoomed.
   overlay?.classList.add("srr-lightbox-dragging")
   if (viewImg) viewImg.style.transition = "none"
}

function onPointerMove(e: PointerEvent): void {
   if (mouseDrag?.id !== e.pointerId) return
   // The button came up where nothing saw it (released off the window before
   // the capture): the drag is over.
   if ((e.buttons & 1) === 0) {
      endMouseDrag()
      armClickLapse()
      return
   }
   const dx = e.clientX - mouseDrag.x0
   const dy = e.clientY - mouseDrag.y0
   if (!dragged && (Math.abs(dx) > TAP_SLOP || Math.abs(dy) > TAP_SLOP)) {
      dragged = true
      // Moves and the release keep coming past the window's edge. Optional:
      // jsdom has no pointer capture (picker.ts's grip, the same call).
      overlay?.setPointerCapture?.(e.pointerId)
   }
   if (zoom === 1) return // nothing to pan
   panX = mouseDrag.baseX + dx
   panY = mouseDrag.baseY + dy
   applyView()
}

function onPointerEnd(e: PointerEvent): void {
   if (mouseDrag?.id !== e.pointerId) return
   endMouseDrag()
   armClickLapse()
}

// Drop a mouse drag and hand motion back to the stylesheet: the release's own
// path, and open/close's, so a viewer closed mid-drag (Escape) keeps none.
function endMouseDrag(): void {
   mouseDrag = null
   overlay?.classList.remove("srr-lightbox-dragging")
   viewImg?.style.removeProperty("transition")
}

// A resize (a phone rotated) changes the fitted box the pan was clamped
// against: re-clamp, or a zoomed picture can be left wholly off the screen.
function onResize(): void {
   if (zoom !== 1) applyView()
}

// Capture phase + stopPropagation, the dialog discipline: app.ts's
// document-level keydown is bubble-phase, so stopping here is precisely what
// keeps Escape from ALSO toggling the surface underneath and the arrow keys
// from walking articles behind the image. A modal owns the keyboard for as
// long as it is up, so every key is swallowed, not just the ones handled here.
// Unless a dialog is shown over it (the session prompt an outbox flush raises,
// an error popup): that dialog is on top, its keys are its own, and dialog.ts
// already keeps them from the surfaces, so the viewer stands down.
function onKey(e: KeyboardEvent): void {
   if (topDialog() !== null) return
   e.stopPropagation()
   // A key is a new activation (Enter on the stage), unless a gesture is still
   // in progress: its release's click is yet to come.
   if (!mouseDrag && touchMode === "none") disarmClickGuard()
   if (e.key === "Escape") {
      e.preventDefault()
      close()
   } else if (e.key === "Tab" && overlay) {
      wrapTabFocus(e, overlay, "button")
   }
}

// Show `img` in the viewer — the body behind handleContentClick, kept a
// separate function so a future gallery affordance has a door that isn't a
// click event. Not exported: every caller today, tests included, comes through
// handleContentClick.
function open(img: HTMLImageElement): void {
   // currentSrc is what the browser actually resolved and painted — srcset is
   // stripped by the sanitizer, but a proxied/pack-relative src has already been
   // rewritten to an absolute URL on the element, so read it off the element
   // rather than re-deriving anything.
   const src = img.currentSrc || img.getAttribute("src") || ""
   if (!src) return
   if (opened) close() // never stack two viewers

   const d = ensureOverlay()
   origin = img
   // An <img> is not focusable by default; tabIndex -1 makes it a programmatic
   // focus target without adding it to the page's Tab order — the same trick
   // app.ts uses to focus the content host.
   img.tabIndex = -1

   viewImg!.src = src
   const alt = img.getAttribute("alt")?.trim() ?? ""
   viewImg!.alt = alt
   d.setAttribute("aria-label", alt ? `Image: ${alt}` : "Image viewer")
   // A gesture interrupted by the previous close must not leak into this open:
   // a stale `dragged` would swallow the first honest tap.
   touchMode = "none"
   disarmClickGuard()
   endMouseDrag()
   setZoom(1)

   d.classList.add("srr-open")
   opened = true
   document.addEventListener("keydown", onKey, true)
   window.addEventListener("resize", onResize)
   // Focus the ✕ rather than the stage: it is the escape hatch, and a ring drawn
   // around the whole picture on open reads as a rendering artifact.
   closeBtn!.focus()
}

export function close(): void {
   if (!opened) return
   document.removeEventListener("keydown", onKey, true)
   window.removeEventListener("resize", onResize)
   overlay?.classList.remove("srr-open")
   endMouseDrag()
   setZoom(1)
   unzoomWindow() // hidden: nothing to ease out of
   // Drop the picture: the spec keeps a replaced image painted until its
   // successor loads, so a reopen on an image still loading would show this
   // one (Chrome clears it itself; engines that follow the spec need this).
   viewImg?.removeAttribute("src")
   opened = false
   const back = origin
   origin = null
   // preventScroll: the article may have been scrolled far past the image while
   // the viewer covered it; handing focus back must not yank the page.
   // A re-render while the viewer was up leaves `back` detached — focus() is
   // then a harmless no-op.
   back?.focus({ preventScroll: true })
}

// handleContentClick is the ONE delegated listener app.ts registers on the
// content host. It claims bare content images and nothing else.
export function handleContentClick(e: MouseEvent): void {
   // plainClickLink is the gate the two link handlers on this host use: a plain
   // click (no modifier, primary button, not claimed by an earlier handler) on
   // an <img> inside the host. closest("img") is the target itself or nothing —
   // an <img> has no element children.
   const t = plainClickLink(e, "img")
   if (!t) return
   // An <img> wrapped in a link is a navigation control the author built; a
   // lightbox that swallowed it would silently break the article. Bare images —
   // the common case — are the ones with nothing else to do.
   if (t.closest("a[href]")) return
   // A dead image has no bytes to enlarge (sanitize.ts collapseBrokenMedia marks it;
   // CSS hides it, so this is belt and braces).
   if (t.classList.contains("srr-broken")) return
   e.preventDefault()
   open(t as HTMLImageElement)
}

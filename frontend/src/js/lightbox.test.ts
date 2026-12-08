import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest"
import { shimDialog } from "./testkit/dialog"

// lightbox.ts is the reader's image viewer (RDR7): ONE delegated click listener
// on the content host claims bare content images and opens a focus-trapped
// modal over the page. These tests drive it exactly as app.ts wires it — a
// .srr-content host with handleContentClick registered on it — and assert the
// contract that matters: what it claims, what it deliberately does NOT claim
// (linked images), that Escape closes it, that focus goes back to the
// originating <img>, and that no key reaches the surfaces underneath.

type Lightbox = typeof import("./lightbox")

const HOST = `<div class="srr-content"></div>`

const $overlay = () => document.querySelector<HTMLElement>(".srr-lightbox")
const $stage = () => document.querySelector<HTMLButtonElement>(".srr-lightbox-stage")!
const $img = () => document.querySelector<HTMLImageElement>(".srr-lightbox-img")!
const $close = () => document.querySelector<HTMLButtonElement>(".srr-lightbox-close")!
const isOpen = () => $overlay()?.classList.contains("srr-open") === true

// A keydown as the browser delivers it: dispatched at the focused element and
// bubbling up to the document handlers both app.ts and lightbox.ts register.
const key = (k: string, target: EventTarget = document.activeElement ?? document.body) =>
   target.dispatchEvent(new KeyboardEvent("keydown", { key: k, bubbles: true, cancelable: true }))

const clickAt = (el: Element, x = 0, y = 0, detail = 1) =>
   el.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, detail, clientX: x, clientY: y }))

// jsdom lays nothing out, so the natural/painted sizes the zoom decision reads
// are both 0 (⇒ "not zoomable"). Stub them to describe a picture that IS bigger
// than the box it is painted in.
function stubSizes(natural: number, shown: number): void {
   Object.defineProperty($img(), "naturalWidth", { value: natural, configurable: true })
   Object.defineProperty($img(), "clientWidth", { value: shown, configurable: true })
   Object.defineProperty($img(), "clientHeight", { value: shown, configurable: true })
   const box = () => ({ left: 0, top: 0, width: shown, height: shown }) as DOMRect
   $img().getBoundingClientRect = box
   // The gestures anchor on the STAGE's box (it never carries the transform),
   // stubbed here to the image's own box; stubWindow describes the grown one.
   $stage().getBoundingClientRect = box
}

// A zoomed stage stops hugging the image and takes the whole overlay
// (styles.css) — this describes that grown clip window, centered on the same
// point (200,200) the 400px image stubs put the picture at.
function stubWindow(w: number, h: number): void {
   $stage().getBoundingClientRect = () => ({ left: 200 - w / 2, top: 200 - h / 2, width: w, height: h }) as DOMRect
}

function wheel(deltaY: number, x = 200, y = 200, init: WheelEventInit = {}): WheelEvent {
   const e = new WheelEvent("wheel", { bubbles: true, cancelable: true, deltaY, clientX: x, clientY: y, ...init })
   $stage().dispatchEvent(e)
   return e
}

// The view as numbers, so the assertions hold whatever the CSSOM serializer
// does with the string the lightbox writes: jsdom 31, like browsers, drops a
// zero y (translate(50px) for translate(50px, 0px)) and keeps six significant
// digits, so a view read back holds a scale to K_DIGITS decimals and a pan to
// PX_DIGITS (toBeCloseTo's digits).
const K_DIGITS = 5
const PX_DIGITS = 2
function view(): { x: number; y: number; k: number } {
   const t = $img().style.transform
   if (t === "") return { x: 0, y: 0, k: 1 }
   const m = /^translate\((-?[\d.e-]+)px(?:, (-?[\d.e-]+)px)?\) scale\(([\d.e-]+)\)$/.exec(t)
   if (!m) throw new Error(`unexpected transform ${t}`)
   return { x: Number(m[1]), y: Number(m[2] ?? 0), k: Number(m[3]) }
}

describe("image lightbox", () => {
   let lightbox: Lightbox
   let host: HTMLElement

   // Build the article content the delegated handler sits over. Returns the
   // bare <img> the tests click.
   function seed(html: string): HTMLImageElement {
      host.innerHTML = html
      return host.querySelector("img")!
   }

   beforeEach(async () => {
      document.body.innerHTML = HOST
      vi.resetModules()
      lightbox = await import("./lightbox")
      host = document.querySelector<HTMLElement>(".srr-content")!
      host.addEventListener("click", lightbox.handleContentClick)
   })

   afterEach(() => {
      lightbox.close() // never leak an open viewer's document keydown listener
   })

   describe("what the delegated listener claims", () => {
      it("opens on a bare content image and mirrors its src + alt", () => {
         const img = seed(`<p>text</p><img src="http://cdn.test/pic.png" alt="a chart">`)
         img.click()
         expect(lightbox.isOpen()).toBe(true)
         expect(isOpen()).toBe(true)
         expect($img().getAttribute("src")).toBe("http://cdn.test/pic.png")
         expect($img().alt).toBe("a chart")
         // The dialog names itself with the picture's own description.
         expect($overlay()!.getAttribute("aria-label")).toBe("Image: a chart")
         expect($overlay()!.getAttribute("role")).toBe("dialog")
         expect($overlay()!.getAttribute("aria-modal")).toBe("true")
      })

      it("falls back to a generic dialog name when the image has no alt", () => {
         seed(`<img src="http://cdn.test/pic.png">`).click()
         expect($overlay()!.getAttribute("aria-label")).toBe("Image viewer")
      })

      it("leaves an <img> wrapped in a link alone — the author made it a control", () => {
         const img = seed(`<a href="http://example.com/full"><img src="http://cdn.test/pic.png"></a>`)
         // Swallow the navigation jsdom can't perform. Document-level and
         // BUBBLE phase, so it runs strictly after the host's handleContentClick
         // — the exemption under test must not be a defaultPrevented bail-out.
         const swallow = (e: Event) => e.preventDefault()
         document.addEventListener("click", swallow)
         try {
            img.click()
         } finally {
            document.removeEventListener("click", swallow)
         }
         expect(lightbox.isOpen()).toBe(false)
         expect($overlay()).toBeNull() // not even built
      })

      it("claims an <img> inside an <a> that has no href (no link behavior to keep)", () => {
         seed(`<a name="x"><img src="http://cdn.test/pic.png"></a>`).click()
         expect(lightbox.isOpen()).toBe(true)
      })

      it("ignores clicks that aren't on an image", () => {
         seed(`<p>text</p><img src="http://cdn.test/pic.png">`)
         host.querySelector("p")!.click()
         expect(lightbox.isOpen()).toBe(false)
      })

      it("ignores modified clicks and non-primary buttons", () => {
         const img = seed(`<img src="http://cdn.test/pic.png">`)
         for (const init of [
            { metaKey: true },
            { ctrlKey: true },
            { shiftKey: true },
            { altKey: true },
            { button: 1 },
         ]) {
            img.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, ...init }))
            expect(lightbox.isOpen()).toBe(false)
         }
      })

      it("ignores a click an earlier handler already claimed", () => {
         const img = seed(`<img src="http://cdn.test/pic.png">`)
         // sanitize.ts handleFragmentClick shares this host and runs first.
         host.addEventListener("click", (e) => e.preventDefault(), true)
         img.click()
         expect(lightbox.isOpen()).toBe(false)
      })

      it("ignores an image whose bytes failed to load", () => {
         const img = seed(`<img src="http://cdn.test/gone.png" class="srr-broken">`)
         img.click()
         expect(lightbox.isOpen()).toBe(false)
      })

      it("ignores a srcless image", () => {
         const img = seed(`<img alt="nothing">`)
         img.click()
         expect(lightbox.isOpen()).toBe(false)
      })
   })

   describe("closing", () => {
      it("Escape closes it and returns focus to the originating <img>", () => {
         const img = seed(`<img src="http://cdn.test/pic.png" alt="a chart">`)
         img.click()
         expect(document.activeElement).toBe($close())
         key("Escape")
         expect(lightbox.isOpen()).toBe(false)
         expect(isOpen()).toBe(false)
         expect(document.activeElement).toBe(img)
      })

      it("the ✕ closes it and returns focus to the originating <img>", () => {
         const img = seed(`<img src="http://cdn.test/pic.png">`)
         img.click()
         $close().click()
         expect(lightbox.isOpen()).toBe(false)
         expect(document.activeElement).toBe(img)
      })

      it("a press on the backdrop closes it; one on the image does not go through it", () => {
         const img = seed(`<img src="http://cdn.test/pic.png">`)
         img.click()
         clickAt($stage()) // the card, not the backdrop
         // Un-zoomable in jsdom (no layout) ⇒ the stage press reads as dismiss…
         expect(lightbox.isOpen()).toBe(false)
         img.click()
         clickAt($overlay()!)
         expect(lightbox.isOpen()).toBe(false)
      })

      it("close() on a closed viewer is a no-op (routing calls it unconditionally)", () => {
         const before = document.activeElement
         lightbox.close()
         expect(lightbox.isOpen()).toBe(false)
         expect(document.activeElement).toBe(before)
      })

      it("survives the article being re-rendered underneath it", () => {
         const img = seed(`<img src="http://cdn.test/pic.png">`)
         img.click()
         host.replaceChildren() // a navigation replaced the content host's children
         key("Escape")
         expect(lightbox.isOpen()).toBe(false) // focus-restore on a detached node is inert
      })

      it("never stacks two viewers", () => {
         const img = seed(`<img src="http://cdn.test/a.png"><img src="http://cdn.test/b.png">`)
         img.click()
         host.querySelectorAll("img")[1].click()
         expect(document.querySelectorAll(".srr-lightbox")).toHaveLength(1)
         expect($img().getAttribute("src")).toBe("http://cdn.test/b.png")
      })
   })

   describe("the modal owns the keyboard", () => {
      it("swallows every key so nothing reaches the surfaces underneath", () => {
         // app.ts's keymap is a document-level BUBBLE listener; the viewer's trap
         // is capture-phase, which is what stops the reader walking articles
         // behind an enlarged image.
         const underneath = vi.fn()
         document.addEventListener("keydown", underneath)
         try {
            seed(`<img src="http://cdn.test/pic.png">`).click()
            for (const k of ["ArrowRight", "ArrowLeft", "w", "s", "b", "u", "/"]) key(k, $close())
            expect(underneath).not.toHaveBeenCalled()
            // …including the Escape that dismisses it: app.ts's Escape toggles
            // reader ⇄ list, and closing the viewer must not also do that.
            key("Escape", $close())
            expect(underneath).not.toHaveBeenCalled()
            expect(lightbox.isOpen()).toBe(false)
         } finally {
            document.removeEventListener("keydown", underneath)
         }
      })

      it("stops swallowing once closed", () => {
         const underneath = vi.fn()
         document.addEventListener("keydown", underneath)
         try {
            const img = seed(`<img src="http://cdn.test/pic.png">`)
            img.click()
            key("Escape")
            key("ArrowRight", img)
            expect(underneath).toHaveBeenCalledTimes(1)
         } finally {
            document.removeEventListener("keydown", underneath)
         }
      })

      // A dialog shown over the viewer (the session prompt an outbox flush
      // raises, an error popup) is on top (D127): its keys are its own, and
      // dialog.ts keeps them from the surfaces.
      describe("under a dialog", () => {
         beforeAll(shimDialog)

         it("leaves a dialog shown over it its keys", async () => {
            const { openDialog, topDialog } = await import("./dialog")
            seed(`<img src="http://cdn.test/pic.png">`).click()
            const ok = document.createElement("button")
            const d = openDialog("srr-test", [ok])
            ok.focus()
            const heard = vi.fn()
            d.addEventListener("keydown", (e) => heard(e.key))
            key("Enter", ok)
            key("Tab", ok)
            expect(heard.mock.calls).toEqual([["Enter"], ["Tab"]])
            expect(document.activeElement).toBe(ok) // Tab is not wrapped into the viewer
            key("Escape", ok)
            expect(topDialog()).toBeNull() // the dialog's Escape dismissed it…
            expect(lightbox.isOpen()).toBe(true) // …and not the viewer beneath
            key("Escape")
            expect(lightbox.isOpen()).toBe(false)
         })
      })

      it("traps Tab between the ✕ and the stage", () => {
         seed(`<img src="http://cdn.test/pic.png">`).click()
         // Focus opens on the ✕ — first in the DOM, the escape hatch — and Tab
         // order follows it to the stage.
         expect(document.activeElement).toBe($close())
         const [first, last] = [...document.querySelectorAll(".srr-lightbox button")]
         expect([first, last]).toEqual([$close(), $stage()])
         // Tab from the last wraps to the first; Shift+Tab from the first to the last.
         $stage().focus()
         key("Tab", $stage())
         expect(document.activeElement).toBe($close())
         $close().dispatchEvent(
            new KeyboardEvent("keydown", { key: "Tab", shiftKey: true, bubbles: true, cancelable: true }),
         )
         expect(document.activeElement).toBe($stage())
      })
   })

   describe("zoom toggle", () => {
      it("enlarges toward the pressed point, then restores", () => {
         seed(`<img src="http://cdn.test/pic.png">`).click()
         stubSizes(1200, 400) // 3x available
         clickAt($stage(), 100, 300)
         // Tap at 25%/75% of a 400px box, 3x: the pressed point stays put, which
         // in the shared translate+scale model (center origin — pan and pinch
         // ride the same coordinates) is t = (center − point) · (k − 1).
         expect(view()).toEqual({ x: 200, y: -200, k: 3 })
         expect($overlay()!.classList.contains("srr-lightbox-zoomed")).toBe(true)
         expect($stage().getAttribute("aria-label")).toBe("shrink image")

         clickAt($stage(), 100, 300)
         expect($img().style.transform).toBe("")
         expect($overlay()!.classList.contains("srr-lightbox-zoomed")).toBe(false)
         expect($stage().getAttribute("aria-label")).toBe("enlarge image")
         expect(lightbox.isOpen()).toBe(true) // a zoom toggle is not a dismiss
      })

      describe("the clip window on the way out", () => {
         // jsdom resolves no stylesheet: this stands in for styles.css's
         // transform transition on .srr-lightbox-img.
         let restore: () => void
         function withTransition(duration: string): void {
            const spy = vi
               .spyOn(window, "getComputedStyle")
               .mockReturnValue({ transitionDuration: duration } as CSSStyleDeclaration)
            restore = () => spy.mockRestore()
         }
         beforeEach(() => vi.useFakeTimers())
         afterEach(() => {
            restore?.()
            vi.useRealTimers()
         })
         const zoomed = () => $overlay()!.classList.contains("srr-lightbox-zoomed")

         it("stays grown until the picture has shrunk back into the fitted box", () => {
            withTransition("0.18s")
            seed(`<img src="http://cdn.test/pic.png">`).click()
            stubSizes(1200, 400)
            clickAt($stage(), 100, 300)
            clickAt($stage(), 100, 300)
            expect($img().style.transform).toBe("")
            expect($stage().getAttribute("aria-label")).toBe("enlarge image")
            // Shrunk at once, the window cut the still-scaled picture's edges
            // off in one frame and only then shrank it.
            expect(zoomed()).toBe(true)
            vi.advanceTimersByTime(180)
            expect(zoomed()).toBe(true)
            vi.advanceTimersByTime(60)
            expect(zoomed()).toBe(false)
         })

         it("wheel events that leave the zoom at fitted leave the pending shrink alone", () => {
            // A trackpad keeps sending wheel events once the zoom is back to 1
            // (a sideways swipe: deltaY 0). Each used to cancel the wait and
            // shrink the window at once, cutting the edges off again.
            withTransition("0.18s")
            seed(`<img src="http://cdn.test/pic.png">`).click()
            stubSizes(1200, 400)
            clickAt($stage(), 200, 200) // 3x
            for (let i = 0; i < 8; i++) wheel(100, 120, 80) // 3 · 2^−1.6 < 1: the detent lands it on fitted
            expect($img().style.transform).toBe("")
            vi.advanceTimersByTime(100)
            for (let i = 0; i < 3; i++) wheel(0, 120, 80, { deltaX: 40 })
            expect($img().style.transform).toBe("")
            expect(zoomed()).toBe(true)
            // Timed from the step that reached fitted, not from the last event:
            // the events after it changed nothing the picture eases toward.
            vi.advanceTimersByTime(140)
            expect(zoomed()).toBe(false)
         })

         it("a zoom back in before then keeps it", () => {
            withTransition("0.18s")
            seed(`<img src="http://cdn.test/pic.png">`).click()
            stubSizes(1200, 400)
            clickAt($stage(), 200, 200)
            clickAt($stage(), 200, 200)
            vi.advanceTimersByTime(100)
            clickAt($stage(), 200, 200)
            vi.advanceTimersByTime(1000)
            expect(zoomed()).toBe(true)
            expect(view()).toEqual({ x: 0, y: 0, k: 3 })
         })

         it("with no transition to wait for (reduced motion, a tracked pinch) it shrinks at once", () => {
            withTransition("0s")
            seed(`<img src="http://cdn.test/pic.png">`).click()
            stubSizes(1200, 400)
            clickAt($stage(), 200, 200)
            clickAt($stage(), 200, 200)
            expect(zoomed()).toBe(false)
         })

         it("a viewer reopened right after a zoomed close is fitted, window included", () => {
            withTransition("0.18s")
            const img = seed(`<img src="http://cdn.test/pic.png">`)
            img.click()
            stubSizes(1200, 400)
            clickAt($stage(), 200, 200)
            key("Escape")
            img.click()
            expect(zoomed()).toBe(false)
            expect($img().style.transform).toBe("")
         })
      })

      it("centers the zoom for a keyboard activation (no pointer position)", () => {
         seed(`<img src="http://cdn.test/pic.png">`).click()
         stubSizes(1200, 400)
         clickAt($stage(), 0, 0, 0) // detail 0 = Enter/Space on the stage button
         expect(view()).toEqual({ x: 0, y: 0, k: 3 })
      })

      it("caps the enlargement", () => {
         seed(`<img src="http://cdn.test/pic.png">`).click()
         stubSizes(9000, 300) // 30x asked for
         clickAt($stage(), 0, 0)
         // Corner tap at the 4x cap: the tapped corner stays under the pointer,
         // (150 − 0) · (4 − 1) = 450, well inside the pan bound (the picture's
         // edge at the window's center: 300 · 4 / 2 = 600).
         expect(view()).toEqual({ x: 450, y: 450, k: 4 })
      })

      it("the second click of a double-click never dismisses", () => {
         // On a zoomed picture the first click restores fitted, and the second
         // came while the picture shrank: off its painted box, it closed the
         // viewer.
         seed(`<img src="http://cdn.test/pic.png">`).click()
         stubSizes(1200, 400)
         clickAt($stage(), 200, 200) // 3x
         clickAt($stage(), 200, 200) // fitted
         clickAt($stage(), 450, 200, 2) // detail 2, off the box
         expect(lightbox.isOpen()).toBe(true)
      })

      it("dismisses instead of zooming when the image is already shown full size", () => {
         seed(`<img src="http://cdn.test/pic.png">`).click()
         stubSizes(400, 400)
         clickAt($stage(), 0, 0)
         expect(lightbox.isOpen()).toBe(false)
      })

      it("reopens un-zoomed after a zoomed viewer is closed", () => {
         const img = seed(`<img src="http://cdn.test/pic.png">`)
         img.click()
         stubSizes(1200, 400)
         clickAt($stage(), 0, 0)
         key("Escape")
         img.click()
         expect($img().style.transform).toBe("")
         expect($overlay()!.classList.contains("srr-lightbox-zoomed")).toBe(false)
      })
   })

   describe("touch gestures (pinch zoom + pan)", () => {
      type Pt = { clientX: number; clientY: number }
      // gestures.test.ts's idiom: jsdom has no Touch/TouchEvent constructors,
      // but the handlers only read `.length` and `clientX`/`clientY` off
      // `touches`/`changedTouches`, so a plain Event with those defined drives
      // them exactly as the browser would.
      function touch(type: string, touches: Pt[], changed: Pt[] = touches): Event {
         const e = new Event(type, { bubbles: true, cancelable: true })
         Object.defineProperty(e, "touches", { value: touches, configurable: true })
         Object.defineProperty(e, "changedTouches", { value: changed, configurable: true })
         $stage().dispatchEvent(e)
         return e
      }
      const pt = (clientX: number, clientY: number): Pt => ({ clientX, clientY })

      // Open the viewer over a 400px box (stage rect 0,0→400,400) with 3x
      // natural headroom, unless a case says otherwise.
      function openAt(natural = 1200, shown = 400): void {
         seed(`<img src="http://cdn.test/pic.png">`).click()
         stubSizes(natural, shown)
      }
      // A symmetric spread about (200,200): dist 100 → 200, so 2x with the
      // midpoint (= the stage center) unmoved.
      function pinchTo2x(): void {
         touch("touchstart", [pt(150, 200), pt(250, 200)])
         touch("touchmove", [pt(100, 200), pt(300, 200)])
         touch("touchend", [], [pt(100, 200), pt(300, 200)])
      }

      it("a pinch zooms about the finger midpoint and holds after the lift", () => {
         openAt()
         touch("touchstart", [pt(150, 200), pt(250, 200)])
         const move = touch("touchmove", [pt(100, 200), pt(300, 200)])
         // Ours, not the browser's page zoom — native zoom would scale the
         // scrim and the ✕ too, and leave the PAGE zoomed after close.
         expect(move.defaultPrevented).toBe(true)
         expect(view()).toEqual({ x: 0, y: 0, k: 2 })
         expect($overlay()!.classList.contains("srr-lightbox-zoomed")).toBe(true)
         touch("touchend", [], [pt(100, 200), pt(300, 200)])
         expect(view()).toEqual({ x: 0, y: 0, k: 2 })
      })

      it("the image point under the pinch follows the midpoint — zoom and pan in one gesture", () => {
         openAt()
         touch("touchstart", [pt(150, 200), pt(250, 200)])
         // Same 2x spread, but the midpoint drifted 50px right: the picture
         // follows the fingers instead of zooming about a fixed center.
         touch("touchmove", [pt(150, 200), pt(350, 200)])
         expect(view()).toEqual({ x: 50, y: 0, k: 2 })
         touch("touchend", [], [pt(150, 200), pt(350, 200)])
      })

      it("caps the pinch at 4x and stops a pan with the picture's edge at the window's center", () => {
         openAt()
         touch("touchstart", [pt(190, 200), pt(210, 200)]) // dist 20
         touch("touchmove", [pt(0, 200), pt(400, 200)]) // dist 400 → 20x asked
         expect(view()).toEqual({ x: 0, y: 0, k: 4 })
         touch("touchend", [], [pt(0, 200), pt(400, 200)])
         // Drag far: the picture may leave the window's edge, but its own edge
         // stops at the window's center, 400 · 4 / 2 = 800, so it always
         // covers the middle of the screen.
         touch("touchstart", [pt(200, 200)])
         touch("touchmove", [pt(-1000, 200)])
         expect(view()).toEqual({ x: -800, y: 0, k: 4 })
         touch("touchend", [], [pt(-800, 200)])
      })

      it("a one-finger drag pans a zoomed image and owns the touch", () => {
         openAt()
         pinchTo2x()
         touch("touchstart", [pt(200, 200)])
         const move = touch("touchmove", [pt(150, 180)])
         // The article behind the scrim must not scroll under the pan.
         expect(move.defaultPrevented).toBe(true)
         expect(view()).toEqual({ x: -50, y: -20, k: 2 })
         touch("touchend", [], [pt(150, 180)])
      })

      it("a pinch released a hair above fitted snaps back", () => {
         openAt()
         touch("touchstart", [pt(150, 200), pt(250, 200)])
         touch("touchmove", [pt(149.5, 200), pt(250.5, 200)]) // 1.01x — under ZOOM_EPS
         expect(view()).toEqual({ x: 0, y: 0, k: 1.01 })
         touch("touchend", [], [pt(149.5, 200), pt(250.5, 200)])
         expect($img().style.transform).toBe("")
         expect($overlay()!.classList.contains("srr-lightbox-zoomed")).toBe(false)
      })

      it("a pinch in below fitted holds, down to 10%", () => {
         openAt()
         touch("touchstart", [pt(100, 200), pt(300, 200)]) // dist 200
         touch("touchmove", [pt(195, 200), pt(205, 200)]) // dist 10 → 0.05x asked
         expect(view()).toEqual({ x: 0, y: 0, k: 0.1 })
         touch("touchend", [], [pt(195, 200), pt(205, 200)])
         expect(view()).toEqual({ x: 0, y: 0, k: 0.1 })
      })

      it("a pinch released a hair below fitted snaps back", () => {
         openAt()
         touch("touchstart", [pt(100, 200), pt(300, 200)])
         touch("touchmove", [pt(100.5, 200), pt(299.5, 200)]) // 0.995x
         expect(view()).toEqual({ x: 0, y: 0, k: 0.995 })
         touch("touchend", [], [pt(100.5, 200), pt(299.5, 200)])
         expect($img().style.transform).toBe("")
      })

      it("a pinch that loses one finger continues as a pan", () => {
         openAt()
         touch("touchstart", [pt(150, 200), pt(250, 200)])
         touch("touchmove", [pt(100, 200), pt(300, 200)]) // 2x
         touch("touchend", [pt(300, 200)], [pt(100, 200)]) // left finger lifted
         touch("touchmove", [pt(250, 180)])
         expect(view()).toEqual({ x: -50, y: -20, k: 2 })
         touch("touchend", [], [pt(250, 180)])
      })

      it("the drag's finger-lift click is swallowed — a pan is not a tap", () => {
         openAt()
         pinchTo2x()
         touch("touchstart", [pt(200, 200)])
         touch("touchmove", [pt(150, 180)])
         touch("touchend", [], [pt(150, 180)])
         clickAt($stage(), 150, 180) // the click the lift synthesizes
         expect(lightbox.isOpen()).toBe(true)
         expect(view()).toEqual({ x: -50, y: -20, k: 2 }) // not un-zoomed
         clickAt($stage(), 200, 200) // a clean tap afterwards still toggles
         expect($img().style.transform).toBe("")
      })

      it("a drag at fitted size still owns the touch but leaves tap semantics alone", () => {
         openAt()
         touch("touchstart", [pt(200, 200)])
         const move = touch("touchmove", [pt(200, 260)])
         expect(move.defaultPrevented).toBe(true) // no scroll-behind through the scrim
         expect($img().style.transform).toBe("") // nothing to pan at 1x
         touch("touchend", [], [pt(200, 260)])
         clickAt($stage(), 200, 200) // the drag's own click is swallowed…
         expect(lightbox.isOpen()).toBe(true)
         expect($img().style.transform).toBe("")
         touch("touchstart", [pt(200, 200)])
         touch("touchend", [], [pt(200, 200)])
         clickAt($stage(), 200, 200) // …a clean tap still zooms
         expect(view()).toEqual({ x: 0, y: 0, k: 3 })
      })

      it("the pan bound is the picture's own, whatever the window", () => {
         openAt()
         // Zoomed, the stage takes the whole overlay (styles.css): an 800×400
         // viewport window around the 400×400 picture. At 2x the scaled image
         // (800×800) exactly fills the window's width, and a pan still moves it
         // off that edge: the scrim may show, the picture's middle stays.
         pinchTo2x()
         stubWindow(800, 400)
         touch("touchstart", [pt(200, 200)])
         touch("touchmove", [pt(50, -50)])
         expect(view()).toEqual({ x: -150, y: -250, k: 2 })
         // Its edge stops at the window's center on both axes: 800 / 2 = 400.
         touch("touchmove", [pt(-900, -900)])
         expect(view()).toEqual({ x: -400, y: -400, k: 2 })
         touch("touchend", [], [pt(-900, -900)])
      })

      it("a pinch's no-click guard does not outlive it: a mouse click on ✕ still closes", () => {
         // A pinch, like a pan, is never a tap, and the browser fires no click
         // after one: the guard it armed waited for the next click and
         // swallowed it, the ✕'s included (a touchscreen laptop's mouse).
         openAt()
         pinchTo2x()
         $close().dispatchEvent(
            new PointerEvent("pointerdown", { bubbles: true, cancelable: true, pointerType: "mouse", buttons: 1 }),
         )
         clickAt($close(), 10, 10)
         expect(lightbox.isOpen()).toBe(false)
      })

      it("nor does it swallow a keyboard activation", () => {
         openAt()
         pinchTo2x()
         key("Enter", $stage())
         clickAt($stage(), 0, 0, 0) // Enter on the stage: detail 0
         expect($img().style.transform).toBe("")
         expect(lightbox.isOpen()).toBe(true)
      })

      it("and it lapses on its own once the release is past", () => {
         vi.useFakeTimers()
         try {
            openAt()
            pinchTo2x()
            vi.advanceTimersByTime(500)
            clickAt($stage(), 200, 200) // a click with no press before it (assistive tech)
            expect($img().style.transform).toBe("")
         } finally {
            vi.useRealTimers()
         }
      })

      it("a third finger, lifted again, hands the gesture back to the pinch", () => {
         openAt()
         touch("touchstart", [pt(150, 200), pt(250, 200)])
         touch("touchmove", [pt(100, 200), pt(300, 200)]) // 2x
         touch("touchstart", [pt(100, 200), pt(300, 200), pt(200, 300)])
         touch("touchend", [pt(100, 200), pt(300, 200)], [pt(200, 300)])
         touch("touchmove", [pt(0, 200), pt(400, 200)]) // the two spread twice as far: 4x
         expect(view()).toEqual({ x: 0, y: 0, k: 4 })
         touch("touchend", [], [pt(0, 200), pt(400, 200)])
      })

      it("a pinch whose midpoint is off the picture zooms about its center, and follows the fingers", () => {
         // Anchored out on the scrim, the picture slid toward the fingers or
         // away from them as it scaled.
         openAt()
         touch("touchstart", [pt(-150, 200), pt(-50, 200)]) // midpoint (−100, 200): left of the 0→400 picture
         touch("touchmove", [pt(-200, 200), pt(0, 200)]) // 2x, the midpoint still
         expect(view()).toEqual({ x: 0, y: 0, k: 2 })
         touch("touchmove", [pt(-170, 210), pt(30, 210)]) // both fingers moved (30, 10)
         expect(view()).toEqual({ x: 30, y: 10, k: 2 })
         touch("touchend", [], [pt(-170, 210), pt(30, 210)])
      })

      it("touches inside the viewer never reach the document's gesture machine", () => {
         const seen = vi.fn()
         const types = ["touchstart", "touchmove", "touchend"]
         for (const t of types) document.addEventListener(t, seen)
         try {
            openAt()
            touch("touchstart", [pt(150, 200), pt(250, 200)])
            touch("touchmove", [pt(100, 200), pt(300, 200)])
            touch("touchend", [], [pt(100, 200), pt(300, 200)])
            expect(seen).not.toHaveBeenCalled()
         } finally {
            for (const t of types) document.removeEventListener(t, seen)
         }
      })
   })

   describe("wheel zoom", () => {
      // Open the viewer over a 400px box (stage rect 0,0→400,400, center
      // 200,200). An anchor inside the picture is never clamped: a pan stops
      // only once the picture's edge reaches the window's center.
      function openAt(): void {
         seed(`<img src="http://cdn.test/pic.png">`).click()
         stubSizes(1200, 400)
      }
      // The picture point (unscaled, from the center) under a client point.
      function under(x: number, y: number): { x: number; y: number } {
         const v = view()
         return { x: (x - 200 - v.x) / v.k, y: (y - 200 - v.y) / v.k }
      }

      it("a notch up zooms in about the pointer and owns the wheel", () => {
         openAt()
         const before = under(100, 300)
         const e = wheel(-100, 100, 300)
         // Not the reader's scroll behind the scrim, nor the page's zoom.
         expect(e.defaultPrevented).toBe(true)
         expect(view().k).toBeCloseTo(2 ** 0.2, K_DIGITS)
         expect($overlay()!.classList.contains("srr-lightbox-zoomed")).toBe(true)
         // The picture point under the pointer stays under it, notch after notch,
         // wherever the pointer moves between them.
         expect(under(100, 300).x).toBeCloseTo(before.x, PX_DIGITS)
         expect(under(100, 300).y).toBeCloseTo(before.y, PX_DIGITS)
         const next = under(300, 150)
         wheel(-100, 300, 150)
         expect(view().k).toBeCloseTo(2 ** 0.4, K_DIGITS)
         expect(under(300, 150).x).toBeCloseTo(next.x, PX_DIGITS)
         expect(under(300, 150).y).toBeCloseTo(next.y, PX_DIGITS)
      })

      it("notches back out return to fitted exactly", () => {
         openAt()
         for (let i = 0; i < 3; i++) wheel(-100, 120, 80)
         expect(view().k).toBeCloseTo(2 ** 0.6, K_DIGITS)
         for (let i = 0; i < 3; i++) wheel(100, 120, 80)
         // Float drift leaves a hair above 1, which reads as fitted.
         expect($img().style.transform).toBe("")
         expect($overlay()!.classList.contains("srr-lightbox-zoomed")).toBe(false)
         expect(lightbox.isOpen()).toBe(true)
         // Fitted is a detent, not a floor: the next notch out shrinks it.
         expect(wheel(100, 120, 80).defaultPrevented).toBe(true)
         expect(view().k).toBeCloseTo(2 ** -0.2, K_DIGITS)
         expect($overlay()!.classList.contains("srr-lightbox-zoomed")).toBe(true)
         // A click restores fitted, which enlarges it.
         expect($stage().getAttribute("aria-label")).toBe("enlarge image")
      })

      it("zooms out down to 10% of fitted", () => {
         openAt()
         for (let i = 0; i < 40; i++) wheel(100)
         expect(view()).toEqual({ x: 0, y: 0, k: 0.1 })
      })

      it("a step back toward fitted that reaches it lands on it, from below as from above", () => {
         openAt()
         wheel(5) // 2^−0.01: a trackpad's step out
         expect(view().k).toBeCloseTo(2 ** -0.01, K_DIGITS)
         wheel(-10) // back in past fitted: lands on it
         expect($img().style.transform).toBe("")
         wheel(-5) // and from above
         expect(view().k).toBeCloseTo(2 ** 0.01, K_DIGITS)
         wheel(10)
         expect($img().style.transform).toBe("")
      })

      it("a click off the picture closes, enlarged or shrunk", () => {
         // While not fitted the stage takes the whole overlay, so the scrim
         // around the picture is the stage: a click there is still a dismiss.
         // (jsdom paints nothing: the picture's box is the stubbed 0,0→400,400.)
         openAt()
         wheel(-100)
         clickAt($stage(), 450, 200)
         expect(lightbox.isOpen()).toBe(false)
         openAt()
         wheel(100)
         clickAt($stage(), 200, 450)
         expect(lightbox.isOpen()).toBe(false)
      })

      it("a keyboard activation off fitted restores it, never a dismiss", () => {
         openAt()
         wheel(-100)
         clickAt($stage(), 0, 0, 0) // detail 0: Enter/Space, no pointer position
         expect($img().style.transform).toBe("")
         expect(lightbox.isOpen()).toBe(true)
      })

      it("a click on a shrunk picture restores fitted, not a dismiss", () => {
         openAt()
         for (let i = 0; i < 3; i++) wheel(100)
         clickAt($stage(), 200, 200)
         expect($img().style.transform).toBe("")
         expect(lightbox.isOpen()).toBe(true)
      })

      it("caps at 4x", () => {
         openAt()
         for (let i = 0; i < 40; i++) wheel(-100, 120, 80)
         expect(view().k).toBe(4)
      })

      it("a wheel off the picture zooms about the picture's center, not the pointer", () => {
         // Anchored out on the scrim, the picture slid toward the pointer or
         // away from it as it scaled.
         openAt()
         wheel(-100, -100, 200) // left of the fitted 0→400 picture
         expect(view().k).toBeCloseTo(2 ** 0.2, K_DIGITS)
         expect([view().x, view().y]).toEqual([0, 0])
         // Shrunk to half about its center (100→300), then a notch in from
         // beside it: in place again.
         for (let i = 0; i < 6; i++) wheel(100)
         expect(view().k).toBeCloseTo(0.5, K_DIGITS)
         wheel(-100, 350, 200)
         expect(view().k).toBeCloseTo(0.5 * 2 ** 0.2, K_DIGITS)
         expect([view().x, view().y]).toEqual([0, 0])
      })

      it("a trackpad's small first steps in are not snapped back", () => {
         openAt()
         wheel(-1) // 2^0.002 — under ZOOM_EPS, but on the way in
         expect(view().k).toBeGreaterThan(1)
         for (let i = 0; i < 20; i++) wheel(-1)
         expect(view().k).toBeCloseTo(2 ** 0.042, K_DIGITS)
      })

      it("nor are its small first steps out", () => {
         openAt()
         for (let i = 0; i < 21; i++) wheel(1)
         expect(view().k).toBeCloseTo(2 ** -0.042, K_DIGITS)
      })

      it("a line is 25px (Firefox's notch) and a page the viewport's height", () => {
         openAt()
         wheel(-4, 200, 200, { deltaMode: WheelEvent.DOM_DELTA_LINE })
         expect(view().k).toBeCloseTo(2 ** 0.2, K_DIGITS)
         const inH = Object.getOwnPropertyDescriptor(window, "innerHeight")!
         Object.defineProperty(window, "innerHeight", { configurable: true, value: 100 })
         try {
            wheel(-1, 200, 200, { deltaMode: WheelEvent.DOM_DELTA_PAGE })
         } finally {
            Object.defineProperty(window, "innerHeight", inH)
         }
         expect(view().k).toBeCloseTo(2 ** 0.4, K_DIGITS)
      })

      it("ctrl+wheel — a trackpad pinch — gets 10x, capped at √2 per event", () => {
         openAt()
         const e = wheel(-10, 200, 200, { ctrlKey: true })
         expect(e.defaultPrevented).toBe(true) // never the page's own zoom
         expect(view().k).toBeCloseTo(2 ** 0.2, K_DIGITS)
         // Ctrl over a MOUSE notch would be 2^2: one event never goes past 2^0.5.
         wheel(-100, 200, 200, { ctrlKey: true })
         expect(view().k).toBeCloseTo(2 ** 0.7, K_DIGITS)
      })

      it("a press after a wheel zoom restores fitted", () => {
         openAt()
         wheel(-100, 100, 100)
         clickAt($stage(), 100, 100)
         expect($img().style.transform).toBe("")
         expect(lightbox.isOpen()).toBe(true)
      })

      it("the wheel never reaches the document's listeners", () => {
         // list.ts watches document wheels to tell a user scroll from its own.
         const seen = vi.fn()
         document.addEventListener("wheel", seen)
         try {
            openAt()
            wheel(-100)
            expect(seen).not.toHaveBeenCalled()
         } finally {
            document.removeEventListener("wheel", seen)
         }
      })
   })

   describe("mouse drag pan", () => {
      // A mouse's pointer events as the browser delivers them: buttons held
      // until the up, button −1 on a move (no button changed).
      function ptr(type: string, x: number, y: number, init: PointerEventInit = {}, at?: Element): PointerEvent {
         const e = new PointerEvent(type, {
            bubbles: true,
            cancelable: true,
            pointerId: 1,
            pointerType: "mouse",
            button: type === "pointermove" ? -1 : 0,
            buttons: type === "pointerup" ? 0 : 1,
            clientX: x,
            clientY: y,
            ...init,
         })
         ;(at ?? $stage()).dispatchEvent(e)
         return e
      }
      // A plain click: press, release, and the click the release fires.
      function press(x: number, y: number): void {
         ptr("pointerdown", x, y)
         ptr("pointerup", x, y)
         clickAt($stage(), x, y)
      }
      // The 400px box of the other suites (stage rect 0,0→400,400), zoomed 3x
      // about its center: 400 · (3 − 1) / 2 = 400px of pan per side.
      function openAt(): void {
         seed(`<img src="http://cdn.test/pic.png">`).click()
         stubSizes(1200, 400)
      }
      function openZoomed(): void {
         openAt()
         press(200, 200)
         expect(view()).toEqual({ x: 0, y: 0, k: 3 })
      }

      it("a drag pans a zoomed picture 1:1, and its release is not a click", () => {
         openZoomed()
         // Ours: no native image drag, no selection sweeping the page.
         expect(ptr("pointerdown", 200, 200).defaultPrevented).toBe(true)
         ptr("pointermove", 150, 180)
         expect(view()).toEqual({ x: -50, y: -20, k: 3 })
         ptr("pointermove", 120, 260)
         expect(view()).toEqual({ x: -80, y: 60, k: 3 })
         ptr("pointerup", 120, 260)
         clickAt($stage(), 120, 260) // the click the release fires
         expect(lightbox.isOpen()).toBe(true)
         expect(view()).toEqual({ x: -80, y: 60, k: 3 })
         press(120, 260) // a clean click afterwards still restores
         expect($img().style.transform).toBe("")
      })

      it("a drag goes past the window's edge until the picture's edge reaches its center", () => {
         openZoomed()
         ptr("pointerdown", 200, 200)
         ptr("pointermove", 650, -150)
         expect(view()).toEqual({ x: 450, y: -350, k: 3 }) // past the old edge bound, 400
         ptr("pointermove", 1100, -900)
         expect(view()).toEqual({ x: 600, y: -600, k: 3 }) // 400 · 3 / 2
         ptr("pointerup", 1100, -900)
      })

      it("a press that wanders under the slop is still a click", () => {
         openZoomed()
         ptr("pointerdown", 200, 200)
         ptr("pointermove", 205, 197)
         ptr("pointerup", 205, 197)
         clickAt($stage(), 205, 197)
         expect($img().style.transform).toBe("")
         expect(lightbox.isOpen()).toBe(true)
      })

      it("at fitted size a drag pans nothing and is not a click either", () => {
         openAt()
         ptr("pointerdown", 200, 200)
         ptr("pointermove", 260, 200)
         expect($img().style.transform).toBe("")
         ptr("pointerup", 260, 200)
         clickAt($stage(), 260, 200)
         expect(lightbox.isOpen()).toBe(true)
         expect($img().style.transform).toBe("")
         press(200, 200) // a clean click still zooms
         expect(view()).toEqual({ x: 0, y: 0, k: 3 })
      })

      it("a drag from the scrim pans too, and its release does not dismiss", () => {
         openZoomed()
         const scrim = $overlay()!
         ptr("pointerdown", 5, 5, {}, scrim)
         ptr("pointermove", 45, 25, {}, scrim)
         expect(view()).toEqual({ x: 40, y: 20, k: 3 })
         ptr("pointerup", 45, 25, {}, scrim)
         clickAt(scrim, 45, 25)
         expect(lightbox.isOpen()).toBe(true)
      })

      it("the ✕ stays a click", () => {
         openZoomed()
         expect(ptr("pointerdown", 10, 10, {}, $close()).defaultPrevented).toBe(false)
         ptr("pointermove", 40, 10, {}, $close())
         expect(view()).toEqual({ x: 0, y: 0, k: 3 })
         ptr("pointerup", 40, 10, {}, $close())
         $close().click()
         expect(lightbox.isOpen()).toBe(false)
      })

      it("a touch's pointers and the other buttons are not mouse drags", () => {
         // A touch is the touch handlers' (its pointer events fire as well).
         openZoomed()
         for (const init of [{ pointerType: "touch" }, { button: 2, buttons: 2 }]) {
            ptr("pointerdown", 200, 200, init)
            ptr("pointermove", 100, 100, init)
            ptr("pointerup", 100, 100, init)
            expect(view()).toEqual({ x: 0, y: 0, k: 3 })
         }
      })

      it("tracks with the transition off and the dragging class on, then hands both back", () => {
         openZoomed()
         ptr("pointerdown", 200, 200)
         ptr("pointermove", 150, 180)
         expect($img().style.transition).toBe("none")
         expect($overlay()!.classList.contains("srr-lightbox-dragging")).toBe(true)
         ptr("pointerup", 150, 180)
         expect($img().style.transition).toBe("")
         expect($overlay()!.classList.contains("srr-lightbox-dragging")).toBe(false)
      })

      it("a drag whose button came up unseen ends at the next move", () => {
         openZoomed()
         ptr("pointerdown", 200, 200)
         ptr("pointermove", 150, 180)
         ptr("pointermove", 100, 100, { buttons: 0 }) // released off the window, uncaptured
         expect(view()).toEqual({ x: -50, y: -20, k: 3 })
         expect($overlay()!.classList.contains("srr-lightbox-dragging")).toBe(false)
      })

      it("a viewer closed mid-drag reopens with no drag in it", () => {
         openZoomed()
         ptr("pointerdown", 200, 200)
         ptr("pointermove", 150, 180)
         key("Escape")
         expect(lightbox.isOpen()).toBe(false)
         openAt()
         expect($overlay()!.classList.contains("srr-lightbox-dragging")).toBe(false)
         expect($img().style.transition).toBe("")
         ptr("pointermove", 100, 100)
         expect($img().style.transform).toBe("")
      })

      it("a wheel off a panned picture zooms it in place", () => {
         openZoomed()
         ptr("pointerdown", 200, 200)
         ptr("pointermove", 800, 200)
         ptr("pointerup", 800, 200)
         expect(view()).toEqual({ x: 600, y: 0, k: 3 }) // its left edge at the center, 200
         wheel(-100, 100, 200) // left of it: scrim
         expect(view().k).toBeCloseTo(3 * 2 ** 0.2, K_DIGITS)
         expect([view().x, view().y]).toEqual([600, 0])
      })

      it("a resize re-clamps a zoomed pan to the new fitted size", () => {
         // Rotating a phone while zoomed: the pan, in pixels, was clamped
         // against the old fitted box and could leave the picture wholly off
         // the screen until the next gesture.
         openZoomed() // 3x over 400: a pan of up to 600
         ptr("pointerdown", 200, 200)
         ptr("pointermove", 900, 200)
         ptr("pointerup", 900, 200)
         expect(view()).toEqual({ x: 600, y: 0, k: 3 })
         stubSizes(600, 200) // the fitted box halves: up to 300
         window.dispatchEvent(new Event("resize"))
         expect(view()).toEqual({ x: 300, y: 0, k: 3 })
      })

      it("a wheel mid-drag re-seeds the drag from the new view", () => {
         openZoomed()
         ptr("pointerdown", 250, 220)
         ptr("pointermove", 300, 250)
         expect(view()).toEqual({ x: 50, y: 30, k: 3 })
         wheel(100, 300, 250) // a notch out, about the pointer
         const v = view()
         expect(v.k).toBeCloseTo(3 * 2 ** -0.2, K_DIGITS)
         // Moved on 10px from where the wheel left it: 10px more pan, never a
         // jump back to the pan the press started from plus the whole travel.
         ptr("pointermove", 310, 250)
         expect(view().x).toBeCloseTo(v.x + 10, PX_DIGITS)
         expect(view().y).toBeCloseTo(v.y, PX_DIGITS)
         ptr("pointerup", 310, 250)
      })
   })
})

import { afterAll, beforeAll, beforeEach, describe, expect, it } from "vitest"
import type { Browser, Page } from "puppeteer"

import { startDrr, type DrrServe } from "../drr-serve"
import { feedServer, type FeedServer } from "../harness"
import { pubDate, rssFeed, type FeedItem } from "../fixtures"
import { clickRow, launchBrowser, waitList, waitReader } from "./helpers"
import { api, openPage } from "./kit"

// The image lightbox (RDR7) in a REAL browser. jsdom can prove the module's
// logic but not the two things that actually decide whether this feature works:
// real focus semantics (Escape must hand focus back to the <img> that opened the
// viewer) and real event ordering (the viewer's capture-phase key trap sitting in
// front of app.ts's document-level reader keymap). Both are asserted here over a
// real store whose article carries a real, loading image.

// The per-file proxy's origin (drr-serve.ts, D38), assigned in beforeAll.
let baseUrl = ""

// A big SVG: text, so the canned feed server can serve it as a plain string
// body, and 2000px wide so it is genuinely larger than the box the viewer fits
// it into (⇒ the zoom toggle has something to do).
const PIC = `<svg xmlns="http://www.w3.org/2000/svg" width="2000" height="1500"><rect width="2000" height="1500" fill="#4488cc"/></svg>`

const $viewerOpen = (p: Page) =>
   p.evaluate(() => document.querySelector(".srr-lightbox")?.classList.contains("srr-open") === true)
const $viewerSrc = (p: Page) => p.evaluate(() => document.querySelector(".srr-lightbox-img")?.getAttribute("src"))
const $title = (p: Page) => p.$eval(".srr-title", (e) => e.textContent)
// Is the focused element the article's own <img>? (Focus identity, not a selector
// match — the point of the assertion is that it is THAT element.)
const $focusIsArticleImg = (p: Page) =>
   p.evaluate(() => document.activeElement === document.querySelector(".srr-content img"))

// The reader is showing `title` AND its content image has actually decoded — a
// broken image is hidden by CSS, so clicking one would fail for the wrong reason.
const waitArticleImage = (p: Page, title: string) =>
   p.waitForFunction(
      (want) => {
         if (document.querySelector(".srr-title")?.textContent !== want) return false
         const img = document.querySelector(".srr-content img") as HTMLImageElement | null
         return !!img && img.complete && img.naturalWidth > 0
      },
      { timeout: 20000 },
      title,
   )

const clickArticleImage = (p: Page, selector = ".srr-content img") =>
   p.evaluate((s) => (document.querySelector(s) as HTMLElement | null)?.click(), selector)

describe("browser: content image lightbox", () => {
   let d: DrrServe
   let feeds: FeedServer
   let browser: Browser

   beforeAll(async () => {
      // Route table first so the article bodies can point at the live port.
      feeds = await feedServer({ "/pic.svg": { body: PIC, type: "image/svg+xml" } })
      const items: FeedItem[] = [
         {
            title: "bare image",
            link: "http://example.com/pics/0",
            guid: "pics-0",
            pubDate: pubDate(0),
            content: `<p>lead paragraph</p><img src="${feeds.url}/pic.svg" alt="a wide chart">`,
         },
         {
            // The exemption: an <img> the author wrapped in a link is a
            // navigation control, and the viewer must leave it alone.
            title: "linked image",
            link: "http://example.com/pics/1",
            guid: "pics-1",
            pubDate: pubDate(1),
            content: `<p>lead paragraph</p><a href="http://example.com/full"><img src="${feeds.url}/pic.svg" alt="linked chart"></a>`,
         },
      ]
      feeds.set("/pics.xml", rssFeed("Pics", items))

      d = await startDrr()
      baseUrl = d.baseUrl
      await d.drr("feed", "add", "-t", "Pics", "-u", `${feeds.url}/pics.xml`)
      await d.drr("fetch")

      browser = await launchBrowser()
   })

   // Reading marks articles read on the server, which every case shares.
   beforeEach(() => api(d).reset())

   afterAll(async () => {
      await browser?.close()
      await d?.stop()
      await feeds?.close()
   })

   const open = () => openPage(browser, baseUrl, { wait: waitList })

   it("opens on a bare content image, and Escape closes it with focus back on the image", async () => {
      const [page, close] = await open()
      try {
         await clickRow(page, "bare image")
         await waitReader(page)
         await waitArticleImage(page, "bare image")

         await clickArticleImage(page)
         expect(await $viewerOpen(page)).toBe(true)
         expect(await $viewerSrc(page)).toBe(`${feeds.url}/pic.svg`)

         await page.keyboard.press("Escape")
         expect(await $viewerOpen(page)).toBe(false)
         // Focus returns to the originating <img> — and the Escape that closed
         // the viewer did NOT also drop the reader back to the list.
         expect(await $focusIsArticleImg(page)).toBe(true)
         expect(await $title(page)).toBe("bare image")
      } finally {
         await close()
      }
   })

   it("uses the whole viewport, fitted and zoomed, with the ✕ at its top right", async () => {
      const [page, close] = await open()
      try {
         await clickRow(page, "bare image")
         await waitReader(page)
         await waitArticleImage(page, "bare image")
         await clickArticleImage(page)

         const box = (sel: string) =>
            page.$eval(sel, (e) => {
               const r = e.getBoundingClientRect()
               return [r.left, r.top, r.right, r.bottom].map(Math.round)
            })
         const vp = await page.evaluate(() => [0, 0, window.innerWidth, window.innerHeight])
         // The picture is 4:3 like the suite's 800×600 viewport: fitted, it
         // reaches every edge — no margin of scrim around it.
         expect(await box(".srr-lightbox-img")).toEqual(vp)
         // Zoomed, the clip window is the whole viewport too.
         await page.$eval(".srr-lightbox-stage", (e) => (e as HTMLElement).click())
         expect(await box(".srr-lightbox-stage")).toEqual(vp)
         // The ✕ floats over the picture at the top right, fully on screen.
         const [l, t, r, b] = await box(".srr-lightbox-close")
         expect(l).toBeGreaterThan(vp[2] / 2)
         expect(t).toBeGreaterThan(0)
         expect(r).toBeLessThan(vp[2])
         expect(b).toBeLessThan(vp[3] / 2)
      } finally {
         await close()
      }
   })

   it("swallows the reader keymap while it is open", async () => {
      const [page, close] = await open()
      try {
         await clickRow(page, "bare image")
         await waitReader(page)
         await waitArticleImage(page, "bare image")
         await clickArticleImage(page)
         expect(await $viewerOpen(page)).toBe(true)

         // ← / → walk articles in the reader. Behind an open viewer they must do
         // nothing at all: same article, viewer still up.
         await page.keyboard.press("ArrowLeft")
         await page.keyboard.press("ArrowRight")
         expect(await $viewerOpen(page)).toBe(true)
         expect(await $title(page)).toBe("bare image")
      } finally {
         await close()
      }
   })

   it("enlarges on a press inside the viewer and restores on the next", async () => {
      const [page, close] = await open()
      try {
         await clickRow(page, "bare image")
         await waitReader(page)
         await waitArticleImage(page, "bare image")
         await clickArticleImage(page)

         const zoomed = await page.evaluate(() => {
            const stage = document.querySelector(".srr-lightbox-stage") as HTMLElement
            stage.click()
            return {
               transform: (document.querySelector(".srr-lightbox-img") as HTMLElement).style.transform,
               flagged: document.querySelector(".srr-lightbox")!.classList.contains("srr-lightbox-zoomed"),
               stageW: stage.getBoundingClientRect().width,
               viewportW: window.innerWidth,
            }
         })
         // translate + scale since the pinch/pan work: tap zoom, pinch and pan
         // all share one center-origin translate+scale model.
         expect(zoomed.transform).toMatch(/scale\(/)
         expect(zoomed.flagged).toBe(true)
         // The clip window grows with the zoom: the stage stops hugging the
         // fitted image and takes the whole overlay (the viewport) —
         // only a real layout engine can vouch for this.
         expect(zoomed.stageW).toBeGreaterThan(zoomed.viewportW * 0.9)
         // Still open — a zoom toggle is not a dismissal.
         expect(await $viewerOpen(page)).toBe(true)

         const restored = await page.evaluate(() => {
            ;(document.querySelector(".srr-lightbox-stage") as HTMLElement).click()
            return (document.querySelector(".srr-lightbox-img") as HTMLElement).style.transform
         })
         expect(restored).toBe("")
         expect(await $viewerOpen(page)).toBe(true)
      } finally {
         await close()
      }
   })

   it("zooms with the wheel about the pointer, and the wheel is the viewer's", async () => {
      const [page, close] = await open()
      try {
         await clickRow(page, "bare image")
         await waitReader(page)
         await waitArticleImage(page, "bare image")
         await clickArticleImage(page)

         // The pointer at the fitted picture's upper-left quarter point; the
         // transition is off so the boxes read here are the settled ones.
         const at = await page.evaluate(() => {
            const img = document.querySelector(".srr-lightbox-img") as HTMLElement
            img.style.transition = "none"
            const r = img.getBoundingClientRect()
            // Whether the browser honoured the preventDefault: a passive
            // listener's would be ignored, and the reader would scroll behind.
            const w = window as unknown as { __wheelPrevented: boolean[] }
            w.__wheelPrevented = []
            window.addEventListener("wheel", (e) => setTimeout(() => w.__wheelPrevented.push(e.defaultPrevented)), true)
            return { x: r.left + r.width / 4, y: r.top + r.height / 4 }
         })
         await page.mouse.move(at.x, at.y)
         await page.mouse.wheel({ deltaY: -100 })
         await page.waitForFunction(
            () => (window as unknown as { __wheelPrevented: boolean[] }).__wheelPrevented.length > 0,
         )

         const zoomed = await page.evaluate(
            (p) => {
               const img = document.querySelector(".srr-lightbox-img") as HTMLElement
               const r = img.getBoundingClientRect()
               return {
                  transform: img.style.transform,
                  flagged: document.querySelector(".srr-lightbox")!.classList.contains("srr-lightbox-zoomed"),
                  // Where the pointer sits within the picture, as fractions.
                  fx: (p.x - r.left) / r.width,
                  fy: (p.y - r.top) / r.height,
                  prevented: (window as unknown as { __wheelPrevented: boolean[] }).__wheelPrevented,
               }
            },
            { x: at.x, y: at.y },
         )
         expect(zoomed.transform).toMatch(/scale\(1\.\d+\)/)
         expect(zoomed.flagged).toBe(true)
         // The picture point under the pointer stayed under it.
         expect(zoomed.fx).toBeCloseTo(0.25, 2)
         expect(zoomed.fy).toBeCloseTo(0.25, 2)
         expect(zoomed.prevented.every(Boolean)).toBe(true)
         expect(await $viewerOpen(page)).toBe(true)

         // A notch back out lands on fitted.
         await page.mouse.wheel({ deltaY: 100 })
         await page.waitForFunction(
            () => (document.querySelector(".srr-lightbox-img") as HTMLElement).style.transform === "",
         )
         expect(await $viewerOpen(page)).toBe(true)
      } finally {
         await close()
      }
   })

   it("drags a zoomed picture with the mouse, and the release is not a click", async () => {
      const [page, close] = await open()
      try {
         await clickRow(page, "bare image")
         await waitReader(page)
         await waitArticleImage(page, "bare image")
         await clickArticleImage(page)

         // A real click at the picture's center zooms it about that point.
         const c = await page.evaluate(() => {
            const r = document.querySelector(".srr-lightbox-img")!.getBoundingClientRect()
            return { x: r.left + r.width / 2, y: r.top + r.height / 2 }
         })
         await page.mouse.click(c.x, c.y)
         const pan = () =>
            page.evaluate(() => {
               const t = (document.querySelector(".srr-lightbox-img") as HTMLElement).style.transform
               const m = /^translate\((-?[\d.e-]+)px, (-?[\d.e-]+)px\) scale\(([\d.e-]+)\)$/.exec(t)
               return m ? { x: Number(m[1]), y: Number(m[2]), k: Number(m[3]) } : null
            })
         const before = await pan()
         expect(before!.k).toBeGreaterThan(1)

         // Press, drag up and left in steps, release. A native image drag
         // would end the pointer stream (pointercancel) a few pixels in.
         await page.mouse.move(c.x, c.y)
         await page.mouse.down()
         // No tactile press dip: the global button rule shrank the whole
         // picture under the pointer (read past its 0.09s transition).
         await new Promise((r) => setTimeout(r, 150))
         expect(await page.$eval(".srr-lightbox-stage", (s) => getComputedStyle(s).transform)).toBe("none")
         await page.mouse.move(c.x - 80, c.y - 50, { steps: 8 })
         const mid = await pan()
         expect(mid!.x).toBeCloseTo(before!.x - 80, 1)
         expect(mid!.y).toBeCloseTo(before!.y - 50, 1)
         expect(
            await page.evaluate(() =>
               document.querySelector(".srr-lightbox")!.classList.contains("srr-lightbox-dragging"),
            ),
         ).toBe(true)
         await page.mouse.up()

         // The release's click is swallowed: still open, still where the drag left it.
         expect(await $viewerOpen(page)).toBe(true)
         expect(await pan()).toEqual(mid)
         expect(
            await page.evaluate(() =>
               document.querySelector(".srr-lightbox")!.classList.contains("srr-lightbox-dragging"),
            ),
         ).toBe(false)

         // A plain click afterwards still restores fitted.
         await page.mouse.click(c.x - 80, c.y - 50)
         expect(await pan()).toBeNull()
         expect(await $viewerOpen(page)).toBe(true)
      } finally {
         await close()
      }
   })

   // Zoom in `inNotches` at the picture's 30% point and back out `preOut`, let
   // it settle, then record every frame for 500ms while `out` more notches go
   // out, and `sideways` sideways wheel events after them, as fast as the
   // input arrives: once the clip window has shrunk from its zoomed size, the
   // picture must already fit the fitted box. Dropping the window at once cut
   // the still-scaled picture's edges off in one frame, and only then eased it
   // down.
   async function zoomOut(inNotches: number, preOut: number, out: number, sideways = 0): Promise<void> {
      // Wider than the picture's 4:3, so the fitted picture leaves the zoomed
      // window room to grow on one axis.
      const [page, close] = await openPage(browser, baseUrl, { wait: waitList, viewport: { width: 1200, height: 600 } })
      try {
         await clickRow(page, "bare image")
         await waitReader(page)
         await waitArticleImage(page, "bare image")
         await clickArticleImage(page)

         const at = await page.evaluate(() => {
            const r = document.querySelector(".srr-lightbox-img")!.getBoundingClientRect()
            return { x: r.left + r.width * 0.3, y: r.top + r.height * 0.3, fitW: r.width, fitH: r.height }
         })
         await page.mouse.move(at.x, at.y)
         for (let i = 0; i < inNotches; i++) await page.mouse.wheel({ deltaY: -100 })
         for (let i = 0; i < preOut; i++) await page.mouse.wheel({ deltaY: 100 })
         await page.waitForFunction(
            (w) => document.querySelector(".srr-lightbox-img")!.getBoundingClientRect().width > w + 20,
            {},
            at.fitW,
         )
         await new Promise((r) => setTimeout(r, 300)) // the transform transition settles

         // The window while zoomed: the whole viewport. On an axis the fitted
         // picture already fills, it is no bigger than the fitted box, and the
         // zoomed picture's overhang there is clipped by design.
         const grown = await page.$eval(".srr-lightbox-stage", (e) => {
            const r = e.getBoundingClientRect()
            return { w: r.width, h: r.height }
         })
         expect(grown.w).toBeGreaterThan(at.fitW + 20)

         const frames = page.evaluate(
            () =>
               new Promise<{ stageW: number; stageH: number; imgW: number; imgH: number }[]>((res) => {
                  const out: { stageW: number; stageH: number; imgW: number; imgH: number }[] = []
                  const t0 = performance.now()
                  const f = () => {
                     const s = document.querySelector(".srr-lightbox-stage")!.getBoundingClientRect()
                     const i = document.querySelector(".srr-lightbox-img")!.getBoundingClientRect()
                     out.push({ stageW: s.width, stageH: s.height, imgW: i.width, imgH: i.height })
                     if (performance.now() - t0 < 500) requestAnimationFrame(f)
                     else res(out)
                  }
                  requestAnimationFrame(f)
               }),
         )
         for (let i = 0; i < out; i++) await page.mouse.wheel({ deltaY: 100 })
         for (let i = 0; i < sideways; i++) await page.mouse.wheel({ deltaX: 100 })
         const seen = await frames
         for (const fr of seen) {
            if (fr.stageW < grown.w - 1 || fr.stageH < grown.h - 1) {
               expect(fr.imgW).toBeLessThanOrEqual(at.fitW + 1)
               expect(fr.imgH).toBeLessThanOrEqual(at.fitH + 1)
            }
         }
         // And it does get there: the window ends hugging the fitted picture.
         const last = seen[seen.length - 1]
         expect(last.stageW).toBeCloseTo(at.fitW, 0)
         expect(last.imgW).toBeCloseTo(at.fitW, 0)
         expect(
            await page.evaluate(() =>
               document.querySelector(".srr-lightbox")!.classList.contains("srr-lightbox-zoomed"),
            ),
         ).toBe(false)
      } finally {
         await close()
      }
   }

   it("zooming out, the clip window shrinks only once the picture fits it", () => zoomOut(2, 1, 1))

   // Wheel events after the notch that lands on fitted and leave it there (a
   // trackpad's sideways swipe) must not shrink the window early either.
   it("so it does when wheel events keep coming at fitted", () => zoomOut(3, 0, 3, 6))

   it("drags a zoomed picture's edge as far as the screen's center, no further", async () => {
      const [page, close] = await open()
      try {
         await clickRow(page, "bare image")
         await waitReader(page)
         await waitArticleImage(page, "bare image")
         await clickArticleImage(page)
         const vp = await page.evaluate(() => ({ w: window.innerWidth, h: window.innerHeight }))
         await page.mouse.click(vp.w / 2, vp.h / 2) // zoom about the center

         // Three strokes right, 1050px in all: more than the picture has to go.
         for (let i = 0; i < 3; i++) {
            await page.mouse.move(vp.w / 2 - 175, vp.h / 2)
            await page.mouse.down()
            await page.mouse.move(vp.w / 2 + 175, vp.h / 2, { steps: 10 })
            await page.mouse.up()
         }
         const r = await page.$eval(".srr-lightbox-img", (e) => {
            const b = e.getBoundingClientRect()
            return { left: b.left, top: b.top, bottom: b.bottom }
         })
         // Its left edge stopped at the screen's center: the screen's left half
         // is scrim, the right half still the picture.
         expect(r.left).toBeCloseTo(vp.w / 2, 0)
         expect(r.top).toBeLessThanOrEqual(0)
         expect(r.bottom).toBeGreaterThanOrEqual(vp.h)
         expect(await $viewerOpen(page)).toBe(true)
      } finally {
         await close()
      }
   })

   it("wheels out below fitted; a click on the picture restores it, one off it closes", async () => {
      const [page, close] = await open()
      try {
         await clickRow(page, "bare image")
         await waitReader(page)
         await waitArticleImage(page, "bare image")
         await clickArticleImage(page)
         const vp = await page.evaluate(() => ({ w: window.innerWidth, h: window.innerHeight }))
         const width = () => page.$eval(".srr-lightbox-img", (e) => e.getBoundingClientRect().width)
         const fitW = await width()

         await page.mouse.move(vp.w / 2, vp.h / 2)
         for (let i = 0; i < 5; i++) await page.mouse.wheel({ deltaY: 100 }) // 2^−1
         // Half the fitted width once the transition settles.
         await page.waitForFunction(
            (w) => Math.abs(document.querySelector(".srr-lightbox-img")!.getBoundingClientRect().width - w / 2) < 1,
            {},
            fitW,
         )

         // A click on the picture restores fitted.
         await page.mouse.click(vp.w / 2, vp.h / 2)
         expect(await $viewerOpen(page)).toBe(true)
         await page.waitForFunction(
            (w) => Math.abs(document.querySelector(".srr-lightbox-img")!.getBoundingClientRect().width - w) < 1,
            {},
            fitW,
         )

         // Shrunk again, a click on the scrim around it closes the viewer,
         // though the stage takes the whole overlay while it is not fitted.
         for (let i = 0; i < 5; i++) await page.mouse.wheel({ deltaY: 100 })
         await page.waitForFunction(
            (w) => Math.abs(document.querySelector(".srr-lightbox-img")!.getBoundingClientRect().width - w / 2) < 1,
            {},
            fitW,
         )
         await page.mouse.click(10, vp.h - 10)
         expect(await $viewerOpen(page)).toBe(false)
      } finally {
         await close()
      }
   })

   it("a double-click on a zoomed picture's edge restores it and never closes the viewer", async () => {
      // Wider than 4:3, so the fitted picture leaves scrim at the sides
      // (200→1000), which a zoomed one covers.
      const [page, close] = await openPage(browser, baseUrl, { wait: waitList, viewport: { width: 1200, height: 600 } })
      try {
         await clickRow(page, "bare image")
         await waitReader(page)
         await waitArticleImage(page, "bare image")
         await clickArticleImage(page)
         await page.mouse.click(600, 300) // zoom about the center: the whole screen is picture
         await new Promise((r) => setTimeout(r, 300))
         // The first click restores fitted; the second, ~150ms on, lands
         // where the shrinking picture no longer is.
         await page.mouse.click(100, 300)
         await new Promise((r) => setTimeout(r, 150))
         await page.mouse.down({ clickCount: 2 })
         await page.mouse.up({ clickCount: 2 })
         expect(await $viewerOpen(page)).toBe(true)
      } finally {
         await close()
      }
   })

   it("a wheel beside the picture zooms it about its own center", async () => {
      const [page, close] = await openPage(browser, baseUrl, { wait: waitList, viewport: { width: 1200, height: 600 } })
      try {
         await clickRow(page, "bare image")
         await waitReader(page)
         await waitArticleImage(page, "bare image")
         await clickArticleImage(page)
         await page.mouse.move(100, 300) // the scrim left of the fitted 200→1000 picture
         await page.mouse.wheel({ deltaY: -100 })
         await new Promise((r) => setTimeout(r, 300))
         const r = await page.$eval(".srr-lightbox-img", (e) => {
            const b = e.getBoundingClientRect()
            return { cx: b.left + b.width / 2, cy: b.top + b.height / 2, w: b.width }
         })
         expect(r.w).toBeGreaterThan(820) // zoomed
         expect(r.cx).toBeCloseTo(600, 0)
         expect(r.cy).toBeCloseTo(300, 0)
      } finally {
         await close()
      }
   })

   it("leaves a linked image to its link", async () => {
      const [page, close] = await open()
      try {
         await clickRow(page, "linked image")
         await waitReader(page)
         await waitArticleImage(page, "linked image")

         // index.html's <base target="_blank"> sends external links to a new tab,
         // so the reader stays put; catch and discard whatever opens.
         const popup = new Promise<void>((resolve) => {
            page.once("popup", (p) => void p?.close().then(resolve, resolve))
            setTimeout(resolve, 1500)
         })
         await clickArticleImage(page)
         await popup
         expect(await $viewerOpen(page)).toBe(false)
         expect(await $title(page)).toBe("linked image")
      } finally {
         await close()
      }
   })
})

import { describe, expect, it } from "vitest"

import { refuseIfFramed } from "./frame"

// The reader hosts the management dialogs, which drive a mutating API with the
// operator's session, so it must not run inside someone else's frame
// (clickjacking). drr serve says so in index.html's headers (frame-ancestors,
// X-Frame-Options), but a <meta> CSP cannot, and the Parcel dev server sends
// neither — so the page refuses on its own too.
describe("refuseIfFramed", () => {
   it("lets a top-level page run", () => {
      const self = {} as Window
      ;(self as { top: Window }).top = self
      expect(refuseIfFramed(self, document.createElement("body"))).toBe(false)
   })

   it("refuses inside a frame and says why", () => {
      const body = document.createElement("body")
      body.innerHTML = "<main>reader</main>"
      const framed = { top: {} as Window } as Window
      expect(refuseIfFramed(framed, body)).toBe(true)
      expect(body.textContent).toBe("drr refuses to run inside a frame. Open it directly.")
      expect(body.querySelector("main")).toBeNull()
   })

   it("treats an unreadable top (cross-origin access throws) as framed", () => {
      const framed = {} as Window
      Object.defineProperty(framed, "top", {
         get() {
            throw new Error("SecurityError")
         },
      })
      expect(refuseIfFramed(framed, document.createElement("body"))).toBe(true)
   })
})

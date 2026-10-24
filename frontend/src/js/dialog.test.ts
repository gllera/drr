// dialog.ts: the reader's one modal mechanism (D127). Every dialog is a
// native <dialog> shown with showModal; they stack, their keys stop at the
// top one, a dismiss (Escape, the browser's cancel, a light-dismiss press)
// closes it unless its opener says otherwise, and however it closes the
// teardown runs once.

import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest"
import { shimDialog } from "./testkit/dialog"
import { closeDialog, openDialog, showDialog, topDialog } from "./dialog"

const key = (k: string): KeyboardEvent => new KeyboardEvent("keydown", { key: k, bubbles: true, cancelable: true })
const dialogs = (): HTMLDialogElement[] => [...document.querySelectorAll<HTMLDialogElement>("dialog")]
const p = (text: string): HTMLElement => {
   const e = document.createElement("p")
   e.textContent = text
   return e
}
const button = (cls: string): HTMLButtonElement => {
   const b = document.createElement("button")
   b.className = cls
   return b
}
// A press: it goes down on `down` and the click lands on `up` (the common
// ancestor of the two targets, as a browser reports it).
const press = (down: Element, up: Element = down): void => {
   down.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true, cancelable: true }))
   up.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }))
}

beforeAll(shimDialog)

beforeEach(() => {
   for (const d of dialogs()) closeDialog(d)
   document.body.replaceChildren()
})

afterEach(() => {
   vi.restoreAllMocks()
})

describe("openDialog", () => {
   it("builds a fresh <dialog> per open, shows it modal, and removes it on close", () => {
      const modal = vi.spyOn(HTMLDialogElement.prototype, "showModal")
      const a = openDialog("srr-x one", [p("body")])
      expect(a.tagName).toBe("DIALOG")
      expect(a.className).toBe("srr-x one")
      expect(a.open).toBe(true)
      expect(a.parentElement).toBe(document.body)
      expect(a.querySelector("p")!.textContent).toBe("body")
      expect(modal).toHaveBeenCalledTimes(1)
      expect(modal.mock.contexts[0]).toBe(a)
      closeDialog(a)
      expect(a.open).toBe(false)
      expect(a.isConnected).toBe(false)
      closeDialog(a) // a second close is a no-op
      expect(dialogs()).toEqual([])
   })

   it("focuses the first [autofocus] inside once it is shown", () => {
      const first = document.createElement("input")
      first.setAttribute("autofocus", "")
      const second = document.createElement("input")
      second.setAttribute("autofocus", "")
      const d = openDialog("srr-x", [document.createElement("button"), first, second])
      expect(document.activeElement).toBe(first)
      closeDialog(d)
   })

   it("names it before it shows", () => {
      let named: string | null = null
      vi.spyOn(HTMLDialogElement.prototype, "showModal").mockImplementation(function (this: HTMLDialogElement) {
         named = this.getAttribute("aria-label")
         this.open = true
      })
      const d = openDialog("x", [], { label: "Reading preferences" })
      expect(named).toBe("Reading preferences")
      expect(d.getAttribute("aria-label")).toBe("Reading preferences")
      expect(openDialog("y", []).hasAttribute("aria-label")).toBe(false)
   })

   it("stacks: the last opened is the top, and topDialog finds the topmost match", () => {
      const a = openDialog("srr-mdlg a", [])
      const b = openDialog("srr-dialog b", [])
      expect(dialogs()).toEqual([a, b])
      expect(topDialog()).toBe(b)
      expect(topDialog(".srr-mdlg")).toBe(a)
      expect(topDialog(".none")).toBeNull()
      closeDialog(b)
      expect(topDialog()).toBe(a)
      closeDialog(a)
      expect(topDialog()).toBeNull()
   })

   it("forgets a dialog whose element left the document without a close", () => {
      const a = openDialog("a", [])
      a.remove()
      expect(topDialog()).toBeNull()
   })
})

describe("keys", () => {
   it("Escape in a dialog is claimed and dismisses the top one alone", () => {
      const doc = vi.fn()
      document.addEventListener("keydown", doc)
      const under = openDialog("under", [])
      const d = openDialog("top", [document.createElement("input")])
      const ev = key("Escape")
      d.querySelector("input")!.dispatchEvent(ev)
      expect(ev.defaultPrevented).toBe(true)
      expect(d.isConnected).toBe(false)
      expect(under.open).toBe(true)
      expect(doc).not.toHaveBeenCalled()
      document.removeEventListener("keydown", doc)
   })

   it("every other key stops at the dialog, unclaimed (it still types)", () => {
      const doc = vi.fn()
      document.addEventListener("keydown", doc)
      const d = openDialog("x", [document.createElement("input")])
      const ev = key("j")
      d.querySelector("input")!.dispatchEvent(ev)
      expect(doc).not.toHaveBeenCalled()
      expect(ev.defaultPrevented).toBe(false)
      expect(d.open).toBe(true)
      document.removeEventListener("keydown", doc)
   })

   it("a key that misses the top dialog stops at the document guard; Escape there dismisses the top", () => {
      const doc = vi.fn()
      document.addEventListener("keydown", doc)
      const d = openDialog("x", [])
      // Focus fell to <body> (the control the user was on was rebuilt).
      document.body.dispatchEvent(key("j"))
      expect(doc).not.toHaveBeenCalled()
      const esc = key("Escape")
      document.body.dispatchEvent(esc)
      expect(esc.defaultPrevented).toBe(true)
      expect(d.isConnected).toBe(false)
      // The control: with no dialog open the same key reaches the document.
      document.body.dispatchEvent(key("j"))
      expect(doc).toHaveBeenCalledTimes(1)
      document.removeEventListener("keydown", doc)
   })
})

describe("dismissing", () => {
   it("the browser's cancel (a back gesture) is claimed and closes the dialog", () => {
      const d = openDialog("x", [])
      const cancel = new Event("cancel", { cancelable: true })
      d.dispatchEvent(cancel)
      expect(cancel.defaultPrevented).toBe(true)
      expect(d.isConnected).toBe(false)
   })

   it("a dismiss option replaces the close: Escape, the cancel and the guard's Escape all call it", () => {
      const dismiss = vi.fn()
      const d = openDialog("x", [button("b")], { dismiss, lightDismiss: true })
      d.querySelector("button")!.dispatchEvent(key("Escape"))
      d.dispatchEvent(new Event("cancel", { cancelable: true }))
      document.body.dispatchEvent(key("Escape"))
      press(d)
      expect(dismiss).toHaveBeenCalledTimes(4)
      expect(d.open).toBe(true)
   })

   it("a close the browser initiates (a cancel it would not let us cancel) runs the teardown once", () => {
      const onClose = vi.fn()
      const d = openDialog("x", [], { onClose })
      d.close()
      expect(d.isConnected).toBe(false)
      expect(topDialog()).toBeNull()
      expect(onClose).toHaveBeenCalledTimes(1)
      closeDialog(d)
      expect(onClose).toHaveBeenCalledTimes(1)
   })

   it("light dismiss: a press down and up on the dialog itself closes; one that touches the card does not", () => {
      const card = document.createElement("div")
      const d = openDialog("x", [card], { lightDismiss: true })
      press(card)
      expect(d.open).toBe(true)
      press(card, d) // went down on the card, lifted outside it
      expect(d.open).toBe(true)
      press(d)
      expect(d.isConnected).toBe(false)
   })

   it("without lightDismiss a press outside the card does nothing", () => {
      const d = openDialog("x", [document.createElement("div")])
      press(d)
      expect(d.open).toBe(true)
   })
})

describe("closing", () => {
   it("focus goes back to the opener, after the element is gone; onClose runs once, last", () => {
      const opener = button("opener")
      document.body.append(opener)
      opener.focus()
      const seen: [boolean, Element | null][] = []
      const d = openDialog("x", [button("in")], {
         onClose: () => seen.push([d.isConnected, document.activeElement]),
      })
      d.querySelector<HTMLButtonElement>(".in")!.focus()
      closeDialog(d)
      expect(document.activeElement).toBe(opener)
      expect(seen).toEqual([[false, opener]])
   })

   it("focus that already moved on is left where it is", () => {
      const opener = button("opener")
      const other = button("other")
      document.body.append(opener, other)
      opener.focus()
      const d = openDialog("x", [])
      other.focus()
      closeDialog(d)
      expect(document.activeElement).toBe(other)
   })

   it("a kept dialog closed with nothing to hand the focus back to lets go of it", () => {
      const d = document.createElement("dialog")
      const b = button("in")
      d.append(b)
      document.body.append(d)
      showDialog(d, { keep: true })
      b.focus()
      closeDialog(d)
      expect(document.activeElement).not.toBe(b)
   })

   it("keep leaves a skeleton dialog in the document, and it shows again", () => {
      const d = document.createElement("dialog")
      d.className = "kept"
      document.body.append(d)
      const onClose = vi.fn()
      showDialog(d, { keep: true, onClose })
      expect(d.open).toBe(true)
      expect(showDialog(d, { keep: true })).toBe(d) // already up: a no-op
      expect(topDialog()).toBe(d)
      closeDialog(d)
      expect(d.isConnected).toBe(true)
      expect(d.open).toBe(false)
      expect(onClose).toHaveBeenCalledTimes(1)
      closeDialog(d) // no-op: it is not up, and it stays
      expect(d.isConnected).toBe(true)
      showDialog(d, { keep: true, onClose })
      expect(d.open).toBe(true)
      // A browser queues the close event: one from the earlier close that
      // arrives after this show is stale, and closes nothing.
      d.dispatchEvent(new Event("close"))
      expect(d.open).toBe(true)
      expect(topDialog()).toBe(d)
      expect(onClose).toHaveBeenCalledTimes(1)
      closeDialog(d)
   })
})

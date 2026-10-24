// dialog.ts — the reader's one modal mechanism (D127). Every dialog is a
// native <dialog> shown with showModal: it sits in the browser's top layer,
// above the lane sheet, the floating controls and every dialog opened before
// it, and the rest of the page is inert (the browser keeps focus inside it, so
// there is no Tab trap here). The management dialogs (manage/kit.ts), the
// reader's cards (dropdown.ts's shortcuts, reading and image-proxy dialogs,
// manage/group-card.ts's store and tag cards) and the error popup (app.ts) all
// open through it, and they stack: the last one shown is on top, so an error
// raised over a feed editor lands above it, reachable.
//
// Keys. While a dialog is open its keys stop at it: Escape is claimed
// (preventDefault, so app.ts's keymap stands down and the browser runs no
// cancel of its own) and dismisses that dialog alone; every other keydown
// stops propagating, unclaimed, so it still types. A capture-phase guard on
// the document does the same for a key that misses the top dialog (focus falls
// to <body> when the control the user was on is rebuilt), so neither the
// picker beneath nor app.ts's keymap hears a key typed while a dialog is up.
//
// Dismissing. A dismiss is Escape, the browser's cancel (a back gesture: the
// close watcher) and, on a light-dismiss dialog, a press that goes down and up
// on the dialog element itself — the backdrop, or a shell's margin around its
// card, never the card. It closes the dialog unless the opener passes its own
// `dismiss` (the session prompt's does nothing). The browser may close a
// dialog without a cancel it lets us cancel (close-watcher abuse rules), so a
// dialog that must stay up re-shows itself from `onClose`.
//
// Closing. However it closes — closeDialog, a dismiss, the browser's own
// close, a caller's d.close() — the teardown runs once: the dialog leaves the
// stack and its listeners go, focus goes back to what was focused when it
// opened (unless it has moved on to something else since), the element is
// removed (unless `keep`: the skeleton's error popup, shown again later), and
// then `onClose` runs.

export interface DialogOpts {
   // A press outside the card closes it (the reader's cards, the popup); a
   // management form keeps what was typed and leaves it off.
   lightDismiss?: boolean
   // What a dismiss does instead of closing.
   dismiss?: () => void
   // Runs once per close, last, whichever path closed it.
   onClose?: () => void
   // Leave the element in the document after its close.
   keep?: boolean
}

interface Shown {
   o: DialogOpts
   // Aborted at the teardown: every listener this show added goes with it.
   ac: AbortController
   restore: Element | null
}

// The open dialogs and what each show set up. A Map keeps insertion order,
// so its keys are the stack, bottom to top.
const shown = new Map<HTMLDialogElement, Shown>()

// The topmost open dialog that matches `sel` (any, without one), or null. A
// dialog whose element left the document without a close (a test's body
// reset, a caller's remove()) is forgotten on the way, so the stack never
// outlives what is on screen.
export function topDialog(sel?: string): HTMLDialogElement | null {
   for (const d of [...shown.keys()]) if (!d.isConnected) forget(d)
   const stack = [...shown.keys()]
   for (let i = stack.length - 1; i >= 0; i--) if (sel === undefined || stack[i].matches(sel)) return stack[i]
   return null
}

function forget(d: HTMLDialogElement): Shown | undefined {
   const s = shown.get(d)
   shown.delete(d)
   s?.ac.abort()
   if (shown.size === 0) document.removeEventListener("keydown", onDocumentKey, true)
   return s
}

function dismiss(d: HTMLDialogElement): void {
   const custom = shown.get(d)?.o.dismiss
   if (custom) custom()
   else closeDialog(d)
}

function onDocumentKey(e: KeyboardEvent): void {
   const top = topDialog()
   if (!top || top.contains(e.target as Node)) return
   e.stopPropagation()
   if (e.key === "Escape") {
      e.preventDefault()
      dismiss(top)
   }
}

// bindBackdropDismiss runs `onDismiss` on a press that goes down and up on `el`
// itself — a backdrop, never what sits on it. Only a press that went DOWN on
// `el` counts: one that starts on the card and lifts outside it (a text
// selection, a drag off a list's edge) gets its click at the two targets'
// common ancestor, which is `el` too. A light-dismiss dialog's rule, and the
// lane sheet's scrim's (picker.ts); `signal` removes both listeners.
export function bindBackdropDismiss(el: HTMLElement, onDismiss: () => void, signal?: AbortSignal): void {
   let down = false
   el.addEventListener("pointerdown", (e) => (down = e.target === el), { signal })
   el.addEventListener(
      "click",
      (e) => {
         if (e.target !== el || !down) return
         down = false
         onDismiss()
      },
      { signal },
   )
}

// showDialog shows `d` modal through the mechanism above, appending it to the
// body first when it is not in the document. A dialog already up is left as
// it is.
export function showDialog(d: HTMLDialogElement, o: DialogOpts = {}): HTMLDialogElement {
   if (shown.has(d)) return d
   const ac = new AbortController()
   const signal = ac.signal
   if (shown.size === 0) document.addEventListener("keydown", onDocumentKey, true)
   shown.set(d, { o, ac, restore: document.activeElement })
   d.addEventListener(
      "keydown",
      (e) => {
         e.stopPropagation()
         if (e.key !== "Escape") return
         e.preventDefault()
         dismiss(d)
      },
      { signal },
   )
   d.addEventListener(
      "cancel",
      (e) => {
         e.preventDefault()
         dismiss(d)
      },
      { signal },
   )
   // A close this module did not start. A browser queues the close event, so
   // one that arrives after the dialog was shown again is stale.
   d.addEventListener(
      "close",
      () => {
         if (!d.open) finish(d)
      },
      { signal },
   )
   if (o.lightDismiss) bindBackdropDismiss(d, () => dismiss(d), signal)
   if (!d.isConnected) document.body.append(d)
   try {
      d.showModal()
   } catch (e) {
      forget(d)
      throw e
   }
   // The first [autofocus] inside takes the initial focus (showModal's own
   // pick is the first focusable element; a browser honours the attribute by
   // itself, an engine without that — jsdom — gets it here).
   d.querySelector<HTMLElement>("[autofocus]")?.focus()
   return d
}

// openDialog builds a fresh <dialog class="<cls>"> holding `kids` and shows
// it: the generalised form every dialog but the skeleton's popup is opened
// with, removed again on close. `label` is its accessible name, set before it
// shows.
export function openDialog(cls: string, kids: Node[], o: DialogOpts & { label?: string } = {}): HTMLDialogElement {
   const d = document.createElement("dialog")
   d.className = cls
   if (o.label !== undefined) d.setAttribute("aria-label", o.label)
   d.append(...kids)
   return showDialog(d, o)
}

// closeDialog closes `d` and runs its teardown; a dialog that is not up
// (closed already, or never shown here) is left alone.
export function closeDialog(d: HTMLDialogElement): void {
   if (shown.has(d)) finish(d)
}

function finish(d: HTMLDialogElement): void {
   const s = forget(d)
   if (!s) return
   if (d.open) d.close()
   // The browser hands focus back on a modal close only when it was inside
   // the dialog, and a removed dialog leaves it on <body>: either way, focus
   // that is still in the dialog or nowhere goes back to the opener.
   const at = document.activeElement
   const lost = at === null || at === document.body || d.contains(at)
   if (!s.o.keep) d.remove()
   if (lost && s.restore instanceof HTMLElement) s.restore.focus()
   // A kept dialog with nothing to hand the focus back to must not hold it.
   const still = document.activeElement
   if (still instanceof HTMLElement && d.contains(still)) still.blur()
   s.o.onClose?.()
}

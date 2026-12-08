// digest-read.ts — a digest edition's "Mark the N articles of this digest
// read" (D167).
//
// An edition's member carries `dw`, the ids of every article the batch it was
// written from was sent with, cited or not. article-view.ts's buildContent
// appends the action after the body of one with a non-empty `dw`, on both
// surfaces, so the pager's preview lays it out as the reader does; this module
// paints the action's state on either and wires the reader's.
//
// A press is nav.markIdsRead: one id-set op in the outbox, sent alone as
// POST /api/read {ids, read: true}, whose answer's `changed` is exactly what it
// flipped. Lists and badges follow it as they follow any mark.
//
// The Undo is mark all read's snackbar and its three cases (RDR-13). An op not
// yet sent is cancelled and posts nothing. A sent one is answered with unread
// marks for its answer's `changed` minus the ids the user had queued read
// before the press (the op covered those marks, so the server flipped them
// only because they were still queued), plus the covered marks that were
// unread. An article already read on the server before the press is not in
// `changed` and stays read. One the user opens after the press and before the
// Undo (the snackbar's 8 s) was flipped by the press all the same, so it is
// in `changed` and is marked unread again: the same as mark all read. An op
// one of whose attempts lost its answer (a timeout the server may have
// committed, then a retry) settles with an answer naming only what the retry
// flipped: the Undo restores that, and a second snackbar says some articles
// may stay read (D230), as mark all read's does.
//
// Done: once pressed, the button says so and is aria-disabled (it keeps the
// focus a `disabled` would drop), and a second press posts nothing. The state
// is remembered per edition for the session, keyed `${instance}:${id}` like
// the media positions, so leaving and coming back shows it done; an Undo, a
// cancel or a drop offers the action again. An Undo waits for the op to settle
// first, so a press that follows it supersedes the unread marks the Undo
// queued rather than racing them.
import { digestReadLabel } from "./article-view"
import { makeLRU } from "./cache"
import * as data from "./data"
import * as nav from "./nav"
import { UNDO_LOST, type MarkIdsHandle } from "./readstate"

export interface DigestReadDeps {
   // The transient, focus-free notice: the press's Undo, as mark all read's.
   showSnackbar: (text: string, action?: { label: string; run: () => void }) => void
   hideSnackbar: () => void
}

let d: DigestReadDeps

export function setup(deps: DigestReadDeps): void {
   d = deps
}

// The editions pressed this session and not undone, with their op's handle.
const pressed = makeLRU<MarkIdsHandle, string>(20)
// The reader's action, while one is mounted: the one a settle repaints.
let mounted: { key: string; btn: HTMLButtonElement } | null = null

const keyOf = (id: number): string => `${data.instance()}:${id}`
const actionIn = (host: ParentNode): HTMLButtonElement | null =>
   host.querySelector<HTMLButtonElement>(".srr-digest-read-btn")

function paintButton(btn: HTMLButtonElement, done: boolean): void {
   btn.textContent = digestReadLabel(Number(btn.dataset.n), done)
   if (done) btn.setAttribute("aria-disabled", "true")
   else btn.removeAttribute("aria-disabled")
}

// The pager's preview: the state alone (its box is inert, so no listener).
export function paint(host: ParentNode, id: number): void {
   const btn = actionIn(host)
   if (btn) paintButton(btn, pressed.peek(keyOf(id)) !== undefined)
}

// The reader's article `id`, just adopted into `host`, with its member's `dw`.
export function wire(host: ParentNode, id: number, dw: readonly number[] | undefined): void {
   mounted = null
   const btn = actionIn(host)
   if (btn === null || dw === undefined) return
   const key = keyOf(id)
   paintButton(btn, pressed.peek(key) !== undefined)
   mounted = { key, btn }
   btn.addEventListener("click", () => press(key, dw))
}

function press(key: string, dw: readonly number[]): void {
   if (pressed.peek(key) !== undefined) return
   const h = nav.markIdsRead(dw)
   pressed.put(key, h)
   repaint(key)
   d.showSnackbar("Marked as read", {
      label: "Undo",
      run: () => {
         d.hideSnackbar()
         // An attempt whose answer was lost may have marked more than the
         // answer the undo works from names (D230).
         void h.undo().then((whole) => {
            if (!whole) d.showSnackbar(UNDO_LOST)
         })
         void h.settled().then(() => offer(key, h))
      },
   })
   void h.settled().then((acked) => {
      if (!acked) offer(key, h)
   })
}

// Offer the action again, unless another press of it has replaced `h`.
function offer(key: string, h: MarkIdsHandle): void {
   if (pressed.peek(key) !== h) return
   pressed.drop(key)
   repaint(key)
}

function repaint(key: string): void {
   if (mounted?.key === key) paintButton(mounted.btn, pressed.peek(key) !== undefined)
}

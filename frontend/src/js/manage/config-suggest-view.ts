// manage/config-suggest-view.ts — the configuration editor's suggestion popup (D214): a list
// at the caret of what config-suggest.ts offers there, over the folding editor's hooks (config-editor.ts)
// and the paint's scan of the text (config-paint.ts's syntax(), one per change).
//
// The DOM: ul.srr-config-suggest#srr-config-suggest-<n>[role=listbox] on the editor's overlay (hidden
// while closed), li[role=option]#…-<i>[aria-selected] > span.srr-config-suggest-label, then
// span.srr-config-suggest-detail for a value's detail (it names the value's item: a feed's id and title)
// or span.srr-config-suggest-doc for a key's or a step's (its doc's first sentence, D218: manage.css hides it from view, as the
// card beside the list shows it whole, and keeps it in the option's name for a screen reader, from which
// the card is hidden while the list shows; D217). It sits below the caret's row at the caret's x (caretBox, taken from
// .srr-config-main's pixels to the overlay's), above the row when there is no room below and more
// above, and moved left to stay inside; manage.css shows at most 8 rows and the list scrolls the active
// one into view. It follows the box's scroll (onPlace) and closes when the caret's row leaves the view.
// While it shows, the box has aria-expanded=true, aria-controls and aria-activedescendant
// (aria-autocomplete=list always, aria-expanded=false when closed), and the overlay, aria-hidden for its
// hints, is lifted from the accessibility tree's view for the list's sake: its other children are
// aria-hidden instead until it closes.
//
// When it opens: on a typed character (an input of type insertText; never a paste, a drop or a
// composition's text) where suggest() asks with typing's rules (explicit false: a typed word at a key,
// after `key: `, a step's #), and on Ctrl+Space wherever it asks at all (explicit). Each change while it
// shows asks again at the caret: typing and deleting (insertText, deleteContent…, deleteWord…) filter
// it, any other change (a paste, an undo, a replace) closes it; so does a caret moved off the word the
// list stands for (it never follows the caret into another word, whose key Enter would rename), a
// selection, the box's blur, a composition starting, and the box read-only. It shows the offers
// filter() keeps for the text typed between the word's start and the caret, less those that would
// leave the text as it is (the value already typed whole is not an offer, so Enter after it is a line
// break); with none left it closes. The active offer stays the one it was while the list holds it; else
// it is the first, but where the place may take a name the document does not hold yet (the Ask is
// `free`: a feed's tag) a list typing opened has none (no aria-selected option, no
// aria-activedescendant) until ↑ or ↓ picks one, and goes back to none when the one picked leaves it,
// so typing a new name and pressing Enter writes the name typed. Ctrl+Space's list starts on the first.
//
// Keys, from a keydown listener in the capture phase on the editor's element, before the box's own:
// while it shows, ↑/↓ move the active option (wrapping; from none, ↓ the first and ↑ the last), Enter
// and Tab accept it, Escape closes it; each is claimed (preventDefault, stopPropagation), so none
// reaches the editor or the page's dialog. Any other key, Enter and Tab with no active option, and
// every key while it is closed, go on as without it: Enter is the editing keys' (config-keys.ts,
// which skips a key claimed before it), and Tab theirs while Tab indents (else the browser's, which
// moves the focus); Escape is the navigation's in a section or an opened value (config-nav.ts,
// D215), and the page's at the document's root. Ctrl+Space (no other modifier) asks explicitly,
// open or not. Nothing during a composition. A press on the list keeps the focus in the box; a
// click on a row accepts it.
//
// Accepting is one replace (the editor's one undo step, refused while read-only or composing): the word
// [from, to) becomes the offer's insert, then the caret goes to the offer's caret offset in it. The
// insert is one line, so that offset is on the caret's row: the box's caret is moved by the difference.
// A replace that wrote nothing moves no caret.
//
// onHighlight(fn): fn gets the active offer, its row's viewport box and the caret's box the list was
// placed by (caretBox's, so the card measures it no second time) each time the list is drawn or placed
// while it shows (null and the list's box while no offer is active), and (null, null, null) once when
// it closes (the documentation card). It returns its unsubscribe; a listener that throws is reported and
// stops neither the list nor the others (the editor's Listeners).
//
// Nothing here names a member of the document: suggest() reads the schema passed in.

import { isSpace, Listeners, modified, type CaretBox, type FoldEditor } from "./config-editor"
import type { Paint } from "./config-paint"
import { firstSentence, type SchemaNode, type StepDoc } from "./config-schema"
import { filter, suggest, type Ask, type Offer } from "./config-suggest"
import { h } from "./kit"

export interface SuggestView {
   onHighlight(fn: (o: Offer | null, at: DOMRect | null, caret: CaretBox | null) => void): () => void
   dispose(): void
}

// The changes that ask again while the popup shows; insertText alone opens it.
const REFILTER = /^(insertText|delete(Content|Word)(Backward|Forward))$/
const ATTRS = ["aria-autocomplete", "aria-expanded", "aria-controls", "aria-activedescendant"]
// Each popup takes its own id.
let popups = 0

export function suggestView(ed: FoldEditor, paint: Paint, schema: SchemaNode, steps: StepDoc[]): SuggestView {
   const box = ed.box
   const id = `srr-config-suggest-${++popups}`
   const list = h("ul", { class: "srr-config-suggest", id, role: "listbox", "aria-label": "Suggestions" })
   list.hidden = true
   ed.overlay.append(list)
   box.setAttribute("aria-autocomplete", "list")
   box.setAttribute("aria-expanded", "false")

   let ask: Ask | null = null // the ask on show, null while closed
   let shown: Offer[] = []
   let active = 0 // the active offer's index; -1: none (a free place opened by typing, until ↑ or ↓)
   let explicit = false // opened by Ctrl+Space: it asks so until it closes
   let typing = "" // the inputType of the input the editor is handling
   let seen: { text: string; pos: number } | null = null // what the last ask read
   const hidden: Element[] = [] // the overlay's children hidden while the list shows
   const highlights = new Listeners<[o: Offer | null, at: DOMRect | null, caret: CaretBox | null]>()
   let caret: CaretBox | null = null // the caret's box place() measured last

   function close(): void {
      if (ask === null) return
      ask = null
      shown = []
      seen = null
      list.hidden = true
      list.replaceChildren()
      box.setAttribute("aria-expanded", "false")
      box.removeAttribute("aria-controls")
      box.removeAttribute("aria-activedescendant")
      ed.overlay.setAttribute("aria-hidden", "true")
      for (const e of hidden.splice(0)) e.removeAttribute("aria-hidden")
      caret = null
      highlights.emit(null, null, null)
   }

   // Asks at the caret (explicitly or as typing asks) and shows what is left to offer, or closes.
   function refresh(asExplicit: boolean): void {
      const s = paint.syntax()
      const pos = ed.caret()
      const a =
         box.readOnly || box.selectionStart !== box.selectionEnd ? null : suggest(s, pos, asExplicit, schema, steps)
      if (a === null || pos < a.from || pos > a.to) return close()
      const word = s.text.slice(a.from, a.to)
      const offers = filter(a.offers, s.text.slice(a.from, pos)).filter((o) => o.insert !== word)
      if (offers.length === 0) return close()
      const was = ask === null ? undefined : shown[active]?.label
      if (ask === null) {
         explicit = asExplicit
         box.setAttribute("aria-expanded", "true")
         box.setAttribute("aria-controls", id)
         ed.overlay.removeAttribute("aria-hidden")
         for (const e of ed.overlay.children)
            if (e !== list && !e.hasAttribute("aria-hidden")) {
               e.setAttribute("aria-hidden", "true")
               hidden.push(e)
            }
      }
      ask = a
      shown = offers
      // The active offer stays while it is listed; else the first, but none where the place may take a
      // new name and typing opened the list: there Enter and Tab stay the editor's until ↑ or ↓ picks.
      const kept = offers.findIndex((o) => o.label === was)
      active = kept >= 0 ? kept : a.free && !explicit ? -1 : 0
      seen = { text: s.text, pos }
      list.replaceChildren(
         ...offers.map((o, i) =>
            h(
               "li",
               { id: `${id}-${i}`, role: "option", "aria-selected": "false", "data-index": i },
               h("span", { class: "srr-config-suggest-label" }, o.label),
               o.detail === ""
                  ? ""
                  : h(
                       "span",
                       { class: o.kind === "value" ? "srr-config-suggest-detail" : "srr-config-suggest-doc" },
                       o.kind === "value" ? o.detail : firstSentence(o.detail),
                    ),
            ),
         ),
      )
      list.hidden = false
      highlight()
      place()
   }

   // The active option marked, scrolled into the list's view and announced; with none, no option is.
   function highlight(): void {
      const rows = list.children
      for (let i = 0; i < rows.length; i++) rows[i].setAttribute("aria-selected", String(i === active))
      if (active < 0) {
         box.removeAttribute("aria-activedescendant")
         list.scrollTop = 0
         return
      }
      const row = rows[active] as HTMLElement
      box.setAttribute("aria-activedescendant", row.id)
      if (row.offsetTop < list.scrollTop) list.scrollTop = row.offsetTop
      else if (row.offsetTop + row.offsetHeight > list.scrollTop + list.clientHeight)
         list.scrollTop = row.offsetTop + row.offsetHeight - list.clientHeight
   }

   // The active offer and its row's box; with none active, null and the list's box (it still shows).
   function tell(): void {
      if (ask === null) return
      const row = active < 0 ? list : list.children[active]
      if (row === undefined) return
      const at = row.getBoundingClientRect()
      highlights.emit(active < 0 ? null : shown[active], at, caret)
   }

   // Below the caret's row (above it when only above has room), inside the overlay; closed when the
   // caret's row is out of the box's view. With no layout (no height), only placed.
   function place(): void {
      if (ask === null) return
      const c = ed.caretBox()
      caret = c
      const o = ed.overlay
      const w = o.clientWidth
      const hgt = o.clientHeight
      const top = c.y - o.offsetTop
      if (hgt > 0 && (top + c.h <= 0 || top >= hgt)) return close()
      const lh = list.offsetHeight
      let y = top + c.h
      if (hgt > 0 && y + lh > hgt && top - lh >= 0) y = top - lh
      let x = c.x - o.offsetLeft
      if (w > 0 && x + list.offsetWidth > w) x = Math.max(0, w - list.offsetWidth)
      list.style.left = `${x}px`
      list.style.top = `${y}px`
      tell()
   }

   // By one, wrapping; from none, ↓ picks the first and ↑ the last.
   function move(by: number): void {
      const n = shown.length
      active = active < 0 ? (by > 0 ? 0 : n - 1) : (active + by + n) % n
      highlight()
      tell()
   }

   function accept(o: Offer): void {
      const a = ask
      if (a === null) return
      close()
      if (!ed.replace(a.from, a.to, o.insert)) return
      // The insert is one line: its caret offset is on the caret's row, the difference away.
      const b = box.selectionEnd + (a.from + o.caret - ed.caret())
      box.setSelectionRange(b, b)
   }

   const ac = new AbortController()
   const signal = ac.signal
   ed.el.addEventListener("input", (e) => (typing = (e as InputEvent).inputType ?? ""), { capture: true, signal })
   ed.el.addEventListener("input", () => (typing = ""), { signal })
   ed.el.addEventListener(
      "keydown",
      (e) => {
         if (ed.composing() || e.isComposing || e.target !== box) return
         const plain = !modified(e)
         if (e.ctrlKey && !e.metaKey && !e.altKey && !e.shiftKey && isSpace(e)) {
            e.preventDefault()
            e.stopPropagation()
            refresh(true)
            return
         }
         if (ask === null) return
         if (plain && e.key === "ArrowDown") move(1)
         else if (plain && e.key === "ArrowUp") move(-1)
         else if (plain && (e.key === "Enter" || e.key === "Tab")) {
            if (active < 0) return // none picked: the editor's line break, the browser's focus move
            accept(shown[active])
         } else if (plain && e.key === "Escape") close()
         else return
         e.preventDefault()
         e.stopPropagation()
      },
      { capture: true, signal },
   )
   box.addEventListener("blur", close, { signal })
   list.addEventListener("mousedown", (e) => e.preventDefault(), { signal })
   list.addEventListener(
      "click",
      (e) => {
         const row = e.target instanceof Element ? e.target.closest<HTMLElement>("li[data-index]") : null
         if (row !== null) accept(shown[Number(row.dataset.index)])
      },
      { signal },
   )
   const unsubscribe = [
      ed.onChange(() => {
         const t = typing
         if (ed.composing()) return
         if (t === "insertText" || (ask !== null && REFILTER.test(t))) refresh(ask === null ? false : explicit)
         else close()
      }),
      ed.onCaret(() => {
         if (ask === null || ed.composing()) return
         // A caret off the word the list stands for closes it: it never follows the caret to a new word.
         const pos = ed.caret()
         if (pos < ask.from || pos > ask.to) return close()
         const s = paint.syntax()
         if (seen !== null && seen.text === s.text && seen.pos === pos && box.selectionStart === box.selectionEnd)
            return
         refresh(explicit)
      }),
      ed.onComposition((on) => {
         if (on) close()
      }),
      ed.onPlace(place),
   ]

   return {
      onHighlight: (fn) => highlights.add(fn),
      dispose(): void {
         close()
         ac.abort()
         for (const u of unsubscribe) u()
         highlights.clear()
         list.remove()
         for (const a of ATTRS) box.removeAttribute(a)
      },
   }
}

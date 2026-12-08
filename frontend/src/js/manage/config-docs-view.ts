// manage/config-docs-view.ts — the configuration editor's documentation card (D214): what a
// field or a step does, as VS Code's hover and its suggestions' details show it, over the folding editor's
// hooks (config-editor.ts), the paint's scan of the text (config-paint.ts's syntax()) and the schema
// (config-schema.ts). A member's card is its name, its kind (kindLabel, ", required" after it where the
// schema says so), its one-line doc and its labelled lines (Values, Default, Limits, Example, in that
// order, each where the schema has it); a step's is its name, its doc and its Params and Example. A member with no doc (a map's own key: its name is the
// operator's) and a key the schema does not have show none.
//
// The DOM: div.srr-config-card#srr-config-card-<n>[role=tooltip] on the editor's overlay, hidden while no
// card shows: p.srr-config-card-head > span.srr-config-card-name, span.srr-config-card-kind;
// p.srr-config-card-doc; then each labelled line, p.srr-config-card-<values|default|limits|params|example>
// > span.srr-config-card-label ("Values:"), a space and its value (the Example's in code.srr-config-card-code).
// While it shows, its id is in the box's aria-describedby after the ids there (the editor's note on its
// folds); it leaves with it, and nothing else there is touched. It never takes the pointer, and never sets
// or clears aria-hidden: while the popup shows it lifts the overlay's and hides the overlay's other
// children, the card among them, until it closes (config-suggest-view.ts), and a hidden card still
// describes the box, which references it.
//
// Three ways it shows, one card at a time:
//   - The pointer resting REST_MS on the box, no button down and not a touch, over a key or a step token:
//     the character under it (posAt: none in the margin, below the last line, or right of a line's end)
//     in one of the scan's tokens. A ⋯ hint, the popup and the margin take the pointer themselves, so
//     the box sees it leave. Each move restarts the rest; while a hover card shows, a move over its word
//     keeps it, and a move anywhere else hides it and rests again.
//   - Ctrl+Shift+Space (no other modifier) on the box: at once, the card of the key or step the caret is
//     in or ends (right after a key, before its colon, included). The chord is claimed (preventDefault,
//     stopPropagation), from a keydown listener in the capture phase on the editor's element, as the
//     popup's keys are; the card goes once the caret leaves that word.
//   - show(o, at, caret), the popup's onHighlight (caret: the caret's box the popup was placed by,
//     measured again when not given): the highlighted offer's card, beside the list, until the
//     highlight moves or the popup closes (show(null, null)); a call for the same card at the same
//     place (typing that keeps the highlighted offer) leaves it as it is. A step offer's card is its step's; a key
//     offer's its member's (the offer's kind says which it is); a value offer has none, nor a list with no
//     highlighted offer (show(null, the list's box)).
//     While the popup shows, the pointer rests on nothing.
// A plain Escape on a hover or keyboard card hides it and is claimed, as the popup claims it while it
// shows: on its way to the page it would leave Settings or ask the leave question. With no such card
// showing, Escape is the page's as ever. A hover or keyboard card also goes on any other key pressed on
// the box, one the popup claims included (claimed by neither of these: it goes on as without the card),
// a press on the box, a change, a placement (a scroll, a fold, a draw), the box's blur and a composition.
// The popup's card is the popup's to move or close.
//
// Where, in the overlay's pixels (the box's client area; CSSOM only): inside the overlay, never over the
// caret's row. A hover card under its word's row at the pointer's x, else above that row, else under or
// above the caret's row (never over its word); a keyboard card under the caret's row at the caret's x,
// else above it; the popup's right of the list at the highlighted row's top, else left of it, as wide as
// the room on that side (--room, from MIN_CH characters of the box's font), moved up to fit the overlay or
// off the caret's row. Its x is moved left to keep it inside. Nowhere fits: the lines are dropped from the
// end, one at a time (the head and the doc stay), until some place fits (D218); none fits: no card. With no layout (no
// overlay size: jsdom), it shows at its first place.
//
// Nothing here names a member of the document: the card says what the schema and the steps passed in say.

import { isSpace, modified, type CaretBox, type FoldEditor } from "./config-editor"
import type { Paint } from "./config-paint"
import { kindLabel, nodeAt, type SchemaNode, type StepDoc } from "./config-schema"
import { lineAt, pathAt, type Syntax } from "./config-syntax"
import type { Offer } from "./config-suggest"
import { h } from "./kit"

export interface DocsView {
   show(o: Offer | null, at: DOMRect | null, caret?: CaretBox | null): void
   dispose(): void
}

// The hover delay (the folding design §5).
const REST_MS = 500
// The least room beside the popup, in characters of the box's font; the gap between the list and the card.
const MIN_CH = 24
const GAP = 4
// Each card takes its own id.
let cards = 0

// What a card says.
interface Card {
   name: string
   kind: string
   doc: string
   lines: { label: string; text: string; code?: true }[]
}

// A key or step token that has a card: [from, to) in the document.
interface Word {
   from: number
   to: number
   card: Card
}

// [top, bottom) in the overlay's pixels.
type Band = [number, number]

// One way to place the card: the room it may take (null: the overlay's width), and the places (x, y) it
// may take at its size, in order.
interface Try {
   room: number | null
   spots(w: number, h: number): [number, number][]
}

export function docsView(ed: FoldEditor, paint: Paint, schema: SchemaNode, steps: StepDoc[]): DocsView {
   const box = ed.box
   const overlay = ed.overlay
   const id = `srr-config-card-${++cards}`
   const card = h("div", { class: "srr-config-card", id, role: "tooltip", hidden: true })
   overlay.append(card)

   let mode: "hover" | "key" | "popup" | null = null // what shows the card; null while none shows
   let word: Word | null = null // a hover or keyboard card's word
   let popup = false // the popup shows
   let disposed = false
   let timer: ReturnType<typeof setTimeout> | null = null

   // The labelled lines, in order, where there is a text for them.
   const linesOf = (
      rows: [label: string, text: string | undefined, code?: true][],
   ): { label: string; text: string; code?: true }[] =>
      rows.flatMap(([label, text, code]) =>
         text === undefined || text === "" ? [] : [code ? { label, text, code } : { label, text }],
      )
   const member = (name: string, n: SchemaNode | null): Card | null =>
      n?.doc
         ? {
              name,
              kind: n.required ? `${kindLabel(n)}, required` : kindLabel(n),
              doc: n.doc,
              lines: linesOf([
                 ["Values", n.values?.join(", ")],
                 ["Default", n.default],
                 ["Limits", n.limits],
                 ["Example", n.example, true],
              ]),
           }
         : null
   const step = (d: StepDoc | undefined): Card | null =>
      d
         ? {
              name: d.name,
              kind: "step",
              doc: d.doc,
              lines: linesOf([
                 ["Params", d.params],
                 ["Example", d.example, true],
              ]),
           }
         : null

   // The key or step token at pos with a card: the one holding the character at pos (strict), or also the
   // one ending at pos (the caret's).
   function wordAt(s: Syntax, pos: number, strict: boolean): Word | null {
      const k = s.lines[lineAt(s, pos)].tokens.find(
         (t) => (t.kind === "key" || t.kind === "step") && t.from <= pos && (pos < t.to || (!strict && pos === t.to)),
      )
      if (k === undefined) return null
      const name = s.text.slice(k.from, k.to)
      const c =
         k.kind === "step" ? step(steps.find((d) => d.name === name)) : member(name, nodeAt(schema, pathAt(s, k.from)))
      return c === null ? null : { from: k.from, to: k.to, card: c }
   }

   // The caret's x and row, in the overlay's pixels (caretBox gives .srr-config-main's), from the box
   // given (the popup's) or measured.
   function caretAt(c: CaretBox = ed.caretBox()): { x: number; band: Band } {
      const top = c.y - overlay.offsetTop
      return { x: c.x - overlay.offsetLeft, band: [top, top + c.h] }
   }

   // x moved left (not past 0) so a card w wide ends inside the overlay.
   const inside = (x: number, w: number): number => Math.max(0, Math.min(x, overlay.clientWidth - w))

   // The card's paragraphs: the head, the doc and the first k lines.
   function render(c: Card, k: number): void {
      card.replaceChildren(
         h(
            "p",
            { class: "srr-config-card-head" },
            h("span", { class: "srr-config-card-name" }, c.name),
            " ",
            h("span", { class: "srr-config-card-kind" }, c.kind),
         ),
         h("p", { class: "srr-config-card-doc" }, c.doc),
         ...c.lines
            .slice(0, k)
            .map((l) =>
               h(
                  "p",
                  { class: `srr-config-card-${l.label.toLowerCase()}` },
                  h("span", { class: "srr-config-card-label" }, `${l.label}:`),
                  " ",
                  l.code ? h("code", { class: "srr-config-card-code" }, l.text) : l.text,
               ),
            ),
      )
   }

   // Shows c at the first place of the first try that fits inside the overlay clear of every band, with all
   // its lines, else with the last one fewer, down to none; with no layout, at the first place. False (and
   // no card) when none fits.
   function open(c: Card, tries: Try[], avoid: Band[]): boolean {
      card.hidden = false
      const W = overlay.clientWidth
      const H = overlay.clientHeight
      const s = card.style
      for (let k = c.lines.length; k >= 0; k--) {
         render(c, k)
         if (place(tries, avoid, W, H, s)) return true
      }
      hide()
      return false
   }

   function place(tries: Try[], avoid: Band[], W: number, H: number, s: CSSStyleDeclaration): boolean {
      for (const t of tries) {
         if (t.room === null) s.removeProperty("--room")
         else s.setProperty("--room", `${t.room}px`)
         // Measured at the origin, where only its room narrows it.
         s.left = "0px"
         s.top = "0px"
         const r = card.getBoundingClientRect()
         for (const [x, y] of t.spots(r.width, r.height)) {
            const fits =
               W <= 0 ||
               H <= 0 ||
               (x >= 0 &&
                  y >= 0 &&
                  x + r.width <= W &&
                  y + r.height <= H &&
                  avoid.every(([a, b]) => y >= b || y + r.height <= a))
            if (fits) {
               s.left = `${x}px`
               s.top = `${y}px`
               ed.describedBy(id, true)
               return true
            }
         }
      }
      return false
   }

   function hide(): void {
      mode = null
      word = null
      if (card.hidden) return
      card.hidden = true
      card.replaceChildren()
      ed.describedBy(id, false)
   }

   function cancel(): void {
      if (timer === null) return
      clearTimeout(timer)
      timer = null
   }

   // A hover or keyboard card goes, and so does a rest; the popup's card stays the popup's.
   function drop(): void {
      cancel()
      if (mode !== "popup") hide()
   }

   // The key or step under a viewport point, with a card.
   function under(x: number, y: number): Word | null {
      const pos = ed.posAt(x, y)
      return pos === null ? null : wordAt(paint.syntax(), pos, true)
   }

   // The pointer rested at (x, y): the card of the word under it, under or over its row.
   function rested(x: number, y: number): void {
      timer = null
      const w = under(x, y)
      if (w === null) return
      const o = overlay.getBoundingClientRect()
      const g = ed.geometry()
      const row = Math.floor((y - o.top + box.scrollTop - g.padTop) / g.lh)
      const top = g.padTop + row * g.lh - box.scrollTop
      const { band } = caretAt()
      const spots = (cw: number, ch: number): [number, number][] =>
         [top + g.lh, top - ch, band[1], band[0] - ch].map((y) => [inside(x - o.left, cw), y])
      if (open(w.card, [{ room: null, spots }], [[top, top + g.lh], band])) {
         mode = "hover"
         word = w
      }
   }

   // Ctrl+Shift+Space: the card of the word at the caret, under or over the caret's row.
   function atCaret(): void {
      cancel()
      const w = wordAt(paint.syntax(), ed.caret(), false)
      if (w === null) {
         if (mode !== "popup") hide()
         return
      }
      const { x, band } = caretAt()
      const spots = (cw: number, ch: number): [number, number][] => [
         [inside(x, cw), band[1]],
         [inside(x, cw), band[0] - ch],
      ]
      if (open(w.card, [{ room: null, spots }], [band])) {
         mode = "key"
         word = w
      }
   }

   // The popup's card as last shown: what decides its content and its place. The same again leaves the
   // card as it is (typing keeps the highlighted offer, and the popup tells it again on every keystroke).
   let shownFor = ""

   // The popup's highlighted offer: its card beside the list (right, else left), off the caret's row.
   function show(o: Offer | null, at: DOMRect | null, caretBox: CaretBox | null = null): void {
      if (disposed) return
      popup = at !== null
      if (o === null || at === null) {
         if (mode === "popup") hide()
         return
      }
      cancel()
      const c = o.kind === "step" ? step(o.step ?? undefined) : o.kind === "key" ? member(o.label, o.node) : null
      if (c === null) return hide()
      const r = overlay.getBoundingClientRect()
      const W = overlay.clientWidth
      const H = overlay.clientHeight
      const { band } = caretAt(caretBox ?? undefined)
      const cw = ed.geometry().cw
      const key = JSON.stringify([c, at.top, at.left, at.right, r.top, r.left, W, H, band, cw])
      if (mode === "popup" && key === shownFor) return
      const top = at.top - r.top
      const right = at.right - r.left + GAP
      const left = at.left - r.left - GAP
      const ys = (ch: number): number[] => [top, H - ch, band[0] - ch, band[1]]
      const min = MIN_CH * cw
      const tries: Try[] = []
      if (W <= 0) tries.push({ room: null, spots: () => [[right, top]] })
      else {
         if (W - right >= min) tries.push({ room: W - right, spots: (_, ch) => ys(ch).map((y) => [right, y]) })
         if (left >= min) tries.push({ room: left, spots: (cw, ch) => ys(ch).map((y) => [left - cw, y]) })
      }
      if (open(c, tries, [band])) {
         mode = "popup"
         shownFor = key
      }
   }

   const ac = new AbortController()
   const signal = ac.signal
   box.addEventListener(
      "pointermove",
      (e) => {
         if (popup || ed.composing() || e.pointerType === "touch" || e.buttons !== 0) return cancel()
         if (mode === "hover" && word !== null) {
            // Still over its word (the same token, whose card shows): no card to build.
            const pos = ed.posAt(e.clientX, e.clientY)
            if (pos !== null && word.from <= pos && pos < word.to) return
            hide()
         } else if (mode !== null) return
         cancel()
         const { clientX, clientY } = e
         timer = setTimeout(() => rested(clientX, clientY), REST_MS)
      },
      { signal },
   )
   box.addEventListener(
      "pointerleave",
      () => {
         cancel()
         if (mode === "hover") hide()
      },
      { signal },
   )
   box.addEventListener("pointerdown", drop, { signal })
   box.addEventListener("blur", drop, { signal })
   // On the way down, as the popup's keys are: a key the popup claims (stopping it there) still drops a
   // hover or keyboard card.
   ed.el.addEventListener(
      "keydown",
      (e) => {
         if (ed.composing() || e.isComposing || e.target !== box) return
         const plain = !modified(e)
         if (e.ctrlKey && e.shiftKey && !e.altKey && !e.metaKey && isSpace(e)) {
            e.preventDefault()
            e.stopPropagation()
            atCaret()
         } else if (plain && e.key === "Escape" && (mode === "hover" || mode === "key")) {
            // Escape dismisses the card, and only the card: not the page.
            e.preventDefault()
            e.stopPropagation()
            drop()
         } else drop()
      },
      { capture: true, signal },
   )
   const unsubscribe = [
      ed.onChange(drop),
      ed.onPlace(drop),
      ed.onCaret(() => {
         if (mode !== "key" || word === null) return
         const p = ed.caret()
         if (p < word.from || p > word.to) hide()
      }),
      ed.onComposition((on) => {
         if (on) drop()
      }),
   ]

   return {
      show,
      dispose(): void {
         if (disposed) return
         disposed = true
         cancel()
         hide()
         ac.abort()
         for (const u of unsubscribe) u()
         card.remove()
      },
   }
}

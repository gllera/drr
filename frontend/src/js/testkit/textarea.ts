// testkit/textarea.ts — a browser's textarea editing, as the folding configuration editor
// (manage/config-editor.ts, D209) sees it. jsdom changes a textarea's value only when a
// script sets it, so these helpers play the browser's part.
//
// Each edit dispatches `beforeinput` (an InputEvent that bubbles and is cancelable unless told
// otherwise). Unless that is cancelled, it changes the value and the caret as a browser would,
// then dispatches `input` with the same inputType. Each returns whether the edit happened. A
// read-only or disabled box takes no edit and fires nothing, as in a browser.
//
// jsdom has no ClipboardEvent and no DataTransfer: clip() dispatches a plain Event carrying a fake
// clipboardData. compose() plays an IME: compositionstart, then per character a beforeinput that
// cannot be cancelled and an input with isComposing, then compositionend.

type Box = HTMLTextAreaElement
export interface EditOpts {
   cancelable?: boolean
}

const editable = (box: Box): boolean => !box.readOnly && !box.disabled
const high = (c: number): boolean => c >= 0xd800 && c <= 0xdbff
const low = (c: number): boolean => c >= 0xdc00 && c <= 0xdfff

// input: [from, to) becomes text, as the browser does it for inputType.
export function input(box: Box, from: number, to: number, text: string, inputType: string, o?: EditOpts): boolean {
   if (!editable(box)) return false
   const data = inputType === "insertText" ? text : null
   const init = { inputType, data, bubbles: true }
   if (!box.dispatchEvent(new InputEvent("beforeinput", { ...init, cancelable: o?.cancelable ?? true }))) return false
   box.setRangeText(text, from, to, "end")
   box.dispatchEvent(new InputEvent("input", init))
   return true
}

// typeText types s one character at a time: insertText, or insertLineBreak for "\n".
export function typeText(box: Box, s: string): boolean {
   let ok = true
   for (const ch of s) {
      const kind = ch === "\n" ? "insertLineBreak" : "insertText"
      ok = input(box, box.selectionStart, box.selectionEnd, ch, kind) && ok
   }
   return ok
}

// backspace deletes the selection, or the character (a surrogate pair whole) before a collapsed caret.
export function backspace(box: Box, o?: EditOpts): boolean {
   let a = box.selectionStart
   const b = box.selectionEnd
   if (a === b) {
      if (a === 0) return false
      a -= a >= 2 && low(box.value.charCodeAt(a - 1)) && high(box.value.charCodeAt(a - 2)) ? 2 : 1
   }
   return input(box, a, b, "", "deleteContentBackward", o)
}

// del deletes the selection, or the character after a collapsed caret.
export function del(box: Box, o?: EditOpts): boolean {
   const a = box.selectionStart
   let b = box.selectionEnd
   if (a === b) {
      if (b >= box.value.length) return false
      b += high(box.value.charCodeAt(b)) && low(box.value.charCodeAt(b + 1)) ? 2 : 1
   }
   return input(box, a, b, "", "deleteContentForward", o)
}

export function paste(box: Box, s: string): boolean {
   return input(box, box.selectionStart, box.selectionEnd, s, "insertFromPaste")
}

// compose types s through an IME, over the selection; compositionend comes last.
export function compose(box: Box, s: string): boolean {
   if (!editable(box)) return false
   const start = box.selectionStart
   let end = box.selectionEnd
   box.dispatchEvent(new CompositionEvent("compositionstart", { bubbles: true, data: "" }))
   let cur = ""
   for (const ch of s) {
      cur += ch
      const init = { inputType: "insertCompositionText", data: cur, bubbles: true }
      box.dispatchEvent(new InputEvent("beforeinput", { ...init, cancelable: false }))
      box.setRangeText(cur, start, end, "end")
      end = start + cur.length
      box.dispatchEvent(new InputEvent("input", { ...init, isComposing: true }))
   }
   box.dispatchEvent(new CompositionEvent("compositionend", { bubbles: true, data: s }))
   return true
}

// clip copies or cuts: what the page set as text/plain, or null when the default ran (a cut's
// default deletes the selection, as deleteByCut).
export function clip(box: Box, type: "copy" | "cut"): string | null {
   const data = new Map<string, string>()
   const ev = new Event(type, { bubbles: true, cancelable: true })
   Object.defineProperty(ev, "clipboardData", {
      value: {
         setData: (t: string, v: string) => void data.set(t, v),
         getData: (t: string) => data.get(t) ?? "",
      },
   })
   if (box.dispatchEvent(ev)) {
      const [a, b] = [box.selectionStart, box.selectionEnd]
      if (type === "cut" && a !== b) input(box, a, b, "", "deleteByCut")
      return null
   }
   return data.get("text/plain") ?? ""
}

export function selectAll(box: Box): void {
   box.setSelectionRange(0, box.value.length, "forward")
}

// key dispatches a keydown: true when it was not prevented.
export function key(box: Box, init: KeyboardEventInit): boolean {
   return box.dispatchEvent(new KeyboardEvent("keydown", { bubbles: true, cancelable: true, ...init }))
}

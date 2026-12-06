// manage/config-check.test.ts — the configuration editor's live check (D214): 800 ms
// after the last change the text is posted as Review posts it, one check at a time, the newest text
// waiting; the status line says what the answer was; the errors' lines are marked on the paint and
// follow their lines through later edits until the next answer. The editor is the real folding
// editor (config-editor.ts); the paint is a stub that records the marks; the route is a stub whose
// answers the test settles, and its failures are the ApiErrors the real transport raises (a 400 with
// its errors, a busy 409, a network failure, an expired session). Layout and the real route are
// config-check.e2e.test.ts's.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import { ApiError } from "../api"
import { foldEditor, type FoldEditor } from "./config-editor"
import { liveCheck } from "./config-check"
import type { Mark, Paint } from "./config-paint"
import type { ConfigPlanView } from "./types"
import { DOC } from "../testkit/config-doc"
import { key } from "../testkit/textarea"

const BASE = "the base"
const LOCKED = "store is locked by another drr process — the fetch loop may be running; try again"

interface Req {
   base: string
   yaml: string
}
interface Posted {
   req: Req
   resolve: (p: ConfigPlanView) => void
   reject: (e: unknown) => void
}

let ed: FoldEditor
let check: ReturnType<typeof liveCheck>
let posts: Posted[]
let marks: Mark[][]
let listed: { lines: { line: number; message: string }[]; posted: string }[]

const paint: Paint = {
   syntax: () => {
      throw new Error("the check reads no syntax")
   },
   setMarks: (m) => void marks.push(m),
   dispose: () => {},
}

beforeEach(() => {
   vi.useFakeTimers()
   posts = []
   marks = []
   listed = []
   ed = foldEditor()
   ed.load(DOC)
   document.body.append(ed.el)
   check = liveCheck({
      ed,
      paint,
      base: () => BASE,
      opened: DOC,
      post: (req) => new Promise<ConfigPlanView>((resolve, reject) => posts.push({ req, resolve, reject })),
      listErrors: (lines, posted) => void listed.push({ lines, posted }),
   })
   document.body.append(check.el)
})
afterEach(() => {
   check.dispose()
   ed.dispose()
   document.body.replaceChildren()
   vi.useRealTimers()
})

const lines = DOC.split("\n")
const lineStart = (l: number, t = ed.text()): number => t.split("\n").slice(0, l).join("\n").length + (l > 0 ? 1 : 0)
// An edit: `text` in place of [from, to), as the operator's replace (one undo step).
const edit = (from: number, to: number, text: string): void => ed.replace(from, to, text)
// A change of line 3's value ("version: 1" → "version: <v>").
const version = (v: string | number): void => {
   const at = lineStart(3) + "version: ".length
   edit(at, lineStart(3) + ed.text().split("\n")[3].length, String(v))
}
const ctrl = (k: string, more: KeyboardEventInit = {}) =>
   key(ed.box, { key: k, code: "Key" + k.toUpperCase(), ctrlKey: true, ...more })
// The answers' promises settled, and every timer due.
const flush = async (ms = 0): Promise<void> => {
   await vi.advanceTimersByTimeAsync(ms)
}
const status = (): string => check.el.textContent ?? ""
// The marks the paint holds now, 1-based (as the server counts lines).
const marked = (): [number, string][] => (marks.at(-1) ?? []).map((m) => [m.line + 1, m.message])

const plan = (changes: number, conflicts = 0): ConfigPlanView => ({
   changes: Array.from({ length: changes }, (_, i) => ({
      op: "~",
      kind: "feed",
      key: String(i),
      label: "F",
      text: { subject: `feed ${i} "F"` },
   })),
   conflicts: Array.from({ length: conflicts }, () => ({
      kind: "feed",
      key: "0",
      label: "F",
      field: "title",
      mine: '"a"',
      store: '"b"',
      text: 'feed 0 "F"  title: yours a, the store now b: edit to resolve',
   })),
   base: BASE,
   plan: "fp",
})
// The 400 the route answers: every error with its line (0: none), the first one in `error`.
const invalid = (errors: { line: number; message: string }[]): ApiError => {
   const first = errors[0].line > 0 ? `line ${errors[0].line}: ${errors[0].message}` : errors[0].message
   return new ApiError("http", 400, first, first, { error: first, errors })
}
const busy = (): ApiError => new ApiError("http", 409, LOCKED, LOCKED, { error: LOCKED })
const offline = (): ApiError => new ApiError("network", 0, "POST /api/config/plan: Failed to fetch")
const expired = (): ApiError => new ApiError("session", 200, "POST /api/config/plan: the session expired")

// A change, its pause, and the check it posts (the newest post).
async function checked(v: string | number): Promise<Posted> {
   version(v)
   await flush(800)
   expect(posts.length).toBeGreaterThan(0)
   return posts.at(-1)!
}

describe("the live check (D214)", () => {
   it("waits 800 ms after the last change", async () => {
      version(2)
      await flush(799)
      expect(posts).toHaveLength(0)
      version(3) // the pause starts again
      await flush(799)
      expect(posts).toHaveLength(0)
      await flush(1)
      expect(posts).toHaveLength(1)
      // The base and the whole document, folded lines included, as Review posts them.
      expect(posts[0].req).toEqual({ base: BASE, yaml: ed.text() })
      expect(ed.text()).toBe(DOC.replace("version: 1", "version: 3"))
      await flush(5000)
      expect(posts).toHaveLength(1)
   })

   it("none while the text is the opened one: the status empty, the marks cleared", async () => {
      // Edited and back: nothing to check.
      version(2)
      version(1)
      await flush(2000)
      expect(posts).toHaveLength(0)
      expect(status()).toBe("")

      // A check's errors, then the text back to the opened one.
      const p = await checked(2)
      p.reject(invalid([{ line: 5, message: "bad" }]))
      await flush()
      expect(status()).toBe("1 error")
      expect(marked()).toEqual([[5, "bad"]])
      version(1)
      expect(status()).toBe("")
      expect(marked()).toEqual([])
      await flush(2000)
      expect(posts).toHaveLength(1)

      // A check in flight when the text goes back: its answer is dropped.
      const q = await checked(4)
      expect(status()).toBe("Checking…")
      version(1)
      expect(status()).toBe("")
      q.reject(invalid([{ line: 5, message: "late" }]))
      await flush(2000)
      expect(status()).toBe("")
      expect(marked()).toEqual([])
      expect(posts).toHaveLength(2)
   })

   it("none while paused", async () => {
      check.pause(true)
      version(2)
      await flush(2000)
      expect(posts).toHaveLength(0)
      // A pause pending when the check is held is dropped.
      check.pause(false)
      version(3)
      await flush(400)
      check.pause(true)
      await flush(2000)
      expect(posts).toHaveLength(0)
      // Let go: the text differs from the last checked, so it is checked after the pause.
      check.pause(false)
      await flush(799)
      expect(posts).toHaveLength(0)
      await flush(1)
      expect(posts).toHaveLength(1)
      expect(posts[0].req.yaml).toBe(ed.text())
      // Its answer shown, a hold and a release with the text unchanged check nothing again.
      posts[0].resolve(plan(1))
      await flush()
      expect(status()).toBe("No errors · 1 change")
      check.pause(true)
      check.pause(false)
      await flush(2000)
      expect(posts).toHaveLength(1)
      expect(status()).toBe("No errors · 1 change")
   })

   it("statuses", async () => {
      expect(status()).toBe("")
      let p = await checked(2)
      expect(status()).toBe("Checking…")
      p.resolve(plan(3))
      await flush()
      expect(status()).toBe("No errors · 3 changes")
      expect(check.el.querySelector("button")).toBeNull()

      p = await checked(3)
      p.resolve(plan(1))
      await flush()
      expect(status()).toBe("No errors · 1 change")

      p = await checked(4)
      const errors = [
         { line: 5, message: 'feed 0: recipe "nope" does not exist' },
         { line: 9, message: 'transform "deals": a field is missing' },
      ]
      p.reject(invalid(errors))
      await flush()
      expect(status()).toBe("2 errors")
      const btn = check.el.querySelector<HTMLButtonElement>("button")!
      expect(btn.textContent).toBe("2 errors")
      expect(btn.type).toBe("button")
      btn.click()
      expect(listed).toEqual([{ lines: errors, posted: p.req.yaml }])

      p = await checked(5)
      p.reject(invalid([{ line: 9, message: "one" }]))
      await flush()
      expect(status()).toBe("1 error")

      p = await checked(6)
      p.resolve(plan(0, 2))
      await flush()
      expect(status()).toBe("Conflicts with changes made elsewhere: Review to resolve")

      p = await checked(7)
      p.reject(offline())
      await flush()
      expect(status()).toBe("Not checked: offline")

      p = await checked(8)
      p.reject(expired())
      await flush()
      expect(status()).toBe("Not checked: session expired")

      p = await checked(9)
      p.reject(busy())
      await flush()
      expect(status()).toBe("Not checked: store busy")

      // A plan with nothing to apply (a comment changed): no errors, no count.
      p = await checked(10)
      p.resolve(plan(0))
      await flush()
      expect(status()).toBe("No errors")
   })

   it("one at a time: changes during a check post once more, with the newest text", async () => {
      const first = await checked(2)
      for (const v of [3, 4, 5]) {
         version(v)
         await flush(1000)
      }
      expect(posts).toHaveLength(1)
      expect(status()).toBe("Checking…")
      first.resolve(plan(1))
      await flush()
      expect(posts).toHaveLength(2)
      expect(posts[1].req.yaml).toBe(DOC.replace("version: 1", "version: 5"))
      expect(status()).toBe("Checking…")
      posts[1].resolve(plan(1))
      await flush(5000)
      expect(posts).toHaveLength(2)
      expect(status()).toBe("No errors · 1 change")

      // A change still in its pause when the check answers waits for its pause to end.
      const third = await checked(6)
      version(7)
      await flush(900)
      version(8)
      await flush(100)
      third.resolve(plan(1))
      await flush()
      expect(posts).toHaveLength(3)
      await flush(699)
      expect(posts).toHaveLength(3)
      await flush(1)
      expect(posts).toHaveLength(4)
      expect(posts[3].req.yaml).toBe(DOC.replace("version: 1", "version: 8"))
   })

   it("a stale answer is dropped", async () => {
      // A check in flight when a Review holds the check: once let go, the newer text is posted
      // without waiting for it, and its answer, arriving after, sets nothing.
      const old = await checked(2)
      check.pause(true)
      check.pause(false)
      version(3)
      await flush(800)
      expect(posts).toHaveLength(2)
      const fresh = posts[1]
      expect(fresh.req.yaml).toBe(DOC.replace("version: 1", "version: 3"))
      old.reject(invalid([{ line: 5, message: "stale" }]))
      await flush()
      expect(marked()).toEqual([])
      expect(status()).toBe("Checking…")
      fresh.reject(invalid([{ line: 9, message: "fresh" }]))
      await flush()
      expect(marked()).toEqual([[9, "fresh"]])
      expect(status()).toBe("1 error")
      expect(posts).toHaveLength(2)
   })

   it("marks follow their lines", async () => {
      const p = await checked(2)
      p.reject(
         invalid([
            { line: 5, message: "five" },
            { line: 9, message: "nine" },
         ]),
      )
      await flush()
      expect(marked()).toEqual([
         [5, "five"],
         [9, "nine"],
      ])
      // Two lines inserted above line 5.
      edit(lineStart(4), lineStart(4), "a: 1\nb: 2\n")
      expect(ed.text().split("\n")[6]).toBe(lines[4])
      expect(marked()).toEqual([
         [7, "five"],
         [11, "nine"],
      ])
      // The errors' links go where the lines are now.
      check.el.querySelector<HTMLButtonElement>("button")!.click()
      expect(listed.at(-1)).toEqual({
         lines: [
            { line: 7, message: "five" },
            { line: 11, message: "nine" },
         ],
         posted: p.req.yaml,
      })
      // Through undo and redo.
      expect(ctrl("z")).toBe(false)
      expect(marked()).toEqual([
         [5, "five"],
         [9, "nine"],
      ])
      expect(ctrl("z", { shiftKey: true })).toBe(false)
      expect(marked()).toEqual([
         [7, "five"],
         [11, "nine"],
      ])
      // A fold moves no line.
      const count = marks.length
      ed.collapseAll()
      ed.expandAll()
      expect(marks).toHaveLength(count)
      // Typing inside a line moves none either: the paint is not told again.
      edit(lineStart(0), lineStart(0), "#")
      expect(marks).toHaveLength(count)
      // A marked line deleted takes its mark with it.
      edit(lineStart(10), lineStart(11), "")
      expect(marked()).toEqual([[7, "five"]])
      // The next answer replaces them all.
      await flush(800)
      expect(posts).toHaveLength(2)
      posts[1].reject(invalid([{ line: 2, message: "two" }]))
      await flush()
      expect(marked()).toEqual([[2, "two"]])
   })

   it("an error past the last line marks the last line; one at line 0 is listed only", async () => {
      const p = await checked(2)
      const n = ed.text().split("\n").length
      p.reject(
         invalid([
            { line: 0, message: "the base is not a configuration" },
            { line: n + 5, message: "past the end" },
         ]),
      )
      await flush()
      expect(status()).toBe("2 errors")
      expect(marked()).toEqual([[n, "past the end"]])
      check.el.querySelector<HTMLButtonElement>("button")!.click()
      expect(listed.at(-1)!.lines).toEqual([
         { line: 0, message: "the base is not a configuration" },
         { line: n, message: "past the end" },
      ])
      // A 400 with no list is one error, its message alone.
      const q = await checked(3)
      q.reject(new ApiError("http", 400, "bad request", "bad request", { error: "bad request" }))
      await flush()
      expect(status()).toBe("1 error")
      expect(marked()).toEqual([])
   })

   it("a list the button opened is cleared once by the next change, and no answer draws it again", async () => {
      const open = (): void => check.el.querySelector<HTMLButtonElement>("button")!.click()
      let p = await checked(2)
      p.reject(invalid([{ line: 5, message: "five" }]))
      await flush()
      // Opened while a newer text waits for its pause.
      version(3)
      open()
      const first = { lines: [{ line: 5, message: "five" }], posted: p.req.yaml }
      expect(listed).toEqual([first])
      // That text's answer, with errors, leaves the list alone.
      await flush(800)
      p = posts.at(-1)!
      expect(p.req.yaml).toBe(DOC.replace("version: 1", "version: 3"))
      p.reject(
         invalid([
            { line: 5, message: "five" },
            { line: 9, message: "nine" },
         ]),
      )
      await flush()
      expect(status()).toBe("2 errors")
      expect(listed).toEqual([first])
      // The first change clears it, once; nothing after lists it again.
      version(4)
      expect(listed).toEqual([first, { lines: [], posted: "" }])
      version(5)
      await flush(800)
      posts.at(-1)!.reject(invalid([{ line: 9, message: "nine" }]))
      await flush()
      version(6)
      await flush(800)
      posts.at(-1)!.resolve(plan(1))
      await flush()
      expect(listed).toHaveLength(2)
      // A Review (the check held) lists its own there: a change after it leaves that list alone.
      version(7)
      await flush(800)
      posts.at(-1)!.reject(invalid([{ line: 5, message: "five" }]))
      await flush()
      open()
      expect(listed).toHaveLength(3)
      check.pause(true)
      check.pause(false)
      version(8)
      expect(listed).toHaveLength(3)
   })

   it("the status line is written only when its state or its text changes", async () => {
      const seen: string[] = []
      const mo = new MutationObserver(() => seen.push(status()))
      mo.observe(check.el, { childList: true, characterData: true, subtree: true })
      const settled = async (): Promise<string[]> => {
         await flush()
         mo.takeRecords()
         return seen
      }
      const p = await checked(2)
      p.reject(invalid([{ line: 5, message: "a" }]))
      await settled()
      expect(seen).toEqual(["Checking…", "1 error"])
      // Edits that move the marks write nothing to the status.
      edit(lineStart(4), lineStart(4), "x: 1\n")
      edit(lineStart(4), lineStart(5), "")
      await settled()
      expect(seen).toEqual(["Checking…", "1 error"])
      // The same count again.
      const q = await checked(3)
      q.reject(invalid([{ line: 9, message: "b" }]))
      await settled()
      expect(seen).toEqual(["Checking…", "1 error", "Checking…", "1 error"])
      // Another count, then no errors.
      const r = await checked(4)
      r.reject(
         invalid([
            { line: 5, message: "a" },
            { line: 9, message: "b" },
         ]),
      )
      await settled()
      const s = await checked(5)
      s.resolve(plan(1))
      await settled()
      expect(seen).toEqual([
         "Checking…",
         "1 error",
         "Checking…",
         "1 error",
         "Checking…",
         "2 errors",
         "Checking…",
         "No errors · 1 change",
      ])
      mo.disconnect()
   })

   it("aria: only a change in the error count is announced", async () => {
      // The status line is no live region: a visually hidden polite one says the error count alone.
      expect(check.el.hasAttribute("aria-live")).toBe(false)
      const region = ed.el.querySelector<HTMLElement>(".srr-config-announce")!
      expect(region.getAttribute("aria-live")).toBe("polite")
      expect(region.textContent).toBe("")
      const said: string[] = []
      const mo = new MutationObserver(() => said.push(region.textContent ?? ""))
      mo.observe(region, { childList: true, characterData: true, subtree: true })
      // Checking… is not announced.
      let p = await checked(2)
      expect(status()).toBe("Checking…")
      await flush()
      expect(said).toEqual([])
      p.reject(
         invalid([
            { line: 5, message: "a" },
            { line: 9, message: "b" },
         ]),
      )
      await flush()
      expect(region.textContent).toBe("2 errors")
      // Two other errors: the count is the same, nothing said.
      p = await checked(3)
      p.reject(
         invalid([
            { line: 6, message: "c" },
            { line: 8, message: "d" },
         ]),
      )
      await flush()
      // Edits moving the marks: no error count, nothing said.
      edit(lineStart(4), lineStart(4), "x: 1\n")
      edit(lineStart(4), lineStart(5), "")
      expect(said).toEqual(["2 errors"])
      // Conflicts: a text with no errors, so after errors it says so (D214).
      p = await checked(4)
      p.resolve(plan(0, 1))
      await flush()
      expect(status()).toBe("Conflicts with changes made elsewhere: Review to resolve")
      expect(said).toEqual(["2 errors", "No errors"])
      // A check that failed: nothing said.
      p = await checked(5)
      p.reject(offline())
      await flush()
      expect(said).toEqual(["2 errors", "No errors"])
      // No errors again, and the change count moving: nothing said.
      p = await checked(6)
      p.resolve(plan(1))
      await flush()
      expect(region.textContent).toBe("No errors")
      expect(said).toEqual(["2 errors", "No errors"])
      p = await checked(7)
      p.resolve(plan(2))
      await flush()
      expect(status()).toBe("No errors · 2 changes")
      p = await checked(8)
      p.reject(invalid([{ line: 5, message: "a" }]))
      await flush()
      // The text back to the opened one: its errors gone with it.
      version(1)
      await flush()
      expect(said).toEqual(["2 errors", "No errors", "1 error", "No errors"])
      expect(said).not.toContain("Checking…")
      mo.disconnect()
      // It goes with the check.
      check.dispose()
      expect(ed.el.querySelector(".srr-config-announce")).toBeNull()
   })

   it("an editor off the page or disposed checks nothing", async () => {
      ed.el.remove()
      version(2)
      await flush(2000)
      expect(posts).toHaveLength(0)
      document.body.append(ed.el)
      version(3)
      await flush(800)
      expect(posts).toHaveLength(1)
      check.dispose()
      posts[0].reject(invalid([{ line: 5, message: "late" }]))
      version(4)
      await flush(2000)
      expect(posts).toHaveLength(1)
      expect(marked()).toEqual([])
   })
})

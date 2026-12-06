// manage/config.ts: the Configuration editor (D204; the config editor
// design's "Part 2"), drawn into a host (drawConfig), as the Settings page's
// Configuration section draws it (D206; settings/config.test.ts
// has the section). The store's whole configuration as one YAML document in
// a folding text box; Review changes plans the edit and shows the full
// change list in the same host (deletions with their cost, the side effects
// as notes, a long text's line diff), Apply applies exactly that list, calls
// its owner's applied() and ends in mutated(). A conflict hides Apply, and
// Back to editing loads the merged text against the new base; a 400 lists
// its errors above the text; a 409 on Apply shows the new list. The leave
// check asks "Discard your changes?" while the text is edited (R26). The
// routes are stubbed (their own tests are Go's): the bodies are
// serve_config.go's views.
//
// The text is the folding editor (config-editor.ts, D209): the box
// shows the document minus its folded lines, so a test reads the whole
// document through doc() (select all, copy) and replaces it by a select-all
// paste. The folding, the navigation (config-nav.ts, D215: the path
// in the title row, a value opened in the box's place and written back before
// Review posts and before the leave check compares) and the live check have a
// describe each, last.

import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest"
import { shimDialog } from "../testkit/dialog"
import { backspace, clip, key, paste, selectAll, typeText } from "../testkit/textarea"
import type { ConfigChangeView, ConfigPlanView, OverviewView } from "./types"

vi.mock("../refresh", () => ({ requestRefresh: vi.fn() }))
// The live check is the real one, recording the opened text it is built with: drawConfig must give it
// the opened text (D214).
const atMount = vi.hoisted(() => ({ opened: [] as string[] }))
vi.mock("./config-check", async (importOriginal) => {
   const real = await importOriginal<typeof import("./config-check")>()
   return {
      ...real,
      liveCheck: (o: Parameters<typeof real.liveCheck>[0]) => {
         atMount.opened.push(o.opened)
         return real.liveCheck(o)
      },
   }
})

import * as refresh from "../refresh"
import { drawConfig, type ConfigEditor } from "./config"
import { setNotice } from "./kit"
import { invalidate } from "./overview"

const json = (status: number, body: unknown): Response =>
   new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } })

const SNAPSHOT: OverviewView = {
   feeds: [],
   tags: [],
   recipes: {},
   gen: 1,
   last_id: -1,
   fetched_at: 0,
   total: 0,
   dedup_days: 30,
   version: "test",
}

// The document as GET /api/config opens it, and as the operator edits it:
// feed 12 gains a tag, feed 40 is removed.
const OPENED = `# drr configuration.
feeds:
  - id: 12
    title: Foo
    url: https://example.com/foo.xml
    tags: [english]
  - id: 40
    title: Old blog
    url: https://example.com/old.xml
`
const EDITED = `# drr configuration.
feeds:
  - id: 12
    title: Foo
    url: https://example.com/foo.xml
    tags: [english, ai]
`

const TAG_CHANGE: ConfigChangeView = {
   op: "~",
   kind: "feed",
   key: "12",
   label: "Foo",
   fields: [{ name: "tags", before: '["english"]', after: '["english","ai"]' }],
   text: { subject: 'feed 12 "Foo"', fields: ["tags: english → english, ai"] },
}
const FEED_DELETE: ConfigChangeView = {
   op: "-",
   kind: "feed",
   key: "40",
   label: "Old blog",
   cost: { articles: 3, saved: 1, branches: 0, filed: 0 },
   text: { subject: 'feed 40 "Old blog"', cost: "3 articles, 1 saved: deleted for good" },
}
const PLAN: ConfigPlanView = { changes: [TAG_CHANGE, FEED_DELETE], base: OPENED, plan: "fp-1" }

interface Call {
   method: string
   path: string
   body?: unknown
}

// The stubbed fetch: GET /api/overview answers the snapshot (mutated()'s
// re-read); every other route answers from its queue, in order. A queued
// promise holds its request in flight until the test settles it (pending()).
type Answer = Response | Promise<Response>
function stubFetch(answers: Record<string, Answer[]>): Call[] {
   const calls: Call[] = []
   vi.stubGlobal(
      "fetch",
      vi.fn(async (input: string, init?: RequestInit) => {
         const u = new URL(input, "http://localhost")
         const method = init?.method ?? "GET"
         calls.push({
            method,
            path: u.pathname,
            body: typeof init?.body === "string" ? JSON.parse(init.body) : undefined,
         })
         if (method === "GET" && u.pathname === "/api/overview") return json(200, SNAPSHOT)
         const r = answers[`${method} ${u.pathname}`]?.shift()
         if (!r) throw new Error(`no answer for ${method} ${u.pathname}`)
         return r
      }),
   )
   return calls
}

// The editor's host on the page, as the section's is, and the editor in it.
let host: HTMLElement
let ed: ConfigEditor
const applied = vi.fn()
const reload = vi.fn()
const root = (): HTMLElement => host
const text = (): HTMLTextAreaElement => root().querySelector<HTMLTextAreaElement>("textarea.srr-config-text")!
const visible = (el: Element): boolean => el.closest("[hidden]") === null
// The buttons a user can see below the title row, by label.
const buttons = (): string[] =>
   [...root().querySelectorAll("button")]
      .filter((b) => visible(b) && b.closest(".srr-config-top") === null)
      .map((b) => b.textContent ?? "")
const button = (label: string): HTMLButtonElement => {
   const b = [...root().querySelectorAll("button")].find((x) => visible(x) && x.textContent === label)
   if (!b) throw new Error(`no visible button "${label}"`)
   return b
}
// The title row's buttons a user can see.
const topButtons = (): string[] =>
   [...root().querySelectorAll(".srr-config-top button")].filter(visible).map((b) => b.textContent ?? "")
const selected = (t: HTMLTextAreaElement): string => t.value.slice(t.selectionStart, t.selectionEnd)
const arrow = (line: number): HTMLElement =>
   root().querySelector<HTMLElement>(`.srr-config-arrow[data-line="${line}"]`)!
const list = (): HTMLElement => root().querySelector<HTMLElement>(".srr-config-list")!
// Each change's or conflict's line, as the terminal's list writes it.
const lines = (): string[] => [...list().querySelectorAll(":scope > li > .line")].map((l) => l.textContent ?? "")
const errors = (): string[] =>
   [...root().querySelectorAll(".srr-config-errors > li")].filter(visible).map((li) => li.textContent ?? "")
const writes = (calls: Call[]): Call[] => calls.filter((c) => c.method !== "GET")
const tick = () => new Promise((r) => setTimeout(r, 0))
const settle = async () => {
   for (let i = 0; i < 10; i++) await tick()
}
// The whole document, folded lines included: the box shows only its projection.
const doc = (): string => {
   selectAll(text())
   return clip(text(), "copy") ?? ""
}
// A select-all paste replaces the whole document, folded lines too.
const edit = (value: string): void => {
   selectAll(text())
   paste(text(), value)
}
// The leave check's answer if it came at once, else "pending" (its question up).
const now = async (p: Promise<boolean>): Promise<boolean | "pending"> =>
   Promise.race([p, tick().then(() => "pending" as const)])

// An answer the test settles later: the request stays in flight until then.
function pending(): { answer: Promise<Response>; settle: (r: Response) => void } {
   let settle!: (r: Response) => void
   const answer = new Promise<Response>((r) => (settle = r))
   return { answer, settle }
}

// netFailure is a fetch that rejects: no HTTP answer at all.
function netFailure(): Promise<Response> {
   const p = Promise.reject(new TypeError("Failed to fetch"))
   p.catch(() => {}) // handled: the stub awaits it later
   return p
}

// draw puts the editor on `yaml` into a fresh host on the page.
function draw(yaml = OPENED): ConfigEditor {
   host = document.createElement("section")
   host.className = "config"
   document.body.append(host)
   ed = drawConfig(host, yaml, { applied, reload })
   return ed
}

// Draws the editor on OPENED, edits it to EDITED and reviews it against
// `plan`; `more` queues the answers after it (another plan's after `plan`).
async function review(plan: Answer, more: Record<string, Answer[]> = {}): Promise<Call[]> {
   const calls = stubFetch({
      ...more,
      "POST /api/config/plan": [plan, ...(more["POST /api/config/plan"] ?? [])],
   })
   draw()
   edit(EDITED)
   button("Review changes").click()
   await settle()
   return calls
}

let shown: string[]

beforeAll(shimDialog)

beforeEach(() => {
   for (const d of document.querySelectorAll("dialog")) d.dispatchEvent(new Event("close"))
   document.body.replaceChildren()
   invalidate()
   shown = []
   setNotice((t) => shown.push(t))
   vi.mocked(refresh.requestRefresh).mockClear()
   applied.mockClear()
   reload.mockClear()
})

afterEach(() => {
   ed?.dispose()
   vi.unstubAllGlobals()
})

describe("drawing", () => {
   it("draws the document folded in the editor, reading nothing", async () => {
      const calls = stubFetch({})
      draw()
      await settle()
      expect(calls).toEqual([])
      expect([...root().children].map((c) => c.className)).toEqual([
         "srr-config-top",
         "srr-config-discard",
         "srr-config-deleted",
         "srr-config-edit",
         "srr-config-review",
      ])
      expect(root().querySelector("h3")).toBeNull() // the page heads the section
      expect(text().value).toBe("# drr configuration.\nfeeds:\n  - id: 12\n  - id: 40\n")
      expect(doc()).toBe(OPENED)
      expect(text().getAttribute("spellcheck")).toBe("false")
      expect(topButtons()).toEqual(["Expand all", "Collapse all"])
      expect(buttons()).toEqual(["Review changes"]) // no Close: the page has its own way out
      expect(errors()).toEqual([])
   })

   it("the box's description names the doors and the assists' keys after the folding's (D214, D215)", () => {
      stubFetch({})
      draw()
      const desc = document.getElementById(text().getAttribute("aria-describedby")!.split(" ")[0])!
      expect(desc.classList.contains("srr-config-desc")).toBe(true)
      expect(desc.textContent).toBe(
         "List entries are folded. Expand all shows every line. " +
            "Ctrl+Shift+] unfolds the block at the cursor, Ctrl+Shift+[ folds it. " +
            "Click a field's name, or the dash of a list entry, to open it: a section shows alone, a value opens " +
            "as plain text. Alt+click places the cursor instead. F2 opens what is at the cursor, and Escape goes " +
            "back up a level; Ctrl+Space suggests what goes there; Ctrl+Shift+Space says what the field at the " +
            "cursor does. Tab and Shift+Tab indent and outdent lines; Ctrl+M switches Tab to moving the focus and " +
            "back. Ctrl+/ comments lines out or back in, and Alt+Up and Alt+Down move an entry past its neighbour.",
      )
   })

   it("the description names the editing keys (D216)", () => {
      stubFetch({})
      draw()
      const desc = document.getElementById(text().getAttribute("aria-describedby")!.split(" ")[0])!
      expect(desc.textContent).toMatch(
         / Tab and Shift\+Tab indent and outdent lines; Ctrl\+M switches Tab to moving the focus and back\. Ctrl\+\/ comments lines out or back in, and Alt\+Up and Alt\+Down move an entry past its neighbour\.$/,
      )
      // The Tab note sits in the edit row, left of the check's status line, hidden while Tab
      // indents.
      const row = root().querySelector(".srr-config-edit > .row")!
      expect([...row.children].map((c) => c.className)).toEqual([
         "srr-config-tabnote",
         "srr-config-status",
         "btn primary",
      ])
      expect(row.querySelector<HTMLElement>(".srr-config-tabnote-text")!.hidden).toBe(true)
      // Enter keeps the indentation: the keys are mounted on the document's editor.
      button("Expand all").click()
      const t = text()
      const at = t.value.indexOf("    title: Foo") + "    title: Foo".length
      t.setSelectionRange(at, at)
      expect(key(t, { key: "Enter", code: "Enter" })).toBe(false)
      expect(doc()).toBe(OPENED.replace("    title: Foo\n", "    title: Foo\n    \n"))
   })

   // On macOS the description names the Mac's keys, as the Tab note does (config-editor.ts's
   // onMac).
   it("on macOS the description names the Mac's editing keys (D216)", () => {
      Object.defineProperty(navigator, "platform", { configurable: true, get: () => "MacIntel" })
      try {
         stubFetch({})
         draw()
         const desc = document.getElementById(text().getAttribute("aria-describedby")!.split(" ")[0])!
         expect(desc.textContent).toMatch(
            / Tab and Shift\+Tab indent and outdent lines; Ctrl\+Shift\+M switches Tab to moving the focus and back\. Cmd\+\/ comments lines out or back in, and Option\+Up and Option\+Down move an entry past its neighbour\.$/,
         )
         expect(root().querySelector(".srr-config-tabnote-text")!.textContent).toBe("Tab moves focus (Ctrl+Shift+M)")
      } finally {
         delete (navigator as { platform?: string }).platform
      }
      expect(navigator.platform).not.toBe("MacIntel")
   })

   it("an error's link unfolds down to its line and selects it", async () => {
      await review(
         json(400, {
            error: "x",
            errors: [
               { line: 5, message: "m" },
               { line: 0, message: "base" },
            ],
         }),
      )
      const lis = [...root().querySelectorAll<HTMLElement>(".srr-config-errors > li")]
      expect(lis).toHaveLength(2)
      const link = lis[0].querySelector<HTMLButtonElement>("button.srr-config-line")!
      button("Collapse all").click() // the pasted document is open: fold it again
      expect(text().value).toBe("# drr configuration.\nfeeds:\n")
      expect(link.textContent).toBe("line 5")
      expect(lis[0].textContent).toBe("line 5: m")
      expect(lis[1].textContent).toBe("base")
      expect(lis[1].querySelector("button")).toBeNull()
      link.click()
      expect(document.activeElement).toBe(text())
      expect(selected(text())).toBe("    url: https://example.com/foo.xml")
   })

   it("after an edit, an error's link puts the caret at its line's start; undone, it selects the line again", async () => {
      await review(json(400, { error: "x", errors: [{ line: 5, message: "m" }] }))
      const link = root().querySelector<HTMLButtonElement>("button.srr-config-line")!
      const t = text()
      button("Collapse all").click()
      const URL_LINE = "    url: https://example.com/foo.xml"
      t.setSelectionRange(0, 0)
      typeText(t, "# a line on top")
      typeText(t, "\n")
      link.click() // the url line is line 6 now
      const start = t.value.indexOf(URL_LINE)
      expect(document.activeElement).toBe(t)
      expect([t.selectionStart, t.selectionEnd]).toEqual([start, start])
      for (let i = 0; i < 5 && doc() !== EDITED; i++) key(t, { key: "z", code: "KeyZ", ctrlKey: true })
      expect(doc()).toBe(EDITED)
      link.click()
      expect(selected(t)).toBe(URL_LINE)
   })

   it("an error whose line was deleted goes to where it was; one past the end goes to the last line", async () => {
      await review(
         json(400, {
            error: "x",
            errors: [
               { line: 4, message: "m" },
               { line: 99, message: "n" },
            ],
         }),
      )
      const [l4, l99] = [...root().querySelectorAll<HTMLButtonElement>("button.srr-config-line")]
      const t = text()
      button("Collapse all").click()
      arrow(2).click()
      arrow(3).click() // unfold feed 12
      const from = t.value.indexOf("    title: Foo\n")
      t.setSelectionRange(from, from + "    title: Foo\n".length)
      backspace(t)
      expect(doc()).not.toContain("title: Foo")
      l4.click()
      const url = t.value.indexOf("    url: https://example.com/foo.xml")
      expect([t.selectionStart, t.selectionEnd]).toEqual([url, url])
      l99.click()
      expect(t.selectionStart).toBe(t.selectionEnd)
      expect(t.selectionStart).toBe(t.value.length)
   })
})

// Ruling R26 (D204): nothing leaves edited text without asking. The leave
// check, which the Settings page asks before every move, asks "Discard your
// changes?" in the host while the text differs from what GET loaded; never a
// native confirm().
const escape = (at: Element): void => {
   at.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }))
}
const discard = (): HTMLElement => root().querySelector<HTMLElement>(".srr-config-discard")!

describe("the leave check (R26)", () => {
   it("with the text unchanged answers yes at once", async () => {
      draw()
      expect(await now(ed.leaveCheck())).toBe(true)
      expect(visible(discard())).toBe(false)
   })

   it("with edited text keeps the text, and asks", async () => {
      draw()
      edit(EDITED)
      expect(await now(ed.leaveCheck())).toBe("pending")
      expect(doc()).toBe(EDITED)
      expect(visible(discard())).toBe(true)
      expect(discard().querySelector("p")!.textContent).toBe("Discard your changes?")
      expect(document.activeElement).toBe(button("Keep editing"))
      expect(buttons()).toEqual(["Keep editing", "Discard", "Review changes"])
   })

   it("Keep editing answers no and goes back to the text; Escape on the question does the same", async () => {
      draw()
      edit(EDITED)
      const first = ed.leaveCheck()
      button("Keep editing").click()
      expect(await first).toBe(false)
      expect(visible(discard())).toBe(false)
      expect(document.activeElement).toBe(text())
      const second = ed.leaveCheck()
      expect(visible(discard())).toBe(true)
      escape(button("Keep editing"))
      expect(await second).toBe(false)
      expect(visible(discard())).toBe(false)
      expect(doc()).toBe(EDITED)
      // With no question up, Escape is not the editor's: it goes on to the page.
      const esc = new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true })
      text().dispatchEvent(esc)
      expect(esc.defaultPrevented).toBe(false)
   })

   it("Discard answers yes and writes nothing", async () => {
      const calls = stubFetch({})
      draw()
      edit(EDITED)
      const asked = ed.leaveCheck()
      button("Discard").click()
      expect(await asked).toBe(true)
      expect(visible(discard())).toBe(false)
      expect(writes(calls)).toEqual([])
      expect(await now(ed.leaveCheck())).toBe(true) // the text is let go
   })

   it("asks from the change list too: the reviewed text is the operator's", async () => {
      await review(json(200, PLAN))
      expect(await now(ed.leaveCheck())).toBe("pending")
      expect(visible(discard())).toBe(true)
      button("Keep editing").click()
      expect(document.activeElement).toBe(button("Back to editing"))
   })

   it("the merged text after a conflict counts as edited", async () => {
      const merged: ConfigPlanView = {
         changes: [],
         conflicts: [
            {
               kind: "dedup_days",
               key: "",
               label: "",
               field: "dedup_days",
               mine: "14",
               store: "60",
               text: "dedup_days: yours 14, the store now 60: edit to resolve",
            },
         ],
         merged: OPENED + "# merged\ndedup_days: 14\n",
         base: OPENED,
         plan: "fp-c",
      }
      await review(json(200, merged))
      button("Back to editing").click()
      expect(await now(ed.leaveCheck())).toBe("pending")
      expect(visible(discard())).toBe(true)
   })
})

// Fix wave F3 (D204): a reload, a closed tab or a navigation away
// asks first (beforeunload) while the editor holds edited text or an Apply
// is in flight, and the guard goes once the text is discarded or applied, or
// the host goes.
describe("leaving the page", () => {
   // A browser's BeforeUnloadEvent has a returnValue of its own, which the
   // guard sets too; jsdom's keeps Event's legacy boolean, so the test's
   // event is given one.
   const unload = (): Event => {
      const e = new Event("beforeunload", { cancelable: true })
      Object.defineProperty(e, "returnValue", { value: "", writable: true })
      window.dispatchEvent(e)
      return e
   }
   const asked = (e: Event): boolean => e.defaultPrevented && Boolean((e as BeforeUnloadEvent).returnValue)
   // How many guards this test's editors added, and how many of those they
   // removed (an earlier test's editor, torn down, may remove its own).
   const guards = (): { added: number; removed: number } => {
      const mine = add.mock.calls.filter(([type]) => type === "beforeunload").map(([, fn]) => fn)
      const removed = remove.mock.calls.filter(([type, fn]) => type === "beforeunload" && mine.includes(fn))
      return { added: mine.length, removed: removed.length }
   }
   let add: ReturnType<typeof vi.spyOn>
   let remove: ReturnType<typeof vi.spyOn>
   beforeEach(() => {
      add = vi.spyOn(window, "addEventListener")
      remove = vi.spyOn(window, "removeEventListener")
   })
   afterEach(() => {
      add.mockRestore()
      remove.mockRestore()
   })

   it("asks while the text differs from what GET loaded, and not once it is the same again", () => {
      draw()
      expect(asked(unload())).toBe(false)
      edit(EDITED)
      expect(asked(unload())).toBe(true)
      edit(OPENED)
      expect(asked(unload())).toBe(false)
   })

   it("asks while an Apply is in flight, and the guard goes when it lands", async () => {
      const held = pending()
      await review(json(200, PLAN), { "POST /api/config/apply": [held.answer] })
      button("Apply").click()
      await settle()
      expect(asked(unload())).toBe(true)
      held.settle(json(200, { deleted: 1, applied: 1 }))
      await settle()
      expect(applied).toHaveBeenCalledTimes(1)
      expect(asked(unload())).toBe(false)
      expect(guards()).toEqual({ added: 1, removed: 1 })
   })

   it("Discard and dispose take the guard away, and a host the page tore down guards nothing", async () => {
      draw()
      edit(EDITED)
      const q = ed.leaveCheck()
      expect(asked(unload())).toBe(true)
      button("Discard").click()
      await q
      expect(asked(unload())).toBe(false)
      expect(guards()).toEqual({ added: 1, removed: 1 })

      draw()
      edit(EDITED)
      ed.dispose()
      expect(asked(unload())).toBe(false)
      expect(guards()).toEqual({ added: 2, removed: 2 })

      draw()
      edit(EDITED)
      root().remove()
      expect(asked(unload())).toBe(false)
      expect(guards()).toEqual({ added: 3, removed: 3 })
   })
})

// Fix round 1 (D204): an Apply in flight cannot be discarded, and
// its outcome is never lost; a Review in flight takes no typing, and its list
// answers a question asked meanwhile.
describe("requests in flight", () => {
   const applyButton = (): HTMLButtonElement =>
      [...root().querySelectorAll<HTMLButtonElement>(".srr-config-review .row button")].at(-1)!

   it("the leave check during an Apply answers no at once, asking nothing; Apply reads Applying…, and the outcome lands", async () => {
      const held = pending()
      await review(json(200, PLAN), { "POST /api/config/apply": [held.answer] })
      button("Apply").click()
      await settle()
      expect(applyButton().textContent).toBe("Applying…")
      expect(applyButton().disabled).toBe(true)
      expect(button("Back to editing").disabled).toBe(true)
      expect(await now(ed.leaveCheck())).toBe(false)
      expect(visible(discard())).toBe(false)
      held.settle(json(409, { changes: [TAG_CHANGE], base: OPENED, plan: "fp-2", error: "moved" }))
      await settle()
      expect(root().querySelector(".srr-config-moved")).not.toBeNull()
      expect(lines()).toEqual(['~ feed 12 "Foo"  tags: english → english, ai'])
      expect(button("Apply").disabled).toBe(false)
      expect(await now(ed.leaveCheck())).toBe("pending") // the question is back once the apply ended
      expect(visible(discard())).toBe(true)
   })

   it("an Apply clicked with the question up answers it no", async () => {
      const held = pending()
      await review(json(200, PLAN), { "POST /api/config/apply": [held.answer] })
      const q = ed.leaveCheck()
      button("Apply").click()
      expect(await q).toBe(false)
      expect(visible(discard())).toBe(false)
      held.settle(json(200, { deleted: 1, applied: 1 }))
      await settle()
      expect(applied).toHaveBeenCalledTimes(1)
   })

   it("a failure that lands after the host left the page goes through the notice, deletions named", async () => {
      const held = pending()
      await review(json(200, PLAN), { "POST /api/config/apply": [held.answer] })
      button("Apply").click()
      await settle()
      root().remove() // the page tore it down: nothing a leave check sees
      held.settle(json(500, { error: "the plan could not be made again", deleted: ["Old blog"] }))
      await settle()
      expect(shown).toEqual([
         "Deleted before the apply stopped: Old blog. The other changes were not applied: the plan could not be made again",
      ])
      expect(refresh.requestRefresh).toHaveBeenCalledTimes(1)
   })

   // No answer of drr's: the server runs the apply on to its end without its
   // client, so "not applied" would be a guess.
   it("a network failure after the host left says the outcome is unknown and refreshes the reader", async () => {
      await review(json(200, PLAN), { "POST /api/config/apply": [netFailure()] })
      root().remove() // the page tore it down before the failure landed
      button("Apply").click()
      await settle()
      expect(shown).toHaveLength(1)
      expect(shown[0]).toContain("No answer from the server: the apply may still be running, may have finished")
      expect(shown[0]).toContain("Reopen Configuration")
      expect(shown[0]).not.toContain("was not applied")
      expect(refresh.requestRefresh).toHaveBeenCalledTimes(1)
   })

   it("a proxy's non-JSON 504 after the host left is the same unknown outcome", async () => {
      await review(json(200, PLAN), {
         "POST /api/config/apply": [
            new Response("<html>504</html>", { status: 504, headers: { "Content-Type": "text/html" } }),
         ],
      })
      root().remove()
      button("Apply").click()
      await settle()
      expect(shown[0]).toContain("No answer from the server")
      expect(shown[0]).not.toContain("was not applied")
      expect(refresh.requestRefresh).toHaveBeenCalledTimes(1)
   })

   it("a moved list or errors landing after the host went say so through the notice", async () => {
      const moved = pending()
      await review(json(200, PLAN), { "POST /api/config/apply": [moved.answer] })
      button("Apply").click()
      await settle()
      root().remove()
      moved.settle(json(409, { changes: [TAG_CHANGE], base: OPENED, plan: "fp-2", error: "moved" }))
      await settle()
      expect(shown).toEqual(["The configuration was not applied: it changed while you were editing"])

      shown.length = 0
      const bad = pending()
      await review(json(200, PLAN), { "POST /api/config/apply": [bad.answer] })
      button("Apply").click()
      await settle()
      ed.dispose() // the section left
      bad.settle(json(400, { error: "x", errors: [{ line: 4, message: "feed 12: url: not a URL" }] }))
      await settle()
      expect(shown).toEqual(["The configuration was not applied: line 4: feed 12: url: not a URL"])
   })

   it("the text is read-only while a Review is in flight", async () => {
      const held = pending()
      await review(held.answer)
      expect(text().readOnly).toBe(true)
      expect(button("Review changes").disabled).toBe(true)
      held.settle(json(200, PLAN))
      await settle()
      button("Back to editing").click()
      expect(text().readOnly).toBe(false)
      expect(doc()).toBe(EDITED)
   })

   it("a failed Review gives the text back to typing", async () => {
      await review(json(500, { error: "disk full" }))
      expect(errors()).toEqual(["disk full"])
      expect(text().readOnly).toBe(false)
   })

   it("the leave check during a Review asks; the list arriving answers it no", async () => {
      const held = pending()
      await review(held.answer)
      const q = ed.leaveCheck()
      expect(visible(discard())).toBe(true)
      held.settle(json(200, PLAN))
      await settle()
      expect(lines()).toHaveLength(2)
      expect(await q).toBe(false)
      expect(visible(discard())).toBe(false)
   })
})

describe("Review changes", () => {
   it("posts the base and the text, and lists a ~ change and a - change with its cost", async () => {
      const calls = await review(json(200, PLAN))
      expect(writes(calls)).toEqual([
         { method: "POST", path: "/api/config/plan", body: { base: OPENED, yaml: EDITED } },
      ])
      expect(visible(text())).toBe(false)
      expect(root().querySelector(".srr-config-count")!.textContent).toBe("2 changes")
      expect(lines()).toEqual([
         '~ feed 12 "Foo"  tags: english → english, ai',
         '- feed 40 "Old blog"  3 articles, 1 saved: deleted for good',
      ])
      const del = list().querySelectorAll(".srr-config-del")
      expect(del).toHaveLength(1)
      expect(del[0].querySelector(".cost")!.textContent).toBe("3 articles, 1 saved: deleted for good")
      expect(buttons()).toEqual(["Back to editing", "Apply"])
   })

   it("names each side effect as a note, and shows a long text's line diff in a <pre>", async () => {
      const diff = "@@ -1 +1 @@\n-Keep prices verbatim.\n+Keep prices and stock verbatim.\n"
      const plan: ConfigPlanView = {
         changes: [
            {
               op: "~",
               kind: "transform",
               key: "deals",
               label: "deals",
               fields: [{ name: "spec", before: '"a"', after: '"b"', diff }],
               text: { subject: "transform deals", fields: ["spec:"] },
            },
            {
               op: "~",
               kind: "category",
               key: "7",
               label: "AI",
               fields: [{ name: "description", before: '"x"', after: '"y"', diff: "@@ -1 +1 @@\n-x\n+y\n" }],
               effects: ["resort"],
               text: {
                  subject: 'category 7 "AI"',
                  fields: ["description:"],
                  effects: ["⟳ re-sorts the last 7 days of articles (paid)"],
               },
            },
            {
               op: "~",
               kind: "feed",
               key: "31",
               label: "Bar",
               fields: [{ name: "url", before: '"https://a.example.com/rss"', after: '"https://b.example.com/rss"' }],
               effects: ["seen-kept"],
               text: {
                  subject: 'feed 31 "Bar"',
                  fields: ["url: https://a.example.com/rss → https://b.example.com/rss"],
                  effects: ["(seen history kept)"],
               },
            },
            {
               op: "~",
               kind: "watch",
               key: "deals",
               label: "deals",
               fields: [{ name: "spec", before: '"a"', after: '"b"', diff: "@@ -1 +1 @@\n-a\n+b\n" }],
               effects: ["watch-restart"],
               text: { subject: "watch deals", fields: ["spec:"], effects: ["matches only from now on"] },
            },
            {
               op: "~",
               kind: "dedup_days",
               key: "",
               label: "",
               fields: [{ name: "dedup_days", before: "30", after: "14" }],
               text: { fields: ["dedup_days: 30 → 14"] },
            },
            {
               op: "+",
               kind: "feed",
               key: "new:0",
               label: "Example News",
               fields: [
                  { name: "title", before: "", after: '"Example News"' },
                  { name: "url", before: "", after: '"https://example.com/feed.xml"' },
               ],
               text: { subject: 'feed "Example News"', fields: ["url: https://example.com/feed.xml"] },
            },
            {
               op: "-",
               kind: "category",
               key: "9",
               label: "Old/Topic",
               cost: { articles: 0, saved: 0, branches: 1, filed: 1234 },
               text: {
                  subject: 'category 9 "Old/Topic"',
                  cost: "1 sub-branch, 1,234 articles filed (the articles stay)",
               },
            },
            {
               op: "-",
               kind: "feed",
               key: "0",
               label: "Zero",
               cost: { articles: 1, saved: 1234, branches: 0, filed: 0 },
               text: { subject: 'feed 0 "Zero"', cost: "1 article, 1,234 saved: deleted for good" },
            },
         ],
         base: OPENED,
         plan: "fp-1",
      }
      await review(json(200, plan))
      expect(lines()).toEqual([
         "~ transform deals  spec:",
         '~ category 7 "AI"  description:   ⟳ re-sorts the last 7 days of articles (paid)',
         '~ feed 31 "Bar"  url: https://a.example.com/rss → https://b.example.com/rss   (seen history kept)',
         "~ watch deals  spec:   matches only from now on",
         "~ dedup_days: 30 → 14",
         '+ feed "Example News"  url: https://example.com/feed.xml',
         '- category 9 "Old/Topic"  1 sub-branch, 1,234 articles filed (the articles stay)',
         '- feed 0 "Zero"  1 article, 1,234 saved: deleted for good',
      ])
      const items = [...list().querySelectorAll(":scope > li")]
      expect(items[0].querySelector("pre")!.textContent).toBe(diff)
      expect([...items[1].querySelectorAll(".note")].map((n) => n.textContent)).toEqual([
         "⟳ re-sorts the last 7 days of articles (paid)",
      ])
      expect(items[2].querySelector(".note")!.textContent).toBe("(seen history kept)")
      expect(items[3].querySelector(".note")!.textContent).toBe("matches only from now on")
      // Both deletions are marked, feed 0 included (D5).
      expect(items.map((li) => li.classList.contains("srr-config-del"))).toEqual([
         false,
         false,
         false,
         false,
         false,
         false,
         true,
         true,
      ])
   })

   it("puts the server's text in as text, never as markup", async () => {
      const plan: ConfigPlanView = {
         changes: [
            {
               op: "-",
               kind: "feed",
               key: "5",
               label: "<img src=x onerror=alert(1)>",
               cost: { articles: 0, saved: 0, branches: 0, filed: 0 },
               text: {
                  subject: 'feed 5 "<img src=x onerror=alert(1)>"',
                  cost: "0 articles, 0 saved: deleted for good",
               },
            },
         ],
         base: OPENED,
         plan: "fp-1",
      }
      await review(json(200, plan))
      expect(list().querySelector("img")).toBeNull()
      expect(lines()[0]).toContain('"<img src=x onerror=alert(1)>"')
   })

   it("with no changes says so and offers no Apply", async () => {
      await review(json(200, { changes: [], base: OPENED, plan: "fp-0" }))
      expect(root().querySelector(".srr-config-count")!.textContent).toBe("No changes")
      expect(lines()).toEqual([])
      expect(buttons()).toEqual(["Back to editing"])
   })

   it("Back to editing keeps the operator's text, and the next review sends the same base", async () => {
      const calls = await review(json(200, PLAN), { "POST /api/config/plan": [json(200, PLAN)] })
      button("Back to editing").click()
      expect(visible(text())).toBe(true)
      expect(doc()).toBe(EDITED)
      button("Review changes").click()
      await settle()
      const plans = writes(calls).filter((c) => c.path === "/api/config/plan")
      expect(plans.map((c) => c.body)).toEqual([
         { base: OPENED, yaml: EDITED },
         { base: OPENED, yaml: EDITED },
      ])
   })
})

describe("Apply", () => {
   it("posts {base, yaml, plan}, tells its owner, and ends in mutated()", async () => {
      const calls = await review(json(200, PLAN), { "POST /api/config/apply": [json(200, { deleted: 1, applied: 1 })] })
      button("Apply").click()
      await settle()
      expect(writes(calls).at(-1)).toEqual({
         method: "POST",
         path: "/api/config/apply",
         body: { base: OPENED, yaml: EDITED, plan: "fp-1" },
      })
      expect(applied).toHaveBeenCalledTimes(1)
      expect(await now(ed.leaveCheck())).toBe(true) // applied: nothing left to lose
      expect(refresh.requestRefresh).toHaveBeenCalledTimes(1)
      expect(calls.at(-1)).toMatchObject({ method: "GET", path: "/api/overview" })
      expect(shown).toEqual(["Applied 2 changes"])
   })

   // The plan's base is the store as the plan read it, which pairs with its
   // merged text, not with the operator's: applied against it, a feed the
   // reader added during the edit would read as a deletion of the operator's.
   // So the base moves only with the text it pairs with (Back to editing after
   // a conflict), and a store that moved before the plan changes neither.
   it("sends the base the text was edited from, even when the plan read a store that moved", async () => {
      const moved = { ...PLAN, base: OPENED + "  - id: 41\n    title: Added in the reader\n" }
      const calls = await review(json(200, moved), {
         "POST /api/config/apply": [json(200, { deleted: 1, applied: 1 })],
      })
      button("Apply").click()
      await settle()
      expect(writes(calls).at(-1)!.body).toEqual({ base: OPENED, yaml: EDITED, plan: "fp-1" })
   })

   it("a 409 shows the notice and the new list, and Apply then confirms the new one", async () => {
      const next: ConfigPlanView = { changes: [TAG_CHANGE], base: OPENED, plan: "fp-2" }
      const calls = await review(json(200, PLAN), {
         "POST /api/config/apply": [
            json(409, { ...next, error: "the configuration changed since the list was shown" }),
            json(200, { deleted: 0, applied: 1 }),
         ],
      })
      button("Apply").click()
      await settle()
      expect(root().querySelector(".srr-config-moved")!.textContent).toBe(
         "The configuration changed while you were editing. Review the changes again.",
      )
      expect(lines()).toEqual(['~ feed 12 "Foo"  tags: english → english, ai'])
      expect(buttons()).toEqual(["Back to editing", "Apply"])
      expect(refresh.requestRefresh).not.toHaveBeenCalled() // nothing was written
      button("Apply").click()
      await settle()
      expect(writes(calls).at(-1)!.body).toEqual({ base: OPENED, yaml: EDITED, plan: "fp-2" })
      expect(applied).toHaveBeenCalledTimes(1)
      expect(shown).toEqual(["Applied 1 change"])
   })

   it("a 409 after deletions ran names them, and the reader refreshes", async () => {
      const next: ConfigPlanView = { changes: [TAG_CHANGE], base: OPENED, plan: "fp-2" }
      await review(json(200, PLAN), {
         "POST /api/config/apply": [json(409, { ...next, error: "moved", deleted: ["Old blog"] })],
      })
      button("Apply").click()
      await settle()
      expect(root().querySelector(".srr-config-deleted")!.textContent).toBe(
         "Deleted before the apply stopped: Old blog",
      )
      expect(root().querySelector(".srr-config-moved")).not.toBeNull()
      expect(refresh.requestRefresh).toHaveBeenCalledTimes(1)
   })

   // The list on show may already be written (or be written by the apply that
   // still runs): no Apply may resubmit it. Reload reads the store again.
   it.each([
      ["a network failure", () => netFailure()],
      [
         "a proxy's non-JSON 502",
         () => new Response("bad gateway", { status: 502, headers: { "Content-Type": "text/plain" } }),
      ],
      [
         "a 200 whose body cannot be read",
         () => new Response("{not json", { status: 200, headers: { "Content-Type": "application/json" } }),
      ],
   ])("%s in place offers Reload, not Apply, and refreshes the reader", async (_n, answer) => {
      const calls = await review(json(200, PLAN), { "POST /api/config/apply": [answer()] })
      button("Apply").click()
      await settle()
      const msg = root().querySelector(".srr-config-review .formerr")!.textContent!
      expect(msg).toContain("No answer from the server: the apply may still be running, may have finished")
      expect(msg).toContain("may have stopped part way")
      expect(msg).toContain("Reload the configuration")
      expect(msg).not.toContain("was not applied")
      expect([...root().querySelectorAll("button")].some((b) => b.textContent === "Apply")).toBe(false)
      expect(refresh.requestRefresh).toHaveBeenCalledTimes(1)
      expect(document.activeElement).toBe(button("Reload configuration"))
      // Reload takes the text's fate from the leave question, then rereads.
      button("Reload configuration").click()
      await settle()
      expect(reload).not.toHaveBeenCalled()
      expect(visible(discard())).toBe(true)
      discard().querySelector<HTMLElement>(".danger")!.click()
      await settle()
      expect(reload).toHaveBeenCalledTimes(1)
      expect(calls.filter((c) => c.path === "/api/config/apply")).toHaveLength(1)
   })

   it("another failure stays in the list with its message, Apply usable again", async () => {
      await review(json(200, PLAN), { "POST /api/config/apply": [json(500, { error: "disk full" })] })
      button("Apply").click()
      await settle()
      expect(root().querySelector(".srr-config-review .formerr")!.textContent).toBe("disk full")
      expect(lines()).toHaveLength(2)
      expect(button("Apply").disabled).toBe(false)
      expect(root().querySelector(".srr-config-moved")).toBeNull()
   })

   it("a 500 after deletions ran names them and refreshes, the list and the text kept", async () => {
      await review(json(200, PLAN), {
         "POST /api/config/apply": [json(500, { error: "the plan could not be made again", deleted: ["Old blog"] })],
      })
      button("Apply").click()
      await settle()
      expect(root().querySelector(".srr-config-review .formerr")!.textContent).toBe("the plan could not be made again")
      expect(root().querySelector(".srr-config-deleted")!.textContent).toBe(
         "Deleted before the apply stopped: Old blog",
      )
      expect(refresh.requestRefresh).toHaveBeenCalledTimes(1)
      expect(lines()).toHaveLength(2)
      button("Back to editing").click()
      expect(doc()).toBe(EDITED)
   })

   // A 409 is also the store busy (msgLockContention): no `changes`, so it is
   // never a new list. The list stays, with Apply, to retry.
   it("a busy 409 shows its error and keeps the list and Apply, to retry", async () => {
      const busy = "store is locked by another drr process — the fetch loop may be running; try again"
      const calls = await review(json(200, PLAN), {
         "POST /api/config/apply": [json(409, { error: busy }), json(200, { deleted: 1, applied: 1 })],
      })
      button("Apply").click()
      await settle()
      expect(root().querySelector(".srr-config-review .formerr")!.textContent).toBe(busy)
      expect(root().querySelector(".srr-config-moved")).toBeNull()
      expect(lines()).toHaveLength(2)
      expect(refresh.requestRefresh).not.toHaveBeenCalled()
      button("Apply").click()
      await settle()
      expect(writes(calls).at(-1)!.body).toEqual({ base: OPENED, yaml: EDITED, plan: "fp-1" })
      expect(applied).toHaveBeenCalledTimes(1)
   })

   it("a busy 409 after deletions ran names them and refreshes, and is no new list", async () => {
      await review(json(200, PLAN), {
         "POST /api/config/apply": [json(409, { error: "store is locked", deleted: ["Old blog"] })],
      })
      button("Apply").click()
      await settle()
      expect(root().querySelector(".srr-config-review .formerr")!.textContent).toBe("store is locked")
      expect(root().querySelector(".srr-config-deleted")!.textContent).toBe(
         "Deleted before the apply stopped: Old blog",
      )
      expect(root().querySelector(".srr-config-moved")).toBeNull()
      expect(refresh.requestRefresh).toHaveBeenCalledTimes(1)
   })

   it("a 400 goes back to the text with its errors above it", async () => {
      await review(json(200, PLAN), {
         "POST /api/config/apply": [
            json(400, { error: "line 4: x", errors: [{ line: 4, message: "feed 12: url: not a URL" }] }),
         ],
      })
      button("Apply").click()
      await settle()
      expect(visible(text())).toBe(true)
      expect(doc()).toBe(EDITED)
      expect(errors()).toEqual(["line 4: feed 12: url: not a URL"])
   })
})

describe("conflicts", () => {
   const MERGED = '# drr configuration.\n# conflict: the store now has "https://c.example.com/rss"\nfeeds: []\n'
   const STORE = "# drr configuration.\nfeeds: []\n"
   const CONFLICTED: ConfigPlanView = {
      changes: [],
      conflicts: [
         {
            kind: "feed",
            key: "31",
            label: "Bar",
            field: "url",
            mine: '"https://b.example.com/rss"',
            store: '"https://c.example.com/rss"',
            text: 'feed 31 "Bar"  url: yours https://b.example.com/rss, the store now https://c.example.com/rss: edit to resolve',
         },
         {
            kind: "feed",
            key: "40",
            label: "Old blog",
            field: "",
            mine: "",
            store: '{"title":"Old blog"}',
            text: 'feed 40 "Old blog": yours and the store\'s differ: edit to resolve',
         },
         {
            kind: "dedup_days",
            key: "",
            label: "",
            field: "dedup_days",
            mine: "14",
            store: "60",
            text: "dedup_days: yours 14, the store now 60: edit to resolve",
         },
      ],
      merged: MERGED,
      base: STORE,
      plan: "fp-c",
   }

   it("hide Apply, and Back to editing loads the merged text against the returned base", async () => {
      const calls = await review(json(200, CONFLICTED), { "POST /api/config/plan": [json(200, PLAN)] })
      expect(root().querySelector(".srr-config-count")!.textContent).toBe("3 conflicts")
      expect(lines()).toEqual([
         '! feed 31 "Bar"  url: yours https://b.example.com/rss, the store now https://c.example.com/rss: edit to resolve',
         '! feed 40 "Old blog": yours and the store\'s differ: edit to resolve',
         "! dedup_days: yours 14, the store now 60: edit to resolve",
      ])
      expect(list().querySelectorAll(".srr-config-conflict")).toHaveLength(3)
      expect(buttons()).toEqual(["Back to editing"])
      button("Back to editing").click()
      expect(visible(text())).toBe(true)
      expect(doc()).toBe(MERGED)
      button("Review changes").click()
      await settle()
      expect(writes(calls).at(-1)!.body).toEqual({ base: STORE, yaml: MERGED })
   })

   it("found by the apply's check hide Apply too, and Back to editing loads the merged text", async () => {
      const calls = await review(json(200, PLAN), {
         "POST /api/config/apply": [json(409, { ...CONFLICTED, error: "moved" })],
         "POST /api/config/plan": [json(200, PLAN)],
      })
      button("Apply").click()
      await settle()
      expect(root().querySelector(".srr-config-moved")).not.toBeNull()
      expect(buttons()).toEqual(["Back to editing"])
      button("Back to editing").click()
      expect(doc()).toBe(MERGED)
      button("Review changes").click()
      await settle()
      expect(writes(calls).at(-1)!.body).toEqual({ base: STORE, yaml: MERGED })
   })
})

describe("errors", () => {
   it("a 400 lists each error above the text as line N: message, and keeps the text", async () => {
      await review(
         json(400, {
            error: "line 4: feed 12: url: not a URL\nrecipe gone: still named by feed 7",
            errors: [
               { line: 4, message: "feed 12: url: not a URL" },
               { line: 0, message: "recipe gone: still named by feed 7" },
            ],
         }),
      )
      expect(errors()).toEqual(["line 4: feed 12: url: not a URL", "recipe gone: still named by feed 7"])
      const box = root().querySelector(".srr-config-errors")!
      expect(box.compareDocumentPosition(text()) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
      expect(visible(text())).toBe(true)
      expect(doc()).toBe(EDITED)
      expect(button("Review changes").disabled).toBe(false)
   })

   it("a failure with no error list shows its message, and the next review clears it", async () => {
      await review(json(400, { error: "invalid JSON body" }), {
         "POST /api/config/plan": [json(200, PLAN)],
      })
      expect(errors()).toEqual(["invalid JSON body"])
      button("Review changes").click()
      await settle()
      expect(errors()).toEqual([])
      expect(lines()).toHaveLength(2)
   })

   it("an error in the base document has no line and says so", async () => {
      await review(
         json(400, {
            error: "the base document: yaml: did not find expected key",
            errors: [{ line: 0, message: "the base document: yaml: did not find expected key" }],
         }),
      )
      expect(errors()).toEqual(["the base document: yaml: did not find expected key"])
      expect(doc()).toBe(EDITED)
   })

   it("a busy 409 on Review shows its error above the text, which stays", async () => {
      await review(json(409, { error: "store is locked by another drr process" }), {
         "POST /api/config/plan": [json(200, PLAN)],
      })
      expect(errors()).toEqual(["store is locked by another drr process"])
      expect(visible(text())).toBe(true)
      expect(doc()).toBe(EDITED)
      button("Review changes").click()
      await settle()
      expect(lines()).toHaveLength(2)
   })
})

// D209: the document folds inside its text box. Folding hides lines
// and changes no byte: Review posts the whole document, and every edit through
// a fold is the editor's (config-editor.test.ts has its events).
describe("folding (D209)", () => {
   const NO_CHANGES: ConfigPlanView = { changes: [], base: OPENED, plan: "fp-0" }
   const posted = (calls: Call[]): { base: string; yaml: string }[] =>
      writes(calls)
         .filter((c) => c.path === "/api/config/plan")
         .map((c) => c.body as { base: string; yaml: string })

   it("Expand all and Collapse all name the fold keys in their titles; the box describes the folding", () => {
      stubFetch({})
      draw()
      expect(button("Expand all").title).toBe(
         "Unfold every block. Ctrl+Shift+] (Cmd+Alt+] on a Mac) unfolds the block at the cursor.",
      )
      expect(button("Collapse all").title).toBe(
         "Fold every block. Ctrl+Shift+[ (Cmd+Alt+[ on a Mac) folds the block at the cursor.",
      )
      const desc = document.getElementById(text().getAttribute("aria-describedby")!)!
      expect(root().contains(desc)).toBe(true)
      expect(desc.textContent).toMatch(/^List entries are folded\. Expand all shows every line\./)
   })

   it("Review with nothing edited posts GET's text byte for byte, after Expand all and Collapse all", async () => {
      const calls = stubFetch({ "POST /api/config/plan": [json(200, NO_CHANGES), json(200, NO_CHANGES)] })
      draw()
      button("Expand all").click()
      expect(text().value).toBe(OPENED)
      button("Collapse all").click()
      expect(text().value).toBe("# drr configuration.\nfeeds:\n")
      button("Review changes").click()
      await settle()
      button("Back to editing").click()
      button("Expand all").click()
      button("Review changes").click()
      await settle()
      expect(posted(calls)).toEqual([
         { base: OPENED, yaml: OPENED },
         { base: OPENED, yaml: OPENED },
      ])
   })

   it("an edit made after unfolding a feed is what Review posts, and the leave check asks", async () => {
      const calls = stubFetch({ "POST /api/config/plan": [json(200, NO_CHANGES)] })
      draw()
      expect(await now(ed.leaveCheck())).toBe(true)
      arrow(3).click()
      const t = text()
      const at = t.value.indexOf("Foo")
      t.setSelectionRange(at, at + 3)
      typeText(t, "Food")
      expect(doc()).toBe(OPENED.replace("title: Foo", "title: Food"))
      expect(await now(ed.leaveCheck())).toBe("pending")
      button("Keep editing").click()
      button("Review changes").click()
      await settle()
      expect(posted(calls)).toEqual([{ base: OPENED, yaml: OPENED.replace("title: Foo", "title: Food") }])
   })

   it("select all then Backspace over the folded document empties it, and Review posts the empty text", async () => {
      const calls = stubFetch({ "POST /api/config/plan": [json(200, NO_CHANGES)] })
      draw()
      expect(doc()).toBe(OPENED)
      selectAll(text())
      backspace(text())
      expect(text().value).toBe("")
      button("Review changes").click()
      await settle()
      expect(posted(calls)).toEqual([{ base: OPENED, yaml: "" }])
   })

   it("Back to editing after a conflict opens every fold hiding a note, and the entry under a note above it", async () => {
      const MERGED = [
         "# drr configuration.",
         "feeds:",
         "  - id: 12",
         "    title: Foo",
         '    # conflict: the store has "https://example.com/other.xml"',
         "    url: https://example.com/foo.xml",
         "  # conflict: the store removed it",
         "  - id: 40",
         "    title: Old blog",
         "  - id: 41",
         "    title: New",
         "",
      ].join("\n")
      stubFetch({
         "POST /api/config/plan": [
            json(200, {
               changes: [],
               conflicts: [
                  {
                     kind: "feed",
                     key: "12",
                     label: "Foo",
                     field: "url",
                     mine: '"a"',
                     store: '"b"',
                     text: 'feed 12 "Foo"  url: yours a, the store now b: edit to resolve',
                  },
               ],
               merged: MERGED,
               base: "store",
               plan: "fp-c",
            }),
         ],
      })
      draw()
      edit(EDITED)
      button("Review changes").click()
      await settle()
      button("Back to editing").click()
      expect(doc()).toBe(MERGED)
      expect(text().value).toContain("# conflict: the store has")
      expect(text().value).toContain("# conflict: the store removed it")
      expect(text().value).toContain("    title: Old blog")
      expect(text().value).not.toContain("    title: New")
      expect(text().value).toContain("  - id: 41")
   })

   it("the box is read-only during a Review yet still folds; Expand all and Collapse all are disabled then, and during an Apply; the list hides them", async () => {
      const heldPlan = pending()
      const heldApply = pending()
      stubFetch({
         "POST /api/config/plan": [heldPlan.answer],
         "POST /api/config/apply": [heldApply.answer],
      })
      draw()
      button("Review changes").click()
      await settle()
      expect(text().readOnly).toBe(true)
      expect(button("Expand all").disabled).toBe(true)
      expect(button("Collapse all").disabled).toBe(true)
      arrow(3).click() // still folds
      expect(text().value).toContain("    title: Foo")
      expect(doc()).toBe(OPENED)
      heldPlan.settle(json(200, PLAN))
      await settle()
      expect(topButtons()).toEqual([])
      button("Apply").click()
      await settle()
      expect(button("Back to editing").disabled).toBe(true)
      heldApply.settle(json(500, { error: "disk full" }))
      await settle()
      button("Back to editing").click()
      expect(text().readOnly).toBe(false)
      expect(topButtons()).toEqual(["Expand all", "Collapse all"])
      expect(button("Expand all").disabled).toBe(false)
      expect(button("Collapse all").disabled).toBe(false)
   })

   it("Keep editing and Back to editing give the focus back to the box with its selection", async () => {
      stubFetch({ "POST /api/config/plan": [json(200, NO_CHANGES)] })
      draw()
      edit(EDITED)
      const t = text()
      const a = t.value.indexOf("Foo")
      t.setSelectionRange(a, a + 3)
      t.focus()
      const asked = ed.leaveCheck()
      expect(await now(asked)).toBe("pending")
      button("Keep editing").click()
      expect(await asked).toBe(false)
      expect(document.activeElement).toBe(t)
      expect(selected(t)).toBe("Foo")
      button("Review changes").click()
      await settle()
      button("Back to editing").click()
      expect(document.activeElement).toBe(t)
      expect(selected(t)).toBe("Foo")
   })
})

// The navigation (config-nav.ts, D215), as the editor mounts it in place of D214's value box:
// the path in the title row, a value opened in the box's place, written back before Review posts and
// before the leave check compares, and closed before an error's link moves. F2 opens a value here: jsdom
// lays nothing out for a click (config-nav.test.ts gives the box a geometry; the real mouse is the browser
// suite's).
describe("navigation (D215)", () => {
   // A feed whose title cannot be written back as two lines: the line under it is indented with a tab
   // where the written block's lines would be (config-scalar.ts's tabLeads).
   const TABBED = [
      "feeds:",
      "  - id: 12",
      "    title: Foo",
      "      \t# a note",
      "    url: https://example.com/foo.xml",
      "",
   ].join("\n")
   const DECLINED = "This value cannot be written here as typed. Edit it in the text instead."
   // The caret in the box's first `find`, then F2: what is on its line opens.
   const f2At = (find: string): void => {
      const t = text()
      const i = t.value.indexOf(find)
      if (i < 0) throw new Error(`the box has no "${find}"`)
      t.focus()
      t.setSelectionRange(i, i)
      key(t, { key: "F2", code: "F2" })
   }
   const field = (): HTMLTextAreaElement | null => root().querySelector("textarea.srr-config-value-text")
   const setField = (v: string): void => {
      const ta = field()!
      ta.value = v
      ta.dispatchEvent(new Event("input", { bubbles: true }))
   }
   const path = (): HTMLElement => root().querySelector<HTMLElement>("nav.srr-config-path")!

   it("the path sits in the title row before the fold buttons, and hides with them while the list shows (D215)", async () => {
      stubFetch({ "POST /api/config/plan": [json(200, PLAN)] })
      draw()
      const top = root().querySelector<HTMLElement>(".srr-config-top")!
      expect([...top.children].map((c) => c.className)).toEqual(["srr-config-path", "srr-config-fold"])
      expect(path().getAttribute("aria-label")).toBe("Configuration path")
      expect(path().textContent).toBe("Configuration")
      // The edit pane holds the navigation's field, the editor in it.
      expect(text().closest(".srr-config-field")!.parentElement!.className).toBe("srr-config-edit")
      edit(EDITED)
      button("Review changes").click()
      await settle()
      expect(visible(path())).toBe(false)
      button("Back to editing").click()
      expect(visible(path())).toBe(true)
   })

   it("the lock disables ＋ New entry, during a Review and an Apply (D216)", async () => {
      const heldPlan = pending()
      const heldApply = pending()
      stubFetch({
         "POST /api/config/plan": [heldPlan.answer],
         "POST /api/config/apply": [heldApply.answer],
      })
      draw()
      f2At("feeds")
      const add = (): HTMLButtonElement => path().querySelector<HTMLButtonElement>("button.srr-config-new")!
      expect(add().textContent).toBe("＋ New entry")
      expect(add().disabled).toBe(false)
      button("Review changes").click()
      await settle()
      expect(add().disabled).toBe(true)
      heldPlan.settle(json(200, PLAN))
      await settle()
      button("Apply").click()
      await settle()
      expect(add().disabled).toBe(true)
      heldApply.settle(json(500, { error: "disk full" }))
      await settle()
      button("Back to editing").click()
      expect(add().disabled).toBe(false)
   })

   // The final review's F1: a transform's spec, the YAML written most by hand, has the editing keys
   // too, and one Tab mode with the document's box.
   const SPEC_DOC = [
      "transforms:",
      "  deals: |",
      "    prompt: |",
      "      Read the post.",
      "    fields:",
      "      product: text",
      "    template: |",
      "      <p>{{.product}}</p>",
      "",
   ].join("\n")
   const SPEC = SPEC_DOC.split("\n")
      .slice(2)
      .map((l) => l.slice(4))
      .join("\n")
   // The spec opened from the document (F2 on its line): its nested editor's box.
   const openSpec = (): HTMLTextAreaElement => {
      f2At("  deals")
      const box = root().querySelector<HTMLTextAreaElement>(".srr-config-value textarea.srr-config-text")
      expect(box).not.toBeNull()
      expect(box!.value).toBe(SPEC)
      return box!
   }
   const caretIn = (box: HTMLTextAreaElement, find: string, off: number): void => {
      const i = box.value.indexOf(find)
      if (i < 0) throw new Error(`the box has no "${find}"`)
      box.focus()
      box.setSelectionRange(i + off, i + off)
   }
   const ctrl = (box: HTMLTextAreaElement, k: string, code: string): boolean =>
      key(box, { key: k, code, ctrlKey: true })

   it("the editing keys act in an opened spec's box, each one undo step (D216)", () => {
      stubFetch({})
      draw(SPEC_DOC)
      button("Expand all").click()
      const box = openSpec()
      const product = "  product: text"
      const keys: [() => boolean, string][] = [
         [() => (caretIn(box, product, product.length), key(box, { key: "Enter", code: "Enter" })), "\n  \ntemplate"],
         [() => (caretIn(box, product, 0), key(box, { key: "Tab", code: "Tab" })), "\n    product: text\n"],
         [() => (caretIn(box, product, 4), ctrl(box, "/", "Slash")), "\n  # product: text\n"],
      ]
      for (const [act, want] of keys) {
         expect(act()).toBe(false) // claimed
         expect(box.value).toContain(want)
         expect(ctrl(box, "z", "KeyZ")).toBe(false)
         expect(box.value).toBe(SPEC)
      }
      expect(doc()).toBe(SPEC_DOC)
      // Its description names them, after the doors'.
      const desc = box.closest(".srr-config-editor")!.querySelector(".srr-config-desc")!.textContent
      expect(desc).toMatch(/goes back up; .* Tab and Shift\+Tab indent and outdent lines; Ctrl\+M switches Tab/)
   })

   it("Ctrl+M in an opened spec's box switches the document box's Tab too (D216)", () => {
      localStorage.removeItem("drr-config-tab")
      try {
         stubFetch({})
         draw(SPEC_DOC)
         button("Expand all").click()
         const note = root().querySelector<HTMLElement>(".srr-config-tabnote-text")!
         let box = openSpec()
         expect(note.hidden).toBe(true)
         expect(ctrl(box, "m", "KeyM")).toBe(false)
         expect(note.hidden).toBe(false)
         expect(localStorage.getItem("drr-config-tab")).toBe("focus")
         caretIn(box, "  product: text", 0)
         expect(key(box, { key: "Tab", code: "Tab" })).toBe(true) // the browser's: the focus moves
         expect(box.value).toBe(SPEC)
         // Back in the document's box, Tab moves the focus there too; Ctrl+M there switches both.
         expect(key(box, { key: "Escape", code: "Escape" })).toBe(false)
         const t = text()
         caretIn(t, "  deals", 0)
         expect(key(t, { key: "Tab", code: "Tab" })).toBe(true)
         expect(doc()).toBe(SPEC_DOC)
         expect(ctrl(t, "m", "KeyM")).toBe(false)
         expect(note.hidden).toBe(true)
         expect(localStorage.getItem("drr-config-tab")).toBeNull()
         box = openSpec()
         caretIn(box, "  product: text", 0)
         expect(key(box, { key: "Tab", code: "Tab" })).toBe(false)
         expect(box.value).toContain("\n    product: text\n")
      } finally {
         localStorage.removeItem("drr-config-tab")
      }
   })

   it("Review writes an edited open value back, then posts the text it wrote (D215)", async () => {
      const calls = stubFetch({ "POST /api/config/plan": [json(200, PLAN)] })
      draw()
      button("Expand all").click()
      f2At("Foo")
      expect(field()!.value).toBe("Foo")
      expect(path().textContent).toBe("Configuration›feeds›12 Foo›title")
      // A raw value has nothing to fold.
      expect(button("Expand all").disabled).toBe(true)
      expect(button("Collapse all").disabled).toBe(true)
      setField("Foo 🔥")
      button("Review changes").click()
      await settle()
      expect(field()).toBeNull()
      expect(writes(calls)).toEqual([
         {
            method: "POST",
            path: "/api/config/plan",
            body: { base: OPENED, yaml: OPENED.replace("title: Foo", "title: Foo 🔥") },
         },
      ])
      expect(lines()).toHaveLength(2)
   })

   it("Review with an open value that cannot be written back posts nothing, the value kept with its message (D215)", async () => {
      const calls = stubFetch({})
      draw(TABBED)
      button("Expand all").click()
      f2At("Foo")
      setField("a\nb")
      button("Review changes").click()
      await settle()
      expect(writes(calls)).toEqual([])
      expect(field()!.value).toBe("a\nb")
      expect(root().querySelector(".srr-config-value-err")!.textContent).toBe(DECLINED)
      expect(button("Review changes").disabled).toBe(false)
      expect(text().readOnly).toBe(false)
      // The leave check cannot write it either: it asks, and Keep editing goes back to the value.
      const asked = ed.leaveCheck()
      expect(await now(asked)).toBe("pending")
      button("Keep editing").click()
      expect(await asked).toBe(false)
      expect(document.activeElement).toBe(field())
      expect(doc()).toBe(TABBED)
   })

   it("the leave check writes an open value back first: unchanged, it answers yes at once; edited, it asks (D215)", async () => {
      stubFetch({})
      draw()
      button("Expand all").click()
      f2At("Foo")
      expect(await now(ed.leaveCheck())).toBe(true)
      expect(field()).toBeNull()
      expect(doc()).toBe(OPENED)
      expect(button("Expand all").disabled).toBe(false)
      expect(button("Collapse all").disabled).toBe(false)

      f2At("Foo")
      setField("Food")
      expect(await now(ed.leaveCheck())).toBe("pending")
      expect(field()).toBeNull()
      expect(doc()).toBe(OPENED.replace("title: Foo", "title: Food"))
   })

   it("the leave check with an open value that cannot be written asks, the value kept with its message (D215)", async () => {
      const calls = stubFetch({})
      draw(TABBED)
      button("Expand all").click()
      f2At("Foo")
      setField("a\nb")
      const asked = ed.leaveCheck()
      expect(await now(asked)).toBe("pending")
      expect(visible(button("Discard"))).toBe(true)
      expect(field()!.value).toBe("a\nb")
      expect(root().querySelector(".srr-config-value-err")!.textContent).toBe(DECLINED)
      expect(doc()).toBe(TABBED)
      expect(writes(calls)).toEqual([])
      // Keep editing goes back to the value, still open; Discard would let it go unwritten.
      button("Keep editing").click()
      expect(await asked).toBe(false)
      expect(document.activeElement).toBe(field())
      expect(doc()).toBe(TABBED)
   })

   it("an error's link closes an open value, then selects its line (D215)", async () => {
      await review(json(400, { error: "x", errors: [{ line: 5, message: "m" }] }))
      f2At("Foo")
      expect(field()).not.toBeNull()
      root().querySelector<HTMLButtonElement>("button.srr-config-line")!.click()
      expect(field()).toBeNull()
      expect(document.activeElement).toBe(text())
      expect(selected(text())).toBe("    url: https://example.com/foo.xml")
   })

   it("leaving the page asks while an open value is edited, over a document that is not (D215)", () => {
      stubFetch({})
      draw()
      button("Expand all").click()
      // beforeunload as the browser fires it: asked when cancelled with a returnValue.
      const asks = (): boolean => {
         const e = new Event("beforeunload", { cancelable: true })
         Object.defineProperty(e, "returnValue", { value: "", writable: true })
         window.dispatchEvent(e)
         return e.defaultPrevented && Boolean((e as BeforeUnloadEvent).returnValue)
      }
      f2At("Foo")
      expect(asks()).toBe(false)
      setField("Food")
      expect(text().value).toBe(OPENED) // nothing written: the value is still open
      expect(asks()).toBe(true)
      setField("Foo")
      expect(asks()).toBe(false)
   })

   it("dispose closes an open value unwritten (D215)", () => {
      stubFetch({})
      draw()
      button("Expand all").click()
      f2At("Foo")
      setField("Food")
      ed.dispose()
      expect(field()).toBeNull()
      expect(text().closest("[hidden]")).toBeNull()
      // Nothing written: the box shows the document as it opened, every line open.
      expect(text().value).toBe(OPENED)
   })
})

// The live check (config-check.ts, D214), as the editor mounts it: its status line
// left of Review; the text posted 800 ms after an edit, as Review posts it; held while a Review is
// in flight and while its list shows (no request then), and let go by Back to editing.
describe("the live check (D214)", () => {
   beforeEach(() => void vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] }))
   afterEach(() => void vi.useRealTimers())

   it("is built with the opened text already known", () => {
      stubFetch({})
      atMount.opened.length = 0
      draw()
      // GET's text, its line breaks normalized: what the leave check compares with.
      expect(atMount.opened).toEqual([OPENED])
   })

   it("checks the text after a pause, left of Review, and holds while a Review runs and its list shows", async () => {
      const held = pending()
      const calls = stubFetch({ "POST /api/config/plan": [json(200, PLAN), held.answer, json(200, PLAN)] })
      draw()
      const status = root().querySelector<HTMLElement>(".srr-config-edit > .row > .srr-config-status")!
      expect(status.nextElementSibling).toBe(button("Review changes"))
      // The error count is announced by a visually hidden polite region, not by the status line.
      expect(status.hasAttribute("aria-live")).toBe(false)
      expect(root().querySelector(".srr-config-editor .srr-config-announce")?.getAttribute("aria-live")).toBe("polite")
      expect(status.textContent).toBe("")

      edit(EDITED)
      await vi.advanceTimersByTimeAsync(799)
      expect(writes(calls)).toEqual([])
      await vi.advanceTimersByTimeAsync(1)
      expect(writes(calls)).toEqual([
         { method: "POST", path: "/api/config/plan", body: { base: OPENED, yaml: EDITED } },
      ])
      await vi.advanceTimersByTimeAsync(0)
      expect(status.textContent).toBe("No errors · 2 changes")

      // Edited again and reviewed before the pause ends: Review's request alone, none while it runs.
      const more = EDITED + "# more\n"
      edit(more)
      await vi.advanceTimersByTimeAsync(400)
      button("Review changes").click()
      await vi.advanceTimersByTimeAsync(2000)
      expect(writes(calls)).toHaveLength(2)
      // The list shows: still held.
      held.settle(json(200, PLAN))
      await vi.advanceTimersByTimeAsync(2000)
      expect(lines()).toHaveLength(2)
      expect(writes(calls)).toHaveLength(2)
      // Back to editing lets it go: the text Review listed is checked after the pause.
      button("Back to editing").click()
      await vi.advanceTimersByTimeAsync(800)
      expect(writes(calls)).toHaveLength(3)
      expect(writes(calls)[2].body).toEqual({ base: OPENED, yaml: more })
   })
})

// manage/config.ts: the Configuration editor (D204; the config editor
// design's "Part 2"), drawn into a host (drawConfig), as the Settings page's
// Configuration section draws it (D206; settings/config.test.ts
// has the section). The store's whole configuration as one YAML document in
// a monospaced textarea; Review changes plans the edit and shows the full
// change list in the same host (deletions with their cost, the side effects
// as notes, a long text's line diff), Apply applies exactly that list, calls
// its owner's applied() and ends in mutated(). A conflict hides Apply, and
// Back to editing loads the merged text against the new base; a 400 lists
// its errors above the text; a 409 on Apply shows the new list. The leave
// check asks "Discard your changes?" while the text is edited (R26). The
// routes are stubbed (their own tests are Go's): the bodies are
// serve_config.go's views. The last describe is showConfigDialog, the store
// card's dialog over the same editor, until that door goes.
//
// The editor opens as an outline of collapsible blocks (D205)
// unless the device chose Whole text. The describes before the outline's own
// test the whole-text path, the device's choice stored as "text" before each
// opens; the outline's describe clears it.

import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest"
import { shimDialog } from "../testkit/dialog"
import type { ConfigChangeView, ConfigPlanView, OverviewView } from "./types"

vi.mock("../refresh", () => ({ requestRefresh: vi.fn() }))

import { CONFIG_VIEW_KEY } from "../keys"
import * as refresh from "../refresh"
import { drawConfig, showConfigDialog, type ConfigEditor } from "./config"
import { sectionSummary, splitDoc } from "./config-outline"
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
}
const FEED_DELETE: ConfigChangeView = {
   op: "-",
   kind: "feed",
   key: "40",
   label: "Old blog",
   cost: { articles: 3, saved: 1, branches: 0, filed: 0 },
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
const root = (): HTMLElement => host
const text = (): HTMLTextAreaElement => root().querySelector<HTMLTextAreaElement>("textarea.srr-config-text")!
const visible = (el: Element): boolean => el.closest("[hidden]") === null
// The buttons a user can see below the title row, by label (the title row's
// view switch, Expand all and Collapse all are the outline describe's).
const buttons = (): string[] =>
   [...root().querySelectorAll("button")]
      .filter((b) => visible(b) && b.closest(".srr-config-top") === null)
      .map((b) => b.textContent ?? "")
const button = (label: string): HTMLButtonElement => {
   const b = [...root().querySelectorAll("button")].find((x) => visible(x) && x.textContent === label)
   if (!b) throw new Error(`no visible button "${label}"`)
   return b
}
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
const edit = (value: string): void => {
   text().value = value
   text().dispatchEvent(new Event("input", { bubbles: true }))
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

// draw puts the editor on `yaml` into a fresh host on the page.
function draw(yaml = OPENED): ConfigEditor {
   host = document.createElement("section")
   host.className = "config"
   document.body.append(host)
   ed = drawConfig(host, yaml, { applied })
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
   localStorage.setItem(CONFIG_VIEW_KEY, "text")
   shown = []
   setNotice((t) => shown.push(t))
   vi.mocked(refresh.requestRefresh).mockClear()
   applied.mockClear()
})

afterEach(() => {
   ed?.dispose()
   vi.unstubAllGlobals()
})

describe("drawing", () => {
   it("draws the document in a full-height monospaced textarea, reading nothing", async () => {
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
      expect(root().querySelector("h3")).toBeNull() // the dialog's title alone
      expect(text().value).toBe(OPENED)
      expect(text().getAttribute("spellcheck")).toBe("false")
      expect(buttons()).toEqual(["Review changes"]) // the dialog's Close alone
      expect(errors()).toEqual([])
   })

   it("an error's line link selects that line in the text (D205)", async () => {
      await review(
         json(400, {
            error: "x",
            errors: [
               { line: 3, message: "m" },
               { line: 0, message: "base" },
            ],
         }),
      )
      const lis = [...root().querySelectorAll<HTMLElement>(".srr-config-errors > li")]
      expect(lis).toHaveLength(2)
      const link = lis[0].querySelector<HTMLButtonElement>("button.srr-config-line")!
      expect(link.textContent).toBe("line 3")
      expect(lis[0].textContent).toBe("line 3: m")
      expect(lis[1].textContent).toBe("base")
      expect(lis[1].querySelector("button")).toBeNull()
      link.click()
      const t = text()
      const rows = t.value.split("\n")
      const start = rows[0].length + 1 + rows[1].length + 1
      expect(document.activeElement).toBe(t)
      expect(t.selectionStart).toBe(start)
      expect(t.selectionEnd).toBe(start + rows[2].length)
      expect(t.value.slice(t.selectionStart, t.selectionEnd)).toBe(rows[2])
   })

   it("after an edit, an error's line link puts the caret at that line's start, selecting nothing (D205)", async () => {
      await review(json(400, { error: "x", errors: [{ line: 3, message: "m" }] }))
      const link = root().querySelector<HTMLButtonElement>("button.srr-config-line")!
      edit("# a line on top\n" + text().value)
      link.click()
      const t = text()
      const rows = t.value.split("\n")
      const start = rows[0].length + 1 + rows[1].length + 1
      expect(document.activeElement).toBe(t)
      expect(t.selectionStart).toBe(start)
      expect(t.selectionEnd).toBe(start)
      edit(EDITED) // the text as posted again: the link selects the line
      link.click()
      expect(t.value.slice(t.selectionStart, t.selectionEnd)).toBe(EDITED.split("\n")[2])
   })
})

// Ruling R26 (D204): nothing leaves edited text without asking. The leave
// check, which the Settings page asks before every move (and the dialog on
// Escape, the browser's cancel, Close and a forced close), asks "Discard your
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
      expect(text().value).toBe(EDITED)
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
      expect(text().value).toBe(EDITED)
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
         conflicts: [{ kind: "dedup_days", key: "", label: "", field: "dedup_days", mine: "14", store: "60" }],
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
      expect(ed.holds()).toBe(true)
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
      expect(text().value).toBe(EDITED)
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
            },
            {
               op: "~",
               kind: "category",
               key: "7",
               label: "AI",
               fields: [{ name: "description", before: '"x"', after: '"y"', diff: "@@ -1 +1 @@\n-x\n+y\n" }],
               effects: ["resort"],
            },
            {
               op: "~",
               kind: "feed",
               key: "31",
               label: "Bar",
               fields: [{ name: "url", before: '"https://a.example.com/rss"', after: '"https://b.example.com/rss"' }],
               effects: ["seen-kept"],
            },
            {
               op: "~",
               kind: "watch",
               key: "deals",
               label: "deals",
               fields: [{ name: "spec", before: '"a"', after: '"b"', diff: "@@ -1 +1 @@\n-a\n+b\n" }],
               effects: ["watch-restart"],
            },
            {
               op: "~",
               kind: "dedup_days",
               key: "",
               label: "",
               fields: [{ name: "dedup_days", before: "30", after: "14" }],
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
            },
            {
               op: "-",
               kind: "category",
               key: "9",
               label: "Old/Topic",
               cost: { articles: 0, saved: 0, branches: 1, filed: 1234 },
            },
            {
               op: "-",
               kind: "feed",
               key: "0",
               label: "Zero",
               cost: { articles: 1, saved: 1234, branches: 0, filed: 0 },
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
      expect(text().value).toBe(EDITED)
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
      expect(ed.holds()).toBe(false) // applied: nothing left to lose
      expect(await now(ed.leaveCheck())).toBe(true)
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
      expect(text().value).toBe(EDITED)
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
      expect(text().value).toBe(EDITED)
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
         },
         { kind: "feed", key: "40", label: "Old blog", field: "", mine: "", store: '{"title":"Old blog"}' },
         { kind: "dedup_days", key: "", label: "", field: "dedup_days", mine: "14", store: "60" },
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
      expect(text().value).toBe(MERGED)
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
      expect(text().value).toBe(MERGED)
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
      expect(text().value).toBe(EDITED)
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
      expect(text().value).toBe(EDITED)
   })

   it("a busy 409 on Review shows its error above the text, which stays", async () => {
      await review(json(409, { error: "store is locked by another drr process" }), {
         "POST /api/config/plan": [json(200, PLAN)],
      })
      expect(errors()).toEqual(["store is locked by another drr process"])
      expect(visible(text())).toBe(true)
      expect(text().value).toBe(EDITED)
      button("Review changes").click()
      await settle()
      expect(lines()).toHaveLength(2)
   })
})

// D205: the editor opens as an outline of collapsible sections
// and entries over the line partition (config-outline.ts): Review posts the
// joined boxes, the switch joins them into the whole text and splits it again,
// an error's line opens the entry holding it, and a merged text replaces both
// views. The view is the device's choice, remembered.
describe("outline (D205)", () => {
   // Shaped like the real export (config-outline.test.ts's DOC, feed 12 with a url).
   const DOC = [
      "# drr configuration",
      "# edited with `drr store edit`",
      "# one document",
      "",
      "version: 1",
      "recipes:",
      "  default:",
      "    ingest: rss",
      '    pipe: ""',
      "  X:",
      "    ingest: rss",
      "transforms:",
      "  deals: |",
      "    # Output",
      "    - one",
      "    key: value",
      "categories:",
      "  - id: 3",
      "    path: AI/Agents",
      "  - path: Science",
      "# was: 'old profile'",
      "relevance_profile: 'It''s me'",
      "category_sources:",
      "  tags:",
      "    - ai",
      "  feeds:",
      "    - 1",
      "feeds:",
      "  - id: 0",
      "    title: Alpha",
      "    url: https://a.example.com/feed",
      "  # was: Beta old",
      "  - id: 12",
      '    title: "Beta \\"B\\""',
      "    url: https://b.example.com/feed",
      "  - title: Gamma",
      "    url: https://g.example.com/rss",
      "",
   ].join("\n")
   const ALPHA_TWO = DOC.replace("    title: Alpha\n", "    title: Alpha Two\n")
   const NO_CHANGES: ConfigPlanView = { changes: [], base: DOC, plan: "fp-0" }

   const outline = (): HTMLElement => root().querySelector<HTMLElement>(".srr-config-outline")!
   const section = (key: string): HTMLDetailsElement =>
      outline().querySelector<HTMLDetailsElement>(`details.srr-config-sec[data-key="${key}"]`)!
   const entry = (sec: string, key: string): HTMLDetailsElement =>
      section(sec).querySelector<HTMLDetailsElement>(`details.srr-config-entry[data-key="${key}"]`)!
   const summary = (d: HTMLDetailsElement): string => d.querySelector(":scope > summary")!.textContent ?? ""
   const box = (d: HTMLDetailsElement): HTMLTextAreaElement =>
      d.querySelector<HTMLTextAreaElement>(":scope > textarea.srr-config-box")!
   // Opens a block as a click on its summary does.
   const toggle = (d: HTMLDetailsElement): void => {
      d.open = true
      d.dispatchEvent(new Event("toggle"))
   }
   // Opens the feeds section and one feed's entry, and gives its box.
   const feedBox = (key: string): HTMLTextAreaElement => {
      toggle(section("feeds"))
      toggle(entry("feeds", key))
      return box(entry("feeds", key))
   }
   const type = (b: HTMLTextAreaElement, value: string): void => {
      b.value = value
      b.dispatchEvent(new Event("input", { bubbles: true }))
   }
   const pressed = (label: string): string | null => button(label).getAttribute("aria-pressed")
   // The title row's buttons a user can see.
   const topButtons = (): string[] =>
      [...root().querySelectorAll(".srr-config-top button")].filter(visible).map((b) => b.textContent ?? "")
   // The yaml of each Review, in order.
   const posted = (calls: Call[]): string[] =>
      writes(calls)
         .filter((c) => c.path === "/api/config/plan")
         .map((c) => (c.body as { yaml: string }).yaml)
   const selected = (t: HTMLTextAreaElement): string => t.value.slice(t.selectionStart, t.selectionEnd)

   // Draws the editor on DOC and gives it the focus, as the dialog does.
   function open(answers: Record<string, Answer[]> = {}): Call[] {
      const calls = stubFetch(answers)
      draw(DOC).focus()
      return calls
   }

   beforeEach(() => {
      localStorage.removeItem(CONFIG_VIEW_KEY)
   })

   it("opens in the outline, every section closed, the summaries in order", () => {
      open()
      expect(visible(text())).toBe(false)
      expect(visible(outline())).toBe(true)
      const sums = [...outline().querySelectorAll(".srr-config-sec > summary")].map((s) => s.textContent)
      expect(sums).toEqual(splitDoc(DOC).sections.map(sectionSummary))
      expect(sums.at(-1)).toBe("feeds (3)")
      expect([...outline().querySelectorAll("details")].filter((d) => d.open)).toEqual([])
      expect(outline().querySelector("textarea")).toBeNull() // a box waits for its block to open
      expect(topButtons()).toEqual(["Outline", "Whole text", "Expand all", "Collapse all"])
      expect(pressed("Outline")).toBe("true")
      expect(pressed("Whole text")).toBe("false")
      expect(buttons()).toEqual(["Review changes"])
      expect(document.activeElement).toBe(outline().querySelector("summary"))
   })

   it("a stored view other than text opens the outline; text opens the whole text, focused", () => {
      localStorage.setItem(CONFIG_VIEW_KEY, "Text")
      open()
      expect(visible(outline())).toBe(true)
      ed.dispose()
      localStorage.setItem(CONFIG_VIEW_KEY, "text")
      open()
      expect(visible(outline())).toBe(false)
      expect(visible(text())).toBe(true)
      expect(text().value).toBe(DOC)
      expect(document.activeElement).toBe(text())
      expect(topButtons()).toEqual(["Outline", "Whole text"])
      expect(pressed("Whole text")).toBe("true")
   })

   it("Expand all opens every block and Collapse all closes them", async () => {
      open()
      const all = [...outline().querySelectorAll("details")]
      button("Expand all").click()
      expect(all.every((d) => d.open)).toBe(true)
      expect(box(entry("feeds", "id:12")).value).toBe(
         '  # was: Beta old\n  - id: 12\n    title: "Beta \\"B\\""\n    url: https://b.example.com/feed\n',
      )
      button("Collapse all").click()
      expect(all.some((d) => d.open)).toBe(false)
   })

   it("Review with nothing edited posts the GET's text byte for byte", async () => {
      const calls = open({ "POST /api/config/plan": [json(200, NO_CHANGES)] })
      button("Expand all").click() // every box made, none typed in
      button("Review changes").click()
      await settle()
      expect(writes(calls)).toEqual([{ method: "POST", path: "/api/config/plan", body: { base: DOC, yaml: DOC } }])
   })

   it("an edit inside a feed's box is what Review posts, and the leave check then asks", async () => {
      const calls = open({ "POST /api/config/plan": [json(200, { ...PLAN, base: DOC })] })
      const b = feedBox("id:0")
      expect(b.value).toBe("  - id: 0\n    title: Alpha\n    url: https://a.example.com/feed\n")
      type(b, b.value.replace("title: Alpha\n", "title: Alpha Two\n"))
      expect(entry("feeds", "id:0").querySelector(":scope > summary .label")!.textContent).toBe("0 Alpha Two")
      button("Review changes").click()
      await settle()
      expect(posted(calls)).toEqual([ALPHA_TWO])
      button("Back to editing").click()
      expect(document.activeElement).toBe(b) // the outline's open box, not the hidden whole text
      void ed.leaveCheck()
      expect(visible(discard())).toBe(true)
      button("Keep editing").click()
      expect(document.activeElement).toBe(b)
      expect(b.value).toContain("title: Alpha Two\n")
   })

   // R26 in the outline: the leave check's Keep editing, and Back to editing,
   // give the focus back to the box the operator was in, its selection kept,
   // never to the first open one.
   it("Keep editing and Back to editing return to the box the operator was in, among several open", async () => {
      open({ "POST /api/config/plan": [json(200, { ...PLAN, base: DOC })] })
      button("Expand all").click()
      const second = box(entry("feeds", "id:12"))
      second.focus()
      type(
         second,
         second.value.replace("    url: https://b.example.com/feed\n", "    url: https://c.example.com/feed\n"),
      )
      const at = second.value.indexOf("c.example.com")
      second.setSelectionRange(at, at + 1)
      void ed.leaveCheck()
      expect(visible(discard())).toBe(true)
      expect(document.activeElement).toBe(button("Keep editing"))
      button("Keep editing").click()
      expect(document.activeElement).toBe(second)
      expect([second.selectionStart, second.selectionEnd]).toEqual([at, at + 1])

      button("Review changes").click()
      await settle()
      button("Back to editing").click()
      expect(document.activeElement).toBe(second)
      expect([second.selectionStart, second.selectionEnd]).toEqual([at, at + 1])

      // A box whose block was closed is not on show: the outline's first open box takes the focus.
      entry("feeds", "id:12").open = false
      void ed.leaveCheck()
      button("Keep editing").click()
      expect(document.activeElement).not.toBe(second)
      expect(document.activeElement).toBe(box(outline().querySelector<HTMLDetailsElement>("details[open]")!))
   })

   // Review Focus 3: the joined text is what is posted, and the partition
   // moves only at the next re-split.
   it("a feed typed at the end of the last box is posted, and gets its own block at the next re-split", async () => {
      const DELTA = "  - title: Delta\n    url: https://d.example.com/feed\n"
      const calls = open({ "POST /api/config/plan": [json(200, NO_CHANGES)] })
      const b = feedBox("#1")
      type(b, b.value + DELTA)
      const before = [...outline().querySelectorAll("details")]
      button("Review changes").click()
      await settle()
      expect(posted(calls)).toEqual([DOC + DELTA])
      expect(posted(calls)[0].endsWith("  - title: Gamma\n    url: https://g.example.com/rss\n" + DELTA)).toBe(true)
      button("Back to editing").click()
      const after = [...outline().querySelectorAll("details")]
      expect(after).toHaveLength(before.length)
      after.forEach((d, i) => expect(d).toBe(before[i]))
      expect(box(entry("feeds", "#1"))).toBe(b)
      expect(summary(section("feeds"))).toBe("feeds (3)")
      button("Whole text").click()
      button("Outline").click()
      expect(summary(section("feeds"))).toBe("feeds (4)")
      expect(
         [...section("feeds").querySelectorAll(".srr-config-entry > summary .label")].map((l) => l.textContent),
      ).toEqual(["0 Alpha", '12 Beta "B"', "new Gamma", "new Delta"])
   })

   it("an emptied box is posted without its lines", async () => {
      const calls = open({ "POST /api/config/plan": [json(200, NO_CHANGES)] })
      type(feedBox("id:12"), "")
      button("Review changes").click()
      await settle()
      expect(posted(calls)).toEqual([
         DOC.replace(
            '  # was: Beta old\n  - id: 12\n    title: "Beta \\"B\\""\n    url: https://b.example.com/feed\n',
            "",
         ),
      ])
      button("Back to editing").click()
      button("Whole text").click()
      button("Outline").click()
      expect(summary(section("feeds"))).toBe("feeds (2)")
   })

   it("Whole text joins the edits; back to the outline keeps them and the open entries; the choice is remembered", async () => {
      open()
      const b = feedBox("id:0")
      type(b, b.value.replace("title: Alpha\n", "title: Alpha Two\n"))
      button("Whole text").click()
      expect(localStorage.getItem(CONFIG_VIEW_KEY)).toBe("text")
      expect(visible(text())).toBe(true)
      expect(visible(outline())).toBe(false)
      expect(pressed("Whole text")).toBe("true")
      expect(pressed("Outline")).toBe("false")
      expect(topButtons()).toEqual(["Outline", "Whole text"])
      expect(text().value).toBe(ALPHA_TWO)
      const both = ALPHA_TWO.replace("    - one\n", "    - one\n    - two\n")
      edit(both)

      button("Outline").click()
      expect(localStorage.getItem(CONFIG_VIEW_KEY)).toBe("outline")
      expect(visible(outline())).toBe(true)
      expect(visible(text())).toBe(false)
      expect(section("feeds").open).toBe(true)
      expect(entry("feeds", "id:0").open).toBe(true)
      expect(box(entry("feeds", "id:0")).value).toContain("    title: Alpha Two\n")
      expect(section("transforms").open).toBe(false)
      toggle(section("transforms"))
      toggle(entry("transforms", "deals"))
      expect(box(entry("transforms", "deals")).value).toBe(
         "  deals: |\n    # Output\n    - one\n    - two\n    key: value\n",
      )

      // The next editor opens in the view last chosen.
      button("Whole text").click()
      expect(text().value).toBe(both)
      ed.dispose()
      open()
      expect(visible(text())).toBe(true)
      expect(visible(outline())).toBe(false)
      expect(pressed("Whole text")).toBe("true")
      expect(text().value).toBe(DOC)
   })

   it("an error's line link opens the entry holding it and selects that line", async () => {
      const url12 = "    url: https://b.example.com/feed"
      const n = DOC.split("\n").indexOf(url12) + 1
      open({
         "POST /api/config/plan": [
            json(400, { error: "x", errors: [{ line: n, message: "feed 12: url: not a URL" }] }),
         ],
      })
      button("Review changes").click()
      await settle()
      expect(errors()).toEqual([`line ${n}: feed 12: url: not a URL`])
      const link = root().querySelector<HTMLButtonElement>("button.srr-config-line")!
      expect(section("feeds").open).toBe(false)
      link.click()
      expect(section("feeds").open).toBe(true)
      expect(entry("feeds", "id:12").open).toBe(true)
      expect(entry("feeds", "id:0").open).toBe(false)
      const b = box(entry("feeds", "id:12"))
      expect(document.activeElement).toBe(b)
      expect(b.selectionStart).toBe(b.value.indexOf(url12))
      expect(selected(b)).toBe(url12)
      // Review Focus 5: the same link works in the whole text.
      button("Whole text").click()
      link.click()
      expect(document.activeElement).toBe(text())
      expect(text().selectionStart).toBe(DOC.indexOf(url12))
      expect(selected(text())).toBe(url12)
   })

   // A box that lost its final newline (a paste without one) never takes
   // the next block's first line: Review posts that block on its own line.
   it("a middle box set to text without a final newline posts the next entry on its own line", async () => {
      const calls = open({ "POST /api/config/plan": [json(200, NO_CHANGES)] })
      type(feedBox("id:0"), "  - id: 0\n    title: Alpha from the clipboard")
      toggle(section("transforms"))
      toggle(entry("transforms", "deals"))
      type(box(entry("transforms", "deals")), "  deals: |\n    New prompt from clipboard")
      button("Review changes").click()
      await settle()
      expect(posted(calls)).toEqual([
         DOC.replace(
            "    title: Alpha\n    url: https://a.example.com/feed\n",
            "    title: Alpha from the clipboard\n",
         ).replace(
            "  deals: |\n    # Output\n    - one\n    key: value\n",
            "  deals: |\n    New prompt from clipboard\n",
         ),
      ])
      expect(posted(calls)[0]).toContain("    title: Alpha from the clipboard\n  # was: Beta old\n  - id: 12\n")
      expect(posted(calls)[0]).toContain("    New prompt from clipboard\ncategories:\n")
   })

   // An error's link holds on to the entry it named: a line added in another
   // entry does not move it; and once the text differs from what Review
   // posted, it puts the caret at the line's start, so typing replaces nothing.
   it("after an edit in another entry, an error's link lands on its line in its entry, the caret collapsed", async () => {
      const url12 = "    url: https://b.example.com/feed"
      const n = DOC.split("\n").indexOf(url12) + 1
      open({
         "POST /api/config/plan": [
            json(400, { error: "x", errors: [{ line: n, message: "feed 12: url: not a URL" }] }),
         ],
      })
      button("Review changes").click()
      await settle()
      const link = root().querySelector<HTMLButtonElement>("button.srr-config-line")!
      const a = feedBox("id:0")
      type(a, a.value.replace("    title: Alpha\n", "    title: Alpha\n    tags: [x]\n"))
      link.click()
      expect(entry("feeds", "id:12").open).toBe(true)
      const b = box(entry("feeds", "id:12"))
      expect(document.activeElement).toBe(b)
      expect(b.selectionStart).toBe(b.value.indexOf(url12))
      expect(b.selectionEnd).toBe(b.selectionStart)
      // The text as posted again: the link selects the line.
      type(a, a.value.replace("    tags: [x]\n", ""))
      link.click()
      expect(selected(b)).toBe(url12)
   })

   // A conflict note can sit in any block, the header's included: Back to
   // editing opens each block holding one, so none waits in a closed block.
   it("Back to editing after a conflict opens every block holding a conflict note, and leaves the others", async () => {
      const url12 = "    url: https://b.example.com/feed\n"
      const MERGED = DOC.replace(
         url12,
         '    # conflict: the store now has "https://c.example.com/feed"\n    url: https://d.example.com/feed\n',
      ).replace("\nversion: 1\n", '\n# conflict: transform old: the store now has "x"\nversion: 1\n')
      const conflicted: ConfigPlanView = {
         changes: [],
         conflicts: [
            {
               kind: "feed",
               key: "12",
               label: 'Beta "B"',
               field: "url",
               mine: '"https://d.example.com/feed"',
               store: '"https://c.example.com/feed"',
            },
            { kind: "transform", key: "old", label: "", field: "", mine: "", store: '"x"' },
         ],
         merged: MERGED,
         base: DOC,
         plan: "fp-c",
      }
      open({ "POST /api/config/plan": [json(200, conflicted)] })
      const b = feedBox("id:12")
      type(b, b.value.replace(url12, "    url: https://d.example.com/feed\n"))
      button("Collapse all").click()
      toggle(section("recipes"))
      button("Review changes").click()
      await settle()
      button("Back to editing").click()
      expect(box(entry("feeds", "id:12")).value).toContain("# conflict: ")
      const open_ = [...outline().querySelectorAll<HTMLDetailsElement>("details[open]")].map(
         (d) =>
            (d.closest(".srr-config-sec") as HTMLElement).dataset.key +
            (d.matches(".srr-config-entry") ? "/" + d.dataset.key : ""),
      )
      expect(open_.sort()).toEqual(["#about", "feeds", "feeds/id:12", "recipes"])
      expect(box(section("#about")).value).toContain('# conflict: transform old: the store now has "x"\n')
   })

   it("the merged text after a conflict loads into the outline, open entries kept open", async () => {
      const STORE = DOC.replace("    title: Alpha\n", "    title: Alpha Store\n")
      const MERGED = DOC.replace(
         "    title: Alpha\n",
         '    # conflict: the store now has "Alpha Store"\n    title: Alpha Two\n',
      )
      const conflicted: ConfigPlanView = {
         changes: [],
         conflicts: [
            { kind: "feed", key: "0", label: "Alpha Two", field: "title", mine: '"Alpha Two"', store: '"Alpha Store"' },
         ],
         merged: MERGED,
         base: STORE,
         plan: "fp-c",
      }
      const calls = open({ "POST /api/config/plan": [json(200, conflicted), json(200, NO_CHANGES)] })
      const b = feedBox("id:0")
      type(b, b.value.replace("title: Alpha\n", "title: Alpha Two\n"))
      button("Review changes").click()
      await settle()
      button("Back to editing").click()
      expect(section("feeds").open).toBe(true)
      expect(entry("feeds", "id:0").open).toBe(true)
      expect(entry("feeds", "id:12").open).toBe(false)
      const merged = box(entry("feeds", "id:0"))
      expect(merged.value).toBe(
         '  - id: 0\n    # conflict: the store now has "Alpha Store"\n    title: Alpha Two\n    url: https://a.example.com/feed\n',
      )
      expect(document.activeElement).toBe(merged)
      expect(text().value).toBe(MERGED) // both views take a replaced text
      button("Review changes").click()
      await settle()
      expect(writes(calls).at(-1)!.body).toEqual({ base: STORE, yaml: MERGED })
   })

   // Review Focus 5: nothing switches the view or types into it while a
   // request is out.
   it("the switch and every box are disabled or read-only while a Review is in flight", async () => {
      const held = pending()
      open({ "POST /api/config/plan": [held.answer] })
      const b = feedBox("id:0")
      button("Review changes").click()
      await settle()
      for (const l of ["Outline", "Whole text", "Expand all", "Collapse all"]) expect(button(l).disabled, l).toBe(true)
      expect(b.readOnly).toBe(true)
      expect(text().readOnly).toBe(true)
      toggle(entry("feeds", "id:12")) // a box opened meanwhile is read-only too
      expect(box(entry("feeds", "id:12")).readOnly).toBe(true)
      button("Whole text").click()
      expect(visible(outline())).toBe(true)
      held.settle(json(200, { ...PLAN, base: DOC }))
      await settle()
      button("Back to editing").click()
      for (const l of ["Outline", "Whole text", "Expand all", "Collapse all"]) expect(button(l).disabled, l).toBe(false)
      expect(b.readOnly).toBe(false)
      expect(box(entry("feeds", "id:12")).readOnly).toBe(false)
      expect(text().readOnly).toBe(false)
   })

   it("the switch is disabled while an Apply is in flight, and back when it fails; the list hides Expand all", async () => {
      const held = pending()
      open({
         "POST /api/config/plan": [json(200, { ...PLAN, base: DOC })],
         "POST /api/config/apply": [held.answer],
      })
      button("Review changes").click()
      await settle()
      expect(topButtons()).toEqual(["Outline", "Whole text"])
      button("Apply").click()
      await settle()
      expect(button("Outline").disabled).toBe(true)
      expect(button("Whole text").disabled).toBe(true)
      held.settle(json(500, { error: "disk full" }))
      await settle()
      expect(button("Outline").disabled).toBe(false)
      expect(button("Whole text").disabled).toBe(false)
      button("Back to editing").click()
      expect(topButtons()).toEqual(["Outline", "Whole text", "Expand all", "Collapse all"])
   })
})

// The store card's Configuration… opens the same editor in a dialog that
// fills the page, until that door goes (D206): the dialog's
// title and Close, its dismisses and a forced close asking the leave check.
describe("showConfigDialog", () => {
   const dlg = (): HTMLDialogElement | null => document.querySelector<HTMLDialogElement>("dialog.config")

   it("opens the editor in a full-page dialog headed Configuration, whose Close leaves unchanged text at once; a failed read opens nothing and notices", async () => {
      const calls = stubFetch({ "GET /api/config": [json(500, { error: "store down" }), json(200, { yaml: OPENED })] })
      await showConfigDialog()
      expect(dlg()).toBeNull()
      expect(shown).toEqual(["store down"])

      await showConfigDialog()
      host = dlg()!
      expect(host.className).toBe("srr-mdlg config srr-mdlg-full")
      expect(host.open).toBe(true)
      expect(host.querySelector(".srr-config-top > h3")!.textContent).toBe("Configuration")
      expect(text().value).toBe(OPENED)
      expect(document.activeElement).toBe(text())
      expect(buttons()).toEqual(["Close", "Review changes"])
      button("Close").click()
      await settle()
      expect(dlg()).toBeNull()
      expect(writes(calls)).toEqual([])
   })

   it("Escape, the browser's cancel and a forced close ask; Keep editing keeps it, Discard closes it, and an Apply that lands closes it", async () => {
      const calls = stubFetch({
         "GET /api/config": [json(200, { yaml: OPENED }), json(200, { yaml: OPENED })],
         "POST /api/config/plan": [json(200, PLAN)],
         "POST /api/config/apply": [json(200, { deleted: 1, applied: 1 })],
      })
      await showConfigDialog()
      host = dlg()!
      edit(EDITED)
      escape(text())
      await settle()
      expect(visible(discard())).toBe(true)
      expect(document.activeElement).toBe(button("Keep editing"))
      escape(button("Keep editing")) // on the question: Keep editing
      await settle()
      expect(visible(discard())).toBe(false)
      expect(dlg()!.open).toBe(true)
      dlg()!.dispatchEvent(new Event("cancel", { cancelable: true }))
      await settle()
      expect(visible(discard())).toBe(true)
      button("Keep editing").click()
      await settle()
      dlg()!.close() // the browser's own close: shown again, the text and the question in it
      await settle()
      expect(dlg()!.open).toBe(true)
      expect(text().value).toBe(EDITED)
      expect(visible(discard())).toBe(true)
      button("Discard").click()
      await settle()
      expect(dlg()).toBeNull()
      expect(writes(calls)).toEqual([])

      await showConfigDialog()
      host = dlg()!
      edit(EDITED)
      button("Review changes").click()
      await settle()
      button("Apply").click()
      await settle()
      expect(dlg()).toBeNull()
      expect(shown).toEqual(["Applied 2 changes"])
   })
})

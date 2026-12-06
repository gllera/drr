// settings/config.ts: the Configuration section (D206) — the
// Configuration editor (manage/config.ts's drawConfig: the folding editor,
// D209, Expand all, Collapse all, Review changes, the change list
// and Apply) drawn into the section's host, filling
// it, with no title and no Close of its own (the page has both). Its leave
// check is the editor's "Discard your changes?"; the beforeunload guard stays
// while the text is edited and goes with the section; an Apply ends in
// mutated() and the section shows the applied document, read again. The
// editor's own behaviour (review, apply, conflicts, errors, the folding) is
// manage/config.test.ts's. The box shows the folded projection, so a test
// reads the whole document through doc() (select all, copy). The routes are stubbed; the last case runs the
// real page (settings/page.ts) over this section and a stand-in Reading.

import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest"
import { shimDialog } from "../testkit/dialog"
import { clip, paste, selectAll } from "../testkit/textarea"
import type { ConfigPlanView, OverviewView } from "../manage/types"
import type { SectionCtx, SectionView } from "./types"

vi.mock("../refresh", () => ({ requestRefresh: vi.fn() }))
vi.mock("../split", () => ({ isSplit: () => true, onSplitChange: () => {} }))
// The page's sections: a stand-in Reading, and this section for real.
vi.mock("./sections", async () => {
   const { mount } = await import("./config")
   return {
      SECTIONS: [
         {
            id: "reading",
            label: "Reading",
            group: "device",
            subtitle: "",
            mount: (host: HTMLElement) => ({ show: () => (host.textContent = "reading"), dispose: () => {} }),
         },
         { id: "config", label: "Configuration", group: "server", subtitle: "", mount },
      ],
   }
})

import { closeDialog } from "../dialog"
import { setNotice } from "../manage/kit"
import { invalidate } from "../manage/overview"
import * as refresh from "../refresh"
import { mount } from "./config"
import { closeSettings, openSettings, setup } from "./page"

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
const OPENED = `# drr configuration.
feeds:
  - id: 12
    title: Foo
    url: https://example.com/foo.xml
`
// OPENED as the editor first shows it: every entry folded.
const FOLDED = "# drr configuration.\nfeeds:\n  - id: 12\n"
const EDITED = OPENED.replace("    title: Foo\n", "    title: Foo Two\n")
// The store's document after the apply, as GET exports it again.
const APPLIED = EDITED.replace("# drr configuration.\n", "# drr configuration. Exported again.\n")
const PLAN: ConfigPlanView = {
   changes: [
      {
         op: "~",
         kind: "feed",
         key: "12",
         label: "Foo Two",
         fields: [{ name: "title", before: '"Foo"', after: '"Foo Two"' }],
         text: { subject: 'feed 12 "Foo Two"', fields: ["title: Foo → Foo Two"] },
      },
   ],
   base: OPENED,
   plan: "fp-1",
}

interface Call {
   method: string
   path: string
}
type Answer = Response | Promise<Response>
// GET /api/overview answers the snapshot (mutated()'s re-read); every other
// route answers from its queue, in order.
function stubFetch(answers: Record<string, Answer[]>): Call[] {
   const calls: Call[] = []
   vi.stubGlobal(
      "fetch",
      vi.fn(async (input: string, init?: RequestInit) => {
         const u = new URL(input, "http://localhost")
         const method = init?.method ?? "GET"
         calls.push({ method, path: u.pathname })
         if (method === "GET" && u.pathname === "/api/overview") return json(200, SNAPSHOT)
         const r = answers[`${method} ${u.pathname}`]?.shift()
         if (!r) throw new Error(`no answer for ${method} ${u.pathname}`)
         return r
      }),
   )
   return calls
}
function pending(): { answer: Promise<Response>; settle: (r: Response) => void } {
   let settle!: (r: Response) => void
   const answer = new Promise<Response>((r) => (settle = r))
   return { answer, settle }
}

const tick = () => new Promise((r) => setTimeout(r, 0))
const settle = async () => {
   for (let i = 0; i < 10; i++) await tick()
}
const visible = (el: Element): boolean => el.closest("[hidden]") === null
// The answer if it came at once, else "pending".
const now = async <T>(p: Promise<T>): Promise<T | "pending"> => Promise.race([p, tick().then(() => "pending" as const)])

const ctx: SectionCtx = {
   go: vi.fn(),
   open: vi.fn(),
   closer: vi.fn(() => () => {}),
   settle: vi.fn(),
}

let host: HTMLElement
let view: SectionView
let shown: string[]
const q = <T extends HTMLElement = HTMLElement>(sel: string): T => host.querySelector<T>(sel)!
const text = (): HTMLTextAreaElement => q<HTMLTextAreaElement>("textarea.srr-config-text")
const discard = (): HTMLElement => q(".srr-config-discard")
const button = (label: string): HTMLButtonElement => {
   const b = [...host.querySelectorAll("button")].find((x) => visible(x) && x.textContent === label)
   if (!b) throw new Error(`no visible button "${label}"`)
   return b
}
const buttons = (): string[] => [...host.querySelectorAll("button")].filter(visible).map((b) => b.textContent ?? "")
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
const escape = (at: Element): void => {
   at.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }))
}

// Mounts the section in a host as the page makes it, and shows it.
async function open(answers: Record<string, Answer[]>): Promise<Call[]> {
   const calls = stubFetch(answers)
   host = document.createElement("section")
   host.className = "srr-settings-section"
   host.dataset.section = "config"
   document.body.append(host)
   view = mount(host, ctx)
   view.show(null)
   await settle()
   return calls
}

// Edits OPENED into EDITED and reviews it against PLAN.
async function reviewed(): Promise<void> {
   edit(EDITED)
   button("Review changes").click()
   await settle()
}

beforeAll(shimDialog)

beforeEach(() => {
   document.body.replaceChildren()
   invalidate()
   shown = []
   setNotice((t) => shown.push(t))
   vi.mocked(refresh.requestRefresh).mockClear()
})

afterEach(() => {
   view?.dispose()
   vi.unstubAllGlobals()
})

describe("the Configuration section", () => {
   it("the section shows Expand all, Collapse all, the folded document and Review changes, the editor filling the section", async () => {
      const calls = await open({ "GET /api/config": [json(200, { yaml: OPENED })] })
      expect(calls.map((c) => `${c.method} ${c.path}`)).toEqual(["GET /api/config"])
      // manage.css's config rules match: the host carries the dialog's class.
      expect(host.classList.contains("config")).toBe(true)
      // The editor's parts are the host's own children, so the section's flex
      // column (settings.css) gives the active pane the rest of its height.
      expect([...host.children].map((c) => c.className)).toEqual([
         "srr-config-top",
         "srr-config-discard",
         "srr-config-deleted",
         "srr-config-edit",
         "srr-config-review",
      ])
      // The page's heading names the section: no title of its own.
      expect(host.querySelector("h3, h2, h1")).toBeNull()
      expect(buttons()).toEqual(["Expand all", "Collapse all", "Review changes"])
      expect(visible(q(".srr-config-editor"))).toBe(true)
      expect(host.querySelector(".srr-config-outline")).toBeNull()
      expect(text().value).toBe(FOLDED)
      expect(visible(q(".srr-config-review"))).toBe(false)
      expect(visible(discard())).toBe(false)
   })

   it("leaveCheck resolves true at once when the text is unchanged", async () => {
      const held = pending()
      await open({ "GET /api/config": [held.answer] })
      expect(await now(view.leaveCheck!())).toBe(true) // nothing drawn yet: nothing to lose
      held.settle(json(200, { yaml: OPENED }))
      await settle()
      expect(doc()).toBe(OPENED)
      expect(await now(view.leaveCheck!())).toBe(true)
      expect(visible(discard())).toBe(false)
      edit(EDITED)
      edit(OPENED) // the same text again
      expect(await now(view.leaveCheck!())).toBe(true)
   })

   it('leaveCheck shows "Discard your changes?" when edited: Keep editing resolves false and keeps the text, Discard resolves true', async () => {
      const calls = await open({ "GET /api/config": [json(200, { yaml: OPENED })] })
      edit(EDITED)
      const first = view.leaveCheck!()
      expect(await now(first)).toBe("pending")
      expect(visible(discard())).toBe(true)
      expect(discard().querySelector("p")!.textContent).toBe("Discard your changes?")
      expect(document.activeElement).toBe(button("Keep editing"))
      expect(view.leaveCheck!()).toBe(first) // asked again meanwhile: the same answer
      button("Keep editing").click()
      expect(await first).toBe(false)
      expect(visible(discard())).toBe(false)
      expect(doc()).toBe(EDITED)
      expect(document.activeElement).toBe(text())

      // Escape on the question is Keep editing, and goes no further than the host.
      const second = view.leaveCheck!()
      const esc = new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true })
      const past = vi.fn()
      document.body.addEventListener("keydown", past)
      button("Keep editing").dispatchEvent(esc)
      document.body.removeEventListener("keydown", past)
      expect(await second).toBe(false)
      expect(esc.defaultPrevented).toBe(true)
      expect(past).not.toHaveBeenCalled()
      expect(doc()).toBe(EDITED)

      const third = view.leaveCheck!()
      button("Discard").click()
      expect(await third).toBe(true)
      expect(visible(discard())).toBe(false)
      expect(calls.filter((c) => c.method !== "GET")).toEqual([])
   })

   it("leaveCheck resolves false while an apply is in flight", async () => {
      const held = pending()
      await open({
         "GET /api/config": [json(200, { yaml: OPENED })],
         "POST /api/config/plan": [json(200, PLAN)],
         "POST /api/config/apply": [held.answer],
      })
      await reviewed()
      button("Apply").click()
      await settle()
      expect(button("Applying…").disabled).toBe(true)
      expect(await now(view.leaveCheck!())).toBe(false)
      expect(visible(discard())).toBe(false) // no question: there is nothing to answer
      held.settle(json(500, { error: "disk full" }))
      await settle()
      // The apply ended and wrote nothing: the edited text asks again.
      expect(await now(view.leaveCheck!())).toBe("pending")
      expect(visible(discard())).toBe(true)
   })

   it("beforeunload is guarded while edited and released on dispose", async () => {
      const add = vi.spyOn(window, "addEventListener")
      const remove = vi.spyOn(window, "removeEventListener")
      try {
         const unload = (): boolean => {
            const e = new Event("beforeunload", { cancelable: true })
            Object.defineProperty(e, "returnValue", { value: "", writable: true })
            window.dispatchEvent(e)
            return e.defaultPrevented && Boolean((e as BeforeUnloadEvent).returnValue)
         }
         await open({ "GET /api/config": [json(200, { yaml: OPENED })] })
         const guard = add.mock.calls.find(([type]) => type === "beforeunload")![1]
         expect(unload()).toBe(false)
         edit(EDITED)
         expect(unload()).toBe(true)
         view.dispose()
         expect(remove.mock.calls.filter(([type, fn]) => type === "beforeunload" && fn === guard)).toHaveLength(1)
         expect(unload()).toBe(false)
      } finally {
         add.mockRestore()
         remove.mockRestore()
      }
   })

   it("Apply ends in mutated() and the section shows the applied document", async () => {
      const calls = await open({
         "GET /api/config": [json(200, { yaml: OPENED }), json(200, { yaml: APPLIED })],
         "POST /api/config/plan": [json(200, PLAN)],
         "POST /api/config/apply": [json(200, { deleted: 0, applied: 1 })],
      })
      await reviewed()
      button("Apply").click()
      await settle()
      expect(calls.map((c) => `${c.method} ${c.path}`)).toEqual([
         "GET /api/config",
         "POST /api/config/plan",
         "POST /api/config/apply",
         "GET /api/config", // the applied document, read again
         "GET /api/overview", // mutated()'s re-read
      ])
      expect(refresh.requestRefresh).toHaveBeenCalledTimes(1)
      expect(shown).toEqual(["Applied 1 change"])
      // The applied document, in the editor again, unedited.
      expect(visible(text())).toBe(true)
      expect(doc()).toBe(APPLIED)
      expect(visible(q(".srr-config-review"))).toBe(false)
      expect(buttons()).toEqual(["Expand all", "Collapse all", "Review changes"])
      expect(await now(view.leaveCheck!())).toBe(true)
      expect(document.activeElement).toBe(text())
   })

   it("after an apply with no answer, Reload configuration reads /api/config again and shows the store's document", async () => {
      const failed = Promise.reject(new TypeError("Failed to fetch"))
      failed.catch(() => {})
      const calls = await open({
         "GET /api/config": [json(200, { yaml: OPENED }), json(200, { yaml: APPLIED })],
         "POST /api/config/plan": [json(200, PLAN)],
         "POST /api/config/apply": [failed],
      })
      await reviewed()
      button("Apply").click()
      await settle()
      expect(buttons()).not.toContain("Apply")
      button("Reload configuration").click()
      await settle()
      q(".srr-config-discard .danger").click() // the edited text goes
      await settle()
      expect(calls.filter((c) => c.path === "/api/config").length).toBe(2)
      expect(calls.filter((c) => c.path === "/api/config/apply")).toHaveLength(1)
      expect(doc()).toBe(APPLIED)
   })

   it("a failed read shows its error, and Try again reads again", async () => {
      await open({ "GET /api/config": [json(500, { error: "store down" }), json(200, { yaml: OPENED })] })
      expect(q(".formerr").textContent).toBe("store down")
      expect(await now(view.leaveCheck!())).toBe(true)
      button("Try again").click()
      await settle()
      expect(doc()).toBe(OPENED)
      expect(host.querySelector(".srr-settings-config-failed")).toBeNull()
   })
})

// The real page over this section: the leave check is asked before every
// move, and Escape on its question is Keep editing, the page staying put.
describe("the Configuration section in the Settings page", () => {
   const page = (): HTMLDialogElement => document.querySelector<HTMLDialogElement>("dialog.srr-settings")!
   const section = (): HTMLElement | null => page().querySelector<HTMLElement>("section.srr-settings-section")
   const row = (id: string): HTMLButtonElement =>
      page().querySelector<HTMLButtonElement>(`.srr-settings-row[data-section="${id}"]`)!

   afterEach(async () => {
      for (const d of document.querySelectorAll("dialog")) closeDialog(d)
      await closeSettings()
   })

   it("asks before another section and before closing: Keep editing and Escape stay, Discard goes", async () => {
      stubFetch({ "GET /api/config": [json(200, { yaml: OPENED })] })
      setup({ status: () => document.createElement("div") })
      openSettings("config")
      await settle()
      host = section()!
      expect(host.dataset.section).toBe("config")
      edit(EDITED)

      row("reading").click()
      await settle()
      expect(visible(discard())).toBe(true)
      button("Keep editing").click()
      await settle()
      expect(section()).toBe(host)
      expect(doc()).toBe(EDITED)

      escape(text()) // up: on a desktop, closing Settings
      await settle()
      expect(visible(discard())).toBe(true)
      escape(button("Keep editing"))
      await settle()
      expect(visible(discard())).toBe(false)
      expect(page().open).toBe(true)
      expect(section()).toBe(host)

      row("reading").click()
      await settle()
      button("Discard").click()
      await settle()
      expect(section()!.dataset.section).toBe("reading")
      expect(host.isConnected).toBe(false)
   })
})

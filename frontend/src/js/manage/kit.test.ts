// manage/kit.ts: the dialog kit the management surfaces are built from.
// The dialogs open through dialog.ts (D127): native <dialog>s shown with
// showModal that stack, keep the page inert and keep
// their keys — Escape closes the dialog alone (claimed, so app.ts's keymap
// stands down and the picker beneath stays open), every other key never
// reaches the document. dialog.test.ts covers the mechanism itself.

import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest"
import { ApiError } from "../api"
import { shimDialog } from "../testkit/dialog"

vi.mock("../refresh", () => ({ requestRefresh: vi.fn() }))

import * as refresh from "../refresh"
import { LONG_TIMEOUT_MS } from "./api"
import { closeDialog as closeReaderDialog, openDialog as openReaderDialog } from "../dialog"
import {
   appendRecipeOptions,
   closeDialog,
   confirmDelete,
   confirmDialog,
   dataTable,
   dialogRow,
   h,
   icon,
   iconBtn,
   notice,
   openDialog,
   overrideChip,
   pipeTokens,
   relTime,
   saveDialog,
   setNotice,
   splitScopes,
   stepsEditor,
} from "./kit"

const json = (status: number, body: unknown): Response =>
   new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } })

const OVERVIEW = {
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

const key = (k: string): KeyboardEvent => new KeyboardEvent("keydown", { key: k, bubbles: true, cancelable: true })
const dialogs = (): HTMLDialogElement[] => [...document.querySelectorAll<HTMLDialogElement>("dialog")]

beforeAll(shimDialog)

beforeEach(() => {
   document.body.replaceChildren()
   setNotice(() => {})
})

afterEach(() => {
   vi.unstubAllGlobals()
})

describe("h", () => {
   it("builds an element: class → className, on* → listener, boolean → property, null skipped, '' = no child", () => {
      const onclick = vi.fn()
      const e = h("input", { class: "a b", onclick, checked: true, disabled: false, title: null, value: "v" }, "")
      expect(e.className).toBe("a b")
      expect(e.checked).toBe(true)
      expect(e.disabled).toBe(false)
      expect(e.hasAttribute("checked")).toBe(false)
      expect(e.hasAttribute("title")).toBe(false)
      expect(e.value).toBe("v")
      expect(e.childNodes).toHaveLength(0)
      e.click()
      expect(onclick).toHaveBeenCalledTimes(1)
      const p = h("p", null, "text ", h("b", {}, "bold"))
      expect(p.textContent).toBe("text bold")
   })
})

describe("icons", () => {
   it("icon references the reader's sprite by srr-i-<name>", () => {
      const svg = icon("edit")
      expect(svg.namespaceURI).toBe("http://www.w3.org/2000/svg")
      expect(svg.getAttribute("class")).toBe("icon")
      expect(svg.getAttribute("aria-hidden")).toBe("true")
      expect(svg.querySelector("use")!.getAttribute("href")).toBe("#srr-i-edit")
   })

   it("iconBtn's tooltip and accessible name are the same string", () => {
      const onclick = vi.fn()
      const b = iconBtn("delete", "Remove step", onclick)
      expect(b.className).toBe("btn icon")
      expect(b.title).toBe("Remove step")
      expect(b.getAttribute("aria-label")).toBe("Remove step")
      expect(b.querySelector("use")!.getAttribute("href")).toBe("#srr-i-delete")
      b.click()
      expect(onclick).toHaveBeenCalledTimes(1)
      expect(iconBtn("fetch", "Fetch", onclick, "btn").className).toBe("btn")
   })
})

describe("relTime", () => {
   it("renders a coarse age, never for 0", () => {
      const now = Math.floor(Date.now() / 1000)
      expect(relTime(0)).toBe("never")
      expect(relTime(now)).toBe("just now")
      expect(relTime(now - 90)).toBe("1m ago")
      expect(relTime(now - 3 * 3600)).toBe("3h ago")
      expect(relTime(now - 2 * 86400)).toBe("2d ago")
      expect(relTime(now - 15 * 86400)).toBe("2w ago")
   })
})

describe("openDialog", () => {
   it("builds a fresh <dialog class='srr-mdlg <cls>'> per open, shown modal, and removes it on close", () => {
      const a = openDialog("feed-editor srr-mdlg-md", h("h3", {}, "Edit feed #0"))
      expect(a.tagName).toBe("DIALOG")
      expect(a.className).toBe("srr-mdlg feed-editor srr-mdlg-md")
      expect(a.open).toBe(true)
      expect(a.isConnected).toBe(true)
      expect(a.querySelector("h3")!.textContent).toBe("Edit feed #0")
      const b = openDialog("feed-editor srr-mdlg-md")
      expect(b).not.toBe(a)
      expect(dialogs()).toEqual([a, b])
      closeDialog(b)
      expect(b.open).toBe(false)
      expect(b.isConnected).toBe(false)
      expect(dialogs()).toEqual([a])
      closeDialog(a)
      closeDialog(a) // idempotent
      expect(dialogs()).toEqual([])
   })

   it("Escape in a dialog is claimed", () => {
      const d = openDialog("x", h("input", { id: "in" }))
      const doc = vi.fn()
      document.addEventListener("keydown", doc)
      const ev = key("Escape")
      d.querySelector("input")!.dispatchEvent(ev)
      expect(ev.defaultPrevented).toBe(true)
      expect(d.open).toBe(false)
      expect(d.isConnected).toBe(false)
      expect(doc).not.toHaveBeenCalled()
      document.removeEventListener("keydown", doc)
   })

   it("other keys stop at the dialog", () => {
      const d = openDialog("x", h("input", { id: "in" }))
      const doc = vi.fn()
      document.addEventListener("keydown", doc)
      const ev = key("j")
      d.querySelector("input")!.dispatchEvent(ev)
      expect(doc).not.toHaveBeenCalled()
      expect(ev.defaultPrevented).toBe(false) // the key still types into the field
      expect(d.open).toBe(true)
      // A key that misses the dialog (focus fell to <body> after a chip the
      // user was on was rebuilt) stops at the document guard, so app.ts's
      // keymap never drives the reader beneath the dialog; Escape there closes
      // the top dialog, claimed.
      document.body.dispatchEvent(key("j"))
      expect(doc).not.toHaveBeenCalled()
      const esc = key("Escape")
      document.body.dispatchEvent(esc)
      expect(esc.defaultPrevented).toBe(true)
      expect(d.open).toBe(false)
      expect(d.isConnected).toBe(false)
      // The control: with no dialog open the same key reaches the document.
      document.body.dispatchEvent(key("j"))
      expect(doc).toHaveBeenCalledTimes(1)
      document.removeEventListener("keydown", doc)
   })

   it("a notice while a dialog is open renders as a strip in the top dialog, else goes to the app", () => {
      const shown: string[] = []
      setNotice((t) => shown.push(t))
      notice.show("plain")
      expect(shown).toEqual(["plain"])
      const d = openDialog("x", h("p", {}, "body"))
      const top = openDialog("y", h("p", {}, "top"))
      notice.show("in the dialog")
      expect(shown).toEqual(["plain"])
      expect(d.querySelector(".srr-mdlg-notice")).toBeNull()
      expect(top.querySelector(":scope > .srr-mdlg-notice")!.textContent).toBe("in the dialog")
      notice.show("again")
      expect(top.querySelectorAll(".srr-mdlg-notice").length).toBe(1)
      expect(top.querySelector(".srr-mdlg-notice")!.textContent).toBe("again")
      closeDialog(top)
      closeDialog(d)
      notice.show("after")
      expect(shown).toEqual(["plain", "after"])
   })

   it("a close the browser initiates (the cancel event's close) removes the element too", () => {
      const d = openDialog("x")
      d.close()
      expect(d.isConnected).toBe(false)
   })

   it("has no light dismiss: a press outside the form keeps what was typed", () => {
      const d = openDialog("x", h("input", {}))
      d.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }))
      d.dispatchEvent(new MouseEvent("click", { bubbles: true }))
      expect(d.open).toBe(true)
      closeDialog(d)
   })

   it("the notice strip lands in the topmost MANAGEMENT dialog, beneath a reader dialog opened over it", () => {
      const shown: string[] = []
      setNotice((t) => shown.push(t))
      const editor = openDialog("feed-editor")
      // The error popup, say: one mechanism, so it stacks above the editor.
      const popup = openReaderDialog("srr-dialog srr-popup", [])
      notice.show("saved")
      expect(shown).toEqual([])
      expect(popup.querySelector(".srr-mdlg-notice")).toBeNull()
      expect(editor.querySelector(":scope > .srr-mdlg-notice")!.textContent).toBe("saved")
      closeReaderDialog(popup)
      closeDialog(editor)
   })
})

describe("confirmDialog", () => {
   it("resolves true on the verb button, which is Delete by default", async () => {
      const p = confirmDialog("Delete feed Zero and its 3 articles?")
      const d = dialogs()[0]
      expect(d.className).toBe("srr-mdlg confirm-dialog")
      expect(d.querySelector(".confirm-msg")!.textContent).toBe("Delete feed Zero and its 3 articles?")
      const btn = d.querySelector<HTMLButtonElement>("button.btn.danger")!
      expect(btn.textContent).toBe("Delete")
      btn.click()
      await expect(p).resolves.toBe(true)
      expect(d.isConnected).toBe(false)
   })

   it("takes another verb, and resolves false on Cancel", async () => {
      const p = confirmDialog("Reset?", "Reset")
      const d = dialogs()[0]
      expect(d.querySelector("button.btn.danger")!.textContent).toBe("Reset")
      d.querySelector<HTMLButtonElement>("button.btn:not(.danger)")!.click()
      await expect(p).resolves.toBe(false)
   })

   it("resolves false on Escape", async () => {
      const p = confirmDialog("Sure?")
      const d = dialogs()[0]
      d.dispatchEvent(key("Escape"))
      await expect(p).resolves.toBe(false)
      expect(d.isConnected).toBe(false)
   })

   it("stacks above an open dialog and leaves it open", async () => {
      const editor = openDialog("feed-editor")
      const p = confirmDialog("Sure?")
      expect(dialogs()).toHaveLength(2)
      expect(dialogs()[1].className).toBe("srr-mdlg confirm-dialog")
      dialogs()[1].dispatchEvent(key("Escape"))
      await expect(p).resolves.toBe(false)
      expect(editor.open).toBe(true)
      expect(editor.isConnected).toBe(true)
   })
})

describe("confirmDelete", () => {
   it("confirms, DELETEs, asks for a refresh, re-reads and notices", async () => {
      const calls: Array<[string, string | undefined]> = []
      vi.stubGlobal(
         "fetch",
         vi.fn(async (url: string, init?: RequestInit) => {
            calls.push([url, init?.method])
            return json(200, url === "/api/overview" ? OVERVIEW : {})
         }),
      )
      const shown: string[] = []
      setNotice((t) => shown.push(t))
      const p = confirmDelete("Delete feed Zero?", "/api/feeds/0", "Zero")
      dialogs()[0].querySelector<HTMLButtonElement>("button.btn.danger")!.click()
      await expect(p).resolves.toBe(true)
      expect(calls).toEqual([
         ["/api/feeds/0", "DELETE"],
         ["/api/overview", "GET"],
      ])
      expect(refresh.requestRefresh).toHaveBeenCalled()
      expect(shown).toEqual(["Deleted Zero"])
   })

   it("a declined confirm sends nothing; a failed DELETE notices errText and resolves false", async () => {
      const f = vi.fn(async () => json(409, { error: "store busy" }))
      vi.stubGlobal("fetch", f)
      const shown: string[] = []
      setNotice((t) => shown.push(t))
      const declined = confirmDelete("Sure?", "/api/feeds/0", "Zero")
      dialogs()[0].dispatchEvent(key("Escape"))
      await expect(declined).resolves.toBe(false)
      expect(f).not.toHaveBeenCalled()
      const failed = confirmDelete("Sure?", "/api/feeds/0", "Zero")
      dialogs()[0].querySelector<HTMLButtonElement>("button.btn.danger")!.click()
      await expect(failed).resolves.toBe(false)
      expect(shown).toEqual(["the fetch loop holds the store lock — retry (store busy)"])
   })

   // An editor drawn in place (a Settings section's sub-view,
   // D206) has no dialog to close: its closer is the function
   // that leaves it, called once the delete landed, before the notice.
   it("confirmDelete with a function closer calls it after the delete lands", async () => {
      const calls: string[] = []
      vi.stubGlobal(
         "fetch",
         vi.fn(async (url: string, init?: RequestInit) => {
            calls.push(`${init?.method} ${url}`)
            return json(200, url === "/api/overview" ? OVERVIEW : {})
         }),
      )
      setNotice((t) => calls.push(`notice ${t}`))
      const leave = vi.fn(() => calls.push("leave"))
      const declined = confirmDelete("Delete feed Zero?", "/api/feeds/0", "Zero", leave)
      dialogs()[0].dispatchEvent(key("Escape"))
      await expect(declined).resolves.toBe(false)
      expect(leave).not.toHaveBeenCalled()
      const p = confirmDelete("Delete feed Zero?", "/api/feeds/0", "Zero", leave)
      dialogs()[0].querySelector<HTMLButtonElement>("button.btn.danger")!.click()
      await expect(p).resolves.toBe(true)
      expect(leave).toHaveBeenCalledTimes(1)
      expect(calls).toEqual(["DELETE /api/feeds/0", "leave", "GET /api/overview", "notice Deleted Zero"])
   })

   // A feed's or a branch's deletion runs in batched sessions the server
   // finishes whatever the client does (D50, D77): the reader's 30 s bound
   // reported a large one as failed while it went on.
   it("waits LONG_TIMEOUT_MS; a timeout re-reads, says it may still be finishing and stays", async () => {
      vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] })
      try {
         const calls: string[] = []
         vi.stubGlobal(
            "fetch",
            vi.fn((url: string, init?: RequestInit) => {
               calls.push(`${init?.method} ${url}`)
               if (init?.method !== "DELETE") return Promise.resolve(json(200, OVERVIEW))
               return new Promise<Response>((_, reject) =>
                  init.signal!.addEventListener("abort", () => reject(init.signal!.reason)),
               )
            }),
         )
         const shown: string[] = []
         setNotice((t) => shown.push(t))
         const leave = vi.fn()
         const p = confirmDelete("Delete feed Zero?", "/api/feeds/0", "Zero", leave)
         dialogs()[0].querySelector<HTMLButtonElement>("button.btn.danger")!.click()
         await vi.advanceTimersByTimeAsync(60_000)
         expect(shown).toEqual([])
         await vi.advanceTimersByTimeAsync(LONG_TIMEOUT_MS)
         await expect(p).resolves.toBe(false)
         expect(calls).toEqual(["DELETE /api/feeds/0", "GET /api/overview"])
         expect(refresh.requestRefresh).toHaveBeenCalled()
         expect(shown).toEqual(["Deleting Zero timed out here: it may still be finishing"])
         expect(leave).not.toHaveBeenCalled()
      } finally {
         vi.useRealTimers()
      }
   })

   it("a 404 reads as already gone, and leaves and re-reads as a landed delete does", async () => {
      const calls: string[] = []
      vi.stubGlobal(
         "fetch",
         vi.fn(async (url: string, init?: RequestInit) => {
            calls.push(`${init?.method} ${url}`)
            if (init?.method === "DELETE") return json(404, { error: "feed 0 not found" })
            return json(200, OVERVIEW)
         }),
      )
      setNotice((t) => calls.push(`notice ${t}`))
      const leave = vi.fn(() => calls.push("leave"))
      const p = confirmDelete("Delete feed Zero?", "/api/feeds/0", "Zero", leave)
      dialogs()[0].querySelector<HTMLButtonElement>("button.btn.danger")!.click()
      await expect(p).resolves.toBe(true)
      expect(calls).toEqual(["DELETE /api/feeds/0", "leave", "GET /api/overview", "notice Already gone: Zero"])
   })
})

describe("saveDialog", () => {
   it("writes errText into the box on a rejection and leaves the dialog open", async () => {
      const shown: string[] = []
      setNotice((t) => shown.push(t))
      const err = h("div", { class: "formerr" })
      const d = openDialog("feed-editor", err)
      const ok = await saveDialog(
         d,
         err,
         async () => {
            throw new ApiError("http", 409, "PUT /api/feeds/0: 409 store busy", "store busy")
         },
         "Saved",
         "feed Zero",
      )
      expect(ok).toBe(false)
      expect(err.textContent).toBe("the fetch loop holds the store lock — retry (store busy)")
      expect(d.open).toBe(true)
      expect(d.isConnected).toBe(true)
      expect(shown).toEqual([])
      closeDialog(d)
   })

   // The operator moved on while the Save was out (Escape, another section):
   // the form, and its error box with it, left the document, so the box alone
   // would say nothing anyone sees, while a success still notices.
   it("a failed Save whose form has gone is noticed, naming the item", async () => {
      const shown: string[] = []
      setNotice((t) => shown.push(t))
      const err = h("div", { class: "formerr" })
      const d = openDialog("feed-editor", err)
      let fail!: (e: unknown) => void
      const p = saveDialog(d, err, () => new Promise((_, reject) => (fail = reject)), "Saved", "feed Zero")
      closeDialog(d)
      fail(new ApiError("http", 409, "PUT /api/feeds/0: 409 store busy", "store busy"))
      await expect(p).resolves.toBe(false)
      expect(shown).toEqual(["Could not save feed Zero: the fetch loop holds the store lock — retry (store busy)"])
   })

   it("on success asks for a refresh, re-reads, closes and notices", async () => {
      vi.stubGlobal(
         "fetch",
         vi.fn(async () => json(200, OVERVIEW)),
      )
      const shown: string[] = []
      setNotice((t) => shown.push(t))
      const d = openDialog("feed-editor")
      const err = h("div")
      const doApi = vi.fn(async () => ({}))
      await expect(saveDialog(d, err, doApi, "Saved Zero", "feed Zero")).resolves.toBe(true)
      expect(doApi).toHaveBeenCalledTimes(1)
      expect(refresh.requestRefresh).toHaveBeenCalled()
      expect(d.isConnected).toBe(false)
      expect(err.textContent).toBe("")
      expect(shown).toEqual(["Saved Zero"])
   })

   it("saveDialog with a function closer calls it instead of closing a dialog", async () => {
      vi.stubGlobal(
         "fetch",
         vi.fn(async () => json(200, OVERVIEW)),
      )
      const shown: string[] = []
      setNotice((t) => shown.push(t))
      const leave = vi.fn()
      const err = document.body.appendChild(h("div"))
      const failed = await saveDialog(
         leave,
         err,
         async () => {
            throw new ApiError("http", 409, "PUT /api/feeds/0: 409 store busy", "store busy")
         },
         "Saved",
         "feed Zero",
      )
      expect(failed).toBe(false)
      expect(leave).not.toHaveBeenCalled()
      await expect(saveDialog(leave, err, async () => ({}), "Saved Zero", "feed Zero")).resolves.toBe(true)
      expect(leave).toHaveBeenCalledTimes(1)
      expect(dialogs()).toEqual([])
      expect(shown).toEqual(["Saved Zero"])
   })

   it("notice is a no-op until app.ts sets it", () => {
      setNotice(() => {})
      expect(() => notice.show("x")).not.toThrow()
   })
})

describe("dialogRow", () => {
   it("Cancel closes; Delete on the left closes only after a confirmed delete", async () => {
      const d = openDialog("x")
      const save = h("button", { class: "btn primary" }, "Save")
      let answer = false
      const row = dialogRow(d, save, async () => answer)
      d.append(row)
      const buttons = [...row.querySelectorAll("button")]
      expect(buttons.map((b) => b.textContent)).toEqual(["Delete", "Cancel", "Save"])
      expect(buttons[0].className).toBe("btn danger delete-left")
      buttons[0].click()
      await Promise.resolve()
      expect(d.open).toBe(true)
      answer = true
      buttons[0].click()
      await vi.waitFor(() => expect(d.isConnected).toBe(false))
      const e = openDialog("y")
      const row2 = dialogRow(e, save, null)
      expect([...row2.querySelectorAll("button")].map((b) => b.textContent)).toEqual(["Cancel", "Save"])
      row2.querySelector("button")!.click()
      expect(e.isConnected).toBe(false)
   })

   it("dialogRow's Cancel calls a function closer", async () => {
      const leave = vi.fn()
      const save = h("button", { class: "btn primary" }, "Save")
      let answer = false
      const row = dialogRow(leave, save, async () => answer)
      const [del, cancel] = [...row.querySelectorAll("button")]
      cancel.click()
      expect(leave).toHaveBeenCalledTimes(1)
      del.click()
      await Promise.resolve()
      expect(leave).toHaveBeenCalledTimes(1)
      answer = true
      del.click()
      await vi.waitFor(() => expect(leave).toHaveBeenCalledTimes(2))
   })

   // Every in-place editor hands its closer to both dialogRow and its
   // onDelete's confirmDelete (D206). confirmDelete leaves before
   // the settle; dialogRow must not leave again after it, a round trip later,
   // when the operator may be in another editor by then.
   it("Delete through dialogRow over confirmDelete calls a function closer exactly once", async () => {
      vi.stubGlobal(
         "fetch",
         vi.fn(async (url: string) => json(200, url === "/api/overview" ? OVERVIEW : {})),
      )
      const shown: string[] = []
      setNotice((t) => shown.push(t))
      const leave = vi.fn()
      const save = h("button", { class: "btn primary" }, "Save")
      // An onDelete that awaits before it confirms is the same Delete.
      const row = dialogRow(leave, save, async () => {
         await Promise.resolve()
         return confirmDelete("Delete feed Zero?", "/api/feeds/0", "Zero", leave)
      })
      row.querySelector<HTMLButtonElement>("button.delete-left")!.click()
      await vi.waitFor(() => expect(dialogs()).toHaveLength(1))
      dialogs()[0].querySelector<HTMLButtonElement>("button.btn.danger")!.click()
      await vi.waitFor(() => expect(shown).toEqual(["Deleted Zero"]))
      await new Promise((r) => setTimeout(r, 0))
      expect(leave).toHaveBeenCalledTimes(1)
   })

   it("a Cancel on the same closer during a Delete's settle still leaves, and the Delete adds no leave", async () => {
      let release: () => void = () => {}
      const held = new Promise<void>((r) => (release = r))
      vi.stubGlobal(
         "fetch",
         vi.fn(async (url: string) => {
            if (url === "/api/overview") await held
            return json(200, url === "/api/overview" ? OVERVIEW : {})
         }),
      )
      const shown: string[] = []
      setNotice((t) => shown.push(t))
      const leave = vi.fn()
      const save = h("button", { class: "btn primary" }, "Save")
      const first = dialogRow(leave, save, () => confirmDelete("Delete?", "/api/feeds/0", "Zero", leave))
      first.querySelector<HTMLButtonElement>("button.delete-left")!.click()
      dialogs()[0].querySelector<HTMLButtonElement>("button.btn.danger")!.click()
      await vi.waitFor(() => expect(leave).toHaveBeenCalledTimes(1))
      // The overview re-read is held: the operator opens another editor drawn
      // with the same closer and cancels it.
      const second = dialogRow(leave, save, null)
      second.querySelector<HTMLButtonElement>("button")!.click()
      expect(leave).toHaveBeenCalledTimes(2)
      release()
      await vi.waitFor(() => expect(shown).toEqual(["Deleted Zero"]))
      await new Promise((r) => setTimeout(r, 0))
      expect(leave).toHaveBeenCalledTimes(2)
   })
})

describe("form helpers", () => {
   it("dataTable nests thead/tbody and takes element headers as-is", () => {
      const th = h("th", {}, "custom")
      const t = dataTable(["A", th], [h("tr", {}, h("td", {}, "1"))])
      expect(t.querySelectorAll("thead th")).toHaveLength(2)
      expect(t.querySelectorAll("thead th")[1]).toBe(th)
      expect(t.querySelector("tbody td")!.textContent).toBe("1")
   })

   it("stepsEditor edits the array in place: input, + step, remove", () => {
      const steps = ["#sanitize"]
      const box = stepsEditor(steps, { emptyNote: "none" })
      const inp = box.querySelector<HTMLInputElement>(".step input")!
      inp.value = "#readable"
      inp.dispatchEvent(new Event("input"))
      expect(steps).toEqual(["#readable"])
      ;([...box.querySelectorAll("button")].find((b) => b.textContent === "+ step") as HTMLButtonElement).click()
      expect(steps).toEqual(["#readable", ""])
      expect(box.querySelectorAll(".step")).toHaveLength(2)
      box.querySelector<HTMLButtonElement>('button[aria-label="Remove step"]')!.click()
      expect(steps).toEqual([""])
      box.querySelector<HTMLButtonElement>('button[aria-label="Remove step"]')!.click()
      expect(steps).toEqual([])
      expect(box.querySelector(".foot .muted")!.textContent).toBe("none")
   })

   it("pipeTokens joins steps with arrows and tints built-ins; an empty pipe is an em dash", () => {
      expect(pipeTokens([]).textContent).toBe("—")
      const p = pipeTokens(["#sanitize", "my-cmd"])
      expect(p.className).toBe("pipe")
      expect([...p.children].map((c) => c.className)).toEqual(["tok builtin", "arrow", "tok"])
   })

   it("splitScopes splits on commas and whitespace, dropping empties", () => {
      expect(splitScopes(" tg, alerts  x ,")).toEqual(["tg", "alerts", "x"])
      expect(splitScopes("")).toEqual([])
   })

   it("appendRecipeOptions lists the recipes sorted, skipping default, marking the selected one", () => {
      const sel = h("select")
      appendRecipeOptions(sel, "tg", { tg: {}, default: {}, abc: {} })
      expect([...sel.options].map((o) => o.value)).toEqual(["abc", "tg"])
      expect(sel.value).toBe("tg")
   })
})

// The overrideChip cases of admin/ui.test.ts: the badge enumerates the same
// axes the editor folds behind Advanced ({ingest, pipe, secrets}).
describe("overrideChip", () => {
   const title = (f: Parameters<typeof overrideChip>[0]): string | null => {
      const out = overrideChip(f)
      return typeof out === "string" ? null : out.getAttribute("title")
   }

   it("renders nothing when the feed carries no feed-level override", () => {
      expect(overrideChip({})).toBe("")
      expect(overrideChip({ ingest: "", pipe: [], secrets: [] })).toBe("")
   })

   it("names each single axis in the tooltip", () => {
      expect(title({ ingest: "#feed" })).toBe("feed-level ingest override")
      expect(title({ pipe: ["#sanitize"] })).toBe("feed-level pipe override")
      expect(title({ secrets: ["tg"] })).toBe("feed-level secrets override")
   })

   it("joins every set axis in declaration order", () => {
      expect(title({ ingest: "#feed", pipe: ["#sanitize"], secrets: ["tg"] })).toBe(
         "feed-level ingest + pipe + secrets override",
      )
      expect(title({ pipe: ["#sanitize"], secrets: ["tg"] })).toBe("feed-level pipe + secrets override")
   })

   it("renders the shared chip element", () => {
      const out = overrideChip({ secrets: ["tg"] })
      expect(out).toBeInstanceOf(HTMLElement)
      const chip = out as HTMLElement
      expect(chip.tagName).toBe("SPAN")
      expect(chip.className).toBe("chip recipe")
      expect(chip.textContent).toBe("override")
   })
})

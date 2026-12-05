// settings/page.ts: the full-page Settings view (D206) — one
// dialog.srr-mdlg.srr-settings over the reader, its header, the section list
// in two captioned groups, the open section, and the moves between them: up a
// level (Escape, the browser's cancel, the phone's back arrow), another
// section, a sub-view, closing, each asking the open view's leave check. The
// shell is tested alone: ./sections is a set of fake sections that record what
// the shell asks of them, and ../split is a switch (a phone is isSplit()
// false). The real sections have their own tests (shortcuts.test.ts, …).

import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest"
import { shimDialog } from "../testkit/dialog"
import type { SectionCtx, SectionDef, SectionView } from "./types"

const split = vi.hoisted(() => {
   const listeners: Array<(on: boolean) => void> = []
   return {
      on: true,
      listeners,
      isSplit: vi.fn(() => split.on),
      onSplitChange: vi.fn((fn: (on: boolean) => void) => listeners.push(fn)),
   }
})
vi.mock("../split", () => ({ isSplit: split.isSplit, onSplitChange: split.onSplitChange }))

// Each mount is recorded: the host the shell gave, the ctx, every show(sub)
// and every dispose. The Configuration stand-in carries a leave check while
// `fake.guarded` is set; it answers with whatever `fake.answer` holds then.
const fake = vi.hoisted(() => {
   interface Mounted {
      id: string
      host: HTMLElement
      ctx: SectionCtx
      shown: Array<string | null>
      disposed: number
   }
   const mounts: Mounted[] = []
   const state = {
      mounts,
      guarded: false,
      answer: (): Promise<boolean> => Promise.resolve(true),
      asked: 0,
   }
   const def = (id: string, label: string, group: "device" | "server"): SectionDef =>
      ({
         id,
         label,
         group,
         subtitle: `${label} subtitle`,
         mount: (host: HTMLElement, ctx: SectionCtx): SectionView => {
            const m: Mounted = { id, host, ctx, shown: [], disposed: 0 }
            mounts.push(m)
            const view: SectionView = {
               show: (sub) => {
                  m.shown.push(sub)
                  host.textContent = `${id}:${sub ?? "top"}`
               },
               dispose: () => {
                  m.disposed++
               },
            }
            if (id === "config" && state.guarded)
               view.leaveCheck = () => {
                  state.asked++
                  return state.answer()
               }
            return view
         },
      }) as SectionDef
   const sections = [
      def("reading", "Reading", "device"),
      def("shortcuts", "Shortcuts", "device"),
      def("feeds", "Feeds", "server"),
      def("config", "Configuration", "server"),
   ]
   return { ...state, state, sections }
})
vi.mock("./sections", () => ({ SECTIONS: fake.sections }))

import { closeDialog } from "../dialog"
import { closeSettings, isSettingsOpen, openSettings, refreshStatus, setup } from "./page"

const hooks = { setShowRead: vi.fn(), setCategoryMode: vi.fn(), setMinTier: vi.fn() }
let statusN = 0
const status = vi.fn(() => {
   const box = document.createElement("div")
   box.className = "fake-status"
   box.textContent = `status ${++statusN}`
   return box
})

const key = (k: string): KeyboardEvent => new KeyboardEvent("keydown", { key: k, bubbles: true, cancelable: true })
const page = (): HTMLDialogElement | null => document.querySelector<HTMLDialogElement>("dialog.srr-settings")
const q = <T extends HTMLElement = HTMLElement>(sel: string): T => page()!.querySelector<T>(sel)!
const host = (): HTMLElement | null => page()?.querySelector<HTMLElement>("section.srr-settings-section") ?? null
const rows = (): HTMLButtonElement[] => [...page()!.querySelectorAll<HTMLButtonElement>(".srr-settings-row")]
const row = (label: string): HTMLButtonElement =>
   rows().find((r) => r.querySelector(".srr-settings-label")!.textContent === label)!
const mounted = (): (typeof fake.mounts)[number] => fake.state.mounts.at(-1)!
const flush = () => new Promise<void>((r) => setTimeout(r, 0))
// What the page shows: "list" (a phone's section list), or the open section
// and its sub-view as the fake drew it.
const where = (): string => {
   const nav = q(".srr-settings-nav")
   const main = q(".srr-settings-main")
   if (!main.hidden) return host()!.textContent!
   return nav.hidden ? "nothing" : "list"
}

// A leave check the test answers by hand.
function deferredAnswer(): { resolve: (ok: boolean) => void } {
   let resolve: (ok: boolean) => void = () => {}
   fake.state.answer = () => new Promise<boolean>((r) => (resolve = r))
   return { resolve: (ok) => resolve(ok) }
}

beforeAll(shimDialog)

beforeEach(() => {
   document.body.replaceChildren()
   fake.state.mounts.length = 0
   fake.state.guarded = false
   fake.state.answer = () => Promise.resolve(true)
   fake.state.asked = 0
   split.on = true
   statusN = 0
   vi.clearAllMocks()
   setup({ hooks, status })
})

afterEach(async () => {
   fake.state.answer = () => Promise.resolve(true)
   await closeSettings()
   for (const d of document.querySelectorAll("dialog")) closeDialog(d)
})

describe("the page", () => {
   it("opens a full-page dialog.srr-mdlg.srr-settings with the header, the two captioned groups and the open section", () => {
      openSettings("feeds")
      const d = page()!
      expect(d.matches("dialog.srr-mdlg.srr-settings[open]")).toBe(true)
      expect(d.getAttribute("aria-label")).toBe("Settings")
      expect(isSettingsOpen()).toBe(true)
      // The header: the desktop's way back, the title, the status readout.
      expect(q(".srr-settings-title").textContent).toBe("Settings")
      expect(q(".srr-settings-done").hidden).toBe(false)
      expect(q(".srr-settings-done").textContent).toBe("Back to reading")
      expect(q(".srr-settings-back").hidden).toBe(true)
      expect(q(".srr-settings-status").textContent).toBe("status 1")
      // The section list: two groups, each named by its caption.
      const groups = [...d.querySelectorAll<HTMLElement>(".srr-settings-group")]
      expect(groups.map((g) => g.querySelector(".srr-settings-caption")!.textContent)).toEqual([
         "This device",
         "Server, all devices",
      ])
      for (const g of groups) {
         const caption = g.querySelector(".srr-settings-caption")!
         expect(g.getAttribute("aria-labelledby")).toBe(caption.id)
      }
      expect(groups.map((g) => [...g.querySelectorAll(".srr-settings-label")].map((l) => l.textContent))).toEqual([
         ["Reading", "Shortcuts"],
         ["Feeds", "Configuration"],
      ])
      expect(row("Feeds").querySelector(".srr-settings-sub")!.textContent).toBe("Feeds subtitle")
      expect(row("Feeds").getAttribute("aria-current")).toBe("page")
      expect(row("Reading").hasAttribute("aria-current")).toBe(false)
      // The open section: the page's heading names the section's host.
      const heading = q(".srr-settings-heading")
      expect(heading.textContent).toBe("Feeds")
      expect(host()!.dataset.section).toBe("feeds")
      expect(host()!.getAttribute("aria-labelledby")).toBe(heading.id)
      expect(mounted()).toMatchObject({ id: "feeds", host: host(), shown: [null] })
      expect(mounted().ctx.hooks).toBe(hooks)
      expect(where()).toBe("feeds:top")
   })

   it("with no section opens Reading on a desktop and the section list on a phone", async () => {
      openSettings()
      expect(where()).toBe("reading:top")
      expect(q(".srr-settings-heading").textContent).toBe("Reading")
      await closeSettings()
      expect(isSettingsOpen()).toBe(false)
      split.on = false
      openSettings()
      expect(where()).toBe("list")
      expect(fake.state.mounts).toHaveLength(1) // the list mounts nothing
      expect(q(".srr-settings-back").hidden).toBe(false)
      expect(q(".srr-settings-done").hidden).toBe(true)
      // A phone's section shows alone, the list out of the way.
      row("Shortcuts").click()
      expect(where()).toBe("shortcuts:top")
      expect(q(".srr-settings-nav").hidden).toBe(true)
   })

   it("a phone section has a back arrow that goes up to the list, then closes", () => {
      split.on = false
      openSettings("feeds")
      const back = q<HTMLButtonElement>(".srr-settings-back")
      expect(back.getAttribute("aria-label")).toBe("Back")
      back.click()
      expect(where()).toBe("list")
      expect(mounted().disposed).toBe(1)
      expect(back.getAttribute("aria-label")).toBe("Back to reading")
      // Up to the list hands the focus to the section just left.
      expect(document.activeElement).toBe(row("Feeds"))
      back.click()
      expect(isSettingsOpen()).toBe(false)
      expect(page()).toBeNull()
   })

   it("Escape and the dialog's cancel go up one level: sub-view → section → (phone) list → closed", () => {
      split.on = false
      openSettings("feeds", "7")
      expect(where()).toBe("feeds:7")
      page()!.dispatchEvent(key("Escape"))
      expect(where()).toBe("feeds:top")
      expect(mounted().shown).toEqual(["7", null])
      const cancel = new Event("cancel", { cancelable: true })
      page()!.dispatchEvent(cancel)
      expect(cancel.defaultPrevented).toBe(true)
      expect(where()).toBe("list")
      page()!.dispatchEvent(key("Escape"))
      expect(isSettingsOpen()).toBe(false)
      // A desktop has no list level: from a section's top, up closes.
      split.on = true
      openSettings("feeds", "7")
      page()!.dispatchEvent(key("Escape"))
      expect(where()).toBe("feeds:top")
      page()!.dispatchEvent(key("Escape"))
      expect(isSettingsOpen()).toBe(false)
   })

   it("ctx.go(sub) calls the view's show(sub); ctx.open moves to another section and disposes the old view", () => {
      openSettings("feeds")
      const feeds = mounted()
      feeds.ctx.go("7")
      expect(feeds.shown).toEqual([null, "7"])
      expect(where()).toBe("feeds:7")
      feeds.ctx.go("7") // already there: nothing
      expect(feeds.shown).toEqual([null, "7"])
      feeds.ctx.go(null)
      expect(feeds.shown).toEqual([null, "7", null])
      feeds.ctx.open("reading")
      expect(feeds.disposed).toBe(1)
      expect(where()).toBe("reading:top")
      expect(q(".srr-settings-heading").textContent).toBe("Reading")
      expect(page()!.querySelectorAll("section.srr-settings-section")).toHaveLength(1)
      // A disposed view's ctx moves nothing.
      feeds.ctx.go("9")
      expect(where()).toBe("reading:top")
      // A row of the list is a move too; openSettings while open is one.
      row("Configuration").click()
      expect(where()).toBe("config:top")
      expect(row("Configuration").getAttribute("aria-current")).toBe("page")
      openSettings("feeds", "3")
      expect(where()).toBe("feeds:3")
      expect(page()!.querySelectorAll("dialog")).toHaveLength(0)
      expect(document.querySelectorAll("dialog.srr-settings")).toHaveLength(1)
   })

   // An in-place editor's Closer for the kit's forms (manage/kit.ts): it goes
   // to the section's top from the visit of the sub-view it was made for, and
   // moves nothing once that visit is over, however late a request's round
   // trip calls it.
   it("ctx.closer() leaves the sub-view it was made for; called late, it moves nothing", async () => {
      openSettings("feeds", "7")
      const feeds = mounted()
      const leave7 = feeds.ctx.closer()
      leave7()
      expect(where()).toBe("feeds:top")
      // A second call, the operator in another editor by then: nothing.
      feeds.ctx.go("8")
      leave7()
      expect(where()).toBe("feeds:8")
      // Made for 8, which the operator left and opened again: a new visit.
      const stale8 = feeds.ctx.closer()
      feeds.ctx.go(null)
      feeds.ctx.go("8")
      stale8()
      expect(where()).toBe("feeds:8")
      // Settings closed and opened again: the old section's closer is inert.
      const leave8 = feeds.ctx.closer()
      await closeSettings()
      openSettings("feeds", "8")
      leave8()
      expect(where()).toBe("feeds:8")
      // A leave check that keeps the editor leaves its closer usable.
      fake.state.guarded = true
      openSettings("config", "x")
      const leaveX = mounted().ctx.closer()
      fake.state.answer = () => Promise.resolve(false)
      leaveX()
      await flush()
      expect(where()).toBe("config:x")
      fake.state.answer = () => Promise.resolve(true)
      leaveX()
      await flush()
      expect(where()).toBe("config:top")
   })
})

describe("the leave check", () => {
   it("a leave check that answers false keeps the section and the sub-view; true lets the move go on", async () => {
      fake.state.guarded = true
      openSettings("config", "x")
      const config = mounted()
      const ask = deferredAnswer()
      row("Reading").click()
      expect(fake.state.asked).toBe(1)
      // The move waits for the answer; nothing else moves meanwhile.
      expect(where()).toBe("config:x")
      page()!.dispatchEvent(key("Escape"))
      expect(fake.state.asked).toBe(1)
      ask.resolve(false)
      await flush()
      expect(where()).toBe("config:x")
      expect(config.disposed).toBe(0)
      // Within the section too: a sub-view change asks.
      fake.state.answer = () => Promise.resolve(false)
      config.ctx.go(null)
      await flush()
      expect(fake.state.asked).toBe(2)
      expect(config.shown).toEqual(["x"])
      fake.state.answer = () => Promise.resolve(true)
      row("Reading").click()
      await flush()
      expect(config.disposed).toBe(1)
      expect(where()).toBe("reading:top")
   })

   it("closeSettings asks the leave check, disposes the view and resolves false when kept", async () => {
      fake.state.guarded = true
      openSettings("config")
      const config = mounted()
      fake.state.answer = () => Promise.resolve(false)
      await expect(closeSettings()).resolves.toBe(false)
      expect(isSettingsOpen()).toBe(true)
      expect(config.disposed).toBe(0)
      fake.state.answer = () => Promise.resolve(true)
      await expect(closeSettings()).resolves.toBe(true)
      expect(fake.state.asked).toBe(2)
      expect(config.disposed).toBe(1)
      expect(isSettingsOpen()).toBe(false)
      expect(page()).toBeNull()
      // Closed already: nothing to ask.
      await expect(closeSettings()).resolves.toBe(true)
      expect(fake.state.asked).toBe(2)
   })

   it("the browser closing the dialog with a refusing leave check re-shows it at the same section", async () => {
      fake.state.guarded = true
      fake.state.answer = () => Promise.resolve(false)
      openSettings("config", "x")
      const config = mounted()
      const d = page()!
      d.close() // a close the browser made on its own
      expect(d.open).toBe(true)
      expect(d.isConnected).toBe(true)
      expect(fake.state.asked).toBe(1)
      await flush()
      expect(isSettingsOpen()).toBe(true)
      expect(page()).toBe(d)
      expect(where()).toBe("config:x")
      expect(config.disposed).toBe(0)
      // A true answer closes it for good.
      fake.state.answer = () => Promise.resolve(true)
      d.close()
      await flush()
      expect(isSettingsOpen()).toBe(false)
      expect(page()).toBeNull()
      expect(config.disposed).toBe(1)
      // Without a leave check a browser close simply closes.
      openSettings("feeds")
      const feeds = mounted()
      page()!.close()
      expect(isSettingsOpen()).toBe(false)
      expect(page()).toBeNull()
      expect(feeds.disposed).toBe(1)
   })
})

describe("around the page", () => {
   it("focus goes back to the element focused before opening", async () => {
      const opener = document.createElement("button")
      document.body.append(opener)
      opener.focus()
      openSettings("feeds")
      row("Reading").focus()
      row("Reading").click()
      expect(document.activeElement).not.toBe(opener)
      await closeSettings()
      expect(document.activeElement).toBe(opener)
   })

   it("refreshStatus refills the header readout in place", () => {
      refreshStatus() // closed: nothing to refill
      expect(status).not.toHaveBeenCalled()
      openSettings()
      const readout = q(".srr-settings-status")
      expect(readout.textContent).toBe("status 1")
      refreshStatus()
      expect(q(".srr-settings-status")).toBe(readout)
      expect(readout.textContent).toBe("status 2")
      expect(readout.querySelectorAll(".fake-status")).toHaveLength(1)
   })

   it("follows the split breakpoint while open: a section stays; the list becomes Reading on a desktop", () => {
      split.on = false
      openSettings("feeds")
      const changed = (on: boolean) => {
         split.on = on
         for (const fn of split.listeners) fn(on)
      }
      changed(true)
      expect(where()).toBe("feeds:top")
      expect(q(".srr-settings-nav").hidden).toBe(false)
      expect(q(".srr-settings-back").hidden).toBe(true)
      changed(false)
      expect(where()).toBe("feeds:top")
      expect(q(".srr-settings-nav").hidden).toBe(true)
      q<HTMLButtonElement>(".srr-settings-back").click()
      expect(where()).toBe("list")
      changed(true)
      expect(where()).toBe("reading:top")
      expect(q(".srr-settings-done").hidden).toBe(false)
   })
})

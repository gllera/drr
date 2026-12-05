// settings/page.ts: the full-page Settings view (D206) — one
// dialog.srr-mdlg.srr-settings over the reader, its header, the section list
// in two captioned groups, the open section, and the moves between them: up a
// level (Escape, the browser's cancel, the phone's back arrow), another
// section, a sub-view, closing, each asking the open view's leave check, and
// the history entries those moves write (the addresses, Back and Forward). The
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
      // A sub-view that is an action: shown, it settles at the section's top.
      settleOn: null as string | null,
      // Every show places the focus itself, on a button of its own.
      focusShow: false,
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
                  if (sub !== null && sub === state.settleOn) ctx.settle(null)
                  if (state.focusShow) {
                     const b = document.createElement("button")
                     b.className = "fake-focus"
                     host.append(b)
                     b.focus()
                  }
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

import { closeDialog, openDialog } from "../dialog"
import {
   closeSettings,
   isReaderReturn,
   isSettingsEntry,
   isSettingsOpen,
   leaveSettings,
   openSettings,
   refreshStatus,
   setup,
   showAddress,
} from "./page"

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
// jsdom steps through history in a task of its own, as a browser does: these
// resolve once the popstate that step fires has been handled.
const popped = () =>
   new Promise<void>((r) => window.addEventListener("popstate", () => void flush().then(r), { once: true }))
const back = async () => {
   const done = popped()
   history.back()
   await done
}
const forward = async () => {
   const done = popped()
   history.forward()
   await done
}
// The depth Settings wrote into the entry on screen (null: not one of its own).
const depth = (): unknown => (history.state as { srrSettings?: unknown } | null)?.srrSettings ?? null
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
   fake.state.settleOn = null
   fake.state.focusShow = false
   split.on = true
   statusN = 0
   vi.clearAllMocks()
   setup({ hooks, status })
   // The reader's entry, beneath whatever Settings pushes.
   history.replaceState(null, "", "#12")
})

afterEach(async () => {
   fake.state.answer = () => Promise.resolve(true)
   await closeSettings()
   for (const d of document.querySelectorAll("dialog")) closeDialog(d)
   vi.restoreAllMocks()
   // A close steps back through history in a task of its own: let it land
   // before the next case writes its reader entry.
   await flush()
   await flush()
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

   // A control inside the section that starts a move goes with the view it
   // leaves: on a desktop too, the heading takes the focus, which would
   // otherwise fall to <body> (D206).
   it("on a desktop, a move started inside the section hands the focus to the heading", async () => {
      openSettings("reading")
      const heading = q(".srr-settings-heading")
      const inside = (act: () => void): HTMLButtonElement => {
         const b = document.createElement("button")
         b.addEventListener("click", act)
         host()!.append(b)
         b.focus()
         return b
      }
      // Reading's "Categories" link, Feeds' "Fetch all…": another section.
      inside(() => mounted().ctx.open("feeds")).click()
      expect(where()).toBe("feeds:top")
      expect(document.activeElement).toBe(heading)
      // A row that opens a sub-view the section draws in its stead.
      inside(() => mounted().ctx.go("7")).click()
      expect(where()).toBe("feeds:7")
      expect(document.activeElement).toBe(heading)
      // Back and Forward from a field inside the section.
      inside(() => {})
      await back()
      expect(where()).toBe("feeds:top")
      expect(document.activeElement).toBe(heading)
      inside(() => {})
      await back()
      expect(where()).toBe("reading:top")
      expect(document.activeElement).toBe(heading)
      // A section row keeps the focus it has.
      row("Feeds").focus()
      row("Feeds").click()
      expect(document.activeElement).toBe(row("Feeds"))
   })

   it("a focus the section placed itself, or a dialog stacked over the page holds, stays where it is", () => {
      openSettings("reading")
      fake.state.focusShow = true
      row("Feeds").click()
      expect(document.activeElement).toBe(host()!.querySelector(".fake-focus"))
      fake.state.focusShow = false
      const over = openDialog("srr-mdlg confirm", [document.createElement("button")])
      const ok = over.querySelector("button")!
      ok.focus()
      mounted().ctx.go("7")
      expect(where()).toBe("feeds:7")
      expect(document.activeElement).toBe(ok)
      closeDialog(over)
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

// Addresses and history (D206): route.ts's `#settings[/<section>
// [/<sub>]]`. Each entry the page writes carries its depth above the reader's
// entry ({srrSettings: n}).
describe("addresses and history", () => {
   it("opening pushes #settings/<section>; a section or sub move pushes one more entry", () => {
      const push = vi.spyOn(history, "pushState")
      openSettings("feeds")
      expect(location.hash).toBe("#settings/feeds")
      expect(depth()).toBe(1)
      mounted().ctx.go("7")
      expect(location.hash).toBe("#settings/feeds/7")
      expect(depth()).toBe(2)
      mounted().ctx.go("7") // already there: no entry
      row("Configuration").click()
      expect(location.hash).toBe("#settings/config")
      mounted().ctx.open("feeds", "tag:news")
      expect(location.hash).toBe("#settings/feeds/tag%3Anews")
      expect(depth()).toBe(4)
      expect(push).toHaveBeenCalledTimes(4)
      expect(isSettingsEntry(history.state)).toBe(true)
      expect(isSettingsEntry(null)).toBe(false)
   })

   it("with no section: a desktop's Reading, a phone's list at #settings, one entry either way", async () => {
      const push = vi.spyOn(history, "pushState")
      openSettings()
      expect(where()).toBe("reading:top")
      expect(location.hash).toBe("#settings/reading")
      await closeSettings()
      await popped()
      split.on = false
      openSettings()
      expect(where()).toBe("list")
      expect(location.hash).toBe("#settings")
      expect(push).toHaveBeenCalledTimes(2)
   })

   it("Back (popstate) moves to the popped address without pushing", async () => {
      openSettings("feeds")
      mounted().ctx.go("7")
      const feeds = mounted()
      const leave7 = feeds.ctx.closer()
      row("Configuration").click()
      const push = vi.spyOn(history, "pushState")
      const replace = vi.spyOn(history, "replaceState")
      await back()
      expect(where()).toBe("feeds:7")
      expect(location.hash).toBe("#settings/feeds/7")
      expect(fake.state.mounts.at(-1)!.shown).toEqual(["7"])
      await back()
      expect(where()).toBe("feeds:top")
      await forward()
      expect(where()).toBe("feeds:7")
      expect(push).not.toHaveBeenCalled()
      expect(replace).not.toHaveBeenCalled()
      // A Back that redraws a place is a new visit: a closer made in an
      // earlier one moves nothing.
      leave7()
      expect(where()).toBe("feeds:7")
      // A phone's Back from a section to the list hands the focus to its row.
      split.on = false
      await closeSettings()
      await popped()
      openSettings()
      row("Shortcuts").click()
      await back()
      expect(where()).toBe("list")
      expect(document.activeElement).toBe(row("Shortcuts"))
   })

   it("Back past the first entry closes Settings and does not route", async () => {
      openSettings("feeds")
      const feeds = mounted()
      const push = vi.spyOn(history, "pushState")
      const replace = vi.spyOn(history, "replaceState")
      await back()
      expect(isSettingsOpen()).toBe(false)
      expect(page()).toBeNull()
      expect(feeds.disposed).toBe(1)
      // The reader's entry, as it was: nothing written over it, no step taken.
      expect(location.hash).toBe("#12")
      expect(history.state).toBeNull()
      expect(push).not.toHaveBeenCalled()
      expect(replace).not.toHaveBeenCalled()
      await flush()
      expect(location.hash).toBe("#12")
   })

   it("Back to reading goes back past every entry this visit pushed", async () => {
      openSettings("feeds")
      mounted().ctx.go("7")
      row("Configuration").click()
      await back() // Back within Settings: two entries below, one ahead
      expect(where()).toBe("feeds:7")
      q<HTMLButtonElement>(".srr-settings-done").click()
      expect(isSettingsOpen()).toBe(false)
      await popped()
      expect(location.hash).toBe("#12")
      expect(history.state).toBeNull()
      // Escape from a desktop section's top does the same.
      openSettings("feeds")
      row("Configuration").click()
      page()!.dispatchEvent(key("Escape"))
      expect(isSettingsOpen()).toBe(false)
      await popped()
      expect(location.hash).toBe("#12")
      // So does the arrow at a phone's list, and a browser close.
      split.on = false
      openSettings()
      row("Feeds").click()
      q<HTMLButtonElement>(".srr-settings-back").click() // up to the list: a Back
      await popped()
      expect(where()).toBe("list")
      q<HTMLButtonElement>(".srr-settings-back").click()
      await popped()
      expect(location.hash).toBe("#12")
      openSettings("feeds")
      page()!.close()
      await popped()
      expect(location.hash).toBe("#12")
   })

   it("up (Escape, an editor's closer) steps back onto the entry below when that is where it goes, else replaces this one", async () => {
      openSettings("feeds")
      mounted().ctx.go("7")
      const push = vi.spyOn(history, "pushState")
      page()!.dispatchEvent(key("Escape"))
      expect(where()).toBe("feeds:top") // at once; the step back follows
      await popped()
      expect(location.hash).toBe("#settings/feeds")
      expect(depth()).toBe(1)
      mounted().ctx.go("8")
      const leave8 = mounted().ctx.closer()
      leave8() // a Save or a Cancel: back to the list, as Escape
      expect(where()).toBe("feeds:top")
      await popped()
      expect(depth()).toBe(1)
      // Opened straight at an editor there is nothing below to step back to:
      // up rewrites the entry, so Back still leaves Settings next.
      await closeSettings()
      await popped()
      openSettings("feeds", "9")
      page()!.dispatchEvent(key("Escape"))
      expect(location.hash).toBe("#settings/feeds")
      expect(depth()).toBe(1)
      expect(push).toHaveBeenCalledTimes(2) // feeds/8, then feeds/9
      await back()
      expect(isSettingsOpen()).toBe(false)
   })

   it("a move made while the page's own step back is in flight waits for it, so history ends where the page is", async () => {
      openSettings("feeds")
      mounted().ctx.go("7")
      // A Cancel, then at once another editor: its push waits for the step
      // back to land (it would land after the push, or a browser drops it).
      mounted().ctx.closer()()
      mounted().ctx.go("8")
      expect(where()).toBe("feeds:8")
      await popped()
      await flush()
      expect(location.hash).toBe("#settings/feeds/8")
      expect(depth()).toBe(2)
      expect(where()).toBe("feeds:8")
      await back()
      expect(where()).toBe("feeds:top")
      expect(location.hash).toBe("#settings/feeds")
      expect(depth()).toBe(1)
      // Done, then Settings again at once: the reopening's push waits for the
      // close's step back to the reader's entry.
      await closeSettings()
      openSettings("config")
      await popped()
      await flush()
      expect(isSettingsOpen()).toBe(true)
      expect(where()).toBe("config:top")
      expect(location.hash).toBe("#settings/config")
      expect(depth()).toBe(1)
      await back()
      expect(isSettingsOpen()).toBe(false)
      expect(location.hash).toBe("#12")
   })

   it("opening remembers the reader's hash: the close's return to it is the reader's own (isReaderReturn), whatever srr-hash holds", async () => {
      localStorage.setItem("srr-hash", "#99") // another tab's
      openSettings("feeds")
      await closeSettings()
      await popped()
      expect(location.hash).toBe("#12")
      expect(isReaderReturn("#12")).toBe(true)
      expect(isReaderReturn("#12")).toBe(false) // once per close
      openSettings("feeds")
      await closeSettings()
      await popped()
      expect(isReaderReturn("#99")).toBe(false)
      // Back past the first entry: the same hash.
      openSettings("config")
      await back()
      expect(isSettingsOpen()).toBe(false)
      expect(isReaderReturn("#12")).toBe(true)
      // Done, then Settings again before the step lands: the URL holds the
      // old address still, and the new visit keeps the first one's hash.
      openSettings("feeds")
      await closeSettings()
      openSettings("config")
      await popped()
      await flush()
      expect(location.hash).toBe("#settings/config")
      await closeSettings()
      await popped()
      expect(isReaderReturn("#12")).toBe(true)
      // An entry the page takes over (a typed address): the hash app.ts names.
      history.pushState(null, "", "#settings/feeds")
      showAddress({ section: "feeds", sub: null }, "#12")
      await closeSettings()
      await popped()
      expect(location.hash).toBe("#12")
      expect(isReaderReturn("#12")).toBe(true)
   })

   it("a close whose step back finds no entry (a depth the entry's state overstates) rewrites the entry to the reader's hash", async () => {
      history.replaceState({ srrSettings: 40 }, "", "#settings/feeds")
      showAddress({ section: "feeds", sub: null }, "#7")
      expect(isSettingsOpen()).toBe(true)
      await closeSettings()
      await flush()
      expect(location.hash).toBe("#settings/feeds") // go(-40) went nowhere
      await new Promise((r) => setTimeout(r, 1100))
      expect(location.hash).toBe("#7")
      expect(history.state).toBeNull()
      expect(isReaderReturn("#7")).toBe(false) // no hashchange comes for it
      // The writes after the step go: Settings opens again over the reader.
      openSettings("config")
      expect(location.hash).toBe("#settings/config")
      expect(depth()).toBe(1)
   })

   it("ctx.settle rewrites the entry on screen to another sub-view with no move: no show, no new entry, and Back or Forward never shows the action again", async () => {
      fake.state.settleOn = "act"
      openSettings("feeds")
      const feeds = mounted()
      const push = vi.spyOn(history, "pushState")
      // An action address from another section: one entry, settled at once.
      feeds.ctx.open("config", "act")
      const config = mounted()
      expect(config.shown).toEqual(["act"])
      expect(location.hash).toBe("#settings/config")
      expect(depth()).toBe(2)
      expect(push).toHaveBeenCalledTimes(1)
      expect(where()).toBe("config:act") // drawn as it was
      // The page is at the top now: going there is no move.
      config.ctx.go(null)
      expect(config.shown).toEqual(["act"])
      await back()
      expect(where()).toBe("feeds:top")
      await forward()
      expect(location.hash).toBe("#settings/config")
      expect(mounted().shown).toEqual([null])
      // Within the section: the action's entry is rewritten, not added to.
      mounted().ctx.go("act")
      expect(location.hash).toBe("#settings/config")
      expect(depth()).toBe(3)
      // A section gone settles nothing.
      const gone = mounted()
      gone.ctx.go("x")
      row("Feeds").click()
      gone.ctx.settle("y")
      expect(location.hash).toBe("#settings/feeds")
   })

   it("a popstate away from a refusing leave check re-pushes the address", async () => {
      fake.state.guarded = true
      openSettings("feeds")
      row("Configuration").click()
      const config = mounted()
      const ask = deferredAnswer()
      await back()
      expect(fake.state.asked).toBe(1)
      expect(where()).toBe("config:top") // waiting for the answer
      ask.resolve(false)
      await flush()
      expect(where()).toBe("config:top")
      expect(config.disposed).toBe(0)
      expect(location.hash).toBe("#settings/config")
      expect(depth()).toBe(2)
      // A true answer lets the next Back go on.
      fake.state.answer = () => Promise.resolve(true)
      await back()
      await flush()
      expect(where()).toBe("feeds:top")
      expect(config.disposed).toBe(1)
      // Past the first entry too: a refusal keeps Settings, its address pushed
      // back over the reader's entry.
      await closeSettings()
      await popped()
      openSettings("config")
      fake.state.answer = () => Promise.resolve(false)
      await back()
      await flush()
      expect(isSettingsOpen()).toBe(true)
      expect(location.hash).toBe("#settings/config")
      expect(depth()).toBe(1)
   })

   // app.ts's hashchange: a settings address the URL took without the page (a
   // reload, a bookmark, the address bar, Forward into an earlier visit) and a
   // reader hash it left Settings for.
   it("showAddress takes the entry the URL holds; leaveSettings closes where the URL already is", async () => {
      // Closed, on an entry another visit wrote (a reload): its depth is kept.
      history.replaceState({ srrSettings: 2 }, "", "#settings/feeds/7")
      const push = vi.spyOn(history, "pushState")
      showAddress({ section: "feeds", sub: "7" })
      expect(where()).toBe("feeds:7")
      expect(depth()).toBe(2)
      // Open, on an address typed over it: the entry becomes the page's, one up.
      history.pushState(null, "", "#settings/config")
      showAddress({ section: "config", sub: null })
      expect(where()).toBe("config:top")
      expect(depth()).toBe(3)
      expect(push).toHaveBeenCalledTimes(1) // the test's own
      // A reader hash: closed with no step through history.
      history.pushState(null, "", "#5")
      const go = vi.spyOn(history, "go")
      await expect(leaveSettings()).resolves.toBe(true)
      expect(isSettingsOpen()).toBe(false)
      expect(go).not.toHaveBeenCalled()
      expect(location.hash).toBe("#5")
      // Closed, on a typed address: opens on it as the first entry.
      history.pushState(null, "", "#settings")
      showAddress({ section: null, sub: null })
      expect(where()).toBe("reading:top") // a desktop's #settings
      expect(location.hash).toBe("#settings")
      expect(depth()).toBe(1)
   })
})

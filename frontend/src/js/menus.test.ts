import { afterEach, describe, it, expect, vi, beforeEach } from "vitest"

// menus.ts's own logic: the mark menu on the reader's next pill and the
// settings menu's rows (step-5 design §7.4, §8.2), driven through the REAL
// dropdown (bindPressMenu → showContextMenu builds the menu in the DOM). The
// app-level wiring (which anchor, which surface) is app.test.ts's.

// What nav.markLaneRead hands back (readstate.MarkLaneHandle).
const handle = vi.hoisted(() => ({ flipped: 3, undo: vi.fn(async () => true) }))
const nav = vi.hoisted(() => ({
   canMarkLaneRead: vi.fn(() => true),
   markLaneRead: vi.fn((): typeof handle | null => handle),
   markCurrentUnread: vi.fn(),
   currentChron: vi.fn(() => 7),
}))
vi.mock("./nav", () => nav)

// The settings menu's status footer is picker.renderStatus's (picker.test.ts),
// and its anchor the ··· button (.srr-settings) — els.ts resolves it at module
// load, so it is stood in for here.
vi.mock("./picker", () => ({ renderStatus: vi.fn() }))
vi.mock("./els", () => ({ el: { settings: document.createElement("button") } }))
// The Settings page is its own module's (settings/page.test.ts,
// D206); the menu only opens it.
vi.mock("./settings/page", () => ({ openSettings: vi.fn() }))

import * as menus from "./menus"
import { UNDO_LOST } from "./readstate"
import * as settings from "./settings/page"

const showSnackbar = vi.fn<(text: string, action?: { label: string; run: () => void }) => void>()
const hideSnackbar = vi.fn()
const showError = vi.fn()

// The real menu: a contextmenu on the bound anchor opens it; its rows are
// buttons named by their label.
const anchor = () => document.querySelector<HTMLButtonElement>(".anchor")!
const openMarkMenu = () => {
   const e = new MouseEvent("contextmenu", { bubbles: true, cancelable: true })
   anchor().dispatchEvent(e)
   return e
}
const rows = () => [...document.querySelectorAll<HTMLButtonElement>(".srr-ctxmenu-item")].map((b) => b.textContent)
const row = (label: string) =>
   [...document.querySelectorAll<HTMLButtonElement>(".srr-ctxmenu-item")].find((b) => b.textContent === label)!

beforeEach(() => {
   vi.clearAllMocks()
   document.body.innerHTML = `<button class="anchor"></button>`
   nav.canMarkLaneRead.mockReturnValue(true)
   nav.markLaneRead.mockReturnValue(handle)
   nav.currentChron.mockReturnValue(7)
   menus.setup({ showError, showSnackbar, hideSnackbar })
   menus.bindMarkMenu(anchor())
})
afterEach(() => {
   document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }))
})

describe("the mark menu (spec §5.2, design §7.4)", () => {
   it("offers mark all read and mark unread on an ordered lane with an article open", () => {
      expect(openMarkMenu().defaultPrevented).toBe(true)
      expect(rows()).toEqual(["Mark all read", "Mark unread"])
   })

   it("offers no mark all read where nav offers none (★ Saved, search, nothing shown yet)", () => {
      nav.canMarkLaneRead.mockReturnValue(false)
      openMarkMenu()
      expect(rows()).toEqual(["Mark unread"])
   })

   it("offers no mark unread without an article, and falls through to the browser's menu with nothing to offer", () => {
      nav.currentChron.mockReturnValue(-1)
      openMarkMenu()
      expect(rows()).toEqual(["Mark all read"])
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }))
      nav.canMarkLaneRead.mockReturnValue(false)
      expect(openMarkMenu().defaultPrevented).toBe(false)
   })

   it("mark unread marks the article on screen, and only it", () => {
      openMarkMenu()
      row("Mark unread").click()
      expect(nav.markCurrentUnread).toHaveBeenCalledTimes(1)
      expect(nav.markLaneRead).not.toHaveBeenCalled()
      expect(showSnackbar).not.toHaveBeenCalled()
   })

   it("mark all read says so with an Undo that hides the snackbar and undoes the op (RDR-13)", () => {
      openMarkMenu()
      row("Mark all read").click()
      expect(nav.markLaneRead).toHaveBeenCalledTimes(1)
      expect(showSnackbar).toHaveBeenCalledWith("Marked as read", { label: "Undo", run: expect.any(Function) })
      showSnackbar.mock.calls[0][1]!.run()
      expect(hideSnackbar).toHaveBeenCalledTimes(1)
      expect(handle.undo).toHaveBeenCalledTimes(1)
   })

   it("says so when the undo may not have restored everything (D230)", async () => {
      openMarkMenu()
      row("Mark all read").click()
      showSnackbar.mock.calls[0][1]!.run()
      await vi.waitFor(() => expect(handle.undo).toHaveBeenCalledTimes(1))
      await Promise.resolve()
      expect(showSnackbar).toHaveBeenCalledTimes(1) // a whole undo: nothing more to say
      handle.undo.mockResolvedValueOnce(false) // an attempt of the op lost its answer
      openMarkMenu()
      row("Mark all read").click()
      showSnackbar.mock.calls[1][1]!.run()
      await vi.waitFor(() => expect(showSnackbar).toHaveBeenCalledTimes(3))
      expect(showSnackbar).toHaveBeenLastCalledWith(UNDO_LOST)
   })

   it("a mark all read nav declines offers no undo", () => {
      nav.markLaneRead.mockReturnValue(null)
      openMarkMenu()
      row("Mark all read").click()
      expect(showSnackbar).not.toHaveBeenCalled()
   })
})

describe("the settings menu's mark all read", () => {
   const openSettings = () => menus.openSettingsMenu()

   // drr has one store and no sync endpoint (spec §2.5), and search is the
   // server's (spec §4.3): no Stores…, no Sync…, and search is never disabled.
   // Every setting is Settings' (D206): the menu holds this
   // lane's two acts and the way there.
   it("lists search, mark all read and Settings… — no Stores, no Sync, no other door", () => {
      openSettings()
      expect(rows()).toEqual(["Search articles…", "Mark all as read", "Settings…"])
      expect(row("Search articles…").disabled).toBe(false)
   })

   // Two groups by scope — this lane, then Settings — read as one rule
   // between them.
   it("draws one rule, between the lane's acts and Settings…", () => {
      openSettings()
      const menu = document.querySelector(".srr-ctxmenu")!
      const seq = [...menu.children]
         .filter((n) => n.classList.contains("srr-ctxmenu-item") || n.classList.contains("srr-ctxmenu-sep"))
         .map((n) => (n.classList.contains("srr-ctxmenu-sep") ? "—" : n.textContent))
      expect(seq).toEqual(["Search articles…", "Mark all as read", "—", "Settings…"])
      expect(menu.querySelectorAll('[role="separator"]')).toHaveLength(1)
   })

   it("the menu ends with a rule and Settings…, which opens Settings", () => {
      openSettings()
      const menu = document.querySelector(".srr-ctxmenu")!
      const items = [...menu.children].filter(
         (n) => n.classList.contains("srr-ctxmenu-item") || n.classList.contains("srr-ctxmenu-sep"),
      )
      expect(items.at(-2)!.classList.contains("srr-ctxmenu-sep")).toBe(true)
      expect(items.at(-1)!.textContent).toBe("Settings…")
      row("Settings…").click()
      expect(settings.openSettings).toHaveBeenCalledTimes(1)
      expect(settings.openSettings).toHaveBeenCalledWith()
   })

   it("is the same act behind the same gate", () => {
      openSettings()
      row("Mark all as read").click()
      expect(nav.markLaneRead).toHaveBeenCalledTimes(1)
      expect(showSnackbar).toHaveBeenCalledWith("Marked as read", expect.anything())
   })

   it("is absent where nav offers nothing to mark", () => {
      nav.canMarkLaneRead.mockReturnValue(false)
      openSettings()
      expect(rows()).not.toContain("Mark all as read")
   })
})

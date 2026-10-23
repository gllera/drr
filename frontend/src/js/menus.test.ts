import { afterEach, describe, it, expect, vi, beforeEach } from "vitest"

// menus.ts's own logic: the mark menu on the reader's next pill and the
// settings menu's rows (step-5 design §7.4, §8.2), driven through the REAL
// dropdown (bindPressMenu → showContextMenu builds the menu in the DOM). The
// app-level wiring (which anchor, which surface) is app.test.ts's.

// What nav.markLaneRead hands back (readstate.MarkLaneHandle).
const handle = vi.hoisted(() => ({ flipped: 3, undo: vi.fn() }))
const nav = vi.hoisted(() => ({
   canMarkLaneRead: vi.fn(() => true),
   markLaneRead: vi.fn((): typeof handle | null => handle),
   markCurrentUnread: vi.fn(),
   currentChron: vi.fn(() => 7),
   isCategoryMode: vi.fn(() => false),
   setCategoryMode: vi.fn<(on: boolean) => void>(),
}))
vi.mock("./nav", () => nav)

// The settings menu's status footer is picker.renderStatus's (picker.test.ts),
// and its anchor the ··· button (.srr-settings) — els.ts resolves it at module
// load, so it is stood in for here. "Manage feeds…" opens the picker; what
// Manage mode does is the picker's own (picker.test.ts).
vi.mock("./picker", () => ({ renderStatus: vi.fn(), openManage: vi.fn() }))
vi.mock("./els", () => ({ el: { settings: document.createElement("button") } }))
// The two management dialogs are their own modules' (manage/*.test.ts); the
// menu only names them.
vi.mock("./manage/recipes", () => ({ showRecipesDialog: vi.fn(async () => {}) }))
vi.mock("./manage/categories", () => ({ showCategoriesDialog: vi.fn(async () => {}) }))
vi.mock("./manage/maintenance", () => ({ showMaintenanceDialog: vi.fn(async () => {}) }))

import * as menus from "./menus"
import * as picker from "./picker"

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
   it("lists search, mark all read and the dialogs — no Stores, no Sync", () => {
      openSettings()
      expect(rows()).toEqual([
         "Search articles…",
         "Mark all as read",
         "Reading…",
         "Image proxy…",
         "Categories instead of tags",
         "Manage feeds…",
         "Recipes…",
         "Categories…",
         "Maintenance…",
         "Shortcuts and gestures…",
      ])
      expect(row("Search articles…").disabled).toBe(false)
   })

   // Four groups by scope — this lane / this device / the server / help — read
   // as three rules between them, each after the group's last row.
   it("draws a rule between the lane, device, server and help groups", () => {
      openSettings()
      const menu = document.querySelector(".srr-ctxmenu")!
      const seq = [...menu.children]
         .filter((n) => n.classList.contains("srr-ctxmenu-item") || n.classList.contains("srr-ctxmenu-sep"))
         .map((n) => (n.classList.contains("srr-ctxmenu-sep") ? "—" : n.textContent))
      expect(seq).toEqual([
         "Search articles…",
         "Mark all as read",
         "—",
         "Reading…",
         "Image proxy…",
         "Categories instead of tags",
         "—",
         "Manage feeds…",
         "Recipes…",
         "Categories…",
         "Maintenance…",
         "—",
         "Shortcuts and gestures…",
      ])
      expect(menu.querySelectorAll('[role="separator"]')).toHaveLength(3)
   })

   // The per-device setting (design §6.3): a checked row after "Image proxy…",
   // read fresh on every open, whose click flips the mode through nav.
   it("'Categories instead of tags' is a checked row that flips the mode", () => {
      openSettings()
      let r = row("Categories instead of tags")
      expect([r.getAttribute("role"), r.getAttribute("aria-checked")]).toEqual(["menuitemcheckbox", "false"])
      r.click()
      expect(nav.setCategoryMode).toHaveBeenCalledExactlyOnceWith(true)
      nav.isCategoryMode.mockReturnValue(true)
      openSettings()
      r = row("Categories instead of tags")
      expect(r.getAttribute("aria-checked")).toBe("true")
      r.click()
      expect(nav.setCategoryMode).toHaveBeenLastCalledWith(false)
   })

   it("'Manage feeds…' opens the picker in Manage mode", () => {
      openSettings()
      row("Manage feeds…").click()
      expect(picker.openManage).toHaveBeenCalledTimes(1)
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

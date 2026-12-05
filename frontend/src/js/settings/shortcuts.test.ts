// settings/shortcuts.ts: the Shortcuts section (D206) — the
// shortcuts and gestures listing the `?` key used to open as a card
// (dropdown.ts's shortcutsContent), read-only, in the Settings page.

import { describe, expect, it, vi } from "vitest"
import { mount } from "./shortcuts"
import type { SectionCtx } from "./types"

const ctx: SectionCtx = {
   hooks: { setShowRead: vi.fn(), setCategoryMode: vi.fn(), setMinTier: vi.fn() },
   go: vi.fn(),
   open: vi.fn(),
}

describe("the Shortcuts section", () => {
   it("mounts the shortcuts content and has no leave check", () => {
      const host = document.createElement("section")
      const view = mount(host, ctx)
      expect(view.leaveCheck).toBeUndefined()
      view.show(null)
      const groups = [...host.querySelectorAll(".srr-keys-group-title")].map((t) => t.textContent)
      expect(groups).toEqual(["Anywhere", "List", "Reader", "Desktop", "Touch"])
      const anywhere = host.querySelector(".srr-keys-rows")!
      expect(anywhere.querySelector("dt")!.textContent).toBe("/")
      expect(anywhere.querySelector("dd")!.textContent).toBe("Search titles")
      // A page has its own way out: the card's Close does not come along.
      expect(host.querySelector(".srr-keys-close")).toBeNull()
      expect(host.querySelector("button")).toBeNull()
      // Shown again (a move within Settings), it is drawn once.
      view.show(null)
      expect(host.querySelectorAll(".srr-keys-group")).toHaveLength(5)
      view.dispose()
      expect(ctx.go).not.toHaveBeenCalled()
      expect(ctx.open).not.toHaveBeenCalled()
   })
})

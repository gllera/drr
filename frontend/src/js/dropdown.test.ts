import { describe, it, expect, vi, beforeEach, afterEach } from "vitest"

// dropdown.ts owns the bodies Settings › Reading and Settings › Shortcuts draw
// (the image-proxy editor, the reading preferences' fieldsets, the shortcuts
// listing; D206: the sections themselves are settings/*.test.ts's)
// plus the anchored context menu (showContextMenu, the card behind both the
// mark menu and the ··· settings menu: checked toggle rows, disabled rows, and
// an optional status footer). The filter-picker rendering lives in picker.ts
// (covered in picker.test.ts). These tests draw each body, or open each menu,
// directly and exercise its behavior.
import { getImgProxy, setImgProxy } from "./sanitize"

type Dropdown = typeof import("./dropdown")

// A stand-in opener (the ··· button, in production) so the focus-restore
// tests have something to return focus to. The menus and the bodies are built
// per open: nothing else needs to be in the page.
const OPENER = `<button class="srr-opener"></button>`

function key(el: HTMLElement, k: string, shiftKey = false): void {
   el.dispatchEvent(new KeyboardEvent("keydown", { key: k, shiftKey, bubbles: true, cancelable: true }))
}

// The image proxy's editor, as Settings › Reading's Media group draws it: the
// page stays, so a commit re-seeds the field and shows Disable only while a
// proxy is set, over the same two buttons (D206).
describe("the image-proxy editor (imgProxyBody)", () => {
   let dropdown: Dropdown
   const $input = () => document.querySelector<HTMLInputElement>(".srr-imgproxy-input")!
   const $btn = (cls: string) => document.querySelector<HTMLButtonElement>(cls)
   const $error = () => document.querySelector<HTMLElement>(".srr-imgproxy-error")!
   const draw = () => document.body.replaceChildren(dropdown.imgProxyBody())

   beforeEach(async () => {
      document.body.replaceChildren()
      localStorage.clear()
      vi.resetModules()
      dropdown = await import("./dropdown")
   })

   it("is seeded from the stored prefix", () => {
      setImgProxy("https://p.example/?url=")
      draw()
      expect($input().value).toBe("https://p.example/?url=")
      expect($input().getAttribute("aria-label")).toBe("Image proxy URL prefix (empty disables)")
      expect($error().hidden).toBe(true)
   })

   it("commits a valid prefix on Enter, trimmed, and re-seeds the field with what was stored", () => {
      draw()
      $input().value = " https://new.example/?url= " // trimmed on commit
      key($input(), "Enter")
      expect(getImgProxy()).toBe("https://new.example/?url=")
      expect($input().value).toBe("https://new.example/?url=")
   })

   it("the Save button commits the typed prefix and keeps the focus, and Disable joins the actions", () => {
      draw()
      expect($btn(".srr-imgproxy-clear")!.hidden).toBe(true)
      const save = $btn(".srr-imgproxy-save")!
      $input().value = "https://save.example/?url="
      save.focus()
      save.click()
      expect(getImgProxy()).toBe("https://save.example/?url=")
      expect($btn(".srr-imgproxy-clear")!.hidden).toBe(false)
      // The same Save, still focused: the actions are not rebuilt.
      expect($btn(".srr-imgproxy-save")).toBe(save)
      expect(document.activeElement).toBe(save)
   })

   it("the Disable button (shown only when a proxy is set) stores the empty string and hides, handing the focus to the field", () => {
      setImgProxy("https://old.example/?url=")
      draw()
      const clear = $btn(".srr-imgproxy-clear")!
      clear.focus()
      clear.click()
      expect(getImgProxy()).toBe("")
      expect($input().value).toBe("")
      expect(clear.hidden).toBe(true)
      expect(document.activeElement).toBe($input())
   })

   it("a commit that lands clears a rejected Save's marker and line", () => {
      setImgProxy("https://old.example/?url=")
      draw()
      $input().value = "ftp://evil/"
      $btn(".srr-imgproxy-save")!.click()
      expect($error().hidden).toBe(false)
      $btn(".srr-imgproxy-clear")!.click()
      expect(getImgProxy()).toBe("")
      expect($error().hidden).toBe(true)
      expect($input().classList.contains("srr-input-invalid")).toBe(false)
   })

   it("has no Cancel: the page has its own way out", () => {
      setImgProxy("https://old.example/?url=")
      draw()
      expect([...document.querySelectorAll(".srr-imgproxy-actions button")].map((b) => b.textContent)).toEqual([
         "Disable",
         "Save",
      ])
   })

   it("defaults a schemeless prefix to https and adds a trailing slash on commit", () => {
      draw()
      $input().value = "images.weserv.nl"
      $btn(".srr-imgproxy-save")!.click()
      expect(getImgProxy()).toBe("https://images.weserv.nl/")
      expect($input().value).toBe("https://images.weserv.nl/")
   })

   it("rejects an explicit non-http(s) scheme: flags the input, says why, stores nothing", () => {
      draw()
      $input().value = "ftp://evil/"
      key($input(), "Enter")
      expect($input().classList.contains("srr-input-invalid")).toBe(true)
      expect($error().hidden).toBe(false)
      expect($input().value).toBe("ftp://evil/") // still editing
      expect(getImgProxy()).toBe("")
   })

   it("editing clears the invalid marker and the line that explains it", () => {
      draw()
      $input().value = "ftp://evil/"
      key($input(), "Enter") // rejected → flags .srr-input-invalid
      expect($input().classList.contains("srr-input-invalid")).toBe(true)
      $input().dispatchEvent(new Event("input", { bubbles: true }))
      expect($input().classList.contains("srr-input-invalid")).toBe(false)
      expect($error().hidden).toBe(true)
   })

   it("committing the unchanged value stores nothing new", () => {
      setImgProxy("https://old.example/?url=")
      draw()
      const set = vi.spyOn(Storage.prototype, "setItem")
      key($input(), "Enter")
      expect(getImgProxy()).toBe("https://old.example/?url=")
      expect(set).not.toHaveBeenCalled()
      set.mockRestore()
   })
})

describe("anchored context menu (showContextMenu)", () => {
   let dropdown: Dropdown
   const $menu = () => document.querySelector<HTMLElement>(".srr-ctxmenu")
   const $items = () => [...document.querySelectorAll<HTMLButtonElement>(".srr-ctxmenu-item")]
   const anchor = () => document.querySelector<HTMLButtonElement>(".srr-opener")!

   beforeEach(async () => {
      document.body.innerHTML = OPENER
      vi.resetModules()
      dropdown = await import("./dropdown")
   })
   // The open menu holds document/window listeners; dismiss it so they can't
   // bleed into the next test (one menu's listeners per case).
   afterEach(() => {
      if ($menu()) key(document.body, "Escape")
   })

   it("renders one menuitem row per action and no menu for an empty list", () => {
      dropdown.showContextMenu(anchor(), [])
      expect($menu()).toBeNull()
      dropdown.showContextMenu(anchor(), [
         { label: "Mark all read", action: vi.fn() },
         { label: "Mark unread from here", action: vi.fn() },
      ])
      expect($menu()!.getAttribute("role")).toBe("menu")
      expect($items().map((b) => b.textContent)).toEqual(["Mark all read", "Mark unread from here"])
      expect($items().every((b) => b.getAttribute("role") === "menuitem")).toBe(true)
   })

   // A separator is a group boundary: a role="separator" rule, not a button —
   // so the arrows (which step the item buttons) pass over it.
   it("a separator renders as a rule the arrows step over", () => {
      dropdown.showContextMenu(anchor(), [
         { label: "A", action: vi.fn() },
         { separator: true },
         { label: "B", action: vi.fn() },
      ])
      const seps = $menu()!.querySelectorAll(".srr-ctxmenu-sep")
      expect(seps).toHaveLength(1)
      expect(seps[0].getAttribute("role")).toBe("separator")
      expect(seps[0].previousElementSibling).toBe($items()[0])
      expect(seps[0].nextElementSibling).toBe($items()[1])
      key($menu()!, "ArrowDown")
      key($items()[0], "ArrowDown")
      expect(document.activeElement).toBe($items()[1])
   })

   it("an item click closes first, then runs its action", () => {
      const order: string[] = []
      dropdown.showContextMenu(anchor(), [{ label: "A", action: () => order.push($menu() ? "open" : "closed") }])
      $items()[0].click()
      expect(order).toEqual(["closed"]) // no menu left behind if the action throws up a dialog
      expect($menu()).toBeNull()
   })

   it("focuses the container; arrows enter the items and step with wrap-around", () => {
      dropdown.showContextMenu(anchor(), [
         { label: "A", action: vi.fn() },
         { label: "B", action: vi.fn() },
      ])
      // The container holds focus on open (no item painted pre-selected); the
      // arrows enter the items at the matching end and then step with wrap.
      expect(document.activeElement).toBe($menu())
      key($menu()!, "ArrowDown")
      expect(document.activeElement).toBe($items()[0])
      key($items()[0], "ArrowDown")
      expect(document.activeElement).toBe($items()[1])
      key($items()[1], "ArrowDown") // wraps
      expect(document.activeElement).toBe($items()[0])
      key($items()[0], "ArrowUp") // wraps back
      expect(document.activeElement).toBe($items()[1])
   })

   it("ArrowUp from the fresh container enters at the last item", () => {
      dropdown.showContextMenu(anchor(), [
         { label: "A", action: vi.fn() },
         { label: "B", action: vi.fn() },
      ])
      key($menu()!, "ArrowUp")
      expect(document.activeElement).toBe($items()[1])
   })

   it("traps Tab within the menu items so focus can't escape behind the open menu", () => {
      dropdown.showContextMenu(anchor(), [
         { label: "A", action: vi.fn() },
         { label: "B", action: vi.fn() },
      ])
      key($menu()!, "Tab") // from the fresh container → first item
      expect(document.activeElement).toBe($items()[0])
      key($items()[0], "Tab")
      expect(document.activeElement).toBe($items()[1])
      key($items()[1], "Tab") // wraps forward
      expect(document.activeElement).toBe($items()[0])
      $items()[0].dispatchEvent(new KeyboardEvent("keydown", { key: "Tab", shiftKey: true, bubbles: true }))
      expect(document.activeElement).toBe($items()[1]) // Shift+Tab wraps backward
   })

   it("Escape closes and restores focus to the anchor", () => {
      dropdown.showContextMenu(anchor(), [{ label: "A", action: vi.fn() }])
      key(document.body, "Escape")
      expect($menu()).toBeNull()
      expect(document.activeElement).toBe(anchor())
   })

   it("a press outside dismisses without firing any action", () => {
      const action = vi.fn()
      dropdown.showContextMenu(anchor(), [{ label: "A", action }])
      document.body.dispatchEvent(new MouseEvent("pointerdown", { bubbles: true, cancelable: true }))
      expect($menu()).toBeNull()
      expect(action).not.toHaveBeenCalled()
   })

   it("ignores its OWN overflow scroll but dismisses on a scroll of the surface under it", () => {
      dropdown.showContextMenu(anchor(), [{ label: "A", action: vi.fn() }])
      const menu = $menu()!
      // The menu is height-capped + overflow-y:auto; scrolling it to reach clipped
      // rows fires a non-bubbling scroll AT the menu that the capture-phase window
      // dismiss listener still catches (capture fires for a descendant target). It
      // must be ignored, or the max-height cap self-closes the instant you scroll.
      menu.dispatchEvent(new Event("scroll", { bubbles: false }))
      expect($menu()).not.toBeNull()
      // A scroll of the list/article surface underneath (target: the document)
      // still displaces the menu's anchor — dismiss.
      document.dispatchEvent(new Event("scroll", { bubbles: false }))
      expect($menu()).toBeNull()
   })

   // A dialog opened while a menu is up (the `?` key's Settings under the
   // settings menu) closes the menu first: the two never stack.
   it("closeMenu closes an open menu, and is a no-op with none", () => {
      const action = vi.fn()
      dropdown.showContextMenu(anchor(), [{ label: "A", action }])
      expect($menu()).not.toBeNull()
      dropdown.closeMenu()
      expect($menu()).toBeNull()
      expect(action).not.toHaveBeenCalled()
      dropdown.closeMenu()
      expect($menu()).toBeNull()
   })

   it("a checked item is a menuitemcheckbox with aria-checked; plain items stay menuitem", () => {
      dropdown.showContextMenu(anchor(), [
         { label: "Show read", checked: true, action: vi.fn() },
         { label: "Off toggle", checked: false, action: vi.fn() },
         { label: "Plain", action: vi.fn() },
      ])
      const [on, off, plain] = $items()
      expect(on.getAttribute("role")).toBe("menuitemcheckbox")
      expect(on.getAttribute("aria-checked")).toBe("true")
      expect(off.getAttribute("role")).toBe("menuitemcheckbox")
      expect(off.getAttribute("aria-checked")).toBe("false")
      expect(plain.getAttribute("role")).toBe("menuitem")
      expect(plain.hasAttribute("aria-checked")).toBe(false)
   })

   it("a disabled item is inert and the arrows skip it", () => {
      const dead = vi.fn()
      dropdown.showContextMenu(anchor(), [
         { label: "A", action: vi.fn() },
         { label: "Search articles…", action: dead, disabled: true },
         { label: "B", action: vi.fn() },
      ])
      const disabled = $items()[1]
      expect(disabled.disabled).toBe(true)
      disabled.click()
      expect(dead).not.toHaveBeenCalled()
      expect($menu()).not.toBeNull() // a dead click doesn't dismiss the menu
      // Arrow stepping never lands on it: A → B → wrap back to A.
      key($menu()!, "ArrowDown")
      expect(document.activeElement).toBe($items()[0])
      key($items()[0], "ArrowDown")
      expect(document.activeElement).toBe($items()[2])
      key($items()[2], "ArrowDown")
      expect(document.activeElement).toBe($items()[0])
   })

   it("appends an opts.footer block after the items, non-interactive to the arrows", () => {
      const footer = document.createElement("div")
      footer.textContent = "Updated 2 hours ago"
      dropdown.showContextMenu(anchor(), [{ label: "A", action: vi.fn() }], { footer })
      expect(footer.parentElement).toBe($menu())
      expect(footer.classList.contains("srr-ctxmenu-footer")).toBe(true)
      expect($menu()!.lastElementChild).toBe(footer) // after every item row
      // The arrows only ever step the action rows.
      key($menu()!, "ArrowUp")
      expect(document.activeElement).toBe($items()[0])
   })

   // jsdom reports zero rects and zero offsets, so the above/below pin choice runs
   // on degenerate geometry and was never asserted — yet it was the subject of two
   // consecutive review rounds (a near-top anchor must flip BELOW the anchor, not
   // bottom-pin and collapse to a ~0-height box). Drive the math with controlled
   // geometry; restore the stubbed descriptors in the finally.
   const rect = (top: number, bottom: number) =>
      ({ top, bottom, height: bottom - top, left: 0, right: 0, width: 0, x: 0, y: top, toJSON: () => ({}) }) as DOMRect
   const withGeometry = (menuHeight: number, innerHeight: number, fn: () => void) => {
      const proto = HTMLElement.prototype
      const offH = Object.getOwnPropertyDescriptor(proto, "offsetHeight")!
      const offW = Object.getOwnPropertyDescriptor(proto, "offsetWidth")!
      const inH = Object.getOwnPropertyDescriptor(window, "innerHeight")!
      Object.defineProperty(proto, "offsetHeight", { configurable: true, get: () => menuHeight })
      Object.defineProperty(proto, "offsetWidth", { configurable: true, get: () => 200 })
      Object.defineProperty(window, "innerHeight", { configurable: true, value: innerHeight })
      try {
         fn()
      } finally {
         Object.defineProperty(proto, "offsetHeight", offH)
         Object.defineProperty(proto, "offsetWidth", offW)
         Object.defineProperty(window, "innerHeight", inH)
      }
   }

   it("pins the menu above a mid-viewport anchor, capping its height to the room above", () => {
      const a = anchor()
      a.getBoundingClientRect = () => rect(400, 424)
      withGeometry(100, 800, () => {
         dropdown.showContextMenu(a, [{ label: "A", action: vi.fn() }])
         const m = $menu()!
         // above = 400 − 6 − 8 = 386 ≥ menu height 100 → bottom-pinned above the anchor.
         expect(m.style.bottom).toBe("406px") // innerHeight 800 − r.top 400 + gap 6
         expect(m.style.maxHeight).toBe("386px")
         expect(m.style.top).toBe("")
      })
   })

   it("flips a near-top anchor's menu BELOW (top-pin) instead of collapsing it to ~0", () => {
      const a = anchor()
      a.getBoundingClientRect = () => rect(20, 44) // hugging the top edge
      withGeometry(300, 800, () => {
         dropdown.showContextMenu(a, [{ label: "A", action: vi.fn() }])
         const m = $menu()!
         // above = 20 − 6 − 8 = 6 < menu height 300, and below = 800 − 44 − 6 − 8 = 742 > above,
         // so the menu opens DOWNWARD and scrolls in the 742px below — NOT a bottom-pin with a
         // 6px cap (the round-1 collapse this guards against).
         expect(m.style.top).toBe("50px") // r.bottom 44 + gap 6
         expect(m.style.maxHeight).toBe("742px")
         expect(m.style.bottom).toBe("")
      })
   })
})

describe("press-menu trigger (bindPressMenu)", () => {
   let dropdown: Dropdown
   const $menu = () => document.querySelector<HTMLElement>(".srr-ctxmenu")
   const anchor = () => document.querySelector<HTMLButtonElement>(".srr-opener")!
   const ITEMS = [{ label: "Mark all read", action: vi.fn() }]

   beforeEach(async () => {
      document.body.innerHTML = OPENER
      vi.resetModules()
      dropdown = await import("./dropdown")
   })
   afterEach(() => {
      if ($menu()) key(document.body, "Escape")
      vi.useRealTimers()
   })

   const touchDown = (el: HTMLElement): void => {
      // jsdom has no PointerEvent ctor; a MouseEvent with pointerType grafted
      // on walks the same listener path (app.test.ts's idiom).
      const down = new MouseEvent("pointerdown", { bubbles: true, cancelable: true })
      Object.defineProperty(down, "pointerType", { value: "touch" })
      el.dispatchEvent(down)
   }

   it("contextmenu opens the derived items and claims the event; an empty list falls through", () => {
      let items: { label: string; action: () => void }[] = []
      dropdown.bindPressMenu(anchor(), () => items)
      const miss = new MouseEvent("contextmenu", { bubbles: true, cancelable: true })
      anchor().dispatchEvent(miss)
      expect($menu()).toBeNull()
      expect(miss.defaultPrevented).toBe(false) // the browser's own menu stands
      items = ITEMS
      const hit = new MouseEvent("contextmenu", { bubbles: true, cancelable: true })
      anchor().dispatchEvent(hit)
      expect($menu()).not.toBeNull()
      expect(hit.defaultPrevented).toBe(true)
   })

   it("opens on a 500ms touch hold (iOS has no contextmenu) and swallows the lift's click, one-shot", () => {
      dropdown.bindPressMenu(anchor(), () => ITEMS)
      const primary = vi.fn()
      anchor().addEventListener("click", primary)
      vi.useFakeTimers()
      touchDown(anchor())
      vi.advanceTimersByTime(500)
      expect($menu()).not.toBeNull()
      // The finger lift produces a click on the anchor — it must not ALSO run
      // the anchor's primary action…
      anchor().dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }))
      expect(primary).not.toHaveBeenCalled()
      // …and the swallow is one-shot: the next tap acts again.
      anchor().dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }))
      expect(primary).toHaveBeenCalledTimes(1)
   })

   it("a lifted finger cancels the pending hold", () => {
      dropdown.bindPressMenu(anchor(), () => ITEMS)
      vi.useFakeTimers()
      touchDown(anchor())
      anchor().dispatchEvent(new Event("pointerup", { bubbles: true }))
      vi.advanceTimersByTime(500)
      expect($menu()).toBeNull()
   })
})

// RDR10 — the keyboard-shortcuts listing, as Settings › Shortcuts draws it
// (settings/shortcuts.test.ts pins the section; the page is page.test.ts's).
describe("the keyboard shortcuts listing (shortcutsContent)", () => {
   let dropdown: Dropdown
   const host = () => document.querySelector<HTMLElement>(".srr-keys-host")!

   beforeEach(async () => {
      vi.resetModules()
      dropdown = await import("./dropdown")
      const h = document.createElement("div")
      h.className = "srr-keys-host"
      h.append(dropdown.shortcutsContent())
      document.body.replaceChildren(h)
   })

   it("lists BOTH surfaces' bindings, grouped", () => {
      const groups = [...host().querySelectorAll(".srr-keys-group-title")].map((e) => e.textContent)
      expect(groups).toEqual(["Anywhere", "List", "Reader", "Desktop", "Touch"])
      const keys = [...host().querySelectorAll("kbd")].map((e) => e.textContent)
      // A sample from each group — the listing is the app's whole keymap, so a
      // binding that exists on only one surface (or only above the split
      // breakpoint, like L) must still show up here.
      expect(keys).toEqual(expect.arrayContaining(["/", "?", "Esc", "Enter", "Q", "E", "B", "U", "F", "L"]))
      // Each row pairs its keys with what they do (a <dl>, so AT reads the pair).
      const terms = host().querySelectorAll(".srr-keys-rows dt")
      expect(terms.length).toBe(host().querySelectorAll(".srr-keys-rows dd").length)
      expect(terms.length).toBeGreaterThan(10)
   })

   it("has no Close: the page has its own way out", () => {
      expect(host().querySelector("button")).toBeNull()
   })

   it("lists the touch gestures as plain phrases, not <kbd> keys", () => {
      const touch = [...host().querySelectorAll(".srr-keys-group")].find(
         (g) => g.querySelector(".srr-keys-group-title")!.textContent === "Touch",
      )!
      expect(touch.querySelectorAll("kbd").length).toBe(0)
      const terms = [...touch.querySelectorAll("dt")].map((e) => e.textContent)
      expect(terms).toEqual(expect.arrayContaining(["Swipe a row left", "Hold the next button"]))
   })

   // drr marks one article, not a frontier (spec §5.2): the rows name the two
   // marks the reader has — U and the next button's menu.
   it("names drr's marks: U marks the current article unread; the next button's hold marks all read or unread", () => {
      const rows = new Map(
         [...host().querySelectorAll(".srr-keys-rows dt")].map((dt) => [
            dt.textContent,
            dt.nextElementSibling!.textContent,
         ]),
      )
      expect(rows.get("U")).toBe("Mark unread")
      expect(rows.get("Hold the next button")).toBe("Mark all read, or mark unread")
   })
   // D156: R flips a summarized article between its summary and its
   // original (app.ts KEY_ACTIONS), so the listing names it with the reader's keys.
   it("names R: the summary switch", () => {
      const reader = [...host().querySelectorAll(".srr-keys-group")].find(
         (g) => g.querySelector(".srr-keys-group-title")!.textContent === "Reader",
      )!
      const rows = new Map(
         [...reader.querySelectorAll(".srr-keys-rows dt")].map((dt) => [
            dt.textContent,
            dt.nextElementSibling!.textContent,
         ]),
      )
      expect(rows.get("R")).toBe("Summary / original, on a summarized article")
   })
   // D219: 1–4 set the relevance threshold outright, beside T's step,
   // on either surface (app.ts's keydown listener, ahead of the per-surface maps).
   it("names 1–4 beside T, in Anywhere: the threshold, most relevant first", () => {
      const anywhere = [...host().querySelectorAll(".srr-keys-group")].find(
         (g) => g.querySelector(".srr-keys-group-title")!.textContent === "Anywhere",
      )!
      const terms = [...anywhere.querySelectorAll(".srr-keys-rows dt")].map((dt) => dt.textContent)
      expect(terms.indexOf("1–4")).toBe(terms.indexOf("T") + 1)
      const what = anywhere.querySelectorAll(".srr-keys-rows dd")[terms.indexOf("1–4")].textContent
      expect(what).toBe("Set it: 1 Must read, 2 Worth reading and above, 3 Maybe and above, 4 All")
   })
})

// The reading preferences' fieldsets, as Settings › Reading's Article text
// group draws them: every pick applies AND persists at once (no Save), and
// `sync` re-seeds them from storage (the section's Reset is
// settings/reading.test.ts's).
describe("the reading preferences (readingFieldsets)", () => {
   let dropdown: Dropdown
   let sync: () => void
   const radio = (name: string, value: string) =>
      document.querySelector<HTMLInputElement>(`input[name="srr-reading-${name}"][value="${value}"]`)!
   const pick = (name: string, value: string) => {
      const r = radio(name, value)
      r.checked = true
      r.dispatchEvent(new Event("change", { bubbles: true }))
   }
   const root = document.documentElement
   const draw = () => {
      const f = dropdown.readingFieldsets()
      sync = f.sync
      document.body.replaceChildren(f.frag)
   }

   beforeEach(async () => {
      localStorage.clear()
      root.removeAttribute("style")
      document.body.replaceChildren()
      vi.resetModules()
      dropdown = await import("./dropdown")
   })
   afterEach(() => {
      localStorage.clear()
      root.removeAttribute("style")
   })

   it("draws the preview and one radio group per preference, seeded from storage", () => {
      localStorage.setItem("srr-reading", JSON.stringify({ size: 3, width: "wide", leading: "normal", font: "serif" }))
      draw()
      expect(document.querySelector(".srr-reading-preview")!.textContent).toMatch(/^The quick brown fox/)
      const legends = [...document.querySelectorAll("legend")].map((e) => e.textContent)
      expect(legends).toEqual(["Text size", "Column width", "Line spacing", "Typeface"])
      expect(radio("size", "3").checked).toBe(true)
      expect(radio("width", "wide").checked).toBe(true)
      expect(radio("font", "serif").checked).toBe(true)
   })

   it("applies and persists a pick immediately, without a Save", () => {
      draw()
      pick("width", "narrow")
      pick("size", "4")
      expect(root.style.getPropertyValue("--column-w")).toBe("580px")
      expect(root.style.getPropertyValue("--prose-size")).toBe("1.4rem")
      expect(JSON.parse(localStorage.getItem("srr-reading")!)).toMatchObject({ width: "narrow", size: 4 })
   })

   it("sync re-seeds every group from storage", () => {
      draw()
      pick("leading", "relaxed")
      pick("font", "serif")
      localStorage.removeItem("srr-reading")
      sync()
      expect(radio("leading", "normal").checked).toBe(true)
      expect(radio("font", "sans").checked).toBe(true)
   })
})

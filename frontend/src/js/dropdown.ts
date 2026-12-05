import { closeDialog, openDialog } from "./dialog"
import { el } from "./fmt"
import { DEFAULTS, SIZES, readPrefs, setPrefs, type ReadingPrefs } from "./reading"
import { getImgProxy, setImgProxy } from "./sanitize"
import { isValidHttpish, normalizeHttpish } from "./urlish"

// editorInput builds an editor's <input> — typing clears any invalid marker,
// and the initial focus is scheduled for after the row is attached.
function editorInput(type: string, className: string, ariaLabel: string, focus = true): HTMLInputElement {
   const input = document.createElement("input")
   input.type = type
   input.className = className
   input.setAttribute("aria-label", ariaLabel)
   input.addEventListener("input", () => input.classList.remove("srr-input-invalid"))
   if (focus) queueMicrotask(() => input.focus())
   return input
}

// editorKeys wires the editor keymap: Enter commits; Escape cancels the edit
// — claimed and stopped here, so the dialog's own Escape (dialog.ts) does not
// run a second close.
function editorKeys(input: HTMLInputElement, commit: () => void, cancel: () => void): void {
   input.addEventListener("keydown", (e) => {
      if (e.key === "Enter") {
         e.preventDefault()
         commit()
      } else if (e.key === "Escape") {
         e.preventDefault()
         e.stopPropagation()
         cancel()
      }
   })
}

// The chrome-button factory — class + accessible name + glyph + click. Exported
// because it is the shape every icon/text button in the app is built from, and
// the surfaces that were re-typing it (player queue rows, the lightbox controls)
// already import this module.
export function btn(className: string, label: string, text: string, onClick: () => void): HTMLButtonElement {
   const b = document.createElement("button")
   b.type = "button"
   b.className = className
   b.textContent = text
   b.setAttribute("aria-label", label)
   b.addEventListener("click", onClick)
   return b
}

// The one-path glyph an icon button wears (the player's drag handle, the
// full-screen views' ⌄): a 24×24 viewBox, hidden from assistive tech, since
// the button carries the accessible name.
export function svgIcon(d: string, className?: string): SVGSVGElement {
   const svg = document.createElementNS("http://www.w3.org/2000/svg", "svg")
   if (className) svg.setAttribute("class", className)
   svg.setAttribute("viewBox", "0 0 24 24")
   svg.setAttribute("aria-hidden", "true")
   const path = document.createElementNS("http://www.w3.org/2000/svg", "path")
   path.setAttribute("d", d)
   svg.append(path)
   return svg
}

// The image-proxy modal's body: a URL input plus the action row — Save commits
// a valid prefix, Disable commits "" to turn the proxy off (shown only when one
// is set — destructive-ish, sits apart far left via CSS margin; otherwise
// Save-of-empty already covers it), Cancel discards. Enter commits from the
// input, Escape cancels — both via `close`, which closes the dialog. Built
// per open (openCard), so the input re-seeds from storage; tests select on
// the srr-imgproxy-* classes. The proxy only affects reader images, so a
// commit just persists the prefix for the next reader open; there's nothing
// on screen to re-render.
//
// The Settings page draws the same body without a close (D206):
// the page stays, so there is no Cancel, a commit re-seeds the field with what
// was stored and redraws the actions (Disable follows whether a proxy is set),
// Escape is the page's, the field takes no focus on its own, and an invalid
// prefix says so on a line under the field.
export function imgProxyBody(close?: () => void): DocumentFragment {
   const frag = document.createDocumentFragment()
   const input = editorInput("url", "srr-imgproxy-input", "Image proxy URL prefix (empty disables)", !!close)
   input.placeholder = "proxy.example/?url="
   input.value = getImgProxy()
   const error = el("p", "srr-imgproxy-error")
   error.setAttribute("role", "alert")
   error.hidden = true
   error.textContent = "Only an http or https address works here (the scheme is optional)."
   const actions = el("div", "srr-imgproxy-actions")

   const commit = (raw: string) => {
      const next = raw.trim()
      if (!isValidHttpish(next)) {
         input.classList.add("srr-input-invalid")
         error.hidden = false
         input.focus()
         return
      }
      // Scheme is optional (https default) — see urlish.ts for the shape rules.
      // The stored value is a PREFIX imgProxy() joins the encoded image URL
      // onto, hence the trailing "/" (`true`): a bare host or path segment
      // needs it. setImgProxy stays a dumb setter; this dialog validates and
      // normalizes before storing.
      const value = normalizeHttpish(next, true)
      if (value !== getImgProxy()) setImgProxy(value)
      if (close) return close()
      input.value = getImgProxy()
      drawActions()
   }
   input.addEventListener("input", () => (error.hidden = true))
   if (close) editorKeys(input, () => commit(input.value), close)
   else {
      input.addEventListener("keydown", (e) => {
         if (e.key !== "Enter") return
         e.preventDefault()
         commit(input.value)
      })
   }

   function drawActions(): void {
      actions.replaceChildren()
      if (getImgProxy()) {
         actions.append(btn("srr-dialog-btn srr-imgproxy-clear", "disable image proxy", "Disable", () => commit("")))
      }
      if (close) actions.append(btn("srr-dialog-btn srr-imgproxy-cancel", "cancel", "Cancel", close))
      actions.append(
         btn("srr-dialog-btn srr-dialog-primary srr-imgproxy-save", "save image proxy", "Save", () =>
            commit(input.value),
         ),
      )
   }
   drawActions()
   frag.append(input, error, actions)
   return frag
}

// ── The reader's cards ───────────────────────────────────────────────────────
// The image-proxy editor and the shortcuts and reading cards: native
// <dialog>s on dialog.ts's mechanism (D127), each a titled card on the
// reader's shell — the shared .srr-dialog / -card / -title classes beside its
// own srr-<name>-dialog / -card / -title / -body — built per open (the body
// re-seeds from storage, and a re-open never stacks a second copy) and
// removed on close. Modal: the page behind is inert and the browser keeps
// focus inside the card; Escape, a press outside the card and the browser's
// own cancel all close it, and focus returns to whatever opened it. An
// anchored menu still up closes first (the `?` key under the settings menu):
// a menu and a dialog never stack.

// wrapTabFocus is the boundary half of a modal Tab trap, for the two modal
// overlays that are not <dialog>s — the lane sheet (picker.ts) and the
// lightbox, where nothing makes the page inert: on the container's first/last
// focusable (per the caller's selector), Tab/Shift+Tab wrap to the other end
// instead of escaping to the page behind; mid-list Tabs fall through to the
// browser's own order.
export function wrapTabFocus(e: KeyboardEvent, container: ParentNode, selector: string): void {
   const f = container.querySelectorAll<HTMLElement>(selector)
   if (f.length === 0) return
   const first = f[0]
   const last = f[f.length - 1]
   if (e.shiftKey && document.activeElement === first) {
      e.preventDefault()
      last.focus()
   } else if (!e.shiftKey && document.activeElement === last) {
      e.preventDefault()
      first.focus()
   }
}

// The open anchored menu's close, or null (showContextMenu, below).
let menuClose: (() => void) | null = null

export interface CardOpts {
   // The accessible name, where it is not the title.
   label?: string
   // Nodes between the title and the body.
   lead?: Node[]
   // A ✕ beside the title in a srr-<name>-head row, focused on open (the
   // Manage face's rollup cards, manage/group-card.ts).
   closeX?: boolean
   // Runs once per close, whichever path closed it (dialog.ts).
   onClose?: () => void
}

// openCard opens the card `name` on the light-dismissable shell: its <h2>
// title (with a ✕ beside it when `closeX`), the `lead` nodes under it, then
// the srr-<name>-body that `build` fills — handed the card's close — named
// `label`, else the title. It closes an open anchored menu first, so a menu
// and a card never stack.
export function openCard(
   name: string,
   title: string,
   build: (close: () => void) => Node,
   o: CardOpts = {},
): HTMLDialogElement {
   menuClose?.()
   let d: HTMLDialogElement | null = null
   const close = () => {
      if (d) closeDialog(d)
   }
   const heading = el("h2", `srr-dialog-title srr-${name}-title`)
   heading.textContent = title
   let top: HTMLElement = heading
   let x: HTMLButtonElement | null = null
   if (o.closeX) {
      x = btn(`srr-${name}-close`, "Close", "×", close)
      x.title = "Close"
      top = el("header", `srr-${name}-head`)
      top.append(heading, x)
   }
   const body = el("div", `srr-${name}-body`)
   body.append(build(close))
   const card = el("div", `srr-dialog-card srr-${name}-card`)
   card.append(top, ...(o.lead ?? []), body)
   d = openDialog(`srr-dialog srr-${name}-dialog`, [card], {
      label: o.label ?? title,
      lightDismiss: true,
      onClose: o.onClose,
   })
   x?.focus()
   return d
}

export const IMG_PROXY_DESC =
   "Route article images through a proxy URL (the https:// prefix is optional) — useful for upgrading insecure images to HTTPS. Leave it empty to load images straight from the source."

// showImgProxyDialog opens the image-proxy editor (the settings menu's "Image
// proxy…").
export function showImgProxyDialog(): void {
   const desc = el("p", "srr-imgproxy-desc")
   desc.textContent = IMG_PROXY_DESC
   openCard("imgproxy", "Image proxy", imgProxyBody, { lead: [desc] })
}

// ── Keyboard shortcuts card (RDR10) ───────────────────────────────────────────
// The app has two keymaps — app.ts's KEY_ACTIONS (reader) and the list branch of
// the same keydown listener — and until now the only thing that ever named a key
// was a per-control `aria-keyshortcuts`, which nothing surfaces visually. This is
// the listing: static content, one row per binding, grouped by the surface the
// binding acts on.
//
// It lives HERE rather than in app.ts because two callers need it (the `?` key
// and the settings menu, and menus.ts must not import the orchestrator) and
// beside the reader's other cards. Built per open, so index.html needs no
// matching skeleton.
//
// ⚠ This table is a hand-kept mirror of app.ts's keydown listener. A binding
// added, removed or re-lettered there belongs here in the same commit.
// `touch` groups list GESTURES, not keys: their terms render as plain text
// rather than <kbd> chips, because a swipe is not something you press. They are
// here because every gesture below also has a visible or keyboard route, and
// this card is where a touch user learns the faster one exists.
const SHORTCUT_GROUPS: ReadonlyArray<{ title: string; touch?: boolean; rows: ReadonlyArray<[string[], string]> }> = [
   {
      title: "Anywhere",
      rows: [
         [["/"], "Search titles"],
         [["?"], "This list"],
         [["T"], "Step the relevance threshold, with a profile set"],
         [["Esc"], "Close an overlay, or switch list ⇄ reader"],
      ],
   },
   {
      title: "List",
      rows: [
         [["A", "←"], "Select the older article"],
         [["D", "→"], "Select the newer article"],
         [["W", "↑"], "Previous filter"],
         [["S", "↓"], "Next filter"],
         [["Enter"], "Open the selected article"],
      ],
   },
   {
      title: "Reader",
      rows: [
         [["A", "←"], "Previous article"],
         [["D", "→"], "Next article"],
         [["W", "↑"], "Previous filter"],
         [["S", "↓"], "Next filter"],
         [["Q"], "Oldest article in this filter"],
         [["E"], "Newest article in this filter"],
         [["B"], "Save / unsave (★)"],
         [["P"], "Add / remove the enclosure in the playlist"],
         [["U"], "Mark unread"],
         [["R"], "Summary / original, on a summarized article"],
         [["F"], "Open the original in a new tab"],
         [["+", "-"], "Larger / smaller text"],
      ],
   },
   // Its own group rather than a fourth "Anywhere" row: `L` works on both
   // surfaces but only above the split breakpoint, and a key listed as working
   // anywhere that does nothing on a phone is worse documentation than none.
   {
      title: "Desktop",
      rows: [[["L"], "Hide or show the list pane"]],
   },
   {
      title: "Touch",
      touch: true,
      rows: [
         [["Swipe a row left"], "Mark it read / unread"],
         [["Swipe a row right"], "Save / unsave it (★)"],
         [["Pull the list down"], "Check for new articles"],
         [["Swipe the article"], "Previous / next article"],
         [["Two-finger swipe up / down"], "Previous / next filter"],
         [["Hold the next button"], "Mark all read, or mark unread"],
         [["Tap an image"], "Enlarge it; pinch to zoom"],
      ],
   },
]

// The listing, as the card shows it with a Close (`close`), and as the
// Settings page's Shortcuts section shows it without one: a page has its own
// way out (D206).
export function shortcutsContent(close?: () => void): DocumentFragment {
   const frag = document.createDocumentFragment()
   for (const group of SHORTCUT_GROUPS) {
      const section = el("div", "srr-keys-group")
      const title = el("div", "srr-keys-group-title")
      title.textContent = group.title
      section.appendChild(title)
      // A definition list is what a keymap IS — term (the keys) and description
      // (what they do) — so AT reads the pairing instead of two loose columns.
      const dl = el("dl", "srr-keys-rows")
      for (const [keys, what] of group.rows) {
         const dt = el("dt", "srr-keys-keys")
         if (group.touch) {
            dt.classList.add("srr-keys-gesture")
            dt.textContent = keys.join(" / ")
         } else
            keys.forEach((k, i) => {
               if (i > 0) {
                  const or = el("span", "srr-keys-or")
                  or.textContent = "or"
                  dt.appendChild(or)
               }
               const kbd = document.createElement("kbd")
               kbd.textContent = k
               dt.appendChild(kbd)
            })
         const dd = el("dd", "srr-keys-what")
         dd.textContent = what
         dl.append(dt, dd)
      }
      section.appendChild(dl)
      frag.appendChild(section)
   }
   if (close === undefined) return frag
   const actions = el("div", "srr-keys-actions")
   // The card is pure reading, so this button is also where showModal puts
   // the focus (the card's first focusable): a card with none would land it
   // on the dialog itself.
   actions.append(btn("srr-dialog-btn srr-dialog-primary srr-keys-close", "close", "Close", close))
   frag.appendChild(actions)
   return frag
}

// Open the shortcuts card: a reader card like the others — the dimmed page,
// Escape, a press outside it, and focus restored to whatever opened it (the
// `?` key's focus, or the settings-menu row). Its <h2> is its visible title
// AND its accessible name: a dialog without one announces as an unnamed group.
export function showShortcutsDialog(): void {
   openCard("keys", "Shortcuts and gestures", shortcutsContent)
}

// ── Reading preferences dialog ────────────────────────────────────────────────
// Text size, column width, line spacing and typeface (reading.ts owns the
// model and writes the CSS properties). Every pick APPLIES immediately — the
// article behind the scrim reflows as you choose — and persists at once, so
// there is no Save: Done just closes, Reset returns to the defaults. The card
// carries its own sample paragraph because on a phone the dialog opens from
// the list, with no article behind it to judge the change by.

type Choice<K extends keyof ReadingPrefs> = {
   key: K
   legend: string
   options: ReadonlyArray<[ReadingPrefs[K], string]>
}

const READING_CHOICES: ReadonlyArray<Choice<keyof ReadingPrefs>> = [
   {
      key: "size",
      legend: "Text size",
      options: SIZES.map((_, i): [number, string] => [i, `${i + 1}`]),
   },
   {
      key: "width",
      legend: "Column width",
      options: [
         ["narrow", "Narrow"],
         ["normal", "Normal"],
         ["wide", "Wide"],
      ],
   },
   {
      key: "leading",
      legend: "Line spacing",
      options: [
         ["compact", "Compact"],
         ["normal", "Normal"],
         ["relaxed", "Relaxed"],
      ],
   },
   {
      key: "font",
      legend: "Typeface",
      options: [
         ["sans", "Sans"],
         ["serif", "Serif"],
      ],
   },
] as ReadonlyArray<Choice<keyof ReadingPrefs>>

// The preview paragraph and one fieldset per preference, each re-seeded from
// storage by `sync` (the Reset button's half). Shared by the Reading card and
// the Settings page's Reading section.
export function readingFieldsets(): { frag: DocumentFragment; sync: () => void } {
   const frag = document.createDocumentFragment()
   const preview = el("div", "srr-reading-preview")
   preview.textContent =
      "The quick brown fox jumps over the lazy dog. A longer sentence shows how lines wrap at this size and spacing, so the column reads the way an article will."
   frag.appendChild(preview)

   const groups: Array<() => void> = [] // each re-syncs its radios from storage
   for (const choice of READING_CHOICES) {
      const fs = el("fieldset", "srr-reading-group")
      const legend = document.createElement("legend")
      legend.textContent = choice.legend
      const seg = el("div", "srr-reading-seg")
      const inputs: HTMLInputElement[] = []
      for (const [value, label] of choice.options) {
         const lab = el("label", "srr-reading-opt")
         const input = document.createElement("input")
         input.type = "radio"
         input.name = `srr-reading-${choice.key}`
         input.value = String(value)
         input.addEventListener("change", () => {
            if (input.checked) setPrefs({ ...readPrefs(), [choice.key]: value })
         })
         const span = document.createElement("span")
         span.textContent = label
         // The size options are sample glyphs at their own size, so the scale
         // is legible without reading numbers; the number stays as its name.
         if (choice.key === "size") {
            span.textContent = "A"
            span.style.fontSize = `${SIZES[value as number]}rem`
            input.setAttribute("aria-label", `Size ${label} of ${SIZES.length}`)
         }
         inputs.push(input)
         lab.append(input, span)
         seg.appendChild(lab)
      }
      groups.push(() => {
         const cur = String(readPrefs()[choice.key])
         for (const i of inputs) i.checked = i.value === cur
      })
      fs.append(legend, seg)
      frag.appendChild(fs)
   }
   const sync = () => groups.forEach((g) => g())
   sync()
   return { frag, sync }
}

function readingContent(close: () => void): DocumentFragment {
   const { frag, sync } = readingFieldsets()
   const actions = el("div", "srr-reading-actions")
   actions.append(
      btn("srr-dialog-btn srr-reading-reset", "Reset reading preferences", "Reset", () => {
         setPrefs({ ...DEFAULTS })
         sync()
      }),
      btn("srr-dialog-btn srr-dialog-primary srr-reading-done", "Done", "Done", close),
   )
   frag.appendChild(actions)
   // Land focus on the first group's checked option: showModal would focus the
   // first radio, checked or not, so the checked one asks for it (dialog.ts
   // honours the first [autofocus] once the dialog is shown).
   frag.querySelector("input:checked")?.setAttribute("autofocus", "")
   return frag
}

export function showReadingDialog(): void {
   openCard("reading", "Reading", readingContent, { label: "Reading preferences" })
}

// ── Anchored context menu ─────────────────────────────────────────────────────
// A minimal anchored menu of action rows floated above its anchor — every
// current anchor sits at the bottom of the screen (a floating control, or the
// player above them), so "above" keeps it clear of them. Its callers: the mark
// menu (a secondary gesture — right-click / long-press / the keyboard menu key
// — on the next pill), the player's queue-chip menu and the settings menu (a
// plain tap on ···). Built on the fly and
// removed on close (no skeleton node to keep in sync). One menu at a time
// (menuClose holds the open one's close), and a reader card's open closes it,
// so a menu and a dialog never stack. Escape / an outside
// press / a scroll all dismiss; focus lands on the container (arrows enter and
// step the items, wrapping) and returns to the anchor on close.
//
// Item shape: `checked` makes the row a menuitemcheckbox (aria-checked; CSS
// draws the ✓) — pass a boolean to mark a toggle row, leave undefined for a
// plain action row. `disabled` renders the row inert (skipped by the arrows,
// unclickable) — for an action whose precondition isn't met (e.g. search while
// the index rebuilds), kept visible so the capability isn't hidden.
// `opts.footer` appends a non-interactive block under the items (the settings
// menu's status readout), set off by a rule (CSS .srr-ctxmenu-footer).
// A menu row, or a separator between two groups of rows (a thin rule, not
// focusable, skipped by the arrow keys — the item buttons are the only
// focusables). Groups let a long menu read by scope (the settings menu: this
// lane / this device / the server / help) without captions, which cost a line
// each on a phone.
export type MenuItem =
   { label: string; action: () => void; checked?: boolean; disabled?: boolean; separator?: never } | { separator: true }

// Wire an anchor's SECONDARY gesture, cross-platform. The wiring encodes three
// platform facts that must not be re-discovered per anchor: desktop right-click,
// Android long-press AND Shift+F10 / the menu key on a focused anchor all arrive
// as `contextmenu`; iOS Safari fires none of them on non-links, so a 500ms
// touch-hold timer covers it there; and `held` marks a timer-fired act so the
// click that follows the finger lift is swallowed (it would otherwise also run
// the anchor's primary action) and a late native contextmenu (Android fires
// both) doesn't fire it twice — any new touch resets it. `act` returns whether
// it took the gesture; false falls through to the browser's own menu.
// Consumers: bindPressMenu below, and the player dock (player/view.ts),
// whose secondary act plays / pauses rather than opening a menu.
export function bindSecondaryPress(anchor: HTMLElement, act: () => boolean): void {
   let hold = 0
   let held = false
   anchor.addEventListener("contextmenu", (e) => {
      clearTimeout(hold)
      if (held || act()) e.preventDefault()
   })
   anchor.addEventListener("pointerdown", (e) => {
      if (e.pointerType !== "touch") return
      held = false
      clearTimeout(hold)
      hold = window.setTimeout(() => (held = act()), 500)
   })
   for (const ev of ["pointerup", "pointercancel", "pointerleave"])
      anchor.addEventListener(ev, () => clearTimeout(hold))
   anchor.addEventListener(
      "click",
      (e) => {
         if (!held) return
         held = false
         e.preventDefault()
         e.stopImmediatePropagation()
      },
      true,
   )
}

// Open a context menu on the secondary gesture. `items` derives fresh per open;
// an empty list falls through to the browser's own menu. Consumers: menus.ts's
// mark menu, player/chips.ts's queue-chip menu.
export function bindPressMenu(anchor: HTMLElement, items: () => MenuItem[]): void {
   bindSecondaryPress(anchor, () => {
      const list = items()
      if (list.length > 0) showContextMenu(anchor, list)
      return list.length > 0
   })
}

export function showContextMenu(anchor: HTMLElement, items: MenuItem[], opts?: { footer?: HTMLElement }): void {
   if (menuClose) menuClose() // never stack two opens
   if (items.length === 0) return
   const menu = el("div", "srr-ctxmenu")
   menu.setAttribute("role", "menu")
   for (const item of items) {
      if ("separator" in item) {
         const sep = el("div", "srr-ctxmenu-sep")
         sep.setAttribute("role", "separator")
         menu.appendChild(sep)
         continue
      }
      const b = document.createElement("button")
      b.type = "button"
      b.className = "srr-ctxmenu-item"
      if (item.checked !== undefined) {
         b.setAttribute("role", "menuitemcheckbox")
         b.setAttribute("aria-checked", String(item.checked))
      } else {
         b.setAttribute("role", "menuitem")
      }
      if (item.disabled) b.disabled = true
      b.textContent = item.label
      b.addEventListener("click", () => {
         close()
         item.action()
      })
      menu.appendChild(b)
   }
   if (opts?.footer) {
      opts.footer.classList.add("srr-ctxmenu-footer")
      menu.appendChild(opts.footer)
   }

   const focusables = () => [...menu.querySelectorAll<HTMLButtonElement>(".srr-ctxmenu-item:not(:disabled)")]
   const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") {
         e.preventDefault()
         e.stopPropagation() // the dialog discipline: never reach app.ts's Escape
         close()
      } else if (e.key === "ArrowDown" || e.key === "ArrowUp" || e.key === "Tab") {
         // Arrows step; Tab is trapped within the items (wrapping) — otherwise
         // focus tabs out to the page behind the still-open floating menu.
         e.preventDefault()
         e.stopPropagation() // ...nor the reader's arrow navigation
         const fwd = e.key === "ArrowDown" || (e.key === "Tab" && !e.shiftKey)
         const f = focusables()
         const at = f.indexOf(document.activeElement as HTMLButtonElement)
         // From the container (no item focused yet) enter at the matching end;
         // from an item, step with wrap-around.
         const next = at === -1 ? (fwd ? 0 : f.length - 1) : (at + (fwd ? 1 : -1) + f.length) % f.length
         f[next]?.focus()
      }
   }
   // Both dismissals are the same test — "did this happen OUTSIDE the menu?" — so
   // they are one function registered twice, for two reasons:
   //
   //   pointerdown (not click) so the press that dismisses never also activates
   //   whatever sits under the menu; a press inside the menu proceeds to its item.
   //
   //   scroll, capture phase (scroll doesn't bubble). A scroll of the surface UNDER
   //   the menu displaces its anchor — dismiss. But the menu is height-capped +
   //   overflow-y:auto (below) and its OWN overflow scroll reaches that same capture
   //   listener (capture fires for a non-bubbling scroll targeted at a descendant),
   //   so a scroll originating inside it must be ignored — otherwise scrolling to
   //   the clipped rows self-closes the menu, defeating the max-height cap.
   //
   // removeEventListener matches on (target, type, capture, reference), and the two
   // registrations differ in the first two, so sharing the reference is exact.
   const dismissOutside = (e: Event) => {
      if (!menu.contains(e.target as Node)) close()
   }
   const close = () => {
      menu.remove()
      document.removeEventListener("keydown", onKey, true)
      document.removeEventListener("pointerdown", dismissOutside, true)
      window.removeEventListener("scroll", dismissOutside, true)
      menuClose = null
      anchor.focus()
   }
   menuClose = close

   document.body.appendChild(menu)
   // Horizontally centered on the opener, clamped inside the viewport. Pinned
   // ABOVE the anchor by default (menus open off the floating controls at the
   // bottom); but if the space above can't hold the menu AND there's more room
   // below, flip to a top-pin under the anchor. Either way cap max-height to the
   // chosen side and scroll (overflow-y:auto in CSS) so no row clips off-screen
   // — and a near-top anchor flips down instead of collapsing to a ~0-height
   // empty box.
   const margin = 8
   const gap = 6
   const r = anchor.getBoundingClientRect()
   menu.style.left = `${Math.max(margin, Math.min(r.left + r.width / 2 - menu.offsetWidth / 2, window.innerWidth - menu.offsetWidth - margin))}px`
   const above = r.top - gap - margin
   const below = window.innerHeight - r.bottom - gap - margin
   if (above >= menu.offsetHeight || above >= below) {
      menu.style.bottom = `${window.innerHeight - r.top + gap}px`
      menu.style.maxHeight = `${Math.max(0, above)}px`
   } else {
      menu.style.top = `${r.bottom + gap}px`
      menu.style.maxHeight = `${Math.max(0, below)}px`
   }
   document.addEventListener("keydown", onKey, true)
   document.addEventListener("pointerdown", dismissOutside, true)
   // A scroll under the open menu displaces its context — dismiss (capture: the
   // list surface scrolls the window, but a scrollable article body may not bubble;
   // onScroll ignores the menu's own overflow scroll so the height cap stays usable).
   window.addEventListener("scroll", dismissOutside, true)
   // Focus the container, not the first item — a pointer-opened menu must not
   // paint an item pre-selected (:focus-visible fires on programmatic focus);
   // the arrows (above) enter the items, so Shift+F10 keyboard flows still work.
   menu.tabIndex = -1
   menu.focus()
}

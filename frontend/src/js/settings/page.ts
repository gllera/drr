// settings/page.ts — the Settings page (D206): every user
// setting, this device's and the server's, in one view that fills the screen
// over the reader, opened from the ··· menu's Settings… (and at Shortcuts by
// the `?` key).
//
// What it is. One native <dialog> on dialog.ts (D127), class
// `srr-mdlg srr-settings`, drawn as a page by settings.css (100vw × 100dvh,
// no margin, no radius), never as a box. A top-layer modal so dialog.ts keeps
// doing what it does for every dialog: the reader beneath is inert, its
// keymap and gestures stand down (app.ts's overlayUp counts an open dialog),
// Escape and the browser's cancel are claimed, focus goes back to what had it
// when Settings opened, and the confirmations and previews a section opens
// stack above it. `srr-mdlg` makes manage.css's rules and the kit's notice
// strip work inside it unchanged.
//
// The layout. A header: the way back (on a desktop "Back to reading", which
// closes; on a phone an arrow, which goes up a level), the title, and the
// status readout the ··· menu's footer shows (app.ts's `status`, refilled by
// the same effect through refreshStatus). Below it the section list, two
// captioned groups (This device, Server, all devices), beside the open
// section under the page's heading (its host: types.ts). Phone or desktop is
// split.ts's breakpoint, followed while the page is open: a desktop always
// has a section open (Reading when none was asked for); a phone shows the
// section list alone, or one section full screen.
//
// Moves. Every move goes through move(next, how): Settings opening, another
// section, a sub-view, up a level, closing. It asks the open view's leave
// check first and drops the move on a false answer; while an answer is
// pending no other move starts. Up (Escape, the browser's cancel, the
// phone's arrow) goes from a sub-view to its section's top, on a phone from a
// section to the list, and otherwise closes Settings.
//
// A close the page did not make. The browser may close a modal dialog
// through a cancel it does not let the page cancel (its close-watcher rules).
// When the open view has a leave check, the page shows itself again at once,
// where it was, and asks: a false answer keeps it, a true one closes it for
// good. Without one, the browser's close stands.
//
// Nothing here writes a model atom: the reader settings go through the hooks
// app.ts hands setup().

import { closeDialog, openDialog, showDialog, type DialogOpts } from "../dialog"
import { el } from "../fmt"
import { isSplit, onSplitChange } from "../split"
import { SECTIONS } from "./sections"
import type { ReaderHooks, SectionCtx, SectionDef, SectionId, SectionView } from "./types"

// Where the page is: a section and its sub-view (null = the section's top);
// section null is the phone's section list.
interface Place {
   section: SectionId | null
   sub: string | null
}

// How a move was asked for: Settings opening, another section, a sub-view of
// the same one, up a level (Escape, the cancel, the arrow), closing (Back to
// reading, closeSettings, a browser close the leave check let through).
type How = "open" | "section" | "sub" | "up" | "close"

interface Page {
   dlg: HTMLDialogElement
   // What dialog.ts shows it with, again after a browser close.
   opts: DialogOpts
   hooks: ReaderHooks
   back: HTMLButtonElement
   done: HTMLButtonElement
   status: HTMLElement
   nav: HTMLElement
   rows: Map<SectionId, HTMLButtonElement>
   main: HTMLElement
   heading: HTMLHeadingElement
   place: Place
   // Counts the places drawn: a ctx.closer() is bound to the one it was made
   // in (types.ts), so a late call after any move moves nothing.
   visit: number
   // The open section: its host, its view, and the token its ctx checks, so a
   // disposed view's late call moves nothing.
   host: HTMLElement | null
   view: SectionView | null
   token: object | null
}

// A desktop with no section asked for shows this one.
const DESKTOP_SECTION: SectionId = "reading"
const HEADING_ID = "srr-settings-heading"
const GROUPS: ReadonlyArray<[SectionDef["group"], string]> = [
   ["device", "This device"],
   ["server", "Server, all devices"],
]

let deps: { hooks: ReaderHooks; status: () => HTMLElement } | null = null
let page: Page | null = null
// A leave check's answer is pending: no other move starts.
let asking = false
let following = false

// setup takes app.ts's hooks (the reader settings' writes) and the status
// readout's builder, and follows the split breakpoint from then on.
export function setup(d: { hooks: ReaderHooks; status: () => HTMLElement }): void {
   deps = d
   if (following) return
   following = true
   onSplitChange((on) => {
      const p = page
      if (p === null) return
      // A desktop has no list level: the list widened shows Reading.
      if (on && p.place.section === null) void move({ section: DESKTOP_SECTION, sub: null }, "section")
      else layout(p)
   })
}

// openSettings opens Settings at `section` and its sub-view, or, with no
// section (or one not listed), at Reading on a desktop and the section list
// on a phone. Already open, it is a move there, leave check included.
export function openSettings(section: SectionId | null = null, sub: string | null = null): void {
   const def = SECTIONS.find((s) => s.id === section)
   const next: Place =
      def !== undefined ? { section: def.id, sub } : { section: isSplit() ? DESKTOP_SECTION : null, sub: null }
   const p = page
   void move(next, p === null ? "open" : next.section === p.place.section ? "sub" : "section")
}

// closeSettings closes Settings after the leave check: false when the check
// kept it open.
export function closeSettings(): Promise<boolean> {
   return move(null, "close")
}

export function isSettingsOpen(): boolean {
   return page !== null
}

// refreshStatus refills the open page's header readout in place (the
// pickerStatus effect, after a poll); closed, there is nothing to refill.
export function refreshStatus(): void {
   if (page !== null && deps !== null) page.status.replaceChildren(deps.status())
}

// The one way the page moves (above). next null closes. True once the move
// is made (or there was nothing to do); false when a leave check kept the
// view where it is, or another check was still waiting for its answer.
async function move(next: Place | null, how: How): Promise<boolean> {
   const p = page
   if (p === null) {
      if (next !== null) open(next)
      return true
   }
   if (asking) return false
   if (next !== null && next.section === p.place.section && next.sub === p.place.sub) return true
   const view = p.view
   if (view !== null && view.leaveCheck !== undefined) {
      asking = true
      let ok: boolean
      try {
         ok = await view.leaveCheck()
      } finally {
         asking = false
      }
      if (!ok || page !== p) return false
   }
   if (next === null) shut(p)
   else arrive(p, next, how)
   return true
}

function up(): Promise<boolean> {
   const p = page
   if (p === null) return Promise.resolve(true)
   const { section, sub } = p.place
   if (section !== null && sub !== null) return move({ section, sub: null }, "up")
   if (section !== null && !isSplit()) return move({ section: null, sub: null }, "up")
   return move(null, "up")
}

function open(next: Place): void {
   if (deps === null) throw new Error("settings: setup() has not run")
   page = build(deps.hooks)
   refreshStatus()
   arrive(page, next, "open")
}

// arrive draws `next`: a new section mounted in place of the old one (which is
// disposed), then the sub-view shown, the layout set, and the focus moved
// where the move took it.
function arrive(p: Page, next: Place, how: How): void {
   const left = p.place.section
   p.visit++
   if (next.section !== left) {
      unmount(p)
      if (next.section !== null) mount(p, next.section)
   }
   p.place = next
   p.view?.show(next.sub)
   layout(p)
   // Up to the list: the row of the section just left. A phone's section
   // replaces the list, whose row had the focus: its heading takes it.
   if (how === "up" && next.section === null && left !== null) p.rows.get(left)?.focus()
   else if (how === "section" && next.section !== null && !isSplit()) p.heading.focus()
}

// shut closes the page the shell's way: the view disposed, then the dialog
// closed, which hands the focus back.
function shut(p: Page): void {
   page = null
   unmount(p)
   closeDialog(p.dlg)
}

// The dialog's onClose: after shut, nothing; after a browser close, the
// re-show and the question (above), or the close made final.
function closed(p: Page): void {
   if (page !== p) return
   if (p.view !== null && p.view.leaveCheck !== undefined) {
      showDialog(p.dlg, p.opts)
      if (!asking) void move(null, "close")
      return
   }
   page = null
   unmount(p)
}

function mount(p: Page, id: SectionId): void {
   const def = SECTIONS.find((s) => s.id === id)
   if (def === undefined) return
   p.heading.textContent = def.label
   const host = el("section", "srr-settings-section")
   host.dataset.section = def.id
   host.setAttribute("aria-labelledby", HEADING_ID)
   p.main.append(host)
   const token = {}
   const live = () => page === p && p.token === token
   const ctx: SectionCtx = {
      hooks: p.hooks,
      go: (sub) => {
         if (live()) void move({ section: def.id, sub }, "sub")
      },
      open: (section, sub = null) => {
         if (live()) openSettings(section, sub)
      },
      closer: () => {
         const visit = p.visit
         return () => {
            if (live() && p.visit === visit) void move({ section: def.id, sub: null }, "sub")
         }
      },
   }
   p.host = host
   p.token = token
   p.view = def.mount(host, ctx)
}

function unmount(p: Page): void {
   const { view, host } = p
   p.view = null
   p.token = null
   p.host = null
   view?.dispose()
   host?.remove()
}

// layout shows the parts this layout and this place call for: the way back,
// the list beside the section (desktop) or one of them (phone), and the
// current row.
function layout(p: Page): void {
   const split = isSplit()
   const atList = p.place.section === null
   p.back.hidden = split
   p.done.hidden = !split
   const back = atList ? "Back to reading" : "Back"
   p.back.setAttribute("aria-label", back)
   p.back.title = back
   p.nav.hidden = !split && !atList
   p.main.hidden = atList
   for (const [id, row] of p.rows)
      if (id === p.place.section) row.setAttribute("aria-current", "page")
      else row.removeAttribute("aria-current")
}

function build(hooks: ReaderHooks): Page {
   const back = button("srr-settings-back")
   back.append(arrow())
   back.addEventListener("click", () => void up())
   const done = button("srr-settings-done")
   done.append(arrow(), "Back to reading")
   done.addEventListener("click", () => void move(null, "close"))
   // The way back this layout shows is the first focusable when it opens.
   back.hidden = isSplit()
   done.hidden = !isSplit()
   const title = el("h1", "srr-settings-title")
   title.textContent = "Settings"
   const status = el("div", "srr-settings-status")
   const head = el("div", "srr-settings-head")
   head.append(back, done, title, status)

   const nav = el("nav", "srr-settings-nav")
   nav.setAttribute("aria-label", "Settings sections")
   const rows = new Map<SectionId, HTMLButtonElement>()
   for (const [group, caption] of GROUPS) {
      const box = el("div", "srr-settings-group")
      const cap = el("p", "srr-settings-caption")
      cap.id = `srr-settings-group-${group}`
      cap.textContent = caption
      box.setAttribute("role", "group")
      box.setAttribute("aria-labelledby", cap.id)
      box.append(cap)
      for (const s of SECTIONS) {
         if (s.group !== group) continue
         const row = button("srr-settings-row")
         row.dataset.section = s.id
         const label = el("span", "srr-settings-label")
         label.textContent = s.label
         const sub = el("span", "srr-settings-sub")
         sub.textContent = s.subtitle
         row.append(label, sub)
         row.addEventListener("click", () => openSettings(s.id))
         rows.set(s.id, row)
         box.append(row)
      }
      nav.append(box)
   }
   const heading = el("h2", "srr-settings-heading")
   heading.id = HEADING_ID
   heading.tabIndex = -1
   const main = el("div", "srr-settings-main")
   main.append(heading)
   const body = el("div", "srr-settings-body")
   body.append(nav, main)

   const opts: DialogOpts = { dismiss: () => void up(), onClose: () => closed(p) }
   const p: Page = {
      dlg: openDialog("srr-mdlg srr-settings", [head, body], { ...opts, label: "Settings" }),
      opts,
      hooks,
      back,
      done,
      status,
      nav,
      rows,
      main,
      heading,
      place: { section: null, sub: null },
      visit: 0,
      host: null,
      view: null,
      token: null,
   }
   return p
}

function button(cls: string): HTMLButtonElement {
   const b = el("button", cls)
   b.type = "button"
   return b
}

const SVGNS = "http://www.w3.org/2000/svg"

// The back chevron (stroked by settings.css in the text colour).
function arrow(): SVGSVGElement {
   const svg = document.createElementNS(SVGNS, "svg")
   svg.setAttribute("class", "srr-settings-arrow")
   svg.setAttribute("viewBox", "0 0 24 24")
   svg.setAttribute("aria-hidden", "true")
   const path = document.createElementNS(SVGNS, "path")
   path.setAttribute("d", "M15 18l-6-6 6-6")
   svg.append(path)
   return svg
}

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
// Addresses and history (D206). Every place has an address,
// route.ts's `#settings[/<section>[/<sub>]]`, and the page keeps the
// browser's history in step with its moves, so Back walks back through what
// the operator opened:
// - opening pushes the place's address; another section or sub-view pushes
//   one more entry;
// - up (Escape, the cancel, the arrow, an editor's closer) steps back when
//   the entry below is where it goes, and otherwise rewrites this entry;
// - closing (Back to reading, up from the top, a browser close) goes back past
//   every entry the page wrote, onto the reader's entry beneath them. Opening
//   remembers the reader's hash (the URL's then; for an entry the page takes
//   over, the one app.ts says the reader is on), and app.ts routes nothing
//   when the URL comes back to it (isReaderReturn): the reader is still there.
//   Should the step find no entry to go back to (a depth an entry's state
//   overstates), the page rewrites the entry on screen to that hash, so the
//   reader is never left under a settings address;
// - Back and Forward (popstate) move to the entry's address and write
//   nothing; onto a reader entry (Back past the first one) the page closes.
//   A move from the browser that the leave check refuses pushes the address
//   the page is on back over the entry the browser went to.
// Each entry the page writes carries its depth above the reader's entry in
// its state ({srrSettings: n}), so a reload, or Forward into an earlier
// visit's entries, still knows how far back the reader's entry is. A step
// back lands a task later, with its popstate, while the place is drawn at
// once: the page's history writes go in order (hist), each after the step
// before it has landed, so a move made meanwhile (a Cancel, then another
// editor at once; Done, then Settings again) neither lands before the step
// nor cancels it. A settings
// address the URL took without the page (a reload, a bookmark, the address
// bar) is app.ts's to hand over (showAddress), and so is a reader hash the URL
// left Settings for (leaveSettings): the page takes the entry as it is. A
// section may rewrite the entry on screen to another of its sub-views with no
// move (ctx.settle): an action address (Store & data's `fetch`) is rewritten
// once acted on, so Back, Forward and a reload never act again.
// A desktop has no list level: `#settings` there is Reading.
//
// Nothing here writes a model atom: the reader settings go through the hooks
// app.ts hands setup().

import { closeDialog, openDialog, showDialog, topDialog, type DialogOpts } from "../dialog"
import { el } from "../fmt"
import { settingsHash, settingsOf, type SettingsAddress } from "../route"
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
// the same one, up a level (Escape, the cancel, the arrow, an editor's
// closer), closing (Back to reading, closeSettings, a browser close the leave
// check let through), the browser's own step through history (Back, Forward,
// an address it took: the entry is there already), or the layout widening
// the phone's list to a desktop's Reading (whose address `#settings` is
// already). Each but the last two writes history its own way (step).
type How = "open" | "section" | "sub" | "up" | "close" | "pop" | "fit"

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
   // The depth of the history entry on screen above the reader's (1: the
   // first one the page wrote), and the place each entry from the first holds
   // (undefined: one an earlier visit wrote), for up's step back.
   depth: number
   trail: Array<Place | undefined>
   // The close a step onto a reader entry started, while its leave check is
   // out: app.ts's hashchange for that step waits on the same answer.
   leaving: Promise<boolean> | null
   // The reader's hash beneath the page's entries (location.hash's form; ""
   // for none), remembered at open.
   reader: string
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
// The key of the depth an entry the page wrote carries in its history state.
const STATE = "srrSettings"
// How long a step back may take to land before the writes after it go anyway
// (a step that went nowhere fires no popstate).
const LAND_MS = 1000
const GROUPS: ReadonlyArray<[SectionDef["group"], string]> = [
   ["device", "This device"],
   ["server", "Server, all devices"],
]

let deps: { hooks: ReaderHooks; status: () => HTMLElement } | null = null
let page: Page | null = null
// A leave check's answer is pending: no other move starts.
let asking = false
let following = false
// The page's history writes waiting for a step back to land, and that step's
// number (0: none out).
const writes: Array<() => void> = []
let stepping = 0
let steps = 0
// The reader's hash the last close went back to, until app.ts's hashchange
// for that step asks (isReaderReturn).
let returned: string | null = null

// setup takes app.ts's hooks (the reader settings' writes) and the status
// readout's builder, and follows the split breakpoint and the browser's Back
// and Forward from then on.
export function setup(d: { hooks: ReaderHooks; status: () => HTMLElement }): void {
   deps = d
   if (following) return
   following = true
   onSplitChange((on) => {
      const p = page
      if (p === null) return
      // A desktop has no list level: the list widened shows Reading.
      if (on && p.place.section === null) void move({ section: DESKTOP_SECTION, sub: null }, "fit")
      else layout(p)
   })
   window.addEventListener("popstate", popped)
}

// openSettings opens Settings at `section` and its sub-view, or, with no
// section (or one not listed), at Reading on a desktop and the section list
// on a phone. Already open, it is a move there, leave check included.
export function openSettings(section: SectionId | null = null, sub: string | null = null): void {
   const def = SECTIONS.find((s) => s.id === section)
   const next = def !== undefined ? { section: def.id, sub } : placeOf({ section: null, sub: null })
   const p = page
   void move(next, p === null ? "open" : next.section === p.place.section ? "sub" : "section")
}

// showAddress is app.ts's for a settings address the URL holds or held: a
// hashchange to one (the address bar, a link, Forward into an earlier visit's
// entries, the browser's step onto one of the page's own) and the boot on one.
// When the URL holds the address, the page takes its entry as it is: closed,
// it opens there on that entry (at the depth the entry's state gives, a
// reload's, else 1), remembering `reader` as the reader's hash (the one the
// reader is on beneath: the boot's, or the URL's before the hashchange); open,
// it moves there as the browser's own step, the entry made its own one above
// the page's when the page did not write it. When the URL no longer holds it
// (a bookmark's boot: the entry went to the reader), it is openSettings.
export function showAddress(at: SettingsAddress, reader = ""): void {
   const p = page
   // The page's own step through history is out: the entry is its own.
   if (stepping !== 0) return
   if (settingsOf(location.hash.substring(1)) === null) return openSettings(at.section, at.sub)
   const d = depthOf(history.state)
   if (p === null) return open(placeOf(at), { depth: d ?? 1, reader })
   // A move out waits for its leave check, and decides this entry too.
   if (asking) return
   if (d !== null) return follow(p, at, d)
   const own = p.depth + 1
   hist(() => history.replaceState({ [STATE]: own }, ""))
   follow(p, at, own)
}

// leaveSettings is app.ts's for a reader hash the URL moved to while Settings
// is open (the address bar, Back further than the page's entries): the leave
// check, then closed where the URL already is, with no step through history.
// True once closed (or not open); false when the check kept it, its address
// pushed back over the reader's entry.
export function leaveSettings(): Promise<boolean> {
   return page === null ? Promise.resolve(true) : leave(page)
}

// isReaderReturn tells app.ts's hashchange whether the URL came back to the
// reader's hash the last close remembered (`hash` in location.hash's form):
// the reader is there already, so nothing is routed. Once per close.
export function isReaderReturn(hash: string): boolean {
   const r = returned
   returned = null
   return r !== null && r === hash
}

// isSettingsEntry tells app.ts's boot whether a history entry is one the page
// wrote (a reload of Settings) or not (a bookmark, a typed address).
export function isSettingsEntry(state: unknown): boolean {
   return depthOf(state) !== null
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
// view where it is, or another check was still waiting for its answer. The
// history step comes before the place is drawn, so a move a section makes
// from its show() lands above it.
async function move(next: Place | null, how: How): Promise<boolean> {
   const p = page
   if (p === null) {
      if (next !== null) open(next, null)
      return true
   }
   if (asking) return false
   if (next !== null && same(next, p.place)) return true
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
   if (next === null) shut(p, how !== "pop")
   else {
      step(p, next, how)
      arrive(p, next, how)
   }
   return true
}

// The history step of a move the page makes (above): open, another section
// or a sub-view push; up steps back onto the entry below when that is where it
// goes (the popstate it fires then finds the page there already), and
// otherwise rewrites this entry; the browser's own step and a fit write
// nothing.
function step(p: Page, next: Place, how: How): void {
   if (how === "pop" || how === "fit") return
   if (how !== "up") return write(p, next, p.depth + 1, true)
   const below = p.trail[p.depth - 2]
   if (below === undefined || !same(fit(below), next)) return write(p, next, p.depth, false)
   p.depth--
   travel(-1)
}

// Write the entry at depth `d` for `place`: pushed above the one on screen
// (the entries above it go), or rewriting it.
function write(p: Page, place: Place, d: number, push: boolean): void {
   const url = settingsHash(place.section, place.sub)
   hist(() => history[push ? "pushState" : "replaceState"]({ [STATE]: d }, "", url))
   p.depth = d
   if (push) p.trail.length = d - 1
   p.trail[d - 1] = place
}

// Back past every entry the page wrote, onto the reader's entry (a close).
// A step that finds no entry there (a depth an entry's state overstated) moves
// nothing: the entry on screen, a settings address still, is rewritten to the
// reader's hash, unless Settings opened again meanwhile.
function back(p: Page): void {
   returned = p.reader
   if (p.depth > 0)
      travel(-p.depth, () => {
         if (page !== null || settingsOf(location.hash.substring(1)) === null) return
         returned = null
         history.replaceState(null, "", p.reader !== "" ? p.reader : location.pathname + location.search)
      })
}

// The page's history writes, in order: one waits while a step back is out.
function hist(op: () => void): void {
   writes.push(op)
   while (stepping === 0 && writes.length > 0) writes.shift()!()
}

// A step back through history, as a write: the ones after it wait for its
// popstate (landed), or LAND_MS should none come, and then `missed` runs.
function travel(delta: number, missed?: () => void): void {
   hist(() => {
      const n = ++steps
      stepping = n
      history.go(delta)
      setTimeout(() => {
         if (stepping !== n) return
         landed()
         missed?.()
      }, LAND_MS)
   })
}

function landed(): void {
   stepping = 0
   hist(() => {})
}

// The browser stepped through history (Back, Forward): onto one of the page's
// entries the page moves to its address; onto a reader entry, past the first
// of them, it closes. A settings address the page did not write is app.ts's
// hashchange's to hand over (showAddress).
function popped(): void {
   // The page's own step landed: the page is there already (or closed), and
   // the writes after it go now.
   if (stepping !== 0) return landed()
   const p = page
   if (p === null) return
   const at = settingsOf(location.hash.substring(1))
   if (at === null) return void leave(p)
   const d = depthOf(history.state)
   if (d !== null) follow(p, at, d)
}

// The browser is on the page's entry at depth `d`, holding `at`: the page
// moves there and writes nothing; a refusal (or a check still out) pushes the
// place it is on back over that entry.
function follow(p: Page, at: SettingsAddress, d: number): void {
   const next = placeOf(at)
   p.depth = d
   p.trail[d - 1] = next
   if (same(next, p.place)) return
   void move(next, "pop").then((ok) => {
      if (!ok && page === p) repush(p)
   })
}

// The browser left the page's entries for a reader's: closed where it is,
// after the leave check; a refusal pushes the page's address back.
function leave(p: Page): Promise<boolean> {
   p.leaving ??= move(null, "pop").then((ok) => {
      p.leaving = null
      if (!ok && page === p) repush(p)
      return ok
   })
   return p.leaving
}

function repush(p: Page): void {
   write(p, p.place, (depthOf(history.state) ?? 0) + 1, true)
}

// The depth a history state gives an entry the page wrote, or null for any
// other entry (the reader's, the player's, one the browser made for a typed
// address).
function depthOf(state: unknown): number | null {
   if (typeof state !== "object" || state === null) return null
   const d = (state as Record<string, unknown>)[STATE]
   return typeof d === "number" && Number.isInteger(d) && d >= 1 ? d : null
}

// The place an address names in this layout, and a place made to fit it: a
// desktop has no list level, so section null is Reading there.
function placeOf(at: SettingsAddress): Place {
   return fit({ section: at.section, sub: at.section === null ? null : at.sub })
}
function fit(pl: Place): Place {
   return pl.section === null && isSplit() ? { section: DESKTOP_SECTION, sub: null } : pl
}
const same = (a: Place, b: Place): boolean => a.section === b.section && a.sub === b.sub

function up(): Promise<boolean> {
   const p = page
   if (p === null) return Promise.resolve(true)
   const { section, sub } = p.place
   if (section !== null && sub !== null) return move({ section, sub: null }, "up")
   if (section !== null && !isSplit()) return move({ section: null, sub: null }, "up")
   return move(null, "up")
}

// Open at `next`: its address pushed above the reader's entry, whose hash
// the URL holds (or, while a close's step back to it is still out, the one
// that close remembered); or, with `adopt`, the entry on screen (which holds
// the address) taken at that depth, over the reader's hash it names.
function open(next: Place, adopt: { depth: number; reader: string } | null): void {
   if (deps === null) throw new Error("settings: setup() has not run")
   const p = build(deps.hooks)
   page = p
   refreshStatus()
   if (adopt === null) {
      const here = location.hash
      p.reader = settingsOf(here.substring(1)) === null ? here : (returned ?? "")
      write(p, next, 1, true)
   } else {
      const d = adopt.depth
      p.reader = adopt.reader
      hist(() => history.replaceState({ [STATE]: d }, ""))
      p.depth = d
      p.trail[d - 1] = next
   }
   returned = null
   arrive(p, next, "open")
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
   // Up to the list (or Back to it): the row of the section just left. A
   // phone's section replaces the list, whose row had the focus: its heading
   // takes it. On either layout, a move whose control went with the view it
   // left (a link or a button inside the section, Back or Forward from one of
   // its fields) leaves the focus nowhere: the heading takes it, unless the
   // section placed it itself (D206).
   const upward = how === "up" || how === "pop"
   if (upward && next.section === null && left !== null) p.rows.get(left)?.focus()
   else if ((how === "section" || how === "pop") && next.section !== null && next.section !== left && !isSplit())
      p.heading.focus()
   else if (how !== "open" && next.section !== null && focusLost(p)) p.heading.focus()
}

// The focus is nowhere (<body>, where it falls when the focused control is
// removed), or outside the page while the page is the top dialog: a dialog
// stacked over it keeps its own.
function focusLost(p: Page): boolean {
   const at = document.activeElement
   if (at === null || at === document.body) return true
   return !p.dlg.contains(at) && topDialog() === p.dlg
}

// shut closes the page the shell's way: the view disposed, the dialog closed
// (which hands the focus back), then, unless the browser has left the page's
// entries already, history stepped back past them.
function shut(p: Page, stepBack: boolean): void {
   page = null
   unmount(p)
   closeDialog(p.dlg)
   if (stepBack) back(p)
   else returned = p.reader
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
   back(p)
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
      // Leaving an editor is up: Back after a Save or a Delete never opens
      // the editor again.
      closer: () => {
         const visit = p.visit
         return () => {
            if (live() && p.visit === visit) void move({ section: def.id, sub: null }, "up")
         }
      },
      // The entry on screen rewritten to another sub-view, with no move.
      settle: (sub) => {
         if (!live() || p.place.section !== def.id) return
         const place = { section: def.id, sub }
         if (same(place, p.place)) return
         p.place = place
         write(p, place, p.depth, false)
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
      depth: 0,
      trail: [],
      leaving: null,
      reader: "",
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

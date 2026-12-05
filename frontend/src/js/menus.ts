// menus.ts — the two anchored menus and the marks behind one of them.
//
// The SETTINGS menu is the ··· button's card (.srr-settings, the phone list's
// left edge and the split list pane's controls), in four groups by scope: this
// lane (search, mark all read), this device (the reading and image-proxy
// dialogs, the category-mode toggle), the server (the three management surfaces — the picker's Manage
// mode, Recipes, Maintenance; admin-integration design §4) and help (the
// shortcuts card), then Settings…, the full-page Settings view, over the
// freshness status footer. The
// MARK menu is the reader's next pill: mark all read and mark unread,
// deliberately off the visible chrome. Both are built fresh per open by
// dropdown.showContextMenu, so nothing here re-renders in place.
//
// It also owns mark-all-read's undo snackbar (RDR-13): the marks themselves are
// nav's (the overlay and the outbox, design §5), and every surface they move is
// an effect over model.readRev / model.stateRev. Imports search-ui (the
// settings menu's search row points at it) but never reader.ts or app.ts:
// everything app-level arrives through MenuDeps.
import {
   bindPressMenu,
   showContextMenu,
   showImgProxyDialog,
   showReadingDialog,
   showShortcutsDialog,
   type MenuItem,
} from "./dropdown"
import { el } from "./els"
import { showCategoriesDialog } from "./manage/categories"
import { showMaintenanceDialog } from "./manage/maintenance"
import { showRecipesDialog } from "./manage/recipes"
import * as nav from "./nav"
import * as picker from "./picker"
import { enterSearch } from "./search-ui"
import { openSettings } from "./settings/page"

export interface MenuDeps {
   // The retryable error popup (the pin row's only app-level need).
   showError: (e: unknown, retry?: () => void) => void
   // The transient, focus-free notice — mark-all-read's undo.
   showSnackbar: (text: string, action?: { label: string; run: () => void }) => void
   hideSnackbar: () => void
}

let d: MenuDeps

export function setup(deps: MenuDeps): void {
   d = deps
}

// Mark all read (spec §5.2, design §7.4): every member of the lane up to the
// newest card shown, never the arrivals above it. The rows stay and read as
// read (D32); the snackbar's Undo restores the rendering the lane had before
// (RDR-13: an op not yet sent is cancelled, a sent one is answered with the
// opposite marks). Absent where nav offers nothing to mark (★ Saved, search,
// a lane that has shown no card yet).
function markAllRead(): void {
   const h = nav.markLaneRead()
   if (h === null) return
   d.showSnackbar("Marked as read", {
      label: "Undo",
      run: () => {
         d.hideSnackbar()
         h.undo()
      },
   })
}

// The mark menu — both marks live behind a secondary gesture (right-click /
// long-press / the keyboard menu key), deliberately off the visible chrome:
// occasional actions don't earn a button. Its one anchor is the reader's next
// pill, the readout of what they change. The lane capsule's name is
// deliberately NOT an anchor — it's the picker's opener (and a swipe
// surface), and a second meaning there would shadow the browser's own menu.
// With nothing to offer (no article open, a set lane), the gesture falls
// through to the browser's own menu.
// "Mark unread" acts on the article on screen only (spec §5.2); the reader's
// `u` key is the same act.
function markMenuItems(): MenuItem[] {
   const items: MenuItem[] = []
   if (nav.canMarkLaneRead()) items.push({ label: "Mark all read", action: markAllRead })
   if (nav.currentChron() >= 0) items.push({ label: "Mark unread", action: () => nav.markCurrentUnread() })
   return items
}

// Wire one mark-menu anchor — dropdown.bindPressMenu owns the secondary-gesture
// wiring (right-click / long-press / menu key, and its platform quirks).
export function bindMarkMenu(anchor: HTMLElement): void {
   bindPressMenu(anchor, markMenuItems)
}

// ── Management dialogs ────────────────────────────────────────────────────────

// Recipes and Maintenance are native <dialog>s (manage/kit.ts) opened from
// this menu; there is no admin page. Each reads the overview snapshot when it
// opens and notices a failed read itself, so the items fire and forget. The
// third management surface, the feed editor, is the picker's (Manage mode):
// "Manage feeds…" opens the picker with that mode already pressed.

// ── Filter picker & settings menu ─────────────────────────────────────────────

// The ··· button's anchored settings menu — everything the retired config
// surface owned minus the filter picker (its own overlay now, opened from the
// lane capsule's name), the Show-read toggle (moved to the picker's header) and
// the category mode (the picker's list switch, D152).
// Four groups and Settings…, separated by rules and ordered by how often each
// is reached for:
//
//   this lane     Search articles… · [Mark all as read]
//   this device   Reading… · Image proxy…  (device preferences)
//   the server    Manage feeds… · Recipes… · Maintenance…  (operator surfaces,
//                 writes shared config — set apart from the device rows above)
//   help          Shortcuts and gestures…, next to the status footer (freshness,
//                 version), so the tail reads as "about"
//   Settings…     the full-page Settings view (settings/page.ts)
//
// Items derive fresh on every open (the mark gate), so nothing needs
// re-rendering in place.
function settingsMenuItems(): MenuItem[] {
   const items: MenuItem[] = [
      // Search leaves the menu for the list with the search bar open. Always
      // available: the server searches (spec §4.3), there is no index to wait for.
      { label: "Search articles…", action: () => void enterSearch() },
   ]
   // The visible home of mark all read, which otherwise lives only behind a
   // long-press on the READER's next pill — a gesture nobody finds, on a surface
   // this menu isn't even on. Same function, same undo, same gate and scope (the
   // lane the list is showing); absent where it would do nothing.
   if (nav.canMarkLaneRead()) items.push({ label: "Mark all as read", action: markAllRead })
   items.push(
      { separator: true },
      { label: "Reading…", action: showReadingDialog },
      { label: "Image proxy…", action: showImgProxyDialog },
      { separator: true },
      { label: "Manage feeds…", action: () => picker.openManage() },
      { label: "Recipes…", action: () => void showRecipesDialog() },
      { label: "Categories…", action: () => void showCategoriesDialog() },
      { label: "Maintenance…", action: () => void showMaintenanceDialog() },
      { separator: true },
      // The shortcuts card's pointer home (RDR10). `?` opens the same card, but a
      // shortcut is the one place a keymap must not be the ONLY way in. It also
      // lists the touch gestures, each of which is otherwise invisible.
      { label: "Shortcuts and gestures…", action: showShortcutsDialog },
      // The full-page Settings view (D206), last, after its own
      // rule: every setting above moves into it, section by section.
      { separator: true },
      { label: "Settings…", action: () => openSettings() },
   )
   return items
}

// The footer node of the open settings menu, kept so the pickerStatus effect
// can refresh the readout in place while the menu is up; stale once the menu
// closes (isConnected gates the refill).
let settingsStatus: HTMLElement | null = null

export function openSettingsMenu(): void {
   const footer = document.createElement("div")
   picker.renderStatus(footer)
   settingsStatus = footer
   showContextMenu(el.settings, settingsMenuItems(), { footer })
}

// Refill an OPEN settings menu's status footer in place — the pickerStatus
// effect, after a poll. A closed menu's footer is disconnected and skipped (it
// rebuilds on the next open).
export function refreshSettingsStatus(): void {
   if (settingsStatus?.isConnected) picker.renderStatus(settingsStatus)
}

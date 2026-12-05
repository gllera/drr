// settings/types.ts — the contract between the Settings page (page.ts) and
// its sections (D206). One module per section under settings/,
// listed in sections.ts; the page mounts the open one into a host of its own
// and disposes it when the operator leaves it (another section, the phone's
// section list, Settings closing). A section keeps no state between visits
// but what is stored (the server, localStorage).
//
// The host. Per mount the page makes a fresh
//    <section class="srr-settings-section" data-section="<id>">
// below the page's own heading, an <h2> holding the section's label, which
// names the host (aria-labelledby): the heading is the PAGE's, never the
// section's, so a section draws no title of its own. The host is the
// section's alone: it may replace its children at will, and adds its old
// dialog's class (`categories`, `recipes`, `config`, …) so manage.css's
// descendant rules keep matching inside the page (`dialog.srr-mdlg` is the
// page itself). Its own CSS goes in settings.css, in its marked region.
//
// Moves. Every move — Settings opening, another section, a sub-view, up a
// level, closing — goes through the page, which asks the open view's
// leaveCheck first (when it has one), then disposes it or shows the next
// sub-view. A section never moves itself but through its ctx. While a leave
// check's answer is pending the page starts no other move: Escape, the back
// arrow and the section list do nothing until it answers (a section that
// asks its question in the page handles its own keys there).
//
// Editors in place. A section that draws one of the kit's forms as a
// sub-view (an item's editor) leaves it through ctx.closer(), never a bare
// `() => ctx.go(null)`: the kit calls its Closer after a request's round trip,
// and only closer() is bound to the visit it was made for.
//
// Addresses. Every place has one, `#settings/<section>[/<sub>]` (route.ts),
// and each move writes the browser's history (page.ts). A sub-view that is an
// action, not a view (Store & data's `fetch`, which starts a Fetch all), calls
// ctx.settle() once it has acted, so the entry on screen no longer names the
// action and Back, Forward or a reload never act again.

export type SectionId = "reading" | "shortcuts" | "feeds" | "categories" | "recipes" | "store" | "config"

// The reader settings a section changes through app.ts, which no module
// imports: each is the lane sheet's own write plus the reader's
// reconciliation (a reader placeholder re-derived). Nothing under settings/
// writes a model atom.
export interface ReaderHooks {
   setShowRead(on: boolean): void // on = show read articles (nav.setUnreadOnly(!on))
   setCategoryMode(on: boolean): void
   setMinTier(t: number): void // 0..3
}

export interface SectionCtx {
   readonly hooks: ReaderHooks
   // Move within this section; null = its top. The page asks the leave check,
   // then calls view.show(sub). A move to where the section already is does
   // nothing.
   go(sub: string | null): void
   // Move to another section (or another sub-view of this one).
   open(section: SectionId, sub?: string | null): void
   // A Closer for an editor drawn in place (manage/kit.ts's dialogRow,
   // saveDialog, confirmDelete's `from`): a function that goes up to this
   // section's top from the visit of the sub-view on screen when closer() was
   // called (call it in show or mount), and moves nothing once that visit is
   // over: another sub-view, the same one opened again, another section,
   // Settings closed. Up, as Escape: the browser's history steps back onto the
   // top's entry when that is the one below, and otherwise the editor's entry
   // is rewritten to the top's, so Back after a Save never opens the editor
   // again. A Save or a Delete calls its closer after the request's round
   // trip, so a plain `() => ctx.go(null)` could pull the operator out of the
   // editor they opened meanwhile.
   closer(): () => void
   // Rewrite the entry on screen to this section's `sub` (null = its top)
   // with no move: no leave check, no show(), no new history entry. For an
   // action address once acted on (above); nothing once the section is gone.
   settle(sub: string | null): void
}

export interface SectionView {
   // Draw that sub-view (null = the section's top): called once after mount,
   // then on every move within the section.
   show(sub: string | null): void
   // Leaving the section or closing Settings: stop streams, unwatch, drop
   // listeners. The page removes the host itself.
   dispose(): void
   // Asked before any move away from where the view is; false = stay (the
   // operator kept editing). Absent: every move goes on.
   leaveCheck?(): Promise<boolean>
}

export interface SectionDef {
   id: SectionId
   label: string
   group: "device" | "server"
   subtitle: string // the phone list's second line
   mount(host: HTMLElement, ctx: SectionCtx): SectionView
}

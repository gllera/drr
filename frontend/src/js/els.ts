// els.ts — the static DOM reference map: every node index.html declares that the
// app's controllers touch, resolved once at module load.
//
// A LEAF module (no imports), like keys.ts and urlish.ts, for the same reason
// those exist: reader.ts, pin-ui.ts, search-ui.ts and menus.ts all need these
// refs, and reaching back into app.ts for them would point the module graph at
// the orchestrator and break the acyclic property the rest of the frontend is
// built on. Nothing here has behaviour — it is one lookup table, so it is also
// the cheapest possible shared owner.
// One assertion instead of 47. Every entry below is "this selector, cast to
// what index.html declares"; writing that cast per line meant 47 unchecked
// assertions to keep honest, and the plain-HTMLElement majority had to restate
// the type for nothing. The cast still lives here — it just lives ONCE.
const q = <T extends Element = HTMLElement>(sel: string): T => document.querySelector(sel) as T

export const el = {
   article: q(".srr-reader"),
   listView: q(".srr-list"),
   picker: q(".srr-picker"),
   back: q<HTMLButtonElement>(".srr-back"),
   // The Read pill (the phone list's right edge) and its lane count.
   openReader: q<HTMLButtonElement>(".srr-open-reader"),
   readCount: q(".srr-read-count"),
   title: q(".srr-title"),
   content: q(".srr-content"),
   // The article's permalink, ↗ on the kicker line (D132).
   openOriginal: q<HTMLAnchorElement>(".srr-open-original"),
   prev: q<HTMLButtonElement>(".srr-prev"),
   next: q<HTMLButtonElement>(".srr-next"),
   nextCount: q(".srr-next-count"),
   // The floating controls' ··· (the settings menu's anchor) and the lane
   // capsule: its box (the lane's tint and filter flag), the name that opens
   // the picker, the label inside it, and the ‹ › edges.
   settings: q<HTMLButtonElement>(".srr-settings"),
   lane: q(".srr-lane"),
   laneName: q<HTMLButtonElement>(".srr-lane-name"),
   laneLabel: q(".srr-lane-label"),
   lanePrev: q<HTMLButtonElement>(".srr-lane-prev"),
   laneNext: q<HTMLButtonElement>(".srr-lane-next"),
   source: q(".srr-source"),
   // The byline under the headline: the dateline and the tier's filled dots
   // after it (D225).
   byline: q(".srr-byline"),
   bylineTier: q(".srr-byline-tier"),
   date: q(".srr-date"),
   searchbar: q(".srr-searchbar"),
   searchInput: q<HTMLInputElement>(".srr-search-input"),
   searchClear: q<HTMLButtonElement>(".srr-search-clear"),
   searchNote: q(".srr-search-note"),
   // The article's actions: ★ and Keep unread on the masthead's kicker line
   // (D97 addendum 2), the Summary toggle (D168) on the byline's (D225).
   summaryToggle: q<HTMLButtonElement>(".srr-summary-toggle"),
   save: q<HTMLButtonElement>(".srr-save"),
   keepUnread: q<HTMLButtonElement>(".srr-keep-unread"),
   popupText: q(".srr-popup-text"),
   popupRetry: q<HTMLButtonElement>(".srr-popup-retry"),
   popupClose: q(".srr-popup-close"),
   popup: q<HTMLDialogElement>(".srr-popup"),
   snackbar: q(".srr-snackbar"),
   snackbarText: q(".srr-snackbar-text"),
   snackbarAction: q<HTMLButtonElement>(".srr-snackbar-action"),
   // RDR16 — the mini-player bar. `playerMedia` is the host the live <audio>/
   // <video> is MOVED into when its article stops being rendered, so it is the
   // one ref here that owns a node rather than just reading one.
   player: q(".srr-player"),
   playerMedia: q(".srr-player-media"),
   // The fullscreen button over the video thumbnail (player/view.ts).
   playerExpand: q<HTMLButtonElement>(".srr-player-expand"),
   playerTitle: q<HTMLButtonElement>(".srr-player-title"),
   playerSource: q(".srr-player-source"),
   playerName: q(".srr-player-name"),
   playerSeek: q(".srr-player-seek"),
   playerSeekFill: q(".srr-player-seek-fill"),
   playerToggle: q<HTMLButtonElement>(".srr-player-toggle"),
   playerBack: q<HTMLButtonElement>(".srr-player-back"),
   playerFwd: q<HTMLButtonElement>(".srr-player-fwd"),
   playerTime: q(".srr-player-time"),
   playerPrev: q<HTMLButtonElement>(".srr-player-prev"),
   playerNext: q<HTMLButtonElement>(".srr-player-next"),
   playerDuration: q(".srr-player-duration"),
   playerList: q(".srr-player-list"),
   playerCount: q(".srr-player-count"),
   playerEmpty: q(".srr-player-empty"),
   playerClose: q<HTMLButtonElement>(".srr-player-close"),
   // The player dock — the floating corner circle, the folded player (player/view.ts).
   playerDock: q<HTMLButtonElement>(".srr-player-dock"),
}

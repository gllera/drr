// design.ts — a dev-only control panel that drives the REAL app (booted by
// design-boot.ts) so Claude can see every visual state. It imports no app module
// but the pure route.ts (so the unit tests can import it without self-booting
// app.ts): it navigates by setting location.hash (the app's hashchange router
// reacts) and forces transient/interaction-only states by toggling the SAME CSS classes
// app.ts/list.ts use. So what the harness shows is the real rendering — no mock
// components, nothing to drift. It writes no storage either: ★ Saved lives on
// the server, and the fixture generator seeds it through the API.

import { SAVED_TOKEN, SEARCH_PREFIX, tokensSuffix } from "./route"

// ---- State jumps -----------------------------------------------------------

export type DesignState =
   | { kind: "list" }
   | { kind: "saved" }
   | { kind: "filter"; token: string }
   | { kind: "search"; query: string }
   | { kind: "reader"; pos: number; token?: string }

// The app's own hash grammar, `#pos[!tokens]`, spelled by route.ts: the search
// filter mode rides as the `q:<query>` token.
export function stateHash(s: DesignState): string {
   switch (s.kind) {
      case "list":
         return "#"
      case "saved":
         return "#" + tokensSuffix([SAVED_TOKEN])
      case "filter":
         return "#" + tokensSuffix([s.token])
      case "search":
         return "#" + tokensSuffix([SEARCH_PREFIX + s.query])
      case "reader":
         return "#" + s.pos + tokensSuffix(s.token ? [s.token] : [])
   }
}

// ---- Transient / interaction-only states -----------------------------------

// Each transient is the real class(es) the app would add for that state, plus an
// optional text fill. The table drives both forcing and clearing — adding a
// state is one entry, never a switch arm + a separate class list to keep in sync.
export interface Transient {
   id: string
   label: string
   apply: { sel: string; cls: string }[]
   text?: { sel: string; value: string }
}

export const TRANSIENTS: Transient[] = [
   {
      // The popup is a <dialog> the app shows by its open attribute (showModal,
      // dialog.ts); `srr-popup-demo` is the class-only stand-in design.css
      // gives the same display.
      id: "error",
      label: "Error popup",
      apply: [{ sel: ".srr-popup", cls: "srr-popup-demo" }],
      text: { sel: ".srr-popup-text", value: "Sample error: the server answered HTTP 503." },
   },
   {
      id: "bell-left",
      label: "Reader edge bell ◀",
      apply: [
         { sel: ".srr-reader", cls: "srr-bell-left" },
         { sel: ".srr-prev", cls: "srr-edge-pulse" },
      ],
   },
   {
      id: "bell-right",
      label: "Reader edge bell ▶",
      apply: [
         { sel: ".srr-reader", cls: "srr-bell-right" },
         { sel: ".srr-next", cls: "srr-edge-pulse" },
      ],
   },
   {
      id: "broken-media",
      label: "Collapsed broken media",
      apply: [{ sel: ".srr-content img, .srr-content video", cls: "srr-broken" }],
   },
   {
      // The podcast mini-player up over the toolbar (RDR16). Its real
      // visibility switch is the `hidden` attribute player.ts toggles, which
      // this table cannot express — the design-shots screenshotter replays the
      // same apply/text recipe inside the page, so anything beyond a class
      // toggle plus one text fill would show in the panel and be blank in every
      // shot. So the pair below: `srr-playing` is the REAL app class (it is
      // what lifts the reading surface's bottom clearance over the second row
      // of chrome, so the shot shows the true coexistence), and
      // `srr-player-demo` is the harness stand-in for "player.ts un-hid the bar
      // and filled it" — design.css gives it visibility, the source eyebrow, a
      // time readout and a part-played seek fill. The episode title rides the
      // real text channel below, so what the shot shows ellipsizing is real
      // text overflow.
      id: "player",
      label: "Podcast player",
      apply: [
         { sel: ".srr-player", cls: "srr-player-demo" },
         { sel: "body", cls: "srr-playing" },
      ],
      text: { sel: ".srr-player-name", value: "Episode 214 — What a static store actually buys you" },
   },
]

export function forceTransient(id: string, root: Document): void {
   const t = TRANSIENTS.find((x) => x.id === id)
   if (!t) return
   if (t.text) {
      const el = root.querySelector(t.text.sel)
      if (el) el.textContent = t.text.value
   }
   for (const a of t.apply) root.querySelector(a.sel)?.classList.add(a.cls)
}

export function clearTransients(root: Document): void {
   const classes = new Set(TRANSIENTS.flatMap((t) => t.apply.map((a) => a.cls)))
   for (const c of classes) root.querySelectorAll("." + c).forEach((el) => el.classList.remove(c))
}

// ---- Optional curated targets (emitted by the fixture generator) -----------

// Every position is an article id: the fixture's ids skip where its deleted
// feed's articles were, so nothing here is an offset.
export interface DesignTargets {
   ferrToken?: string // a feed id (as string) whose ferr is set
   longTitlePos?: number // the deliberately long-titled article
   sampleTag?: string // a tag that groups multiple feeds
   richPos?: number // the long, element-rich article (typography grounding)
   rtlPos?: number // the right-to-left (Arabic) article
   dealPos?: number // the AI deal card: two offers and an in-store one (D140)
   summaryPos?: number // an article that opens on its summary card (D156)
   newestPos?: number // the newest article
}

// "Reader (newest)" without a fixture: past every id, so the reader answers
// with the lane's own landing.
export const NEWEST_FALLBACK = 2147483647

async function loadTargets(): Promise<DesignTargets> {
   try {
      const res = await fetch("design.json", { cache: "no-store" })
      if (!res.ok) return {}
      return (await res.json()) as DesignTargets
   } catch {
      return {}
   }
}

// ---- Panel -----------------------------------------------------------------

function go(s: DesignState): void {
   clearTransients(document)
   location.hash = stateHash(s)
}

function button(label: string, onClick: () => void): HTMLButtonElement {
   const b = document.createElement("button")
   b.type = "button"
   b.className = "srr-design-btn"
   b.textContent = label
   b.addEventListener("click", onClick)
   return b
}

function group(title: string, ...kids: HTMLElement[]): HTMLElement {
   const g = document.createElement("div")
   g.className = "srr-design-group"
   const h = document.createElement("div")
   h.className = "srr-design-group-title"
   h.textContent = title
   g.append(h, ...kids)
   return g
}

function setTheme(mode: "auto" | "light" | "dark"): void {
   // Explicit override via color-scheme on the root; "auto" clears it and defers
   // back to prefers-color-scheme.
   document.documentElement.style.colorScheme = mode === "auto" ? "" : mode
}

export function buildPanel(targets: DesignTargets): HTMLElement {
   const panel = document.createElement("div")
   panel.className = "srr-design-inner"

   const surfaces = group(
      "Surfaces",
      button("List", () => go({ kind: "list" })),
      button("Reader (newest)", () => go({ kind: "reader", pos: targets.newestPos ?? NEWEST_FALLBACK })),
      button("★ Saved", () => go({ kind: "saved" })),
      button("Search 'a'", () => go({ kind: "search", query: "a" })),
   )

   const curated = group("Curated states")
   if (targets.sampleTag)
      curated.append(button(`Tag: ${targets.sampleTag}`, () => go({ kind: "filter", token: targets.sampleTag! })))
   if (targets.ferrToken)
      curated.append(button("Feed w/ error", () => go({ kind: "filter", token: targets.ferrToken! })))
   if (targets.longTitlePos != null)
      curated.append(button("Long title", () => go({ kind: "reader", pos: targets.longTitlePos! })))
   if (targets.richPos != null)
      curated.append(button("Rich article", () => go({ kind: "reader", pos: targets.richPos! })))
   if (targets.rtlPos != null) curated.append(button("RTL article", () => go({ kind: "reader", pos: targets.rtlPos! })))
   if (targets.dealPos != null) curated.append(button("Deal card", () => go({ kind: "reader", pos: targets.dealPos! })))
   if (targets.summaryPos != null)
      curated.append(button("Summary", () => go({ kind: "reader", pos: targets.summaryPos! })))
   if (curated.childElementCount === 1) curated.append(disabledNote("run `make design-fixture`"))

   const transients = group(
      "Transient",
      ...TRANSIENTS.map((t) => button(t.label, () => forceTransient(t.id, document))),
   )
   transients.append(button("Clear", () => clearTransients(document)))

   const theme = group(
      "Theme",
      button("Auto", () => setTheme("auto")),
      button("Light", () => setTheme("light")),
      button("Dark", () => setTheme("dark")),
   )

   panel.append(surfaces, curated, transients, theme)
   return panel
}

function disabledNote(text: string): HTMLElement {
   const n = document.createElement("span")
   n.className = "srr-design-note"
   n.textContent = text
   return n
}

// ---- Boot ------------------------------------------------------------------

async function mount(): Promise<void> {
   const host = document.getElementById("srr-design-panel")
   if (!host) return
   const targets = await loadTargets()
   host.replaceChildren(buildPanel(targets))
}

// app.ts dispatches srr:ready after init(). Mount on that event, and once now as
// a fallback so the theme + transient controls still work if the app errored
// before srr:ready (this module is a deferred entry, so the DOM is already
// parsed). mount() is idempotent (replaceChildren), so the double-fire is fine.
// The `typeof document` guard lets node-env importers (the screenshotter) load
// this module for its exports without tripping over the boot block.
if (typeof document !== "undefined" && document.getElementById("srr-design-panel")) {
   document.addEventListener("srr:ready", () => void mount())
   void mount()
}

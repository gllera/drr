// article-view.ts — the PURE article fill: masthead fields and content nodes, for
// a caller-supplied set of DOM nodes.
//
// It exists because there are now TWO article surfaces: the real reader
// (index.html's .srr-reader, filled by reader.ts) and the pager's preview page
// (built in JS by pager.ts). Both must produce byte-identical layout — same
// classes, same lang stamp, same sanitizer — because the carousel's handoff
// swaps one for the other and any difference shows up as a visible jump.
// One function each, so there is one place for that to be true.
//
// A LEAF module by the els.ts/urlish.ts rule: it takes its nodes as arguments
// rather than importing `el`, which is exactly what makes it reusable for a
// surface index.html never declared. No controller imports.
import * as data from "./data"
import { readerDateline, stampSrc } from "./fmt"
import { type IArticleWire } from "./format.gen"
import { linkHref, sanitizeFragment } from "./sanitize"
import { tierDots } from "./tier"

// An article surface's media elements IN ORDER — the positional identity FEB2's
// harvest/restore (reader.ts), the mini-player's adopt/rehome and the queue
// chips (player.ts) all pair state on. ONE spelling of the enumeration, because
// an index pairing computed over two selectors that differ by one element
// misaligns every saved position after it.
export function mediaList(root: ParentNode): HTMLMediaElement[] {
   return [...root.querySelectorAll<HTMLMediaElement>("audio,video")]
}

// Run `fn` once a media element knows its metadata — now if it already does,
// else at its `loadedmetadata`. currentTime is only settable from then on (before
// it the write is dropped, or throws in some engines) and the duration arrives
// with it, so FEB2's restore and the player's seeks all wait on this one gate.
export function whenMetadata(m: HTMLMediaElement, fn: () => void): void {
   if (m.readyState >= HTMLMediaElement.HAVE_METADATA) fn()
   else m.addEventListener("loadedmetadata", fn, { once: true })
}

// The nodes one article surface owns. The real reader passes its `el` refs; the
// pager passes the ones it built. Same shape, same classes, same CSS.
export interface ArticleRefs {
   root: HTMLElement
   // The ↗ permalink among the reader's actions; the pager's preview has none.
   open?: HTMLAnchorElement
   source: HTMLElement
   // The byline under the headline (D225): the dateline, the tier's
   // filled dots after it, and on the reader the Summary toggle laid over its
   // right end.
   byline: HTMLElement
   // The byline's relevance dots, after the dateline (D189); the pager's
   // preview has them too, and a surface without the node paints none.
   tier?: HTMLElement
   date: HTMLElement
   title: HTMLElement
   content: HTMLElement
}

// `feed` is read for one field only, `nt`; the reader and the pager both pass the
// resident state's Feed.
export function paintMasthead(
   refs: ArticleRefs,
   article: IArticleWire,
   feed: { readonly nt?: boolean } | undefined,
   base: URL,
   tier: number | null = null,
): void {
   // Titleless feeds (Telegram-style: the title is just the content's first line)
   // hide the <h1> so the body isn't shown twice.
   refs.root.classList.toggle("srr-reader-titleless", !!feed?.nt)
   // An article that opens on its summary shows the Summary toggle, whose
   // column the byline reserves (D168, D225): on the pager's preview
   // too, which has no toggle, so its byline lays out as the reader's does.
   const summarized = hasSummary(article)
   refs.root.classList.toggle("srr-reader-summarized", summarized)
   // Key the masthead to the article's source color (same ramp as the list rails).
   stampSrc(refs.root, article.f)
   // The kicker is the source alone, the dateline the byline's (D225);
   // the feed's tag is not shown (D133: the lane capsule names a tag lane).
   refs.source.textContent = data.feedTitle(article.f)
   // The tier is the card's, not the article member's (D189): the
   // caller passes the card the reader opened; unscored paints nothing.
   // The byline keeps the glyph's filled dots alone, so their count is the
   // tier, and a skip, which fills none, paints nothing either (D225):
   // the span is hidden, so a screen reader hears no tier for it, as for an
   // unscored article; a shown span keeps the glyph's name.
   if (refs.tier) {
      const dots = tierDots(tier)
      refs.tier.replaceChildren(...[...dots.children].filter((i) => i.classList.contains("on")))
      refs.tier.hidden = dots.hidden || tier === 0
      for (const a of ["role", "aria-label"]) {
         const v = dots.getAttribute(a)
         if (v === null) refs.tier.removeAttribute(a)
         else refs.tier.setAttribute(a, v)
      }
   }
   // t/l are omitempty on the wire — an untitled article must not render "undefined"
   refs.title.textContent = article.t ?? ""

   // The link is article content, so it takes the sanitizer's own rule for an
   // <a href> (sanitize.ts linkHref): no javascript:/data:/vbscript:/file: in case the
   // writer pipeline let one through, and nothing on the page's or the store's
   // server — where a click would reach the admin API with the session cookie —
   // but an asset key. The ↗ is the one permalink (D132; the headline is
   // text): an href makes it a link, and without one it is hidden.
   const safeLink = article.l ? linkHref(article.l, base) : null
   if (refs.open) {
      if (safeLink) refs.open.href = safeLink
      else refs.open.removeAttribute("href")
      refs.open.hidden = !safeLink
   }

   // p is omitted (=> undefined) when the writer couldn't parse a date.
   const published = article.p ?? 0
   const dateline = published ? readerDateline(published) : null
   refs.date.textContent = dateline ? dateline.text : ""
   refs.date.title = dateline ? dateline.title : ""
   refs.date.hidden = !published
   // The byline takes no room with nothing to show: no date, no dots and no
   // Summary toggle, whose line it is (D225).
   refs.byline.hidden = refs.date.hidden && (refs.tier?.hidden ?? true) && !summarized
}

// The article's own language (`g` on the wire). Without it the surface inherits
// <html lang="en">: a screen reader pronounces a Spanish body in an English
// voice, and `hyphens: auto` (styles.css, active on .srr-content) applies English
// patterns. The fallback is lang="" — which declares the language UNKNOWN, not
// "inherit"; REMOVING the attribute would inherit and do exactly that.
//
// dir=auto lets the browser infer direction from the first strong character,
// which is the only honest answer when the feed declares none — without it an
// undeclared-RTL body renders LTR.
//
// This is separate from buildContent because it stamps the HOST, which each
// surface owns, and because both surfaces must apply it identically: different
// hyphenation means different line breaking, which means the carousel handoff
// would shift text under the reader's eye.
export function stampContentHost(host: HTMLElement, article: IArticleWire): void {
   host.lang = article.g ?? ""
   host.dir = "auto"
}

// The content nodes. Adopting sanitized nodes directly (rather than an innerHTML
// string round-trip) is what keeps a prev/next step from re-parsing the article.
//
// An article whose member carries `s` (its summary card, D156) gets two panes
// instead (summarizedContent), always opening on Summary: the state lives in
// the nodes built here and nowhere else, so every build — the reader's next
// landing, a return to an article left on Original, the pager's pre-rendered
// neighbour — opens on Summary again. The switch is the byline's Summary
// toggle (D168), which reads and flips them through summaryShown and
// toggleSummary. One without `s` is exactly the article it was before
// summaries existed.
//
// A digest edition, whose member carries its window's ids as `dw`
// (D167), gets its action after the body (digestAction).
export function buildContent(article: IArticleWire, base: URL, opts: { inert: boolean }): DocumentFragment {
   const frag = document.createDocumentFragment()
   // An article without `c` (absent at runtime despite its string type) gets
   // the "no longer stored" state below instead of the literal "undefined"
   // sanitizeFragment(undefined) would produce.
   if (article.c == null) frag.append(expiredTombstone())
   else if (article.s) frag.append(...summarizedContent(article.s, article.c, base))
   else frag.append(sanitizeFragment(article.c, base))
   if (opts.inert) makeMediaInert(frag)
   if (article.dw !== undefined && article.dw.length > 0) frag.append(digestAction(article.dw.length))
   return frag
}

// The digest action's label, offered or done (D167): `n` is the
// window's size, every article the edition was written from, cited or not.
export function digestReadLabel(n: number, done: boolean): string {
   const what = n === 1 ? "the 1 article" : `the ${n} articles`
   return `${done ? "Marked" : "Mark"} ${what} of this digest read`
}

// "Mark the N articles of this digest read" (D167): the button alone,
// offered, with no listener. digest-read.ts paints its state and wires the
// reader's; built here so the pager's inert preview lays it out exactly as the
// reader does. Its classes are ours: both sanitizers strip `class` from
// article HTML, so no feed's markup can pose as it. Reader chrome inside the
// article's host, so it declares its own lang and dir: a dir attribute also
// keeps its English out of the host's dir=auto scan.
function digestAction(n: number): HTMLElement {
   const box = document.createElement("div")
   box.className = "srr-digest-read"
   box.lang = document.documentElement.lang
   box.dir = "ltr"
   const btn = document.createElement("button")
   btn.type = "button"
   btn.className = "srr-digest-read-btn"
   btn.dataset.n = String(n)
   btn.textContent = digestReadLabel(n, false)
   box.append(btn)
   return box
}

// Whether buildContent gives the article its two panes: a summary, and the
// original it summarizes (an expired article gets the tombstone instead).
function hasSummary(article: IArticleWire): boolean {
   return article.c != null && !!article.s
}

// summaryShown is whether `host` shows its summary pane, or null on a host
// without one: an article with no summary, the empty state, the tombstone.
export function summaryShown(host: ParentNode): boolean | null {
   const pane = host.querySelector<HTMLElement>(`.srr-pane[data-pane="${SUMMARY}"]`)
   return pane ? !pane.hidden : null
}

// Show `host`'s other pane (D156): Summary ⇄ Original; a no-op on a host
// without a summary. `host` is the content host the fragment above was adopted
// into. A pane that hides while holding the focus (a link in the original,
// then `r`) would drop it to <body>, out of the reader, so it goes to
// `focusTo`, the toggle, instead — without a scroll, which the caller owns.
// Returns what summaryShown reads after the flip: whether the summary now
// shows, or null on a host without one.
export function toggleSummary(host: ParentNode, focusTo: HTMLElement): boolean | null {
   const shown = summaryShown(host)
   if (shown === null) return null
   const name = shown ? ORIGINAL : SUMMARY
   const active = document.activeElement
   let lost = false
   for (const p of host.querySelectorAll<HTMLElement>(".srr-pane")) {
      const hide = p.dataset.pane !== name
      if (hide && !p.hidden && active && p.contains(active)) lost = true
      p.hidden = hide
   }
   if (lost) focusTo.focus({ preventScroll: true })
   return !shown
}

const SUMMARY = "summary"
const ORIGINAL = "original"

// The two panes, the original hidden, and nothing else: the byline's toggle
// says which shows, so the summary pane is the card alone (D170).
//
// The classes, not the data-pane values, are what this module and the CSS
// select on: both sanitizers strip `class` from article HTML, so no feed's
// markup can pose as a pane.
//
// Media: the original pane is the article as it is without a summary, live
// media and all, whether shown or hidden — the reader's index-paired media
// machinery (FEB2's harvest/restore, the player's adopt/rehome, the queue
// chips, the narration) sees exactly the elements it saw before summaries, and
// a flip moves none of them. The summary's own media would be a second copy
// beside them, so they are the inert stubs the pager's preview uses
// (makeMediaInert), shown or hidden.
//
// The two sanitizeFragment calls run one after the other on purpose: it
// returns its shared template's content, so the first result is adopted into
// its pane before the second parse reuses the template.
function summarizedContent(s: string, c: string, base: URL): HTMLElement[] {
   return [SUMMARY, ORIGINAL].map((name) => {
      const pane = document.createElement("div")
      pane.className = "srr-pane"
      pane.dataset.pane = name
      pane.hidden = name !== SUMMARY
      pane.append(sanitizeFragment(name === SUMMARY ? s : c, base))
      if (name === SUMMARY) makeMediaInert(pane)
      return pane
   })
}

// A CSS string literal holding exactly `s`. A quote, a backslash or a newline
// spliced in raw would end the string early and let the rest parse as CSS — in
// url(), a second background layer the browser fetches against the document
// base, the page's own origin — so each is written as its hex escape.
function cssString(s: string): string {
   return `"${s.replace(/["\\\n\r\f]/g, (c) => `\\${c.charCodeAt(0).toString(16)} `)}"`
}

// Replace every <audio>/<video> with a same-box stub. THREE independent reasons,
// any one sufficient (spec §2):
//   - FEB2's harvest/restore and player.ts's adopt/rehome pair state to elements
//     BY INDEX over querySelectorAll("audio,video"), and player.ts claims
//     playback from ONE capture-phase `play` listener on the document. A live
//     duplicate in a second surface is exactly the hazard the original
//     masthead-only pane avoided by previewing nothing at all.
//   - A page you may abandon must not open a second media stream. On mobile data
//     that is the difference between a gesture and a download.
//   - Swiping back toward a playing episode would otherwise build a duplicate of
//     a node that currently lives in .srr-player-media.
// Images stay real: prefetch.ts already warmed them, and they are the article's
// visual substance — a preview without them would not be the article.
//
// The stub takes the element's RESTING BOX, not just its place: the handoff in
// pager.ts swaps this surface for the real one, so a stub of the wrong size would
// reflow everything below it at exactly the moment the design exists to smooth.
function makeMediaInert(root: ParentNode): void {
   for (const m of mediaList(root)) {
      const stub = document.createElement("div")
      stub.className = "srr-media-stub"
      stub.setAttribute("aria-hidden", "true")
      const w = Number(m.getAttribute("width"))
      const h = Number(m.getAttribute("height"))
      if (m.tagName === "AUDIO") stub.classList.add("srr-media-stub-audio")
      else if (w > 0 && h > 0) stub.style.aspectRatio = `${w} / ${h}`
      else stub.style.aspectRatio = "16 / 9"
      const poster = m.getAttribute("poster")
      // The poster is already sanitizer-approved as a URL: sanitizeFragment routed
      // it on the way in. Not as CSS text, though — a third-party poster is kept
      // as written, so it goes in as one escaped string (cssString).
      if (poster) stub.style.backgroundImage = `url(${cssString(poster)})`
      m.replaceWith(stub)
   }
}

// The §9.3 compaction tombstone body: an expired article whose payload `srr
// compact` reclaimed. A sibling of the "[DELETED]" feed tombstone (feedTitle) —
// the masthead (the source, the title and the byline) still renders correctly,
// only the content is gone.
function expiredTombstone(): HTMLElement {
   const p = document.createElement("p")
   p.className = "srr-expired-note"
   p.textContent = "This article is no longer stored"
   return p
}

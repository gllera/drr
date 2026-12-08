import { PACK_BASE } from "./base"
import { IMG_PROXY_KEY } from "./keys"
import { ASSET_KEY_SRC } from "./asset-key"
import { MAP_NAME_RE, URL_SCHEMES } from "./format.gen"
import { isPosInt } from "./route"
import { lsGet, lsSet } from "./storage"
import { HTTP_RE, URL_DENY } from "./urlish"

// URL_DENY (imported from its side-effect-free home, urlish.ts) guards only
// URL-BEARING attributes — applying it to every attribute silently strips
// benign text (a title/alt/download that merely starts with a scheme-like
// word). These are the URL attributes that survive on the allowed element set
// below (dangerous elements are removed wholesale first).
const URL_ATTRS = new Set([
   "href",
   "src",
   "poster",
   "srcset",
   "cite",
   "formaction",
   "action",
   "data",
   "longdesc",
   "xlink:href",
])
// URL attributes dropped whatever their value. The browser fetches each one
// against the document base — ping POSTs to every URL it lists when the link is
// followed, background loads an image on render — and in the self-hosted layout
// that base is the origin root the admin API shares. The reader routes neither
// (nothing here resolves them the way routeContentUrl routes media), and
// the writer's allowlist keeps neither, so content carrying one skipped #sanitize.
const DROP_ATTRS = new Set(["ping", "background"])
// name (D199): an <img name="getElementById"> in the page shadows
// that method on document. The writer keeps name only on <map>, where an
// <img usemap> needs it and document exposes no named property, and only as
// this pattern (mod.reMapName); everywhere else the reader drops it. The
// pattern is the writer's own, emitted by gen-ts as MAP_NAME_RE (mod.MapNamePattern).
const MAP_NAME = new RegExp(MAP_NAME_RE, "u")
// Absolute <a>/<area> href schemes the backend bluemonday allowlist keeps:
// URL_SCHEMES, which gen-ts emits from the writer's own list (mod.URLSchemes,
// D115), so a scheme the writer adds or drops moves here with it; any other
// absolute scheme (blob:, ftp:, intent:, …) is dropped to mirror the writer.
// javascript:/data:/… are already caught by URL_DENY in the attribute loop. An
// href that resolves to http(s) — relative or not — is routeContentUrl's to
// decide, never this list's: it is consulted only for the other schemes, and its
// http(s) arm demands the "//" authority so "https:api/x", a RELATIVE ref on an
// https page, can never pass for an absolute link.
const OTHER_SCHEMES = URL_SCHEMES.split(" ")
   .filter((s) => s !== "http" && s !== "https")
   .map((s) => s.replace(/[.+]/g, "\\$&"))
const ANCHOR_ABS_OK = new RegExp(`^(?:https?://|(?:${OTHER_SCHEMES.join("|")}):)`, "i")
// A bare-"#" href is an IN-PAGE fragment — a footnote marker, a "back to text"
// return link, a table-of-contents entry. It is the one relative href kept that
// is not an asset key, and it must NOT resolve against the pack base: doing so
// turns it into an absolute CDN URL that <base target="_blank"> then opens in a
// dead new tab, which is how every longform/academic/newsletter article's
// footnotes have been broken. Kept verbatim it names this document, so following
// it requests nothing whatever it spells. Empty "#" counts (the "scroll to top"
// idiom) — it is still same-document.
const FRAGMENT_HREF = /^#/
// The conservative `id` token the reader honours on content elements. Content
// ids exist so fragment links have something to land on, and the writer's
// allowlist (backend/mod/sanitize.go) is kept to the same shape — but the
// reader adds ONE rule the writer cannot: an id may not start with "srr-",
// because that prefix names the reader's own chrome (the dialogs' aria-labelledby
// targets), and a feed that shipped `id="srr-info-title"` would silently
// re-point a dialog's accessible name at article text.
const ID_TOKEN = /^(?!srr-)[A-Za-z][\w:.-]{0,63}$/
// SVG/MATH carry their own script + foreign-content surface; bluemonday strips
// them server-side, so mirror that here. <template> is included because its
// content lives in a DocumentFragment the sanitizer's TreeWalker never descends
// into — removing the element removes that unwalked subtree with it. <track> and
// <input> are the elements left that fetch a src the attribute pass below does
// not route (a caption file, an image button), against the document base — the
// writer strips both too. CSS selector — querySelectorAll matches
// case-insensitively for HTML and matches SVG/MathML by their normalized names,
// so we don't need a separate case-folding pass.
const DANGEROUS_SELECTOR = "script,style,iframe,embed,object,form,link,meta,base,svg,math,template,track,input"

// Content URLs are relative to the pack base (where the article was stored), not
// the reader page, so a relative ref resolves against PACK_BASE (base.ts; the
// same base data.ts addresses packs with) instead of the SPA origin or the image
// proxy — and is kept only when it lands on this: the store-relative
// content-hash asset key, exactly as the writer emits it into article content
// (backend assets.go contentHashKey). Anchored at both ends, it is the whole of
// what may follow a store base in a kept URL (routeContentUrl) and of what can
// be pinned (extractAssetKeys) — an external URL that merely CONTAINS such a
// path is not a key of this store. Case-insensitive like the service worker's
// RE_ASSET: the writer's grammar allows an upper-case extension, and no
// spelling this admits can leave base/assets/.
const ASSET_KEY = new RegExp(`^${ASSET_KEY_SRC}$`, "i")

// Prefix is the URL-encoded-source-appender shape (wsrv.nl, imgproxy, imagor).
// Configured per-user via localStorage `srr-img-proxy`; empty/absent = passthrough.
export function getImgProxy(): string {
   return lsGet(IMG_PROXY_KEY)
}

export function setImgProxy(value: string): void {
   lsSet(IMG_PROXY_KEY, value)
}

export function imgProxy(url: string, prefix: string): string {
   return prefix ? prefix + encodeURIComponent(url) : url
}

// routeContentUrl's verdict on one URL-bearing value from article content:
//   asset    — this store's asset key, as the resolved base + key (never proxied)
//   external — a third-party absolute http(s) URL, verbatim
//   route    — the reader's article route, as the resolved base + `#<id>`:
//              kept only by a content link (sanitizeFragment's <a>/<area>
//              branch), dropped by every other caller (D159)
//   scheme   — not http(s): the caller's own policy decides (the anchor
//              allowlist; media leave it as it was)
//   drop     — remove it
type KeptUrl = { kind: "asset" | "external"; href: string }
export type ContentUrl = KeptUrl | { kind: "route"; href: string } | { kind: "scheme" } | { kind: "drop" }
const DROP: ContentUrl = { kind: "drop" }
const SCHEME: ContentUrl = { kind: "scheme" }

// The server a URL reaches, as far as a credentialed request goes: its host (a
// trailing root dot folded — the parser keeps it, DNS answers it the same) with
// http's and https's default ports folded together, because a browser upgrades
// an http subresource on an https page (mixed-content autoupgrade) and a front
// proxy redirects port 80 to 443, so http://<host>/ reaches the handler behind
// https://<host>/ whatever their two origins say. Any other port is another
// server.
function serverOf(u: { hostname: string; port: string }): string {
   return u.hostname.replace(/\.$/, "") + ":" + (u.port === "80" || u.port === "443" ? "" : u.port)
}

// routeContentUrl is the ONE owner of which URL-bearing values from article
// content the reader keeps: the sanitizer's media and link attributes, the
// neighbour prefetch and the player's persisted src all ask it, so no site can
// classify a value its own way. It judges the URL a value RESOLVES to, never its
// spelling: "http:/api/x", "https:api/x" and "https:\api\x" carry a scheme
// yet are relative refs to any parser whose base shares it, so a browser on the
// page lands them on the page's own origin.
//
// Two servers are guarded: the store base's and the page's own, where the admin
// API lives. In the self-hosted layout the store base IS the origin root the API
// shares, and under multi-store a peer article's base is another origin while
// the page's /api is still one credentialed request away. An http(s) URL that
// reaches either is kept only when it is exactly base + an asset key — no dot
// segment, query, fragment or escape survives resolution to fake one — and is
// set as that resolved URL; anything else there is a same-origin request the
// browser sends with the session cookie, from the neighbour prefetch before the
// article is even opened. Dropping it costs no store object — the writer
// absolutizes a feed's own refs against the item's link at ingest, so the one
// store object content can mean is an asset — and only such third-party content
// as happens to share the reader's host.
//
// One exception (D159): the reader's own article route, exactly base +
// `#<id>` with `<id>` a position route.ts's isPosInt accepts — no path after the
// base, no query, no `!tokens`. A digest edition links each story that way
// (`./#<id>`, stored as written: the edition has no link to resolve it
// against), and the verdict is `route`, which only a content link keeps: it
// names the page the reader is on and moves only its hash, so following it
// requests at most the shell (handleRouteClick opens the article in place).
// Only the reader's own base (PACK_BASE) has that route: against any other
// base, base + `#<id>` would be another server's page, which handleRouteClick
// (judging against PACK_BASE) would leave to a same-tab navigation, so it is
// dropped. Media, the prefetch, the player's src and the masthead permalink
// drop it like any other own-origin URL.
//
// An http(s) URL on any other server is third-party media or a link, kept
// verbatim — but only when spelled with its authority ("https://host/…"), the
// one form that resolves to the same URL against every base, so the document
// base the browser resolves a kept value against cannot move it. A "//host" or
// "https:host" ref means one thing against the store base here and another
// against the page there, and is dropped.
//
// The base is threaded from the caller (drr passes PACK_BASE, the origin root
// that serves /assets/). A base is a directory; one missing its trailing slash
// would put the key beside it rather than under it, so it keeps no key at all,
// and no route either.
export function routeContentUrl(v: string, base: URL): ContentUrl {
   let u: URL
   try {
      u = new URL(v, base)
   } catch {
      return DROP
   }
   // A deny-listed scheme only the parse reveals ("java\tscript:", which
   // URL_DENY's spelling test misses) goes; any other is the caller's to judge.
   if (u.protocol !== "http:" && u.protocol !== "https:") return URL_DENY.test(u.href) ? DROP : SCHEME
   const server = serverOf(u)
   const page = globalThis.location
   if (server === serverOf(base) || (page?.hostname && server === serverOf(page))) {
      const rest = base.href.endsWith("/") && u.href.startsWith(base.href) ? u.href.slice(base.href.length) : ""
      if (ASSET_KEY.test(rest)) return { kind: "asset", href: u.href }
      const route = base.href === PACK_BASE.href && rest.startsWith("#") && isPosInt(rest.slice(1))
      return route ? { kind: "route", href: u.href } : DROP
   }
   return HTTP_RE.test(v) ? { kind: "external", href: v } : DROP
}

// The href a link keeps of routeContentUrl's verdict `r` on its value `v`, or
// null to drop it: an asset or a third-party URL, and otherwise only a scheme
// the writer allowlists (ANCHOR_ABS_OK). Never the article route: the content
// link's branch takes that one itself.
function keptHref(r: ContentUrl, v: string): string | null {
   if (r.kind === "asset" || r.kind === "external") return r.href
   return r.kind === "scheme" && ANCHOR_ABS_OK.test(v) ? v : null
}

// linkHref is the href the reader masthead's permalink (article-view.ts) may
// carry, or null to drop it: the article's own `l` is content, like any href
// inside it, and takes a content link's rule (keptHref) — all but the article
// route, which is a story link's inside an article, not a permalink's.
export function linkHref(v: string, base: URL): string | null {
   return keptHref(routeContentUrl(v, base), v)
}

// The URL a kept media value renders as — and the prefetch warms, so the two
// share one cache entry: an asset at its base + key, a third-party URL through
// the image proxy when `proxy` is set.
function mediaHref(r: KeptUrl, proxyPrefix: string, proxy: boolean): string {
   return proxy && r.kind === "external" ? imgProxy(r.href, proxyPrefix) : r.href
}

// resolveMediaAttr routes one URL-bearing attribute on a sanitized node through
// routeContentUrl: a kept value is set as mediaHref renders it, a dropped one is
// removed, and a non-http(s) one (or one already stripped by the attribute loop)
// is left untouched. Centralizes the branch shared by <img src>, <video src>,
// <video poster>, <audio src> and <source src>. Reports whether it dropped the
// value, so the caller can collapse the element.
function resolveMediaAttr(node: Element, attr: string, base: URL, proxyPrefix: string, proxy: boolean): boolean {
   const v = node.getAttribute(attr)
   if (!v) return false
   const r = routeContentUrl(v, base)
   if (r.kind === "scheme") return false
   // The article route is a link's alone (D159): as media it is the
   // shell, fetched with the session cookie, like any other own-origin URL.
   if (r.kind === "drop" || r.kind === "route") {
      node.removeAttribute(attr)
      return true
   }
   node.setAttribute(attr, mediaHref(r, proxyPrefix, proxy))
   return false
}

// <template> parses HTML without executing scripts, unlike a div
const tmpl = document.createElement("template")

// Fragment form of the sanitizer: the render path adopts the sanitized nodes
// directly (replaceChildren moves them out of the template), skipping the
// serialize→re-parse round-trip the string form forces — on a 300+-image
// article that re-parse costs as much as the whole sanitize pass, on every
// prev/next step. Moving the nodes also empties the template, so it doesn't
// retain the previous article's tree between renders.
export function sanitizeFragment(html: string, base: URL = PACK_BASE): DocumentFragment {
   tmpl.innerHTML = html
   // Drop dangerous subtrees first so the attribute pass below never visits
   // their (now-detached) descendants — saves work on e.g. <svg><script>...
   for (const n of tmpl.content.querySelectorAll(DANGEROUS_SELECTOR)) n.remove()
   // Demote in-content <h1> to <h2>. The reader's masthead <h1 class="srr-title">
   // is the article's heading; a feed that also opens its body with an <h1>
   // gives assistive tech two competing document titles and a heading outline
   // that starts over mid-page. Visual scale is CSS's job either way, so nothing
   // moves on screen. Done BEFORE the attribute walk (a static NodeList, so
   // replacing as we go is safe) — the copied attributes then get sanitized with
   // everything else, and the TreeWalker never has its current node yanked.
   // Neither copy may throw, since nothing here catches it and the article
   // would never render: an attribute name the parser admits but setAttribute
   // refuses (`<h1 =x>`) is skipped, and the children move one at a time (a
   // spread into one call throws past ~150k of them).
   for (const h1 of tmpl.content.querySelectorAll("h1")) {
      const h2 = document.createElement("h2")
      for (const a of h1.attributes)
         try {
            h2.setAttribute(a.name, a.value)
         } catch {
            // InvalidCharacterError: an attribute no element could carry.
         }
      while (h1.firstChild) h2.append(h1.firstChild)
      h1.replaceWith(h2)
   }
   const walker = document.createTreeWalker(tmpl.content, NodeFilter.SHOW_ELEMENT)
   const proxyPrefix = getImgProxy()
   // Media whose own src was dropped: collapsed after the walk (collapseMedia).
   const dead: Element[] = []
   let node: Element | null
   while ((node = walker.nextNode() as Element | null)) {
      const attrs = node.attributes
      for (let i = attrs.length - 1; i >= 0; i--) {
         const attr = attrs[i]
         if (
            attr.name === "style" ||
            attr.name === "class" ||
            attr.name.startsWith("on") ||
            DROP_ATTRS.has(attr.name) ||
            (attr.name === "name" && !(node.tagName === "MAP" && MAP_NAME.test(attr.value))) ||
            (attr.name === "id" && !ID_TOKEN.test(attr.value)) ||
            (URL_ATTRS.has(attr.name) && URL_DENY.test(attr.value))
         )
            node.removeAttribute(attr.name)
      }
      const tag = node.tagName
      if (tag === "A" || tag === "AREA") {
         node.setAttribute("rel", "noopener noreferrer")
         // An href that resolves to http(s) is routeContentUrl's: an asset key
         // (a self-hosted "assets/…/doc.pdf") becomes base + key, a third-party
         // link stays as written, the article route becomes base + `#<id>`, and
         // anything else on the page's or the store's server is dropped. Any
         // other scheme is kept only when the writer allowlists it
         // (mailto/tel/geo/magnet — see ANCHOR_ABS_OK), so blob:, ftp:, … are
         // dropped to mirror the backend (keptHref). URL_DENY href
         // (javascript:/data:/…) was already stripped above.
         const href = node.getAttribute("href")
         if (href) {
            if (FRAGMENT_HREF.test(href)) {
               // Same-document: leave the href verbatim so it keeps meaning
               // "this article", and override <base target="_blank"> — a
               // footnote must not open a new tab. handleFragmentClick does the
               // actual scrolling; this pair is what makes the link honest even
               // before it is clicked (hover URL, middle-click, "open in new
               // tab" all now describe an in-page jump). A bare "#12" stays
               // this: only a ref that names the base is the route.
               node.setAttribute("target", "_self")
            } else {
               const r = routeContentUrl(href, base)
               if (r.kind === "route") {
                  // A story link (D159): kept as the resolved URL and
                  // opened in this tab, not <base target="_blank">'s new one;
                  // handleRouteClick turns a plain click into the hash write,
                  // and a modified one boots a new tab on the same hash.
                  node.setAttribute("href", r.href)
                  node.setAttribute("target", "_self")
               } else {
                  const kept = keptHref(r, href)
                  if (kept) node.setAttribute("href", kept)
                  else node.removeAttribute("href")
               }
            }
         }
      } else if (tag === "IMG") {
         node.removeAttribute("srcset")
         // lazy+async: a long article's images must not compete with first render
         // (or the neighbor prefetch) for bandwidth the user may never need.
         // no-referrer: links already carry rel=noreferrer; without it every image
         // fetch tells the feed host where this reader lives — the same leak the
         // optional proxy exists to prevent, and proxying is off by default.
         // (<video>/<source> take no referrerpolicy attribute, so media stays as-is.)
         node.setAttribute("loading", "lazy")
         node.setAttribute("decoding", "async")
         node.setAttribute("referrerpolicy", "no-referrer")
         // A relative src resolves against the pack base as an asset key; external
         // http(s) keeps the proxy path (proxy:true) so the user's IP isn't leaked
         // to feed hosts.
         if (resolveMediaAttr(node, "src", base, proxyPrefix, true)) dead.push(node)
      } else if (tag === "VIDEO") {
         // src passes external URLs through (proxy:false — image proxies don't
         // handle video); poster IS an image, so external posters take the proxy
         // path like img.src (leaving them direct would leak the user's IP). A
         // dropped poster only loses the still frame; the video still plays.
         if (resolveMediaAttr(node, "src", base, proxyPrefix, false)) dead.push(node)
         resolveMediaAttr(node, "poster", base, proxyPrefix, true)
         // A feed <video> that omits `controls` renders as a dead frame with no
         // way to play it — the same failure <audio> gets forced controls for.
         // The exception is the GIF idiom (#embed/srr-x emit muted+loop+autoplay
         // video for what used to be a GIF): those are meant to be chrome-less
         // moving images, and bolting a control bar on them would be wrong.
         // playsinline rides along so iOS plays in place instead of taking over
         // the screen the moment the user taps.
         if (!node.hasAttribute("autoplay")) {
            node.setAttribute("controls", "")
            node.setAttribute("playsinline", "")
         }
      } else if (tag === "AUDIO") {
         // A feed <audio> often omits `controls`, which renders the element with
         // no player UI (invisible). Force it — like <img> gets forced lazy/async
         // above — so self-hosted audio is actually playable. src isn't an image:
         // a relative assets/ key resolves against the pack base, an external
         // http(s) src passes through (proxy:false — image proxies don't handle
         // audio), exactly like <video src>.
         node.setAttribute("controls", "")
         if (resolveMediaAttr(node, "src", base, proxyPrefix, false)) dead.push(node)
      } else if (tag === "SOURCE") {
         // srcset is stripped unconditionally: a multi-value descriptor bypasses
         // URL_DENY and the single-src asset-key rule (same reason <img srcset> is
         // stripped). src takes the same relative-ref rule as <video src>
         // (proxy:false — image proxies don't handle video). A <source> left
         // without a src needs no collapse here: the browser's source selection
         // fires `error` at it, which collapseBrokenMedia already answers.
         node.removeAttribute("srcset")
         resolveMediaAttr(node, "src", base, proxyPrefix, false)
      }
   }
   // A media element whose src was dropped has nothing to load, so it never
   // fires the `error` that collapses a dead one — and an archived article's
   // relative figure, which used to resolve onto the store base and 404, would
   // stay a blank box at its width × height with its alt caption lost. It gets
   // the failed load's treatment instead, with no request. After the walk,
   // because the caption is a new sibling the walker would visit and strip.
   for (const m of dead) collapseMedia(m)
   return tmpl.content
}

// String form of sanitizeFragment (serializes the sanitized tree back out of
// the template). The tests' round-trip surface; production rendering adopts
// the fragment instead.
export function sanitizeHtml(html: string, base: URL = PACK_BASE): string {
   sanitizeFragment(html, base)
   return tmpl.innerHTML
}

// Articles span years and external images rot — a dead <img> renders as a
// broken-image icon strewn through old content. Collapsing the failed element
// keeps the archive readable. One delegated listener replaces per-element
// handlers, but the error event doesn't bubble: the caller must register this
// on the content container with capture: true. A <video><source> failure
// fires on the <source> child, so the collapse targets its <video> host.
export function collapseBrokenMedia(e: Event): void {
   const t = e.target as Element
   const victim =
      t.tagName === "SOURCE"
         ? (t.closest("video") ?? t.closest("audio"))
         : t.tagName === "IMG" || t.tagName === "VIDEO" || t.tagName === "AUDIO"
           ? t
           : null
   if (victim) collapseMedia(victim)
}

// The collapse itself, shared with sanitizeFragment, which applies it to media
// whose src it dropped.
function collapseMedia(victim: Element): void {
   victim.classList.add("srr-broken")
   // An <img alt="…"> whose bytes are gone still carries what the picture SAID.
   // Collapsing it discards the only surviving description — worst exactly where
   // it matters most, an old article whose chart or diagram carried the point.
   // Swap in a small caption so the article reads as "a picture was here, of
   // this" instead of silently skipping a paragraph. Media with no alt (and
   // <video>/<audio>, which have no alt at all) keep the plain collapse: an
   // empty alt is the author's own "decorative, ignore me".
   const alt = victim.tagName === "IMG" ? victim.getAttribute("alt")?.trim() : ""
   if (!alt || victim.nextElementSibling?.classList.contains("srr-broken-alt")) return
   const note = document.createElement("p")
   note.className = "srr-broken-alt"
   note.textContent = alt
   victim.after(note)
}

// The content link a delegated click handler on the content host may act on:
// the closest `selector` match to a PLAIN click (primary button, no modifier,
// not claimed by an earlier handler) that lies inside the host the handler is
// registered on, else null. Modified clicks (new tab/window, download) are the
// browser's. handleFragmentClick, handleRouteClick and lightbox.ts
// handleContentClick share it, so their gates cannot drift.
export function plainClickLink(e: MouseEvent, selector: string): Element | null {
   if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return null
   const a = (e.target as Element | null)?.closest?.(selector) ?? null
   return a && (e.currentTarget as Element).contains(a) ? a : null
}

// The in-page half of FRAGMENT_HREF: a delegated click handler the render host
// registers (app.ts, beside collapseBrokenMedia) so footnote round-trips work.
//
// It scrolls rather than navigates, and that is the whole design. The reader
// OWNS location.hash — it is the router (`#pos!tokens`) and the resume-position
// store — so letting a footnote link write "#fn1" into it would fire a
// hashchange that route() reads as a nonsense position. Intercepting keeps the
// jump purely visual: the URL never moves, so back/forward still walk articles
// and a reload still lands where the reader was.
//
// Modified clicks (new tab/window, download) are left to the browser. An
// UNRESOLVABLE fragment is still swallowed, and that is deliberate: "the
// browser's default" for a same-document fragment is not "nothing", it is
// writing location.hash — which is precisely the router write this handler
// exists to prevent. So the preventDefault comes BEFORE the target lookup, and
// a fragment naming nothing simply does nothing (no scroll, no focus move, no
// hash write). The unresolvable case is not exotic: the writer-side `id`
// allowlist (backend/mod/sanitize.go) is newer than most of the archive and
// packs are immutable, so every article written before it has footnote anchors
// with nothing to land on — and a numeric one ("#2") parses as a position.
//
// An image map's <area> is a link the same way: the sanitizer gives its
// fragment href the <a>'s treatment, and a click on the mapped <img> lands on
// the <area>, so `<area shape="default" href="#7!~saved">` would otherwise
// open article 7 in ★ Saved, marking it read.
export function handleFragmentClick(e: MouseEvent): void {
   const a = plainClickLink(e, "a[href^='#'], area[href^='#']")
   if (!a) return
   const host = e.currentTarget as Element
   const raw = a.getAttribute("href")!.slice(1)
   // Browsers match a fragment against the DECODED id; a malformed escape is
   // just taken literally rather than throwing out of a click handler.
   let id = raw
   try {
      id = decodeURIComponent(raw)
   } catch {}
   // A bare "#" is the scroll-to-top idiom; an id is looked up INSIDE the
   // article, never document-wide, so content can't aim at reader chrome. The
   // scan avoids building a selector out of attacker-supplied text entirely (no
   // escaping to get wrong, and an article carries a handful of ids at most).
   const target = id ? ([...host.querySelectorAll("[id]")].find((n) => n.id === id) ?? null) : host
   // Claim the click before deciding whether there is anywhere to go: letting an
   // unresolvable fragment through hands location.hash to the browser, and the
   // reader's own hashchange handler reads that as a route.
   e.preventDefault()
   if (!target) return
   target.scrollIntoView({ block: "start", behavior: "auto" })
   // Move focus too, so a keyboard/screen-reader user actually arrives at the
   // footnote instead of just seeing the page move. tabindex=-1 makes a plain
   // <li>/<p> focusable without entering the tab order.
   const el = target as HTMLElement
   if (!el.hasAttribute("tabindex")) el.setAttribute("tabindex", "-1")
   el.focus({ preventScroll: true })
}

// The route half of the article route link (D159): a delegated click
// handler the render host registers beside handleFragmentClick. A digest
// edition's story link is the one content link that is MEANT to write
// location.hash: a plain click on it writes `#<id>` itself, so the router's
// hashchange opens that article in this page and the history entry it pushes
// is the one Back pops to return to the edition. Doing it here rather than
// leaving it to the browser keeps it a hash write whatever path the page was
// served at.
//
// It acts only on the spelling the sanitizer leaves, the resolved base +
// `#<id>` against PACK_BASE, re-judged by routeContentUrl, so a bare "#12" (an
// in-page fragment, handleFragmentClick's) or a link in markup the sanitizer
// never saw is not taken for the route. Modified clicks (new tab/window,
// download) are the browser's: a new tab boots on the same hash.
export function handleRouteClick(e: MouseEvent): void {
   const a = plainClickLink(e, "a[href], area[href]")
   if (!a) return
   const href = a.getAttribute("href")!
   const r = routeContentUrl(href, PACK_BASE)
   if (r.kind !== "route" || r.href !== href) return
   e.preventDefault()
   location.hash = href.slice(PACK_BASE.href.length)
}

// The neighbor-prefetch's media lists (nav.ts schedulePrefetch). Every URL is
// routed exactly as sanitizeHtml's render path routes it (routeContentUrl, then
// mediaHref) — an asset key resolves against the pack base, anything else on
// the page's or the store's server is dropped (this list loads before the
// article is opened), external http(s) images/posters take the image proxy,
// video sources pass through un-proxied — so a prefetched URL and its rendered
// element share one cache entry; anything else (data:, mailto:, …) is not a
// warmable fetch and is skipped. images = <img src> + <video poster>; videos = <video src>, falling
// back to the first <source> (the one the rendered element would pick). DOM
// parse rather than regex: it runs off the critical path (idle callback),
// template content is inert (nothing loads during the parse), and it natively
// handles the quote-stripped attributes #minify emits. De-duplicated because
// pre-#dedupmedia articles repeat media.
export interface IPrefetchMedia {
   images: string[]
   videos: string[]
}
export function extractPrefetchMedia(html: string, base: URL = PACK_BASE): IPrefetchMedia {
   const images = new Set<string>()
   const videos = new Set<string>()
   if (html) {
      tmpl.innerHTML = html
      const proxyPrefix = getImgProxy()
      const add = (set: Set<string>, v: string | null, proxy: boolean) => {
         if (!v) return
         const r = routeContentUrl(v, base)
         if (r.kind === "asset" || r.kind === "external") set.add(mediaHref(r, proxyPrefix, proxy))
      }
      for (const img of tmpl.content.querySelectorAll("img")) add(images, img.getAttribute("src"), true)
      for (const vid of tmpl.content.querySelectorAll("video")) {
         add(images, vid.getAttribute("poster"), true)
         add(videos, vid.getAttribute("src") ?? vid.querySelector("source")?.getAttribute("src") ?? null, false)
      }
      // The neighbour's whole parsed DOM would otherwise sit in the shared
      // template until the next parse — and this runs off an idle callback after
      // every step, over the 300-image articles the prefetch caps exist for.
      tmpl.innerHTML = ""
   }
   return { images: [...images], videos: [...videos] }
}

// The self-hosted asset keys an article references, for the ★-Saved pin path
// (app.ts). Mirrors the backend's own asset attribute set (mod/helper_assets.go
// assetAttrs): media sources, the video poster, and <a href> — a self-hosted PDF
// is as much part of a saved article as its images.
//
// Deliberately the RAW relative values, not extractPrefetchMedia's resolved (and
// possibly proxied) URLs: the service worker resolves names against the store
// base itself, and an image-proxy URL is not a store object at all.
export function extractAssetKeys(html: string): string[] {
   const keys = new Set<string>()
   if (html) {
      tmpl.innerHTML = html
      for (const [sel, attr] of [
         ["img[src]", "src"],
         ["video[src]", "src"],
         ["video[poster]", "poster"],
         ["audio[src]", "src"],
         ["source[src]", "src"],
         ["a[href]", "href"],
      ] as const) {
         for (const n of tmpl.content.querySelectorAll(sel)) {
            const v = n.getAttribute(attr)
            if (v && ASSET_KEY.test(v)) keys.add(v)
         }
      }
      tmpl.innerHTML = ""
   }
   return [...keys]
}

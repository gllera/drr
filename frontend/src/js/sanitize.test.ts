import { describe, it, expect, vi, beforeAll, beforeEach, afterEach } from "vitest"
import {
   collapseBrokenMedia,
   extractAssetKeys,
   extractPrefetchMedia,
   handleFragmentClick,
   handleRouteClick,
   linkHref,
   sanitizeFragment,
   sanitizeHtml,
   imgProxy,
   getImgProxy,
   setImgProxy,
} from "./sanitize"
import { URL_SCHEMES } from "./format.gen"

beforeEach(() => {
   localStorage.clear()
})

describe("sanitizeHtml", () => {
   it("removes script elements", () => {
      expect(sanitizeHtml("<p>ok</p><script>alert(1)</script>")).toBe("<p>ok</p>")
   })

   it("removes script elements with src", () => {
      expect(sanitizeHtml('<script src="evil.js"></script><p>ok</p>')).toBe("<p>ok</p>")
   })

   it("removes style, iframe, embed, object, form, link, meta, base", () => {
      const tags = ["style", "iframe", "embed", "object", "form", "link", "meta", "base"]
      for (const tag of tags) {
         const result = sanitizeHtml(`<${tag}></${tag}><p>ok</p>`)
         expect(result).toBe("<p>ok</p>")
      }
   })

   it("strips on* event handler attributes", () => {
      expect(sanitizeHtml('<img onerror="alert(1)" src="x">')).not.toContain("onerror")
      expect(sanitizeHtml('<div onclick="alert(1)">ok</div>')).not.toContain("onclick")
      expect(sanitizeHtml('<body onload="alert(1)">ok</body>')).not.toContain("onload")
   })

   it("strips javascript: URLs from href", () => {
      const result = sanitizeHtml('<a href="javascript:alert(1)">click</a>')
      expect(result).not.toContain("javascript:")
   })

   it("strips whitespace-padded javascript: URLs", () => {
      const result = sanitizeHtml('<a href=" javascript:alert(1)">click</a>')
      expect(result).not.toContain("javascript:")
   })

   it("preserves safe HTML elements and text", () => {
      const html = "<div><p>Hello</p><span>world</span></div>"
      expect(sanitizeHtml(html)).toBe(html)
   })

   it("adds rel=noopener noreferrer to anchors", () => {
      const result = sanitizeHtml('<a href="https://example.com">link</a>')
      expect(result).toContain('rel="noopener noreferrer"')
   })

   it("handles nested dangerous elements inside safe containers", () => {
      const result = sanitizeHtml("<div><script>alert(1)</script><p>safe</p></div>")
      expect(result).toBe("<div><p>safe</p></div>")
   })

   it("returns empty string for empty input", () => {
      expect(sanitizeHtml("")).toBe("")
   })

   it("strips case-insensitive JAVASCRIPT: URLs", () => {
      const result = sanitizeHtml('<a href="JAVASCRIPT:alert(1)">click</a>')
      expect(result).not.toContain("JAVASCRIPT:")
   })

   it("strips javascript: from non-href attributes", () => {
      const result = sanitizeHtml('<img src="javascript:alert(1)">')
      expect(result).not.toContain("javascript:")
   })

   it("strips multiple on* attributes from same element", () => {
      const result = sanitizeHtml('<div onclick="a()" onmouseover="b()">ok</div>')
      expect(result).not.toContain("onclick")
      expect(result).not.toContain("onmouseover")
      expect(result).toContain("ok")
   })

   it("strips class attribute (mirrors backend bluemonday allowlist)", () => {
      const result = sanitizeHtml('<p class="highlight">text</p><div class="a b">x</div>')
      expect(result).not.toContain("class")
      expect(result).toContain("text")
      expect(result).toContain("x")
   })

   it("preserves safe attributes", () => {
      // A relative src is resolved against the pack base (see the self-hosted
      // assets suite); this case pins that alt/width ride through untouched.
      const result = sanitizeHtml('<img src="https://cdn.example.com/img.png" alt="photo" width="100">')
      expect(result).toContain('src="https://cdn.example.com/img.png"')
      expect(result).toContain('alt="photo"')
      expect(result).toContain('width="100"')
   })

   it("handles deeply nested content", () => {
      const result = sanitizeHtml("<div><p><span><script>x</script>safe</span></p></div>")
      expect(result).toBe("<div><p><span>safe</span></p></div>")
   })

   it("handles plain text without tags", () => {
      expect(sanitizeHtml("hello world")).toBe("hello world")
   })

   it("preserves self-closing tags like br", () => {
      const result = sanitizeHtml("<p>line1<br>line2</p>")
      expect(result).toContain("<br>")
      expect(result).toContain("line1")
      expect(result).toContain("line2")
   })

   it("adds rel to anchor without href", () => {
      const result = sanitizeHtml("<a>link</a>")
      expect(result).toContain('rel="noopener noreferrer"')
   })

   it("strips javascript: with whitespace between keyword and colon", () => {
      const result = sanitizeHtml('<a href="javascript :alert(1)">click</a>')
      expect(result).not.toContain("javascript")
   })

   it("strips data:, vbscript:, file: from href and src", () => {
      expect(sanitizeHtml('<a href="data:text/html,<script>alert(1)</script>">x</a>')).not.toContain("data:")
      expect(sanitizeHtml('<img src="data:image/svg+xml,<svg onload=alert(1)></svg>">')).not.toContain("data:")
      expect(sanitizeHtml('<a href="vbscript:msgbox(1)">x</a>')).not.toContain("vbscript")
      expect(sanitizeHtml('<a href="file:///etc/passwd">x</a>')).not.toContain("file:")
   })

   it("adds loading=lazy, decoding=async and referrerpolicy=no-referrer to images", () => {
      const result = sanitizeHtml('<img src="https://feed.example/img.png" loading="eager">')
      expect(result).toContain('loading="lazy"') // overrides feed-supplied eager
      expect(result).toContain('decoding="async"')
      expect(result).toContain('referrerpolicy="no-referrer"')
      // <video> takes no referrerpolicy attribute — must not grow one
      expect(sanitizeHtml('<video src="https://feed.example/v.mp4"></video>')).not.toContain("referrerpolicy")
   })
})

// Defense-in-depth edge/XSS cases the basic suite above doesn't pin. These run
// against the root pack base (localhost:3000/); the off-base bounds drop needs a
// SUBPATH base and lives in sanitize.bounds.test.ts.
describe("sanitizeHtml security edge cases", () => {
   const attr = (html: string, sel: string, name: string): string | null => {
      const t = document.createElement("template")
      t.innerHTML = sanitizeHtml(html)
      return t.content.querySelector(sel)!.getAttribute(name)
   }

   it("removes <svg> (and its <script> child) — foreign-content surface", () => {
      // bluemonday strips svg server-side; mirror it. The <script> inside must go
      // with the subtree, not survive as a detached executable.
      expect(sanitizeHtml("<svg><script>alert(1)</script></svg><p>ok</p>")).toBe("<p>ok</p>")
   })

   it("removes <math> (MathML foreign-content surface)", () => {
      expect(sanitizeHtml("<math><mtext>x</mtext></math><p>ok</p>")).toBe("<p>ok</p>")
   })

   it("strips srcset from <img> (an unbounded off-origin URL feed the single-src bounds check can't see)", () => {
      const out = sanitizeHtml(
         '<img src="https://cdn.example/x.jpg" srcset="//evil.example/a 1x, //evil.example/b 2x">',
      )
      expect(out).not.toContain("srcset")
      expect(out).not.toContain("evil.example")
   })

   it("neutralizes a tab-obfuscated javascript: href (scheme-less to the reader → not an asset key → dropped)", () => {
      // URL_DENY doesn't match a keyword with an interior tab, and neither does the
      // scheme test, so the reader takes it for a relative ref — one that is not an
      // asset key, so it is dropped (a browser would strip the tab and run it).
      expect(attr('<a href="jaVa\tscript:alert(1)">x</a>', "a", "href")).toBeNull()
   })

   it("leaves a javascript: anchor inert: no href, no onclick, but still decorated with rel", () => {
      // strip-then-decorate order must not produce a half-sanitized executable anchor.
      const out = sanitizeHtml('<a href="javascript:alert(1)" onclick="x()">link</a>')
      expect(out).not.toContain("javascript")
      expect(out).not.toContain("onclick")
      expect(out).toContain('rel="noopener noreferrer"')
      expect(out).toContain("link")
   })

   it("does NOT route a relative src through the image proxy even when a proxy is set", () => {
      // A relative ref is a self-hosted asset key — it resolves against the pack
      // base and bypasses the proxy (proxying it would both break it and is
      // pointless); only EXTERNAL http(s) refs take the proxy path.
      setImgProxy("https://p.example/?u=")
      expect(attr('<img src="assets/ab/0123456789abcdef.jpg">', "img", "src")).toBe(
         "http://localhost:3000/assets/ab/0123456789abcdef.jpg",
      )
   })

   // #2 — <source srcset> is never stripped today; this must fail before the fix.
   it("strips srcset from <source> inside <picture> (protocol-relative srcset bypasses URL_DENY)", () => {
      // A multi-value srcset bypasses the ^-anchored URL_DENY and the single-src
      // bounds check; strip it unconditionally just like <img srcset>.
      const out = sanitizeHtml('<picture><source srcset="//evil.example/a 1x, //evil.example/b 2x"></picture>')
      expect(out).not.toContain("srcset")
      expect(out).not.toContain("evil.example")
   })

   // #8 — <source src> is never bounds-checked today; this must fail before the fix.
   it("drops a protocol-relative <source src> that escapes the pack base (bounds-check parity with <video src>)", () => {
      // "//evil/v.mp4" resolves to http://evil/v.mp4 against the base here and to
      // the page's scheme there — not an authority-spelled third-party URL, so
      // routeContentUrl drops it, same as <img src="//evil/..."> and <video src="//evil/...">.
      expect(attr('<video><source src="//evil.example/v.mp4"></video>', "source", "src")).toBeNull()
   })

   it("strips srcset from <source> even when the embedded URL has no // prefix", () => {
      // Any srcset on <source> is stripped — image proxies can't process multi-URL
      // descriptors, and the single-src bounds check doesn't cover them.
      const out = sanitizeHtml(
         '<picture><source srcset="https://cdn.example/a.jpg 1x, https://cdn.example/b.jpg 2x"></picture>',
      )
      expect(out).not.toContain("srcset")
   })

   it("keeps <audio> and forces controls (a control-less feed <audio> is invisible)", () => {
      const out = sanitizeHtml('<audio src="assets/ab/0123456789abcdef.webm"></audio>')
      expect(out).toContain("<audio")
      expect(out).toContain("controls")
   })

   it("resolves a relative <audio src> against the pack base", () => {
      expect(attr('<audio src="assets/ab/0123456789abcdef.webm">', "audio", "src")).toBe(
         "http://localhost:3000/assets/ab/0123456789abcdef.webm",
      )
   })

   it("passes an external <audio src> through unproxied (audio is not an image)", () => {
      setImgProxy("https://p.example/?u=")
      expect(attr('<audio src="https://feed.example/a.mp3">', "audio", "src")).toBe("https://feed.example/a.mp3")
   })

   // The browser resolves these against the document base, which in the
   // self-hosted layout is the origin root the admin API shares, and the writer's
   // allowlist keeps none of them — they reach the reader only from content that
   // skipped #sanitize (a pipe without it, or a peer store's articles).
   it("drops ping from a link and an area: a click would POST to every URL it lists", () => {
      const html =
         '<a href="https://example.org/x" ping="/api/fetch">x</a>' +
         '<map name="m"><area href="https://example.org/y" ping="http://localhost:3000/api/fetch"></map>'
      expect(attr(html, "a", "ping")).toBeNull()
      expect(attr(html, "area", "ping")).toBeNull()
      // The link itself is unaffected.
      expect(attr(html, "a", "href")).toBe("https://example.org/x")
   })

   it("drops the legacy background attribute, an image fetch on render", () => {
      const html =
         '<table background="/api/overview"><tr><td background="api/inspect?mode=validate">x</td></tr></table>'
      expect(attr(html, "table", "background")).toBeNull()
      expect(attr(html, "td", "background")).toBeNull()
   })

   it("removes <track> and <input>, whose src the reader never routes", () => {
      const out = sanitizeHtml(
         '<video src="https://cdn.example/v.mp4"><track default src="/api/overview"></video>' +
            '<input type="image" src="/api/overview"><p>ok</p>',
      )
      expect(out).not.toContain("<track")
      expect(out).not.toContain("<input")
      expect(out).not.toContain("/api/")
      expect(out).toContain("<p>ok</p>")
   })
})

describe("collapseBrokenMedia", () => {
   // The error event doesn't bubble; production registers the handler on the
   // content container with capture: true, which still sees descendant errors.
   const container = (html: string): HTMLElement => {
      const div = document.createElement("div")
      div.innerHTML = html
      div.addEventListener("error", collapseBrokenMedia, true)
      document.body.appendChild(div)
      return div
   }

   afterEach(() => {
      document.body.innerHTML = ""
   })

   it("collapses an img whose load failed", () => {
      const div = container('<p>text</p><img src="https://dead.example/x.png">')
      div.querySelector("img")!.dispatchEvent(new Event("error"))
      expect(div.querySelector("img")!.classList.contains("srr-broken")).toBe(true)
      expect(div.querySelector("p")!.classList.contains("srr-broken")).toBe(false)
   })

   it("collapses the video hosting a failed source child", () => {
      const div = container('<video><source src="https://dead.example/x.mp4"></video>')
      div.querySelector("source")!.dispatchEvent(new Event("error"))
      expect(div.querySelector("video")!.classList.contains("srr-broken")).toBe(true)
   })

   it("ignores errors from non-media elements", () => {
      const div = container("<p>text</p>")
      div.querySelector("p")!.dispatchEvent(new Event("error"))
      expect(div.querySelector(".srr-broken")).toBeNull()
   })

   // FEB3: alt text is what the picture SAID. Collapsing a dead <img> discarded
   // the only surviving description — worst on exactly the old articles whose
   // chart or diagram carried the point.
   it("keeps a dead image's alt text as a caption", () => {
      const div = container('<img src="https://dead.example/chart.png" alt="Revenue by quarter">')
      div.querySelector("img")!.dispatchEvent(new Event("error"))
      const note = div.querySelector(".srr-broken-alt")
      expect(note?.textContent).toBe("Revenue by quarter")
      // The element itself is still collapsed — the caption replaces it visually.
      expect(div.querySelector("img")!.classList.contains("srr-broken")).toBe(true)
   })

   it("leaves alt-less and decorative images to the plain collapse", () => {
      for (const html of ['<img src="x">', '<img src="x" alt="">', '<img src="x" alt="   ">']) {
         const div = container(html)
         div.querySelector("img")!.dispatchEvent(new Event("error"))
         expect(div.querySelector(".srr-broken-alt")).toBeNull()
         document.body.innerHTML = ""
      }
   })

   it("does not stack captions when the same image errors twice", () => {
      const div = container('<img src="x" alt="Diagram">')
      const img = div.querySelector("img")!
      img.dispatchEvent(new Event("error"))
      img.dispatchEvent(new Event("error"))
      expect(div.querySelectorAll(".srr-broken-alt").length).toBe(1)
   })

   it("has no alt to keep for video/audio", () => {
      const div = container('<video src="https://dead.example/x.mp4"></video>')
      div.querySelector("video")!.dispatchEvent(new Event("error"))
      expect(div.querySelector(".srr-broken-alt")).toBeNull()
   })
})

// FEB4 / POL5: two small content-mechanics rules the reader owns because the
// feed cannot be relied on for either.
describe("sanitizeHtml content mechanics", () => {
   const frag = (html: string) => {
      const t = document.createElement("template")
      t.innerHTML = sanitizeHtml(html)
      return t.content
   }

   it("forces controls + playsinline on a plain feed video (a dead frame otherwise)", () => {
      const v = frag('<video src="https://cdn.example/v.mp4"></video>').querySelector("video")!
      expect(v.hasAttribute("controls")).toBe(true)
      expect(v.hasAttribute("playsinline")).toBe(true)
   })

   it("leaves the GIF idiom chrome-less (autoplay video is a moving image, not a player)", () => {
      const v = frag('<video src="https://cdn.example/v.mp4" autoplay muted loop></video>').querySelector("video")!
      expect(v.hasAttribute("controls")).toBe(false)
   })

   it("keeps an explicit controls attribute as-is", () => {
      const v = frag('<video src="https://cdn.example/v.mp4" controls></video>').querySelector("video")!
      expect(v.hasAttribute("controls")).toBe(true)
   })

   it("demotes an in-content h1 to h2 so the masthead stays the only h1", () => {
      const c = frag('<h1 id="lede">Body heading</h1><h2>Sub</h2>')
      expect(c.querySelector("h1")).toBeNull()
      const h2s = c.querySelectorAll("h2")
      expect(h2s[0].textContent).toBe("Body heading")
      // Attributes and children ride across; the id still survives the walk.
      expect(h2s[0].getAttribute("id")).toBe("lede")
      expect(h2s.length).toBe(2)
   })

   it("still sanitizes the demoted heading's attributes", () => {
      const c = frag('<h1 onclick="x()" class="big" id="srr-info-title">t</h1>')
      const h2 = c.querySelector("h2")!
      expect(h2.hasAttribute("onclick")).toBe(false)
      expect(h2.hasAttribute("class")).toBe(false)
      expect(h2.hasAttribute("id")).toBe(false)
   })

   // A throw here is not caught inside the sanitizer: the article would
   // never render, and Retry would fail the same way.
   it("demotes an h1 of more children than one call can take as arguments", () => {
      const n = 200_000
      const c = sanitizeFragment(`<h1>a${"<wbr>".repeat(n)}b</h1>`)
      expect(c.querySelector("h1")).toBeNull()
      const h2 = c.querySelector("h2")!
      expect(h2.childNodes.length).toBe(n + 2)
      expect(h2.textContent).toBe("ab")
   })

   it("demotes an h1 carrying an attribute name the DOM refuses, dropping that attribute", () => {
      // The HTML parser admits `=x` as an attribute name; setAttribute throws
      // InvalidCharacterError on it (possible on a pipe without #sanitize).
      const c = frag('<h1 =x="1" id="lede">t</h1>')
      expect(c.querySelector("h1")).toBeNull()
      const h2 = c.querySelector("h2")!
      expect(h2.textContent).toBe("t")
      expect(h2.getAttribute("id")).toBe("lede")
      expect([...h2.attributes].map((a) => a.name)).toEqual(["id"])
   })
})

// PACK_BASE is the page origin's root (base.ts) — jsdom's http://localhost:3000/
// here — so relative asset keys resolve there.
describe("sanitizeHtml relative URL resolution", () => {
   const attr = (html: string, sel: string, name: string): string | null => {
      const t = document.createElement("template")
      t.innerHTML = sanitizeHtml(html)
      return t.content.querySelector(sel)!.getAttribute(name)
   }

   it("resolves an assets/ img src against the pack base (no proxy)", () => {
      expect(attr('<img src="assets/ab/0123456789abcdef.jpg">', "img", "src")).toBe(
         "http://localhost:3000/assets/ab/0123456789abcdef.jpg",
      )
   })

   it("drops a relative img src that is not an asset key, even one that stays on the base", () => {
      expect(attr('<img src="img/photo.jpg">', "img", "src")).toBeNull()
      expect(attr('<img src="/rooted.jpg">', "img", "src")).toBeNull()
   })

   it("drops a relative anchor href that is not an asset key", () => {
      expect(attr('<a href="docs/report.pdf">x</a>', "a", "href")).toBeNull()
   })

   it("drops a protocol-relative ref pointing at a foreign origin", () => {
      // "//evil.example" has no scheme so it's relative, but resolves to a foreign
      // origin — the bounds check drops it instead of letting the browser load it
      // direct (an IP-leak vector that the prior assets/-only check let through).
      expect(attr('<img src="//evil.example/x.jpg">', "img", "src")).toBeNull()
   })

   it("resolves assets/ video src and poster against the pack base", () => {
      const html =
         '<video src="assets/bb/2222222222222222.mp4" poster="assets/cc/3333333333333333.jpg" controls></video>'
      expect(attr(html, "video", "src")).toBe("http://localhost:3000/assets/bb/2222222222222222.mp4")
      expect(attr(html, "video", "poster")).toBe("http://localhost:3000/assets/cc/3333333333333333.jpg")
   })

   it("leaves external http(s) img URLs on the proxy path (no asset resolution)", () => {
      // Proxy is passthrough by default, so the external URL is unchanged and
      // is NOT rewritten to the pack base.
      const out = attr('<img src="https://cdn.example.com/x.jpg">', "img", "src")
      expect(out).toBe("https://cdn.example.com/x.jpg")
   })

   it("leaves external video URLs untouched", () => {
      const out = attr('<video src="https://cdn.example.com/v.mp4"></video>', "video", "src")
      expect(out).toBe("https://cdn.example.com/v.mp4")
   })

   it("resolves an assets/ anchor href against the pack base (self-hosted file)", () => {
      expect(attr('<a href="assets/de/9f019f019f019f01.pdf">doc</a>', "a", "href")).toBe(
         "http://localhost:3000/assets/de/9f019f019f019f01.pdf",
      )
   })

   it("leaves an external anchor href untouched (navigation, not an asset)", () => {
      expect(attr('<a href="https://example.com/page">x</a>', "a", "href")).toBe("https://example.com/page")
   })

   it("routes an external video poster through the image proxy (mirrors img.src)", () => {
      setImgProxy("https://my-proxy.example/?u=")
      const html = '<video src="https://cdn.example.com/v.mp4" poster="https://cdn.example.com/p.jpg"></video>'
      expect(attr(html, "video", "poster")).toBe(
         "https://my-proxy.example/?u=" + encodeURIComponent("https://cdn.example.com/p.jpg"),
      )
      // src stays direct — image proxies don't handle video.
      expect(attr(html, "video", "src")).toBe("https://cdn.example.com/v.mp4")
   })
})

// The store base is the deployment root in the self-hosted layout, so the reader,
// the packs and the admin API share one origin: an in-bounds ref is NOT thereby
// harmless. A content URL that resolves onto the page's server or the store's is
// kept only when it is exactly base + the key the writer emits — every other one
// is dropped, on every URL-bearing media/link attribute the sanitizer routes,
// including the ones that normalize to a path still on the base (the root base
// used here) and the ones spelled with a scheme that still resolve there.
describe("relative refs: only an asset key resolves against the store base", () => {
   const attr = (html: string, sel: string, name: string, base?: URL): string | null => {
      const t = document.createElement("template")
      t.innerHTML = sanitizeHtml(html, base)
      return t.content.querySelector(sel)!.getAttribute(name)
   }
   const KEY = "assets/ab/0123456789abcdef.jpg"
   // jsdom's page origin, where the admin API lives. HOME (the default base)
   // shares it; PEER is another server, so a row dropped against PEER is dropped
   // for the page's sake as much as for the peer's own.
   const PAGE = "http://localhost:3000"
   const HOME = PAGE + "/"
   const PEER = new URL("https://peer.example/store/")
   const EXT = "https://cdn.example/x.jpg"
   const DROPPED = [
      "assets/../api/preview?url=x&ingest=y",
      "assets/ab/../../api/x",
      `${KEY}?x=1`,
      `${KEY}#f`,
      "assets/%2e%2e/api/x",
      "/api/overview",
      "api/preview",
      // An http(s) scheme with no "//" is a RELATIVE ref to a parser whose base
      // shares that scheme — so the browser, resolving against the page, lands
      // "http:/api/x" on the page's own /api/x. The old string-shape test took
      // each for absolute, and nothing then routed them.
      "https:/api/x",
      "https:api/x",
      "https:\\api\\x",
      "HTTP:/api/x",
      // The page's own server spelled absolutely, and with the scheme swapped:
      // a browser upgrades an http subresource on an https page, and the front
      // proxy redirects port 80, so both reach the same handler.
      PAGE + "/api/x",
      "https://localhost:3000/api/x",
   ]
   const SITES: [string, (v: string) => string, string, string][] = [
      ["img src", (v) => `<img src="${v}">`, "img", "src"],
      ["video src", (v) => `<video src="${v}"></video>`, "video", "src"],
      ["video poster", (v) => `<video poster="${v}"></video>`, "video", "poster"],
      ["audio src", (v) => `<audio src="${v}"></audio>`, "audio", "src"],
      ["source src", (v) => `<video><source src="${v}"></video>`, "source", "src"],
      ["a href", (v) => `<a href="${v}">x</a>`, "a", "href"],
      ["area href", (v) => `<map name="m"><area href="${v}"></map>`, "area", "href"],
   ]

   beforeAll(() => {
      expect(location.origin).toBe(PAGE)
   })

   describe.each(SITES)("%s", (_site, wrap, sel, name) => {
      it.each(DROPPED)("drops %s", (ref) => {
         expect(attr(wrap(ref), sel, name)).toBeNull()
      })

      it("drops each of them against a peer base too", () => {
         for (const ref of DROPPED) expect(attr(wrap(ref), sel, name, PEER), ref).toBeNull()
      })

      it("resolves an asset key to base + key, home and peer alike", () => {
         expect(attr(wrap(KEY), sel, name)).toBe(HOME + KEY)
         // A peer article's key resolves against ITS OWN base, never home's (MS7).
         expect(attr(wrap(KEY), sel, name, PEER)).toBe(PEER.href + KEY)
      })

      it("keeps any spelling that resolves to exactly base + key, as that URL", () => {
         // The rule is on the resolved URL: these name the asset and nothing else.
         // The absolute one is what the player persists from a rendered element.
         for (const ref of [`./${KEY}`, HOME + KEY]) expect(attr(wrap(ref), sel, name), ref).toBe(HOME + KEY)
         expect(attr(wrap(PEER.href + KEY), sel, name, PEER)).toBe(PEER.href + KEY)
      })

      it("drops home's key spelled absolutely in a peer article: the page's server is not the peer's base", () => {
         expect(attr(wrap(HOME + KEY), sel, name, PEER)).toBeNull()
      })

      it("keeps a cross-origin absolute URL verbatim, home and peer alike", () => {
         expect(attr(wrap(EXT), sel, name)).toBe(EXT)
         expect(attr(wrap(EXT), sel, name, PEER)).toBe(EXT)
      })
   })

   it("drops a peer article's absolute ref to the PAGE, though it is cross-origin to the peer's base", () => {
      expect(attr(`<img src="${PAGE}/api/preview?url=x&amp;ingest=y">`, "img", "src", PEER)).toBeNull()
      expect(attr(`<a href="${PAGE}/api/preview?url=x&amp;ingest=y">x</a>`, "a", "href", PEER)).toBeNull()
   })

   it("drops a ref to the store's own host on the other default port", () => {
      // Not https://peer.example's origin, but upgraded (or redirected) onto it.
      expect(attr('<img src="http://peer.example/api/x">', "img", "src", PEER)).toBeNull()
      expect(attr('<a href="http://peer.example/api/x">x</a>', "a", "href", PEER)).toBeNull()
   })

   it("keeps a mixed-case key: the grammar is case-insensitive like ASSET_KEY and RE_ASSET", () => {
      // The writer's own key grammar allows an upper-case extension, and no
      // spelling the case-insensitive grammar admits can leave base/assets/.
      for (const key of ["assets/ab/0123456789abcdef.JPG", "assets/AB/0123456789ABCDEF.Jpg"])
         expect(attr(`<img src="${key}">`, "img", "src")).toBe(HOME + key)
   })

   it("keeps an extensionless key (the writer drops an unsafe extension)", () => {
      expect(attr('<img src="assets/ab/0123456789abcdef">', "img", "src")).toBe(HOME + "assets/ab/0123456789abcdef")
   })

   // D159: the one other URL on the store's server content may name is
   // the reader's own article route, the base plus exactly `#<id>` (route.ts
   // isPosInt) — a digest edition's story link, written `./#<id>`. Only a link
   // takes it: kept as the resolved URL, opening in this tab (handleRouteClick
   // turns the click into a hash change). Media never take it, and every other
   // spelling stays dropped.
   describe("the article route link (D159)", () => {
      const LINKS = SITES.filter(([s]) => s.endsWith(" href"))
      const MEDIA = SITES.filter(([s]) => !s.endsWith(" href"))
      const MAX = Number.MAX_SAFE_INTEGER
      const KEPT: [string, string][] = [
         ["./#12", HOME + "#12"],
         ["/#12", HOME + "#12"],
         [HOME + "#12", HOME + "#12"],
         ["./#0", HOME + "#0"],
         [`./#${MAX}`, HOME + `#${MAX}`],
         // The URL parser drops a tab or newline anywhere and leading and
         // trailing ASCII whitespace, as the browser does with the href: each
         // of these IS base + #12, so it is kept as that canonical URL.
         ["./#1\t2", HOME + "#12"],
         [" ./#12 ", HOME + "#12"],
         ["./#12 ", HOME + "#12"],
      ]
      const ROUTE_DROPPED = [
         "./#12x",
         "./#012",
         "./#12!x",
         "./#12!",
         "./?x#12",
         "./?#12",
         "//other/#12",
         "./api/x#12",
         "./x/#12",
         "./#",
         "./#-1",
         "./#+12",
         "./#1.5",
         "./#1e3",
         "./#%31%32",
         "./#12#3",
         `./#${MAX + 1}`,
         // Whitespace the parser keeps is escaped into the fragment (#1%202,
         // #12%C2%A0), and other digits are not ASCII ones (#%EF%BC%91…).
         "./#1 2",
         "./#12\u00a0",
         "./#１２",
         // The page's own server with the other scheme: on the guarded server,
         // but not the base, so it is not the route.
         "https://localhost:3000/#12",
      ]

      describe.each(LINKS)("%s", (_site, wrap, sel, name) => {
         it.each(KEPT)("keeps %s as %s, opening in this tab", (ref, want) => {
            const t = document.createElement("template")
            t.innerHTML = sanitizeHtml(wrap(ref))
            const a = t.content.querySelector(sel)!
            expect(a.getAttribute(name)).toBe(want)
            expect(a.getAttribute("target")).toBe("_self")
         })

         it.each(ROUTE_DROPPED)("drops %s", (ref) => {
            const t = document.createElement("template")
            t.innerHTML = sanitizeHtml(wrap(ref))
            const a = t.content.querySelector(sel)!
            expect(a.getAttribute(name)).toBeNull()
            expect(a.getAttribute("target")).toBeNull()
         })

         it("keeps no route against a peer base: only the reader's own base has one", () => {
            // PEER + #12 would be another server's page, which handleRouteClick
            // (judging against PACK_BASE) would leave to a same-tab navigation.
            for (const ref of ["./#12", PEER.href + "#12", HOME + "#12"]) {
               const t = document.createElement("template")
               t.innerHTML = sanitizeHtml(wrap(ref), PEER)
               const a = t.content.querySelector(sel)!
               expect(a.getAttribute(name), ref).toBeNull()
               expect(a.getAttribute("target"), ref).toBeNull()
            }
         })
      })

      describe.each(MEDIA)("%s", (_site, wrap, sel, name) => {
         it.each(KEPT.map(([ref]) => ref))("drops %s: a route is no media", (ref) => {
            expect(attr(wrap(ref), sel, name)).toBeNull()
         })
      })

      it("leaves a bare #12 an in-page fragment: only a ref that names the base is the route", () => {
         const t = document.createElement("template")
         t.innerHTML = sanitizeHtml('<a href="#12">12</a>')
         expect(t.content.querySelector("a")!.getAttribute("href")).toBe("#12")
      })

      it("is a content link's alone: the masthead permalink (linkHref) still drops it", () => {
         for (const ref of ["./#12", "/#12", HOME + "#12"]) expect(linkHref(ref, new URL(HOME)), ref).toBeNull()
      })
   })
})

// A relative ref the reader drops used to resolve onto the store base and 404,
// and the `error` collapsed the element (collapseBrokenMedia). Without a src
// nothing loads and nothing errors, so the sanitizer gives the element that
// treatment itself — an archived article's dead figure must not turn into a
// blank box the size of its width/height.
describe("a dropped relative media src reads as a failed load", () => {
   const frag = (html: string) => {
      const t = document.createElement("template")
      t.innerHTML = sanitizeHtml(html)
      return t.content
   }

   it("collapses an img whose src was dropped, keeping its alt as the caption", () => {
      const c = frag('<p>a</p><img src="fig.png" width="600" height="400"><img src="chart.png" alt="Chart of latency">')
      const [fig, chart] = c.querySelectorAll("img")
      expect(fig.classList.contains("srr-broken")).toBe(true)
      expect(fig.hasAttribute("src")).toBe(false)
      expect(chart.classList.contains("srr-broken")).toBe(true)
      expect(chart.nextElementSibling?.className).toBe("srr-broken-alt")
      expect(chart.nextElementSibling?.textContent).toBe("Chart of latency")
      expect(c.querySelectorAll(".srr-broken-alt").length).toBe(1)
   })

   it("collapses a video or audio whose src was dropped", () => {
      const c = frag('<video src="clip.mp4"></video><audio src="/ep.mp3"></audio>')
      expect(c.querySelector("video")!.classList.contains("srr-broken")).toBe(true)
      expect(c.querySelector("audio")!.classList.contains("srr-broken")).toBe(true)
   })

   it("leaves media that still loads, or never named a src, as it was", () => {
      const c = frag(
         '<img src="assets/ab/0123456789abcdef.jpg"><img src="https://cdn.example/x.jpg"><img alt="no src">' +
            '<video src="https://cdn.example/v.mp4" poster="poster.jpg"></video>',
      )
      expect(c.querySelector(".srr-broken")).toBeNull()
      expect(c.querySelector(".srr-broken-alt")).toBeNull()
      // A dropped poster is not a failed load: the video still plays.
      expect(c.querySelector("video")!.hasAttribute("poster")).toBe(false)
   })
})

// FEB1: a footnote round-trip needs BOTH halves — the marker link must stay
// same-document, and its target's id must survive. Before this, the anchor was
// pack-base-resolved into an absolute CDN URL that <base target="_blank"> opened
// in a dead new tab, which broke every longform/academic/newsletter article.
describe("in-page fragment anchors", () => {
   const frag = (html: string) => {
      const t = document.createElement("template")
      t.innerHTML = sanitizeHtml(html)
      return t.content
   }

   it("keeps a bare-# href verbatim instead of resolving it against the pack base", () => {
      const a = frag('<a href="#fn1">1</a>').querySelector("a")!
      expect(a.getAttribute("href")).toBe("#fn1")
   })

   it("overrides <base target=_blank> so a footnote does not open a new tab", () => {
      const a = frag('<a href="#fn1">1</a>').querySelector("a")!
      expect(a.getAttribute("target")).toBe("_self")
   })

   it('keeps the bare "#" scroll-to-top idiom', () => {
      expect(frag('<a href="#">top</a>').querySelector("a")!.getAttribute("href")).toBe("#")
   })

   it("drops a non-fragment relative href that carries a fragment (only a bare # is in-page)", () => {
      const a = frag('<a href="notes.html#fn1">1</a>').querySelector("a")!
      expect(a.hasAttribute("href")).toBe(false)
      expect(a.getAttribute("target")).toBeNull()
   })

   it("keeps a fragment verbatim whatever it spells — it never leaves the document", () => {
      const a = frag('<a href="#../api/preview?url=x">1</a>').querySelector("a")!
      expect(a.getAttribute("href")).toBe("#../api/preview?url=x")
      expect(a.getAttribute("target")).toBe("_self")
   })

   it("keeps a conservative id so the fragment has something to land on", () => {
      const c = frag('<li id="fn1">note</li><p id="fnref:3">x</p><span id="footnote-12">y</span>')
      expect(c.querySelector("li")!.getAttribute("id")).toBe("fn1")
      expect(c.querySelector("p")!.getAttribute("id")).toBe("fnref:3")
      expect(c.querySelector("span")!.getAttribute("id")).toBe("footnote-12")
   })

   // D199: a name clobbers document methods once the fragment is
   // appended to the page; only the writer's <map name> survives.
   it("drops name, which would clobber document methods", () => {
      const c = frag('<img name="getElementById"><form name="querySelector"><a name="x">y</a></form>')
      expect(c.querySelector("[name]")).toBeNull()
      const host = document.createElement("div")
      host.append(c)
      document.body.append(host)
      expect(typeof document.getElementById).toBe("function")
      host.remove()
   })

   it("keeps a map's name as the writer allows it, and only that", () => {
      const c = frag('<img usemap="#m"><map name="m"><area href="https://example.com/"></map>')
      expect(c.querySelector("map")!.getAttribute("name")).toBe("m")
      expect(frag('<map name="a b"></map>').querySelector("map")!.hasAttribute("name")).toBe(false)
   })

   it("drops an id that could shadow the reader's own chrome or is not a token", () => {
      // "srr-" is the reader's chrome prefix (the dialogs' aria-labelledby
      // targets); an article must never be able to claim one.
      expect(frag('<p id="srr-info-title">x</p>').querySelector("p")!.getAttribute("id")).toBeNull()
      expect(frag('<p id="has space">x</p>').querySelector("p")!.getAttribute("id")).toBeNull()
      expect(frag('<p id="9leading">x</p>').querySelector("p")!.getAttribute("id")).toBeNull()
      expect(
         frag(`<p id="${"x".repeat(80)}">y</p>`)
            .querySelector("p")!
            .getAttribute("id"),
      ).toBeNull()
   })
})

describe("handleFragmentClick", () => {
   const mount = (html: string) => {
      const host = document.createElement("div")
      host.innerHTML = sanitizeHtml(html)
      host.addEventListener("click", handleFragmentClick as EventListener)
      document.body.appendChild(host)
      return host
   }
   afterEach(() => {
      document.body.replaceChildren()
   })

   it("scrolls to the target and swallows the navigation (location.hash is the router)", () => {
      const host = mount('<a href="#fn1">1</a><li id="fn1">note</li>')
      const target = host.querySelector("#fn1") as HTMLElement
      const scrolled = vi.fn()
      target.scrollIntoView = scrolled
      const ev = new MouseEvent("click", { bubbles: true, cancelable: true })
      host.querySelector("a")!.dispatchEvent(ev)
      expect(scrolled).toHaveBeenCalled()
      expect(ev.defaultPrevented).toBe(true)
      // Focus moves too, so a keyboard/AT user actually arrives at the note.
      expect(target.getAttribute("tabindex")).toBe("-1")
   })

   it("still swallows a fragment naming nothing — the browser would write location.hash", () => {
      // Letting this through is not "do nothing": the browser's default for a
      // same-document fragment is to set location.hash, which the reader's own
      // hashchange handler reads as a route (clearing the active filter and the
      // resume position). Unresolvable fragments are the COMMON case on the
      // archive written before the writer-side `id` allowlist existed.
      const host = mount('<a href="#nowhere">x</a>')
      const ev = new MouseEvent("click", { bubbles: true, cancelable: true })
      host.querySelector("a")!.dispatchEvent(ev)
      expect(ev.defaultPrevented).toBe(true)
   })

   it("swallows a numeric fragment, which route() would read as a position", () => {
      const host = mount('<a href="#2">2</a>')
      const ev = new MouseEvent("click", { bubbles: true, cancelable: true })
      host.querySelector("a")!.dispatchEvent(ev)
      expect(ev.defaultPrevented).toBe(true)
   })

   // The sanitizer keeps an image map's <area href="#…"> verbatim as it keeps
   // an <a>'s, and a click on the mapped <img> lands on the <area>: left
   // alone, `#7!~saved` would open article 7 (marking it read) in ★ Saved.
   it("treats an image map's area as an in-page link too", () => {
      const host = mount(
         '<img usemap="#m" src="https://example.com/p.png"><map name="m">' +
            '<area shape="rect" coords="0,0,9,9" href="#fn1"><area shape="default" href="#7!~saved"></map>' +
            '<li id="fn1">note</li>',
      )
      const target = host.querySelector("#fn1") as HTMLElement
      const scrolled = vi.fn()
      target.scrollIntoView = scrolled
      const [toNote, toRoute] = host.querySelectorAll("area")
      const ev = new MouseEvent("click", { bubbles: true, cancelable: true })
      toNote.dispatchEvent(ev)
      expect(ev.defaultPrevented).toBe(true)
      expect(scrolled).toHaveBeenCalled()
      const ev2 = new MouseEvent("click", { bubbles: true, cancelable: true })
      toRoute.dispatchEvent(ev2)
      expect(ev2.defaultPrevented).toBe(true) // no router write
   })

   it("leaves modified clicks to the browser", () => {
      const host = mount('<a href="#fn1">1</a><li id="fn1">note</li>')
      ;(host.querySelector("#fn1") as HTMLElement).scrollIntoView = vi.fn()
      const ev = new MouseEvent("click", { bubbles: true, cancelable: true, ctrlKey: true })
      host.querySelector("a")!.dispatchEvent(ev)
      expect(ev.defaultPrevented).toBe(false)
   })

   it("ignores a non-fragment link", () => {
      const host = mount('<a href="https://example.com/">x</a>')
      const ev = new MouseEvent("click", { bubbles: true, cancelable: true })
      host.querySelector("a")!.dispatchEvent(ev)
      expect(ev.defaultPrevented).toBe(false)
   })

   it("ignores an article route link: that one is handleRouteClick's (D159)", () => {
      const host = mount('<a href="./#12">story</a>')
      let claimed: boolean | null = null
      // Record the verdict, then stop jsdom following the link: it would move
      // location.hash under the rest of the file.
      host.addEventListener("click", (e) => {
         claimed = e.defaultPrevented
         e.preventDefault()
      })
      host.querySelector("a")!.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }))
      expect(claimed).toBe(false)
   })
})

// D159: the route half of the article route link. A plain click on a
// link the sanitizer kept as the route writes the hash itself, so the router's
// hashchange opens that article in this tab and Back returns; a modified click
// is the browser's (a new tab boots on the same hash).
describe("handleRouteClick (D159)", () => {
   // Whether handleRouteClick claimed the last click. A listener after it
   // records that, then stops jsdom following the link itself, which would
   // move location.hash for a fragment-only change whoever claimed it.
   let claimed: boolean | null = null
   const mount = (html: string, raw = false) => {
      const host = document.createElement("div")
      host.innerHTML = raw ? html : sanitizeHtml(html)
      host.addEventListener("click", handleRouteClick as EventListener)
      host.addEventListener("click", (e) => {
         claimed = e.defaultPrevented
         e.preventDefault()
      })
      document.body.appendChild(host)
      return host
   }
   const click = (el: Element, init: MouseEventInit = {}) => {
      el.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, ...init }))
   }
   beforeEach(() => {
      claimed = null
      history.replaceState(null, "", "/#5!world")
   })
   afterEach(() => {
      document.body.replaceChildren()
      history.replaceState(null, "", "/")
   })

   it("a plain click on a route link sets the hash to that article and claims the click", () => {
      const host = mount('<p>lead <a href="./#12"><b>story</b></a></p>')
      click(host.querySelector("b")!)
      expect(claimed).toBe(true)
      expect(location.hash).toBe("#12")
   })

   it("an <area> route link too, and id 0 is an article", () => {
      const host = mount('<map name="m"><area href="./#0"></map>')
      click(host.querySelector("area")!)
      expect(claimed).toBe(true)
      expect(location.hash).toBe("#0")
   })

   it.each<[string, MouseEventInit]>([
      ["ctrl", { ctrlKey: true }],
      ["meta", { metaKey: true }],
      ["shift", { shiftKey: true }],
      ["alt", { altKey: true }],
      ["middle button", { button: 1 }],
   ])("leaves a %s click to the browser", (_name, init) => {
      const host = mount('<a href="./#12">story</a>')
      click(host.querySelector("a")!, init)
      expect(claimed).toBe(false)
      expect(location.hash).toBe("#5!world")
   })

   it("leaves a click an earlier handler claimed", () => {
      const host = mount('<a href="./#12">story</a>')
      const a = host.querySelector("a")!
      a.addEventListener("click", (e) => e.preventDefault())
      click(a)
      expect(location.hash).toBe("#5!world")
   })

   it.each([
      ["an in-page fragment", '<a href="#12">12</a>'],
      ["an external link", '<a href="https://example.com/#12">x</a>'],
      ["a dropped own-origin link", '<a href="./#12!x">x</a>'],
   ])("ignores %s", (_name, html) => {
      const host = mount(html)
      click(host.querySelector("a")!)
      expect(claimed).toBe(false)
      expect(location.hash).toBe("#5!world")
   })

   it("acts only on the sanitizer's own spelling of the route, the resolved URL", () => {
      // Unsanitized markup: a relative or bare spelling is not what the
      // sanitizer leaves, so the handler does not take it for the route.
      for (const href of ["./#12", "/#12", "#12"]) {
         const host = mount(`<a href="${href}">x</a>`, true)
         click(host.querySelector("a")!)
         expect(claimed, href).toBe(false)
         host.remove()
      }
      expect(location.hash).toBe("#5!world")
   })

   it("ignores a route link outside its host", () => {
      const host = mount("<p>x</p>")
      const outside = document.createElement("div")
      outside.innerHTML = sanitizeHtml('<a href="./#12">x</a>')
      document.body.appendChild(outside)
      // Dispatched at the host with a target outside it, as a listener on an
      // ancestor would see it: currentTarget does not contain the link.
      const ev = new MouseEvent("click", { bubbles: true, cancelable: true })
      Object.defineProperty(ev, "target", { value: outside.querySelector("a") })
      host.dispatchEvent(ev)
      expect(claimed).toBe(false)
   })
})

// FMT2a: the ★-Saved pin path's input. The whole function IS its regex — the
// gate deciding which of an article's references are store objects worth
// pinning — and app.test.ts mocks ./sanitize wholesale, so this is the only place it
// actually runs.
describe("extractAssetKeys", () => {
   const KEY = "assets/ab/0123456789abcdef.jpg"

   it("collects self-hosted keys across the backend's whole asset attribute set", () => {
      const keys = extractAssetKeys(
         `<img src="assets/00/00112233445566aa.png">` +
            `<video src="assets/11/1122334455667788.webm" poster="assets/22/2233445566778899.jpg"></video>` +
            `<audio src="assets/33/33445566778899aa.opus"></audio>` +
            `<source src="assets/44/445566778899aabb.webm">` +
            // A self-hosted PDF is as much part of a saved article as its images.
            `<a href="assets/55/5566778899aabbcc.pdf">paper</a>`,
      )
      expect(keys.sort()).toEqual(
         [
            "assets/00/00112233445566aa.png",
            "assets/11/1122334455667788.webm",
            "assets/22/2233445566778899.jpg",
            "assets/33/33445566778899aa.opus",
            "assets/44/445566778899aabb.webm",
            "assets/55/5566778899aabbcc.pdf",
         ].sort(),
      )
   })

   it("takes an extension-less key and dedups repeats", () => {
      expect(extractAssetKeys(`<img src="assets/ab/0123456789abcdef">`)).toEqual(["assets/ab/0123456789abcdef"])
      expect(extractAssetKeys(`<img src="${KEY}"><img src="${KEY}">`)).toEqual([KEY])
   })

   it("ignores everything that is not a key of THIS store", () => {
      for (const html of [
         `<img src="https://cdn.example/photo.jpg">`, // external
         `<img src="images/photo.jpg">`, // relative, but not an asset key
         // Anchored at both ends: an external URL that merely CONTAINS a
         // key-shaped path is not a key of this store.
         `<img src="https://evil.example/${KEY}">`,
         `<img src="assets/ab/0123456789abcde.jpg">`, // 15 hex, not 16
         `<img src="assets/ab/0123456789abcdefff.jpg">`, // 17 hex
         `<img src="assets/abc/0123456789abcdef.jpg">`, // 3-hex shard
         `<img src="assets/zz/0123456789abcdef.jpg">`, // non-hex shard
         `<img src="assets/ab/0123456789abcdeg.jpg">`, // non-hex stem
         `<a href="#fn1">note</a>`,
         "",
      ]) {
         expect(extractAssetKeys(html)).toEqual([])
      }
   })

   it("does not leak the parse into sanitizeFragment's shared template", () => {
      extractAssetKeys(`<img src="${KEY}">`)
      // Both use one module-level <template>; a left-behind parse would surface
      // as extra nodes in the next sanitize.
      const t = document.createElement("template")
      t.innerHTML = sanitizeHtml("<p>after</p>")
      expect(t.content.querySelectorAll("img").length).toBe(0)
      expect(t.content.textContent).toBe("after")
   })
})

describe("extractPrefetchMedia", () => {
   const BASE = "http://localhost:3000/"

   it("returns all http(s) img srcs as images", () => {
      const html = '<p>x</p><img src="http://a.com/1.jpg"><img src="https://b.com/2.png"><img src="http://c.com/3.gif">'
      expect(extractPrefetchMedia(html).images).toEqual([
         "http://a.com/1.jpg",
         "https://b.com/2.png",
         "http://c.com/3.gif",
      ])
   })

   it("returns empty lists for no media or empty input", () => {
      expect(extractPrefetchMedia("<p>no images</p>")).toEqual({ images: [], videos: [] })
      expect(extractPrefetchMedia("")).toEqual({ images: [], videos: [] })
   })

   it("extracts unquoted src (backend #minify strips quotes for clean URLs)", () => {
      const html = "<p><a href=https://example.com/post/ABC><img src=https://cdn.example/img/ABC.jpg alt=t></a></p>"
      expect(extractPrefetchMedia(html).images).toEqual(["https://cdn.example/img/ABC.jpg"])
   })

   it("skips non-http schemes and drops an off-base protocol-relative ref", () => {
      // data: is not http(s) — skipped. "//cdn/x.jpg" is not spelled with an
      // http(s) scheme, so it means one URL against the store base and another
      // against the page, and is dropped — same routing as sanitizeHtml's render.
      const html = '<img src="data:image/png;base64,xx"><img src="//cdn/x.jpg"><img src="https://ok.com/x.jpg">'
      expect(extractPrefetchMedia(html).images).toEqual(["https://ok.com/x.jpg"])
   })

   it("resolves a relative assets/ src against the pack base (self-hosted media prefetches too)", () => {
      expect(extractPrefetchMedia('<img src="assets/ab/0123456789abcdef.webp">').images).toEqual([
         BASE + "assets/ab/0123456789abcdef.webp",
      ])
   })

   it("warms no store-origin URL for a crafted relative ref — only the asset key's", () => {
      // The neighbour's images load before the user opens it, so this list is
      // the zero-click half: nothing here may name a same-origin non-asset path.
      const key = "assets/ab/0123456789abcdef.jpg"
      const html =
         '<img src="assets/../api/preview?url=x&ingest=y"><img src="/api/overview">' +
         '<video poster="api/preview" src="assets/ab/../../api/x"></video>' +
         '<video><source src="assets/%2e%2e/api/x"></video>' +
         `<img src="${key}">`
      expect(extractPrefetchMedia(html)).toEqual({ images: [BASE + key], videos: [] })
      const peer = new URL("https://peer.example/store/")
      expect(extractPrefetchMedia(html, peer)).toEqual({ images: [peer.href + key], videos: [] })
   })

   it("warms nothing on the page's server or the store's but the asset key, however a ref is spelled", () => {
      // Schemed spellings the browser resolves onto the page, and the page's own
      // origin spelled absolutely — none of which may reach the image proxy
      // either. A third-party URL still warms, proxied like its render.
      setImgProxy("https://p.example/?u=")
      const key = "assets/ab/0123456789abcdef.jpg"
      const ext = "https://cdn.example/x.jpg"
      const html =
         '<img src="https:/api/x"><img src="https:api/x"><img src="https:\\api\\x"><img src="HTTP:/api/x">' +
         '<img src="http://localhost:3000/api/preview?url=x&amp;ingest=y">' +
         '<video poster="http://localhost:3000/api/x" src="https://localhost:3000/api/v"></video>' +
         '<video><source src="http:/api/v"></video>' +
         `<img src="${key}"><img src="${ext}">`
      const proxied = "https://p.example/?u=" + encodeURIComponent(ext)
      expect(location.origin).toBe("http://localhost:3000")
      expect(extractPrefetchMedia(html)).toEqual({ images: [BASE + key, proxied], videos: [] })
      // A peer article: the page's server is still off limits, though it is
      // cross-origin to the peer's own base.
      const peer = new URL("https://peer.example/store/")
      expect(extractPrefetchMedia(html, peer)).toEqual({ images: [peer.href + key, proxied], videos: [] })
   })

   it("proxies img src and video poster, exactly as sanitizeHtml renders them", () => {
      const prefix = "https://proxy.test/?u="
      setImgProxy(prefix)
      const html = '<img src="http://a.com/1.jpg"><video poster="http://b.com/p.jpg" src="http://b.com/v.mp4"></video>'
      const media = extractPrefetchMedia(html)
      expect(media.images).toEqual([imgProxy("http://a.com/1.jpg", prefix), imgProxy("http://b.com/p.jpg", prefix)])
      // Video sources are never proxied (image proxies don't handle video).
      expect(media.videos).toEqual(["http://b.com/v.mp4"])
   })

   it("extracts video poster into images and video src into videos", () => {
      const html = '<video poster="https://cdn.example/p.jpg" src="https://cdn.example/v.webm"></video>'
      expect(extractPrefetchMedia(html)).toEqual({
         images: ["https://cdn.example/p.jpg"],
         videos: ["https://cdn.example/v.webm"],
      })
   })

   it("falls back to the first <source> when <video> has no src", () => {
      const html = '<video><source src="https://cdn.example/v1.webm"><source src="https://cdn.example/v2.mp4"></video>'
      expect(extractPrefetchMedia(html).videos).toEqual(["https://cdn.example/v1.webm"])
   })

   it("resolves a relative video src against the pack base", () => {
      expect(extractPrefetchMedia('<video src="assets/ab/0123456789abcdef.webm"></video>').videos).toEqual([
         BASE + "assets/ab/0123456789abcdef.webm",
      ])
   })

   it("dedupes repeated URLs (pre-#dedupmedia articles repeat media)", () => {
      const html = '<img src="https://a.com/x.jpg"><img src="https://a.com/x.jpg"><img src="https://a.com/y.jpg">'
      expect(extractPrefetchMedia(html).images).toEqual(["https://a.com/x.jpg", "https://a.com/y.jpg"])
   })

   it("ignores an <img> with only srcset or only data-src (nothing the render would fetch)", () => {
      // DOM parse reads the real src attribute — a data-src lazy placeholder is
      // not scraped (the old regex's \bsrc fallback was a documented accident).
      expect(extractPrefetchMedia('<img srcset="https://cdn.example/a 1x, https://cdn.example/b 2x">').images).toEqual(
         [],
      )
      expect(extractPrefetchMedia('<img data-src="https://lazy.example/x.jpg">').images).toEqual([])
   })

   it("reads the real src when a data-src placeholder precedes it", () => {
      const html = '<img data-src="https://lazy.example/placeholder.gif" src="https://cdn.example/real.jpg">'
      expect(extractPrefetchMedia(html).images).toEqual(["https://cdn.example/real.jpg"])
   })

   it("matches the exact URL sanitizeHtml writes (prefetch and render share one cache entry)", () => {
      setImgProxy("https://proxy.test/?u=")
      const raw = "http://example.com/pic.jpg"
      const t = document.createElement("template")
      t.innerHTML = sanitizeHtml(`<img src="${raw}">`)
      expect(extractPrefetchMedia(`<img src="${raw}">`).images).toEqual([
         t.content.querySelector("img")!.getAttribute("src"),
      ])
   })
})

describe("image proxy", () => {
   it("defaults to passthrough when no localStorage override is set", () => {
      expect(getImgProxy()).toBe("")
      const raw = "https://example.com/x.jpg"
      expect(imgProxy(raw, getImgProxy())).toBe(raw)
   })

   it("returns the raw URL when prefix is empty (proxy disabled)", () => {
      const raw = "https://example.com/x.jpg"
      expect(imgProxy(raw, "")).toBe(raw)
   })

   it("supports a custom proxy prefix", () => {
      const raw = "https://example.com/x.jpg"
      const prefix = "https://imagor.example.com/unsafe/600x600/filters:format(webp)/"
      expect(imgProxy(raw, prefix)).toBe(prefix + encodeURIComponent(raw))
   })

   it("URL-encodes the source so query strings and spaces survive", () => {
      const raw = "https://example.com/a b.jpg?x=1&y=2"
      const prefix = "https://p.example/?u="
      expect(imgProxy(raw, prefix)).toBe(prefix + encodeURIComponent(raw))
   })

   it("uses localStorage override when set", () => {
      setImgProxy("https://my-proxy.example/?u=")
      const out = imgProxy("https://example.com/x.jpg", getImgProxy())
      expect(out.startsWith("https://my-proxy.example/?u=")).toBe(true)
   })

   it("passes through even when localStorage explicitly stores empty string", () => {
      setImgProxy("")
      const raw = "https://example.com/x.jpg"
      expect(imgProxy(raw, getImgProxy())).toBe(raw)
   })
})

// Regression coverage for the 2026-07-10 frontend audit fixes.
describe("sanitizeHtml audit fixes", () => {
   const attr = (html: string, sel: string, name: string): string | null => {
      const t = document.createElement("template")
      t.innerHTML = sanitizeHtml(html)
      return t.content.querySelector(sel)!.getAttribute(name)
   }

   // A malformed relative reference makes `new URL()` THROW (not return); the
   // sanitizer must drop the attribute rather than let the throw crash the whole
   // article render.
   it("does not throw on a malformed relative URL and drops the attribute", () => {
      for (const bad of ["//[", "//[::bad", "//%", "//user@[", "//10.0.0.1:99999999"]) {
         expect(() => sanitizeHtml(`<img src="${bad}">`)).not.toThrow()
         expect(attr(`<img src="${bad}">`, "img", "src")).toBeNull()
      }
   })

   // <template> content lives in a DocumentFragment the walker doesn't descend
   // into, so it must be removed wholesale like the other foreign-content tags.
   it("removes <template> and its unsanitized content", () => {
      expect(sanitizeHtml('<template><img src=x onerror="alert(1)"><script>x()</script></template><p>ok</p>')).toBe(
         "<p>ok</p>",
      )
   })

   // URL_DENY must guard only URL-bearing attributes, not strip benign text
   // attributes that merely start with a scheme-like word.
   it("keeps a benign non-URL attribute whose value starts with a scheme word", () => {
      expect(attr('<abbr title="data: the new oil">x</abbr>', "abbr", "title")).toBe("data: the new oil")
      expect(attr('<img src="assets/ab/cd.jpg" alt="file: not found">', "img", "alt")).toBe("file: not found")
   })

   // …but a javascript: (etc.) URL in an actual URL attribute is still dropped.
   it("still strips a javascript: href after narrowing URL_DENY to URL attributes", () => {
      expect(attr('<a href="javascript:alert(1)">x</a>', "a", "href")).toBeNull()
   })

   // Mirror the backend bluemonday allowlist: an absolute anchor scheme outside
   // it is dropped as a defense-in-depth parity measure.
   it("drops an absolute anchor href whose scheme is outside the allowlist", () => {
      expect(attr('<a href="ftp://host/f">f</a>', "a", "href")).toBeNull()
      expect(attr('<a href="blob:https://x/abc">b</a>', "a", "href")).toBeNull()
   })

   it("keeps allowlisted absolute anchor hrefs (mailto/http/https/tel/geo/magnet)", () => {
      expect(attr('<a href="mailto:a@b.com">m</a>', "a", "href")).toBe("mailto:a@b.com")
      expect(attr('<a href="https://example.com/x">h</a>', "a", "href")).toBe("https://example.com/x")
      expect(attr('<a href="tel:+15551234">call</a>', "a", "href")).toBe("tel:+15551234")
      expect(attr('<a href="geo:37.78,-122.39">map</a>', "a", "href")).toBe("geo:37.78,-122.39")
      expect(attr('<a href="magnet:?xt=urn:btih:abc">t</a>', "a", "href")).toBe("magnet:?xt=urn:btih:abc")
   })

   // D115: the allowlist is the writer's own list, which gen-ts emits from
   // mod.URLSchemes, so the reader keeps every scheme the writer keeps — the
   // http(s) pair only with its "//" authority (routeContentUrl's rule).
   it.each(URL_SCHEMES.split(" "))("keeps an anchor href in the writer's %s: scheme", (scheme) => {
      const href = scheme === "http" || scheme === "https" ? `${scheme}://example.com/x` : `${scheme}:x`
      expect(attr(`<a href="${href}">x</a>`, "a", "href")).toBe(href)
   })
})

describe("collapseBrokenMedia audit fixes", () => {
   const container = (html: string): HTMLElement => {
      const div = document.createElement("div")
      div.innerHTML = html
      div.addEventListener("error", collapseBrokenMedia, true)
      document.body.appendChild(div)
      return div
   }

   afterEach(() => {
      document.body.innerHTML = ""
   })

   it("collapses an audio whose load failed", () => {
      const div = container('<audio src="https://dead.example/a.webm" controls></audio>')
      div.querySelector("audio")!.dispatchEvent(new Event("error"))
      expect(div.querySelector("audio")!.classList.contains("srr-broken")).toBe(true)
   })

   it("collapses the audio hosting a failed source child", () => {
      const div = container('<audio controls><source src="https://dead.example/a.webm"></audio>')
      div.querySelector("source")!.dispatchEvent(new Event("error"))
      expect(div.querySelector("audio")!.classList.contains("srr-broken")).toBe(true)
   })
})

describe("data-drr hooks (D140)", () => {
   it("keeps the summary card hooks (D156)", () => {
      const values = ["summary", "lead", "points", "figures", "steps", "step", "code", "links"]
      const out = document.createElement("div")
      for (const v of values) {
         const h = `data-drr="${v}"`
         out.append(
            sanitizeFragment(
               `<div ${h}><ul ${h}><li ${h}>x</li></ul><ol ${h}><li>y</li></ol><pre ${h}><code ${h}>z</code></pre>` +
                  `<table ${h}><tbody><tr ${h}><th ${h}>a</th><td ${h}>b</td></tr></tbody></table></div>`,
            ),
         )
      }
      for (const el of ["div", "ul", "ol", "li", "pre", "code", "table", "tr", "th", "td"])
         for (const v of values) expect(out.querySelector(`${el}[data-drr="${v}"]`), `${el} ${v}`).not.toBeNull()
   })

   it("keeps data-drr hooks", () => {
      const values = ["card", "photo", "product", "prices", "price", "old", "discount", "note", "where", "buy", "sep"]
      const html =
         values.map((v) => `<p data-drr="${v}">x</p>`).join("") +
         '<hr data-drr="sep"><img data-drr="photo" src="https://example.com/a.jpg"><a data-drr="buy" href="https://example.com/x">x</a>'
      const out = document.createElement("div")
      out.append(sanitizeFragment(html))
      for (const v of values) expect(out.querySelector(`[data-drr="${v}"]`)).not.toBeNull()
      expect(out.querySelector('img[data-drr="photo"]')).not.toBeNull()
      expect(out.querySelector('a[data-drr="buy"]')).not.toBeNull()
   })
})

import { beforeEach, describe, expect, it, vi } from "vitest"

import type { Feed } from "./data"
import { type IArticleWire } from "./format.gen"

vi.mock("./data", () => ({
   feedTitle: (f: number) => (f === 7 ? "The Wire" : "Other"),
}))

import {
   buildContent,
   digestReadLabel,
   paintMasthead,
   stampContentHost,
   summaryShown,
   toggleSummary,
   type ArticleRefs,
} from "./article-view"

function makeRefs(): ArticleRefs {
   const root = document.createElement("article")
   root.className = "srr-reader"
   root.innerHTML =
      '<div class="srr-title-row"><div class="srr-kicker"><span class="srr-source"></span></div>' +
      '<h1 class="srr-title"></h1><div class="srr-byline">' +
      '<time class="srr-date"></time><span class="srr-byline-tier" hidden></span></div></div>' +
      '<a class="srr-open-original" hidden></a><div class="srr-content"></div>'
   return {
      root,
      open: root.querySelector(".srr-open-original") as HTMLAnchorElement,
      source: root.querySelector(".srr-source") as HTMLElement,
      byline: root.querySelector(".srr-byline") as HTMLElement,
      tier: root.querySelector(".srr-byline-tier") as HTMLElement,
      date: root.querySelector(".srr-date") as HTMLElement,
      title: root.querySelector(".srr-title") as HTMLElement,
      content: root.querySelector(".srr-content") as HTMLElement,
   }
}

describe("paintMasthead", () => {
   let refs: ArticleRefs
   // The article's store, on a server of its own (the page is jsdom's location).
   const base = new URL("https://store.example/s/")
   beforeEach(() => {
      refs = makeRefs()
   })

   // The byline's dots come from the card the reader opened (D189), its
   // filled ones alone, so their count is the tier (D225), named by it.
   // A skip fills none and shows nothing, as an unscored article does: the
   // span is hidden, so its name ("Skip") is not heard either.
   it("paints the tier's filled dots alone in the byline, and nothing when unscored or skip", () => {
      const article = { f: 7, a: 1, t: "Headline", c: "<p>x</p>" }
      for (const [tier, n, name] of [
         [1, 1, "Maybe"],
         [2, 2, "Worth reading"],
         [3, 3, "Must read"],
      ] as const) {
         paintMasthead(refs, article, undefined, base, tier)
         expect(refs.tier!.hidden).toBe(false)
         expect([refs.tier!.querySelectorAll("i").length, refs.tier!.querySelectorAll("i.on").length]).toEqual([n, n])
         expect([refs.tier!.getAttribute("role"), refs.tier!.getAttribute("aria-label")]).toEqual(["img", name])
      }
      paintMasthead(refs, article, undefined, base, null)
      expect(refs.tier!.hidden).toBe(true)
      paintMasthead(refs, article, undefined, base, 0)
      expect(refs.tier!.hidden, "a skip fills no dot").toBe(true)
      expect(refs.tier!.children.length).toBe(0)
   })

   // D225: the byline under the headline holds the dateline, the
   // tier's filled dots and (laid over its right end) the Summary toggle, so it
   // shows when any of the three has something to show and takes no room
   // otherwise. An undated, unscored article with a summary keeps it for the
   // toggle's line.
   it("shows the byline for a date, a tier or a summary, and hides it with none of them", () => {
      const dated = { f: 7, a: 1, p: 1_700_000_000, t: "Headline", c: "<p>x</p>" }
      const undated = { f: 7, a: 1, t: "Headline", c: "<p>x</p>" }
      paintMasthead(refs, dated, undefined, base)
      expect([refs.byline.hidden, refs.date.hidden]).toEqual([false, false])
      paintMasthead(refs, undated, undefined, base)
      expect([refs.byline.hidden, refs.date.hidden]).toEqual([true, true])
      paintMasthead(refs, undated, undefined, base, 0)
      expect([refs.byline.hidden, refs.tier!.hidden], "a skip shows no dot").toEqual([true, true])
      paintMasthead(refs, undated, undefined, base, 1)
      expect([refs.byline.hidden, refs.tier!.hidden], "a maybe shows one").toEqual([false, false])
      paintMasthead(refs, { ...undated, s: "<p>sum</p>" }, undefined, base)
      expect(refs.byline.hidden, "the summary's toggle sits on the byline's line").toBe(false)
   })

   it("fills source, title and the source tint, and leaves the tag out", () => {
      paintMasthead(refs, { f: 7, a: 1, t: "Headline", l: "https://ex.com/a", c: "<p>x</p>" }, { tag: "world" }, base)
      expect(refs.source.textContent).toBe("The Wire")
      expect(refs.title.textContent).toBe("Headline")
      // The kicker is the source alone (the dateline is the byline's,
      // D225); the feed's tag is not shown (D133).
      expect(refs.root.textContent).not.toContain("world")
      expect(refs.root.dataset.src).toBeDefined()
      // The headline is plain text; the ↗ link carries the permalink (D132).
      expect(refs.open!.getAttribute("href")).toBe("https://ex.com/a")
      expect(refs.open!.hidden).toBe(false)
      expect(refs.root.querySelector(".srr-title-row")!.hasAttribute("href")).toBe(false)
   })

   it("renders an untitled article as empty text, never the string undefined", () => {
      paintMasthead(refs, { f: 7, a: 1, c: "<p>x</p>" }, undefined, base)
      expect(refs.title.textContent).toBe("")
   })

   it("refuses a javascript: permalink", () => {
      paintMasthead(refs, { f: 7, a: 1, l: "javascript:alert(1)", c: "" }, undefined, base)
      expect(refs.open!.hasAttribute("href")).toBe(false)
      expect(refs.open!.hidden, "no link, no ↗").toBe(true)
   })

   it("refuses a permalink onto the page's server or the store's, however it is spelled", () => {
      // The permalink is article content like any <a href> in it, and takes the
      // same rule: the page is where the admin API lives, and a click would
      // open it with the session cookie.
      expect(location.origin).toBe("http://localhost:3000")
      for (const l of [
         "https:/api/x",
         "https:api/x",
         "HTTP:/api/x",
         "/api/x",
         "http://localhost:3000/api/preview?url=x&ingest=y",
         "https://store.example/api/x",
      ]) {
         paintMasthead(refs, { f: 7, a: 1, l, c: "" }, undefined, base)
         expect(refs.open!.hasAttribute("href"), l).toBe(false)
      }
      // The writer's other link schemes still make a permalink.
      paintMasthead(refs, { f: 7, a: 1, l: "mailto:desk@example.org", c: "" }, undefined, base)
      expect(refs.open!.getAttribute("href")).toBe("mailto:desk@example.org")
   })

   // The pager's preview has no actions, so no ↗: its masthead paints without one.
   it("paints a masthead without an open link (the pager's)", () => {
      const pager: ArticleRefs = { ...refs, open: undefined }
      paintMasthead(pager, { f: 7, a: 1, t: "Headline", l: "https://ex.com/a", c: "" }, undefined, base)
      expect(pager.title.textContent).toBe("Headline")
      expect(pager.root.querySelector("[href]")).toBeNull()
   })

   // D168: an article that opens on a summary marks the root, which
   // shows the Summary toggle and makes the byline reserve its column
   // (D225), on the reader and on the pager's preview alike; an
   // expired one (no `c`) shows no summary.
   it("marks an article with a summary on the root, and clears the mark for the next without one", () => {
      paintMasthead(refs, { f: 7, a: 0, c: "<p>x</p>", s: "<p>sum</p>" }, undefined, base)
      expect(refs.root.classList.contains("srr-reader-summarized")).toBe(true)
      paintMasthead(refs, { f: 7, a: 0, c: "<p>x</p>" }, undefined, base)
      expect(refs.root.classList.contains("srr-reader-summarized")).toBe(false)
      paintMasthead(refs, { f: 7, a: 0, s: "<p>sum</p>" } as IArticleWire, undefined, base)
      expect(refs.root.classList.contains("srr-reader-summarized")).toBe(false)
   })

   it("marks a titleless feed on the root", () => {
      paintMasthead(refs, { f: 7, a: 1, c: "" }, { nt: true }, base)
      expect(refs.root.classList.contains("srr-reader-titleless")).toBe(true)
   })
})

describe("stampContentHost", () => {
   it("stamps the article language and dir=auto", () => {
      const host = document.createElement("div")
      stampContentHost(host, { f: 1, a: 1, c: "", g: "es" })
      expect(host.lang).toBe("es")
      expect(host.dir).toBe("auto")
   })

   it("declares UNKNOWN rather than inheriting when the article has no lang", () => {
      const host = document.createElement("div")
      host.lang = "es"
      stampContentHost(host, { f: 1, a: 1, c: "" })
      expect(host.lang).toBe("")
      expect(host.hasAttribute("lang")).toBe(true)
   })
})

describe("buildContent", () => {
   it("returns the sanitized article nodes", () => {
      const frag = buildContent({ f: 1, a: 1, c: "<p>hello</p>" }, new URL("https://cdn.example/"), { inert: false })
      const host = document.createElement("div")
      host.append(frag)
      expect(host.querySelector("p")?.textContent).toBe("hello")
   })

   it("resolves an asset key against the article's own store base, not the home one", () => {
      // A base other than PACK_BASE, the home base the sanitizer falls back to: a peer
      // article's keys resolve against the base it is given.
      const key = "assets/ab/0123456789abcdef.jpg"
      const peer = new URL("https://peer.example/store/")
      const host = document.createElement("div")
      host.append(buildContent({ f: 1, a: 1, c: `<img src="${key}">` }, peer, { inert: false }))
      expect(host.querySelector("img")?.getAttribute("src")).toBe(peer.href + key)
   })

   it("returns the compaction tombstone when content is absent", () => {
      const frag = buildContent({ f: 1, a: 1 } as IArticleWire, new URL("https://cdn.example/"), { inert: false })
      const host = document.createElement("div")
      host.append(frag)
      expect(host.textContent).not.toContain("undefined")
      expect(host.textContent!.length).toBeGreaterThan(0)
   })
})

describe("the 410 tombstone nav builds (design §7.6, RDR-10)", () => {
   it("keeps the card's feed and title in the masthead and says the article is no longer stored", () => {
      const refs = makeRefs()
      const base = new URL("https://store.example/s/")
      const gone: IArticleWire = { f: 7, a: 1, t: "x", c: undefined as unknown as string }
      const facadeFeed = (): Feed | undefined => undefined // what the reader passes from 5h on
      paintMasthead(refs, gone, facadeFeed(), base)
      refs.content.append(buildContent(gone, base, { inert: false }))
      expect([refs.source.textContent, refs.title.textContent]).toEqual(["The Wire", "x"])
      expect(refs.content.textContent).toBe("This article is no longer stored")
   })
})

describe("buildContent inert media", () => {
   const html =
      '<p>before</p><audio src="https://cdn.example/ep.mp3" controls></audio>' +
      '<video src="https://cdn.example/v.mp4" poster="https://cdn.example/p.jpg" width="640" height="360"></video>' +
      '<img src="https://cdn.example/i.jpg"><p>after</p>'
   // The store on a server of its own: the media above are third-party. On the
   // store's server only an asset key is kept (sanitize.ts routeContentUrl).
   const base = new URL("https://store.example/")

   function build(inert: boolean): HTMLElement {
      const host = document.createElement("div")
      host.append(buildContent({ f: 1, a: 1, c: html }, base, { inert }))
      return host
   }

   it("emits no audio or video elements", () => {
      expect(build(true).querySelectorAll("audio, video")).toHaveLength(0)
   })

   it("emits one stub per replaced element, in place", () => {
      const stubs = build(true).querySelectorAll(".srr-media-stub")
      expect(stubs).toHaveLength(2)
   })

   it("keeps images real — they are the article's substance and are already prefetched", () => {
      expect(build(true).querySelectorAll("img")).toHaveLength(1)
   })

   it("carries the video poster and its intrinsic box onto the stub", () => {
      const stub = build(true).querySelectorAll(".srr-media-stub")[1] as HTMLElement
      expect(stub.style.aspectRatio).toBe("640 / 360")
      expect(stub.style.backgroundImage).toContain("p.jpg")
   })

   it("keeps the poster one CSS string: a quote in it cannot open a second url()", () => {
      // A third-party poster is kept as written, quote and all. Spliced raw into
      // url("…"), the rest of it would parse as a second background layer —
      // fetched against the document base, the page's own origin.
      const poster = 'https://cdn.example/p.jpg"), url("/api/preview?url=x&amp;ingest=y'
      const host = document.createElement("div")
      host.append(
         buildContent({ f: 1, a: 1, c: `<video src="https://cdn.example/v.mp4" poster='${poster}'></video>` }, base, {
            inert: true,
         }),
      )
      const bg = (host.querySelector(".srr-media-stub") as HTMLElement).style.backgroundImage
      expect(bg).toContain("cdn.example/p.jpg")
      expect(bg).not.toContain('url("/api')
   })

   it("gives an audio stub its own class rather than a video box", () => {
      const stub = build(true).querySelectorAll(".srr-media-stub")[0] as HTMLElement
      expect(stub.classList.contains("srr-media-stub-audio")).toBe(true)
      expect(stub.style.aspectRatio).toBe("")
   })

   it("falls back to a 16:9 box when the video declares no intrinsic size", () => {
      const host = document.createElement("div")
      host.append(
         buildContent({ f: 1, a: 1, c: '<video src="https://cdn.example/v.mp4"></video>' }, base, {
            inert: true,
         }),
      )
      expect((host.querySelector(".srr-media-stub") as HTMLElement).style.aspectRatio).toBe("16 / 9")
   })

   it("hides the stub from assistive tech — it stands in for nothing announceable", () => {
      expect(build(true).querySelector(".srr-media-stub")?.getAttribute("aria-hidden")).toBe("true")
   })

   it("leaves media untouched when not inert", () => {
      const host = build(false)
      expect(host.querySelectorAll("audio, video")).toHaveLength(2)
      expect(host.querySelectorAll(".srr-media-stub")).toHaveLength(0)
   })

   it("preserves surrounding document order", () => {
      const kinds = [...build(true).children].map(
         (n) => n.tagName.toLowerCase() + (n.className ? "." + n.className : ""),
      )
      expect(kinds).toEqual(["p", "div.srr-media-stub srr-media-stub-audio", "div.srr-media-stub", "img", "p"])
   })
})

// D156: an article whose member carries "s" (its summary card) opens on
// the summary; one without "s" is exactly today's article. The switch is the
// byline's Summary toggle (D168, D225), outside the content: the content
// holds the two panes and nothing else (D170).
describe("the summary and original panes (D156, D168)", () => {
   const base = new URL("https://store.example/")
   const CARD =
      '<section data-drr="summary"><p data-drr="lead">Lead sentence.</p>' +
      '<ul data-drr="points"><li>Point one</li><li>Point two</li></ul>' +
      '<table data-drr="figures"><tr><th>Memory</th><td>32 GB</td></tr></table>' +
      '<ol data-drr="steps"><li data-drr="step">Run it<pre data-drr="code"><code>go build ./...</code></pre></li></ol>' +
      "</section>"
   const ORIGINAL = "<p>The whole original article.</p>"
   const summarized: IArticleWire = { f: 1, a: 1, c: ORIGINAL, s: CARD }

   function build(a: IArticleWire, inert = false): HTMLElement {
      const host = document.createElement("div")
      host.append(buildContent(a, base, { inert }))
      return host
   }
   const $pane = (h: ParentNode, name: string) => h.querySelector<HTMLElement>(`.srr-pane[data-pane="${name}"]`)!
   const shown = (h: ParentNode) => [$pane(h, "summary").hidden, $pane(h, "original").hidden].map((x) => !x)

   it("an article with s opens on Summary: the two panes, the summary's the card alone", () => {
      const h = build(summarized)
      expect([...h.children].map((e) => e.className)).toEqual(["srr-pane", "srr-pane"])
      expect([...h.children].map((e) => (e as HTMLElement).dataset.pane)).toEqual(["summary", "original"])
      expect(h.querySelector('[role="tab"], [role="tablist"], [role="tabpanel"]')).toBeNull()
      expect(shown(h)).toEqual([true, false])
      // No label before the card (D170): the toggle says which pane
      // shows, and the summary pane is the card as the transform rendered it.
      expect([...$pane(h, "summary").children].map((e) => e.getAttribute("data-drr"))).toEqual(["summary"])
      expect($pane(h, "summary").querySelector('[data-drr="lead"]')?.textContent).toBe("Lead sentence.")
      expect($pane(h, "original").textContent).toBe("The whole original article.")
      expect(summaryShown(h)).toBe(true)
   })

   it("an article without s builds exactly today's nodes", () => {
      // The pre-change fragment, captured before the switch existed: no switch,
      // no pane, the sanitized article straight in the host — live or inert.
      const c =
         '<h1>Own heading</h1><p>Plain <a href="https://news.example/x">link</a></p>' +
         '<audio src="https://cdn.example/ep.mp3"></audio><img src="assets/ab/0123456789abcdef.jpg" alt="A">'
      const head =
         '<h2>Own heading</h2><p>Plain <a href="https://news.example/x" rel="noopener noreferrer">link</a></p>'
      const img =
         '<img src="https://store.example/assets/ab/0123456789abcdef.jpg" alt="A" loading="lazy" decoding="async" referrerpolicy="no-referrer">'
      expect(build({ f: 1, a: 1, c }).innerHTML).toBe(
         head + '<audio src="https://cdn.example/ep.mp3" controls=""></audio>' + img,
      )
      expect(build({ f: 1, a: 1, c }, true).innerHTML).toBe(
         head + '<div class="srr-media-stub srr-media-stub-audio" aria-hidden="true"></div>' + img,
      )
      // An empty summary is no summary.
      expect(build({ f: 1, a: 1, c, s: "" }).innerHTML).toBe(build({ f: 1, a: 1, c }).innerHTML)
      expect(summaryShown(build({ f: 1, a: 1, c }))).toBeNull()
   })

   it("toggleSummary flips the panes, and summaryShown follows", () => {
      const h = build(summarized)
      const to = document.createElement("button")
      toggleSummary(h, to)
      expect([shown(h), summaryShown(h)]).toEqual([[false, true], false])
      toggleSummary(h, to)
      expect([shown(h), summaryShown(h)]).toEqual([[true, false], true])
   })

   it("toggleSummary is a no-op without a summary", () => {
      const h = build({ f: 1, a: 1, c: ORIGINAL })
      const before = h.innerHTML
      toggleSummary(h, document.createElement("button"))
      expect(h.innerHTML).toBe(before)
      toggleSummary(document.createElement("div"), document.createElement("button"))
   })

   // A pane that hides while holding the focus (a link in the original, then
   // `r`) would drop it to <body>, out of the reader: it goes to the toggle.
   it("a flip that hides the focused element hands focus to the toggle", () => {
      const h = build({ f: 1, a: 1, c: '<p>x <a href="https://news.example/x">link</a></p>', s: CARD })
      const toggle = document.createElement("button")
      document.body.append(h, toggle)
      try {
         toggleSummary(h, toggle)
         const link = $pane(h, "original").querySelector("a")!
         link.focus()
         expect(document.activeElement).toBe(link)
         toggleSummary(h, toggle)
         expect(document.activeElement).toBe(toggle)
         // Focus outside the hidden pane stays where it is.
         const outside = document.createElement("button")
         document.body.append(outside)
         outside.focus()
         toggleSummary(h, toggle)
         expect(document.activeElement).toBe(outside)
         outside.remove()
      } finally {
         h.remove()
         toggle.remove()
      }
   })

   it("every build opens on Summary, whatever the last one was left on", () => {
      // The pager pre-renders a neighbour while the reader shows Original:
      // nothing about the panes outlives the nodes they were built into.
      const first = build(summarized)
      toggleSummary(first, document.createElement("button"))
      expect(summaryShown(build(summarized))).toBe(true)
      expect(summaryShown(build(summarized, true))).toBe(true)
   })

   it("the summary pane goes through sanitizeFragment", () => {
      const s =
         '<section data-drr="summary"><p data-drr="lead" onclick="x()">Lead</p><script>window.__pwned = 1</script>' +
         '<a data-drr="links" href="javascript:alert(1)">bad</a><img src="assets/ab/0123456789abcdef.jpg"></section>'
      const pane = $pane(build({ f: 1, a: 1, c: ORIGINAL, s }), "summary")
      expect(pane.querySelector("script")).toBeNull()
      expect(pane.querySelector("[onclick]")).toBeNull()
      expect(pane.querySelector("a")?.hasAttribute("href")).toBe(false)
      // A self-hosted key resolves against the store's base, as in the content.
      expect(pane.querySelector("img")?.getAttribute("src")).toBe(`${base.href}assets/ab/0123456789abcdef.jpg`)
      // The hooks survive: the reader styles them.
      expect(pane.querySelector('[data-drr="lead"]')?.textContent).toBe("Lead")
   })

   // The host carries the article's lang and dir=auto (stampContentHost): with
   // no reader chrome in it (D170), nothing of the reader's English
   // declares its own lang or dir there, and dir=auto reads the article.
   it("puts no reader chrome of its own language or direction in the host", () => {
      expect(build(summarized).querySelectorAll("[lang], [dir]")).toHaveLength(0)
   })

   it("an expired article gets the tombstone, never a pane", () => {
      const h = build({ f: 1, a: 1, s: CARD } as IArticleWire)
      expect(h.querySelector(".srr-pane")).toBeNull()
      expect(summaryShown(h)).toBeNull()
      expect(h.textContent).toBe("This article is no longer stored")
   })

   // The article's live media are its original's, whichever pane shows: the
   // summary's would be a second copy beside the reader's index-paired media
   // (FEB2's harvest/restore, the player's adopt/rehome, the queue chips), so
   // they are always the inert stubs the pager's preview uses.
   it("keeps the original's media live and makes the summary's inert", () => {
      const s = '<section data-drr="summary"><audio src="https://cdn.example/ep.mp3"></audio></section>'
      const c = '<p>x</p><audio src="https://cdn.example/ep.mp3"></audio>'
      const h = build({ f: 1, a: 1, c, s })
      expect($pane(h, "summary").querySelectorAll("audio")).toHaveLength(0)
      expect($pane(h, "summary").querySelectorAll(".srr-media-stub")).toHaveLength(1)
      expect($pane(h, "original").querySelectorAll("audio")).toHaveLength(1)
      // Inert (the pager's preview): both panes' media are stubs.
      const p = build({ f: 1, a: 1, c, s }, true)
      expect(p.querySelectorAll("audio, video")).toHaveLength(0)
      expect(p.querySelectorAll(".srr-media-stub")).toHaveLength(2)
   })
})

// D167: an edition's member carries `dw`, its window's ids; the action
// that marks them read follows the body, on both surfaces.
describe("a digest edition's mark-the-window action (D167)", () => {
   const base = new URL("https://store.example/s/")
   const action = (frag: DocumentFragment) => frag.querySelector<HTMLButtonElement>(".srr-digest-read-btn")

   it("follows the body, a button labelled with the window's size", () => {
      const host = document.createElement("div")
      host.append(buildContent({ f: 7, a: 1, c: "<p>stories</p>", dw: [0, 4, 9] }, base, { inert: false }))
      expect([...host.children].map((c) => c.className)).toEqual(["", "srr-digest-read"])
      const btn = host.querySelector<HTMLButtonElement>(".srr-digest-read-btn")!
      expect(btn.type).toBe("button")
      expect(btn.textContent).toBe("Mark the 3 articles of this digest read")
      expect(btn.hasAttribute("aria-disabled")).toBe(false)
   })

   it("says one article in the singular, and id 0 counts", () => {
      const btn = action(buildContent({ f: 7, a: 1, c: "<p>s</p>", dw: [0] }, base, { inert: false }))!
      expect(btn.textContent).toBe("Mark the 1 article of this digest read")
      expect(digestReadLabel(1, true)).toBe("Marked the 1 article of this digest read")
      expect(digestReadLabel(87, true)).toBe("Marked the 87 articles of this digest read")
   })

   it("is absent without dw and with an empty one: every other article, and an edition stored before it", () => {
      expect(action(buildContent({ f: 7, a: 1, c: "<p>s</p>" }, base, { inert: false }))).toBeNull()
      expect(action(buildContent({ f: 7, a: 1, c: "<p>s</p>", dw: [] }, base, { inert: false }))).toBeNull()
   })

   it("is built the same for the pager's inert preview, so the handoff moves nothing", () => {
      const live = document.createElement("div")
      live.append(buildContent({ f: 7, a: 1, c: "<p>s</p>", dw: [1, 2] }, base, { inert: false }))
      const preview = document.createElement("div")
      preview.append(buildContent({ f: 7, a: 1, c: "<p>s</p>", dw: [1, 2] }, base, { inert: true }))
      expect(preview.innerHTML).toBe(live.innerHTML)
   })

   it("declares the reader's language and ltr, out of the article's dir=auto scan", () => {
      document.documentElement.lang = "en"
      const box = buildContent({ f: 7, a: 1, c: "<p>שלום</p>", dw: [3] }, base, { inert: false }).querySelector(
         ".srr-digest-read",
      ) as HTMLElement
      expect([box.lang, box.dir]).toEqual(["en", "ltr"])
   })

   it("no feed's markup can pose as the action: the sanitizer strips its class", () => {
      const frag = buildContent(
         { f: 7, a: 1, c: '<div class="srr-digest-read"><button class="srr-digest-read-btn">x</button></div>' },
         base,
         { inert: false },
      )
      expect(action(frag)).toBeNull()
   })
})

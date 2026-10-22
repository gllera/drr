import { beforeEach, describe, expect, it, vi } from "vitest"

import type { Feed } from "./data"
import { type IArticleWire } from "./format.gen"

vi.mock("./data", () => ({
   feedTitle: (f: number) => (f === 7 ? "The Wire" : "Other"),
}))

import { buildContent, paintMasthead, stampContentHost, type ArticleRefs } from "./article-view"

function makeRefs(): ArticleRefs {
   const root = document.createElement("article")
   root.className = "srr-reader"
   root.innerHTML =
      '<div class="srr-title-row"><div class="srr-kicker">' +
      '<span class="srr-source"></span><span class="srr-desk"></span><time class="srr-date"></time>' +
      '</div><h1 class="srr-title"></h1></div><a class="srr-open-original" hidden></a><div class="srr-content"></div>'
   return {
      root,
      titleRow: root.querySelector(".srr-title-row") as HTMLElement,
      open: root.querySelector(".srr-open-original") as HTMLAnchorElement,
      source: root.querySelector(".srr-source") as HTMLElement,
      desk: root.querySelector(".srr-desk") as HTMLElement,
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

   it("fills source, title, desk and the source tint", () => {
      paintMasthead(refs, { f: 7, a: 1, t: "Headline", l: "https://ex.com/a", c: "<p>x</p>" }, { tag: "world" }, base)
      expect(refs.source.textContent).toBe("The Wire")
      expect(refs.title.textContent).toBe("Headline")
      expect(refs.desk.textContent).toBe("#world")
      expect(refs.root.dataset.src).toBeDefined()
      // The headline is plain text; the ↗ link carries the permalink (D132).
      expect(refs.open!.getAttribute("href")).toBe("https://ex.com/a")
      expect(refs.open!.hidden).toBe(false)
      expect(refs.titleRow.hasAttribute("href")).toBe(false)
   })

   it("renders an untitled article as empty text, never the string undefined", () => {
      paintMasthead(refs, { f: 7, a: 1, c: "<p>x</p>" }, undefined, base)
      expect(refs.title.textContent).toBe("")
      expect(refs.desk.textContent).toBe("")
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

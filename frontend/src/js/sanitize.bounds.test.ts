import { describe, it, expect, beforeEach, vi } from "vitest"

// sanitize.ts's content-URL rule (routeContentUrl: on the base's server, base + an
// asset key or nothing) under a SUBPATH pack base: against the root base used in sanitize.test.ts a "../"
// ref normalizes back to the origin root, so only here can a traversal OFF the
// subtree — and one that lands back inside it — be told apart. Dynamic import
// after vi.mock so sanitize binds the mocked base.
const SUB = "http://localhost:3000/srr/feed/"
vi.mock("./base", () => ({ PACK_BASE: new URL(SUB) }))

type Sanitize = typeof import("./sanitize")
let sanitizeHtml: Sanitize["sanitizeHtml"]
let extractPrefetchMedia: Sanitize["extractPrefetchMedia"]

const attr = (html: string, sel: string, name: string): string | null => {
   const t = document.createElement("template")
   t.innerHTML = sanitizeHtml(html)
   return t.content.querySelector(sel)!.getAttribute(name)
}

beforeEach(async () => {
   localStorage.clear()
   vi.resetModules()
   ;({ sanitizeHtml, extractPrefetchMedia } = await import("./sanitize"))
})

describe("sanitizeHtml relative URL bounds (subpath pack base)", () => {
   it("keeps an asset key, resolved under the subpath", () => {
      expect(attr('<img src="assets/ab/0123456789abcdef.jpg">', "img", "src")).toBe(
         SUB + "assets/ab/0123456789abcdef.jpg",
      )
   })

   it("drops a ref that resolves to exactly the base root (in bounds, but not an asset key)", () => {
      expect(attr('<a href=".">x</a>', "a", "href")).toBeNull()
   })

   it("drops a traversal that lands back inside the subtree, unless it lands on exactly a key", () => {
      // "assets/../x" normalizes to SUB + "x" — on the base, and still not a key.
      expect(attr('<img src="assets/../db.gz">', "img", "src")).toBeNull()
      // The rule is on the resolved URL: this one IS SUB + key, so it names that
      // asset and nothing else.
      expect(attr('<img src="../feed/assets/ab/0123456789abcdef.jpg">', "img", "src")).toBe(
         SUB + "assets/ab/0123456789abcdef.jpg",
      )
   })

   it("drops the subpath's own origin spelled with a scheme but no authority", () => {
      // "http:/srr/x" is relative to an http base, so it lands on this origin.
      expect(attr('<img src="http:/srr/feed/x.jpg">', "img", "src")).toBeNull()
      expect(attr('<img src="http:../../api/x">', "img", "src")).toBeNull()
   })

   it("drops a ../ traversal that escapes the pack subtree (img src)", () => {
      // resolves to http://localhost:3000/secret.jpg — off the /srr/feed/ subtree.
      expect(attr('<img src="../../secret.jpg">', "img", "src")).toBeNull()
   })

   it("drops an assets/../../ traversal (the case the doc comment names)", () => {
      expect(attr('<img src="assets/../../../secret.jpg">', "img", "src")).toBeNull()
   })

   it("drops a ../ traversal on an anchor href (off-subtree navigation/asset)", () => {
      expect(attr('<a href="../../../etc/passwd">x</a>', "a", "href")).toBeNull()
   })

   it("drops a sibling-directory ref that only shares a string prefix, not a path segment", () => {
      // "../feed-evil/x" resolves to .../srr/feed-evil/x — startsWith(".../srr/feed/")
      // is false, so the prefix-string check must reject the sibling dir.
      expect(attr('<img src="../feed-evil/x.jpg">', "img", "src")).toBeNull()
   })

   it("still drops a protocol-relative foreign-origin ref under a subpath base", () => {
      expect(attr('<img src="//evil.example/x.jpg">', "img", "src")).toBeNull()
   })

   it("drops a ../ traversal on a video poster too (poster takes the asset/bounds path)", () => {
      expect(attr('<video poster="../../p.jpg"></video>', "video", "poster")).toBeNull()
   })

   it("drops a ../ traversal on an audio src too (audio takes the asset/bounds path)", () => {
      expect(attr('<audio src="../../clip.mp3"></audio>', "audio", "src")).toBeNull()
   })

   // D159: the article route is the BASE plus `#<id>`, so under a subpath
   // base the origin root's `/#12` is not it.
   it("keeps the article route link as the subpath base + #id, in this tab", () => {
      for (const ref of ["./#12", "../feed/#12", SUB + "#12"]) {
         expect(attr(`<a href="${ref}">x</a>`, "a", "href"), ref).toBe(SUB + "#12")
         expect(attr(`<a href="${ref}">x</a>`, "a", "target"), ref).toBe("_self")
      }
   })

   it("drops a route spelled off the subpath base", () => {
      for (const ref of ["/#12", "../#12", "http://localhost:3000/#12", "./x/#12", "../feed-evil/#12"]) {
         expect(attr(`<a href="${ref}">x</a>`, "a", "href"), ref).toBeNull()
         expect(attr(`<a href="${ref}">x</a>`, "a", "target"), ref).toBeNull()
      }
   })

   it("drops the route on media under the subpath base too", () => {
      expect(attr('<img src="./#12">', "img", "src")).toBeNull()
   })
})

describe("extractPrefetchMedia relative URL bounds (subpath pack base)", () => {
   it("resolves in-subtree refs and drops escaping ones, per media list", () => {
      const html =
         '<img src="assets/ab/0123456789abcdef.webp"><img src="../../secret.jpg">' +
         '<video poster="../../p.jpg" src="assets/ab/0123456789abcdef.webm"></video>' +
         '<video src="//evil.example/v.mp4"></video>'
      expect(extractPrefetchMedia(html)).toEqual({
         images: [SUB + "assets/ab/0123456789abcdef.webp"],
         videos: [SUB + "assets/ab/0123456789abcdef.webm"],
      })
   })
})

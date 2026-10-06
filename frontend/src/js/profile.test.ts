import { describe, it, expect, beforeEach } from "vitest"
// profile.ts is a pure module (no DOM, no module-load side effects) so we can
// import it statically — no vi.resetModules() needed.
import { exportPrefs, importPrefs } from "./profile"
import * as model from "./model"

const SEEN_KEY = "srr-seen"
const SAVED_KEY = "srr-saved"
const UNREAD_ONLY_KEY = "srr-unread-only"
const IMG_PROXY_KEY = "srr-img-proxy"
const HASH_KEY = "srr-hash"

function seedAll() {
   localStorage.setItem(SEEN_KEY, JSON.stringify({ "feed:1": 42, "feed:2": 7 }))
   localStorage.setItem(SAVED_KEY, JSON.stringify([5, 10, 3]))
   localStorage.setItem(UNREAD_ONLY_KEY, "1")
   localStorage.setItem(IMG_PROXY_KEY, "https://proxy.example/?url=")
   localStorage.setItem(HASH_KEY, "#42") // must NOT appear in export
}

// The backup (step-5 design §8.2): the device preferences only. Read state and
// ★ Saved live on the server, so neither is exported and neither is restored.
describe("the backup: exportPrefs / importPrefs", () => {
   beforeEach(() => {
      localStorage.clear()
   })

   it("exports v:3 with exactly the two preferences — no read state, no saved set, no hash", () => {
      seedAll()
      expect(JSON.parse(exportPrefs())).toEqual({ v: 3, unreadOnly: true, imgProxy: "https://proxy.example/?url=" })
   })

   it("exports the defaults when nothing is stored", () => {
      expect(JSON.parse(exportPrefs())).toEqual({ v: 3, unreadOnly: false, imgProxy: "" })
   })

   it("restores both preferences and announces it through profileRev", () => {
      const before = model.profileRev()
      expect(importPrefs(JSON.stringify({ v: 3, unreadOnly: true, imgProxy: "https://p.example/?url=" }))).toEqual({
         ok: true,
      })
      expect(localStorage.getItem(UNREAD_ONLY_KEY)).toBe("1")
      expect(localStorage.getItem(IMG_PROXY_KEY)).toBe("https://p.example/?url=")
      expect(model.profileRev()).toBe(before + 1)
   })

   it("restores an explicit unreadOnly:false as '0', so it overrides the first-run default", () => {
      importPrefs(JSON.stringify({ v: 3, unreadOnly: false, imgProxy: "" }))
      expect(localStorage.getItem(UNREAD_ONLY_KEY)).toBe("0")
   })

   it("takes an srr backup (v1, v2) for its preferences and ignores its read state and saved set", () => {
      for (const v of [1, 2]) {
         localStorage.clear()
         const r = importPrefs(JSON.stringify({ v, ts: 5, seen: { "feed:1": 9 }, saved: [4], unreadOnly: true }))
         expect(r.ok).toBe(true)
         expect(localStorage.getItem(UNREAD_ONLY_KEY)).toBe("1")
         expect(localStorage.getItem(SEEN_KEY)).toBeNull()
         expect(localStorage.getItem(SAVED_KEY)).toBeNull()
      }
   })

   it("rejects non-JSON, a non-object and an unknown version, writing nothing", () => {
      const before = model.profileRev()
      expect(importPrefs("{oops")).toEqual({ ok: false, error: "Invalid JSON" })
      expect(importPrefs("[1]")).toEqual({ ok: false, error: "Expected a JSON object" })
      expect(importPrefs(JSON.stringify({ v: 4, unreadOnly: true }))).toEqual({
         ok: false,
         error: "Unsupported backup version: 4",
      })
      expect(localStorage.getItem(UNREAD_ONLY_KEY)).toBeNull()
      expect(model.profileRev()).toBe(before)
   })

   it("skips an invalid image proxy, keeps the other preference, and normalizes a schemeless one", () => {
      importPrefs(JSON.stringify({ v: 3, unreadOnly: true, imgProxy: "javascript:alert(1)" }))
      expect(localStorage.getItem(IMG_PROXY_KEY)).toBeNull()
      expect(localStorage.getItem(UNREAD_ONLY_KEY)).toBe("1")
      importPrefs(JSON.stringify({ v: 3, imgProxy: "images.weserv.nl" }))
      expect(localStorage.getItem(IMG_PROXY_KEY)).toBe("https://images.weserv.nl/")
   })

   it("round-trips: its own export restores the same preferences", () => {
      seedAll()
      const blob = exportPrefs()
      localStorage.clear()
      importPrefs(blob)
      expect(localStorage.getItem(UNREAD_ONLY_KEY)).toBe("1")
      expect(localStorage.getItem(IMG_PROXY_KEY)).toBe("https://proxy.example/?url=")
   })
})

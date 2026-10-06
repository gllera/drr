import { describe, it, expect, vi, beforeEach, afterEach } from "vitest"
import { FakeServer } from "./testkit/fake-server"

// emptyStateEl reads the lane from nav and the store from data, so these cases
// run the REAL nav and resident state over the fake API server (step-5 design
// §13.1), booted the way app.ts's list route does. The cases that reach an
// empty state through a list build live in list.test.ts; these call the builder
// directly, as the reader's placeholder (reader.ts) does.

let seq = 0

describe("emptyStateEl", () => {
   let server: FakeServer
   let nav: typeof import("./nav")
   let data: typeof import("./data")
   let emptyStateEl: (typeof import("./empty-state"))["emptyStateEl"]

   // The resident state, then the lane, as app.ts boots them.
   async function open(tokens: string[], o: { unread?: boolean } = {}): Promise<void> {
      await data.init({})
      nav.setUnreadOnly(o.unread ?? false)
      nav.applyFilter(tokens)
   }

   beforeEach(async () => {
      localStorage.clear()
      server = new FakeServer()
      server.instance = `inst-${++seq}`
      vi.stubGlobal("fetch", server.fetch)
      vi.resetModules()
      data = await import("./data")
      nav = await import("./nav")
      emptyStateEl = (await import("./empty-state")).emptyStateEl
   })

   afterEach(() => {
      vi.unstubAllGlobals()
   })

   // srr's "not started" placeholder went with the frontier (spec §5.2): a lane
   // with nothing unread is caught up.
   it("an unread-only lane with nothing unread reads caught up, never 'not started'", async () => {
      server.feed(1).feed(7)
      server.commit([{ f: 1, read: true }])
      await open(["1"], { unread: true })
      const empty = emptyStateEl()
      expect(empty.querySelector(".srr-empty-eyebrow")!.textContent).toBe("All caught up")
      expect(empty.querySelector(".srr-empty-wirehead")).toBeNull()
      expect(empty.querySelector(".srr-empty-msg")!.textContent).toBe("Nothing unread in Feed 1.")
   })

   it("reads caught up for an empty unread-only w: lane — a watch rule is an ordered lane (RDR-22)", async () => {
      server.feed(1).rule("hot")
      server.commit([{ f: 1, hits: ["hot"], read: true }])
      await open(["w:hot"], { unread: true })
      const empty = emptyStateEl()
      expect(empty.querySelector(".srr-caughtup-check")).not.toBeNull()
      expect(empty.querySelector(".srr-empty-msg")!.textContent).toBe("Nothing unread in hot.")
   })

   it("shows 'Nothing saved' (not the caught-up reward) for an empty Saved view with unread-only on", async () => {
      // Unread-only is a global flag orthogonal to ★ Saved and defaults ON, so the
      // reward branch must not shadow the saved empty state.
      server.feed(1)
      server.commit([{ f: 1 }, { f: 1 }])
      await open(["~saved"], { unread: true })
      const empty = emptyStateEl()
      expect(empty.querySelector(".srr-empty-eyebrow")!.textContent).toBe("Nothing saved")
      expect(empty.querySelector(".srr-caughtup-check")).toBeNull() // not the reward state
   })

   // A search that never ran, or ran out of time, matched nothing only because
   // it was not asked: the station says why, as the search bar does (plan 5g,
   // 5g-f), instead of "No titles match … Try fewer or different words".
   describe("a search that never ran", () => {
      async function searchFor(tokens: string[]): Promise<HTMLElement> {
         server.feed(1, { tag: "tech" })
         server.commit([{ f: 1, t: "title" }])
         await open(tokens)
         await nav.listAnchor() // opens the search view, whose note says why it is empty
         return emptyStateEl()
      }

      it("says so below the 3-letter rule, and sends nothing (spec §4.3)", async () => {
         const empty = await searchFor(["q:ab"])
         expect(empty.querySelector(".srr-empty-eyebrow")!.textContent).toBe("Search")
         expect(empty.querySelector(".srr-empty-msg")!.textContent).toBe("Type at least 3 letters.")
         expect(empty.textContent).not.toContain("No titles match")
         expect(server.requests.filter((r) => r.url.includes("lane=search"))).toEqual([])
      })

      it("says so for a query over 1,024 UTF-8 bytes (D57)", async () => {
         const empty = await searchFor(["q:" + "é".repeat(600)]) // 1,200 bytes, 600 characters
         expect(empty.querySelector(".srr-empty-msg")!.textContent).toBe("That query is too long — shorten it.")
      })

      it("says so when the search ran out of time (the 503 timeout, D55)", async () => {
         server.failNext(/lane=search/, { status: 503, body: '{"error":"timeout"}' })
         const empty = await searchFor(["q:title"])
         expect(empty.querySelector(".srr-empty-msg")!.textContent).toBe("Search took too long — try a longer word.")
      })

      it("keeps 'No titles match' for a query that ran, scoped or not", async () => {
         const empty = await searchFor(["q:zzz", "tech"])
         expect(empty.querySelector(".srr-empty-msg")!.textContent).toBe(
            "No titles match “zzz” in tech. Try fewer or different words.",
         )
      })

      it("keeps the invitation for an empty query", async () => {
         const empty = await searchFor(["q:"])
         expect(empty.querySelector(".srr-empty-msg")!.textContent).toBe("Find any article by its title.")
      })
   })
})

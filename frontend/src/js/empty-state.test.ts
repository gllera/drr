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

   // A lane entry lands on the placeholder (spec 2026-10-19 §5): the reader
   // shows the lane's label and its unread backlog, armed to start, in place of
   // the first article. The count is nav.startBacklog() — the Next pill's
   // number — which needs the view open: listAnchor() after open().
   describe("the not-started placeholder (spec 2026-10-19 §5)", () => {
      it("a lane with unread articles reads its label and the backlog, armed to start", async () => {
         server.feed(1)
         server.commit([{ f: 1 }, { f: 1 }, { f: 1 }])
         await open(["1"], { unread: true })
         await nav.listAnchor()
         const e = emptyStateEl()
         expect(e.querySelector(".srr-empty-eyebrow")!.textContent).toBe("Feed 1")
         expect(e.querySelector(".srr-empty-msg")!.textContent).toBe("3 unread. Tap Next to start reading.")
         expect(e.classList.contains("srr-caughtup")).toBe(false)
         expect(e.querySelector(".srr-caughtup-check")).toBeNull()
      })

      it("one unread is singular", async () => {
         server.feed(1)
         server.commit([{ f: 1 }])
         await open(["1"], { unread: true })
         await nav.listAnchor()
         expect(emptyStateEl().querySelector(".srr-empty-msg")!.textContent).toBe(
            "1 unread. Tap Next to start reading.",
         )
      })

      it("the unscoped lane's eyebrow is All", async () => {
         server.feed(1).feed(2)
         server.commit([{ f: 1 }, { f: 2 }])
         await open([], { unread: true })
         await nav.listAnchor()
         const e = emptyStateEl()
         expect(e.querySelector(".srr-empty-eyebrow")!.textContent).toBe("All")
         expect(e.querySelector(".srr-empty-msg")!.textContent).toBe("2 unread. Tap Next to start reading.")
      })

      it("with Show read on and nothing unread it offers the newest", async () => {
         server.feed(1)
         server.commit([{ f: 1, read: true }])
         await open(["1"], { unread: false })
         await nav.listAnchor()
         const e = emptyStateEl()
         expect(e.querySelector(".srr-empty-eyebrow")!.textContent).toBe("Feed 1")
         expect(e.querySelector(".srr-empty-msg")!.textContent).toBe("Nothing unread. Tap Next for the newest.")
         expect(e.classList.contains("srr-caughtup")).toBe(false)
      })

      // ★ Saved's empty state is checked before the caught-up reward, so the
      // not-started branch must sit before BOTH: a non-empty Saved lane entered
      // from the reader is a start, never "Nothing saved".
      it("a non-empty Saved lane entered from the reader reads its backlog, not 'Nothing saved'", async () => {
         server.feed(1)
         server.commit([
            { f: 1, saved: 1 },
            { f: 1, saved: 2 },
            { f: 1, saved: 3 },
         ])
         await open([nav.SAVED_TOKEN], { unread: true })
         await nav.listAnchor()
         const e = emptyStateEl()
         expect(e.querySelector(".srr-empty-eyebrow")!.textContent).toBe(nav.filterLabel(nav.SAVED_TOKEN))
         // "saved", not "unread": the Saved pill counts every remaining save.
         expect(e.querySelector(".srr-empty-msg")!.textContent).toBe("3 saved. Tap Next to start reading.")
         expect(e.querySelector(".srr-empty-star")).toBeNull()
      })

      // The caught-up and "nothing yet" states are unchanged for a lane with no
      // landing: an unread-only lane with everything read, with the view open.
      it("an unread-only lane with everything read still reads caught up with the view open", async () => {
         server.feed(1)
         server.commit([{ f: 1, read: true }])
         await open(["1"], { unread: true })
         await nav.listAnchor()
         const e = emptyStateEl()
         expect(e.querySelector(".srr-empty-eyebrow")!.textContent).toBe("All caught up")
         expect(e.querySelector(".srr-empty-msg")!.textContent).toBe("Nothing unread in Feed 1.")
      })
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

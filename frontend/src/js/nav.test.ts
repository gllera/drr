// nav over the lane window, the real client core and transport, against the
// fake server (step-5 design §7, §13.2: nav tests use the fake server, never a
// mock of the data layer). Fresh modules per test: nav, state, outbox,
// readstate and the window all hold module state.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import { CATEGORY_MODE_KEY } from "./keys"
import { FakeServer, type NewArticle } from "./testkit/fake-server"
import { refreshVia } from "./testkit/refresh"

// prefetch.ts is the one DOM-touching module nav calls (it builds Image and
// video elements); a recorder stands in for it.
const pf = vi.hoisted(() => ({ target: undefined as number | undefined, calls: [] as string[] }))
vi.mock("./prefetch", () => ({
   prefetchTarget: () => pf.target,
   releasePrefetch: () => void pf.calls.push("release"),
   abortPrefetch: () => void pf.calls.push("abort"),
   schedulePrefetch: (id: number) => void pf.calls.push(`schedule ${id}`),
}))

let s: FakeServer
let nav: typeof import("./nav")
let data: typeof import("./data")
let outbox: typeof import("./outbox")
let model: typeof import("./model")
let stop: () => void = () => {}
let hashes: string[] = []

// Feeds 0 "Zeta" and 1 "Alpha" (tag "news"), 2 "Mid", 3 "Quiet" (tag "quiet",
// no articles), 4 "Done"; rule "apple". Ids 0..11 on feed id % 3, then 12 and
// 13 on feed 4. Read: 0, 1, 2, 4, 12, 13. "apple" hits 5 and 8. So all's first
// unread is 3; f:1's is 7; f:4 is caught up; f:3 is known and empty.
function fixture(): FakeServer {
   const f = new FakeServer()
      .feed(0, { title: "Zeta", tag: "news" })
      .feed(1, { title: "Alpha", tag: "news" })
      .feed(2, { title: "Mid" })
      .feed(3, { title: "Quiet", tag: "quiet" })
      .feed(4, { title: "Done" })
      .rule("apple")
   const read = new Set([0, 1, 2, 4, 12, 13])
   const cards: NewArticle[] = []
   for (let id = 0; id < 14; id++)
      cards.push({
         f: id < 12 ? id % 3 : 4,
         t: `Story ${id}`,
         read: read.has(id),
         hits: id === 5 || id === 8 ? ["apple"] : [],
      })
   f.commit(cards)
   f.requests.length = 0
   return f
}

// One feed, `n` articles, the first `read` of them read: for paging, and for a
// lane whose landing lies outside the page around an id.
function big(n: number, read = 0): FakeServer {
   const f = new FakeServer().feed(0, { title: "Long" })
   f.commit(Array.from({ length: n }, (_, i): NewArticle => ({ f: 0, t: `Item ${i}`, read: i < read })))
   f.requests.length = 0
   return f
}

// The category lanes (D136): feed 0 "Zeta", ids 0..11 "Story <id>",
// all unread. Branch 0 "offers" (holding 1 "home", empty) holds 9 and 7; 8 was
// sorted into none. 9 is category_hits' top: a sort at or below it moves cgen.
function categorized(): FakeServer {
   const f = new FakeServer().feed(0, { title: "Zeta" }).category(0, "offers").category(1, "home", 0)
   f.commit(Array.from({ length: 12 }, (_, i): NewArticle => ({ f: 0, t: `Story ${i}` })))
   f.sort([
      { id: 9, cats: [0] },
      { id: 7, cats: [0] },
      { id: 8, cats: [] },
   ])
   f.requests.length = 0
   return f
}

async function load(server: FakeServer = fixture(), stored: Record<string, string> = {}): Promise<void> {
   vi.resetModules()
   localStorage.clear()
   for (const [k, v] of Object.entries(stored)) localStorage.setItem(k, v)
   s = server
   vi.stubGlobal("fetch", s.fetch)
   nav = await import("./nav")
   data = await import("./data")
   outbox = await import("./outbox")
   model = await import("./model")
}

beforeEach(async () => {
   pf.target = undefined
   pf.calls.length = 0
   hashes = []
   vi.spyOn(history, "pushState").mockImplementation((_s, _t, url) => void hashes.push(`push ${String(url)}`))
   vi.spyOn(history, "replaceState").mockImplementation((_s, _t, url) => void hashes.push(`replace ${String(url)}`))
   await load()
})

afterEach(() => {
   stop()
   stop = () => {}
   vi.useRealTimers()
   vi.restoreAllMocks()
   vi.unstubAllGlobals()
})

// Boot the way app.ts does (5h): the outbox first, then the state.
async function boot(): Promise<void> {
   stop = outbox.init()
   await data.init({})
   data.bootDone()
   s.requests.length = 0
}

const urls = (): string[] => s.requests.map((r) => `${r.method} ${r.url}`)
// Article bodies are also prefetched after a landing (§6.7, 5f.5): a test pins
// the list requests exactly and a body by membership.
const lists = (): string[] => urls().filter((u) => u.startsWith("GET /api/list"))
const LIST = (q: string): string => `GET /api/list?${q}&i=inst-1`
const ART = (id: number): string => `GET /api/article/${id}?i=inst-1`
// nav.chromeOf as the readerChrome effect calls it: again each time what it
// started has answered (the view it opened, the at=<id> page it sent), until
// the chrome is `want`.
const chromeUntil = (want: Partial<IChrome>) => vi.waitFor(() => expect(nav.chromeOf()).toMatchObject(want))

describe("views and epochs (§7.2)", () => {
   it("opens nothing before a command asks; the list's anchor opens all at first_unread, once", async () => {
      await boot()
      expect(nav.view().spec).toEqual({ kind: "ordered", token: "all" })
      expect(nav.view().landing()).toBe(-1) // a view over nothing until one is opened
      expect(nav.laneToken()).toBe("all")
      await expect(nav.listAnchor()).resolves.toBe(3)
      expect(urls()).toEqual([LIST("lane=all&unread=0&at=first_unread")])
      expect(nav.view().landing()).toBe(3)
      await expect(nav.listAnchor()).resolves.toBe(3)
      expect(urls()).toHaveLength(1)
   })

   it("opens an ordered view with the Show-read filter of its entry, and a flip is an explicit entry", async () => {
      nav.setUnreadOnly(true)
      await boot()
      await nav.listAnchor()
      expect(urls()).toEqual([LIST("lane=all&unread=1&at=first_unread")])
      const epoch = model.laneEpoch()
      nav.setUnreadOnly(false)
      expect(model.laneEpoch()).toBe(epoch + 1)
      expect(localStorage.getItem("srr-unread-only")).toBe("0") // persisted both ways (RDR-17 keeps the name)
      await nav.listAnchor()
      expect(urls().at(-1)).toBe(LIST("lane=all&unread=0&at=first_unread"))
   })

   it("applyFilter onto the lane already shown keeps its view (RDR-27); another lane, or enter, starts a new one", async () => {
      await boot()
      nav.applyFilter(["news"])
      await nav.listAnchor()
      const v = nav.view()
      const epoch = model.laneEpoch()
      nav.applyFilter(["news"])
      expect(nav.view()).toBe(v)
      expect(model.laneEpoch()).toBe(epoch)
      nav.applyFilter(["news"], { enter: true })
      expect(model.laneEpoch()).toBe(epoch + 1)
      expect(nav.view()).not.toBe(v)
      nav.applyFilter(["2"])
      expect(model.laneEpoch()).toBe(epoch + 2)
      expect(model.laneTokens()).toEqual(["2"])
      expect(nav.laneToken()).toBe("f:2")
   })

   it("a pick is an explicit entry even onto the lane already shown, and publishes the lane", async () => {
      await boot()
      await nav.switchFilter("news")
      const epoch = model.laneEpoch()
      await nav.switchFilter("news")
      expect(model.laneEpoch()).toBe(epoch + 1)
      expect(model.laneTokens()).toEqual(["news"])
      await nav.switchFilter("")
      expect(model.laneTokens()).toEqual([])
      expect(nav.laneToken()).toBe("all")
   })

   it("writes the lane's atoms after the new lane: an effect they wake reads it", async () => {
      await boot()
      const { effect } = await import("./signals")
      const seen: string[] = []
      const halt = effect(
         () => void seen.push(`${model.laneTokens().join("+")} ${nav.laneToken()} ${model.laneEpoch()}`),
      )
      nav.applyFilter(["news"])
      halt()
      expect(seen.at(-1)).toBe(`news t:news ${model.laneEpoch()}`)
   })

   it("a dead lane is all, spelled by no token; a known feed or tag with no articles stays scoped to itself", async () => {
      await boot()
      nav.applyFilter(["99"])
      expect([nav.laneToken(), nav.getCurrentFilterKey(), nav.filterKey()]).toEqual(["all", "", ""])
      expect(nav.isFilterActive()).toBe(false)
      nav.applyFilter(["gone", "news"])
      expect(nav.laneToken()).toBe("all") // a multi-token union (D37)
      nav.applyFilter(["3"])
      expect(nav.laneToken()).toBe("f:3")
      nav.applyFilter(["quiet"])
      expect(nav.laneToken()).toBe("t:quiet")
      await expect(nav.listAnchor()).resolves.toBe(-1)
   })

   it("an ordered entry waits for the outbox to drain before asking for first_unread (§5.3)", async () => {
      await boot()
      outbox.recordRead([{ id: 3, feed: 0, wasRead: false }], true)
      const held = s.hold(/^POST \/api\/read/)
      const anchor = nav.listAnchor()
      await vi.waitFor(() => expect(urls()).toEqual(["POST /api/read?i=inst-1"]))
      held.release()
      await expect(anchor).resolves.toBe(5) // 3 was read by the drained mark
      expect(urls()).toEqual(["POST /api/read?i=inst-1", LIST("lane=all&unread=0&at=first_unread")])
   })

   it("an instance change drops the view and the cursor and enters the lane afresh (§4.3)", async () => {
      await boot()
      await nav.switchFilter("news")
      await nav.right() // the placeholder's Next: news's first unread
      expect(nav.currentChron()).toBe(3)
      const epoch = model.laneEpoch()
      s.reimport()
      await refreshVia(data)
      expect(nav.currentChron()).toBe(-1)
      expect(model.laneEpoch()).toBe(epoch + 1)
      expect(nav.view().landing()).toBe(-1)
      expect(model.laneTokens()).toEqual(["news"])
      s.requests.length = 0
      await nav.listAnchor()
      expect(urls()).toEqual(["GET /api/list?lane=t%3Anews&unread=0&at=first_unread&i=inst-2"])
   })
})

describe("landings", () => {
   it("a pick lands on the placeholder with the lane's chrome", async () => {
      await boot()
      const r = await nav.switchFilter("1")
      // No article: the cursor is −1 and Next is armed with the backlog, 7 and 10.
      expect(r).toMatchObject({ placeholder: true, has_left: false, has_right: true, right_count: 2 })
      expect(r.article.t).toBe("")
      expect(nav.currentChron()).toBe(-1)
      expect(model.cursor()).toEqual({ chron: -1, feedId: -1 })
      expect(hashes.at(-1)).toBe("push #!1") // the lane's list hash: a reload lands on the list
      expect(lists()).toEqual([LIST("lane=f%3A1&unread=0&at=first_unread")])
      expect(nav.view().landing()).toBe(7)
      expect(urls()).toContain(ART(7)) // the landing's body, prefetched for the first step
      expect(nav.view().newestShown()).toBe(-1) // nothing was shown (spec §5.2)
   })

   it("a caught-up unread view, and an empty lane, land on the placeholder", async () => {
      nav.setUnreadOnly(true)
      await boot()
      const r = await nav.switchFilter("4")
      expect(r).toMatchObject({ placeholder: true, has_left: false, has_right: false, right_count: 0 })
      expect(nav.currentChron()).toBe(-1)
      expect(hashes.at(-1)).toBe("push #!4")
      await expect(nav.switchFilter("3")).resolves.toMatchObject({ placeholder: true })
   })

   it("left and right step the view in id order, and stop at the lane's ends", async () => {
      await boot()
      await nav.switchFilter("1") // 1, 4, 7, 10
      await expect(nav.right()).resolves.toMatchObject({ article: { t: "Story 7" } }) // from the placeholder: the landing
      await expect(nav.right()).resolves.toMatchObject({ article: { t: "Story 10" }, has_right: false })
      // The lane's end is a typed rejection app answers with the edge bell,
      // never an error popup (laneEndSide).
      expect(nav.laneEndSide(await nav.right().catch((e: unknown) => e))).toBe("next")
      await nav.left()
      await nav.left()
      await expect(nav.left()).resolves.toMatchObject({ article: { t: "Story 1" }, has_left: false })
      expect(nav.laneEndSide(await nav.left().catch((e: unknown) => e))).toBe("prev")
      expect(nav.laneEndSide(new Error("GET /api/list: 500"))).toBe(null)
      expect(hashes.slice(-3)).toEqual(["push #7!1", "push #4!1", "push #1!1"])
   })

   it("select moves the cursor only: no load, no hash, nothing marked", async () => {
      await boot()
      await nav.switchFilter("1")
      await nav.right() // on 7
      await nav.right() // on 10
      s.requests.length = 0
      pf.calls.length = 0
      nav.select(4, 1)
      expect(model.cursor()).toEqual({ chron: 4, feedId: 1 })
      expect(urls()).toEqual([])
      expect(pf.calls).toEqual(["abort"]) // the media prefetched for the article left behind
      expect(hashes.at(-1)).toBe("push #10!1")
      nav.publishHash()
      expect(hashes.at(-1)).toBe("push #4!1")
   })

   it("first and last land on the lane's ends: one at=oldest / at=newest question each", async () => {
      await boot()
      await nav.switchFilter("")
      s.requests.length = 0
      await expect(nav.first()).resolves.toMatchObject({ article: { t: "Story 0" } })
      expect(lists()).toEqual([LIST("lane=all&unread=0&at=oldest")])
      expect(urls()).toContain(ART(0))
      s.requests.length = 0
      await expect(nav.last({ replace: true })).resolves.toMatchObject({ article: { t: "Story 13" } })
      expect(lists()).toEqual([LIST("lane=all&unread=0&at=newest")])
      expect(urls()).toContain(ART(13))
      expect(hashes.at(-1)).toBe("replace #13")
   })

   it("an end the view does not hold is absorbed with one at=<id> page (5f-e)", async () => {
      await load(big(250))
      await boot()
      await nav.switchFilter("") // first_unread is 0: the page holds 0..99
      s.requests.length = 0
      await expect(nav.last()).resolves.toMatchObject({ article: { t: "Item 249" }, has_left: true, has_right: false })
      expect(lists()).toEqual([LIST("lane=all&unread=0&at=newest"), LIST("lane=all&unread=0&at=249")])
      expect(nav.view().isMember(249)).toBe(true)
   })

   it("goTo a resident id lands on it; a non-member of an unread view lands as its at-card (spec §4.2)", async () => {
      nav.setUnreadOnly(true)
      await boot()
      await nav.switchFilter("")
      await nav.goTo(6)
      expect(nav.currentChron()).toBe(6)
      s.requests.length = 0
      const r = await nav.goTo(1) // read: not a member of the unread view
      expect(lists()).toEqual([LIST("lane=all&unread=1&at=1")])
      expect(urls()).toContain(ART(1))
      expect(nav.currentChron()).toBe(1)
      expect(r.has_right).toBe(true)
      expect(nav.view().isMember(1)).toBe(true)
   })

   // Under split a Show-read flip opens a new view while the pane keeps its
   // article (found by the 5k triage: split.e2e's "a list rebuild leaves the
   // cursor…"). That article is read, so the unread view does not list it, but
   // it is still the lane's: its at-card places it at its id position (spec
   // §4.2, design §6.2) and the arrows step on in id order (§6.1) — never a jump
   // to the lane's landing, which sent → from 4 back to 3.
   it("a cursor the new view does not list steps on from its own id position (the at-card)", async () => {
      await boot()
      await nav.switchFilter("")
      await nav.goTo(4) // read already, so a member of the show-read view only; 3 was never shown
      nav.setUnreadOnly(true) // an explicit entry: the unread view lists 3, 5, 6, …
      s.requests.length = 0
      await chromeUntil({ has_left: true, has_right: true, right_count: 7 })
      await expect(nav.right()).resolves.toMatchObject({ article: { t: "Story 5" } })
      // One at=<id> page placed it, for the chrome and the step alike.
      expect(lists()).toEqual([LIST("lane=all&unread=1&at=first_unread"), LIST("lane=all&unread=1&at=4")])
      expect(nav.currentChron()).toBe(5)
   })

   // The chrome is synchronous (D126): what it cannot answer yet it starts,
   // and it answers "not known" meanwhile. In the single-surface reader nothing
   // else opens the view a Show-read flip left unopened (the list is hidden),
   // so chromeOf opens it; a cursor the new view does not list it places with
   // the at=<id> page the step would send. Each answer moves an atom the
   // readerChrome effect re-runs on: model.viewOpened, then model.windowRev.
   it("after a Show-read flip the chrome opens the new view, then places the cursor, with the arrows off meanwhile", async () => {
      await boot()
      await nav.switchFilter("")
      await nav.goTo(4)
      nav.setUnreadOnly(true)
      s.requests.length = 0
      const opened = model.viewOpened()
      expect(nav.chromeOf()).toEqual({ has_left: false, has_right: false, right_count: -1 }) // no view yet
      await vi.waitFor(() => expect(model.viewOpened()).toBe(opened + 1))
      expect(lists()).toEqual([LIST("lane=all&unread=1&at=first_unread")])
      // Open, and 4 is no row of it: stepFrom's fallback (no ←, → toward the
      // landing) while its at-card is asked for.
      expect(nav.chromeOf()).toEqual({ has_left: false, has_right: true, right_count: -1 })
      await vi.waitFor(() => expect(nav.view().isMember(4)).toBe(true))
      expect(nav.chromeOf()).toEqual({ has_left: true, has_right: true, right_count: 7 })
      expect(lists()).toEqual([LIST("lane=all&unread=1&at=first_unread"), LIST("lane=all&unread=1&at=4")])
      expect(urls()).not.toContain(ART(4)) // the chrome reads no article
   })

   // The chrome asks what the step will do, so it places the cursor first: a
   // null neighbour armed both arrows, and a step off the lane's end then
   // rejected "no right match" into the error popup (the triage fix's review).
   it("the chrome of a cursor the new view does not list arms only the arrows its id position has: the lane's top", async () => {
      await boot()
      await nav.switchFilter("")
      await nav.goTo(13) // read, the newest article of all
      nav.setUnreadOnly(true)
      await chromeUntil({ has_left: true, has_right: false })
      await expect(nav.left()).resolves.toMatchObject({ article: { t: "Story 11" } }) // the unread member below 13
   })

   it("…and a caught-up lane: neither arrow", async () => {
      await boot()
      await nav.switchFilter("4") // 12 and 13, both read
      await nav.goTo(12)
      nav.setUnreadOnly(true) // an empty unread view
      await chromeUntil({ has_left: false, has_right: false, right_count: 0 }) // placed: its count is known
   })

   // A cursor nothing can place keeps stepFrom's answer: no ←, and → only
   // toward the lane's landing — an id no row has any more, or a page that
   // failed. A page that answered is not asked again; one that failed is, on
   // the next re-derivation.
   it("…and an id no row has any more: no ←, → toward the landing, its page asked once", async () => {
      await boot()
      await nav.switchFilter("")
      await nav.goTo(13)
      s.delete([13])
      nav.setUnreadOnly(true)
      s.requests.length = 0
      nav.chromeOf()
      await nav.listAnchor() // the open chromeOf started, shared
      const rev = model.windowRev()
      expect(nav.chromeOf()).toEqual({ has_left: false, has_right: true, right_count: -1 })
      await vi.waitFor(() => expect(model.windowRev()).toBe(rev + 1)) // the at=13 page, with no row for 13
      expect(nav.chromeOf()).toEqual({ has_left: false, has_right: true, right_count: -1 })
      expect(lists().filter((u) => u.includes("at=13"))).toHaveLength(1)
   })

   it("…and in a caught-up lane, an id no row has any more: neither arrow", async () => {
      await boot()
      await nav.switchFilter("4")
      await nav.goTo(13)
      s.delete([13])
      nav.setUnreadOnly(true) // an empty unread view: no landing either
      nav.chromeOf()
      await nav.listAnchor()
      const rev = model.windowRev()
      nav.chromeOf()
      await vi.waitFor(() => expect(model.windowRev()).toBe(rev + 1))
      expect(nav.chromeOf()).toEqual({ has_left: false, has_right: false, right_count: -1 })
   })

   it("…and a placing page that failed: the fallback arrows, and the next re-derivation asks again", async () => {
      await boot()
      await nav.switchFilter("")
      await nav.goTo(13)
      nav.setUnreadOnly(true)
      s.failNext(/at=13/, { status: 500, body: '{"error":"internal"}' })
      s.requests.length = 0
      nav.chromeOf()
      await nav.listAnchor()
      expect(nav.chromeOf()).toEqual({ has_left: false, has_right: true, right_count: -1 })
      await chromeUntil({ has_left: true, has_right: false, right_count: 0 })
      expect(lists().filter((u) => u.includes("at=13"))).toHaveLength(2)
   })

   // The fallback arms → on a guess while the placing page is out (or after it
   // failed); the step places the cursor itself, sharing the chrome's page,
   // and finds the lane's top. That is the lane's end, not a failure.
   it("→ armed by the fallback, at the lane's top, rejects as the lane's end", async () => {
      await boot()
      await nav.switchFilter("")
      await nav.goTo(13)
      nav.setUnreadOnly(true)
      nav.chromeOf()
      await nav.listAnchor()
      s.requests.length = 0
      expect(nav.chromeOf()).toMatchObject({ has_left: false, has_right: true }) // its at=13 page is out
      expect(nav.laneEndSide(await nav.right().catch((e: unknown) => e))).toBe("next")
      expect(nav.currentChron()).toBe(13)
      expect(lists().filter((u) => u.includes("at=13"))).toHaveLength(1) // the step shared the chrome's page
   })

   it("← from a cursor the new view does not list reaches the member below it", async () => {
      await boot()
      await nav.switchFilter("")
      await nav.goTo(4)
      nav.setUnreadOnly(true)
      await expect(nav.left()).resolves.toMatchObject({ article: { t: "Story 3" } })
      expect(nav.currentChron()).toBe(3)
   })

   it("goTo an id no row has lands on the placeholder, one at=<id> question and none for the article (§7.6)", async () => {
      await boot()
      await nav.switchFilter("")
      await nav.goTo(6)
      s.requests.length = 0
      await expect(nav.goTo(99)).resolves.toMatchObject({ placeholder: true, has_right: true })
      expect(lists()).toEqual([LIST("lane=all&unread=0&at=99")])
      expect(urls()).not.toContain(ART(99))
      expect(nav.currentChron()).toBe(-1)
      expect(hashes.at(-1)).toBe("push #") // the lane's list hash
   })

   it("a landing a newer entry superseded commits nothing, and app's guard drops it (isStaleLanding)", async () => {
      await boot()
      const held = s.hold(/^GET \/api\/list/)
      const landing = nav.switchFilter("news")
      await vi.waitFor(() => expect(urls()).toHaveLength(1))
      nav.applyFilter(["2"])
      held.release()
      const e = await landing.catch((x: unknown) => x)
      expect(nav.isStaleLanding(e)).toBe(true)
      expect(nav.currentChron()).toBe(-1)
      expect(urls()).toEqual([LIST("lane=t%3Anews&unread=0&at=first_unread")]) // its article was never asked for
      expect(nav.isStaleLanding(new Error("pack 404"))).toBe(false)
      expect(nav.isStaleLanding(new data.InstanceChangedError("GET /api/list"))).toBe(true)
      // An abort is the caller's own (a superseded query's pages, D88): the
      // transport's kind and a signal's reason rethrown alike; a timeout is not.
      const { ApiError } = await import("./api") // nav's own module graph
      expect(nav.isStaleLanding(new ApiError("abort", 0, "GET /api/list: aborted"))).toBe(true)
      expect(nav.isStaleLanding(new DOMException("aborted", "AbortError"))).toBe(true)
      expect(nav.isStaleLanding(new ApiError("timeout", 0, "GET /api/list: timed out"))).toBe(false)
   })

   it("a landing superseded while its article loads commits nothing either", async () => {
      await boot()
      await nav.switchFilter("1")
      await nav.right() // on 7
      const held = s.hold(/^GET \/api\/article\/10/)
      const step = nav.right()
      await vi.waitFor(() => expect(urls().at(-1)).toBe(ART(10)))
      nav.applyFilter(["2"])
      held.release()
      expect(nav.isStaleLanding(await step.catch((x: unknown) => x))).toBe(true)
      expect(nav.currentChron()).toBe(7)
      expect(hashes.at(-1)).toBe("push #7!1")
   })

   it("a page near the range's edge is fetched in the background; the step that reaches it awaits it", async () => {
      await load(big(250))
      await boot()
      await nav.switchFilter("") // first_unread is 0: the page holds 0..99
      expect(lists()).toEqual([LIST("lane=all&unread=0&at=first_unread")])
      await nav.goTo(94)
      expect(lists()).toHaveLength(1) // 94 is 5 from the edge: nothing yet
      await nav.right()
      await vi.waitFor(() => expect(urls()).toContain(LIST("lane=all&unread=0&after=99")))
      for (let i = 0; i < 4; i++) await nav.right()
      await expect(nav.right()).resolves.toMatchObject({ article: { t: "Item 100" } })
      expect(urls().filter((u) => u.includes("after=99"))).toHaveLength(1) // shared, never sent twice
   })
})

describe("the landing budget (D35, §3.3)", () => {
   // A lane entry itself lands on the placeholder once the list answers; the
   // chain that reaches an article is a landing on a row of a lane whose view
   // is not open yet.
   it("a landing whose outbox never drains, whose list answers late and whose article hangs rejects at LANDING_BUDGET_MS", async () => {
      await boot()
      vi.useFakeTimers()
      const { DRAIN_WAIT_MS, LANDING_BUDGET_MS } = await import("./timing")
      s.failNext(/^POST \/api\/read/, { hang: true })
      outbox.recordRead([{ id: 3, feed: 0, wasRead: false }], true)
      void outbox.flush() // the drain's round: it never answers
      const list = s.hold(/^GET \/api\/list/)
      s.failNext(/^GET \/api\/article/, { hang: true })
      let outcome: unknown = "pending"
      nav.applyFilter(["1"]) // the lane, with no view yet
      void nav.goTo(7).then(
         () => (outcome = "landed"),
         (e: unknown) => (outcome = e),
      )
      await vi.advanceTimersByTimeAsync(DRAIN_WAIT_MS - 1)
      expect(urls()).toEqual(["POST /api/read?i=inst-1"])
      await vi.advanceTimersByTimeAsync(1)
      expect(urls()).toContain(LIST("lane=f%3A1&unread=0&at=first_unread"))
      await vi.advanceTimersByTimeAsync(LANDING_BUDGET_MS - DRAIN_WAIT_MS - 6_000) // the list answers 6 s before the budget ends
      list.release()
      await vi.advanceTimersByTimeAsync(5_900)
      expect(urls()).toContain(ART(7))
      expect(outcome).toBe("pending")
      await vi.advanceTimersByTimeAsync(200)
      expect(outcome).toMatchObject({ kind: "timeout" })
      expect(nav.currentChron()).toBe(-1)
   })
})

describe("fromHash", () => {
   it("restores a #pos into a new lane opened at the pos itself, with replaceState", async () => {
      await boot()
      const r = await nav.fromHash("6!news")
      expect(lists()).toEqual([LIST("lane=t%3Anews&unread=0&at=6")])
      expect(urls()).toContain(ART(6))
      expect(r.article).toMatchObject({ t: "Story 6" })
      expect(nav.currentChron()).toBe(6)
      expect(model.laneTokens()).toEqual(["news"])
      expect(hashes).toEqual(["replace #6!news"])
   })

   it("a back/forward step onto the lane already shown keeps its view (RDR-27); another lane is a new entry", async () => {
      await boot()
      await nav.fromHash("6!news")
      const v = nav.view()
      const epoch = model.laneEpoch()
      s.requests.length = 0
      await nav.fromHash("3!news")
      expect(lists()).toEqual([])
      expect(urls()).toContain(ART(3))
      expect(nav.view()).toBe(v)
      expect(model.laneEpoch()).toBe(epoch)
      await nav.fromHash("3!2")
      expect(model.laneEpoch()).toBe(epoch + 1)
   })

   it("a position D57 would refuse is no position: the placeholder (§7.1)", async () => {
      await boot()
      for (const h of ["-5!1", "007!1", "1.5!1", "9007199254740992!1"]) {
         await expect(nav.fromHash(h)).resolves.toMatchObject({ placeholder: true, has_right: true, right_count: 2 })
         expect(nav.currentChron()).toBe(-1)
      }
      expect(urls().filter((u) => u.startsWith("GET /api/list"))).toEqual([LIST("lane=f%3A1&unread=0&at=first_unread")])
   })

   it("a pos the lane does not hold: its at-card in an ordered lane; the placeholder in a set lane", async () => {
      nav.setUnreadOnly(true)
      await boot()
      await nav.fromHash("4!1") // read, so not an unread member
      expect(nav.currentChron()).toBe(4)
      s.setSaved(9, true)
      s.setSaved(6, true)
      await refreshVia(data)
      await expect(nav.fromHash("4!~saved")).resolves.toMatchObject({ placeholder: true, has_right: true })
      expect(nav.currentChron()).toBe(-1)
      expect(nav.view().landing()).toBe(9) // the earliest unread save: what Next opens
   })

   it("a #pos to an article no row has lands on the placeholder, like a 404, never asking for it (§7.6)", async () => {
      await boot()
      s.delete([10])
      await refreshVia(data)
      s.requests.length = 0
      await expect(nav.fromHash("10!1")).resolves.toMatchObject({ placeholder: true })
      // The at=10 page says no row has 10, once; the lane is then entered at its own landing.
      expect(lists()).toEqual([LIST("lane=f%3A1&unread=0&at=10"), LIST("lane=f%3A1&unread=0&at=first_unread")])
      expect(urls()).not.toContain(ART(10))
      expect(nav.currentChron()).toBe(-1)
      expect(nav.view().landing()).toBe(7)
   })

   it("…the lane's landing, not the first unread around the pos: a long lane read far past it (RDR-10)", async () => {
      const f = big(250, 200)
      f.delete([20])
      await load(f)
      await boot()
      await expect(nav.fromHash("20")).resolves.toMatchObject({ placeholder: true })
      expect(lists()).toEqual([LIST("lane=all&unread=0&at=20"), LIST("lane=all&unread=0&at=first_unread")])
      expect(nav.currentChron()).toBe(-1)
      expect(nav.view().landing()).toBe(200)
      expect(urls()).toContain(ART(200)) // the placeholder prefetches the lane's landing, not the page's
   })

   it("an empty store has no articles to restore", async () => {
      await load(new FakeServer().feed(0))
      await boot()
      await expect(nav.fromHash("0")).rejects.toThrow("no articles")
   })
})

describe("the chrome (§7.7)", () => {
   it("is synchronous over the view: has-left/right from the neighbours, the pill from the view", async () => {
      await boot()
      await nav.switchFilter("")
      await nav.right() // all: 3, then 5 6 7 8 9 10 11 unread above
      expect(nav.chromeOf()).toEqual({ has_left: true, has_right: true, right_count: 7 })
      await nav.goTo(13)
      s.requests.length = 0
      expect(nav.chromeOf()).toEqual({ has_left: true, has_right: false, right_count: 0 })
      expect(urls()).toEqual([]) // no request: the chrome is the view's, and reads no article
   })

   it("is null with nothing on screen, and opens nothing", async () => {
      await boot()
      expect(nav.chromeOf()).toBe(null)
      await nav.switchFilter("1") // the placeholder: the cursor is −1
      s.requests.length = 0
      expect(nav.chromeOf()).toBe(null)
      expect(urls()).toEqual([])
   })

   // The atom the readerChrome effect re-projects on when no other input moves:
   // the view opening is no page of the active view's (the page an open
   // absorbs lands before nav holds the view) and no entry.
   it("model.viewOpened moves once the active lane's view is open, never for one a newer entry superseded", async () => {
      await boot()
      const n = model.viewOpened()
      await nav.listAnchor() // opens all
      expect(model.viewOpened()).toBe(n + 1)
      await nav.listAnchor() // open already
      expect(model.viewOpened()).toBe(n + 1)
      const held = s.hold(/^GET \/api\/list/)
      nav.applyFilter(["1"])
      const anchored = nav.listAnchor() // f:1's open, held
      await vi.waitFor(() => expect(lists()).toContain(LIST("lane=f%3A1&unread=0&at=first_unread")))
      nav.applyFilter(["2"]) // supersedes it before it answers
      held.release()
      await anchored // currentView gives way to the lane that replaced f:1
      expect(nav.laneToken()).toBe("f:2")
      expect(model.viewOpened()).toBe(n + 2) // f:2's open, not f:1's
   })

   it("the resting placeholder arms Next from the lane's landing and counts from it; caught up, it is disarmed", async () => {
      await boot()
      nav.applyFilter(["1"])
      await expect(nav.restingState()).resolves.toMatchObject({ placeholder: true, has_right: true, right_count: 2 })
      nav.applyFilter(["4"]) // caught up, shown read: it lands on the newest card, and nothing is unread from it
      await expect(nav.restingState()).resolves.toMatchObject({ placeholder: true, has_right: true, right_count: 0 })
      nav.setUnreadOnly(true)
      await expect(nav.restingState()).resolves.toMatchObject({ placeholder: true, has_right: false, right_count: 0 })
   })
})

describe("★ Saved", () => {
   async function saved(): Promise<void> {
      await boot()
      for (const id of [9, 1, 6]) s.setSaved(id, true) // save order 9, 1, 6
      await refreshVia(data)
      s.requests.length = 0
   }

   it("opens over the saved list on the placeholder; Next is the earliest unread save, then save order", async () => {
      await saved()
      await expect(nav.switchFilter(nav.SAVED_TOKEN)).resolves.toMatchObject({ placeholder: true, has_right: true })
      expect(lists()).toEqual([LIST("lane=saved")])
      expect(urls()).toContain(ART(9)) // the landing's body, prefetched
      expect(nav.isSavedFilter()).toBe(true)
      expect(nav.isOrderedLane()).toBe(false)
      await expect(nav.right()).resolves.toMatchObject({ article: { t: "Story 9" }, right_count: 2 })
      await expect(nav.right()).resolves.toMatchObject({ article: { t: "Story 1" }, right_count: 1 })
      await expect(nav.right()).resolves.toMatchObject({ article: { t: "Story 6" }, has_right: false })
      await expect(nav.first()).resolves.toMatchObject({ article: { t: "Story 9" } })
      await expect(nav.last()).resolves.toMatchObject({ article: { t: "Story 6" } })
   })

   it("unsaving the article on screen keeps its place: the ghost steps to its former neighbours", async () => {
      await saved()
      await nav.switchFilter(nav.SAVED_TOKEN)
      await nav.right() // on 9
      await nav.right() // on 1
      expect(nav.toggleSaved(1)).toBe(false)
      expect(nav.isSaved(1)).toBe(false)
      expect(nav.chromeOf()).toEqual({ has_left: true, has_right: true, right_count: 1 })
      await expect(nav.right()).resolves.toMatchObject({ article: { t: "Story 6" } })
      await expect(nav.neighborOlder(1)).resolves.toBe(-1) // the landing cleared the ghost: 1 is a non-member
      expect(nav.toggleSaved(1)).toBe(true)
   })

   it("a landing on the placeholder clears the ghost too", async () => {
      await saved()
      await nav.switchFilter(nav.SAVED_TOKEN)
      await nav.right() // on 9
      await nav.right() // on 1
      for (const id of [1, 9, 6]) nav.toggleSaved(id) // 1 is the ghost, and ★ Saved is empty
      await expect(nav.neighborOlder(1)).resolves.toBe(9)
      await expect(nav.reenterLane()).resolves.toMatchObject({ placeholder: true })
      await expect(nav.neighborOlder(1)).resolves.toBe(-1)
   })

   it("an instance change clears the ghost", async () => {
      await saved()
      await nav.switchFilter(nav.SAVED_TOKEN)
      await nav.right() // on 9
      await nav.right() // on 1
      nav.toggleSaved(1)
      await outbox.flush() // the server unsaves 1
      await expect(nav.neighborOlder(1)).resolves.toBe(9)
      s.reimport()
      await refreshVia(data)
      await expect(nav.neighborOlder(1)).resolves.toBe(-1)
   })

   it("a member of the saved lane, from goTo or a hash, lands on itself", async () => {
      await saved()
      await nav.switchFilter(nav.SAVED_TOKEN)
      await nav.goTo(6)
      expect(nav.currentChron()).toBe(6)
      await nav.fromHash("1!~saved")
      expect(nav.currentChron()).toBe(1)
   })

   it("a pos the saved lane lacks, from goTo, lands on the placeholder", async () => {
      await saved()
      await nav.switchFilter(nav.SAVED_TOKEN)
      await nav.right() // on 9
      await expect(nav.goTo(3)).resolves.toMatchObject({ placeholder: true, has_right: true })
      expect(nav.currentChron()).toBe(-1)
   })

   it("the player's jump-back to a save, from ★ Saved, stays in ★ Saved", async () => {
      await saved()
      await nav.switchFilter(nav.SAVED_TOKEN)
      s.requests.length = 0
      await nav.goToArticle(6)
      expect([nav.isSavedFilter(), nav.currentChron()]).toEqual([true, 6])
      expect(lists()).toEqual([])
   })

   it("the player's jump-back to an id no row has, from ★ Saved, lands on all's placeholder, never asking for it", async () => {
      await saved()
      await nav.switchFilter(nav.SAVED_TOKEN)
      s.requests.length = 0
      await expect(nav.goToArticle(99)).resolves.toMatchObject({ placeholder: true, has_right: true })
      expect(lists()).toEqual([LIST("lane=all&unread=0&at=99"), LIST("lane=all&unread=0&at=first_unread")])
      expect(urls()).not.toContain(ART(99))
      expect([nav.laneToken(), nav.currentChron(), nav.view().landing()]).toEqual(["all", -1, 3])
      await nav.switchFilter(nav.SAVED_TOKEN)
      s.requests.length = 0
      await expect(nav.goToArticle(-1)).resolves.toMatchObject({ placeholder: true }) // no position at all: nothing is asked about it
      expect(lists()).toEqual([LIST("lane=all&unread=0&at=first_unread")])
      expect([nav.laneToken(), nav.currentChron()]).toEqual(["all", -1])
   })

   it("…all's own landing, not the first unread around the id: a long lane read far past it (RDR-10)", async () => {
      const f = big(250, 200)
      f.delete([20])
      f.setSaved(210, true)
      await load(f)
      await boot()
      await nav.switchFilter(nav.SAVED_TOKEN)
      s.requests.length = 0
      await expect(nav.goToArticle(20)).resolves.toMatchObject({ placeholder: true })
      expect(lists()).toEqual([LIST("lane=all&unread=0&at=20"), LIST("lane=all&unread=0&at=first_unread")])
      expect(nav.currentChron()).toBe(-1)
      expect(nav.view().landing()).toBe(200)
   })

   it("the player's jump-back to an id the saved lane lacks falls back to all, opened at it (§7.6)", async () => {
      await saved()
      await nav.switchFilter(nav.SAVED_TOKEN)
      s.requests.length = 0
      await nav.goToArticle(3)
      expect(lists()).toEqual([LIST("lane=all&unread=0&at=3")])
      expect(urls()).toContain(ART(3))
      expect(nav.laneToken()).toBe("all")
      expect(nav.currentChron()).toBe(3)
   })
})

describe("the scoped saved lane (D84)", () => {
   // Saves 9 (feed 0 "Zeta"), 1 (feed 1 "Alpha"), 6 (feed 0), in that order; both feeds are tagged "news".
   async function saved(): Promise<void> {
      await boot()
      for (const id of [9, 1, 6]) s.setSaved(id, true)
      await refreshVia(data)
      s.requests.length = 0
   }

   it("switchTokens enters [~saved, <feed>]: the ~saved key, the scope, the label, and only that feed's saves", async () => {
      await saved()
      await expect(nav.switchTokens([nav.SAVED_TOKEN, "1"])).resolves.toMatchObject({
         placeholder: true,
         has_right: true,
         right_count: 1,
      })
      expect(lists()).toEqual([LIST("lane=saved")]) // the request is the unscoped list
      expect([nav.getCurrentFilterKey(), nav.savedScope(), nav.isSavedFilter(), nav.laneToken()]).toEqual([
         nav.SAVED_TOKEN,
         "1",
         true,
         "saved",
      ])
      expect([nav.filterLabel(nav.SAVED_TOKEN), nav.filterLabel("1"), nav.tokensSuffix()]).toEqual([
         "★ Alpha",
         "Alpha",
         "!~saved+1",
      ])
      expect(model.laneTokens()).toEqual([nav.SAVED_TOKEN, "1"])
      expect([nav.savedCountOf(0), nav.savedCountOf(1), nav.savedCountOf(2)]).toEqual([2, 1, 0])
      await expect(nav.right()).resolves.toMatchObject({ article: { t: "Story 1" }, has_right: false, has_left: false })
      expect(hashes.at(-1)).toBe("push #1!~saved+1")
   })

   it("by tag: ★ news walks both feeds' saves in save order", async () => {
      await saved()
      await nav.switchTokens([nav.SAVED_TOKEN, "news"])
      expect([nav.savedScope(), nav.filterLabel(nav.SAVED_TOKEN)]).toEqual(["news", "★ news"])
      await expect(nav.right()).resolves.toMatchObject({ article: { t: "Story 9" }, right_count: 2 })
      await expect(nav.right()).resolves.toMatchObject({ article: { t: "Story 1" } })
      await expect(nav.right()).resolves.toMatchObject({ article: { t: "Story 6" }, has_right: false })
   })

   it("the plain queue has no scope; a watch or dead companion is the plain queue too, keyed ~saved", async () => {
      await saved()
      await nav.switchTokens([nav.SAVED_TOKEN])
      expect([nav.savedScope(), nav.filterLabel(nav.SAVED_TOKEN)]).toEqual(["", "★ Saved"])
      await nav.switchTokens([nav.SAVED_TOKEN, "w:apple"])
      expect([nav.getCurrentFilterKey(), nav.savedScope(), nav.filterLabel(nav.SAVED_TOKEN)]).toEqual([
         nav.SAVED_TOKEN,
         "",
         "★ Saved",
      ])
      expect(nav.view().ahead(-1)).toBe(3) // the whole set
      await nav.switchTokens([nav.SAVED_TOKEN, "9"])
      expect([nav.savedScope(), nav.view().ahead(-1)]).toEqual(["", 3])
      await nav.switchFilter("1")
      expect([nav.savedScope(), nav.filterLabel(nav.SAVED_TOKEN)]).toEqual(["", "★ Saved"]) // not a saved lane
   })

   it("a save made from the feed's lane is in its scoped saved set and count at once (Review Focus 1)", async () => {
      await saved()
      await nav.switchFilter("2") // feed 2 "Mid": 2, 5, 8, 11; no saves yet
      expect(nav.savedCountOf(2)).toBe(0)
      expect(nav.toggleSaved(5)).toBe(true) // the view holds 5's card: its feed is known
      expect([nav.savedCountOf(2), nav.savedCount()]).toEqual([1, 4])
      s.requests.length = 0
      await expect(nav.switchTokens([nav.SAVED_TOKEN, "2"])).resolves.toMatchObject({
         placeholder: true,
         has_right: true,
         right_count: 1,
      })
      await expect(nav.right()).resolves.toMatchObject({ article: { t: "Story 5" }, has_right: false })
      expect(nav.toggleSaved(5)).toBe(false) // unsaved on screen in a saved lane: the ghost holds its slot
      expect(nav.savedCountOf(2)).toBe(0)
      expect(nav.toggleSaved(5)).toBe(true) // re-saved: the feed is remembered
      expect(nav.savedCountOf(2)).toBe(1)
   })

   it("a toggle on the article under the cursor that the view holds no card for takes the cursor's feed", async () => {
      await saved()
      await nav.switchFilter("1")
      expect(nav.cardFeed(13)).toBe(-1) // feed 4's article: not in feed 1's view
      nav.select(13, 4) // the cursor seat carries the feed (nav.select takes the pair)
      expect(nav.toggleSaved(13)).toBe(true)
      expect([nav.savedCountOf(4), nav.savedCountOf(1)]).toEqual([1, 1])
      nav.select(-1, -1)
      expect(nav.toggleSaved(12)).toBe(true) // neither a card nor the cursor: unknown until the next state
      expect([nav.savedCountOf(4), nav.savedCountOf(-1)]).toEqual([1, 1])
      await outbox.flush()
      await refreshVia(data)
      expect([nav.savedCountOf(4), nav.savedCountOf(-1)]).toEqual([2, 0])
   })

   it("a hash restores the scoped lane, on the placeholder or on its pos", async () => {
      await saved()
      await expect(nav.fromHash("!~saved+1")).resolves.toMatchObject({ placeholder: true, has_right: true })
      expect([nav.savedScope(), nav.currentChron()]).toEqual(["1", -1])
      await nav.fromHash("6!news+~saved")
      expect([nav.savedScope(), nav.currentChron(), model.laneTokens()]).toEqual(["news", 6, ["news", "~saved"]])
      await expect(nav.fromHash("1!~saved+0")).resolves.toMatchObject({ placeholder: true }) // 1 is not in feed 0's set
   })
})

describe("search", () => {
   // A search's first page as the server answers it: the newest matches (D88).
   const newest = (q: string, scope: string | null): number =>
      s.list({ lane: "search", search: { q, scope }, unread: false, cursor: { at: "newest" } }).cards[0].id

   it("a query is its own lane: one request, the server's order, the newest match first", async () => {
      await boot()
      nav.applyFilter(["q:story", "news"])
      expect([nav.isSearchFilter(), nav.searchQuery(), nav.searchScope()]).toEqual([true, "story", "news"])
      expect(nav.laneToken()).toBe("search")
      const best = await nav.listAnchor()
      expect(urls()).toEqual([LIST("lane=search&q=story&scope=t%3Anews&unread=0&at=newest")])
      expect(best).toBe(newest("story", "t:news"))
      expect(nav.searchNote()).toBe("")
      nav.applyFilter(["q:story"])
      expect(nav.searchScope()).toBe("")
   })

   it("below the 3-letter rule nothing is sent and the note says why", async () => {
      await boot()
      nav.applyFilter(["q:st"])
      await expect(nav.listAnchor()).resolves.toBe(-1)
      expect(urls()).toEqual([])
      expect([nav.searchNote(), nav.searchShort()]).toEqual(["short", true])
   })

   it("the next keystroke aborts the request still out, and the anchor follows the newest query", async () => {
      await boot()
      const held = s.hold(/lane=search&q=sto&/)
      nav.applyFilter(["q:sto"])
      const first = nav.listAnchor()
      await vi.waitFor(() => expect(urls()).toHaveLength(1))
      nav.applyFilter(["q:story"])
      await expect(first).resolves.toBe(newest("story", null))
      expect(nav.searchQuery()).toBe("story")
      held.release()
   })

   it("a landing whose search the next keystroke aborted is stale, not an error (§6.6)", async () => {
      await boot()
      const held = s.hold(/lane=search&q=story&/)
      nav.applyFilter(["q:story"])
      const landing = nav.goTo(5)
      await vi.waitFor(() => expect(urls()).toHaveLength(1))
      nav.applyFilter(["q:stories"])
      const e = await landing.catch((x: unknown) => x)
      expect(nav.isStaleLanding(e)).toBe(true)
      expect(nav.currentChron()).toBe(-1)
      held.release()
   })

   it("a step, a goTo or an e whose page the next keystroke aborted is stale, not an error (D88)", async () => {
      await load(big(150))
      await boot()
      const held = s.hold(/before=|at=10&|at=oldest/)
      nav.applyFilter(["q:item"])
      await nav.goTo(50) // the at=newest page's lowest: its background before=50 is held
      const landings = [nav.right(), nav.goTo(10), nav.last()]
      await vi.waitFor(() => expect(lists().filter((u) => /before=50|at=10&|at=oldest/.test(u))).toHaveLength(3))
      nav.applyFilter(["q:items"]) // the next keystroke aborts every page the old query has out, e's own included
      const errs = await Promise.all(landings.map((p) => p.catch((e: unknown) => e)))
      expect(errs.map((e) => nav.isStaleLanding(e))).toEqual([true, true, true])
      held.release()
   })

   it("a search the server timed out is an empty view with its note, not an error", async () => {
      await boot()
      s.failNext(/lane=search/, { status: 503, body: JSON.stringify({ error: "timeout" }) })
      nav.applyFilter(["q:story"])
      await expect(nav.listAnchor()).resolves.toBe(-1)
      expect([nav.searchNote(), nav.searchShort()]).toEqual(["timeout", false])
   })

   it("the reader walks a search down its list: → the next older match, ← from the newest the end (spec §5.3, D88)", async () => {
      await boot()
      nav.applyFilter(["q:story"])
      // The next pill counts the resident matches below, read or not.
      await expect(nav.goTo(13)).resolves.toMatchObject({ has_left: false, has_right: true, right_count: 13 })
      await expect(nav.right()).resolves.toMatchObject({ article: { t: "Story 12" } })
      await nav.left()
      expect(nav.currentChron()).toBe(13)
      expect(nav.laneEndSide(await nav.left().catch((e: unknown) => e))).toBe("prev")
      await expect(nav.neighborNewer(12)).resolves.toBe(11) // the pager's → is the same step
   })

   it("a #pos past the first page opens the search at that id, and → walks on from there (spec §4.2, D88)", async () => {
      await load(big(150))
      await boot()
      // A match: resident with its neighbours, so a reload keeps the reader's place.
      await expect(nav.fromHash("10!q:item")).resolves.toMatchObject({ has_left: true, has_right: true })
      expect([nav.currentChron(), nav.isMember(10), nav.view().rows(11, "down", 1)]).toEqual([10, true, [10]])
      expect(lists()).toEqual([LIST("lane=search&q=item&unread=0&at=10")])
      await nav.right()
      await nav.right()
      expect(nav.currentChron()).toBe(8)
      expect(lists()).toHaveLength(1)
   })

   // Operator decision 2026-10-20, amending D88: a search lists only its
   // matches. An article that is not one is shown in the reader but never
   // listed, never counted, never a step target: from it ← has nothing and →
   // is the newest match (D87's Next).
   it("the pane a query left in place is no row: nothing asked about it, ← the end, → the newest match", async () => {
      s.commit([{ f: 2, t: "Other" }]) // 14, which no story query matches
      await boot()
      await nav.goTo(14)
      nav.applyFilter(["q:story"])
      s.requests.length = 0
      // The chrome sends no at=14: the pill counts the matches only.
      await chromeUntil({ has_left: false, has_right: true, right_count: 14 })
      expect(lists()).toEqual([LIST("lane=search&q=story&unread=0&at=newest")])
      expect([nav.isMember(14), nav.view().rows(13, "up", 1)]).toEqual([false, []])
      expect(nav.laneEndSide(await nav.left().catch((e: unknown) => e))).toBe("prev")
      await nav.right()
      expect(nav.currentChron()).toBe(13)
      expect(lists()).toEqual([LIST("lane=search&q=story&unread=0&at=newest")])
   })

   it("from an article older than every match, → is the newest match, never a dead Next", async () => {
      s.commit([
         { f: 2, t: "Fresh one" },
         { f: 2, t: "Fresh two" },
      ]) // 14, 15
      await boot()
      await nav.goTo(3) // Story 3, older than both
      nav.applyFilter(["q:fresh"])
      s.requests.length = 0
      await chromeUntil({ has_left: false, has_right: true, right_count: 2 })
      await nav.right()
      expect(nav.currentChron()).toBe(15)
      await nav.right()
      expect(nav.currentChron()).toBe(14)
      expect(lists()).toEqual([LIST("lane=search&q=fresh&unread=0&at=newest")])
   })

   it("a query with no match arms neither arrow from the pane's article", async () => {
      await boot()
      await nav.goTo(3)
      nav.applyFilter(["q:cherry"])
      await chromeUntil({ has_left: false, has_right: false, right_count: 0 })
      expect(nav.laneEndSide(await nav.right().catch((e: unknown) => e))).toBe("next")
      expect(nav.currentChron()).toBe(3)
   })

   it("a #<pos>!q: boot to a non-match shows it, lists no row for it, → the newest match past the page", async () => {
      const f = new FakeServer().feed(0, { title: "Long" })
      f.commit(Array.from({ length: 250 }, (_, i): NewArticle => ({ f: 0, t: i === 40 ? "Other" : `Item ${i}` })))
      f.requests.length = 0
      await load(f)
      localStorage.setItem("drr-instance", "inst-1")
      stop = outbox.init()
      await data.init(nav.bootLanding("40!q:item"))
      // The at=40 page holds 0..39 and 41..100: the newest match, 249, is not resident.
      await expect(nav.fromHash("40!q:item")).resolves.toMatchObject({
         article: { t: "Other" },
         has_left: false,
         has_right: true,
         right_count: 100,
      })
      data.bootDone()
      expect(lists()).toEqual([LIST("lane=search&q=item&unread=0&at=40")]) // the boot's, consumed
      expect([nav.currentChron(), nav.isMember(40), nav.view().rows(41, "down", 1)]).toEqual([40, false, [39]])
      expect(nav.laneEndSide(await nav.left().catch((e: unknown) => e))).toBe("prev")
      s.requests.length = 0
      // → fetches the newest match exactly as q does (laneEnd "first").
      await nav.right()
      expect(nav.currentChron()).toBe(249)
      expect(lists()).toEqual([
         LIST("lane=search&q=item&unread=0&at=newest"),
         LIST("lane=search&q=item&unread=0&at=249"),
      ])
   })

   it("the player's jump-back and goTo show a non-match without listing it; → is the newest match", async () => {
      s.commit([{ f: 2, t: "Other" }]) // 14
      await boot()
      nav.applyFilter(["q:story"])
      await nav.listAnchor()
      s.requests.length = 0
      await expect(nav.goToArticle(14)).resolves.toMatchObject({
         article: { t: "Other" },
         has_left: false,
         has_right: true,
         right_count: 14,
      })
      expect(lists()).toEqual([LIST("lane=search&q=story&unread=0&at=14")])
      expect([nav.currentChron(), nav.isMember(14), nav.isSearchFilter()]).toEqual([14, false, true])
      await nav.right()
      expect(nav.currentChron()).toBe(13)
      // Its card is known now: showing it again asks nothing.
      await nav.goTo(14)
      expect([nav.currentChron(), lists()]).toEqual([14, [LIST("lane=search&q=story&unread=0&at=14")]])
   })

   it("q and e reach a search's newest and oldest match past the resident page (D88)", async () => {
      await load(big(150))
      await boot()
      nav.applyFilter(["q:item"])
      await nav.listAnchor()
      s.requests.length = 0
      await nav.last()
      expect(nav.currentChron()).toBe(0)
      expect(lists()).toEqual([LIST("lane=search&q=item&unread=0&at=oldest"), LIST("lane=search&q=item&unread=0&at=0")])
      await nav.first()
      expect(nav.currentChron()).toBe(149)
   })
})

describe("onStoreRefreshed (§3.3)", () => {
   it("starts the view's newer page and returns without awaiting it", async () => {
      await boot()
      await nav.switchFilter("1")
      s.commit([{ f: 1, t: "New" }])
      await refreshVia(data)
      s.requests.length = 0
      pf.calls.length = 0
      const held = s.hold(/after=/)
      nav.onStoreRefreshed()
      expect(urls()).toEqual([LIST("lane=f%3A1&unread=0&after=10")])
      expect(pf.calls).toEqual(["abort"]) // an in-flight media prefetch may target stale content
      held.release()
      await vi.waitFor(() => expect(nav.view().isMember(14)).toBe(true))
   })

   it("a refresh pages a search newer from its top; the resident rows keep their order (D88)", async () => {
      await boot()
      nav.applyFilter(["q:story"])
      await nav.listAnchor()
      s.commit([{ f: 1, t: "Story 14" }])
      await refreshVia(data)
      s.requests.length = 0
      const held = s.hold(/after=/)
      nav.onStoreRefreshed()
      expect(urls()).toEqual([LIST("lane=search&q=story&unread=0&after=13")])
      held.release()
      await vi.waitFor(() => expect(nav.view().isMember(14)).toBe(true))
      expect([nav.view().rows(14, "down", 3), nav.view().landing()]).toEqual([[13, 12, 11], 13])
   })

   it("a newer gen keeps the view and pages it newer, however often it is reported", async () => {
      await boot()
      await nav.listAnchor()
      const v = nav.view()
      s.commit([{ f: 2 }])
      await refreshVia(data)
      nav.onStoreRefreshed()
      nav.onStoreRefreshed() // the same gen again
      expect(nav.view()).toBe(v)
      await vi.waitFor(() => expect(v.isMember(14)).toBe(true))
   })
})

// A category lane changes below its top (D136): a sort at or
// below category_hits' top moves cgen, and the next adopted state reopens the
// lane at the reader's position, since a newer page cannot see that change.
describe("category lanes reopen on a cgen move (D136)", () => {
   const queued = (): number[] => [...outbox.pendingRead().keys()]

   // The c:0 lane with 9 on screen (shown, so marked read and flushed).
   async function onNine(): Promise<void> {
      await load(categorized())
      await boot()
      await nav.switchFilter("c:0")
      await nav.goTo(9)
      await outbox.flush()
      s.requests.length = 0
      hashes = []
   }

   it("a member sorted in below the top appears: the lane reopens at the article on screen", async () => {
      await onNine()
      const v = nav.view()
      expect(v.rows(9, "down", 5)).toEqual([7])
      const [epoch, opened] = [model.laneEpoch(), model.viewOpened()]
      s.sort([{ id: 8, cats: [0] }])
      await expect(refreshVia(data)).resolves.toBe("replaced")
      s.requests.length = 0
      nav.onStoreRefreshed()
      await vi.waitFor(() => expect(nav.view()).not.toBe(v))
      expect(nav.view().rows(9, "down", 5)).toEqual([8, 7])
      expect(urls()).toEqual([LIST("lane=c%3A0&unread=0&at=9")]) // one page at the cursor: no newer page, no body
      expect([model.laneEpoch(), model.viewOpened()]).toEqual([epoch + 1, opened + 1]) // the list rebuilds over it
      expect(model.laneTokens()).toEqual(["c:0"])
      expect([nav.reopenedFrom(v), nav.reopenedFrom(nav.view())]).toEqual([true, false]) // what the list keeps in place
      const w = nav.view()
      s.sort([{ id: 6, cats: [0] }]) // a second reopen before the list rebuilt over the first
      await refreshVia(data)
      nav.onStoreRefreshed()
      await vi.waitFor(() => expect(nav.view()).not.toBe(w))
      expect([nav.reopenedFrom(v), nav.reopenedFrom(w), nav.view().rows(9, "down", 5)]).toEqual([true, true, [8, 7, 6]])
      await nav.switchFilter("")
      expect(nav.reopenedFrom(v)).toBe(false) // an entry is a new record
   })

   it("a member the server sorts out disappears; on the list surface it reopens at the list's top visible row", async () => {
      await load(categorized())
      await boot()
      nav.applyFilter(["c:0"])
      await nav.listAnchor()
      nav.noteShown(9) // reported by the list's scan: mark-all-read's upto
      nav.select(7, 0) // the list's selected row, scrolled away from
      nav.setListTop(() => 9) // the list surface holds the reader's position, its top visible row 9
      const v = nav.view()
      expect(v.isMember(7)).toBe(true)
      s.sort([{ id: 7, cats: [] }])
      await refreshVia(data)
      s.requests.length = 0
      nav.onStoreRefreshed()
      await vi.waitFor(() => expect(nav.view()).not.toBe(v))
      expect(urls()).toEqual([LIST("lane=c%3A0&unread=0&at=9")])
      expect([nav.view().isMember(7), nav.view().rows(9, "down", 5)]).toEqual([false, []])
      expect(nav.view().newestShown()).toBe(9) // mark-all-read's upto survives the reopen
      expect(nav.canMarkLaneRead()).toBe(true)
      expect(nav.currentChron()).toBe(7) // the selection is not moved
   })

   it("with no list row and nothing on screen it reopens at the lane's own anchor, the newest card shown kept", async () => {
      await load(categorized())
      await boot()
      nav.applyFilter(["c:0"])
      await nav.listAnchor()
      nav.noteShown(9)
      const v = nav.view()
      s.sort([{ id: 8, cats: [0] }])
      await refreshVia(data)
      s.requests.length = 0
      nav.onStoreRefreshed()
      await vi.waitFor(() => expect(nav.view()).not.toBe(v))
      expect(urls()).toEqual([LIST("lane=c%3A0&unread=0&at=first_unread")]) // newestShown is no anchor
      expect([nav.view().rows(9, "down", 5), nav.view().newestShown()]).toEqual([[8, 7], 9])
   })

   it("is no landing: the article on screen stays, even one sorted out of the lane, and nothing is marked or loaded", async () => {
      await onNine()
      const v = nav.view()
      s.sort([
         { id: 9, cats: [] }, // the article on screen leaves the lane
         { id: 8, cats: [0] },
      ])
      await refreshVia(data)
      s.requests.length = 0
      pf.calls.length = 0
      nav.onStoreRefreshed()
      await vi.waitFor(() => expect(nav.view()).not.toBe(v))
      expect(model.cursor()).toEqual({ chron: 9, feedId: 0 })
      expect(nav.isMember(9)).toBe(true) // its at-card keeps its place, as an ordered lane keeps any (§6.2)
      expect(nav.chromeOf()).toEqual({ has_left: true, has_right: false, right_count: 0 })
      expect(urls().filter((u) => !u.startsWith("GET /api/list"))).toEqual([]) // no body, no mark
      expect(queued()).toEqual([])
      expect(hashes).toEqual([]) // the hash stays
      expect(pf.calls).toEqual(["abort"])
   })

   it("with only gen moved the refresh pages newer and opens no new view; a moved cgen outside a category lane too", async () => {
      await onNine()
      const v = nav.view()
      s.commit([{ f: 0, t: "Story 12", cats: [0] }]) // a fetch, sorted above the top: cgen stays
      await refreshVia(data)
      s.requests.length = 0
      nav.onStoreRefreshed()
      expect(urls()).toEqual([LIST("lane=c%3A0&unread=0&after=9")])
      await vi.waitFor(() => expect(v.isMember(12)).toBe(true))
      expect(nav.view()).toBe(v)
      await nav.switchFilter("")
      const all = nav.view()
      s.sort([{ id: 3, cats: [0] }])
      await refreshVia(data)
      s.requests.length = 0
      nav.onStoreRefreshed()
      expect(urls()).toEqual([LIST("lane=all&unread=0&after=12")])
      expect(nav.view()).toBe(all)
   })

   it("a view records the cgen it opened under: one opened after the move pages newer on the next state", async () => {
      await load(categorized())
      await boot()
      s.sort([{ id: 8, cats: [0] }]) // cgen moves while no category lane is open
      await refreshVia(data)
      await nav.switchFilter("c:0")
      const v = nav.view()
      expect(v.rows(9, "down", 5)).toEqual([8, 7])
      s.commit([{ f: 0, cats: [0] }])
      await refreshVia(data)
      s.requests.length = 0
      nav.onStoreRefreshed()
      expect(urls()).toEqual([LIST("lane=c%3A0&unread=0&after=9")])
      expect(nav.view()).toBe(v)
   })

   it("a search scoped to a category lane reopens too, at its newest match while nothing was shown", async () => {
      await load(categorized())
      await boot()
      nav.applyFilter(["q:story", "c:0"])
      await nav.listAnchor()
      const v = nav.view()
      expect(v.rows(9, "down", 5)).toEqual([7])
      s.sort([{ id: 8, cats: [0] }])
      await refreshVia(data)
      s.requests.length = 0
      nav.onStoreRefreshed()
      await vi.waitFor(() => expect(nav.view()).not.toBe(v))
      expect(urls()).toEqual([LIST("lane=search&q=story&scope=c%3A0&unread=0&at=newest")])
      expect(nav.view().rows(9, "down", 5)).toEqual([8, 7])
      expect(nav.searchScope()).toBe("c:0")
   })

   it("the old view answers until the new one opens; a failed reopen keeps it and the next state tries again", async () => {
      await onNine()
      const v = nav.view()
      s.sort([{ id: 8, cats: [0] }])
      await refreshVia(data)
      s.failNext(/at=9/, { status: 500, body: '{"error":"boom"}' })
      nav.onStoreRefreshed()
      await vi.waitFor(() => expect(s.requests.some((r) => r.url.includes("at=9"))).toBe(true))
      await new Promise((r) => setTimeout(r, 0))
      expect(nav.view()).toBe(v) // failed: the old view stays, still answering
      expect(nav.chromeOf()).toEqual({ has_left: true, has_right: false, right_count: 0 })
      s.commit([{ f: 0 }]) // the next state, cgen unchanged since: still unlike the view's
      await refreshVia(data)
      const held = s.hold(/at=9/)
      nav.onStoreRefreshed()
      await vi.waitFor(() => expect(s.requests.filter((r) => r.url.includes("at=9"))).toHaveLength(2))
      expect(nav.view()).toBe(v) // out: the old view still answers every step synchronously
      held.release()
      await vi.waitFor(() => expect(nav.view().rows(9, "down", 5)).toEqual([8, 7]))
   })

   // The list's growth waits for a reopen out instead of paging the old view
   // beside it (list.ts onStoreGrown): one that fails pages it then, as an
   // adopted state pages any other lane.
   it("a reopen out is pending over the view until it settles; one that fails pages the old view newer", async () => {
      await onNine()
      const v = nav.view()
      expect(nav.reopenPending(v)).toBeNull()
      s.commit([{ f: 0, t: "Story 12", cats: [0] }]) // above the top
      s.sort([{ id: 8, cats: [0] }]) // below it: cgen moves
      await refreshVia(data)
      s.requests.length = 0
      s.failNext(/at=9/, { status: 500, body: '{"error":"boom"}' })
      nav.onStoreRefreshed()
      const pending = nav.reopenPending(v)
      expect(pending).not.toBeNull()
      expect(urls()).toEqual([LIST("lane=c%3A0&unread=0&at=9")]) // the reopen alone: no newer page beside it
      await pending
      expect(nav.reopenPending(v)).toBeNull()
      expect(nav.view()).toBe(v)
      await vi.waitFor(() => expect(v.isMember(12)).toBe(true))
      expect(urls()).toEqual([LIST("lane=c%3A0&unread=0&at=9"), LIST("lane=c%3A0&unread=0&after=9")])
      s.sort([{ id: 6, cats: [0] }]) // the next state tries again, and lands
      await refreshVia(data)
      nav.onStoreRefreshed()
      await nav.reopenPending(v)
      expect([nav.reopenPending(v), nav.reopenPending(nav.view()), nav.reopenedFrom(v)]).toEqual([null, null, true])
   })

   it("a scoped search's reopen leaves the old view paging, while out and after it failed or timed out", async () => {
      await load(categorized())
      await boot()
      nav.applyFilter(["q:story", "c:0"])
      await nav.listAnchor()
      const v = nav.view()
      s.sort([{ id: 8, cats: [0] }])
      await refreshVia(data)
      s.requests.length = 0
      const held = s.hold(/scope=c%3A0&unread=0&at=newest/)
      nav.onStoreRefreshed()
      await vi.waitFor(() => expect(s.requests.filter((r) => r.url.includes("at=newest"))).toHaveLength(1))
      s.commit([{ f: 0, t: "Story 12", cats: [0] }])
      await expect(v.pageNewer()).resolves.toBe(1) // while the reopen is out
      s.failNext(/scope=c%3A0&unread=0&at=newest/, { status: 500, body: '{"error":"boom"}' })
      held.release() // answered from the store as it is now: the fault applies
      await new Promise((r) => setTimeout(r, 0))
      expect(nav.view()).toBe(v)
      s.commit([{ f: 0, t: "Story 13", cats: [0] }])
      await expect(v.pageNewer()).resolves.toBe(1) // after it failed
      expect(v.isMember(13)).toBe(true)
      await refreshVia(data) // a newer state: the reopen is tried again, and the search times out (D55)
      s.failNext(/scope=c%3A0&unread=0&at=newest/, { status: 503, body: '{"error":"timeout"}' })
      nav.onStoreRefreshed()
      await vi.waitFor(() => expect(s.requests.filter((r) => r.url.includes("at=newest"))).toHaveLength(2))
      await new Promise((r) => setTimeout(r, 0))
      expect(nav.view()).toBe(v) // a timeout's empty view is no reopen: the old one stays
      s.commit([{ f: 0, t: "Story 14", cats: [0] }])
      await expect(v.pageNewer()).resolves.toBe(1)
   })

   it("a reopen a newer entry superseded is dropped", async () => {
      await onNine()
      s.sort([{ id: 8, cats: [0] }])
      await refreshVia(data)
      const held = s.hold(/at=9/)
      nav.onStoreRefreshed()
      await nav.switchFilter("")
      const all = nav.view()
      const rev = model.windowRev()
      held.release()
      await vi.waitFor(() => expect(model.windowRev()).toBeGreaterThan(rev)) // the reopen's page was absorbed
      await new Promise((r) => setTimeout(r, 0))
      expect(nav.view()).toBe(all)
      expect(nav.laneToken()).toBe("all")
   })

   // The categories plan's Review Focus 5: a bookmarked #!c:<id> opens its lane
   // whatever the device's category mode says (its storage key, read at boot
   // once the mode exists), and lands on all once the branch is deleted.
   it("a #!c:<id> hash opens its lane with the category mode off or on; a deleted branch lands on all", async () => {
      for (const mode of ["0", "1"]) {
         stop()
         await load(categorized(), { [CATEGORY_MODE_KEY]: mode })
         await boot()
         await expect(nav.fromHash("!c:0")).resolves.toMatchObject({ placeholder: true, has_right: true })
         expect([nav.laneToken(), nav.getCurrentFilterKey()]).toEqual(["c:0", "c:0"])
         expect(nav.view().landing()).toBe(7)
         await nav.fromHash("!c:9")
         expect(nav.laneToken()).toBe("all")
      }
   })
})

describe("category mode (D136)", () => {
   it("is off by default, persists as 1/0 and is read at boot", async () => {
      await load(categorized())
      expect(nav.isCategoryMode()).toBe(false)
      nav.setCategoryMode(true)
      expect([nav.isCategoryMode(), model.categoryMode(), localStorage.getItem(CATEGORY_MODE_KEY)]).toEqual([
         true,
         true,
         "1",
      ])
      nav.setCategoryMode(false)
      expect([nav.isCategoryMode(), localStorage.getItem(CATEGORY_MODE_KEY)]).toEqual([false, "0"])
      await load(categorized(), { [CATEGORY_MODE_KEY]: "1" })
      expect(nav.isCategoryMode()).toBe(true)
   })

   it("lists the branches depth first and No category instead of tags and feeds; off is unchanged", async () => {
      await load(categorized(), { [CATEGORY_MODE_KEY]: "1" })
      await boot()
      expect(nav.getFilterEntries()).toEqual(["", "c:0", "c:1", "c:none"])
      s.setSaved(3, true)
      await refreshVia(data)
      expect(nav.getFilterEntries()).toEqual(["", nav.SAVED_TOKEN, "c:0", "c:1", "c:none"])
      nav.setCategoryMode(false)
      expect(nav.getFilterEntries().slice(0, 2)).toEqual(["", nav.SAVED_TOKEN])
      expect(nav.getFilterEntries().some((e) => e.startsWith("c:"))).toBe(false)
   })

   it("with an empty tree leaves No category out of the rotation, as the sheet does", async () => {
      const f = new FakeServer().feed(0, { title: "Zeta" })
      f.commit(Array.from({ length: 3 }, (_, i): NewArticle => ({ f: 0, t: `Story ${i}` })))
      f.requests.length = 0
      await load(f, { [CATEGORY_MODE_KEY]: "1" })
      await boot()
      expect(nav.getFilterEntries()).toEqual([""])
      expect(nav.cycleToken(1)).toBe("")
   })

   it("rotates through the branches, skipping ★ Saved, and under unread-only the fully read ones", async () => {
      await load(categorized(), { [CATEGORY_MODE_KEY]: "1" })
      await boot()
      s.setSaved(3, true)
      await refreshVia(data)
      expect(nav.cycleToken(1)).toBe("c:0") // from All, past ★ Saved
      nav.applyFilter(["c:0"])
      expect(nav.cycleToken(1)).toBe("c:1")
      nav.setUnreadOnly(true)
      expect(nav.laneCount("c:1")).toBe(0)
      expect(nav.cycleToken(1)).toBe("c:none") // c:1 is caught up
      expect(nav.cycleToken(-1)).toBe("")
   })
})

// The device's relevance threshold (D189): model.minTier, nav's,
// persisted as "0".."3"; 0 whatever is stored while the state has no profile.
// It rides the frozen view as the Show-read filter does: an ordered lane and
// a search send tier= while it is above 0, ★ Saved never, and a change of the
// effective threshold is an explicit entry.
describe("the relevance threshold (D189)", () => {
   // fixture()'s store, scored: tier id % 4 (0 skip … 3 must), 10 unscored.
   // At 2 the all lane shows 2, 3, 6, 7 and 11 (2 read): first unread 3.
   function tiered(profile = "I follow example things"): FakeServer {
      const f = fixture()
      f.setProfile(profile)
      for (const a of f.articles) a.tier = a.id === 10 ? null : a.id % 4
      return f
   }

   it("cycles 0 → 3 → 2 → 1 → 0 (D194), persists each step, and reads it back at boot", async () => {
      await load(tiered())
      await boot()
      expect([model.minTier(), nav.minTier()]).toEqual([0, 0])
      const seen: Array<[number, number, string | null]> = []
      for (let k = 0; k < 4; k++) {
         nav.cycleMinTier()
         seen.push([model.minTier(), nav.minTier(), localStorage.getItem("drr-min-tier")])
      }
      expect(seen).toEqual([
         [3, 3, "3"],
         [2, 2, "2"],
         [1, 1, "1"],
         [0, 0, "0"],
      ])
      await load(tiered(), { "drr-min-tier": "2" })
      expect(model.minTier()).toBe(2)
      await load(tiered(), { "drr-min-tier": "7" }) // no threshold: none
      expect(model.minTier()).toBe(0)
   })

   it("setMinTier ignores a non-integer and clamps an integer to 0..3", async () => {
      await load(tiered(), { "drr-min-tier": "2" })
      await boot()
      for (const t of [Number.NaN, 2.5, Infinity, -Infinity]) nav.setMinTier(t)
      expect([model.minTier(), localStorage.getItem("drr-min-tier")]).toEqual([2, "2"])
      nav.setMinTier(7)
      expect([model.minTier(), localStorage.getItem("drr-min-tier")]).toEqual([3, "3"])
      nav.setMinTier(-1)
      expect([model.minTier(), localStorage.getItem("drr-min-tier")]).toEqual([0, "0"])
   })

   it("with no profile the threshold is 0 whatever is stored, and no request carries one", async () => {
      await load(tiered(""), { "drr-min-tier": "2" })
      await boot()
      expect([model.minTier(), nav.minTier()]).toEqual([2, 0])
      await nav.listAnchor()
      expect(lists()).toEqual([LIST("lane=all&unread=0&at=first_unread")])
   })

   it("a change is an explicit entry: the lane opens again with tier=, and the view keeps its threshold", async () => {
      await load(tiered())
      await boot()
      await nav.listAnchor()
      const epoch = model.laneEpoch()
      nav.setMinTier(2)
      expect(model.laneEpoch()).toBe(epoch + 1)
      await expect(nav.listAnchor()).resolves.toBe(3)
      expect(lists().at(-1)).toBe(LIST("lane=all&unread=0&tier=2&at=first_unread"))
      expect(nav.view().tier).toBe(2)
      expect(nav.view().landing()).toBe(3)
      nav.setMinTier(2) // the same threshold: no entry
      expect(model.laneEpoch()).toBe(epoch + 1)
   })

   it("★ Saved never sends it; a search does", async () => {
      const f = tiered()
      f.setSaved(5, true)
      f.requests.length = 0
      await load(f, { "drr-min-tier": "2" })
      await boot()
      await nav.switchFilter(nav.SAVED_TOKEN)
      expect(lists()).toEqual([LIST("lane=saved")])
      expect(nav.view().tier).toBe(0)
      nav.applyFilter(["q:story"])
      await nav.listAnchor()
      expect(lists().at(-1)).toBe(LIST("lane=search&q=story&unread=0&tier=2&at=newest"))
   })

   it("a profile that appears or goes moves the effective threshold: the lane opens again", async () => {
      await load(tiered(""), { "drr-min-tier": "2" })
      await boot()
      await nav.listAnchor()
      const epoch = model.laneEpoch()
      s.setProfile("I follow example things") // moves gen, so the poll adopts the new rprof
      await refreshVia(data)
      expect([data.db.rprof, nav.minTier(), model.laneEpoch()]).toEqual([true, 2, epoch + 1])
      await expect(nav.listAnchor()).resolves.toBe(3)
      expect(lists().at(-1)).toBe(LIST("lane=all&unread=0&tier=2&at=first_unread"))
      s.setProfile("") // it goes: the stored 2 stays, the effective threshold is 0
      await refreshVia(data)
      expect([data.db.rprof, nav.minTier(), model.minTier(), model.laneEpoch()]).toEqual([false, 0, 2, epoch + 2])
      await expect(nav.listAnchor()).resolves.toBe(3)
      expect(lists().at(-1)).toBe(LIST("lane=all&unread=0&at=first_unread"))
      expect(nav.view().tier).toBe(0)
   })

   // A lane under a threshold gains and loses members below its top whenever
   // a sort writes a tier (a backlog scored over several calls, a profile
   // edit's re-score, a retried miss), which the server signals by moving
   // tgen; at 0 no tier write changes a lane, so it pages newer as ever.
   it("a tier written below a thresholded lane's top reopens it (tgen); the reopened view keeps the new tgen", async () => {
      await load(tiered(), { "drr-min-tier": "2" })
      await boot()
      await nav.switchFilter("2") // Mid: 2, 5, 8, 11 at tiers 2, 1, 0, 3
      const v = nav.view()
      expect(v.rows(11, "down", 5)).toEqual([2])
      const [tgen, cgen] = [data.tierGen(), data.categoryGen()]
      s.sort([{ id: 5, cats: [], tier: 3 }]) // maybe to must, below the lane's top
      await expect(refreshVia(data)).resolves.toBe("replaced")
      expect([data.tierGen(), data.categoryGen()]).toEqual([tgen + 1, cgen])
      s.requests.length = 0
      nav.onStoreRefreshed()
      await vi.waitFor(() => expect(nav.view()).not.toBe(v))
      expect(lists()).toEqual([LIST("lane=f%3A2&unread=0&tier=2&at=first_unread")]) // no newer page
      expect(nav.view().rows(11, "down", 5)).toEqual([5, 2])
      expect(model.laneTokens()).toEqual(["2"])
      const w = nav.view()
      s.commit([{ f: 2, t: "Story 14", tier: 3 }]) // a fetch: gen alone moves
      await refreshVia(data)
      s.requests.length = 0
      nav.onStoreRefreshed()
      expect(lists()).toEqual([LIST("lane=f%3A2&unread=0&tier=2&after=11")])
      await vi.waitFor(() => expect(w.isMember(14)).toBe(true))
      expect(nav.view()).toBe(w)
   })

   it("with no threshold a tier write pages newer and opens no new view", async () => {
      await load(tiered())
      await boot()
      await nav.switchFilter("2")
      const v = nav.view()
      s.sort([{ id: 5, cats: [], tier: 3 }])
      await refreshVia(data)
      s.requests.length = 0
      nav.onStoreRefreshed()
      expect(lists()).toEqual([LIST("lane=f%3A2&unread=0&after=11")])
      expect(nav.view()).toBe(v)
   })

   it("the boot landing asks with the stored threshold, which the first route consumes", async () => {
      localStorage.setItem("drr-instance", "inst-1")
      await load(tiered(), { "drr-min-tier": "2", "drr-instance": "inst-1" })
      stop = outbox.init()
      await data.init(nav.bootLanding("!1"))
      nav.applyFilter(["1"])
      await expect(nav.listAnchor()).resolves.toBe(7)
      data.bootDone()
      expect(urls()).toEqual(["GET /api/state", LIST("lane=f%3A1&unread=0&tier=2&at=first_unread")])
   })

   // Feed 0 holds 3 (must), 6 (read) and 9 (maybe) unread: its badge at 2 is 2.
   it("a mark and a lane mark's undo carry the cards' tiers: the badges move at once, offline too", async () => {
      await load(tiered(), { "drr-min-tier": "2" })
      const rs = await import("./readstate")
      await boot()
      await nav.listAnchor()
      nav.noteShown(11)
      const h = nav.markLaneRead()!
      await outbox.flush()
      expect([rs.feedUnread(0), rs.feedUnread(1), rs.feedUnread(2)]).toEqual([0, 0, 0])
      vi.spyOn(navigator, "onLine", "get").mockReturnValue(false)
      h.undo() // 3, 6, 7 and 11 queued unread, with their tiers
      expect([rs.feedUnread(0), rs.feedUnread(1), rs.feedUnread(2)]).toEqual([2, 1, 1])
      nav.markRead(3, true) // must, read again
      expect(rs.feedUnread(0)).toBe(1) // 6
      model.minTier.set(0)
      expect(rs.feedUnread(0)).toBe(2) // 6, and 9, which the threshold hid
   })

   it("mark all read sends the view's threshold, flips only the cards it shows, and covers no hidden article's mark", async () => {
      await load(tiered(), { "drr-min-tier": "2" })
      await boot()
      await nav.listAnchor()
      nav.markRead(9, true) // tier 1: hidden at 2, queued before the lane mark
      nav.noteShown(11)
      const h = nav.markLaneRead()!
      expect(h.flipped).toBe(4) // 3, 6, 7, 11
      expect(outbox.pendingRead().has(9)).toBe(true) // not the lane op's: it is sent on its own
      await outbox.flush()
      const lane = s.requests.find((r) => r.url.startsWith("/api/read/lane"))
      expect(lane?.body).toEqual({ lane: "all", upto: 11, tier: 2 })
      const read = (id: number) => s.articles.find((a) => a.id === id)!.read
      expect([3, 6, 7, 11, 9].map(read)).toEqual([true, true, true, true, true])
      expect([5, 8, 10].map(read)).toEqual([false, false, false]) // hidden: still unread
   })
})

describe("keys, labels and cycling", () => {
   it("lists the picker's lanes: all, ★ Saved once anything is saved, tags, untagged feeds", async () => {
      await boot()
      expect(nav.getFilterEntries()).toEqual(["", "news", "4", "2"]) // feeds with articles; titles sort Done < Mid
      s.setSaved(3, true)
      await refreshVia(data)
      expect(nav.getFilterEntries()).toEqual(["", nav.SAVED_TOKEN, "news", "4", "2"])
   })

   it("labels every key shape, never a raw id or token", async () => {
      await boot()
      expect(nav.filterLabel("")).toBe("All")
      expect(nav.filterLabel(nav.SAVED_TOKEN)).toBe("★ Saved")
      expect(nav.filterLabel("q:story")).toBe("Search: story")
      expect(nav.filterLabel("q:")).toBe("Search")
      expect(nav.filterLabel("1")).toBe("Alpha")
      expect(nav.filterLabel("9")).toBe("[DELETED]")
      expect(nav.filterLabel("news")).toBe("news")
      expect(nav.filterLabel("w:apple")).toBe("apple")
      expect([nav.isWatchKey("w:apple"), nav.isWatchKey("w:pear"), nav.isWatchKey("apple")]).toEqual([
         true,
         false,
         false,
      ])
   })

   it("keys and suffixes name the active tokens", async () => {
      await boot()
      nav.applyFilter(["q:c++", "news"])
      expect(nav.filterKey()).toBe("q:c++ news")
      expect(nav.getCurrentFilterKey()).toBe("")
      expect(nav.tokensSuffix()).toBe("!q%3Ac%2B%2B+news")
      nav.applyFilter(["w:apple"])
      // A watch rule's lane is an ordered lane (RDR-22).
      expect([nav.getCurrentFilterKey(), nav.laneToken(), nav.isOrderedLane()]).toEqual(["w:apple", "w:apple", true])
   })

   it("cycles from a tagged feed's tag, skips ★ Saved, and under unread-only skips lanes with no unread badge", async () => {
      await boot()
      s.setSaved(3, true)
      await refreshVia(data)
      nav.applyFilter(["1"])
      expect(nav.cycleOriginKey()).toBe("news")
      expect(nav.cycleToken(1)).toBe("4")
      expect(nav.cycleToken(-1)).toBe("")
      nav.setUnreadOnly(true)
      expect(nav.cycleToken(1)).toBe("2") // 4 is caught up
      await expect(nav.cycleFilter(1)).resolves.toMatchObject({ placeholder: true, has_right: true })
      expect(model.laneTokens()).toEqual(["2"])
      expect(nav.view().landing()).toBe(5) // feed 2's first unread, what Next opens
   })

   it("peekLane answers what cycleToken lands on, null when only the origin qualifies; laneCount reads the badges", async () => {
      await boot()
      nav.applyFilter(["1"])
      for (const dir of [1, -1] as const) expect(nav.peekLane(dir)).toBe(nav.cycleToken(dir))
      nav.setUnreadOnly(true)
      expect(nav.peekLane(1)).toBe(nav.cycleToken(1))
      expect([nav.laneCount(""), nav.laneCount("2"), nav.laneCount("news"), nav.laneCount(nav.SAVED_TOKEN)]).toEqual([
         nav.allUnread(),
         nav.feedUnread(2),
         nav.tagUnread("news"),
         null,
      ])
      expect(nav.laneCount("q:story")).toBeNull()
      expect(nav.laneCount("w:apple")).toBe(nav.watchUnread("apple"))
   })

   it("laneCount answers a category key from the category badges, c:none included (D136)", async () => {
      await load(categorized())
      await boot()
      expect([nav.laneCount("c:0"), nav.laneCount("c:1"), nav.laneCount("c:none")]).toEqual([2, 0, 1])
      expect([nav.categoryUnread(0), nav.categoryUnread(-1)]).toEqual([2, 1])
      expect(nav.laneCount("c:9")).toBe(nav.tagUnread("c:9")) // a deleted branch is no category key
      expect([nav.filterLabel("c:1"), nav.filterLabel("c:none")]).toEqual(["offers › home", "No category"])
   })

   it("with a single cyclable lane peekLane is null while cycleToken answers the origin", async () => {
      s.markLane("all", 1e9) // everything read: under unread-only only [ALL] keeps a badge
      await boot()
      nav.setUnreadOnly(true)
      expect([nav.peekLane(1), nav.peekLane(-1)]).toEqual([null, null])
      expect(nav.cycleToken(1)).toBe("")
   })

   it("from an origin the rotation does not list, [ALL] alone cyclable is still a step", async () => {
      s.markLane("all", 1e9)
      await boot()
      nav.setUnreadOnly(true)
      for (const tokens of [["w:apple"], ["q:story"]]) {
         nav.applyFilter(tokens)
         expect(nav.getFilterEntries()).not.toContain(nav.cycleOriginKey())
         for (const dir of [1, -1] as const) {
            expect(nav.peekLane(dir)).toBe("")
            expect(nav.peekLane(dir)).toBe(nav.cycleToken(dir))
         }
      }
   })

   // An empty store lists [ALL] alone, and onCycle gives up there; peekLane
   // must not offer the lane capsule an [ALL] the step never takes, or the
   // swipe previews it, appears to commit and snaps back without its spring.
   it("with nothing but [ALL] listed peekLane is null even from an unlisted origin", async () => {
      await load(new FakeServer().rule("apple"))
      await boot()
      expect(nav.getFilterEntries()).toEqual([""])
      for (const tokens of [["w:apple"], ["q:story"], []]) {
         nav.applyFilter(tokens)
         expect([nav.peekLane(1), nav.peekLane(-1)], tokens.join(" ")).toEqual([null, null])
         expect(nav.cycleToken(1)).toBe("")
         expect(nav.cycleToken(-1)).toBe("")
      }
   })

   // A scoped search (the query plus a feed or tag) has the key "" like
   // [ALL], but it is not [ALL]: it steps from [ALL]'s slot as any unlisted
   // origin does, so the swipe and W/S agree — [ALL] included when nothing
   // else is cyclable. The plain [ALL] lane is unchanged.
   it("a scoped search steps like an unlisted origin, and peekLane answers what cycleToken lands on", async () => {
      await boot()
      nav.applyFilter(["q:story", "news"])
      expect([nav.getCurrentFilterKey(), nav.isFilterActive()]).toEqual(["", true])
      expect([nav.peekLane(1), nav.peekLane(-1)]).toEqual(["news", "2"])
      for (const dir of [1, -1] as const) expect(nav.peekLane(dir)).toBe(nav.cycleToken(dir))
      nav.applyFilter([])
      expect([nav.peekLane(1), nav.peekLane(-1)]).toEqual(["news", "2"])
      for (const dir of [1, -1] as const) expect(nav.peekLane(dir)).toBe(nav.cycleToken(dir))
   })

   it("a scoped search with [ALL] alone cyclable steps to [ALL]; [ALL] itself stays put", async () => {
      s.markLane("all", 1e9) // everything read: under unread-only only [ALL] keeps a badge
      await boot()
      nav.setUnreadOnly(true)
      nav.applyFilter(["q:story", "news"])
      for (const dir of [1, -1] as const) {
         expect(nav.peekLane(dir)).toBe("")
         expect(nav.peekLane(dir)).toBe(nav.cycleToken(dir))
      }
      nav.applyFilter([])
      expect([nav.peekLane(1), nav.peekLane(-1)]).toEqual([null, null])
      expect(nav.cycleToken(1)).toBe("")
   })
})

describe("the badge accessors and the pager's neighbours (§7.8)", () => {
   it("the badges read the state: feed, tag, rule and all", async () => {
      await boot()
      expect([nav.feedUnread(2), nav.tagUnread("news"), nav.watchUnread("apple"), nav.allUnread()]).toEqual([
         3, 5, 2, 8,
      ])
   })

   it("the pager's neighbours walk the view in reading order", async () => {
      await boot()
      nav.applyFilter(["1"]) // 1, 4, 7, 10
      await expect(nav.neighborNewer(7)).resolves.toBe(10)
      await expect(nav.neighborOlder(7)).resolves.toBe(4)
      await expect(nav.neighborNewer(10)).resolves.toBe(-1)
   })

   it("the pager's neighbours of an id the view does not list follow id order; one no row has falls back", async () => {
      await boot()
      nav.applyFilter(["1"]) // 1, 4, 7, 10
      await expect(nav.neighborOlder(99)).resolves.toBe(-1) // no row: nothing behind it…
      await expect(nav.neighborNewer(99)).resolves.toBe(7) // …and the lane's landing ahead
      // 2 is feed 2's: its at-card places it between 1 and 4 (spec §4.2) — not
      // at the lane's landing, 7.
      await expect(nav.neighborNewer(2)).resolves.toBe(4)
      await expect(nav.neighborOlder(2)).resolves.toBe(1)
   })
})

describe("boot (§4.4)", () => {
   it("bootLanding asks for the hash's list and article; the first route consumes both: zero extra requests", async () => {
      localStorage.setItem("drr-instance", "inst-1")
      stop = outbox.init()
      await data.init(nav.bootLanding("6!news"))
      expect(urls()).toEqual(["GET /api/state", LIST("lane=t%3Anews&unread=0&at=6"), ART(6)])
      await nav.fromHash("6!news")
      data.bootDone()
      expect(lists()).toEqual([LIST("lane=t%3Anews&unread=0&at=6")]) // sent once, at boot
      expect(urls().filter((u) => u === ART(6) || u === "GET /api/state")).toHaveLength(2)
      expect(nav.currentChron()).toBe(6)
   })

   it("a list hash: the anchor consumes the first_unread list boot sent after the drain", async () => {
      localStorage.setItem("drr-instance", "inst-1")
      stop = outbox.init()
      await data.init(nav.bootLanding("!1"))
      nav.applyFilter(["1"]) // app's route() list path
      await expect(nav.listAnchor()).resolves.toBe(7)
      data.bootDone()
      expect(urls()).toEqual(["GET /api/state", LIST("lane=f%3A1&unread=0&at=first_unread")])
   })

   it("spells each hash's request: ★ Saved, a query with its scope, unread-only; a short query and a foreign pos ask nothing", () => {
      expect(nav.bootLanding("!~saved")).toEqual({ list: { saved: true } })
      const q = (at: "newest" | number) => ({
         lane: "search",
         search: { q: "story", scope: "t:news" },
         unread: false,
         cursor: { at },
      })
      expect(nav.bootLanding("!q:story+news")).toEqual({ list: q("newest") })
      expect(nav.bootLanding("3!q:story+news")).toEqual({ article: 3, list: q(3) }) // hashView opens it at its pos
      expect(nav.bootLanding("!q:st")).toEqual({})
      expect(nav.bootLanding("!q:" + "é".repeat(513))).toEqual({}) // 1,026 UTF-8 bytes: D57 would answer 400
      expect(nav.bootLanding("0!7")).toEqual({ article: 0, list: { lane: "f:7", unread: false, cursor: { at: 0 } } })
      nav.setUnreadOnly(true)
      const l = nav.bootLanding("-5!gone")
      expect(l.article).toBe(undefined)
      expect(l.list).toEqual({ lane: "t:gone", unread: true, cursor: { at: "first_unread" } }) // known() is true at boot
      expect(l.listAfter).toBeInstanceOf(Promise)
   })

   it("a search hash: the route consumes the page boot sent, at=newest or at its pos (D88)", async () => {
      localStorage.setItem("drr-instance", "inst-1")
      stop = outbox.init()
      await data.init(nav.bootLanding("!q:story"))
      nav.applyFilter(["q:story"]) // app's route() list path
      await expect(nav.listAnchor()).resolves.toBe(13)
      data.bootDone()
      expect(lists()).toEqual([LIST("lane=search&q=story&unread=0&at=newest")])
      stop()
      await load()
      localStorage.setItem("drr-instance", "inst-1")
      stop = outbox.init()
      await data.init(nav.bootLanding("5!q:story"))
      await nav.fromHash("5!q:story")
      data.bootDone()
      expect(lists()).toEqual([LIST("lane=search&q=story&unread=0&at=5")])
      expect(nav.currentChron()).toBe(5)
   })

   it("a boot article that answered 410 is not asked for again: the route lands on the placeholder", async () => {
      s.delete([10])
      localStorage.setItem("drr-instance", "inst-1")
      stop = outbox.init()
      await data.init(nav.bootLanding("10!1"))
      await expect(nav.fromHash("10!1")).resolves.toMatchObject({ placeholder: true, has_right: true })
      data.bootDone()
      expect(urls()).toEqual([
         "GET /api/state",
         LIST("lane=f%3A1&unread=0&at=10"),
         ART(10),
         LIST("lane=f%3A1&unread=0&at=first_unread"),
         ART(7), // the placeholder's prefetch of the landing
      ])
      expect(nav.currentChron()).toBe(-1)
      expect(nav.view().landing()).toBe(7)
   })
})

describe("gone articles (§7.6)", () => {
   it("a 410 on a card the view holds lands as its tombstone, which the chrome never asks for again", async () => {
      await boot()
      nav.applyFilter(["1"])
      await nav.listAnchor() // the view holds 1, 4, 7, 10
      const w = s.articles.find((x) => x.id === 10)!.w
      s.delete([10]) // expired after the page was fetched
      await nav.goTo(7)
      const r = await nav.right()
      expect(r.article).toEqual({ f: 1, a: w, t: "Story 10", c: undefined })
      expect(nav.currentChron()).toBe(10)
      s.requests.length = 0
      expect(nav.chromeOf()).toEqual({ has_left: true, has_right: false, right_count: 0 })
      expect(urls()).toEqual([]) // the chrome reads no article: a 410 is not fetched on each re-derivation
   })
})

describe("★ Saved follows its set (spec §5.3)", () => {
   it("a save made while ★ Saved is shown, of an article it holds no card for, refetches the saved list", async () => {
      await boot()
      s.setSaved(9, true)
      await refreshVia(data)
      await nav.switchFilter(nav.SAVED_TOKEN)
      s.requests.length = 0
      nav.toggleSaved(3)
      await vi.waitFor(() => expect(urls()).toEqual([LIST("lane=saved")]))
   })

   // refresh.ts adopts a new gen and reconciles in one batch (D122), so
   // onStoreRefreshed reads the set before saved.ts republishes it; the set's
   // own follower runs the refetch rule once the batch closes.
   it("a new gen carrying another device's save, adopted in refresh's batch, refetches the saved list", async () => {
      await boot()
      await nav.switchFilter(nav.SAVED_TOKEN)
      s.requests.length = 0
      s.setSaved(9, true)
      s.commit([{ f: 2 }])
      const polled = await data.fetchState()
      const { batch } = await import("./signals") // the same module instance as nav's, after resetModules
      batch(() => {
         expect(data.adoptState(polled)).toBe("replaced")
         nav.onStoreRefreshed()
      })
      expect(model.saved()).toEqual([9])
      await vi.waitFor(() => expect(lists()).toEqual([LIST("lane=saved")]))
   })

   it("a star toggle in an ordered lane pages nothing", async () => {
      await boot()
      await nav.switchFilter("1")
      s.requests.length = 0
      nav.toggleSaved(7)
      await outbox.flush()
      expect(lists()).toEqual([])
   })
})

// One rule for the marks: an article is marked read the moment its body is
// shown, whatever landing showed it; a lane entry shows the not-started
// placeholder and marks nothing. The fixture: feed 1 holds 1, 4, 7, 10 with 1
// and 4 read, so its backlog is 2 and its landing 7; the unscoped lane's
// landing is 3.
describe("shown means read (spec 2026-10-19)", () => {
   const queued = (): number[] => [...outbox.pendingRead().keys()].sort((a, b) => a - b)

   it("every landing that shows a body marks it, and only it", async () => {
      await boot()
      await nav.fromHash("9") // a restored #pos
      expect(queued()).toEqual([9])
      await nav.goTo(11) // a list row
      await nav.left() // → 10
      await nav.goToArticle(6) // the player's jump-back
      expect(queued()).toEqual([6, 9, 10, 11])
      expect(nav.isRead(6)).toBe(true)
      expect(nav.feedUnread(0)).toBe(1) // feed 0 held 3, 6 and 9 unread: the badge moved with the marks
   })

   it("a pick lands on the placeholder: cursor −1, Next armed with the backlog, nothing marked", async () => {
      await boot()
      const o = await nav.switchFilter("1")
      expect(o.placeholder).toBe(true)
      expect([o.has_left, o.has_right, o.right_count]).toEqual([false, true, 2])
      expect(nav.currentChron()).toBe(-1)
      expect(hashes.at(-1)).toBe("push #!1") // the lane's list hash: a reload lands on the list
      expect(queued()).toEqual([])
      expect(nav.isRead(7)).toBe(false)
      await nav.right() // the first unread, shown: marked
      expect(nav.currentChron()).toBe(7)
      expect(queued()).toEqual([7])
      expect(nav.feedUnread(1)).toBe(1)
   })

   it("the placeholder prefetches the landing's body once; the first step sends no article request", async () => {
      await boot()
      await nav.switchFilter("1")
      expect(urls().filter((u) => u === ART(7))).toHaveLength(1)
      expect(pf.calls).not.toContain("schedule 7") // the body, not its media
      await nav.right()
      expect(urls().filter((u) => u === ART(7))).toHaveLength(1)
      expect(nav.currentChron()).toBe(7)
   })

   it("reenterLane and a hash with no pos land on the placeholder", async () => {
      await boot()
      await expect(nav.fromHash("!1")).resolves.toMatchObject({ placeholder: true, has_right: true, right_count: 2 })
      expect(nav.currentChron()).toBe(-1)
      expect(hashes.at(-1)).toBe("replace #!1")
      expect(queued()).toEqual([])
      await nav.right() // on 7, marked
      await expect(nav.reenterLane()).resolves.toMatchObject({ placeholder: true, has_right: true, right_count: 1 })
      expect(nav.currentChron()).toBe(-1)
      expect(nav.view().landing()).toBe(10) // the re-entry drained the mark of 7 first
   })

   it("a hash the lane cannot hold, a goTo no row has, and goToArticle's fallback land on the placeholder", async () => {
      await boot()
      await expect(nav.fromHash("99")).resolves.toMatchObject({ placeholder: true, has_right: true, right_count: 8 })
      expect(nav.currentChron()).toBe(-1)
      await nav.switchFilter("")
      await expect(nav.goTo(99)).resolves.toMatchObject({ placeholder: true, has_right: true, right_count: 8 })
      expect(nav.currentChron()).toBe(-1)
      await expect(nav.goToArticle(99)).resolves.toMatchObject({ placeholder: true, has_right: true, right_count: 8 })
      expect(nav.currentChron()).toBe(-1)
      expect(queued()).toEqual([])
      expect(urls()).not.toContain(ART(99))
   })

   it("a caught-up lane's placeholder has nothing ahead", async () => {
      nav.setUnreadOnly(true)
      await boot()
      nav.markRead(7, true)
      nav.markRead(10, true)
      const o = await nav.switchFilter("1") // the entry drains the two marks first (§5.3)
      expect(o).toMatchObject({ placeholder: true, has_left: false, has_right: false, right_count: 0 })
      expect(nav.view().landing()).toBe(-1)
      expect(nav.startBacklog()).toBe(null)
   })

   it("startBacklog is the placeholder's count, synchronously over the view; isMember the view's membership", async () => {
      await boot()
      expect(nav.startBacklog()).toBe(null) // no view is open yet
      expect(nav.isMember(7)).toBe(false)
      await nav.switchFilter("1")
      expect(nav.startBacklog()).toBe(2)
      expect([nav.isMember(7), nav.isMember(5), nav.isMember(-1)]).toEqual([true, false, false])
      await nav.switchFilter("4") // caught up, shown read: the landing is the newest card, read
      expect(nav.startBacklog()).toBe(0)
      nav.setUnreadOnly(true) // an explicit entry: no view until a command opens one
      expect(nav.startBacklog()).toBe(null)
      await nav.listAnchor() // an empty unread view: no landing
      expect(nav.startBacklog()).toBe(null)
   })

   it("a read target and a tombstone mark nothing", async () => {
      await boot()
      await nav.goTo(1) // read already
      expect(queued()).toEqual([])
      nav.applyFilter(["1"])
      await nav.listAnchor() // the view holds 1, 4, 7, 10
      s.delete([10])
      await nav.goTo(7)
      await nav.right() // onto a 410: its tombstone
      expect(nav.currentChron()).toBe(10)
      expect(queued()).toEqual([7])
   })

   it("`u` sticks until the article is shown again", async () => {
      await boot()
      await nav.fromHash("5")
      expect(queued()).toEqual([5])
      expect(nav.markCurrentUnread()).toBe(true)
      expect(nav.isRead(5)).toBe(false)
      await nav.left() // 4, read already
      expect(nav.isRead(5)).toBe(false)
      await nav.right() // back onto 5: shown again, read again, by design
      expect(nav.isRead(5)).toBe(true)
      expect(nav.markCurrentUnread()).toBe(true)
      await nav.goTo(9) // a landing later in the view no longer marks it (RDR-08 is gone)
      expect(nav.isRead(5)).toBe(false)
      expect(queued()).toEqual([5, 9]) // 5's queued mark is the unread one
      expect(outbox.pendingRead().get(5)?.read).toBe(false)
   })

   it("a superseded pick commits no placeholder for the lane it lost", async () => {
      await boot()
      const a = nav.switchFilter("1")
      const b = nav.switchFilter("2")
      await expect(a).rejects.toThrow(/lane changed/)
      await expect(b).resolves.toMatchObject({ placeholder: true })
      expect(nav.laneToken()).toBe("f:2")
      expect(nav.currentChron()).toBe(-1)
      expect(hashes).toEqual(["push #!2"])
      expect(urls()).not.toContain(ART(7)) // nothing of f:1 was prefetched either
   })

   it("a failed landing prefetch leaves the placeholder intact", async () => {
      await boot()
      s.failNext(/^GET \/api\/article\/7/, { status: 500, body: '{"error":"internal"}' })
      await expect(nav.switchFilter("1")).resolves.toMatchObject({ placeholder: true, has_right: true, right_count: 2 })
      expect(nav.currentChron()).toBe(-1)
      // A 410: the view holds 7, the server no longer does.
      s.delete([7])
      await expect(nav.fromHash("!1")).resolves.toMatchObject({ placeholder: true, has_right: true })
      await outbox.flush() // a turn for the prefetch to fail in
      expect(urls().filter((u) => u === ART(7))).toHaveLength(2)
      expect(nav.currentChron()).toBe(-1)
      await expect(nav.right()).resolves.toMatchObject({ article: { t: "Story 7", c: undefined } }) // its tombstone
      expect(queued()).toEqual([])
   })

   it("in ★ Saved a pick lands on the placeholder and opening a save marks it; a save with no card is marked with feed −1", async () => {
      await load(big(1005))
      await boot()
      for (let id = 0; id < 1005; id++) s.setSaved(id, true) // 1000..1004 lie past SAVED_CAP: no card
      await refreshVia(data)
      await expect(nav.switchFilter(nav.SAVED_TOKEN)).resolves.toMatchObject({ placeholder: true, has_right: true })
      expect(nav.currentChron()).toBe(-1)
      expect(queued()).toEqual([])
      await nav.goTo(1003) // a save with no card
      expect(queued()).toEqual([1003])
      expect(outbox.pendingRead().get(1003)?.feed).toBe(-1)
      await nav.goTo(6)
      expect(queued()).toEqual([6, 1003])
      expect(outbox.pendingRead().get(6)?.feed).toBe(0)
   })

   it("re-reading never queues and the mark shares the landing's flush", async () => {
      await boot()
      await nav.goTo(1) // read already
      expect(queued()).toEqual([])
      await nav.goTo(5)
      expect(queued()).toEqual([5])
      const { effect } = await import("./signals")
      const seen: Array<[number, number]> = []
      const halt = effect(() => void seen.push([model.cursor().chron, model.readRev()]))
      const flushes = seen.length
      const rev = model.readRev()
      await nav.right() // 6 is unread
      halt()
      expect(seen.length - flushes).toBe(1)
      expect(seen.at(-1)).toEqual([6, rev + 1])
   })
})

describe("the marks (§7.4)", () => {
   it("markRead flips one article both ways; markCurrentUnread acts on the article on screen only", async () => {
      await boot()
      await nav.switchFilter("")
      nav.markRead(5, true)
      expect(nav.isRead(5)).toBe(true)
      nav.markRead(1, false)
      expect(nav.isRead(1)).toBe(false)
      nav.markRead(0, true) // read already: nothing is recorded
      expect([...outbox.pendingRead().keys()]).toEqual([5, 1])
      nav.select(3, 0) // the list's selection: on screen without a landing
      expect(nav.markCurrentUnread()).toBe(true) // 3 is unread: nothing to record
      expect(nav.isRead(3)).toBe(false)
      nav.markRead(5, false)
      expect(nav.isRead(5)).toBe(false)
      await nav.switchFilter("4")
      nav.select(-1, -1)
      expect(nav.markCurrentUnread()).toBe(false)
   })

   it("markRead reads the article on screen again: the kicker's Keep unread released (D97 addendum 2)", async () => {
      await boot()
      await nav.fromHash("5") // the landing reads it
      expect(nav.isRead(5)).toBe(true)
      expect(nav.markCurrentUnread()).toBe(true) // kept unread
      expect(nav.isRead(5)).toBe(false)
      nav.markRead(nav.currentChron(), true) // …and read again, with no landing
      expect(nav.isRead(5)).toBe(true)
      expect(nav.currentChron()).toBe(5)
      expect(outbox.pendingRead().get(5)?.read).toBe(true)
      nav.markRead(nav.currentChron(), true) // read already: nothing new to record
      expect(nav.isRead(5)).toBe(true)
   })

   // Keep unread paints and presses from the flag of the article on screen,
   // whatever the active view holds (D97 follow-up): under split a query that
   // does not match it, or a Show-read flip, leaves it in the pane over a view
   // with no card for it, where nav.isRead answers unread.
   describe("isShownRead: the flag of the article on screen (D97 follow-up)", () => {
      it("is the active view's card while the view holds it", async () => {
         await boot()
         await nav.fromHash("5") // the landing reads it
         expect(nav.view().card(5)).toBeDefined()
         expect(nav.isShownRead(5)).toBe(true)
         expect(nav.isShownRead(3)).toBe(false) // an unread card of the view
         expect(nav.markCurrentUnread()).toBe(true)
         expect(nav.isShownRead(5)).toBe(false)
         nav.markRead(5, true)
         expect(nav.isShownRead(5)).toBe(true)
      })

      it("is the card cache's when the view holds none: a search that does not list it, a view not open yet", async () => {
         await boot()
         await nav.goTo(3) // all's view holds it; the landing reads it (feed 0)
         const badge = nav.feedUnread(0)
         nav.applyFilter(["q:cherry"]) // no match: the search never asks about 3
         await chromeUntil({ has_left: false, has_right: false, right_count: 0 })
         expect(nav.view().card(3)).toBeUndefined()
         expect(nav.isRead(3)).toBe(false) // the view's answer, with no card
         expect(nav.isShownRead(3)).toBe(true)
         // Keep unread pressed: the mark knows the cached card's feed, so the
         // badge moves with it…
         expect(nav.markCurrentUnread()).toBe(true)
         expect(nav.isShownRead(3)).toBe(false)
         expect(outbox.pendingRead().get(3)).toMatchObject({ read: false, feed: 0 })
         expect(nav.feedUnread(0)).toBe(badge + 1)
         // …and released.
         nav.markRead(3, true)
         expect(nav.isShownRead(3)).toBe(true)
         expect(nav.feedUnread(0)).toBe(badge)
         // A Show-read flip enters the lane afresh: no view until one opens.
         nav.setUnreadOnly(true)
         expect(nav.view().card(3)).toBeUndefined()
         expect(nav.isShownRead(3)).toBe(true)
      })

      it("with no card anywhere, is the overlay's flag, else read (D79)", async () => {
         await boot()
         expect(nav.view().card(7)).toBeUndefined() // nothing opened yet
         expect(nav.isShownRead(7)).toBe(true)
         nav.markRead(7, false) // recorded whatever its flag (feed −1)
         expect(outbox.pendingRead().get(7)).toMatchObject({ read: false, feed: -1 })
         expect(nav.isShownRead(7)).toBe(false)
         nav.markRead(7, true)
         expect(nav.isShownRead(7)).toBe(true)
      })
   })

   it("mark all read is offered on an ordered lane once a card was shown, never in ★ Saved or search", async () => {
      await boot()
      nav.applyFilter([])
      await nav.listAnchor()
      expect(nav.canMarkLaneRead()).toBe(false) // paged in, never shown
      expect(nav.markLaneRead()).toBe(null)
      nav.noteShown(9) // the list's top visible row
      expect(nav.canMarkLaneRead()).toBe(true)
      s.setSaved(3, true)
      await refreshVia(data)
      await nav.switchFilter(nav.SAVED_TOKEN)
      expect(nav.canMarkLaneRead()).toBe(false)
      nav.applyFilter(["q:story"])
      await nav.listAnchor()
      expect(nav.canMarkLaneRead()).toBe(false)
   })

   it("marks up to the newest card shown, never past it, and the undo restores the lane's rendering (D32, RDR-32)", async () => {
      await boot()
      nav.applyFilter([])
      await nav.listAnchor()
      nav.noteShown(9)
      const h = nav.markLaneRead()!
      expect(h.flipped).toBe(6) // 3 5 6 7 8 9
      expect(outbox.pendingLaneRecords().map((r) => r.op)).toEqual([{ lane: "all", upto: 9 }])
      expect([3, 5, 9].map(nav.isRead)).toEqual([true, true, true])
      expect([10, 11].map(nav.isRead)).toEqual([false, false]) // above the newest shown: arrivals stay unread
      expect(nav.view().isMember(3)).toBe(true) // the cards stay, rendered read
      h.undo()
      expect([3, 5, 9].map(nav.isRead)).toEqual([false, false, false])
      expect(outbox.pendingLaneRecords()).toEqual([])
   })

   it("covers what the lane holds: a feed lane takes its own queued marks and leaves another feed's", async () => {
      await boot()
      await nav.switchFilter("") // all holds both cards, so each mark carries its feed
      nav.markRead(4, false) // feed 1, queued
      nav.markRead(5, true) // feed 2, queued
      expect([...outbox.pendingRead()].map(([id, e]) => [id, e.feed])).toEqual([
         [4, 1],
         [5, 2],
      ])
      await nav.fromHash("1!1") // f:1, opened at a read pos: no drain sends the queue, and nothing is marked
      nav.noteShown(10) // the list's top visible row
      const h = nav.markLaneRead()!
      expect([...outbox.pendingRead().keys()]).toEqual([5])
      expect(outbox.pendingLaneRecords().map((r) => [r.op, [...r.covered.keys()]])).toEqual([
         [{ lane: "f:1", upto: 10 }, [4]],
      ])
      expect(h.flipped).toBe(3) // 4 (its queued unread), 7 and 10
   })

   // D167: a digest edition's action marks its window read in one op.
   it("markIdsRead flips the cards it knows at once and posts exactly the window's ids, read (D167)", async () => {
      await boot()
      await nav.switchFilter("") // all holds every card, so each flip carries its feed
      const badge = nav.feedUnread(0) // 3, 6 and 9
      const h = nav.markIdsRead([9, 3, 2, 40]) // 2 is read already; no card is 40
      expect(h.flipped).toBe(2)
      expect([3, 9, 2].map(nav.isRead)).toEqual([true, true, true])
      expect(nav.isRead(6)).toBe(false)
      expect(outbox.pendingLaneRecords().map((r) => r.op)).toEqual([{ ids: [2, 3, 9, 40] }])
      s.requests.length = 0
      await outbox.flush()
      expect(s.requests.filter((r) => r.method === "POST").map((r) => [r.url, r.body])).toEqual([
         ["/api/read?i=inst-1", { ids: [2, 3, 9, 40], read: true }],
      ])
      expect(nav.feedUnread(0)).toBe(badge - 2) // the answer's counts
      await expect(h.settled()).resolves.toBe(true)
      expect([3, 9].map(nav.isRead)).toEqual([true, true])
   })

   it("flips the resident cards of every range below the newest shown, a disjoint one included", async () => {
      await load(big(250))
      await boot()
      await nav.switchFilter("") // the range 0..99
      await nav.goTo(200) // a jump: a second range around 200
      const h = nav.markLaneRead()!
      expect([10, 99, 160, 200].map(nav.isRead)).toEqual([true, true, true, true])
      expect(nav.isRead(201)).toBe(false)
      expect(h.flipped).toBe(150) // the first range and the second's cards below 200; 200 was shown, so read already
   })
})

describe("prefetch after a landing (§6.7)", () => {
   it("warms the bodies about 3 ahead in the direction of travel, and the next one's media", async () => {
      await boot()
      await nav.switchFilter("") // the placeholder: only the landing, 3, is prefetched
      expect(urls().filter((u) => u.startsWith("GET /api/article/"))).toEqual([ART(3)])
      expect(pf.calls).not.toContain("schedule 4") // no media for a placeholder
      await nav.right() // on 3
      await vi.waitFor(() => expect(urls()).toEqual(expect.arrayContaining([ART(4), ART(5), ART(6)])))
      expect(urls()).not.toContain(ART(7))
      expect(pf.calls).toContain("schedule 4")
      s.requests.length = 0
      await nav.goTo(11)
      await nav.left() // travelling back from 11: 10, then 9 8 7 ahead
      await vi.waitFor(() => expect(urls()).toEqual(expect.arrayContaining([ART(9), ART(8), ART(7)])))
      expect(pf.calls.at(-1)).toBe("schedule 9")
   })

   it("a landing on a search's non-match warms Next's target: the newest match and on (operator decision 2026-10-20)", async () => {
      s.commit([{ f: 2, t: "Other" }]) // 14, which no story query matches
      await boot()
      nav.applyFilter(["q:story"])
      await nav.listAnchor()
      s.requests.length = 0
      pf.calls.length = 0
      await nav.goToArticle(14)
      await vi.waitFor(() => expect(urls()).toEqual(expect.arrayContaining([ART(13), ART(12), ART(11)])))
      expect(urls()).not.toContain(ART(10))
      expect(pf.calls.at(-1)).toBe("schedule 13")
   })
})

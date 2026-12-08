// digest-read over the real nav, readstate and outbox against the fake server
// (D167): a digest edition's action marks its window read in one
// POST /api/read, shows it done, and its Undo restores only what it changed.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import { UNDO_LOST } from "./readstate"
import { FakeServer, type NewArticle } from "./testkit/fake-server"

// prefetch.ts is the one DOM-touching module nav calls; nothing here lands.
vi.mock("./prefetch", () => ({
   prefetchTarget: () => undefined,
   releasePrefetch: () => {},
   abortPrefetch: () => {},
   schedulePrefetch: () => {},
}))

let s: FakeServer
let data: typeof import("./data")
let outbox: typeof import("./outbox")
let dr: typeof import("./digest-read")
let av: typeof import("./article-view")
let stop: () => void = () => {}
const showSnackbar = vi.fn<(text: string, action?: { label: string; run: () => void }) => void>()
const hideSnackbar = vi.fn()

// Feed 0, ids 0..5; 2 and 5 read. The edition is id 9 of no feed here: its
// action needs only its window.
function fixture(): FakeServer {
   const f = new FakeServer().feed(0, { title: "News" })
   f.commit(Array.from({ length: 6 }, (_, id): NewArticle => ({ f: 0, t: `Story ${id}`, read: id === 2 || id === 5 })))
   f.requests.length = 0
   return f
}

beforeEach(async () => {
   vi.resetModules()
   vi.clearAllMocks()
   localStorage.clear()
   document.body.innerHTML = ""
   s = fixture()
   vi.stubGlobal("fetch", s.fetch)
   data = await import("./data")
   outbox = await import("./outbox")
   dr = await import("./digest-read")
   av = await import("./article-view")
   dr.setup({ showSnackbar, hideSnackbar })
})

afterEach(() => {
   stop()
   stop = () => {}
   vi.unstubAllGlobals()
})

async function boot(): Promise<void> {
   stop = outbox.init()
   await data.init({})
   data.bootDone()
   s.requests.length = 0
}

const base = new URL("https://store.example/")
// The edition `id` with window `dw`, built and wired as reader.render does.
function mount(id: number, dw: number[]): HTMLButtonElement {
   const host = document.createElement("div")
   host.append(av.buildContent({ f: 0, a: 1, c: "<p>Today's stories</p>", dw }, base, { inert: false }))
   document.body.append(host)
   dr.wire(host, id, dw)
   return host.querySelector<HTMLButtonElement>(".srr-digest-read-btn")!
}
const posts = () => s.requests.filter((r) => r.method === "POST").map((r) => [r.url, r.body])
const readFlags = (ids: number[]) => ids.map((id) => s.articles.find((a) => a.id === id)?.read)
const offered = (btn: HTMLButtonElement) => [btn.textContent, btn.getAttribute("aria-disabled")]
const undo = () => showSnackbar.mock.calls.at(-1)![1]!.run()

describe("a digest edition's action (D167)", () => {
   it("posts exactly the window's ids, read, once: the button shows it done and a second press posts nothing", async () => {
      await boot()
      const btn = mount(9, [3, 0, 2])
      expect(offered(btn)).toEqual(["Mark the 3 articles of this digest read", null])
      btn.click()
      expect(offered(btn)).toEqual(["Marked the 3 articles of this digest read", "true"])
      expect(showSnackbar).toHaveBeenCalledWith("Marked as read", { label: "Undo", run: expect.any(Function) })
      btn.click()
      expect(outbox.pendingLaneRecords()).toHaveLength(1)
      await outbox.flush()
      expect(posts()).toEqual([["/api/read?i=inst-1", { ids: [0, 2, 3], read: true }]])
      expect(readFlags([0, 2, 3])).toEqual([true, true, true])
      btn.click()
      await outbox.flush()
      expect(posts()).toHaveLength(1)
      expect(showSnackbar).toHaveBeenCalledTimes(1)
   })

   it("Undo marks unread only what the action changed, never what was read before, and offers it again", async () => {
      await boot()
      const btn = mount(9, [0, 1, 2, 5])
      btn.click()
      await outbox.flush()
      expect(readFlags([0, 1, 2, 5])).toEqual([true, true, true, true])
      undo()
      expect(hideSnackbar).toHaveBeenCalledTimes(1)
      await vi.waitFor(() => expect(offered(btn)).toEqual(["Mark the 4 articles of this digest read", null]))
      await outbox.flush()
      expect(posts().at(-1)).toEqual(["/api/read?i=inst-1", { ids: [0, 1], read: false }])
      expect(readFlags([0, 1, 2, 5])).toEqual([false, false, true, true])
   })

   it("Undo before the op is sent cancels it: nothing is posted", async () => {
      await boot()
      const btn = mount(9, [0, 1])
      btn.click()
      undo()
      await vi.waitFor(() => expect(offered(btn)).toEqual(["Mark the 2 articles of this digest read", null]))
      await outbox.flush()
      expect(posts()).toEqual([])
      expect(readFlags([0, 1])).toEqual([false, false])
   })

   it("Undo while the op is in flight offers the action again only once the answer is undone", async () => {
      await boot()
      const held = s.hold(/^POST \/api\/read\?/)
      const btn = mount(9, [0, 1])
      btn.click()
      const done = outbox.flush()
      await vi.waitFor(() => expect(posts()).toHaveLength(1))
      undo()
      expect(offered(btn)[1]).toBe("true") // still done: the answer will be undone
      held.release()
      await done
      await vi.waitFor(() => expect(offered(btn)[1]).toBe(null))
      expect([...outbox.pendingRead().keys()]).toEqual([0, 1]) // the unread marks, queued
   })

   // D230: the first attempt's answer is lost after the
   // server applied it; the retry's answer names nothing, so the Undo can
   // restore nothing it is sure of, and says so.
   it("Undo after an attempt whose answer was lost says some articles may stay read (D230)", async () => {
      await boot()
      const held = s.hold(/^POST \/api\/read\?/)
      s.failNext(/^POST \/api\/read\?/, { network: true })
      const btn = mount(9, [0, 1])
      btn.click()
      const first = outbox.flush()
      await vi.waitFor(() => expect(posts()).toHaveLength(1))
      undo()
      s.markRead([0, 1], true) // the server applied the attempt whose answer is lost
      held.release()
      await first
      await outbox.flush()
      await vi.waitFor(() => expect(showSnackbar).toHaveBeenLastCalledWith(UNDO_LOST))
      expect(readFlags([0, 1])).toEqual([true, true])
      await vi.waitFor(() => expect(offered(btn)[1]).toBe(null))
   })

   it("an op the server refuses offers the action again", async () => {
      await boot()
      s.failNext(/^POST \/api\/read\?/, { status: 400 })
      const btn = mount(9, [0, 1])
      btn.click()
      await outbox.flush()
      await vi.waitFor(() => expect(offered(btn)).toEqual(["Mark the 2 articles of this digest read", null]))
      expect(readFlags([0, 1])).toEqual([false, false])
   })

   it("stays done for this edition across a rebuild and in the pager's preview; another edition is offered", async () => {
      await boot()
      mount(9, [0, 1]).click()
      expect(offered(mount(9, [0, 1]))[1]).toBe("true")
      const preview = document.createElement("div")
      preview.append(av.buildContent({ f: 0, a: 1, c: "<p>s</p>", dw: [0, 1] }, base, { inert: true }))
      dr.paint(preview, 9)
      expect(preview.querySelector(".srr-digest-read-btn")!.textContent).toBe(
         "Marked the 2 articles of this digest read",
      )
      expect(offered(mount(0, [3]))).toEqual(["Mark the 1 article of this digest read", null]) // id 0 is an edition too
   })

   it("an article without the action wires nothing", async () => {
      await boot()
      const host = document.createElement("div")
      host.append(av.buildContent({ f: 0, a: 1, c: "<p>plain</p>" }, base, { inert: false }))
      dr.wire(host, 4, undefined)
      expect(host.querySelector("button")).toBeNull()
   })
})

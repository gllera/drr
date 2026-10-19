// The admin hash grammar and its feed segment (spec §3.1): `#feeds/<id>` opens
// that feed's editor once the snapshot is in, flashes its row, is consumed (the
// hash is rewritten to `#feeds`) and is remembered as the lane the operator
// arrived from, which the header's "Reader" link carries back; `#feeds/new`
// opens the add modal; an id the snapshot does not hold banners.

import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest"
import { boot, parseAdminHash, state, wireTabRouter } from "./store"
import type { FeedListView, OverviewView } from "./types"
import "./feeds" // side effect: registers renderers.feeds and the feed-modal hooks

const feed = (over: Partial<FeedListView>): FeedListView => ({
   id: 1,
   title: "News",
   url: "https://news.example/feed",
   fail_streak: 0,
   last_ok: 0,
   last_new: 0,
   total: 0,
   saved: 0,
   ...over,
})

const SNAPSHOT: OverviewView = {
   feeds: [feed({ id: 1 }), feed({ id: 3, title: "Three", url: "https://three.example/feed" })],
   tags: [],
   recipes: { default: {} },
   gen: 4,
   last_id: 11,
   fetched_at: 0,
   total: 0,
   dedup_days: 30,
   version: "test",
}

type FetchLike = (input: string, init?: RequestInit) => Promise<{ ok: boolean; text: () => Promise<string> }>

// stubFetch answers every request with the snapshot; `gate` holds the answer
// until the test releases it, so a hash can arrive before the snapshot does.
function stubFetch(gate: Promise<void> = Promise.resolve()) {
   const f = vi.fn<FetchLike>(async () => {
      await gate
      return { ok: true, text: async () => JSON.stringify(SNAPSHOT) }
   })
   vi.stubGlobal("fetch", f)
   return f
}

const dialog = (): HTMLDialogElement | null => document.querySelector<HTMLDialogElement>("#feedModal")
const urlInput = (): HTMLInputElement | null => document.querySelector<HTMLInputElement>("#f_url")
const readerLink = (): HTMLAnchorElement => document.querySelector<HTMLAnchorElement>("a.to-reader")!
const showModal = vi.fn(function (this: HTMLDialogElement) {
   this.open = true
})

beforeAll(() => {
   // jsdom 29 implements <dialog> but neither showModal nor close; the shim
   // counts the opens so a test can pin "once".
   const proto = HTMLDialogElement.prototype as unknown as Record<string, unknown>
   proto.showModal = showModal
   proto.close ??= function (this: HTMLDialogElement) {
      this.open = false
   }
   document.body.innerHTML = `
      <header>
         <div class="ident"><span class="ver" id="ver"></span></div>
         <nav id="tabs">
            <button data-tab="feeds" class="active">Feeds</button>
            <button data-tab="recipes">Recipes</button>
            <button data-tab="tools">Tools</button>
            <a class="to-reader" href="./">Reader</a>
         </nav>
      </header>
      <div id="banner" hidden></div>
      <main>
         <section id="feeds" class="tab active"></section>
         <section id="recipes" class="tab"></section>
         <section id="tools" class="tab"></section>
      </main>`
   wireTabRouter()
})

beforeEach(() => {
   showModal.mockClear()
   dialog()?.close()
   state.arrivedFrom = null
   state.currentTab = "feeds"
   history.replaceState(null, "", "#")
   stubFetch()
})

afterEach(() => {
   vi.unstubAllGlobals()
   vi.useRealTimers()
})

describe("parseAdminHash", () => {
   it("parses the feed segment", () => {
      expect(parseAdminHash("#feeds/3")).toEqual({ tab: "feeds", feed: 3 })
      expect(parseAdminHash("#feeds/0")).toEqual({ tab: "feeds", feed: 0 }) // id 0 is a feed (D5, D42)
      expect(parseAdminHash("#feeds/new")).toEqual({ tab: "feeds", feed: "new" })
      expect(parseAdminHash("#feeds")).toEqual({ tab: "feeds" })
      expect(parseAdminHash("#tools")).toEqual({ tab: "tools" })
      expect(parseAdminHash("")).toEqual({ tab: "feeds" })
      expect(parseAdminHash("#bogus")).toEqual({ tab: "feeds" })
   })

   it("ignores a segment that is neither an id nor new, and any segment off the Feeds tab", () => {
      expect(parseAdminHash("#feeds/abc")).toEqual({ tab: "feeds" })
      expect(parseAdminHash("#feeds/-1")).toEqual({ tab: "feeds" })
      expect(parseAdminHash("#tools/3")).toEqual({ tab: "tools" })
   })
})

describe("the feed segment on boot", () => {
   it("#feeds/3 opens feed 3's editor after the snapshot, flashes its row, rewrites the hash to #feeds and remembers 3", async () => {
      history.replaceState(null, "", "#feeds/3")
      await boot()
      expect(dialog()?.open).toBe(true)
      expect(urlInput()?.value).toBe("https://three.example/feed")
      expect(showModal).toHaveBeenCalledTimes(1)
      expect(location.hash).toBe("#feeds")
      expect(state.arrivedFrom).toBe(3)
      expect(document.querySelector('#feeds tr[data-id="3"]')?.classList.contains("row-flash")).toBe(true)
      expect(document.querySelector('#feeds tr[data-id="1"]')?.classList.contains("row-flash")).toBe(false)
   })

   it("waits for the snapshot and opens the modal once", async () => {
      let release!: () => void
      const gate = new Promise<void>((r) => (release = r))
      stubFetch(gate)
      history.replaceState(null, "", "#feeds/3")
      const booted = boot()
      await Promise.resolve()
      expect(showModal).not.toHaveBeenCalled()
      release()
      await booted
      expect(dialog()?.open).toBe(true)
      expect(showModal).toHaveBeenCalledTimes(1)
   })

   it("a tab click after arrival does not reopen the modal", async () => {
      history.replaceState(null, "", "#feeds/3")
      await boot()
      dialog()!.close()
      document.querySelector<HTMLButtonElement>('#tabs button[data-tab="feeds"]')!.click()
      expect(dialog()?.open).toBe(false)
      expect(showModal).toHaveBeenCalledTimes(1)
      expect(location.hash).toBe("#feeds")
   })

   it("#feeds/new opens the add modal", async () => {
      history.replaceState(null, "", "#feeds/new")
      await boot()
      expect(dialog()?.open).toBe(true)
      expect(urlInput()?.value).toBe("")
      expect(document.querySelector<HTMLInputElement>("#f_title")?.placeholder).toBe("auto-filled from the feed")
      expect(location.hash).toBe("#feeds")
      expect(state.arrivedFrom).toBeNull()
   })

   it("an unknown id banners 'No feed with id 99' and opens the Feeds tab", async () => {
      history.replaceState(null, "", "#feeds/99")
      await boot()
      const banner = document.getElementById("banner")!
      expect(banner.hidden).toBe(false)
      expect(banner.textContent).toBe("No feed with id 99")
      expect(document.querySelector("#feeds")?.classList.contains("active")).toBe(true)
      expect(dialog()?.open ?? false).toBe(false)
      expect(location.hash).toBe("#feeds")
      expect(state.arrivedFrom).toBeNull()
   })

   it("a plain #tools shows the Tools tab and opens nothing", async () => {
      history.replaceState(null, "", "#tools")
      await boot()
      expect(state.currentTab).toBe("tools")
      expect(showModal).not.toHaveBeenCalled()
   })
})

describe("the feed segment on an open page", () => {
   it("a hashchange to #feeds/3 opens the editor too", async () => {
      await boot()
      expect(showModal).not.toHaveBeenCalled()
      location.hash = "#feeds/3"
      await vi.waitFor(() => expect(dialog()?.open).toBe(true))
      expect(urlInput()?.value).toBe("https://three.example/feed")
      expect(location.hash).toBe("#feeds")
      expect(state.arrivedFrom).toBe(3)
   })

   it("a valid segment clears the banner an earlier unknown id left", async () => {
      history.replaceState(null, "", "#feeds/99")
      await boot()
      const banner = document.getElementById("banner")!
      expect(banner.textContent).toBe("No feed with id 99")
      location.hash = "#feeds/3"
      await vi.waitFor(() => expect(dialog()?.open).toBe(true))
      expect(banner.hidden).toBe(true)
   })
})

describe("the Reader link", () => {
   it("points to ./ by default and to ./#!3 after arriving from 3", async () => {
      await boot()
      expect(readerLink().getAttribute("href")).toBe("./")
      expect(readerLink().href).toBe(new URL("./", location.href).href)
      history.replaceState(null, "", "#feeds/3")
      await boot()
      expect(readerLink().getAttribute("href")).toBe("./#!3")
      expect(readerLink().href).toBe(new URL("./#!3", location.href).href)
   })
})

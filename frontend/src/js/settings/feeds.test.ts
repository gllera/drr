// settings/feeds.ts: the Feeds section (D206), mounted by the
// real Settings page (page.ts), so its moves, its ctx.closer() and its up are
// the shell's own. ./sections lists the real Feeds section beside a stand-in
// Store & data that records the sub-view it is opened at. The resident state
// (../data) is a plain object with the real grouping's rules; a state
// adoption is model.stateRev moving, as state.ts moves it. The overview and
// every write go through a stubbed fetch, as in feed-editor.test.ts.

import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest"
import type { Feed } from "../data"
import type { FeedListView, OverviewView } from "../manage/types"
import { shimDialog } from "../testkit/dialog"
import type { SectionDef } from "./types"

vi.mock("../refresh", () => ({ requestRefresh: vi.fn() }))
vi.mock("../split", () => ({ isSplit: () => true, onSplitChange: () => {} }))

// The resident state the list, the rollup and the editor's readouts read,
// grouped as data.ts groups it: by title, tags sorted, every feed. `asked`
// records each grouping's argument (true: every feed, whatever Show read
// says); `emptyTags` are tags it lists with no member, which the real one
// never does and the list must draw nothing for.
const data = vi.hoisted(() => {
   const db = { feeds: {} as Record<number, Feed> }
   const asked: boolean[] = []
   const emptyTags: string[] = []
   return {
      db,
      asked,
      emptyTags,
      lastFetchedAt: () => 0,
      groupFeedsByTag: (all: boolean) => {
         asked.push(all)
         const tagged = new Map<string, Feed[]>()
         const untagged: Feed[] = []
         for (const f of Object.values(db.feeds).sort((a, b) => (a.title < b.title ? -1 : 1))) {
            if (f.tag) tagged.set(f.tag, [...(tagged.get(f.tag) ?? []), f])
            else untagged.push(f)
         }
         for (const t of emptyTags) tagged.set(t, [])
         return { tagged, sortedTags: [...tagged.keys()].sort(), untagged }
      },
   }
})
vi.mock("../data", () => data)
const nav = vi.hoisted(() => ({
   feedUnread: vi.fn(() => 0),
   tagUnread: vi.fn(() => 0),
   savedCount: vi.fn(() => 0),
   allUnread: vi.fn(() => 0),
}))
vi.mock("../nav", () => nav)

const store = vi.hoisted(() => ({ shown: [] as Array<string | null> }))
vi.mock("./sections", async () => {
   const feeds = await import("./feeds")
   const sections: SectionDef[] = [
      { id: "feeds", label: "Feeds", group: "server", subtitle: "", mount: feeds.mount },
      {
         id: "store",
         label: "Store & data",
         group: "server",
         subtitle: "",
         mount: (host) => ({
            show: (sub) => {
               store.shown.push(sub)
               host.textContent = `store:${sub ?? "top"}`
            },
            dispose: () => {},
         }),
      },
   ]
   return { SECTIONS: sections }
})

import { setNotice } from "../manage/kit"
import * as model from "../model"
import { closeSettings, openSettings, setup } from "./page"

const stateFeed = (over: Partial<Feed> & { id: number; title: string }): Feed => ({
   url: `https://feed${over.id}.example.com/rss`,
   tag: "",
   nt: false,
   exp: 0,
   wm: 0,
   ferr: "",
   last_ok: 0,
   fail_streak: 0,
   last_new: 0,
   cb: 0,
   ab: 0,
   total: 0,
   unread: 0,
   ut: [0, 0, 0, 0, 0],
   ...over,
})
const view = (f: Feed): FeedListView => ({
   id: f.id,
   title: f.title,
   url: f.url,
   tag: f.tag,
   fail_streak: f.fail_streak,
   last_ok: f.last_ok,
   last_new: f.last_new,
   total: f.total,
   saved: 0,
})

// Feed 0 untagged, two under "news" (Beta failing), one under "sport".
const seed = (): Record<number, Feed> => ({
   0: stateFeed({ id: 0, title: "Zero", url: "http://zero.example.org/rss" }),
   1: stateFeed({ id: 1, title: "Alpha", tag: "news", url: "https://news.example.com/a.xml" }),
   2: stateFeed({ id: 2, title: "Beta", tag: "news", ferr: "boom 503", total: 4 }),
   3: stateFeed({ id: 3, title: "Gamma", tag: "sport", total: 2 }),
})
const snapshot = (): OverviewView => ({
   feeds: Object.values(data.db.feeds).map(view),
   tags: [
      { tag: "news", feeds: 2, articles: 4 },
      { tag: "sport", feeds: 1, articles: 2 },
   ],
   recipes: { default: {} },
   gen: 1,
   last_id: -1,
   fetched_at: 0,
   total: 0,
   dedup_days: 30,
   version: "test",
})

const json = (status: number, body: unknown): Response =>
   new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } })
type FetchLike = (input: string, init?: RequestInit) => Promise<Response>
type Route = (init?: RequestInit) => Response

// GET /api/overview answers the snapshot of the state as it is; `routes` the
// rest, by "METHOD /path" (default 200 {}).
function stubFetch(routes: Record<string, Route> = {}) {
   const f = vi.fn<FetchLike>(async (input, init) => {
      const path = new URL(input, "http://localhost").pathname
      if (path === "/api/overview") return json(200, snapshot())
      const r = routes[`${init?.method ?? "GET"} ${path}`]
      return r ? r(init) : json(200, {})
   })
   vi.stubGlobal("fetch", f)
   return f
}
const calls = (f: ReturnType<typeof stubFetch>, route: string) =>
   f.mock.calls.filter(
      ([input, init]) => `${init?.method ?? "GET"} ${new URL(input, "http://localhost").pathname}` === route,
   )

// A state adoption: the resident state changed, the stateRev moved.
const adopt = (feeds: Record<number, Feed>) => {
   data.db.feeds = feeds
   model.stateRev.update((n) => n + 1)
}

const page = () => document.querySelector<HTMLDialogElement>("dialog.srr-settings")!
const host = () => page().querySelector<HTMLElement>('section.srr-settings-section[data-section="feeds"]')
const heading = () => page().querySelector(".srr-settings-heading")!.textContent
const rows = () => [...host()!.querySelectorAll<HTMLAnchorElement>(".srr-feeds-list a.srr-manage-row")]
const row = (id: number) =>
   host()!.querySelector<HTMLAnchorElement>(`.srr-feeds-list a.srr-manage-row[data-value="${id}"]`)!
const captions = () => [...host()!.querySelectorAll<HTMLElement>(".srr-feeds-list .srr-manage-caption")]
const shown = <T extends HTMLElement>(els: T[]) => els.filter((e) => e.closest(".srr-qhidden") === null)
const button = (text: string) =>
   [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === text)!
const editorTitle = () => host()?.querySelector(".feed-editor .card-head h3")?.textContent ?? null
const input = (id: string) => document.getElementById(id) as HTMLInputElement
const find = () => host()!.querySelector<HTMLInputElement>("input.srr-feeds-find")!
const type = (v: string) => {
   find().value = v
   find().dispatchEvent(new Event("input", { bubbles: true }))
}
const noticeText = () => page().querySelector(".srr-mdlg-notice")?.textContent ?? null
const escape = () =>
   document.activeElement!.dispatchEvent(
      new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }),
   )
const waitEditor = (title: string) => vi.waitFor(() => expect(editorTitle()).toBe(title))
const waitList = () => vi.waitFor(() => expect(host()!.querySelector(".srr-feeds-list")).not.toBeNull())

beforeAll(() => {
   shimDialog()
   setup({ status: () => document.createElement("div") })
})

beforeEach(() => {
   document.body.replaceChildren()
   data.db.feeds = seed()
   data.asked.length = 0
   data.emptyTags.length = 0
   store.shown.length = 0
   setNotice(() => {})
})

afterEach(async () => {
   await closeSettings()
   vi.unstubAllGlobals()
})

describe("Settings › Feeds", () => {
   it("lists every feed once under tag captions, Untagged last, health-tinted, filtered by Find a feed…", () => {
      stubFetch()
      openSettings("feeds")
      expect(heading()).toBe("Feeds")
      // The head: the count, Fetch all…, Add feed…; then the find box.
      expect(host()!.querySelector(".srr-feeds-count")!.textContent).toBe("4 feeds")
      expect([...host()!.querySelectorAll(".srr-feeds-head button")].map((b) => b.textContent)).toEqual([
         "Fetch all…",
         "Add feed…",
      ])
      expect(find().placeholder).toBe("Find a feed…")
      // Every feed exactly once, under its tag's caption, the untagged last.
      expect(captions().map((c) => c.textContent)).toEqual(["news", "sport", "Untagged"])
      expect(captions().map((c) => c.tagName)).toEqual(["A", "A", "DIV"])
      expect(rows().map((r) => r.dataset.value)).toEqual(["1", "2", "3", "0"])
      // A row: the source chip, the title, the host; a failing feed's title
      // tinted, its error on the tooltip and the accessible name.
      expect(row(1).querySelector(".srr-src-chip")).not.toBeNull()
      expect(row(1).querySelector(".srr-row-title")!.textContent).toBe("Alpha")
      expect(row(1).querySelector(".srr-row-host")!.textContent).toBe("news.example.com")
      expect(row(1).dataset.grade).toBeUndefined()
      expect(row(2).dataset.grade).toBe("crit")
      expect(row(2).title).toBe("boom 503")
      expect(row(2).getAttribute("aria-label")).toBe("Beta — feed error: boom 503")
      // Find a feed… by host, by tag (the caption's whole group), by nothing.
      type("zero.example")
      expect(shown(rows()).map((r) => r.dataset.value)).toEqual(["0"])
      expect(shown(captions()).map((c) => c.textContent)).toEqual(["Untagged"])
      type("news")
      expect(shown(rows()).map((r) => r.dataset.value)).toEqual(["1", "2"])
      expect(shown(captions()).map((c) => c.textContent)).toEqual(["news"])
      type("nothing here")
      expect(shown(rows())).toEqual([])
      const empty = host()!.querySelector<HTMLElement>(".srr-feeds-empty")!
      expect(empty.hidden).toBe(false)
      expect(empty.textContent).toBe("No feeds or tags match “nothing here”")
      // Escape in the box clears it and stays in the section.
      find().focus()
      escape()
      expect(find().value).toBe("")
      expect(heading()).toBe("Feeds")
      expect(shown(rows())).toHaveLength(4)
      expect(empty.hidden).toBe(true)
   })

   // The lane sheet's Manage face's rules, kept by the list (D82): every feed whatever Show read says, so a never-fetched or
   // fully-read feed is there to manage, with no unread badge; a caption only
   // for a tag with a member, and "Untagged" only beside a tag; a URL that
   // does not parse shown raw.
   it("lists every feed whatever Show read says; captions follow the grouping; an unparsable URL shows raw", async () => {
      stubFetch()
      data.db.feeds = {
         4: stateFeed({ id: 4, title: "Never fetched", url: "not a url" }),
         5: stateFeed({ id: 5, title: "All read", total: 3 }),
      }
      openSettings("feeds")
      expect(data.asked.length).toBeGreaterThan(0)
      expect(data.asked.every((all) => all)).toBe(true)
      expect(rows().map((r) => r.dataset.value)).toEqual(["5", "4"])
      expect(host()!.querySelector(".srr-unread")).toBeNull()
      expect(captions()).toHaveLength(0) // no tag: no caption, not even "Untagged"
      expect(row(4).querySelector(".srr-row-host")!.textContent).toBe("not a url")
      expect(row(5).querySelector(".srr-row-host")!.textContent).toBe("feed5.example.com")
      await closeSettings()

      // Tagged feeds only, and a tag the grouping lists with no member: the
      // one caption, no "Untagged".
      data.db.feeds = { 1: stateFeed({ id: 1, title: "Alpha", tag: "news" }) }
      data.emptyTags.push("empty")
      openSettings("feeds")
      expect(captions().map((c) => c.textContent)).toEqual(["news"])
      expect(rows().map((r) => r.dataset.value)).toEqual(["1"])
   })

   it("a row opens its editor at sub <id> (feed 0 included), and the editor replaces the list", async () => {
      stubFetch()
      openSettings("feeds")
      row(0).click()
      await waitEditor("Edit feed #0")
      expect(host()!.querySelector(".srr-feeds-list")).toBeNull()
      expect(host()!.querySelector(".srr-feeds-head")).toBeNull()
      expect(input("srr-feed-title").value).toBe("Zero")
      expect(input("srr-feed-url").value).toBe("http://zero.example.org/rss")
      expect(document.activeElement).toBe(input("srr-feed-title"))
      // The editor is the dialog's own: the Health block, the footer.
      expect([...host()!.querySelectorAll(".feed-editor > .row > button")].map((b) => b.textContent)).toEqual([
         "Delete",
         "Preview",
         "Fetch now",
         "Cancel",
         "Save",
      ])
      // Up (Escape) is the list again; an address opens another feed.
      escape()
      await waitList()
      expect(editorTitle()).toBeNull()
      openSettings("feeds", "2")
      await waitEditor("Edit feed #2")
      expect(input("srr-feed-title").value).toBe("Beta")
   })

   it("Save, Cancel and a confirmed Delete go back to the list with focus on the row", async () => {
      const f = stubFetch({
         "PUT /api/feeds/1": () => json(200, { id: 1 }),
         "DELETE /api/feeds/3": () => json(200, { status: "deleted" }),
         "POST /api/feeds": () => json(200, { id: 9, title: "Nine" }),
      })
      openSettings("feeds")
      // Cancel.
      row(1).click()
      await waitEditor("Edit feed #1")
      button("Cancel").click()
      await waitList()
      expect(document.activeElement).toBe(row(1))
      // Save: the PUT, the list, the row, the notice.
      row(1).click()
      await waitEditor("Edit feed #1")
      input("srr-feed-title").value = "Alpha prime"
      button("Save").click()
      await waitList()
      expect(calls(f, "PUT /api/feeds/1")).toHaveLength(1)
      expect(document.activeElement).toBe(row(1))
      await vi.waitFor(() => expect(noticeText()).toBe("Updated Alpha prime"))
      // The refresh re-titles the row and keeps the focus on it.
      adopt({ ...data.db.feeds, 1: { ...data.db.feeds[1], title: "Alpha prime" } })
      expect(row(1).querySelector(".srr-row-title")!.textContent).toBe("Alpha prime")
      expect(document.activeElement).toBe(row(1))
      // A confirmed Delete.
      row(3).click()
      await waitEditor("Edit feed #3")
      button("Delete").click()
      await vi.waitFor(() => expect(document.querySelector("dialog.confirm-dialog")).not.toBeNull())
      document.querySelector<HTMLButtonElement>("dialog.confirm-dialog button.btn.danger")!.click()
      await waitList()
      expect(calls(f, "DELETE /api/feeds/3")).toHaveLength(1)
      expect(document.activeElement).toBe(row(3))
      // The refresh drops the row: the focus goes to the row in its place.
      const rest = { ...data.db.feeds }
      delete rest[3]
      adopt(rest)
      expect(rows().map((r) => r.dataset.value)).toEqual(["1", "2", "0"])
      expect(document.activeElement).toBe(row(0))
      // Add feed…'s Cancel goes back to the button.
      button("Add feed…").click()
      await waitEditor("Add feed")
      button("Cancel").click()
      await waitList()
      expect(document.activeElement).toBe(button("Add feed…"))
      // Its Save, to the new feed's row once the refresh lists it.
      button("Add feed…").click()
      await waitEditor("Add feed")
      input("srr-feed-url").value = "https://example.com/nine.xml"
      button("Add feed").click()
      await waitList()
      expect(calls(f, "POST /api/feeds")).toHaveLength(1)
      expect(document.activeElement).toBe(button("Add feed…"))
      adopt({ ...data.db.feeds, 9: stateFeed({ id: 9, title: "Nine" }) })
      expect(document.activeElement).toBe(row(9))
   })

   // The save body is every field: a feed changed elsewhere since the editor
   // opened is not overwritten. The editor keeps what was typed until the
   // operator reloads it from the store (D231).
   it("Save over a feed changed since the editor opened sends nothing; Reload draws it as stored", async () => {
      const f = stubFetch({ "PUT /api/feeds/1": () => json(200, { id: 1 }) })
      openSettings("feeds")
      row(1).click()
      await waitEditor("Edit feed #1")
      // Another tab renames it.
      data.db.feeds[1] = { ...data.db.feeds[1], title: "Alpha (renamed elsewhere)" }
      input("srr-feed-title").value = "Mine"
      button("Save").click()
      const err = () => host()!.querySelector(".feed-editor .formerr")!
      await vi.waitFor(() => expect(err().textContent).toContain("This feed changed since you opened it."))
      expect(calls(f, "PUT /api/feeds/1")).toHaveLength(0)
      expect(input("srr-feed-title").value).toBe("Mine")
      expect(editorTitle()).toBe("Edit feed #1")

      err().querySelector<HTMLButtonElement>("button.stale-reload")!.click()
      await vi.waitFor(() => expect(input("srr-feed-title").value).toBe("Alpha (renamed elsewhere)"))
      expect(err().textContent).toBe("")
      button("Save").click()
      await waitList()
      expect(calls(f, "PUT /api/feeds/1")).toHaveLength(1)
   })

   it('sub new opens Add feed; sub tag:<tag> opens the tag rollup; an unknown id shows the list and the notice "No feed with id N"', async () => {
      stubFetch()
      openSettings("feeds", "new")
      await waitEditor("Add feed")
      expect(input("srr-feed-url").value).toBe("")
      expect(document.activeElement).toBe(input("srr-feed-url"))
      expect([...host()!.querySelectorAll(".feed-editor > .row > button")].map((b) => b.textContent)).toEqual([
         "Cancel",
         "Add feed",
      ])
      // A tag's rollup: the tag card's grids, read from the resident state.
      openSettings("feeds", "tag:news")
      expect(host()!.querySelector(".srr-feeds-tag h3")!.textContent).toBe("news")
      const grid = new Map(
         [...host()!.querySelectorAll(".srr-info-grid dt")].map((dt) => [
            dt.textContent,
            dt.nextElementSibling!.textContent,
         ]),
      )
      expect(grid.get("Feeds")).toBe("2")
      expect(grid.get("Articles")).toBe("4")
      expect(grid.get("Healthy")).toBe("1")
      expect(grid.get("Error")).toBe("1")
      expect(host()!.querySelector(".srr-info-actions")).toBeNull() // the tag card had no actions
      // Its way back, to the caption it stands for.
      button("Back to feeds").click()
      await waitList()
      expect(document.activeElement).toBe(captions()[0])
      // A caption tap opens its tag.
      captions()[1].click()
      expect(host()!.querySelector(".srr-feeds-tag h3")!.textContent).toBe("sport")
      // An id the store lacks: the list, and the notice.
      openSettings("feeds", "99")
      await waitList()
      await vi.waitFor(() => expect(noticeText()).toBe("No feed with id 99"))
      expect(rows()).toHaveLength(4)
   })

   it("a failed overview read leaves the list and notices why", async () => {
      vi.stubGlobal(
         "fetch",
         vi.fn<FetchLike>(async () => json(500, { error: "db locked" })),
      )
      openSettings("feeds", "1")
      await waitList()
      await vi.waitFor(() => expect(noticeText()).toBe("db locked"))
      expect(editorTitle()).toBeNull()
   })

   // The list stays live while an editor's read is out; drawn again when it
   // fails, it keeps the focus where it was, never on <body> (D206).
   it("a list drawn again after a failed read or an unknown id keeps the focus on the same control", async () => {
      vi.stubGlobal(
         "fetch",
         vi.fn<FetchLike>(async () => json(500, { error: "db locked" })),
      )
      openSettings("feeds")
      const tapped = row(1)
      tapped.focus()
      tapped.click()
      await vi.waitFor(() => expect(noticeText()).toBe("db locked"))
      expect(row(1)).not.toBe(tapped) // drawn again
      expect(document.activeElement).toBe(row(1))
      // An id the store lacks, asked while the focus is in the find box.
      stubFetch()
      find().focus()
      openSettings("feeds", "99")
      await vi.waitFor(() => expect(noticeText()).toBe("No feed with id 99"))
      expect(document.activeElement).toBe(find())
   })

   // route.ts's canonical id: 0 is feed 0, a leading zero names no feed.
   it('a non-canonical id ("007") names no feed; "0" is feed 0', async () => {
      stubFetch()
      data.db.feeds[7] = stateFeed({ id: 7, title: "Seven" })
      openSettings("feeds", "007")
      await vi.waitFor(() => expect(noticeText()).toBe("No feed with id 007"))
      expect(editorTitle()).toBeNull()
      openSettings("feeds", "0")
      await waitEditor("Edit feed #0")
   })

   it("leaving the section during a Fetch now aborts it", async () => {
      const signals: AbortSignal[] = []
      stubFetch({
         "POST /api/fetch": (init) => {
            signals.push(init!.signal!)
            return new Response(
               new ReadableStream({
                  start(c) {
                     init!.signal!.addEventListener("abort", () => c.error(new DOMException("aborted", "AbortError")))
                  },
               }),
               { status: 200, headers: { "Content-Type": "text/event-stream" } },
            )
         },
      })
      openSettings("feeds", "1")
      await waitEditor("Edit feed #1")
      button("Fetch now").click()
      await vi.waitFor(() => expect(signals).toHaveLength(1))
      expect(signals[0].aborted).toBe(false)
      // Another section.
      openSettings("store")
      expect(heading()).toBe("Store & data")
      expect(signals[0].aborted).toBe(true)
      // Leaving the editor for the list (up) aborts it the same way.
      openSettings("feeds", "1")
      await waitEditor("Edit feed #1")
      button("Fetch now").click()
      await vi.waitFor(() => expect(signals).toHaveLength(2))
      escape()
      await waitList()
      expect(signals[1].aborted).toBe(true)
   })

   it('Fetch all… opens Store & data at sub fetch (ctx.open("store", "fetch"))', () => {
      stubFetch()
      openSettings("feeds")
      button("Fetch all…").click()
      expect(heading()).toBe("Store & data")
      expect(store.shown).toEqual(["fetch"])
      expect(host()).toBeNull()
   })
})

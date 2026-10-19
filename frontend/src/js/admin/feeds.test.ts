// D26 on the Feeds tab: a row's article count is the feed's stored `total`
// (srr's total_art − expired is gone), and the delete confirmation states how
// many articles go with the feed and how many of them are ★ Saved — deleting a
// feed deletes its saved articles too (spec §3.5).

import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest"
import { applyFeedEvent, deleteConfirmQuestion, flashRow } from "./feeds"
import { renderers, state } from "./store"
import type { FeedListView, OverviewView } from "./types"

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

const snapshot = (feeds: FeedListView[]): OverviewView => ({
   feeds,
   tags: [],
   recipes: { default: {} },
   gen: 4,
   last_id: 11,
   fetched_at: 0,
   total: feeds.reduce((n, f) => n + f.total, 0),
   dedup_days: 30,
   version: "test",
})

beforeAll(() => {
   for (const id of ["banner", "feeds"]) {
      const d = document.createElement("div")
      d.id = id
      document.body.append(d)
   }
})

beforeEach(() => {
   state.currentTab = "feeds"
})

afterEach(() => {
   vi.useRealTimers()
})

describe("deleteConfirmQuestion", () => {
   it("states the stored count and the ★ Saved count", () => {
      expect(deleteConfirmQuestion(feed({ total: 12, saved: 3 }))).toBe(
         'Delete feed "News" and its 12 stored articles (3 ★ Saved)?',
      )
   })

   it("omits the ★ Saved clause when nothing is saved", () => {
      expect(deleteConfirmQuestion(feed({ total: 1, saved: 0 }))).toBe('Delete feed "News" and its 1 stored article?')
   })
})

describe("feed rows", () => {
   it("show the feed's stored total", () => {
      state.snapshot = snapshot([feed({ total: 12, saved: 3 })])
      renderers.feeds()
      const cell = document.querySelector("#feeds td.artcount")
      expect(cell?.textContent).toBe("12")
      expect(document.querySelector("#feeds")?.textContent).toContain("12 articles")
   })

   it("a fetch frame's new articles add to the row's and the store's total", () => {
      state.snapshot = snapshot([feed({ total: 12 })])
      applyFeedEvent({ id: 1, title: "News", new: 5 })
      expect(state.snapshot.feeds[0].total).toBe(17)
      expect(state.snapshot.total).toBe(17)
   })

   it("each row carries an Open in reader link to ./#!<id>", () => {
      state.snapshot = snapshot([feed({ id: 0, title: "Zero" }), feed({ id: 3, title: "Three" })])
      renderers.feeds()
      const links = [...document.querySelectorAll<HTMLAnchorElement>('#feeds td.actions a[title="Open in reader"]')]
      expect(links.map((a) => a.getAttribute("href"))).toEqual(["./#!3", "./#!0"]) // sorted by title
      expect(links[0].href).toBe(new URL("./#!3", location.href).href)
      expect(links.map((a) => a.closest("tr")?.dataset.id)).toEqual(["3", "0"])
   })

   it("flashRow highlights the feed's row for 1.2 s", () => {
      vi.useFakeTimers()
      state.snapshot = snapshot([feed({ id: 0 }), feed({ id: 3 })])
      renderers.feeds()
      flashRow(3)
      const row = document.querySelector('#feeds tr[data-id="3"]')!
      expect(row.classList.contains("row-flash")).toBe(true)
      expect(document.querySelector('#feeds tr[data-id="0"]')?.classList.contains("row-flash")).toBe(false)
      vi.advanceTimersByTime(1199)
      expect(row.classList.contains("row-flash")).toBe(true)
      vi.advanceTimersByTime(1)
      expect(row.classList.contains("row-flash")).toBe(false)
      flashRow(99) // no such row: a no-op
   })
})

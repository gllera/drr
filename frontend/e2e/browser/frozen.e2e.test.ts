// The frozen unread view (spec §5.2; step-5 design §6, §7.4, §13.4
// "frozen.e2e"; D32, RDR-13). A view keeps every card it received for its
// lifetime: in the unread-only view an article read since stays on screen,
// greyed, until an explicit re-entry. Mark all read greys every resident row
// in place, and its Undo restores them — before the op was sent (it is
// cancelled, nothing reaches the server) and after (the server's changed ids
// are marked unread again). The badge (document.title's count) follows the
// applied counts, so it moves with the mark response, never before it.
import type { Browser, Page } from "puppeteer"
import { afterAll, afterEach, beforeAll, beforeEach, describe, expect, it } from "vitest"

import { startDrr, type DrrServe } from "../drr-serve"
import { nItems, rssFeed } from "../fixtures"
import { feedServer, type FeedServer } from "../harness"
import { clickRow, launchBrowser, waitList, waitTitle } from "./helpers"
import {
   $rowIds,
   $unreadRows,
   api,
   clickMenuItem,
   clickSnackbarAction,
   drain,
   mark,
   openLaneSheet,
   openPage,
   settled,
   since,
   waitLogged,
   waitSnackbar,
} from "./kit"

const ITEMS = nItems(8, "frozen") // ids 0-7, one feed
const IDS = [7, 6, 5, 4, 3, 2, 1, 0] // newest first, as the list shows them
const LANE_OP = /^POST \/api\/read\/lane\?i=[0-9a-f]+$/

const $count = (p: Page) => p.evaluate(() => /^\((\d+)\) /.exec(document.title)?.[1] ?? "")
const waitCount = (p: Page, want: string) =>
   p.waitForFunction((w) => (/^\((\d+)\) /.exec(document.title)?.[1] ?? "") === w, { timeout: 20_000 }, want)

// The settings menu's lane mark: the list surface's visible home of it.
async function markAllFromSettings(p: Page): Promise<void> {
   await settled(p)
   await p.click(".srr-settings")
   await p.waitForSelector(".srr-ctxmenu", { timeout: 20_000 })
   expect(await clickMenuItem(p, "Mark all as read")).toBe(true)
   await waitSnackbar(p, "Marked as read")
}

describe("browser: the frozen unread view", () => {
   let d: DrrServe
   let feeds: FeedServer
   let browser: Browser

   // Tall enough for all eight rows: every row is visible, so "the newest card
   // shown" (RDR-32) is the newest article and mark all read covers them all.
   const open = () => openPage(browser, `${d.baseUrl}#!`, { viewport: { width: 500, height: 900 }, wait: waitList })

   beforeAll(async () => {
      d = await startDrr()
      feeds = await feedServer({ "/f.xml": rssFeed("Frozen", ITEMS) })
      await d.drr("feed", "add", "-t", "Frozen", "-u", `${feeds.url}/f.xml`)
      await d.drr("fetch")
      browser = await launchBrowser()
   })

   beforeEach(() => api(d).reset())
   afterEach(() => d.proxy.reset())

   afterAll(async () => {
      await browser?.close()
      await d?.stop()
      await feeds?.close()
   })

   it("keeps an article read since on screen, greyed, until the lane is entered again", async () => {
      const [p, close] = await open()
      try {
         expect(await $unreadRows(p)).toEqual(IDS)
         await clickRow(p, "frozen title 3")
         await waitTitle(p, "frozen title 3")
         await settled(p)
         await p.click(".srr-back")
         await waitList(p)
         // Same eight rows; the one just read is greyed, not gone.
         expect(await $rowIds(p)).toEqual(IDS)
         expect(await $unreadRows(p)).toEqual([7, 6, 5, 4, 2, 1, 0])
         // drain() starts no refresh poll (kit.ts), so the pick below may
         // follow it at once: nothing holds the app mutex.
         await drain(p)
         expect((await api(d).flags()).get(3)).toBe(true)

         // An explicit entry — the picker's title (All, D83), the lane already
         // shown — opens a fresh unread view, which no longer holds it.
         await openLaneSheet(p)
         await p.waitForSelector(".srr-picker .srr-picker-all", { timeout: 20_000 })
         await p.click(".srr-picker .srr-picker-all")
         await p.waitForFunction(() => !document.querySelector('.srr-list a.srr-row[data-chron="3"]'), {
            timeout: 20_000,
         })
         await waitList(p)
         expect(await $rowIds(p)).toEqual([7, 6, 5, 4, 2, 1, 0])
      } finally {
         await close()
      }
   })

   it("mark all read greys every resident row in place; an Undo before the send sends nothing", async () => {
      const [p, close] = await open()
      try {
         await waitCount(p, "8")
         // Offline to the server (the proxy refuses): the op stays queued, so
         // the Undo below finds it unsent, whatever the 1 s idle flush does.
         d.proxy.down(true)
         const at = mark(d)
         await markAllFromSettings(p)
         expect(await $rowIds(p)).toEqual(IDS) // D32: nothing collapses
         expect(await $unreadRows(p)).toEqual([])
         // A queued lane op is not in the badge arithmetic (design §16 Q3).
         expect(await $count(p)).toBe("8")

         await clickSnackbarAction(p)
         await p.waitForFunction(() => document.querySelectorAll(".srr-list a.srr-row.srr-row-unread").length === 8, {
            timeout: 20_000,
         })
         d.proxy.down(false)
         await drain(p)
         expect(since(d, at, LANE_OP).filter((e) => e.forwarded)).toEqual([])
         expect([...(await api(d).flags()).values()].some((r) => r)).toBe(false)
         expect(await $count(p)).toBe("8")
      } finally {
         await close()
      }
   })

   it("the badge follows the mark response, and an Undo after it restores the rows and the server", async () => {
      const [p, close] = await open()
      try {
         await waitCount(p, "8")
         const at = mark(d)
         await markAllFromSettings(p)
         expect(await $unreadRows(p)).toEqual([])
         const [op] = await waitLogged(d, at, LANE_OP)
         await p.waitForFunction(() => !/^\(\d+\) /.test(document.title), { timeout: 20_000 })
         expect(op.forwarded).toBe(true)
         expect([...(await api(d).flags()).values()].every((r) => r)).toBe(true)

         await clickSnackbarAction(p)
         await p.waitForFunction(() => document.querySelectorAll(".srr-list a.srr-row.srr-row-unread").length === 8, {
            timeout: 20_000,
         })
         await drain(p)
         expect([...(await api(d).flags()).values()].some((r) => r)).toBe(false)
         await waitCount(p, "8")
         expect(await $rowIds(p)).toEqual(IDS)
      } finally {
         await close()
      }
   })
})

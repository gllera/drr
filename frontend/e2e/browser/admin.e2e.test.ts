// The admin page is embedded in `drr serve` beside the reader (spec §2.2) and
// calls /api/* on its own origin. Here it is served the production way: by
// serve itself, behind the per-file proxy (drr-serve.ts). There is no case
// for an admin page without an API any more: serve never ships one.
import type { Browser, Page } from "puppeteer"
import { afterAll, beforeAll, describe, expect, it } from "vitest"

import { startDrr, type DrrServe } from "../drr-serve"
import { nItems, rssFeed } from "../fixtures"
import { feedServer, type FeedServer } from "../harness"
import { $rowTitles, launchBrowser, waitList, withPage } from "./helpers"

describe("browser: admin page", () => {
   let browser: Browser
   let d: DrrServe
   let feeds: FeedServer

   beforeAll(async () => {
      d = await startDrr()
      feeds = await feedServer({ "/admin.xml": rssFeed("Admin E2E Feed", nItems(2, "a")) })
      await d.drr("feed", "add", "-t", "Admin E2E Feed", "-u", `${feeds.url}/admin.xml`) // feed id 0
      await d.drr("fetch", "-i", "0") // the reader's lane for it needs its articles
      browser = await launchBrowser()
   })

   afterAll(async () => {
      await browser?.close()
      await d?.stop()
      await feeds?.close()
   })

   it("lists the data dir's feeds through drr serve's own API", async () => {
      await withPage(browser, async (p) => {
         await p.goto(`${d.baseUrl}admin.html`)
         await p.waitForFunction(() => document.body.textContent?.includes("Admin E2E Feed"), { timeout: 10_000 })
         expect(await p.evaluate(() => document.body.textContent)).not.toContain("needs `drr serve`")
         expect(d.proxy.log.some((e) => e.url === "/api/overview" && e.status === 200)).toBe(true)
      })
   })

   it("names itself drr, not srr", async () => {
      await withPage(browser, async (p) => {
         await p.goto(`${d.baseUrl}admin.html`)
         expect(await p.title()).toBe("drr admin")
         expect(await p.$eval(".wordmark", (e) => e.textContent)).toBe("drr")
      })
   })

   // The reader's lane for feed 0 (`#!0`, design §5.3): its list filtered to the feed.
   const waitLane0 = async (p: Page) => {
      expect(await p.evaluate(() => location.hash)).toBe("#!0")
      await waitList(p)
      expect(await p.$eval(".srr-feed-name", (e) => e.textContent)).toBe("Admin E2E Feed")
      expect(await $rowTitles(p)).toEqual(["a title 1", "a title 0"])
   }

   // Spec §3.1–3.2: the feed card's "Manage in Admin…" is `admin.html#feeds/<id>`;
   // admin opens that feed's editor, consumes the segment (the hash is `#feeds`
   // again) and remembers the id, so its "Reader" link carries the lane back.
   // The link carries target=_self: the shell's `<base target="_blank">` is for
   // article links, and this one must leave the reader's own tab for admin.
   it("a feed card's Manage link opens that feed's editor, and Reader returns to its lane", async () => {
      await withPage(browser, async (p) => {
         await p.goto(`${d.baseUrl}#!`, { waitUntil: "load" })
         await waitList(p)
         await p.click(".srr-filter")
         await p.waitForFunction(() => {
            const el = document.querySelector(".srr-picker") as HTMLElement | null
            return !!el && !el.hidden
         })
         await p.click(".srr-picker-info")
         await p.click('.srr-picker [data-value="0"]')
         await p.waitForSelector(".srr-info-dialog.srr-open")
         expect(await p.$eval(".srr-info-manage", (e) => (e as HTMLAnchorElement).href)).toBe(
            `${d.baseUrl}admin.html#feeds/0`,
         )
         await Promise.all([p.waitForNavigation({ waitUntil: "load" }), p.click(".srr-info-manage")])

         expect(await p.title()).toBe("drr admin")
         await p.waitForFunction(
            () => (document.querySelector("#feedModal") as HTMLDialogElement | null)?.open === true,
            { timeout: 20_000 },
         )
         expect(await p.$eval("#f_url", (e) => (e as HTMLInputElement).value)).toBe(`${feeds.url}/admin.xml`)
         expect(await p.evaluate(() => location.hash)).toBe("#feeds")
         expect(await p.$eval("a.to-reader", (e) => e.getAttribute("href"))).toBe("./#!0")

         // Close the editor (the page is inert under a modal), then go back.
         await p.keyboard.press("Escape")
         await p.waitForFunction(() => !(document.querySelector("#feedModal") as HTMLDialogElement).open)
         await Promise.all([p.waitForNavigation({ waitUntil: "load" }), p.click("a.to-reader")])
         await waitLane0(p)
      })
   })

   // Spec §3.1: the fourth row icon is an `<a href="./#!<id>">`, the reader's list-lane hash.
   it("a feed row's Open in reader link lands on that lane", async () => {
      await withPage(browser, async (p) => {
         await p.goto(`${d.baseUrl}admin.html`, { waitUntil: "load" })
         const link = '#feedTableWrap tr[data-id="0"] a.btn.icon[title="Open in reader"]'
         await p.waitForSelector(link)
         expect(await p.$eval(link, (e) => e.getAttribute("href"))).toBe("./#!0")
         await Promise.all([p.waitForNavigation({ waitUntil: "load" }), p.click(link)])
         await waitLane0(p)
      })
   })
})

// The admin page is embedded in `drr serve` beside the reader (spec §2.2) and
// calls /api/* on its own origin. Here it is served the production way: by
// serve itself, behind the per-file proxy (drr-serve.ts). There is no case
// for an admin page without an API any more: serve never ships one.
import type { Browser } from "puppeteer"
import { afterAll, beforeAll, describe, expect, it } from "vitest"

import { startDrr, type DrrServe } from "../drr-serve"
import { nItems, rssFeed } from "../fixtures"
import { feedServer, type FeedServer } from "../harness"
import { launchBrowser, withPage } from "./helpers"

describe("browser: admin page", () => {
   let browser: Browser
   let d: DrrServe
   let feeds: FeedServer

   beforeAll(async () => {
      d = await startDrr()
      feeds = await feedServer({ "/admin.xml": rssFeed("Admin E2E Feed", nItems(2, "a")) })
      await d.drr("feed", "add", "-t", "Admin E2E Feed", "-u", `${feeds.url}/admin.xml`)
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
})

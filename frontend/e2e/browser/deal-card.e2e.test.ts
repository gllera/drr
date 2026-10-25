import { afterAll, beforeAll, beforeEach, describe, expect, it } from "vitest"
import type { Browser, Page } from "puppeteer"

import { startDrr, type DrrServe } from "../drr-serve"
import { feedServer, type FeedServer } from "../harness"
import { pubDate, rssFeed } from "../fixtures"
import { clickRow, launchBrowser, waitList, waitReader } from "./helpers"
import { api, openPage } from "./kit"

// D140: the data-drr hooks of an AI transform's card, in a REAL browser.
// The body is card-shaped HTML published directly in a feed item (no AI step):
// it has to survive both sanitizers and pick up the reader's rules, which only
// computed style in a real engine can prove.

let baseUrl = ""

const PHOTO = `<svg xmlns="http://www.w3.org/2000/svg" width="400" height="300"><rect width="400" height="300" fill="#cc8844"/></svg>`

const card = (photo: string, price: string) =>
   `<section data-drr="card">` +
   `<img data-drr="photo" src="${photo}" alt="Cafetera">` +
   `<p data-drr="product">Cafetera Cecotec</p>` +
   `<p data-drr="prices"><span data-drr="price">${price}</span> <s data-drr="old">49,99 €</s> ` +
   `<span data-drr="discount">-38%</span></p>` +
   `<p data-drr="note">(Los pasos están en el artículo original)</p>` +
   `<a data-drr="buy" href="https://shop.example.com/x" target="_blank" rel="noopener">Comprar</a>` +
   `</section>`

describe("browser: data-drr deal card", () => {
   let d: DrrServe
   let feeds: FeedServer
   let browser: Browser

   beforeAll(async () => {
      feeds = await feedServer({ "/photo.svg": { body: PHOTO, type: "image/svg+xml" } })
      const photo = `${feeds.url}/photo.svg`
      feeds.set(
         "/deals.xml",
         rssFeed("Deals", [
            {
               title: "A cooking offer",
               link: "http://example.com/deals/0",
               guid: "deals-0",
               pubDate: pubDate(0),
               content: card(photo, "30,99 €") + `<hr data-drr="sep">` + card(photo, "19,99 €"),
            },
         ]),
      )
      d = await startDrr()
      baseUrl = d.baseUrl
      await d.drr("feed", "add", "-t", "Deals", "-u", `${feeds.url}/deals.xml`, "-p", "#default")
      await d.drr("fetch")
      browser = await launchBrowser()
   })

   beforeEach(() => api(d).reset())

   afterAll(async () => {
      await browser?.close()
      await d?.stop()
      await feeds?.close()
   })

   const css = (p: Page, sel: string, prop: string, n = 0) =>
      p.evaluate((s, pr, i) => getComputedStyle(document.querySelectorAll(s)[i]).getPropertyValue(pr), sel, prop, n)

   it("styles the card's hooks and decodes its photos", async () => {
      const [page, close] = await openPage(browser, baseUrl, { wait: waitList })
      try {
         await clickRow(page, "A cooking offer")
         await waitReader(page)
         await page.waitForFunction(
            () => {
               const imgs = document.querySelectorAll<HTMLImageElement>('.srr-content [data-drr="photo"]')
               return imgs.length === 2 && [...imgs].every((i) => i.complete && i.naturalWidth > 0)
            },
            { timeout: 20000 },
         )
         for (const n of [0, 1]) {
            expect(Number(await css(page, '[data-drr="price"]', "font-weight", n))).toBeGreaterThanOrEqual(600)
            expect(await css(page, '[data-drr="old"]', "text-decoration-line", n)).toContain("line-through")
            expect(await css(page, '[data-drr="buy"]', "display", n)).toBe("block")
            // D171: the buy hook is a link, not a button: no fill, the prose
            // underline, a ↗ after it, and a tap target at least 44px tall.
            expect(await css(page, '[data-drr="buy"]', "background-color", n)).toBe("rgba(0, 0, 0, 0)")
            expect(await css(page, '[data-drr="buy"]', "text-decoration-line", n)).toContain("underline")
            expect(
               await page.evaluate(
                  (i) => getComputedStyle(document.querySelectorAll('[data-drr="buy"]')[i], "::after").content,
                  n,
               ),
            ).toBe('"↗"')
            expect(
               await page.evaluate(
                  (i) => document.querySelectorAll('[data-drr="buy"]')[i].getBoundingClientRect().height,
                  n,
               ),
            ).toBeGreaterThanOrEqual(44)
            expect(await css(page, '[data-drr="photo"]', "object-fit", n)).toBe("contain")
            expect(
               await page.evaluate((i) => document.querySelectorAll('[data-drr="buy"]')[i].getAttribute("rel"), n),
            ).toBe("noopener noreferrer")
         }
         expect(await page.$$eval('[data-drr="card"]', (e) => e.length)).toBe(2)
         expect(await page.$$eval('hr[data-drr="sep"]', (e) => e.length)).toBe(1)
      } finally {
         await close()
      }
   })
})

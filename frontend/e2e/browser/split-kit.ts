// The split view's store and helpers, shared by split.e2e.test.ts and
// split-sync.e2e.test.ts: one file of cases cut in two so that the halves run
// in parallel (D120). Each file builds this same store for itself (one drr
// serve per file, D38) in its beforeAll: splitFeeds(), then its serve, then
// seedSplit().
import type { Browser, Page } from "puppeteer"

import type { DrrServe } from "../drr-serve"
import { feedServer, type FeedServer } from "../harness"
import { nItems, pubDate, rssFeed } from "../fixtures"
import { clickRow as clickRowOnly } from "./helpers"
import { drain, fetchInTurn, settled } from "./kit"

// Feeds seeded in turn (fetchInTurn, D75) → chron 0..14 = news, 15..29 = sport. 30 articles
// make the fixed list pane genuinely taller than a 900px viewport, so the
// pane-scroll independence case measures a real (non-zero) scroll position.
const news = nItems(15, "news", 0)
const sport = nItems(15, "sport", 20)
// One article carrying a video whose bytes are NOT servable: DEAD becomes the
// feed server's /dead.mp4 in splitFeeds (it 404s), so the element fires
// `error`, sanitize.ts stamps .srr-broken (display:none) and the queue chip beside it
// loses its positioning anchor. Published above sport so it takes the newest
// chron and leaves the news/sport chron ranges the other cases rely on alone.
const media = [
   {
      title: "media title 0",
      link: "http://example.com/media/0",
      guid: "media-0",
      pubDate: pubDate(40),
      content: `<p>before</p><p><video src="DEAD" controls width="640" height="360"></video></p><p>after</p>`,
   },
]

// The feed server: News, Sport, and Media with its DEAD video.
export async function splitFeeds(): Promise<FeedServer> {
   const feeds = await feedServer({
      "/news.xml": rssFeed("News", news),
      "/sport.xml": rssFeed("Sport", sport),
   })
   const dead = `${feeds.url}/dead.mp4`
   feeds.set(
      "/media.xml",
      rssFeed(
         "Media",
         media.map((m) => ({ ...m, content: m.content.replace("DEAD", dead) })),
      ),
   )
   return feeds
}

// The three feeds added to a file's serve and fetched in turn (fetchInTurn, D75).
export async function seedSplit(d: DrrServe, feeds: FeedServer): Promise<void> {
   await d.drr("feed", "add", "-t", "News", "-u", `${feeds.url}/news.xml`)
   await d.drr("feed", "add", "-t", "Sport", "-u", `${feeds.url}/sport.xml`)
   await d.drr("feed", "add", "-t", "Media", "-u", `${feeds.url}/media.xml`)
   await fetchInTurn(d, 3)
}

// helpers.withPage, plus a drain of the page's outbox before its context
// closes: one data dir serves the whole file, so a mark a case made must not
// reach the server after the next case's reset (plan 5k, Decision 5k-b).
export async function withPage(browser: Browser, fn: (p: Page) => Promise<void>): Promise<void> {
   const ctx = await browser.createBrowserContext()
   const p = await ctx.newPage()
   try {
      await fn(p)
   } finally {
      await drain(p).catch(() => undefined)
      await ctx.close()
   }
}

// The row titled `title` has been opened: the reader shows its own article, has
// the focus, and nothing is loading. Under split the pane rests on the
// placeholder before any row is opened (D79), whose title is empty, so
// helpers.waitReader would hold only once SOME article is shown; this waits for
// the row's own.
export const waitOpened = (p: Page, title: string) =>
   p.waitForFunction(
      (t) =>
         document.querySelector(".srr-title")?.textContent === t &&
         !document.body.classList.contains("srr-view-list") &&
         !document.body.classList.contains("srr-loading"),
      { timeout: 20_000 },
      title,
   )

// helpers.clickRow between two waits. Before the click, settled(): a landing
// still in flight (a boot's, a step's) holds the navigation mutex, and a click
// that meets the mutex is dropped: the open never happened, and waitOpened ran
// out its 20 s. The loading veil is up for exactly that span (kit.settled).
// The resting pane itself is an effect's paint (D79), not a landing, and takes
// no mutex. After the click, waitOpened.
export async function clickRow(p: Page, title: string): Promise<void> {
   await settled(p)
   await clickRowOnly(p, title)
   await waitOpened(p, title)
}

// Rendered and on screen: present, not [hidden], and generating boxes.
export const visible = (p: Page, sel: string) =>
   p.evaluate((s) => {
      const n = document.querySelector<HTMLElement>(s)
      return !!n && !n.hidden && n.getClientRects().length > 0
   }, sel)

// What the topmost paint at a selector's own centre actually is — the question a
// real coordinate click asks. Returns "ok", else the covering element's ancestor
// chain, so a case guarded by this reports "the toolbar is over the row" instead
// of timing out ten seconds later on the click's missing effect. The chain, not
// the element: what lands under a cursor is usually an unclassed <path> inside
// an icon, which names nothing on its own.
export const hitTest = (p: Page, sel: string) =>
   p.evaluate((s) => {
      const n = document.querySelector(s)
      if (!n) return "no such element"
      const r = n.getBoundingClientRect()
      const hit = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2)
      if (!hit) return "nothing (off screen)"
      if (n.contains(hit)) return "ok"
      const chain: string[] = []
      for (let e: Element | null = hit; e && chain.length < 4; e = e.parentElement)
         chain.push(e.tagName.toLowerCase() + [...e.classList].map((c) => `.${c}`).join(""))
      return chain.join(" < ")
   }, sel)

// design-store.gen.test.ts — GATED generator (not a real test). Builds the
// design harness's fixture: a small drr data dir that exercises the reader's
// visual edge cases, plus design.json, the curated targets design.ts reads.
// Run via `make design-fixture`; excluded from `npm test` (vitest.config.mts
// excludes e2e/**) and gated on DRR_DESIGN_GEN so an accidental run is a no-op.
//
// It writes through the CLI and reads back through the read API of its own
// `drr serve` over the fixture, started before the first write (D38). Every
// target is an id — an article id or a feed id — never a position: the
// deleted feed leaves a gap in the article ids, so a position would name the
// wrong article.
import { existsSync, readFileSync, rmSync, writeFileSync } from "node:fs"
import { dirname, join, resolve } from "node:path"
import { fileURLToPath } from "node:url"
import { deflateSync } from "node:zlib"

import { describe, expect, it } from "vitest"

import { startDrr, type DrrServe } from "../drr-serve"
import { feedServer, setSummary } from "../harness"

const HERE = dirname(fileURLToPath(import.meta.url))
const OUT = resolve(HERE, "design-store")

// An article headline: it wraps in the list rows and the reader's masthead.
// Its "toolbar filter-label" wording predates the floating controls (D97):
// the lane capsule's label names a lane (a feed, a tag), never an article, so
// the capsule's ellipsis is a long FEED title's. The string itself is the
// fixture's data, kept as it is.
const LONG_TITLE =
   "A deliberately very long headline that has to wrap and exercise the toolbar filter-label ellipsis and the reader title layout across multiple lines"

// The fixture's one keyword-watch rule. It must exist before the fetch: a rule
// matches only what is fetched after it is set (nothing is backfilled).
const WATCH_RULE = "kitchen"
const WATCH_SPEC = "title=/bread|compilers/i"

// Article ids follow arrival order and the reader lists by id. The generator
// therefore fetches oldest first, so the date dividers read in order.
//
// Items carry a link and a pubDate (ageH hours before generation): without
// them the reader masthead renders bare (no dateline, no ↗ permalink, no title
// link) and every row lands under one day divider, so design-grounding
// screenshots misrepresent both surfaces. The two items no design state opens
// ("Compilers are back", "Best bread") are newer than the summary article, so
// the reader's next-unread counter beside it is positive.
interface Item {
   title: string
   body: string
   guid: string
   ageH: number
}

// A feed's XML: the items at least `minAgeH` hours old (all of them by default).
function rss(title: string, items: Item[], minAgeH = 0): string {
   const entries = items
      .filter((i) => i.ageH >= minAgeH)
      .map(
         (i) =>
            `<item><title>${i.title}</title><guid>${i.guid}</guid>` +
            `<link>https://example.com/${i.guid}</link>` +
            `<pubDate>${new Date(Date.now() - i.ageH * 3600_000).toUTCString()}</pubDate>` +
            `<description><![CDATA[${i.body}]]></description></item>`,
      )
      .join("")
   return `<?xml version="1.0"?><rss version="2.0"><channel><title>${title}</title>${entries}</channel></rss>`
}

// A real, decodable lead image for the rich article: a 960×540 two-tone
// gradient, encoded by hand (IHDR + one deflated IDAT + IEND) so the fixture
// needs no image dependency. Big enough to exercise the reader's full-width
// image layout and the lightbox; served by the feed server and SELF-HOSTED into
// the store by the feed's #selfhost pipe, so the harness renders it offline.
function gradientPng(w: number, h: number): Buffer {
   const crcTable = Array.from({ length: 256 }, (_, n) => {
      let c = n
      for (let k = 0; k < 8; k++) c = c & 1 ? 0xedb88320 ^ (c >>> 1) : c >>> 1
      return c >>> 0
   })
   const crc = (b: Buffer) => {
      let c = 0xffffffff
      for (const x of b) c = crcTable[(c ^ x) & 0xff] ^ (c >>> 8)
      return (c ^ 0xffffffff) >>> 0
   }
   const chunk = (type: string, data: Buffer) => {
      const len = Buffer.alloc(4)
      len.writeUInt32BE(data.length)
      const td = Buffer.concat([Buffer.from(type, "ascii"), data])
      const c = Buffer.alloc(4)
      c.writeUInt32BE(crc(td))
      return Buffer.concat([len, td, c])
   }
   const ihdr = Buffer.alloc(13)
   ihdr.writeUInt32BE(w, 0)
   ihdr.writeUInt32BE(h, 4)
   ihdr[8] = 8 // bit depth
   ihdr[9] = 2 // truecolor RGB
   const raw = Buffer.alloc((w * 3 + 1) * h)
   for (let y = 0; y < h; y++) {
      const row = y * (w * 3 + 1) // filter byte 0 at row start
      for (let x = 0; x < w; x++) {
         const t = x / w
         const u = y / h
         raw[row + 1 + x * 3] = Math.round(40 + 170 * t)
         raw[row + 2 + x * 3] = Math.round(90 + 80 * u)
         raw[row + 3 + x * 3] = Math.round(150 + 60 * (1 - t))
      }
   }
   return Buffer.concat([
      Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]),
      chunk("IHDR", ihdr),
      chunk("IDAT", deflateSync(raw)),
      chunk("IEND", Buffer.alloc(0)),
   ])
}

const RICH_TITLE = "How a small team rebuilt its reading app around one idea"
const RTL_TITLE = "مستقبل القراءة على الشاشات الصغيرة"

// The article every typography decision should be judged against: running
// prose long enough to scroll, subheads, a captioned figure, a pull quote,
// both list kinds, inline and block code, a table, a rule and outbound links —
// the elements a one-line "News." body never exercised.
function richBody(img: string): string {
   return [
      "<p>For years the reader did one thing well: it showed you the next article. Everything else — search, saved items, offline copies — grew around that single loop, and the loop itself barely changed. This is the story of what happened when the team finally looked at it again.</p>",
      "<p>The first discovery was that most people never opened the settings at all. Features that lived behind a long-press or a two-finger swipe were, for practical purposes, not there. The second was that nobody had judged the typography against a real article in months.</p>",
      `<figure><img src="${img}" width="960" height="540" alt="A blue-to-rose gradient standing in for a photograph"><figcaption>The lead image, self-hosted into the store and resized to the column.</figcaption></figure>`,
      "<h2>Starting from the column</h2>",
      "<p>A reading column is a small set of numbers: the size of the text, the length of a line, and the space between lines. Get those right and almost everything else is decoration. Get them wrong and no amount of decoration saves it.</p>",
      "<blockquote><p>The measure is the thing. Forty-five to seventy-five characters per line, and the eye stops noticing it is reading at all.</p></blockquote>",
      "<p>The team settled on three rules:</p>",
      "<ol><li>Defaults must work for the median reader on the median screen.</li><li>Every preference must preview itself before you commit to it.</li><li>No preference may change where an article starts.</li></ol>",
      "<h3>What they measured</h3>",
      "<ul><li>Time to the first scroll after opening an article.</li><li>How often people zoomed the whole page instead of the text.</li><li>Articles abandoned in the first screenful.</li></ul>",
      "<table><thead><tr><th>Setting</th><th>Before</th><th>After</th></tr></thead><tbody><tr><td>Text size</td><td>16.8px</td><td>user choice</td></tr><tr><td>Line length</td><td>680px</td><td>580 – 820px</td></tr><tr><td>Line height</td><td>1.65</td><td>1.5 – 1.85</td></tr></tbody></table>",
      "<p>The implementation was deliberately boring. A handful of CSS custom properties carry the choices, and the stylesheet reads them everywhere the column is drawn:</p>",
      "<pre><code>.srr-content {\n  font-size: var(--prose-size);\n  line-height: var(--prose-leading);\n}</code></pre>",
      "<p>Because the properties live on the root element, every surface that lays out prose — including the page that slides in during a swipe — inherits the same values, and a line never breaks in two different places. Inline code such as <code>--column-w</code> stays in the monospace voice.</p>",
      "<hr>",
      '<p>None of this is new. It is <a href="https://example.com/typography">old typographic advice</a>, applied late. The lesson the team wrote down was simpler: look at the real thing, at real length, before deciding anything about it.</p>',
   ].join("")
}

const RTL_BODY =
   "<p>تتغير طريقة القراءة عندما ينتقل النص من الورق إلى الشاشة. يصبح طول السطر وحجم الخط والمسافة بين الأسطر أهم من أي زخرفة.</p>" +
   "<p>هذه المقالة موجودة لاختبار اتجاه النص من اليمين إلى اليسار، وللتأكد من أن القارئ يعلن لغة المقالة الصحيحة بدلاً من وراثة الإنجليزية.</p>"

const DEAL_TITLE = "Cafetera Acme Power Espresso por solo 30,99 €"

// D140: the card an AI transform writes, published directly (no AI step):
// two offers split by a rule, then an in-store one (no buy link, a `where`).
function dealBody(img: string): string {
   const card = (price: string, old: string, off: string, note: string) =>
      `<section data-drr="card"><img data-drr="photo" src="${img}" alt="Cafetera">` +
      `<p data-drr="product">Cafetera Acme Power Espresso 20</p>` +
      `<p data-drr="prices"><span data-drr="price">${price}</span> <s data-drr="old">${old}</s> <span data-drr="discount">${off}</span></p>` +
      note +
      `<a data-drr="buy" href="https://example.com/oferta" target="_blank" rel="noopener noreferrer">Comprar</a></section>`
   return (
      card("30,99 €", "49,99 €", "-38%", `<p data-drr="note">(Los pasos están en el artículo original)</p>`) +
      `<hr data-drr="sep">` +
      card("19,99 €", "34,99 €", "-43%", "") +
      `<hr data-drr="sep">` +
      `<section data-drr="card"><img data-drr="photo" src="${img}" alt="Pizza">` +
      `<p data-drr="product">Pizza congelada 4 quesos</p>` +
      `<p data-drr="prices"><span data-drr="price">1,00 €</span></p>` +
      `<p data-drr="where">Mañana llega a las tiendas, solo en tienda.</p></section>`
   )
}

// D156: an article that opens on its summary card behind the Summary |
// Original switch. Its original is a release note long enough to be worth
// skipping; its summary is what a `summary` transform renders (a lead, the
// article's picture, points, figures, a step with its command, links), written
// into the member after the fetch (harness setSummary): the fixture has no
// Claude API to summarize with.
const SUMMARY_TITLE = "Version 3 of the build tool halves cold compiles"

function summaryOriginal(img: string): string {
   return [
      "<p>The third major release of the build tool landed this week after eighteen months of work, and its headline number is the one every team asked about: a cold build of a large monorepo now takes about half as long as it did on version 2.</p>",
      `<figure><img src="${img}" width="960" height="540" alt="A gradient standing in for the release's benchmark chart"></figure>`,
      "<p>The speed comes from two changes. The scheduler now starts compiling a package as soon as the interfaces it imports are known, instead of waiting for their whole implementation, and the on-disk cache stores compiled packages by the hash of their inputs, so a branch switch reuses work instead of redoing it.</p>",
      "<p>On the project's own benchmark, a 1,400-package repository, a cold build went from 11 minutes 40 seconds to 5 minutes 52 seconds on a 16-core machine, while peak memory rose from 24 GB to 32 GB. Incremental builds after a one-line change are unchanged at around four seconds.</p>",
      "<p>Upgrading is a single command, though the maintainers recommend clearing the old cache first, since version 3 cannot read it and will otherwise keep both on disk.</p>",
      "<p>Version 2 stays supported with security fixes until the end of next year. The full release notes and a migration guide are on the project's site.</p>",
   ].join("")
}

function summaryCard(img: string): string {
   return (
      `<section data-drr="summary">` +
      `<p data-drr="lead">Version 3 of the build tool cuts a cold build of a large monorepo roughly in half, by compiling packages as soon as their interfaces are known and caching them by the hash of their inputs.</p>` +
      `<img src="${img}" alt="A gradient standing in for the release's benchmark chart">` +
      `<ul data-drr="points">` +
      `<li>The scheduler starts on a package once the interfaces it imports are known.</li>` +
      `<li>The cache keys compiled packages by their inputs' hash, so a branch switch reuses work.</li>` +
      `<li>Incremental builds after a one-line change are unchanged, at around four seconds.</li>` +
      `</ul>` +
      `<table data-drr="figures">` +
      `<tr><th>Cold build</th><td>11 minutes 40 seconds → 5 minutes 52 seconds</td></tr>` +
      `<tr><th>Benchmark</th><td>1,400-package repository</td></tr>` +
      `<tr><th>Peak memory</th><td>24 GB → 32 GB</td></tr>` +
      `<tr><th>Version 2</th><td>security fixes until the end of next year</td></tr>` +
      `</table>` +
      `<ol data-drr="steps"><li data-drr="step">Clear the old cache, then upgrade:` +
      `<pre data-drr="code"><code>build cache clean &amp;&amp; build self-update 3</code></pre></li></ol>` +
      `<ul data-drr="links"><li><a href="https://example.com/build/v3">Release notes and migration guide ↗</a></li></ul>` +
      `</section>`
   )
}

interface StateLike {
   instance: string
   last_id: number
   feeds: Record<string, { title: string; tag: string; ferr: string }>
   saved: number[]
   watch: Record<string, unknown>
}
interface CardLike {
   id: number
   f: number
   t: string
}
interface PageLike {
   cards: CardLike[]
   more_older: boolean
}

// GET or POST one read-API route through the serve's proxy; throws with the
// status and body on anything but a 2xx.
async function api<T>(d: DrrServe, path: string, body?: unknown): Promise<T> {
   const r = await fetch(
      d.baseUrl + path,
      body === undefined
         ? undefined
         : { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) },
   )
   if (!r.ok) throw new Error(`${body === undefined ? "GET" : "POST"} /${path}: HTTP ${r.status} ${await r.text()}`)
   return (await r.json()) as T
}

// The state and every card of the `all` lane, newest first (the fixture fits
// one page).
async function readBack(d: DrrServe): Promise<{ st: StateLike; i: string; cards: CardLike[] }> {
   const st = await api<StateLike>(d, "api/state")
   const i = encodeURIComponent(st.instance)
   const page = await api<PageLike>(d, `api/list?lane=all&unread=0&at=newest&limit=100&i=${i}`)
   expect(page.more_older).toBe(false)
   return { st, i, cards: page.cards }
}

const gen = process.env.DRR_DESIGN_GEN ? it : it.skip

describe("design fixture data dir", () => {
   gen("generates a curated drr data dir + design.json", async () => {
      // Regenerate from scratch: a leftover dir from an aborted run would keep
      // its feeds and articles. No serve runs over OUT yet (D38).
      rmSync(OUT, { recursive: true, force: true })

      // Every feed's title and items by path, for the staged fetch below.
      const catalog: Record<string, { title: string; items: Item[] }> = {}
      const feed = (path: string, title: string, items: Item[]): string => {
         catalog[path] = { title, items }
         return rss(title, items)
      }
      const feeds = await feedServer({
         // The three items of 20 to 26 hours fill the list below the deal, so the
         // right-to-left article, the oldest, sits below the fold of the desktop
         // reader-summary shot, the README's screenshot.
         "/tech.xml": feed("/tech.xml", "Tech Daily", [
            { title: "Compilers are back", body: "<p>Body one.</p>", guid: "t1", ageH: 5 },
            { title: LONG_TITLE, body: "<p>Long.</p>", guid: "t2", ageH: 4 },
            { title: "A field guide to flaky tests", body: "<p>Flaky.</p>", guid: "t3", ageH: 22 },
         ]),
         "/news.xml": feed("/news.xml", "World News", [
            { title: "Election results", body: "<p>News.</p>", guid: "n1", ageH: 2 },
            { title: "Markets steady after the rate decision", body: "<p>Markets.</p>", guid: "n2", ageH: 20 },
         ]),
         "/food.xml": feed("/food.xml", "Cooking Weekly", [
            { title: "Best bread", body: "<p>Bread.</p>", guid: "f1", ageH: 10 },
            { title: "Weeknight lentil soup", body: "<p>Soup.</p>", guid: "f2", ageH: 26 },
         ]),
         "/deal.png": { body: gradientPng(640, 480), type: "image/png" },
         "/lead.png": { body: gradientPng(960, 540), type: "image/png" },
         "/gone.xml": feed("/gone.xml", "Soon Deleted", [
            { title: "Vanishing source", body: "<p>Gone.</p>", guid: "g1", ageH: 28 },
         ]),
         // /broken.xml resolves validly (empty) at `feed add` time — the backend
         // rejects an unresolvable add — then gets removed below so `drr fetch`
         // 404s and records the ferr.
         "/broken.xml": rss("Broken Feed", []),
      })
      // The long-read feed references the image by the feed server's URL, which
      // is only known once the server is up; #selfhost then copies it into the
      // data dir's assets/ so the harness never depends on the server again.
      feeds.set(
         "/longreads.xml",
         feed("/longreads.xml", "Long Reads", [
            { title: RICH_TITLE, body: richBody(`${feeds.url}/lead.png`), guid: "l1", ageH: 6 },
            { title: RTL_TITLE, body: RTL_BODY, guid: "l2", ageH: 30 },
            { title: SUMMARY_TITLE, body: summaryOriginal(`${feeds.url}/lead.png`), guid: "l3", ageH: 12 },
         ]),
      )

      feeds.set(
         "/deals.xml",
         feed("/deals.xml", "Deals", [
            { title: DEAL_TITLE, body: dealBody(`${feeds.url}/deal.png`), guid: "d1", ageH: 18 },
         ]),
      )

      const d = await startDrr({ dir: OUT })
      try {
         // tech + food share a tag (a multi-feed tag group); news untagged; gone
         // gets removed below; broken 404s → ferr.
         await d.drr("feed", "add", "-t", "Tech Daily", "-g", "topics", "-u", `${feeds.url}/tech.xml`)
         await d.drr("feed", "add", "-t", "World News", "-u", `${feeds.url}/news.xml`)
         await d.drr("feed", "add", "-t", "Cooking Weekly", "-g", "topics", "-u", `${feeds.url}/food.xml`)
         await d.drr("feed", "add", "-t", "Soon Deleted", "-u", `${feeds.url}/gone.xml`)
         await d.drr("feed", "add", "-t", "Broken Feed", "-u", `${feeds.url}/broken.xml`)
         await d.drr(
            "feed",
            "add",
            "-t",
            "Long Reads",
            "-u",
            `${feeds.url}/longreads.xml`,
            "-p",
            "#default",
            "-p",
            "#selfhost",
         )
         await d.drr("feed", "add", "-t", "Deals", "-u", `${feeds.url}/deals.xml`, "-p", "#default", "-p", "#selfhost")
         await d.drr("watch", "set", WATCH_RULE, WATCH_SPEC)
         feeds.remove("/broken.xml") // now 404s → drr fetch records the ferr
         // Fetch oldest first: each round serves only the items at least that
         // old (the ones already stored are skipped by guid), so the ids, and
         // with them the list, follow the publication dates across feeds.
         const ages = [...new Set(Object.values(catalog).flatMap((f) => f.items.map((i) => i.ageH)))].sort(
            (a, b) => b - a,
         )
         for (const age of ages) {
            for (const [path, f] of Object.entries(catalog)) feeds.set(path, rss(f.title, f.items, age))
            await d.drr("fetch")
         }

         // ★ Saved lives on the server now: seed it through the API, as the
         // reader would (two long reads, so the lane shows both kinds).
         const first = await readBack(d)
         const idOf = (cards: CardLike[], t: string) => cards.find((c) => c.t === t)?.id
         const richPos = idOf(first.cards, RICH_TITLE)
         const rtlPos = idOf(first.cards, RTL_TITLE)
         expect(richPos).toBeTypeOf("number")
         expect(rtlPos).toBeTypeOf("number")
         const dealPos = idOf(first.cards, DEAL_TITLE)
         expect(dealPos).toBeTypeOf("number")
         const summaryPos = idOf(first.cards, SUMMARY_TITLE)
         expect(summaryPos).toBeTypeOf("number")
         // The card shows the article's own picture by its self-hosted key, as
         // a summary of a #selfhost feed does.
         const sumKey = (await api<{ c: string }>(d, `api/article/${summaryPos}?i=${first.i}`)).c.match(
            /src="(assets\/[0-9a-f]{2}\/[0-9a-f]{16}\.png)"/,
         )?.[1]
         expect(sumKey).toBeTypeOf("string")
         await setSummary(OUT, summaryPos!, summaryCard(sumKey!))
         for (const id of [richPos!, rtlPos!]) await api(d, `api/saved?i=${first.i}`, { id, saved: true })

         // Removing the "gone" feed deletes its articles (spec §3.5): their ids
         // stay allocated and unused, the gap a position-based target would trip on.
         const goneId = Object.entries(first.st.feeds).find(([, f]) => f.title === "Soon Deleted")?.[0]
         expect(goneId).toBeTypeOf("string")
         await d.drr("feed", "rm", goneId!, "--force")

         const { st, i, cards } = await readBack(d)
         const ferrToken = Object.entries(st.feeds).find(([, f]) => f.ferr !== "")?.[0]
         const longTitlePos = idOf(cards, LONG_TITLE)
         const newestPos = cards[0]?.id

         // Diagnostics (streamed during the gated run) so the derivation is auditable.
         console.log("[design-fixture] feeds:", JSON.stringify(st.feeds))
         console.log("[design-fixture] cards:", cards.map((c) => `${c.id}:f${c.f}:${c.t.slice(0, 18)}`).join(" | "))
         console.log("[design-fixture] derived:", {
            ferrToken,
            goneId,
            longTitlePos,
            richPos,
            rtlPos,
            dealPos,
            summaryPos,
            newestPos,
         })

         // Arrival follows publication: the newest-first list ascends in age.
         const ageOf = new Map(Object.values(catalog).flatMap((f) => f.items.map((i) => [i.title, i.ageH] as const)))
         const listAges = first.cards.map((c) => ageOf.get(c.t))
         expect(listAges.every((a) => a !== undefined)).toBe(true)
         expect(listAges).toEqual([...listAges].sort((a, b) => a! - b!))
         expect(first.cards).toHaveLength(12)
         expect(cards).toHaveLength(11) // the gone feed's one article left with it
         expect(cards.findIndex((c) => c.t === RTL_TITLE)).toBe(cards.length - 1) // the oldest, under the fold
         expect(cards.some((c) => c.f === Number(goneId))).toBe(false)
         expect(st.last_id).toBeGreaterThan(cards.length - 1) // the gap: more ids allocated than articles left
         expect(ferrToken).toBeTypeOf("string")
         expect(st.feeds[ferrToken!].title).toBe("Broken Feed")
         expect(st.feeds[ferrToken!].tag).toBe("")
         expect(Object.values(st.feeds).filter((f) => f.tag === "topics")).toHaveLength(2)
         expect(longTitlePos).toBeTypeOf("number")
         expect(newestPos).toBe(Math.max(...cards.map((c) => c.id)))
         expect(st.saved).toEqual([richPos, rtlPos])
         expect(Object.keys(st.watch)).toEqual([WATCH_RULE])
         const hits = await api<PageLike>(
            d,
            `api/list?lane=${encodeURIComponent("w:" + WATCH_RULE)}&unread=0&at=newest&limit=100&i=${i}`,
         )
         expect(hits.cards.map((c) => c.t).sort()).toEqual(["Best bread", "Compilers are back"])

         // The lead image must actually have been self-hosted — a rich article
         // whose image points back at a dead feed server grounds nothing — and
         // served by drr serve's /assets/ route.
         const rich = await api<{ c: string }>(d, `api/article/${richPos}?i=${i}`)
         const key = rich.c.match(/src="(assets\/[0-9a-f]{2}\/[0-9a-f]{16}\.png)"/)?.[1]
         expect(key).toBeTypeOf("string")
         const img = await fetch(d.baseUrl + key)
         expect(img.status).toBe(200)
         expect(img.headers.get("content-type")).toBe("image/png")

         expect(await d.drr("store", "check")).toMatch(/^store check: ok/m)

         // The summarized article answers with its card (the member was rewritten
         // before anything asked for it).
         const sum = await api<{ s?: string }>(d, `api/article/${summaryPos}?i=${i}`)
         expect(sum.s).toContain('data-drr="lead"')

         const targets = {
            sampleTag: "topics",
            ferrToken,
            longTitlePos,
            richPos,
            rtlPos,
            dealPos,
            summaryPos,
            newestPos,
         }
         writeFileSync(join(OUT, "design.json"), JSON.stringify(targets, null, 2))
         expect(JSON.parse(readFileSync(join(OUT, "design.json"), "utf8"))).toEqual(targets)
      } finally {
         await d.stop() // the fixture is the caller's dir: stop() leaves it in place
         await feeds.close()
      }
      expect(existsSync(join(OUT, "drr.db"))).toBe(true)
   })
})

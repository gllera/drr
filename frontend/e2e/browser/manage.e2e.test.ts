// The management surfaces, driven through the real reader (admin-integration
// design §4; D82), in the Settings page since D206: Settings ›
// Feeds and the one feed card — the editor with its status and Content lines,
// drawn in place of the list — Settings › Store & data's store check and
// Fetch all, Settings › Configuration (the whole configuration as YAML,
// D204), the session prompt landing above the open page, and the reader's
// refusal to be framed. There is no admin page any more: every management
// action is a page over the reader, writing through the reader's own
// transport, and every mutation ends in a refresh — which is how the list
// learns of a renamed, added or deleted feed, with no reload.
// Settings › Recipes is settings-recipes.e2e.test.ts's.
//
// One data dir for the file (D38), so the cases build on each other in order:
// feed 0 ("Alpha") is renamed, feed 1 ("Beta") is added then deleted, Fetch
// all runs over what is left, and the Configuration section renames feed 0
// twice more: in the whole text, then in the folding editor (a third,
// discarded edit, and a fourth, undone after its error link, rename nothing).
import type { Browser, Page } from "puppeteer"
import { afterAll, beforeAll, describe, expect, it } from "vitest"

import { startDrr, type DrrServe } from "../drr-serve"
import { nItems, pubDate, rssFeed } from "../fixtures"
import { feedServer, type FeedServer } from "../harness"
import {
   BOX,
   CONFIG,
   arrowAt,
   chord,
   clickArrow,
   clickConfigButton,
   hintAt,
   marginDrawn,
   mountEditor,
   rowOf,
   selectIn,
   type EditorWindow,
} from "./config-kit"
import { launchBrowser, waitList, withPage } from "./helpers"
import { api, frames, mark, openLaneSheet, openPage, openSettings, quiet, since, sleep, waitLogged } from "./kit"

// The auth proxy's sign-in page, served where a session-expired redirect lands.
const LOGIN = {
   status: 200,
   contentType: "text/html; charset=utf-8",
   body: "<!doctype html><title>Sign in</title><p id=signin>Sign in</p>",
}

// An RSS 2.0 document with a <channel>: the add case reads the feed's title
// off the wire (POST /api/resolve), and fixtures.ts's rssFeed() nests its
// items in <feed>, which the parser reads items from but no feed title.
const rss2 = (title: string, items: Array<{ title: string; link: string; guid: string; pubDate: string }>) =>
   `<?xml version="1.0" encoding="UTF-8"?>\n<rss version="2.0"><channel><title>${title}</title>` +
   `<link>http://example.com</link><description>${title} feed</description>` +
   items
      .map(
         (it) =>
            `<item><title>${it.title}</title><link>${it.link}</link><guid isPermaLink="false">${it.guid}</guid>` +
            `<pubDate>${it.pubDate}</pubDate><description>${it.title}</description></item>`,
      )
      .join("") +
   `</channel></rss>`

// Settings (D206): the page, a section's host (it carries the
// old dialog's class: `maintenance` for Store & data, `config`, …), the feed
// editor drawn in place of Settings › Feeds' list, and the confirm stacked
// over the page.
const PAGE = "dialog.srr-settings[open]"
const section = (id: string) => `${PAGE} section.srr-settings-section[data-section="${id}"]`
const FEEDS = section("feeds")
const EDITOR = `${FEEDS} div.feed-editor`
const STORE = section("store")
const CONFIRM = "dialog.srr-mdlg.confirm-dialog[open]"

// What `sel` names is on the page and, when `title` is given, its first
// heading reads it ("Edit feed #0", "Add feed").
const waitAt = (p: Page, sel: string, title?: string) =>
   p.waitForFunction(
      (s, t) => {
         const d = document.querySelector(s)
         return !!d && (t === undefined || d.querySelector("h3")?.textContent === t)
      },
      { timeout: 20_000 },
      sel,
      title,
   )
const waitGone = (p: Page, sel: string) =>
   p.waitForFunction((s) => !document.querySelector(s), { timeout: 20_000 }, sel)

// Click the button labelled `label` inside `sel` (the editor's footer
// buttons are told apart by text: "Save", "Add feed", "Delete", "Cancel").
// Throws when the scope or the button is missing.
const clickButton = (p: Page, sel: string, label: string) =>
   p.evaluate(
      (s, l) => {
         const d = document.querySelector(s)
         if (!d) throw new Error(`no ${s}`)
         const btn = [...d.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === l)
         if (!btn) throw new Error(`${s} has no "${l}" button`)
         btn.click()
      },
      sel,
      label,
   )

// Settings › Store & data's panel headed `title`: its button labelled `label`
// clicked, or its <pre class="log"> read.
const clickPanelButton = (p: Page, title: string, label: string) =>
   p.evaluate(
      (s, t, l) => {
         const panel = [...document.querySelectorAll(`${s} section.panel`)].find(
            (e) => e.querySelector("h3")?.textContent === t,
         )
         if (!panel) throw new Error(`no Store & data panel "${t}"`)
         const btn = [...panel.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === l)
         if (!btn) throw new Error(`panel "${t}" has no "${l}" button`)
         btn.click()
      },
      STORE,
      title,
      label,
   )
const panelLog = (p: Page, title: string) =>
   p.evaluate(
      (s, t) => {
         const panel = [...document.querySelectorAll(`${s} section.panel`)].find(
            (e) => e.querySelector("h3")?.textContent === t,
         )
         return panel?.querySelector("pre.log")?.textContent ?? null
      },
      STORE,
      title,
   )

const $value = (p: Page, sel: string) => p.$eval(sel, (e) => (e as HTMLInputElement).value)
// Settings › Feeds' row of feed `id`, its title alone (the row also carries
// a source chip and the URL's host); null when the list has no such row.
const rowTitle = (p: Page, id: number) =>
   p.evaluate(
      (s, i) => document.querySelector(`${s} a.srr-manage-row[data-value="${i}"] .srr-row-title`)?.textContent ?? null,
      FEEDS,
      id,
   )
const waitRowTitle = (p: Page, id: number, want: string) =>
   p.waitForFunction(
      (s, i, w) => document.querySelector(`${s} a.srr-manage-row[data-value="${i}"] .srr-row-title`)?.textContent === w,
      { timeout: 20_000 },
      FEEDS,
      id,
      want,
   )
// Settings closed from a section: on a phone (this file's viewport), Escape
// goes up to the section list, and again closes the page.
const closeSettings = async (p: Page) => {
   await p.keyboard.press("Escape")
   await p.waitForSelector(`${PAGE} .srr-settings-nav:not([hidden])`)
   await p.keyboard.press("Escape")
   await waitGone(p, PAGE)
}
// Open feed `id`'s editor from Settings › Feeds' list.
const openFeed = async (p: Page, id: number) => {
   await openSettings(p, "feeds")
   await p.waitForSelector(`${FEEDS} a.srr-manage-row[data-value="${id}"]`)
   await p.click(`${FEEDS} a.srr-manage-row[data-value="${id}"]`)
   await waitAt(p, EDITOR, `Edit feed #${id}`)
}
// The feed card's readouts in document order, as feed-health.ts builds them
// and the editor seats them: the status block in the head beside the title
// (one line, its timestamps in a detail panel), then the Content line, then
// the notes block (the error box, "N new articles") — "status", "content",
// "notes" when all three stand.
const cardReadouts = (p: Page) =>
   p.$$eval(
      [
         `${EDITOR} > .card-head > h3 + div.srr-feed-status`,
         `${EDITOR} > p.srr-info-content`,
         `${EDITOR} > div.srr-status-notes`,
      ].join(", "),
      (els) =>
         els.map((e) =>
            e.matches(".srr-feed-status") ? "status" : e.matches(".srr-info-content") ? "content" : "notes",
         ),
   )
// Until the Configuration editor's live check (D214) has answered on the text with
// `status`: from then until the text changes, no check is in flight or due.
const checkedAs = (p: Page, status: string) =>
   p.waitForFunction(
      (s, t) => document.querySelector(`${s} .srr-config-status`)?.textContent === t,
      { timeout: 20_000 },
      CONFIG,
      status,
   )

// The height of the box's lines (its scrollHeight less its padding, measured
// with the box shorter than its text: a box taller than its text has its own
// height as its scrollHeight), its rows, and its computed line height.
const linesHeight = (p: Page) =>
   p.$eval(BOX, (e) => {
      const t = e as HTMLTextAreaElement
      const cs = getComputedStyle(t)
      const was = t.style.height
      t.style.height = "3em"
      const tall = t.scrollHeight - parseFloat(cs.paddingTop) - parseFloat(cs.paddingBottom)
      t.style.height = was
      return { tall, rows: t.value.split("\n").length, lh: parseFloat(cs.lineHeight) }
   })
// The editor fills the section, and the section the page's main below its
// heading, to its padding (D206): as wide as the main (no 60rem
// cap), down to its foot, the main not scrolling, Review changes on screen.
const expectFills = async (p: Page) => {
   const fit = await p.$eval(CONFIG, (s) => {
      const main = s.parentElement!
      const cs = getComputedStyle(main)
      const m = main.getBoundingClientRect()
      const r = s.getBoundingClientRect()
      const review = [...s.querySelectorAll("button")].find((b) => b.textContent === "Review changes")!
      const edit = s.querySelector(".srr-config-edit")!.getBoundingClientRect()
      return {
         width: r.width - (m.width - parseFloat(cs.paddingLeft) - parseFloat(cs.paddingRight)),
         foot: m.bottom - parseFloat(cs.paddingBottom) - r.bottom,
         editFoot: r.bottom - edit.bottom,
         scrolls: main.scrollHeight > main.clientHeight,
         review: review.getBoundingClientRect().bottom,
         ih: window.innerHeight,
      }
   })
   expect(Math.abs(fit.width)).toBeLessThanOrEqual(1)
   expect(Math.abs(fit.foot)).toBeLessThanOrEqual(1)
   expect(Math.abs(fit.editFoot)).toBeLessThanOrEqual(1)
   expect(fit.scrolls).toBe(false)
   expect(fit.review).toBeLessThanOrEqual(fit.ih)
}

describe("browser: the management dialogs", () => {
   let d: DrrServe
   let feeds: FeedServer
   let browser: Browser

   beforeAll(async () => {
      d = await startDrr()
      feeds = await feedServer({
         "/a.xml": rssFeed("Alpha", nItems(2, "a")),
         "/b.xml": rss2("Beta", [
            { title: "b title 0", link: "http://example.com/b/0", guid: "b-0", pubDate: pubDate(10) },
         ]),
         // A third-party page that frames the reader (the last case).
         "/framed.html": {
            body: `<!doctype html><title>framed</title><iframe src="${d.baseUrl}" width="600" height="400"></iframe>`,
            type: "text/html; charset=utf-8",
         },
      })
      await d.drr("feed", "add", "-t", "Alpha", "-u", `${feeds.url}/a.xml`) // feed id 0
      await d.drr("fetch", "-i", "0")
      browser = await launchBrowser()
   })

   afterAll(async () => {
      await browser?.close()
      await d?.stop()
      await feeds?.close()
   })

   const open = () => openPage(browser, d.baseUrl, { wait: waitList })

   // D82: the feed card is the editor, headed by the title with the status
   // block beside it, the Content line and the notes under them before the
   // fields, and "Fetch now" in the footer after Preview; Settings › Feeds
   // draws it in place of its list (D206). The
   // save asks for a refresh, and the list re-titles its row from the new
   // state, as the lane sheet does once Settings closes — no reload, no admin
   // page.
   it("the feed card carries the status and Content lines, and its save renames the feed with the list and the lane sheet following", async () => {
      const [page, close] = await open()
      try {
         await openFeed(page, 0)
         expect(await $value(page, `${EDITOR} #srr-feed-url`)).toBe(`${feeds.url}/a.xml`)
         expect(await $value(page, `${EDITOR} #srr-feed-title`)).toBe("Alpha")
         expect(await cardReadouts(page)).toEqual(["status", "content", "notes"])
         // "Fetch now" is a footer button, right after Preview: Delete,
         // Preview, Fetch now, Cancel, Save.
         expect(await page.$eval(`${EDITOR} .row .srr-info-fetch`, (e) => e.textContent)).toBe("Fetch now")
         expect(await page.$$eval(`${EDITOR} > .row > button`, (bs) => bs.map((b) => b.textContent))).toEqual([
            "Delete",
            "Preview",
            "Fetch now",
            "Cancel",
            "Save",
         ])
         // The head (the title with the status block beside it) comes first,
         // then the Content line and the notes, then the fields and the
         // Advanced fold, then the footer row.
         expect(
            await page.$eval(EDITOR, (ed) => {
               const order = [...ed.children].map((c) =>
                  c.matches("div.card-head")
                     ? c.children.length === 2 &&
                       c.children[0].matches("h3") &&
                       c.children[1].matches("div.srr-feed-status")
                        ? "head"
                        : "head?"
                     : c.matches("p.srr-info-content")
                       ? "content"
                       : c.matches("div.srr-status-notes")
                         ? "notes"
                         : c.matches("details.adv")
                           ? "adv"
                           : c.matches("div.row")
                             ? "row"
                             : "",
               )
               return order.filter(Boolean).join(" ")
            }),
         ).toBe("head content notes adv row")
         // The status word is a button: a tap opens the timestamps' detail
         // panel, a tap elsewhere in the page closes it.
         const detail = () =>
            page.$eval(EDITOR, (ed) => {
               const b = ed.querySelector<HTMLButtonElement>("button.srr-info-health")!
               const d = ed.querySelector<HTMLElement>("#srr-feed-health-detail")!
               return {
                  word: b.firstChild?.textContent,
                  expanded: b.getAttribute("aria-expanded"),
                  hidden: d.hidden,
                  rows: [...d.querySelectorAll("dt")].map((e) => e.textContent),
               }
            })
         expect(await detail()).toMatchObject({ expanded: "false", hidden: true })
         await page.click(`${EDITOR} button.srr-info-health`)
         expect(await detail()).toMatchObject({
            expanded: "true",
            hidden: false,
            rows: ["Last fetched", "Last new article", "Latest published"],
         })
         await page.click(`${EDITOR} > .card-head > h3`)
         expect(await detail()).toMatchObject({ expanded: "false", hidden: true })
         // The old card's "Edit feed…" button is gone with the card (D82).
         expect(await page.$(`${EDITOR} .srr-info-edit`)).toBeNull()

         await page.$eval(`${EDITOR} #srr-feed-title`, (e) => ((e as HTMLInputElement).value = ""))
         await page.type(`${EDITOR} #srr-feed-title`, "Alpha Prime")
         const at = mark(d)
         await clickButton(page, EDITOR, "Save")
         await waitGone(page, EDITOR)
         await waitRowTitle(page, 0, "Alpha Prime")
         expect(since(d, at, /^PUT \/api\/feeds\/0$/)).toHaveLength(1)
         expect((await api(d).state()).feeds["0"].title).toBe("Alpha Prime")
         // Settings closes, and the lane sheet has it.
         await closeSettings(page)
         await openLaneSheet(page)
         expect(await page.$eval('.srr-picker-filter a[data-value="0"] .srr-row-title', (e) => e.textContent)).toBe(
            "Alpha Prime",
         )
      } finally {
         await close()
      }
   })

   // The Advanced fold's "Check at most every" chips (D135): a tap on
   // 6 h saves check_minutes 360, and the reopened card shows it pressed with
   // the fold open (a non-default value opens it).
   it("the feed card's Check at most every chips save 6 h and reopen on it", async () => {
      const [page, close] = await open()
      try {
         const chips = `${EDITOR} div.tag-chips[aria-label="Check at most every"] button`
         const pressed = () =>
            page.$$eval(chips, (bs) => bs.map((b) => [b.textContent, b.getAttribute("aria-pressed")] as const))
         await openFeed(page, 0)
         await page.click(`${EDITOR} details.adv > summary`)
         expect(await pressed()).toEqual([
            ["drr decides", "true"],
            ["1 h", "false"],
            ["6 h", "false"],
            ["24 h", "false"],
         ])
         // The third chip is "6 h" (pinned by the list above): a real click
         // proves it is visible and clickable in the layout.
         await page.click(`${chips}:nth-of-type(3)`)
         expect((await pressed()).find(([t]) => t === "6 h")![1]).toBe("true")
         await clickButton(page, EDITOR, "Save")
         await waitGone(page, EDITOR)

         const ov = (await (await fetch(d.baseUrl + "api/overview")).json()) as { feeds: Record<string, unknown>[] }
         expect(ov.feeds.find((f) => String(f.id) === "0")).toMatchObject({ check_minutes: 360 })

         await page.click(`${FEEDS} a.srr-manage-row[data-value="0"]`)
         await waitAt(page, EDITOR, "Edit feed #0")
         expect(await page.$eval(`${EDITOR} details.adv`, (e) => (e as HTMLDetailsElement).open)).toBe(true)
         expect((await pressed()).find(([t]) => t === "6 h")![1]).toBe("true")
      } finally {
         await close()
      }
   })

   // Settings › Feeds' "Add feed…" opens the empty, URL-first editor in place;
   // Enter in the URL field probes it (POST /api/resolve) and the wire's own
   // title fills in. The list holds every feed, so the never-fetched new row
   // is there to tap: its tap opens that feed's card, which still carries all
   // three readouts (built from the state's feed), and Cancel goes back to
   // the list.
   it("Settings › Feeds adds a feed from its URL", async () => {
      const [page, close] = await open()
      try {
         await openSettings(page, "feeds")
         await clickButton(page, `${FEEDS} .srr-feeds-head`, "Add feed…")
         await waitAt(page, EDITOR, "Add feed")
         expect(await $value(page, `${EDITOR} #srr-feed-title`)).toBe("")
         await page.type(`${EDITOR} #srr-feed-url`, `${feeds.url}/b.xml`)
         const at = mark(d)
         await page.keyboard.press("Enter")
         await waitLogged(d, at, /^POST \/api\/resolve$/)
         await page.waitForFunction(
            (s) => document.querySelector<HTMLInputElement>(`${s} #srr-feed-title`)?.value === "Beta",
            { timeout: 20_000 },
            EDITOR,
         )

         await clickButton(page, EDITOR, "Add feed")
         await waitGone(page, EDITOR)
         await waitRowTitle(page, 1, "Beta")
         expect(since(d, at, /^POST \/api\/feeds$/)).toHaveLength(1)
         expect((await api(d).state()).feeds["1"]).toMatchObject({ title: "Beta" })

         await page.click(`${FEEDS} a.srr-manage-row[data-value="1"]`)
         await waitAt(page, EDITOR, "Edit feed #1")
         expect(await $value(page, `${EDITOR} #srr-feed-url`)).toBe(`${feeds.url}/b.xml`)
         expect(await cardReadouts(page)).toEqual(["status", "content", "notes"])
         await clickButton(page, EDITOR, "Cancel")
         await waitGone(page, EDITOR)
         expect(await page.$(`${FEEDS} .srr-feeds-list`)).not.toBeNull()
      } finally {
         await close()
      }
   })

   // Delete confirms in a dialog stacked over the page; Cancel keeps the
   // feed and the editor; the confirm's Delete removes the feed, the editor
   // goes, and the refresh drops the row.
   it("Delete through the editor asks first", async () => {
      const [page, close] = await open()
      try {
         await openFeed(page, 1)
         expect(await page.$(`${EDITOR} button.btn.danger.delete-left`)).not.toBeNull()

         await clickButton(page, EDITOR, "Delete")
         await waitAt(page, CONFIRM)
         expect(await page.$eval(`${CONFIRM} .confirm-msg`, (e) => e.textContent)).toContain('"Beta"')
         const before = mark(d)
         await clickButton(page, CONFIRM, "Cancel")
         await waitGone(page, CONFIRM)
         expect(await page.$(EDITOR)).not.toBeNull()
         expect((await api(d).state()).feeds["1"]).toMatchObject({ title: "Beta" })
         expect(since(d, before, /^DELETE /)).toEqual([])

         await clickButton(page, EDITOR, "Delete")
         await waitAt(page, CONFIRM)
         await clickButton(page, CONFIRM, "Delete")
         await waitGone(page, CONFIRM)
         await waitGone(page, EDITOR)
         await page.waitForSelector(`${FEEDS} .srr-feeds-list`)
         await page.waitForFunction(
            (s) => !document.querySelector(`${s} a.srr-manage-row[data-value="1"]`),
            {
               timeout: 20_000,
            },
            FEEDS,
         )
         expect(await rowTitle(page, 0)).toBe("Alpha Prime")
         expect(since(d, before, /^DELETE \/api\/feeds\/1$/)).toHaveLength(1)
         expect(Object.keys((await api(d).state()).feeds)).toEqual(["0"])
      } finally {
         await close()
      }
   })

   it("Store & data checks the store, streams Fetch all and links the exports", async () => {
      const [page, close] = await open()
      try {
         await openSettings(page, "store")
         // The panels fed by the overview (the Duplicate window among them)
         // join once the snapshot is in hand.
         await page.waitForSelector(`${STORE} input.dedup-in`)
         expect(await page.$$eval(`${STORE} section.panel > h3`, (els) => els.map((e) => e.textContent))).toEqual([
            "Fetch",
            "Duplicate window",
            "OPML",
            "Store check",
            "Generation",
            "About",
         ])
         const labels = await page.$$eval(`${STORE} button`, (els) => els.map((e) => e.textContent))
         for (const l of ["Fetch all", "Import OPML", "Export OPML", "Export config (JSON)", "Save", "Check store"])
            expect(labels, `button ${l}`).toContain(l)

         // Store check: the real route (POST /api/store/check), read-only.
         const at = mark(d)
         await clickPanelButton(page, "Store check", "Check store")
         await page.waitForFunction(
            (s) =>
               [...document.querySelectorAll(`${s} section.panel`)]
                  .find((e) => e.querySelector("h3")?.textContent === "Store check")
                  ?.querySelector("pre.log")
                  ?.textContent?.includes("store check: ok"),
            { timeout: 20_000 },
            STORE,
         )
         expect(await panelLog(page, "Store check")).not.toContain("FAILED")
         expect(since(d, at, /^POST \/api\/store\/check$/)).toHaveLength(1)

         // Fetch all: the per-feed log, one line for feed 0, then "done.".
         await clickPanelButton(page, "Fetch", "Fetch all")
         await page.waitForFunction(
            (s) =>
               [...document.querySelectorAll(`${s} section.panel`)]
                  .find((e) => e.querySelector("h3")?.textContent === "Fetch")
                  ?.querySelector("pre.log")
                  ?.textContent?.endsWith("done.\n"),
            { timeout: 60_000 },
            STORE,
         )
         const log = (await panelLog(page, "Fetch")) ?? ""
         expect(log).toMatch(/^#0 Alpha Prime: \d+ new\n/)
         expect(log).not.toContain("ERROR")
         expect(since(d, at, /^POST \/api\/fetch(\?|$)/)).toHaveLength(1)

         // The exports are plain navigations to /api/export (Go's own tests
         // cover the documents); here, the two buttons by their labels.
         expect(
            await page.$$eval(`${STORE} button`, (els) =>
               els.map((e) => e.textContent).filter((t) => t?.startsWith("Export")),
            ),
         ).toEqual(["Export OPML", "Export config (JSON)"])
      } finally {
         await close()
      }
   })

   // D204, D206: Settings › Configuration opens the whole
   // configuration as YAML (GET /api/config); a title changed in the text is
   // reviewed as one change (POST /api/config/plan) and applied
   // (POST /api/config/apply), the refresh follows (GET /api/state), and the
   // section shows the applied document, read again and folded again
   // (D209). Escape with the text edited asks first,
   // in the real browser's key handling. The default viewport is under the
   // split breakpoint: the phone's layout.
   it("Configuration edits a feed's title in the YAML, reviews it and applies it", async () => {
      const [page, close] = await open()
      try {
         await openSettings(page, "config")
         await page.waitForSelector(`${CONFIG} .srr-config-editor`)
         // The editor fills the section, and the section the page below its heading.
         await expectFills(page)
         // Nothing folded, the box is the whole document, and an input event
         // over the whole value maps one to one.
         await clickConfigButton(page, "Expand all")
         const yaml = await $value(page, BOX)
         expect(yaml).toMatch(/^# drr configuration\. /)
         expect(yaml).toContain("    title: Alpha Prime\n")

         await page.$eval(BOX, (e) => {
            const t = e as HTMLTextAreaElement
            t.value = t.value.replace("    title: Alpha Prime\n", "    title: Alpha Configured\n")
            t.dispatchEvent(new Event("input", { bubbles: true }))
         })
         await page.focus(BOX)
         await page.keyboard.press("Escape")
         await page.waitForSelector(`${CONFIG} .srr-config-discard:not([hidden])`)
         await clickConfigButton(page, "Keep editing")
         expect(await $value(page, BOX)).toContain("    title: Alpha Configured\n")
         expect(await page.$(`${CONFIG} .srr-config-discard:not([hidden])`)).toBeNull()

         // The live check (D214) has checked the text: Review's is the one plan after `at`.
         await checkedAs(page, "No errors · 1 change")
         const at = mark(d)
         await clickConfigButton(page, "Review changes")
         await page.waitForSelector(`${CONFIG} .srr-config-review:not([hidden]) .srr-config-count`)
         expect(
            await page.$$eval(`${CONFIG} .srr-config-list > li > .line`, (ls) => ls.map((l) => l.textContent)),
         ).toEqual(['~ feed 0 "Alpha Configured"  title: Alpha Prime → Alpha Configured'])
         await clickConfigButton(page, "Apply")
         // The applied document, read again: it opens folded, the feed's
         // entry one line with its title in the hint.
         await page.waitForFunction(
            (s) => {
               const t = document.querySelector<HTMLTextAreaElement>(`${s} textarea.srr-config-text`)
               if (t === null || document.querySelector(`${s} .srr-config-review`)?.closest("[hidden]") === null)
                  return false
               const r = t.value.split("\n").indexOf("  - id: 0")
               return (
                  document.querySelector(`${s} .srr-config-fold-hint[data-row="${r}"]`)?.textContent ===
                  "⋯ Alpha Configured"
               )
            },
            { timeout: 20_000 },
            CONFIG,
         )
         expect(since(d, at, /^POST \/api\/config\/plan$/)).toHaveLength(1)
         expect(since(d, at, /^POST \/api\/config\/apply$/)).toHaveLength(1)
         await waitLogged(d, at, /^GET \/api\/state/)
         await page.waitForFunction(
            (s) => document.querySelector(`${s} > .srr-mdlg-notice`)?.textContent === "Applied 1 change",
            { timeout: 20_000 },
            PAGE,
         )
         expect((await api(d).state()).feeds["0"].title).toBe("Alpha Configured")
         expect(await page.$eval(PAGE, (e) => (e as HTMLDialogElement).open)).toBe(true) // the page stays
      } finally {
         await close()
      }
   })

   // D209: the section opens the document with every entry
   // folded, each one line in the one box; the feed's line says which feed it
   // is. Its arrow unfolds it in place and folds it back, the focus staying in
   // the box. Typing over a selection that holds a folded entry takes its
   // lines, and Ctrl+Z gives every one back, on Chrome's own keyboard events.
   // A line with an emoji and CJK glyphs keeps the box's line height (Review
   // Focus 4), and a title typed in the unfolded entry is the one change
   // Review lists and Apply applies.
   it("folding: entries open folded; a feed unfolded by its arrow and edited is the one change Review lists (D209)", async () => {
      const [page, close] = await open()
      try {
         await openSettings(page, "config")
         await page.waitForSelector(`${CONFIG} .srr-config-editor`)
         await marginDrawn(page)
         const folded = await $value(page, BOX)
         expect(folded).toContain("  - id: 0\n")
         expect(folded).not.toContain("    title: ")
         const id0 = await rowOf(page, "  - id: 0")
         expect(id0).toBeGreaterThan(0)
         expect(await arrowAt(page, id0)).toBe("▸")
         expect(await hintAt(page, id0)).toBe("⋯ Alpha Configured")

         // The arrow, pressed with the focus in the box, unfolds the entry and
         // leaves the focus there.
         await page.focus(BOX)
         await clickArrow(page, id0)
         const unfolded = await $value(page, BOX)
         expect(unfolded).toContain("  - id: 0\n    title: Alpha Configured\n")
         expect(await arrowAt(page, id0)).toBe("▾")
         expect(await hintAt(page, id0)).toBeNull()
         expect(await page.evaluate((b) => document.activeElement === document.querySelector(b), BOX)).toBe(true)

         // Type across a fold and undo, all on the real keyboard. The arrow
         // folds the entry again, so the selection from the start of the
         // feeds: row to the box's end holds the entry's hidden lines.
         await clickArrow(page, id0)
         expect(await $value(page, BOX)).toBe(folded)
         expect(await arrowAt(page, id0)).toBe("▸")
         const feedsAt = folded.indexOf("\nfeeds:\n") + 1
         expect(feedsAt).toBeGreaterThan(0)
         await selectIn(page, "\nfeeds:\n", 1, 0)
         await chord(page, ["Control", "Shift"], "End")
         expect(
            await page.$eval(BOX, (e) => [
               (e as HTMLTextAreaElement).selectionStart,
               (e as HTMLTextAreaElement).selectionEnd,
            ]),
         ).toEqual([feedsAt, folded.length])
         await page.keyboard.type("x")
         expect(await $value(page, BOX)).toBe(folded.slice(0, feedsAt) + "x")
         // Undone: the entry and every line under it are back, shown, since
         // the undo touched them.
         await chord(page, ["Control"], "KeyZ")
         expect(await $value(page, BOX)).toBe(unfolded)

         // A comment with an emoji and CJK glyphs (fallback
         // fonts) typed on a line of its own at the box's start. Every line
         // keeps the computed line height, that one included: it adds one line
         // height to the box's lines. Comments are not configuration: Review
         // below lists no change for it.
         const plain = await linesHeight(page)
         await chord(page, ["Control"], "Home")
         await page.keyboard.type("# ✨ 漢字 🎉")
         await page.keyboard.press("Enter")
         expect(await $value(page, BOX)).toBe("# ✨ 漢字 🎉\n" + unfolded)
         const mixed = await linesHeight(page)
         expect(mixed.rows).toBe(plain.rows + 1)
         expect(Math.abs(mixed.tall / mixed.rows - mixed.lh)).toBeLessThanOrEqual(0.5)
         expect(Math.abs(mixed.tall - plain.tall - mixed.lh)).toBeLessThanOrEqual(1)

         // Typed for real: select the word, then the keyboard replaces it.
         await selectIn(page, "Alpha Configured", "Alpha ".length, "Configured".length)
         await page.keyboard.type("Folded")
         expect(await $value(page, BOX)).toContain("    title: Alpha Folded\n")

         await checkedAs(page, "No errors · 1 change")
         const at = mark(d)
         await clickConfigButton(page, "Review changes")
         await page.waitForSelector(`${CONFIG} .srr-config-review:not([hidden]) .srr-config-count`)
         expect(
            await page.$$eval(`${CONFIG} .srr-config-list > li > .line`, (ls) => ls.map((l) => l.textContent)),
         ).toEqual(['~ feed 0 "Alpha Folded"  title: Alpha Configured → Alpha Folded'])
         await clickConfigButton(page, "Apply")
         await page.waitForFunction(
            (s) => document.querySelector(`${s} > .srr-mdlg-notice`)?.textContent === "Applied 1 change",
            { timeout: 20_000 },
            PAGE,
         )
         expect(since(d, at, /^POST \/api\/config\/plan$/)).toHaveLength(1)
         expect(since(d, at, /^POST \/api\/config\/apply$/)).toHaveLength(1)
         expect((await api(d).state()).feeds["0"].title).toBe("Alpha Folded")
      } finally {
         await close()
      }
   })

   // D209: every redraw replaces the margin's arrows and the overlay's
   // hints, and Chrome fires no click when the element pressed is gone by the
   // release. An arrow or a hint acts on the release over the same line's, so
   // a redraw between the press and the release (the ResizeObserver's here,
   // the box resized) loses nothing, and the focus stays in the box.
   it("folding: an arrow or a hint pressed before a redraw acts on its release", async () => {
      const [page, close] = await open()
      // Press what `sel` names, resize the box to `height` (a redraw), wait
      // for the element pressed to be replaced, and release.
      const pressAcrossRedraw = async (sel: string, height: string) => {
         await frames(page)
         const at = await page.$eval(sel, (e) => {
            ;(window as unknown as { pressed: Element }).pressed = e
            const r = e.getBoundingClientRect()
            return { x: r.left + r.width / 2, y: r.top + r.height / 2 }
         })
         await page.mouse.move(at.x, at.y)
         await page.mouse.down()
         await page.$eval(BOX, (e, h) => ((e as HTMLTextAreaElement).style.height = h), height)
         await page.waitForFunction(() => !(window as unknown as { pressed: Element }).pressed.isConnected, {
            timeout: 5_000,
         })
         await page.mouse.up()
      }
      try {
         await openSettings(page, "config")
         await page.waitForSelector(`${CONFIG} .srr-config-editor`)
         await marginDrawn(page)
         const id0 = await rowOf(page, "  - id: 0")
         expect(await arrowAt(page, id0)).toBe("▸")
         await page.focus(BOX)
         await pressAcrossRedraw(`${CONFIG} .srr-config-row[data-row="${id0}"] .srr-config-arrow`, "200px")
         expect(await arrowAt(page, id0)).toBe("▾")
         expect(await $value(page, BOX)).toContain("  - id: 0\n    title: ")
         expect(await page.evaluate((b) => document.activeElement === document.querySelector(b), BOX)).toBe(true)
         // Folded again by a plain click, then unfolded by its hint.
         await clickArrow(page, id0)
         expect(await arrowAt(page, id0)).toBe("▸")
         await pressAcrossRedraw(`${CONFIG} .srr-config-fold-hint[data-row="${id0}"]`, "220px")
         expect(await arrowAt(page, id0)).toBe("▾")
         expect(await hintAt(page, id0)).toBeNull()
         expect(await page.evaluate((b) => document.activeElement === document.querySelector(b), BOX)).toBe(true)
      } finally {
         await close()
      }
   })

   // D209: an input at the caret that opens a fold and edits nothing keeps
   // the caret's line where it was on screen: the lines opened above it move
   // the view, not the caret. A Backspace at the start of the line after a
   // fold (cancelled, on the real keyboard), and a word deletion across the
   // fold, refused: Chrome on Linux ends a word deletion at the line's start,
   // so it is the input macOS's Option+Backspace makes, sent as events.
   it("folding: a fold an input opens above the caret leaves the caret's line where it was on screen", async () => {
      const [page, close] = await open()
      // The top of the margin's row for document line `line` (1-based).
      const rowTop = (line: number) =>
         page.$eval(`${CONFIG} .srr-config-row[data-line="${line}"]`, (e) => e.getBoundingClientRect().top)
      // The caret at column `col` of the box's line `text`, its row scrolled to mid-view.
      const caretMid = (text: string, col: number) =>
         page.$eval(
            BOX,
            (e, t, c) => {
               const box = e as HTMLTextAreaElement
               const i = box.value.indexOf(`\n${t}\n`) + 1
               if (i === 0) throw new Error(`the box has no line "${t}"`)
               box.focus()
               box.setSelectionRange(i + c, i + c)
               const lh = parseFloat(getComputedStyle(box).lineHeight)
               box.scrollTop = box.value.slice(0, i).split("\n").length * lh - box.clientHeight / 2
            },
            text,
            col,
         )
      const caretLine = () =>
         page.$eval(BOX, (e) => {
            const t = e as HTMLTextAreaElement
            const s = t.value.lastIndexOf("\n", t.selectionStart - 1) + 1
            return { text: t.value.slice(s, t.value.indexOf("\n", s)), col: t.selectionStart - s }
         })
      try {
         await openSettings(page, "config")
         await page.waitForSelector(`${CONFIG} .srr-config-editor`)
         await marginDrawn(page)
         // A section at the document's end whose block "  y:" holds 40 lines,
         // then "  z: 1", with comment lines under it so it can sit mid-view.
         const body = Array.from({ length: 40 }, (_, i) => `    a${i}: 1\n`).join("")
         await page.$eval(
            BOX,
            (e, b) => {
               const t = e as HTMLTextAreaElement
               t.value += `x:\n  y:\n${b}  z: 1\n` + "#\n".repeat(60)
               t.dispatchEvent(new Event("input", { bubbles: true }))
            },
            body,
         )
         const unfolded = await $value(page, BOX)
         // Folded on the real keyboard, the caret inside the block.
         await selectIn(page, "\n    a0: 1\n", 1, 0)
         await chord(page, ["Control", "Shift"], "BracketLeft")
         expect(await $value(page, BOX)).not.toContain("    a0: 1")
         const zRow = await rowOf(page, "  z: 1")
         await caretMid("  z: 1", 0)
         await frames(page)
         const zLine = await page.$eval(`${CONFIG} .srr-config-row[data-row="${zRow}"]`, (e) =>
            Number(e.getAttribute("data-line")),
         )
         const before = await rowTop(zLine)

         // Backspace at the line's start: cancelled, the fold opens above.
         await page.keyboard.press("Backspace")
         await frames(page)
         expect(await $value(page, BOX)).toBe(unfolded)
         expect(await caretLine()).toEqual({ text: "  z: 1", col: 0 })
         expect(Math.abs((await rowTop(zLine)) - before)).toBeLessThanOrEqual(1)

         // Folded again; a word deletion from "  |z" back over the fold's
         // line break is refused, and the fold opens above.
         await selectIn(page, "\n    a0: 1\n", 1, 0)
         await chord(page, ["Control", "Shift"], "BracketLeft")
         expect(await $value(page, BOX)).not.toContain("    a0: 1")
         await caretMid("  z: 1", 2)
         await frames(page)
         const again = await rowTop(zLine)
         await page.$eval(BOX, (e) => {
            const t = e as HTMLTextAreaElement
            const caret = t.selectionStart
            const from = t.value.lastIndexOf("  y:\n", caret) + "  y".length
            const init = { inputType: "deleteWordBackward", bubbles: true }
            if (t.dispatchEvent(new InputEvent("beforeinput", { ...init, cancelable: true }))) {
               t.setRangeText("", from, caret, "end")
               t.dispatchEvent(new InputEvent("input", init))
            }
         })
         await frames(page)
         expect(await $value(page, BOX)).toBe(unfolded)
         expect(await caretLine()).toEqual({ text: "  z: 1", col: 2 })
         expect(Math.abs((await rowTop(zLine)) - again)).toBeLessThanOrEqual(1)
      } finally {
         await close()
      }
   })

   // D209: a fold's hint starts one character after its folded line's real
   // end, wherever the line's glyphs put that end. It follows a hidden copy of
   // the line's text in the box's font; a count of code points times the
   // character width put it over a line of wide glyphs. Each line's width is
   // measured apart, in the box's font, so the check holds whatever the fonts.
   //   - CJK (a CJK fallback font is on the test box; an emoji needs an emoji
   //     font, which a box may lack): the code-point placement falls short.
   //   - A line ending in RTL text, with a count in its hint: the hint is
   //     bidi-isolated, so the RTL run cannot draw it back over the line.
   it("folding: a hint starts after its line's real end, wide glyphs and RTL text included", async () => {
      const [page, close] = await open()
      const names = ["漢字かな交じり:", "rtl: # הזנות"]
      // The box's text start, the hint's left edge on row `r`, the width of
      // `n` laid out apart in the box's font, and one character's.
      const measure = (r: number, n: string) =>
         page.evaluate(
            (s, r, n) => {
               const box = document.querySelector<HTMLTextAreaElement>(`${s} textarea.srr-config-text`)!
               const cs = getComputedStyle(box)
               const probe = document.createElement("span")
               probe.style.fontFamily = cs.fontFamily
               probe.style.fontSize = cs.fontSize
               probe.style.fontWeight = cs.fontWeight
               probe.style.fontStyle = cs.fontStyle
               probe.style.letterSpacing = cs.letterSpacing
               probe.style.whiteSpace = "pre"
               probe.style.position = "absolute"
               document.body.append(probe)
               probe.textContent = n
               const width = probe.getBoundingClientRect().width
               probe.textContent = "0"
               const ch = probe.getBoundingClientRect().width
               probe.remove()
               const b = box.getBoundingClientRect()
               const hint = document.querySelector(`${s} .srr-config-fold-hint[data-row="${r}"]`)!
               return {
                  start: b.left + box.clientLeft + parseFloat(cs.paddingLeft) - box.scrollLeft,
                  hint: hint.getBoundingClientRect().left,
                  width,
                  ch,
                  points: [...n].length,
               }
            },
            CONFIG,
            r,
            n,
         )
      try {
         await openSettings(page, "config")
         await page.waitForSelector(`${CONFIG} .srr-config-editor`)
         await marginDrawn(page)
         // The sections at the document's end, in view; each folded by its arrow.
         await page.$eval(
            BOX,
            (e, ns) => {
               const t = e as HTMLTextAreaElement
               t.value += ns.map((n) => `${n}\n  a: 1\n  b: 2\n`).join("")
               t.dispatchEvent(new Event("input", { bubbles: true }))
               t.scrollTop = t.scrollHeight
            },
            names,
         )
         for (const name of names) {
            const row = await rowOf(page, name)
            expect(row).toBeGreaterThan(0)
            await clickArrow(page, row)
            expect(await hintAt(page, row)).toBe("⋯ (2)")
            const m = await measure(row, name)
            expect(m.ch).toBeGreaterThan(0)
            expect(Math.abs(m.hint - (m.start + m.width + m.ch)), name).toBeLessThanOrEqual(1)
            // With wide glyphs the code-point placement falls short of the line's end.
            if (m.width > m.points * m.ch + 1) expect(m.hint).toBeGreaterThan(m.start + (m.points + 1) * m.ch + 1)
         }
      } finally {
         await close()
      }
   })

   // D206: the editor's discard guard is the section's leave
   // check. On a desktop, with the section list beside the editor: a row for
   // another section, and Escape (which closes Settings there), ask "Discard
   // your changes?" first. Keep editing (or Escape on the question) keeps the
   // text and the box the operator was in; Discard goes, and the section,
   // opened again, shows the document as the store has it, folded again.
   it("an edited configuration asks before going to another section", async () => {
      const [page, close] = await openPage(browser, d.baseUrl, {
         viewport: { width: 1280, height: 800 },
         wait: waitList,
      })
      const at = mark(d)
      try {
         await openSettings(page, "config")
         await page.waitForSelector(`${CONFIG} .srr-config-editor`)
         await expectFills(page) // the desktop's section too, wider than the page's 60rem
         // Ctrl+Shift+] on the feed's row unfolds it.
         await selectIn(page, "\n  - id: 0\n", 1, 0)
         await chord(page, ["Control", "Shift"], "BracketRight")
         expect(await $value(page, BOX)).toContain("  - id: 0\n    title: Alpha Folded\n")
         await selectIn(page, "Alpha Folded", "Alpha ".length, "Folded".length)
         await page.keyboard.type("Unsaved")
         expect(await $value(page, BOX)).toContain("    title: Alpha Unsaved\n")

         // Another section's row: the question, and the section stays.
         await page.click(`${PAGE} .srr-settings-row[data-section="reading"]`)
         await page.waitForSelector(`${CONFIG} .srr-config-discard:not([hidden])`)
         expect(await page.$eval(`${CONFIG} .srr-config-discard p`, (e) => e.textContent)).toBe("Discard your changes?")
         expect(await page.$(`${PAGE} .srr-settings-section[data-section="reading"]`)).toBeNull()
         await clickConfigButton(page, "Keep editing")
         await page.waitForSelector(`${CONFIG} .srr-config-discard`, { hidden: true })
         expect(await page.evaluate((b) => document.activeElement === document.querySelector(b), BOX)).toBe(true)
         expect(await $value(page, BOX)).toContain("    title: Alpha Unsaved\n")
         expect(await page.$eval(`${PAGE} .srr-settings-heading`, (e) => e.textContent)).toBe("Configuration")

         // Escape (Settings closing, on a desktop) asks too; Escape on the
         // question is Keep editing, and Settings stays open.
         await page.keyboard.press("Escape")
         await page.waitForSelector(`${CONFIG} .srr-config-discard:not([hidden])`)
         await page.keyboard.press("Escape")
         await page.waitForSelector(`${CONFIG} .srr-config-discard`, { hidden: true })
         await sleep(100)
         expect(await page.$eval(PAGE, (e) => (e as HTMLDialogElement).open)).toBe(true)
         expect(await $value(page, BOX)).toContain("    title: Alpha Unsaved\n")

         // Discard: the move goes on.
         await page.click(`${PAGE} .srr-settings-row[data-section="reading"]`)
         await page.waitForSelector(`${CONFIG} .srr-config-discard:not([hidden])`)
         await clickConfigButton(page, "Discard")
         await page.waitForSelector(`${PAGE} .srr-settings-section[data-section="reading"]`)
         expect(await page.$(CONFIG)).toBeNull()

         // Back at Configuration: the document as the store has it, folded.
         await page.click(`${PAGE} .srr-settings-row[data-section="config"]`)
         await page.waitForSelector(`${CONFIG} .srr-config-editor`)
         await marginDrawn(page)
         expect(await hintAt(page, await rowOf(page, "  - id: 0"))).toBe("⋯ Alpha Folded")
         // Nothing applied (the live check's plans, D214, only read).
         expect(since(d, at, /^POST \/api\/config\/apply$/)).toHaveLength(0)
      } finally {
         await close()
      }
   })

   // D209 (the folding design §7): an error's `line N` link unfolds every fold
   // hiding the line and selects it, while the text is still the one the
   // Review posted.
   it("an error link unfolds down to its line and selects it", async () => {
      const [page, close] = await open()
      const at = mark(d)
      try {
         await openSettings(page, "config")
         await page.waitForSelector(`${CONFIG} .srr-config-editor`)
         const id0 = await rowOf(page, "  - id: 0")
         await clickArrow(page, id0)
         // The feed's url line, typed over with a field drr does not know.
         await page.$eval(BOX, (e) => {
            const t = e as HTMLTextAreaElement
            const from = t.value.indexOf("\n    url: ") + 1
            if (from === 0) throw new Error("the box has no url line")
            t.focus()
            t.setSelectionRange(from, t.value.indexOf("\n", from))
         })
         await page.keyboard.type("    bogus: 1")
         const bogus = await rowOf(page, "    bogus: 1")
         expect(bogus).toBeGreaterThan(id0)
         const line = await page.$eval(`${CONFIG} .srr-config-row[data-row="${bogus}"]`, (e) =>
            Number(e.getAttribute("data-line")),
         )
         // Ctrl+Shift+[ with the caret on that line folds the entry again.
         await chord(page, ["Control", "Shift"], "BracketLeft")
         expect(await $value(page, BOX)).not.toContain("bogus")
         expect(await arrowAt(page, id0)).toBe("▸")

         await clickConfigButton(page, "Review changes")
         // One error, at that line: its link unfolds the entry and selects
         // the line.
         await page.waitForSelector(`${CONFIG} .srr-config-errors button.srr-config-line`)
         const links = await page.$$(`${CONFIG} .srr-config-errors button.srr-config-line`)
         expect(await Promise.all(links.map((l) => l.evaluate((b) => b.textContent)))).toEqual([`line ${line}`])
         await links[0].click()
         expect(await arrowAt(page, id0)).toBe("▾")
         expect(
            await page.$eval(BOX, (e) => {
               const t = e as HTMLTextAreaElement
               return document.activeElement === t ? t.value.slice(t.selectionStart, t.selectionEnd) : null
            }),
         ).toBe("    bogus: 1")

         // Undone back to the url, then gone, through Discard if it asks.
         for (let i = 0; i < 20 && !(await $value(page, BOX)).includes("\n    url: "); i++)
            await chord(page, ["Control"], "KeyZ")
         expect(await $value(page, BOX)).toContain("\n    url: ")
         await page.keyboard.press("Escape")
         await page.waitForFunction(
            (s, p) =>
               document.querySelector(`${s} .srr-config-discard:not([hidden])`) !== null ||
               document.querySelector(`${p} .srr-settings-nav:not([hidden])`) !== null,
            { timeout: 20_000 },
            CONFIG,
            PAGE,
         )
         if ((await page.$(`${CONFIG} .srr-config-discard:not([hidden])`)) !== null)
            await clickConfigButton(page, "Discard")
         await page.waitForSelector(`${PAGE} .srr-settings-nav:not([hidden])`)
         expect(since(d, at, /^POST \/api\/config\/apply$/)).toHaveLength(0)
      } finally {
         await close()
      }
   })

   // D209 (the folding design §6): the margin's rows stay on the box's lines down
   // a long document. The layout snaps the box's line height (Chrome: 1.45 ×
   // the font size to 1/64 px), so rows placed at the computed line-height
   // would drift about 7 px every 1,000 lines; the editor places them at the
   // height its probe line is laid out at. Scrolled to its end, the box's last
   // line and the margin's last row end together.
   it("the margin's rows stay on the box's lines down a long document", async () => {
      const [page, close] = await open()
      try {
         await openSettings(page, "config")
         await page.waitForSelector(`${CONFIG} .srr-config-editor`)
         await clickConfigButton(page, "Expand all")
         // 1,500 comment lines at the end (no change for Review), and the box
         // scrolled to its end.
         await page.$eval(BOX, (e) => {
            const t = e as HTMLTextAreaElement
            t.value += "#\n".repeat(1500)
            t.dispatchEvent(new Event("input", { bubbles: true }))
            t.scrollTop = t.scrollHeight
         })
         await frames(page)
         const ends = await page.$eval(
            BOX,
            (e, s) => {
               const t = e as HTMLTextAreaElement
               const last = t.value.split("\n").length - 1
               const row = document.querySelector(`${s} .srr-config-row[data-row="${last}"]`)
               const r = t.getBoundingClientRect()
               return {
                  rows: last + 1,
                  row: row?.getBoundingClientRect().bottom ?? null,
                  line: r.top + t.clientTop + t.clientHeight - parseFloat(getComputedStyle(t).paddingBottom),
               }
            },
            CONFIG,
         )
         expect(ends.rows).toBeGreaterThan(1500)
         expect(ends.row).not.toBeNull()
         expect(Math.abs(ends.row! - ends.line)).toBeLessThanOrEqual(1.5)
      } finally {
         await close()
      }
   })

   // D214: the editor's posAt gives the character under a
   // viewport point where the layout puts it, not where a count of code points
   // would: on an ASCII line and on a line of CJK glyphs and emoji (fallback
   // fonts), on rows past a folded block, the box scrolled down and sideways.
   // Each character's place is measured apart in the box's font (as the hint
   // case does), and checked against the box's own layout: a real click left of
   // a character's middle puts the caret before it. caretBox there is that
   // caret's place, in .srr-config-main's pixels.
   it("the editor's posAt finds the character under a point, wide glyphs and emoji included", async () => {
      const [page, close] = await open()
      const ascii = "ascii: plain text here"
      const wide = "wide: 🔥日本🔥 x 日本語 end"
      const lines = [
         ...Array.from({ length: 20 }, (_, i) => `k${i}: 1`),
         "a:",
         "  b: 1",
         "  c: 2",
         ascii,
         wide,
         "long: " + "x".repeat(300),
         ...Array.from({ length: 40 }, (_, i) => `z${i}: 1`),
      ]
      const text = lines.join("\n") + "\n"
      const lineStart = (l: number) => lines.slice(0, l).join("\n").length + (l > 0 ? 1 : 0)
      // Each character of box row `row` (its text `t`): its offset, its left
      // edge and width in viewport pixels, and the row's middle.
      const chars = (row: number, t: string) =>
         page.evaluate(
            (s, row, t) => {
               const box = document.querySelector<HTMLTextAreaElement>(`${s} textarea.srr-config-text`)!
               const ed = (window as unknown as EditorWindow).configEditor
               const cs = getComputedStyle(box)
               const probe = document.createElement("span")
               probe.style.fontFamily = cs.fontFamily
               probe.style.fontSize = cs.fontSize
               probe.style.fontWeight = cs.fontWeight
               probe.style.fontStyle = cs.fontStyle
               probe.style.letterSpacing = cs.letterSpacing
               probe.style.whiteSpace = "pre"
               probe.style.position = "absolute"
               document.body.append(probe)
               const width = (x: string) => {
                  probe.textContent = x
                  return probe.getBoundingClientRect().width
               }
               const b = box.getBoundingClientRect()
               const left = b.left + box.clientLeft + parseFloat(cs.paddingLeft) - box.scrollLeft
               const { lh } = ed.geometry()
               const y = b.top + box.clientTop + parseFloat(cs.paddingTop) + (row + 0.5) * lh - box.scrollTop
               const out: { o: number; x: number; w: number; y: number }[] = []
               let o = 0
               for (const ch of t) {
                  out.push({ o, x: left + width(t.slice(0, o)), w: width(ch), y })
                  o += ch.length
               }
               const end = left + width(t)
               probe.remove()
               const view = { from: b.left + box.clientLeft, to: b.left + box.clientLeft + box.clientWidth }
               return { out, end, view, margin: b.left - 4 }
            },
            CONFIG,
            row,
            t,
         )
      const posAt = (x: number, y: number) =>
         page.evaluate((x, y) => (window as unknown as EditorWindow).configEditor.posAt(x, y), x, y)
      try {
         await openSettings(page, "config")
         await page.waitForSelector(`${CONFIG} .srr-config-editor`)
         await mountEditor(page, text)
         // "a:" folded: its two lines hidden, so the box row of line l past it is l − 2.
         const geo = await page.evaluate(() => {
            const ed = (window as unknown as EditorWindow).configEditor
            ed.collapseAll()
            ed.box.scrollTop = 18 * ed.geometry().lh
            ed.box.scrollLeft = 2.5 * ed.geometry().cw
            return { ...ed.geometry(), top: ed.box.scrollTop, left: ed.box.scrollLeft }
         })
         expect(geo.top).toBeGreaterThan(0)
         expect(geo.left).toBeGreaterThan(0)
         await frames(page)
         for (const [line, t] of [
            [23, ascii],
            [24, wide],
         ] as const) {
            const row = line - 2
            const m = await chars(row, t)
            const shown = m.out.filter((c) => c.x + c.w / 2 >= m.view.from && c.x + c.w / 2 < m.view.to)
            expect(shown.length, t).toBeGreaterThan(10)
            for (const c of shown) {
               const what = `${t}: ${[...t.slice(c.o)][0]} at ${c.o}`
               expect(await posAt(c.x + c.w / 2, c.y), what).toBe(lineStart(line) + c.o)
               // The box's own layout agrees: a click left of the middle puts the caret before it.
               await page.mouse.click(c.x + c.w / 4, c.y)
               const at = await page.$eval(BOX, (e) => {
                  const box = e as HTMLTextAreaElement
                  return { sel: box.selectionStart, row: box.value.slice(0, box.selectionStart).split("\n").length - 1 }
               })
               expect(at.row, what).toBe(row)
               expect(
                  at.sel -
                     (await page.$eval(
                        BOX,
                        (e, r) => (e as HTMLTextAreaElement).value.split("\n").slice(0, r).join("\n").length + 1,
                        row,
                     )),
                  what,
               ).toBe(c.o)
               // caretBox is that caret's place in .srr-config-main's pixels.
               const cb = await page.evaluate((s) => {
                  const main = document.querySelector(`${s} .srr-config-main`)!
                  const r = main.getBoundingClientRect()
                  const box = (window as unknown as EditorWindow).configEditor.caretBox()
                  return { x: box.x + r.left + main.clientLeft, y: box.y + r.top + main.clientTop, h: box.h }
               }, CONFIG)
               expect(Math.abs(cb.x - c.x), what).toBeLessThanOrEqual(1)
               expect(Math.abs(cb.y + cb.h / 2 - c.y), what).toBeLessThanOrEqual(1)
            }
            // Right of the line's end: within half a character its end, further null.
            const y = m.out[0].y
            expect(await posAt(m.end + geo.cw * 0.3, y)).toBe(lineStart(line) + t.length)
            expect(await posAt(m.end + geo.cw * 0.8, y)).toBeNull()
            // In the margin: null.
            expect(await posAt(m.margin, y)).toBeNull()
         }
         // The wide row scrolled more than half out at the top: its middle is off the box, and
         // the point's own height is what finds the character.
         const half = await page.evaluate(() => {
            const ed = (window as unknown as EditorWindow).configEditor
            const { lh, padTop } = ed.geometry()
            ed.box.scrollTop = Math.round(padTop + 22.7 * lh)
            return { lh, top: padTop + 22 * lh - ed.box.scrollTop }
         })
         expect(half.top).toBeLessThan(-half.lh / 2)
         await frames(page)
         const m = await chars(22, wide)
         const shown = m.out.filter((c) => c.x + c.w / 2 >= m.view.from && c.x + c.w / 2 < m.view.to)
         expect(shown.length).toBeGreaterThan(10)
         for (const c of shown) {
            // The middle of the row's part on screen.
            const y = c.y - half.top / 2
            expect(await posAt(c.x + c.w / 2, y), `${[...wide.slice(c.o)][0]} at ${c.o}`).toBe(lineStart(24) + c.o)
         }
      } finally {
         await close()
      }
   })

   // One modal mechanism (D127): the session prompt is a <dialog> shown
   // over whatever is open, so a session that expires under the Settings
   // page leaves its Reload reachable. It used to open beneath that dialog's
   // top layer, where the page is inert.
   it("a session that expires under the open Settings page prompts above it, and its Reload reloads", async () => {
      const [page, close] = await open()
      try {
         await openSettings(page, "recipes")
         await page.waitForSelector(`${section("recipes")} table tbody tr`)
         // The auth proxy's answer to an expired session, met by the next poll.
         d.proxy.fail(/^GET \/api\/state$/, { status: 302, redirectTo: "/login" })
         d.proxy.fail(/^GET \/login$/, LOGIN)
         await page.evaluate(() => window.dispatchEvent(new Event("online"))) // a poll
         await page.waitForSelector(".srr-popup[open]", { timeout: 20_000 })
         expect(await page.$eval(".srr-popup-text", (e) => e.textContent)).toBe(
            "Your session expired — reload to sign in again",
         )
         // Modal, and on top: a press at its Reload lands on it, not on the
         // Settings page still open beneath it.
         const onTop = () =>
            page.$eval(".srr-popup-retry", (b) => {
               const r = b.getBoundingClientRect()
               const hit = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2)
               return b.closest("dialog")!.matches(":modal") && hit === b
            })
         expect(await onTop()).toBe(true)
         expect(await page.$(section("recipes"))).not.toBeNull()
         // Not dismissable: Escape leaves it up, on top.
         await page.keyboard.press("Escape")
         await sleep(100)
         expect(await page.$eval(".srr-popup", (e) => (e as HTMLDialogElement).open)).toBe(true)
         expect(await onTop()).toBe(true)
         d.proxy.reset()
         await Promise.all([page.waitForNavigation({ waitUntil: "load" }), page.click(".srr-popup-retry")])
         await waitList(page)
      } finally {
         d.proxy.reset()
         await close()
      }
   })

   // The reader refuses framing twice over (design §4.6): serve sends
   // `frame-ancestors 'none'` (and X-Frame-Options: DENY) on the shell, so
   // Chrome blocks the framed document outright and the reader never boots
   // in it; and should the document ever run framed (the dev server sends no
   // such header), refuseIfFramed replaces the body with the refusal.
   it("the reader refuses to be framed", async () => {
      const at = mark(d)
      await withPage(browser, async (p) => {
         await p.goto(`${feeds.url}/framed.html`, { waitUntil: "load" })
         await waitLogged(d, at, /^GET \/$/)
         await quiet(d)
         await sleep(500) // Chrome's verdict on the frame, and any boot it let through
         const frame = p.frames().find((f) => f !== p.mainFrame())
         expect(frame).toBeDefined()
         const text = await frame!.evaluate(() => document.body?.textContent ?? "").catch(() => "")
         if (text.includes("drr refuses to run inside a frame.")) {
            // The document ran framed: the page's own guard stopped it.
            expect(text).toContain("drr refuses to run inside a frame. Open it directly.")
         } else {
            // Blocked on frame-ancestors: the frame holds Chrome's error page,
            // and nothing from the reader reached the API.
            expect(text).not.toContain("srr-list")
            expect(since(d, at, /^GET \/api\//)).toEqual([])
         }
      })
      // The headers that make Chrome block it, read through the proxy (the
      // log keeps no headers, so the test process asks for `/` itself).
      for (const path of ["", "index.html"]) {
         const r = await fetch(d.baseUrl + path)
         await r.arrayBuffer()
         expect(r.status).toBe(200)
         expect(r.headers.get("content-security-policy"), path).toContain("frame-ancestors 'none'")
         expect(r.headers.get("x-frame-options"), path).toBe("DENY")
      }
      expect(since(d, at, /^GET \/(index\.html)?$/).length).toBeGreaterThanOrEqual(3)
   })
})

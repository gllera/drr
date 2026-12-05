// The management surfaces, driven through the real reader (admin-integration
// design §4; D82): the picker's Manage face, entered from
// the settings menu, and the one feed card — the editor with its status and
// Content lines — the Recipes and Maintenance dialogs off the same menu,
// Settings › Configuration (the whole configuration as YAML, D204; a section
// of the Settings page since D206), the session prompt landing
// above an open dialog,
// and the reader's refusal to be framed. There is no admin page any more:
// every management action is a native <dialog> over the reader, writing
// through the reader's own transport, and every mutation ends in a refresh —
// which is how the open picker learns of a renamed, added or deleted feed,
// with no reload (Review Focus 5).
//
// One data dir for the file (D38), so the cases build on each other in order:
// feed 0 ("Alpha") is renamed, feed 1 ("Beta") is added then deleted, a
// recipe is created, Fetch all runs over what is left, and the Configuration
// section renames feed 0 twice more: in the whole text, then in the outline
// (and a third, discarded edit renames nothing).
import type { Browser, Page } from "puppeteer"
import { afterAll, beforeAll, describe, expect, it } from "vitest"

import { startDrr, type DrrServe } from "../drr-serve"
import { nItems, pubDate, rssFeed } from "../fixtures"
import { feedServer, type FeedServer } from "../harness"
import { launchBrowser, waitList, withPage } from "./helpers"
import {
   api,
   clickMenuItem,
   mark,
   openLaneSheet,
   openPage,
   openSettings,
   quiet,
   since,
   sleep,
   waitLogged,
   waitSheet,
   waitSheetClosed,
} from "./kit"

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

// A manage dialog with the given class is open and, when `title` is given,
// its heading reads it ("Edit feed #0", "Add feed", "Recipes", …).
const waitDialog = (p: Page, cls: string, title?: string) =>
   p.waitForFunction(
      (c, t) => {
         const d = document.querySelector(`dialog.srr-mdlg.${c}[open]`)
         return !!d && (t === undefined || d.querySelector("h3")?.textContent === t)
      },
      { timeout: 20_000 },
      cls,
      title,
   )
const waitGone = (p: Page, cls: string) =>
   p.waitForFunction((c) => !document.querySelector(`dialog.srr-mdlg.${c}`), { timeout: 20_000 }, cls)

// Click the button labelled `label` inside the open dialog of class `cls`
// (its footer buttons are told apart by text: "Save", "Add feed", "Delete",
// "Cancel"). Throws when the dialog or the button is missing.
const clickDialogButton = (p: Page, cls: string, label: string) =>
   p.evaluate(
      (c, l) => {
         const d = document.querySelector(`dialog.srr-mdlg.${c}[open]`)
         if (!d) throw new Error(`no open dialog.${c}`)
         const btn = [...d.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === l)
         if (!btn) throw new Error(`dialog.${c} has no "${l}" button`)
         btn.click()
      },
      cls,
      label,
   )

// The Maintenance dialog's panel headed `title`: its button labelled `label`
// clicked, or its <pre class="log"> read.
const clickPanelButton = (p: Page, title: string, label: string) =>
   p.evaluate(
      (t, l) => {
         const panel = [...document.querySelectorAll("dialog.srr-mdlg.maintenance[open] section.panel")].find(
            (s) => s.querySelector("h3")?.textContent === t,
         )
         if (!panel) throw new Error(`no Maintenance panel "${t}"`)
         const btn = [...panel.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === l)
         if (!btn) throw new Error(`panel "${t}" has no "${l}" button`)
         btn.click()
      },
      title,
      label,
   )
const panelLog = (p: Page, title: string) =>
   p.evaluate((t) => {
      const panel = [...document.querySelectorAll("dialog.srr-mdlg.maintenance[open] section.panel")].find(
         (s) => s.querySelector("h3")?.textContent === t,
      )
      return panel?.querySelector("pre.log")?.textContent ?? null
   }, title)

const $value = (p: Page, sel: string) => p.$eval(sel, (e) => (e as HTMLInputElement).value)
// The picker row of feed `id`, its title alone (the row also carries a source
// chip and an unread badge); null when the picker has no such row.
const rowTitle = (p: Page, id: number) =>
   p.evaluate(
      (i) => document.querySelector(`.srr-picker-filter a[data-value="${i}"] .srr-row-title`)?.textContent ?? null,
      id,
   )
const waitRowTitle = (p: Page, id: number, want: string) =>
   p.waitForFunction(
      (i, w) => document.querySelector(`.srr-picker-filter a[data-value="${i}"] .srr-row-title`)?.textContent === w,
      { timeout: 20_000 },
      id,
      want,
   )

// The settings menu (···) → one of its dialog openers.
const openFromSettings = async (p: Page, label: string) => {
   await p.click(".srr-settings")
   await p.waitForSelector(".srr-ctxmenu")
   expect(await clickMenuItem(p, label)).toBe(true)
}
// The picker's Manage face has one way in (D82): the menu's "Manage feeds…".
// Resolves once the face is up with its rows and the sheet, at full height
// (D97), has stopped rising.
const openManage = async (p: Page) => {
   await openFromSettings(p, "Manage feeds…")
   await p.waitForSelector(".srr-picker.srr-picker-managemode a.srr-manage-row")
   await waitSheet(p, "full")
}
// The feed card's readouts in document order, as feed-health.ts builds them
// and the editor seats them: the status block in the head beside the title
// (one line, its timestamps in a detail panel), then the Content line, then
// the notes block (the error box, "N new articles") — "status", "content",
// "notes" when all three stand.
const cardReadouts = (p: Page) =>
   p.$$eval(
      "dialog.srr-mdlg.feed-editor[open] > .card-head > h3 + div.srr-feed-status, dialog.srr-mdlg.feed-editor[open] > p.srr-info-content, dialog.srr-mdlg.feed-editor[open] > div.srr-status-notes",
      (els) =>
         els.map((e) =>
            e.matches(".srr-feed-status") ? "status" : e.matches(".srr-info-content") ? "content" : "notes",
         ),
   )

// Settings › Configuration (D206): the page, and the section's
// host, which carries the old dialog's class `config`.
const PAGE = "dialog.srr-settings[open]"
const CONFIG = `${PAGE} section.srr-settings-section.config`
// Click the button labelled `label` in the Configuration section.
const clickConfigButton = (p: Page, label: string) =>
   p.evaluate(
      (s, l) => {
         const btn = [...document.querySelectorAll<HTMLButtonElement>(`${s} button`)].find((b) => b.textContent === l)
         if (!btn) throw new Error(`the Configuration section has no "${l}" button`)
         btn.click()
      },
      CONFIG,
      label,
   )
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
   // fields, and "Fetch now" in the footer after Preview. Review Focus 5: the
   // save asks for a refresh, and the picker underneath re-titles its row from
   // the new state — no reload, no admin page.
   it("the feed card carries the status and Content lines, and its save renames the feed with the picker following", async () => {
      const [page, close] = await open()
      try {
         await openManage(page)
         await page.click('.srr-picker-filter a.srr-manage-row[data-value="0"]')
         await waitDialog(page, "feed-editor", "Edit feed #0")
         expect(await $value(page, "#f_url")).toBe(`${feeds.url}/a.xml`)
         expect(await $value(page, "#f_title")).toBe("Alpha")
         expect(await cardReadouts(page)).toEqual(["status", "content", "notes"])
         // "Fetch now" is a footer button, right after Preview: Delete,
         // Preview, Fetch now, Cancel, Save.
         expect(await page.$eval("dialog.srr-mdlg.feed-editor[open] .row .srr-info-fetch", (e) => e.textContent)).toBe(
            "Fetch now",
         )
         expect(
            await page.$$eval("dialog.srr-mdlg.feed-editor[open] > .row > button", (bs) =>
               bs.map((b) => b.textContent),
            ),
         ).toEqual(["Delete", "Preview", "Fetch now", "Cancel", "Save"])
         // The head (the title with the status block beside it) comes first,
         // then the Content line and the notes, then the fields and the
         // Advanced fold, then the footer row.
         expect(
            await page.$eval("dialog.srr-mdlg.feed-editor[open]", (dlg) => {
               const order = [...dlg.children].map((c) =>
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
         // panel, a tap elsewhere in the dialog closes it.
         const detail = () =>
            page.$eval("dialog.srr-mdlg.feed-editor[open]", (dlg) => {
               const b = dlg.querySelector<HTMLButtonElement>("button.srr-info-health")!
               const d = dlg.querySelector<HTMLElement>("#f_health_detail")!
               return {
                  word: b.firstChild?.textContent,
                  expanded: b.getAttribute("aria-expanded"),
                  hidden: d.hidden,
                  rows: [...d.querySelectorAll("dt")].map((e) => e.textContent),
               }
            })
         expect(await detail()).toMatchObject({ expanded: "false", hidden: true })
         await page.click("dialog.srr-mdlg.feed-editor[open] button.srr-info-health")
         expect(await detail()).toMatchObject({
            expanded: "true",
            hidden: false,
            rows: ["Last fetched", "Last new article", "Latest published"],
         })
         await page.click("dialog.srr-mdlg.feed-editor[open] > .card-head > h3")
         expect(await detail()).toMatchObject({ expanded: "false", hidden: true })
         // The old card's "Edit feed…" button is gone with the card (D82).
         expect(await page.$("dialog.srr-mdlg.feed-editor .srr-info-edit")).toBeNull()

         await page.$eval("#f_title", (e) => ((e as HTMLInputElement).value = ""))
         await page.type("#f_title", "Alpha Prime")
         const at = mark(d)
         await clickDialogButton(page, "feed-editor", "Save")
         await waitGone(page, "feed-editor")
         await waitRowTitle(page, 0, "Alpha Prime")
         expect(since(d, at, /^PUT \/api\/feeds\/0$/)).toHaveLength(1)
         // The picker beneath stayed open, and the server agrees.
         expect(await page.$eval(".srr-picker", (e) => (e as HTMLElement).hidden)).toBe(false)
         expect((await api(d).state()).feeds["0"].title).toBe("Alpha Prime")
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
         const chips = 'dialog.srr-mdlg.feed-editor[open] div.tag-chips[aria-label="Check at most every"] button'
         const pressed = () =>
            page.$$eval(chips, (bs) => bs.map((b) => [b.textContent, b.getAttribute("aria-pressed")] as const))
         await openManage(page)
         await page.click('.srr-picker-filter a.srr-manage-row[data-value="0"]')
         await waitDialog(page, "feed-editor", "Edit feed #0")
         await page.click("dialog.srr-mdlg.feed-editor[open] details.adv > summary")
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
         await clickDialogButton(page, "feed-editor", "Save")
         await waitGone(page, "feed-editor")

         const ov = (await (await fetch(d.baseUrl + "api/overview")).json()) as { feeds: Record<string, unknown>[] }
         expect(ov.feeds.find((f) => String(f.id) === "0")).toMatchObject({ check_minutes: 360 })

         await page.click('.srr-picker-filter a.srr-manage-row[data-value="0"]')
         await waitDialog(page, "feed-editor", "Edit feed #0")
         expect(
            await page.$eval("dialog.srr-mdlg.feed-editor[open] details.adv", (e) => (e as HTMLDetailsElement).open),
         ).toBe(true)
         expect((await pressed()).find(([t]) => t === "6 h")![1]).toBe("true")
      } finally {
         await close()
      }
   })

   // The two faces (D82): the lane capsule's name opens the Filter face
   // ("All", no "Add feed…"), the settings menu the Manage face ("Manage
   // feeds", "Add feed…" shown). On the Manage face the header's "Add feed…"
   // opens the empty, URL-first editor; Enter in the URL field probes it (POST
   // /api/resolve) and the wire's own title fills in. The Manage face lists
   // every feed, "Show read" or not, so the never-fetched new row is there to
   // tap: its tap opens that feed's card, and Escape closes the card alone —
   // the picker stays (Review Focus 1).
   it("the Manage face adds a feed from its URL", async () => {
      const [page, close] = await open()
      try {
         await openLaneSheet(page)
         expect(await page.$eval(".srr-picker-all", (e) => e.firstChild!.textContent)).toBe("All")
         expect(await page.$eval(".srr-picker", (e) => e.classList.contains("srr-picker-managemode"))).toBe(false)
         expect(await page.$eval(".srr-picker-add", (e) => (e as HTMLElement).hidden)).toBe(true)
         expect(await page.$(".srr-picker-manage")).toBeNull()
         await page.keyboard.press("Escape")
         await waitSheetClosed(page)

         await openManage(page)
         expect(await page.$eval(".srr-picker-title-manage", (e) => e.textContent)).toBe("Manage feeds")
         // The VISIBLE title: the All button is hidden by property, which its own
         // display rule once outranked ("FeedsManage feeds").
         expect(await page.$eval(".srr-picker-title", (e) => (e as HTMLElement).innerText.trim())).toBe("Manage feeds")
         expect(await page.$eval(".srr-picker", (e) => e.classList.contains("srr-picker-managemode"))).toBe(true)
         expect(await page.$eval(".srr-picker-add", (e) => (e as HTMLElement).hidden)).toBe(false)
         expect(await page.$eval(".srr-picker-add", (e) => e.textContent)).toBe("Add feed…")
         expect(await page.$eval(".srr-picker-showread", (e) => (e as HTMLElement).hidden)).toBe(true)

         await page.click(".srr-picker-add")
         await waitDialog(page, "feed-editor", "Add feed")
         expect(await $value(page, "#f_title")).toBe("")
         await page.type("#f_url", `${feeds.url}/b.xml`)
         const at = mark(d)
         await page.keyboard.press("Enter")
         await waitLogged(d, at, /^POST \/api\/resolve$/)
         await page.waitForFunction(() => (document.querySelector("#f_title") as HTMLInputElement).value === "Beta", {
            timeout: 20_000,
         })

         await clickDialogButton(page, "feed-editor", "Add feed")
         await waitGone(page, "feed-editor")
         await waitRowTitle(page, 1, "Beta")
         expect(since(d, at, /^POST \/api\/feeds$/)).toHaveLength(1)
         expect((await api(d).state()).feeds["1"]).toMatchObject({ title: "Beta" })

         // Still on the Manage face: the new row's tap opens its card. Never
         // fetched, it still carries all three readouts (built from the state's
         // feed).
         await page.click('.srr-picker-filter a.srr-manage-row[data-value="1"]')
         await waitDialog(page, "feed-editor", "Edit feed #1")
         expect(await $value(page, "#f_url")).toBe(`${feeds.url}/b.xml`)
         expect(await cardReadouts(page)).toEqual(["status", "content", "notes"])
         await page.keyboard.press("Escape")
         await waitGone(page, "feed-editor")
         expect(await page.$eval(".srr-picker", (e) => (e as HTMLElement).hidden)).toBe(false)
         expect(await page.$eval(".srr-list", (e) => (e as HTMLElement).hidden)).toBe(false)
      } finally {
         await close()
      }
   })

   // Delete confirms in a dialog stacked over the editor; Cancel keeps the
   // feed and the editor; the confirm's Delete removes the feed, the editor
   // closes, and the refresh drops the row.
   it("Delete through the editor asks first", async () => {
      const [page, close] = await open()
      try {
         await openManage(page)
         await page.click('.srr-picker-filter a.srr-manage-row[data-value="1"]')
         await waitDialog(page, "feed-editor", "Edit feed #1")
         expect(await page.$("dialog.srr-mdlg.feed-editor button.btn.danger.delete-left")).not.toBeNull()

         await clickDialogButton(page, "feed-editor", "Delete")
         await waitDialog(page, "confirm-dialog")
         expect(await page.$eval("dialog.srr-mdlg.confirm-dialog .confirm-msg", (e) => e.textContent)).toContain(
            '"Beta"',
         )
         const before = mark(d)
         await clickDialogButton(page, "confirm-dialog", "Cancel")
         await waitGone(page, "confirm-dialog")
         expect(await page.$("dialog.srr-mdlg.feed-editor[open]")).not.toBeNull()
         expect(await rowTitle(page, 1)).toBe("Beta")
         expect(since(d, before, /^DELETE /)).toEqual([])

         await clickDialogButton(page, "feed-editor", "Delete")
         await waitDialog(page, "confirm-dialog")
         await clickDialogButton(page, "confirm-dialog", "Delete")
         await waitGone(page, "confirm-dialog")
         await waitGone(page, "feed-editor")
         await page.waitForFunction(() => !document.querySelector('.srr-picker-filter a[data-value="1"]'), {
            timeout: 20_000,
         })
         expect(since(d, before, /^DELETE \/api\/feeds\/1$/)).toHaveLength(1)
         expect(Object.keys((await api(d).state()).feeds)).toEqual(["0"])
      } finally {
         await close()
      }
   })

   it("Recipes… lists default and creates a recipe", async () => {
      const [page, close] = await open()
      try {
         await openFromSettings(page, "Recipes…")
         await waitDialog(page, "recipes", "Recipes")
         const names = () =>
            page.$$eval("dialog.srr-mdlg.recipes table tbody tr td:first-child span.chip", (els) =>
               els.map((e) => e.textContent),
            )
         expect(await names()).toEqual(["default"])
         expect(await page.$eval("dialog.srr-mdlg.recipes button.btn.primary", (e) => e.textContent)).toBe(
            "+ New recipe",
         )

         await clickDialogButton(page, "recipes", "+ New recipe")
         await waitDialog(page, "recipe-editor", "New recipe")
         await page.type("dialog.srr-mdlg.recipe-editor input[name=name]", "clean")
         expect(await $value(page, "dialog.srr-mdlg.recipe-editor input[name=ingest]")).toBe("")
         expect(await $value(page, "dialog.srr-mdlg.recipe-editor input[name=secrets]")).toBe("")
         await clickDialogButton(page, "recipe-editor", "+ step")
         await page.waitForSelector("dialog.srr-mdlg.recipe-editor div.steps .step input")
         await page.type("dialog.srr-mdlg.recipe-editor div.steps .step input", "#sanitize")
         const at = mark(d)
         await clickDialogButton(page, "recipe-editor", "Save")
         await waitGone(page, "recipe-editor")
         // The Recipes table redraws from the re-read snapshot: the new recipe
         // with its one pipe token.
         await page.waitForFunction(
            () =>
               [...document.querySelectorAll("dialog.srr-mdlg.recipes[open] table tbody tr")].some(
                  (tr) =>
                     tr.querySelector("td span.chip")?.textContent === "clean" &&
                     tr.querySelector("div.pipe span.tok")?.textContent === "#sanitize",
               ),
            { timeout: 20_000 },
         )
         expect(await names()).toEqual(["default", "clean"])
         expect(since(d, at, /^PUT \/api\/recipes\/clean$/)).toHaveLength(1)
      } finally {
         await close()
      }
   })

   it("Maintenance… checks the store, streams Fetch all and links the exports", async () => {
      const [page, close] = await open()
      try {
         await openFromSettings(page, "Maintenance…")
         await waitDialog(page, "maintenance", "Maintenance")
         expect(
            await page.$$eval("dialog.srr-mdlg.maintenance section.panel > h3", (els) => els.map((e) => e.textContent)),
         ).toEqual(["Fetch", "OPML", "Duplicate window", "Generation", "Store check", "About"])
         const labels = await page.$$eval("dialog.srr-mdlg.maintenance button", (els) => els.map((e) => e.textContent))
         for (const l of [
            "Fetch all",
            "Cancel",
            "Import OPML",
            "Export OPML",
            "Export config (JSON)",
            "Save",
            "Check store",
            "Close",
         ])
            expect(labels, `button ${l}`).toContain(l)

         // Store check: the real route (POST /api/store/check), read-only.
         const at = mark(d)
         await clickPanelButton(page, "Store check", "Check store")
         await page.waitForFunction(
            () =>
               [...document.querySelectorAll("dialog.srr-mdlg.maintenance section.panel")]
                  .find((s) => s.querySelector("h3")?.textContent === "Store check")
                  ?.querySelector("pre.log")
                  ?.textContent?.includes("store check: ok"),
            { timeout: 20_000 },
         )
         expect(await panelLog(page, "Store check")).not.toContain("FAILED")
         expect(since(d, at, /^POST \/api\/store\/check$/)).toHaveLength(1)

         // Fetch all: the per-feed log, one line for feed 0, then "done.".
         await clickPanelButton(page, "Fetch", "Fetch all")
         await page.waitForFunction(
            () =>
               [...document.querySelectorAll("dialog.srr-mdlg.maintenance section.panel")]
                  .find((s) => s.querySelector("h3")?.textContent === "Fetch")
                  ?.querySelector("pre.log")
                  ?.textContent?.endsWith("done.\n"),
            { timeout: 60_000 },
         )
         const log = (await panelLog(page, "Fetch")) ?? ""
         expect(log).toMatch(/^#0 Alpha Prime: \d+ new\n/)
         expect(log).not.toContain("ERROR")
         expect(since(d, at, /^POST \/api\/fetch(\?|$)/)).toHaveLength(1)

         // The exports are plain navigations to /api/export (Go's own tests
         // cover the documents); here, the two buttons by their labels.
         expect(
            await page.$$eval("dialog.srr-mdlg.maintenance button", (els) =>
               els.map((e) => e.textContent).filter((t) => t?.startsWith("Export")),
            ),
         ).toEqual(["Export OPML", "Export config (JSON)"])
         await clickDialogButton(page, "maintenance", "Close")
         await waitGone(page, "maintenance")
      } finally {
         await close()
      }
   })

   // D204, D206: Settings › Configuration opens the whole
   // configuration as YAML (GET /api/config); a title changed in the text is
   // reviewed as one change (POST /api/config/plan) and applied
   // (POST /api/config/apply), the refresh follows (GET /api/state), and the
   // section shows the applied document, read again. Escape with the text
   // edited asks first (ruling R26), in the real browser's key handling. The
   // default viewport is under the split breakpoint: the phone's layout.
   it("Configuration edits a feed's title in the YAML, reviews it and applies it", async () => {
      const [page, close] = await open()
      try {
         await openSettings(page, "config")
         await page.waitForSelector(`${CONFIG} .srr-config-outline:not([hidden])`)
         // The editor fills the section, and the section the page below its heading.
         await expectFills(page)
         // The outline is the default view (D205): this case edits the whole text.
         await clickConfigButton(page, "Whole text")
         await page.waitForSelector(`${CONFIG} textarea.srr-config-text:not([hidden])`)
         const yaml = await $value(page, `${CONFIG} textarea.srr-config-text`)
         expect(yaml).toMatch(/^# drr configuration\. /)
         expect(yaml).toContain("    title: Alpha Prime\n")

         await page.$eval(`${CONFIG} textarea.srr-config-text`, (e) => {
            const t = e as HTMLTextAreaElement
            t.value = t.value.replace("    title: Alpha Prime\n", "    title: Alpha Configured\n")
            t.dispatchEvent(new Event("input", { bubbles: true }))
         })
         await page.focus(`${CONFIG} textarea.srr-config-text`)
         await page.keyboard.press("Escape")
         await page.waitForSelector(`${CONFIG} .srr-config-discard:not([hidden])`)
         await clickConfigButton(page, "Keep editing")
         expect(await $value(page, `${CONFIG} textarea.srr-config-text`)).toContain("    title: Alpha Configured\n")
         expect(await page.$(`${CONFIG} .srr-config-discard:not([hidden])`)).toBeNull()

         const at = mark(d)
         await clickConfigButton(page, "Review changes")
         await page.waitForSelector(`${CONFIG} .srr-config-review:not([hidden]) .srr-config-count`)
         expect(
            await page.$$eval(`${CONFIG} .srr-config-list > li > .line`, (ls) => ls.map((l) => l.textContent)),
         ).toEqual(['~ feed 0 "Alpha Configured"  title: Alpha Prime → Alpha Configured'])
         await clickConfigButton(page, "Apply")
         // The applied document, read again, in the text the device chose.
         await page.waitForFunction(
            (s) => {
               const t = document.querySelector<HTMLTextAreaElement>(`${s} textarea.srr-config-text`)
               return (
                  t !== null &&
                  t.closest("[hidden]") === null &&
                  t.value.includes("    title: Alpha Configured\n") &&
                  document.querySelector(`${s} .srr-config-review`)?.closest("[hidden]") !== null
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

   // D205: a device with no view chosen (each case is a fresh
   // browser context) opens the section in the outline, a column of
   // collapsible blocks: the feed's entry, opened, holds its own box, and a
   // title typed there is the one change Review lists and Apply applies.
   it("the outline: open a feed, edit its title in its box, Review shows that one change (D205)", async () => {
      const [page, close] = await open()
      const feedEntry = `${CONFIG} details.srr-config-sec[data-key="feeds"] > details.srr-config-entry[data-key="id:0"]`
      try {
         await openSettings(page, "config")
         await page.waitForSelector(`${CONFIG} .srr-config-outline:not([hidden])`)
         expect(await page.$(`${CONFIG} textarea.srr-config-text:not([hidden])`)).toBeNull()
         expect(await page.$eval(`${CONFIG} .srr-config-view [aria-pressed="true"]`, (e) => e.textContent)).toBe(
            "Outline",
         )
         // Every block starts closed, and a closed block has no box yet.
         expect(await page.$$eval(`${CONFIG} .srr-config-outline details[open]`, (ds) => ds.length)).toBe(0)
         expect(await page.$(`${feedEntry} > textarea.srr-config-box`)).toBeNull()

         await page.click(`${CONFIG} details.srr-config-sec[data-key="feeds"] > summary`)
         await page.waitForSelector(`${feedEntry} > summary`, { visible: true })
         expect(await page.$eval(`${feedEntry} > summary .label`, (e) => e.textContent)).toBe("0 Alpha Configured")
         await page.click(`${feedEntry} > summary`)
         const box = `${feedEntry}[open] > textarea.srr-config-box`
         await page.waitForSelector(box, { visible: true })
         expect(await $value(page, box)).toContain("    title: Alpha Configured\n")
         // Typed for real: select the word, then the keyboard replaces it.
         await page.$eval(box, (e) => {
            const t = e as HTMLTextAreaElement
            const at = t.value.indexOf("Alpha Configured") + "Alpha ".length
            t.focus()
            t.setSelectionRange(at, at + "Configured".length)
         })
         await page.keyboard.type("Outlined")
         expect(await $value(page, box)).toContain("    title: Alpha Outlined\n")
         expect(await page.$eval(`${feedEntry} > summary .label`, (e) => e.textContent)).toBe("0 Alpha Outlined")

         const at = mark(d)
         await clickConfigButton(page, "Review changes")
         await page.waitForSelector(`${CONFIG} .srr-config-review:not([hidden]) .srr-config-count`)
         expect(
            await page.$$eval(`${CONFIG} .srr-config-list > li > .line`, (ls) => ls.map((l) => l.textContent)),
         ).toEqual(['~ feed 0 "Alpha Outlined"  title: Alpha Configured → Alpha Outlined'])
         await clickConfigButton(page, "Apply")
         // The applied document, read again: the outline, every block closed.
         await page.waitForFunction(
            (s) =>
               document.querySelector(`${s} .srr-config-review`)?.closest("[hidden]") !== null &&
               document.querySelector(`${s} .srr-config-outline:not([hidden]) details[open]`) === null,
            { timeout: 20_000 },
            CONFIG,
         )
         expect(since(d, at, /^POST \/api\/config\/plan$/)).toHaveLength(1)
         expect(since(d, at, /^POST \/api\/config\/apply$/)).toHaveLength(1)
         await page.click(`${CONFIG} details.srr-config-sec[data-key="feeds"] > summary`)
         await page.waitForSelector(`${feedEntry} > summary`, { visible: true })
         expect(await page.$eval(`${feedEntry} > summary .label`, (e) => e.textContent)).toBe("0 Alpha Outlined")
         expect((await api(d).state()).feeds["0"].title).toBe("Alpha Outlined")
      } finally {
         await close()
      }
   })

   // D206: the editor's discard guard is the section's leave
   // check. On a desktop, with the section list beside the editor: a row for
   // another section, and Escape (which closes Settings there), ask "Discard
   // your changes?" first. Keep editing (or Escape on the question) keeps the
   // text and the box the operator was in; Discard goes, and the section,
   // opened again, shows the document as the store has it.
   it("an edited outline asks before going to another section", async () => {
      const [page, close] = await openPage(browser, d.baseUrl, {
         viewport: { width: 1280, height: 800 },
         wait: waitList,
      })
      const feedEntry = `${CONFIG} details.srr-config-sec[data-key="feeds"] > details.srr-config-entry[data-key="id:0"]`
      const box = `${feedEntry}[open] > textarea.srr-config-box`
      const at = mark(d)
      try {
         await openSettings(page, "config")
         await page.waitForSelector(`${CONFIG} .srr-config-outline:not([hidden])`)
         await expectFills(page) // the desktop's section too, wider than the page's 60rem
         await page.click(`${CONFIG} details.srr-config-sec[data-key="feeds"] > summary`)
         await page.waitForSelector(`${feedEntry} > summary`, { visible: true })
         await page.click(`${feedEntry} > summary`)
         await page.waitForSelector(box, { visible: true })
         await page.$eval(box, (e) => {
            const t = e as HTMLTextAreaElement
            const at = t.value.indexOf("Alpha Outlined") + "Alpha ".length
            t.focus()
            t.setSelectionRange(at, at + "Outlined".length)
         })
         await page.keyboard.type("Unsaved")
         expect(await $value(page, box)).toContain("    title: Alpha Unsaved\n")

         // Another section's row: the question, and the section stays.
         await page.click(`${PAGE} .srr-settings-row[data-section="reading"]`)
         await page.waitForSelector(`${CONFIG} .srr-config-discard:not([hidden])`)
         expect(await page.$eval(`${CONFIG} .srr-config-discard p`, (e) => e.textContent)).toBe("Discard your changes?")
         expect(await page.$(`${PAGE} .srr-settings-section[data-section="reading"]`)).toBeNull()
         await clickConfigButton(page, "Keep editing")
         await page.waitForSelector(`${CONFIG} .srr-config-discard`, { hidden: true })
         expect(await page.evaluate((b) => document.activeElement === document.querySelector(b), box)).toBe(true)
         expect(await $value(page, box)).toContain("    title: Alpha Unsaved\n")
         expect(await page.$eval(`${PAGE} .srr-settings-heading`, (e) => e.textContent)).toBe("Configuration")

         // Escape (Settings closing, on a desktop) asks too; Escape on the
         // question is Keep editing, and Settings stays open.
         await page.keyboard.press("Escape")
         await page.waitForSelector(`${CONFIG} .srr-config-discard:not([hidden])`)
         await page.keyboard.press("Escape")
         await page.waitForSelector(`${CONFIG} .srr-config-discard`, { hidden: true })
         await sleep(100)
         expect(await page.$eval(PAGE, (e) => (e as HTMLDialogElement).open)).toBe(true)
         expect(await $value(page, box)).toContain("    title: Alpha Unsaved\n")

         // Discard: the move goes on.
         await page.click(`${PAGE} .srr-settings-row[data-section="reading"]`)
         await page.waitForSelector(`${CONFIG} .srr-config-discard:not([hidden])`)
         await clickConfigButton(page, "Discard")
         await page.waitForSelector(`${PAGE} .srr-settings-section[data-section="reading"]`)
         expect(await page.$(CONFIG)).toBeNull()

         // Back at Configuration: the document as the store has it.
         await page.click(`${PAGE} .srr-settings-row[data-section="config"]`)
         await page.waitForSelector(`${CONFIG} .srr-config-outline:not([hidden])`)
         await page.click(`${CONFIG} details.srr-config-sec[data-key="feeds"] > summary`)
         await page.waitForSelector(`${feedEntry} > summary`, { visible: true })
         expect(await page.$eval(`${feedEntry} > summary .label`, (e) => e.textContent)).toBe("0 Alpha Outlined")
         expect(since(d, at, /^POST \/api\/config\//)).toHaveLength(0)
      } finally {
         await close()
      }
   })

   // One modal mechanism (D127): the session prompt is a <dialog> shown
   // over whatever is open, so a session that expires under a management
   // dialog leaves its Reload reachable. It used to open beneath that dialog's
   // top layer, where the page is inert.
   it("a session that expires under an open management dialog prompts above it, and its Reload reloads", async () => {
      const [page, close] = await open()
      try {
         await openFromSettings(page, "Recipes…")
         await waitDialog(page, "recipes", "Recipes")
         // The auth proxy's answer to an expired session, met by the next poll.
         d.proxy.fail(/^GET \/api\/state$/, { status: 302, redirectTo: "/login" })
         d.proxy.fail(/^GET \/login$/, LOGIN)
         await page.evaluate(() => window.dispatchEvent(new Event("online"))) // a poll
         await page.waitForSelector(".srr-popup[open]", { timeout: 20_000 })
         expect(await page.$eval(".srr-popup-text", (e) => e.textContent)).toBe(
            "Your session expired — reload to sign in again",
         )
         // Modal, and on top: a press at its Reload lands on it, not on the
         // Recipes dialog still open beneath it.
         const onTop = () =>
            page.$eval(".srr-popup-retry", (b) => {
               const r = b.getBoundingClientRect()
               const hit = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2)
               return b.closest("dialog")!.matches(":modal") && hit === b
            })
         expect(await onTop()).toBe(true)
         expect(await page.$("dialog.srr-mdlg.recipes[open]")).not.toBeNull()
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

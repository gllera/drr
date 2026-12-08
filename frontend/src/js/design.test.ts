// design.test.ts — unit coverage for the harness control panel's pure logic.
import { readFileSync } from "node:fs"
import { dirname, join } from "node:path"
import { fileURLToPath } from "node:url"

import { beforeEach, describe, expect, it } from "vitest"

import { stateHash, forceTransient, clearTransients, TRANSIENTS, buildPanel, type DesignTargets } from "./design"

// A minimal stand-in for the real skeleton: just the nodes the forcers touch.
function seedSkeleton() {
   document.body.innerHTML = `
      <dialog class="srr-dialog srr-popup"><div class="srr-popup-card"><span class="srr-popup-text"></span></div></dialog>
      <article class="srr-reader"><div class="srr-content"></div></article>
      <div class="srr-list"></div>
      <nav class="srr-toolbar">
         <span class="srr-tb-reader"><button class="srr-prev"></button><button class="srr-next"></button></span>
      </nav>`
}

describe("stateHash", () => {
   it("maps named states to hashes", () => {
      expect(stateHash({ kind: "list" })).toBe("#")
      expect(stateHash({ kind: "saved" })).toBe("#!~saved")
      expect(stateHash({ kind: "filter", token: "tech" })).toBe("#!tech")
      expect(stateHash({ kind: "search", query: "climate" })).toBe("#!q%3Aclimate")
      expect(stateHash({ kind: "reader", pos: 12 })).toBe("#12")
      expect(stateHash({ kind: "reader", pos: 12, token: "tech" })).toBe("#12!tech")
   })
})

describe("forceTransient / clearTransients", () => {
   beforeEach(seedSkeleton)

   it("opens the error popup", () => {
      forceTransient("error", document)
      expect(document.querySelector(".srr-popup")!.classList.contains("srr-popup-demo")).toBe(true)
      expect(document.querySelector(".srr-popup-text")!.textContent).not.toBe("")
   })

   it("pulses the reader left edge bell", () => {
      forceTransient("bell-left", document)
      const r = document.querySelector(".srr-reader")!
      expect(r.classList.contains("srr-bell-left")).toBe(true)
      expect(document.querySelector(".srr-prev")!.classList.contains("srr-edge-pulse")).toBe(true)
   })

   it("clearTransients removes every forced class", () => {
      for (const t of TRANSIENTS) forceTransient(t.id, document)
      clearTransients(document)
      expect(document.querySelector(".srr-popup")!.classList.contains("srr-popup-demo")).toBe(false)
      expect(document.querySelector(".srr-reader")!.classList.contains("srr-bell-left")).toBe(false)
   })
})

describe("the skeleton placeholder (D128)", () => {
   const SRC = join(dirname(fileURLToPath(import.meta.url)), "..") // frontend/src
   const read = (file: string) => readFileSync(join(SRC, file), "utf8")
   const count = (text: string, needle: string) => text.split(needle).length - 1

   // The harness boots the REAL app, which needs index.html's exact .srr-* DOM.
   // design.html carries no copy of it: parcel/transformer-skeleton.js puts
   // index.html's marked region where design.html's placeholder is, at build
   // time (its own test builds both pages and compares them). What is left to
   // pin here is the two files' half of that contract.
   it("design.html holds the placeholder once, and no skeleton of its own", () => {
      const html = read("design.html")
      expect(count(html, "<!-- srr:skeleton -->")).toBe(1)
      expect(html).not.toMatch(/srr:skeleton:(start|end)|srr-container|srr-toolbar/)
   })

   it("index.html marks its skeleton region once, start before end", () => {
      const html = read("index.html")
      expect([count(html, "<!-- srr:skeleton:start -->"), count(html, "<!-- srr:skeleton:end -->")]).toEqual([1, 1])
      expect(html.indexOf("<!-- srr:skeleton:start -->")).toBeLessThan(html.indexOf("<!-- srr:skeleton:end -->"))
   })

   // The harness's own rules (its control panel, the class-only stand-ins its
   // transients force) are design.css's, linked after styles.css so they win
   // its ties as they did at its end; the shipped stylesheets carry none.
   it("the harness's CSS is design.css's alone", () => {
      const harness = (css: string) => read(css).match(/#?srr-design[\w-]*|srr-[\w-]+-demo\b/g) ?? []
      for (const css of ["styles.css", "manage.css", "tokens.css"]) expect(harness(css), css).toEqual([])
      expect(harness("design.css")).toContain("#srr-design-panel")
      expect(read("design.html")).toMatch(/href="styles\.css"[\s\S]*href="design\.css"/)
   })

   // Keep unread, ★ and ↗ Open original on the kicker line (D97 addendum 2,
   // D132): the masthead's, beside the headline row, which is plain text
   // (no link to miss into), and out of the floating controls, whose DOM order
   // is every surface's row. The Summary toggle follows them, laid over the
   // byline's right end under the headline (D225).
   it("puts Keep unread, ★ and Open original beside the plain headline row, then the Summary toggle, out of the floating controls", () => {
      const doc = new DOMParser().parseFromString(readFileSync(join(SRC, "index.html"), "utf8"), "text/html")
      const actions = doc.querySelector(".srr-reader > .srr-masthead > .srr-article-actions")!
      expect([...actions.children].map((b) => b.className)).toEqual([
         "srr-keep-unread",
         "srr-save",
         "srr-open-original",
      ])
      // The kicker is the source alone; the headline row's last line is the
      // byline: the dateline, then the tier's filled dots (D225).
      expect([...doc.querySelector(".srr-title-row > .srr-kicker")!.children].map((c) => c.className)).toEqual([
         "srr-source",
      ])
      const byline = doc.querySelector(".srr-title-row > .srr-byline")!
      expect(byline.previousElementSibling?.matches("h1.srr-title")).toBe(true)
      expect([...byline.children].map((c) => c.className)).toEqual(["srr-date", "srr-byline-tier srr-tier"])
      // D168: the Summary toggle, named for itself, its key in its title; the
      // root's srr-reader-summarized shows it. The masthead's sibling of the
      // headline row as the actions are (D225), after them in the tab
      // order as it is below them on screen.
      const sum = doc.querySelector(".srr-reader > .srr-masthead > .srr-summary-toggle")!
      expect(sum.previousElementSibling).toBe(actions)
      expect([
         sum.getAttribute("type"),
         sum.getAttribute("aria-label"),
         sum.getAttribute("title"),
         sum.getAttribute("aria-keyshortcuts"),
         sum.getAttribute("aria-pressed"),
      ]).toEqual(["button", "Summary", "Summary (R)", "r", "false"])
      expect(actions.previousElementSibling?.matches("div.srr-title-row")).toBe(true)
      expect(doc.querySelector(".srr-title-row :is(a, button, [tabindex='0'])")).toBeNull()
      const open = doc.querySelector(".srr-open-original")!
      expect([
         open.tagName,
         open.getAttribute("rel"),
         open.getAttribute("aria-label"),
         open.getAttribute("title"),
         open.getAttribute("aria-keyshortcuts"),
         open.hasAttribute("href"),
         open.hasAttribute("hidden"),
      ]).toEqual(["A", "noreferrer", "Open original", "Open original (F)", "f", false, true])
      const keep = doc.querySelector(".srr-keep-unread")!
      expect([keep.getAttribute("type"), keep.getAttribute("aria-pressed"), keep.hasAttribute("disabled")]).toEqual([
         "button",
         "false",
         true,
      ])
      // Named for itself, its key in its title and aria-keyshortcuts, as ★ is.
      expect([
         keep.getAttribute("aria-label"),
         keep.getAttribute("title"),
         keep.getAttribute("aria-keyshortcuts"),
      ]).toEqual(["Keep unread", "Keep unread (U)", "u"])
      expect(doc.querySelector(".srr-toolbar .srr-save")).toBeNull()
      expect([...doc.querySelector(".srr-tb-reader")!.children].map((c) => c.className)).toEqual([
         "srr-back",
         "srr-lane",
         "srr-open-reader",
         "srr-prev",
         "srr-next",
      ])
   })
})

describe("buildPanel", () => {
   it("always renders the surface + transient + theme groups", () => {
      const panel = buildPanel({})
      const titles = [...panel.querySelectorAll(".srr-design-group-title")].map((e) => e.textContent)
      expect(titles).toEqual(["Surfaces", "Curated states", "Transient", "Theme"])
      // No targets → curated shows only its title + the run-fixture note.
      expect(panel.querySelector(".srr-design-note")!.textContent).toContain("make design-fixture")
   })

   it("adds curated buttons when targets are present", () => {
      const panel = buildPanel({ sampleTag: "tech", ferrToken: "4", longTitlePos: 9, richPos: 11, rtlPos: 12 })
      const labels = [...panel.querySelectorAll(".srr-design-btn")].map((e) => e.textContent)
      expect(labels).toContain("Tag: tech")
      expect(labels).toContain("Feed w/ error")
      expect(labels).toContain("Long title")
      expect(labels).toContain("Rich article")
      expect(labels).toContain("RTL article")
   })

   // The fixture's targets are article ids (drr has no positions), and the
   // newest article is one of them: an id above last_id is a 404 that lands on
   // the lane, not on its newest article.
   const click = (panel: HTMLElement, label: string) =>
      ([...panel.querySelectorAll(".srr-design-btn")].find((e) => e.textContent === label) as HTMLElement).click()

   it("opens the reader on the fixture's article ids", () => {
      const panel = buildPanel({ longTitlePos: 9, richPos: 11, rtlPos: 12, newestPos: 13 })
      for (const [label, hash] of [
         ["Long title", "#9"],
         ["Rich article", "#11"],
         ["RTL article", "#12"],
         ["Reader (newest)", "#13"],
      ]) {
         click(panel, label)
         expect([label, location.hash]).toEqual([label, hash])
      }
   })

   it("jumps past every id for the newest article when there is no fixture", () => {
      click(buildPanel({}), "Reader (newest)")
      expect(location.hash).toBe("#2147483647")
   })

   it("ignores an srr-era design.json's saved target: ★ Saved is seeded on the server, never in storage", () => {
      localStorage.clear()
      const panel = buildPanel({ sampleTag: "tech", savedDeletedChron: 3 } as DesignTargets)
      const buttons = [...panel.querySelectorAll(".srr-design-btn")] as HTMLElement[]
      expect(buttons.map((b) => b.textContent)).not.toContain("Saved (deleted feed)")
      for (const b of buttons) b.click()
      expect(localStorage.length).toBe(0)
   })
})

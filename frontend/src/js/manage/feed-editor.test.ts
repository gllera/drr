// manage/feed-editor.ts: the feed editor (admin's openFeedModal over the
// kit), the one feed card since D82, built by buildFeedEditor for its host —
// Settings › Feeds draws it in place (D206) — and left through
// the host's `leave` (a spy here). The delete question states what goes with
// the feed (D26); the /api/resolve probe carries the feed's secret grant and
// re-probes when the grant is edited (admin/preview.test.ts's cases, over
// mapi); a 409 on Save stays in the editor; a landed Save
// and a confirmed Delete leave it once, and an add hears its new id (feed 0
// included, D5, D42). Each setting is one div.field, and the Advanced
// fold's are grouped in four stages, Fetching to Showing (D208). In edit mode
// the card's head carries the title and the status block, the content line
// and the fetch notes follow it before the fields, "Fetch now" sits in the
// footer after Preview — all read from the resident state's feed — and
// dispose() aborts a "Fetch now" in flight.

import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest"
import type { Feed } from "../data"
import { shimDialog } from "../testkit/dialog"
import type { FeedListView, OverviewView } from "./types"

vi.mock("../refresh", () => ({ requestRefresh: vi.fn() }))
// The resident state the Health and Content sections read (feed-health.ts),
// and the read-state accessor behind the Content section's Unread row.
const data = vi.hoisted(() => ({ db: { feeds: {} as Record<number, Feed> } }))
vi.mock("../data", () => data)
const nav = vi.hoisted(() => ({ feedUnread: vi.fn<(feed: number) => number>(() => 0) }))
vi.mock("../nav", () => nav)

import { setNotice } from "./kit"
import { buildFeedEditor, checkChip, checkLabel, deleteConfirmQuestion } from "./feed-editor"
import { loadOverview } from "./overview"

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

// An external-ingest feed carrying an override on every axis — the shape
// whose probe must carry its own grant.
const FEED: FeedListView = feed({
   id: 7,
   title: "Telegram wire",
   url: "https://t.me/s/example",
   recipe: "tg",
   ingest: "srr-telegram",
   pipe: ["#default"],
   secrets: ["tg", "alerts"],
})

// The same feed as /api/state lists it (the resident state's row): healthy,
// nothing fetched, nothing stored.
const stateFeed = (over: Partial<Feed> & { id: number }): Feed => ({
   title: "News",
   url: "https://news.example/feed",
   tag: "",
   nt: false,
   exp: 0,
   wm: 0,
   ferr: "",
   last_ok: 0,
   fail_streak: 0,
   last_new: 0,
   cb: 0,
   ab: 0,
   total: 0,
   unread: 0,
   ...over,
})

const snapshot = (feeds: FeedListView[]): OverviewView => ({
   feeds,
   tags: [{ tag: "news", feeds: 1, articles: 3 }],
   recipes: { default: {}, tg: {} },
   gen: 1,
   last_id: -1,
   fetched_at: 0,
   total: 0,
   dedup_days: 30,
   version: "test",
})

const json = (status: number, body: unknown): Response =>
   new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } })

type FetchLike = (input: string, init?: RequestInit) => Promise<Response>
type Route = (path: string, init?: RequestInit) => Response

// A fetch answering by path: the overview snapshot for GET /api/overview,
// `routes` for the rest (default 200 {}).
function stubFetch(ov: OverviewView, routes: Record<string, Route> = {}) {
   const f = vi.fn<FetchLike>(async (input, init) => {
      const path = new URL(input, "http://localhost").pathname
      if (path === "/api/overview") return json(200, ov)
      const r = routes[path]
      return r ? r(path, init) : json(200, {})
   })
   vi.stubGlobal("fetch", f)
   return f
}

interface Sent {
   path: string
   search: string
   method?: string
   contentType?: string
   body: Record<string, unknown>
}

function sent(f: ReturnType<typeof stubFetch>, n: number): Sent {
   const [input, init] = f.mock.calls[n]
   const u = new URL(input, "http://localhost")
   return {
      path: u.pathname,
      search: u.search,
      method: init?.method,
      contentType: (init?.headers as Record<string, string> | undefined)?.["Content-Type"],
      body: typeof init?.body === "string" ? (JSON.parse(init.body) as Record<string, unknown>) : {},
   }
}

// The Save's request: an edit's PUT, or an add's POST /api/feeds. An edit's
// Save first re-reads the overview (D231), so it is not
// the call after the first read.
function saved(f: ReturnType<typeof stubFetch>): Sent {
   const i = f.mock.calls.findIndex(
      ([input, init]) =>
         init?.method === "PUT" ||
         (init?.method === "POST" && new URL(input, "http://localhost").pathname === "/api/feeds"),
   )
   expect(i).toBeGreaterThan(0)
   return sent(f, i)
}

// The probe's wire shape: a POST with a JSON body and nothing on the query
// string (the server answers a GET of the route with 405).
function expectProbe(f: ReturnType<typeof stubFetch>, n: number, path: string): Record<string, unknown> {
   const s = sent(f, n)
   expect(s.path).toBe(path)
   expect(s.method).toBe("POST")
   expect(s.search).toBe("")
   expect(s.contentType).toBe("application/json")
   return s.body
}

const $ = <T extends HTMLElement>(sel: string) => document.querySelector<T>(sel)
const editor = () => $<HTMLElement>("div.feed-editor")
const editorTitle = () => $(".feed-editor h3")?.textContent
const input = (id: string) => document.getElementById(id) as HTMLInputElement
const resolveStatus = (): string => $(".resolve-status")?.textContent || ""
const buttonByText = (text: string): HTMLButtonElement =>
   [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === text)!

// The editor in place, as Settings › Feeds draws it: built over the snapshot
// already read, shown, focused; `leave` and `saved` are its host's spies.
function mountEditor(f: FeedListView | null) {
   const leave = vi.fn()
   const saved = vi.fn<(id: number) => void>()
   const ed = buildFeedEditor(f, leave, saved)
   document.body.append(ed.el)
   ed.focus()
   return { ed, leave, saved }
}

// Every id the view creates, and every id a label or an aria reference of it
// names. Each must carry the reader's srr- prefix, which the sanitizer refuses
// to article content: an article's id comes earlier in the document, so an
// unprefixed one would take over a label's or a description's target.
const ID_REFS = ["for", "aria-describedby", "aria-controls", "aria-labelledby", "aria-activedescendant"]
const idsOf = (root: Element): string[] =>
   [...root.querySelectorAll("*")].flatMap((e) => [
      ...(e.id === "" ? [] : [e.id]),
      ...ID_REFS.flatMap((a) => (e.getAttribute(a) ?? "").split(/\s+/).filter((t) => t !== "")),
   ])

beforeAll(shimDialog)

beforeEach(() => {
   vi.clearAllMocks()
   document.body.replaceChildren()
   setNotice(() => {})
   data.db.feeds = {}
   nav.feedUnread.mockReset().mockReturnValue(0)
})

afterEach(() => {
   vi.unstubAllGlobals()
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

describe("/api/resolve probe", () => {
   it("carries the dialog's scopes and RE-PROBES when the field is edited", async () => {
      const f = stubFetch(snapshot([FEED]), {
         "/api/resolve": () => json(200, { url: FEED.url, title: "Telegram wire", items: 3 }),
      })
      await loadOverview()
      mountEditor(FEED)
      expect(editorTitle()).toBe("Edit feed #7")

      const urlIn = input("srr-feed-url")
      const secretsIn = input("srr-feed-secrets")
      expect(secretsIn.value).toBe("tg, alerts")

      // Probe once (Enter forces it) so checkURL's `probed` memo is armed — it
      // is keyed on the URL ALONE, which is why the re-probe below must force.
      urlIn.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", cancelable: true }))
      await vi.waitFor(() => expect(resolveStatus()).toContain("3 items"))
      expect(f).toHaveBeenCalledTimes(2) // the overview read, then the probe
      expect(expectProbe(f, 1, "/api/resolve")).toEqual({
         url: FEED.url,
         recipe: "tg",
         ingest: "srr-telegram",
         secrets: ["tg", "alerts"],
      })

      // Editing the grant changes what the probe can authenticate as, so it must
      // re-run even though the URL did not move.
      secretsIn.value = "tg"
      secretsIn.dispatchEvent(new Event("change"))
      await vi.waitFor(() => expect(f).toHaveBeenCalledTimes(3))
      expect(expectProbe(f, 2, "/api/resolve").secrets).toEqual(["tg"])
   })

   it("sends no secrets when the scopes field is empty", async () => {
      const f = stubFetch(snapshot([{ ...FEED, secrets: [] }]), {
         "/api/resolve": () => json(200, { url: FEED.url, title: "Telegram wire", items: 3 }),
      })
      await loadOverview()
      mountEditor({ ...FEED, secrets: [] })

      expect(input("srr-feed-secrets").value).toBe("")
      input("srr-feed-url").dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", cancelable: true }))

      await vi.waitFor(() => expect(f).toHaveBeenCalledTimes(2))
      expect(expectProbe(f, 1, "/api/resolve").secrets ?? []).toEqual([])
   })
})

describe("save", () => {
   it("a 409 on save stays in the editor", async () => {
      const f = stubFetch(snapshot([FEED]), {
         "/api/feeds/7": () => json(409, { error: "store busy" }),
      })
      await loadOverview()
      const { leave, saved } = mountEditor(FEED)
      buttonByText("Save").click()
      await vi.waitFor(() => expect($(".formerr")?.textContent).toContain("holds the store lock"))
      expect($(".formerr")?.textContent).toContain("store busy")
      expect(leave).not.toHaveBeenCalled()
      expect(saved).not.toHaveBeenCalled()
      const s = sent(f, 2)
      expect(sent(f, 1)).toMatchObject({ method: "GET", path: "/api/overview" })
      expect(s.path).toBe("/api/feeds/7")
      expect(s.method).toBe("PUT")
      expect(s.contentType).toBe("application/json")
      // The body is full-replace: every override rides it.
      expect(s.body).toMatchObject({ title: "Telegram wire", url: FEED.url, recipe: "tg", secrets: ["tg", "alerts"] })
   })

   // The host disposed the editor (the operator moved on) while the PUT was
   // out: the refusal is noticed, naming the feed, since its box is gone.
   it("a refused save after the editor was left is noticed, naming the feed", async () => {
      const shown: string[] = []
      setNotice((t) => shown.push(t))
      stubFetch(snapshot([FEED]), { "/api/feeds/7": () => json(409, { error: "store busy" }) })
      await loadOverview()
      const { ed, leave } = mountEditor(FEED)
      buttonByText("Save").click()
      ed.el.remove()
      await vi.waitFor(() =>
         expect(shown).toEqual([
            "Could not save feed Telegram wire: the fetch loop holds the store lock — retry (store busy)",
         ]),
      )
      expect(leave).not.toHaveBeenCalled()
   })

   // The body is every field: a feed changed or deleted since the editor
   // opened is not overwritten (D231). The editor keeps what
   // was typed, and Reload is the host's.
   it("an edit's Save re-reads first and sends nothing over a feed changed or deleted meanwhile", async () => {
      stubFetch(snapshot([FEED]))
      await loadOverview()
      const reload = vi.fn()
      const leave = vi.fn()
      const ed = buildFeedEditor(FEED, leave, undefined, reload)
      document.body.append(ed.el)
      input("srr-feed-title").value = "Mine"
      const f = stubFetch(snapshot([{ ...FEED, secrets: ["tg"] }]))
      buttonByText("Save").click()
      await vi.waitFor(() => expect($(".formerr")?.textContent).toBe("This feed changed since you opened it. Reload"))
      expect(f.mock.calls.map(([, init]) => init?.method)).toEqual(["GET"])
      expect(input("srr-feed-title").value).toBe("Mine")
      expect(leave).not.toHaveBeenCalled()
      $<HTMLButtonElement>(".formerr button.stale-reload")!.click()
      expect(reload).toHaveBeenCalledTimes(1)

      stubFetch(snapshot([]))
      buttonByText("Save").click()
      await vi.waitFor(() =>
         expect($(".formerr")?.textContent).toBe("This feed was deleted since you opened it. Reload"),
      )
      // Unchanged, it saves as before.
      const g = stubFetch(snapshot([FEED]), { "/api/feeds/7": () => json(200, { ok: true }) })
      buttonByText("Save").click()
      await vi.waitFor(() => expect(leave).toHaveBeenCalledTimes(1))
      expect(saved(g).body).toMatchObject({ title: "Mine" })
   })

   it('a feed storing recipe "default" lights the default chip and saves it back unchanged', async () => {
      const stored = { ...FEED, recipe: "default" }
      const f = stubFetch(snapshot([stored]), { "/api/feeds/7": () => json(200, { ok: true }) })
      await loadOverview()
      mountEditor(stored)
      const chips = () => [
         ...document.querySelectorAll<HTMLButtonElement>(".tag-chips[aria-label=Recipe] .chip.recipe"),
      ]
      expect(chips().map((b) => b.getAttribute("aria-pressed"))).toEqual(["true", "false"])
      buttonByText("Save").click()
      await vi.waitFor(() => expect(f.mock.calls.some(([, init]) => init?.method === "PUT")).toBe(true))
      expect(saved(f).body).toMatchObject({ recipe: "default" })
   })

   it('a feed storing recipe "default" sends the picked chip', async () => {
      const stored = { ...FEED, recipe: "default" }
      const f = stubFetch(snapshot([stored]), { "/api/feeds/7": () => json(200, { ok: true }) })
      await loadOverview()
      mountEditor(stored)
      const chip = (t: string) =>
         [...document.querySelectorAll<HTMLButtonElement>(".tag-chips[aria-label=Recipe] .chip.recipe")].find(
            (b) => b.textContent === t,
         )!
      // Picking a chip re-probes, so the saves are told apart by method.
      const puts = () => f.mock.calls.flatMap(([, init], i) => (init?.method === "PUT" ? [sent(f, i).body] : []))
      chip("tg").click()
      buttonByText("Save").click()
      await vi.waitFor(() => expect(puts()).toHaveLength(1))
      expect(puts()[0]).toMatchObject({ recipe: "tg" })
   })

   it("picking default after another chip sends an empty recipe", async () => {
      const stored = { ...FEED, recipe: "default" }
      const f = stubFetch(snapshot([stored]), { "/api/feeds/7": () => json(200, { ok: true }) })
      await loadOverview()
      mountEditor(stored)
      const chip = (t: string) =>
         [...document.querySelectorAll<HTMLButtonElement>(".tag-chips[aria-label=Recipe] .chip.recipe")].find(
            (b) => b.textContent === t,
         )!
      chip("tg").click()
      chip("default").click()
      buttonByText("Save").click()
      await vi.waitFor(() => expect(f.mock.calls.some(([, init]) => init?.method === "PUT")).toBe(true))
      const i = f.mock.calls.findIndex(([, init]) => init?.method === "PUT")
      expect(sent(f, i).body).toMatchObject({ recipe: "" })
   })

   it("a saved edit PUTs, hears its id, leaves once, asks for a refresh and notices", async () => {
      const shown: string[] = []
      setNotice((t) => shown.push(t))
      stubFetch(snapshot([FEED]), { "/api/feeds/7": () => json(200, { ok: true }) })
      await loadOverview()
      const { leave, saved } = mountEditor(FEED)
      input("srr-feed-title").value = "Telegram prime"
      buttonByText("Save").click()
      await vi.waitFor(() => expect(shown).toEqual(["Updated Telegram prime"]))
      expect(leave).toHaveBeenCalledTimes(1)
      expect(saved).toHaveBeenCalledWith(7)
      // The id is heard before the leave, so the host knows where to go back to.
      expect(saved.mock.invocationCallOrder[0]).toBeLessThan(leave.mock.invocationCallOrder[0])
      const refresh = await import("../refresh")
      expect(refresh.requestRefresh).toHaveBeenCalled()
   })

   it("add mode POSTs /api/feeds, requires a URL, and hears the new feed's id from the answer", async () => {
      const f = stubFetch(snapshot([]), { "/api/feeds": () => json(200, { id: 0 }) })
      await loadOverview()
      const { leave, saved } = mountEditor(null)
      expect(editorTitle()).toBe("Add feed")
      buttonByText("Add feed").click()
      expect($(".formerr")?.textContent).toBe("a URL is required")
      expect(f).toHaveBeenCalledTimes(1) // the overview read only
      input("srr-feed-url").value = "https://example.com/feed"
      buttonByText("Add feed").click()
      await vi.waitFor(() => expect(leave).toHaveBeenCalledTimes(1))
      expect(saved).toHaveBeenCalledWith(0) // feed 0 is an id like any other (D5)
      const s = sent(f, 1)
      expect(s.path).toBe("/api/feeds")
      expect(s.method).toBe("POST")
      expect(s.body).toMatchObject({ url: "https://example.com/feed", pipe: [], secrets: [] })
   })

   it("Cancel leaves without a request; a confirmed Delete DELETEs and leaves once", async () => {
      const f = stubFetch(snapshot([FEED]), { "/api/feeds/7": () => json(200, { status: "deleted" }) })
      await loadOverview()
      const { leave } = mountEditor(FEED)
      buttonByText("Cancel").click()
      expect(leave).toHaveBeenCalledTimes(1)
      expect(f).toHaveBeenCalledTimes(1) // the overview read only
      leave.mockClear()
      buttonByText("Delete").click()
      await vi.waitFor(() => expect($("dialog.confirm-dialog")).not.toBeNull())
      expect($(".confirm-msg")?.textContent).toBe('Delete feed "Telegram wire" and its 0 stored articles?')
      $<HTMLButtonElement>("dialog.confirm-dialog button.btn.danger")!.click()
      // The DELETE, then the snapshot's re-read: the Delete has settled.
      await vi.waitFor(() => expect(f).toHaveBeenCalledTimes(3))
      expect(sent(f, 1)).toMatchObject({ method: "DELETE", path: "/api/feeds/7" })
      await vi.waitFor(() => expect(leave).toHaveBeenCalled())
      await new Promise((r) => setTimeout(r, 0))
      expect(leave).toHaveBeenCalledTimes(1)
   })
})

describe("the editor", () => {
   it("every id it creates or names is srr- prefixed, the Health readout's included", async () => {
      data.db.feeds = { 7: stateFeed({ id: 7, title: "Telegram wire", ferr: "boom", fail_streak: 1 }) }
      stubFetch(snapshot([FEED]))
      await loadOverview()
      mountEditor(FEED)
      const ids = idsOf(editor()!)
      expect(ids).toEqual(expect.arrayContaining(["srr-feed-title", "srr-feed-url", "srr-feed-health-detail"]))
      expect(ids.filter((id) => !id.startsWith("srr-"))).toEqual([])
      // Each label still finds its own control.
      for (const l of editor()!.querySelectorAll<HTMLLabelElement>("label[for]")) expect(l.control).not.toBeNull()
   })

   it("the editor offers Delete and Preview in edit mode, neither in add mode", async () => {
      stubFetch(snapshot([FEED]))
      await loadOverview()
      mountEditor(FEED)
      expect(buttonByText("Delete")).toBeDefined()
      expect(buttonByText("Preview")).toBeDefined()
      document.body.replaceChildren()
      mountEditor(null)
      expect(buttonByText("Delete")).toBeUndefined()
      expect(buttonByText("Preview")).toBeUndefined()
   })

   it("the tag is picked from chips: untagged, the overview's tags, then + (New tag) which opens the box", async () => {
      stubFetch(snapshot([FEED]))
      await loadOverview()
      mountEditor(null)
      const chips = () => [...document.querySelectorAll<HTMLButtonElement>(".tag-chips[aria-label=Tag] .chip.choice")]
      expect(chips().map((c) => c.textContent)).toEqual(["untagged", "news", "+"])
      expect(chips()[2].getAttribute("aria-label")).toBe("New tag")
      expect(chips()[2].title).toBe("New tag")
      // Add mode starts untagged; the box is hidden.
      expect(chips().map((c) => c.getAttribute("aria-pressed"))).toEqual(["true", "false", "false"])
      expect(input("srr-feed-tag").hidden).toBe(true)
      chips()[1].click()
      expect(chips().map((c) => c.getAttribute("aria-pressed"))).toEqual(["false", "true", "false"])
      expect(input("srr-feed-tag").hidden).toBe(true)
      // The + chip shows the (empty) box, focused, and takes the pressed state.
      chips()[2].click()
      expect(input("srr-feed-tag").hidden).toBe(false)
      expect(input("srr-feed-tag").value).toBe("")
      expect(document.activeElement).toBe(input("srr-feed-tag"))
      expect(chips().map((c) => c.getAttribute("aria-pressed"))).toEqual(["false", "false", "true"])
      input("srr-feed-tag").value = " fresh "
      input("srr-feed-tag").dispatchEvent(new Event("input"))
      // A chip pick hides and clears the box again.
      chips()[0].click()
      expect(input("srr-feed-tag").hidden).toBe(true)
      expect(input("srr-feed-tag").value).toBe("")
      expect(chips()[0].getAttribute("aria-pressed")).toBe("true")
   })

   it("the save reads the chip's tag, or the box's trimmed name while minting", async () => {
      const f = stubFetch(snapshot([FEED]), { "/api/feeds/7": () => json(200, { ok: true }) })
      await loadOverview()
      const first = mountEditor(FEED)
      const chips = () => [...document.querySelectorAll<HTMLButtonElement>(".tag-chips[aria-label=Tag] .chip.choice")]
      // The save's leave re-reads the overview, so the PUTs are found by
      // method, not by call index.
      const puts = () => f.mock.calls.map((_, i) => sent(f, i)).filter((c) => c.method === "PUT")
      chips()[1].click()
      buttonByText("Save").click()
      await vi.waitFor(() => expect(puts()).toHaveLength(1))
      expect(puts()[0].body).toMatchObject({ tag: "news" })
      await vi.waitFor(() => expect(first.leave).toHaveBeenCalledTimes(1))
      document.body.replaceChildren()
      mountEditor(FEED)
      chips()[2].click()
      input("srr-feed-tag").value = " fresh "
      input("srr-feed-tag").dispatchEvent(new Event("input"))
      buttonByText("Save").click()
      await vi.waitFor(() => expect(puts()).toHaveLength(2))
      expect(puts()[1].body).toMatchObject({ tag: "fresh" })
   })

   it("a feed whose tag the snapshot does not list opens minting, the name in the box", async () => {
      stubFetch(snapshot([FEED]))
      await loadOverview()
      mountEditor({ ...FEED, tag: "orphan" })
      expect(input("srr-feed-tag").hidden).toBe(false)
      expect(input("srr-feed-tag").value).toBe("orphan")
      const chips = [...document.querySelectorAll<HTMLButtonElement>(".tag-chips[aria-label=Tag] .chip.choice")]
      expect(chips.map((c) => c.getAttribute("aria-pressed"))).toEqual(["false", "false", "true"])
   })

   // D208: one div.field per setting, its label first.
   const fields = (root: Element) => [...root.querySelectorAll<HTMLElement>(":scope > .field")]
   const names = (fs: HTMLElement[]) => fs.map((f) => f.firstElementChild!.textContent)

   it("one field per setting: Title, URL, Tag, Recipe in edit mode (URL first to add), the label/for pairing kept", async () => {
      stubFetch(snapshot([FEED]))
      await loadOverview()
      mountEditor(FEED)
      const top = fields(editor()!)
      expect(names(top)).toEqual(["Title", "URL", "Tag", "Recipe"])
      const [title, url, tag, recipe] = top
      expect(title.querySelector("label[for=srr-feed-title]")?.nextElementSibling).toBe(input("srr-feed-title"))
      // The URL's probe line follows its box, inside the field.
      expect(input("srr-feed-url").nextElementSibling).toBe(url.querySelector(".resolve-status"))
      // Tag: the label, the chips and the (hidden) name box, in that order.
      const tagLabel = tag.querySelector<HTMLLabelElement>(":scope > label[for=srr-feed-tag]")!
      expect(tagLabel.nextElementSibling).toBe(tag.querySelector(".tag-chips[aria-label=Tag]"))
      expect(tagLabel.nextElementSibling!.nextElementSibling).toBe(input("srr-feed-tag"))
      expect(tag.querySelector(".tag-chips .chip.choice:not(.none):not(.new)")?.textContent).toBe("news")
      // Recipe: the label and the recipe chips, a named group (default first, the feed's active).
      const recipes = [...recipe.querySelectorAll<HTMLButtonElement>(".tag-chips[aria-label=Recipe] .chip.recipe")]
      expect(recipes.map((b) => b.textContent)).toEqual(["default", "tg"])
      expect(recipes.map((b) => b.getAttribute("aria-pressed"))).toEqual(["false", "true"])
      expect(recipe.querySelector("input")).toBeNull()
      // Recipe is the last field before the Advanced fold.
      expect(recipe.nextElementSibling).toBe($(".feed-editor details.adv"))

      document.body.replaceChildren()
      mountEditor(null)
      expect(names(fields(editor()!))).toEqual(["URL", "Title", "Tag", "Recipe"])
   })

   it("the Advanced fold groups its fields in the order an article meets them, its chips in the same order", async () => {
      stubFetch(snapshot([]))
      await loadOverview()
      const all = feed({
         id: 3,
         check_minutes: 60,
         ingest: "srr-telegram",
         secrets: ["tg"],
         pipe: ["#default"],
         summarize: true,
         expire_days: 30,
         dedup_days: -1,
         dedup_title: true,
         no_title: true,
      })
      mountEditor(all)
      const adv = $<HTMLDetailsElement>(".feed-editor details.adv")!
      const stages = [...adv.querySelectorAll<HTMLElement>(":scope > .adv-stage")]
      expect(stages.map((s) => s.firstElementChild!.matches("h4") && s.firstElementChild!.textContent)).toEqual([
         "Fetching",
         "Processing",
         "Keeping",
         "Showing",
      ])
      expect(stages.map((s) => names(fields(s)))).toEqual([
         ["Check at most every", "Ingest", "Secret scopes"],
         ["Pipe", "Summarize new articles"],
         ["Expire after", "Duplicate window", "Also dedup by title"],
         ["Hide article titles"],
      ])
      // Every control of the fold is in a stage; nothing hangs loose under the summary.
      expect([...adv.children].map((c) => c.tagName)).toEqual(["SUMMARY", "DIV", "DIV", "DIV", "DIV"])
      // A checkbox's field starts with its label.check, the box inside it.
      expect(input("srr-feed-summarize").closest(".field")!.firstElementChild).toBe(
         input("srr-feed-summarize").parentElement,
      )
      expect(input("srr-feed-expire").closest(".field")!.querySelector("label[for=srr-feed-expire]")).not.toBeNull()
      expect(input("srr-feed-dedup").closest(".field")!.querySelector("label[for=srr-feed-dedup]")).not.toBeNull()
      // Closed, the summary's chips name the values set in the fold's order.
      adv.open = false
      adv.dispatchEvent(new Event("toggle"))
      expect([...adv.querySelectorAll("summary .chip")].map((c) => c.textContent)).toEqual([
         "every 1h",
         "ingest",
         "secrets",
         "pipe",
         "summarize",
         "expire 30d",
         "dedup off",
         "dedup title",
         "no titles",
      ])
   })
})

// The feed card's other half (D82, spec §4.6): in edit mode the head
// (`.card-head`) holds the title and the status block (`.srr-feed-status`: one
// line — the grade button that folds the detail grid open, the fetch age),
// then the content one-liner (`.srr-info-content`) and the notes block
// (`.srr-status-notes`: the error box, "N new articles") precede the fields,
// and "Fetch now" is a footer button right after Preview — all built from the
// resident state's feed; add mode and a feed the state does not list have
// none of it; dispose() aborts a "Fetch now" in flight, and
// so does the dialog wrapper's Escape.
describe("the status block, the content line and the notes", () => {
   const head = () => editor()!.querySelector<HTMLElement>(":scope > div.card-head")
   const statusSec = () => head()!.querySelector<HTMLElement>(":scope > div.srr-feed-status")
   const contentLine = () => editor()!.querySelector<HTMLElement>(":scope > p.srr-info-content")
   const notes = () => editor()!.querySelector<HTMLElement>(":scope > div.srr-status-notes")
   const readouts = () =>
      editor()!.querySelectorAll(
         ":scope > .card-head > .srr-feed-status, :scope > .srr-info-content, :scope > .srr-status-notes",
      )
   const footer = () => editor()!.querySelector<HTMLElement>(":scope > .row")!
   const fetchBtn = () => footer().querySelector<HTMLButtonElement>(":scope > .srr-info-fetch")
   const gradeBtn = () => statusSec()!.querySelector<HTMLButtonElement>(".srr-status-line button.srr-info-health")!
   // The grade button's own word, without the "×N" streak badge it may carry.
   const gradeText = (btn: HTMLElement): string =>
      [...btn.childNodes]
         .filter((n) => n.nodeType === Node.TEXT_NODE)
         .map((n) => n.textContent)
         .join("")
         .trim()
   const rowsOf = (sec: HTMLElement) =>
      new Map(
         [...sec.querySelectorAll(".srr-status-detail .srr-info-grid dt")].map((dt) => [
            dt.textContent,
            dt.nextElementSibling!.textContent,
         ]),
      )
   const enc = new TextEncoder()
   const frame = (event: string, payload: unknown) => `event: ${event}\ndata: ${JSON.stringify(payload)}\n\n`
   // An SSE answer that stays open until the request's signal aborts it, the
   // way a real fetch's body does.
   const heldSSE = (frames: string[], signal?: AbortSignal | null): Response =>
      new Response(
         new ReadableStream<Uint8Array>({
            start(c) {
               for (const f of frames) c.enqueue(enc.encode(f))
               signal?.addEventListener("abort", () =>
                  c.error(signal.reason ?? new DOMException("aborted", "AbortError")),
               )
            },
         }),
         { status: 200, headers: { "Content-Type": "text/event-stream" } },
      )
   const tick = () => new Promise((r) => setTimeout(r, 0))
   const settle = async () => {
      for (let i = 0; i < 10; i++) await tick()
   }

   it("edit mode heads the card with the title and the status block, then the content line and the notes before the fields (feed 0 included, D5)", async () => {
      const zero = feed({
         id: 0,
         title: "Zero",
         url: "https://zero.example/rss",
         fail_streak: 2,
         total: 12,
         past_week: 4,
      })
      data.db.feeds = {
         0: stateFeed({ id: 0, title: "Zero", ferr: "boom", fail_streak: 2, total: 12, unread: 3, cb: 2048 }),
      }
      nav.feedUnread.mockImplementation((id) => (id === 0 ? 3 : 99))
      stubFetch(snapshot([zero]))
      await loadOverview()
      mountEditor(zero)
      expect(editorTitle()).toBe("Edit feed #0")
      const status = statusSec()!
      const content = contentLine()!
      const fetchNotes = notes()!
      expect(status).not.toBeNull()
      expect(content).not.toBeNull()
      expect(fetchNotes).not.toBeNull()
      expect(readouts()).toHaveLength(3)
      // No section title any more: the status line shares the heading's row.
      expect(status.querySelector(".srr-info-sec-title")).toBeNull()
      // Placement: the head (the title, then the status block) is the editor's
      // first child; the content line and the notes follow it; the Title field
      // comes next; the error box and the footer row close the editor.
      const dlg = editor()!
      expect(dlg.firstElementChild).toBe(head())
      expect(head()!.childElementCount).toBe(2)
      expect(head()!.children[0]).toBe($(".feed-editor h3"))
      expect(head()!.children[1]).toBe(status)
      expect(content.previousElementSibling).toBe(head())
      expect(fetchNotes.previousElementSibling).toBe(content)
      expect(fetchNotes.nextElementSibling).toBe($(".feed-editor label[for=srr-feed-title]")!.parentElement)
      expect($(".feed-editor .formerr")?.nextElementSibling).toBe(footer())
      expect(dlg.lastElementChild).toBe(footer())
      // The status line: the grade button (its word, its streak badge, the
      // three-line title) and the fetch age — no action of its own.
      const btn = gradeBtn()
      expect(gradeText(btn)).toBe("Error")
      expect(btn.getAttribute("data-grade")).toBe("crit")
      expect(btn.querySelector(".srr-status-streak")?.textContent).toBe("×2")
      expect(btn.getAttribute("aria-expanded")).toBe("false")
      expect(btn.getAttribute("aria-controls")).toBe("srr-feed-health-detail")
      const titleLines = (btn.getAttribute("title") ?? "").split("\n")
      expect(titleLines).toHaveLength(3)
      expect(titleLines[0]).toMatch(/^Last fetched: /)
      expect(titleLines[1]).toMatch(/^Last new article: /)
      expect(titleLines[2]).toMatch(/^Latest published: /)
      expect(status.querySelector(".srr-status-line .srr-status-age")?.textContent).toBe("never fetched")
      expect(status.querySelectorAll(".srr-info-actions, .srr-info-fetch")).toHaveLength(0)
      // Fetch now is a footer button, right after Preview: Delete, Preview,
      // Fetch now, Cancel, Save.
      expect([...footer().children].map((b) => b.textContent)).toEqual([
         "Delete",
         "Preview",
         "Fetch now",
         "Cancel",
         "Save",
      ])
      expect(fetchBtn()).toBe(buttonByText("Fetch now"))
      expect(fetchBtn()!.previousElementSibling).toBe(buttonByText("Preview"))
      // The detail grid is folded away, reachable from the button.
      const detail = status.querySelector<HTMLElement>(".srr-status-detail")!
      expect(detail.id).toBe("srr-feed-health-detail")
      expect(detail.hidden).toBe(true)
      expect(detail.querySelector("dl.srr-info-grid")).not.toBeNull()
      const hr = rowsOf(status)
      expect([...hr.keys()]).toEqual(["Last fetched", "Last new article", "Latest published", "Failed attempts"])
      expect(hr.get("Failed attempts")).toBe("2")
      // The feed's error is the notes block's one line, not the status block's.
      expect(fetchNotes.querySelector(".srr-info-error")?.textContent).toBe("boom")
      expect(fetchNotes.childElementCount).toBe(1)
      expect(status.querySelector(".srr-info-error")).toBeNull()
      // Content: the live counts in one line, the past week's from the
      // snapshot (D169); Retention is the editor's own field.
      expect(content.textContent).toMatch(/^~.* · 12 articles · ~4 a week · 3 unread$/)
      expect(content.hasAttribute("title")).toBe(false) // ab is 0
      expect(content.textContent).not.toContain("Retention")
      expect(content.querySelectorAll(".srr-info-actions")).toHaveLength(0)
      // The editor's own fields are untouched by the readouts.
      expect(input("srr-feed-url").value).toBe("https://zero.example/rss")
      expect(buttonByText("Save")).toBeDefined()
      expect(buttonByText("Delete")).toBeDefined()
   })

   it("a healthy feed reads Healthy with no streak badge and no Failed attempts row; assets join the content line", async () => {
      data.db.feeds = { 7: stateFeed({ id: 7, title: "Telegram wire", total: 1, unread: 1, cb: 512, ab: 4096 }) }
      nav.feedUnread.mockReturnValue(1)
      stubFetch(snapshot([FEED]))
      await loadOverview()
      mountEditor(FEED)
      const btn = gradeBtn()
      expect(gradeText(btn)).toBe("Healthy")
      expect(btn.getAttribute("data-grade") ?? "").toBe("")
      expect(btn.querySelector(".srr-status-streak")).toBeNull()
      expect(rowsOf(statusSec()!).has("Failed attempts")).toBe(false)
      expect(notes()!.querySelector(".srr-info-error")).toBeNull()
      expect(notes()!.childElementCount).toBe(0) // nothing to note yet
      // FEED's snapshot row has no past_week: the part is left out.
      expect(contentLine()!.textContent).toMatch(/^~.* · 1 article · 1 unread$/)
      expect(contentLine()!.title).toMatch(/^.* text · .* assets$/)
   })

   it("add mode has neither readout", async () => {
      data.db.feeds = { 7: stateFeed({ id: 7 }) }
      stubFetch(snapshot([]))
      await loadOverview()
      mountEditor(null)
      expect(editorTitle()).toBe("Add feed")
      expect(readouts()).toHaveLength(0)
      // The head is the title alone, and the footer has no Fetch now.
      expect(head()!.childElementCount).toBe(1)
      expect(head()!.firstElementChild).toBe($(".feed-editor h3"))
      expect(document.querySelectorAll(".feed-editor .srr-info-fetch")).toHaveLength(0)
      expect([...footer().children].map((b) => b.textContent)).toEqual(["Cancel", "Add feed"])
   })

   it("a feed the resident state does not list opens with neither readout", async () => {
      data.db.feeds = { 1: stateFeed({ id: 1 }) } // another feed; 7 is not there yet
      stubFetch(snapshot([FEED]))
      await loadOverview()
      mountEditor(FEED)
      expect(editorTitle()).toBe("Edit feed #7")
      expect(readouts()).toHaveLength(0)
      expect(head()!.childElementCount).toBe(1)
      expect(fetchBtn()).toBeNull()
      expect([...footer().children].map((b) => b.textContent)).toEqual(["Delete", "Preview", "Cancel", "Save"])
      expect(input("srr-feed-title").value).toBe("Telegram wire")
   })

   it("dispose() aborts a Fetch now in flight and nothing is painted after", async () => {
      data.db.feeds = { 7: stateFeed({ id: 7, title: "Telegram wire" }) }
      let signal: AbortSignal | null | undefined
      stubFetch(snapshot([FEED]), {
         "/api/fetch": (_p, init) => {
            signal = init?.signal
            return heldSSE([frame("feed", { id: 7, title: "Telegram wire", new: 1 })], signal)
         },
      })
      await loadOverview()
      const { ed } = mountEditor(FEED)
      const btn = fetchBtn()!
      btn.click()
      await settle()
      expect(signal).toBeDefined()
      expect(signal!.aborted).toBe(false)
      expect(notes()!.querySelector(".srr-info-new")?.textContent).toBe("1 new article")
      expect(btn.disabled).toBe(true)
      const box = editor()!
      const before = box.innerHTML
      box.remove() // the host moves on: the editor leaves the page and is disposed
      ed.dispose()
      expect(signal!.aborted).toBe(true)
      await settle()
      expect(box.innerHTML).toBe(before) // the detached editor was not written to
      expect(btn.disabled).toBe(true)
      const refresh = await import("../refresh")
      expect(refresh.requestRefresh).not.toHaveBeenCalled() // the stream never reached its end
   })
})

describe("check at most every", () => {
   const HINT = "drr decides is the usual schedule. Fetch all and Fetch now still check at once."
   const group = () => $<HTMLElement>('div.tag-chips[aria-label="Check at most every"]')!
   const chips = () => [...group().querySelectorAll<HTMLButtonElement>("button.chip.choice.check")]
   const texts = () => chips().map((b) => b.textContent)
   const pressed = () => chips().filter((b) => b.getAttribute("aria-pressed") === "true")
   const chip = (t: string) => chips().find((b) => b.textContent === t)!

   it("offers drr decides · 1 h · 6 h · 24 h, drr decides active for a new feed (D135)", async () => {
      stubFetch(snapshot([]))
      await loadOverview()
      mountEditor(null)
      expect(group().getAttribute("role")).toBe("group")
      expect(texts()).toEqual(["drr decides", "1 h", "6 h", "24 h"])
      expect(pressed().map((b) => b.textContent)).toEqual(["drr decides"])
      expect(group().parentElement?.textContent).toContain(HINT)
      expect(group().parentElement?.querySelector("label")?.textContent).toBe("Check at most every")
   })

   it("a stored 60 opens with 1 h active and the fold open with an every 1h chip", async () => {
      const f = feed({ id: 3, check_minutes: 60 })
      stubFetch(snapshot([f]))
      await loadOverview()
      mountEditor(f)
      expect(pressed().map((b) => b.textContent)).toEqual(["1 h"])
      const adv = $<HTMLDetailsElement>("details.adv")!
      expect(adv.open).toBe(true)
      expect([...adv.querySelectorAll("summary .chip")].map((c) => c.textContent)).toContain("every 1h")
   })

   it("a stored 45 shows an extra active 45 min chip and an untouched save keeps 45", async () => {
      const f = feed({ id: 3, check_minutes: 45 })
      const fx = stubFetch(snapshot([f]), { "/api/feeds/3": () => json(200, { ok: true }) })
      await loadOverview()
      const ed = mountEditor(f)
      expect(texts()).toEqual(["drr decides", "1 h", "6 h", "24 h", "45 min"])
      expect(pressed().map((b) => b.textContent)).toEqual(["45 min"])
      buttonByText("Save").click()
      await vi.waitFor(() => expect(ed.leave).toHaveBeenCalledTimes(1))
      expect(saved(fx).body.check_minutes).toBe(45)
   })

   it("picking 6 h sends 360 and drops the extra chip", async () => {
      const f = feed({ id: 3, check_minutes: 45 })
      const fx = stubFetch(snapshot([f]), { "/api/feeds/3": () => json(200, { ok: true }) })
      await loadOverview()
      const ed = mountEditor(f)
      chip("6 h").click()
      expect(texts()).toEqual(["drr decides", "1 h", "6 h", "24 h"])
      expect(pressed().map((b) => b.textContent)).toEqual(["6 h"])
      buttonByText("Save").click()
      await vi.waitFor(() => expect(ed.leave).toHaveBeenCalledTimes(1))
      expect(saved(fx).body.check_minutes).toBe(360)
   })

   it("drr decides sends 0, in edit and in add mode", async () => {
      const f = feed({ id: 3, check_minutes: 60 })
      const fx = stubFetch(snapshot([f]), { "/api/feeds/3": () => json(200, { ok: true }) })
      await loadOverview()
      const ed = mountEditor(f)
      chip("drr decides").click()
      buttonByText("Save").click()
      await vi.waitFor(() => expect(ed.leave).toHaveBeenCalledTimes(1))
      expect(saved(fx).body.check_minutes).toBe(0)

      document.body.replaceChildren()
      const g = stubFetch(snapshot([]), { "/api/feeds": () => json(200, { id: 0 }) })
      await loadOverview()
      const added = mountEditor(null)
      input("srr-feed-url").value = "https://example.com/feed"
      buttonByText("Add feed").click()
      await vi.waitFor(() => expect(added.leave).toHaveBeenCalledTimes(1))
      expect(sent(g, 1).body.check_minutes).toBe(0)
   })

   it("checkLabel and checkChip", () => {
      const rows: [number, string, string][] = [
         [60, "1 h", "every 1h"],
         [360, "6 h", "every 6h"],
         [1440, "24 h", "every 24h"],
         [45, "45 min", "every 45m"],
         [180, "3 h", "every 3h"],
         [90, "90 min", "every 90m"],
      ]
      for (const [m, label, c] of rows) {
         expect(checkLabel(m)).toBe(label)
         expect(checkChip(m)).toBe(c)
      }
   })
})

describe("summarize (D156)", () => {
   const box = () => $<HTMLInputElement>("#srr-feed-summarize")!

   it("saves the Summarize checkbox", async () => {
      const f = feed({ id: 3 })
      const fx = stubFetch(snapshot([f]), { "/api/feeds/3": () => json(200, { ok: true }) })
      await loadOverview()
      const ed = mountEditor(f)
      expect(box().parentElement?.textContent).toBe("Summarize new articles")
      expect(box().closest(".field")?.querySelector(".hint")?.textContent).toBe(
         "Each new article gets an AI summary, shown first in the reader.",
      )
      expect(box().checked).toBe(false)
      box().click()
      buttonByText("Save").click()
      await vi.waitFor(() => expect(ed.leave).toHaveBeenCalledTimes(1))
      expect(saved(fx).body.summarize).toBe(true)
   })

   it("an untouched feed keeps its setting: stored on stays on, off stays off", async () => {
      const f = feed({ id: 3, summarize: true })
      const fx = stubFetch(snapshot([f]), { "/api/feeds/3": () => json(200, { ok: true }) })
      await loadOverview()
      const ed = mountEditor(f)
      expect(box().checked).toBe(true)
      expect($<HTMLDetailsElement>("details.adv")!.open).toBe(true)
      buttonByText("Save").click()
      await vi.waitFor(() => expect(ed.leave).toHaveBeenCalledTimes(1))
      expect(saved(fx).body.summarize).toBe(true)

      document.body.replaceChildren()
      const g = stubFetch(snapshot([]), { "/api/feeds": () => json(200, { id: 0 }) })
      await loadOverview()
      const added = mountEditor(null)
      input("srr-feed-url").value = "https://example.com/feed"
      buttonByText("Add feed").click()
      await vi.waitFor(() => expect(added.leave).toHaveBeenCalledTimes(1))
      expect(sent(g, 1).body.summarize).toBe(false)
   })
})

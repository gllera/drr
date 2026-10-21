import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import { PACK_BASE } from "./base"

// The ★-Saved asset pinning (pin-ui.initSavedAssets): which writes are saves
// made on this device — and so pinned — and which only replace the set (a state
// from the server, another tab, the boot publish). The trigger is
// model.savedToggle, which saved.toggleSaved alone writes; this suite writes it
// directly, beside the saved set that saved.isSaved reads, so it pins pin-ui's
// rules and not saved.ts's (5f.3's suite owns those; app.test.ts the wiring
// through the real toggle). Each case gets a fresh registry (model, signals,
// pin-ui share one instance); the effects a case creates are disposed after it,
// because the SW controller they post to is a global.
const state = vi.hoisted(() => ({ saved: new Set<number>(), instance: "A" }))
const loadArticle = vi.hoisted(() => vi.fn<(id: number) => Promise<{ f: number; a: number; c: string }>>())
vi.mock("./data", () => ({ loadArticle, instance: () => state.instance }))
vi.mock("./saved", () => ({ SAVED_TOKEN: "~saved", isSaved: (id: number) => state.saved.has(id) }))
const KEYS = ["assets/ab/0123456789abcdef.jpg", "assets/cd/fedcba9876543210.mp4"]
const extractAssetKeys = vi.hoisted(() => vi.fn<(content: string) => string[]>(() => []))
vi.mock("./sanitize", () => ({ extractAssetKeys }))

const post = vi.fn()
const sent = () => post.mock.calls.map(([m]) => m)
const tick = () => new Promise((r) => setTimeout(r))
const stops: Array<() => void> = []

let model: typeof import("./model")
let pinUI: typeof import("./pin-ui")
let pin: typeof import("./pin")

async function load() {
   vi.resetModules()
   model = await import("./model")
   pinUI = await import("./pin-ui")
   pin = await import("./pin")
   stops.push(pinUI.initSavedAssets())
}
// A star tapped on this device, as saved.toggleSaved publishes it: the set
// first, the toggle beside it.
function toggle(id: number, on: boolean) {
   if (on) state.saved.add(id)
   else state.saved.delete(id)
   model.saved.set([...state.saved])
   model.savedToggle.set({ chron: id, on })
}

beforeEach(() => {
   localStorage.clear()
   state.saved = new Set()
   state.instance = "A"
   loadArticle.mockReset()
   loadArticle.mockImplementation(async () => ({ f: 1, a: 0, c: "" }))
   post.mockReset()
   extractAssetKeys.mockReset()
   extractAssetKeys.mockReturnValue(["assets/aa/0123456789abcdef.png"])
   Object.defineProperty(navigator, "serviceWorker", {
      value: { controller: { postMessage: post } },
      configurable: true,
   })
})
afterEach(() => {
   for (const stop of stops.splice(0)) stop()
})

describe("★-Saved asset pinning", () => {
   it("pins a save made here once: the article's asset keys, against PACK_BASE", async () => {
      await load()
      toggle(5, true)
      await tick()
      expect(loadArticle.mock.calls).toEqual([[5]])
      expect(sent()).toEqual([{ type: "pin", names: ["assets/aa/0123456789abcdef.png"], base: PACK_BASE.href }])
   })

   it("records the pinned scope under the instance and the saved id", async () => {
      extractAssetKeys.mockReturnValue(KEYS)
      await load()
      toggle(77, true)
      await tick()
      expect(pin.listPins().get("~saved:A:77")?.names).toEqual(KEYS)
   })

   it("pins article 0 like any other (D5)", async () => {
      await load()
      toggle(0, true)
      await tick()
      expect(loadArticle.mock.calls).toEqual([[0]])
      expect(pin.listPins().has("~saved:A:0")).toBe(true)
   })

   // The un-save path is synchronous, so a star tapped twice over a COLD
   // article runs it to completion inside the save's await — before there is any
   // registry entry to release. Pinning anyway would leave an un-saved article's
   // media in the eviction-exempt PINNED bucket with a registry entry nothing
   // ever clears.
   it("pins nothing when the star is un-tapped while the article is still loading", async () => {
      extractAssetKeys.mockReturnValue(KEYS)
      await load()
      let release!: () => void
      loadArticle.mockImplementationOnce(async () => {
         await new Promise<void>((r) => (release = r))
         return { f: 1, a: 0, c: "" }
      })
      toggle(77, true)
      toggle(77, false)
      release()
      await tick()
      expect(sent().filter((m) => m.type === "pin")).toEqual([])
      expect(pin.listPins().has("~saved:A:77")).toBe(false)
   })

   // Ids are per instance (RDR-30): after a re-import or a restored drr.db the
   // same id names another article, whose media this save never asked for.
   it("pins nothing when the instance changes while the article loads", async () => {
      extractAssetKeys.mockReturnValue(KEYS)
      await load()
      let release!: () => void
      loadArticle.mockImplementationOnce(async () => {
         await new Promise<void>((r) => (release = r))
         return { f: 1, a: 0, c: "" }
      })
      toggle(77, true)
      state.instance = "B" // id 77 is saved in B too, but it is another article
      release()
      await tick()
      expect(sent()).toEqual([])
      expect(pin.listPins().has("~saved:A:77")).toBe(false)
      expect(pin.listPins().has("~saved:B:77")).toBe(false)
   })

   // After a re-import, saving id 77 again saves ANOTHER article. A scope keyed
   // by the id alone would be taken over by that save, and the old article's
   // names would stay pinned with nothing left to release them.
   it("a save of the same id under another instance gets a scope of its own", async () => {
      await load()
      pin.pinFilter("~saved:A:77", KEYS) // pinned under instance A
      state.instance = "B"
      toggle(77, true)
      await tick()
      expect(pin.listPins().get("~saved:A:77")?.names).toEqual(KEYS)
      expect(pin.listPins().get("~saved:B:77")?.names).toEqual(["assets/aa/0123456789abcdef.png"])
      toggle(77, false) // un-saving B's 77 releases B's scope alone
      await tick()
      expect(sent().at(-1)).toEqual({ type: "unpin", names: ["assets/aa/0123456789abcdef.png"], base: PACK_BASE.href })
      expect(pin.listPins().get("~saved:A:77")?.names).toEqual(KEYS)
   })

   it("releases an un-saved article's assets — but only what nothing else still shows", async () => {
      await load()
      pin.pinFilter("~saved:A:77", KEYS)
      pin.pinFilter("~saved:A:88", [KEYS[0]]) // another saved article shares the image
      state.saved = new Set([77, 88])
      toggle(77, false)
      await tick()
      expect(sent()).toEqual([{ type: "unpin", names: [KEYS[1]], base: PACK_BASE.href }])
      expect(pin.listPins().has("~saved:A:77")).toBe(false)
      expect(pin.listPins().get("~saved:A:88")?.names).toEqual([KEYS[0]])
   })

   it("says nothing for an article with no self-hosted media", async () => {
      extractAssetKeys.mockReturnValue([])
      await load()
      toggle(77, true)
      await tick()
      expect(post).not.toHaveBeenCalled()
      expect(pin.listPins().size).toBe(0)
   })

   it("is a silent no-op with no SW controller (dev / insecure context)", async () => {
      Object.defineProperty(navigator, "serviceWorker", { value: { controller: null }, configurable: true })
      extractAssetKeys.mockReturnValue(KEYS)
      await load()
      toggle(77, true)
      await tick()
      // Nothing to pin into, so nothing is claimed in the registry either.
      expect(loadArticle).not.toHaveBeenCalled()
      expect(pin.listPins().size).toBe(0)
   })

   it("an article that will not load pins nothing and throws nothing", async () => {
      loadArticle.mockRejectedValueOnce(new Error("410 gone"))
      await load()
      toggle(5, true)
      await tick()
      expect(post).not.toHaveBeenCalled()
      expect(pin.listPins().size).toBe(0)
   })

   // A state adopted from the server (a save made on another device), another
   // tab's write and the boot publish all replace model.saved without a toggle.
   // Not saves made here: the device that made them pinned them, or not.
   it("pins nothing for a publish of the set that is not a toggle made here", async () => {
      await load()
      state.saved = new Set([1, 2, 3])
      model.saved.set([1, 2, 3])
      await tick()
      expect(loadArticle).not.toHaveBeenCalled()
      expect(post).not.toHaveBeenCalled()
   })

   // An un-save made on another device is the same kind of publish
   // (an adopted state), and must still release this device's pins.
   it("unpins a saved article that left the set without a toggle made here (another device's un-save)", async () => {
      await load()
      model.instance.set("A")
      pin.pinFilter("~saved:A:77", KEYS)
      pin.pinFilter("~saved:A:88", [KEYS[0]])
      model.saved.set([77, 88])
      post.mockReset()
      model.saved.set([88]) // adopted: no savedToggle
      await tick()
      expect(sent()).toEqual([{ type: "unpin", names: [KEYS[1]], base: PACK_BASE.href }])
      expect(pin.listPins().has("~saved:A:77")).toBe(false)
      expect(pin.listPins().get("~saved:A:88")?.names).toEqual([KEYS[0]])
   })

   it("keeps the pins of article 0 and of a save made elsewhere (D5)", async () => {
      await load()
      model.instance.set("A")
      pin.pinFilter("~saved:A:0", KEYS)
      model.saved.set([0])
      model.saved.set([0, 9])
      await tick()
      expect(post).not.toHaveBeenCalled()
      expect(pin.listPins().get("~saved:A:0")?.names).toEqual(KEYS)
   })

   it("still pins a local save after such a publish", async () => {
      await load()
      model.saved.set([1, 2])
      toggle(7, true)
      await tick()
      expect(loadArticle.mock.calls).toEqual([[7]])
   })
})

// The registry keeps the live instance's ★ Saved scopes only (5i-m): the boot
// and every instance change release the rest — a gone instance's scopes, srr's
// `~saved:<id>` and its filter pins — through the subtraction an un-save uses,
// and only with a worker to tell.
describe("the registry sweep (5i-m)", () => {
   // A registry a previous session left, written before this one loads.
   const seed = (scopes: Record<string, string[]>) =>
      localStorage.setItem(
         "srr-pins",
         JSON.stringify(Object.fromEntries(Object.entries(scopes).map(([k, names]) => [k, { names, ts: 1 }]))),
      )

   it("at boot releases a gone instance's scopes and srr's leftovers, keeping what a live scope still shows", async () => {
      // KEYS[0] is the live scope's too, so it stays pinned. KEYS[1] is two
      // foreign scopes' and no live one's: released once, by the last drop.
      seed({
         "~saved:A:1": [KEYS[0]],
         "~saved:OLD:2": [KEYS[0], KEYS[1]],
         "~saved:3": [KEYS[1], "assets/ee/eeeeeeeeeeeeeeee.png"],
         news: ["data/1.gz"],
      })
      await load()
      expect([...pin.listPins().keys()]).toEqual(["~saved:A:1"])
      expect(sent()).toEqual([
         { type: "unpin", names: [KEYS[1], "assets/ee/eeeeeeeeeeeeeeee.png", "data/1.gz"], base: PACK_BASE.href },
      ])
   })

   it("keeps every scope of the live instance, saved article 0 included (D5), and posts nothing", async () => {
      seed({ "~saved:A:0": [KEYS[0]], "~saved:A:77": [KEYS[1]] })
      await load()
      expect([...pin.listPins().keys()]).toEqual(["~saved:A:0", "~saved:A:77"])
      expect(post).not.toHaveBeenCalled()
   })

   it("an instance change sweeps against the new instance, keeping what its scopes still show", async () => {
      seed({ "~saved:A:77": KEYS })
      await load()
      model.instance.set("A") // boot installs the instance the first sweep kept
      expect(post).not.toHaveBeenCalled()
      pin.pinFilter("~saved:B:5", [KEYS[1]]) // a save another tab made under B
      state.instance = "B"
      model.instance.set("B")
      expect([...pin.listPins().keys()]).toEqual(["~saved:B:5"])
      expect(sent()).toEqual([{ type: "unpin", names: [KEYS[0]], base: PACK_BASE.href }])
   })

   it("with no worker to tell it releases nothing, so a later boot still can", async () => {
      Object.defineProperty(navigator, "serviceWorker", { value: { controller: null }, configurable: true })
      seed({ "~saved:OLD:2": KEYS })
      await load()
      expect(pin.listPins().get("~saved:OLD:2")?.names).toEqual(KEYS)
   })

   it("before boot has installed an instance it releases nothing", async () => {
      state.instance = ""
      seed({ "~saved:OLD:2": KEYS })
      await load()
      expect(pin.listPins().get("~saved:OLD:2")?.names).toEqual(KEYS)
      expect(post).not.toHaveBeenCalled()
   })
})

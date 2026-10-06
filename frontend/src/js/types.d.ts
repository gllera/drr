declare const SRR_CDN_URL: string
declare const SRR_VERSION: string
declare const process: { env: { NODE_ENV: string } }

// Wire shapes come from the generated contract (format.gen.ts, emitted from
// the backend's Go declarations by `srr gen-ts`). The types below layer the
// client-side normalizations data.ts init() applies on top of the wire.
// import() type references keep this file ambient (a top-level import would
// turn it into a module and un-global every name).

type IArticle = import("./format.legacy").IArticleWire
type IFeedWire = import("./format.legacy").IFeedWire
type IManifestWire = import("./format.legacy").IManifestWire
type IDBWire = import("./format.legacy").IDBWire // the ROOT POINTER — data.ts's IRootWire layers on it

interface IFeed extends IFeedWire {
   id: number // populated from the feeds object key at init
}

// The NORMALIZED root state — "one store's current shape, whatever root shape it
// came from" — which is the whole point of parseDb's dual path: everything
// downstream of it is root-shape-blind.
//
// It layers on IManifestWire, NOT on IDBWire: the manifest cutover shrank the
// root to the pointer {v, m, t}, so the fields the reader actually reads
// (total_art, fetched_at, head/hb, pack_off, …) now arrive from the
// MANIFEST. Extending the pointer left this interface describing a shape nobody
// builds and nothing else describing the one everybody uses — which is exactly
// what an untyped data layer looks like from the inside. Optional across the
// board because fromLegacyRoot fills the pre-cutover subset; the fields data.ts
// guarantees are re-declared required below.
interface IDB extends Partial<Omit<IManifestWire, "names" | "feeds">> {
   total_art: number
   fetched_at: number
   seq: number // backend omitempty (absent == 0 == empty store); init() normalizes with ??= 0
   feeds: Record<number, IFeed> // init() normalizes null with ??= {} and stamps each value's .id
}

interface IShowFeed {
   has_left: boolean
   has_right: boolean
   // The next pill's count (nav.ts aheadOf, design §6.5): what → still has
   // from this article — the ★ Saved ghost's countdown, else the view's. -1 =
   // unknown: the pill hides its digits but next still works off has_right.
   right_count: number
   article: IArticle
   // True only for the synthetic "(no matching articles)" placeholder.
   placeholder?: boolean
}

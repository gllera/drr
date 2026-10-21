declare const DRR_VERSION: string
declare const process: { env: { NODE_ENV: string } }

// The one ambient type the reader still shares: the article a landing shows,
// in the read API's wire shape (format.gen.ts, emitted from the backend's Go
// declarations by `drr gen-ts`). New code imports its types explicitly
// (D66-rdr-01); srr's IDB and IFeed went with the static reader.
// import() type references keep this file ambient (a top-level import would
// turn it into a module and un-global every name).

type IArticle = import("./format.gen").IArticleWire

// The reader chrome for the article on screen: what ‹ and Next arm and what
// the next pill counts. nav.chromeOf projects it over the lane window, and a
// landing carries its own in the IShowFeed below.
interface IChrome {
   has_left: boolean
   has_right: boolean
   // The next pill's count (nav.ts aheadOf, design §6.5): what → still has
   // from this article — the ★ Saved ghost's countdown, else the view's. -1 =
   // unknown (the view still opening, the cursor not placed in it): the pill
   // hides its digits but next still works off has_right.
   right_count: number
}

interface IShowFeed extends IChrome {
   article: IArticle
   // True only for the synthetic "(no matching articles)" placeholder.
   placeholder?: boolean
}

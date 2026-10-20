// api-url.ts — the ONE canonical spelling of every API request URL, shared by
// api.ts (the page) and sw.ts (the service worker's article pre-cache), so the
// two can never spell one request two ways (RDR-04, RDR-25). A leaf: it imports
// nothing.
//
// Canonical = the caller's pairs IN THE GIVEN ORDER, then `i` last. The callers
// pass the order D57 fixes — lane, [q, scope for a search,] unread, at|before|after, limit —
// and nothing else. The boot memo (state.ts), the service worker's /api/list
// cache and its article pre-cache all key on the URL, so a reordered pair is a
// split cache and a request sent twice.
export type Query = ReadonlyArray<readonly [string, string | number]>

const enc = encodeURIComponent

// `i === null` sends no `i`: only GET /api/state is read without one.
export function canonicalUrl(path: string, query: Query, i: string | null): string {
   const pairs = query.map(([k, v]) => `${enc(k)}=${enc(String(v))}`)
   if (i !== null) pairs.push(`i=${enc(i)}`)
   return pairs.length > 0 ? `${path}?${pairs.join("&")}` : path
}

// GET /api/article/<id>?i=<i>: the article URL the page fetches and the
// service worker pre-caches. An id prints in canonical decimal (D57).
export function articleUrl(id: number, i: string): string {
   return canonicalUrl(`/api/article/${id}`, [], i)
}

// Canned RSS feed builders for e2e scenarios. Published dates are deterministic
// and all in early 2026 (before the system clock), so the backend's
// published-clamp (pub > fetchedAt → clamped) never rewrites them and chronIdx
// ordering (published-ascending, see fetch_commit.go) is fully predictable.

const PUB_BASE = Date.UTC(2026, 0, 1, 0, 0, 0) // 2026-01-01T00:00:00Z
const PUB_STEP_MS = 3600 * 1000 // 1h between items

// RFC1123 pubDate string for item index i (e.g. "Thu, 01 Jan 2026 00:00:00 GMT").
export function pubDate(i: number): string {
   return new Date(PUB_BASE + i * PUB_STEP_MS).toUTCString()
}

function xmlEscape(s: string): string {
   return s.replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;")
}

export interface FeedItem {
   title: string
   link: string
   guid?: string
   pubDate?: string
   // Raw HTML/text carried verbatim in a CDATA section (becomes article content).
   content: string
}

function renderItem(it: FeedItem): string {
   const guid = it.guid ?? it.link
   const pub = it.pubDate ? `<pubDate>${it.pubDate}</pubDate>` : ""
   return (
      `<item>` +
      `<title>${xmlEscape(it.title)}</title>` +
      `<link>${xmlEscape(it.link)}</link>` +
      `<guid isPermaLink="false">${xmlEscape(guid)}</guid>` +
      pub +
      `<description><![CDATA[${it.content}]]></description>` +
      `</item>`
   )
}

export function rssFeed(title: string, items: FeedItem[]): string {
   return (
      `<?xml version="1.0" encoding="UTF-8"?>\n` +
      `<rss version="2.0"><feed>` +
      `<title>${xmlEscape(title)}</title>` +
      `<link>http://example.com</link>` +
      `<description>${xmlEscape(title)} feed</description>` +
      items.map(renderItem).join("") +
      `</feed></rss>`
   )
}

// `count` simple items with predictable, distinct titles/links/content. `prefix`
// keeps items unique across feeds. `startIdx` offsets the published-date
// index so two feeds can occupy disjoint, non-overlapping time ranges — that
// makes the global published-ascending order (chronIdx) total and assertable.
// Item i is published at `pubDate(startIdx + i)`.
export function nItems(count: number, prefix: string, startIdx = 0): FeedItem[] {
   return Array.from({ length: count }, (_, i) => ({
      title: `${prefix} title ${i}`,
      link: `http://example.com/${prefix}/${i}`,
      guid: `${prefix}-${i}`,
      pubDate: pubDate(startIdx + i),
      content: `${prefix} body ${i}`,
   }))
}

// An item whose content is hostile HTML — for asserting the #sanitize/#minify
// pipeline strips dangerous nodes before the reader ever sees them.
export const HOSTILE_HTML =
   `<p>safe text</p>` +
   `<script>window.__pwned=1</script>` +
   `<img src=x onerror="window.__pwned=1">` +
   `<style>body{display:none}</style>` +
   `<a href="javascript:alert(1)">click</a>` +
   `<b>bold survives</b>`

// A real, decodable RIFF/WAVE file: 8 kHz mono 8-bit PCM, a quiet 220 Hz tone.
// The media e2e suites (player, pager) serve it as a podcast enclosure so real
// Chrome actually decodes and plays something. Give it a length no amount of CI
// slowness can outrun (2 min): an episode that ENDS mid-test releases the
// player's claim for legitimate reasons and reads as a failure of the thing
// under test.
export function wavBytes(seconds: number, rate = 8000): Buffer {
   const samples = seconds * rate
   const buf = Buffer.alloc(44 + samples)
   buf.write("RIFF", 0)
   buf.writeUInt32LE(36 + samples, 4)
   buf.write("WAVE", 8)
   buf.write("fmt ", 12)
   buf.writeUInt32LE(16, 16) // fmt chunk size
   buf.writeUInt16LE(1, 20) // PCM
   buf.writeUInt16LE(1, 22) // mono
   buf.writeUInt32LE(rate, 24) // sample rate
   buf.writeUInt32LE(rate, 28) // byte rate (mono, 8-bit ⇒ = sample rate)
   buf.writeUInt16LE(1, 32) // block align
   buf.writeUInt16LE(8, 34) // bits per sample
   buf.write("data", 36)
   buf.writeUInt32LE(samples, 40)
   for (let i = 0; i < samples; i++) buf[44 + i] = 128 + Math.round(40 * Math.sin((2 * Math.PI * 220 * i) / rate))
   return buf
}

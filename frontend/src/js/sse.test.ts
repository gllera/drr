import { describe, expect, it } from "vitest"
import { readSSE, type SSEEvent } from "./sse"

// sse.ts is the one SSE frame parser, shared by admin's streamSSE and the
// reader's feed card: frames split on blank lines, `event:` names the frame,
// `data:` is JSON (or null when absent). It owns no fetch and no error
// classification — those stay with each caller.

const enc = new TextEncoder()

// A body that delivers each chunk as its own read, then ends.
function body(...chunks: string[]): ReadableStream<Uint8Array> {
   return new ReadableStream<Uint8Array>({
      start(c) {
         for (const chunk of chunks) c.enqueue(enc.encode(chunk))
         c.close()
      },
   })
}

async function collect(stream: ReadableStream<Uint8Array>): Promise<SSEEvent[]> {
   const out: SSEEvent[] = []
   await readSSE(stream, (ev) => out.push(ev))
   return out
}

describe("readSSE", () => {
   it("splits frames on blank lines and parses data as JSON", async () => {
      const evs = await collect(
         body('event: feed\ndata: {"id":3,"title":"x","new":2}\n\nevent: done\ndata: {"status":"ok"}\n\n'),
      )
      expect(evs).toEqual([
         { event: "feed", data: { id: 3, title: "x", new: 2 } },
         { event: "done", data: { status: "ok" } },
      ])
   })

   it("a frame with no data yields null, and no event line means message", async () => {
      expect(await collect(body("event: ping\n\n"))).toEqual([{ event: "ping", data: null }])
      expect(await collect(body('data: {"a":1}\n\n'))).toEqual([{ event: "message", data: { a: 1 } }])
   })

   it("a frame split across chunks is reassembled, and a multi-byte rune split too", async () => {
      const text = 'event: feed\ndata: {"id":5,"title":"ü","new":0}\n\n'
      const bytes = enc.encode(text)
      // Cut inside the two-byte ü so the decoder's stream mode is what makes it work.
      const at = enc.encode(text.slice(0, text.indexOf("ü"))).length + 1
      const stream = new ReadableStream<Uint8Array>({
         start(c) {
            c.enqueue(bytes.slice(0, at))
            c.enqueue(bytes.slice(at))
            c.close()
         },
      })
      expect(await collect(stream)).toEqual([{ event: "feed", data: { id: 5, title: "ü", new: 0 } }])
   })

   it("resolves when the stream ends, having delivered every complete frame in order", async () => {
      const evs = await collect(body("event: a\n", "data: 1\n\nevent: b\n\n", "event: c\ndata: 3\n\n"))
      expect(evs.map((e) => e.event)).toEqual(["a", "b", "c"])
      expect(evs.map((e) => e.data)).toEqual([1, null, 3])
   })
})

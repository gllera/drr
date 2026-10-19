// sse.ts — the one SSE frame parser (admin-integration design §3.2), shared
// by the reader's feed card (picker.ts, "Fetch now") and the management
// runner (manage/fetch.ts, "Fetch all").
// A leaf: no imports, no fetch, no error classification — each caller owns
// its request and what a failed one means; this module only turns a body into
// frames. The wire is backend/serve_fetch.go's writeSSE: `event: <name>` and
// `data: <json>` lines, each frame closed by a blank line.

// One SSE frame handed to the caller. `data` is the frame's JSON body (or null
// when the frame carried none); callers narrow it to the event's payload type.
export interface SSEEvent {
   event: string
   data: unknown
}

// readSSE reads `body` to its end and calls onEvent once per complete frame,
// in order. Frames split on blank lines; `event:` names the frame ("message"
// when absent); several `data:` lines join with "\n" before the JSON parse.
// A partial frame at the end of the stream is dropped, never half-delivered.
// Resolves when the stream ends; rejects when the read fails (an aborted
// fetch) or a frame's data is not JSON.
export async function readSSE(body: ReadableStream<Uint8Array>, onEvent: (ev: SSEEvent) => void): Promise<void> {
   const reader = body.getReader()
   const dec = new TextDecoder()
   let buf = ""
   try {
      for (;;) {
         const { value, done } = await reader.read()
         if (done) break
         buf += dec.decode(value, { stream: true })
         let i: number
         while ((i = buf.indexOf("\n\n")) >= 0) {
            const frame = buf.slice(0, i)
            buf = buf.slice(i + 2)
            onEvent(parseFrame(frame))
         }
      }
   } finally {
      // Release the body whether the stream ended, the caller aborted it or a
      // frame failed to parse; cancel rejects on an errored stream, and that
      // rejection says nothing the caller does not already know.
      reader.cancel().catch(() => {})
   }
}

function parseFrame(frame: string): SSEEvent {
   let event = "message"
   let data = ""
   for (const line of frame.split("\n")) {
      if (line.startsWith("event:")) event = line.slice(6).trim()
      else if (line.startsWith("data:")) data += (data ? "\n" : "") + line.slice(5).trim()
   }
   return { event, data: data ? (JSON.parse(data) as unknown) : null }
}

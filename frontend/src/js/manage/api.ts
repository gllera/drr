// manage/api.ts — the management dialogs' request helper over the reader's
// one transport (admin-integration design §4.2). mapi is apiRequest's body;
// a failure is the reader's ApiError, classified there (a redirect or a 401
// raised the session prompt before it reached us). errText is the one place
// a failure becomes the sentence a dialog shows: admin/api.ts's errorMessage
// unwrap, the 409 lock affordance included.

import { ApiError, apiRequest, type ApiMethod } from "../api"

// The timer bound for the calls that run long by design: the store check
// walks the whole database, the OPML dry run resolves every feed over the
// network, a probe or preview runs a feed's ingest. Admin's transport had no
// timer at all; the reader's 30 s would cut these short on a large store.
export const LONG_TIMEOUT_MS = 10 * 60_000
export const PROBE_TIMEOUT_MS = 2 * 60_000

// What runs when a management call finds the session expired: the kit closes
// every open dialog, so the reload prompt api.ts raised is reachable (a modal
// dialog keeps the rest of the page inert). A hook rather than an import: the
// kit imports this module.
export const onSessionExpired: (() => void)[] = []

// mapi(method, path, body?, contentType?) issues the request and returns the
// parsed body. A body is JSON under application/json (the label is not
// decoration: serve answers 415 to a JSON body labelled anything else) or,
// when contentType is set, sent raw under that type (the OPML import's XML
// dry-run). No `i` rides the URL: the management routes are instance-free.
export async function mapi<T = unknown>(
   method: ApiMethod,
   path: string,
   body?: unknown,
   contentType?: string,
   o: { timeoutMs?: number } = {},
): Promise<T> {
   try {
      const r = await apiRequest<T>(method, path, body, { contentType, timeoutMs: o.timeoutMs })
      return r.body as T
   } catch (e) {
      if (e instanceof ApiError && e.kind === "session") for (const f of onSessionExpired) f()
      throw e
   }
}

// The human message behind a failure. An ApiError's {error} field when the
// server sent one, else its message; a 409 (store lock contention) whose text
// does not already name the lock gets an explicit affordance so it does not
// read like a validation 400; a session error says what the reload prompt
// beside it is about. Anything else is its message.
export function errText(e: unknown): string {
   if (e instanceof ApiError) {
      if (e.kind === "session") return "the session expired: reload the page"
      const msg = e.error ?? e.message
      return e.status === 409 && !/lock/i.test(msg) ? "the fetch loop holds the store lock — retry (" + msg + ")" : msg
   }
   return e instanceof Error ? e.message : String(e)
}

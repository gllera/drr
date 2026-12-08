// api.ts — the reader's one transport (spec §5.1; step-5 design §3.2). Every
// /api/* request goes through apiGet/apiPost — or apiRequest, the management
// dialogs' any-method form (admin-integration design §4.2) — which own: the
// `i` parameter, the 30 s abort armed over the request AND the body read (the
// bound app.ts's stuck-mutex reclaim rests on, timing.ts), the JSON
// content-type check, and the classification the outbox's keep/drop rule
// (spec §5.4) and the session-expired prompt are built on.
//
// It reads an {error} body structurally rather than through the generated
// IErrorWire, so this module needs nothing from step 3's DTOs.
import { canonicalUrl, type Query } from "./api-url"
import * as model from "./model"
import { API_TIMEOUT_MS } from "./timing"

export type { Query } from "./api-url"

export type ApiErrorKind =
   | "http" // a non-2xx answer; `status`, and `error` when the body was {error} JSON
   | "session" // the session expired: a redirected response, a non-JSON 2xx, or a 401 (RDR-11)
   | "timeout" // our timer fired (API_TIMEOUT_MS, or the caller's deadline)
   | "network" // fetch rejected for any other reason (offline, DNS, reset)
   | "abort" // the caller's signal aborted (a superseded search)
   | "json" // a 2xx JSON response whose body did not parse

export class ApiError extends Error {
   readonly kind: ApiErrorKind
   readonly status: number // 0 when no response arrived
   readonly error?: string // the {error} field of a JSON error body
   // A non-2xx answer's JSON body, whole: Settings › Configuration's 400 lists
   // every error with its line, and its 409 the new change list (D204).
   readonly body?: unknown

   constructor(kind: ApiErrorKind, status: number, message: string, error?: string, body?: unknown) {
      super(message)
      this.name = "ApiError"
      this.kind = kind
      this.status = status
      this.error = error
      this.body = body
   }
}

export type ApiMethod = "GET" | "POST" | "PUT" | "DELETE"

export interface ApiOptions {
   i?: string | null // undefined = the current instance (setInstance); null = no `i` (GET /api/state only)
   signal?: AbortSignal // the caller's abort; rejects with kind "abort"
   deadline?: number // absolute Date.now() ms; the timer is min(API_TIMEOUT_MS, deadline − now)
   ifNoneMatch?: string // GET /api/state's poll; a 304 resolves with body null
   keepalive?: boolean // the outbox's pagehide / hidden flush
}

export interface ApiRequestOptions extends ApiOptions {
   contentType?: string // apiRequest: send the body raw under this type (the OPML import's XML) instead of as JSON
   // apiRequest: the timer's bound instead of API_TIMEOUT_MS, for the management
   // calls that run long by design (a store check over a large database, an
   // OPML dry run resolving every feed). The read API's own calls never set it.
   timeoutMs?: number
}

export interface ApiResponse<T> {
   status: number
   etag: string | null
   body: T | null // null only for a 304
}

let current: string | null = null

// The instance every request carries unless its caller names another. state.ts
// sets it when it installs a state.
export function setInstance(i: string | null): void {
   current = i
}

export function apiUrl(path: string, query: Query = [], i?: string | null): string {
   return canonicalUrl(path, query, i === undefined ? current : i)
}

export function apiGet<T>(path: string, query: Query = [], o: ApiOptions = {}): Promise<ApiResponse<T>> {
   return send<T>("GET", apiUrl(path, query, o.i), undefined, o)
}

export function apiPost<T>(path: string, body: unknown, o: ApiOptions = {}): Promise<ApiResponse<T>> {
   return send<T>("POST", apiUrl(path, [], o.i), JSON.stringify(body), o)
}

// apiRequest: the management dialogs' request (admin-integration design
// §4.2; manage/api.ts wraps it). Any method; `body` undefined sends none,
// otherwise it is JSON under application/json — or, with o.contentType, sent
// raw (String(body)) under that type. It sends NO `i` unless the caller names
// one: the management routes are instance-free. Classified exactly as
// apiGet/apiPost (send() below), so a redirect or a 401 during a save raises
// the session prompt from this module — still the one writer of
// model.sessionExpired.
export function apiRequest<T>(
   method: ApiMethod,
   path: string,
   body?: unknown,
   o: ApiRequestOptions = {},
): Promise<ApiResponse<T>> {
   const url = apiUrl(path, [], o.i === undefined ? null : o.i)
   const raw = body === undefined ? undefined : o.contentType === undefined ? JSON.stringify(body) : String(body)
   return send<T>(method, url, raw, o)
}

// The outbox's keep rule (spec §5.4, RDR-11): timeout, network, session, json
// and http 408/409/429/5xx keep the queued entries; any other http status —
// 400, 404, 412 (the instance changed), 413 — drops them. Anything that is not
// an ApiError is a bug, and keeping is the side that loses no mark.
export function keepsQueued(e: unknown): boolean {
   if (!(e instanceof ApiError) || e.kind !== "http") return true
   return e.status === 408 || e.status === 409 || e.status === 429 || e.status >= 500
}

// An abort the caller asked for: the transport's own kind, or a signal's
// reason rethrown as it is (a DOMException AbortError: a search page answered
// after its query's signal aborted, window.ts unlessAborted, D88). Never a
// failure: nav.isStaleLanding drops it, so no popup reports one.
export function isAbort(e: unknown): boolean {
   if (e instanceof ApiError) return e.kind === "abort"
   return typeof e === "object" && e !== null && (e as { name?: unknown }).name === "AbortError"
}

const JSON_TYPE = /^application\/json\s*(;|$)/i
const SSE_TYPE = /^text\/event-stream\s*(;|$)/i

function isJson(res: Response): boolean {
   return JSON_TYPE.test(res.headers.get("Content-Type") ?? "")
}

// A response that proves the session expired (an auth proxy's redirect to its
// login page, its HTML answered with 200, or its 401): the outbox keeps its
// queue and app.ts shows the reload prompt.
function expired(status: number, what: string): ApiError {
   model.sessionExpired.set(true)
   return new ApiError("session", status, `${what}: the session expired`)
}

// What a rejected fetch or body read means: our timer, the caller's abort, or
// `fallback` when neither fired.
function lost(why: "timeout" | "abort" | null, what: string, e: unknown, fallback: ApiErrorKind, status = 0): ApiError {
   if (why === "timeout") return new ApiError("timeout", status, `${what}: timed out`)
   if (why === "abort") return new ApiError("abort", status, `${what}: aborted`)
   return new ApiError(fallback, status, `${what}: ${e instanceof Error ? e.message : String(e)}`)
}

// The abort protocol of one request: one controller per call, aborted by our
// timer after `ms` or by the caller's `signal`, and `why` says which fired
// first. The caller's signal is linked by a listener, not AbortSignal.any:
// the unit tests' jsdom AbortSignal is not the one AbortSignal.any composes.
// The timer stays armed until the body is read, so a response that sends its
// headers and then stalls aborts too; `release` disarms it, and unhooks the
// caller's signal unless `keepLinked` (apiStream's stream keeps the caller's
// abort wired to the fetch for the life of the body).
function arm(
   what: string,
   signal: AbortSignal | undefined,
   ms: number,
): { signal: AbortSignal; why: "timeout" | "abort" | null; release(keepLinked?: boolean): void } {
   const ctrl = new AbortController()
   const a = {
      signal: ctrl.signal,
      why: null as "timeout" | "abort" | null,
      release(keepLinked = false): void {
         clearTimeout(timer)
         if (!keepLinked) signal?.removeEventListener("abort", onAbort)
      },
   }
   const timer = setTimeout(() => {
      a.why ??= "timeout"
      ctrl.abort(new DOMException(`${what} timed out`, "TimeoutError"))
   }, ms)
   const onAbort = (): void => {
      a.why ??= "abort"
      ctrl.abort(signal?.reason)
   }
   signal?.addEventListener("abort", onAbort)
   return a
}

// The `error` of a JSON {error} body, when it is one.
function errorField(j: unknown): string | undefined {
   return j !== null && typeof j === "object" && typeof (j as { error?: unknown }).error === "string"
      ? (j as { error: string }).error
      : undefined
}

async function send<T>(
   method: ApiMethod,
   url: string,
   body: string | undefined,
   o: ApiRequestOptions,
): Promise<ApiResponse<T>> {
   const what = `${method} ${url}`
   if (o.signal?.aborted) throw new ApiError("abort", 0, `${what}: aborted`)
   const bound = o.timeoutMs ?? API_TIMEOUT_MS
   const budget = o.deadline === undefined ? bound : Math.min(bound, o.deadline - Date.now())
   if (budget <= 0) throw new ApiError("timeout", 0, `${what}: the deadline had passed`)

   const a = arm(what, o.signal, budget)
   try {
      // A GET sends no Content-Type: the boot GET /api/state must match the
      // shell's <link rel=preload as=fetch crossorigin> (spec §5.1). A body is
      // JSON unless apiRequest's caller labelled it otherwise.
      const headers: Record<string, string> = {}
      if (body !== undefined) headers["Content-Type"] = o.contentType ?? "application/json"
      if (o.ifNoneMatch !== undefined) headers["If-None-Match"] = o.ifNoneMatch
      let res: Response
      try {
         res = await fetch(url, {
            method,
            headers,
            body,
            credentials: "same-origin",
            signal: a.signal,
            keepalive: o.keepalive ?? false,
         })
      } catch (e) {
         throw lost(a.why, what, e, "network")
      }
      const etag = res.headers.get("ETag")
      if (res.redirected || res.status === 401) throw expired(res.status, what)
      if (res.status === 304 && o.ifNoneMatch !== undefined) return { status: 304, etag, body: null }
      if (res.status >= 200 && res.status < 300) {
         if (!isJson(res)) throw expired(res.status, what)
         try {
            return { status: res.status, etag, body: (await res.json()) as T }
         } catch (e) {
            throw lost(a.why, what, e, "json", res.status)
         }
      }
      // Any other status is an error whatever its body (spec §4.4); a JSON
      // {error} body only names it, and rides the error whole.
      let error: string | undefined
      let errBody: unknown
      if (isJson(res)) {
         try {
            errBody = await res.json()
            error = errorField(errBody)
         } catch (e) {
            if (a.why !== null) throw lost(a.why, what, e, "http", res.status)
         }
      }
      throw new ApiError(
         "http",
         res.status,
         `${what}: ${res.status}${error === undefined ? "" : ` ${error}`}`,
         error,
         errBody,
      )
   } finally {
      a.release()
   }
}

// apiStream: the feed card's POST /api/fetch?id= and the management runner's
// POST /api/fetch (manage/fetch.ts; admin-integration design §3.2, §4.3) — a
// POST with no body that answers an SSE stream, read by sse.ts's readSSE. The
// timer covers the HEADERS only: the stream is unbounded (a slow feed is the
// point), and the caller's signal is what ends it — the fetch's controller
// stays linked to it for the life of the body. The answer is
// classified like send()'s: a redirect, a 401 or a 2xx that is not an event
// stream is the session expired (this module stays the one writer of
// model.sessionExpired); any other non-2xx is an http ApiError whose message
// is the unwrapped {error} (or the body's text), what the card shows.
export async function apiStream(
   path: string,
   query: Query = [],
   o: { signal?: AbortSignal } = {},
): Promise<ReadableStream<Uint8Array>> {
   const url = apiUrl(path, query)
   const what = `POST ${url}`
   if (o.signal?.aborted) throw new ApiError("abort", 0, `${what}: aborted`)

   const a = arm(what, o.signal, API_TIMEOUT_MS)
   let streaming = false
   try {
      let res: Response
      try {
         res = await fetch(url, {
            method: "POST",
            headers: { Accept: "text/event-stream" },
            credentials: "same-origin",
            signal: a.signal,
         })
      } catch (e) {
         throw lost(a.why, what, e, "network")
      }
      if (res.redirected || res.status === 401) throw expired(res.status, what)
      if (res.status >= 200 && res.status < 300) {
         if (!SSE_TYPE.test(res.headers.get("Content-Type") ?? "")) throw expired(res.status, what)
         streaming = true
         return res.body ?? new ReadableStream<Uint8Array>({ start: (c) => c.close() })
      }
      // Any other status is an error whatever its body (spec §4.4); the body
      // names it — the {error} field when it is JSON, its text otherwise.
      let text: string
      try {
         text = await res.text()
      } catch (e) {
         throw lost(a.why, what, e, "http", res.status)
      }
      let error: string | undefined
      if (isJson(res)) {
         try {
            error = errorField(JSON.parse(text))
         } catch {
            // not JSON after all — the text stands
         }
      }
      const message = error ?? text.trim()
      throw new ApiError("http", res.status, message || `${what}: ${res.status}`, error)
   } finally {
      // The stream keeps the caller's abort wired to the fetch; only a call that
      // returned no stream unhooks it.
      a.release(streaming)
   }
}

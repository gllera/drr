// storage.ts — the shared localStorage shapes: the tolerant JSON read and the
// JSON integer-set (the picker's ★ Favorites). A LEAF module (imports nothing),
// like keys.ts — which stays names-only on purpose.

// The JSON value under `key`, or undefined when it is absent, corrupt, or the
// storage throws (private mode, disabled by policy). Each caller checks the
// shape it wants: these are device-local conveniences and must never be able
// to break a render.
export function lsJson(key: string): unknown {
   const raw = lsGet(key)
   if (!raw) return undefined
   try {
      return JSON.parse(raw)
   } catch {
      return undefined
   }
}

// A JSON integer array under `key`, as a Set; anything else reads as empty.
export function readIdSet(key: string): Set<number> {
   const arr = lsJson(key)
   return new Set(Array.isArray(arr) ? arr.filter((n): n is number => Number.isInteger(n)) : [])
}

export function writeIdSet(key: string, ids: Set<number>): void {
   try {
      localStorage.setItem(key, JSON.stringify([...ids]))
   } catch {
      // Full or blocked storage: the change applies to this session and is lost
      // on reload, which is strictly better than throwing out of a user gesture.
   }
}

// The raw string get/set, best-effort like everything else here: storage that
// throws (private mode, disabled by policy) reads empty and writes nothing.
// `null` REMOVES the key — the one shape a caller storing an optional value
// needs, and the reason these live together rather than as a get-only helper.
//
// Deliberately NOT the home of every localStorage touch in the app: schema.ts
// must distinguish "storage threw" from "key absent" (a plain string cannot say
// that). A module whose accessor IS its public API — fmt's image proxy — keeps
// that accessor, over these.
export function lsGet(key: string): string {
   try {
      return localStorage.getItem(key) ?? ""
   } catch {
      return ""
   }
}

// lsSet reports whether the write landed: the outbox keeps its queue in memory
// and must know when storage did not take it (a full quota, RDR-12).
export function lsSet(key: string, value: string | null): boolean {
   try {
      if (value === null) localStorage.removeItem(key)
      else localStorage.setItem(key, value)
      return true
   } catch {
      return false
   }
}

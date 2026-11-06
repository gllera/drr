import { describe, it, expect } from "vitest"
import { isValidHttpish, normalizeHttpish } from "./urlish"

// The image-proxy prefix's rules (dropdown.ts validates and normalizes the
// dialog's value with these before setImgProxy stores it).
describe("isValidHttpish", () => {
   const cases: Array<[string, boolean]> = [
      ["", true], // empty disables the proxy
      ["https://p.example/?url=", true],
      ["http://10.0.0.1:8000/unsafe/", true], // http allowed for LAN proxies
      ["HTTPS://P.EXAMPLE/?url=", true], // scheme match is case-insensitive
      ["p.example/?url=", true], // schemeless is allowed now (https is the default)
      ["images.weserv.nl", true], // a bare host is fine (normalized on save)
      ["ftp://p.example/", false], // an explicit non-http(s) scheme is rejected
      ["javascript:alert(1)", false],
      ["data:text/html,x", false],
   ]
   for (const [value, want] of cases) {
      it(`${JSON.stringify(value)} → ${want}`, () => {
         expect(isValidHttpish(value)).toBe(want)
      })
   }
})

describe("normalizeHttpish(…, true)", () => {
   const cases: Array<[string, string]> = [
      ["", ""],
      ["   ", ""], // trims to empty → disabled
      ["https://p.example/?url=", "https://p.example/?url="], // full + ends "=" → unchanged
      ["http://lan:8000/unsafe/", "http://lan:8000/unsafe/"], // explicit http kept, ends "/"
      ["p.example/?url=", "https://p.example/?url="], // scheme defaulted to https
      ["images.weserv.nl", "https://images.weserv.nl/"], // scheme + trailing slash
      ["//images.weserv.nl/?url=", "https://images.weserv.nl/?url="], // protocol-relative folded
      ["  p.example  ", "https://p.example/"], // trim + scheme + slash
   ]
   for (const [value, want] of cases) {
      it(`${JSON.stringify(value)} → ${JSON.stringify(want)}`, () => {
         expect(normalizeHttpish(value, true)).toBe(want)
      })
   }

   it("is idempotent", () => {
      for (const [value] of cases) {
         const once = normalizeHttpish(value, true)
         expect(normalizeHttpish(once, true)).toBe(once)
      }
   })
})

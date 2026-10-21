// @vitest-environment node
//
// parcel/transformer-skeleton.js — design.html's skeleton is index.html's,
// spliced in at build time (D128). The harness boots the real app, which
// needs index.html's exact .srr-* DOM; the transformer is what gives it that
// DOM, so these cases pin the splice, the dev server's rebuild on an
// index.html edit, the refusals, and one real Parcel build of both pages.
import { execFile } from "node:child_process"
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs"
import { createRequire } from "node:module"
import { tmpdir } from "node:os"
import { dirname, join, resolve } from "node:path"
import { fileURLToPath } from "node:url"
import { promisify } from "node:util"

import { JSDOM } from "jsdom"
import { afterAll, beforeAll, describe, expect, it } from "vitest"

const require = createRequire(import.meta.url)
const FRONTEND = resolve(dirname(fileURLToPath(import.meta.url)), "..")

interface Asset {
   filePath: string
   getCode(): Promise<string>
   setCode(code: string): void
   invalidateOnFileChange(path: string): void
}
type Transform = (a: {
   asset: Asset
   options: { inputFS: { readFile(p: string, enc: "utf8"): Promise<string> } }
}) => Promise<Asset[]>

// Parcel reads a plugin's options off this registry symbol (@parcel/plugin);
// calling `transform` through it is calling it the way Parcel does.
const plugin = require("./transformer-skeleton.js") as Record<symbol, { transform: Transform }>
const transform = plugin[Symbol.for("parcel-plugin-config")].transform

const START = "<!-- srr:skeleton:start -->"
const END = "<!-- srr:skeleton:end -->"
const PLACEHOLDER = "<!-- srr:skeleton -->"

// Run the transformer over `page` as <dir>/design.html beside an index.html
// holding `index`; answers the page it produced and the files it watches.
async function run(page: string, index: string): Promise<{ code: string; watched: string[] }> {
   const dir = mkdtempSync(join(tmpdir(), "drr-skeleton-"))
   try {
      writeFileSync(join(dir, "index.html"), index)
      let code = page
      const watched: string[] = []
      const asset: Asset = {
         filePath: join(dir, "design.html"),
         getCode: async () => code,
         setCode: (c) => (code = c),
         invalidateOnFileChange: (p) => watched.push(p),
      }
      const readFile = (p: string) => Promise.resolve(readFileSync(p, "utf8"))
      expect(await transform({ asset, options: { inputFS: { readFile } } })).toEqual([asset])
      return { code, watched: watched.map((p) => p.replace(dir, "<dir>")) }
   } finally {
      rmSync(dir, { recursive: true, force: true })
   }
}

const INDEX = `<body>\n   ${START}\n   <main class="a">$& $1</main>\n   ${END}\n   <script src="app.ts"></script>\n</body>`
const PAGE = `<body>\n   ${PLACEHOLDER}\n   <div id="panel"></div>\n</body>`

describe("transformer-skeleton", () => {
   it("puts index.html's marked region, markers and all, where the placeholder was, byte for byte", async () => {
      const { code } = await run(PAGE, INDEX)
      expect(code).toBe(
         `<body>\n   ${START}\n   <main class="a">$& $1</main>\n   ${END}\n   <div id="panel"></div>\n</body>`,
      )
   })

   it("watches the page's sibling index.html, so the dev server rebuilds the page on an index.html edit", async () => {
      expect((await run(PAGE, INDEX)).watched).toEqual(["<dir>/index.html"])
   })

   it.each([
      ["no placeholder", "<body></body>", INDEX, /exactly one <!-- srr:skeleton -->/],
      ["two placeholders", PAGE + PLACEHOLDER, INDEX, /exactly one <!-- srr:skeleton -->/],
      ["no start marker", PAGE, INDEX.replace(START, ""), /exactly one <!-- srr:skeleton:start -->/],
      ["no end marker", PAGE, INDEX.replace(END, ""), /exactly one <!-- srr:skeleton:end -->/],
      ["a doubled start marker", PAGE, START + INDEX, /exactly one <!-- srr:skeleton:start -->/],
      ["the end before the start", PAGE, `${END}\n${START}`, /before/],
   ])("refuses %s", async (_name, page, index, err) => {
      await expect(run(page, index)).rejects.toThrow(err)
   })
})

// The real thing: both pages through the project's own .parcelrc, as
// `make design` and `make design-shots` build them. Minified alike, the two
// bodies must be the same nodes up to where the pages part (the harness
// panel; index.html's noscript), which is what "the harness boots on
// index.html's skeleton" means. Its own cache dir: the build must not share
// the worktree's .parcel-cache with a concurrent `npm run build`.
describe("the design harness build", () => {
   let out: string
   const built = (name: string) => new JSDOM(readFileSync(join(out, "app", name), "utf8")).window.document

   beforeAll(async () => {
      out = mkdtempSync(join(tmpdir(), "drr-skeleton-build-"))
      await promisify(execFile)(
         resolve(FRONTEND, "node_modules/.bin/parcel"),
         [
            "build",
            "src/index.html",
            "src/design.html",
            "--dist-dir",
            join(out, "app"),
            "--cache-dir",
            join(out, "cache"),
            "--no-cache",
            "--no-source-maps",
         ],
         { cwd: FRONTEND },
      )
   }, 60_000)
   afterAll(() => {
      if (out) rmSync(out, { recursive: true, force: true })
   })

   const skeleton = (doc: Document) =>
      [...doc.body.children]
         .filter((e) => !e.matches("script, noscript, #srr-design-panel"))
         .map((e) => e.outerHTML)
         .join("\n")

   it("design.html's body is index.html's skeleton, then the harness panel", () => {
      const index = built("index.html")
      const design = built("design.html")
      expect(index.querySelectorAll("main.srr-container").length).toBe(1)
      expect(skeleton(design)).toBe(skeleton(index))
      expect(design.querySelector("main.srr-container + #srr-design-panel")).not.toBeNull()
   })

   it("design.html's own stylesheet ships with it and only with it", () => {
      const css = (doc: Document) =>
         [...doc.querySelectorAll<HTMLLinkElement>('link[rel="stylesheet"]')]
            .map((l) => readFileSync(join(out, "app", l.getAttribute("href")!), "utf8"))
            .join("\n")
      expect(css(built("design.html"))).toContain("#srr-design-panel")
      expect(css(built("index.html"))).not.toMatch(/srr-design|-demo\b/)
   })
})

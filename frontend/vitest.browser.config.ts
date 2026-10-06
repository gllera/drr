import { defineConfig } from "vitest/config"

// Browser e2e layer: real built bundle driven in headless Chrome (Puppeteer).
// Runs via `make test-browser` / `make test-e2e`, in no gate during drr steps
// 2-4 (its harness serves srr's static packs; step 5 rewrites it against drr
// serve). Serialized: all scenarios share one same-origin server.
export default defineConfig({
   test: {
      environment: "node",
      include: ["e2e/browser/**/*.e2e.test.ts"],
      globalSetup: ["./e2e/browser/serve.ts"],
      testTimeout: 120000,
      hookTimeout: 180000,
      // Files run serially: all scenarios share one same-origin pack server +
      // packsDir (serve.ts), so concurrent test files would clobber each other's
      // packs. Not a RAM constraint — keep this even with ample memory.
      fileParallelism: false,
   },
})

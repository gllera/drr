import { defineConfig } from "vitest/config"

// Browser e2e layer: the real reader, embedded in the real `drr` binary
// ($DRR_BIN, built by `make test-browser`'s build-be), driven in headless
// Chrome (Puppeteer). In the local merge gate from step 5e.1 on (RDR-26).
//
// Files run in parallel (RDR-16): each one starts its own data dir, `drr serve`
// and fault proxy (e2e/drr-serve.ts, D38), so each has its own origin, and
// with it its own service worker, caches and localStorage. Four workers by
// default: each file holds a Chromium and a serve, and the gate also runs on
// 4-vCPU CI. DRR_BROWSER_WORKERS sets another count on a bigger box (D120).
const workers = process.env.DRR_BROWSER_WORKERS ?? ""
if (workers !== "" && !/^[1-9]\d*$/.test(workers))
   throw new Error(`DRR_BROWSER_WORKERS must be a positive integer, not "${workers}"`)

export default defineConfig({
   test: {
      environment: "node",
      include: ["e2e/browser/**/*.e2e.test.ts"],
      globalSetup: ["./e2e/browser/setup.ts"],
      testTimeout: 120000,
      hookTimeout: 180000,
      fileParallelism: true,
      maxWorkers: workers === "" ? 4 : Number(workers),
   },
})

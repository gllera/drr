// Browser-layer global setup (RDR-16). No build happens here: `make
// test-browser` builds $DRR_BIN first (build-be: the reader embedded with
// -tags webui, Parcel in production mode), and every test file starts its own
// `drr serve` over its own data dir (drr-serve.ts, D38). This only refuses a
// binary the suite cannot test, before any file spends a minute on it.
import { startDrr } from "../drr-serve"

const STUB_MARKER = '<meta name="drr-webui" content="stub">' // backend/webui/fs.go StubMarker
// The service worker's registration, with the optional chaining app.ts writes
// (the minifier keeps it) or without: in a production bundle only.
const SW_REGISTER = /serviceWorker\??\.register\(/

// Why this shell cannot run the browser suite, or null when it can. The stub
// is what an untagged build embeds. A development bundle keeps app.ts's
// unregister branch and drops the service-worker registration, so every
// offline case would pass or fail for the wrong reason.
export function shellProblem(indexHtml: string, bundleJs: string | null): string | null {
   if (indexHtml.includes(STUB_MARKER)) return "the binary embeds the stub shell (an untagged build)"
   if (bundleJs === null) return "index.html references no frontend.<hash>.js bundle"
   if (!SW_REGISTER.test(bundleJs)) return "the embedded bundle is a development build: it never registers the SW"
   return null
}

export default async function setup(): Promise<void> {
   const d = await startDrr()
   try {
      const index = await (await fetch(d.baseUrl)).text()
      const js = index.match(/frontend\.[0-9a-f]{8,}\.js/)?.[0]
      const bundle = js ? await (await fetch(d.baseUrl + js)).text() : null
      const problem = shellProblem(index, bundle)
      if (problem)
         throw new Error(`DRR_BIN cannot run the browser suite: ${problem}. Run it through make test-browser.`)
   } finally {
      await d.stop()
   }
}

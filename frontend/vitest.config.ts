import { defineConfig, configDefaults } from "vitest/config"
import { buildDefines } from "./vitest.shared"

export default defineConfig({
   define: buildDefines,
   test: {
      environment: "jsdom",
      // The default 5 s is too short when the unit tests share the box with the
      // gate's other lanes (the browser suite, the race run), audit C1.
      testTimeout: 20_000,
      // e2e specs (e2e/**/*.e2e.test.ts) match the default test glob; keep the
      // unit run (`npm test`) fast by excluding them. They run via the dedicated
      // browser config.
      exclude: [...configDefaults.exclude, "e2e/**"],
   },
})

import { defineConfig, configDefaults } from "vitest/config"
import { buildDefines } from "./vitest.shared"

export default defineConfig({
   define: buildDefines,
   test: {
      environment: "jsdom",
      // e2e specs (e2e/**/*.e2e.test.ts) match the default test glob; keep the
      // unit run (`npm test`) fast by excluding them. They run via the dedicated
      // browser config.
      exclude: [...configDefaults.exclude, "e2e/**"],
   },
})

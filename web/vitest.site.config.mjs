import { defineConfig } from "vitest/config";

export default defineConfig({
  test: {
    environment: "node",
    include: ["test/site.test.mjs", "test/uploads.test.mjs"],
    allowOnly: false,
    passWithNoTests: false,
    testTimeout: 15000,
    coverage: {
      provider: "v8",
      include: ["scripts/site-server.mjs", "scripts/site.mjs"],
      reportsDirectory: "artifacts/unit/site",
      reporter: ["text", "json", "json-summary"],
      thresholds: { perFile: true, statements: 100, branches: 100, functions: 100, lines: 100 },
    },
  },
});

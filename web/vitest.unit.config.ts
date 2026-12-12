import { defineConfig } from "vitest/config";

export default defineConfig({
  test: {
    environment: "jsdom",
    include: ["{apps,packages}/*/test/unit/**/*.test.{ts,tsx}"],
    setupFiles: ["./test/setup.ts"],
    passWithNoTests: false,
    allowOnly: false,
    testTimeout: 12000,
    restoreMocks: true,
    reporters: ["default", "json"],
    outputFile: { json: "./artifacts/unit/tests.json" },
    coverage: {
      provider: "v8",
      clean: true,
      include: ["{apps,packages}/*/src/**/*.{ts,tsx,mts,cts,js,jsx,mjs,cjs}"],
      exclude: ["**/*.d.ts", "**/*.d.mts", "**/*.d.cts"],
      reportsDirectory: "artifacts/unit/web",
      reporter: ["text", "json", "json-summary", "html", "lcov"],
      thresholds: {
        perFile: true,
        statements: 100,
        branches: 100,
        functions: 100,
        lines: 100,
      },
    },
  },
});

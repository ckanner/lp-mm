import { defineConfig } from "@playwright/test";

const engine = process.env.LPMM_E2E_BROWSER;
if (engine !== undefined && engine !== "firefox" && engine !== "webkit") {
  throw new Error("LPMM_E2E_BROWSER must be firefox or webkit, or unset for Chromium");
}

export default defineConfig({
  ...(engine ? { projects: [{ name: engine, use: { browserName: engine } }] } : {}),
  testDir: "test/e2e",
  retries: 0,
  forbidOnly: true,
  workers: 2,
  outputDir: "artifacts/browser/traces",
  reporter: [["list"], ["json", { outputFile: "artifacts/browser/results.json" }]],
  use: {
    // The macOS headless shell can stall on frame callbacks. Use the matching full Chromium.
    ...(!engine && process.platform === "darwin"
      ? { channel: process.env.LPMM_CHROME === "1" ? "chrome" : "chromium" }
      : {}),
    // Firefox opens the history of a field just after it is filled. That list
    // swallows the press that follows at once, and the page never sees a click.
    ...(engine === "firefox"
      ? { launchOptions: { firefoxUserPrefs: { "browser.formfill.enable": false } } }
      : {}),
    trace: "retain-on-failure",
    locale: "zh-CN",
  },
  webServer: ["demo-platform", "demo-ops", "platform", "ops", "demo-wallet", "wallet"].map(
    (mode, index) => ({
      command: `pnpm exec vite preview apps/${mode.replace("demo-", "")} --mode ${mode} --config vite.config.ts --host 127.0.0.1 --strictPort --port ${4173 + index}`,
      url: `http://127.0.0.1:${4173 + index}`,
      reuseExistingServer: false,
    }),
  ),
});

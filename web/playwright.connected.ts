import { createHash, X509Certificate } from "node:crypto";
import { readFileSync } from "node:fs";
import { defineConfig } from "@playwright/test";

const certificate = process.env.LPMM_LOCAL_CERT;
if (!certificate || !process.env.LPMM_CONNECTED_FIXTURE || process.env.DEBUG || process.env.PWDEBUG)
  throw new Error("仅在已配置一次性身份、回环证书且未启用调试日志的隔离环境中运行");
const key = new X509Certificate(readFileSync(certificate)).publicKey.export({
  type: "spki",
  format: "der",
});
const fingerprint = createHash("sha256").update(key).digest("base64");
export default defineConfig({
  testDir: "test/connected",
  timeout: 90000,
  expect: { timeout: 8000 },
  retries: 0,
  workers: 1,
  fullyParallel: false,
  forbidOnly: true,
  outputDir: "artifacts/connected",
  preserveOutput: "never",
  reporter: [["./test/connected/reporter.ts"]],
  use: {
    browserName: "chromium",
    ...(process.platform === "darwin"
      ? { channel: process.env.LPMM_CHROME === "1" ? "chrome" : "chromium" }
      : {}),
    launchOptions: {
      args: [
        `--ignore-certificate-errors-spki-list=${fingerprint}`,
        "--no-proxy-server",
        "--host-resolver-rules=MAP platform.localhost 127.0.0.1, MAP ops.localhost 127.0.0.1, MAP * ~NOTFOUND, EXCLUDE 127.0.0.1",
      ],
    },
    serviceWorkers: "block",
    locale: "zh-CN",
    viewport: { width: 1280, height: 900 },
    actionTimeout: 8000,
    navigationTimeout: 12000,
    trace: "off",
    screenshot: "off",
    video: "off",
    ignoreHTTPSErrors: false,
  },
  webServer: ["platform", "ops"].map((site, index) => ({
    command: `node scripts/loopback.mjs ${site}`,
    port: 5173 + index,
    reuseExistingServer: false,
    timeout: 15000,
    stderr: "ignore" as const,
    stdout: "ignore" as const,
  })),
});

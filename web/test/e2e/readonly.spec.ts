import { gzipSync } from "node:zlib";
import { AxeBuilder } from "@axe-core/playwright";
import { expect, test } from "@playwright/test";
import { buttonTab } from "./buttonTab";

const entrances = [
  {
    entry: "platform",
    port: 4173,
    title: "询价工作台",
    first: "澄海资本",
    second: "南湾资产",
    amount: "1,557,800.00 HKD",
    absent: "交收复核",
  },
  {
    entry: "ops",
    port: 4174,
    title: "交收复核",
    first: "远岸投资",
    second: "河湾资产",
    amount: "500,000.00 USD",
    absent: "询价工作台",
  },
] as const;

for (const spec of entrances) {
  for (const width of [360, 390, 768, 1024, 1280, 1440]) {
    test(`${spec.entry} · ${width} px · 入口隔离、键盘与筛选`, async ({
      browser,
      browserName,
      page,
    }, info) => {
      const engine = process.env.LPMM_E2E_BROWSER ?? "chromium";
      expect(info.project.name || "chromium").toBe(engine);
      expect(browserName).toBe(engine);
      expect(browser.browserType().name()).toBe(engine);
      const origin = `http://127.0.0.1:${spec.port}`;
      const errors: string[] = [];
      const gzip = new Map<string, Promise<number>>();
      await page.setViewportSize({ width, height: 900 });
      page.on("pageerror", (error) => errors.push(error.message));
      page.on("response", (response) => {
        if (response.status() >= 400) errors.push(response.url());
        if (response.request().resourceType() === "script") {
          gzip.set(
            response.url(),
            response.body().then((body) => gzipSync(body, { level: 9 }).length),
          );
        }
      });
      await page.route("**/*", (route) => {
        const request = route.request();
        if (
          new URL(request.url()).origin !== origin ||
          request.method() !== "GET" ||
          !["document", "script", "stylesheet", "image", "font"].includes(request.resourceType())
        ) {
          errors.push(request.url());
          return route.abort();
        }
        return route.continue();
      });
      const fits = async () =>
        expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(
          true,
        );
      await page.goto(spec.entry === "platform" ? `${origin}/?sample=readonly` : origin);
      await expect(page.getByRole("heading", { name: spec.title })).toBeVisible();
      await expect(page.getByRole("heading", { name: spec.first })).toBeVisible();
      await expect(page.getByText(spec.absent)).toHaveCount(0);
      await fits();
      const bytes = (await Promise.all(gzip.values())).reduce((sum, item) => sum + item, 0);
      expect(bytes).toBeGreaterThan(0);
      expect(bytes).toBeLessThanOrEqual(350 * 1024);
      await info.attach("首屏脚本字节数（gzip）", {
        body: String(bytes),
        contentType: "text/plain",
      });
      if (width === 390 || width === 1280) {
        await page.screenshot({
          path: `artifacts/browser/${spec.entry}-${width}.png`,
          fullPage: true,
        });
        const results = await new AxeBuilder({ page })
          .withTags(["wcag2a", "wcag2aa", "wcag21aa", "wcag22aa"])
          .analyze();
        expect(results.violations).toEqual([]);
      }
      await page.keyboard.press("Tab");
      const search = page.getByRole("searchbox");
      await expect(search).toBeFocused();
      for (const name of [spec.first, spec.second]) {
        await page.keyboard.press(buttonTab(browserName));
        await expect(page.getByRole("button", { name })).toBeFocused();
      }
      await page.keyboard.press("Enter");
      await expect(page.getByRole("heading", { name: spec.second })).toBeVisible();
      await expect(page.getByText(spec.amount)).toBeVisible();
      await fits();
      await search.fill("无记录");
      await expect(page.getByText(spec.amount)).toHaveCount(0);
      await page.getByRole("button", { name: "清空搜索" }).click();
      await expect(search).toBeFocused();
      await expect(page.getByRole("heading", { name: spec.first })).toBeVisible();
      expect(errors).toEqual([]);
    });
  }
}

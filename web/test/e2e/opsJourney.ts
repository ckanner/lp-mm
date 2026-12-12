import { gzipSync } from "node:zlib";
import { AxeBuilder } from "@axe-core/playwright";
import { expect, type Page } from "@playwright/test";

export const widths = [360, 390, 768, 1024, 1280, 1440];
export const origin = "http://127.0.0.1:4174";

export async function openOperations(page: Page, width: number) {
  const errors: string[] = [];
  const scripts = new Map<string, Promise<number>>();
  await page.setViewportSize({ width, height: 900 });
  page.on("pageerror", (error) => errors.push(error.message));
  page.on("response", (response) => {
    if (response.status() >= 400) errors.push(response.url());
    if (response.request().resourceType() === "script")
      scripts.set(
        response.url(),
        response.body().then((body) => gzipSync(body, { level: 9 }).length),
      );
  });
  await page.route("**/*", (route) => {
    const req = route.request();
    if (
      new URL(req.url()).origin !== origin ||
      req.method() !== "GET" ||
      !["document", "script", "stylesheet", "image", "font"].includes(req.resourceType()) ||
      /DealerSample|CustomerSample|OrderSample|trading/.test(req.url())
    ) {
      errors.push(req.url());
      return route.abort();
    }
    return route.continue();
  });
  await page.goto(`${origin}/?sample=operator`);
  await expect(page.getByRole("heading", { name: "对手方管理" })).toBeVisible();
  const size = (await Promise.all(scripts.values())).reduce((total, n) => total + n, 0);
  expect(size).toBeGreaterThan(0);
  expect(size).toBeLessThanOrEqual(350 * 1024);
  const button = (name: string | RegExp) =>
    page.getByRole("button", { name, exact: typeof name === "string" });
  const detail = page.getByRole("region", { name: "当前记录" });
  return { button, detail, errors, size };
}
export async function reviewOperations(page: Page, width: number, state: string) {
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
  if (width !== 390 && width !== 1280) return;
  await page.evaluate(() => window.scrollTo(0, 0));
  await page.screenshot({ path: `artifacts/browser/ops-${state}-${width}.png`, fullPage: true });
  const report = await new AxeBuilder({ page })
    .withTags(["wcag2a", "wcag2aa", "wcag21aa", "wcag22aa"])
    .analyze();
  expect(
    report.violations.map(({ id, nodes }) => [
      id,
      nodes.map((node) => [node.target, node.failureSummary]),
    ]),
  ).toEqual([]);
}

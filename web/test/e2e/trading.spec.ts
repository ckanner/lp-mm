import { gzipSync } from "node:zlib";
import { AxeBuilder } from "@axe-core/playwright";
import { expect, type Page, type TestInfo, test } from "@playwright/test";

const origin = "http://127.0.0.1:4173";

async function open(page: Page, info: TestInfo, width: number, customer: boolean) {
  const errors: string[] = [];
  const scripts = new Map<string, Promise<number>>();
  await page.setViewportSize({ width, height: 900 });
  page.on("pageerror", (error) => errors.push(error.message));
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
  page.on("response", (response) => {
    if (response.status() >= 400) errors.push(response.url());
    if (response.request().resourceType() === "script") {
      scripts.set(
        response.url(),
        response.body().then((body) => gzipSync(body, { level: 9 }).length),
      );
    }
  });
  await page.goto(customer ? `${origin}/?sample=client` : origin);
  await expect(
    page.getByRole("heading", { name: customer ? "深度下单" : "报价工作台" }),
  ).toBeVisible();
  const bytes = (await Promise.all(scripts.values())).reduce((n, size) => n + size, 0);
  expect(bytes).toBeGreaterThan(0);
  expect(bytes).toBeLessThanOrEqual(350 * 1024);
  expect([...scripts.keys()].join(" ")).not.toContain(customer ? "DealerSample" : "CustomerSample");
  await info.attach("首屏脚本", {
    body: JSON.stringify({ gzip: bytes, scripts: [...scripts.keys()] }),
    contentType: "application/json",
  });
  return errors;
}

async function review(page: Page, width: number, state: string) {
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
  if (width !== 390 && width !== 1280) return;
  await page.screenshot({ path: `artifacts/browser/${state}-${width}.png`, fullPage: true });
  const results = await new AxeBuilder({ page })
    .withTags(["wcag2a", "wcag2aa", "wcag21aa", "wcag22aa"])
    .analyze();
  expect(
    results.violations.map(({ id, nodes }) => [id, nodes.map((n) => [n.target, n.failureSummary])]),
  ).toEqual([]);
}

for (const width of [360, 390, 768, 1024, 1280, 1440]) {
  test(`交易员 · ${width} px · 盘口填单、改量、核价与切主体`, async ({ page }, info) => {
    const errors = await open(page, info, width, false);
    const button = (name: string | RegExp) => page.getByRole("button", { name });
    const ticket = page.locator(".ticket");
    await expect(ticket).toContainText("70,020.00 USDT");
    await expect(ticket).toContainText("7,009.00 USDT");
    await review(page, width, "dealer");
    await button(/卖 3，填入买入/).press("Enter");
    const size = page.getByRole("textbox");
    await expect(size).toHaveValue("0.15");
    await expect(button(/确认/)).toHaveCount(0);
    await size.fill("0.10");
    await size.press("Enter");
    await expect(button(/确认/)).toHaveCount(0);
    await button("生成客户报价").press("Enter");
    await expect(button("确认买入 BTC")).toBeEnabled();
    await size.fill("0.01");
    await expect(button(/确认/)).toHaveCount(0);
    await button("生成客户报价").click();
    await button(/南湾资产/).press("Enter");
    await expect(button(/确认/)).toHaveCount(0);
    await expect(ticket).not.toContainText("BTC");
    await expect(ticket).toContainText("1,557,800.00 HKD");
    await review(page, width, "dealer-hkd");
    expect(errors).toEqual([]);
  });

  test(`客户 · ${width} px · 点空白不下单、显式确认、查原单、主动再选`, async ({ page }, info) => {
    const errors = await open(page, info, width, true);
    const button = (name: string | RegExp) => page.getByRole("button", { name });
    const text = page.locator("main");
    await expect(text).not.toContainText(/成本|点差|场所|持仓|对冲|评级|澄海|内部/);
    await expect(text).toContainText("3,504.50 USDT");
    await expect(text).toContainText("3,503.50 USDT");
    await review(page, width, "client");
    await page.getByRole("cell", { name: "70,090.00" }).click();
    await page.getByRole("textbox").press("Enter");
    await expect(button("确认买入 BTC")).toBeEnabled();
    await page.getByLabel("下一笔模拟结果").selectOption("interrupted");
    await button("确认买入 BTC").press("Enter");
    await expect(text).toContainText("成交结果待核实");
    await expect(button(/确认|重新询价|按档/)).toHaveCount(0);
    await review(page, width, "unknown");
    const id = await page.locator("dd").textContent();
    if (!id) throw Error("缺少原始客户订单号");
    await button("查询原单").press("Enter");
    await expect(text).toContainText(id);
    await expect(text).toContainText("3,504.50 USDT");
    await expect(text).toContainText("成交后余量0.10 BTC");
    await review(page, width, "receipt");
    await button("再次成交").press("Enter");
    await button(/按档买入 0.10 BTC/).press("Enter");
    await expect(text).toContainText("成交后余量0.00 BTC");
    await expect(button("再次成交")).toHaveCount(0);
    expect(errors).toEqual([]);
  });
}

test("报价过期、单次成交和明确拒绝必须由用户重新确认", async ({ page }) => {
  await page.clock.install();
  await page.goto(`${origin}/?sample=client`);
  const button = (name: string | RegExp) => page.getByRole("button", { name });
  await expect(button("确认买入 BTC")).toBeEnabled();
  await page.clock.fastForward(31000);
  await expect(button("确认买入 BTC")).toBeDisabled();
  await expect(button(/按档买入 0.05/)).toBeDisabled();
  await page.getByRole("link", { name: "单次报价" }).click();
  await button("获取报价").click();
  await page.getByLabel("下一笔模拟结果").selectOption("changed");
  await button(/按档买入 0.05/).click();
  await expect(page.getByText("本次未成交")).toBeVisible();
  await button("刷新报价").click();
  await expect(button(/按档买入 0.05.*70070.01/)).toBeVisible();
  await button(/按档买入 0.05/).click();
  await expect(page.getByRole("heading", { name: "已成交" })).toBeVisible();
  await expect(page.locator(".result")).toContainText("成交后余量0.00 BTC");
  await expect(button("再次成交")).toHaveCount(0);
});

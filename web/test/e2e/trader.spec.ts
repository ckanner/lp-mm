import { AxeBuilder } from "@axe-core/playwright";
import { expect, type Page, test } from "@playwright/test";

async function review(page: Page, width: number, state: string) {
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
  if (width !== 390 && width !== 1280) return;
  await page.evaluate(() => window.scrollTo(0, 0));
  await page.screenshot({ path: `artifacts/browser/trader-${state}-${width}.png`, fullPage: true });
  const results = await new AxeBuilder({ page })
    .withTags(["wcag2a", "wcag2aa", "wcag21aa", "wcag22aa"])
    .analyze();
  expect(
    results.violations.map(({ id, nodes }) => [id, nodes.map((n) => [n.target, n.failureSummary])]),
  ).toEqual([]);
}
for (const width of [360, 390, 768, 1024, 1280, 1440]) {
  test(`交易工作台 · ${width} px · 手工改单档、持仓与各执行端停发`, async ({ page }) => {
    const origin = "http://127.0.0.1:4173";
    const errors: string[] = [];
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
    await page.goto(origin);
    const button = (name: string) => page.getByRole("button", { name, exact: true });
    await button("生成客户报价").click();
    await button("手工改价").press("Enter");
    const input = page.getByLabel("拟改后单价");
    await input.fill("70019.99");
    await expect(page.getByText(/优于成本/)).toBeVisible();
    await input.fill("70135.00");
    await expect(page.getByText(/超过授权范围/)).toBeVisible();
    await input.fill("70080.00");
    await expect(button("生成单档手工报价")).toBeDisabled();
    await page.getByLabel("改价原因").fill("机构大额交易委托");
    await expect(button("确认买入 BTC")).toHaveCount(0);
    await review(page, width, "manual");
    await button("生成单档手工报价").click();
    await expect(page.locator(".ticket")).toContainText("7,008.00 USDT");
    await expect(page.getByRole("heading", { name: "已成交" })).toHaveCount(0);
    await button("确认买入 BTC").press("Enter");
    await expect(page.getByRole("heading", { name: "已成交" })).toBeVisible();
    await expect(page.locator(".result").getByText(/^Q-D-/).first()).toBeVisible();
    const original = await page
      .locator(".result dt")
      .filter({ hasText: "客户订单号" })
      .locator("..")
      .locator("dd")
      .textContent();
    if (!original) throw Error("代客成交缺少客户订单号");
    await page.getByText("交易员改价记录").press("Enter");
    await expect(page.getByText("机构大额交易委托")).toBeVisible();
    await button("重新询价").click();
    await button("持仓与敞口").press("Enter");
    await expect(page.getByText("外单 H-7016")).toBeVisible();
    await expect(page.getByText("状态待核实 · 只查原单，不重发")).toBeVisible();
    await expect(page.getByRole("button", { name: /查看外单|穿透/ })).toHaveCount(0);
    await page.getByText("持仓、限额与损益").first().press("Enter");
    await expect(page.getByText("未实现损益").first()).toBeVisible();
    await review(page, width, "risk");
    await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
    await expect(button("一键停止新对冲")).toBeInViewport();
    await button("一键停止新对冲").click();
    await expect(page.getByText("控制端已收到停发请求")).toBeVisible();
    await page.getByText("停发范围与执行端回执").press("Enter");
    await button("查询停发进度").click();
    await expect(page.getByText("各执行端停发中")).toBeVisible();
    await expect(page.getByText("待确认", { exact: true })).toBeVisible();
    await expect(page.getByText("全部执行端已停发")).toHaveCount(0);
    await review(page, width, "halt");
    await button("查询停发进度").press("Enter");
    await expect(button("已停发")).toBeDisabled();
    await expect(page.getByText("全部执行端已停发")).toBeVisible();
    await button("返回报价").click();
    await expect(page.getByText("暂停新报价与提交")).toBeVisible();
    await expect(button("生成客户报价")).toHaveCount(0);
    await page.getByRole("link", { name: "成交记录" }).click();
    await page.getByLabel("客户订单号").fill(original);
    await button("查询原单").click();
    await expect(page.getByRole("region", { name: "订单详情" })).toContainText("7,008.00 USDT");
    await expect(page.locator("body")).not.toContainText(/DEMO-DEALER|委托|改价|成本|内部|执行端/);
    await page.getByRole("link", { name: "客户深度" }).click();
    await expect(page.getByRole("heading", { name: "深度下单" })).toBeVisible();
    await expect(page.locator("body")).not.toContainText(
      /对冲|成本|待核实|H-7016|改价|操作员|执行端/,
    );
    await page.getByRole("link", { name: "交易员核价" }).click();
    await expect(page.getByText("全部执行端已停发")).toBeVisible();
    expect(errors).toEqual([]);
  });
}

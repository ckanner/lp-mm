import { readFile } from "node:fs/promises";
import { AxeBuilder } from "@axe-core/playwright";
import { expect, test } from "@playwright/test";

const origin = "http://127.0.0.1:4173";

for (const width of [360, 390, 768, 1024, 1280, 1440]) {
  test(`成交记录 · ${width} px · 游标、详情、原号查空和白名单下载`, async ({ page }) => {
    const failures: string[] = [];
    await page.setViewportSize({ width, height: 900 });
    page.on("pageerror", (error) => failures.push(error.message));
    page.on("request", (request) => {
      if (
        new URL(request.url()).origin !== origin ||
        request.method() !== "GET" ||
        /DealerSample|CustomerSample|ops/.test(request.url())
      )
        failures.push(request.url());
    });
    await page.goto(`${origin}/?sample=orders`);
    const button = (name: string | RegExp) => page.getByRole("button", { name });
    const detail = page.getByRole("region", { name: "订单详情" });
    await button("下一页").press("Enter");
    await expect(button("O-3090")).toBeVisible();
    await button("上一页").press("Enter");
    await button("O-3096").press("Enter");
    await expect(detail).toContainText("C-3096");
    await expect(detail).toContainText("7,009.00 USDT");
    await expect(page.locator("main")).not.toContainText(/内部|场所|成本|评级|持仓|点差|对冲/);
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(
      true,
    );
    if (width === 390 || width === 1280) {
      await page.screenshot({ path: `artifacts/browser/orders-${width}.png`, fullPage: true });
      const result = await new AxeBuilder({ page })
        .withTags(["wcag2a", "wcag2aa", "wcag21aa", "wcag22aa"])
        .analyze();
      expect(result.violations.map((v) => [v.id, v.nodes.map((n) => n.target)])).toEqual([]);
      const file = page.waitForEvent("download");
      await button(/下载确认单/).press("Enter");
      const download = await file;
      expect(download.suggestedFilename()).toBe("confirmation-O-3096.csv");
      expect(await readFile(await download.path(), "utf8")).toBe(
        "\ufefforderId,clientOrderId,fillId,quoteId,pair,side,quantity,price,amount,filledAt\r\n" +
          "O-3096,C-3096,F-3096,Q-3096,BTC/USDT,BUY,0.10,70090.00,7009.00,2026-12-12T12:46:19.000Z\r\n",
      );
    }
    await page.getByLabel("交易币对").selectOption("USDT/HKD");
    await button("筛选").click();
    await expect(button("O-3095")).toBeVisible();
    await expect(detail).not.toContainText("C-3096");
    await expect(button("O-3096")).toHaveCount(0);
    await page.getByLabel("客户订单号").fill("C-OTHER");
    await button("查询原单").click();
    await expect(page.getByText(/尚未查到匹配/)).toBeVisible();
    await expect(button(/下载确认单/)).toHaveCount(0);
    expect(failures).toEqual([]);
  });
}

test("从深度页进入记录，回执中断用原号查回且只读", async ({ page }) => {
  await page.goto(`${origin}/?sample=client`);
  await page.getByLabel("下一笔模拟结果").selectOption("interrupted");
  await page.getByRole("button", { name: "确认买入 BTC" }).click();
  const id = await page.locator("dd").textContent();
  if (!id) throw Error("缺少原号");
  await page.getByRole("link", { name: "成交记录" }).click();
  await expect(page.getByLabel("客户订单号")).toHaveValue(id);
  await expect(page.getByLabel("客户订单号")).toHaveAttribute("readonly", "");
  await page.getByRole("button", { name: "查询原单" }).click();
  await expect(page.getByRole("region", { name: "订单详情" })).toContainText(id);
  await expect(page.getByRole("button", { name: /确认买入|再次成交/ })).toHaveCount(0);
});

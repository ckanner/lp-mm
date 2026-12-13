import { expect, test } from "@playwright/test";
import { openOperations, reviewOperations, widths } from "./opsJourney";

for (const width of widths) {
  test(`运营穿透 · ${width} px · 持仓、未知外单、成交分录、对账与锚定折算`, async ({ page }) => {
    const { button, errors } = await openOperations(page, width);
    await button("敞口").press("Enter");
    const risk = page.getByRole("region", { name: "风险监控" });
    await expect(risk).toContainText("0.06 BTC");
    await expect(risk).toContainText("0.00 BTC");
    await expect(risk).toContainText("20.00 USDT");
    await expect(risk).toContainText("-2.80 USDT");
    const balances = risk.getByRole("table", { name: "各币种头寸与保证金" });
    await expect(balances.getByText("118,500.00", { exact: true })).toBeVisible();
    await reviewOperations(page, width, "risk");
    const mode = page.getByLabel("风险读取场景");
    await mode.selectOption("old");
    await button("刷新风险").click();
    await expect(page.getByText(/返回版本未更新/)).toBeVisible();
    await expect(page.getByText(/数据已过期/)).toBeVisible();
    await mode.selectOption("failure");
    await button("刷新风险").click();
    await expect(risk.getByRole("status").filter({ hasText: "读取失败" })).toBeVisible();
    await expect(risk).toContainText("待刷新");
    await mode.selectOption("normal");
    await button("刷新风险").click();
    await expect(risk).not.toContainText("待刷新");
    await button("穿透 H-7016").press("Enter");
    const detail = page.getByRole("region", { name: "订单穿透" });
    await expect(detail).toContainText("客户订单 O-2088");
    await expect(detail).toContainText("E-418");
    await expect(detail).toContainText("0.06 BTC");
    await page.locator("summary").filter({ hasText: "J-8203" }).press("Enter");
    await expect(page.getByRole("term").filter({ hasText: "同币借贷各" })).toBeVisible();
    await page.locator("summary").filter({ hasText: "RECON-02" }).press("Enter");
    await expect(detail.getByText(/剩余 0.06 BTC 保留占用/)).toBeVisible();
    await reviewOperations(page, width, "trace");
    const input = detail.getByRole("searchbox");
    await input.fill("../");
    await expect(button("查询链路")).toBeDisabled();
    await input.fill("H-OTHER");
    await input.press("Enter");
    await expect(detail).toContainText("未找到匹配");
    await expect(detail).not.toContainText("O-2088");
    await input.fill("IN-881");
    await input.press("Enter");
    await expect(detail).toContainText("客户订单 O-5816");
    await expect(detail).toContainText("30,000.00 HKD");
    await expect(detail.getByRole("region", { name: "交易腿 L-5816-2" })).toContainText(
      "没有实际换汇委托",
    );
    await expect(detail).toContainText("FX-800");
    await expect(detail).not.toContainText("本机回报索引");
    await reviewOperations(page, width, "anchor");
    await button("返回敞口").click();
    await expect(risk).toContainText("外单 H-7016");
    await expect(button("查看外单 H-7016")).toBeVisible();
    await expect(button(/修改持仓|直接转账|补发外单|一键平账/)).toHaveCount(0);
    expect(errors).toEqual([]);
  });
}

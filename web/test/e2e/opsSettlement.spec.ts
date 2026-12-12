import { expect, test } from "@playwright/test";
import { openOperations, reviewOperations, widths } from "./opsJourney";

for (const width of widths) {
  test(`履约分配 · ${width} px · 两侧证据、原占用、冲正冻结与评级降级`, async ({ page }) => {
    const { button, errors } = await openOperations(page, width);
    const obligation = page.getByRole("region", { name: "履约明细" });
    const capacity = page.getByRole("region", { name: "机构交易能力" });
    async function register(id: string, amount: string, proof: string) {
      await button(`查看流水 ${id}`).press("Enter");
      await expect(button("资金登记与冲正")).toHaveAttribute("aria-pressed", "true");
      await page.getByLabel("核对流水金额").fill(amount);
      await page.getByLabel("核对证据编号").fill(proof);
      await page.getByLabel("登记原因").fill("核实流水金额与发生时间");
      await button("核对登记").click();
      await button("确认登记").press("Enter");
      await button("对手方管理").click();
      await expect(button(`分配 ${id}`)).toBeVisible();
    }
    async function prepare(id: string, amount: string) {
      await button(`分配 ${id}`).click();
      const input = page.getByLabel(/本次分配金额/);
      await input.fill("0");
      await page.getByLabel("分配原因").fill("对照收付证据核销");
      await expect(button("核对分配")).toBeDisabled();
      await input.fill(amount);
      await button("核对分配").press("Enter");
    }
    await expect(obligation).toContainText("24,670.20 HKD");
    await expect(capacity).toContainText("7,009.00");
    await expect(button("分配 IN-882")).toHaveCount(0);
    await register("IN-882", "24670.20", "EV-882");
    await page.getByLabel("下次分配响应").selectOption("lost");
    await prepare("IN-882", "24670.20");
    await button("确认分配").click();
    await expect(button("编辑配置")).toBeDisabled();
    await expect(button("持仓管理")).toBeDisabled();
    await button("查询原操作").press("Enter");
    await expect(obligation).toContainText("待交付");
    await expect(obligation).toContainText("保留整笔原占用");
    await reviewOperations(page, width, "delivery");
    await register("OUT-883", "0.10", "EV-883");
    await prepare("OUT-883", "0.10");
    await button("确认分配").click();
    await expect(obligation).toContainText("已结清");
    await expect(obligation).toContainText("原占用一次");
    await expect(button("分配 OUT-883")).toHaveCount(0);
    await reviewOperations(page, width, "settled");
    await button("查看流水 IN-882").click();
    await page.getByLabel("核对证据编号").fill("COR-882");
    await page.getByLabel("冲正原因").fill("收款银行退回");
    await button("核对冲正").click();
    await button("确认冲正").click();
    await button("对手方管理").click();
    await expect(obligation).toContainText("24,670.20 HKD");
    await expect(obligation).toContainText("未交0.00000000 BTC");
    await expect(capacity).toContainText("机构受限");
    await expect(capacity).toContainText("7,009.00");
    await reviewOperations(page, width, "frozen");
    await button("敞口").click();
    await button("穿透 H-7016").click();
    const trace = page.getByRole("region", { name: "订单穿透" });
    const search = trace.getByRole("searchbox");
    await search.fill("S-5816");
    await search.press("Enter");
    for (const [ref, debit, credit] of [
      ["J-ALLOC-84", "待认领来款", "客户应收"],
      ["J-ALLOC-86", "客户应付", "待分配交付"],
      ["J-UNDO-87-J-ALLOC-84", "客户应收", "待认领来款"],
    ] as const) {
      const line = trace.locator("details").filter({
        has: page.locator("summary").filter({ hasText: new RegExp(`^${ref}\\s`) }),
      });
      await line.locator("summary").click();
      await expect(line.getByRole("definition").nth(0)).toHaveText(debit);
      await expect(line.getByRole("definition").nth(1)).toHaveText(credit);
    }
    await expect(trace.getByText(/EV-882/)).toHaveCount(1);
    await button("对手方管理").click();
    await button(/河湾资产/).click();
    await expect(capacity).toContainText("2,000,000.00");
    await page.getByLabel("预存样例").selectOption("lower");
    await expect(capacity).toContainText("700,000.00");
    await expect(capacity).toContainText("暂停新增");
    await expect(capacity).toContainText("500,000.00 USD");
    await reviewOperations(page, width, "gap");
    await page.getByRole("link", { name: "只读样例" }).click();
    await expect(button(/确认分配|提币|转账|直接释放|编辑配置/)).toHaveCount(0);
    await button("查看流水 IN-881").click();
    await expect(page.getByRole("region", { name: "原始凭证" })).toContainText("J-8303");
    expect(errors).toEqual([]);
  });
}

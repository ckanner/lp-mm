import { expect, test } from "@playwright/test";
import { openOperations, reviewOperations, widths } from "./opsJourney";

for (const width of widths) {
  test(`外单核查 · ${width} px · 原单查空、迟到成交抢先、撤余与明细交错`, async ({ page }) => {
    const { button, errors } = await openOperations(page, width);
    await button("敞口").click();
    await button("穿透 H-7016").click();
    await button("外单核查").press("Enter");
    const order = page.getByRole("region", { name: "外单核查详情" });
    const timeline = page.getByRole("region", { name: "外单证据时间线" });
    const scenario = page.getByLabel(/本地回报场景/);
    const proof = page.getByLabel("已验证凭据编号");
    async function prepare(id: string) {
      await proof.fill(id);
      await page.getByLabel("核查原因").fill("比对场所回执与逐笔成交");
      await button("核对凭据").press("Enter");
    }
    await scenario.selectOption("empty");
    await button("查询场所原单").click();
    await expect(page.getByText(/原单暂未查到/)).toBeVisible();
    await expect(order).toContainText("0.06");
    await expect(timeline).toContainText("E-418");
    await proof.fill("FAKE");
    await expect(button("核对凭据")).toBeDisabled();
    await scenario.selectOption("fill-first");
    await prepare("V-CANCEL");
    await reviewOperations(page, width, "review");
    await button("确认提交凭据").press("Enter");
    await expect(page.getByText(/核查期间收到新回报/)).toBeVisible();
    await expect(order).toContainText("全部成交");
    await expect(timeline.getByText(/成交 E-419/)).toHaveCount(1);
    await expect(button("确认提交凭据")).toHaveCount(0);
    await reviewOperations(page, width, "conflict");
    await button("订单穿透").click();
    const search = page.getByRole("searchbox", { name: /订单、交易腿/ });
    await search.fill("E-419");
    await button("查询链路").click();
    const trace = page.getByRole("region", { name: "订单穿透" });
    await expect(trace).toContainText("J-B-E-419");
    await expect(trace).toContainText("J-U-E-419");
    await expect(trace.locator(".ops-fill").filter({ hasText: "E-419" })).toHaveCount(1);
    await button("返回敞口").click();
    await expect(page.getByRole("region", { name: "风险监控" })).toContainText("已对冲");
    await page.getByRole("link", { name: "操作样例" }).click();
    await button("持仓管理").click();
    await button("外单核查").click();
    await scenario.selectOption("lost");
    await prepare("V-GAP");
    await button("确认提交凭据").click();
    await expect(button("订单穿透")).toBeDisabled();
    await button("查询原操作").click();
    await expect(page.getByText(/仍缺逐笔明细/)).toBeVisible();
    await reviewOperations(page, width, "pending");
    await prepare("V-PART");
    await button("确认提交凭据").click();
    await expect(order).toContainText("已释放 0.04 BTC");
    await expect(order).toContainText("余量已撤");
    await page.getByRole("link", { name: "只读样例" }).click();
    await button("持仓管理").click();
    await button("外单核查").click();
    await expect(proof).toHaveCount(0);
    await expect(button(/提交凭据|直接改账|重发外单|手工释放/)).toHaveCount(0);
    expect(errors).toEqual([]);
  });
}

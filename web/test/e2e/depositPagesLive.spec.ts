import { expect, test } from "@playwright/test";
import { appliedOffset, lotPage, margin, requestBook } from "../depositPages";
import { openConsole } from "./consoleJourney";
import { widths } from "./opsJourney";

for (const width of widths) {
  test(`T45 · ${width} px · 同额来款与预存抵付分别核对，凭证按原币翻页`, async ({ page }) => {
    const writes: string[] = [];
    const { button, checkpoint, errors } = await openConsole(
      page,
      width,
      [
        "SETTLEMENT_READ",
        "SETTLEMENT_ALLOCATE",
        "DEPOSIT_ALLOCATE",
        "CASH_READ",
        "OPS_ALL_ACCOUNTS",
      ],
      (request, url) => {
        if (request.method() === "GET") {
          if (url.pathname === "/ops/v1/obligations/S-5816") {
            const [id] = writes;
            if (!id) return { json: requestBook };
            const { allocationOnly: _, ...posted } = appliedOffset(id, "finance").current;
            return { json: posted };
          }
          if (url.pathname === "/ops/v1/counterparties/CP-011/capacity") {
            const cursor = url.searchParams.get("cursor");
            if (cursor && cursor !== "next-lot") return undefined;
            return { json: lotPage(!!cursor, !!writes.length) };
          }
        }
        if (request.method() === "POST" && url.pathname === "/ops/v1/allocations") {
          const body = request.postDataJSON();
          expect(body).toEqual({
            operationId: expect.any(String),
            obligationId: "S-5816",
            expectedVersion: "3",
            policyVersion: "18",
            cashVersion: "83",
            source: margin.id,
            journal: margin.journal,
            amount: "200",
            reason: "已核对原始凭证",
          });
          writes.push(body.operationId);
          return { json: appliedOffset(body.operationId, "finance") };
        }
        return undefined;
      },
    );
    const key = async (name: string | RegExp) => button(name).press("Enter");
    await key("履约核销");
    await page.getByLabel("履约单号", { exact: true }).fill("S-5816");
    await key("查询履约单号");
    await expect(button(/IN-43.*收款/)).toBeVisible();
    await key(/IN-41.*预存抵付/);
    await expect(page.getByText(/预存抵付会扣减预存本金/)).toBeVisible();
    await page.getByLabel("本次核销金额 · USDT").fill("200");
    await page.getByLabel("操作原因").fill("已核对原始凭证");
    await key("复核核销");
    await expect(page.getByText("本金影响")).toBeVisible();
    await expect(page.getByText("核销方向").locator("..")).toContainText("预存抵付");
    await checkpoint("deposit-confirm");
    expect(writes).toHaveLength(0);
    await key("确认核销");
    await expect(page.getByText(/预存抵付 200 USDT.*IN-41/)).toBeVisible();
    await expect(page.getByText("已核销 200 USDT")).toBeVisible();
    await key("查看机构交易能力");
    await expect(page.getByText("700 USD", { exact: true })).toBeVisible();
    await expect(page.getByText("420 USD", { exact: true })).toBeVisible();
    await expect(page.getByText("500 USDT", { exact: true })).toBeVisible();
    await expect(page.getByText("150 USDT", { exact: true })).toBeVisible();
    await expect(page.getByText("200 USDT", { exact: true })).toBeVisible();
    await checkpoint("deposit-page");
    await key("预存下一页");
    await expect(page.getByRole("heading", { name: /入账凭证.*J-42/ })).toBeVisible();
    await expect(page.getByText("300 USD", { exact: true })).toBeVisible();
    await expect(page.getByText("700 USD", { exact: true })).toBeVisible();
    await expect(page.getByText("500 USDT", { exact: true })).toHaveCount(0);
    expect(writes).toHaveLength(1);
    expect(errors).toEqual([]);
  });
}

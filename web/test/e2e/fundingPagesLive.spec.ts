import { expect, test } from "@playwright/test";
import sample from "../fixtures/funding-pages.json" with { type: "json" };
import core from "../fixtures/operations.json" with { type: "json" };
import { openConsole } from "./consoleJourney";
import { widths } from "./opsJourney";

for (const width of widths) {
  test(`BNF-16 · ${width} · 跨页核销、收付变更、仅原号查回与重新读取`, async ({ page }) => {
    test.setTimeout(60000);
    const [first, second, last] = sample.pages;
    const original = sample.receipt.current;
    const proof = original.sources[0];
    if (!first || !second || !last || !proof) throw new Error("缺核销样例");
    const writes: string[] = [];
    const cash: string[] = [];
    const inspected: string[] = [];
    const requestId = "funds-request";
    let id = "";
    const summary = () => ({
      ...first,
      version: "7",
      cashVersion: "10",
      asOf: "2026-12-12T20:44:36.000Z",
      nextCursor: "",
      incoming: { ...first.incoming, settled: "6", open: "3497.5" },
      sources: [{ ...proof, remaining: "195", maximum: "195" }],
      allocations: [{ operationId: id, journal: "J-13", source: "B", amount: "1" }],
    });
    const { button, checkpoint, errors } = await openConsole(
      page,
      width,
      ["CASH_READ", "SETTLEMENT_READ", "SETTLEMENT_ALLOCATE"],
      (request, url) => {
        const path = url.pathname.slice(7);
        const cursor = url.searchParams.get("cursor") ?? "";
        if (request.method() === "GET") {
          if (path === "/cash-events") {
            cash.push(cursor);
            expect(url.searchParams.get("limit")).toEqual("30");
            if (cursor) return { status: 409, json: { code: "VERSION_CONFLICT", requestId } };
            return { json: sample.cash };
          }
          if (path === "/obligations/S-1") {
            expect(url.searchParams.get("limit")).toBe("30");
            if (inspected.length) return { json: summary() };
            if (!cursor) return { json: first };
            if (cursor === first.nextCursor) return { json: second };
            if (cursor === second.nextCursor) return { json: last };
          }
          if (path === "/counterparties/client/capacity") {
            const row = inspected.length ? summary() : first;
            return {
              json: {
                ...core.capacity,
                party: "client",
                policyVersion: row.policyVersion,
                cashVersion: row.cashVersion,
                asOf: row.asOf,
              },
            };
          }
          if (id && path === `/operations/${id}`) {
            inspected.push(path);
            return {
              json: {
                ...sample.receipt,
                operationId: id,
                revision: "13",
                audit: {
                  ...sample.receipt.audit,
                  version: "7",
                  actor: "finance",
                  operationId: id,
                  effectiveAt: summary().asOf,
                },
                current: { ...summary(), allocationOnly: true },
              },
            };
          }
        }
        if (request.method() === "POST" && path === "/allocations") {
          const body = request.postDataJSON();
          id = body.operationId;
          writes.push(path);
          expect(body).toEqual({
            operationId: id,
            source: "B",
            journal: "J-CASH-6",
            obligationId: "S-1",
            amount: "1.00",
            expectedVersion: "6",
            cashVersion: "9",
            policyVersion: "1",
            reason: "核对结算流水",
          });
          return { status: 503, json: { code: "RESULT_UNKNOWN", requestId } };
        }
        return undefined;
      },
    );
    const key = (name: string | RegExp) => button(name).press("Enter");
    await key("资金登记与冲正");
    await key("下一页");
    await expect(page.getByRole("alert")).toContainText("资金记录已变化");
    await checkpoint("BG15-expired-page");
    await key("重读首页");
    await expect(page.getByText(/登记凭证.*J-CASH-7/)).toBeVisible();
    expect(cash).toEqual(["", sample.cash.nextCursor, ""]);
    await key("履约核销");
    await page.getByLabel("履约单号", { exact: true }).fill("S-1");
    await key("查询履约单号");
    await key(/B.*收款/);
    await expect(page.getByText(/操作号 alloc-4/)).toBeVisible();
    const amount = page.getByLabel(/本次核销金额/);
    await amount.fill("8");
    await key("下一页");
    await expect(amount).toHaveValue("");
    await expect(page.getByText(/操作号 alloc-4/)).toHaveCount(0);
    await expect(page.getByText(/操作号 alloc-3/)).toBeVisible();
    await expect(page.getByText(/操作号 alloc-2/)).toBeVisible();
    await checkpoint("BG15-source-history");
    await key("下一页");
    await expect(page.getByText(/操作号 alloc-1/)).toBeVisible();
    await key("上一页");
    await expect(page.getByText(/操作号 alloc-3/)).toBeVisible();
    await amount.fill("1.00");
    await page.getByLabel("操作原因", { exact: true }).fill("核对结算流水");
    await expect(page.getByText("来源账户别名", { exact: true }).locator("..")).toContainText(
      "cash",
    );
    await key("复核核销");
    await expect(page.getByText("来源账户", { exact: true }).locator("..")).toContainText("cash");
    await checkpoint("BG15-allocation-account");
    await key("确认核销");
    await expect(button("查询原操作")).toBeVisible();
    expect(await page.evaluate(() => Object.values(sessionStorage))).toEqual([
      JSON.stringify([id, "settlement"]),
    ]);
    await page.reload();
    await key("查询原操作");
    await expect(page.getByText(/仅含本次核销/)).toBeVisible();
    await expect(page.getByText(`J-13　·　操作号 ${id}`)).toBeVisible();
    await checkpoint("BG15-reloaded");
    expect(writes).toEqual(["/allocations"]);
    expect(inspected).toEqual([`/operations/${id}`]);
    expect(errors).toEqual([]);
    expect(await page.evaluate(() => sessionStorage.length)).toBe(0);
  });
}

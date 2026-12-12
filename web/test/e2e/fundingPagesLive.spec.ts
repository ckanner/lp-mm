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
    await page.getByLabel("操作原因", { exact: true }).fill("核对精度");
    await amount.fill("0.0000001");
    await expect(button("复核核销")).toBeDisabled();
    await amount.fill("0.000001");
    await expect(button("复核核销")).toBeEnabled();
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

for (const width of [390, 1280]) {
  test(`BNF-03 · ${width} · 手动金额与原单尾款分开，确认后只发送一次原额`, async ({ page }) => {
    const first = sample.pages[0];
    const proof = first?.sources.find((item) => item.id === "B");
    if (!first || !proof) throw new Error("缺少原单");
    const original = "700.7007007";
    const term = {
      ...first,
      incoming: { ...first.incoming, requested: original, settled: "0", open: original },
      state: "RECEIVABLE",
      outgoing: { ...first.outgoing, open: "0.01000001", requested: "0.01000001" },
      sources: [{ ...proof, amount: "701", remaining: "701", maximum: original }],
      allocations: [],
      nextCursor: "",
    };
    const sent: unknown[] = [];
    const { button, checkpoint, errors } = await openConsole(
      page,
      width,
      ["SETTLEMENT_READ", "SETTLEMENT_ALLOCATE"],
      (request, url) => {
        const path = url.pathname.slice(7);
        if (request.method() === "GET" && path === "/obligations/S-1") return { json: term };
        if (request.method() === "GET" && path === "/counterparties/client/capacity")
          return {
            json: {
              ...core.capacity,
              party: term.party,
              cashVersion: term.cashVersion,
              policyVersion: term.policyVersion,
              asOf: term.asOf,
            },
          };
        if (request.method() === "POST" && path === "/allocations") {
          sent.push(request.postDataJSON());
          return { status: 503, json: { code: "RESULT_UNKNOWN", requestId: "tail-ref" } };
        }
        return undefined;
      },
    );
    const key = (name: string | RegExp) => button(name).press("Enter");
    await key("履约核销");
    await page.getByLabel("履约单号", { exact: true }).fill("S-1");
    await key("查询履约单号");
    await key(/B.*收款/);
    await page.getByLabel("操作原因", { exact: true }).fill("按原额结清");
    const amount = page.getByLabel(/本次核销金额/);
    await amount.fill("700.7007006");
    await expect(button("复核核销")).toBeDisabled();
    await key("使用原额 700.7007007 USDT");
    await expect(amount).toHaveValue(original);
    await expect(amount).not.toBeEditable();
    await checkpoint("BG15-precise-limit");
    await key("复核核销");
    await expect(page.getByText("沿用原额", { exact: true })).toBeVisible();
    await expect(page.getByText("分配额", { exact: true }).locator("..")).toContainText(original);
    expect(sent).toEqual([]);
    await key("确认核销");
    await expect(button("查询原操作")).toBeVisible();
    expect(sent).toEqual([
      expect.objectContaining({
        journal: proof.journal,
        source: proof.id,
        obligationId: term.id,
        amount: original,
        reason: "按原额结清",
        expectedVersion: term.version,
        cashVersion: term.cashVersion,
        policyVersion: term.policyVersion,
      }),
    ]);
    expect(errors).toEqual([]);
  });
}

import { expect, test } from "@playwright/test";
import sample from "../fixtures/funding-pages.json" with { type: "json" };
import { openConsole } from "./consoleJourney";
import { widths } from "./opsJourney";

for (const width of widths) {
  test(`BG11 · ${width} · 先交付的履约单只补核实的收款，双边齐全后仍待独立复核`, async ({
    page,
  }) => {
    const first = sample.pages[0];
    const proof = first?.sources.find((row) => row.id === "B");
    if (!first || !proof) throw new Error("缺少核销依据");
    const writes: string[] = [];
    const source = { ...proof, amount: "3503.5", remaining: "3503.5", maximum: "3503.5" };
    const held = {
      ...first,
      state: "REVIEW",
      reviewReason: "EARLY_DELIVERY",
      nextCursor: "",
      incoming: { ...first.incoming, settled: "0", open: "3503.5" },
      outgoing: { ...first.outgoing, settled: "0.05", open: "0" },
      sources: [source],
      allocations: [],
    };
    const updated = (id: string) => ({
      ...held,
      version: "7",
      cashVersion: "10",
      asOf: "2026-12-12T20:44:36.000Z",
      incoming: { ...held.incoming, settled: "3503.5", open: "0" },
      sources: [{ ...source, remaining: "0", maximum: "0" }],
      allocations: [{ operationId: id, journal: "J-13", source: "B", amount: "3503.5" }],
    });
    const reason = "核对原收款凭据";
    const { button, checkpoint, errors } = await openConsole(
      page,
      width,
      ["SETTLEMENT_READ", "SETTLEMENT_ALLOCATE"],
      (request, url) => {
        const path = url.pathname.slice(7);
        if (request.method() === "GET") {
          const row = writes[0] ? updated(writes[0]) : held;
          if (path === "/obligations/S-1") return { json: row };
          if (path === "/counterparties/client/capacity")
            return {
              json: {
                party: row.party,
                policyVersion: row.policyVersion,
                cashVersion: row.cashVersion,
                asOf: row.asOf,
                mode: "CREDIT",
                asset: "USD",
                capacity: {
                  limit: "200000",
                  line: "200000",
                  used: row.reserve,
                  available: "0",
                  gap: "0",
                  daily: row.reserve,
                  status: "FROZEN",
                },
              },
            };
        }
        if (request.method() === "POST" && path === "/allocations") {
          const body = request.postDataJSON();
          const id = body.operationId;
          expect(body).toEqual({
            operationId: id,
            source: "B",
            journal: "J-CASH-6",
            obligationId: "S-1",
            amount: "3503.50",
            expectedVersion: "6",
            cashVersion: "9",
            policyVersion: "1",
            reason,
          });
          writes.push(id);
          const current = updated(id);
          return {
            json: {
              ...sample.receipt,
              operationId: id,
              revision: "13",
              audit: {
                ...sample.receipt.audit,
                actor: "finance",
                operationId: id,
                effectiveAt: current.asOf,
                version: current.version,
                oldValue: "REVIEW",
                newValue: "REVIEW",
                reason,
              },
              current: { ...current, allocationOnly: true },
            },
          };
        }
        return undefined;
      },
    );
    const key = (name: string | RegExp) => button(name).press("Enter");
    await key("履约核销");
    await page.getByLabel("履约单号", { exact: true }).fill("S-1");
    await key("查询履约单号");
    await key(/B.*收款/);
    await expect(page.getByText("2026-12-14 04:44:35.987654 Asia/Hong_Kong")).toBeVisible();
    await expect(page.getByText("收款未齐时已交付")).toBeVisible();
    await expect(page.getByText(/两侧核销完毕仍须独立复核/)).toBeVisible();
    await expect(page.getByText("尚未交付").locator("..")).toContainText("0 BTC");
    const amount = page.getByLabel("本次核销金额 · USDT");
    await page.getByLabel("操作原因").fill(reason);
    await amount.fill("3503.51");
    await expect(button("复核核销")).toBeDisabled();
    await amount.fill("3503.50");
    await key("复核核销");
    await expect(page.getByText(/仅补核销，保留占用/)).toBeVisible();
    await expect(page.getByText("收款未齐时已交付")).toHaveCount(2);
    await checkpoint("BG11-review");
    expect(writes).toEqual([]);
    await key("确认核销");
    await expect(page.getByText(/回执记载待复核.*本次核销未释放占用/)).toBeVisible();
    await expect(page.getByText("已核销 3,503.5 USDT")).toBeVisible();
    await expect(page.getByText(/待复核.*版本 7/)).toBeVisible();
    await expect(page.getByText("尚未收取").locator("..")).toContainText("0 USDT");
    await expect(page.getByText("尚未交付").locator("..")).toContainText("0 BTC");
    await expect(amount).toHaveCount(0);
    await expect(button(/^(复核核销|确认核销|解除复核|再次交付)$/)).toHaveCount(0);
    await checkpoint("BG11-still-held");
    expect(writes).toHaveLength(1);
    expect(errors).toEqual([]);
    expect(await page.evaluate(() => sessionStorage.length)).toBe(0);
  });
}

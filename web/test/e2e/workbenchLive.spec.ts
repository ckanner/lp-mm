import { AxeBuilder } from "@axe-core/playwright";
import { expect, test } from "@playwright/test";
import sample from "../fixtures/operations.json" with { type: "json" };
import { allocatedBook, business, reversed } from "../opsBusiness";
import { receipt } from "../opsReceipts";
import { widths } from "./opsJourney";

const origin = "http://127.0.0.1:4176";
for (const width of widths) {
  test(`运营核查 · ${width} px · 穿透、核查、对账、历史、分配和冲正`, async ({ page }) => {
    test.setTimeout(60000);
    await page.setViewportSize({ width, height: 900 });
    const errors: string[] = [];
    const profile = {
      role: "operator",
      organization: "ORG1",
      principal: "OP-1",
      account: "",
      authorizationVersion: "4",
      csrf: "A".repeat(43),
      expiresAt: new Date(Date.now() + 600000).toISOString(),
      grants: [...business, "OPS_CONTEXT", "JOURNAL_READ", "REGISTRY_READ"],
      tradingLead: false,
      accounts: [{ id: "CP-011", name: "远岸贸易", internal: false }],
    };
    const operations = new Map<string, string>();
    const review = "/external-orders/H-7016/review",
      cash = "/cash-events",
      batch = "/reconciliations/B-801",
      notes = `${batch}/findings/D-801-1/notes`;
    const allocation = "/allocations",
      reversal = "/reversals";
    const reason = "已核对原始凭证";
    const changes = new Map<string, [Parameters<typeof receipt>[0], Record<string, unknown>]>([
      [review, ["review", { proof: "V-418", expectedVersion: "3" }]],
      [notes, ["follow", { findingId: "D-801-1", expectedVersion: "2", proof: "EX-9" }]],
      [allocation, ["allocate", { ...sample.allocation, expectedVersion: "3", amount: "4009.00" }]],
      [reversal, ["reverse", sample.reversal]],
    ]);
    page.on("pageerror", (e) => errors.push(e.message));
    await page.route("**/*", (route) => {
      const request = route.request(),
        url = new URL(request.url()),
        headers = request.headers();
      if (url.origin !== origin || /Sample|demo/.test(url.pathname)) {
        errors.push("跨站或样例模块");
        return route.abort();
      }
      if (!["fetch", "xhr"].includes(request.resourceType())) return route.continue();
      if (headers["x-account-id"] || !url.pathname.startsWith("/ops/v1/"))
        errors.push("越权指定客户或调用平台路径");
      const path = url.pathname.slice(7);
      if (request.method() === "GET") {
        const data = new Map<string, unknown>([
          ["/session", profile],
          [
            "/context",
            { entity: "ORG1", zone: "UTC", revision: "1", asOf: "2026-12-12T12:00:00.000Z" },
          ],
          ["/risk", sample.risk],
          ["/traces/H-7016", sample.trace],
          [review, operations.has(review) ? sample.reviewed.current : sample.reviewCase],
          [cash, operations.has(reversal) ? reversed : sample.cashPage],
          ["/reconciliations", sample.batches],
          [
            batch,
            operations.has(notes)
              ? {
                  ...sample.batch,
                  cursors: [],
                  findings: sample.batch.findings.map((item) => ({
                    ...item,
                    version: "3",
                    notes: item.notes.map((note) => ({
                      ...note,
                      operationId: operations.get(notes),
                    })),
                  })),
                }
              : {
                  ...sample.batch,
                  findings: sample.batch.findings.map((row) => ({
                    ...row,
                    state: "OPEN",
                    notes: [],
                    proof: "",
                  })),
                },
          ],
          ["/obligations/S-5816", operations.has(allocation) ? allocatedBook : sample.obligation],
          ["/counterparties/CP-011/capacity", sample.capacity],
        ]);
        if (data.has(path)) return route.fulfill({ json: data.get(path) });
      }
      const change = changes.get(path);
      if (request.method() === "POST" && change) {
        const body = request.postDataJSON(),
          operationId = body.operationId;
        expect(headers["x-csrf-token"]).toBe(profile.csrf);
        expect(operationId).toMatch(/^[a-z0-9-]{36}$/);
        expect(operations.has(path)).toBe(false);
        expect([...operations.values()]).not.toContain(operationId);
        expect(body).toEqual({ ...change[1], operationId, reason });
        operations.set(path, operationId);
        return route.fulfill({ json: receipt(change[0], operationId, body.amount) });
      }
      errors.push(path);
      return route.abort();
    });
    const button = (name: string) => page.getByRole("button", { name, exact: true });
    const enter = (name: string) => button(name).press("Enter");
    const type = (label: string, value: string) =>
      page.getByRole("textbox", { name: label, exact: true }).fill(value);
    const shot = async (name: string) => {
      expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(
        true,
      );
      if (width !== 390 && width !== 1280) return;
      await page.screenshot({
        path: `artifacts/browser/live-work-${name}-${width}.png`,
        fullPage: true,
      });
      const analysis = await new AxeBuilder({ page })
        .withTags(["wcag2a", "wcag2aa", "wcag21aa", "wcag22aa"])
        .analyze();
      expect(
        analysis.violations.map((row) => [row.id, row.nodes.map((node) => node.target)]),
      ).toEqual([]);
    };
    const submit = async (title: string) => {
      const count = operations.size;
      await type("操作原因", reason);
      await enter(`复核${title}`);
      expect(operations.size).toBe(count);
      if (title === "凭据核查") {
        const confirm = page.locator(".ops-edit");
        for (const text of ["H-demo-7016", "remote-7016", "部分成交", "0.06 BTC", "V-418"])
          await expect(confirm).toContainText(text);
        await expect(page.getByRole("region", { name: "待核查成交明细" })).toBeVisible();
        await shot("review-confirm");
      }
      if (title === "冲正") {
        await expect(page.getByText("冲正借方")).toBeVisible();
        await expect(page.getByText("冲正贷方")).toBeVisible();
        await shot("reverse-review");
      }
      if (title === "核销") {
        await expect(page.getByText("核销方向")).toBeVisible();
        await expect(page.getByText("来源流水")).toBeVisible();
        await shot("allocation-review");
      }
      await enter(`确认${title}`);
      await expect(page.getByText(/已核实操作回执/)).toBeVisible();
      expect(operations.size).toBe(count + 1);
    };
    await page.goto(`${origin}/app`);
    await enter("风险监控");
    await expect(button("穿透 H-7016")).toBeVisible();
    await shot("risk");
    await enter("穿透 H-7016");
    await expect(button("核查外单 H-7016")).toBeVisible();
    await shot("trace");
    await enter("核查外单 H-7016");
    await expect(page.getByText(/外单核查快照/)).toContainText("2026-12-12 13:00:00.000 UTC");
    const pending = page.getByRole("region", { name: "待核查成交明细" });
    const history = page.getByRole("region", { name: "已确认成交明细" });
    await expect(pending.locator(".live-note")).toHaveCount(2);
    for (const text of [
      "E-418",
      "E-419",
      "69,999 USDT",
      "0.00002 BTC",
      "已入账同号",
      "尚无同号入账",
    ])
      await expect(pending).toContainText(text);
    await expect(history).toContainText("V-417");
    await expect(history).not.toContainText("E-419");
    await type("场所凭据编号", "V-418");
    await shot("review");
    await submit("凭据核查");
    await expect(page.getByText(/部分成交，余量仍在途/)).toBeVisible();
    await expect(history).toContainText("V-417");
    await expect(history).toContainText("V-418");
    await expect(pending).toHaveCount(0);
    await enter("资金登记与冲正");
    await expect(button("复核登记")).toHaveCount(0);
    await page.getByText(/登记凭证.*J-CASH-83/).click();
    await shot("cash");
    await enter("对账差异");
    await expect(page.getByText(/批次列表快照/)).toContainText("2026-12-12 13:00:00.000 UTC");
    await page.getByText(/D-801-1.*待跟进/).click();
    await type("补充凭据编号", "EX-9");
    await submit("跟进");
    await expect(page.getByText(/待新批次复验/)).toBeVisible();
    await shot("notes");
    await enter("交易能力");
    await enter("履约核销");
    await type("履约单号", "S-5816");
    await enter("查询履约单号");
    await expect(page.getByText(/履约快照/)).toContainText("2026-12-12 13:00:00.000 UTC");
    await expect(page.getByText(/客户能力快照/)).toContainText("2026-12-12 13:00:00.000 UTC");
    await type("本次核销金额 · USDT", "4010.00");
    await type("操作原因", reason);
    await expect(button("复核核销")).toBeDisabled();
    await type("本次核销金额 · USDT", "4009.00");
    await shot("allocation");
    await submit("核销");
    await expect(page.getByText(/待交付.*版本 4/)).toBeVisible();
    await enter("查看机构交易能力");
    await expect(page.getByText("额度缺口 · 暂停新增")).toBeVisible();
    await shot("capacity");
    await enter("订单穿透");
    await enter("资金登记与冲正");
    await type("核对冲回凭据编号", "COR-44");
    await submit("冲正");
    await expect(page.getByText(/原记录已冲正/)).toBeVisible();
    expect(await page.evaluate(() => [sessionStorage.length, localStorage.length])).toEqual([0, 0]);
    profile.role = "ops-reader";
    profile.authorizationVersion = "5";
    profile.grants = business.filter((grant) => grant !== "OPS_ALL_ACCOUNTS");
    await page.reload();
    await enter("资金登记与冲正");
    await expect(page.getByText(/原记录已冲正/)).toBeVisible();
    for (const name of ["外单核查", "风险监控", "对账差异", "订单穿透", "复核冲正"])
      await expect(button(name)).toHaveCount(0);
    expect([...operations.keys()]).toEqual([review, notes, allocation, reversal]);
    expect(errors).toEqual([]);
  });
}

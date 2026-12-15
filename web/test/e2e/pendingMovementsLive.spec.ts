import { expect, test } from "@playwright/test";
import type { PendingItem } from "../../packages/contracts/src/movements";
import { openConsole } from "./consoleJourney";

const recordedAt = "2021-01-03T00:00:00.000Z";
const asOf = "2021-01-03T01:00:00.123Z";
const occurredAt = "2021-01-02T23:59:57.001Z";
const party = "client.1:HK";
const exchange: PendingItem = {
  pendingId: `P-${"c".repeat(32)}`,
  party: "",
  kind: "EXCHANGE",
  recordedAt,
  legs: [
    {
      legId: "out",
      externalId: "bank",
      ledgerKey: "bank-hkd",
      channel: "HK",
      network: "",
      currency: "HKD",
      amount: "-54670.2",
      occurredAt,
    },
    {
      legId: "in",
      externalId: "bank",
      ledgerKey: "bank-usd",
      channel: "HK",
      network: "",
      currency: "USD",
      amount: "7009",
      occurredAt: "2021-01-02T23:59:59.002Z",
    },
  ],
};
const receipt: PendingItem = {
  pendingId: `P-${"b".repeat(32)}`,
  party,
  kind: "RECEIPT",
  recordedAt,
  legs: [
    {
      legId: "in",
      externalId: "venue",
      ledgerKey: "venue-usdt",
      channel: "ETHEREUM",
      network: "ETHEREUM",
      currency: "USDT",
      amount: "3503.5",
      occurredAt,
    },
  ],
};

for (const width of [390, 1280]) {
  test(`BG09/10 · ${width} px · 待核对收付按导入时间筛选，翻页失效、重试和撤权只读`, async ({
    page,
  }) => {
    const calls: Array<[string, Record<string, string>]> = [];
    const snapshot = (items: PendingItem[], nextCursor = "") => ({
      json: { asOf, nextCursor, items },
    });
    const first = snapshot([exchange], "after-c");
    const responses = [
      first,
      { status: 409, json: { code: "VERSION_CONFLICT", requestId: "read-2" } },
      { status: 503, json: { code: "UNAVAILABLE", requestId: "read-3" } },
      first,
      snapshot([receipt]),
      snapshot([receipt]),
      { status: 403, json: { code: "FORBIDDEN", requestId: "read-7" } },
    ];
    const pending = "/movements/pending";
    const { button, errors, checkpoint } = await openConsole(
      page,
      width,
      ["CASH_READ", "REGISTRY_READ", "OPS_ALL_PARTIES", "OPS_ALL_ACCOUNTS"],
      (request, url) => {
        if (request.method() !== "GET" || request.postData() !== null) return;
        const path = url.pathname.slice(7);
        calls.push([path, Object.fromEntries(url.searchParams)]);
        if (path === "/cash-events")
          return { json: { asOf, revision: "1", sources: [], journal: [], nextCursor: "" } };
        if (path === "/movements") return snapshot([]);
        if (path === pending) return responses.shift();
        return undefined;
      },
    );
    const enter = (label: string) => button(label).press("Enter");
    const article = page.getByRole("article");
    const fill = (label: string, value: string) =>
      page.getByLabel(label, { exact: true }).fill(value);
    await expect(page.getByText(/已核实收付/)).toBeVisible();
    await enter("资金业务登记");
    await expect(page.getByText("暂无符合条件的已登记业务。")).toBeVisible();
    await enter("待核对");
    await expect(article).toContainText(exchange.pendingId);
    await expect(article).toContainText("导入于 2021-01-03 08:00:00.000 Asia/Hong_Kong");
    await expect(article).toContainText("转出 -54,670.2 HKD");
    await expect(article).toContainText("转入 7,009 USD");
    await expect(article).toContainText("发生于 2021-01-03 07:59:57.001 Asia/Hong_Kong");
    await expect(article).toContainText("发生于 2021-01-03 07:59:59.002 Asia/Hong_Kong");
    await expect(button("新增登记")).toHaveCount(0);
    const find = "在本页查核对号";
    await fill(find, exchange.pendingId.slice(0, -1));
    await expect(article).toHaveCount(0);
    await expect(page.getByText(/请输入完整核对号/)).toBeVisible();
    await fill(find, receipt.pendingId);
    await expect(article).toHaveCount(0);
    await expect(page.getByText(/本页没有匹配项/)).toBeVisible();
    await fill(find, exchange.pendingId);
    await expect(page.getByText(/本页匹配 1 组/)).toBeVisible();
    await expect(article).toContainText("转出 -54,670.2 HKD");
    await expect(article).toContainText("转入 7,009 USD");
    await checkpoint("pending-payments");
    await enter("显示本页全部");
    await expect(page.getByLabel(find)).toHaveValue("");

    await enter("下一页");
    await expect(page.getByRole("alert")).toContainText("待核对记录已变化");
    await expect(article).toHaveCount(0);
    await expect(button("下一页")).toHaveCount(0);
    await enter("重读首页");
    await expect(page.getByRole("alert")).toContainText("未取得可核实");
    await expect(article).toHaveCount(0);
    await enter("重新查询");
    await expect(article).toContainText(exchange.pendingId);
    await fill(find, exchange.pendingId);
    await enter("下一页");
    await expect(article).toContainText(receipt.pendingId);
    await expect(page.getByLabel(find)).toHaveValue("");
    await expect(button("下一页")).toBeDisabled();
    await expect(page.getByText(/本页 1 组/)).toBeVisible();
    await fill("客户编号", party);
    await expect(article).toHaveCount(0);
    await page.getByLabel("资金类型").selectOption("RECEIPT");
    await fill("资金币种", "USDT");
    await fill("导入起时（含）", "2021-01-03T08:00");
    await fill("导入止时（不含）", "2021-01-03T08:00");
    await expect(button("查询待核对")).toBeDisabled();
    await fill("导入止时（不含）", "2021-01-03T08:01");
    await enter("查询待核对");
    await expect(article).toContainText(party);
    await expect(article).toContainText("转入 3,503.5 USDT");
    await expect(article).toContainText("链上 · ETHEREUM");
    await expect(article).toContainText("我方账户 venue · 账本 venue-usdt");
    await expect(button("上一页")).toHaveCount(0);
    await expect(page.getByRole("main")).not.toContainText(exchange.pendingId);
    await enter("查询待核对");
    await expect(page.getByText("会话或授权已失效，请重新登录。")).toBeVisible();
    await expect(article).toHaveCount(0);
    await expect(page.locator("body")).not.toContainText(receipt.pendingId);
    const base = { limit: "50" };
    const next = { ...base, cursor: "after-c" };
    const filtered = {
      ...base,
      party,
      kind: "RECEIPT",
      currency: "USDT",
      from: recordedAt,
      until: "2021-01-03T00:01:00.000Z",
    };
    expect(calls).toEqual([
      ["/cash-events", { limit: "30" }],
      ["/movements", base],
      ...[base, next, base, base, next, filtered, filtered].map((params) => [pending, params]),
    ]);
    expect(errors).toEqual([]);
  });
}

import { randomUUID } from "node:crypto";
import { readFile } from "node:fs/promises";
import { expect, type Page, test } from "@playwright/test";
import { button, forbidden, journey, press, response, select, text, wrap } from "./browser";
import type { Fixture } from "./fixture";

export type Receipt = {
  orderId: string;
  clientOrderId: string;
  fillId: string;
  quoteId: string;
  pair: string;
  side: string;
  quantity: string;
  price: string;
  amount: string;
  filledAt: string;
};
export const columns = [
  "orderId",
  "clientOrderId",
  "fillId",
  "quoteId",
  "pair",
  "side",
  "quantity",
  "price",
  "amount",
  "filledAt",
] as const;
export const secrets = /成本|点差|内部账户|评级|对冲|模拟|持仓|保证金|交易场所/;

export async function customer(page: Page, fixture: Fixture): Promise<Receipt> {
  let receipt: Receipt | undefined;
  await journey(page, fixture, "customer", async (count) => {
    const { pair, party, quantity } = fixture;
    await test.step("客户窄屏询价、键盘提交一次", async () => {
      await select(page, "交易币对", pair);
      await wrap(page, 390);
      await text(page, "询价数量（选填）", quantity);
      const quotation = await response(page, "/v1/quotes", "POST", () => press(page, "获取报价"));
      const quote = await quotation.json();
      expect(await quotation.request().headerValue("x-account-id")).toBe(party);
      expect(quote.pair).toBe(pair);
      expect(quote.side).toBe("BUY");
      expect(quote.levels[0].price).toMatch(/^70070(?:\.0+)?$/);
      await expect(button(page, "确认买入 BTC")).toBeEnabled();
      await expect(page.locator("main")).not.toContainText(secrets);
      expect(count("/orders")).toBe(0);
      const responseOrder = await response(page, "/v1/orders", "POST", () =>
        press(page, "确认买入 BTC"),
      );
      const row: Receipt = await responseOrder.json();
      expect(await responseOrder.request().headerValue("x-account-id")).toBe(party);
      expect(responseOrder.request().postDataJSON()).toEqual({
        clientOrderId: row.clientOrderId,
        quoteId: quote.quoteId,
        quantity,
        seenPrice: quote.levels[0].price,
      });
      expect(Object.keys(row).sort()).toEqual(
        [...columns, "usedQuantity", "remainingQuantity", "remainingLevels", "revision"].sort(),
      );
      expect(row.quoteId).toBe(quote.quoteId);
      expect(row.pair).toBe(pair);
      expect(row.side).toBe("BUY");
      expect(row.quantity).toMatch(/^0\.050*$/);
      expect(row.amount).toMatch(/^3503\.50*$/);
      expect(row.price).toMatch(/^70070(?:\.0+)?$/);
      await expect(page.getByRole("heading", { name: "成交回执" })).toBeVisible();
      await expect(page.getByText(row.orderId, { exact: true })).toBeVisible();
      await expect(page.locator("main")).not.toContainText(secrets);
      await wrap(page, 390);
      receipt = row;
    });
    const row = receipt;
    if (!row) throw new Error("缺少客户回执");
    await test.step("按原客户订单号查证并复核他账户拒绝", async () => {
      await press(page, "成交记录");
      await expect(button(page, row.orderId)).toBeVisible();
      await text(page, "客户订单号", row.clientOrderId);
      const found = await response(
        page,
        `/v1/orders/by-client-id/${row.clientOrderId}`,
        "GET",
        () => press(page, "查询原单"),
      );
      expect(await found.json()).toEqual(row);
      await expect(page.getByRole("region", { name: "订单详情" })).toContainText(row.fillId);
      expect(count("/orders")).toBe(1);
      await forbidden(page, "platform", `/orders/${row.orderId}`, null, fixture.internalAccount);
    });
  });
  if (!receipt) throw new Error("客户流程缺少成交回执");
  return receipt;
}

export async function confirmation(page: Page, row: Receipt) {
  const [file] = await Promise.all([
    page.waitForEvent("download"),
    response(page, `/v1/orders/${row.orderId}/confirmation`, "GET", () =>
      press(page, /下载确认单/),
    ),
  ]);
  try {
    expect(file.suggestedFilename()).toBe(`confirmation-${row.orderId}.csv`);
    const report = (await readFile(await file.path(), "utf8"))
      .replace(/^\uFEFF/, "")
      .trimEnd()
      .split(/\r?\n/);
    expect(report).toEqual([columns.join(","), columns.map((key) => row[key]).join(",")]);
  } finally {
    await file.delete();
  }
}

export async function reader(page: Page, fixture: Fixture, row: Receipt) {
  await journey(page, fixture, "platform-reader", async (count) => {
    await test.step("本机构只读复核同一成交与确认单白名单", async () => {
      await expect(button(page, "深度下单")).toHaveCount(0);
      const found = await response(page, `/v1/orders/${row.orderId}`, "GET", () =>
        press(page, row.orderId),
      );
      expect(await found.json()).toEqual(row);
      await expect(page.locator("main")).not.toContainText(secrets);
      await confirmation(page, row);
      expect(count("/orders")).toBe(0);
    });
    await test.step("只读账号直接访问提交、改价与停发接口均被拒绝", async () => {
      const { party } = fixture;
      await forbidden(
        page,
        "platform",
        "/orders",
        {
          clientOrderId: row.clientOrderId,
          quoteId: row.quoteId,
          quantity: row.quantity,
          seenPrice: row.price,
        },
        party,
      );
      await forbidden(
        page,
        "platform",
        "/trader/quotes/manual",
        {
          targetId: party,
          quoteId: row.quoteId,
          quantity: row.quantity,
          price: row.price,
          reason: "只读拒绝验证",
        },
        party,
      );
      await forbidden(page, "platform", "/trader/halt", { commandId: randomUUID() });
      await press(page, "筛选");
      await expect(button(page, row.orderId)).toHaveCount(1);
    });
  });
}

export async function dealer(page: Page, fixture: Fixture) {
  await journey(page, fixture, "dealer", async (count) => {
    await test.step("代客点档只改草稿，切换内部主体后旧价作废", async () => {
      await expect(page.getByText("对冲运行中")).toBeVisible();
      await select(page, "交易主体", fixture.party);
      await select(page, "交易币对", fixture.pair);
      const ask = button(page, /卖 1，填入买入/);
      await ask.press("Enter");
      expect(count("/quotes")).toBe(0);
      expect(count("/orders")).toBe(0);
      await text(page, "参考数量 BTC", fixture.quantity);
      const exact = await response(page, "/v1/trader/ladder", "GET", () =>
        press(page, "刷新参考盘"),
      );
      expect(new URL(exact.url()).searchParams.get("quantity")).toBe(fixture.quantity);
      await expect(page.getByRole("textbox", { name: "买入数量", exact: true })).toHaveValue(
        fixture.quantity,
      );
      expect(count("/quotes")).toBe(0);
      expect(count("/orders")).toBe(0);
      const quote = await response(page, "/v1/quotes", "POST", () => press(page, "生成客户报价"));
      expect(await quote.request().headerValue("x-account-id")).toEqual(fixture.party);
      await expect(button(page, "确认买入 BTC")).toBeEnabled();
      const ladder = await response(page, "/v1/trader/ladder", "GET", () =>
        select(page, "交易主体", fixture.internalAccount),
      );
      expect(await ladder.request().headerValue("x-account-id")).toEqual(fixture.internalAccount);
      await expect(button(page, "生成内部报价")).toBeDisabled();
      await expect(button(page, "确认买入 BTC")).toHaveCount(0);
      await expect(button(page, "手工改价")).toHaveCount(0);
      expect(count("/quotes")).toBe(1);
      expect(count("/orders")).toBe(0);
    });
    await test.step("交易员全局持仓按真实风险快照展示", async () => {
      const reply = await response(page, "/v1/trader/positions", "GET", () =>
        press(page, "持仓与敞口"),
      );
      const risk = await reply.json();
      expect(await reply.request().headerValue("x-account-id")).toBeNull();
      expect(risk.positions.some((item: { pair: string }) => item.pair === fixture.pair)).toBe(
        true,
      );
      await expect(page.locator("main")).toContainText(fixture.pair);
      await wrap(page, 390);
    });
    await test.step("一次停发指令，按原指令核查同一范围和状态", async () => {
      const reply = await response(page, "/v1/trader/halt", "POST", () =>
        press(page, "一键停止新对冲"),
      );
      const { commandId } = reply.request().postDataJSON();
      const initial = await reply.json();
      expect(initial.commandId).toBe(commandId);
      expect(initial.scope).toBe("ALL");
      expect(initial.phase).not.toBe("RUNNING");
      const check = await page.evaluate(async (id) => {
        const session = await fetch("/v1/session", {
          mode: "same-origin",
          cache: "no-store",
          redirect: "error",
        });
        if (!session.ok) return null;
        const { csrf } = await session.json();
        const response = await fetch(`/v1/trader/halt/${id}`, {
          headers: { "X-CSRF-Token": csrf },
          cache: "no-store",
          mode: "same-origin",
          redirect: "error",
        });
        return response.ok ? response.json() : null;
      }, commandId);
      expect(check.commandId).toBe(commandId);
      expect(check.required).toEqual(initial.required);
      expect(["RECEIVED", "STOPPING", "STOPPED"]).toContain(check.phase);
      const control = await page.evaluate(async () => {
        const session = await fetch("/v1/session", {
          mode: "same-origin",
          cache: "no-store",
          redirect: "error",
        });
        if (!session.ok) return null;
        const { csrf } = await session.json();
        const result = await fetch("/v1/trader/control", {
          headers: { "X-CSRF-Token": csrf },
          mode: "same-origin",
          redirect: "error",
          cache: "no-store",
        });
        return result.ok ? result.json() : null;
      });
      await page.reload();
      expect(control.commandId).toBe(commandId);
      expect(control.phase).not.toBe("RUNNING");
      await expect(page.getByText("暂停新报价与提交")).toBeVisible();
      expect(count("/trader/halt")).toBe(1);
    });
  });
}

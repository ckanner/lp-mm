import { expect, type Page, test } from "@playwright/test";
import type { Order, Quote, Receipt } from "../../packages/contracts/src/trading";
import { button, journey, origins, press, response, select, text } from "./browser";
import { pending, post, receipt } from "./customer";
import { type Fixture, loadFixture } from "./fixture";
import { expectedDaily } from "./limitDay";
import { facts, linked, record, submit, terms } from "./operations";
import { columns, secrets } from "./platform";

const quick = "按档买入 0.05 BTC，单价 70070 USDT";
const level = { quantity: "0.05", price: "70070" };

async function publicScreen(page: Page) {
  const main = page.locator("main");
  await expect(main).not.toContainText(secrets);
  await expect(main).not.toContainText(/alpha|授信|可用额度|内部额度|5,?000 USD|1,?496\.5/i);
  await pending(page, null);
  expect(await page.evaluate(() => localStorage.length + sessionStorage.length)).toBe(0);
}

async function quote(page: Page, fixture: Fixture): Promise<Quote> {
  await select(page, "交易币对", fixture.pair);
  await text(page, "询价数量（选填）", fixture.quantity);
  const wire = await response(page, "/v1/quotes", "POST", () => press(page, "获取报价"));
  expect(await wire.request().headerValue("x-account-id")).toBe(fixture.party);
  const result: Quote = await wire.json();
  expect(result).toEqual({
    quoteId: expect.stringMatching(/^Q[1-9]\d*$/),
    pair: fixture.pair,
    side: "BUY",
    revision: "1",
    usedQuantity: "0",
    maxQuantity: "0.05",
    remainingQuantity: "0.05",
    levels: [level],
    expiresAt: expect.any(String),
    serverTime: expect.any(String),
  });
  await expect(button(page, quick)).toBeEnabled();
  await publicScreen(page);
  return result;
}

async function fill(page: Page, q: Quote, retry?: Order): Promise<Receipt> {
  const wire = await response(page, "/v1/orders", "POST", () => press(page, quick));
  const row: Receipt = await wire.json();
  expect(await wire.request().headerValue("x-account-id")).toBe("client");
  expect(wire.request().postDataJSON()).toEqual({
    clientOrderId: retry?.clientOrderId ?? row.clientOrderId,
    quoteId: q.quoteId,
    quantity: level.quantity,
    seenPrice: level.price,
  });
  expect(Object.keys(row).sort()).toEqual(
    [...columns, "usedQuantity", "remainingQuantity", "remainingLevels", "revision"].sort(),
  );
  expect(row).toMatchObject({
    clientOrderId: retry?.clientOrderId ?? expect.stringMatching(/^[a-z0-9-]{36}$/),
    quoteId: q.quoteId,
    pair: q.pair,
    side: q.side,
    ...level,
    amount: "3503.5",
    usedQuantity: "0.05",
    remainingQuantity: "0",
    revision: "2",
    remainingLevels: [],
  });
  await receipt(page, row);
  await expect(button(page, "再次成交")).toHaveCount(0);
  await publicScreen(page);
  return row;
}

async function settle(
  page: Page,
  fixture: Fixture,
  order: Receipt,
  count: (path: string) => number,
) {
  const party = fixture.party;
  const report = await linked(page, order.orderId);
  expect(report).toMatchObject({ quoteId: order.quoteId, party, amount: order.amount });
  const id = report.obligationId;
  const read = (action: () => Promise<unknown>) => terms(page, id, party, action);
  const initial = await read(() => press(page, `查看履约 ${id}`));
  expect(initial.row).toMatchObject({ state: "RECEIVABLE", reserve: "3503.5" });
  expect(initial.cap).toMatchObject({
    mode: "CREDIT",
    asset: "USD",
    capacity: {
      used: "3503.5",
      daily: expectedDaily(order.filledAt, initial.cap.asOf),
      limit: "5000",
      available: "1496.5",
    },
  });
  await response(page, "/ops/v1/movements", "GET", () => press(page, "资金业务登记"));
  const journals = new Map<string, string>();
  for (const item of facts) journals.set(item.id, (await record(page, party, item, "suspense")).id);
  await press(page, "履约核销");
  await text(page, "履约单号", id);
  let current = await read(() => press(page, "查询履约单号"));
  expect(current.cap.capacity).toMatchObject({
    used: "3503.5",
    daily: expectedDaily(order.filledAt, current.cap.asOf),
  });
  for (const item of facts) {
    await press(page, new RegExp(item.id));
    await text(page, `本次核销金额 · ${item.asset}`, item.amount);
    const previous = current.row;
    current = await read(async () => {
      const { input } = await submit(page, "/allocations", "核销", "核对客户旧单实际收付");
      expect(input).toMatchObject({
        obligationId: id,
        expectedVersion: previous.version,
        source: item.id,
        journal: journals.get(item.id),
        amount: item.amount,
      });
    });
    const complete = item.id === "delivery";
    expect(current.row).toMatchObject({
      state: complete ? "CLOSED" : "DELIVERY",
      usageId: initial.row.usageId,
      incoming: { asset: "USDT", settled: "3503.5", open: "0" },
      outgoing: { asset: "BTC", open: complete ? "0" : "0.05" },
    });
    expect(current.cap.capacity).toMatchObject({
      limit: "5000",
      used: complete ? "0" : "3503.5",
      daily: expectedDaily(order.filledAt, current.cap.asOf),
      available: complete ? "5000" : "1496.5",
    });
  }
  expect(count("/movements")).toBe(2);
  expect(count("/allocations")).toBe(2);
}

test("客户限额拒绝与原号重试", async ({ page, browser }) => {
  const fixture = loadFixture();
  await journey(page, fixture, "customer", async (count) => {
    let stale: Quote, first: Receipt, refused: Order, second: Receipt;
    let peer: Page;
    let peerOrders = 0;
    let peerClean = true;
    await test.step("同一客户两张有效报价，另一标签页先占用", async () => {
      stale = await quote(page, fixture);
      peer = await page.context().newPage();
      peer.on("pageerror", () => {
        peerClean = false;
      });
      peer.on("request", (r) => {
        const url = new URL(r.url());
        if (url.origin !== origins.platform || /demo|Sample/.test(url.pathname)) peerClean = false;
        if (r.method() === "POST" && new URL(r.url()).pathname === "/v1/orders") peerOrders++;
      });
      await peer.goto(`${origins.platform}/app`);
      await expect(peer.locator(".access-header")).toContainText(/buyer\s*·\s*客户交易/);
      const other = await quote(peer, fixture);
      expect(other.quoteId).not.toBe(stale.quoteId);
      first = await fill(peer, other);
      expect(peerOrders).toBe(1);
      await page.bringToFront();
      await expect(button(page, quick)).toBeEnabled();
      await expect(page.locator(".quote-line")).toContainText(stale.quoteId);
      await expect(page.locator("main")).not.toContainText(first.clientOrderId);
      await publicScreen(page);
      expect(count("/orders")).toBe(0);
    });
    await test.step("按档一次收到限额拒绝，不泄露内部额度或遗留待查", async () => {
      const denial = await response(page, "/v1/orders", "POST", () => press(page, quick), 422);
      expect(await denial.request().headerValue("x-account-id")).toBe(fixture.party);
      refused = denial.request().postDataJSON();
      expect(refused).toEqual({
        clientOrderId: expect.stringMatching(/^[a-z0-9-]{36}$/),
        quoteId: stale.quoteId,
        quantity: "0.05",
        seenPrice: "70070",
      });
      expect(refused.clientOrderId).not.toBe(first.clientOrderId);
      const requestId = await denial.headerValue("x-request-id");
      expect(requestId).toBeTruthy();
      expect(await denial.json()).toEqual({ code: "LIMIT_EXCEEDED", requestId });
      await expect(page.getByRole("heading", { name: "本次未成交" })).toBeVisible();
      await expect(page.getByText("本次交易超出限额，请调整数量。")).toBeVisible();
      await expect(page.locator(".trade-panel.result")).toContainText(stale.quoteId);
      await expect(button(page, "查询原单")).toHaveCount(0);
      await expect(button(page, quick)).toHaveCount(0);
      await publicScreen(page);
      expect(count("/orders")).toBe(1);
      await peer.bringToFront();
      await receipt(peer, first);
      await publicScreen(peer);
      expect(peerOrders).toBe(1);
      await peer.close();
      expect(peerClean).toBe(true);
    });
    const finance = await browser.newPage();
    try {
      await journey(finance, fixture, "operator", async (writes) => {
        await test.step("独立运营核销旧单，仅双边结清释放占用", async () => {
          await settle(finance, fixture, first, writes);
        });
      });
    } finally {
      await finance.close();
    }
    await test.step("客户手动换报价，明确再确认时复用拒绝号成交", async () => {
      await page.bringToFront();
      await expect(button(page, "重新询价")).toBeVisible();
      await publicScreen(page);
      expect(count("/orders")).toBe(1);
      expect(count("/quotes")).toBe(1);
      await press(page, "重新询价");
      const fresh = await quote(page, fixture);
      expect(new Set([first.quoteId, stale.quoteId, fresh.quoteId]).size).toBe(3);
      expect(count("/orders")).toBe(1);
      second = await fill(page, fresh, refused);
      expect(second.orderId).not.toBe(first.orderId);
      expect(second.fillId).not.toBe(first.fillId);
      expect(count("/orders")).toBe(2);
    });
    await test.step("成功后改回旧报价重放，仍返回新报价的唯一回执", async () => {
      expect(await post(page, refused, 200)).toEqual(second);
      await receipt(page, second);
      await publicScreen(page);
      expect(count("/orders")).toBe(3);
      expect(count("/quotes")).toBe(2);
      expect(count("/session/login")).toBe(1);
    });
  });
});

import { randomUUID } from "node:crypto";
import { expect, type Page, test } from "@playwright/test";
import { button, forbidden, journey, press, response, select, text, wrap } from "./browser";
import { loadFixture } from "./fixture";
import { columns, confirmation, type Receipt, secrets } from "./platform";

// Only public references cross browser contexts. Every actor signs in independently.
test.describe.configure({ mode: "serial" });
let order: Receipt;
let parent: string;
let customerQuote: string;

function publicQuote(quote: unknown, price: string, quoteId?: string) {
  const full = price === "70070" || price === "70140";
  const more = full
    ? ["0.1", "0.2"].map((quantity) => ({
        quantity,
        price: expect.stringMatching(/^\d+(?:\.\d{1,2})?$/),
      }))
    : [];
  const maximum = full ? "0.2" : "0.05";
  expect(quote).toEqual({
    quoteId: quoteId ?? expect.stringMatching(/^[A-Za-z0-9_-]+$/),
    pair: "BTC/USDT",
    side: "BUY",
    revision: "1",
    usedQuantity: "0",
    maxQuantity: maximum,
    remainingQuantity: maximum,
    levels: [{ quantity: "0.05", price }, ...more],
    expiresAt: expect.any(String),
    serverTime: expect.any(String),
  });
}

async function revisit(page: Page, account: string, quoteId: string, price: string) {
  const stored = await page.evaluate(
    async ({ account, quoteId }) => {
      const active = await fetch("/v1/session", {
        mode: "same-origin",
        redirect: "error",
        cache: "no-store",
      });
      if (!active.ok) return false;
      const { csrf } = await active.json();
      const reply = await fetch(`/v1/quotes/${encodeURIComponent(quoteId)}`, {
        mode: "same-origin",
        redirect: "error",
        cache: "no-store",
        headers: { Accept: "application/json", "X-Account-ID": account, "X-CSRF-Token": csrf },
      });
      if (!reply.ok || reply.headers.get("cache-control") !== "no-store") return false;
      return reply.json();
    },
    { account, quoteId },
  );
  publicQuote(stored, price, quoteId);
}

async function publicStorage(page: Page) {
  const empty = await page.evaluate(
    async () =>
      localStorage.length === 0 &&
      sessionStorage.length === 0 &&
      (await caches.keys()).length === 0 &&
      (await indexedDB.databases()).length === 0,
  );
  expect(empty).toBe(true);
}

async function internalTicket(page: Page) {
  await expect(button(page, "确认买入 BTC")).toBeEnabled();
  await expect(page.locator(".ticket-lines")).toContainText("70,035 USDT");
  await expect(page.locator(".ticket-total")).toContainText("3,501.75 USDT");
}

const reason = "委托优惠";

test("代客改价", async ({ page }) => {
  const fixture = loadFixture();
  const { party, pair, quantity, internalAccount } = fixture;
  await journey(page, fixture, "dealer", async (count) => {
    let derivedId = "";
    await test.step("客户原档拒绝低于成本和超偏离，合法派生仍未成交", async () => {
      await expect(page.getByText("对冲运行中")).toBeVisible();
      await select(page, "交易主体", party);
      await select(page, "交易币对", pair);
      await expect(button(page, /卖 2，填入买入 0\.1/)).toBeEnabled();
      const initial = await response(page, "/v1/trader/ladder", "GET", () =>
        press(page, "刷新参考盘"),
      );
      expect(await initial.request().headerValue("x-account-id")).toBe(party);
      expect((await initial.json()).buy.map((row: { quantity: string }) => row.quantity)).toEqual([
        quantity,
        "0.1",
        "0.2",
      ]);
      await press(page, /卖 1，填入买入/);
      const source = await response(page, "/v1/quotes", "POST", () => press(page, "生成客户报价"));
      expect(await source.request().headerValue("x-account-id")).toBe(party);
      expect(source.request().postDataJSON()).toEqual({ pair, side: "BUY", quantity });
      const quote = await source.json();
      publicQuote(quote, "70070");
      parent = quote.quoteId;
      await press(page, "手工改价");
      await text(page, "改价原因", reason);
      const priceBox = page.getByLabel(/拟改后单价/);
      for (const [price, warning] of [
        ["69999.99", "拟改价优于成本，不能生成。"],
        ["70300", "偏离超过授权范围。"],
      ] as const) {
        await priceBox.fill(price);
        await expect(page.getByText(warning, { exact: true })).toBeVisible();
        await expect(button(page, "生成单档手工报价")).toBeDisabled();
        await forbidden(
          page,
          "platform",
          "/trader/quotes/manual",
          { targetId: party, quoteId: parent, quantity, price, reason },
          party,
          422,
        );
      }
      await priceBox.fill("70050");
      const manual = await response(page, "/v1/trader/quotes/manual", "POST", () =>
        press(page, "生成单档手工报价"),
      );
      expect(await manual.request().headerValue("x-account-id")).toBe(party);
      expect(manual.request().postDataJSON()).toEqual({
        targetId: party,
        quoteId: parent,
        quantity,
        price: "70050",
        reason,
      });
      const derived = await manual.json();
      expect(derived.quoteId).not.toBe(parent);
      publicQuote(derived, "70050");
      expect(count("/orders")).toBe(0);
      await expect(button(page, "确认买入 BTC")).toBeEnabled();
      derivedId = derived.quoteId;
      await expect(page.getByText(/原单价 70070 调整/)).toContainText(reason);
    });
    await test.step("已提交的代客回执迟于切换主体和内部询价", async () => {
      let received = false;
      page.on("response", (reply) => {
        if (new URL(reply.url()).pathname === "/v1/orders" && reply.request().method() === "POST")
          received = true;
      });
      const result = await response(page, "/v1/orders", "POST", async () => {
        await press(page, "确认买入 BTC");
        await expect(page.getByRole("heading", { name: "提交中", exact: true })).toBeVisible();
        const ladder = await response(page, "/v1/trader/ladder", "GET", () =>
          select(page, "交易主体", internalAccount),
        );
        expect(await ladder.request().headerValue("x-account-id")).toBe(internalAccount);
        expect((await ladder.json()).buy.map((row: { quantity: string }) => row.quantity)).toEqual([
          quantity,
        ]);
        await expect(button(page, "生成内部报价")).toBeDisabled();
        await expect(button(page, /卖 2，填入买入/)).toHaveCount(0);
        await expect(button(page, "查询原单")).toHaveCount(0);
        await press(page, /卖 1，填入买入/);
        expect(received).toBe(false);
        const internal = await response(page, "/v1/quotes", "POST", () =>
          press(page, "生成内部报价"),
        );
        expect(await internal.request().headerValue("x-account-id")).toBe(internalAccount);
        const house = await internal.json();
        expect([parent, derivedId]).not.toContain(house.quoteId);
        publicQuote(house, "70035");
        await internalTicket(page);
        expect(received).toBe(false);
        await revisit(page, internalAccount, house.quoteId, "70035");
      });
      expect(received).toBe(true);
      order = await result.json();
      expect(await result.request().headerValue("x-account-id")).toBe(party);
      expect(result.request().postDataJSON()).toEqual({
        clientOrderId: order.clientOrderId,
        quoteId: derivedId,
        quantity,
        seenPrice: "70050",
      });
      expect(order).toMatchObject({
        quoteId: derivedId,
        pair,
        quantity,
        side: "BUY",
        price: "70050",
        amount: "3502.5",
        usedQuantity: quantity,
        remainingQuantity: "0",
        remainingLevels: [],
        revision: "2",
      });
      expect(Object.keys(order).sort()).toEqual(
        [...columns, "usedQuantity", "remainingQuantity", "remainingLevels", "revision"].sort(),
      );
      await internalTicket(page);
      await expect(button(page, "手工改价")).toHaveCount(0);
      await expect(page.getByText(order.orderId, { exact: true })).toHaveCount(0);
      await expect(page.getByText("交易员改价记录")).toHaveCount(0);
      await expect(page.locator("main")).not.toContainText(reason);
      const history = await response(page, "/v1/orders", "GET", () => press(page, "成交记录"));
      expect(await history.request().headerValue("x-account-id")).toBe(internalAccount);
      expect(await history.json()).toEqual({ items: [], nextCursor: "" });
    });
    await test.step("切回客户仅按原号查回，收据不重记", async () => {
      await select(page, "交易主体", party);
      await expect(page.getByRole("heading", { name: "成交结果待核实" })).toBeVisible();
      await expect(page.getByText(order.clientOrderId, { exact: true })).toBeVisible();
      const found = await response(
        page,
        `/v1/orders/by-client-id/${order.clientOrderId}`,
        "GET",
        () => press(page, "查询原单"),
      );
      expect(await found.request().headerValue("x-account-id")).toBe(party);
      expect(await found.json()).toEqual(order);
      await expect(page.getByRole("heading", { name: "已成交", exact: true })).toBeVisible();
      await expect(page.getByText(order.orderId, { exact: true })).toBeVisible();
      await expect(page.getByText(/已找回原单/)).toBeVisible();
      expect(count("/quotes")).toBe(2);
      expect(count("/trader/quotes/manual")).toBe(3);
      expect(count("/orders")).toBe(1);
    });
  });
});

test("客户回看", async ({ page }) => {
  const fixture = loadFixture();
  await journey(page, fixture, "customer", async (count) => {
    await test.step("同渠道普通报价归本人，改价不改变下次客户价格", async () => {
      await select(page, "交易币对", fixture.pair);
      await text(page, "询价数量（选填）", fixture.quantity);
      const source = await response(page, "/v1/quotes", "POST", () => press(page, "获取报价"));
      expect(await source.request().headerValue("x-account-id")).toBe(fixture.party);
      const ordinary = await source.json();
      publicQuote(ordinary, "70070");
      customerQuote = ordinary.quoteId;
      expect([parent, order.quoteId]).not.toContain(customerQuote);
      await revisit(page, fixture.party, customerQuote, "70070");
    });
    await test.step("客户查本人代客单，列表、原号、详情与确认单同价", async () => {
      const list = await response(page, "/v1/orders", "GET", () => press(page, "成交记录"));
      expect(await list.request().headerValue("x-account-id")).toBe(fixture.party);
      expect(await list.json()).toEqual({ items: [order], nextCursor: "" });
      const detail = await response(page, `/v1/orders/${order.orderId}`, "GET", () =>
        press(page, order.orderId),
      );
      expect(await detail.json()).toEqual(order);
      await text(page, "客户订单号", order.clientOrderId);
      const byId = await response(
        page,
        `/v1/orders/by-client-id/${order.clientOrderId}`,
        "GET",
        () => press(page, "查询原单"),
      );
      expect(await byId.json()).toEqual(order);
      await expect(page.getByRole("region", { name: "订单详情" })).toContainText(order.fillId);
      await expect(page.locator("main")).not.toContainText(secrets);
      await expect(page.locator("main")).not.toContainText(reason);
      await confirmation(page, order);
      await publicStorage(page);
      expect(count("/orders")).toBe(0);
      await wrap(page, 390);
    });
    await test.step("客户不能自行使用交易员派生报价", async () => {
      await forbidden(page, "platform", `/quotes/${order.quoteId}`, null, fixture.party, 404);
      await forbidden(
        page,
        "platform",
        "/orders",
        {
          clientOrderId: randomUUID(),
          quoteId: order.quoteId,
          quantity: order.quantity,
          seenPrice: order.price,
        },
        fixture.party,
        404,
      );
      expect(count("/orders")).toBe(1);
    });
  });
});

test("改价审计", async ({ page }) => {
  const fixture = loadFixture();
  await journey(page, fixture, "ops-reader", async () => {
    await test.step("只读运营按改价人筛选，核对原报价号和派生报价号", async () => {
      await press(page, "操作记录");
      const path = "/ops/v1/audit-log";
      await response(page, path, "GET", () => press(page, "改价与拒绝记录"));
      const actor = fixture.users.dealer.username;
      await page.getByLabel("交易事件码", { exact: true }).fill("QUOTE_ADJUSTED");
      const query = async (user: string) => {
        await page.getByLabel("操作者", { exact: true }).fill(user);
        const result = await response(page, path, "GET", () => press(page, "查询记录"));
        expect(Object.fromEntries(new URL(result.url()).searchParams)).toEqual({
          scope: "trading",
          actor: user,
          action: "QUOTE_ADJUSTED",
          limit: "50",
        });
        return (await result.json()).items;
      };
      expect(await query(fixture.users.customer.username)).toEqual([]);
      const items = await query(actor);
      expect(items).toHaveLength(1);
      expect(items[0]).toMatchObject({
        actor,
        kind: "QUOTE_ADJUSTED",
        result: "SUCCESS",
        resourceId: order.quoteId,
        reason,
        trade: {
          party: fixture.party,
          subject: fixture.party,
          channel: "TRADER",
          adjustment: {
            parentId: parent,
            quantity: order.quantity,
            pair: order.pair,
            side: order.side,
            priorPrice: "70070",
            price: order.price,
          },
        },
      });
      const region = page.getByRole("region", { name: "历史记录" });
      await expect(region.getByText("已派生报价", { exact: true })).toBeVisible();
      await region.locator("summary").press("Enter");
      for (const item of [parent, order.quoteId, "70070", "70050", reason])
        await expect(region.getByText(item, { exact: true })).toBeVisible();
      await expect(region.getByText(/是否成交请核对原单/)).toBeVisible();
    });
  });
});

test("客户隔离", async ({ page }) => {
  const fixture = loadFixture("second");
  const { party, pair, quantity } = fixture;
  await journey(page, fixture, "customer", async (count) => {
    await test.step("另一客户有独立报价及有效登录，订单列表没有代客单", async () => {
      await select(page, "交易币对", pair);
      await text(page, "询价数量（选填）", quantity);
      const quote = await response(page, "/v1/quotes", "POST", () => press(page, "获取报价"));
      expect(await quote.request().headerValue("x-account-id")).toBe(party);
      const own = await quote.json();
      publicQuote(own, "70140");
      expect([parent, order.quoteId, customerQuote]).not.toContain(own.quoteId);
      await revisit(page, party, own.quoteId, "70140");
      await expect(button(page, "确认买入 BTC")).toBeEnabled();
      const list = await response(page, "/v1/orders", "GET", () => press(page, "成交记录"));
      expect(await list.request().headerValue("x-account-id")).toBe(party);
      expect(await list.json()).toEqual({ items: [], nextCursor: "" });
      await expect(page.getByText("暂无匹配的已成交订单")).toBeVisible();
      await text(page, "客户订单号", order.clientOrderId);
      const missing = await response(
        page,
        `/v1/orders/by-client-id/${order.clientOrderId}`,
        "GET",
        () => press(page, "查询原单"),
        404,
      );
      expect(await missing.request().headerValue("x-account-id")).toBe(party);
      expect(await missing.json()).toEqual({ code: "NOT_FOUND", requestId: expect.any(String) });
      await expect(page.getByText(/尚未查到匹配记录/)).toBeVisible();
      await expect(button(page, /下载确认单/)).toHaveCount(0);
      expect(count("/orders")).toBe(0);
    });
    await test.step("另一客户按本方身份查报价、详情、确认单和提交均被拒", async () => {
      for (const path of [
        `/quotes/${customerQuote}`,
        `/quotes/${parent}`,
        `/quotes/${order.quoteId}`,
        `/orders/${order.orderId}`,
        `/orders/${order.orderId}/confirmation`,
      ])
        await forbidden(page, "platform", path, null, party, 404);
      await forbidden(
        page,
        "platform",
        "/orders",
        { clientOrderId: order.clientOrderId, quoteId: parent, quantity, seenPrice: "70070" },
        party,
        404,
      );
      await forbidden(
        page,
        "platform",
        "/orders",
        { clientOrderId: randomUUID(), quoteId: customerQuote, quantity, seenPrice: "70070" },
        party,
        404,
      );
      expect(count("/orders")).toBe(2);
      await forbidden(page, "platform", "/orders", null, loadFixture().party);
      await publicStorage(page);
    });
  });
});

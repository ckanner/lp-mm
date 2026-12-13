import { randomUUID } from "node:crypto";
import { expect, type Page, type Request, test } from "@playwright/test";
import type { Order, Quote, Receipt } from "../../packages/contracts/src/trading";
import { button, forbidden, journey, press, response, select, signIn, text } from "./browser";
import { type Fixture, loadFixture } from "./fixture";

const confirm = "确认买入 BTC";
const quick = "按档买入 0.05 BTC，单价 70070 USDT";
const third = "70120.02";

async function quotation(page: Page, fixture: Fixture): Promise<Quote> {
  await select(page, "交易币对", fixture.pair);
  await text(page, "询价数量（选填）", fixture.quantity);
  const quote = await response(page, "/v1/quotes", "POST", () => press(page, "获取报价"));
  expect(await quote.request().headerValue("x-account-id")).toBe(fixture.party);
  const result = await quote.json();
  expect(result).toMatchObject({
    pair: "BTC/USDT",
    side: "BUY",
    revision: "1",
    usedQuantity: "0",
    remainingQuantity: "0.2",
  });
  await expect(button(page, confirm)).toBeEnabled();
  return result;
}

// An independent, authenticated request for explicit replay and bad-price
// checks. Neither the session nor the CSRF material leaves the browser.
async function post(page: Page, order: Order, status: number) {
  const result = await page.evaluate(async (order) => {
    const active = await fetch("/v1/session", {
      mode: "same-origin",
      redirect: "error",
      cache: "no-store",
    });
    if (!active.ok) throw new Error("会话复核失败");
    const { csrf } = await active.json();
    const reply = await fetch("/v1/orders", {
      method: "POST",
      mode: "same-origin",
      redirect: "error",
      cache: "no-store",
      headers: {
        Accept: "application/json",
        "Content-Type": "application/json",
        "X-Account-ID": "client",
        "X-CSRF-Token": csrf,
      },
      body: JSON.stringify(order),
    });
    return {
      code: reply.status,
      cache: reply.headers.get("cache-control"),
      row: await reply.json(),
    };
  }, order);
  expect(result.code).toBe(status);
  expect(result.cache).toBe("no-store");
  return result.row;
}

function request(page: Page) {
  return page.waitForRequest(
    (r) => new URL(r.url()).pathname === "/v1/orders" && r.method() === "POST",
  );
}

async function receipt(page: Page, row: Receipt) {
  await expect(page.getByRole("heading", { name: "成交回执" })).toBeVisible();
  for (const id of [row.orderId, row.fillId, row.clientOrderId, row.quoteId])
    await expect(page.getByText(id, { exact: true })).toBeVisible();
  await expect(button(page, confirm)).toHaveCount(0);
}

async function repeat(page: Page, quote: Quote, prior: Receipt) {
  const refreshed = await response(page, `/v1/quotes/${quote.quoteId}`, "GET", () =>
    press(page, "再次成交"),
  );
  expect(await refreshed.json()).toMatchObject({
    quoteId: quote.quoteId,
    expiresAt: quote.expiresAt,
    revision: prior.revision,
    usedQuantity: prior.usedQuantity,
    remainingQuantity: prior.remainingQuantity,
    levels: prior.remainingLevels,
  });
  await expect(button(page, confirm)).toBeDisabled();
  await expect(page.getByRole("textbox", { name: "本次买入数量" })).toHaveValue("");
  await expect(page.getByRole("region", { name: "上笔成交" })).toContainText(prior.orderId);
}

async function pending(page: Page, id: string | null) {
  const stored = await page.evaluate(() =>
    sessionStorage.getItem('lpmm:pending:["issuer","buyer","client"]'),
  );
  expect(stored).toBe(id);
}

test("客户连续成交与会话恢复", async ({ page }) => {
  const a = loadFixture(),
    b = loadFixture("second");
  await journey(page, a, "customer", async (count) => {
    let quote: Quote, original: Request, first: Receipt, second: Receipt, unresolved: Order;
    await test.step("同档连击、回车与自定量交叉只发一个意图", async () => {
      quote = await quotation(page, a);
      expect(quote.levels).toEqual([
        { quantity: "0.05", price: "70070" },
        { quantity: "0.1", price: "70090" },
        { quantity: "0.2", price: third },
      ]);
      const fast = button(page, quick);
      // Re-enter both submit handlers before React can remove their controls.
      // A native Enter initiates the burst. Count both mounted controls
      // independently, so detached or missing button clicks cannot pass.
      const burst = await fast.evaluateHandle((node) => {
        const custom = document.querySelector<HTMLButtonElement>(".ticket .primary");
        if (!custom || custom.disabled || !(node instanceof HTMLButtonElement))
          throw new Error("缺少自定量提交");
        const hits: string[] = [];
        const record = (event: MouseEvent) => {
          if (event.target === node && node.isConnected) hits.push("quick");
          else if (event.target === custom && custom.isConnected) hits.push("custom");
          if (hits.length === 1) custom.click();
          // Chromium suppresses .click() re-entry on the quick button
          // while its native Enter activation is still in progress.
          else if (hits.length === 2)
            node.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
          else document.removeEventListener("click", record, true);
        };
        document.addEventListener("click", record, true);
        return hits;
      });
      [original] = await Promise.all([request(page), fast.press("Enter")]);
      expect(await burst.jsonValue()).toEqual(["quick", "custom", "quick"]);
      await burst.dispose();
      await expect(page.getByRole("heading", { name: "提交中" })).toBeVisible();
      await expect(button(page, "查询原单")).toBeDisabled();
      expect(original.postDataJSON()).toEqual({
        clientOrderId: expect.any(String),
        quoteId: quote.quoteId,
        quantity: "0.05",
        seenPrice: "70070",
      });
      expect(count("/orders")).toBe(1);
    });

    await test.step("同号并发只成交一次，旧价拒绝保留余量", async () => {
      const intent: Order = original.postDataJSON();
      const [wire, copy] = await Promise.all([original.response(), post(page, intent, 200)]);
      if (wire?.status() !== 200) throw new Error("缺少首笔回执");
      expect(await wire.headerValue("cache-control")).toBe("no-store");
      first = await wire.json();
      expect(copy).toEqual(first);
      expect(first).toMatchObject({
        clientOrderId: intent.clientOrderId,
        quoteId: quote.quoteId,
        quantity: "0.05",
        price: "70070",
        amount: "3503.5",
        usedQuantity: "0.05",
        remainingQuantity: "0.15",
        revision: "2",
      });
      await receipt(page, first);
      const stale = await post(page, { ...intent, clientOrderId: randomUUID() }, 409);
      expect(stale).toMatchObject({
        code: "PRICE_CHANGED",
        currentQuote: {
          quoteId: quote.quoteId,
          revision: "2",
          usedQuantity: "0.05",
          remainingQuantity: "0.15",
          levels: [
            { quantity: "0.05", price: "70090" },
            { quantity: "0.15", price: third },
          ],
        },
      });
      await receipt(page, first);
      expect(count("/orders")).toBe(3);
    });

    await test.step("主动再选同报价，第二笔按累计档重新定价", async () => {
      await repeat(page, quote, first);
      await text(page, "本次买入数量", "0.05");
      await expect(page.locator(".ticket-price")).toContainText("70,090 USDT");
      await expect(page.locator(".ticket-total")).toContainText("3,504.50 USDT");
      expect(count("/orders")).toBe(3);
      const placed = await response(page, "/v1/orders", "POST", () => press(page, confirm));
      second = await placed.json();
      expect(placed.request().postDataJSON()).toEqual({
        clientOrderId: second.clientOrderId,
        quoteId: quote.quoteId,
        quantity: "0.05",
        seenPrice: "70090",
      });
      for (const key of ["clientOrderId", "orderId", "fillId"] as const)
        expect(second[key]).not.toBe(first[key]);
      expect(second).toMatchObject({
        quoteId: quote.quoteId,
        quantity: "0.05",
        price: "70090",
        amount: "3504.5",
        usedQuantity: "0.1",
        remainingQuantity: "0.1",
        revision: "3",
        remainingLevels: [{ quantity: "0.1", price: third }],
      });
      await receipt(page, second);
      expect(count("/orders")).toBe(4);
    });

    await test.step("超量拒绝，耗尽后不可再成交", async () => {
      await repeat(page, quote, second);
      await text(page, "本次买入数量", "0.11");
      await expect(button(page, confirm)).toBeDisabled();
      const over = await post(
        page,
        { clientOrderId: randomUUID(), quoteId: quote.quoteId, quantity: "0.11", seenPrice: third },
        409,
      );
      expect(over).toMatchObject({
        code: "INSUFFICIENT_REMAINING",
        currentQuote: {
          quoteId: quote.quoteId,
          revision: "3",
          usedQuantity: "0.1",
          remainingQuantity: "0.1",
          levels: second.remainingLevels,
        },
      });
      const placed = await response(page, "/v1/orders", "POST", () =>
        button(page, `按档买入 0.1 BTC，单价 ${third} USDT`).dblclick(),
      );
      const last = await placed.json();
      expect(last).toMatchObject({
        quoteId: quote.quoteId,
        quantity: "0.1",
        price: third,
        amount: "7012.01",
        usedQuantity: "0.2",
        remainingQuantity: "0",
        revision: "4",
        remainingLevels: [],
      });
      await receipt(page, last);
      await expect(button(page, "再次成交")).toHaveCount(0);
      expect(count("/orders")).toBe(6);
      expect(count("/quotes")).toBe(1);
    });

    await test.step("等锁到期拒单，成功原号过期后回放", async () => {
      await press(page, "重新询价");
      const fresh = await quotation(page, a);
      expect(fresh.quoteId).not.toBe(quote.quoteId);
      const expired = await response(page, "/v1/orders", "POST", () => press(page, confirm), 410);
      expect(await expired.json()).toMatchObject({ code: "QUOTE_EXPIRED" });
      expect(expired.request().postDataJSON().quoteId).toBe(fresh.quoteId);
      await expect(page.getByRole("heading", { name: "本次未成交" })).toBeVisible();
      await expect(page.getByText("报价已过期，请重新询价。")).toBeVisible();
      await pending(page, null);
      expect(await post(page, original.postDataJSON(), 200)).toEqual(first);
      expect(count("/orders")).toBe(8);
    });

    await test.step("成交已提交而会话过期，保留待查原号", async () => {
      await press(page, "重新询价");
      const fresh = await quotation(page, a);
      const [sent] = await Promise.all([request(page), press(page, confirm)]);
      unresolved = sent.postDataJSON();
      expect(unresolved).toEqual({
        clientOrderId: expect.any(String),
        quoteId: fresh.quoteId,
        quantity: "0.05",
        seenPrice: "70070",
      });
      await pending(page, unresolved.clientOrderId);
      await expect(page.getByRole("heading", { name: "提交中" })).toBeVisible();
      await press(page, "成交记录");
      const key = page.getByRole("textbox", { name: "客户订单号" });
      await expect(key).toHaveValue(unresolved.clientOrderId);
      await expect(key).toHaveJSProperty("readOnly", true);
      await Promise.all([
        response(
          page,
          `/v1/orders/by-client-id/${unresolved.clientOrderId}`,
          "GET",
          () => press(page, "查询原单"),
          401,
        ),
        page.waitForEvent("requestfailed", (r) => r === sent),
      ]);
      // The lease aborts its pending streams as soon as HTTP 401 arrives.
      await expect(page.getByText("会话或授权已失效，请重新登录。")).toBeVisible();
      await expect(button(page, "登录")).toBeVisible();
      await expect(page.locator("body")).not.toContainText(unresolved.clientOrderId);
      await pending(page, unresolved.clientOrderId);
      expect(count("/orders")).toBe(9);
    });

    await test.step("换人后原单隔离，新单在授权前过期", async () => {
      await signIn(page, b, "customer");
      await expect(button(page, "获取报价")).toBeEnabled();
      await expect(button(page, "查询原单")).toHaveCount(0);
      for (const id of [unresolved.clientOrderId, unresolved.quoteId, first.orderId])
        await expect(page.locator("body")).not.toContainText(id);
      // A valid second login is forbidden to select the first customer's
      // account. The same reference in its own scope must not be found.
      const lookup = `/orders/by-client-id/${unresolved.clientOrderId}`;
      await forbidden(page, "platform", lookup, null, a.party, 403);
      await forbidden(page, "platform", lookup, null, b.party, 404);
      await pending(page, unresolved.clientOrderId);
      const own = await quotation(page, b);
      expect(own.levels[0]?.price).toBe("70140");
      const denied = await response(page, "/v1/orders", "POST", () => press(page, confirm), 401);
      // The lease aborts its pending streams as soon as HTTP 401 arrives.
      await expect(page.getByText("会话或授权已失效，请重新登录。")).toBeVisible();
      expect(denied.request().postDataJSON().quoteId).toBe(own.quoteId);
      expect(await denied.request().headerValue("x-account-id")).toBe(b.party);
      await expect(button(page, "登录")).toBeVisible();
      await pending(page, unresolved.clientOrderId);
      expect(count("/orders")).toBe(10);
    });

    await test.step("原客户重新登录只按原号找回成交", async () => {
      await signIn(page, a, "customer");
      await expect(page.getByRole("heading", { name: "成交结果待核实" })).toBeVisible();
      await expect(page.getByText(unresolved.clientOrderId, { exact: true })).toBeVisible();
      await expect(button(page, "获取报价")).toHaveCount(0);
      const found = await response(
        page,
        `/v1/orders/by-client-id/${unresolved.clientOrderId}`,
        "GET",
        () => press(page, "查询原单"),
      );
      expect(await found.request().headerValue("x-account-id")).toBe(a.party);
      const recovered = await found.json();
      expect(recovered).toMatchObject({
        clientOrderId: unresolved.clientOrderId,
        quoteId: unresolved.quoteId,
        quantity: "0.05",
        price: "70070",
        amount: "3503.5",
        usedQuantity: "0.05",
        remainingQuantity: "0.15",
        revision: "2",
      });
      await receipt(page, recovered);
      await expect(page.getByText(/已找回原单/)).toBeVisible();
      await expect(button(page, "再次成交")).toHaveCount(0);
      await pending(page, null);
      expect(count("/session/login")).toBe(3);
      expect(count("/orders")).toBe(10);
    });

    await test.step("前台恢复核实会话，过期报价禁提交", async () => {
      await press(page, "重新询价");
      const fresh = await quotation(page, a);
      // Advance the browser wall clock without waiting for the interval timer.
      // A real lease verification and the local countdown run on foregrounding.
      await page.clock.setFixedTime(
        Date.now() + Date.parse(fresh.expiresAt) - Date.parse(fresh.serverTime) + 100,
      );
      await response(page, "/v1/session", "GET", () =>
        page.evaluate(() => document.dispatchEvent(new Event("visibilitychange"))),
      );
      await expect(page.getByText("报价已过期", { exact: true })).toBeVisible();
      await expect(button(page, quick)).toBeDisabled();
      await expect(button(page, confirm)).toBeDisabled();
      expect(count("/orders")).toBe(10);
      expect(count("/quotes")).toBe(5);
    });
  });
});

import { expect, type Page } from "@playwright/test";
import type { Order, Receipt } from "../../packages/contracts/src/trading";

// An independent, authenticated request for explicit replay and bad-price
// checks. Neither the session nor the CSRF material leaves the browser.
export async function post(page: Page, order: Order, status: number) {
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

export async function receipt(page: Page, row: Receipt) {
  await expect(page.getByRole("heading", { name: "成交回执" })).toBeVisible();
  for (const id of [row.orderId, row.fillId, row.clientOrderId, row.quoteId])
    await expect(page.getByText(id, { exact: true })).toBeVisible();
  await expect(page.getByRole("button", { name: "确认买入 BTC", exact: true })).toHaveCount(0);
}

export async function pending(page: Page, id: string | null) {
  const stored = await page.evaluate(() =>
    sessionStorage.getItem('lpmm:pending:["issuer","buyer","client"]'),
  );
  expect(stored).toBe(id);
}

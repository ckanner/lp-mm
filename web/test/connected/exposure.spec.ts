import { expect, test } from "@playwright/test";
import { journey, press, response, select, text, wrap } from "./browser";
import { loadFixture } from "./fixture";

test("触发对冲", async ({ page }) => {
  const fixture = loadFixture();
  await journey(page, fixture, "customer", async (count) => {
    await test.step("客户实走一笔买入，触发单一受控对冲", async () => {
      await select(page, "交易币对", fixture.pair);
      await text(page, "询价数量（选填）", "0.2");
      const quote = await response(page, "/v1/quotes", "POST", () => press(page, "获取报价"));
      const market = await quote.json();
      expect(market.side).toBe("BUY");
      expect(market.pair).toBe(fixture.pair);
      const level = market.levels.find((item: { quantity: string }) =>
        /^0\.20*$/.test(item.quantity),
      );
      // 100 plus a 0.1% fee, then 10 bps. Round the buy price and
      // the amount upwards to two places at their respective boundaries.
      expect(level.price).toMatch(/^100\.210*$/);
      const answer = await response(page, "/v1/orders", "POST", () => press(page, "确认买入 BTC"));
      const row = await answer.json();
      expect(await answer.request().headerValue("x-account-id")).toBe(fixture.party);
      expect(row.quoteId).toBe(market.quoteId);
      expect(row.orderId).toBe("O1");
      expect(row.quantity).toMatch(/^0\.20*$/);
      expect(row.amount).toMatch(/^20\.050*$/);
      expect(row.price).toMatch(/^100\.210*$/);
      expect(count("/orders")).toBe(1);
      await expect(page.getByRole("heading", { name: "成交回执" })).toBeVisible();
      await wrap(page, 390);
    });
  });
});

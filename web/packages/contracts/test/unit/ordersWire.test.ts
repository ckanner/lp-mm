import { expect, test } from "vitest";
import { decodeOrderPage, historicalReceipt } from "../../src/orders";

const query = {
  limit: 2,
  cursor: "old",
  pair: "BTC/USDT",
  from: "2026-12-12T00:00:00.000Z",
  to: "2026-12-13T00:00:00.000Z",
};
const first = {
  clientOrderId: "C-71",
  orderId: "O-71",
  fillId: "F-71",
  quoteId: "Q-71",
  pair: "BTC/USDT",
  side: "BUY",
  quantity: "0.10",
  price: "70090.00",
  amount: "7009.00",
  filledAt: "2026-12-12T13:00:00.000Z",
  usedQuantity: "0.10",
  remainingQuantity: "0.00",
  remainingLevels: [],
  revision: "2",
};
const second = {
  ...first,
  clientOrderId: "C-70",
  orderId: "O-70",
  filledAt: "2026-12-12T12:00:00.000Z",
};
const page = { items: [first, second], nextCursor: "new" };
const wire = JSON.stringify;
test("成交历史保留成交时精度，仅接受协议上限内的不可变回执", () => {
  const past = {
    ...first,
    quantity: "0.00012345",
    usedQuantity: "0.00012345",
    amount: "8.652610000001",
  };
  expect(historicalReceipt(wire(past))).toEqual(past);
  expect(() => historicalReceipt(wire({ ...first, amount: "7.1234567890123456789" }))).toThrow();
  expect(decodeOrderPage(wire(page), query)).toEqual(page);
  expect(
    decodeOrderPage(wire({ items: [first], nextCursor: "" }), {
      ...query,
      pair: "",
      from: "",
      to: "",
    }).items,
  ).toEqual([first]);
});
test("非法分页、重复编号、越界时间或嵌套重复字段不进入列表", () => {
  for (const patch of [
    { items: {} },
    { items: [first, second, first] },
    { items: [first, first] },
    { items: [second, first] },
    { items: [{ ...first, pair: "ETH/USD" }] },
    { items: [{ ...first, filledAt: "2026-12-11T23:59:59.999Z" }] },
    { items: [{ ...first, filledAt: query.to }] },
    { items: [] },
    { nextCursor: 6 },
    { nextCursor: "old" },
    { nextCursor: "bad token" },
    { extra: "sensitive" },
  ]) {
    expect(() => decodeOrderPage(wire({ ...page, ...patch }), query)).toThrow("成交记录页不合法");
  }
  for (const text of [
    wire(page).replace('"orderId":', '"orderId":"X","orderId":'),
    " ".repeat(65537),
  ])
    expect(() => decodeOrderPage(text, query)).toThrow();
});

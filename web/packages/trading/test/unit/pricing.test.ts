import { expect, test } from "vitest";
import { direction, exact, notional, pair, preview, priceSource } from "../../src/pricing";

const precision = { quantity: 2, price: 2, amount: 2 };

test("精确累计分档，按买卖方向取整，包括 JPY 和超过安全整数上限的价格", () => {
  expect(direction("BUY")).toBe("买入");
  expect(direction("SELL")).toBe("卖出");
  expect(pair({ base: "BTC", counter: "USDT", precision })).toBe("BTC/USDT");
  expect(notional("0.01", "123.45", "BUY", precision)).toBe("1.24");
  expect(notional("0.01", "123.45", "SELL", precision)).toBe("1.23");
  expect(notional("0.01", "123.45", "BUY", { ...precision, amount: 0 })).toBe("2");
  expect(notional("0.01", "123.45", "SELL", { ...precision, amount: 0 })).toBe("1");
  expect(notional("9007199254740993.00", "2.00", "BUY", precision)).toBe("18014398509481986.00");
  expect(() => exact("0.001", 2)).toThrow("金额精度不匹配");
});
test("同一剩余深度按追加量匹配，边界落本档，跨档不混价", () => {
  const levels = [
    { quantity: "0.05", price: "70090.00" },
    { quantity: "0.15", price: "70130.00" },
  ];
  expect(preview(levels, "0.05", "BUY", precision)?.total).toBe("3504.50");
  expect(preview(levels, "0.06", "BUY", precision)?.total).toBe("4207.80");
  for (const size of ["", "0.00", "0.16", "0.05e0", "01", "0.005"])
    expect(preview(levels, size, "BUY", precision)).toBeUndefined();
  expect(preview([{ quantity: "0.05", price: "0.01" }], "0.05", "SELL", precision)).toBeUndefined();
});
test("市场单档报价、加权成本与对客报价分列，末档只计取所需量", () => {
  const ask = [
    { quantity: "0.05", price: "70000.00", indicative: "70070.00" },
    { quantity: "0.10", price: "70040.00", indicative: "70090.00" },
  ];
  expect(priceSource(ask, "0.10", "BUY", precision)).toEqual({
    selected: ask[1],
    cost: "70020.00",
    spread: "70.00",
    total: "7009.00",
  });
  expect(priceSource(ask, "0.07", "BUY", precision)?.cost).toBe("70011.43");
  expect(priceSource(ask, "0.21", "BUY", precision)).toBeUndefined();
  expect(
    priceSource(
      [{ quantity: "1.00", price: "10.21", indicative: "10.15" }],
      "0.03",
      "SELL",
      precision,
    )?.spread,
  ).toBe("0.06");
});

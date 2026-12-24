import { expect, test } from "vitest";
import { depth } from "../../../../test/marketSample";
import { decodeMarketDepth } from "../../src/trader";

const raw = depth();
test("场所订单簿按单档数量读取，保留高精度价量和来源", () => {
  for (const source of ["binance", "bitstamp", "kraken", "testnet"]) {
    const book = {
      ...raw,
      source,
      bids: [
        { price: "69999.999999999999999999", quantity: "0.000000000000000001" },
        { price: "69999.999999999999999998", quantity: "0.01" },
      ],
    };
    expect(decodeMarketDepth(JSON.stringify(book))).toEqual(book);
  }
});
test("拒绝行情串台、错时、单边、倒挂、同价重复及不合法价量", () => {
  for (const edit of [
    { source: "production" },
    { source: "local" },
    { source: "" },
    { source: undefined },
    { source: "lpmm-fixture" },
    { source: "multi" },
    { source: "bitstamp", expiresAt: new Date(Date.parse(raw.expiresAt) + 1).toISOString() },
    { source: "kraken", expiresAt: new Date(Date.parse(raw.expiresAt) + 1).toISOString() },
    { pair: "BTC/USD" },
    { observedAt: raw.expiresAt },
    { serverTime: raw.expiresAt },
    { expiresAt: new Date(Date.parse(raw.expiresAt) + 1).toISOString() },
    { source: "testnet", expiresAt: new Date(Date.parse(raw.observedAt) + 5001).toISOString() },
    { expiresAt: "not-a-time" },
    { observedAt: null },
    { bids: [] },
    { asks: [] },
    { bids: [...raw.bids].reverse() },
    { asks: [...raw.asks].reverse() },
    { asks: [raw.asks[0], raw.asks[0]] },
    { bids: [raw.asks[0]] },
    { asks: [raw.bids[1]] },
    { bids: Array.from({ length: 6 }, (_, i) => ({ price: String(900 - i), quantity: "1" })) },
    { bids: [{ price: "0", quantity: "1" }] },
    { asks: [{ price: "70002", quantity: "0" }] },
    { bids: [{ price: "-1", quantity: "2" }] },
    { asks: [{ price: 70002, quantity: "2" }] },
    { asks: [{ price: "70002", quantity: "1e3" }] },
    { bids: [{ quantity: "0.1" }] },
  ])
    expect(() => decodeMarketDepth(JSON.stringify({ ...raw, ...edit }))).toThrow();
  expect(() =>
    decodeMarketDepth(JSON.stringify(raw).replace('"price":', '"price":"1","price":')),
  ).toThrow();
});

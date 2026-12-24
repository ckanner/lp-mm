import { readFileSync } from "node:fs";
import { expect, test } from "vitest";
import {
  decodeError,
  decodeOrder,
  decodeQuote,
  decodeQuoteRequest,
  decodeReceipt,
  encodeOrder,
  encodeQuoteRequest,
  type Precision,
  resolveOrder,
} from "../../src/trading";

type SharedCase = {
  name: string;
  kind: "order" | "receipt" | "problem" | "quote" | "request";
  body: string;
  valid: boolean;
  precision: Precision;
  status: number;
};
const source = readFileSync("../contracts/examples/trading.json", "utf8");
const samples: SharedCase[] = JSON.parse(source);

test("必须包含两个语言共用的订单、回执和错误正反例", () => {
  expect(samples.length).toBeGreaterThanOrEqual(50);
  const groups = new Set(samples.map((s) => `${s.kind}-${s.valid}`));
  expect(groups).toEqual(
    new Set([
      "order-true",
      "order-false",
      "receipt-true",
      "receipt-false",
      "problem-true",
      "problem-false",
      "quote-true",
      "quote-false",
      "request-true",
      "request-false",
    ]),
  );
  expect(new Set(samples.map((s) => s.name)).size).toBe(samples.length);
});

for (const row of samples) {
  test(`共享夹具 ${row.kind} · ${row.name}`, () => {
    const read = () => {
      switch (row.kind) {
        case "order":
          return decodeOrder(row.body, row.precision);
        case "receipt":
          return decodeReceipt(row.body, row.precision);
        case "problem":
          return decodeError(row.status, row.body, row.precision);
        case "request":
          return decodeQuoteRequest(row.body, row.precision);
        case "quote":
          return decodeQuote(row.body, row.precision);
      }
    };
    if (!row.valid) {
      expect(read).toThrow("交易消息格式不合法");
      return;
    }
    expect(read()).toStrictEqual(JSON.parse(row.body));
    if (row.kind === "order")
      expect(JSON.parse(encodeOrder(decodeOrder(row.body, row.precision), row.precision))).toEqual(
        read(),
      );
  });
}

const precision = { quantity: 8, price: 2, amount: 2 };
const order = {
  clientOrderId: "intent-101",
  quoteId: "quote-201",
  quantity: "0.20",
  seenPrice: "62562.50",
};
const accepted = {
  ...order,
  orderId: "o-1",
  fillId: "f-2",
  pair: "BTC/EUR",
  side: "BUY",
  price: "62562.50",
  amount: "12512.50",
  filledAt: "2026-12-12T13:00:01.120Z",
  usedQuantity: "0.20",
  remainingQuantity: "0",
  remainingLevels: [],
  revision: "1",
};
const { seenPrice: _price, ...receipt } = accepted;
const quote = {
  quoteId: order.quoteId,
  pair: receipt.pair,
  side: receipt.side,
  serverTime: "2026-12-12T13:00:01.120Z",
  expiresAt: "2026-12-12T13:00:31.120Z",
  levels: [
    { quantity: "0.05", price: "0.01" },
    { quantity: "0.10", price: "0.02" },
  ],
  usedQuantity: "0.10",
  remainingQuantity: "0.10",
  maxQuantity: "0.20",
  revision: "1",
};
const readQuote = (patch: object) => decodeQuote(JSON.stringify({ ...quote, ...patch }), precision);
const readReceipt = (patch: object) =>
  decodeReceipt(JSON.stringify({ ...receipt, ...patch }), precision);

test("严格识别业务 JSON 键与总字节数，拒绝私有字段和多余别名", () => {
  const raw = JSON.stringify(order);
  const padded = raw.padEnd(65536);
  expect(decodeOrder(padded, precision)).toEqual(order);
  for (const invalid of [
    `${padded} `,
    padded.replace("intent", "全全全全全全"),
    raw.replace("quoteId", "quote_id"),
    raw.replace("intent-101", "-01"),
    raw.replace("quote-201", "q".repeat(65)),
    raw.replace("0.20", "0.20\\n"),
    "{}",
    "[]",
    "null",
    "{not-json}",
    '{"__proto__":{}}',
  ])
    expect(() => decodeOrder(invalid, precision)).toThrow("交易消息格式不合法");
  expect(() => encodeOrder({ ...order, quantity: "NaN" }, precision)).toThrow();
  const extra = { ...order, venue: "private" };
  expect(() => encodeOrder(extra, precision)).toThrow();
});

test("无效精度配置不能放宽输入，38 位与 18 位小数仍可往返", () => {
  for (const scale of [19, -1, 0.5, Number.NaN]) {
    expect(() => encodeOrder(order, { ...precision, price: scale })).toThrow();
  }
  const largest = { ...order, quantity: "99999999999999999999.123456789012345678" };
  const p = { ...precision, quantity: 18 };
  expect(decodeOrder(encodeOrder(largest, p), p)).toStrictEqual(largest);
  expect(() => encodeOrder({ ...largest, quantity: `1${largest.quantity}` }, p)).toThrow();
});

test("报价请求可不带大小、按数量或按金额，互斥约束及计价币精度独立", () => {
  const request = { pair: "BTC/EUR", side: "SELL" } as const;
  for (const size of [{}, { quantity: "0.01000000" }, { amount: "5.00" }]) {
    const data = { ...request, ...size };
    expect(decodeQuoteRequest(encodeQuoteRequest(data, precision), precision)).toStrictEqual(data);
  }
  for (const invalid of [
    { pair: "USD" },
    { side: "buy" },
    { quantity: null },
    { amount: "0.00" },
    { quantity: "1", amount: "1" },
    { pair: "BTC/JPY", amount: "10.00" },
    { quantity: 2.2 },
    { amount: "0.002" },
  ])
    expect(() =>
      decodeQuoteRequest(JSON.stringify({ ...request, ...invalid }), precision),
    ).toThrow();
});

test("每档数量上限从当前零点递增至余量，不按原总量再次扣减", () => {
  expect(readQuote({})).toStrictEqual(quote);
  expect(readQuote({ remainingQuantity: "0", levels: [] })).toMatchObject({
    levels: [],
    usedQuantity: "0.10",
  });
  expect(
    readQuote({
      usedQuantity: "0",
      remainingQuantity: "0.20",
      levels: [{ price: "0.01", quantity: "0.2" }],
    }),
  ).toMatchObject({ usedQuantity: "0" });
  const descending = [
    { quantity: "0.01", price: "2.10" },
    { quantity: "0.10", price: "2.09" },
  ];
  expect(readQuote({ side: "SELL", levels: descending })).toMatchObject({ side: "SELL" });
  const stable = [
    { quantity: "0.01", price: "2.10" },
    { quantity: "0.10", price: "2.10" },
  ];
  expect(readQuote({ levels: stable })).toMatchObject({ levels: stable });
  expect(readQuote({ side: "SELL", levels: stable })).toMatchObject({ levels: stable });
  const five = Array.from({ length: 5 }, (_, index) => ({
    price: "1.01",
    quantity: `0.0${index + 1}`,
  }));
  expect(readReceipt({ remainingQuantity: "0.05", remainingLevels: five })).toMatchObject({
    remainingLevels: five,
  });
  for (const fields of [
    { usedQuantity: "0.15" },
    { maxQuantity: "0.09", remainingQuantity: "0", levels: [] },
    { revision: "01" },
    { revision: "1234567890123456789" },
    { serverTime: "2026-12-40T25:00:00.000Z" },
    { pair: "BTC/EU_R" },
    { side: "BID" },
    { levels: [] },
    { levels: null },
    { levels: descending },
    { side: "SELL" },
    { levels: [...five, { price: "2", quantity: "0.10" }] },
    { levels: [{ price: "0.01", quantity: "0.11" }] },
    { levels: [{ price: "0.01", quantity: "0.09" }] },
    { levels: [stable[0], stable[0], stable[1]] },
    { levels: [{ price: "0", quantity: "0.1" }] },
  ])
    expect(() => readQuote(fields)).toThrow();
  for (const fields of [
    { remainingLevels: quote.levels },
    { usedQuantity: "0.19" },
    { filledAt: "2026-02-30T00:00:00.000Z" },
    { pair: "BTC/JPY", amount: "1.00" },
    { remainingQuantity: "0.1", remainingLevels: [{ price: "1", quantity: null }] },
  ])
    expect(() => readReceipt(fields)).toThrow();
});

test("回执绑定原号，重放保留原交易，参数改变时提示核查", () => {
  const resolve = (patch: object) =>
    resolveOrder(200, JSON.stringify({ ...receipt, ...patch }), order, precision);
  expect(resolve({})).toEqual({ state: "filled", receipt, requiresReview: false });
  expect(resolve({ quantity: "0.2", price: "62562.5" })).toMatchObject({
    state: "filled",
    requiresReview: false,
  });
  for (const fields of [{ quoteId: "q-2" }, { quantity: "0.10" }, { price: "65000" }]) {
    expect(resolve(fields)).toMatchObject({
      state: "filled",
      receipt: { ...receipt, ...fields },
      requiresReview: true,
    });
  }
  expect(resolve({ clientOrderId: "wrong" })).toEqual({
    state: "unresolved",
    clientOrderId: order.clientOrderId,
    next: "lookup",
  });
});

test("失败只按明确的状态和错误组合处理，断线、查空或限流不补发", () => {
  for (const [status, code, state, next] of [
    [400, "INVALID_REQUEST", "rejected", "correct"],
    [409, "PRICE_CHANGED", "rejected", "refresh"],
    [410, "QUOTE_EXPIRED", "rejected", "requote"],
    [422, "NO_QUOTE", "rejected", "requote"],
    [422, "INVENTORY_UNKNOWN", "rejected", "requote"],
    [503, "INVENTORY_UNKNOWN", "unresolved", "lookup"],
    [401, "UNAUTHENTICATED", "unresolved", "revalidate"],
    [403, "FORBIDDEN", "unresolved", "revalidate"],
    [404, "NOT_FOUND", "unresolved", "lookup"],
    [429, "RATE_LIMITED", "unresolved", "backoff"],
    [503, "RESULT_UNKNOWN", "unresolved", "lookup"],
    [503, "QUOTE_EXPIRED", "unresolved", "lookup"],
    [200, "INVALID_AMOUNT", "unresolved", "lookup"],
    [500, "NO_QUOTE", "unresolved", "lookup"],
  ] as const) {
    const body = JSON.stringify({
      code,
      requestId: "req-1",
      currentQuote: status === 409 ? quote : undefined,
    });
    expect(resolveOrder(status, body, order, precision)).toMatchObject({
      state,
      next,
      clientOrderId: order.clientOrderId,
    });
  }
  expect(resolveOrder(0, "", order, precision)).toEqual({
    state: "unresolved",
    next: "lookup",
    clientOrderId: order.clientOrderId,
  });
});

test("冲突只携带原报价，错号时须保留原意图查证", () => {
  const other = JSON.stringify({
    code: "INSUFFICIENT_REMAINING",
    requestId: "r",
    currentQuote: { ...quote, quoteId: "other" },
  });
  expect(resolveOrder(409, other, order, precision)).toMatchObject({
    state: "unresolved",
    next: "lookup",
  });
});

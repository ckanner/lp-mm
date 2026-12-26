import { expect, test } from "vitest";
import examples from "../../../../test/fixtures/operations.json";
import * as wire from "../../src/operations";

test("Go 与 TS 使用同一组运营 DTO 样例，逐个字段对照且拒绝额外或错误类型", () => {
  const readers: Record<keyof typeof examples, wire.Decoder<unknown>> = {
    ...wire,
    limitLowered: wire.ruleChanged,
    endedCase: wire.reviewCase,
    resumed: wire.reviewed,
  };
  expect(Object.keys(examples)).toHaveLength(29);
  for (const [name, example] of Object.entries(examples)) {
    const read = readers[name as keyof typeof examples];
    expect(wire.read(read, JSON.stringify(example))).toEqual(example);
    expect(() => read({ ...example, unknownField: "other" })).toThrow();
    for (const key of Object.keys(example))
      expect(() => read({ ...example, [key]: {} }), `${name}.${key}`).toThrow();
  }
});
test("所有层级拒绝重复键和转义别名，原因中的引号及冒号仍可正常传输", () => {
  const sample = JSON.stringify(examples.trace);
  const reason = '复核 "id": "not-a-key" 与 斜线 \\\\';
  expect(wire.read(wire.change, JSON.stringify({ ...examples.change, reason })).reason).toBe(
    reason,
  );
  for (const body of [
    "[]",
    "null",
    "true",
    "{",
    sample + " ".repeat(65536),
    sample.replace('"held":', String.raw`"h\u0065ld":"0.04","held":`),
    sample.replace('"pair":', '"pair":"BTC/USDT","pair":'),
    sample.replace('"pair":', '"__proto__":{},"pair":'),
  ])
    expect(() => wire.read(wire.trace, body)).toThrow();
});
test("资金数量和证据引用拒绝指数、符号、超精度、控制字符及未识别业务用途", () => {
  const sample = examples.cashEvent;
  for (const patch of [
    { amount: "0" },
    { amount: "0.00" },
    { amount: "01" },
    { amount: "-1" },
    { amount: "-0.00" },
    { amount: "1e2" },
    { amount: "1".repeat(39) },
    { amount: 3 },
    { amount: "1.0000000000000000001" },
    { asset: "btc" },
    { purpose: "FEE" },
    { purpose: "UNCLAIMED" },
    { direction: "INBOUND" },
    { proof: "a".repeat(129) },
    { proof: "" },
    { reason: "" },
    { reason: "剩".repeat(121) },
    { reason: "　" },
    { reason: "a\u202E" },
    { reason: "a\n" },
    { reason: "a".repeat(2049) },
    { eventId: "/no" },
    { at: "2026-12-12T00:00:00Z" },
    { at: "2026-02-29T00:00:00.000Z" },
    { at: "2026-13-01T00:00:00.000Z" },
  ])
    expect(() => wire.cashEvent({ ...sample, ...patch })).toThrow();
  expect(
    wire.cashEvent({ ...sample, amount: "12345678901234567890.123456789012345678" }),
  ).toBeDefined();
});
test("空数组、可空事实和显式零分开处理，数值精度与版本必须合法", () => {
  const risk = examples.risk,
    source = examples.cashPage.sources[0];
  expect(wire.risk({ ...risk, positions: [], alerts: [] }).positions).toEqual([]);
  expect(
    wire.risk({ ...risk, aggregate: { ...risk.aggregate, exposure: "0" } }).aggregate.exposure,
  ).toBe("0");
  expect(wire.trace({ ...examples.trace, batch: null }).batch).toBeNull();
  expect(wire.issue({ code: "INVALID_CONFIG", requestId: "E1" })).toBeDefined();
  for (const patch of [
    { positions: null },
    { positions: [{}] },
    { revision: "0" },
    { revision: "01" },
    { aggregate: { asset: "USDT", limit: "0" } },
    { aggregate: { asset: "USDT", exposure: null, limit: "0" } },
    { halted: "false" },
    { asOf: "?" },
  ])
    expect(() => wire.risk({ ...risk, ...patch })).toThrow();
  for (const scale of [-1, 19, 1.3, "2"])
    expect(() =>
      wire.cashPage({ ...examples.cashPage, sources: [{ ...source, scale }] }),
    ).toThrow();
  expect(() => wire.batch({ ...examples.batch, findingCount: "00" })).toThrow();
  expect(() => wire.trace({ ...examples.trace, pair: "BTC/USD-1" })).toThrow();
});

test("运营按币种净头寸保留负值、显式零和未知，缺少字段或重复币种拒绝", () => {
  const valid = {
    asset: "BTC",
    bank: null,
    venue: "2",
    broker: null,
    margin: "1",
    custody: "100",
    client: "-100",
    net: "-9007199254740993.123456789123456789",
  };
  const read = (balances: unknown[]) => wire.risk({ ...examples.risk, balances }).balances;
  const rows = [valid, { ...valid, asset: "USD", net: "0" }, { ...valid, asset: "EUR", net: null }];
  expect(read(rows)).toEqual(rows);
  for (const net of [
    undefined,
    0,
    "-0",
    "-0.000",
    "1e-2",
    "1.0000000000000000001",
    "9".repeat(39),
  ]) {
    expect(() => read([{ ...valid, net }])).toThrow();
  }
  expect(() => read([valid, { ...valid, net: "0" }])).toThrow();
});

test("告警可省略观察标记，明确仅观察时必须与本次风险快照同一时点", () => {
  const risk = examples.risk;
  const alert = {
    id: "USD-LONG",
    source: "美元净敞口",
    text: "美元净多头 100 USD 已达上限",
    since: risk.asOf,
    reference: "USD_LONG",
    observedOnly: true,
  };
  const decode = (row: object) => wire.risk({ ...risk, alerts: [...risk.alerts, row] }).alerts;
  const legacy = {
    id: "AL-1",
    source: "EUR/USD",
    text: "待核实",
    since: "2026-12-12T12:59:00.000Z",
    reference: "H-7016",
  };
  expect(decode(legacy)).toEqual([...risk.alerts, legacy]);
  expect(decode({ ...legacy, observedOnly: false }).at(-1)?.observedOnly).toBe(false);
  expect(decode(alert).at(-1)).toEqual(alert);
  for (const observedOnly of ["false", "true", 0, 1, null, [], {}])
    expect(() => decode({ ...alert, observedOnly })).toThrow();
  for (const since of [undefined, null, "not-a-time", legacy.since, risk.expiresAt])
    expect(() => decode({ ...alert, since })).toThrow();
  expect(() => decode({ ...alert, policyId: "R-8" })).toThrow();
});

import { expect, test } from "vitest";
import { halt, ladder, later, now, position, risk, running } from "../../../../test/dealerSample";
import {
  decodeControl,
  decodeLadder,
  decodeRisk,
  encodeHalt,
  encodeManual,
} from "../../src/trader";

const btc = { base: "BTC", counter: "USDT", precision: { quantity: 8, price: 2, amount: 2 } };
const book = ladder(),
  snap = risk(),
  stop = halt("X");
const row = { quantity: "0.10", price: "70065.00", indicative: "70090.00" };
const json = JSON.stringify;
test("严格交易员契约拒绝重复键、别名、额外或缺失字段、空值、类型转换和超长响应", () => {
  for (const raw of [
    json(book).replace('"source"', String.raw`"sour\u0063e":"A","source"`),
    json(book).replace('"quantity"', String.raw`"quantit\u0079":"0.50","quantity"`),
    json(book).replace("serverTime", "server_time"),
    json({ ...book, extra: 1 }),
    json({ ...book, manualAllowed: undefined }),
    json({ ...book, manualAllowed: null }),
    json({ ...book, manualAllowed: 0 }),
    json({ ...book, source: "甲".repeat(23000) }),
  ])
    expect(() => decodeLadder(raw, btc)).toThrow();
});
test("买卖梯逐侧核验累计档量、价序、精度与授权上限", () => {
  expect(decodeLadder(json(book), btc)).toEqual(book);
  expect(decodeLadder(json({ ...book, buy: [] }), btc).sell).toEqual(book.sell);
  for (const changed of [
    { pair: "ETH/USDT" },
    { source: " " },
    { source: "A".repeat(129) },
    { source: "A\n" },
    { serverTime: later, expiresAt: now },
    { maxDeviationBps: "10001" },
    { maxDeviationBps: "1.0" },
    { maxDeviationBps: "-1" },
    { serial: "." },
    { sell: [], buy: [] },
    { buy: [...book.buy, ...book.buy] },
    { buy: [row, row] },
    { buy: [...book.buy, { ...row, quantity: "1" }] },
    { sell: [...book.sell, { ...row, quantity: "1" }] },
  ])
    expect(() => decodeLadder(json({ ...book, ...changed }), btc)).toThrow();
  for (const change of [
    { price: "0" },
    { price: "01" },
    { quantity: "0" },
    { quantity: "0.000000001" },
    { price: "1.234" },
    { price: "1".repeat(39) },
    { indicative: "0" },
    { indicative: "-1" },
    { price: 99 },
  ])
    expect(() => decodeLadder(json({ ...book, buy: [{ ...row, ...change }] }), btc)).toThrow();
});
test("手工派生报价仅提交白名单和原账户，拒绝非正数量、单价或空理由", () => {
  const change = {
    targetId: "A",
    quoteId: "Q-71",
    quantity: "0.10",
    price: "70085.00",
    reason: "  约定费率  ",
  };
  const issue = (data: Partial<typeof change>) => encodeManual({ ...change, ...data }, "A", btc);
  expect(JSON.parse(issue({}))).toEqual({ ...change, reason: "约定费率" });
  for (const data of [
    { targetId: "B" },
    { quoteId: "/" },
    { quantity: "0" },
    { price: "0" },
    { reason: " " },
    { reason: "a".repeat(121) },
  ])
    expect(() => issue(data)).toThrow();
  expect(() => encodeManual({ ...change, targetId: "/" }, "/", btc)).toThrow();
  expect(JSON.parse(encodeHalt("H1"))).toEqual({ commandId: "H1" });
  expect(() => encodeHalt("H/1")).toThrow();
});
test("控制指令与执行端集合一一对应，停发回执不可缺毫秒时间", () => {
  for (const state of [running, { ...running, requestedAt: now }, stop, halt("X", false)])
    expect(decodeControl(json(state))).toEqual(state);
  for (const state of [
    { ...running, commandId: "X" },
    { ...stop, commandId: "" },
    { ...stop, required: [], nodes: [] },
    { ...stop, required: ["A", "A"] },
    { ...stop, nodes: [stop.nodes[0], stop.nodes[0]] },
    { ...stop, required: ["A", "C"] },
    { ...stop, nodes: [stop.nodes[0]] },
    { ...stop, nodes: running.nodes.map((row) => ({ ...row, state: "STOPPED" })) },
    { ...stop, phase: "OK" },
    { ...stop, requestedAt: "2026-02-29T13:00:00.000Z" },
    { ...stop, requestedAt: "2026-13-01T13:00:00.000Z" },
    { ...stop, revision: "0" },
  ])
    expect(() => decodeControl(json(state))).toThrow();
});
test("持仓保留有符号金额，余额缺项即未知，外单待核实时不可再次发送", () => {
  const snapshot = decodeRisk(json(snap));
  expect(snapshot.balances).toEqual([{ ...snap.balances[0], broker: null }]);
  // A server from before the wallet books sends neither column. Unknown, never zero.
  const { custody: _c, client: _d, ...earlier } = snap.balances[0] as Record<string, string>;
  expect(decodeRisk(json({ ...snap, balances: [earlier] })).balances).toEqual([
    { ...earlier, broker: null, custody: null, client: null },
  ]);
  expect(snapshot.positions).toEqual(snap.positions);
  expect(snapshot.aggregate).toEqual(snap.aggregate);
  const { externalOrderId: _x, ...pending } = position;
  const base = { ...pending, since: snap.asOf, pending: "0" };
  expect(
    decodeRisk(json({ ...snap, expiresAt: snap.asOf, positions: [base] })).positions[0]
      ?.externalOrderId,
  ).toBeUndefined();
  expect(
    decodeRisk(json({ ...snap, positions: [{ ...base, reason: "DUE", sendable: "1" }] }))
      .positions[0]?.reason,
  ).toBe("DUE");
  for (const changed of [
    { asOf: later, serverTime: now },
    { expiresAt: "unknown" },
    { aggregate: undefined },
    { balances: [...snap.balances, ...snap.balances] },
    { balances: [{ asset: "btc" }] },
    { balances: [{ asset: "BTC", broker: null }] },
    { positions: [snap.positions[0], snap.positions[0]] },
  ])
    expect(() => decodeRisk(json({ ...snap, ...changed }))).toThrow();
  for (const changed of [
    { pair: "BTC-USD" },
    { net: "-0.00" },
    { pending: "-1" },
    { band: "-0.001" },
    { reason: "UNVERIFIED", externalOrderId: "invalid/" },
    { sendable: "1" },
    { reason: "WAITING", pending: "0" },
    { reason: "WAITING", pending: "0", dueAt: later, sendable: "1" },
    { dueAt: now, since: later, pending: "0" },
    { side: "BOTH" },
  ])
    expect(() =>
      decodeRisk(
        json({ ...snap, asOf: now, serverTime: later, positions: [{ ...position, ...changed }] }),
      ),
    ).toThrow();
});
test("缺少风控事实保留未知，禁止推断为零，等待时间可独立存在", () => {
  const absent = {
    ...position,
    band: undefined,
    limit: undefined,
    unrealized: undefined,
    since: undefined,
    sendable: undefined,
  };
  const snapshot = decodeRisk(
    json({
      ...snap,
      asOf: now,
      serverTime: later,
      aggregate: { asset: "USDT" },
      positions: [
        absent,
        {
          ...absent,
          pending: "0",
          reason: "WAITING",
          pair: "ETH/USDT",
          dueAt: later,
          externalOrderId: undefined,
        },
      ],
    }),
  );
  expect(snapshot.aggregate).toEqual({
    asset: "USDT",
    exposure: null,
    limit: null,
    combined: null,
  });
  expect(snapshot.positions[0]).toMatchObject({
    band: null,
    limit: null,
    unrealized: null,
    since: null,
    sendable: null,
  });
  expect(snapshot.positions[1]?.dueAt).toBe(later);
  expect(() => decodeRisk(json({ ...snap, positions: [{ ...absent, sendable: null }] }))).toThrow();
});

test("在途始于计划或派发，原持仓到期可更早，部分成交不延长时限", () => {
  const since = "2026-12-12T13:00:01.000Z";
  const asOf = "2026-12-12T13:00:02.000Z";
  for (const [pending, externalOrderId] of [
    ["0.05", undefined],
    ["0.05", "H-1"],
    ["0.03", "H-1"],
  ] as const) {
    const row = {
      ...position,
      pending,
      net: `-${pending}`,
      externalOrderId,
      since,
      dueAt: now,
      sendable: "0",
    };
    const frame = { ...snap, asOf, serverTime: later, expiresAt: now, positions: [row] };
    expect(decodeRisk(json(frame)).positions).toEqual([row]);
  }
});

test("在途数量、时间和原因必须一致，快照不能有未来起点或待核增发", () => {
  const row = { ...position, since: now, dueAt: now };
  const read = (patch: Record<string, unknown>) =>
    decodeRisk(json({ ...snap, asOf: now, serverTime: later, positions: [{ ...row, ...patch }] }));
  expect(read({}).positions[0]).toEqual(row);
  expect(read({ dueAt: later }).positions[0]?.dueAt).toBe(later);
  expect(
    read({ pending: "0.00", reason: "WAITING", externalOrderId: undefined }).positions[0]?.dueAt,
  ).toBe(now);
  const before = "2026-12-12T12:59:59.999Z";
  for (const change of [
    { since: later, dueAt: later },
    { since: later, dueAt: undefined },
    { since: later, pending: "0", reason: "DUE", dueAt: later },
    { pending: "0.000000000000000001", reason: "DUE", sendable: "1" },
    { since: "invalid" },
    { dueAt: "invalid" },
    { sendable: "0.001" },
    { reason: "DUE", sendable: "0.001" },
    { reason: "OVER_BAND" },
    { reason: "WAITING", dueAt: later },
    { pending: "0", reason: "WAITING", since: before, dueAt: before },
    { pending: "0", reason: "DUE", dueAt: before },
  ])
    expect(() => read(change)).toThrow();
});

test("交易员按币种净头寸保留符号和精度，缺省不推零，不复用交易所余额", () => {
  const valid = {
    asset: "BTC",
    net: "-9007199254740993.123456789123456789",
    venue: "2",
    margin: "1",
    custody: "100",
    client: "-100",
  };
  const decode = (balances: unknown[]) => decodeRisk(json({ ...snap, balances })).balances;
  expect(decode([valid, { asset: "USD", net: "0" }, { asset: "EUR", venue: "3" }])).toEqual([
    { ...valid, bank: null, broker: null },
    {
      asset: "USD",
      net: "0",
      bank: null,
      venue: null,
      broker: null,
      margin: null,
      custody: null,
      client: null,
    },
    {
      asset: "EUR",
      net: null,
      bank: null,
      venue: "3",
      broker: null,
      margin: null,
      custody: null,
      client: null,
    },
  ]);
  for (const net of [null, 0, "-0", "-0.00", "1e-2", "1.0000000000000000001", "9".repeat(39)]) {
    expect(() => decode([{ ...valid, net }])).toThrow();
  }
});

import * as wire from "@lpmm/contracts/operations";
import { contains, NoReadAccess, TraceChanged, useSnapshot } from "@lpmm/operations/queries";
import { act, renderHook, waitFor } from "@testing-library/react";
import { expect, test, vi } from "vitest";
import sample from "../../../../test/fixtures/operations.json";
import {
  continued,
  cursorFor,
  execution,
  firstOrder,
  legsOf,
  noFills,
  other,
  tracePages,
  windowOf,
} from "../../../../test/tracePages";
import { monitoring } from "../../src/live/monitoring";
import { operator, reply } from "../operator";

const signal = new AbortController().signal;
const query = "H-7016";
function read(...pages: unknown[]) {
  const client = operator();
  for (const page of pages) client.request.mockResolvedValueOnce(reply(page));
  return monitoring(client).trace(query, signal);
}
test("分页追溯允许不等宽切片，合并断开的同一张外单，不吞空单，保留首页原始时点", async () => {
  const client = operator(),
    frames = tracePages();
  for (const frame of frames) client.request.mockResolvedValueOnce(reply(frame));
  const report = await monitoring(client).trace(query, signal);
  expect(report).not.toHaveProperty("page");
  expect(report).toMatchObject({
    revision: frames[0].revision,
    asOf: frames[0].asOf,
    expiresAt: frames[0].expiresAt,
    serverTime: frames[0].serverTime,
    entries: sample.trace.entries,
    evidence: sample.trace.evidence,
    legs: legsOf(
      [{ ...firstOrder, fills: [...firstOrder.fills, ...continued.fills] }, noFills],
      [other],
    ),
  });
  expect(report?.batch?.cursor).toContain("仅含批次摘要");
  expect(
    client.request.mock.calls.map(([path, options]) => [path, options?.query?.toString() ?? ""]),
  ).toEqual(
    ["", ...[1, 3, 5].map((n) => `cursor=${cursorFor(n)}`)].map((value) => [
      "/traces/H-7016",
      value,
    ]),
  );
});

test("窗口严格按槽位计数，拒绝断号、游标混用和未裁剪的对账材料", () => {
  const [start, middle, lines, end] = tracePages();
  for (const frame of [start, middle, lines, end])
    expect(wire.trace(frame).page).toEqual(frame.page);
  for (const change of [
    { snapshot: "a".repeat(63) },
    { snapshot: "A".repeat(64) },
    { offset: -1 },
    { take: 0 },
    { take: 401 },
    { take: 0.5 },
    { take: "1" },
    { total: 2 ** 31 },
    { total: 0 },
    { total: 4 },
    { total: 8 },
    { orderCount: 0 },
    { orderCount: 1 },
    { orderCount: 5 },
    { orderCount: null },
    { fillCount: 5 },
    { entryCount: -1 },
    { evidenceCount: undefined },
    { nextCursor: "" },
    { nextCursor: "T.F1.1" },
    { nextCursor: cursorFor(2) },
    { nextCursor: cursorFor(1).replace("T.", "L.") },
    { nextCursor: cursorFor(1).replace(".1.", ".01.") },
    { nextCursor: cursorFor(1).replace("b", "B") },
    { nextCursor: `${cursorFor(1)}a` },
    { extra: 0 },
  ])
    expect(
      () => wire.trace({ ...start, page: { ...start.page, ...change } }),
      JSON.stringify(change),
    ).toThrow();
  for (const bad of [
    { ...start, page: null },
    { ...start, legs: [] },
    { ...start, legs: legsOf([]) },
    { ...start, page: { ...start.page, fillCount: 0, orderCount: 3 } },
    { ...start, asOf: start.expiresAt },
    { ...start, expiresAt: start.asOf },
    { ...start, batch: sample.trace.batch },
    { ...start, batch: { ...sample.trace.batch, summaryOnly: true } },
    { ...start, batch: { ...start.batch, cursors: sample.batch.cursors } },
    { ...lines, entries: [] },
    { ...lines, evidence: end.evidence },
    { ...end, page: { ...end.page, nextCursor: cursorFor(6) } },
    { ...end, page: { ...end.page, take: 2 } },
    { ...end, entries: lines.entries, evidence: [] },
  ])
    expect(() => wire.trace(bad)).toThrow();
  const encoded = JSON.stringify(start);
  expect(() =>
    wire.read(wire.trace, encoded.replace('"offset":0', '"offset":0,"offset":0')),
  ).toThrow();
  expect(() => wire.read(wire.trace, encoded.padEnd(65537))).toThrow();
});

test("大于 64 KiB 的完整订单跨三页重组，单个响应仍受 64 KiB 约束", async () => {
  const [start] = tracePages(),
    frames = [];
  const fills = Array.from({ length: 1000 }, (_, n) => ({
    ...execution(`TRADE-${n}`),
    quantity: "0.00004",
  }));
  let offset = 0;
  for (const take of [400, 333, 267]) {
    const end = offset + take;
    const page = {
      ...windowOf(offset, take),
      total: 1000,
      orderCount: 1,
      fillCount: 1000,
      entryCount: 0,
      evidenceCount: 0,
      nextCursor: end === 1000 ? "" : cursorFor(end),
    };
    const frame = {
      ...start,
      batch: null,
      legs: legsOf([{ ...firstOrder, fills: fills.slice(offset, end) }]),
      page,
    };
    expect(new TextEncoder().encode(JSON.stringify(frame)).length).toBeLessThanOrEqual(65536);
    frames.push(frame);
    offset = end;
  }
  const report = await read(...frames);
  expect(new TextEncoder().encode(JSON.stringify(report)).length).toBeGreaterThan(65536);
  expect(report?.legs[0]?.external).toEqual([{ ...firstOrder, fills }]);
  const client = operator();
  client.request
    .mockResolvedValueOnce(reply(frames[0]))
    .mockResolvedValueOnce({ status: 200, body: JSON.stringify(frames[1]).padEnd(65537) });
  await expect(monitoring(client).trace(query, signal)).rejects.toThrow();
  expect(client.request).toHaveBeenCalledTimes(2);
});

test("只合并紧邻且同腿同头的非空成交，拒绝同页重复、空单重现、变更合并头及倒退到已结束腿", async () => {
  const [first, second, third, last] = tracePages();
  const changed = { ...continued, venue: "OTHER" };
  const empty = { ...firstOrder, fills: [] };
  const reverse = (row: object) => Object.fromEntries(Object.entries(row).reverse());
  const reordered = {
    ...second,
    legs: legsOf([continued, noFills]).map((leg) => ({
      ...leg,
      external: leg.external.map(reverse),
    })),
  };
  expect(await read(first, reverse(reordered), third, last)).toMatchObject({
    orderId: first.orderId,
  });
  const sibling = { ...other, fills: firstOrder.fills };
  expect(
    (await read(first, second, { ...third, legs: legsOf([], [sibling]) }, last))?.legs[1]
      ?.external[0]?.fills,
  ).toEqual(firstOrder.fills);
  for (const [a, b, c] of [
    [first, { ...second, legs: legsOf([firstOrder, noFills]) }, third],
    [first, { ...second, legs: legsOf([changed, noFills]) }, third],
    [{ ...first, legs: legsOf([empty]) }, second, third],
    [first, { ...second, legs: legsOf([empty, noFills]) }, third],
    [first, { ...second, legs: legsOf([continued, { ...noFills, id: firstOrder.id }]) }, third],
    [first, second, { ...third, legs: legsOf([noFills]) }],
    [first, second, { ...third, legs: legsOf([continued]) }],
    [first, second, { ...third, legs: legsOf([], [continued]) }],
    [
      first,
      { ...second, legs: legsOf([continued], [noFills]) },
      { ...third, legs: legsOf([other]) },
    ],
  ])
    await expect(read(a, b, c, last)).rejects.toThrow();
});

test("分页清单、所有腿头、批次摘要和查询时点逐页核实，不能仅与第一页比较时间", async () => {
  const [first, second, third, last] = tracePages();
  for (const change of [
    { page: undefined },
    { page: { ...third.page, snapshot: "c".repeat(64) } },
    { page: { ...third.page, orderCount: 4 } },
    { page: { ...third.page, fillCount: 4 } },
    { page: { ...third.page, total: 7, entryCount: 2 } },
    { legs: [...third.legs].reverse() },
    { legs: third.legs.map((leg, i) => (i ? leg : { ...leg, price: "1" })) },
    { batch: null },
    { batch: { ...third.batch, findingCount: "3" } },
    { batch: { ...third.batch, asOf: third.expiresAt } },
    { batch: { ...third.batch, checks: [...third.batch.checks].reverse() } },
    { party: "OTHER" },
    { quoteId: "Q-NEW" },
    { filledAt: first.asOf },
    { orderId: "O-NEW" },
    { revision: "4" },
    { asOf: first.asOf },
    { expiresAt: first.expiresAt },
  ])
    await expect(
      read(first, second, { ...third, ...change }, last),
      JSON.stringify(change),
    ).rejects.toThrow();
  await expect(
    read(first, { ...second, serverTime: second.expiresAt }, third, last),
  ).rejects.toThrow();
  await expect(read(first, first, second, third, last)).rejects.toThrow();
  await expect(read(second, third, last)).rejects.toThrow();
  await expect(read(first, third, last)).rejects.toThrow();
  await expect(read(first, sample.trace)).rejects.toThrow();
  await expect(
    read(
      ...tracePages().map((row) => ({
        ...row,
        legs: row.legs.map((leg) => ({ ...leg, id: "L-2088" })),
      })),
    ),
  ).rejects.toThrow();
  await expect(
    read(
      ...tracePages().map((row) => ({
        ...row,
        batch: { ...row.batch, checks: row.batch.checks.concat(row.batch.checks) },
      })),
    ),
  ).rejects.toThrow();
  for (const change of [{ orderCount: 4 }, { fillCount: 4 }])
    await expect(
      read(...tracePages().map((row) => ({ ...row, page: { ...row.page, ...change } }))),
    ).rejects.toThrow();
});

test("空外单清单和仅资金的授权裁剪正常读取，分录或凭据跨页重号拒绝", async () => {
  const [start] = tracePages();
  const cash = { ...sample.trace.evidence[0], id: "J-CASH-81" };
  const line = sample.trace.entries[0];
  const frames = Array.from({ length: 4 }, (_, offset) => ({
    ...start,
    batch: null,
    legs: legsOf([]),
    entries: offset < 2 ? [{ ...line, id: `J-${offset + 1}` }] : [],
    evidence: offset >= 2 ? [{ ...cash, id: `J-CASH-${offset + 1}` }] : [],
    page: {
      ...windowOf(offset, 1),
      total: 4,
      orderCount: 0,
      fillCount: 0,
      entryCount: 2,
      evidenceCount: 2,
      nextCursor: offset === 3 ? "" : cursorFor(offset + 1),
    },
  }));
  const cashOnly = operator({
    role: "ops-reader",
    grants: ["OPS_ALL_ACCOUNTS", "OPS_ALL_PARTIES", "RISK_READ", "CASH_READ"],
  });
  for (const row of frames) cashOnly.request.mockResolvedValueOnce(reply(row));
  expect((await monitoring(cashOnly).trace(start.orderId, signal))?.entries).toHaveLength(2);
  const [a, b, c, d] = frames;
  if (!a || !b || !c || !d) throw new Error("资金页夹具缺失");
  await expect(read(a, { ...b, entries: a.entries }, c, d)).rejects.toThrow();
  await expect(read(a, b, c, { ...d, evidence: c.evidence })).rejects.toThrow();
  const noTrades = {
    ...a,
    page: { ...a.page, total: 1, entryCount: 1, evidenceCount: 0, nextCursor: "" },
  };
  expect((await read(noTrades))?.entries).toEqual(noTrades.entries);
  expect(
    wire.trace({ ...a, page: { ...a.page, total: 2147483647, entryCount: 2147483645 } }).page
      ?.total,
  ).toBe(2147483647);
});

test("续页不得泄露隐藏的外单、现金、凭证或对账批次，裁剪按当前权限逐页执行", async () => {
  const scope = ["OPS_ALL_ACCOUNTS", "OPS_ALL_PARTIES", "RISK_READ"];
  const [a, b, c, d] = tracePages();
  for (const [grants, first] of [
    [[...scope, "CASH_READ"], { ...a, batch: null }],
    [[...scope, "EXTERNAL_READ"], { ...a, batch: null }],
    [[...scope, "CASH_READ", "EXTERNAL_READ"], a],
    [
      [...scope, "CASH_READ", "EXTERNAL_READ", "RECON_READ"],
      { ...a, batch: { ...a.batch, entity: "WRONG" } },
    ],
  ] as const) {
    const client = operator({ grants: [...grants] });
    client.request.mockResolvedValueOnce(reply(first));
    await expect(monitoring(client).trace(query, signal)).rejects.toThrow();
    expect(client.request).toHaveBeenCalledTimes(1);
  }
  const external = operator({ grants: [...scope, "EXTERNAL_READ"] });
  const trimmed = [a, b, { ...c, entries: [] }, { ...d }].map((row, i) => ({
    ...row,
    batch: null,
    page: {
      ...row.page,
      total: 5,
      entryCount: 0,
      ...(i === 2 && { take: 1, nextCursor: cursorFor(4) }),
      ...(i === 3 && { offset: 4 }),
    },
  }));
  for (const row of trimmed) external.request.mockResolvedValueOnce(reply(row));
  expect((await monitoring(external).trace(query, signal))?.evidence).toEqual(d.evidence);
  for (const row of trimmed.slice(0, -1)) external.request.mockResolvedValueOnce(reply(row));
  external.request.mockResolvedValueOnce(
    reply({ ...trimmed[3], evidence: [{ ...d.evidence[0], id: "J-CASH-81" }] }),
  );
  await expect(monitoring(external).trace(query, signal)).rejects.toThrow();
});

test("清单固定本轮主体、授权版本和未过期会话，取消、失权、换人均不继续请求", async () => {
  const [first, second] = tracePages();
  for (const patch of [
    { authorizationVersion: "4" },
    { organization: "OTHER" },
    { principal: "OP-2" },
    { grants: [] },
    { role: "ops-reader" },
  ] as const) {
    const client = operator();
    client.request.mockResolvedValueOnce(reply(first)).mockImplementationOnce(async () => {
      client.profile = { ...client.profile, ...patch };
      return reply(second);
    });
    await expect(monitoring(client).trace(query, signal)).rejects.toBeInstanceOf(NoReadAccess);
    expect(client.request).toHaveBeenCalledTimes(2);
  }
  for (const patch of [
    { grants: ["RISK_READ"] },
    { expiresAt: first.asOf.replace("2026", "2020") },
  ]) {
    const denied = operator(patch);
    await expect(monitoring(denied).trace(query, signal)).rejects.toBeInstanceOf(NoReadAccess);
    expect(denied.request).not.toHaveBeenCalled();
  }
  const expired = operator();
  const clock = vi.spyOn(Date, "now");
  expired.request.mockResolvedValueOnce(reply(first)).mockImplementationOnce(async () => {
    clock.mockReturnValue(Date.parse(expired.profile.expiresAt));
    return reply(second);
  });
  try {
    await expect(monitoring(expired).trace(query, signal)).rejects.toBeInstanceOf(NoReadAccess);
    expect(expired.request).toHaveBeenCalledTimes(2);
  } finally {
    clock.mockRestore();
  }
  const abort = new AbortController(),
    client = operator();
  client.request.mockImplementationOnce(async () => {
    abort.abort();
    return reply(first);
  });
  await expect(monitoring(client).trace(query, abort.signal)).rejects.toThrow();
  expect(client.request).toHaveBeenCalledTimes(1);
});

test("续页的缺失、冲突与拒绝读取不能返回首页或复用旧账", async () => {
  const [first] = tracePages();
  for (const status of [403, 404, 409, 500]) {
    const client = operator();
    client.request
      .mockResolvedValueOnce(reply(first))
      .mockResolvedValueOnce(reply(sample.issue, status));
    const attempt = monitoring(client).trace(query, signal);
    if (status === 404) expect(await attempt).toBeUndefined();
    else await expect(attempt).rejects.toThrow();
    expect(client.request).toHaveBeenCalledTimes(2);
  }
});

test("旧版完整结果曾可见，续页版本冲突时清屏并提示刷新原编号", async () => {
  const client = operator(),
    gateway = monitoring(client);
  const [first] = tracePages();
  const fetch = (s: AbortSignal) => gateway.trace(query, s);
  client.request
    .mockResolvedValueOnce(reply(sample.trace))
    .mockResolvedValueOnce(reply(first))
    .mockResolvedValueOnce(reply(sample.issue, 409));
  const screen = renderHook(() => useSnapshot(fetch));
  await waitFor(() => expect(screen.result.current.snapshot?.orderId).toBe(sample.trace.orderId));
  await act(async () => screen.result.current.refresh());
  expect(screen.result.current.issue).toMatch(/追溯资料已变化.*原编号/);
  expect(screen.result.current.snapshot).toBeUndefined();
  client.request
    .mockResolvedValueOnce(reply(first))
    .mockResolvedValueOnce(reply(sample.issue, 409));
  await expect(fetch(signal)).rejects.toBeInstanceOf(TraceChanged);
});

test("查询以完整结果核对关联，超长的同一单成交清单不展开成函数参数", async () => {
  const report = await read(...tracePages());
  if (!report) throw new Error("追溯缺失");
  for (const id of ["E-419", "H-7016", "J-CASH-83", "V-882", "L-2088-FX", "B-801"])
    expect(contains(report, id)).toBe(true);
  const leg = report.legs[0],
    source = leg?.external[0];
  if (!leg || !source) throw new Error("缺少外单");
  const order = { ...source, fills: Array(160000).fill(source.fills[0]).concat(continued.fills) };
  const large = { ...report, legs: [{ ...leg, external: [order] }] };
  expect(contains(large, "E-419")).toBe(true);
  expect(contains(large, "E-OTHER")).toBe(false);
});

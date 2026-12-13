import * as api from "@lpmm/contracts/operations";
import { Ambiguous, NoReadAccess } from "@lpmm/operations/queries";
import { expect, test } from "vitest";
import sample from "../../../../test/fixtures/operations.json";
import {
  closedReview,
  freshRisk,
  reversed,
  scopedTrace,
  unbooked,
  wide,
} from "../../../../test/opsBusiness";
import { verifyLedger } from "../../src/live/Cash";
import { monitoring } from "../../src/live/monitoring";
import { destination, menu } from "../../src/live/navigation";
import { checkBatch } from "../../src/live/Reconciliation";
import { checkCase } from "../../src/live/Review";
import { verifyTerms } from "../../src/live/Settlement";
import { operator, reply } from "../operator";

const signal = new AbortController().signal;
test("授权必须兼顾当前法人全部机构与账务范围，只读角色不能扩大读取范围", () => {
  for (const grants of [
    ["RISK_READ", "RECON_READ", "EXTERNAL_READ"],
    ["OPS_ALL_PARTIES", "RISK_READ"],
    ["OPS_ALL_ACCOUNTS", "EXTERNAL_READ"],
  ])
    expect(menu(operator({ grants }))).toEqual([]);
  expect(menu(operator({ grants: [...wide, "RISK_READ"] })).map((row) => row.tool)).toEqual([
    "watch",
    "trace",
  ]);
  expect(destination([], { operationId: "A", page: "settings" })).toBeUndefined();
});
test("无评估或已过时风险仍保留未知，不可信版本、重复持仓与待核实正新增拒绝显示", async () => {
  const client = operator(),
    gateway = monitoring(client);
  const item = sample.risk.positions[0];
  client.request
    .mockResolvedValueOnce(reply(sample.risk))
    .mockResolvedValueOnce(reply(freshRisk))
    .mockResolvedValueOnce(
      reply({
        ...sample.risk,
        positions: [{ ...item, reason: "DUE", pending: "0.0", sendable: "1" }],
      }),
    )
    .mockResolvedValueOnce(reply({}, 404))
    .mockResolvedValueOnce(reply({}, 403));
  expect((await gateway.risk(signal))?.aggregate.exposure).toBeNull();
  const waiting = (await gateway.risk(signal))?.positions[0];
  expect(waiting?.dueAt).toBe(sample.risk.expiresAt);
  expect(waiting?.externalOrderId).toBeUndefined();
  expect((await gateway.risk(signal))?.positions[0]?.sendable).toBe("1");
  expect(await gateway.risk(signal)).toBeUndefined();
  await expect(gateway.risk(signal)).rejects.toBeInstanceOf(NoReadAccess);
  for (const positions of [
    [item, item],
    [{ ...item, sendable: "1" }],
    [{ ...item, reason: "DUE", sendable: "0.2" }],
    [{ ...item, reason: "WAITING" }],
  ]) {
    client.request.mockResolvedValueOnce(reply({ ...sample.risk, positions }));
    await expect(gateway.risk(signal)).rejects.toThrow();
  }
});
test("订单穿透校验关联、授权与对账归属，歧义编号拒绝擅自匹配", async () => {
  const client = operator(),
    gateway = monitoring(client);
  await expect(gateway.trace("../", signal)).rejects.toThrow();
  expect(client.request).not.toHaveBeenCalled();
  const read = (value: unknown, status = 200) => {
    client.request.mockResolvedValueOnce(reply(value, status));
    return gateway.trace("O-2088", signal);
  };
  expect(await read({}, 404)).toBeUndefined();
  await expect(read(sample.issue, 409)).rejects.toBeInstanceOf(Ambiguous);
  await expect(read({ ...sample.issue, code: "OTHER" }, 409)).rejects.toThrow();
  await expect(
    read({ ...sample.trace, batch: { ...sample.batch, entity: "other" } }),
  ).rejects.toThrow();
  const empty = await read({
    ...sample.trace,
    batch: { ...sample.batch, cursors: [] },
    legs: sample.trace.legs.map((leg) => ({
      ...leg,
      external: leg.external.map((row) => ({ ...row, lastEvent: null })),
    })),
  });
  expect(empty?.batch?.cursor).toBe("未知");
  expect(empty?.legs[0]?.external[0]?.lastEvent).toBe("未知");
  expect(empty?.batch?.checks.map((item) => item.state)).toEqual([
    "MATCHED",
    "DIFFERENCE",
    "UNVERIFIED",
  ]);
  const other = operator({ grants: [...wide, "RISK_READ"] }),
    limited = monitoring(other);
  for (const data of [
    sample.trace,
    { ...sample.trace, batch: null },
    { ...scopedTrace, entries: sample.trace.entries },
    { ...scopedTrace, evidence: sample.trace.evidence },
  ]) {
    other.request.mockResolvedValueOnce(reply(data));
    await expect(limited.trace("O-2088", signal)).rejects.toThrow();
  }
  other.request.mockResolvedValueOnce(reply(scopedTrace));
  expect((await limited.trace("O-2088", signal))?.batch).toBeNull();
  for (const [grant, id] of [
    ["CASH_READ", "J-CASH-81"],
    ["EXTERNAL_READ", "V-882"],
  ] as const) {
    const scoped = operator({ grants: [...wide, "RISK_READ", grant] });
    const data = (id: string) => ({
      ...scopedTrace,
      evidence: sample.trace.evidence.map((v) => ({ ...v, id })),
    });
    scoped.request
      .mockResolvedValueOnce(reply(data(id)))
      .mockResolvedValueOnce(reply(data("unrelated")));
    const gateway = monitoring(scoped);
    expect((await gateway.trace("O-2088", signal))?.evidence[0]?.id).toBe(id);
    await expect(gateway.trace("O-2088", signal)).rejects.toThrow();
  }
});
test("收付列表按法人、业务键、原凭证、方向、币种和金额核对冲正关系", () => {
  const data = api.cashPage(sample.cashPage),
    original = sample.posted.journal,
    source = sample.cashPage.sources[0];
  const check = (changed: unknown) => verifyLedger(api.cashPage(changed), "ORG1");
  for (const current of [
    data,
    reversed,
    {
      ...data,
      sources: [{ ...source, purpose: "DELIVERY", direction: "OUT" }],
      journal: [{ ...original, debit: original.credit, credit: original.debit }],
    },
    unbooked,
    { ...unbooked, sources: [{ ...source, purpose: "DELIVERY", direction: "OUT", related: "" }] },
  ])
    check(current);
  for (const patch of [
    { entity: "other" },
    { amount: "1.111" },
    { direction: "OUT" },
    { purpose: "DELIVERY" },
    { related: "" },
    { proof: "other" },
  ])
    expect(() => check({ ...data, sources: [{ ...source, ...patch }] })).toThrow();
  for (const patch of [
    { source: "unknown" },
    { asset: "HKD" },
    { amount: "1" },
    { proof: "wrong" },
    { debit: "OTHER" },
    { debit: "" },
    { credit: " " },
    { reverses: "not-allowed" },
  ])
    expect(() => check({ ...data, journal: [{ ...original, ...patch }] })).toThrow();
  const corrected = reversed.journal[1];
  for (const journal of [
    [original, original],
    [original, { ...corrected, proof: "other" }],
    [original, { ...corrected, debit: "OTHER" }],
    [original, { ...corrected, credit: "OTHER" }],
    [original, { ...corrected, reverses: "other" }],
    [...reversed.journal, { ...original, id: "another" }],
  ])
    expect(() => check({ ...data, journal })).toThrow();
});
test("对账差异必须属于同一法人及批次，不允许计数和明细错位", () => {
  const item = api.batch(sample.batch);
  checkBatch(item, item.id, "ORG1");
  for (const patch of [
    { id: "OTHER" },
    { entity: "OTHER" },
    { findingCount: "0" },
    { findings: sample.batch.findings.map((row) => ({ ...row, batch: "B-900" })) },
  ])
    expect(() => checkBatch(api.batch({ ...item, ...patch }), item.id, "ORG1")).toThrow();
});
test("外单占用含在途与已释放，待核查时可新增只能未知或零", () => {
  const check = (value: unknown) => checkCase(api.reviewCase(value), "H-7016");
  check(sample.reviewCase);
  check(closedReview);
  check({ ...sample.reviewCase, sendable: "0" });
  check({ ...sample.reviewCase, state: "OPEN", sendable: "0" });
  expect(() => check({ ...sample.reviewCase, state: "OPEN", sendable: "0.1" })).toThrow();
  for (const patch of [
    { externalId: "H-8" },
    { held: "0.07" },
    { sendable: "1" },
    { fills: [...sample.reviewCase.fills, ...sample.reviewCase.fills] },
  ])
    expect(() => check({ ...sample.reviewCase, ...patch })).toThrow();
});
test("核销上限不得超过同币种净额，双侧都无余量才能结清", () => {
  const book = sample.obligation,
    source = book.sources[0];
  const check = (row: unknown) => verifyTerms(api.obligation(row), book.id);
  check(book);
  check({
    ...book,
    allocations: [],
    sources: [
      {
        ...source,
        direction: "OUT",
        purpose: "DELIVERY",
        asset: "BTC",
        scale: 8,
        amount: "0.1",
        remaining: "0.1",
        maximum: "0.1",
      },
    ],
  });
  check({
    ...book,
    state: "CLOSED",
    allocations: [],
    sources: [],
    incoming: { ...book.incoming, settled: "7009.00", open: "0" },
    outgoing: { ...book.outgoing, settled: "0.10", open: "0" },
  });
  for (const patch of [
    { id: "S-5" },
    { state: "CLOSED" },
    { incoming: { ...book.incoming, settled: "0" } },
  ])
    expect(() => check({ ...book, ...patch })).toThrow();
  for (const patch of [
    { amount: "1" },
    { remaining: "100", maximum: "101" },
    { maximum: "4010" },
    { maximum: "5000", remaining: "6000" },
    { asset: "HKD" },
    { scale: 0, maximum: "1.2" },
  ])
    expect(() => check({ ...book, sources: [{ ...source, ...patch }] })).toThrow();
});

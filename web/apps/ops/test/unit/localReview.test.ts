import type { Identity } from "@lpmm/operations/configuration";
import type { ReviewRequest } from "@lpmm/operations/review";
import { expect, test, vi } from "vitest";
import { localReview } from "../../src/localReview";
import { localMonitoring } from "../../src/monitoring";

const identity: Identity = {
  role: "operator",
  principal: "OP-9",
  authorizationVersion: "3",
  write: ["EXTERNAL_REVIEW"],
};
const request: ReviewRequest = {
  operationId: "OP-1",
  expectedVersion: "3",
  externalId: "H-7016",
  proof: "V-419",
  reason: " 核实场所明细 ",
};
const service = () => localReview(identity, () => true, vi.fn());
const signal = new AbortController().signal;

test("核查必须有授权、同一原单、已验证凭据与原因", async () => {
  for (const user of [{ ...identity, role: "ops-reader" } as const, { ...identity, write: [] }]) {
    const { gateway } = localReview(user, () => true, vi.fn());
    expect((await gateway.save(request)).result.status).toBe("denied");
  }
  const { gateway, arrive } = service();
  expect(await gateway.inspect("H-7017")).toBeUndefined();
  expect(arrive("NOT-FOUND")).toBe("invalid");
  for (const [i, changed] of [
    { operationId: "?" },
    { reason: " " },
    { externalId: "H-2" },
    { proof: "FAKE" },
    { proof: "V-MISMATCH" },
  ].entries()) {
    expect(
      (await gateway.save({ ...request, operationId: `DOC-${i}`, ...changed })).result.status,
    ).toBe("invalid");
  }
  expect((await gateway.save({ ...request, proof: "V-418" })).result.status).toBe("duplicate");
  expect(gateway.current().external).toMatchObject({
    confirmed: "0.04",
    held: "0.06",
    revision: "3",
  });
});
test("查证查空与回执遗失均保留原号，重放不重复，撤权后禁止读取", async () => {
  let active = true;
  const { gateway, choose } = localReview(identity, () => active, vi.fn());
  choose("empty");
  expect(await gateway.inspect(request.externalId)).toBeUndefined();
  expect(gateway.current().external.held).toBe("0.06");
  expect((await gateway.inspect(request.externalId))?.checkedAt).toContain("13:09");
  expect(await gateway.lookup("NOT-YET")).toBeUndefined();
  choose("lost");
  await expect(gateway.save(request)).rejects.toThrow();
  const result = await gateway.lookup("OP-1");
  expect(result?.result).toMatchObject({
    status: "saved",
    current: { external: { state: "FILLED", held: "0.00", confirmed: "0.10" } },
    audit: { reason: "核实场所明细", actor: "OP-9", resourceId: "H-7016", version: "4" },
  });
  expect(await gateway.save(request)).toEqual(result);
  for (const changed of [
    { externalId: "H-9" },
    { expectedVersion: "4" },
    { proof: "V-CANCEL" },
    { reason: "修改原因" },
  ]) {
    expect((await gateway.save({ ...request, ...changed })).result.status).toBe("invalid");
  }
  active = false;
  expect((await gateway.lookup("OP-1"))?.result.status).toBe("denied");
  expect((await gateway.save(request)).result.status).toBe("denied");
});
test("迟到成交抢先，旧人工结论失效，穿透仅新增一对分录并同步风险", async () => {
  const { gateway, arrive, choose } = service();
  const monitor = localMonitoring(undefined, gateway.current).gateway;
  choose("fill-first");
  const res = await gateway.save({ ...request, proof: "V-CANCEL" });
  expect(res.result).toMatchObject({
    status: "conflict",
    current: { external: { state: "FILLED", held: "0.00", revision: "4" } },
  });
  expect(arrive("V-419")).toBe("duplicate");
  expect(arrive("V-CANCEL")).toBe("invalid");
  const trace = await monitor.trace("E-419", signal);
  expect(trace?.legs[0]?.external[0]?.fills).toHaveLength(2);
  expect(trace?.entries.filter((row) => row.source === "E-419")).toMatchObject([
    { asset: "BTC", amount: "0.06" },
    { asset: "USDT", amount: "4200.00" },
  ]);
  expect(trace?.evidence.filter((row) => row.id === "V-419")).toHaveLength(1);
  expect(
    (await monitor.trace("O-5816", signal))?.entries.filter((r) => r.source === "E-419"),
  ).toEqual([]);
  const risk = await monitor.risk(signal);
  expect(risk?.alerts).toEqual([]);
  expect(risk?.positions[0]).toMatchObject({
    reason: "SETTLED",
    net: "0.00",
    pending: "0.00",
    sendable: "0.00",
    realized: "8.00",
    unrealized: "0.00",
  });
  expect(risk?.aggregate.exposure).toBe("50.00");
  expect(risk?.balances[0]?.venue).toBe("45800.00");
});
test("撤余先到只释放未成交部分，按现有净仓重算可新增量", async () => {
  const { gateway, choose, arrive } = service();
  choose("cancel-first");
  expect((await gateway.save(request)).result).toMatchObject({
    status: "conflict",
    current: {
      external: { confirmed: "0.04", held: "0.00", state: "CANCELLED" },
      released: "0.06",
      sendable: "0.06",
    },
  });
  expect(arrive("V-CANCEL")).toBe("duplicate");
  expect(arrive("V-419")).toBe("invalid");
  const monitor = localMonitoring(undefined, gateway.current).gateway;
  expect((await monitor.risk(signal))?.positions[0]).toMatchObject({
    reason: "OVER_BAND",
    net: "-0.06",
    sendable: "0.06",
    pending: "0.00",
  });
  expect((await monitor.trace("H-7016", signal))?.entries).toHaveLength(4);
});
test("撤单累计先到但逐笔缺失，补齐才释放，不能用相互矛盾的证据覆盖", async () => {
  const { arrive, gateway } = service();
  expect(arrive("V-GAP")).toBe("saved");
  expect(gateway.current()).toMatchObject({
    pendingCancel: "0.06",
    external: { state: "UNVERIFIED", confirmed: "0.04", held: "0.06" },
    sendable: "0.00",
  });
  expect(arrive("V-CANCEL")).toBe("invalid");
  expect(arrive("V-419")).toBe("invalid");
  expect(arrive("V-PART")).toBe("saved");
  expect(gateway.current()).toMatchObject({
    external: {
      state: "CANCELLED",
      confirmed: "0.06",
      held: "0.00",
      lastEvent: "2026-12-12T13:05:15.000Z",
    },
    released: "0.04",
    sendable: "0.04",
  });
  expect(gateway.current().pendingCancel).toBeUndefined();
});
test("分笔成交从未决扣减，拒绝缺口、超额、回退和同键异文", async () => {
  const { gateway, arrive } = service();
  expect(arrive("V-419-R")).toBe("invalid");
  expect(arrive("V-PART")).toBe("saved");
  expect(arrive("V-419")).toBe("invalid");
  expect(arrive("V-CANCEL")).toBe("invalid");
  expect(arrive("V-MISMATCH")).toBe("invalid");
  const monitor = localMonitoring(undefined, gateway.current).gateway;
  const risk = await monitor.risk(signal);
  expect(risk?.alerts[0]?.text).toContain("0.04 BTC 未确认");
  expect(risk?.positions[0]).toMatchObject({
    reason: "UNVERIFIED",
    net: "-0.04",
    sendable: "0.00",
    pending: "0.04",
  });
  expect(arrive("V-419-R")).toBe("saved");
  expect(gateway.current().external).toMatchObject({
    confirmed: "0.10",
    held: "0.00",
    state: "FILLED",
  });
  expect((await monitor.trace("H-7016", signal))?.entries).toHaveLength(8);
});
test("没有核查源保留基线，复合腿仅更新目标单", async () => {
  const monitor = localMonitoring().gateway;
  const risk = await monitor.risk(signal);
  expect(risk?.positions[0]).toMatchObject({
    reason: "UNVERIFIED",
    net: "-0.06",
    pending: "0.06",
    sendable: "0.00",
  });
  const current = service().gateway.current();
  const other = localMonitoring(undefined, () => ({
    ...current,
    evidence: [],
    external: { ...current.external, id: "H-7017" },
  })).gateway;
  const trace = await other.trace("H-7017", signal);
  expect(trace?.legs[0]?.external[0]?.revision).toBe("3");
  expect(trace?.legs[2]?.external[0]).toMatchObject({ id: "H-8019", revision: "2", held: "0.00" });
});

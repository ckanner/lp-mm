import type { Identity } from "@lpmm/operations/configuration";
import { booking, type CashRequest, type RecordCash, type Reverse } from "@lpmm/operations/ledger";
import { expect, test } from "vitest";
import { sources, startingCash } from "../../src/evidence";
import { localCash } from "../../src/localCash";
import { localMonitoring } from "../../src/monitoring";

const actor: Identity = {
  principal: "运营员",
  role: "operator",
  authorizationVersion: "4",
  write: ["CASH_REGISTER", "CASH_REVERSE", "RECON_FOLLOWUP"],
};
const yes = () => true;
function record(id = "IN-882"): RecordCash {
  const source = sources.find((item) => item.id === id);
  if (!source) throw Error(id);
  return { kind: "record", operationId: `OP-${id}`, source, reason: "外部回单已核实" };
}
const reverse: Reverse = {
  kind: "reverse",
  operationId: "REV-1",
  journalId: "J-8303",
  expectedVersion: "1",
  proof: "COR-881",
  reason: "银行冲回",
};
const follow: CashRequest = {
  kind: "follow",
  operationId: "FOLLOW-1",
  findingId: "D-301",
  expectedVersion: "1",
  proof: "EV-FEE-418",
  reason: "账单已补充",
};
test("资金动作按每项权限鉴别。只读、撤权与服务端拒绝都没有资金分录", async () => {
  for (const subject of [
    { ...actor, role: "ops-reader" as const },
    { ...actor, write: [] },
  ]) {
    const { gateway } = localCash(subject, yes);
    for (const request of [record(), reverse, follow])
      await expect(gateway.save(request)).resolves.toMatchObject({ result: { status: "denied" } });
    expect(gateway.current()).toBe(startingCash);
  }
  const controls = localCash(actor, yes);
  controls.choose("denied");
  await expect(controls.gateway.save(record())).resolves.toMatchObject({
    result: { status: "denied" },
  });
  const { gateway } = localCash(actor, () => false);
  await expect(gateway.save(record())).resolves.toMatchObject({ result: { status: "denied" } });
  await expect(gateway.lookup("id")).resolves.toMatchObject({ result: { status: "denied" } });
  expect(gateway.current()).toBe(startingCash);
});
test("同一流水换操作号、支付用途或金额不可再记。不同来源明细分别记账", async () => {
  const { gateway } = localCash(actor, yes);
  const original = record();
  const [first, second] = await Promise.all([
    gateway.save(original),
    gateway.save({ ...original, operationId: "other" }),
  ]);
  expect(first.result.status).toBe("saved");
  expect(second.result.status).toBe("duplicate");
  expect(await gateway.save(original)).toEqual(first);
  expect((await gateway.save({ ...original, reason: "改变" })).result.status).toBe("invalid");
  expect(gateway.current().journal).toHaveLength(3);
  const source = original.source;
  for (const change of [
    { purpose: "DEPOSIT" as const },
    { entity: "wrong" },
    { account: "wrong" },
    { party: "wrong" },
    { statement: "wrong" },
    { id: "wrong" },
    { amount: "24670.21" },
    { asset: "USD" },
    { direction: "OUT" as const },
  ]) {
    expect(
      (
        await gateway.save({
          ...original,
          operationId: crypto.randomUUID(),
          source: { ...source, ...change },
        })
      ).result.status,
    ).toBe("invalid");
  }
  const alias = { ...source, id: "ALIAS" };
  const duplicate = localCash(actor, yes, {
    ...gateway.current(),
    sources: [...sources, alias],
  }).gateway;
  expect((await duplicate.save({ ...original, source: alias })).result.status).toBe("duplicate");
  const fresh = localCash(actor, yes, { ...startingCash, journal: [] }).gateway;
  for (const item of sources)
    expect((await fresh.save(record(item.id))).result.status).toBe("saved");
  expect(fresh.current().journal).toHaveLength(sources.length);
  for (const [id, debit, credit] of [
    ["IN-109", "银行户", "客户预存往来"],
    ["IN-901", "银行户", "待认领来款"],
    ["IN-882", "银行户", "待认领来款"],
    ["OUT-883", "客户应付", "现货 A 账户"],
    ["FEE-418", "场所手续费", "现货 A 账户"],
  ] as const)
    expect(booking(fresh.current(), id).original).toMatchObject({ debit, credit });
});
test("原凭证不可更改，并发冲正只追加一份逐币反向凭证。拒绝冲正的冲正", async () => {
  const { gateway } = localCash(actor, yes);
  const original = booking(gateway.current(), "IN-881").original;
  const [first, last] = await Promise.all([
    gateway.save(reverse),
    gateway.save({ ...reverse, operationId: "R-2" }),
  ]);
  expect(first.result.status).toBe("saved");
  expect(last.result.status).toBe("duplicate");
  const after = booking(gateway.current(), "IN-881");
  expect(after.original).toBe(original);
  expect(after.reversal).toMatchObject({
    reverses: "J-8303",
    debit: original?.credit,
    credit: original?.debit,
    asset: "HKD",
    amount: "30000.00",
    proof: "COR-881",
  });
  expect(
    (await gateway.save({ ...reverse, operationId: "R-3", journalId: "J-CASH-83" })).result.status,
  ).toBe("invalid");
  expect(gateway.current().journal).toHaveLength(3);
  const report = await localMonitoring(gateway.current).gateway.trace(
    "J-CASH-83",
    new AbortController().signal,
  );
  expect(report?.orderId).toBe("O-5816");
  expect(report?.entries.filter((row) => row.id === "J-8303")).toHaveLength(1);
  expect(report?.evidence).toContainEqual({
    id: "COR-881",
    source: "IN-881",
    asset: "HKD",
    amount: "30000.00",
  });
});
test("非法编号、凭据不符和版本冲突不写入。未知回执仅查原操作", async () => {
  for (const patch of [
    { operationId: "" },
    { reason: "  " },
    { journalId: "other" },
    { proof: "wrong" },
  ]) {
    const { gateway } = localCash(actor, yes);
    expect((await gateway.save({ ...reverse, ...patch })).result.status).toBe("invalid");
    expect(gateway.current()).toBe(startingCash);
  }
  const bad = localCash(actor, yes, { ...startingCash, sources: [] });
  expect((await bad.gateway.save(reverse)).result.status).toBe("invalid");
  const { gateway, choose } = localCash(actor, yes);
  expect((await gateway.save({ ...reverse, expectedVersion: "0" })).result.status).toBe("conflict");
  expect(await gateway.lookup("unknown")).toBeUndefined();
  choose("lost");
  const command = record();
  await expect(gateway.save(command)).rejects.toThrow("回执丢失");
  const queried = await gateway.lookup(command.operationId);
  expect(queried?.result.status).toBe("saved");
  expect(gateway.current().journal).toHaveLength(3);
});
test("差异跟进保留共同截点和差额，未复验不能变相调账", async () => {
  const { gateway } = localCash(actor, yes);
  for (const patch of [{ findingId: "missing" }, { proof: "mismatch" }])
    expect(
      (await gateway.save({ ...follow, operationId: crypto.randomUUID(), ...patch })).result.status,
    ).toBe("invalid");
  expect(
    (await gateway.save({ ...follow, operationId: "OLD", expectedVersion: "0" })).result.status,
  ).toBe("conflict");
  expect((await gateway.save(follow)).result.status).toBe("saved");
  expect(
    (await gateway.save({ ...follow, operationId: "again", expectedVersion: "2" })).result.status,
  ).toBe("conflict");
  expect(gateway.current().findings[0]).toMatchObject({
    difference: "-2.80 USDT",
    batch: "B-801",
    state: "RECHECK",
    version: "2",
    note: follow.reason,
  });
  expect(gateway.current().journal).toBe(startingCash.journal);
});

import type { Identity } from "@lpmm/operations/configuration";
import type { CashSnapshot, Evidence, Journal } from "@lpmm/operations/ledger";
import type { AllocationRequest } from "@lpmm/operations/settlement";
import { expect, test, vi } from "vitest";
import { catalogueSeed } from "../../src/directory";
import { startingCash } from "../../src/evidence";
import { localSettlement } from "../../src/localSettlement";
import { capacity, deposit, initial, prepaid, project, terms } from "../../src/settlementFacts";

const identity: Identity = {
  principal: "OP8",
  authorizationVersion: "3",
  role: "operator",
  write: ["SETTLEMENT_ALLOCATE"],
};
const receipt = startingCash.sources.find((s) => s.id === "IN-882");
const debit = startingCash.sources.find((s) => s.id === "OUT-883");
if (!receipt || !debit) throw new Error("缺收付样例");
function voucher(source: Evidence): Journal {
  return {
    id: `J-${source.id}`,
    operationId: `REG-${source.id}`,
    source: source.id,
    asset: source.asset,
    amount: source.amount,
    proof: source.proof,
    at: source.at,
    debit: "应收",
    credit: "对应科目",
    actor: "OP2",
    reason: "核对外部流水",
    version: "1",
    reverses: "",
  };
}
function book(sources: readonly Evidence[]): CashSnapshot {
  return { ...startingCash, sources, journal: sources.map(voucher) };
}
const ledger: CashSnapshot = {
  ...startingCash,
  journal: [...startingCash.journal, voucher(receipt), voucher(debit)],
};
const scope = (cash: () => CashSnapshot = () => ledger) => ({
  identity,
  active: () => true,
  catalogue: () => catalogueSeed,
  cash,
  post: vi.fn(),
  consumed: vi.fn(),
});
const request: AllocationRequest = {
  operationId: "A-1",
  expectedVersion: "3",
  cashVersion: "82",
  policyVersion: "18",
  obligationId: "S-5816",
  source: receipt.id,
  journal: voucher(receipt).id,
  amount: "24670.20",
  reason: "已核实银行回单",
};
const deliver = {
  ...request,
  operationId: "A-2",
  source: debit.id,
  journal: voucher(debit).id,
  amount: "0.10",
  expectedVersion: "4",
};
test("S01 临近线采用未舍入的原始额度，达到阈值和上限均停新", () => {
  expect(capacity(10000n, 7900n, "79", false)).toMatchObject({
    line: "80.00",
    available: "1.00",
    status: "READY",
  });
  expect(capacity(10000n, 8000n, "80", false)).toMatchObject({ available: "0.00", status: "NEAR" });
  expect(capacity(10000n, 10000n, "100", false)).toMatchObject({
    available: "0.00",
    status: "LIMIT",
  });
  expect(capacity(10001n, 7999n, "79.99", false)).toMatchObject({ available: "0.01" });
});
test("S02 S03 合格预存不含未核实、冲正、冻结与抵付款，降级不抹未结原单", () => {
  expect(prepaid(startingCash, "verified", true)).toMatchObject({
    limit: "2000000.00",
    available: "400000.00",
    deposit: { principal: "500000.00", multiple: "4", proof: "J-8109" },
  });
  expect(prepaid(startingCash, "lower", true)).toMatchObject({
    limit: "500000.00",
    used: "1200000.00",
    gap: "700000.00",
    status: "GAP",
    available: "0.00",
  });
  expect(prepaid(startingCash, "missing", true).status).toBe("MISSING");
  expect(prepaid(startingCash, "verified", false).status).toBe("FROZEN");
  expect(prepaid(startingCash, "offset", true)).toMatchObject({
    deposit: { verified: "500000.00", principal: "400000.00", offset: "100000.00" },
    limit: "1600000.00",
  });
  expect(prepaid(startingCash, "withdrawal", true)).toMatchObject({
    deposit: { principal: "300000.00" },
    status: "LIMIT",
  });
  const reversal = { ...voucher(receipt), id: "COR", reverses: "J-8109" };
  for (const book of [
    { ...startingCash, sources: [] },
    { ...startingCash, journal: [] },
    { ...startingCash, journal: [...startingCash.journal, reversal] },
  ]) {
    expect(deposit(book, "verified").verified).toBe("0.00");
  }
});
test("S05 两边归零才释放原占用一次，冲回保留真实交付、恢复占用与冻结，日累计不变", async () => {
  let cash = ledger;
  const { gateway } = localSettlement(scope(() => cash));
  const now = () => gateway.current("CP-011");
  expect(now().obligation).toMatchObject({
    state: "PARTIAL",
    incoming: { open: "24670.20" },
    outgoing: { open: "0.10000000" },
  });
  expect((await gateway.save(request)).result.status).toBe("saved");
  expect(now()).toMatchObject({
    capacity: { used: "7009.00" },
    obligation: { state: "DELIVERY", incoming: { open: "0.00" } },
  });
  const first = await gateway.save({ ...deliver, amount: "0.04" });
  expect(first.result).toMatchObject({
    status: "saved",
    current: {
      capacity: { used: "7009.00" },
      obligation: { state: "DELIVERING", outgoing: { open: "0.06000000" } },
    },
  });
  const last = { ...deliver, amount: "0.06", operationId: "A-3", expectedVersion: "5" };
  const reply = await gateway.save(last);
  expect(reply.result).toMatchObject({
    status: "saved",
    current: { capacity: { used: "0.00", daily: "7009.00" }, obligation: { state: "CLOSED" } },
  });
  expect(await gateway.save(last)).toEqual(reply);
  expect(
    (await gateway.save({ ...last, operationId: "A-4", expectedVersion: "6" })).result.status,
  ).toBe("invalid");
  expect(now().obligation?.allocations).toHaveLength(4);
  cash = {
    ...ledger,
    revision: "83",
    journal: [...ledger.journal, { ...voucher(receipt), id: "COR", reverses: voucher(receipt).id }],
  };
  expect(now()).toMatchObject({
    capacity: { used: "7009.00", daily: "7009.00", status: "FROZEN" },
    obligation: {
      state: "REVIEW",
      incoming: { open: "24670.20" },
      outgoing: { open: "0.00000000" },
    },
  });
  expect(
    (
      await gateway.save({
        ...request,
        operationId: "A-5",
        expectedVersion: "6",
        cashVersion: "83",
      })
    ).result.status,
  ).toBe("invalid");
});
test("S05 反向交易按实际币种和方向镜像核验", () => {
  const reversed = { ...terms, incoming: terms.outgoing, outgoing: terms.incoming };
  const incoming = { ...debit, direction: "IN", purpose: "RECEIPT" } as const;
  const outgoing = {
    ...receipt,
    direction: "OUT",
    purpose: "DELIVERY",
    amount: "54670.20",
  } as const;
  const result = project(book([incoming, outgoing]), reversed, [
    { ...deliver, amount: "0.10" },
    { ...request, amount: "54670.20" },
  ]);
  expect(result).toMatchObject({
    state: "CLOSED",
    incoming: { asset: "BTC", settled: "0.10000000" },
    outgoing: { asset: "HKD", settled: "54670.20" },
  });
});
test("S06 两笔各认领 60 只允许一次，两个来源争剩余 40 时保留多收", async () => {
  const a = { ...receipt, amount: "100.00" },
    b = { ...a, id: "IN-B", statement: "BANK-B", proof: "EV-B" };
  const policy = { ...terms, incoming: { ...terms.incoming, requested: "100.00" } };
  const { gateway } = localSettlement(
    scope(() => book([a, b])),
    policy,
    [],
  );
  const now = () => gateway.current("CP-011").obligation;
  expect(now()?.state).toBe("RECEIVABLE");
  const cmd = { ...request, amount: "60.00" };
  const first = await Promise.all([
    gateway.save(cmd),
    gateway.save({ ...cmd, operationId: "A-2" }),
  ]);
  expect(first.map((x) => x.result.status)).toEqual(["saved", "conflict"]);
  const end = { ...cmd, operationId: "A-3", expectedVersion: "4", amount: "40" };
  const other = { ...end, operationId: "A-4", source: b.id, journal: voucher(b).id };
  expect((await gateway.save({ ...other, operationId: "X", amount: "40.01" })).result.status).toBe(
    "invalid",
  );
  const second = await Promise.all([gateway.save(other), gateway.save(end)]);
  expect(second.map((x) => x.result.status)).toEqual(["saved", "conflict"]);
  expect(now()?.sources.map((row) => [row.remaining, row.maximum])).toEqual([
    ["40.00", "0.00"],
    ["60.00", "0.00"],
  ]);
  expect(now()?.incoming.open).toBe("0.00");
});
test("未登记、跨主体、币种、凭证更改及异常累计均不得分配", async () => {
  const altered: Evidence[] = [
    { ...receipt, party: "CP-012" },
    { ...receipt, entity: "OTHER" },
    { ...receipt, asset: "USD" },
    { ...receipt, scale: 0 },
    { ...receipt, purpose: "DEPOSIT" },
  ];
  expect(project(book(altered), terms, []).sources).toEqual([]);
  for (const change of [{ proof: "forged" }, { asset: "USD" }, { amount: "0.01" }]) {
    const state = { ...book([receipt]), journal: [{ ...voucher(receipt), ...change }] };
    expect(project(state, terms, []).sources[0]?.journal).toBe("");
  }
  expect(project(startingCash, terms, [{ ...initial, journal: "missing" }]).state).toBe("REVIEW");
  expect(() => project(ledger, terms, [{ ...initial, amount: "30000.01" }])).toThrow(
    /超出已核实流水/,
  );
  expect(() =>
    project(ledger, { ...terms, incoming: { ...terms.incoming, requested: "100.00" } }, [initial]),
  ).toThrow(/超出履约义务/);
  expect(() => project(ledger, terms, [{ ...initial, amount: "1e3" }])).toThrow(/金额格式/);
  const { gateway } = localSettlement(scope(() => startingCash));
  expect((await gateway.save(request)).result.status).toBe("invalid");
});
test("分配同时验证三项版本、授权、请求号、原因及金额，禁止错单", async () => {
  const { gateway } = localSettlement(scope());
  expect(() => gateway.current("CP-999")).toThrow("未授权");
  for (const [i, change] of [
    { cashVersion: "81" },
    { policyVersion: "19" },
    { expectedVersion: "1" },
  ].entries()) {
    expect(
      (await gateway.save({ ...request, operationId: `CP-${i}`, ...change })).result.status,
    ).toBe("conflict");
  }
  for (const [i, change] of [
    { operationId: "?" },
    { source: "wrong" },
    { obligationId: "S-2" },
    { journal: "J-99" },
    { amount: "0" },
    { amount: "2.001" },
    { reason: "  " },
  ].entries()) {
    expect(
      (await gateway.save({ ...request, operationId: `ER-${i}`, ...change })).result.status,
    ).toBe("invalid");
  }
  const alternate = localSettlement(scope(), { ...terms, party: "CP-012" });
  expect((await alternate.gateway.save({ ...request, policyVersion: "12" })).result.status).toBe(
    "invalid",
  );
  for (const user of [{ ...identity, role: "ops-reader" } as const, { ...identity, write: [] }]) {
    const limited = localSettlement({ ...scope(), identity: user });
    expect((await limited.gateway.save(request)).result.status).toBe("denied");
  }
});
test("回执中断后只查原操作号，同号异参及撤权后原号回放均拒绝", async () => {
  let active = true;
  const { gateway, choose } = localSettlement({ ...scope(), active: () => active });
  expect(await gateway.lookup("missing")).toBeUndefined();
  choose("lost");
  await expect(gateway.save(request)).rejects.toThrow();
  expect((await gateway.lookup("A-1"))?.result.status).toBe("saved");
  expect((await gateway.save({ ...request, amount: "1" })).result.status).toBe("invalid");
  active = false;
  expect((await gateway.lookup("A-1"))?.result.status).toBe("denied");
  expect((await gateway.save(request)).result.status).toBe("denied");
});

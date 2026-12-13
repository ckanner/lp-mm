import core from "./fixtures/operations.json" with { type: "json" };

// Same currency and amount for ordinary cash and collateral. The verified
// purpose, not the account, memo or direction, distinguishes the two.
const [base] = core.obligation.sources;
if (!base) throw new Error("缺少履约来源");
export const terms = {
  ...core.obligation,
  reserve: "3503.5",
  state: "RECEIVABLE",
  incoming: { asset: "USDT", scale: 6, requested: "3503.5", settled: "0", open: "3503.5" },
  outgoing: { asset: "BTC", scale: 8, requested: "0.05", settled: "0", open: "0.05" },
  allocations: [],
};
export const margin = {
  ...base,
  id: "IN-41",
  journal: "J-CASH-41",
  proof: "proof-41",
  account: "CEX-1",
  purpose: "DEPOSIT",
  amount: "500",
  remaining: "350",
  maximum: "350",
  scale: 18,
};
export const ordinary = {
  ...margin,
  id: "IN-43",
  journal: "J-CASH-43",
  proof: "proof-43",
  purpose: "RECEIPT",
  remaining: "500",
  maximum: "500",
};
export const requestBook = { ...terms, sources: [ordinary, margin] };
export function lotPage(more: boolean, applied: boolean) {
  const deposit = {
    count: "2",
    proof: "",
    multiple: "4",
    verified: "700",
    offset: applied ? "160" : "0",
    withdrawal: "120",
    principal: applied ? "420" : "580",
    items: more
      ? [{ journal: "J-42", asset: "USD", amount: "300", paid: "0", frozen: "0" }]
      : [
          {
            journal: "J-41",
            asset: "USDT",
            amount: "500",
            paid: applied ? "200" : "0",
            frozen: "150",
          },
        ],
    nextCursor: more ? undefined : "next-lot",
  };
  return {
    ...core.capacity,
    cashVersion: applied ? "84" : "83",
    capacity: {
      ...core.capacity.capacity,
      limit: applied ? "1680" : "2320",
      used: "3503.5",
      line: "80000",
      gap: applied ? "1823.5" : "1183.5",
      daily: "3503.5",
      deposit,
    },
  };
}
export function appliedOffset(operationId: string, actor: string) {
  const updated = { ...margin, remaining: "150", maximum: "150" };
  return {
    ...core.allocated,
    operationId,
    revision: "4",
    audit: {
      ...core.allocated.audit,
      oldValue: terms.state,
      newValue: "PARTIAL",
      actor,
      version: "4",
      operationId,
      currency: margin.asset,
    },
    current: {
      ...terms,
      state: "PARTIAL",
      version: "4",
      cashVersion: "84",
      incoming: { ...terms.incoming, settled: "200", open: "3303.5" },
      sources: [updated],
      allocationOnly: true,
      allocations: [{ operationId, amount: "200", source: margin.id, journal: "J-44" }],
    },
  };
}

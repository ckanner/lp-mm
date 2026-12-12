import { booking, type CashSnapshot, type Evidence } from "@lpmm/operations/ledger";
import type {
  Allocation,
  Capacity,
  Obligation,
  PositionSide,
  Source,
} from "@lpmm/operations/settlement";
import { decimal, units } from "@lpmm/ui/Amount";

type Side = Pick<PositionSide, "asset" | "requested" | "scale">;
export type Terms = Readonly<{
  id: string;
  party: string;
  entity: string;
  reserve: string;
  usageId: string;
  incoming: Side;
  outgoing: Side;
}>;
export const terms: Terms = {
  id: "S-5816",
  party: "CP-011",
  entity: "HK-DEMO",
  reserve: "7009.00",
  usageId: "U-5816",
  incoming: { asset: "HKD", requested: "54670.20", scale: 2 },
  outgoing: { asset: "BTC", requested: "0.10", scale: 8 },
};
export const initial: Allocation = {
  operationId: "A-8303",
  source: "IN-881",
  journal: "J-8303",
  amount: "30000.00",
};
function exact(text: string, scale: number) {
  const value = units(text, scale);
  if (value === undefined) throw new Error("模拟快照的金额格式不符");
  return value;
}
function proof(book: CashSnapshot, source: Evidence) {
  const { original, reversal } = booking(book, source.id);
  if (
    !original ||
    original.proof !== source.proof ||
    original.asset !== source.asset ||
    original.amount !== source.amount
  )
    return;
  return { journal: original.id, correction: reversal?.id ?? "" };
}

export function project(
  book: CashSnapshot,
  terms: Terms,
  allocations: readonly Allocation[],
): Obligation {
  let frozen = false;
  const sources: Source[] = [];
  function side(rule: Side, direction: "IN" | "OUT"): PositionSide {
    const { asset, scale, requested } = rule;
    const total = exact(requested, scale);
    let settled = 0n;
    const rows: Source[] = [];
    for (const item of book.sources) {
      if (
        item.entity !== terms.entity ||
        item.party !== terms.party ||
        item.related !== terms.id ||
        item.direction !== direction ||
        item.asset !== asset ||
        item.scale !== scale ||
        item.purpose !== (direction === "IN" ? "RECEIPT" : "DELIVERY")
      )
        continue;
      const reference = proof(book, item);
      const amount = exact(item.amount, scale);
      const assigned = allocations
        .filter((row) => row.source === item.id && row.journal === reference?.journal)
        .reduce((sum, row) => sum + exact(row.amount, scale), 0n);
      if (assigned > amount) throw new Error("分配总额超出已核实流水");
      const valid = !!reference && !reference.correction;
      if (valid) settled += assigned;
      else if (assigned) frozen = true;
      rows.push({
        id: item.id,
        asset,
        direction,
        proof: item.proof,
        amount: item.amount,
        scale,
        journal: reference?.journal ?? "",
        correction: reference?.correction ?? "",
        remaining: decimal(valid ? amount - assigned : 0n, scale),
        maximum: "",
      });
    }
    const open = total - settled;
    if (open < 0n) throw new Error("分配总额超出履约义务");
    for (const row of rows) {
      const remaining = exact(row.remaining, scale);
      sources.push({ ...row, maximum: open < remaining ? decimal(open, scale) : row.remaining });
    }
    return { ...rule, settled: decimal(settled, scale), open: decimal(open, scale) };
  }
  const incoming = side(terms.incoming, "IN");
  const outgoing = side(terms.outgoing, "OUT");
  if (allocations.some((a) => !sources.some((s) => s.id === a.source && s.journal === a.journal)))
    frozen = true;
  function state(): Obligation["state"] {
    if (frozen) return "REVIEW";
    if (exact(incoming.open, incoming.scale) > 0n)
      return exact(incoming.settled, incoming.scale) === 0n ? "RECEIVABLE" : "PARTIAL";
    if (exact(outgoing.open, outgoing.scale) === 0n) return "CLOSED";
    return exact(outgoing.settled, outgoing.scale) === 0n ? "DELIVERY" : "DELIVERING";
  }
  return {
    id: terms.id,
    reserve: terms.reserve,
    usageId: terms.usageId,
    incoming,
    outgoing,
    state: state(),
    sources,
    allocations,
  };
}

const usd = (n: bigint) => decimal(n, 2);
export type DepositScenario = "verified" | "lower" | "missing" | "withdrawal" | "offset";
export function deposit(book: CashSnapshot, mode: DepositScenario) {
  const receipt = book.sources.find(
    (s) =>
      s.id === "IN-109" &&
      s.party === "CP-012" &&
      s.entity === "HK-DEMO" &&
      s.asset === "USD" &&
      s.direction === "IN" &&
      s.purpose === "DEPOSIT",
  );
  const posted = receipt && proof(book, receipt);
  const verified = receipt && posted && !posted.correction ? exact(receipt.amount, 2) : 0n;
  const withdrawal = mode === "withdrawal" ? 20000000n : 0n;
  const offset = mode === "offset" ? 10000000n : 0n;
  const free = verified - withdrawal - offset;
  return {
    verified: usd(verified),
    principal: usd(free > 0n ? free : 0n),
    multiple: mode === "lower" ? "1" : mode === "missing" ? "" : "4",
    withdrawal: usd(withdrawal),
    offset: usd(offset),
    proof: posted?.journal ?? "",
  };
}
// Demonstration rule B11. The preflight compares raw hundredths to the limit
// times 80%, never a ratio rounded for display.
export function capacity(
  limit: bigint,
  used: bigint,
  daily: string,
  blocked: boolean,
  principal?: Capacity["deposit"],
): Capacity {
  const near = (limit * 80n) / 100n;
  const status = blocked
    ? "FROZEN"
    : principal && !principal.multiple
      ? "MISSING"
      : used > limit
        ? "GAP"
        : used === limit
          ? "LIMIT"
          : used >= near
            ? "NEAR"
            : "READY";
  return {
    limit: usd(limit),
    line: usd(near),
    used: usd(used),
    daily,
    available: usd(status === "READY" ? near - used : 0n),
    gap: usd(used > limit ? used - limit : 0n),
    status,
    ...(principal ? { deposit: principal } : {}),
  };
}
export function credit(limit: string, obligation: Obligation) {
  const daily = obligation.reserve;
  const used = obligation.state === "CLOSED" ? 0n : exact(daily, 2);
  return capacity(exact(limit, 2), used, daily, obligation.state === "REVIEW");
}
export function prepaid(book: CashSnapshot, mode: DepositScenario, active: boolean) {
  const facts = deposit(book, mode);
  const limit = exact(facts.principal, 2) * BigInt(facts.multiple);
  return capacity(limit, 120000000n, "1200000.00", !active, facts);
}

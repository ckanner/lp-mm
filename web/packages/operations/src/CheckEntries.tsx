import { decimal, units } from "@lpmm/ui/Amount";
import { Facts } from "@lpmm/ui/Desk";

export type LedgerProof = Readonly<{
  reference: string;
  base: string;
  counter: string;
  scale: Readonly<Record<string, number>>;
  lines: readonly {
    journal: string;
    asset: string;
    account: "TRADING" | "EXPENSE" | "CLIENT" | "VENUE";
    side: "DEBIT" | "CREDIT";
    amount: string;
  }[];
}>;

// Read-only comparison. A discrepancy can never create a balancing entry.
export function compareEntries(proof: LedgerProof) {
  const base = proof.scale[proof.base],
    counter = proof.scale[proof.counter];
  if (
    !proof.lines.length ||
    base === undefined ||
    counter === undefined ||
    proof.base === proof.counter
  )
    return;
  const sums = new Map<string, bigint>();
  let quantity = 0n,
    gross = 0n,
    fee = 0n;
  for (const row of proof.lines) {
    if (row.asset !== proof.base && row.asset !== proof.counter) return;
    const value = units(row.amount, row.asset === proof.base ? base : counter);
    if (!value) return;
    const delta = row.side === "DEBIT" ? value : -value;
    const key = JSON.stringify([row.journal, row.asset]);
    sums.set(key, (sums.get(key) ?? 0n) + delta);
    if (row.account === "TRADING") {
      if (row.asset === proof.base) quantity += delta;
      else gross -= delta;
    }
    if (row.account === "EXPENSE") {
      if (row.asset !== proof.counter) return;
      fee += delta;
    }
  }
  if ([...sums.values()].some((value) => value !== 0n)) return;
  return {
    quantity: decimal(quantity, base),
    gross: decimal(gross, counter),
    fee: decimal(fee, counter),
    net: decimal(gross - fee, counter),
  };
}
export function CheckEntries({ proof }: { proof: LedgerProof }) {
  const result = compareEntries(proof);
  return (
    <details className="ops-proof">
      <summary>逐币借贷复核　·　{proof.reference}</summary>
      {result ? (
        <Facts
          values={[
            ["基础币交易户净额", `${result.quantity} ${proof.base}`],
            ["交易户贷方差额", `${result.gross} ${proof.counter}`],
            ["手续费", `${result.fee} ${proof.counter}`],
            ["扣费后差额", `${result.net} ${proof.counter}`],
          ]}
        />
      ) : (
        <p role="alert">分录不完整或无法逐币配平。请核对来源凭证。</p>
      )}
    </details>
  );
}

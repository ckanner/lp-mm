import * as w from "@lpmm/contracts/movements";
import { read, requireShape } from "@lpmm/contracts/operations";
import type { Access } from "@lpmm/session/identity";
import { decimal } from "@lpmm/ui/Amount";
import { distinct, exact } from "./Items";
import { checked, dual, type Payment, validate } from "./movements";
import { compact } from "./reconChecks";
import { fiat } from "./registry";

const scale = 10n ** 18n;
function signed(value: string) {
  const n = exact(value.replace(/^-/, ""), 18);
  return value.startsWith("-") ? -n : n;
}
function absolute(n: bigint) {
  return n < 0n ? -n : n;
}
function render(n: bigint) {
  return compact(decimal(n, 18));
}
export function netAfter(net: string, amount: string) {
  return render(signed(net) - signed(amount));
}
export function rate(out: string, received: string) {
  const denominator = exact(out.slice(1), 18),
    numerator = exact(received, 18) * scale;
  const q = numerator / denominator,
    r = (numerator % denominator) * 2n;
  // Round only the displayed rate. The warning compares full precision below.
  return render(r > denominator || (r === denominator && q % 2n !== 0n) ? q + 1n : q);
}
function expectedWarnings(input: w.Request, plan: w.Preview) {
  const { netBefore, netAfter: after, marketRate, thresholdBps, legs } = plan;
  const warnings: w.Warning[] = [];
  if (input.kind === "RECEIPT" || input.kind === "DELIVERY") {
    const payment = signed(checked(legs[0]).amount),
      before = signed(netBefore);
    requireShape(after === netAfter(netBefore, checked(legs[0]).amount));
    if (before * payment < 0n) warnings.push("OPPOSITE");
    if (absolute(payment) > absolute(before)) warnings.push("EXCESS");
  } else requireShape(!netBefore && !after);
  if (input.kind === "EXCHANGE") {
    const out = checked(legs[0]),
      into = checked(legs[1]);
    requireShape(plan.rate === rate(out.amount, into.amount));
    if (marketRate) {
      const projected = exact(out.amount.slice(1), 18) * exact(marketRate, 18);
      const difference = absolute(exact(into.amount, 18) * scale - projected);
      if (difference * 10000n * scale > projected * exact(thresholdBps, 18))
        warnings.push("RATE_DEVIATION");
    } else {
      requireShape(!thresholdBps);
      warnings.push("RATE_UNCONFIRMED");
    }
  } else requireShape(!plan.rate && !marketRate && !thresholdBps);
  if (input.broker) warnings.push("BROKER_UNCONFIRMED");
  if (plan.warnings.includes("INSUFFICIENT_BALANCE")) {
    requireShape(legs.some((leg) => leg.legId === "out"));
    warnings.push("INSUFFICIENT_BALANCE");
  }
  distinct(plan.warnings);
  requireShape(
    plan.warnings.length === warnings.length &&
      warnings.every((warning) => plan.warnings.includes(warning)),
  );
}
type Entry = w.Preview["entries"][number];
function reconcile(input: w.Request, entries: readonly Entry[]) {
  let i = 0;
  function compare(line: w.Leg | w.Fee, amount: string, counter: Entry["category"] | undefined) {
    const ext = entries[i++];
    requireShape(
      !!ext &&
        ext.ledgerKey === line.ledgerKey &&
        ext.currency === line.currency &&
        ext.amount === amount,
    );
    requireShape(
      ext.category === (fiat.has(line.currency) ? "BANK" : "VENUE") &&
        ext.side === (amount.startsWith("-") ? "C" : "D"),
    );
    if (counter) {
      const other = entries[i++];
      requireShape(
        !!other &&
          other.ledgerKey !== ext.ledgerKey &&
          other.category === counter &&
          other.currency === ext.currency,
      );
      requireShape(other.side !== ext.side && other.amount === render(-signed(amount)));
    }
  }
  const { kind, fee } = input;
  for (const leg of input.legs) {
    const counter = dual(kind)
      ? kind === "EXCHANGE"
        ? "TRADING"
        : undefined
      : kind === "DEPOSIT"
        ? "MARGIN"
        : input.party
          ? "CLIENT"
          : "EQUITY";
    compare(leg, leg.amount, counter);
  }
  if (fee) compare(fee, `-${fee.amount}`, "FEE");
  requireShape(i === entries.length);
}
export function verifyPreview(input: w.Request, plan: w.Preview) {
  w.preview(plan);
  requireShape(
    plan.operationId === input.operationId &&
      plan.kind === input.kind &&
      plan.party === input.party,
  );
  requireShape(plan.canSubmit === !input.broker && !!plan.snapshot === plan.canSubmit);
  requireShape(input.legs.length === plan.legs.length);
  for (const [i, actual] of plan.legs.entries()) {
    requireShape(actual.occurredAt <= plan.asOf);
    for (const key of [
      "legId",
      "externalId",
      "ledgerKey",
      "channel",
      "network",
      "currency",
      "amount",
      "source",
      "recipientId",
    ] as const)
      requireShape(actual[key] === checked(input.legs[i])[key]);
  }
  reconcile(input, plan.entries);
  expectedWarnings(input, plan);
}
export async function preview(access: Access, payment: Payment, signal: AbortSignal) {
  validate(access, payment, "preview");
  const result = await access.request("/movements/preview", {
    body: JSON.stringify(payment.request),
    signal,
  });
  if (signal.aborted) return;
  requireShape(result.status === 200);
  const plan = read(w.preview, result.body);
  verifyPreview(payment.request, plan);
  return plan;
}

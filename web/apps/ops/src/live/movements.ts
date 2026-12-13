import * as w from "@lpmm/contracts/movements";
import { requireShape } from "@lpmm/contracts/operations";
import { cashPattern } from "@lpmm/contracts/reconboard";
import {
  type Entry,
  type External,
  type Recipient,
  safeRegistryText,
} from "@lpmm/contracts/registry";
import { precision } from "@lpmm/operations/settlement";
import type { Access } from "@lpmm/session/identity";
import { units } from "@lpmm/ui/Amount";
import { networkAllowed } from "./address";
import { distinct } from "./Items";
import { supported } from "./recipient";
import { compact } from "./reconChecks";
import { fiat, partyAllowed, whole } from "./registry";

export function checked<T>(value: T | undefined): T {
  requireShape(value !== undefined);
  return value;
}
export type Directory = {
  codes: readonly Entry[];
  externals: readonly External[];
  recipients: readonly Recipient[];
};
export type Payment = { request: w.Request; directory: Directory; expiresAt?: string };
export const titles = {
  RECEIPT: "客户收款 · 结算",
  DELIVERY: "客户付款 · 结算",
  DEPOSIT: "客户预存",
  CAPITAL_IN: "自有入金",
  CAPITAL_OUT: "自有出金",
  TRANSFER: "同币种划转",
  EXCHANGE: "换汇",
  TOP_UP: "回补 CEX",
  BROKER_CLOSE: "经纪商头寸了结 · 仅预览",
} satisfies Record<w.Kind, string>;
export function customer(kind: string) {
  return ["RECEIPT", "DEPOSIT", "DELIVERY"].includes(kind);
}
export function dual(kind: w.Kind) {
  return ["TRANSFER", "EXCHANGE", "TOP_UP"].includes(kind);
}
export function outbound(kind: w.Kind) {
  return dual(kind) || kind === "DELIVERY" || kind === "CAPITAL_OUT";
}
export function movementAccess(access: Access) {
  const { grants } = access.profile;
  return ["OPS_CONTEXT", "REGISTRY_READ", "CASH_READ"].every((x) => grants.includes(x));
}
export function canRegister(access: Access) {
  return (
    access.profile.role === "operator" &&
    movementAccess(access) &&
    access.profile.grants.includes("CASH_REGISTER")
  );
}
export function canSelect(access: Access, kind: w.Kind) {
  return (
    canRegister(access) &&
    (customer(kind) || whole(access)) &&
    (!outbound(kind) || access.profile.grants.includes("BENEFICIARY_READ"))
  );
}
export { precision };

function exact(value: string, scale: number) {
  requireShape(compact(value) === value && units(value.replace(/^-/, ""), scale) !== undefined);
}
export function validAmount(value: string, currency: string, side: string) {
  const n = units(value.replace(/^-/, ""), precision(currency));
  return n !== undefined && n > 0n && value.startsWith("-") === (side === "out");
}
// Pending imports and posted payments share the principal legs. A pending
// response carries no beneficiary, fee account or proof fields.
export function checkPrincipal(input: w.Item | w.Request | w.PendingItem, access: Access) {
  const { kind, party, legs } = input;
  requireShape(customer(kind) ? !!party && partyAllowed(access, party) : !party && whole(access));
  if (kind === "BROKER_CLOSE") {
    requireShape(!legs.length);
    return;
  }
  requireShape(legs.length === (dual(kind) ? 2 : 1));
  for (const [i, leg] of legs.entries()) {
    requireShape(leg.legId === (i === 0 && outbound(kind) ? "out" : "in"));
    requireShape(
      validAmount(leg.amount, leg.currency, leg.legId) && compact(leg.amount) === leg.amount,
    );
    requireShape(
      fiat.has(leg.currency)
        ? !leg.network
        : leg.network === leg.channel && networkAllowed(leg.currency, leg.network),
    );
  }
  if (!dual(kind)) return;
  const a = checked(legs[0]),
    b = checked(legs[1]);
  if (kind === "EXCHANGE") requireShape(a.currency !== b.currency);
  else
    requireShape(
      a.currency === b.currency && a.amount === `-${b.amount}` && a.ledgerKey !== b.ledgerKey,
    );
}
function checkStructure(input: w.Item | w.Request, access: Access) {
  checkPrincipal(input, access);
  const { kind, legs, fee } = input;
  for (const leg of legs)
    requireShape(
      leg.legId === "in" ? !!leg.source && !leg.recipientId : !leg.source && !!leg.recipientId,
    );
  // The imported evidence can predate a failed eligibility check. The
  // destination must be a venue for posting, not for viewing that evidence.
  if (kind === "TOP_UP") requireShape(!!checked(legs[1]).network);
  if (!dual(kind)) requireShape(!fee);
  if (fee) {
    requireShape(legs.some((l) => l.externalId === fee.externalId));
    exact(fee.amount, precision(fee.currency));
  }
}
export function checkHistory(
  page: ReturnType<typeof w.page>,
  access: Access,
  filter: Record<string, string>,
) {
  requireShape(movementAccess(access));
  distinct(page.items.map((x) => x.operationId));
  distinct(page.items.map((x) => x.journalId));
  for (const row of page.items) {
    checkStructure(row, access);
    requireShape(cashPattern.test(row.journalId) && row.at <= page.asOf);
    for (const key of ["kind", "party"] as const)
      requireShape(!filter[key] || row[key] === filter[key]);
    requireShape(
      !filter.currency ||
        row.legs.some((l) => l.currency === filter.currency) ||
        row.fee?.currency === filter.currency,
    );
    requireShape(
      (!filter.from || row.at >= filter.from) && (!filter.until || row.at < filter.until),
    );
    for (const leg of row.legs) requireShape(leg.occurredAt <= row.at);
  }
}
export function payees(directory: Directory, party: string, currency: string, channel: string) {
  return directory.recipients.filter(
    (r) =>
      r.status === "ACTIVE" &&
      r.ownerKind === (party ? "CUSTOMER" : "OWN") &&
      r.party === party &&
      r.currency === currency &&
      r.channel === channel,
  );
}
export function channels(directory: Directory, external: External, currency: string) {
  return directory.codes.filter(
    (x) =>
      x.kind === "CHANNEL" &&
      x.status === "ACTIVE" &&
      supported(x, currency) &&
      (external.kind === "BANK"
        ? x.channelType === "BANK" && x.code === external.provider
        : x.channelType === "CHAIN"),
  );
}
function binding(directory: Directory, line: w.Leg | w.Fee) {
  const account = directory.externals.find((x) => x.id === line.externalId);
  requireShape(
    !!account && account.status === "ACTIVE" && account.version === line.externalVersion,
  );
  requireShape(account.kind === (fiat.has(line.currency) ? "BANK" : "CEX"));
  requireShape(
    account.accounts.some(
      (a) =>
        a.status === "ACTIVE" && a.ledgerKey === line.ledgerKey && a.currency === line.currency,
    ),
  );
  requireShape(
    directory.codes.some(
      (c) => c.kind === "CURRENCY" && c.status === "ACTIVE" && c.code === line.currency,
    ),
  );
  return account;
}
function normalize(reference: string) {
  return reference.toLowerCase().replace(/^0x/, "");
}
export function validate(access: Access, payment: Payment, phase: "reveal" | "preview" | "submit") {
  const { directory, expiresAt } = payment;
  const input = w.request(payment.request);
  const { kind, party, legs, fee, broker } = input;
  requireShape(canSelect(access, kind));
  checkStructure(input, access);
  if (kind === "BROKER_CLOSE") {
    requireShape(!!broker && phase === "preview");
    const assets = broker.pair.split("/"),
      base = checked(assets[0]),
      quote = checked(assets[1]);
    requireShape(base !== quote && fiat.has(base) && fiat.has(quote) && quote === broker.currency);
    const owner = directory.externals.find((x) => x.id === broker.externalId);
    requireShape(
      owner?.kind === "BROKER" &&
        owner.status === "ACTIVE" &&
        owner.version === broker.externalVersion,
    );
    exact(broker.quantity, precision(base));
    exact(broker.price, 18);
    exact(broker.pnl, precision(quote));
    exact(broker.fee, precision(quote));
    return;
  }
  requireShape(!broker);
  if (fee) binding(directory, fee);
  if (legs.length === 2) {
    const a = checked(legs[0]),
      b = checked(legs[1]);
    requireShape(
      a.proof !== b.proof &&
        (a.network !== b.network || normalize(a.reference) !== normalize(b.reference)),
    );
  }
  let bank: Recipient | undefined;
  for (const leg of legs) {
    const ext = binding(directory, leg);
    requireShape(channels(directory, ext, leg.currency).some((x) => x.code === leg.channel));
    const reference = normalize(leg.reference);
    requireShape(leg.network ? /^[a-f0-9]{64}$/.test(reference) : !!reference);
    if (leg.legId === "in") {
      requireShape(!leg.recipientVersion && !leg.revealId);
      continue;
    }
    const row = payees(directory, party, leg.currency, leg.channel).find(
      (x) => x.id === leg.recipientId,
    );
    requireShape(!!row && row.version === leg.recipientVersion);
    if (leg.network) requireShape(row.network === leg.network && !leg.revealId);
    else {
      requireShape(!!row.bank && access.profile.grants.includes("BANK_REVEAL"));
      bank = row;
    }
  }
  if (phase === "reveal")
    requireShape(!!bank && !checked(legs[0]).revealId && safeRegistryText(input.reason));
  else if (bank)
    requireShape(!!checked(legs[0]).revealId && !!expiresAt && Date.parse(expiresAt) > Date.now());
  return bank;
}

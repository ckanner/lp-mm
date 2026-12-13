import * as w from "@lpmm/contracts/movements";
import { requireShape } from "@lpmm/contracts/operations";
import type { External } from "@lpmm/contracts/registry";
import type { Access } from "@lpmm/session/identity";
import {
  channels,
  type Directory,
  dual,
  outbound,
  type Payment,
  payees,
  precision,
  validAmount,
  validate,
} from "./movements";
import { compact } from "./reconChecks";
import { fiat } from "./registry";

export const blank = {
  account: "",
  currency: "",
  network: "",
  recipient: "",
  amount: "",
  reference: "",
  proof: "",
  source: "",
};
export type Part = typeof blank;
export const feeFields = { account: "", currency: "", amount: "" };
export const brokerFields = {
  account: "",
  pair: "",
  quantity: "",
  price: "",
  pnl: "",
  fee: "",
  reference: "",
};
export type Form = {
  kind: w.Kind;
  operationId: string;
  party: string;
  incoming: Part;
  outgoing: Part;
  fee: typeof feeFields;
  broker: typeof brokerFields;
  memo: string;
  reason: string;
  proof: string;
};
export function wallets(directory: Directory, kind: w.Kind, isOut: boolean, access: Access) {
  return directory.externals.filter(
    (e) =>
      e.kind === "CEX" ||
      (e.kind === "BANK" &&
        (isOut ? access.profile.grants.includes("BANK_REVEAL") : kind !== "TOP_UP")),
  );
}
// A venue may charge a bound asset without moving it over a network.
export function boundCurrencies(directory: Directory, account?: External) {
  if (account?.status !== "ACTIVE") return [];
  return directory.codes.filter(
    (x) =>
      x.kind === "CURRENCY" &&
      x.status === "ACTIVE" &&
      precision(x.code) >= 0 &&
      account.kind === (fiat.has(x.code) ? "BANK" : "CEX") &&
      account.accounts.some((a) => a.status === "ACTIVE" && a.currency === x.code),
  );
}
export function currencies(directory: Directory, account?: External) {
  if (!account) return [];
  return boundCurrencies(directory, account).filter(
    (x) => channels(directory, account, x.code).length,
  );
}
export function endpoint(directory: Directory, leg: Part) {
  const account = directory.externals.find((x) => x.id === leg.account);
  const supported = account ? channels(directory, account, leg.currency) : [];
  const bank = account?.kind === "BANK";
  const channel = bank ? account.provider : leg.network;
  return { account, supported, channel, bank };
}
function binding(directory: Directory, row: typeof feeFields) {
  const ext = directory.externals.find((item) => item.id === row.account);
  const account = ext?.accounts.find((a) => a.currency === row.currency);
  requireShape(!!account && !!ext);
  return {
    externalId: ext.id,
    externalVersion: ext.version,
    ledgerKey: account.ledgerKey,
    currency: row.currency,
    amount: compact(row.amount),
  };
}
function leg(directory: Directory, part: Part, legId: "in" | "out", party: string) {
  const { channel } = endpoint(directory, part);
  const recipient = payees(directory, party, part.currency, channel).find(
    (item) => item.id === part.recipient,
  );
  requireShape(validAmount(part.amount, part.currency, legId));
  return {
    ...binding(directory, part),
    legId,
    channel,
    network: part.network,
    reference: part.reference,
    proof: part.proof,
    source: part.source,
    recipientId: part.recipient,
    recipientVersion: recipient?.version ?? "",
    revealId: "",
  };
}
function broker(directory: Directory, b: typeof brokerFields) {
  const { account, pair, quantity, price, pnl, fee, reference } = b;
  const owner = directory.externals.find((x) => x.id === account);
  requireShape(!!owner);
  return {
    externalId: account,
    externalVersion: owner.version,
    pair,
    quantity: compact(quantity),
    price: compact(price),
    pnl: compact(pnl),
    fee: compact(fee),
    currency: pair.split("/")[1],
    reference,
  };
}
export function prepareDraft(d: Form, directory: Directory, access: Access) {
  try {
    const { kind, operationId, party, reason, memo } = d;
    const legs = [];
    const close = kind === "BROKER_CLOSE";
    if (outbound(kind)) legs.push(leg(directory, d.outgoing, "out", party));
    if (!close && (!outbound(kind) || dual(kind)))
      legs.push(leg(directory, d.incoming, "in", party));
    const hasFee = d.fee.account || d.fee.amount || d.fee.currency;
    if (hasFee) requireShape(validAmount(d.fee.amount, d.fee.currency, "in"));
    const request = w.request({
      operationId,
      kind,
      party,
      legs,
      reason,
      memo,
      ...(hasFee ? { fee: binding(directory, d.fee) } : {}),
      ...(close ? { broker: broker(directory, d.broker) } : {}),
    });
    const payment: Payment = { request, directory };
    const reveal = outbound(kind) && fiat.has(d.outgoing.currency);
    validate(access, payment, reveal ? "reveal" : "preview");
    return payment;
  } catch {
    return;
  }
}

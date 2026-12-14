import { entry } from "./books";
import { revision } from "./checkup";
import {
  amount,
  asset,
  blank,
  boolean,
  choice,
  id,
  list,
  object,
  optional,
  pair,
  positive,
  ref,
  requireShape,
  signed,
  text,
  timestamp,
  version,
} from "./opsFields";
import { changeFields, safeName, subject } from "./registry";

// Only the reference is an external, hash-bound value. Visible proof, source,
// note and memo are internal labels and must never carry a bank account.
export function label(value: string) {
  return !/\d{8}/.test(value);
}
export function alias(value: unknown) {
  const name = id(value);
  requireShape(label(name));
  return name;
}
function proof(value: unknown) {
  const key = ref(value);
  requireShape(label(key));
  return key;
}
function reason(value: unknown) {
  const note = text(value);
  requireShape(safeName(note));
  return note;
}
function memo(value: unknown) {
  const note = text(value);
  requireShape(!!note.trim() && label(note) && Array.from(note).length <= 500);
  return note;
}
export const kinds = [
  "RECEIPT",
  "DELIVERY",
  "DEPOSIT",
  "CAPITAL_IN",
  "CAPITAL_OUT",
  "TRANSFER",
  "TOP_UP",
  "EXCHANGE",
] as const;
const kind = choice(...kinds, "BROKER_CLOSE");
const common = { operationId: id, party: blank(subject) };
const account = { externalId: id, externalVersion: version };
const accountLine = { ledgerKey: ref, currency: asset };
const legFields = {
  legId: choice("in", "out"),
  externalId: id,
  ...accountLine,
  channel: subject,
  network: blank(id),
  amount: signed,
  source: blank(alias),
  recipientId: blank(id),
};
const leg = object({
  ...legFields,
  externalVersion: version,
  reference: ref,
  proof: alias,
  recipientVersion: blank(version),
  revealId: blank(id),
});
const fee = object({ ...account, ...accountLine, amount: positive });
const view = object({ ...legFields, occurredAt: timestamp });
const broker = object({
  ...account,
  pair,
  quantity: positive,
  price: positive,
  pnl: signed,
  fee: amount,
  currency: asset,
  reference: ref,
});
const input = {
  ...common,
  kind,
  legs: list(leg),
  fee: optional(fee),
  broker: optional(broker),
  memo: blank(memo),
  reason,
};
export const request = object(input);
export const submit = object({ ...input, snapshot: revision });
export const reveal = object({
  ...changeFields,
  proof,
  action: choice("REVEAL"),
  target: choice("RECIPIENT"),
  id,
  movementId: id,
  legId: choice("out"),
  ...accountLine,
  amount: positive,
  externalId: id,
  externalRevision: version,
});
const warning = choice(
  "OPPOSITE",
  "EXCESS",
  "INSUFFICIENT_BALANCE",
  "RATE_DEVIATION",
  "RATE_UNCONFIRMED",
  "BROKER_UNCONFIRMED",
);
export const preview = object({
  ...common,
  kind,
  asOf: timestamp,
  canSubmit: boolean,
  snapshot: blank(revision),
  warnings: list(warning),
  legs: list(view),
  entries: list(entry),
  netBefore: blank(signed),
  netAfter: blank(signed),
  rate: blank(positive),
  marketRate: blank(positive),
  thresholdBps: blank(amount),
});
const item = object({
  ...common,
  kind: choice(...kinds),
  status: choice("POSTED", "REVERSED"),
  at: timestamp,
  journalId: id,
  legs: list(view),
  fee: optional(fee),
});
export const page = object({ asOf: timestamp, nextCursor: text, items: list(item) });
export type Kind = ReturnType<typeof kind>;
export type Leg = ReturnType<typeof leg>;
export type Fee = ReturnType<typeof fee>;
export type Request = ReturnType<typeof request>;
export type Preview = ReturnType<typeof preview>;
export type Item = ReturnType<typeof item>;
export type Warning = ReturnType<typeof warning>;
export type View = ReturnType<typeof view>;

function pendingID(value: unknown) {
  const key = id(value);
  requireShape(/^P-[a-f0-9]{32}$/.test(key));
  return key;
}
const pendingLeg = object({
  legId: choice("in", "out"),
  externalId: id,
  ...accountLine,
  channel: subject,
  network: blank(id),
  amount: signed,
  occurredAt: timestamp,
});
const pendingItem = object({
  pendingId: pendingID,
  kind: choice(...kinds),
  party: blank(subject),
  recordedAt: timestamp,
  legs: list(pendingLeg),
});
export const pendingPage = object({ asOf: timestamp, nextCursor: text, items: list(pendingItem) });
export type PendingPage = ReturnType<typeof pendingPage>;
export type PendingLeg = ReturnType<typeof pendingLeg>;
export type PendingItem = ReturnType<typeof pendingItem>;

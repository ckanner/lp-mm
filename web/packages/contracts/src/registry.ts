import { resourceRef } from "./operations";
import {
  asset,
  blank,
  checkRegistryAudit,
  choice,
  count,
  id,
  list,
  object,
  optional,
  privateNumber,
  ref,
  requireShape,
  signed,
  text,
  timestamp,
  timestampMicros as updated,
  version,
} from "./opsFields";

// Subject codes may contain dots and colons. Operation IDs use the narrower
// session grammar. Full bank numbers have no place in list or audit records.
export const codePattern = /^[A-Za-z0-9][A-Za-z0-9_.:-]{0,63}$/;
export const assetPattern = /^[A-Z][A-Z0-9]{1,11}$/;
export const numberPattern = /^\d{8,34}$/;
export function safeName(value: string) {
  return (
    !!value &&
    Array.from(value).length <= 120 &&
    value.trim() === value &&
    !/[\p{Cc}\p{Cf}]|\d{8}/u.test(value)
  );
}
export function safeRegistryText(value: string) {
  return safeName(value) && !privateNumber.test(value);
}
function name(value: unknown) {
  const checked = text(value);
  requireShape(safeRegistryText(checked));
  return checked;
}
export function subject(value: unknown) {
  const checked = text(value);
  requireShape(codePattern.test(checked));
  return checked;
}
export { updated };

const state = { status: choice("ACTIVE", "DISABLED"), version, updatedAt: updated };
const kind = choice("ENTITY", "VENUE", "CURRENCY", "CHANNEL");
const channel = choice("BANK", "CHAIN");
const dictionaryFields = { kind, code: subject };
const page = { entity: id, asOf: timestamp, nextCursor: text };
export const dictionary = object({
  ...state,
  ...dictionaryFields,
  name,
  channelType: optional(channel),
});
export const dictionaries = object({ ...page, items: list(dictionary) });
const dimensions = {
  role: choice(
    "CLIENT",
    "TRADING",
    "FEE",
    "EQUITY",
    "VENUE",
    "BANK",
    "BROKER_POSITION",
    "BROKER_MARGIN",
    "BROKER",
    "MARGIN",
  ),
  owner: subject,
  subaccount: ref,
  currency: asset,
};
export const dimensionsOf = object(dimensions);
const accountFields = {
  ...dimensions,
  ledgerKey: ref,
  category: choice("CLIENT", "TRADING", "FEE", "EQUITY", "VENUE", "BANK", "BROKER", "MARGIN"),
  // Derived from role (15), owner (64), subaccount (128), currency (12)
  // and three " / " separators. Operator-entered labels keep their own limit.
  name(value: unknown) {
    const label = text(value);
    requireShape(!!label.trim() && Array.from(label).length <= 228);
    return label;
  },
};
const accountRow = object({
  ...state,
  ...accountFields,
  balance: signed,
  externalId: optional(id),
});
export function account(value: unknown) {
  const row = accountRow(value);
  if (row.role === "BANK") {
    requireShape(!privateNumber.test(row.subaccount));
    requireShape(row.name === [row.role, row.owner, row.subaccount, row.currency].join(" / "));
  }
  return row;
}
export const preview = object({
  ...accountFields,
  status: choice(""),
  version: choice(""),
  updatedAt: choice(""),
  balance: choice("0"),
});
export const accounts = object({ ...page, items: list(account) });
const bankFields = { holder: name, bankName: name, region: regionCode };
function regionCode(value: unknown) {
  const code = text(value);
  requireShape(/^[A-Z]{2}$/.test(code));
  return code;
}
function suffix(value: unknown) {
  const checked = text(value);
  requireShape(/^\d{4}$/.test(checked));
  return checked;
}
function number(value: unknown) {
  const checked = text(value);
  requireShape(numberPattern.test(checked) && /[1-9]/.test(checked));
  return checked;
}
export const bankView = object({ ...bankFields, last4: suffix });
export const bankInput = object({ ...bankFields, number });
const externalFields = {
  id,
  kind: choice("BANK", "CEX", "BROKER"),
  name,
  provider: subject,
  accountAlias: subject,
};
export const external = object({
  ...state,
  ...externalFields,
  bank: optional(bankView),
  accounts: list(account),
});
export const externals = object({ ...page, items: list(external) });
export const changeFields = { operationId: id, reason: name, proof: ref, expectedVersion: count };
export const dictionaryChange = object({
  ...changeFields,
  ...dictionaryFields,
  action: choice("CREATE", "RENAME", "DISABLE"),
  name: optional(name),
  channelType: optional(channel),
});
export const accountChange = object({
  ...changeFields,
  ...dimensions,
  action: choice("CREATE", "DISABLE"),
});
export const externalCreate = object({
  ...changeFields,
  ...externalFields,
  action: choice("CREATE"),
  assets: list(asset),
  bank: optional(bankInput),
});
export const disable = object({ ...changeFields, id, action: choice("DISABLE") });
export const externalReveal = object({
  ...changeFields,
  id,
  action: choice("REVEAL"),
  target: choice("EXTERNAL"),
});
const savedReceipt = object({
  operationId: id,
  revision: version,
  status: choice("APPLIED"),
  audit: object({
    section: id,
    operationId: id,
    resourceId: resourceRef,
    kind: id,
    oldValue: text,
    newValue: text,
    currency: text,
    version,
    actor: id,
    effectiveAt: timestamp,
    reason: text,
  }),
});
export function applied(value: unknown) {
  const row = savedReceipt(value);
  // Non-registry receipts use the original reason format.
  requireShape(safeName(row.audit.reason));
  checkRegistryAudit(row.audit);
  return row;
}
export const disclosure = object({ revealId: id, expiresAt: timestamp, number });
export const revealed = object({ receipt: applied, disclosure: optional(disclosure) });
export type Disclosure = ReturnType<typeof disclosure>;
export type Entry = ReturnType<typeof dictionary>;
export type Ledger = ReturnType<typeof account>;
export type Preview = ReturnType<typeof preview>;
export type Dimensions = ReturnType<typeof dimensionsOf>;
export type External = ReturnType<typeof external>;
export type Bank = ReturnType<typeof bankInput>;

const payee = {
  id,
  ownerKind: choice("OWN", "CUSTOMER"),
  currency: asset,
  channel: subject,
  network: optional(id),
  address: optional(text),
};
export const recipient = object({
  ...state,
  ...payee,
  party: blank(subject),
  bank: optional(bankView),
});
export const recipients = object({ ...page, items: list(recipient) });
export const addRecipient = object({
  ...changeFields,
  ...payee,
  party: optional(subject),
  action: choice("CREATE"),
  bank: optional(bankInput),
});
export type Recipient = ReturnType<typeof recipient>;

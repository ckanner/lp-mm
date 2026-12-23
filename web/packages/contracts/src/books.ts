import { revision } from "./checkup";
import { audit, journal as cashJournal, changed } from "./operations";
import {
  amount,
  asset,
  blank,
  boolean,
  choice,
  count,
  id,
  list,
  nullable,
  object,
  optional,
  readSized,
  ref,
  requireShape,
  signed,
  text,
  timestamp,
  version,
} from "./opsFields";
import { subject } from "./registry";

const category = choice(
  "BANK",
  "VENUE",
  "TRADING",
  "FEE",
  "EQUITY",
  "CLIENT",
  "BROKER",
  "MARGIN",
  "CUSTODY",
);
const base = { entity: id, asOf: timestamp, zone: text, nextCursor: text };
export const journalCode = /^J-(?:CASH-)?[1-9]\d{0,18}$/;
export const eventCode = /^[A-Z][A-Z0-9_]{0,63}$/;
function journalID(value: unknown) {
  const key = id(value);
  requireShape(journalCode.test(key));
  return key;
}
function event(value: unknown) {
  const name = text(value);
  requireShape(eventCode.test(name));
  return name;
}
export const entry = object({
  ledgerKey: ref,
  category,
  currency: asset,
  side: choice("D", "C"),
  amount: signed,
});
const link = object({
  type: choice(
    "ORDER",
    "TRIGGER",
    "CLIENT_ORDER",
    "QUOTE",
    "FILL",
    "HEDGE",
    "OPERATION",
    "OBLIGATION",
    "JOURNAL",
    "EVIDENCE",
  ),
  reference: ref,
  party: blank(subject),
});
export const linkLimit = 50;
function totalLinks(value: unknown) {
  requireShape(
    typeof value === "number" &&
      Number.isInteger(value) &&
      value > linkLimit &&
      value <= 2147483647,
  );
  return value;
}
function linkCursor(value: unknown) {
  const cursor = text(value);
  requireShape(/^L\.[1-9]\d{0,9}\.[a-f0-9]{64}$/.test(cursor));
  return cursor;
}
export const journal = object({
  id: journalID,
  kind: event,
  status: choice("POSTED", "REVERSED"),
  at: timestamp,
  source: choice("CUSTOMER", "HEDGE", "MOVEMENT", "SETTLEMENT", "CORRECTION", "LEDGER"),
  version: choice("1", "2"),
  reversible: boolean,
  blockedReason: choice(
    "",
    "REVERSAL",
    "ALREADY_REVERSED",
    "UNSUPPORTED",
    "ALLOCATED",
    "RESERVED",
    "FORBIDDEN",
  ),
  reverses: blank(journalID),
  reversedBy: blank(journalID),
  links: list(link),
  linkCount: optional(totalLinks),
  nextLinkCursor: optional(linkCursor),
  entries: list(entry),
});
export type Journal = ReturnType<typeof journal>;
export const journals = object({ ...base, items: list(journal) });

function snapshot(value: unknown) {
  const key = text(value);
  requireShape(/^[1-9]\d{0,18}\.[a-f0-9]{64}$/.test(key));
  return key;
}
function day(value: unknown) {
  const date = text(value);
  timestamp(`${date}T00:00:00.000Z`);
  return date;
}
const tab = choice("balances", "settlement", "fees");
export type Tab = ReturnType<typeof tab>;
export const balance = object({
  kind: choice("CUSTOMER", "BROKER", "FEE", "ACCOUNT"),
  ledgerKey: blank(ref),
  category,
  party: blank(subject),
  venue: blank(subject),
  currency: asset,
  amount: signed,
  day: blank(day),
  openIn: nullable(amount),
  openOut: nullable(amount),
  unallocated: nullable(signed),
  oldestAt: nullable(timestamp),
  ageDays: nullable(count),
  limitAsset: blank(asset),
  limit: nullable(amount),
  used: nullable(amount),
  utilizationPct: nullable(amount),
  shadowRelease: nullable(amount),
  shadowState: choice("PREVIEW", "UNALLOCATED", "DEPOSIT", "UNAVAILABLE", "NONE"),
});
export type Balance = ReturnType<typeof balance>;
export const balances = object({ ...base, tab, snapshot, items: list(balance) });
export const exportCommand = object({
  operationId: id,
  tab,
  snapshot,
  currency: optional(asset),
  category: optional(category),
  party: optional(subject),
  venue: optional(subject),
  from: optional(timestamp),
  until: optional(timestamp),
});
function rows(value: unknown) {
  requireShape(typeof value === "number" && Number.isSafeInteger(value) && value >= 0);
  return value;
}
function encoded(value: unknown) {
  requireShape(
    typeof value === "string" &&
      value.length > 0 &&
      value.length <= Math.ceil((8 * 1024 * 1024) / 3) * 4,
  );
  return value;
}
export const file = object({
  filename: choice("lp-mm-balances.csv", "lp-mm-settlement.csv", "lp-mm-fees.csv"),
  contentType: choice("text/csv; charset=utf-8"),
  sha256: revision,
  data: encoded,
  rows,
});
export type FilePart = ReturnType<typeof file>;
const envelope = object({ receipt: changed, download: optional(file) });
export function readExport(body: string) {
  return readSized(envelope, body, 12 * 1024 * 1024);
}

export const movementSummary = object({
  journalId: journalID,
  reverses: blank(journalID),
  kind: choice(
    "RECEIPT",
    "DELIVERY",
    "DEPOSIT",
    "CAPITAL_IN",
    "CAPITAL_OUT",
    "TRANSFER",
    "EXCHANGE",
    "TOP_UP",
  ),
  status: choice("POSTED", "REVERSED"),
});
export const movementReceipt = object({
  operationId: id,
  revision: version,
  status: choice("APPLIED"),
  audit,
  current: optional(movementSummary),
  journal: optional(cashJournal),
});

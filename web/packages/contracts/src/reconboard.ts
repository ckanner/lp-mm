import {
  amount,
  asset,
  blank,
  choice,
  count,
  id,
  list,
  nullable,
  object,
  optional,
  pair,
  reason,
  ref,
  requireShape,
  signed,
  text,
  timestamp,
  version,
} from "./opsFields";
import { safeName, subject, updated } from "./registry";
export const layers = ["TRIAL", "TRADING", "EXTERNAL", "ORDER", "SETTLEMENT"] as const;
export const checks = {
  "RECON-01": "TRADING",
  "RECON-02": "ORDER",
  "RECON-03": "EXTERNAL",
  "RECON-04": "TRIAL",
  "RECON-05": "TRADING",
  "RECON-06": "TRADING",
  "RECON-07": "TRADING",
  "RECON-08": "EXTERNAL",
  "RECON-09": "EXTERNAL",
  "SETTLE-01": "SETTLEMENT",
  "SETTLE-02": "SETTLEMENT",
  "SETTLE-03": "SETTLEMENT",
  "SETTLE-04": "SETTLEMENT",
} as const;
export type Code = keyof typeof checks;
export type Layer = (typeof layers)[number];
const layer = choice(...layers);
const state = choice("MATCH", "DIFFERENCE", "UNKNOWN", "EMPTY");
function code(value: unknown) {
  const key = id(value);
  requireShape(Object.hasOwn(checks, key));
  return key as Code;
}
export const batchPattern = /^B-[1-9]\d{0,18}$/;
export const issuePattern = /^[DK]-[1-9]\d{0,18}-[1-9]\d{0,18}$/;
export const cashPattern = /^J-CASH-[1-9]\d{0,18}$/;
function batch(value: unknown) {
  const checked = id(value);
  requireShape(batchPattern.test(checked));
  return checked;
}
function day(value: unknown) {
  const checked = text(value);
  timestamp(`${checked}T00:00:00.000Z`);
  return checked;
}
function finding(value: unknown) {
  const checked = id(value);
  requireShape(issuePattern.test(checked));
  return checked;
}
function journal(value: unknown) {
  const checked = id(value);
  requireShape(cashPattern.test(checked));
  return checked;
}
function symbol(value: unknown) {
  const checked = text(value);
  return checked.includes("/") ? pair(checked) : asset(checked);
}
const summary = object({
  layer,
  code: blank(code),
  state,
  count,
  missing: count,
  differences: count,
  unexplained: count,
});
export function safeAlias(value: string) {
  return !/\d{8}/.test(value);
}
function proof(value: unknown) {
  const checked = ref(value);
  requireShape(safeAlias(checked));
  return checked;
}
export function note(value: unknown) {
  const checked = reason(value);
  requireShape(safeName(checked));
  return checked;
}
const verification = object({
  actor: subject,
  at: updated,
  proof,
  reason: note,
  journalId: blank(journal),
});
const readLine = object({
  id,
  version: count,
  layer,
  code,
  asset: blank(symbol),
  venue: blank(ref),
  account: blank(ref),
  reference: text,
  orderKind: optional(choice("SPOT", "FX")),
  field: text,
  expected: text,
  observed: text,
  difference: nullable(signed),
  tolerance: blank(amount),
  state: choice("MATCH", "DIFFERENCE", "UNKNOWN"),
  severity: choice("RED", "YELLOW", "NONE"),
  reason: choice(
    "",
    "DIFFERENCE",
    "MISSING_INTERNAL",
    "MISSING_EXTERNAL",
    "NO_SNAPSHOT",
    "UNCONFIRMED",
    "UNMAPPED",
    "TOLERATED",
    "COMBINED_DIFFERENCE",
  ),
  proof: blank(proof),
  recordedBy: blank(subject),
  recordedAt: blank(updated),
  verification: nullable(verification),
});
// An order's remote identifier and a fill's order identifier are opaque
// venue values. A decimal-looking name is still compared byte for byte.
export function orderIdentifier(row: { field: string }) {
  return row.field === "REMOTE_ID" || row.field === "ORDER_ID";
}
// The cut records /S? when an existing hold has no obligation. Keep this
// anomaly readable without admitting '?' into any other reference or request.
export function line(value: unknown) {
  const row = readLine(value);
  const identifier = orderIdentifier(row);
  if (identifier) {
    requireShape(row.code === "RECON-02" && row.layer === "ORDER" && row.difference === null);
    if (row.field !== "REMOTE_ID" || row.expected !== "[UNCONFIRMED]") blank(ref)(row.expected);
    blank(ref)(row.observed);
  } else requireShape(row.expected !== "NO_OBLIGATION");
  if (row.observed === "NO_OBLIGATION" && !identifier) {
    const match = /^B([1-9]\d{0,18})\/H([1-9]\d{0,18})\/S\?$/.exec(row.reference);
    requireShape(
      !!match &&
        match.slice(1).every((id) => BigInt(id) <= 9223372036854775807n) &&
        row.layer === "SETTLEMENT" &&
        row.code === "SETTLE-04" &&
        row.field === "HOLD" &&
        row.state === "DIFFERENCE" &&
        row.severity === "RED" &&
        row.reason === "DIFFERENCE" &&
        row.difference === null,
    );
  } else blank(ref)(row.reference);
  return row;
}
const cut = { batch, asOf: updated, day };
export const page = object({
  entity: subject,
  ...cut,
  zone: text,
  owner: subject,
  state,
  bankScope: choice("CAPTURED", "NO_ENABLED_BANKS", "UNCONFIRMED", "NO_SNAPSHOT"),
  layers: list(summary),
  checks: list(summary),
  items: list(line),
  nextCursor: text,
});
const evidence = { operationId: id, proof, reason: note };
export const bank = object({
  ...evidence,
  ...cut,
  account: ref,
  asset,
  expectedVersion: count,
  amount: signed,
});
export const verify = object({
  ...evidence,
  batch,
  findingId: finding,
  expectedVersion: version,
  journalId: optional(journal),
});
export type Page = ReturnType<typeof page>;
export type Line = ReturnType<typeof line>;
export type Summary = ReturnType<typeof summary>;

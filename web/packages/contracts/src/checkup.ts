import {
  asset,
  blank,
  boolean,
  choice,
  id,
  list,
  object,
  optional,
  pair,
  reason,
  requireShape,
  text,
} from "./opsFields";
import { subject, updated } from "./registry";

function total(value: unknown) {
  requireShape(typeof value === "number" && Number.isSafeInteger(value) && value >= 0);
  return value;
}
export function revision(value: unknown) {
  const hash = text(value);
  requireShape(/^[0-9a-f]{64}$/.test(hash));
  return hash;
}
const route = [
  "externals",
  "pairs",
  "prices",
  "settings",
  "risk",
  "parties",
  "recipients",
] as const;
const finding = object({
  id,
  severity: choice("RED", "YELLOW"),
  code: choice(
    "ACCOUNT_BINDING",
    "ANCHOR_RATE",
    "FIAT_BANK",
    "MISSING_SPREAD",
    "TIER_LIMIT",
    "NO_ROUTE",
    "BOOK_INVALID",
    "POSITION_LIMIT",
    "VENUE_FEE",
    "CUSTOMER_LIMIT",
    "DEPEG_THRESHOLD",
    "NO_RECIPIENT",
    "POSITION_BAND",
    "STALE_SPEC",
  ),
  description: reason,
  revision,
  asOf: updated,
  section: choice(...route),
  resourceId: blank(id),
  party: optional(subject),
  subject: optional(subject),
  pair: optional(pair),
  venue: optional(subject),
  instrument: optional(pair),
  currency: optional(asset),
});
const step = object({
  section: choice(...route, "dictionaries", "accounts", "checkup"),
  label: reason,
});
const guide = object({
  id: choice("VENUE", "BANK", "FIAT", "PAIR", "CUSTOMER"),
  title: reason,
  steps: list(step),
});
const fiat = choice("AUD", "CAD", "CHF", "EUR", "GBP", "HKD", "JPY", "SGD", "USD");
const report = object({
  simulatedCurrency: blank(fiat),
  candidates: list(fiat),
  revision,
  settingsRevision: blank(subject),
  asOf: updated,
  complete: boolean,
  red: total,
  yellow: total,
  items: list(finding),
  nextCursor: text,
  guides: list(guide),
});
export function checkup(value: unknown) {
  const result = report(value);
  let prior = "";
  for (const currency of result.candidates) {
    requireShape(currency > prior);
    prior = currency;
  }
  requireShape(!result.simulatedCurrency || result.candidates.includes(result.simulatedCurrency));
  return result;
}
export type Report = ReturnType<typeof checkup>;
export type Finding = ReturnType<typeof finding>;

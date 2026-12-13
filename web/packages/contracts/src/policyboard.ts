import { detail, fingerprint, verifyDetail } from "./approvedValues";

export { needsDetail, type Selection } from "./approvedValues";
export { historyKind, type RuleHistory, ruleHistory } from "./ruleHistory";

import { revision } from "./checkup";
import {
  asset,
  blank,
  boolean,
  choice,
  count,
  id,
  list,
  object,
  optional,
  pair,
  reason,
  ref,
  requireShape,
  text,
  version,
} from "./opsFields";
import { subject, updated } from "./registry";

const shape = { revision, asOf: updated, nextCursor: text };
const account = blank(subject);
const reference = blank((input) =>
  typeof input === "string" && input.includes("/") ? pair(input) : asset(input),
);
export const domains = {
  parties: ["CREDIT_LIMIT", "DEPOSIT_LIMIT", "NEAR_LIMIT", "RATING"],
  prices: [
    "PAIR_BPS",
    "QUOTE_TEMPLATE",
    "CUSTOMER_BPS",
    "GLOBAL_BPS",
    "MANUAL_BPS",
    "QUOTE_TTL",
    "USD_LONG",
    "USD_SHORT",
    "TIER_1",
    "TIER_2",
    "TIER_3",
    "TIER_4",
    "TIER_5",
  ],
  risk: [
    "LONG_LIMIT",
    "SHORT_LIMIT",
    "QUANTITY_THRESHOLD",
    "LONG_BAND",
    "SHORT_BAND",
    "LONG_CAP",
    "SHORT_CAP",
    "LONG_USD",
    "SHORT_USD",
    "MINIMUM",
    "GROSS_USD",
    "LOSS_USD",
    "NORMAL_TOLERANCE",
    "FORCED_TOLERANCE",
    "MAX_EXCESS",
    "LONG_WAIT",
    "SHORT_WAIT",
    "RESUME_RISK",
  ],
  settings: [
    "SINGLE_LIMIT",
    "DAILY_LIMIT",
    "VENUE_ENABLED",
    "FIAT_ENABLED",
    "ANCHOR_RATE",
    "DEPEG_LOWER",
    "DEPEG_UPPER",
    "HALT",
  ],
  pairs: ["PAIR_ENABLED", "PAIR_SETUP"],
  venues: ["SOURCE_ENABLED", "SCHEDULE", "FEE_RATE", "FX_FEE", "MARKET_TTL"],
} as const;
const ruleRow = object({
  detail: optional(detail),
  resourceId: id,
  section: choice("parties", "prices", "risk", "settings", "pairs", "venues"),
  kind: choice(...Object.values(domains).flat()),
  name: reason,
  value: blank(reason),
  unit: blank(reason),
  source: choice(
    "ops_resources",
    "trading_policies",
    "fiat_versions",
    "ops_policy_versions",
    "positions",
    "execution_controls",
  ),
  description: reason,
  version: count,
  positionVersion: optional(count),
  actor: account,
  updatedAt: blank(updated),
  sensitive: boolean,
  editable: boolean,
  options: list(reason),
  party: account,
  subject: account,
  pair: reference,
  venue: account,
  instrument: reference,
  account,
});
export function rule(input: unknown) {
  const row = ruleRow(input);
  verifyDetail(row.kind, row.value, row.options, row.detail, row);
  return row;
}
export type Rule = ReturnType<typeof rule>;
export const rules = object({ ...shape, items: list(rule) });
const bookInvalid = optional((value: unknown) => {
  requireShape(value === true);
  return value;
});
const leg = object({ instrument: pair, venues: list(subject), blocked: boolean, bookInvalid });
export const activePairs = object({
  ...shape,
  items: list(
    object({
      party: subject,
      subject,
      pair,
      version,
      enabled: boolean,
      quoting: boolean,
      blocked: boolean,
      bookInvalid,
      legs: list(leg),
      section: choice("pairs"),
    }),
  ),
});
export const venues = object({
  ...shape,
  items: list(
    object({
      externalId: id,
      venue: subject,
      account: subject,
      kind: choice("CEX", "BROKER"),
      enabled: boolean,
      lastMarketAt: blank(updated),
      lastHealthyAt: blank(updated),
      version,
      section: choice("venues"),
    }),
  ),
});

function rationale(value: unknown) {
  const note = reason(value);
  requireShape(note.trim() === note);
  return note;
}
const common = { operationId: id, reason: rationale };
const action = { ...common, expectedVersion: version };
const ruleChange = object({
  ...action,
  resourceId: id,
  oldValue: text,
  value: reason,
  detailFingerprint: optional(fingerprint),
});
export function change(input: unknown) {
  const checked = ruleChange(input);
  requireShape(
    !!checked.detailFingerprint ===
      /^(?:SCHEDULE|QUOTE_TEMPLATE|RATING|PAIR_SETUP)-/.test(checked.resourceId),
  );
  if (checked.resourceId.startsWith("PAIR_SETUP-")) {
    requireShape(/^PAIR_SETUP-[a-f0-9]{24}$/.test(checked.resourceId));
    requireShape(checked.oldValue === "UNCONFIGURED" && id(checked.value) !== checked.oldValue);
  }
  return checked;
}
export const halt = object(common);
export const resume = object({ ...action, proof: ref });
export const restore = object({ ...action, instrument: pair, positionVersion: count });

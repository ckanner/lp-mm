import { fingerprint, selection, verifyDetail } from "./approvedValues";
import { audit } from "./operations";
import {
  blank,
  choice,
  count,
  id,
  object,
  optional,
  pair,
  requireShape,
  version,
} from "./opsFields";
import { subject } from "./registry";

type RecordKey = Pick<ReturnType<typeof audit>, "section" | "kind" | "resourceId">;
const sections = {
  QUOTE_TEMPLATE: "prices",
  RATING: "parties",
  SCHEDULE: "venues",
  PAIR_SETUP: "pairs",
} as const;
const action = choice("QUOTE_TEMPLATE", "RATING", "SCHEDULE", "PAIR_SETUP");

// Resource IDs, never the current display name, identify the old and new rules.
export function historyKind(row: RecordKey) {
  for (const kind of Object.keys(sections) as (keyof typeof sections)[]) {
    if (
      row.section === sections[kind] &&
      (row.kind === "RULE_MANAGE" ||
        (kind !== "SCHEDULE" && kind !== "PAIR_SETUP" && row.kind === kind)) &&
      row.resourceId.startsWith(`${kind}-`) &&
      /^[0-9a-f]{24}$/.test(row.resourceId.slice(kind.length + 1))
    )
      return kind;
  }
  return undefined;
}

const applied = object({
  kind: action,
  resourceId: id,
  party: blank(subject),
  subject: blank(subject),
  pair: blank(pair),
  venue: blank(subject),
  instrument: blank(pair),
  account: blank(subject),
  boardBefore: version,
  boardAfter: version,
  sourceBefore: blank(count),
  sourceAfter: blank(version),
  detailFingerprint: fingerprint,
  current: selection,
  selected: selection,
});
const history = object({
  audit,
  status: choice("RECORDED", "LEGACY_UNAVAILABLE"),
  detail: optional(applied),
});

export function ruleHistory(input: unknown) {
  const record = history(input);
  const row = record.audit,
    kind = historyKind(row);
  requireShape(!!kind);
  const detail = record.detail;
  if (record.status === "LEGACY_UNAVAILABLE") {
    requireShape(kind !== "PAIR_SETUP" && detail === undefined);
    return record;
  }
  requireShape(!!detail && detail.kind === kind && detail.resourceId === row.resourceId);
  requireShape(BigInt(detail.boardAfter) === BigInt(detail.boardBefore) + 1n);
  requireShape(
    row.kind === "RULE_MANAGE" &&
      row.oldValue !== row.newValue &&
      row.version === detail.boardAfter,
  );
  requireShape(row.currency === (kind === "SCHEDULE" || kind === "PAIR_SETUP" ? "模板" : ""));
  if (kind === "PAIR_SETUP") {
    requireShape(!!detail.party && !detail.subject && !!detail.pair);
    requireShape(!detail.venue && !detail.instrument && !detail.account);
    requireShape(detail.sourceBefore === "0" && detail.sourceAfter === "1");
    requireShape(
      "setup" in detail.selected &&
        detail.selected.setup.until > row.effectiveAt.replace("Z", "000Z"),
    );
  } else if (kind === "SCHEDULE") {
    requireShape(!detail.party && !detail.subject && !detail.pair);
    requireShape(!!detail.venue && !!detail.instrument && !!detail.account);
    requireShape(!detail.sourceBefore && !detail.sourceAfter);
  } else {
    requireShape(!detail.venue && !detail.instrument && !detail.account);
    requireShape(
      !!detail.party &&
        (kind === "QUOTE_TEMPLATE"
          ? !!detail.subject && !!detail.pair
          : !detail.subject && !detail.pair),
    );
    requireShape(
      !!detail.sourceBefore &&
        detail.sourceBefore !== "0" &&
        BigInt(detail.sourceAfter) === BigInt(detail.sourceBefore) + 1n,
    );
  }
  verifyDetail(
    kind,
    row.oldValue,
    [row.newValue],
    {
      fingerprint: detail.detailFingerprint,
      current: detail.current,
      options: [detail.selected],
    },
    detail,
  );
  return record;
}
export type RuleHistory = ReturnType<typeof ruleHistory>;

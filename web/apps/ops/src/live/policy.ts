import { read, requireShape, ruleChanged } from "@lpmm/contracts/operations";
import * as w from "@lpmm/contracts/policyboard";
import { validID } from "@lpmm/contracts/session";
import type { Access } from "@lpmm/session/identity";
import { pending } from "@lpmm/session/pending";
import { units } from "@lpmm/ui/Amount";
import { distinct, validProof } from "./Items";
import { whole } from "./registry";

export type Rule = w.Rule;
export type PolicyCommand =
  | { kind: "rule"; row: Rule; input: { reason: string; value: string } }
  | { kind: "halt"; input: { reason: string } }
  | { kind: "resume"; row: Rule; input: { reason: string; proof: string } }
  | { kind: "restore"; row: Rule; input: { reason: string } };
export function policyAccess(access: Access) {
  const { grants } = access.profile;
  return whole(access) && grants.includes("OPS_CONTEXT") && grants.includes("CONFIG_READ");
}
export function setupAccess(access: Access) {
  return policyAccess(access) && access.profile.grants.includes("REGISTRY_READ");
}
export function lead(access: Access, action: string) {
  const profile = access.profile;
  return (
    policyAccess(access) &&
    profile.role === "operator" &&
    profile.tradingLead &&
    profile.grants.includes(action)
  );
}
export function rulePermission(access: Access, resource: string) {
  return lead(access, "RULE_MANAGE") && access.profile.grants.includes(resource);
}
export function enabledControl(access: Access, row: Rule) {
  if (row.value !== "true" || row.version === "0") return false;
  if (row.kind === "HALT") return lead(access, "RESUME_SENDING");
  return (
    row.kind === "RESUME_RISK" &&
    lead(access, "RESUME_RISK") &&
    access.profile.grants.includes(row.resourceId)
  );
}
const switches = [
  "SOURCE_ENABLED",
  "VENUE_ENABLED",
  "PAIR_ENABLED",
  "FIAT_ENABLED",
  "HALT",
  "RESUME_RISK",
];
export function displayValue(row: Rule, value: string) {
  if (row.kind === "PAIR_SETUP" && value === "UNCONFIGURED") return "未配置";
  if (!value) return row.kind === "QUOTE_TEMPLATE" ? "自定义配置" : "未配置";
  if (row.kind === "HALT") return value === "true" ? "已下达停发" : "允许发送";
  if (row.kind === "RESUME_RISK") return value === "true" ? "止损中" : "未止损";
  if (switches.includes(row.kind)) return value === "true" ? "启用" : "停用";
  return `${value} ${row.unit}`.trim();
}
function numeric(row: Rule, value: string) {
  if (switches.includes(row.kind)) return value === "true" || value === "false";
  if (w.needsDetail(row.kind)) return value.trim() === value;
  if (row.kind.startsWith("TIER_")) {
    const [quantity, bps, ...extra] = value.split(" / ");
    return (
      !!quantity &&
      !!bps &&
      !extra.length &&
      units(quantity, 18) !== undefined &&
      units(bps, 18) !== undefined
    );
  }
  const n = units(value, row.unit === "ms" ? 0 : 18);
  return n !== undefined && (row.unit !== "bps" || n < 10000n * 10n ** 18n);
}
function approvedSetup(access: Access, row: Rule, value: string) {
  const choice = row.detail?.options.find((item) => item.value === value);
  return (
    setupAccess(access) &&
    !!choice &&
    "setup" in choice &&
    Date.parse(choice.setup.until) > Date.now()
  );
}
export function maySet(access: Access, row: Rule, value: string) {
  return (
    row.editable &&
    (!w.needsDetail(row.kind) || !!row.detail) &&
    rulePermission(access, row.resourceId) &&
    value !== row.value &&
    row.options.includes(value) &&
    numeric(row, value) &&
    (row.kind !== "PAIR_SETUP" || approvedSetup(access, row, value))
  );
}
function checkRule(row: Rule) {
  requireShape((w.domains[row.section] as readonly string[]).includes(row.kind));
  if (row.kind === "PAIR_SETUP") {
    requireShape(row.source === "ops_policy_versions" && row.sensitive && row.unit === "模板");
    requireShape(
      !!row.party &&
        row.pair.includes("/") &&
        !row.subject &&
        !row.instrument &&
        !row.account &&
        !row.venue,
    );
    requireShape(row.value === "UNCONFIGURED" && row.version !== "0" && row.options.length > 0);
  } else if (w.needsDetail(row.kind)) {
    const calendar = row.kind === "SCHEDULE";
    requireShape(
      row.sensitive && row.source === (calendar ? "ops_policy_versions" : "ops_resources"),
    );
    requireShape(
      calendar
        ? !!row.venue && row.instrument.includes("/") && !!row.account && row.unit === "模板"
        : !!row.party && !row.unit,
    );
    if (row.kind === "QUOTE_TEMPLATE") requireShape(!!row.subject && row.pair.includes("/"));
  }
  const halt = row.kind === "HALT",
    stop = row.kind === "RESUME_RISK";
  requireShape(
    halt
      ? row.resourceId === "HALT"
      : row.resourceId.startsWith(`${row.kind}-`) &&
          /^[0-9a-f]{24}$/.test(row.resourceId.slice(row.kind.length + 1)),
  );
  requireShape(
    halt === (row.source === "execution_controls") && stop === (row.source === "positions"),
  );
  requireShape(stop === (row.positionVersion !== undefined));
  if (stop) requireShape(row.instrument.includes("/"));
  if (halt || stop) requireShape(!row.editable && !row.options.length && !!row.value);
  if (row.kind.startsWith("TIER_")) requireShape(!row.editable);
  if (row.kind.endsWith("_BPS")) requireShape(row.unit === "bps");
  if (["MARKET_TTL", "QUOTE_TTL", "MAX_EXCESS", "LONG_WAIT", "SHORT_WAIT"].includes(row.kind))
    requireShape(row.unit === "ms");
  requireShape(!row.value || numeric(row, row.value));
  requireShape(!row.editable || (row.version !== "0" && row.options.length > 0));
  distinct(row.options);
}
export function checkRules(
  data: ReturnType<typeof w.rules>,
  filter: Record<string, string>,
  minimum: string,
  access?: Access,
) {
  distinct(data.items.map((row) => row.resourceId));
  if (filter.id) requireShape(data.items.length <= 1 && !data.nextCursor);
  for (const row of data.items) {
    checkRule(row);
    if (row.kind === "PAIR_SETUP") {
      requireShape(!!access && setupAccess(access));
      for (const item of row.detail?.options ?? [])
        requireShape("setup" in item && item.setup.until > data.asOf);
    }
    requireShape(!!row.detail === (!!filter.id && w.needsDetail(row.kind)));
    requireShape(
      (!filter.id || row.resourceId === filter.id) &&
        (!filter.section || row.section === filter.section),
    );
    requireShape(!!row.actor === !!row.updatedAt);
    requireShape(row.updatedAt <= data.asOf);
    if (row.kind === "HALT") requireShape(BigInt(row.version) >= BigInt(minimum));
  }
}
export function checkPairs(data: ReturnType<typeof w.activePairs>) {
  distinct(data.items.map((row) => JSON.stringify([row.party, row.subject, row.pair])));
  for (const row of data.items) {
    requireShape(row.enabled);
    distinct(row.legs.map((leg) => leg.instrument));
    requireShape(!!row.bookInvalid === row.legs.some((leg) => !!leg.bookInvalid));
    for (const leg of row.legs) {
      requireShape(!leg.bookInvalid || leg.blocked);
      distinct(leg.venues);
      requireShape(leg.blocked || leg.venues.length > 0);
      requireShape(!leg.blocked || row.blocked);
    }
  }
}
export function checkVenues(data: ReturnType<typeof w.venues>) {
  distinct(data.items.map((row) => row.externalId));
  for (const row of data.items)
    requireShape(row.lastMarketAt <= data.asOf && row.lastHealthyAt <= data.asOf);
}
const actions = {
  rule: "RULE_MANAGE",
  halt: "HALT",
  resume: "RESUME_SENDING",
  restore: "RESUME_RISK",
} as const;
export function preparePolicy(access: Access, operationId: string, command: PolicyCommand) {
  const grant = actions[command.kind],
    read = "CONFIG_READ",
    page = "rules";
  requireShape(lead(access, grant));
  const input = { operationId, reason: command.input.reason };
  if (command.kind === "halt") {
    return {
      page: "halt" as const,
      path: "/halt",
      grant,
      read,
      body: JSON.stringify(w.halt(input)),
    };
  }
  requireShape(!pending(access.profile, "controls").read());
  const row = w.rule(command.row);
  checkRule(row);
  const base = { ...input, expectedVersion: row.version };
  if (command.kind === "rule") {
    requireShape(maySet(access, row, command.input.value));
    return {
      page,
      path: "/rules",
      grant,
      read,
      body: JSON.stringify(
        w.change({
          ...base,
          ...(row.detail ? { detailFingerprint: row.detail.fingerprint } : {}),
          oldValue: row.value,
          value: command.input.value,
          resourceId: row.resourceId,
        }),
      ),
    } as const;
  }
  requireShape(enabledControl(access, row));
  if (command.kind === "resume") {
    requireShape(row.kind === "HALT" && validProof(command.input.proof));
    return {
      page,
      path: "/resume",
      grant,
      read,
      body: JSON.stringify(w.resume({ ...base, proof: command.input.proof })),
    } as const;
  }
  requireShape(row.kind === "RESUME_RISK");
  return {
    page,
    path: "/restore-risk",
    grant,
    read,
    body: JSON.stringify(
      w.restore({ ...base, instrument: row.instrument, positionVersion: row.positionVersion }),
    ),
  } as const;
}
export function verifyPolicy(body: string, page: "halt" | "rules", command?: PolicyCommand) {
  const receipt = read(ruleChanged, body),
    row = receipt.audit;
  requireShape((page === "halt") === (row.kind === "HALT"));
  // Only a dollar limit just lowered can leave its band to be tightened.
  if (receipt.notice)
    requireShape(row.kind === "RULE_MANAGE" && /^(LONG|SHORT)_USD-/.test(row.resourceId));
  if (command)
    requireShape(row.kind === actions[command.kind] && row.reason === command.input.reason);
  if (row.kind === "HALT" || row.kind === "RESUME_SENDING") {
    requireShape(row.resourceId === "HALT" && row.section === "settings" && !row.currency);
    requireShape(
      row.kind === "HALT"
        ? ["", "HALTED", "RUNNING"].includes(row.oldValue) && row.newValue === "HALTED"
        : row.oldValue === "HALTED" && row.newValue === "RUNNING",
    );
  } else if (row.kind === "RESUME_RISK") {
    requireShape(
      row.section === "risk" &&
        /^RESUME_RISK-[0-9a-f]{24}$/.test(row.resourceId) &&
        row.oldValue === "STOPPED" &&
        row.newValue === "RESTORED" &&
        !row.currency,
    );
  } else {
    requireShape(row.kind === "RULE_MANAGE" && Object.hasOwn(w.domains, row.section));
    const kinds: readonly string[] = w.domains[row.section as Rule["section"]];
    const kind = row.resourceId.split("-")[0];
    requireShape(
      !!kind &&
        kinds.includes(kind) &&
        kind !== "RESUME_RISK" &&
        kind !== "HALT" &&
        !kind.startsWith("TIER_") &&
        /^[A-Z0-9_]+-[0-9a-f]{24}$/.test(row.resourceId),
    );
    requireShape(row.oldValue !== row.newValue);
    if (kind === "PAIR_SETUP") {
      requireShape(row.oldValue === "UNCONFIGURED" && row.currency === "模板");
      requireShape(validID(row.newValue));
    }
  }
  if (command && command.kind !== "halt") {
    requireShape(
      row.resourceId === command.row.resourceId &&
        BigInt(row.version) > BigInt(command.row.version),
    );
    if (command.kind === "rule")
      requireShape(
        row.section === command.row.section &&
          row.oldValue === command.row.value &&
          row.newValue === command.input.value &&
          row.currency === command.row.unit,
      );
  }
  return receipt;
}

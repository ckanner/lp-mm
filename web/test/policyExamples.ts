import data from "./fixtures/policyboard.json" with { type: "json" };
export function item(kind: string) {
  const row = data.rules.items.find((entry) => entry.kind === kind);
  if (!row) throw Error(kind);
  return row;
}
export const tier = item("TIER_1"),
  spread = item("GLOBAL_BPS"),
  halt = item("HALT"),
  resume = { ...halt, version: "5", value: "true" },
  stopped = { ...item("RESUME_RISK"), version: "11", positionVersion: "8", value: "true" };
export const evidence = "RECON-01";
export const reason = "复核演练";
export const grants = [
  "OPS_ALL_PARTIES",
  "OPS_ALL_ACCOUNTS",
  "CONFIG_READ",
  "REGISTRY_READ",
  "RULE_MANAGE",
  "HALT",
  "RESUME_SENDING",
  "RESUME_RISK",
  spread.resourceId,
  stopped.resourceId,
];
const stamps = {
  halt: {
    kind: "HALT",
    section: "settings",
    resourceId: "HALT",
    oldValue: "RUNNING",
    newValue: "HALTED",
    version: "5",
    currency: "",
  },
  resume: {
    kind: "RESUME_SENDING",
    section: "settings",
    resourceId: "HALT",
    oldValue: "HALTED",
    newValue: "RUNNING",
    version: "6",
    currency: "",
  },
  restore: {
    kind: "RESUME_RISK",
    section: "risk",
    resourceId: stopped.resourceId,
    oldValue: "STOPPED",
    newValue: "RESTORED",
    version: "18",
    currency: "",
  },
  rule: {
    kind: "RULE_MANAGE",
    section: "prices",
    resourceId: spread.resourceId,
    oldValue: spread.value,
    newValue: "20",
    version: "2",
    currency: spread.unit,
  },
};
export function applied(kind: keyof typeof stamps, operationId: string, actor = "OP-1") {
  return {
    operationId,
    revision: "26",
    status: "APPLIED",
    audit: { ...stamps[kind], operationId, actor, effectiveAt: "2026-12-12T18:13:00.000Z", reason },
  };
}
export const noRows = { ...data.rules, items: [] };

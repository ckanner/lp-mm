import sample from "./fixtures/checkup.json" with { type: "json" };
import findings from "./fixtures/checkup-anchors.json" with { type: "json" };
import board from "./fixtures/policyboard.json" with { type: "json" };
import registry from "./fixtures/registry.json" with { type: "json" };
import { item } from "./policyExamples";

// Each finding was returned by a separate PG19 inspection. Only the envelope
// and downstream pages below are synthetic. Never combine their snapshots.
export const grants = [
  "CHECKS_READ",
  "CONFIG_READ",
  "REGISTRY_READ",
  "BENEFICIARY_READ",
  "OPS_ALL_PARTIES",
  "OPS_ALL_ACCOUNTS",
];
export function report(name: keyof typeof findings) {
  const finding = findings[name];
  return {
    ...sample,
    settingsRevision: "1",
    revision: finding.revision,
    asOf: finding.asOf,
    red: 1,
    yellow: 0,
    items: [finding],
  };
}
export const terms = ["ANCHOR_RATE", "DEPEG_LOWER", "DEPEG_UPPER"].map(item);
export function fiatRule(currency: "USD" | "EUR") {
  return {
    ...item("ANCHOR_RATE"),
    name: "法币开关",
    description: "核实批准的法币状态",
    kind: "FIAT_ENABLED",
    resourceId: `FIAT_ENABLED-${(currency === "USD" ? "1" : "2").repeat(24)}`,
    source: "fiat_versions",
    unit: "",
    instrument: currency,
    value: "false",
  };
}
export const usd = fiatRule("USD");
export const eur = fiatRule("EUR");
export const rules = {
  ...board.rules,
  asOf: "2026-12-13T05:21:13.000000Z",
  items: [eur, ...terms, usd],
};
const original = registry.externals.items.find((row) => row.kind === "BANK");
if (!original) throw Error("缺少银行账户样例");
export const bank = original;
export const other = {
  ...bank,
  id: "other",
  name: "USD only in name",
  accounts: bank.accounts
    .filter((row) => row.currency === "EUR")
    .map((row) => ({ ...row, externalId: "other" })),
};
export const banks = {
  ...registry.externals,
  asOf: "2026-12-13T05:21:12.249Z",
  items: [other, bank],
};

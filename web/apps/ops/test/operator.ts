import type { Access } from "@lpmm/session/identity";
import { vi } from "vitest";
export const all = [
  "OPS_ALL_PARTIES",
  "OPS_ALL_ACCOUNTS",
  "USER_ADMIN",
  "CONFIG_READ",
  "CREDIT_LIMIT-0da03369831c06c21d1e838b",
  "CASH_READ",
  "CASH_REGISTER",
  "CASH_REVERSE",
  "RECON_READ",
  "RECON_FOLLOWUP",
  "RISK_READ",
  "SETTLEMENT_READ",
  "SETTLEMENT_ALLOCATE",
  "EXTERNAL_READ",
  "EXTERNAL_REVIEW",
];
export function operator(overrides: Partial<Access["profile"]> = {}) {
  const profile: Access["profile"] = {
    role: "operator",
    organization: "ORG1",
    principal: "OP-1",
    account: "",
    authorizationVersion: "3",
    accounts: [{ id: "CP-011", name: "远岸贸易", internal: false }],
    tradingLead: false,
    grants: all,
    expiresAt: new Date(Date.now() + 600000).toISOString(),
    ...overrides,
  };
  return { profile, request: vi.fn<Access["request"]>() };
}
export const reply = (value: unknown, status = 200) => ({ status, body: JSON.stringify(value) });

export const policyContext = {
  entity: "ORG1",
  zone: "UTC",
  asOf: "2026-12-12T13:00:00.000Z",
  revision: "8",
};
export function supervisor(grants = all) {
  return operator({
    tradingLead: true,
    grants: [
      ...new Set([...grants, "OPS_CONTEXT", "RULE_MANAGE", "OPS_ALL_PARTIES", "OPS_ALL_ACCOUNTS"]),
    ],
  });
}

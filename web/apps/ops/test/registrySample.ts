import * as wire from "@lpmm/contracts/registry";
import fixture from "../../../test/fixtures/registry.json";
import { wide } from "../../../test/opsBusiness";
import { operator } from "./operator";
export const rights = [
  "OPS_CONTEXT",
  "REGISTRY_READ",
  ...wide,
  "DICTIONARY_MANAGE",
  "ACCOUNT_MANAGE",
  "EXTERNAL_MANAGE",
  "BANK_REVEAL",
];
export const access = (grants = rights) =>
  operator({
    organization: "issuer",
    principal: "finance",
    grants,
    accounts: [{ id: "client", name: "示例客户", internal: false }],
  });
export const entity = "issuer";
export const bank = wire.external(fixture.externals.items[0]);
export const venue = wire.external(fixture.externals.items[1]);
export const beneficiary = {
  holder: "测试户",
  bankName: "示例银行",
  region: "HK",
  number: `${"9".repeat(8)}5001`,
};
export const proof = "CHECK-1";
export const reason = "已核对登记资料";
export const edit = { proof, reason, expectedVersion: "0" };
export const account = wire.preview({
  role: "FEE",
  owner: entity,
  subaccount: "agency",
  currency: "USD",
  ledgerKey: "A-123",
  category: "FEE",
  name: "FEE / issuer / agency / USD",
  status: "",
  balance: "0",
  version: "",
  updatedAt: "",
});
export function receipt(
  section: string,
  kind: string,
  resourceId: string,
  operationId = "entry",
  version = "1",
) {
  return {
    operationId,
    revision: "5",
    status: "APPLIED",
    audit: {
      section,
      kind,
      operationId,
      resourceId,
      actor: "finance",
      reason,
      oldValue: "",
      newValue: "ACTIVE",
      effectiveAt: new Date().toISOString(),
      version,
      currency: "",
    },
  };
}
export function first(operationId = "entry") {
  return {
    receipt: receipt("externals", "BANK_REVEAL", bank.id, operationId),
    disclosure: {
      revealId: operationId,
      expiresAt: new Date(Date.now() + 100000).toISOString(),
      number: beneficiary.number,
    },
  };
}

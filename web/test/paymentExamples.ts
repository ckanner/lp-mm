import data from "./fixtures/movements.json" with { type: "json" };
import bank from "./fixtures/payment-registry.json" with { type: "json" };
export const grants = [
  "REGISTRY_READ",
  "CASH_READ",
  "CASH_REGISTER",
  "BENEFICIARY_READ",
  "BANK_REVEAL",
];
export const all = [...grants, "OPS_ALL_PARTIES", "OPS_ALL_ACCOUNTS"];
export const client = { id: "client", internal: false, name: "示例客户" };
export const context = {
  entity: "issuer",
  zone: "Asia/Hong_Kong",
  asOf: "2026-12-12T19:31:00.000Z",
  revision: "2",
};
export const btc = "bc1qw508d6qejxtdg4y5r3zarvary0c5xw7kv8f3t4";
export const hash = "ab".repeat(32);
export const chain = {
  id: "customer-btc",
  status: "ACTIVE",
  version: "1",
  updatedAt: bank.recipients.asOf.replace("Z", "000Z"),
  party: "client",
  ownerKind: "CUSTOMER",
  address: btc,
  currency: "BTC",
  network: "BITCOIN",
  channel: "BITCOIN",
};
export const recipients = { ...bank.recipients, items: [...bank.recipients.items, chain] };
export const empty = { asOf: context.asOf, nextCursor: "", items: [] };
export function shown(operationId: string, id = "payee", actor = "console") {
  const now = Date.now();
  return {
    receipt: {
      operationId,
      revision: "10",
      status: "APPLIED",
      audit: {
        section: "recipients",
        operationId,
        actor,
        reason: bank.reveal.reason,
        kind: "BANK_REVEAL",
        resourceId: id,
        currency: "",
        oldValue: "MASKED",
        newValue: "DISCLOSED_ONCE",
        version: "1",
        effectiveAt: new Date(now).toISOString(),
      },
    },
    disclosure: {
      revealId: operationId,
      number: `${"9".repeat(8)}${id === "payee" ? "1234" : "5002"}`,
      expiresAt: new Date(now + 60000).toISOString(),
    },
  };
}
export function saved(operationId: string, kind: string, actor = "console") {
  if (kind === "EXCHANGE")
    return {
      operationId,
      revision: "3",
      status: "APPLIED",
      audit: {
        ...data.receiptResponse.audit,
        operationId,
        resourceId: operationId,
        actor,
        currency: "",
      },
      current: { ...data.receiptResponse.current, kind },
    };
  const original = kind === "DELIVERY" ? bank.receipt : data.receiptResponse;
  return {
    ...original,
    operationId,
    audit: { ...original.audit, operationId, resourceId: operationId, actor },
    journal: { ...original.journal, operationId, actor },
  };
}
export const track = (operationId: string) => ({
  ...empty,
  items: [{ ...bank.page.items[0], operationId }],
});
export function endpoint(path: string) {
  switch (path) {
    case "/context":
      return context;
    case "/dictionaries":
      return bank.dictionaries;
    case "/externals":
      return bank.externals;
    case "/recipients":
      return recipients;
    case "/cash-events":
      return { ...empty, sources: [], journal: [], items: undefined, revision: "2" };
  }
  throw new Error(path);
}

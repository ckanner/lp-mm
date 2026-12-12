import type { Session } from "@lpmm/contracts/session";
import type { Access } from "@lpmm/session/identity";
import { vi } from "vitest";
export const first = { id: "AC1", name: "示例客户", internal: false };
export const second = { id: "SELF", name: "自营机构", internal: true };
export const btc = {
  base: "BTC",
  counter: "USDT",
  precision: { quantity: 8, price: 2, amount: 2 },
};
export const hkd = {
  base: "USDT",
  counter: "HKD",
  precision: { quantity: 2, price: 4, amount: 2 },
};
export const quote = () => ({
  quoteId: "Q-71",
  pair: "BTC/USDT",
  side: "BUY",
  serverTime: new Date().toISOString(),
  expiresAt: new Date(Date.now() + 30000).toISOString(),
  usedQuantity: "0.00",
  remainingQuantity: "0.10",
  maxQuantity: "0.10",
  levels: [{ quantity: "0.10", price: "70090.00" }],
  revision: "1",
});
export const intent = {
  clientOrderId: "C-71",
  quoteId: "Q-71",
  quantity: "0.10",
  seenPrice: "70090.00",
};
export const receipt = {
  clientOrderId: "C-71",
  orderId: "O-71",
  fillId: "F-71",
  quoteId: "Q-71",
  pair: "BTC/USDT",
  side: "BUY",
  quantity: "0.10",
  price: "70090.00",
  amount: "7009.00",
  filledAt: "2026-12-12T13:00:00.000Z",
  usedQuantity: "0.10",
  remainingQuantity: "0.00",
  remainingLevels: [],
  revision: "2",
};
export const reply = (value: unknown, status = 200) => ({ status, body: JSON.stringify(value) });
export const unavailable = reply({ code: "NOT_FOUND", requestId: "not-found" }, 404);
export function access(role: Session["role"] = "customer") {
  const profile: Access["profile"] = {
    role,
    organization: "ORG1",
    principal: "P1",
    account: role === "dealer" ? "" : first.id,
    authorizationVersion: "12",
    accounts: role === "dealer" ? [first, second] : [first],
    tradingLead: false,
    grants: [],
    expiresAt: new Date(Date.now() + 600000).toISOString(),
  };
  return { profile, request: vi.fn<Access["request"]>() };
}

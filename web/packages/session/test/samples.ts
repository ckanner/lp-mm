import type { Session } from "@lpmm/contracts/session";
export const expiry = (ms = 900000) => new Date(Date.now() + ms).toISOString();
export function session(
  role: Session["role"] = "customer",
  overrides: Partial<Session> = {},
): Session {
  return {
    role,
    organization: "ORG-1",
    principal: "P-07",
    account: role === "customer" || role === "platform-reader" ? "AC-07" : "",
    accounts: [{ id: "AC-07", name: "远岸示例", internal: false }],
    authorizationVersion: "2",
    csrf: "A".repeat(43),
    expiresAt: expiry(),
    tradingLead: false,
    grants: [],
    ...overrides,
  };
}
export const response = (body: unknown, status = 200) =>
  new Response(status === 204 ? null : JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json; charset=utf-8" },
  });

import type { Receipt } from "@lpmm/contracts";

export const customerAccount = {
  subject: { organization: "DEMO-HK", principal: "DEMO-CLIENT", account: "A" },
  name: "示例机构 A",
};
// Public receipts only, isolated to the lifetime of this local review host.
export const orders = new Map<string, Receipt>();

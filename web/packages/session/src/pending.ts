import { validID } from "@lpmm/contracts/session";
import type { Access } from "./identity";

const pages = [
  "halt",
  "rules",
  "journals",
  "balances",
  "reconboard",
  "settings",
  "parties",
  "users",
  "staff",
  "dictionaries",
  "externals",
  "accounts",
  "recipients",
  "prices",
  "risk",
  "pairs",
  "positions",
  "cash",
  "cash-reversal",
  "movements",
  "payee",
  "differences",
  "review",
  "settlement",
  "walletCustomers",
  "walletRecoveries",
] as const;
export type Page = (typeof pages)[number];
export type Pointer = Readonly<{ operationId: string; page: Page }>;

// Store only an opaque operation ID and a fixed page key. A renewed session
// must re-authorize the original lookup, even when its grants have changed.
export function pending(profile: Access["profile"], scope: "controls" | "operations") {
  const key = `lpmm:${scope}:${JSON.stringify([profile.organization, profile.principal, profile.role, profile.account])}`;
  function validate(pointer: Pointer) {
    if (
      !validID(pointer.operationId) ||
      !pages.includes(pointer.page) ||
      (scope === "controls") !== (pointer.page === "halt")
    )
      throw new Error("待查操作记录损坏");
    return pointer;
  }
  function read() {
    const current = sessionStorage.getItem(key);
    if (current === null) return;
    const parsed = JSON.parse(current);
    if (!Array.isArray(parsed) || parsed.length !== 2) throw new Error("待查操作记录损坏");
    const [operationId, page] = parsed;
    return validate({ operationId, page });
  }
  return {
    read,
    reserve(operationId: string, page: Page) {
      validate({ operationId, page });
      // A halt may be sent again and pressed anew while an earlier one is unknown. It only
      // ever stops. Everything else waits for the result of its original.
      if (read() && scope !== "controls") throw new Error("请先核查原操作");
      sessionStorage.setItem(key, JSON.stringify([operationId, page]));
    },
    release(operationId: string) {
      if (read()?.operationId === operationId) sessionStorage.removeItem(key);
    },
  };
}

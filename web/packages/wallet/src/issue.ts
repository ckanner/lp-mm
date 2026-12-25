import type { ProblemCode } from "@lpmm/contracts/wallet";
import { refusalOf } from "./api";

/** Why the last submission of a page did not go through. */
export type Issue = Readonly<
  // Offline: another try has not left since, and the wait still holds.
  | { kind: "refused"; code: ProblemCode; until?: number; offline?: boolean }
  // The server may have accepted it. It is never sent again on its own.
  | { kind: "unknown" }
  | { kind: "offline" }
>;

export function issueOf(error: unknown): Issue {
  // A lost answer, a broken one and a named unknown outcome are the same.
  const refusal = refusalOf(error);
  if (!refusal) return { kind: "unknown" };
  const { code, retryAt } = refusal;
  return { kind: "refused", code, ...(retryAt ? { until: Date.parse(retryAt) } : {}) };
}

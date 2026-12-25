import type { MessageKey, ProblemCode } from "@lpmm/contracts/wallet";
import { type Limit, refusalOf } from "./api";

/** Why the last submission of a page did not go through. */
export type Issue = Readonly<
  // Offline: another try has not left since, and the wait still holds.
  | { kind: "refused"; code: ProblemCode; until?: number; offline?: boolean; limit?: Limit }
  // The server may have accepted it. It is never sent again on its own.
  | { kind: "unknown" }
  | { kind: "offline" }
  // Nothing has left this browser, for a reason of its own.
  | { kind: "unsent"; text: MessageKey }
>;

/** Nothing has left this browser, and that is certain. */
export class Unsent extends Error {
  readonly text: MessageKey;
  constructor(text: MessageKey, cause?: unknown) {
    super((cause as Error | undefined)?.message ?? text, { cause });
    this.text = text;
  }
}
/** A quote whose answer was lost. Nobody has agreed to anything, so there is nothing to look up. */
export class QuoteLost extends Error {}

export function issueOf(error: unknown): Issue {
  if (error instanceof Unsent) return { kind: "unsent", text: error.text };
  // A lost answer, a broken one and a named unknown outcome are the same.
  const refusal = refusalOf(error);
  if (!refusal) return { kind: "unknown" };
  const { code, retryAt, limit } = refusal;
  return {
    kind: "refused",
    code,
    ...(retryAt ? { until: Date.parse(retryAt) } : {}),
    ...(limit ? { limit } : {}),
  };
}

import type { RecordLine } from "./configuration";
import type { External, Fill } from "./queries";

export type Confirmation = Readonly<{
  proof: string;
  cumulative: string;
  at: string;
  fill?: Fill;
}>;
export type ReviewCase = Readonly<{
  external: External;
  pair: string;
  account: string;
  asset: string;
  released: string;
  sendable: string;
  checkedAt: string;
  evidence: readonly Confirmation[];
  pendingCancel?: string;
}>;
export type ReviewRequest = Readonly<{
  operationId: string;
  externalId: string;
  expectedVersion: string;
  proof: string;
  reason: string;
}>;
export type ReviewResult =
  | { status: "saved"; current: ReviewCase; audit: RecordLine }
  | { status: "duplicate" | "conflict" | "invalid"; current: ReviewCase }
  | { status: "denied" };
export type ReviewReply = { operationId: string; result: ReviewResult };
export interface ReviewGateway {
  current(): ReviewCase;
  readonly proofs: readonly Confirmation[];
  inspect(externalId: string): Promise<ReviewCase | undefined>;
  save(request: ReviewRequest): Promise<ReviewReply>;
  lookup(id: string): Promise<ReviewReply | undefined>;
}
export function summary(proof: Confirmation, asset: string) {
  return proof.fill
    ? `成交 ${proof.fill.fillId} · ${proof.fill.quantity} ${asset} @ ${proof.fill.price}`
    : `已撤余量 · 最终累计 ${proof.cumulative} ${asset}`;
}

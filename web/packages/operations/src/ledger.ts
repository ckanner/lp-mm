import { units } from "@lpmm/ui/Amount";
import type { LedgerProof } from "./CheckEntries";
import type { RecordLine } from "./configuration";
import type { Entry } from "./queries";

export const purposes = {
  RECEIPT: "客户来款",
  DELIVERY: "已交付",
  DEPOSIT: "预存到账",
  FEE: "场所手续费",
  UNCLAIMED: "待认领来款",
} as const;
export type Evidence = Readonly<{
  id: string;
  entity: string;
  account: string;
  party: string;
  statement: string;
  line: string;
  proof: string;
  asset: string;
  scale: number;
  amount: string;
  direction: "IN" | "OUT";
  purpose: keyof typeof purposes;
  at: string;
  related: string;
  correction: string;
}>;
export type Journal = Entry &
  Readonly<{
    operationId: string;
    actor: string;
    reason: string;
    at: string;
    proof: string;
    version: string;
    reverses: string;
    /** A clearing entry points at the original cash voucher and is never a new payment. */
    allocationOf?: string;
  }>;
export type Finding = Readonly<{
  id: string;
  version: string;
  batch: string;
  check: string;
  source: string;
  cutoff: string;
  difference: string;
  proof: string;
  owner: string;
  note: string;
  state: "OPEN" | "RECHECK";
}>;
export type CashSnapshot = Readonly<{
  revision: string;
  asOf: string;
  sources: readonly Evidence[];
  journal: readonly Journal[];
  findings: readonly Finding[];
  comparison?: LedgerProof;
}>;
type Common = Readonly<{ operationId: string; reason: string }>;
export type RecordCash = Common & Readonly<{ kind: "record"; source: Evidence }>;
export type Reverse = Common &
  Readonly<{ kind: "reverse"; journalId: string; expectedVersion: string; proof: string }>;
export type Follow = Common &
  Readonly<{ kind: "follow"; findingId: string; expectedVersion: string; proof: string }>;
export type CashRequest = RecordCash | Reverse | Follow;
export type CashResult =
  | { status: "saved"; current: CashSnapshot; audit: RecordLine }
  | { status: "conflict" | "duplicate"; current: CashSnapshot }
  | { status: "invalid" }
  | { status: "denied" };
export type CashReply = { operationId: string; result: CashResult };
export interface CashGateway {
  current(): CashSnapshot;
  save(command: CashRequest): Promise<CashReply>;
  lookup(operationId: string): Promise<CashReply | undefined>;
}
export const cashGrant = {
  record: "CASH_REGISTER",
  reverse: "CASH_REVERSE",
  follow: "RECON_FOLLOWUP",
};
export function matchesAmount(source: Evidence, value: string) {
  const amount = units(value, source.scale);
  return !!amount && amount === units(source.amount, source.scale);
}
export function sameExternal(a: Evidence, b: Evidence) {
  return (
    a.entity === b.entity &&
    a.account === b.account &&
    a.statement === b.statement &&
    a.line === b.line
  );
}
export function booking(snapshot: CashSnapshot, sourceId: string) {
  const original = snapshot.journal.find(
    (row) => row.source === sourceId && !row.reverses && !row.allocationOf,
  );
  const reversal = original && snapshot.journal.find((row) => row.reverses === original.id);
  return { original, reversal };
}

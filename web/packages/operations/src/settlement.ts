import { units } from "@lpmm/ui/Amount";
import type { RecordLine } from "./configuration";

export type Capacity = Readonly<{
  limit: string;
  line: string;
  used: string;
  available: string;
  gap: string;
  daily: string;
  status: "READY" | "MISSING" | "FROZEN" | "LIMIT" | "NEAR" | "GAP";
  deposit?: Readonly<{
    verified: string;
    principal: string;
    multiple: string;
    withdrawal: string;
    offset: string;
    proof: string;
  }>;
}>;
export type PositionSide = Readonly<{
  asset: string;
  requested: string;
  settled: string;
  open: string;
  scale: number;
}>;
export type Source = Readonly<{
  id: string;
  asset: string;
  direction: "IN" | "OUT";
  proof: string;
  journal: string;
  correction: string;
  amount: string;
  remaining: string;
  maximum: string;
  scale: number;
}>;
export type Allocation = Readonly<{
  operationId: string;
  source: string;
  journal: string;
  amount: string;
}>;
export type Obligation = Readonly<{
  id: string;
  usageId: string;
  reserve: string;
  incoming: PositionSide;
  outgoing: PositionSide;
  state: "RECEIVABLE" | "PARTIAL" | "DELIVERY" | "DELIVERING" | "CLOSED" | "REVIEW";
  sources: readonly Source[];
  allocations: readonly Allocation[];
}>;
export type SettlementBook = Readonly<{
  party: string;
  asOf: string;
  version: string;
  cashVersion: string;
  policyVersion: string;
  capacity: Capacity;
  obligation?: Obligation;
}>;
export type AllocationRequest = Allocation &
  Readonly<{
    obligationId: string;
    expectedVersion: string;
    cashVersion: string;
    policyVersion: string;
    reason: string;
  }>;
export type AllocationResult =
  | { status: "saved"; current: SettlementBook; audit: RecordLine }
  | { status: "conflict"; current: SettlementBook }
  | { status: "invalid" }
  | { status: "denied" };
export type AllocationReply = { operationId: string; result: AllocationResult };
export interface SettlementGateway {
  current(party: string): SettlementBook;
  save(input: AllocationRequest): Promise<AllocationReply>;
  lookup(id: string): Promise<AllocationReply | undefined>;
}
export function allowed(source: Source, amount: string) {
  const value = units(amount, source.scale),
    maximum = units(source.maximum, source.scale);
  return !!value && !!maximum && value <= maximum && !!source.journal && !source.correction;
}

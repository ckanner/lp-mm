import { decimal, units } from "@lpmm/ui/Amount";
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
    count?: string;
    verified: string | null;
    principal: string;
    multiple: string;
    withdrawal: string | null;
    offset: string | null;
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
export const fiat = new Set(["JPY", "USD", "EUR", "GBP", "CAD", "CHF", "AUD", "HKD", "SGD"]);
export function precision(currency: string) {
  if (fiat.has(currency)) return currency === "JPY" ? 0 : 2;
  if (currency === "BTC") return 8;
  if (currency === "USDT") return 6;
  return currency === "ETH" ? 18 : -1;
}
// A historical source can carry more decimal places than a new payment.
// Compare at the exact stored scale, but validate the original input first.
export function inputScale(source: Source) {
  return Math.min(precision(source.asset), source.scale);
}
export function allowed(source: Source, amount: string) {
  const value = units(amount, source.scale),
    maximum = units(source.maximum, source.scale);
  return (
    !!units(amount, inputScale(source)) &&
    !!value &&
    !!maximum &&
    value <= maximum &&
    !!source.journal &&
    !source.correction
  );
}
// An existing obligation or receipt may have a longer fractional tail
// than new cash inputs. Its exact limit is never a new editable precision.
export function hasExactRemainder(source: Source) {
  const scale = precision(source.asset);
  return (
    scale >= 0 &&
    !fiat.has(source.asset) &&
    !!source.journal &&
    !source.correction &&
    !!units(source.maximum, source.scale) &&
    units(source.maximum, scale) === undefined &&
    /[1-9]$/.test(source.maximum)
  );
}
export function hasAllocatableAmount(source: Source) {
  const scale = inputScale(source);
  return hasExactRemainder(source) || (scale >= 0 && allowed(source, decimal(1n, scale)));
}

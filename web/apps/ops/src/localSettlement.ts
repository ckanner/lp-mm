import { type Catalogue, type Identity, validReason } from "@lpmm/operations/configuration";
import type { CashSnapshot } from "@lpmm/operations/ledger";
import { validReference } from "@lpmm/operations/queries";
import {
  type Allocation,
  type AllocationReply,
  type AllocationRequest,
  type AllocationResult,
  allowed,
  type SettlementBook,
  type SettlementGateway,
  type Source,
} from "@lpmm/operations/settlement";
import { operationsView } from "@lpmm/session/roles";
import {
  credit,
  type DepositScenario,
  initial,
  prepaid,
  project,
  type Terms,
  terms,
} from "./settlementFacts";

export type AllocationScenario = "normal" | "conflict" | "lost" | "denied";
type Scope = {
  identity: Identity;
  active: () => boolean;
  catalogue: () => Catalogue;
  cash: () => CashSnapshot;
  post: (command: AllocationRequest, row: Source) => void;
  consumed: () => void;
};
export function localSettlement(
  scope: Scope,
  obligation: Terms = terms,
  seed: readonly Allocation[] = [initial],
) {
  let allocations = seed;
  let revision = 3n;
  let depositMode: DepositScenario = "verified";
  let next: AllocationScenario = "normal";
  const saved = new Map<string, { key: string; reply: AllocationReply }>();
  const writable = () =>
    scope.active() &&
    operationsView(scope.identity.role) === "operations" &&
    scope.identity.write.includes("SETTLEMENT_ALLOCATE");
  function current(party: string): SettlementBook {
    const rule = scope
      .catalogue()
      .items.find((item) => item.id === party && item.section === "parties");
    if (!rule) throw new Error("未授权的对手方");
    const cash = scope.cash();
    const facts = {
      party,
      asOf: cash.asOf,
      version: String(revision),
      cashVersion: cash.revision,
      policyVersion: rule.version,
    };
    if (party === "CP-012")
      return { ...facts, capacity: prepaid(cash, depositMode, rule.value === "ACTIVE") };
    const order = project(cash, obligation, allocations);
    return { ...facts, capacity: credit(rule.value, order), obligation: order };
  }
  function apply(command: AllocationRequest): AllocationResult {
    const { source, journal, operationId, amount, obligationId, reason } = command;
    const book = current(obligation.party);
    if (
      command.expectedVersion !== book.version ||
      command.cashVersion !== book.cashVersion ||
      command.policyVersion !== book.policyVersion
    )
      return { status: "conflict", current: book };
    const item = book.obligation;
    const row = item?.sources.find((s) => s.id === source && s.journal === journal);
    if (
      !item ||
      item.id !== obligationId ||
      item.state === "REVIEW" ||
      !row ||
      !allowed(row, amount) ||
      !validReason(reason) ||
      !validReference(operationId)
    )
      return { status: "invalid" };
    scope.post(command, row);
    allocations = [...allocations, { operationId, source, journal, amount }];
    revision++;
    const updated = current(obligation.party);
    return {
      status: "saved",
      current: updated,
      audit: {
        section: "parties",
        operationId,
        resourceId: obligationId,
        label: `履约分配 · ${source}`,
        oldValue: `未分配 ${row.remaining} ${row.asset} · 占用 ${book.capacity.used} USD`,
        newValue: `分配 ${amount} ${row.asset} · 占用 ${updated.capacity.used} USD`,
        actor: scope.identity.principal,
        reason: reason.trim(),
        effectiveAt: updated.asOf,
        version: updated.version,
      },
    };
  }
  const gateway: SettlementGateway = {
    current,
    async save(input) {
      const { operationId } = input;
      const mode = next;
      next = "normal";
      scope.consumed();
      if (!writable() || mode === "denied") return { operationId, result: { status: "denied" } };
      const key = JSON.stringify(Object.entries(input).sort(([a], [b]) => a.localeCompare(b)));
      const previous = saved.get(operationId);
      if (previous)
        return key === previous.key
          ? previous.reply
          : { operationId, result: { status: "invalid" } };
      if (mode === "conflict") revision++;
      const reply = { operationId, result: apply(input) };
      saved.set(operationId, { key, reply });
      if (mode === "lost") throw new Error("模拟分配回执中断");
      return reply;
    },
    async lookup(operationId) {
      if (!writable()) return { operationId, result: { status: "denied" } };
      return saved.get(operationId)?.reply;
    },
  };
  return {
    gateway,
    choose: (mode: AllocationScenario) => {
      next = mode;
    },
    scenario: (mode: DepositScenario) => {
      depositMode = mode;
    },
  };
}

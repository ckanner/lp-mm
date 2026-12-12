import { type Identity, validReason } from "@lpmm/operations/configuration";
import {
  booking,
  type CashGateway,
  type CashReply,
  type CashRequest,
  type CashResult,
  type CashSnapshot,
  cashGrant,
  type Evidence,
  type Journal,
  purposes,
  sameExternal,
} from "@lpmm/operations/ledger";
import { validReference } from "@lpmm/operations/queries";
import type { AllocationRequest, Source } from "@lpmm/operations/settlement";
import { operationsView } from "@lpmm/session/roles";
import { startingCash } from "./evidence";

export type DemoResult = "normal" | "lost" | "denied";
const fingerprint = (source: Evidence) =>
  JSON.stringify(Object.entries(source).sort(([a], [b]) => a.localeCompare(b)));

function posting(source: Evidence) {
  const asset = source.account === "SPOT-A" ? "现货 A 账户" : "银行户";
  switch (source.purpose) {
    case "DEPOSIT":
      return { debit: asset, credit: "客户预存往来" };
    case "DELIVERY":
      return { debit: "待分配交付", credit: asset };
    case "FEE":
      return { debit: "场所手续费", credit: asset };
    case "RECEIPT":
    case "UNCLAIMED":
      return { debit: asset, credit: "待认领来款" };
  }
}

// Scoped to one review identity. These are already observed cash facts.
// No method can initiate a payment, transfer, withdrawal or balance edit.
export function localCash(
  identity: Identity,
  active: () => boolean,
  initial: CashSnapshot = startingCash,
  consume?: () => void,
) {
  let current = initial;
  let scenario: DemoResult = "normal";
  const saved = new Map<string, { command: string; reply: CashReply }>();
  // Called synchronously by localSettlement after all amount, version, source
  // and idempotency checks. Neither side of the entry touches the asset again.
  function post(command: AllocationRequest, row: Source) {
    const revision = String(BigInt(current.revision) + 1n);
    const asOf = new Date(Date.parse(current.asOf) + 1000).toISOString();
    const item: Journal = {
      id: `J-ALLOC-${revision}`,
      operationId: command.operationId,
      allocationOf: row.journal,
      source: row.id,
      proof: row.proof,
      actor: identity.principal,
      reason: command.reason,
      version: "1",
      reverses: "",
      asset: row.asset,
      amount: command.amount,
      at: asOf,
      ...(row.direction === "IN"
        ? { debit: "待认领来款", credit: "客户应收" }
        : { debit: "客户应付", credit: "待分配交付" }),
    };
    current = { ...current, revision, asOf, journal: [item, ...current.journal] };
  }
  function apply(request: CashRequest): CashResult {
    const { operationId, reason } = request;
    const invalid = { status: "invalid" } as const;
    const duplicate = { status: "duplicate", current } as const;
    const conflict = { status: "conflict", current } as const;
    if (!validReason(reason) || !validReference(operationId)) return invalid;
    const revision = String(BigInt(current.revision) + 1n);
    const asOf = new Date(Date.parse(current.asOf) + 1000).toISOString();
    const actor = identity.principal;
    const item = { id: `J-CASH-${revision}`, version: "1", operationId, actor, reason, at: asOf };
    const event = {
      actor,
      reason,
      effectiveAt: asOf,
      operationId,
      section: "positions" as const,
      version: revision,
    };
    if (request.kind === "follow") {
      const finding = current.findings.find((row) => row.id === request.findingId);
      if (!finding || finding.proof !== request.proof) return invalid;
      if (finding.version !== request.expectedVersion || finding.state !== "OPEN") return conflict;
      const updated = {
        ...finding,
        state: "RECHECK" as const,
        note: reason,
        version: String(BigInt(finding.version) + 1n),
      };
      current = {
        ...current,
        revision,
        asOf,
        findings: current.findings.map((row) => (row.id === finding.id ? updated : row)),
      };
      return {
        status: "saved",
        current,
        audit: {
          ...event,
          label: "对账差异跟进",
          resourceId: finding.id,
          oldValue: "待核查",
          newValue: "等待独立复验",
        },
      };
    }
    let entry: Journal;
    let corrections: Journal[] = [];
    let label: string;
    if (request.kind === "record") {
      const source = current.sources.find((row) => row.id === request.source.id);
      if (!source || fingerprint(source) !== fingerprint(request.source)) return invalid;
      if (
        current.sources.some(
          (row) => sameExternal(source, row) && !!booking(current, row.id).original,
        )
      )
        return duplicate;
      label = purposes[source.purpose];
      entry = {
        ...item,
        ...posting(source),
        source: source.id,
        asset: source.asset,
        amount: source.amount,
        proof: source.proof,
        reverses: "",
      };
    } else {
      const original = current.journal.find((row) => row.id === request.journalId);
      if (!original || original.reverses || original.allocationOf) return invalid;
      const source = current.sources.find((row) => row.id === original.source);
      if (!source || source.correction !== request.proof) return invalid;
      if (original.version !== request.expectedVersion) return conflict;
      if (booking(current, original.source).reversal) return duplicate;
      label = "追加冲正";
      corrections = current.journal
        .filter((row) => row.allocationOf === original.id && !row.reverses)
        .map((row) => ({
          ...row,
          ...item,
          id: `J-UNDO-${revision}-${row.id}`,
          proof: request.proof,
          debit: row.credit,
          credit: row.debit,
          reverses: row.id,
        }));
      entry = {
        ...item,
        source: original.source,
        asset: original.asset,
        amount: original.amount,
        debit: original.credit,
        credit: original.debit,
        proof: request.proof,
        reverses: original.id,
      };
    }
    current = { ...current, revision, asOf, journal: [entry, ...corrections, ...current.journal] };
    return {
      status: "saved",
      current,
      audit: {
        ...event,
        label,
        resourceId: entry.source,
        oldValue: entry.reverses || "未登记",
        newValue: `${entry.id} · ${entry.amount} ${entry.asset}`,
      },
    };
  }
  const gateway: CashGateway = {
    current: () => current,
    async save(request) {
      const { operationId } = request;
      const next = scenario;
      scenario = "normal";
      consume?.();
      if (
        !active() ||
        operationsView(identity.role) !== "operations" ||
        !identity.write.includes(cashGrant[request.kind]) ||
        next === "denied"
      )
        return { operationId, result: { status: "denied" } };
      const body = JSON.stringify(request);
      const existing = saved.get(operationId);
      if (existing)
        return existing.command === body
          ? existing.reply
          : { operationId, result: { status: "invalid" } };
      const reply = { operationId, result: apply(request) };
      saved.set(operationId, { command: body, reply });
      if (next === "lost") throw Error("本地模拟资金登记回执丢失");
      return reply;
    },
    async lookup(id) {
      if (!active()) return { operationId: id, result: { status: "denied" } };
      return saved.get(id)?.reply;
    },
  };
  return {
    gateway,
    post,
    choose: (next: DemoResult) => {
      scenario = next;
    },
  };
}

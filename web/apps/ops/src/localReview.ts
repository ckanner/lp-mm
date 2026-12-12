import { type Identity, validReason } from "@lpmm/operations/configuration";
import { type External, validReference } from "@lpmm/operations/queries";
import {
  type Confirmation,
  type ReviewCase,
  type ReviewGateway,
  type ReviewRequest,
  type ReviewResult,
  summary,
} from "@lpmm/operations/review";
import { operationsView } from "@lpmm/session/roles";
import { decimal } from "@lpmm/ui/Amount";

export type ReviewScenario = "normal" | "fill-first" | "cancel-first" | "empty" | "lost" | "denied";
function fill(
  proof: string,
  fillId: string,
  quantity: string,
  cumulative: string,
  at: string,
): Confirmation {
  return { proof, cumulative, at, fill: { fillId, quantity, price: "70000.00", at } };
}
const first = fill("V-418", "E-418", "0.04", "0.04", "2026-12-12T13:02:11.000Z");
const final = fill("V-419", "E-419", "0.06", "0.10", "2026-12-12T13:05:11.000Z");
const partial = fill("V-PART", "E-419-P", "0.02", "0.06", "2026-12-12T13:04:51.000Z");
const remaining = fill("V-419-R", "E-419-R", "0.04", "0.10", "2026-12-12T13:05:12.000Z");
const cancel = { proof: "V-CANCEL", cumulative: "0.04", at: "2026-12-12T13:05:09.000Z" };
const gap = { proof: "V-GAP", cumulative: "0.06", at: "2026-12-12T13:05:15.000Z" };
const mismatch = fill("V-MISMATCH", "E-418", "0.02", "0.06", "2026-12-12T13:02:11.000Z");
const proofs = [first, final, partial, remaining, cancel, gap, mismatch];
const checkedAt = "2026-12-12T13:09:00.000Z";
const zero = "0.00";
// Quantities are immutable two-decimal fixture values, scoped to SPOT-A/H-7016.
// Neither account nor amount comes from browser input.
const hundredths = (n: string) => BigInt(n.replace(".", ""));
const base: ReviewCase = {
  external: {
    id: "H-7016",
    revision: "3",
    venue: "现货 A",
    side: "BUY",
    state: "UNVERIFIED",
    requested: "0.10",
    confirmed: "0.04",
    held: "0.06",
    lastEvent: "2026-12-12T13:02:12.000Z",
    fills: [{ fillId: "E-418", quantity: "0.04", price: "70000.00", at: first.at }],
  },
  account: "SPOT-A",
  pair: "BTC/USDT",
  asset: "BTC",
  released: zero,
  sendable: zero,
  checkedAt: "2026-12-12T13:03:03.000Z",
  evidence: [first],
};

function receive(current: ReviewCase, report: Confirmation): ReviewCase | "duplicate" | "invalid" {
  const { external: order, pendingCancel } = current;
  const { fill, cumulative } = report;
  const prior = order.fills.find((row) => row.fillId === fill?.fillId);
  if (prior && fill)
    return prior.quantity === fill.quantity && prior.price === fill.price && prior.at === fill.at
      ? "duplicate"
      : "invalid";
  if (current.evidence.some((e) => e.proof === report.proof)) return "duplicate";
  const amount = hundredths(order.confirmed) + (fill ? hundredths(fill.quantity) : 0n);
  const cap = hundredths(order.requested);
  const target = hundredths(cumulative);
  if (
    order.state !== "UNVERIFIED" ||
    amount > cap ||
    amount > target ||
    (fill && amount !== target)
  )
    return "invalid";
  if (pendingCancel && (!fill || amount > hundredths(pendingCancel))) return "invalid";
  const cancelled = fill ? pendingCancel : cumulative;
  const state =
    amount === cap ? "FILLED" : cancelled === decimal(amount, 2) ? "CANCELLED" : "UNVERIFIED";
  const open = decimal(cap - amount, 2);
  const external: External = {
    ...order,
    revision: String(BigInt(order.revision) + 1n),
    state,
    confirmed: decimal(amount, 2),
    held: state === "UNVERIFIED" ? open : zero,
    fills: fill ? [...order.fills, fill] : order.fills,
    lastEvent: report.at.localeCompare(order.lastEvent) > 0 ? report.at : order.lastEvent,
  };
  const released = state === "CANCELLED" ? open : zero;
  return {
    account: current.account,
    pair: current.pair,
    asset: current.asset,
    external,
    released,
    sendable: released,
    checkedAt,
    ...(cancelled && state === "UNVERIFIED" ? { pendingCancel: cancelled } : {}),
    evidence: [...current.evidence, report],
  };
}

export function localReview(identity: Identity, active: () => boolean, consume: () => void) {
  let current = base;
  let mode: ReviewScenario = "normal";
  const records = new Map<string, { input: ReviewRequest; result: ReviewResult }>();
  const permitted = () =>
    active() &&
    operationsView(identity.role) === "operations" &&
    identity.write.includes("EXTERNAL_REVIEW");
  const take = () => {
    const chosen = mode;
    mode = "normal";
    consume();
    return chosen;
  };
  function arrive(proof: string) {
    const event = proofs.find((item) => item.proof === proof);
    if (!event) return "invalid";
    const next = receive(current, event);
    if (typeof next === "string") return next;
    current = next;
    return "saved";
  }
  function apply(input: ReviewRequest): ReviewResult {
    const { operationId, proof, reason, expectedVersion, externalId } = input;
    const event = proofs.find((item) => item.proof === proof);
    if (
      !validReference(operationId) ||
      externalId !== current.external.id ||
      !validReason(reason) ||
      !event
    )
      return { status: "invalid", current };
    const previous = current.external;
    if (expectedVersion !== previous.revision) return { status: "conflict", current };
    const status = arrive(proof);
    if (status !== "saved") return { status, current };
    return {
      status,
      current,
      audit: {
        operationId,
        resourceId: externalId,
        section: "positions",
        label: `外单核查 · ${proof}`,
        oldValue: `已成 ${previous.confirmed} · 在途 ${previous.held}`,
        newValue: `${summary(event, current.asset)} · 在途 ${current.external.held}`,
        version: current.external.revision,
        actor: identity.principal,
        effectiveAt: checkedAt,
        reason: reason.trim(),
      },
    };
  }
  const gateway: ReviewGateway = {
    current: () => current,
    proofs,
    async inspect(id) {
      if (id !== current.external.id) return;
      if (mode === "empty") {
        take();
        return;
      }
      current = { ...current, checkedAt };
      return current;
    },
    async save(input) {
      const { operationId } = input;
      const scenario = take();
      if (!permitted() || scenario === "denied")
        return { operationId, result: { status: "denied" } };
      const previous = records.get(operationId);
      if (previous) {
        const { input: saved } = previous;
        const same =
          saved.externalId === input.externalId &&
          saved.expectedVersion === input.expectedVersion &&
          saved.proof === input.proof &&
          saved.reason === input.reason;
        return { operationId, result: same ? previous.result : { status: "invalid", current } };
      }
      if (scenario === "fill-first") arrive(final.proof);
      if (scenario === "cancel-first") arrive(cancel.proof);
      const result = apply(input);
      records.set(operationId, { input, result });
      if (scenario === "lost") throw new Error("模拟核查响应丢失");
      return { operationId, result };
    },
    async lookup(operationId) {
      const result = records.get(operationId)?.result;
      if (!permitted()) return { operationId, result: { status: "denied" } };
      return result && { operationId, result };
    },
  };
  return {
    gateway,
    arrive,
    choose: (scenario: ReviewScenario) => {
      mode = scenario;
    },
  };
}

import { decodeError, decodeQuote } from "@lpmm/contracts";
import type { Pair } from "@lpmm/contracts/session";
import {
  decodeControl,
  decodeLadder,
  decodeRisk,
  encodeHalt,
  encodeManual,
} from "@lpmm/contracts/trader";
import type { Access, Reply } from "@lpmm/session/identity";
import { pending } from "@lpmm/session/pending";
import { phaseOf } from "@lpmm/trading/control";
import type { Inquiry } from "@lpmm/trading/Dealer";
import type { ManualPolicy } from "@lpmm/trading/manual";
import { pair } from "@lpmm/trading/pricing";
import type { RiskGateway } from "@lpmm/trading/TraderDesk";
import type { Account } from "@lpmm/trading/trade";
import { calibrate, clockStart } from "@lpmm/ui/Clock";

function checked(result: Reply) {
  if (result.status !== 200) throw new Error("交易员接口暂不可用");
  return result.body;
}
type Snapshot = ReturnType<typeof decodeControl>;
function follows(initial: Snapshot, next: Snapshot) {
  const revision = BigInt(initial.revision);
  if (
    BigInt(next.revision) < revision ||
    next.required.length !== initial.required.length ||
    !initial.required.every((node) => next.required.includes(node))
  )
    throw new Error("停发范围或版本已变化");
  // Acknowledgements can progress within the same revision. They cannot
  // disappear, change their original timestamp or belong to another command.
  if (
    next.revision === initial.revision &&
    (next.commandId !== initial.commandId ||
      next.requestedAt !== initial.requestedAt ||
      (initial.phase === "STOPPED" && next.phase !== "STOPPED") ||
      (initial.phase === "STOPPING" && next.phase === "RECEIVED") ||
      initial.nodes.some(
        (row) =>
          row.state === "STOPPED" &&
          !next.nodes.some(
            (item) => item.id === row.id && item.state === "STOPPED" && item.at === row.at,
          ),
      ))
  )
    throw new Error("控制状态与已有回执冲突");
}

/** The site had no room for this halt. It cannot take effect any more. */
export class Declined extends Error {}

export function control(access: Access) {
  const record = pending(access.profile, "controls");
  let confirmed: Snapshot | undefined;
  let command = "";
  function unknown() {
    try {
      command = record.read()?.operationId ?? "";
    } catch {
      // Damaged storage cannot authorize a new command. reserve() checks it
      // once more before any write and will preserve the damaged record.
    }
    return {
      commandId: command,
      revision: confirmed?.revision ?? "0",
      phase: "UNKNOWN",
      scope: "ALL",
      requestedAt: "",
      required: [],
      nodes: [],
    } satisfies Snapshot;
  }
  function verify(reply: Reply, expected: string | undefined) {
    const state = decodeControl(checked(reply));
    if (expected && state.commandId !== expected) throw new Error("停发指令不一致");
    if (phaseOf(state, state.required) === "UNKNOWN") throw new Error("停发回执不完整");
    return state;
  }
  async function latest(signal: AbortSignal, ack?: Snapshot) {
    signal.throwIfAborted();
    const next = verify(await access.request("/trader/control", { signal }), undefined);
    signal.throwIfAborted();
    if (confirmed) follows(confirmed, next);
    if (ack) follows(ack, next);
    const initial = confirmed ?? next;
    if (phaseOf(next, initial.required) === "STOPPED") record.release(next.commandId);
    // Only a strictly newer authority may supersede the confirmed original
    // command. A historical acknowledgement by itself never unlocks trading.
    if (ack && ack.commandId !== next.commandId) record.release(ack.commandId);
    confirmed = next;
    return next;
  }
  async function read(signal: AbortSignal, id?: string) {
    const original = record.read()?.operationId ?? id;
    if (!original) return latest(signal);
    encodeHalt(original);
    const ack = verify(await access.request(`/trader/halt/${original}`, { signal }), original);
    return latest(signal, ack);
  }
  async function halt(commandId: string, signal: AbortSignal) {
    const body = encodeHalt(commandId);
    const earlier = record.read()?.operationId;
    record.reserve(commandId, "halt");
    command = commandId;
    const reply = await access.request("/trader/halt", { body });
    if (reply.status === 429) {
      // The one before it, maybe of the same number, is still open and must be found again.
      if (earlier) record.reserve(earlier, "halt");
      else record.release(commandId);
      throw new Declined();
    }
    const ack = verify(reply, commandId);
    return latest(signal, ack);
  }
  const positions: RiskGateway = async (signal) =>
    decodeRisk(checked(await access.request("/trader/positions", { signal })));
  return { unknown, read, halt, positions };
}
export async function inquiry(
  access: Access,
  account: Account,
  market: Pair,
  internal: boolean,
  signal: AbortSignal,
  quantity = "",
): Promise<Inquiry> {
  const target = account.subject.account;
  const sent = clockStart();
  const query = new URLSearchParams({ pair: pair(market) });
  if (quantity) query.set("quantity", quantity);
  const result = await access.request("/trader/ladder", { query, signal, account: target });
  const ladder = decodeLadder(checked(result), market);
  const policy: ManualPolicy = {
    maxDeviationBps: ladder.maxDeviationBps,
    async derive(input, signal) {
      const body = encodeManual(input, target, market);
      const reply = await access.request("/trader/quotes/manual", {
        account: target,
        body,
        signal,
      });
      return reply.status === 200
        ? decodeQuote(reply.body, market.precision)
        : decodeError(reply.status, reply.body, market.precision);
    },
  };
  const timestamp = ladder.serverTime.slice(11, 23);
  return {
    id: ladder.serial,
    account,
    market,
    owner: account.name,
    internal,
    quantity,
    side: ladder.buy.length ? "BUY" : "SELL",
    received: timestamp,
    version: ladder.serial,
    ...(ladder.manualAllowed && !internal ? { manual: policy } : {}),
    source: {
      name: ladder.source,
      serial: ladder.serial,
      timestamp,
      clock: calibrate(sent, ladder),
      BUY: ladder.buy,
      SELL: ladder.sell,
    },
  };
}

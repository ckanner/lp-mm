import { decodeQuote, type Quote } from "@lpmm/contracts";
import { checkChange, type ManualPolicy } from "@lpmm/trading/manual";
import { type Market, priceSource, quoteSide, type SourceLevel } from "@lpmm/trading/pricing";
import type { CommandState, HaltGateway, RiskGateway } from "@lpmm/trading/TraderDesk";
import type { Gateway } from "@lpmm/trading/trade";
import { issueQuoteId } from "./venue";

export function localManual(
  target: string,
  market: Market,
  book: { BUY: readonly SourceLevel[]; SELL: readonly SourceLevel[] },
  venue: { gateway: Gateway; replace: (expected: Quote, quote: Quote) => boolean },
): ManualPolicy {
  const maxDeviationBps = "5";
  let manualId: string | undefined;
  return {
    maxDeviationBps,
    async derive(input, signal) {
      const requestId = "DEMO-MANUAL";
      const current = await venue.gateway.refresh(input.quoteId, signal);
      signal.throwIfAborted();
      if (input.targetId !== target || input.quoteId === manualId)
        return { code: "FORBIDDEN", requestId };
      if (
        "code" in current ||
        !current.levels.length ||
        Date.parse(current.expiresAt) <= Date.now()
      )
        return { code: "NO_QUOTE", requestId };
      const side = quoteSide(current.side);
      const row = priceSource(book[side], input.quantity, side, market.precision);
      if (
        !row ||
        !input.reason.trim() ||
        input.reason.length > 120 ||
        checkChange(input.price, row.selected.indicative, row.cost, side, market, maxDeviationBps)
          .issue
      )
        return { code: "INVALID_AMOUNT", requestId };
      const derived = decodeQuote(
        JSON.stringify({
          ...current,
          quoteId: issueQuoteId(),
          levels: [{ quantity: input.quantity, price: input.price }],
          revision: "1",
          usedQuantity: "0",
          remainingQuantity: input.quantity,
          maxQuantity: input.quantity,
        }),
        market.precision,
      );
      if (!venue.replace(current, derived)) return { code: "NO_QUOTE", requestId };
      manualId = derived.quoteId;
      return derived;
    },
  };
}

const required = ["现货执行端", "外汇执行端"];
let control: CommandState = {
  scope: "ALL",
  commandId: "",
  phase: "RUNNING",
  requestedAt: "",
  revision: "40",
  nodes: required.map((id) => ({ id, state: "RUNNING", at: "" })),
};

// An isolated timeline. Progress is visible only through explicit reads.
// Scope, command and acknowledgement checks remain in the component.
export const localHalt: HaltGateway = {
  required,
  current() {
    return control;
  },
  async halt(commandId) {
    if (control.commandId) return control;
    control = {
      commandId,
      requestedAt: new Date().toISOString(),
      revision: "41",
      phase: "RECEIVED",
      scope: "ALL",
      nodes: required.map((id) => ({ id, state: "PENDING", at: "" })),
    };
    return control;
  },
  async inspect(id, signal) {
    signal.throwIfAborted();
    if (id !== control.commandId) throw Error("指令不匹配");
    const first = control.phase === "RECEIVED";
    const at = new Date().toISOString();
    control = {
      ...control,
      phase: first ? "STOPPING" : "STOPPED",
      revision: first ? "42" : "43",
      nodes: control.nodes.map((node, index) =>
        first && index > 0 ? node : { ...node, state: "STOPPED", at: node.at || at },
      ),
    };
    return control;
  },
};

const started = Date.now();
const expiry = started + 20000;
let revision = 60;
export const localRisk: RiskGateway = async (signal) => {
  signal.throwIfAborted();
  const now = Date.now();
  return {
    revision: String(++revision),
    asOf: new Date(now).toISOString(),
    serverTime: new Date(now).toISOString(),
    aggregate: { asset: "USDT", exposure: "4635.05", limit: "100000.00", combined: "4635.05" },
    expiresAt: new Date(now + 30000).toISOString(),
    positions: [
      {
        pair: "BTC/USDT",
        net: "-0.06",
        band: "0.00",
        pending: "0.06",
        side: "BUY",
        sendable: "0.00",
        averagePrice: "70090.00",
        unrealized: "-1.20",
        realized: "3.50",
        limit: "0.50",
        reason: "UNVERIFIED",
        externalOrderId: "H-7016",
        since: new Date(started - 45000).toISOString(),
      },
      {
        pair: "ETH/USDT",
        net: "0.12",
        band: "0.20",
        pending: "0.00",
        side: "SELL",
        sendable: now >= expiry ? "0.12" : "0.00",
        averagePrice: "3580.45",
        unrealized: "0.78",
        realized: "-1.50",
        limit: "2.00",
        reason: now >= expiry ? "DUE" : "WAITING",
        since: new Date(started - 10000).toISOString(),
        dueAt: new Date(expiry).toISOString(),
      },
    ],
    balances: [
      {
        asset: "USDT",
        net: "51000.00",
        bank: null,
        venue: "50000.00",
        broker: "1000.00",
        margin: "0.00",
        custody: null,
        client: null,
      },
      {
        asset: "HKD",
        net: "68000.00",
        bank: "60000.00",
        venue: null,
        broker: "10000.00",
        margin: "2000.00",
        custody: null,
        client: null,
      },
    ],
  };
};

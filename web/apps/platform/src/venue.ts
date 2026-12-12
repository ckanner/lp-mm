import {
  decodeError,
  decodeOrder,
  decodeQuote,
  decodeQuoteRequest,
  decodeReceipt,
  encodeOrder,
  encodeQuoteRequest,
  type Order,
  type Quote,
  type Receipt,
  resolveOrder,
} from "@lpmm/contracts";
import {
  exact,
  type Levels,
  type Market,
  pair,
  preview,
  quoteSide,
  type Side,
} from "@lpmm/trading/pricing";
import type { Gateway } from "@lpmm/trading/trade";
import { decimal } from "@lpmm/ui/Amount";
import { calibrate, clockStart } from "@lpmm/ui/Clock";

export type Demo = { outcome: string; single: boolean };
export const btc = {
  base: "BTC",
  counter: "USDT",
  precision: { quantity: 2, price: 2, amount: 2 },
};
export const hkd = {
  base: "USDT",
  counter: "HKD",
  precision: { quantity: 2, price: 4, amount: 2 },
};

// Fixture IDs cannot be reused across instruments or screen remounts.
let nextQuote = 2086;
let nextOrder = 3096;
// A plain opaque sequence for all live review quotes. The separate namespace
// cannot collide with the static archive or disclose how a price was derived.
export function issueQuoteId() {
  return `Q-D-${++nextQuote}`;
}

// In-memory review fixture. This module has no URL, credentials, transport or
// fallback to a live service. Each response is checked by the T03 wire codec.
export function localVenue(
  market: Market,
  book: Record<Side, Levels>,
  demo: Demo,
  orders: Map<string, Receipt>,
) {
  const p = market.precision;
  const asSize = (value: bigint) => decimal(value, p.quantity);
  let active: Quote;
  const requestId = "DEMO-1";
  function issue(side: Side) {
    const levels = book[side];
    const now = Date.now();
    active = decodeQuote(
      JSON.stringify({
        quoteId: issueQuoteId(),
        pair: pair(market),
        side,
        revision: "1",
        levels,
        serverTime: new Date(now).toISOString(),
        expiresAt: new Date(now + 30000).toISOString(),
        usedQuantity: asSize(0n),
        remainingQuantity: levels.at(-1)?.quantity,
        maxQuantity: levels.at(-1)?.quantity,
      }),
      p,
    );
    return active;
  }

  function fill(order: Order, amount: string) {
    const { clientOrderId, quoteId, quantity, seenPrice: price } = order;
    const size = exact(quantity, p.quantity);
    const usedQuantity = asSize(exact(active.usedQuantity, p.quantity) + size);
    const remainingLevels = demo.single
      ? []
      : active.levels
          .filter((level) => exact(level.quantity, p.quantity) > size)
          .map((level) => ({
            ...level,
            quantity: asSize(exact(level.quantity, p.quantity) - size),
          }));
    const remainingQuantity = remainingLevels.at(-1)?.quantity ?? asSize(0n);
    const revision = String(BigInt(active.revision) + 1n);
    const sequence = ++nextOrder;
    const receipt = decodeReceipt(
      JSON.stringify({
        clientOrderId,
        quoteId,
        orderId: `O-${sequence}`,
        fillId: `F-${sequence}`,
        pair: active.pair,
        side: active.side,
        price,
        amount,
        quantity,
        usedQuantity,
        remainingLevels,
        remainingQuantity,
        revision,
        filledAt: new Date().toISOString(),
      }),
      p,
    );
    active = decodeQuote(
      JSON.stringify({
        ...active,
        levels: remainingLevels,
        usedQuantity,
        remainingQuantity,
        revision,
      }),
      p,
    );
    orders.set(clientOrderId, receipt);
    return receipt;
  }

  function opening() {
    const started = clockStart();
    const quote = issue("BUY");
    const receipt = fill(
      {
        quoteId: quote.quoteId,
        clientOrderId: "DEMO-HISTORY",
        quantity: "0.05",
        seenPrice: "70070.00",
      },
      "3503.50",
    );
    return { snapshot: { quote: active, clock: calibrate(started, active) }, receipt };
  }
  function snapshot() {
    return decodeQuote(JSON.stringify({ ...active, serverTime: new Date().toISOString() }), p);
  }

  const gateway: Gateway = {
    async quote(input, signal) {
      signal.throwIfAborted();
      const request = decodeQuoteRequest(encodeQuoteRequest(input, p), p);
      if (request.pair !== pair(market))
        return decodeError(422, JSON.stringify({ requestId, code: "NO_QUOTE" }), p);
      return issue(request.side);
    },
    async refresh(id, signal) {
      signal.throwIfAborted();
      if (active?.quoteId !== id)
        return decodeError(404, JSON.stringify({ requestId, code: "NOT_FOUND" }), p);
      return snapshot();
    },
    async place(input) {
      const order = decodeOrder(encodeOrder(input, p), p);
      const answer = (status: number, data: unknown) =>
        resolveOrder(status, JSON.stringify(data), order, p);
      const original = orders.get(order.clientOrderId);
      if (original) return answer(200, original);
      if (active?.quoteId !== order.quoteId || Date.now() >= Date.parse(active.expiresAt)) {
        return answer(410, { requestId, code: "QUOTE_EXPIRED" });
      }
      const mode = demo.outcome;
      demo.outcome = "normal";
      if (mode === "limit") return answer(422, { requestId, code: "LIMIT_EXCEEDED" });
      if (mode === "changed") {
        const levels = active.levels.map((level) => ({
          ...level,
          price: decimal(exact(level.price, p.price) + 1n, p.price),
        }));
        active = decodeQuote(
          JSON.stringify({ ...active, levels, revision: String(BigInt(active.revision) + 1n) }),
          p,
        );
      }
      const value = preview(active.levels, order.quantity, quoteSide(active.side), p);
      if (!value || value.level.price !== order.seenPrice)
        return answer(409, {
          requestId,
          code: value ? "PRICE_CHANGED" : "INSUFFICIENT_REMAINING",
          currentQuote: snapshot(),
        });
      const receipt = fill(order, value.total);
      if (mode === "interrupted") return answer(503, { requestId, code: "RESULT_UNKNOWN" });
      return answer(200, receipt);
    },
    async lookup(clientOrderId) {
      return orders.get(clientOrderId);
    },
  };
  return {
    gateway,
    opening,
    replace: (expected: Quote, value: Quote) => {
      if (active.quoteId !== expected.quoteId || active.revision !== expected.revision)
        return false;
      active = value;
      return true;
    },
  };
}

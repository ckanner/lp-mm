import type { Order, Quote, Receipt } from "@lpmm/contracts";
import { calibrate, clockStart } from "@lpmm/ui/Clock";
import { vi } from "vitest";
import type { Inquiry } from "../../src/Dealer";
import type { Gateway } from "../../src/trade";

export const market = {
  base: "BTC",
  counter: "USDT",
  precision: { quantity: 2, price: 2, amount: 2 },
};
export const quote: Quote = {
  quoteId: "Q-1",
  serverTime: "2026-12-12T13:00:00.000Z",
  expiresAt: "2026-12-12T13:00:30.000Z",
  pair: "BTC/USDT",
  side: "BUY",
  revision: "3",
  usedQuantity: "0.05",
  remainingQuantity: "0.15",
  maxQuantity: "0.20",
  levels: [
    { quantity: "0.05", price: "70090.00" },
    { quantity: "0.15", price: "70130.00" },
  ],
};
export const request = { pair: quote.pair, side: "BUY" } as const;
export const clock = () => calibrate(clockStart(), quote);
export function receipt(id: string): Receipt {
  return {
    quoteId: quote.quoteId,
    clientOrderId: id,
    orderId: "O-1",
    fillId: "F-1",
    price: "70090.00",
    amount: "3504.50",
    quantity: "0.05",
    pair: "BTC/USDT",
    side: "BUY",
    filledAt: "2026-12-12T13:00:05.120Z",
    usedQuantity: "0.10",
    remainingQuantity: "0.10",
    revision: "4",
    remainingLevels: [{ quantity: "0.10", price: "70130.00" }],
  };
}
export const filled = (order: Order) =>
  ({
    state: "filled",
    requiresReview: false,
    receipt: receipt(order.clientOrderId),
  }) as const;
export function fixture(id = "A") {
  const gateway = {
    quote: vi.fn<Gateway["quote"]>().mockResolvedValue(quote),
    refresh: vi.fn<Gateway["refresh"]>().mockResolvedValue(quote),
    place: vi.fn<Gateway["place"]>().mockImplementation(async (order) => filled(order)),
    lookup: vi.fn<Gateway["lookup"]>().mockImplementation(async (id) => receipt(id)),
  };
  const account = {
    name: `机构 ${id}`,
    subject: { organization: "DEMO", account: id, principal: "USER" },
    gateway,
  };
  const opening = { quote, clock: clock() };
  const inquiry: Inquiry = {
    market,
    account,
    id: `R-${id}`,
    owner: "示例法人",
    internal: false,
    quantity: "0.05",
    side: "BUY",
    received: "13:00:00",
    version: "V1",
    source: {
      name: "本地市场",
      serial: "S-1",
      timestamp: "13:00:00",
      clock: clock(),
      BUY: [
        { quantity: "0.05", price: "70000.00", indicative: "70090.00" },
        { quantity: "0.10", price: "70040.00", indicative: "70130.00" },
      ],
      SELL: [{ quantity: "0.05", price: "69994.00", indicative: "69924.00" }],
    },
  };
  return { gateway, account, market, opening, inquiry };
}
export function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason: Error) => void;
  const promise = new Promise<T>((accept, deny) => {
    resolve = accept;
    reject = deny;
  });
  return { promise, resolve, reject };
}

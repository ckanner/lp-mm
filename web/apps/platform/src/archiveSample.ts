import { decodeReceipt, type Receipt } from "@lpmm/contracts";
import { confirmationCSV, type OrdersGateway } from "@lpmm/trading/archive";
import { delegatedReceipts, orders } from "./sampleAccount";

const history = [
  ["3096", "BTC/USDT", "BUY", "0.10", "70090.00", "7009.00", "12T12:46:19"],
  ["3095", "USDT/HKD", "SELL", "200000.00", "7.7890", "1557800.00", "12T12:30:00"],
  ["3094", "BTC/USDT", "SELL", "0.05", "69924.00", "3496.20", "12T12:30:00"],
  ["3093", "ETH/USDT", "BUY", "2.00", "3584.10", "7168.20", "12T10:01:23"],
  ["3092", "BTC/USDT", "BUY", "0.05", "70070.00", "3503.50", "11T16:27:40"],
  ["3091", "USDT/HKD", "BUY", "100000.00", "7.8100", "781000.00", "11T15:46:20"],
  ["3090", "ETH/USDT", "SELL", "1.00", "3576.20", "3576.20", "10T14:38:51"],
] as const;
const samples = history.map(([n, pair, side, quantity, price, amount, at]) =>
  decodeReceipt(
    JSON.stringify({
      orderId: `O-${n}`,
      clientOrderId: `C-${n}`,
      fillId: `F-${n}`,
      quoteId: `Q-${n}`,
      pair,
      side,
      quantity,
      price,
      amount,
      filledAt: `2026-12-${at}.000Z`,
      revision: "2",
      usedQuantity: quantity,
      remainingQuantity: "0",
      remainingLevels: [],
    }),
    { quantity: 2, price: 4, amount: 2 },
  ),
);

function records(): Receipt[] {
  return [...samples, ...orders.values(), ...delegatedReceipts.values()].sort(
    (left, right) =>
      right.filledAt.localeCompare(left.filledAt) || right.orderId.localeCompare(left.orderId),
  );
}
const missing = { code: "NOT_FOUND", requestId: "DEMO-ARCHIVE" };
export const archiveSample: OrdersGateway = {
  async list({ from, to, pair, cursor, limit }, signal) {
    signal.throwIfAborted();
    const matches = records().filter(
      (item) =>
        (!pair || item.pair === pair) &&
        (!from || item.filledAt >= from) &&
        (!to || item.filledAt < to),
    );
    const offset = cursor ? matches.findIndex((item) => item.orderId === cursor) + 1 : 0;
    if (cursor && !offset) return { code: "INVALID_REQUEST", requestId: "DEMO-ARCHIVE" };
    const items = matches.slice(offset, offset + limit);
    const end = items.at(-1);
    const nextCursor = end && matches.length > offset + limit ? end.orderId : "";
    return { items, nextCursor };
  },
  async lookup(id, signal) {
    signal.throwIfAborted();
    return records().find((item) => item.clientOrderId === id) ?? missing;
  },
  async detail(id, signal) {
    signal.throwIfAborted();
    return records().find((item) => item.orderId === id) ?? missing;
  },
  async confirmation(id, signal) {
    signal.throwIfAborted();
    const order = records().find((item) => item.orderId === id);
    return order ? confirmationCSV(order) : missing;
  },
};

import { fromJsonString } from "@bufbuild/protobuf";
import { OrderPageSchema } from "../gen/trading_pb";
import type { Pair } from "./session";
import { decodeReceipt, type Receipt } from "./trading";

const historical = { price: 18, quantity: 18, amount: 18 };
// Delisted instruments may be absent from the current directory. Retain the
// wire-level check on the original order and apply the narrower known scale
// when present. This path is read-only and is never used for a fresh order.
export function historicalReceipt(body: string, markets: readonly Pair[]): Receipt {
  const receipt = decodeReceipt(body, historical);
  const market = markets.find((item) => `${item.base}/${item.counter}` === receipt.pair);
  return market ? decodeReceipt(body, market.precision) : receipt;
}
export function decodeOrderPage(
  body: string,
  markets: readonly Pair[],
  query: { limit: number; cursor: string; pair: string; from: string; to: string },
) {
  const failure = new TypeError("成交记录页不合法");
  try {
    if (new TextEncoder().encode(body).length > 65536) throw failure;
    fromJsonString(OrderPageSchema, body);
    const raw: Record<string, unknown> = JSON.parse(body);
    const { items, nextCursor } = raw;
    if (
      Object.keys(raw).length !== 2 ||
      !Array.isArray(items) ||
      items.length > query.limit ||
      typeof nextCursor !== "string" ||
      !/^[!-~]{0,2048}$/.test(nextCursor)
    )
      throw failure;
    if (nextCursor && (!items.length || nextCursor === query.cursor)) throw failure;
    const orders = new Set<string>();
    let previous = "";
    const result = items.map((row) => {
      const receipt = historicalReceipt(JSON.stringify(row), markets);
      const { orderId, pair, filledAt } = receipt;
      if (
        orders.has(orderId) ||
        (query.pair && query.pair !== pair) ||
        (query.from && filledAt < query.from) ||
        (query.to && filledAt >= query.to) ||
        (previous && filledAt > previous)
      )
        throw failure;
      orders.add(orderId);
      previous = filledAt;
      return receipt;
    });
    return Object.freeze({ items: Object.freeze(result), nextCursor });
  } catch {
    throw failure;
  }
}

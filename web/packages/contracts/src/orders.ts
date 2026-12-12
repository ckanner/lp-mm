import { fromJsonString } from "@bufbuild/protobuf";
import { OrderPageSchema } from "../gen/trading_pb";
import { decodeReceipt, type Receipt } from "./trading";

const historical = { price: 18, quantity: 18, amount: 18 };
// A receipt belongs to the product revision in effect at the fill. The
// current directory can be narrower or missing. Only wire limits apply
// to this immutable fact. Quote and order entry still use the live rules.
export function historicalReceipt(body: string): Receipt {
  return decodeReceipt(body, historical);
}
export function decodeOrderPage(
  body: string,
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
      const receipt = historicalReceipt(JSON.stringify(row));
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

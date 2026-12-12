import { decodeReceipt, type Problem, type Receipt } from "@lpmm/contracts";

export type OrderQuery = Readonly<{
  pair: string;
  from: string;
  to: string;
  cursor: string;
  limit: number;
}>;
export type OrderPage = Readonly<{ items: readonly Receipt[]; nextCursor: string }>;
export type Filter = Readonly<{ pair: string; start: string; end: string }>;
export const allOrders: Filter = { pair: "", start: "", end: "" };

export interface OrdersGateway {
  list(query: OrderQuery, signal: AbortSignal): Promise<OrderPage | Problem>;
  detail(orderId: string, signal: AbortSignal): Promise<Receipt | Problem>;
  lookup(clientOrderId: string, signal: AbortSignal): Promise<Receipt | Problem>;
  confirmation(orderId: string, signal: AbortSignal): Promise<string | Problem>;
}

export function validId(value: string) {
  return /^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$/.test(value);
}

function midnight(day: string) {
  const value = new Date(`${day}T00:00:00.000Z`);
  if (value.toISOString().slice(0, 10) !== day || day.startsWith("0000"))
    throw new RangeError("日期不合法");
  return value;
}

export function orderQuery(filter: Filter, cursor: string): OrderQuery {
  // A pair of inclusive calendar days maps to a half-open UTC range.
  const from = filter.start ? midnight(filter.start).toISOString() : "";
  const to = filter.end ? new Date(midnight(filter.end).getTime() + 86400000).toISOString() : "";
  if ((to && to <= from) || to.startsWith("+")) throw new RangeError("日期范围不合法");
  return { pair: filter.pair, from, to, cursor, limit: 5 };
}

const fields = [
  "orderId",
  "clientOrderId",
  "fillId",
  "quoteId",
  "pair",
  "side",
  "quantity",
  "price",
  "amount",
  "filledAt",
] as const;

// The typed projection permits no quote, delimiter, CR/LF, BOM, formula
// prefix or leading whitespace. Re-decode before emitting even a demo file.
// Adapters must have validated the actual instrument scale at the network edge.
export function confirmationCSV(receipt: Receipt) {
  const checked = decodeReceipt(JSON.stringify(receipt), { quantity: 18, price: 18, amount: 18 });
  const line = fields.map((key) => checked[key]).join(",");
  return `\ufeff${fields.join(",")}\r\n${line}\r\n`;
}

// Compare an independently authorized response with the selected order.
// Never use Content-Disposition or user input as a filesystem path.
export function downloadConfirmation(receipt: Receipt, content: string) {
  const csv = confirmationCSV(receipt);
  if (content !== csv && content !== csv.slice(1)) throw new Error("确认单内容不一致");
  const anchor = document.createElement("a");
  const url = URL.createObjectURL(new Blob([csv], { type: "text/csv;charset=utf-8" }));
  try {
    anchor.download = `confirmation-${receipt.orderId}.csv`;
    anchor.href = url;
    document.body.append(anchor);
    anchor.click();
  } finally {
    anchor.remove();
    URL.revokeObjectURL(url);
  }
}

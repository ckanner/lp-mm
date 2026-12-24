import {
  type DescMessage,
  fromJsonString,
  type Message,
  type MessageShape,
  toJsonString,
} from "@bufbuild/protobuf";
import {
  type Level,
  OrderReceiptSchema,
  type OrderRequest,
  OrderRequestSchema,
  ProblemSchema,
  QuoteRequestSchema,
  QuoteSchema,
} from "../gen/trading_pb";

export type Precision = Readonly<{ quantity: number; price: number; amount: number }>;
export type Order = Readonly<Omit<OrderRequest, keyof Message>>;
export type QuoteRequest = Readonly<
  { pair: string; side: "BUY" | "SELL" } & (
    | { quantity: string; amount?: never }
    | { amount: string; quantity?: never }
    | { amount?: never; quantity?: never }
  )
>;

const invalid = "交易消息格式不合法";
function requireField(ok: boolean): asserts ok {
  if (!ok) throw new TypeError(invalid);
}

// ProtoJSON checks syntax, unknowns and duplicate (including escaped) keys on the
// original string. Its standard dialect also accepts null and snake_case. The
// HTTP contract permits only canonical field names and explicit required values.
function read<D extends DescMessage>(schema: D, body: string): MessageShape<D> {
  try {
    requireField(body.length <= 65536 && new TextEncoder().encode(body).length <= 65536);
    const message = fromJsonString(schema, body, { ignoreUnknownFields: false });
    const raw: Record<string, unknown> = JSON.parse(body);
    const names = new Set(schema.fields.map((field) => field.jsonName));
    requireField(Object.keys(raw).every((name) => names.has(name)));
    for (const field of schema.fields) {
      if (field.fieldKind === "message") continue;
      if (field.oneof && !Object.hasOwn(raw, field.jsonName)) continue;
      const value = raw[field.jsonName];
      requireField(field.fieldKind === "list" ? Array.isArray(value) : typeof value === "string");
    }
    return message;
  } catch {
    // Do not expose upstream diagnostics. They may include values or private keys.
    throw new TypeError(invalid);
  }
}

function plain<T extends Message>({ $typeName: _type, $unknown: _unused, ...fields }: T) {
  return Object.freeze(fields);
}

function precision(p: Precision) {
  for (const value of [p.quantity, p.price, p.amount]) {
    requireField(Number.isInteger(value) && value >= 0 && value <= 18);
  }
}

// Integer coefficients are for comparing wire values only. The caller must not
// infer a fill from an indicative notional or recompute an authoritative amount.
function units(value: string, scale: number, allowZero = false): bigint {
  requireField(/^(?:0|[1-9]\d*)(?:\.\d+)?$/.test(value) && value.replace(".", "").length <= 38);
  const [whole, fraction = ""] = value.split(".");
  requireField(fraction.length <= scale);
  const result = BigInt(whole + fraction.padEnd(scale, "0"));
  requireField(allowZero || result > 0n);
  return result;
}

function id(value: string) {
  requireField(/^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$/.test(value));
}

function instrument(pair: string, side: string): asserts side is "BUY" | "SELL" {
  requireField(/^[A-Z][A-Z0-9]{1,11}\/[A-Z][A-Z0-9]{1,11}$/.test(pair));
  requireField(side === "BUY" || side === "SELL");
}

function instant(value: string) {
  requireField(/^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}Z$/.test(value));
  const date = new Date(value);
  requireField(Number.isFinite(date.getTime()) && date.toISOString() === value);
}

const cents = new Set(["USD", "EUR", "GBP", "CAD", "CHF", "AUD", "HKD", "SGD"]);
function money(pair: string, p: Precision) {
  if (pair.endsWith("/JPY")) return 0;
  return cents.has(pair.slice(pair.indexOf("/") + 1)) ? Math.min(2, p.amount) : p.amount;
}

function checkedQuoteRequest(body: string, p: Precision) {
  precision(p);
  const msg = read(QuoteRequestSchema, body);
  instrument(msg.pair, msg.side);
  const size = msg.requestedSize;
  if (size.case === "quantity") units(size.value, p.quantity);
  if (size.case === "amount") units(size.value, money(msg.pair, p));
  return { msg, side: msg.side };
}

export function decodeQuoteRequest(body: string, p: Precision): QuoteRequest {
  const { msg, side } = checkedQuoteRequest(body, p);
  const { pair, requestedSize: size } = msg;
  if (size.case === "amount") return Object.freeze({ pair, side, amount: size.value });
  if (size.case === "quantity") return Object.freeze({ pair, side, quantity: size.value });
  return Object.freeze({ pair, side });
}

export function encodeQuoteRequest(input: QuoteRequest, p: Precision): string {
  return toJsonString(QuoteRequestSchema, checkedQuoteRequest(JSON.stringify(input), p).msg);
}

function checkedOrder(body: string, p: Precision) {
  precision(p);
  const msg = read(OrderRequestSchema, body);
  id(msg.clientOrderId);
  id(msg.quoteId);
  units(msg.quantity, p.quantity);
  units(msg.seenPrice, p.price);
  return msg;
}

export function decodeOrder(body: string, p: Precision): Order {
  return plain(checkedOrder(body, p));
}

export function encodeOrder(input: Order, p: Precision): string {
  return toJsonString(OrderRequestSchema, checkedOrder(JSON.stringify(input), p));
}

function depth(
  msg: {
    quoteId: string;
    revision: string;
    pair: string;
    side: string;
    remainingQuantity: string;
    usedQuantity: string;
  },
  levels: readonly Level[],
  p: Precision,
) {
  precision(p);
  id(msg.quoteId);
  instrument(msg.pair, msg.side);
  requireField(/^[1-9][0-9]{0,17}$/.test(msg.revision));
  const remaining = units(msg.remainingQuantity, p.quantity, true);
  const used = units(msg.usedQuantity, p.quantity, true);
  requireField(levels.length <= 5);
  let previous = 0n;
  let price: bigint | undefined;
  for (const level of levels) {
    const limit = units(level.quantity, p.quantity);
    const next = units(level.price, p.price);
    requireField(limit > previous && limit <= remaining);
    if (price !== undefined) requireField(msg.side === "BUY" ? next >= price : next <= price);
    previous = limit;
    price = next;
  }
  requireField(previous === remaining);
  return { remaining, used, levels: Object.freeze(levels.map(plain)) };
}

export function decodeQuote(body: string, p: Precision) {
  const msg = read(QuoteSchema, body);
  const { remaining, used, levels } = depth(msg, msg.levels, p);
  const max = units(msg.maxQuantity, p.quantity);
  requireField(used <= max && (remaining === 0n || remaining + used === max));
  instant(msg.serverTime);
  instant(msg.expiresAt);
  return Object.freeze({ ...plain(msg), levels });
}

export function decodeReceipt(body: string, p: Precision) {
  const msg = read(OrderReceiptSchema, body);
  const { used, levels } = depth(msg, msg.remainingLevels, p);
  id(msg.clientOrderId);
  id(msg.orderId);
  id(msg.fillId);
  instant(msg.filledAt);
  requireField(units(msg.quantity, p.quantity) <= used);
  units(msg.price, p.price);
  units(msg.amount, money(msg.pair, p));
  return Object.freeze({ ...plain(msg), remainingLevels: levels });
}

const statuses = new Map<number, readonly string[]>([
  [400, ["INVALID_REQUEST", "INVALID_AMOUNT"]],
  [401, ["UNAUTHENTICATED"]],
  [403, ["FORBIDDEN"]],
  [404, ["NOT_FOUND"]],
  [409, ["PRICE_CHANGED", "INSUFFICIENT_REMAINING"]],
  [410, ["QUOTE_EXPIRED"]],
  [422, ["MARKET_CLOSED", "LIMIT_EXCEEDED", "NO_QUOTE", "INVENTORY_UNKNOWN"]],
  [429, ["RATE_LIMITED"]],
  [503, ["RESULT_UNKNOWN"]],
]);

export function decodeError(
  status: number,
  body: string,
  p: Precision,
): Readonly<{
  code: string;
  requestId: string;
  currentQuote?: ReturnType<typeof decodeQuote>;
}> {
  const problem = read(ProblemSchema, body);
  id(problem.requestId);
  requireField(statuses.get(status)?.includes(problem.code) === true);
  const { code, requestId } = problem;
  if (status === 409) {
    const currentQuote = decodeQuote(JSON.stringify(JSON.parse(body).currentQuote), p);
    return Object.freeze({ code, requestId, currentQuote });
  }
  requireField(
    !Object.hasOwn(JSON.parse(body), "currentQuote") && problem.currentQuote === undefined,
  );
  return Object.freeze({ code, requestId });
}

export type Receipt = ReturnType<typeof decodeReceipt>;
export type Quote = ReturnType<typeof decodeQuote>;
export type Problem = ReturnType<typeof decodeError>;
export type OrderResult =
  | { state: "filled"; receipt: Receipt; requiresReview: boolean }
  | {
      state: "unresolved";
      clientOrderId: string;
      next: "lookup" | "revalidate" | "backoff";
      problem?: Problem;
    }
  | {
      state: "rejected";
      clientOrderId: string;
      next: "correct" | "refresh" | "requote";
      problem: Problem;
    };

// This classification never authorizes a resend. Even a lookup miss cannot
// release the original intent. "backoff" applies to reads only.
export function resolveOrder(
  status: number,
  body: string,
  intent: Order,
  p: Precision,
): OrderResult {
  const { clientOrderId } = intent;
  const unresolved = { state: "unresolved", clientOrderId, next: "lookup" } as const;
  try {
    if (status === 200) {
      const receipt = decodeReceipt(body, p);
      if (receipt.clientOrderId !== clientOrderId) return unresolved;
      const requiresReview =
        receipt.quoteId !== intent.quoteId ||
        units(receipt.quantity, p.quantity) !== units(intent.quantity, p.quantity) ||
        units(receipt.price, p.price) !== units(intent.seenPrice, p.price);
      return { state: "filled", receipt, requiresReview };
    }
    const problem = decodeError(status, body, p);
    if (problem.currentQuote && problem.currentQuote.quoteId !== intent.quoteId) return unresolved;
    switch (status) {
      case 400:
        return { state: "rejected", clientOrderId, problem, next: "correct" };
      case 409:
        return { state: "rejected", clientOrderId, problem, next: "refresh" };
      case 410:
      case 422:
        return { state: "rejected", clientOrderId, problem, next: "requote" };
      case 401:
      case 403:
        return { ...unresolved, problem, next: "revalidate" };
      case 429:
        return { ...unresolved, problem, next: "backoff" };
      default:
        return { ...unresolved, problem };
    }
  } catch {
    return unresolved;
  }
}

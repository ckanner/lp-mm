import {
  create,
  type DescMessage,
  fromJsonString,
  type MessageShape,
  toJson,
  toJsonString,
} from "@bufbuild/protobuf";
import {
  ControlStateSchema,
  HaltCommandSchema,
  LadderSchema,
  ManualQuoteSchema,
  MarketDepthSchema,
  RiskSnapshotSchema,
} from "../gen/trading_pb";
import { type Pair, validID } from "./session";

function requireWire(value: boolean): asserts value {
  if (!value) throw new TypeError("无法核验交易员数据");
}
function normalize(_key: string, value: unknown) {
  if (value && typeof value === "object" && !Array.isArray(value))
    return Object.fromEntries(Object.entries(value).sort(([a], [b]) => a.localeCompare(b)));
  return value;
}
// Compare the canonical wire projection with the raw JSON. Reject implicit
// defaults, null, numeric strings, aliases and duplicate keys at any depth.
export function strictMessage<D extends DescMessage>(schema: D, body: string): MessageShape<D> {
  try {
    requireWire(new TextEncoder().encode(body).length <= 65536);
    const message = fromJsonString(schema, body, { ignoreUnknownFields: false });
    const canonical = toJson(schema, message, { alwaysEmitImplicit: true });
    requireWire(
      JSON.stringify(canonical, normalize) === JSON.stringify(JSON.parse(body), normalize),
    );
    return message;
  } catch {
    throw new TypeError("无法核验交易员数据");
  }
}
function member<const T extends readonly string[]>(value: string, options: T): T[number] {
  requireWire(options.includes(value));
  return value;
}
function time(value: string) {
  requireWire(/^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}Z$/.test(value));
  const parsed = Date.parse(value);
  requireWire(Number.isFinite(parsed) && new Date(parsed).toISOString() === value);
  return value;
}
function id(value: string) {
  requireWire(validID(value));
  return value;
}
function decimal(value: string, scale = 18, signed = false) {
  requireWire(
    /^-?(?:0|[1-9]\d*)(?:\.\d+)?$/.test(value) && value.replace(/[-.]/g, "").length <= 38,
  );
  const [whole, fraction = ""] = value.split(".");
  requireWire(fraction.length <= scale);
  const result = BigInt(whole + fraction.padEnd(scale, "0"));
  requireWire(!value.startsWith("-") || (signed && result < 0n));
  return result;
}
function version(value: string) {
  requireWire(/^[1-9]\d{0,17}$/.test(value));
  return value;
}
function distinct(ids: readonly string[]) {
  requireWire(new Set(ids).size === ids.length);
}
function asset(text: string) {
  requireWire(/^[A-Z][A-Z0-9]{1,11}$/.test(text));
  return text;
}
// Raw venue sizes are per price level, never cumulative customer limits.
export function decodeMarketDepth(body: string) {
  const raw = strictMessage(MarketDepthSchema, body);
  const { pair, observedAt, serverTime, expiresAt } = raw;
  requireWire(pair === "BTC/USDT");
  const source = member(raw.source, ["local", "binance", "bitstamp", "kraken", "testnet"]);
  requireWire(time(observedAt) <= time(serverTime) && serverTime < time(expiresAt));
  requireWire(
    Date.parse(expiresAt) - Date.parse(observedAt) <= (source === "local" ? 60000 : 5000),
  );
  function levels(rows: typeof raw.bids, buy: boolean) {
    requireWire(rows.length > 0 && rows.length <= 5);
    let previous = 0n;
    let best = 0n;
    const items = rows.map(({ price, quantity }) => {
      const rate = decimal(price);
      requireWire(rate > 0n && decimal(quantity) > 0n);
      if (previous) requireWire(buy ? rate < previous : rate > previous);
      else best = rate;
      previous = rate;
      return { price, quantity };
    });
    return { items, best };
  }
  const bids = levels(raw.bids, true),
    asks = levels(raw.asks, false);
  requireWire(bids.best < asks.best);
  return { pair, source, observedAt, serverTime, expiresAt, bids: bids.items, asks: asks.items };
}
export function decodeLadder(body: string, market: Pair) {
  const raw = strictMessage(LadderSchema, body);
  const { pair, source, serial, serverTime, expiresAt, manualAllowed, maxDeviationBps } = raw;
  requireWire(pair === `${market.base}/${market.counter}`);
  requireWire(!!source.trim() && source.length <= 128 && !/[\p{Cc}\p{Cf}]/u.test(source));
  requireWire(time(serverTime) < time(expiresAt));
  requireWire(decimal(maxDeviationBps, 0) <= 10000n);
  function side(rows: typeof raw.buy, buy: boolean) {
    requireWire(rows.length <= 5);
    let previous = 0n,
      last = 0n;
    return rows.map(({ quantity, price, indicative }) => {
      const size = decimal(quantity, market.precision.quantity);
      const rate = decimal(price, market.precision.price);
      requireWire(size > previous && rate > 0n && decimal(indicative, market.precision.price) > 0n);
      if (last) requireWire(buy ? rate >= last : rate <= last);
      previous = size;
      last = rate;
      return { quantity, price, indicative };
    });
  }
  const buy = side(raw.buy, true),
    sell = side(raw.sell, false);
  requireWire(!!buy.length || !!sell.length);
  return {
    pair,
    source,
    serial: id(serial),
    serverTime,
    expiresAt,
    buy,
    sell,
    manualAllowed,
    maxDeviationBps,
  };
}
export type ManualTerms = Readonly<{
  targetId: string;
  quoteId: string;
  quantity: string;
  price: string;
  reason: string;
}>;
export function encodeManual(input: ManualTerms, account: string, market: Pair) {
  const { targetId, quoteId, quantity, price, reason } = input;
  requireWire(targetId === account && validID(account) && validID(quoteId));
  requireWire(
    decimal(quantity, market.precision.quantity) > 0n &&
      decimal(price, market.precision.price) > 0n,
  );
  requireWire(!!reason.trim() && reason.length <= 120);
  return toJsonString(
    ManualQuoteSchema,
    create(ManualQuoteSchema, { targetId, quoteId, quantity, price, reason: reason.trim() }),
  );
}
export function encodeHalt(commandId: string) {
  return toJsonString(HaltCommandSchema, create(HaltCommandSchema, { commandId: id(commandId) }));
}
export function decodeControl(body: string) {
  const value = strictMessage(ControlStateSchema, body);
  const phase = member(value.phase, ["RUNNING", "RECEIVED", "STOPPING", "STOPPED", "UNKNOWN"]);
  const { commandId, requestedAt } = value;
  if (phase === "RUNNING") {
    requireWire(commandId === "");
    if (requestedAt) time(requestedAt);
  } else {
    id(commandId);
    time(requestedAt);
  }
  const required = value.required.map(id);
  requireWire(required.length > 0);
  distinct(required);
  const nodes = value.nodes.map((row) => {
    const state = member(row.state, ["RUNNING", "STOPPED", "PENDING", "UNKNOWN"]);
    if (row.at || state === "STOPPED") time(row.at);
    return { id: id(row.id), state, at: row.at };
  });
  distinct(nodes.map((node) => node.id));
  requireWire(
    nodes.length === required.length && nodes.every((node) => required.includes(node.id)),
  );
  return {
    commandId,
    revision: version(value.revision),
    requestedAt,
    scope: member(value.scope, ["ALL"]),
    phase,
    nodes,
    required,
  };
}
function amount(value: string) {
  decimal(value);
  return value;
}
function signed(value: string) {
  decimal(value, 18, true);
  return value;
}
function bounded(value: string | undefined) {
  return value === undefined ? null : amount(value);
}
function balance(value: string | undefined) {
  return value === undefined ? null : signed(value);
}
export function decodeRisk(body: string) {
  const value = strictMessage(RiskSnapshotSchema, body);
  const { asOf, serverTime, expiresAt, aggregate } = value;
  requireWire(time(asOf) <= time(serverTime) && !!aggregate);
  // Old valuations remain visible for review, with no actionable amount.
  time(expiresAt);
  const positions = value.positions.map((row) => {
    const { pair, externalOrderId, dueAt, since } = row;
    requireWire(/^[A-Z][A-Z0-9]{1,11}\/[A-Z][A-Z0-9]{1,11}$/.test(pair));
    const reason = member(row.reason, ["UNVERIFIED", "WAITING", "DUE", "OVER_BAND", "SETTLED"]);
    const held = decimal(row.pending) > 0n;
    const unavailable = row.sendable === undefined || decimal(row.sendable) === 0n;
    if (held) requireWire(reason === "UNVERIFIED");
    if (reason === "UNVERIFIED") requireWire(unavailable);
    if (since !== undefined) requireWire(time(since) <= asOf);
    // With a hold, since dates the plan or dispatch. The original lot
    // deadline survives both the dispatch and any later partial fill.
    if (dueAt !== undefined) {
      time(dueAt);
      if (!held && since !== undefined) requireWire(dueAt >= since);
    }
    // The wire truncates sub-millisecond time differences.
    if (reason === "WAITING") requireWire(!!dueAt && unavailable && dueAt >= asOf);
    if (externalOrderId !== undefined) id(externalOrderId);
    return {
      pair,
      net: signed(row.net),
      band: bounded(row.band),
      pending: row.pending,
      side: member(row.side, ["BUY", "SELL"]),
      sendable: bounded(row.sendable),
      averagePrice: amount(row.averagePrice),
      realized: signed(row.realized),
      unrealized: balance(row.unrealized),
      limit: bounded(row.limit),
      reason,
      since: since ?? null,
      ...(externalOrderId ? { externalOrderId } : {}),
      ...(dueAt ? { dueAt } : {}),
    };
  });
  distinct(positions.map((row) => row.pair));
  const balances = value.balances.map((row) => ({
    asset: asset(row.asset),
    net: balance(row.net),
    bank: balance(row.bank),
    venue: balance(row.venue),
    broker: balance(row.broker),
    margin: balance(row.margin),
    custody: balance(row.custody),
    client: balance(row.client),
  }));
  distinct(balances.map((row) => row.asset));
  return {
    revision: version(value.revision),
    serverTime,
    asOf,
    expiresAt,
    positions,
    balances,
    aggregate: {
      asset: asset(aggregate.asset),
      exposure: bounded(aggregate.exposure),
      limit: bounded(aggregate.limit),
    },
  };
}

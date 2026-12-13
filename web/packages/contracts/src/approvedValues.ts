import {
  amount,
  asset,
  blank,
  boolean,
  choice,
  count,
  id,
  list,
  object,
  pair,
  positive,
  requireShape,
  text,
  version,
} from "./opsFields";
import { subject, updated } from "./registry";

export function fingerprint(input: unknown) {
  const value = text(input);
  requireShape(/^[a-f0-9]{64}$/.test(value));
  return value;
}

const tier = object({ through: positive, extraBps: amount });
const template = object({ value: blank(id), tiers: list(tier) });
const rating = object({ value: subject, multiplier: positive });
const interval = object({ start: updated, end: updated });

function levels(value: unknown) {
  requireShape(typeof value === "number" && Number.isInteger(value) && value > 0 && value <= 1000);
  return value;
}
function windows(input: unknown) {
  const rows = list(interval)(input);
  let end = "";
  for (const row of rows) {
    requireShape(
      row.start > "1970-01-01T00:00:00.000000Z" && end <= row.start && row.start < row.end,
    );
    end = row.end;
  }
  return rows;
}
function scale(input: unknown) {
  requireShape(typeof input === "number" && Number.isInteger(input) && input >= 0 && input <= 18);
  return input;
}
const setupRoute = object({
  instrument: pair,
  venue: subject,
  account: subject,
  customerBps: blank(amount),
});
const setupSubject = object({
  subject,
  pairBps: blank(amount),
  globalBps: blank(amount),
  manualBps: blank(amount),
  longUsd: positive,
  shortUsd: positive,
  ttlMs: version,
  settleWithinUs: version,
  singleUse: boolean,
  tiers: list(tier),
  routes: list(setupRoute),
});
const setup = object({
  currency: choice("AUD", "CAD", "CHF", "EUR", "GBP", "HKD", "JPY", "SGD", "USD"),
  fiatVersion: count,
  spot: blank(pair),
  fx: blank(pair),
  fxOp: choice("NONE", "MULTIPLY", "DIVIDE"),
  quantityScale: scale,
  priceScale: scale,
  amountScale: scale,
  always: boolean,
  sessions: windows,
  anchorAsset: asset,
  anchorRate: positive,
  depegLower: positive,
  depegUpper: positive,
  holdingLimit: positive,
  until: updated,
  subjects: list(setupSubject),
});
const offeredSetup = object({ value: id, setup });
const unconfigured = object({ value: choice("UNCONFIGURED") });
const schedule = object({
  value: id,
  zone: text,
  always: boolean,
  sessions: windows,
  pauses: windows,
  maxLevels: levels,
});

// All comparisons are on validated decimal strings. A JavaScript number
// cannot distinguish the last ticks of two adjacent high-precision tiers.
function exact(input: string) {
  const [integer, decimals = ""] = input.split(".");
  return BigInt(integer + decimals.padEnd(18, "0"));
}

type Setup = ReturnType<typeof setup>;
const supportedAssets = new Set(["BTC", "ETH", "USDT"]);
const limitBps = 10000n * 10n ** 18n;

function verifySubject(item: ReturnType<typeof setupSubject>, config: Setup) {
  requireShape(
    BigInt(item.ttlMs) <= 9223372036854n && BigInt(item.settleWithinUs) <= 9223372036854775n,
  );
  requireShape(item.tiers.length >= 1 && item.tiers.length <= 4 && item.routes.length <= 16);
  let last = 0n,
    adjustment = 0n;
  for (const level of item.tiers) {
    const quantity = exact(level.through);
    const extra = exact(level.extraBps);
    requireShape((level.through.split(".")[1]?.length ?? 0) <= config.quantityScale);
    requireShape(quantity > last && extra >= adjustment && extra < limitBps);
    last = quantity;
    adjustment = extra;
  }
  for (const raw of [item.pairBps, item.globalBps, item.manualBps]) {
    if (raw) requireShape(exact(raw) < limitBps);
  }
  const basis = item.pairBps || item.globalBps;
  const legs = new Set([config.spot, config.fx]);
  legs.delete("");
  const seen = new Set<string>(),
    used = new Map<string, string>(),
    covered = new Set<string>();
  for (const route of item.routes) {
    const key = `${route.venue}/${route.instrument}`;
    requireShape(!route.venue.includes(":") && legs.has(route.instrument) && !seen.has(key));
    seen.add(key);
    covered.add(route.instrument);
    // Per-venue overrides are shared by all routes at the same venue.
    const prior = used.get(route.venue);
    requireShape(prior === undefined || prior === route.customerBps);
    used.set(route.venue, route.customerBps);
    const spread = route.customerBps || basis;
    if (spread) requireShape(exact(spread) + adjustment < limitBps);
    else requireShape(!!config.spot && route.instrument === config.fx);
  }
  requireShape(covered.size === legs.size);
  if (!legs.size) requireShape(!!basis && exact(basis) + adjustment < limitBps);
}

function verifySetup(config: Setup, scope: { party: string; pair: string }) {
  const [base, quote] = scope.pair.split("/");
  const { currency, anchorAsset, subjects } = config;
  requireShape(
    !!base && quote === currency && supportedAssets.has(base) && supportedAssets.has(anchorAsset),
  );
  requireShape(config.spot === (base === anchorAsset ? "" : `${base}/${anchorAsset}`));
  const divide = ["AUD", "GBP", "EUR"].includes(currency);
  const fx = currency === "USD" ? "" : divide ? `${currency}/USD` : `USD/${currency}`;
  requireShape(
    config.fx === fx && config.fxOp === (fx === "" ? "NONE" : divide ? "DIVIDE" : "MULTIPLY"),
  );
  requireShape(config.amountScale === (currency === "JPY" ? 0 : 2));
  requireShape(config.sessions.length <= 128 && config.always === (config.sessions.length === 0));
  requireShape(!fx || !config.always);
  const rate = exact(config.anchorRate);
  requireShape(exact(config.depegLower) <= rate && rate <= exact(config.depegUpper));
  requireShape(subjects.length >= 1 && subjects.length <= 8);
  const names = new Set(subjects.map((item) => item.subject));
  requireShape(names.size === subjects.length && names.has(scope.party));
  for (const item of subjects) verifySubject(item, config);
}

export function selection(input: unknown) {
  requireShape(!!input && typeof input === "object");
  if (Object.hasOwn(input, "setup")) return offeredSetup(input);
  if (Object.keys(input).length === 1) return unconfigured(input);
  if (Object.hasOwn(input, "tiers")) {
    const data = template(input);
    requireShape(data.tiers.length >= 1 && data.tiers.length <= 5);
    let previous = 0n;
    let bps = 0n;
    for (const row of data.tiers) {
      const next = exact(row.through);
      const extra = exact(row.extraBps);
      requireShape(next > previous && extra >= bps && extra < 10000n * 10n ** 18n);
      previous = next;
      bps = extra;
    }
    return data;
  }
  if (Object.hasOwn(input, "multiplier")) return rating(input);
  const row = schedule(input);
  requireShape(row.zone === "UTC" && row.always === (row.sessions.length === 0));
  return row;
}
export type Selection = ReturnType<typeof selection>;
export const detail = object({
  fingerprint,
  current: selection,
  options: list(selection),
});

export function needsDetail(kind: string) {
  return ["QUOTE_TEMPLATE", "RATING", "SCHEDULE", "PAIR_SETUP"].includes(kind);
}

function sameKind(kind: string, item: Selection) {
  if ("setup" in item || !("tiers" in item || "multiplier" in item || "sessions" in item))
    return kind === "PAIR_SETUP";
  if ("tiers" in item) return kind === "QUOTE_TEMPLATE";
  return "multiplier" in item ? kind === "RATING" : kind === "SCHEDULE";
}

export function verifyDetail(
  kind: string,
  value: string,
  options: readonly string[],
  data: ReturnType<typeof detail> | undefined,
  scope: { party: string; pair: string },
) {
  if (data === undefined) return;
  if (kind === "PAIR_SETUP") {
    requireShape(value === "UNCONFIGURED" && !("setup" in data.current));
    requireShape(
      data.options.length > 0 &&
        data.options.length <= 16 &&
        new Set(options).size === options.length,
    );
    const versions = new Set<string>();
    for (const option of data.options) {
      requireShape("setup" in option && option.value !== value);
      verifySetup(option.setup, scope);
      versions.add(option.setup.fiatVersion);
    }
    requireShape(versions.size === 1);
  }
  requireShape(sameKind(kind, data.current) && data.current.value === value);
  requireShape(
    data.options.length === options.length && options.length <= (kind === "SCHEDULE" ? 128 : 32),
  );
  for (const [i, entry] of data.options.entries()) {
    requireShape(sameKind(kind, entry) && id(entry.value) === options[i]);
    if ("tiers" in entry) requireShape(entry.tiers.length <= 4);
  }
}

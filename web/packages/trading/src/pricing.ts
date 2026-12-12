import type { Precision, Quote, QuoteRequest } from "@lpmm/contracts";
import { decimal, units } from "@lpmm/ui/Amount";

export type Side = QuoteRequest["side"];
export type Market = Readonly<{ base: string; counter: string; precision: Precision }>;
export type Levels = Quote["levels"];
export type SourceLevel = Readonly<{ quantity: string; price: string; indicative: string }>;

export function pair(market: Market) {
  return `${market.base}/${market.counter}`;
}

export function quoteSide(value: string): Side {
  if (value !== "BUY" && value !== "SELL") throw new TypeError("方向不合法");
  return value;
}

export function direction(side: Side) {
  return side === "BUY" ? "买入" : "卖出";
}

// Only call after decoding a venue snapshot or a public quote. Editable text
// goes through units() instead so invalid drafts cannot become zero orders.
export function exact(text: string, scale: number) {
  const value = units(text, scale);
  if (value === undefined) throw new TypeError("金额精度不匹配");
  return value;
}

function divide(numerator: bigint, denominator: bigint, side: Side) {
  return (numerator + (side === "BUY" ? denominator - 1n : 0n)) / denominator;
}

// This preview is not a receipt. Round once at the settlement currency's scale.
export function notional(quantity: string, price: string, side: Side, p: Precision) {
  const product = exact(quantity, p.quantity) * exact(price, p.price);
  return decimal(
    divide(product * 10n ** BigInt(p.amount), 10n ** BigInt(p.quantity + p.price), side),
    p.amount,
  );
}

export function levelFor<T extends { quantity: string }>(
  levels: readonly T[],
  quantity: string,
  scale: number,
) {
  const size = units(quantity, scale);
  if (!size) return;
  return levels.find((level) => exact(level.quantity, scale) >= size);
}

export function preview(levels: Levels, quantity: string, side: Side, p: Precision) {
  const level = levelFor(levels, quantity, p.quantity);
  if (!level) return;
  const total = notional(quantity, level.price, side, p);
  if (!units(total, p.amount)) return;
  return { level, total };
}

export function priceSource(
  levels: readonly SourceLevel[],
  quantity: string,
  side: Side,
  p: Precision,
) {
  const selected = levelFor(levels, quantity, p.quantity);
  if (!selected) return;
  const size = exact(quantity, p.quantity);
  let previous = 0n;
  let weighted = 0n;
  for (const row of levels) {
    const cap = exact(row.quantity, p.quantity);
    weighted += ((row === selected ? size : cap) - previous) * exact(row.price, p.price);
    if (row === selected) break;
    previous = cap;
  }
  const cost = divide(weighted, size, side);
  const spread = (exact(selected.indicative, p.price) - cost) * (side === "BUY" ? 1n : -1n);
  return {
    selected,
    cost: decimal(cost, p.price),
    spread: decimal(spread, p.price),
    total: notional(quantity, selected.indicative, side, p),
  };
}

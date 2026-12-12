import type { Problem, Quote } from "@lpmm/contracts";
import { decimal, units } from "@lpmm/ui/Amount";
import { exact, type Market, type Side } from "./pricing";

export type Change = Readonly<{
  targetId: string;
  quoteId: string;
  quantity: string;
  price: string;
  reason: string;
}>;
export type ManualPolicy = Readonly<{
  maxDeviationBps: string;
  derive: (input: Change, signal: AbortSignal) => Promise<Quote | Problem>;
}>;

export function checkChange(
  price: string,
  baseline: string,
  cost: string,
  side: Side,
  market: Market,
  maxDeviationBps: string,
) {
  const scale = market.precision.price;
  const offered = units(price, scale);
  if (!offered) return { issue: "请输入符合价格精度的正数。", difference: "—" };
  const base = exact(baseline, scale);
  const difference = decimal(offered - base, scale);
  const limit = exact(cost, scale);
  if (side === "BUY" ? offered < limit : offered > limit)
    return { issue: "拟改价优于成本，不能生成。", difference };
  const distance = offered > base ? offered - base : base - offered;
  if (distance * 10000n > base * exact(maxDeviationBps, 0))
    return { issue: "偏离超过授权范围。", difference };
  if (!distance) return { issue: "请输入不同于系统单价的新价格。", difference };
  return { issue: undefined, difference };
}

export function validChange(original: Quote, proposed: Change, received: Quote, market: Market) {
  const only = received.levels[0];
  const p = market.precision;
  return (
    received.quoteId !== original.quoteId &&
    received.expiresAt <= original.expiresAt &&
    received.serverTime >= original.serverTime &&
    exact(received.usedQuantity, p.quantity) === 0n &&
    received.levels.length === 1 &&
    !!only &&
    exact(only.quantity, p.quantity) === exact(proposed.quantity, p.quantity) &&
    exact(only.price, p.price) === exact(proposed.price, p.price)
  );
}

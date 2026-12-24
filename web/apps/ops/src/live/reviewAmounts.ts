import { fiat, precision } from "@lpmm/operations/settlement";
import { decimal, units } from "@lpmm/ui/Amount";
import { exact, money } from "./Items";
import type { matchReview } from "./ReviewDetails";

function compact(value: bigint, scale = 18) {
  return decimal(value, scale).replace(/0+$/, "").replace(/\.$/, "");
}

function unknown(reason: string) {
  return {
    conflict: true,
    facts: [
      ["核查提示", `${reason}，仅核实凭据。`],
      ["待核新增成交", "未知"],
      ["新增计价金额（不含费）", "未知"],
      ["新增手续费", "未知"],
    ],
  } as const;
}

// The reader has assembled and verified both streams. Use the same full-order
// comparisons as the detail view, before it groups rows for display.
export function reviewAmounts(report: ReturnType<typeof matchReview>) {
  const { item } = report;
  if (!report.preview || item.page) return unknown("场所明细不完整");
  if (report.missing.length) return unknown("场所漏报已入账成交");
  if (report.differences.length) return unknown("同号成交明细冲突");

  const [base, counter] = item.pair.split("/") as [string, string];
  if (base === counter) return unknown("交易对币种冲突");
  // postSpot validates each unrounded product. A valid-looking sum must not
  // conceal an inexact individual leg. Cash input scales don't apply to crypto.
  const scale = fiat.has(counter) ? precision(counter) : 18;
  let count = 0,
    quantity = 0n,
    amount = 0n;
  let feeExhaustsFill = false;
  const fees = new Map<string, bigint>();
  const assets = new Set<string>();
  for (const { fill } of report.rows) {
    if (fill.feeAsset) assets.add(fill.feeAsset);
    if (fill.comparison !== "NEW") continue;
    const size = exact(fill.quantity, 18);
    const product = size * exact(fill.price, 18);
    if (units(compact(product, 36), scale) === undefined)
      return unknown("逐笔计价金额超出入账精度或范围");
    count++;
    quantity += size;
    amount += product;
    if (fill.feeAsset) {
      const asset = fill.feeAsset;
      const fee = exact(fill.fee, 18);
      if (item.side === "BUY" && asset === base && fee >= size) feeExhaustsFill = true;
      fees.set(asset, (fees.get(asset) ?? 0n) + fee);
    }
  }
  // An ended order holds nothing. Fills reported late come out of its rest.
  const held = exact(item.held, 18);
  if (quantity > (held || exact(item.released, 18)))
    return unknown(held ? "新增数量超过在途数量" : "新增数量超过未成交数量");

  // Assess applies one fee denomination to the whole order. Show separate
  // raw charges when they conflict. The fee plan and caps stay server-side.
  const feeConflict =
    assets.size > 1 ||
    [...assets].some((asset) => asset !== counter && (item.side === "SELL" || asset !== base));
  const note = feeConflict
    ? "手续费币种冲突，仅核实原始回报。"
    : feeExhaustsFill
      ? "单笔手续费不低于买入数量，仅核实原始回报。"
      : count
        ? "仅计新成交，以核查回执为准。"
        : "仅核实状态，无新增成交。";
  const charges = [...fees].map(([asset, fee]) => money(compact(fee), asset));
  return {
    conflict: feeConflict || feeExhaustsFill,
    facts: [
      ["核查提示", note],
      ["待核新增成交", `${count} 笔 · ${money(compact(quantity), base)}`],
      ["新增计价金额（不含费）", money(compact(amount, 36), counter)],
      ["新增手续费", charges.join("、") || "0"],
    ],
  } as const;
}

import type { Selection } from "@lpmm/contracts/policyboard";
import type { useBusinessTime } from "@lpmm/ui/BusinessTime";
export function instant(at: (stamp: string) => string, stamp: string) {
  return stamp ? at(stamp).replace(/ (\S+)$/, `${stamp.slice(23, 26)} $1`) : "暂无记录";
}
export type ReviewFact = [string, string];

export function selectionFacts(
  label: string,
  option: Selection | undefined,
  { at, zone }: ReturnType<typeof useBusinessTime>,
  pair: string,
): ReviewFact[] {
  if (!option) return [];
  if ("multiplier" in option) return [[`${label}预存倍率`, `${option.multiplier} 倍`]];
  if ("tiers" in option)
    return option.tiers.map((tier, index) => [
      `${label}第 ${index + 1} 档`,
      `数量至 ${tier.through} ${pair.split("/")[0]} · 附加 ${tier.extraBps} 基点`,
    ]);
  // Repeated local clock readings in the autumn can denote different instants.
  const offset = new Intl.DateTimeFormat("en-GB", { timeZone: zone, timeZoneName: "longOffset" });
  function boundary(stamp: string) {
    const label = instant(at, stamp);
    if (zone === "UTC") return label;
    const suffix = offset
      .formatToParts(new Date(stamp))
      .filter((part) => part.type === "timeZoneName")
      .map((part) => part.value)
      .join("");
    return `${label} (${suffix})`;
  }
  const hours: ReviewFact[] = [
    [`${label}盘口深度`, `${option.maxLevels} 档`],
    [`${label}开放规则`, option.always ? "全天开放，扣除暂停时段" : "仅在开放时段内交易"],
    [`${label}时段边界`, "含开始时点，不含结束时点。暂停优先。"],
  ];
  for (const [kind, rows] of [
    ["开放", option.sessions],
    ["暂停", option.pauses],
  ] as const) {
    for (const [index, period] of rows.entries()) {
      hours.push([
        `${label}${kind} ${index + 1}`,
        `${boundary(period.start)} 至 ${boundary(period.end)}`,
      ]);
    }
  }
  if (!option.pauses.length) hours.push([`${label}暂停`, "无暂停时段"]);
  return hours;
}

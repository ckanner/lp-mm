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
  if ("setup" in option) return setupFacts(label, option.setup, pair, boundary);
  if (!("sessions" in option)) return [];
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

type Setup = Extract<Selection, { setup: unknown }>["setup"];
const fxAction = { NONE: "无需兑换腿", DIVIDE: "除以汇率", MULTIPLY: "乘以汇率" };
function bps(value: string) {
  return value ? `${value} 基点` : "未单设";
}
function seconds(microseconds: string) {
  const digits = microseconds.padStart(7, "0");
  return `${digits.slice(0, -6)}.${digits.slice(-6)}`.replace(/\.?0+$/, "");
}

// Review and historical snapshots share the same rendering. The latter must
// never depend on the current quote, available choices or the local clock.
function setupFacts(
  label: string,
  setup: Setup,
  pair: string,
  boundary: (stamp: string) => string,
): ReviewFact[] {
  const [base] = pair.split("/");
  const data: ReviewFact[] = [
    [
      `${label}配置影响`,
      `建立客户产品及 ${setup.subjects.length} 个主体的首版策略，法人法币仍关闭`,
    ],
    [
      `${label}法币开关`,
      `${setup.currency} · ${setup.fiatVersion === "0" ? "新建第 1 版并保持关闭" : `保持关闭，版本 ${setup.fiatVersion} 不变`}`,
    ],
    [`${label}批准截止`, `${boundary(setup.until)}（不含）`],
    [`${label}计价方向`, `每 1 ${base} 以 ${setup.currency} 计价`],
    [
      `${label}精度`,
      `数量 ${setup.quantityScale} 位 · 价格 ${setup.priceScale} 位 · 金额 ${setup.amountScale} 位`,
    ],
    [`${label}现货腿`, setup.spot || "无需现货腿"],
    [`${label}兑换腿`, setup.fx ? `${setup.fx} · ${fxAction[setup.fxOp]}` : fxAction.NONE],
    [
      `${label}锚定条款`,
      `${setup.anchorAsset} · 锚定汇率 ${setup.anchorRate} · 脱锚下界 ${setup.depegLower} · 上界 ${setup.depegUpper}`,
    ],
    [`${label}持有上限`, `${setup.holdingLimit} ${setup.anchorAsset}`],
    [`${label}产品时段`, setup.always ? "全天" : "仅限以下时段，含开始时点，不含结束时点"],
  ];
  for (const [index, window] of setup.sessions.entries()) {
    data.push([
      `${label}时段 ${index + 1}`,
      `${boundary(window.start)} 至 ${boundary(window.end)}`,
    ]);
  }
  data.push([`${label}点差顺序`, "客户场所优先，其次为币对和基准点差，再按数量档加点"]);
  for (const [index, item] of setup.subjects.entries()) {
    const key = `${label}主体 ${index + 1}`;
    data.push(
      [key, item.subject],
      [
        `${key} · 点差`,
        `币对 ${bps(item.pairBps)} · 基准 ${bps(item.globalBps)} · 改价偏离上限 ${bps(item.manualBps)}`,
      ],
      [`${key} · 方向限额`, `多头 ${item.longUsd} USD · 空头 ${item.shortUsd} USD`],
      [
        `${key} · 报价与交收`,
        `报价 ${item.ttlMs} 毫秒 · ${item.singleUse ? "仅可成交一次" : "允许分次成交"} · 交收时限 ${seconds(item.settleWithinUs)} 秒`,
      ],
    );
    for (const [i, route] of item.routes.entries()) {
      data.push([
        `${key} · 路线 ${i + 1}`,
        `${route.instrument} · ${route.venue} · 账户 ${route.account} · 客户场所点差 ${bps(route.customerBps)}`,
      ]);
    }
    for (const [i, t] of item.tiers.entries()) {
      data.push([
        `${key} · 第 ${i + 1} 档`,
        `数量至 ${t.through} ${base} · 附加 ${t.extraBps} 基点`,
      ]);
    }
  }
  return data;
}

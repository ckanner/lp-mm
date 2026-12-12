import { type Section, sections } from "@lpmm/operations/configuration";
import type { Access } from "@lpmm/session/identity";
import type { Pointer } from "@lpmm/session/pending";
import type { Context } from "./Remote";
import { keyOf } from "./registry";
import { authorized, type Command, managed } from "./transactions";

export const tools = {
  catalogue: "配置目录",
  dictionaries: "基础字典",
  externals: "外部账户",
  accounts: "账本账户",
  recipients: "收款白名单",
  health: "系统健康",
  staff: "内部用户和角色",
  actions: "操作记录",
  changes: "配置变更记录",
  users: "客户用户",
  capacity: "交易能力",
  settlement: "履约核销",
  watch: "风险监控",
  trace: "订单穿透",
  review: "外单核查",
  cash: "资金登记与冲正",
  differences: "对账差异",
};
export type Tool = keyof typeof tools;
export type Place =
  | { section: Section; tool: "catalogue" }
  | { section?: Section; tool: Exclude<Tool, "catalogue"> };
export type Desk = Context & { target: string; open: (tool: Tool, target?: string) => void };
export type View = { place: Place; target: string };
export function menu(access: Access) {
  const routes: Place[] = [];
  if (access.profile.role !== "operator" && access.profile.role !== "ops-reader") return routes;
  if (authorized(access, "CONFIG_READ"))
    for (const section of Object.keys(sections) as Section[])
      if (section !== "positions" || authorized(access, "RISK_READ"))
        routes.push({ section, tool: "catalogue" });
  if (managed(access).length) routes.push({ section: "parties", tool: "users" });
  if (authorized(access, "SETTLEMENT_READ"))
    routes.push(
      { section: "parties", tool: "capacity" },
      { section: "parties", tool: "settlement" },
    );
  if (authorized(access, "RISK_READ"))
    routes.push({ section: "risk", tool: "watch" }, { section: "positions", tool: "trace" });
  if (authorized(access, "EXTERNAL_READ")) routes.push({ section: "positions", tool: "review" });
  if (authorized(access, "CASH_READ")) routes.push({ section: "positions", tool: "cash" });
  if (authorized(access, "RECON_READ")) routes.push({ section: "positions", tool: "differences" });
  if (authorized(access, "STAFF_READ")) routes.push({ tool: "staff" });
  if (authorized(access, "AUDIT_READ")) routes.push({ tool: "actions" }, { tool: "changes" });
  if (authorized(access, "HEALTH_READ")) routes.push({ tool: "health" });
  if (authorized(access, "REGISTRY_READ"))
    routes.push({ tool: "dictionaries" }, { tool: "externals" }, { tool: "accounts" });
  if (authorized(access, "BENEFICIARY_READ")) routes.push({ tool: "recipients" });
  return routes;
}
export const groups = {
  funds: "资金运营",
  checks: "配置体检",
  registry: "字典和账户",
  rules: "规则和开关",
  reconciliation: "对账",
  trading: "交易运营",
  system: "系统",
} as const;
export function pageId(place: Place) {
  return place.tool === "catalogue" ? place.section : place.tool;
}
type PageId = ReturnType<typeof pageId>;
type Info = { group: keyof typeof groups; label: string; guide: string };
// Display groups never replace the server catalogue section or a pending command key.
export const pages: Record<PageId, Info> = {
  recipients: {
    group: "registry",
    label: tools.recipients,
    guide: "只登记已通过独立渠道核实的收款方。变更目标时请先新增，核实后再停用旧记录。",
  },
  dictionaries: {
    group: "registry",
    label: tools.dictionaries,
    guide: "编码登记后固定。显示名可修改，已被引用的编码不能停用。",
  },
  externals: {
    group: "registry",
    label: tools.externals,
    guide: "每家场所仅设一个接单账户。新登记时自动绑定账本账户，这里不保管场所密钥。",
  },
  accounts: {
    group: "registry",
    label: tools.accounts,
    guide: "场所、银行和经纪商账户按外部账户自动生成。客户开户自动建立往来户，此处可按需补建。",
  },
  health: {
    group: "system",
    label: tools.health,
    guide: "手动检测各项服务。快照不会自动刷新，状态未知时请核实连接。",
  },
  staff: {
    group: "system",
    label: tools.staff,
    guide: "核对内部人员和登录状态。变更角色前，请先确认站点与岗位。",
  },
  actions: {
    group: "system",
    label: tools.actions,
    guide: "按经办人、操作类型和时间查询记录，展开核对来源地址和处理结果。",
  },
  changes: {
    group: "system",
    label: tools.changes,
    guide: "按资源编号和经办人追溯已生效的配置修改，核对原值、新值和原因。",
  },
  parties: {
    group: "rules",
    label: sections.parties,
    guide: "核对客户的授信、预存与评级，按当前策略版本复核调整。",
  },
  settings: {
    group: "rules",
    label: sections.settings,
    guide: "核对场所通道和全局限额。停用通道后仍要查清未决订单。",
  },
  prices: { group: "rules", label: sections.prices, guide: "选择币对，复核点差与获批的报价模板。" },
  risk: {
    group: "rules",
    label: sections.risk,
    guide: "核对标的的多空限额和数量阈值，再查看实时风险。",
  },
  pairs: {
    group: "rules",
    label: sections.pairs,
    guide: "按客户与币对核对当前交易开关和授权范围。",
  },
  positions: {
    group: "trading",
    label: sections.positions,
    guide: "查看标的净持仓，按订单和外单编号核查来源。",
  },
  users: {
    group: "trading",
    label: tools.users,
    guide: "选择获授权的客户机构，核对已绑定的人员和使用权限。",
  },
  capacity: {
    group: "trading",
    label: tools.capacity,
    guide: "按机构编号查询当前可用额度、风控占用和预存情况。",
  },
  settlement: {
    group: "funds",
    label: tools.settlement,
    guide: "查询履约单，先核对双边义务和凭证，再分配已登记的款项。",
  },
  watch: {
    group: "trading",
    label: tools.watch,
    guide: "先看数据时点与告警，按关联编号追溯实际敞口。",
  },
  trace: {
    group: "trading",
    label: tools.trace,
    guide: "输入完整编号，沿订单查看对冲腿、成交与记账凭证。",
  },
  review: {
    group: "trading",
    label: tools.review,
    guide: "先核实场所凭据和未决余量，再按原外单版本提交核查。",
  },
  cash: {
    group: "funds",
    label: tools.cash,
    guide: "核对外部流水和原始凭据。错账须引用原凭证冲正。",
  },
  differences: {
    group: "reconciliation",
    label: tools.differences,
    guide: "按批次核对证据和差异，追加处理依据，保留原差额。",
  },
};
export function navigation(routes: Place[]) {
  return (Object.keys(groups) as (keyof typeof groups)[]).flatMap((group) => {
    const items = routes.filter((place) => pages[pageId(place)].group === group);
    return items.length ? [{ label: groups[group], items }] : [];
  });
}
// Resolve again against the active lease. A link may outlive a permission change.
export function openTool(
  routes: Place[],
  visit: (place: Place, target?: string) => void,
): Desk["open"] {
  return (tool, target) => {
    const next = routes.find((entry) => entry.tool === tool);
    if (next) visit(next, target);
  };
}
export function destination(routes: Place[], pointer: Pointer, command?: Command) {
  const page = pointer.page;
  const place = routes.find((item) => pageId(item) === page);
  if (!place) return;
  let target = "";
  if (command?.kind === "recipient") target = command.input.id;
  if (command?.kind === "registry") target = keyOf(command);
  if (command?.kind === "staff") target = command.input.principal;
  if (command?.kind === "user") target = command.input.party;
  if (command?.kind === "allocate") target = command.input.obligationId;
  if (command?.kind === "review") target = command.externalId;
  if (command?.kind === "follow") target = command.batch;
  if (command?.kind === "record") target = command.input.eventId;
  return { place, target };
}

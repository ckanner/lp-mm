import { type Section, sections } from "@lpmm/operations/configuration";
import type { Access } from "@lpmm/session/identity";
import type { Pointer } from "@lpmm/session/pending";
import { bookAccess } from "./books";
import type { Pin } from "./Items";
import { movementAccess, type Payment } from "./movements";
import { policyAccess } from "./policy";
import type { Context } from "./Remote";
import { boardAccess } from "./reconChecks";
import { keyOf, whole } from "./registry";
import type { Target } from "./ruleTargets";
import { authorized, type Command, managed } from "./transactions";
import { readsCustomers, walletCommand, walletTarget } from "./walletWrites";

export const tools = {
  reconboard: "分层对账",
  journals: "流水与追踪",
  balances: "余额与待结算",
  rules: "开关和参数",
  activePairs: "在用币对",
  venues: "场所状态",
  checkup: "体检结果",
  guides: "配置向导",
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
  movements: "资金业务登记",
  differences: "对账差异",
  walletCustomers: "钱包客户",
  walletRecoveries: "恢复申请",
};
export type Tool = keyof typeof tools;
export type Place =
  | { section: Section; tool: "catalogue" }
  | { section?: Section; tool: Exclude<Tool, "catalogue"> };
export const ruleSections = {
  settings: "全局与业务开关",
  parties: "客户限额与评级",
  prices: "价格与档位",
  pairs: "客户币对",
  risk: "敞口和止损",
  venues: "场所与时段",
};
export type Origin = {
  previous?: Origin | undefined;
  traceKind?: "FX";
  venueRef?: {
    externalId: string;
    venue: string;
    kind: string;
    account: string;
    version: string;
    asOf: string;
  };
  scope?: Target;
  ruleSection?: keyof typeof ruleSections | undefined;
  via:
    | "capacity"
    | "movements"
    | "checkup"
    | "guides"
    | "rules"
    | "activePairs"
    | "venues"
    | "balances"
    | "journals"
    | "reconboard";
  settlement?: { party: string; currency: string; amount: string };
  ledger?:
    | { ledgerKey: string; currency: string }
    | { party: string; currency: string }
    | { referenceType: "HEDGE" | "ORDER" | "JOURNAL"; reference: string };
  label: string;
  returnTarget: string;
  party?: string | undefined;
};
export type View = {
  fromRisk?: boolean;
  pin?: Pin | undefined;
  payment?: Payment | undefined;
  place: Place;
  target: string;
  origin?: Origin | undefined;
};
export type Desk = Context &
  Pick<View, "target" | "origin" | "payment" | "pin" | "fromRisk"> & {
    open: (page: PageId, target?: string, origin?: Origin) => void;
  };
export function checkupAccess(access: Access) {
  return (
    (access.profile.role === "operator" || access.profile.role === "ops-reader") &&
    whole(access) &&
    ["CHECKS_READ", "CONFIG_READ", "REGISTRY_READ", "BENEFICIARY_READ"].every((grant) =>
      authorized(access, grant),
    )
  );
}
export function menu(access: Access) {
  const routes: Place[] = [];
  if (access.profile.role !== "operator" && access.profile.role !== "ops-reader") return routes;
  if (authorized(access, "CONFIG_READ"))
    for (const section of Object.keys(sections) as Section[])
      if (section !== "positions" || authorized(access, "RISK_READ"))
        routes.push({ section, tool: "catalogue" });
  if (policyAccess(access)) {
    routes.push({ tool: "rules" });
    if (authorized(access, "REGISTRY_READ"))
      routes.push({ tool: "activePairs" }, { tool: "venues" });
  }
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
  if (movementAccess(access)) routes.push({ tool: "movements" });
  if (authorized(access, "RECON_READ")) routes.push({ section: "positions", tool: "differences" });
  if (boardAccess(access)) routes.push({ tool: "reconboard" });
  if (authorized(access, "STAFF_READ")) routes.push({ tool: "staff" });
  if (authorized(access, "AUDIT_READ")) routes.push({ tool: "actions" }, { tool: "changes" });
  if (checkupAccess(access)) routes.push({ tool: "checkup" }, { tool: "guides" });
  if (bookAccess(access, "JOURNAL_READ")) routes.push({ tool: "journals" });
  if (bookAccess(access, "BALANCE_READ")) routes.push({ tool: "balances" });
  if (authorized(access, "HEALTH_READ")) routes.push({ tool: "health" });
  if (authorized(access, "REGISTRY_READ"))
    routes.push({ tool: "dictionaries" }, { tool: "externals" }, { tool: "accounts" });
  if (authorized(access, "BENEFICIARY_READ")) routes.push({ tool: "recipients" });
  if (readsCustomers(access))
    routes.push({ tool: "walletCustomers" }, { tool: "walletRecoveries" });
  return routes;
}
export const groups = {
  funds: "资金运营",
  checks: "配置体检",
  registry: "字典和账户",
  rules: "规则和开关",
  reconciliation: "对账",
  trading: "交易运营",
  wallet: "钱包合规",
  system: "系统",
} as const;
export function pageId(place: Place) {
  return place.tool === "catalogue" ? place.section : place.tool;
}
type PageId = ReturnType<typeof pageId>;
type Info = { group: keyof typeof groups; label: string; guide: string };
// Display groups never replace the server catalogue section or a pending command key.
export const pages: Record<PageId, Info> = {
  reconboard: {
    group: "reconciliation",
    label: tools.reconboard,
    guide:
      "对账只读，刷新不会改账。差异查清后请到资金运营补登记或冲正。核实只追加处理记录，保留原始差额。",
  },
  journals: {
    group: "funds",
    label: tools.journals,
    guide: "按记账动作追溯原订单、申请和关联凭证。核对每种币的借贷合计，错账须引用原动作冲正。",
  },
  balances: {
    group: "funds",
    label: tools.balances,
    guide: "账面余额按币种分列。资产为正，负债和权益为负。不同币种不合计。",
  },
  rules: {
    group: "rules",
    label: tools.rules,
    guide: "按配置版本复核开关和参数。资金敏感项须由获授权的交易台负责人修改，保存时再次核对版本。",
  },
  activePairs: {
    group: "rules",
    label: tools.activePairs,
    guide: "按客户和主体查启用的币对。有效报价可能仍有未用余量，当前受阻时也要核实原承诺。",
  },
  venues: {
    group: "rules",
    label: tools.venues,
    guide: "核对接单账户最近行情及正常记录。启用状态不代表当前可接单。",
  },
  checkup: {
    group: "checks",
    label: tools.checkup,
    guide: "红项可能阻断报价、对冲或记账。黄项需要留意，红项清零后仍须人工核对开通条件。",
  },
  guides: {
    group: "checks",
    label: tools.guides,
    guide: "选择要新增的业务，按顺序核对。向导只提供导航，不会代填或启用开关。",
  },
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
    guide:
      "场所、银行和经纪商账本随外部账户建立。客户开户时创建往来户，可在此补建。预存户按开户获准币种建立，本页只供查看。",
  },
  health: {
    group: "system",
    label: tools.health,
    guide:
      "点击「重新检测」更新快照。行情和交易接口分别检测。定时对账在线仅表示任务已运行，账实是否相符请查看对账结果。",
  },
  staff: {
    group: "system",
    label: tools.staff,
    guide: "核对内部人员和登录状态。变更角色前，请先确认站点与岗位。",
  },
  actions: {
    group: "system",
    label: tools.actions,
    guide: "按经办人、操作类型和时间查询记录，展开核对当时的处理结果。",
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
  movements: {
    group: "funds",
    label: tools.movements,
    guide: "核对客户往来、自有资金与外部流水。先预览分录及影响，再确认登记。",
  },
  cash: {
    group: "funds",
    label: tools.cash,
    guide: "本页查历史收付与冲正。新业务请在资金业务登记中核对，错账须引用原凭证。",
  },
  walletCustomers: {
    group: "wallet",
    label: tools.walletCustomers,
    guide: "按审核状态查找钱包客户，核对资料和附件后作出决定。资料默认打码，查看原文会留下记录。",
  },
  walletRecoveries: {
    group: "wallet",
    label: tools.walletRecoveries,
    guide: "客户丢失身份验证器或资金密码时，在此比对证件。需要两位合规人员先后同意。",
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
  visit: (place: Place, target?: string, origin?: Origin) => void,
): Desk["open"] {
  return (tool, target, origin) => {
    const next = routes.find((entry) => pageId(entry) === tool);
    if (next && origin) visit(next, target, origin);
    else if (next) visit(next, target);
  };
}
export function destination(
  routes: Place[],
  pointer: Pointer,
  command?: Command,
  resource = "",
  pin?: Pin,
) {
  const page =
    pointer.page === "cash-reversal"
      ? "cash"
      : pointer.page === "payee"
        ? "movements"
        : pointer.page;
  const place = routes.find((item) => pageId(item) === page);
  if (!place) return;
  let target = resource;
  if (command?.kind === "rule" || command?.kind === "resume" || command?.kind === "restore")
    target = command.row.resourceId;
  if (command?.kind === "observe" || command?.kind === "explain") target = command.page.batch;
  if (command?.kind === "correct") target = command.row.id;
  if (command?.kind === "reverse") target = command.sourceId;
  if (command?.kind === "export") target = command.filter.tab ?? "";
  if (command?.kind === "recipient") target = command.input.id;
  if (command?.kind === "registry") target = keyOf(command);
  if (command?.kind === "staff") target = command.input.principal;
  if (command?.kind === "change") target = command.input.resourceId;
  // A lookup identifies a principal only. An institution is known only on a direct command.
  if (page === "users") {
    target = "";
    if (command?.kind === "user") {
      target = command.input.party;
      pin ??= { id: command.input.principal, version: command.input.expectedVersion };
    }
  }
  if (command?.kind === "allocate") target = command.input.obligationId;
  if (command?.kind === "review") target = command.externalId;
  if (command?.kind === "follow") target = command.input.findingId;
  if (walletCommand(command)) target = walletTarget(command);
  if (command?.kind === "move") target = command.payment.request.operationId;
  return { place, target, pin };
}

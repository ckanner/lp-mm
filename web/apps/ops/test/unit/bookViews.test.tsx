import { webcrypto } from "node:crypto";
import { pending } from "@lpmm/session/pending";
import { fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import {
  cash,
  context,
  corrected,
  exported,
  grants,
  operationId,
  proof,
  reason,
  reversal,
} from "../../../../test/bookExamples";
import data from "../../../../test/fixtures/books.json";
import old from "../../../../test/fixtures/operations.json";
import { destination, menu } from "../../src/live/navigation";
import Operations from "../../src/live/Operations";
import { operator, reply } from "../operator";

afterEach(() => {
  sessionStorage.clear();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});
const button = (name: string | RegExp) => screen.getByRole("button", { name });
const click = (name: string | RegExp) => fireEvent.click(button(name));
const set = (name: string, value: string) =>
  fireEvent.change(screen.getByLabelText(name), { target: { value } });
const open = async (name: string | RegExp) =>
  fireEvent.click(await screen.findByRole("button", { name }));
function client(exclude: string[] = [], reader = false) {
  const access = operator({
    organization: "issuer",
    grants: [...grants, "OPS_CONTEXT"].filter((g) => !exclude.includes(g)),
    role: reader ? "ops-reader" : "operator",
  });
  const calls = access.request.mock.calls;
  const search = (path: string) =>
    calls.filter(([p]) => p === path).map(([, q]) => Object.fromEntries(q?.query ?? []));
  const writes = () => calls.flatMap(([p, q]) => (q?.body ? [[p, JSON.parse(q.body)]] : []));
  return { access, search, writes };
}
const fallback = (path: string) =>
  path === "/context"
    ? reply(context)
    : path === "/cash-events"
      ? reply({ ...old.cashPage, sources: [], journal: [] })
      : reply({}, 404);
const first = { ...data.journals, items: [data.journal] };
test("流水筛选与早截页只在同一快照上运行，逐币核对触发单但不分摊外单", async () => {
  const { access, search } = client(["CASH_READ"]);
  let scope = "first";
  access.request.mockImplementation(async (path, req) => {
    if (path === "/journals/J-5") return reply(data.journal);
    if (path !== "/journals") return fallback(path);
    if (req?.query?.has("cursor"))
      return reply({
        ...first,
        asOf: scope === "first" ? data.cashJournal.at : first.asOf,
        items: [],
      });
    if (req?.query?.has("reference")) return reply({ ...first, items: [] });
    return reply({ ...first, nextCursor: "tk:p1" });
  });
  render(<Operations access={access} />);
  await open("下一页");
  await screen.findByText(/未取得可核实/);
  expect(search("/journals")).toEqual([{ limit: "200" }, { limit: "200", cursor: "tk:p1" }]);
  scope = "next";
  click("重读首页");
  await open("下一页");
  await screen.findByText(/暂无记账动作/);
  click("上一页");
  await open(/J-5/);
  await screen.findByText(/BTC 合计 0.*USDT 合计 0/);
  expect(screen.getByText(/不能据此将场所成交分摊/)).toBeVisible();
  expect(screen.getByText(/场所成交.*F-1/)).toBeVisible();
  click(/J-5/);
  expect(screen.queryByText(/BTC 合计/)).not.toBeInTheDocument();
  click(/J-5/);
  await open(/触发持仓变动的订单.*O1/);
  await screen.findByText(/暂无记账动作/);
  expect(search("/journals").at(-1)).toEqual({
    limit: "200",
    referenceType: "ORDER",
    reference: "O1",
    party: "client",
  });
  click("清除条件");
  await screen.findByText("J-5");
  set("动作类型", "VENUE_FILL");
  expect(screen.getByText(/条件已修改/)).toBeVisible();
  set("追踪方式", "CLIENT_ORDER");
  set("追踪编号", "client-order");
  expect(button("查询首页")).toBeDisabled();
  const form = button("查询首页").closest("form");
  if (!form) throw Error("缺少查询表单");
  fireEvent.submit(form);
  expect(screen.getByText(/按客户原始订单号追踪/)).toBeVisible();
  set("客户机构", "client");
  set("开始时间（含）", "2026-12-12T02:30");
  click("查询首页");
  await screen.findByText(/暂无记账动作/);
  expect(search("/journals").at(-1)).toEqual({
    limit: "200",
    kind: "VENUE_FILL",
    referenceType: "CLIENT_ORDER",
    reference: "client-order",
    party: "client",
    from: "2026-12-11T18:30:00.000Z",
  });
});

test("明细对照动作编号、时点、版本及每条原始分录，不能把同额不同户当成同一笔", async () => {
  const { access } = client();
  const entries = cash.entries.map((e) => ({ ...e, ledgerKey: "another" }));
  const alternative = {
    ...cash,
    kind: "LEGACY_DIRECT",
    reversible: false,
    blockedReason: "RESERVED",
  };
  const replies = [
    { ...cash, id: "J-CASH-19" },
    { ...cash, at: data.journal.at },
    { ...cash, kind: "DELIVERY" },
    corrected,
    { ...cash, entries },
    { ...cash, entries: [...entries, ...entries] },
    cash,
  ];
  access.request.mockImplementation(async (path) => {
    if (path === "/journals")
      return reply({ ...data.journals, items: [cash, { ...alternative, id: "J-CASH-1" }] });
    if (path === `/journals/${cash.id}`) return reply(replies.shift());
    return fallback(path);
  });
  render(<Operations access={access} />);
  await open("流水与追踪");
  await open(/J-CASH-6/);
  expect(screen.getByText("LEGACY_DIRECT")).toBeVisible();
  for (let i = 0; i < 6; i++) {
    await screen.findByText(/未取得可核实/);
    expect(screen.queryByLabelText("更正凭据编号")).not.toBeInTheDocument();
    click("重新查询");
  }
  await screen.findByLabelText("更正凭据编号");
});
test("复核原动作展示每一条借贷，独立更正依据变化清除说明，成功回到冲正链", async () => {
  const { access, search, writes } = client();
  const after = {
    ...corrected,
    links: [...corrected.links, { type: "JOURNAL", reference: "J-CASH-8", party: "" }],
  };
  let row: typeof cash = cash;
  access.request.mockImplementation(async (path, req) => {
    if (path === "/journals") return reply({ ...data.journals, items: [row] });
    if (path === `/journals/${cash.id}`) return reply(row);
    if (path === "/reversals") {
      const { operationId } = JSON.parse(req?.body ?? "{}");
      row = after;
      return reply({
        ...reversal,
        operationId,
        journal: { ...reversal.journal, operationId },
        audit: { ...reversal.audit, operationId },
      });
    }
    return fallback(path);
  });
  render(<Operations access={access} />);
  await open("流水与追踪");
  await open(/J-CASH-6/);
  await screen.findByLabelText("更正凭据编号");
  set("操作原因", "原输入");
  expect(button("复核原动作冲正")).toBeDisabled();
  set("更正凭据编号", proof);
  expect(screen.getByLabelText("操作原因")).toHaveValue("");
  set("操作原因", reason);
  click("复核原动作冲正");
  expect(screen.getAllByText(/借.*cash/)).toHaveLength(2);
  expect(screen.getAllByText(/贷.*deposit/)).toHaveLength(2);
  expect(writes()).toEqual([]);
  click("确认原动作冲正");
  await screen.findByText(/已核实操作回执/);
  expect(writes()).toEqual([
    [
      "/reversals",
      { proof, reason, operationId: expect.any(String), expectedVersion: "1", journalId: cash.id },
    ],
  ]);
  await screen.findByRole("button", { name: /J-CASH-6.*已冲正/ });
  expect(search("/journals").at(-1)).toEqual({
    referenceType: "JOURNAL",
    reference: cash.id,
    limit: "200",
  });
  await open(/J-CASH-6/);
  await screen.findByText("原动作已冲正");
  expect(screen.getAllByRole("button", { name: /动作编号.*J-CASH-8/ })).toHaveLength(1);
  expect(screen.queryByLabelText("更正凭据编号")).not.toBeInTheDocument();
  row = corrected;
  click(/J-CASH-6/);
  click(/J-CASH-6/);
  await screen.findByText(/未取得可核实/);
  expect(screen.queryByRole("button", { name: /动作编号.*J-CASH-8/ })).toBeNull();
  click("查询首页");
  await open(/J-CASH-6/);
  await screen.findByRole("button", { name: /动作编号.*J-CASH-8/ });
});
test("缺单独账户授权不可写，内部只读不出现冲正和导出", async () => {
  for (const reader of [false, true]) {
    const { access, writes } = client(["REGISTRY_READ"], reader);
    const row = reader ? { ...cash, reversible: false, blockedReason: "FORBIDDEN" } : cash;
    access.request.mockImplementation(async (path) => {
      if (path === "/journals") return reply({ ...data.journals, items: [row] });
      if (path === `/journals/${cash.id}`) return reply(row);
      if (path === "/balances") return reply({ ...data.balances, items: [] });
      return fallback(path);
    });
    const view = render(<Operations access={access} />);
    await open("流水与追踪");
    await open(/J-CASH-6/);
    await screen.findByText(reader ? "缺少冲正授权" : "缺少账户或冲正授权");
    expect(screen.queryByLabelText("更正凭据编号")).not.toBeInTheDocument();
    click("余额与待结算");
    await screen.findByText(/暂无账户余额/);
    expect(screen.queryByRole("button", { name: "导出 CSV" }) !== null).toBe(!reader);
    expect(writes()).toEqual([]);
    view.unmount();
  }
});
test("余额按账户和币种查原分录并可返回，待结试算不改变占用，未知不显示为零", async () => {
  const { access, search } = client(["CASH_READ"]);
  const one = {
    ...data.balances,
    items: data.balances.items.filter((row) => row.ledgerKey === "cash"),
  };
  const base = data.settlementPartial.items.at(-1);
  const hidden = {
    ...base,
    party: "other",
    amount: "0",
    used: null,
    limit: null,
    limitAsset: "",
    shadowState: "UNAVAILABLE",
    shadowRelease: null,
    openIn: "0",
    oldestAt: null,
    ageDays: null,
    utilizationPct: null,
  };
  const settlement = {
    ...data.settlementPartial,
    items: [
      ...data.settlementPartial.items,
      hidden,
      {
        ...base,
        party: "reversed",
        limit: "0.00",
        utilizationPct: null,
        shadowState: "UNALLOCATED",
        shadowRelease: null,
        unallocated: "-1",
      },
    ],
  };
  access.request.mockImplementation(async (path, req) => {
    if (path === "/journals") return reply({ ...data.journals, items: [] });
    if (path !== "/balances") return fallback(path);
    switch (req?.query?.get("tab")) {
      case "fees":
        return reply({ ...data.fees, items: [{ ...data.fees.items[0], venue: "" }] });
      case "settlement":
        return reply(settlement);
      default:
        return reply(one);
    }
  });
  render(<Operations access={access} />);
  await open("余额与待结算");
  await open("查看账户流水");
  await screen.findByText(/暂无记账动作/);
  expect(search("/journals").at(-1)).toEqual({ ledgerKey: "cash", currency: "USD", limit: "200" });
  click("返回余额与待结算");
  await screen.findByText("cash");
  set("账户类别", "BANK");
  click("查询首页");
  await screen.findByText("cash");
  expect(search("/balances").at(-1)).toEqual({ tab: "balances", category: "BANK", limit: "200" });
  click("清除条件");
  await screen.findByText("cash");
  click("待结算");
  await screen.findByText(/单侧释放试算.*不会改变正式占用/);
  expect(screen.getAllByText("3503.5 / 200000 USD")).toHaveLength(2);
  expect(screen.getByText("未知 / 未知")).toBeVisible();
  expect(screen.getByText("无未清成交")).toBeVisible();
  expect(screen.getByText(/暂停单侧试算，请核对履约状态与授信依据/)).toBeVisible();
  expect(screen.getByText("无可用额度")).toBeVisible();
  expect(screen.getByText("未知")).toBeVisible();
  expect(screen.getByText(/有未分配的收付款/)).toBeVisible();
  expect(screen.queryByText("已收未分配")).toBeNull();
  set("客户机构", "client");
  set("场所", "fx");
  expect(button("查询首页")).toBeDisabled();
  click("手续费");
  await screen.findByText("场所未区分");
  expect(screen.getByText(/0\.008 USDT/)).toBeVisible();
});
test("导出二次确认按已选页签，成功或下载失败均释放临时文件", async () => {
  vi.stubGlobal("crypto", webcrypto);
  const create = vi.fn(() => "blob:file"),
    revoke = vi.fn();
  vi.stubGlobal(
    "URL",
    class extends URL {
      static override createObjectURL = create;
      static override revokeObjectURL = revoke;
    },
  );
  const trigger = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => {});
  const { access, writes } = client(["JOURNAL_READ", "CASH_READ"]);
  access.request.mockImplementation(async (path, req) => {
    if (path === "/balances")
      return reply(req?.query?.get("tab") === "fees" ? data.fees : data.balances);
    if (path === "/balances/export")
      return reply(exported("fees", JSON.parse(req?.body ?? "{}").operationId));
    return fallback(path);
  });
  render(<Operations access={access} />);
  await screen.findByText("cash");
  expect(screen.queryByRole("button", { name: "查看账户流水" })).not.toBeInTheDocument();
  click("手续费");
  await screen.findByText("alpha");
  set("场所", "alpha");
  click("查询首页");
  await open("导出 CSV");
  click("取消导出");
  click("导出 CSV");
  const title = screen.getByText("导出完整筛选结果");
  if (!title.parentElement) throw Error("未显示确认清单");
  expect(within(title.parentElement).getByText("alpha")).toBeVisible();
  expect(writes()).toEqual([]);
  click("确认导出");
  await screen.findByText(/已核实导出记录并发起下载/);
  expect(writes()).toEqual([
    [
      "/balances/export",
      {
        tab: "fees",
        operationId: expect.any(String),
        snapshot: data.fees.snapshot,
        venue: "alpha",
      },
    ],
  ]);
  expect(trigger.mock.instances[0]).toHaveProperty("download", "lp-mm-fees.csv");
  expect(revoke).toHaveBeenCalledWith("blob:file");
  expect(button("手续费")).toHaveAttribute("aria-pressed", "true");
  trigger.mockImplementationOnce(() => {
    throw Error("禁止下载");
  });
  await open("导出 CSV");
  click("确认导出");
  await screen.findByText(/未能启动下载/);
  expect(create).toHaveBeenCalledTimes(2);
  expect(revoke).toHaveBeenCalledTimes(2);
  expect(sessionStorage.length).toBe(0);
});
test("导出待证时不可发起新申请，原号查询只恢复页签，不补送切片或文件", async () => {
  const { access, writes } = client(["JOURNAL_READ", "CASH_READ"]);
  pending(access.profile, "operations").reserve(operationId, "balances");
  access.request.mockImplementation(async (path, req) => {
    if (path === `/operations/${operationId}`)
      return reply(exported("settlement", operationId).receipt);
    if (path === "/balances")
      return reply(req?.query?.get("tab") === "settlement" ? data.settlement : data.balances);
    return fallback(path);
  });
  render(<Operations access={access} />);
  await open("余额与待结算");
  await screen.findByText(/不可导出/);
  click("查询原操作");
  await screen.findByText(/原申请只有首次响应提供文件/);
  expect(button("待结算")).toHaveAttribute("aria-pressed", "true");
  await screen.findByRole("button", { name: "导出 CSV" });
  expect(writes()).toEqual([]);
  expect(
    destination(
      menu(access),
      { operationId, page: "balances" },
      { kind: "export", filter: {}, snapshot: "", zone: "", asOf: "" },
    )?.target,
  ).toBe("");
});

test("旧版流水游标冲突后重读保留客户筛选，拒绝重叠的凭证，重新建立时点", async () => {
  const { access, search, writes } = client(["CASH_READ"], true);
  const recent = { ...first, asOf: "2026-12-13T00:00:00.000Z" };
  let phase = 0;
  access.request.mockImplementation(async (path, req) => {
    if (path !== "/journals") return fallback(path);
    if (!req?.query?.has("party")) return reply(first);
    if (!req.query.has("cursor"))
      return reply({ ...(phase ? recent : first), nextCursor: phase ? "fresh" : "legacy" });
    if (++phase === 1) return reply({ code: "VERSION_CONFLICT", requestId: "r1" }, 409);
    if (phase === 2) return reply(recent);
    return reply({ ...recent, items: [] });
  });
  render(<Operations access={access} />);
  await screen.findByText("J-5");
  set("客户机构", "client");
  click("查询首页");
  await open("下一页");
  await screen.findByText(/流水.*首页/);
  expect(screen.queryByText("J-5")).toBeNull();
  click("重读首页");
  await open("下一页");
  await screen.findByText(/未取得可核实/);
  expect(screen.queryByText("J-5")).toBeNull();
  click("重读首页");
  await open("下一页");
  await screen.findByText(/暂无记账动作/);
  const page = { limit: "200", party: "client" };
  expect(search("/journals").slice(1)).toEqual([
    page,
    { ...page, cursor: "legacy" },
    page,
    { ...page, cursor: "fresh" },
    page,
    { ...page, cursor: "fresh" },
  ]);
  expect(writes()).toEqual([]);
});

test("余额续页拒绝同一账户重复和快照替换，重读首页允许新快照", async () => {
  const { access, search, writes } = client(["CASH_READ", "JOURNAL_READ"], true);
  const [one, two] = data.balances.items;
  const old = data.balances.snapshot;
  const revised = old.slice(0, -1) + (old.endsWith("0") ? "1" : "0");
  let phase = 0;
  access.request.mockImplementation(async (path, req) => {
    if (path !== "/balances") return fallback(path);
    const body = { ...data.balances, snapshot: phase ? revised : old, items: [one] };
    if (!req?.query?.has("cursor")) return reply({ ...body, nextCursor: "next" });
    if (++phase === 1) return reply({ ...body, snapshot: revised, items: [two] });
    if (phase === 2) return reply(body);
    if (phase === 3) return reply({ ...body, asOf: "2026-12-13T00:00:00.000Z", items: [two] });
    return reply({ ...body, items: [two] });
  });
  render(<Operations access={access} />);
  for (let i = 0; i < 3; i++) {
    await open("下一页");
    await screen.findByText(/未取得可核实/);
    click("重读首页");
  }
  await open("下一页");
  await screen.findByText("第 2 页");
  expect(search("/balances").map((row) => row.cursor)).toEqual([
    undefined,
    "next",
    undefined,
    "next",
    undefined,
    "next",
    undefined,
    "next",
  ]);
  expect(writes()).toEqual([]);
});

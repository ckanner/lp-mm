import * as w from "@lpmm/contracts/reconboard";
import { fireEvent, render, screen } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import data from "../../../../test/fixtures/reconboard.json";
import {
  bankReceipt,
  batches,
  brief,
  context,
  explained,
  grants,
  proof,
  reason,
  selected,
} from "../../../../test/reconExamples";
import Operations from "../../src/live/Operations";
import { ReconBoard } from "../../src/live/ReconBoard";
import { ReconRows } from "../../src/live/ReconRows";
import { operator, reply } from "../operator";

afterEach(() => sessionStorage.clear());
const button = (name: string | RegExp) => screen.getByRole("button", { name });
const click = (name: string | RegExp) => fireEvent.click(button(name));
const open = async (name: string | RegExp) =>
  fireEvent.click(await screen.findByRole("button", { name }));
const set = (label: string, text: string) =>
  fireEvent.change(screen.getByLabelText(label), { target: { value: text } });
const board = "/reconciliations/B-1/board";
const desk = (extra: string[] = [], target = "", reader = false) => ({
  access: operator({
    organization: "issuer",
    grants: ["OPS_CONTEXT", ...grants, ...extra],
    role: reader ? "ops-reader" : "operator",
  }),
  target,
  open: vi.fn(),
  submit: vi.fn(),
});
test("批次按原时区展示，跨法人、错批次、过时分页和无授权摘要不可作为证据", async () => {
  const view = desk();
  const x = view.access.request;
  const empty = { ...batches, items: [] };
  const list = { ...batches, items: [{ ...brief, asOf: `${data.full.asOf.slice(0, 23)}Z` }] };
  const foreign = { ...batches, items: [{ ...brief, entity: "other" }] };
  const p = selected(data.full, new URLSearchParams("view=layer"));
  const next = selected(data.full, new URLSearchParams("view=layer&cursor=cursor.50"));
  x.mockResolvedValueOnce(reply(foreign))
    .mockResolvedValueOnce(reply(list))
    .mockResolvedValueOnce(reply({ ...p, batch: "B-2" }))
    .mockResolvedValueOnce(reply(p))
    .mockResolvedValueOnce(reply({ ...next, asOf: `${next.asOf.slice(0, 23)}999Z` }))
    .mockResolvedValueOnce(reply(next))
    .mockResolvedValueOnce(reply(empty));
  render(<ReconBoard desk={view} />);
  await open("重新查询");
  await open(/B-1/);
  await open("重新查询");
  await open("下一页");
  await screen.findByText(/未取得可核实/);
  expect(screen.queryByRole("region", { name: "对账明细" })).not.toBeInTheDocument();
  click("重新查询");
  await screen.findByText("第 2 页");
  expect(x.mock.calls[4]?.[1]?.query?.get("cursor")).toBe("cursor.50");
  click("返回批次列表");
  await screen.findByText(/暂无可读/);
  expect(screen.getByText(/批次列表快照/)).toHaveTextContent("2026-12-13 00:00:00.000 UTC");
});
test("按币种、单层和异常筛选独立刷新，清空过时明细，未知对象只能显示原始编号", async () => {
  const view = desk([], "B-1", true);
  const source = {
    ...data.missing,
    items: data.missing.items.map((r) =>
      r.field === "TRIAL" ? { ...r, reference: "", field: "LOCAL_NET" } : r,
    ),
  };
  view.access.request.mockImplementation(async (_, req) =>
    reply(selected(source, req?.query ?? new URLSearchParams())),
  );
  render(<ReconBoard desk={view} />);
  await open(/LOCAL_NET.*M-1-1/);
  expect(screen.getAllByText("未指定", { selector: "dd" })).toHaveLength(2);
  click(/LOCAL_NET/);
  expect(screen.queryByRole("region", { name: "明细组成" })).not.toBeInTheDocument();
  click("按币种看");
  await open(/^三层.*外部/);
  await screen.findByText(/按币种看.*三层.*1 项/);
  click(/^三层.*外部/);
  await screen.findByText(/按币种看.*全部层级.*5 项/);
  set("限定币种或币对", "usd");
  expect(button("应用筛选")).toBeDisabled();
  const form = button("应用筛选").closest("form");
  if (!form) throw Error("未找到筛选表单");
  fireEvent.submit(form);
  expect(screen.getByText(/筛选已修改/)).toBeVisible();
  set("限定币种或币对", "BTC/USDT");
  click("应用筛选");
  await screen.findByText(/当前条件无明细/);
  click("清除筛选");
  await screen.findByText(/按币种看.*全部层级.*5 项/);
  click("应用筛选");
  await screen.findByText(/原始截点/);
  click("异常清单");
  await open(/RECON-09.*银行余额/);
  expect(screen.queryByRole("button", { name: "录入实际余额" })).not.toBeInTheDocument();
  expect(screen.queryByRole("button", { name: "补充核实记录" })).not.toBeInTheDocument();
  expect(view.access.request.mock.calls.every(([p, q]) => p === board && !q?.body)).toBe(true);
});
test("按真实线索跳转原场所单、履约、客户成交及分录，缺授权时不显示", () => {
  const view = desk([
    "JOURNAL_READ",
    "EXTERNAL_READ",
    "RISK_READ",
    "REGISTRY_READ",
    "SETTLEMENT_READ",
  ]);
  const page = w.page(data.full);
  const rows = page.items.filter(
    (r) =>
      r.field === "FEE" ||
      r.field === "UNPAID" ||
      r.field === "AVAILABLE" ||
      (r.code === "RECON-07" && r.field === "PRICE"),
  );
  const display = render(<ReconRows desk={view} page={{ ...page, items: rows }} />);
  click(/RECON-02.*手续费/);
  click("查看场所订单 H-1");
  click("查看相关流水");
  click(/SETTLE-01.*未收/);
  click("查看履约 S-1");
  click(/RECON-07.*价格/);
  click("核对原始成交");
  click("查看相关流水");
  click(/RECON-03.*可用.*BTC/);
  click("查看相关流水");
  expect(screen.queryByRole("button", { name: "核对外部账户" })).toBeNull();
  const match = expect.objectContaining({ via: "reconboard", returnTarget: "B-1" });
  expect(view.open.mock.calls).toEqual([
    ["review", "H-1", match],
    [
      "journals",
      "",
      expect.objectContaining({ ledger: { referenceType: "HEDGE", reference: "H-1" } }),
    ],
    ["settlement", "S-1", match],
    ["trace", "O1", match],
    [
      "journals",
      "",
      expect.objectContaining({ ledger: { referenceType: "ORDER", reference: "O1" } }),
    ],
    [
      "journals",
      "",
      expect.objectContaining({ ledger: { ledgerKey: "inventory", currency: "BTC" } }),
    ],
  ]);
  display.unmount();
  const empty = desk();
  render(<ReconRows desk={empty} page={{ ...page, items: rows }} />);
  click(/RECON-02.*手续费/);
  expect(screen.queryByRole("button", { name: "查看场所订单 H-1" })).not.toBeInTheDocument();
});
test("已核实保留红项，刷新发现冲正后恢复未解释，不复用旧表单，外部更正不送凭证号", async () => {
  const view = desk(["JOURNAL_READ", "REGISTRY_READ"], "B-1");
  const request = view.access.request;
  request
    .mockResolvedValueOnce(reply(data.verified))
    .mockResolvedValueOnce(reply(data.reopened))
    .mockResolvedValueOnce(
      reply({
        ...data.verified,
        items: data.verified.items.map((r) =>
          r.verification ? { ...r, verification: { ...r.verification, journalId: "" } } : r,
        ),
      }),
    );
  render(<ReconBoard desk={view} />);
  await open(/RECON-09.*红.*已核实/);
  expect(screen.getByText(/原始截点/)).toHaveTextContent(
    "2026-12-13 03:14:13.244038 Asia/Hong_Kong",
  );
  expect(screen.getByText(/银行观测.*operator/)).toHaveTextContent(
    "2026-12-13 03:14:13.316420 Asia/Hong_Kong",
  );
  expect(screen.getByText(/已核实.*operator/)).toHaveTextContent(
    "2026-12-13 03:14:13.344830 Asia/Hong_Kong",
  );
  expect(screen.queryByText(/2026-12-12T19:/)).toBeNull();
  expect(button(/三层.*未解释 0/)).toBeVisible();
  expect(screen.queryByRole("button", { name: "补充核实记录" })).not.toBeInTheDocument();
  click("核对凭证 J-CASH-1");
  click("核对外部账户");
  expect(view.open.mock.calls).toEqual([
    ["journals", "J-CASH-1", expect.any(Object)],
    ["externals", "ext-bank", expect.any(Object)],
  ]);
  click("刷新批次");
  await open(/RECON-09.*红/);
  expect(button(/三层.*未解释 1/)).toBeVisible();
  click("更正实际余额");
  set("实际余额 · USD", "0");
  click("取消录入");
  click("补充核实记录");
  set("关联凭证（选填）", "J-0");
  expect(screen.getByRole("alert")).toHaveTextContent("J-CASH-");
  set("关联凭证（选填）", "");
  set("核实凭据编号", `ref-${"1".repeat(8)}`);
  set("操作原因", reason);
  expect(button("复核差异核实")).toBeDisabled();
  set("核实凭据编号", proof);
  set("操作原因", `核实账户${"1".repeat(8)}`);
  expect(button("复核差异核实")).toBeDisabled();
  set("操作原因", reason);
  click("复核差异核实");
  click("确认差异核实");
  expect(view.submit).toHaveBeenCalledWith(
    expect.objectContaining({ kind: "explain", input: { proof, reason } }),
    expect.any(String),
  );
  click("刷新批次");
  await open(/RECON-09.*已核实/);
  expect(screen.getByText(/独立外部更正/)).toBeVisible();
  expect(screen.queryByLabelText("操作原因")).not.toBeInTheDocument();
});
test("录入银行观测与核实分两次授权和复核，两次提交绑定原截点、原证据及版本", async () => {
  const view = desk();
  const writes: unknown[] = [];
  let step: "missing" | "difference" | "verified" = "missing";
  view.access.request.mockImplementation(async (path, req) => {
    if (path === "/context") return reply({ ...context, zone: brief.zone });
    if (path === "/reconciliations") return reply(batches);
    if (path === "/reconciliations/B-1") return reply({ ...brief, cursors: [], findings: [] });
    if (path === board) return reply(data[step]);
    const input = JSON.parse(req?.body ?? "{}");
    writes.push([path, input]);
    if (path.endsWith("/banks")) {
      step = "difference";
      return reply(bankReceipt(input.operationId));
    }
    step = "verified";
    return reply(explained(input.operationId));
  });
  render(<Operations access={view.access} />);
  await open("分层对账");
  await open(/B-1/);
  await open(/RECON-09.*黄/);
  expect(screen.queryByRole("button", { name: "补充核实记录" })).not.toBeInTheDocument();
  click("录入实际余额");
  set("实际余额 · USD", "-0");
  expect(button("复核银行观测")).toBeDisabled();
  expect(screen.getByRole("alert")).toHaveTextContent("零不带负号");
  set("实际余额 · USD", "2.00");
  set("核实凭据编号", `bank-${"1".repeat(8)}`);
  set("操作原因", reason);
  expect(button("复核银行观测")).toBeDisabled();
  set("核实凭据编号", "first");
  set("操作原因", `核对账户${"1".repeat(8)}`);
  expect(button("复核银行观测")).toBeDisabled();
  set("操作原因", "旧原因");
  set("核实凭据编号", proof);
  expect(screen.getByLabelText("操作原因")).toHaveValue("");
  set("操作原因", reason);
  click("复核银行观测");
  expect(screen.getByText("2026-12-13 03:14:13.244038 Asia/Hong_Kong")).toBeVisible();
  expect(writes).toHaveLength(0);
  click("确认银行观测");
  await open(/RECON-09.*红/);
  click("补充核实记录");
  set("关联凭证（选填）", "J-CASH-1");
  set("核实凭据编号", proof);
  set("操作原因", reason);
  click("复核差异核实");
  expect(writes).toHaveLength(1);
  click("确认差异核实");
  await screen.findByRole("button", { name: /RECON-09.*已核实/ });
  const expected = { operationId: expect.any(String), proof, reason, batch: "B-1" };
  expect(writes).toEqual([
    [
      "/reconciliations/B-1/banks",
      {
        ...expected,
        account: "cash",
        asset: "USD",
        amount: "2",
        expectedVersion: "0",
        day: data.missing.day,
        asOf: data.missing.asOf,
      },
    ],
    [
      "/reconciliations/B-1/verifications",
      { ...expected, findingId: "K-1-1", expectedVersion: "1", journalId: "J-CASH-1" },
    ],
  ]);
});

test("无银行范围不填零，内部差异没有账户时不可预填凭证，口径可开合", async () => {
  const view = desk([], "B-1");
  const scope = {
    ...data.missing,
    bankScope: "UNCONFIRMED",
    items: data.missing.items.map((r) =>
      r.code === "RECON-09"
        ? {
            ...r,
            id: "K-1-0",
            field: "SCOPE",
            reference: "",
            asset: "",
            account: "",
            expected: "",
            reason: "UNCONFIRMED",
          }
        : r,
    ),
  };
  view.access.request.mockResolvedValueOnce(reply(scope));
  const first = render(<ReconBoard desk={view} />);
  await open(/核对口径.*三层/);
  expect(screen.getByText(/可用和冻结还需/)).toBeVisible();
  click(/核对口径.*三层/);
  expect(screen.queryByText(/可用和冻结还需/)).not.toBeInTheDocument();
  click(/RECON-09.*范围/);
  expect(screen.getAllByText("未知", { selector: "dd" })).toHaveLength(2);
  expect(screen.queryByRole("button", { name: "录入实际余额" })).not.toBeInTheDocument();
  first.unmount();
  const page = w.page(data.missing);
  const row = w.line({
    ...page.items[0],
    id: "D-1-3",
    expected: "1",
    difference: "-1",
    state: "DIFFERENCE",
    severity: "RED",
    reason: "DIFFERENCE",
  });
  render(<ReconRows desk={view} page={{ ...page, items: [row] }} />);
  click(/RECON-04.*红/);
  click("补充核实记录");
  set("核实凭据编号", proof);
  set("操作原因", reason);
  click("复核差异核实");
  expect(screen.getAllByText("未指定", { selector: "dd" })).toHaveLength(2);
});

test("缺少账本时仍可核对外部银行，不能登记余额、解释或打开无关流水", () => {
  const view = desk(["JOURNAL_READ", "REGISTRY_READ"]);
  render(<ReconRows desk={view} page={w.page(data.unmapped)} />);
  click(/RECON-09.*映射/);
  expect(screen.getByRole("region", { name: "明细组成" })).toHaveTextContent("ext-unbound");
  for (const name of ["录入实际余额", "补充核实记录", "查看相关流水"])
    expect(screen.queryByRole("button", { name })).not.toBeInTheDocument();
  click("核对外部账户");
  expect(view.open).toHaveBeenCalledWith("externals", "ext-unbound", expect.any(Object));
  expect(view.submit).not.toHaveBeenCalled();
});

test("冻结差异只能提交独立依据，页面不提供普通收付凭证输入", () => {
  const page = w.page(data.difference);
  const sample = page.items.find((r) => r.code === "RECON-09");
  if (!sample) throw Error("缺少差异");
  const row = w.line({
    ...sample,
    id: "D-1-99",
    field: "FROZEN",
    code: "RECON-03",
    recordedAt: "",
    recordedBy: "",
    proof: "",
  });
  const view = desk();
  render(<ReconRows desk={view} page={{ ...page, items: [row] }} />);
  click(/RECON-03.*冻结/);
  click("补充核实记录");
  expect(screen.queryByLabelText("关联凭证（选填）")).toBeNull();
  expect(screen.getByText(/须提供独立更正依据/)).toBeVisible();
  set("核实凭据编号", proof);
  set("操作原因", reason);
  click("复核差异核实");
  click("确认差异核实");
  expect(view.submit).toHaveBeenCalledWith(
    expect.objectContaining({ kind: "explain", input: { proof, reason } }),
    expect.any(String),
  );
});
test("缺少账本时不按单一币种跳错银行，无法定位的币对不得跳无筛选流水或外部户", () => {
  const view = desk(["JOURNAL_READ", "REGISTRY_READ", "RISK_READ", "EXTERNAL_READ"]);
  const full = w.page(data.full);
  const via = (row: unknown) => {
    const line = w.line(row);
    const element = render(<ReconRows desk={view} page={{ ...full, items: [line] }} />);
    click(new RegExp(line.code));
    return element;
  };
  const unknown = via({ ...data.unmapped.items.find((x) => x.field === "MAPPING"), asset: "USD" });
  expect(screen.queryByRole("button", { name: /查流水|相关流水/ })).toBeNull();
  unknown.unmount();
  for (const [code, reference] of [
    ["RECON-01", "BTC/USDT"],
    ["RECON-02", "H0/F1"],
    ["RECON-02", "H9223372036854775808/F1"],
    ["RECON-07", "O0001"],
  ]) {
    const row = via({ ...full.items.find((x) => x.code === code), reference });
    expect(
      screen.queryByRole("button", {
        name: /核对原始成交|查流水|相关流水|查看场所订单|核对外部账户/,
      }),
    ).toBeNull();
    expect(screen.getByText(/缺少可定位流水/)).toBeVisible();
    row.unmount();
  }
  const symbol = via({
    ...full.items.find((x) => x.code === "RECON-04"),
    field: "TRIAL",
    asset: "BTC",
  });
  click("按 BTC 查流水");
  expect(view.open.mock.calls).toEqual([
    ["journals", "", expect.objectContaining({ ledger: { currency: "BTC", ledgerKey: "" } })],
  ]);
  symbol.unmount();
});

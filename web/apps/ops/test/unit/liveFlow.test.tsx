import { pending } from "@lpmm/session/pending";
import { fireEvent, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, test } from "vitest";
import sample from "../../../../test/fixtures/operations.json";
import {
  allocatedBook,
  business,
  reversed,
  scopedTrace,
  unbooked,
  wide,
} from "../../../../test/opsBusiness";
import { receipt } from "../../../../test/opsReceipts";
import Operations from "../../src/live/Operations";
import { operator, policyContext, reply } from "../operator";

afterEach(() => sessionStorage.clear());
const button = (name: string | RegExp) => screen.getByRole("button", { name });
const type = (label: string | RegExp, value: string) =>
  fireEvent.change(screen.getByLabelText(label), { target: { value } });
const reason = "已核对原始凭证";
const id = expect.any(String);
function booked(client: ReturnType<typeof operator>, kind: Parameters<typeof receipt>[0]) {
  client.request.mockImplementationOnce(async (_path, req) => {
    const body = JSON.parse(req?.body ?? "{}");
    return reply(receipt(kind, body.operationId, body.amount));
  });
}
function writes(client: ReturnType<typeof operator>) {
  return client.request.mock.calls.flatMap(([path, params]) =>
    params?.body ? [[path, JSON.parse(params.body)]] : [],
  );
}

const reversalGrants = [
  ...wide,
  "OPS_CONTEXT",
  "REGISTRY_READ",
  "JOURNAL_READ",
  "CASH_READ",
  "CASH_REVERSE",
];
test("资金登记只接受新版路径，原页只读历史，冲正追加反向凭证且不得再冲", async () => {
  const client = operator({ grants: reversalGrants }),
    user = userEvent.setup();
  client.request
    .mockResolvedValueOnce(reply(policyContext))
    .mockResolvedValueOnce(reply(sample.cashPage));
  booked(client, "reverse");
  client.request.mockResolvedValueOnce(reply(reversed));
  render(<Operations access={client} />);
  await screen.findByLabelText("核对冲回凭据编号");
  expect(screen.queryByText("复核登记")).not.toBeInTheDocument();
  await user.click(screen.getByText(/登记凭证.*J-CASH-83/));
  expect(screen.getByText("UNCLAIMED")).toBeVisible();
  type("操作原因", reason);
  type("核对冲回凭据编号", "bank/12.3:in");
  expect(button("复核冲正")).toBeDisabled();
  type("核对冲回凭据编号", "COR-44");
  type("操作原因", "9".repeat(8));
  expect(button("复核冲正")).toBeDisabled();
  type("操作原因", reason);
  await user.click(button("复核冲正"));
  expect(screen.getByText("原借方").nextElementSibling).toHaveTextContent("BANK-HK");
  expect(screen.getByText("原贷方").nextElementSibling).toHaveTextContent("UNCLAIMED");
  expect(screen.getByText("冲正借方").nextElementSibling).toHaveTextContent("UNCLAIMED");
  expect(screen.getByText("冲正贷方").nextElementSibling).toHaveTextContent("BANK-HK");
  expect(screen.getByText("原金额").nextElementSibling).toHaveTextContent("7,009.00 USDT");
  expect(writes(client)).toHaveLength(0);
  await user.click(button("确认冲正"));
  expect(await screen.findByText(/原记录已冲正/)).toBeVisible();
  expect(screen.queryByLabelText("核对冲回凭据编号")).toBeNull();
  expect(screen.getByText(/反向凭证.*J-CASH-84/)).toBeVisible();
  expect(writes(client)).toEqual([["/reversals", { ...sample.reversal, operationId: id, reason }]]);
  expect(sessionStorage.length).toBe(0);
});
test("收付只读可逐笔查看交付和来款，选中项切换与空页不保留旧记录", async () => {
  const client = operator({
      role: "ops-reader",
      grants: ["CASH_READ", "CASH_REGISTER", "CASH_REVERSE"],
    }),
    user = userEvent.setup();
  const next = {
    ...unbooked.sources[0],
    id: "OUT-884",
    direction: "OUT",
    purpose: "DELIVERY",
    party: "CP-2",
  };
  client.request
    .mockResolvedValueOnce(
      reply({ ...unbooked, sources: [...unbooked.sources, next], nextCursor: "next" }),
    )
    .mockResolvedValueOnce(reply({ ...unbooked, sources: [] }));
  render(<Operations access={client} />);
  await user.click(await screen.findByRole("button", { name: /OUT-884/ }));
  expect(screen.getByText(/CP-2.*已交付/)).toBeVisible();
  expect(screen.queryByLabelText("核对凭据编号")).toBeNull();
  await user.click(button("下一页"));
  expect(screen.getByText(/暂无可见的外部流水/)).toBeVisible();
  expect(screen.queryByText("已交付")).toBeNull();
  expect(writes(client)).toHaveLength(0);
});
test("对账差异按批次编号跟进，新增备注后保留历史依据和未知值", async () => {
  const client = operator({ grants: [...wide, "RECON_READ", "RECON_FOLLOWUP"] }),
    user = userEvent.setup();
  const { batches, batch } = sample;
  const opened = {
    ...batch,
    findings: batch.findings.map((row) => ({
      ...row,
      state: "OPEN",
      notes: [],
      proof: "",
      expected: "",
      observed: "",
      difference: null,
      reference: "",
    })),
  };
  client.request
    .mockResolvedValueOnce(reply({ ...batches, asOf: "2026-12-12T13:34:00.789Z" }))
    .mockResolvedValueOnce(reply(opened));
  booked(client, "follow");
  client.request.mockResolvedValueOnce(reply({ ...batch, cursors: [] }));
  render(<Operations access={client} />);
  await user.click(await screen.findByText(/D-801-1.*待跟进/));
  expect(screen.getByText(/批次列表快照/)).toHaveTextContent("2026-12-12 13:34:00.789 UTC");
  expect(button(/B-801/)).toHaveTextContent("2026-12-12 13:00:00.000 UTC");
  expect(screen.getAllByText("未知")).toHaveLength(4);
  type("补充凭据编号", "../");
  type("操作原因", reason);
  expect(button("复核跟进")).toBeDisabled();
  type("补充凭据编号", "EX-9");
  await user.click(button("复核跟进"));
  await user.click(button("确认跟进"));
  expect(await screen.findByText(/D-801-1.*待新批次复验/)).toBeVisible();
  expect(screen.getByText(/证据 EX-9/)).toBeVisible();
  expect(screen.getByText("-1.00 USDT")).toBeVisible();
  expect(writes(client)).toEqual([
    [
      "/reconciliations/B-801/findings/D-801-1/notes",
      { findingId: "D-801-1", expectedVersion: "2", proof: "EX-9", reason, operationId: id },
    ],
  ]);
});
test("对账只读没有跟进，空批次只显示原始游标", async () => {
  const client = operator({
      role: "ops-reader",
      grants: [...wide, "RECON_READ", "RECON_FOLLOWUP"],
    }),
    user = userEvent.setup();
  const { batches, batch } = sample;
  client.request
    .mockResolvedValueOnce(
      reply({
        ...batches,
        items: [...batches.items, { ...batches.items[0], id: "B-802", findingCount: "0" }],
      }),
    )
    .mockResolvedValueOnce(reply(batch))
    .mockResolvedValueOnce(reply({ ...batch, id: "B-802", findingCount: "0", findings: [] }));
  render(<Operations access={client} />);
  await user.click(await screen.findByText(/D-801-1/));
  expect(screen.queryByLabelText("补充凭据编号")).toBeNull();
  await user.click(button(/B-802/));
  expect(await screen.findByText("本批次没有已记录的差异。")).toBeVisible();
  await user.click(screen.getByText(/原始证据游标/));
  expect(screen.getByText(/FX-2.*C-4/)).toBeVisible();
});
test("告警到穿透再到外单，仅提交原外单号与原版本凭据，撤余后不再开放核查", async () => {
  const client = operator({ grants: business }),
    user = userEvent.setup();
  for (const data of [sample.risk, sample.trace, sample.reviewCase])
    client.request.mockResolvedValueOnce(reply(data));
  booked(client, "review");
  client.request.mockResolvedValueOnce(reply(sample.reviewed.current));
  render(<Operations access={client} />);
  await user.click(button("风险监控"));
  await user.click(await screen.findByRole("button", { name: "穿透 H-7016" }));
  await user.click(await screen.findByRole("button", { name: "核查外单 H-7016" }));
  await screen.findByLabelText("场所凭据编号");
  expect(screen.getByText(/未确认，保留原占用/)).toBeVisible();
  expect(screen.getByText(/外单核查快照/)).toHaveTextContent("2026-12-12 13:00:00.000 UTC");
  type("操作原因", reason);
  type("场所凭据编号", "E-418");
  expect(button("复核凭据核查")).toBeDisabled();
  type("场所凭据编号", "V-418");
  await user.click(button("复核凭据核查"));
  await user.click(button("确认凭据核查"));
  await screen.findByText(/部分成交，余量仍在途/);
  expect(screen.getByText("E-419")).toBeVisible();
  expect(screen.queryByLabelText("场所凭据编号")).toBeNull();
  expect(writes(client)).toEqual([
    [
      "/external-orders/H-7016/review",
      { operationId: id, expectedVersion: "3", proof: "V-418", reason },
    ],
  ]);
  expect(client.request.mock.calls.map(([path]) => path)).toEqual([
    "/risk",
    "/traces/H-7016",
    ...Array(3).fill("/external-orders/H-7016/review"),
  ]);
});
test("只读外单与无证据订单不提供写入，改编号先清除旧记录", async () => {
  const client = operator({
      role: "ops-reader",
      grants: [...wide, "EXTERNAL_READ", "EXTERNAL_REVIEW"],
    }),
    user = userEvent.setup();
  client.request.mockResolvedValueOnce(reply(sample.reviewCase)).mockResolvedValueOnce(
    reply({
      ...sample.reviewCase,
      externalId: "H-1",
      proof: "",
      checkedAt: null,
      preview: null,
      side: "SELL",
      fills: [],
      confirmed: "0",
      held: "0.10",
    }),
  );
  render(<Operations access={client} />);
  expect(button("查询外单号")).toBeDisabled();
  fireEvent.submit(button("查询外单号").closest("form") as HTMLFormElement);
  expect(client.request).not.toHaveBeenCalled();
  type("外单号", " H-7016 ");
  await user.click(button("查询外单号"));
  expect(await screen.findByText("已发买入")).toBeVisible();
  expect(screen.queryByLabelText("场所凭据编号")).toBeNull();
  type("外单号", "H-1");
  expect(screen.queryByText("已发买入")).toBeNull();
  await user.click(button("查询外单号"));
  expect(await screen.findByText("已发卖出")).toBeVisible();
  expect(screen.getByText("暂无可核实的逐笔成交。")).toBeVisible();
  expect(screen.queryByLabelText("场所凭据编号")).toBeNull();
});
test("仅敞口授权不能从穿透越权访问外单或履约，歧义编号提示改查订单", async () => {
  const client = operator({ grants: [...wide, "RISK_READ"] }),
    user = userEvent.setup();
  client.request
    .mockResolvedValueOnce(
      reply({
        ...sample.risk,
        differences: [],
        alerts: sample.risk.alerts.map((row) => ({ ...row, reference: "R-10" })),
      }),
    )
    .mockResolvedValueOnce(reply(sample.issue, 409))
    .mockResolvedValueOnce(reply(scopedTrace))
    .mockResolvedValueOnce(reply({ ...sample.risk, differences: [] }));
  render(<Operations access={client} />);
  await screen.findByText(/风险规则 R-10/);
  expect(screen.getByRole("table", { name: "各币种头寸与保证金" })).toHaveTextContent("4.84");
  expect(screen.queryByRole("button", { name: "穿透 R-10" })).toBeNull();
  await user.click(button("订单穿透"));
  expect(button("查询链路")).toBeDisabled();
  type(/订单、交易腿/, "Q-2087");
  await user.click(button("查询链路"));
  await screen.findByText(/关联多笔订单/);
  type(/订单、交易腿/, "O-2088");
  await user.click(button("查询链路"));
  expect(await screen.findByText(/尚无可见的关联对账批次/)).toBeVisible();
  expect(screen.queryByRole("button", { name: /查看履约|核查外单/ })).toBeNull();
  await user.click(button("返回敞口"));
  await screen.findByText("刷新风险");
});
test("订单直接查看履约，核销须有同版策略、现金版本及未超额的登记凭证", async () => {
  const client = operator({ grants: business }),
    user = userEvent.setup();
  for (const data of [
    sample.trace,
    sample.obligation,
    { ...sample.capacity, asOf: "2026-12-12T13:00:01.800Z" },
  ])
    client.request.mockResolvedValueOnce(reply(data));
  booked(client, "allocate");
  for (const data of [allocatedBook, sample.capacity, sample.capacity])
    client.request.mockResolvedValueOnce(reply(data));
  render(<Operations access={client} />);
  await user.click(button("订单穿透"));
  type(/订单、交易腿/, "O-2088");
  await user.click(button("查询链路"));
  await user.click(await screen.findByRole("button", { name: "查看履约 S-5816" }));
  const label = "本次核销金额 · USDT";
  await screen.findByLabelText(label);
  expect(screen.getByText("来源账户别名").nextElementSibling).toHaveTextContent("BANK-HK");
  expect(screen.getByText(/已核销 3,000.00 USDT/)).toBeVisible();
  expect(screen.getByText(/履约快照/)).toHaveTextContent("2026-12-12 13:00:00.000 UTC");
  expect(screen.getByText(/客户能力快照/)).toHaveTextContent("2026-12-12 13:00:01.800 UTC");
  type("操作原因", reason);
  for (const invalid of ["0", "4009.001", "4010", "-1"]) {
    type(label, invalid);
    expect(button("复核核销")).toBeDisabled();
  }
  type(label, "4009.00");
  await user.click(button("复核核销"));
  expect(screen.getByText("客户机构").nextElementSibling).toHaveTextContent("CP-011");
  expect(screen.getByText("来源流水").nextElementSibling).toHaveTextContent("IN-882");
  expect(screen.getByText("来源账户").nextElementSibling).toHaveTextContent("BANK-HK");
  expect(screen.getByText("核销方向").nextElementSibling).toHaveTextContent("收款");
  expect(screen.getByText("分配额").nextElementSibling).toHaveTextContent("4,009.00 USDT");
  expect(writes(client)).toHaveLength(0);
  await user.click(button("确认核销"));
  await screen.findByText(/待交付.*版本 4/);
  expect(screen.queryByLabelText(label)).toBeNull();
  expect(writes(client)).toEqual([
    [
      "/allocations",
      { ...sample.allocation, operationId: id, expectedVersion: "3", reason, amount: "4009.00" },
    ],
  ]);
  await user.click(button("查看机构交易能力"));
  expect(await screen.findByText("额度缺口 · 暂停新增")).toBeVisible();
  expect(screen.getByText("核实预存折算合计")).toBeVisible();
  expect(screen.getByLabelText("机构编号")).toHaveValue("CP-011");
});
test("交付核销复核展示所属机构、原付款流水和交付方向，返回修改不触发写入", async () => {
  const client = operator({ grants: ["SETTLEMENT_READ", "SETTLEMENT_ALLOCATE"] }),
    user = userEvent.setup();
  const out = {
    ...sample.obligation.sources[0],
    id: "OUT-5",
    account: "ledger:BTC/2",
    direction: "OUT",
    purpose: "DELIVERY",
    journal: "J-CASH-5",
    amount: "0.1",
    remaining: "0.1",
    maximum: "0.1",
    asset: "BTC",
    scale: 8,
  };
  client.request
    .mockResolvedValueOnce(reply({ ...allocatedBook, sources: [out], allocations: [] }))
    .mockResolvedValueOnce(reply(sample.capacity));
  render(<Operations access={client} />);
  await user.click(button("履约核销"));
  type("履约单号", "S-5816");
  await user.click(button("查询履约单号"));
  await screen.findByLabelText("本次核销金额 · BTC");
  type("本次核销金额 · BTC", "0.08");
  type("操作原因", reason);
  await user.click(button("复核核销"));
  for (const [key, expected] of [
    ["客户机构", "CP-011"],
    ["核销方向", "交付"],
    ["来源流水", "OUT-5"],
    ["来源账户", "ledger:BTC/2"],
    ["分配额", "0.08 BTC"],
  ] as const)
    expect(screen.getByText(key).nextElementSibling).toHaveTextContent(expected);
  await user.click(button("返回修改"));
  expect(writes(client)).toHaveLength(0);
});

test("能力按返回币种显示，版本不一致、待复核但凭据已冲正或已结清不开放核销", async () => {
  const client = operator({ grants: ["SETTLEMENT_READ", "SETTLEMENT_ALLOCATE"] }),
    user = userEvent.setup();
  const { capacity, obligation } = sample;
  const { deposit, ...credit } = capacity.capacity;
  expect(deposit).toBeDefined();
  client.request.mockResolvedValueOnce(
    reply({ ...capacity, mode: "CREDIT", asset: "HKD", capacity: credit }),
  );
  const out = {
    ...obligation.sources[0],
    direction: "OUT",
    purpose: "DELIVERY",
    amount: "0.1",
    maximum: "0",
    remaining: "0.1",
    asset: "BTC",
    scale: 8,
    journal: "",
    correction: "J-4",
  };
  for (const [terms, policy] of [
    [obligation, { ...capacity, policyVersion: "19" }],
    [obligation, { ...capacity, cashVersion: "84" }],
    [
      { ...obligation, state: "REVIEW", reviewReason: "REVERSED", sources: [out], allocations: [] },
      capacity,
    ],
    [
      {
        ...allocatedBook,
        state: "CLOSED",
        outgoing: { ...obligation.outgoing, settled: "0.10", open: "0" },
        sources: [],
        allocations: [],
      },
      capacity,
    ],
  ])
    client.request.mockResolvedValueOnce(reply(terms)).mockResolvedValueOnce(reply(policy));
  render(<Operations access={client} />);
  type("机构编号", "CP-011");
  await user.click(button("查询机构编号"));
  expect(await screen.findByText("CP-011 · 授信")).toBeVisible();
  expect(screen.getByText("有效上限 · HKD")).toBeVisible();
  expect(screen.queryByText("核实预存折算合计")).toBeNull();
  await user.click(button("履约核销"));
  type("履约单号", "S-5816");
  for (const expected of [
    /资金或策略版本已变化/,
    /资金或策略版本已变化/,
    /当前需人工复核/,
    /收付两侧均已完成/,
  ]) {
    await user.click(button("查询履约单号"));
    expect(await screen.findByText(expected)).toBeVisible();
    expect(screen.queryByRole("button", { name: "复核核销" })).toBeNull();
  }
  expect(screen.getByText(/暂无可见的收付凭证/)).toBeVisible();
  expect(writes(client)).toHaveLength(0);
});

test("历史冲正缺任意一项授权不可操作，重挂也不回查或泄漏原操作号", async () => {
  for (const missing of reversalGrants) {
    const access = operator({ grants: reversalGrants.filter((x) => x !== missing) });
    access.request.mockImplementation(async (path) =>
      reply(path === "/context" ? policyContext : sample.cashPage),
    );
    if (missing !== "CASH_READ") {
      const view = render(<Operations access={access} />);
      await screen.findByText(/已核实收付/);
      expect(screen.queryByText("复核冲正")).toBeNull();
      view.unmount();
    }
    const store = pending(access.profile, "operations");
    store.reserve("undo-original", "cash-reversal");
    const preview = render(<Operations access={access} />);
    expect(screen.getByRole("alert")).toHaveTextContent("原操作授权已失效");
    expect(screen.queryByText(/undo-original/)).toBeNull();
    expect(screen.queryByText("查询原操作")).toBeNull();
    expect(store.read()?.operationId).toBe("undo-original");
    preview.unmount();
    sessionStorage.clear();
  }
});
test("旧登记仅查询原号，不重开登记；撤权后不再展示原号和查询按钮", async () => {
  const access = operator({ grants: ["CASH_READ", "CASH_REGISTER"] });
  const store = pending(access.profile, "operations");
  store.reserve("legacy-id", "cash");
  access.request.mockResolvedValueOnce(
    reply({ code: "MOVEMENT_REQUIRED", requestId: "ask-1" }, 422),
  );
  const view = render(<Operations access={access} />);
  fireEvent.click(button("查询原操作"));
  expect(await screen.findByText(/旧登记已关闭/)).toBeVisible();
  expect(store.read()?.operationId).toBe("legacy-id");
  expect(access.request.mock.calls).toEqual([
    ["/operations/legacy-id", { signal: expect.any(AbortSignal) }],
  ]);
  view.rerender(
    <Operations access={operator({ grants: ["CASH_READ"], authorizationVersion: "4" })} />,
  );
  expect(screen.queryByText(/legacy-id/)).toBeNull();
  expect(screen.queryByText("查询原操作")).toBeNull();
  expect(store.read()?.operationId).toBe("legacy-id");
});

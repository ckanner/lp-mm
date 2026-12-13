import * as wire from "@lpmm/contracts/operations";
import { pending } from "@lpmm/session/pending";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, expect, test } from "vitest";
import sample from "../../../../test/fixtures/funding-pages.json";
import core from "../../../../test/fixtures/operations.json";
import { checked } from "../../src/live/movements";
import Operations from "../../src/live/Operations";
import { verifyTerms } from "../../src/live/Settlement";
import { type Command, transactions } from "../../src/live/transactions";
import { operator, reply } from "../operator";

afterEach(() => sessionStorage.clear());
const grant = ["SETTLEMENT_READ", "SETTLEMENT_ALLOCATE"];
const office = (grants = grant) =>
  operator({ organization: "issuer", principal: "operator", grants });
const first = checked(sample.pages[0]),
  second = checked(sample.pages[1]),
  last = checked(sample.pages[2]);
const entry = checked(second.allocations[0]),
  source = checked(second.sources[0]);
const original = sample.receipt,
  cut = original.current,
  claim = checked(cut.allocations[0]),
  id = original.operationId;
const capacity = {
  ...core.capacity,
  party: first.party,
  asOf: first.asOf,
  cashVersion: first.cashVersion,
  policyVersion: first.policyVersion,
};
const command: Command = {
  kind: "allocate",
  purpose: "RECEIPT",
  sourceAccount: source.account,
  asset: source.asset,
  party: first.party,
  input: {
    source: claim.source,
    journal: source.journal,
    obligationId: cut.id,
    amount: "1.00",
    reason: "核对付款证明",
    cashVersion: "8",
    policyVersion: "1",
    expectedVersion: "5",
  },
};
const hit = async (name: string | RegExp) =>
  fireEvent.click(await screen.findByRole("button", { name }));
function start(client: ReturnType<typeof office>) {
  render(<Operations access={client} />);
  fireEvent.click(screen.getByRole("button", { name: "履约核销" }));
  fireEvent.change(screen.getByLabelText("履约单号"), { target: { value: first.id } });
  fireEvent.click(screen.getByRole("button", { name: "查询履约单号" }));
}
test("微量尾款必须主动选择原额，不能手填超位或替换另一条来源", async () => {
  const sample = {
    ...first,
    incoming: { ...first.incoming, requested: "5.0000007", open: "0.0000007" },
    sources: [{ ...source, maximum: "0.0000007" }],
  };
  const live = office();
  live.request.mockResolvedValueOnce(reply(sample)).mockResolvedValueOnce(reply(capacity));
  start(live);
  await hit(/B.*收款/);
  const input = screen.getByLabelText(/本次核销金额/);
  const choose = screen.getByRole("button", { name: "使用原额 0.0000007 USDT" });
  const check = screen.getByRole("button", { name: "复核核销" });
  fireEvent.change(screen.getByLabelText("操作原因"), { target: { value: "核对原额" } });
  for (const value of ["0.0000007", "0.0000006", "0.00000070"]) {
    fireEvent.change(input, { target: { value } });
    expect(check).toBeDisabled();
  }
  fireEvent.click(choose);
  expect(input).toHaveValue("0.0000007");
  expect(input).toHaveAttribute("readonly");
  expect(check).toBeEnabled();
  await hit("改为手动输入");
  expect(input).toHaveValue("");
  expect(check).toBeDisabled();
  await hit("使用原额 0.0000007 USDT");
  await hit("复核核销");
  expect(screen.getByText("分配额").parentElement).toHaveTextContent("0.0000007 USDT");
  expect(screen.getByText("核销方式").parentElement).toHaveTextContent("沿用原额");
  expect(live.request.mock.calls.some(([, opts]) => opts?.body)).toBe(false);
  expect(() =>
    verifyTerms(
      wire.obligation({
        ...sample,
        sources: [{ ...source, maximum: "0.0000006" }],
      }),
      first.id,
    ),
  ).toThrow();
  const residual = { ...source, remaining: "0.0000005", maximum: "0.0000005" };
  expect(() =>
    verifyTerms(wire.obligation({ ...sample, sources: [residual] }), first.id),
  ).not.toThrow();
});

test("同凭据多页不拼账，后页看不到前一页的金额草稿、核销或审批状态", async () => {
  const client = office();
  for (const row of [first, second, last, second])
    client.request.mockResolvedValueOnce(reply(row)).mockResolvedValueOnce(reply(capacity));
  start(client);
  await hit(/B.*收款/);
  expect(screen.getByText(/仅显示本页核销记录/)).toBeVisible();
  expect(screen.getByText(/操作号 alloc-4/)).toHaveTextContent("J-12");
  const amount = screen.getByLabelText(/本次核销金额/);
  fireEvent.change(screen.getByLabelText("操作原因"), { target: { value: "核对结算流水" } });
  const confirm = screen.getByRole("button", { name: "复核核销" });
  for (const value of ["0.0000001", "1.0000000"]) {
    fireEvent.change(amount, { target: { value } });
    expect(confirm).toBeDisabled();
  }
  fireEvent.change(amount, { target: { value: "0.000001" } });
  expect(confirm).toBeEnabled();
  fireEvent.change(amount, { target: { value: "8" } });
  await hit("下一页");
  await screen.findByText(/操作号 alloc-3/);
  expect(screen.getByText(/操作号 alloc-2/)).toHaveTextContent("J-10");
  expect(screen.queryByText(/操作号 alloc-4/)).toBeNull();
  expect(screen.getByLabelText(/本次核销金额/)).toHaveValue("");
  await hit("下一页");
  await screen.findByText(/操作号 alloc-1/);
  await hit(/A.*收款/);
  expect(screen.getByText(/操作号 alloc-0/)).toBeVisible();
  await hit("上一页");
  await screen.findByText(/操作号 alloc-2/);
  expect(
    client.request.mock.calls
      .filter(([path]) => path.startsWith("/obligations"))
      .map(([, opts]) => opts?.query?.toString()),
  ).toEqual([
    "limit=30",
    "limit=30&cursor=funds-1",
    "limit=30&cursor=funds-2",
    "limit=30&cursor=funds-1",
  ]);
  expect(client.request.mock.calls.some(([, opts]) => opts?.body)).toBe(false);
});
test("收付翻页发生版本冲突时明确重读首页，不重试旧游标，不展示过期记录", async () => {
  const client = office(["CASH_READ"]);
  client.request
    .mockResolvedValueOnce(reply(sample.cash))
    .mockResolvedValueOnce(reply({ code: "VERSION_CONFLICT", requestId: "R1" }, 409))
    .mockResolvedValueOnce(reply({ ...sample.cash, nextCursor: "", sources: [], journal: [] }));
  render(<Operations access={client} />);
  await hit("下一页");
  const message = await screen.findByRole("alert");
  expect(message).toHaveTextContent("资金记录已变化");
  expect(screen.queryByText(/J-CASH-7/)).toBeNull();
  expect(client.request).toHaveBeenCalledTimes(2);
  await hit("重读首页");
  await screen.findByText(/暂无可见的外部流水/);
  expect(client.request.mock.calls.map(([, opts]) => opts?.query?.get("cursor"))).toEqual([
    null,
    "funds-0",
    null,
  ]);
});
test("核销凭证区分重名操作号，页内和跨页均可读取", async () => {
  const client = office();
  const duplicateLabel = { ...claim, operationId: "same" };
  const next = second.allocations.map((item) => ({ ...item, operationId: "same" }));
  client.request
    .mockResolvedValueOnce(reply({ ...first, allocations: [duplicateLabel] }))
    .mockResolvedValueOnce(reply(capacity))
    .mockResolvedValueOnce(reply({ ...second, allocations: next }))
    .mockResolvedValueOnce(reply(capacity));
  start(client);
  await hit("下一页");
  await screen.findByText(/J-11.*操作号 same/);
  expect(screen.getByText(/J-10.*操作号 same/)).toBeVisible();
  expect(screen.queryByRole("alert")).toBeNull();
});
test("同一核销号不可跨页重复，不接受不同截点、版本或履约状态的下一页", async () => {
  for (const changed of [
    { asOf: core.obligation.asOf },
    { version: "99" },
    { policyVersion: "99" },
    { cashVersion: "99" },
    { state: "REVIEW", reviewReason: "OVERDUE" },
    { dueAt: "2026-12-13T20:44:35.987655Z" },
    { allocations: [claim] },
    { allocations: [{ ...claim, operationId: "other" }] },
  ]) {
    const client = office();
    client.request
      .mockResolvedValueOnce(reply(first))
      .mockResolvedValueOnce(reply(capacity))
      .mockResolvedValueOnce(reply({ ...second, ...changed }))
      .mockResolvedValueOnce(reply(capacity));
    start(client);
    await hit("下一页");
    expect(await screen.findByRole("alert")).toHaveTextContent("未取得可核实");
    expect(screen.getByRole("button", { name: "重读首页" })).toBeVisible();
    expect(client.request).toHaveBeenCalledTimes(3);

    cleanup();
  }
});
test("收付拒绝跨页重复来源、错版本及不可信的冲突说明", async () => {
  for (const changed of [
    reply({ ...sample.cash, nextCursor: "" }),
    reply({ ...sample.cash, sources: [], journal: [], nextCursor: "", revision: "2" }),
    reply({ code: "OPERATION_MISMATCH", requestId: "R1" }, 409),
  ]) {
    const client = office(["CASH_READ"]);
    client.request.mockResolvedValueOnce(reply(sample.cash)).mockResolvedValueOnce(changed);
    const view = render(<Operations access={client} />);
    await hit("下一页");
    expect(await screen.findByRole("alert")).toHaveTextContent("未取得可核实");
    expect(screen.getByRole("button", { name: "重读首页" })).toBeVisible();
    view.unmount();
  }
});
test("履约正常页面要求核销逐笔同源、编号唯一、金额精度和组合条数不超页宽", () => {
  const check = (value: unknown) => verifyTerms(wire.obligation(value), first.id);
  for (const item of sample.pages) check(item);
  for (const current of [
    cut,
    { ...cut, allocationOnly: false },
    { ...cut, allocationOnly: "true" },
  ])
    expect(() => check(current)).toThrow();
  for (const allocations of [
    [entry, entry],
    [entry, { ...entry, operationId: "other" }],
    [{ ...entry, source: "wrong" }],
    Array.from({ length: 30 }, (_, index) => ({
      ...claim,
      operationId: `A-${index}`,
      journal: `J-${index + 1}`,
    })),
  ])
    expect(() => check({ ...first, allocations })).toThrow();
  expect(() =>
    check({
      ...second,
      sources: [{ ...source, scale: 0 }],
      allocations: [{ ...entry, amount: "0.5" }],
    }),
  ).toThrow();
});
test("新核销回执仅含本次，原号恢复按原履约重查，旧凭据未随附不虚构余额", async () => {
  const client = office(),
    service = transactions(client);
  client.request.mockResolvedValueOnce(reply(original));
  expect(await service.submit(command, id)).toMatchObject({
    kind: "saved",
    resource: "S-1",
    message: expect.stringContaining("仅含本次核销"),
  });
  expect(service.current()).toBeUndefined();
  for (const sources of [cut.sources, []]) {
    pending(client.profile, "operations").reserve(id, "settlement");
    client.request.mockResolvedValueOnce(reply({ ...original, current: { ...cut, sources } }));
    expect(await service.inspect(new AbortController().signal)).toMatchObject({
      kind: "saved",
      resource: "S-1",
      message: expect.stringContaining(sources.length ? "仅含本次核销" : "历史凭据未随附"),
    });
    expect(service.current()).toBeUndefined();
  }
});
test("拒绝串单、串币、串凭据、错额、漏项或多项的核销回执，保留原号", async () => {
  const client = office(),
    service = transactions(client);
  for (const current of [
    { ...cut, allocationOnly: false },
    { ...cut, nextCursor: "another" },
    { ...cut, allocations: [] },
    { ...cut, allocations: [claim, entry] },
    { ...cut, allocations: [claim, claim] },
    { ...cut, allocations: [entry] },
    { ...cut, sources: [] },
    { ...cut, sources: [source, source] },
    { ...cut, sources: [source, { ...source, id: "D" }] },
    { ...cut, sources: [{ ...source, id: "D" }] },
    { ...cut, sources: [{ ...source, journal: "J-CASH-1" }] },
    { ...cut, sources: [{ ...source, asset: "USD" }] },
    { ...cut, sources: [{ ...source, id: "D" }], allocations: [{ ...claim, source: "D" }] },
    { ...cut, allocations: [{ ...claim, amount: "2" }] },
    { ...cut, allocations: [{ ...claim, amount: "201" }] },
  ]) {
    client.request.mockResolvedValueOnce(reply({ ...original, current }));
    expect((await service.submit(command, id)).kind, JSON.stringify(current)).toBe("unknown");
    expect(service.current()?.operationId).toBe(id);
    sessionStorage.clear();
  }
  for (const resourceId of ["S-2", "wrong"]) {
    client.request.mockResolvedValueOnce(
      reply({ ...original, audit: { ...original.audit, resourceId } }),
    );
    expect((await service.submit(command, id)).kind).toBe("unknown");
    sessionStorage.clear();
  }
});
test("核销读权或经办权撤销后隐藏并禁止查询待核实原号", () => {
  for (const grants of [["SETTLEMENT_READ"], ["SETTLEMENT_ALLOCATE"]]) {
    const client = office(grants);
    pending(client.profile, "operations").reserve(id, "settlement");
    const view = render(<Operations access={client} />);
    expect(screen.getByRole("alert")).toHaveTextContent("原操作授权已失效");
    expect(screen.queryByText(/alloc-4/)).toBeNull();
    expect(() => transactions(client).inspect(new AbortController().signal)).toThrow(
      "原操作授权已失效",
    );
    expect(client.request).not.toHaveBeenCalled();
    view.unmount();
    sessionStorage.clear();
  }
});
test("来源账户只接受可信别名，当前履约缺失或非法时拒绝整页", () => {
  const account = "cash:HK/02.B";
  const decode = (value?: unknown) =>
    wire.obligation({ ...second, sources: [{ ...source, account: value }] });
  expect(decode(account).sources[0]?.account).toBe(account);
  for (const invalid of [undefined, null, "", "x".repeat(129), "A B", 0])
    expect(() => decode(invalid)).toThrow();
  const partial = {
    ...first,
    sources: [...first.sources.slice(0, 1), { ...source, account: undefined }],
  };
  expect(() => wire.obligation(partial)).toThrow();
});
test("当前核销缺来源账户、错账户或混合历史凭据均保留原操作，不把账户下发或落盘", async () => {
  const client = office(),
    service = transactions(client);
  const account = source.account;
  const historic = { ...source, account: undefined };
  const updated = { ...source, account: "cash:HK/02.B" };
  for (const current of [
    { ...cut, sources: [historic] },
    { ...cut, sources: [updated] },
    { ...cut, allocationOnly: undefined, sources: [source, { ...historic, id: "D" }] },
    { ...cut, allocationOnly: undefined, sources: [source, updated] },
  ]) {
    client.request.mockResolvedValueOnce(reply({ ...original, current }));
    expect((await service.submit(command, id)).kind).toBe("unknown");
    const body = JSON.parse(String(client.request.mock.calls.at(-1)?.[1]?.body));
    expect(body).toEqual({ ...command.input, operationId: id });
    expect(service.current()?.operationId).toBe(id);
    expect(JSON.stringify(sessionStorage)).not.toContain(account);
    sessionStorage.clear();
  }
});
test("读取历史核销允许缺来源账户，必须提示重查履约单，禁止借用当前授权和余额", async () => {
  for (const current of [
    { ...cut, sources: [{ ...source, account: undefined }] },
    { ...cut, allocationOnly: undefined, sources: [{ ...source, account: undefined }] },
  ]) {
    const client = office(),
      service = transactions(client);
    pending(client.profile, "operations").reserve(id, "settlement");
    client.request.mockResolvedValueOnce(reply({ ...original, current }));
    expect(await service.inspect(new AbortController().signal)).toMatchObject({
      kind: "saved",
      resource: "S-1",
      message: expect.stringContaining("历史回执未附来源账户，请按履约单重新查询"),
    });
    expect(client.request.mock.calls.map(([path]) => path)).toEqual([`/operations/${id}`]);
    expect(service.current()).toBeUndefined();
  }
});
test("核销同一来源跨页不得改户、换凭证或改币种，重读首页才可重新分配", async () => {
  for (const changed of [
    { purpose: "DEPOSIT" },
    { account: "ledger:OTHER" },
    { account: undefined },
    { journal: "J-CASH-7" },
    { amount: "300" },
    { asset: "USD", maximum: "0" },
  ]) {
    const client = office();
    client.request
      .mockResolvedValueOnce(reply(first))
      .mockResolvedValueOnce(reply(capacity))
      .mockResolvedValueOnce(reply({ ...second, sources: [{ ...source, ...changed }] }))
      .mockResolvedValueOnce(reply(capacity));
    start(client);
    await hit("下一页");
    expect(await screen.findByRole("alert")).toHaveTextContent("未取得可核实");
    expect(screen.queryByText("ledger:OTHER")).toBeNull();
    expect(screen.queryByRole("button", { name: "复核核销" })).toBeNull();
    expect(screen.getByRole("button", { name: "重读首页" })).toBeVisible();
    expect(client.request.mock.calls.every(([, opts]) => !opts?.body)).toBe(true);
    cleanup();
  }
});

test("复核原因严格配对，只有原回执可同时缺少期限和原因", () => {
  const live = { ...first, state: "REVIEW", reviewReason: "DISPUTED" };
  const saved = { ...cut, state: "REVIEW", reviewReason: "DISPUTED" };
  expect(wire.obligation(live).dueAt).toBe("2026-12-13T20:44:35.987654Z");
  for (const patch of [
    { reviewReason: undefined },
    { reviewReason: "UNKNOWN" },
    { reviewReason: "" },
    { reviewReason: null },
    { dueAt: undefined },
    { dueAt: "2026-11-31T03:04:00.123456Z" },
    { dueAt: first.asOf },
    { dueAt: "2026-12-13T00:00:00.12345Z" },
    { state: "CLOSED" },
    { state: "RECEIVABLE" },
  ]) {
    expect(() => wire.obligation({ ...live, ...patch })).toThrow();
    expect(() => wire.allocated({ ...original, current: { ...saved, ...patch } })).toThrow();
  }
  expect(() => wire.obligation({ ...first, dueAt: undefined })).toThrow();
  expect(() => wire.obligation({ ...first, allocationOnly: true })).toThrow();
  for (const state of ["REVIEW", "PARTIAL"]) {
    expect(
      wire.allocated({ ...original, current: { ...cut, state, dueAt: undefined } }).current
        .reviewReason,
    ).toBeUndefined();
  }
});

test("待复核仍可补核销有余量的已核实原件，保留占用并禁止重复交付", async () => {
  for (const [reviewReason, label] of [
    ["OVERDUE", "已到履约期限"],
    ["EARLY_DELIVERY", "收款未齐时已交付"],
    ["REVERSED", "原核销已冲回"],
    ["DISPUTED", "履约存在争议"],
  ] as const) {
    const client = office();
    const order = {
      ...first,
      state: "REVIEW",
      reviewReason,
      dueAt: reviewReason === "OVERDUE" ? "2026-12-12T20:44:35.758999Z" : first.dueAt,
    };
    client.request.mockResolvedValueOnce(reply(order)).mockResolvedValueOnce(reply(capacity));
    start(client);
    await hit(/B.*收款/);
    expect(screen.getByText(label)).toBeVisible();
    expect(screen.getByText(/两侧核销完毕仍须独立复核/)).toBeVisible();
    expect(screen.getByText("履约截止").nextElementSibling).toHaveTextContent(
      reviewReason === "OVERDUE" ? ".758999" : ".987654",
    );
    fireEvent.change(screen.getByLabelText(/本次核销金额/), { target: { value: "1.00" } });
    fireEvent.change(screen.getByLabelText("操作原因"), { target: { value: "核对已登记凭据" } });
    await hit("复核核销");
    expect(screen.getAllByText(label)).toHaveLength(2);
    expect(screen.getByText(/仅补核销，保留占用/)).toBeVisible();
    expect(client.request.mock.calls.filter(([, opts]) => opts?.body)).toHaveLength(0);
    cleanup();
  }
});

test("待复核没有解除授权，读者不能核销，已收齐也不能重复交付", async () => {
  const order = { ...first, state: "REVIEW", reviewReason: "DISPUTED" };
  const paid = {
    ...order,
    incoming: { ...first.incoming, settled: first.incoming.requested, open: "0" },
    outgoing: { ...first.outgoing, settled: first.outgoing.requested, open: "0" },
    sources: first.sources.map((row) => ({ ...row, maximum: "0" })),
  };
  for (const [client, item] of [
    [office(["SETTLEMENT_READ"]), order],
    [office(), paid],
  ] as const) {
    client.request.mockResolvedValueOnce(reply(item)).mockResolvedValueOnce(reply(capacity));
    start(client);
    await hit(/B.*收款/);
    expect(screen.getByText("履约存在争议")).toBeVisible();
    expect(
      screen.queryByRole("button", { name: /^(复核核销|确认核销|解除复核|再次交付)$/ }),
    ).not.toBeInTheDocument();
    expect(screen.queryByLabelText(/本次核销金额/)).toBeNull();
    cleanup();
  }
});

test("核销回执显示冻结原因，缺期限的新回执保留原号，旧回执不得推断原因", async () => {
  const client = office(),
    service = transactions(client);
  const freeze = {
    ...original,
    audit: { ...original.audit, newValue: "REVIEW" },
    current: { ...cut, state: "REVIEW", reviewReason: "REVERSED" },
  };
  client.request.mockResolvedValueOnce(reply(freeze));
  expect(await service.submit(command, id)).toMatchObject({
    kind: "saved",
    message: expect.stringContaining("原核销已冲回"),
  });
  expect(service.current()).toBeUndefined();
  const history = { ...freeze, current: { ...cut, state: "REVIEW", dueAt: undefined } };
  client.request.mockResolvedValueOnce(reply(history));
  expect((await service.submit(command, id)).kind).toBe("unknown");
  expect(service.current()?.operationId).toBe(id);
  client.request.mockResolvedValueOnce(reply(history));
  expect((await service.inspect(new AbortController().signal)).kind).toBe("unknown");
  expect(service.current()?.operationId).toBe(id);
  const reloaded = office();
  reloaded.request.mockResolvedValueOnce(reply(history));
  const restored = transactions(reloaded);
  expect(restored.current()?.operationId).toBe(id);
  expect(await restored.inspect(new AbortController().signal)).toMatchObject({
    kind: "saved",
    message: expect.stringContaining("历史回执未记录复核原因"),
  });
  expect(restored.current()).toBeUndefined();
});

test("同一状态的复核原因跨页变更后须重读首页", async () => {
  const client = office();
  client.request
    .mockResolvedValueOnce(reply({ ...first, state: "REVIEW", reviewReason: "DISPUTED" }))
    .mockResolvedValueOnce(reply(capacity))
    .mockResolvedValueOnce(reply({ ...second, state: "REVIEW", reviewReason: "REVERSED" }))
    .mockResolvedValueOnce(reply(capacity));
  start(client);
  await hit("下一页");
  expect(await screen.findByRole("alert")).toHaveTextContent("未取得可核实");
  expect(screen.getByRole("button", { name: "重读首页" })).toBeVisible();
  expect(client.request).toHaveBeenCalledTimes(3);
});

test("核销审计的版本和状态须与回执对应，旧版本号只用于历史查询", async () => {
  const client = office(),
    service = transactions(client);
  for (const [patch, current] of [
    [{ version: "7" }, cut],
    [{ newValue: "CLOSED" }, cut],
    [{ newValue: cut.version }, cut],
    [{ newValue: "5" }, { ...cut, dueAt: undefined }],
  ] as const) {
    pending(client.profile, "operations").reserve(id, "settlement");
    client.request.mockResolvedValueOnce(
      reply({ ...original, audit: { ...original.audit, ...patch }, current }),
    );
    expect((await service.inspect(new AbortController().signal)).kind).toBe("unknown");
    expect(service.current()?.operationId).toBe(id);
    sessionStorage.clear();
  }
  pending(client.profile, "operations").reserve(id, "settlement");
  client.request.mockResolvedValueOnce(
    reply({
      ...original,
      audit: { ...original.audit, newValue: cut.version },
      current: { ...cut, dueAt: undefined },
    }),
  );
  expect((await service.inspect(new AbortController().signal)).kind).toBe("saved");
  expect(service.current()).toBeUndefined();
});

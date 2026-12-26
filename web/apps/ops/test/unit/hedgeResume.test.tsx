import * as api from "@lpmm/contracts/operations";
import { pending } from "@lpmm/session/pending";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, expect, test } from "vitest";
import sample from "../../../../test/fixtures/operations.json";
import Operations from "../../src/live/Operations";
import { matchReview } from "../../src/live/ReviewDetails";
import { canResume, resumeCommand } from "../../src/live/resume";
import { reviewAmounts } from "../../src/live/reviewAmounts";
import { checkCase } from "../../src/live/reviewPages";
import { transactions } from "../../src/live/transactions";
import { operator, reply } from "../operator";

const order = api.reviewCase(sample.endedCase);
const scope = ["OPS_ALL_PARTIES", "OPS_ALL_ACCOUNTS", "EXTERNAL_READ", "RESUME_SENDING"];
const note = sample.hedgeResume.reason;
const signal = new AbortController().signal;
const lead = (patch = {}) => operator({ tradingLead: true, grants: scope, ...patch });
const click = (name: string) => fireEvent.click(screen.getByRole("button", { name }));
const edit = (name: string, value: string) =>
  fireEvent.change(screen.getByLabelText(name), { target: { value } });
const receipt = (operationId: string, current = {}, audit = {}, patch = {}) => ({
  ...sample.resumed,
  ...patch,
  operationId,
  current: { ...sample.resumed.current, ...current },
  audit: { ...sample.resumed.audit, operationId, ...audit },
});

afterEach(() => sessionStorage.clear());

async function open(data: unknown, client = lead()) {
  client.request.mockResolvedValueOnce(reply(data));
  render(<Operations access={client} />);
  edit("外单号", order.externalId);
  click("查询外单号");
  await screen.findByRole("region", { name: "已确认成交明细" });
  return client;
}

test("负责人重输原外单号并复核终态后才提交，请求绑定原号、版本、终态与累计成交", async () => {
  const client = await open(order);
  expect(screen.getByRole("region", { name: "复核后恢复" })).toHaveTextContent(
    "原单已撤余，还有 0.04 BTC 未成交。报价与对冲已停",
  );
  expect(screen.getByText(/^撤余已确认/)).toBeVisible();
  const check = screen.getByRole("button", { name: "复核恢复对冲" });
  edit("操作原因", note);
  expect(check).toBeDisabled();
  edit("再次输入外单号", "H-701");
  expect(check).toBeDisabled();
  edit("再次输入外单号", order.externalId);
  click("复核恢复对冲");
  const button = screen.getByRole("button", { name: "确认恢复对冲" });
  const facts = [...(button.closest(".ops-edit")?.querySelectorAll("dl.facts dt") ?? [])].map(
    (term) => [term.textContent, term.nextElementSibling?.textContent],
  );
  expect(Object.fromEntries(facts)).toMatchObject({
    原外单: "H-7016",
    场所原号: "H-demo-7016",
    版本: "5",
    "场所 / 账户": "SPOT-A / A-01",
    终态: "已撤余",
    累计成交: "0.06 BTC",
    未成交: "0.04 BTC",
    操作原因: note,
  });
  expect(client.request).toHaveBeenCalledTimes(1);
  client.request.mockImplementationOnce(async (_path, input) =>
    reply(receipt(JSON.parse(input?.body ?? "{}").operationId)),
  );
  fireEvent.click(button);
  expect(await screen.findByText(/系统会按当前持仓另算新单，原单不会重发/)).toBeVisible();
  const [path, input] = client.request.mock.calls[1] ?? [];
  expect(path).toBe("/external-orders/H-7016/resume");
  expect(JSON.parse(input?.body ?? "{}")).toEqual({
    ...sample.hedgeResume,
    operationId: expect.any(String),
  });
  expect(sessionStorage.length).toBe(0);
});

test("拒单按场所拒绝提示，已确认的终态不再给出入口", async () => {
  await open({
    ...order,
    confirmed: "0",
    released: "0.10",
    fills: [],
    resume: { status: "REQUIRED", terminal: "REJECTED" },
  });
  expect(screen.getByRole("region", { name: "复核后恢复" })).toHaveTextContent(
    "原单场所拒绝，还有 0.10 BTC 未成交",
  );
  expect(screen.getByText(/^场所已拒绝/)).toBeVisible();
  expect(screen.queryByText(/^撤余已确认/)).toBeNull();
});
test("已确认的终态不再给出入口，不需恢复的外单不提示", async () => {
  await open({ ...order, resume: { status: "CONFIRMED", terminal: "CANCELED" } });
  expect(screen.getByText(/本次终态已确认恢复/)).toBeVisible();
  expect(screen.queryByLabelText("再次输入外单号")).toBeNull();
  expect(() =>
    resumeCommand({ ...order, resume: { status: "CONFIRMED", terminal: "CANCELED" } }, note),
  ).toThrow();
  expect(() => resumeCommand({ ...order, resume: undefined }, note)).toThrow();
});

const trade = (fillId: string, quantity: string, comparison = "SAME") => ({
  fillId,
  quantity,
  price: "70000",
  fee: "0",
  feeAsset: "",
  at: "2026-12-12T12:59:00.000Z",
  comparison,
});
const statement = (status: string, filled: string, ...added: ReturnType<typeof trade>[]) => ({
  proof: "V-late",
  checkedAt: order.asOf,
  preview: {
    remoteId: "remote-7016",
    status,
    filled,
    at: "2026-12-12T12:59:50.000Z",
    fills: [
      trade("E-418", "0.04"),
      { ...trade("E-419", "0.02"), price: "69999", at: "2026-12-12T12:59:30.000Z" },
      ...added,
    ],
  },
});

test("补记后全部成交的原单仍须确认，提示已无未成交，提交终态为全部成交", async () => {
  const full = {
    ...order,
    requested: "0.06",
    released: "0",
    state: "FILLED",
    resume: { status: "REQUIRED", terminal: "FILLED" },
  };
  await open(full);
  expect(screen.getByRole("region", { name: "复核后恢复" })).toHaveTextContent(
    "原单补记后全部成交，已无未成交。报价与对冲已停，等待确认恢复。",
  );
  expect(resumeCommand(api.reviewCase(full), note).input).toMatchObject({
    terminal: "FILLED",
    filled: "0.06",
  });
  // Neither the state nor the rest may contradict that end.
  expect(() => api.reviewCase({ ...full, state: "CANCELLED" })).toThrow();
  expect(() => api.reviewCase({ ...order, state: "FILLED" })).toThrow();
  const rest = api.reviewCase({ ...full, requested: "0.10", released: "0.04" });
  expect(() => checkCase(rest, rest.externalId)).toThrow();
});

test("兑换外单只说兑换对冲已停，共用账户时才涉及机构报价", async () => {
  await open({ ...order, pair: "USDT/USD" });
  const box = screen.getByRole("region", { name: "复核后恢复" });
  expect(box).toHaveTextContent(
    "未成交。兑换对冲已停，等待确认恢复。与机构共用账户时，机构报价也已停。",
  );
  expect(box).not.toHaveTextContent("报价与对冲已停");
});

test("未确认的外单说明系统会再查，也可以走人工凭据", async () => {
  const guide = /按原单号查到一致的结果后会自动更新.*由核验人导入场所凭据，再由另一人在本页核查/;
  await open({ ...order, state: "UNVERIFIED", reason: "STATE_REGRESSION", resume: undefined });
  expect(screen.getByText(guide)).toBeVisible();
  cleanup();
  await open(order);
  expect(screen.queryByText(guide)).toBeNull();
});
test("终态之后的凭据成交更多时可以补记", async () => {
  const late = { ...order, ...statement("CANCELED", "0.09", trade("E-420", "0.03", "NEW")) };
  await open(late, lead({ grants: [...scope, "EXTERNAL_REVIEW"] }));
  expect(screen.getByRole("region", { name: "复核后恢复" })).toBeVisible();
  edit("场所凭据编号", "V-late");
  for (const reason of screen.getAllByLabelText("操作原因"))
    fireEvent.change(reason, { target: { value: note } });
  click("复核凭据核查");
  const panel = screen.getByRole("button", { name: "确认凭据核查" }).closest(".ops-edit");
  expect(panel).toHaveTextContent("1 笔 · 0.03 BTC");
  expect(panel).toHaveTextContent("仅计新成交，以核查回执为准。");
});
test("终态之后的凭据没有更多成交时不能重新核查", async () => {
  await open(
    { ...order, ...statement("CANCELED", "0.06") },
    lead({ grants: [...scope, "EXTERNAL_REVIEW"] }),
  );
  expect(screen.queryByLabelText("场所凭据编号")).toBeNull();
});
test("补记数量不得超过原单未成交数量", () => {
  const check = (quantity: string, filled: string) => {
    const row = api.reviewCase({
      ...order,
      ...statement("FILLED", filled, trade("E-420", quantity, "NEW")),
    });
    return reviewAmounts(matchReview(row));
  };
  expect(check("0.04", "0.1").conflict).toBe(false);
  expect(check("0.05", "0.11")).toMatchObject({
    conflict: true,
    facts: expect.arrayContaining([["核查提示", "新增数量超过未成交数量，仅核实凭据。"]]),
  });
});
test("缺少负责人身份、任一范围或恢复授权时没有入口，也不能提交或查回", async () => {
  expect(canResume(lead())).toBe(true);
  const command = resumeCommand(order, note);
  for (const patch of [
    { tradingLead: false },
    { role: "ops-reader" as const },
    ...scope.map((missing) => ({ grants: scope.filter((grant) => grant !== missing) })),
  ]) {
    const client = lead(patch);
    expect(canResume(client)).toBe(false);
    expect(() => transactions(client).submit(command)).toThrow("缺少操作授权");
    pending(client.profile, "operations").reserve("resume-01", "review");
    expect(() => transactions(client).inspect(signal)).toThrow("授权已失效");
    expect(client.request).not.toHaveBeenCalled();
    sessionStorage.clear();
  }
  await open(order, lead({ tradingLead: false }));
  expect(screen.getByText("请由有恢复发送权限的交易台负责人确认。")).toBeVisible();
  expect(screen.queryByLabelText("再次输入外单号")).toBeNull();
});

test("恢复回执须与原单、版本、终态和累计成交一致，不符时锁住原操作号", async () => {
  const command = resumeCommand(order, note);
  const rejected = { resume: { status: "CONFIRMED", terminal: "REJECTED" } };
  const review = { kind: "EXTERNAL_REVIEW", newValue: "CANCELLED" };
  for (const [current, audit, patch] of [
    [{ externalId: "H-9" }, { resourceId: "H-9" }],
    [{ externalId: "H-9" }, {}],
    [{ clientId: "H-other" }, {}],
    [{ revision: "6" }, { version: "6" }],
    [{}, { version: "6" }],
    [rejected, { oldValue: "REJECTED" }],
    [rejected, {}],
    [{ confirmed: "0.04", released: "0.06", fills: order.fills.slice(0, 1) }, {}],
    [{ resume: { status: "REQUIRED", terminal: "CANCELED" } }, {}],
    [{ resume: undefined }, {}],
    [{}, { newValue: "CANCELLED" }],
    [{}, { oldValue: "REJECTED" }],
    [{}, { resourceId: "H-9" }],
    [{}, { section: "controls" }],
    [{}, {}, { status: "DUPLICATE" }],
    [{}, review],
  ] as const) {
    const client = lead(),
      gateway = transactions(client);
    client.request.mockImplementationOnce(async (_path, input) =>
      reply(receipt(JSON.parse(input?.body ?? "{}").operationId, current, audit, patch)),
    );
    const result = await gateway.submit(command);
    expect(result.kind, JSON.stringify([current, audit, patch])).toBe("unknown");
    expect(gateway.current()).toEqual(result.pointer);
    sessionStorage.clear();
  }
  const {
    clientId: _clientId,
    preview: _preview,
    resume: _resume,
    ...legacy
  } = sample.resumed.current;
  const client = lead();
  client.request.mockImplementationOnce(async (_path, input) => {
    const row = receipt(JSON.parse(input?.body ?? "{}").operationId);
    return reply({ ...row, current: legacy });
  });
  expect((await transactions(client).submit(command)).kind).toBe("unknown");
});
test("核查凭据的提交不能用恢复回执解锁", async () => {
  const client = lead({ grants: [...scope, "EXTERNAL_REVIEW"] });
  client.request.mockImplementationOnce(async (_path, input) =>
    reply(receipt(JSON.parse(input?.body ?? "{}").operationId)),
  );
  const { operationId: _operationId, ...input } = api.review(sample.review);
  const result = await transactions(client).submit({
    kind: "review",
    externalId: order.externalId,
    clientId: order.clientId,
    input: { ...input, expectedVersion: "4" },
  });
  expect(result.kind).toBe("unknown");
});

test("结果未知只按原操作号查回，不重复提交；明确拒绝说明原因", async () => {
  const client = lead(),
    gateway = transactions(client),
    command = resumeCommand(order, note);
  client.request.mockRejectedValueOnce(Error());
  const { pointer } = await gateway.submit(command);
  expect(() => gateway.submit(command)).toThrow("先核查原操作");
  client.request.mockResolvedValueOnce(reply(receipt(pointer.operationId)));
  const found = await gateway.inspect(signal);
  expect(found).toMatchObject({ kind: "saved", message: expect.stringContaining("另算新单") });
  expect(client.request.mock.calls[1]?.[0]).toBe(`/operations/${pointer.operationId}`);
  expect(gateway.current()).toBeUndefined();
  for (const [status, code, message] of [
    [409, "VERSION_CONFLICT", /./],
    [409, "ALREADY_RESUMED", /已经确认过/],
    [422, "TERMINAL_UNCONFIRMED", /尚未核实，未恢复/],
    [422, "SECOND_REVIEWER_REQUIRED", /另一位负责人/],
  ] as const) {
    client.request.mockResolvedValueOnce(reply({ code, requestId: "r-1" }, status));
    expect(await gateway.submit(command)).toMatchObject({
      kind: "rejected",
      message: expect.stringMatching(message),
    });
    expect(gateway.current()).toBeUndefined();
  }
  expect(() => gateway.submit({ ...command, externalId: "../H-1" })).toThrow();
});

test("恢复状态只能出现在已终结且仍有未成交的外单", () => {
  checkCase(order, order.externalId);
  for (const state of ["OPEN", "UNVERIFIED"])
    expect(() => api.reviewCase({ ...order, state })).toThrow();
  for (const terminal of ["FILLED", "UNKNOWN"])
    expect(() => api.reviewCase({ ...order, resume: { status: "REQUIRED", terminal } })).toThrow();
  const held = api.reviewCase({ ...order, held: "0.01", released: "0.03", sendable: null });
  expect(() => checkCase(held, held.externalId)).toThrow();
  const full = api.reviewCase({
    ...order,
    requested: "0.06",
    released: "0",
  });
  expect(() => checkCase(full, full.externalId)).toThrow();
});

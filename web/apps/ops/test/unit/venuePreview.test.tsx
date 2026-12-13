import * as api from "@lpmm/contracts/operations";
import { fireEvent, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, test } from "vitest";
import sample from "../../../../test/fixtures/operations.json";
import { wide } from "../../../../test/opsBusiness";
import Operations from "../../src/live/Operations";
import { checkCase } from "../../src/live/Review";
import { operator, reply } from "../operator";

const row = sample.reviewCase;
const observed = row.preview;
const [original, next] = observed.fills as [
  (typeof observed.fills)[number],
  (typeof observed.fills)[number],
];
const validate = (data: unknown) => checkCase(api.reviewCase(data), row.externalId);
const missing = { ...row, preview: null, checkedAt: null, proof: "" };

afterEach(() => sessionStorage.clear());
test("外单查询必须同时提供原号、查证时间和场所快照，历史回执仅兼容同时缺失的两个旧字段", () => {
  const { preview, clientId, ...old } = row;
  expect(sample.trace.legs[0]?.external[0]?.fills).toEqual(row.fills);
  expect(sample.reviewed.current.fills[0]).toEqual(row.fills[0]);
  validate(row);
  validate(missing);
  expect(api.reviewed({ ...sample.reviewed, current: old }).current).toEqual(old);
  for (const current of [
    { ...old, preview },
    { ...old, clientId },
  ]) {
    expect(() => api.reviewed({ ...sample.reviewed, current })).toThrow();
    expect(() => validate(current)).toThrow();
  }
  for (const body of [
    old,
    { ...row, clientId: "" },
    { ...row, proof: "" },
    { ...row, checkedAt: null },
    { ...row, preview: null },
    { ...missing, checkedAt: row.checkedAt },
    { ...missing, proof: row.proof },
    { ...row, preview: { ...preview, verifier: "private" } },
  ])
    expect(() => validate(body)).toThrow();
});

test("场所累计量按十进制核足全部逐笔，同号重复、费用缺币、状态不符均阻止核查", () => {
  const check = (patch: Record<string, unknown>) =>
    validate({ ...row, preview: { ...observed, ...patch } });
  for (const change of [
    { remoteId: "" },
    { status: "UNKNOWN" },
    { status: "ACCEPTED" },
    { status: "REJECTED" },
    { status: "FILLED" },
    { at: row.checkedAt.slice(0, -1) },
    { filled: "0.060000000000000001" },
    { fills: [original] },
    { fills: [original, { ...next, fillId: original.fillId }] },
    { fills: [original, { ...next, feeAsset: "" }] },
    { fills: [{ ...original, feeAsset: "BTC" }, next] },
    { fills: [original, { ...next, fee: "-1" }] },
    { fills: [original, { ...next, fee: "0.000020" }] },
    { fills: [original, { ...next, price: "69999.0" }] },
    { fills: [original, { ...next, price: "0" }] },
    { fills: [original, { ...next, quantity: "0.020" }] },
    { filled: "0.060" },
    { filled: "0.1", fills: [{ ...next, quantity: "0.1" }] },
    { filled: "0", fills: [] },
    { status: "CANCELED", filled: "0.1", fills: [{ ...next, quantity: "0.1" }] },
    {
      status: "FILLED",
      filled: "0.100000000000000001",
      fills: [{ ...next, quantity: "0.100000000000000001" }],
    },
  ])
    expect(() => check(change)).toThrow();
  for (const status of ["CANCELED", "ACCEPTED", "REJECTED"])
    check({ status, filled: "0", fills: [] });
  check({ status: "CANCELED" });
  check({ status: "FILLED", filled: "0.1", fills: [{ ...next, quantity: "0.1" }] });
  check({
    status: "PARTIAL",
    filled: "0.099999999999999999",
    fills: [{ ...next, quantity: "0.099999999999999999" }],
  });
  expect(() => validate({ ...row, fills: [] })).toThrow();
  // A contradictory *source* remains inspectable, independently of the posted history.
  check({ fills: [{ ...original, price: "69000" }, next] });
});

async function show(data: unknown, readonly = false) {
  const client = operator({
    role: readonly ? "ops-reader" : "operator",
    grants: [...wide, "EXTERNAL_READ", "EXTERNAL_REVIEW"],
  });
  client.request.mockResolvedValueOnce(reply(data));
  const user = userEvent.setup();
  render(<Operations access={client} />);
  fireEvent.change(screen.getByLabelText("外单号"), { target: { value: row.externalId } });
  await user.click(screen.getByRole("button", { name: "查询外单号" }));
  return { user, client };
}

test("核查确认前完整对照同号成交、手续费与时间，点击复核不入账", async () => {
  const { user, client } = await show(row);
  const observedPanel = await screen.findByRole("region", { name: "待核查成交明细" });
  const posted = screen.getByRole("region", { name: "已确认成交明细" });
  expect(posted).toHaveTextContent("V-417");
  expect(posted).not.toHaveTextContent("E-419");
  expect(screen.getByText(row.clientId)).toBeVisible();
  for (const value of [
    "尚未入账",
    observed.remoteId,
    "部分成交",
    "V-418",
    "0.06 BTC",
    "2026-12-12 12:59:40.000 UTC",
  ])
    expect(observedPanel).toHaveTextContent(value);
  const trades = observedPanel.querySelectorAll(".live-note");
  expect(trades).toHaveLength(2);
  for (const [i, contents] of [
    ["E-418", "0.04 BTC", "70,000 USDT", "手续费0", "12:59:00.000 UTC", "已入账同号"],
    ["E-419", "0.02 BTC", "69,999 USDT", "0.00002 BTC", "12:59:30.000 UTC", "尚无同号入账"],
  ].entries())
    for (const text of contents) expect(trades.item(i)).toHaveTextContent(text);
  expect(observedPanel.querySelector("input,textarea,button")).toBeNull();
  fireEvent.change(screen.getByLabelText("场所凭据编号"), { target: { value: row.proof } });
  fireEvent.change(screen.getByLabelText("操作原因"), {
    target: { value: "核对本次场所逐笔与已入账成交" },
  });
  await user.click(screen.getByRole("button", { name: "复核凭据核查" }));
  expect(client.request).toHaveBeenCalledTimes(1);
  const confirmation = screen.getByRole("button", { name: "确认凭据核查" }).closest(".ops-edit");
  for (const text of [row.clientId, row.proof, observed.remoteId, "部分成交", "0.06 BTC"])
    expect(confirmation).toHaveTextContent(text);
  expect(observedPanel).toBeVisible();
});

test("核查人可见矛盾的独立回报，不能让新回报改写原始成交", async () => {
  await show({ ...row, preview: { ...observed, fills: [{ ...original, price: "68000" }, next] } });
  const panel = await screen.findByRole("region", { name: "待核查成交明细" });
  expect(panel).toHaveTextContent("同号成交不一致");
  expect(panel).toHaveTextContent("68,000 USDT");
  expect(screen.getByRole("region", { name: "已确认成交明细" })).toHaveTextContent(
    "70,000.00 USDT",
  );
  expect(screen.getByRole("button", { name: "复核凭据核查" })).toBeDisabled();
});

test("有凭据未成交可展示拒单，标示缺少原成交，已读权限不给执行动作", async () => {
  await show(
    { ...row, preview: { ...observed, status: "REJECTED", filled: "0", fills: [] } },
    true,
  );
  const panel = await screen.findByRole("region", { name: "待核查成交明细" });
  expect(panel).toHaveTextContent("场所拒绝");
  expect(panel).toHaveTextContent("缺少已入账成交");
  expect(within(panel).getByText("场所未返回逐笔成交。")).toBeVisible();
  expect(screen.queryByLabelText("场所凭据编号")).toBeNull();
});

test("无凭据即使操作者具有核查权限也不能提交", async () => {
  await show(missing);
  expect(await screen.findByText("已发买入")).toBeVisible();
  expect(screen.queryByRole("region", { name: "待核查成交明细" })).toBeNull();
  expect(screen.queryByLabelText("场所凭据编号")).toBeNull();
});

test("已确认和待核两处出现同号时分别比较数量、单价和成交时间", async () => {
  await show(
    { ...row, preview: { ...observed, fills: [{ ...original, at: next.at }, next] } },
    true,
  );
  expect(await screen.findByText(/同号成交不一致/)).toBeVisible();
});

test("已入账同号但数量不符须警示，不能只核对价格", async () => {
  await show({
    ...row,
    preview: { ...observed, filled: "0.05", fills: [{ ...original, quantity: "0.03" }, next] },
  });
  expect(await screen.findByText(/同号成交不一致/)).toBeVisible();
});

test("部分成交在途遇新凭据可以再核查，终态和只读账户没有核查入口", async () => {
  await show({ ...row, state: "OPEN" });
  expect(await screen.findByLabelText("场所凭据编号")).toBeVisible();
});
test("终态外单即使另有场所查询也不能从网页重新核查", async () => {
  await show({ ...row, state: "CANCELLED", held: "0", released: "0.06" });
  expect(await screen.findByText(/撤余已确认/)).toBeVisible();
  expect(screen.queryByLabelText("场所凭据编号")).toBeNull();
});
test("同一毫秒内的差异以原始数据为准，不能被相同显示值掩盖", async () => {
  await show({
    ...row,
    preview: { ...observed, fills: [{ ...original, comparison: "DIFFERENT" }, next] },
  });
  expect(await screen.findByText(/同号成交不一致/)).toBeVisible();
});
test("凭据比对标识不能把已记账的同号成交标成新成交或凭空关联", () => {
  for (const fills of [
    [{ ...original, comparison: "NEW" }, next],
    [original, { ...next, comparison: "SAME" }],
    [original, { ...next, comparison: "OTHER" }],
  ])
    expect(() => validate({ ...row, preview: { ...observed, fills } })).toThrow();
});

test("历史已入账成交没有来源或最近事件时保留未知值，不以本次凭据补写", async () => {
  await show({ ...row, lastEvent: null, fills: row.fills.map((f) => ({ ...f, proof: "" })) });
  const posted = await screen.findByRole("region", { name: "已确认成交明细" });
  expect(posted).toHaveTextContent("凭据未知");
  expect(posted).not.toHaveTextContent("V-418");
  expect(screen.getByRole("region", { name: "外单核查详情" })).toHaveTextContent("最后事件未知");
});

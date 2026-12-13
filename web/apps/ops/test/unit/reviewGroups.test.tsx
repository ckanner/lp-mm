import * as api from "@lpmm/contracts/operations";
import { pending } from "@lpmm/session/pending";
import { act, cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import {
  afterReview,
  archive,
  externalId,
  externalScope,
  largeOrder,
  part,
  required,
  reviewPath,
  reviewReason,
} from "../../../../test/reviewPages";
import Operations from "../../src/live/Operations";
import { Review } from "../../src/live/Review";
import { Archive } from "../../src/live/ReviewDetails";
import { operator, reply } from "../operator";

afterEach(() => sessionStorage.clear());

function waitFrame() {
  let resolve!: (value: ReturnType<typeof reply>) => void;
  const response = new Promise<ReturnType<typeof reply>>((done) => {
    resolve = done;
  });
  return {
    response,
    release: (value: unknown) =>
      act(async () => {
        resolve(reply(value));
        await response;
      }),
  };
}
const button = (name: string | RegExp) => screen.getByRole("button", { name });
const change = (label: string, value: string) =>
  fireEvent.change(screen.getByLabelText(label), { target: { value } });
const region = (name: string) => screen.getByRole("region", { name });
function search() {
  change("外单号", externalId);
  fireEvent.click(button("查询外单号"));
}
function app() {
  const user = operator({ grants: externalScope });
  return { user, render: () => render(<Operations access={user} />) };
}

test("只在收齐两侧后开放凭据，异序同号核对与尾组差异均按全局定位，DOM 分组有界", async () => {
  const { user, render } = app(),
    order = largeOrder(73, 51, 50),
    deferred = waitFrame();
  user.request.mockResolvedValueOnce(reply(part(order, 0))).mockReturnValueOnce(deferred.response);
  const view = render();
  search();
  expect(await screen.findByText(/已入账 50 \/ 73 笔，待核查 50 \/ 51 笔/)).toBeVisible();
  expect(screen.queryByLabelText("场所凭据编号")).toBeNull();
  expect(screen.queryByRole("region", { name: "已确认成交明细" })).toBeNull();
  await deferred.release(part(order, 50));
  expect(await screen.findByLabelText("场所凭据编号")).toBeVisible();
  expect(view.container.querySelectorAll(".live-note")).toHaveLength(20);
  const observed = region("待核查成交明细");
  expect(observed.querySelector(".live-note")).toHaveTextContent(/已入账同号/);
  expect(observed).toHaveTextContent("缺少已入账成交 22 笔");
  expect(button("上一组")).toBeDisabled();
  const jump = required(button("跳转").closest("form"));
  for (const invalid of ["1.5", "9", "0", ""]) {
    change("跳至组号", invalid);
    fireEvent.submit(jump);
    expect(screen.getByText("第 1 / 8 组")).toBeVisible();
  }
  change("跳至组号", "5");
  fireEvent.click(button("跳转"));
  expect(screen.getByText("第 5 / 8 组")).toBeVisible();
  change("跳至组号", "1");
  fireEvent.click(button("跳转"));
  fireEvent.click(button("下一组"));
  expect(screen.getByText("第 2 / 8 组")).toBeVisible();
  fireEvent.click(button("上一组"));
  expect(screen.getByText("第 1 / 8 组")).toBeVisible();
  fireEvent.click(button(/定位首笔同号差异/));
  expect(screen.getByText("第 6 / 8 组")).toBeVisible();
  expect(observed.querySelector(".live-note")).toHaveTextContent(/同号成交不一致/);
  expect(observed.querySelector(".live-note")).toHaveFocus();
  const original = observed.querySelector(".review-original");
  expect(original).toHaveTextContent("原入账单价70,000 USDT");
  expect(original).toHaveTextContent("原凭据P-01");
  fireEvent.click(button("末组"));
  expect(screen.getByText("第 8 / 8 组")).toBeVisible();
  expect(observed).toHaveTextContent("待核查成交已在前组列完");
  expect(view.container.querySelectorAll(".live-note")).toHaveLength(3);
  expect(button("下一组")).toBeDisabled();
  fireEvent.click(button(/定位首笔缺失/));
  expect(region("已确认成交明细").querySelector(".live-note")).toHaveFocus();
  expect(region("已确认成交明细").querySelector(".live-note")).toHaveTextContent(
    "本次回报未提供该成交",
  );
  change("操作原因", reviewReason);
  change("场所凭据编号", order.proof);
  fireEvent.click(button("复核凭据核查"));
  expect(button("确认凭据核查")).toBeEnabled();
  expect(user.request.mock.calls).toHaveLength(2);
});

test("实时翻页遇新版本或错单只允许重读首页，没有残留确认框", async () => {
  const { user, render } = app(),
    order = largeOrder(12, 51);
  const head = part(order, 0),
    end = part(order, 50);
  user.request
    .mockResolvedValueOnce(reply(head))
    .mockResolvedValueOnce(reply({ code: "VERSION_CONFLICT", requestId: "R-2" }, 409))
    .mockResolvedValueOnce(reply(head))
    .mockResolvedValueOnce(reply({ ...end, externalId: "H-9" }))
    .mockResolvedValueOnce(reply(head))
    .mockResolvedValueOnce(reply(end));
  render();
  search();
  expect(await screen.findByRole("alert")).toHaveTextContent("外单或查证凭据已变化");
  expect(screen.queryByText("已发买入")).toBeNull();
  fireEvent.click(button("重读外单"));
  expect(await screen.findByText(/外单信息不完整/)).toBeVisible();
  expect(screen.queryByLabelText("场所凭据编号")).toBeNull();
  fireEvent.click(button("重读外单"));
  await screen.findByLabelText("场所凭据编号");
  fireEvent.click(button("末组"));
  expect(region("已确认成交明细")).toHaveTextContent("已入账成交已在前组列完");
  expect(region("待核查成交明细")).toHaveTextContent("尚无同号入账");
  const cursor = head.page.nextCursor;
  expect(user.request.mock.calls.map(([, o]) => o?.query?.get("cursor"))).toEqual([
    null,
    cursor,
    null,
    cursor,
    null,
    cursor,
  ]);
});

test("删改外单号立即取消读取，迟到末页既不展示也不授权写入", async () => {
  const { user, render } = app(),
    order = largeOrder(11, 51),
    deferred = waitFrame();
  user.request
    .mockResolvedValueOnce(reply(part(order, 0)))
    .mockReturnValueOnce(deferred.response)
    .mockResolvedValueOnce(reply({ ...largeOrder(1, null), externalId: "H-12", side: "SELL" }));
  render();
  search();
  await screen.findByText(/已入账 11/);
  const signal = required(user.request.mock.calls[1]?.[1]?.signal);
  change("外单号", "H-12");
  expect(signal.aborted).toBe(true);
  fireEvent.click(button("查询外单号"));
  await screen.findByText("已发卖出");
  await deferred.release(part(order, 50));
  expect(screen.getByText("已发卖出")).toBeVisible();
  expect(screen.queryByLabelText("场所凭据编号")).toBeNull();
  expect(screen.queryByRole("alert")).toBeNull();
});

test("授权失效时单独挂载核查组件也不能拉取记录", async () => {
  const access = operator({ grants: ["EXTERNAL_READ"] });
  render(<Review desk={{ access, target: externalId, open: vi.fn(), submit: vi.fn() }} />);
  expect(await screen.findByRole("alert")).toHaveTextContent("权限");
  expect(access.request).not.toHaveBeenCalled();
});

test("历史读取未齐前只显示进度，归档可核实当时版本，实时页维持独立快照", async () => {
  const { user, render } = app(),
    key = "review-interval",
    order = largeOrder(54, null),
    deferred = waitFrame();
  pending(user.profile, "operations").reserve(key, "review");
  user.request
    .mockResolvedValueOnce(reply(archive(order, 0, key)))
    .mockReturnValueOnce(deferred.response)
    .mockResolvedValueOnce(reply({ ...largeOrder(55, null), revision: "8", lastEvent: null }));
  render();
  fireEvent.click(button("查询原操作"));
  await screen.findByText(/正在核查操作回执.*已入账 50/);
  expect(screen.queryByText(/已核实操作回执/)).toBeNull();
  expect(sessionStorage.length).toBe(1);
  await deferred.release(archive(order, 50, key));
  await screen.findByText("版本 8");
  expect(region("外单核查详情")).toHaveTextContent("最后事件未知");
  expect(sessionStorage.length).toBe(0);
  const summary = screen.getByText(/查看原核查回执/);
  fireEvent.click(summary);
  const history = within(required(summary.parentElement));
  expect(await history.findByText(/申请当时/)).toBeVisible();
  expect(history.getByText(order.clientId)).toBeVisible();
  expect(history.getByRole("region", { name: "已确认成交明细" })).toHaveTextContent("54 笔");
  expect(region("外单核查详情")).toHaveTextContent("55 笔");
  expect(history.queryByRole("textbox")).toBeNull();
  fireEvent.click(history.getByRole("button", { name: "末组" }));
  expect(
    history.getByRole("region", { name: "已确认成交明细" }).querySelectorAll(".live-note"),
  ).toHaveLength(4);
  expect(user.request.mock.calls.map(([path]) => path)).toEqual([
    `/operations/${key}`,
    `/operations/${key}`,
    reviewPath,
  ]);
});

test("旧件归档标明历史缺项，浏览归档不会重开核查", async () => {
  const order = largeOrder(12, null),
    { clientId: _id, preview: _preview, ...old } = order;
  render(<Archive receipt={api.reviewed({ ...archive(order, 0, "R-7"), current: old })} />);
  fireEvent.click(screen.getByText(/查看原核查回执/));
  expect(await screen.findByText(/旧回执未附场所原号和待核明细/)).toBeVisible();
  expect(screen.queryByLabelText("场所凭据编号")).toBeNull();
});

test("提交成功后中途卸载也只保留原号，不能用迟到的归档解除新会话锁", async () => {
  const { user, render } = app(),
    before = largeOrder(1, 52),
    order = afterReview(before),
    deferred = waitFrame();
  let key = "";
  user.request
    .mockResolvedValueOnce(reply(before))
    .mockImplementationOnce(async (_, opts) => {
      key = JSON.parse(required(opts?.body)).operationId;
      return reply(archive(order, 0, key));
    })
    .mockReturnValueOnce(deferred.response);
  render();
  search();
  await screen.findByLabelText("场所凭据编号");
  change("操作原因", reviewReason);
  change("场所凭据编号", required(before.proof));
  fireEvent.click(button("复核凭据核查"));
  fireEvent.click(button("确认凭据核查"));
  await screen.findByText(/正在核查操作回执.*已入账 50/);
  cleanup();
  await deferred.release(archive(order, 50, key));
  expect(Object.values(sessionStorage)).toEqual([JSON.stringify([key, "review"])]);
  render();
  expect(button("查询原操作")).toBeVisible();
  expect(user.request.mock.calls.filter(([, options]) => options?.body)).toHaveLength(1);
});

test("同号只差原始费用仍提示对照，缺最初凭据时不得以后续凭据冒充", async () => {
  const { user, render } = app();
  const order = largeOrder(55, 55);
  const incoming = required(order.preview?.fills.at(-1));
  incoming.fee = "0.00001";
  incoming.feeAsset = "BTC";
  incoming.comparison = "DIFFERENT";
  required(order.fills[0]).proof = "";
  user.request
    .mockResolvedValueOnce(reply(part(order, 0)))
    .mockResolvedValueOnce(reply(part(order, 50)));
  render();
  search();
  fireEvent.click(await screen.findByRole("button", { name: /定位首笔同号差异/ }));
  const detail = region("待核查成交明细");
  expect(detail).toHaveTextContent("手续费0.00001 BTC");
  expect(detail.querySelector(".live-note:last-child")).toHaveFocus();
  expect(detail.querySelector(".review-original")).toHaveTextContent("原凭据未知");
});

test("主动停止续读立即可查原号，旧请求迟到不终止新的查询", async () => {
  const { user, render } = app(),
    key = "review-interrupt",
    order = largeOrder(54, null),
    firstRead = waitFrame(),
    secondRead = waitFrame();
  pending(user.profile, "operations").reserve(key, "review");
  const head = archive(order, 0, key);
  const end = archive(order, 50, key);
  user.request
    .mockResolvedValueOnce(reply(head))
    .mockReturnValueOnce(firstRead.response)
    .mockResolvedValueOnce(reply(head))
    .mockReturnValueOnce(secondRead.response)
    .mockResolvedValueOnce(reply({ ...largeOrder(55, null), revision: "8" }));
  render();
  fireEvent.click(button("查询原操作"));
  fireEvent.click(await screen.findByRole("button", { name: "停止续读，保留原号" }));
  expect(required(user.request.mock.calls[1]?.[1]?.signal).aborted).toBe(true);
  expect(sessionStorage.length).toBe(1);
  fireEvent.click(button("查询原操作"));
  await screen.findByText(/正在核查操作回执.*已入账 50/);
  await firstRead.release(end);
  expect(button("停止续读，保留原号")).toBeVisible();
  expect(sessionStorage.length).toBe(1);
  expect(user.request.mock.calls[2]?.[1]?.query).toBeUndefined();
  expect(screen.queryByText(/查看原核查回执/)).toBeNull();
  await secondRead.release(end);
  await screen.findByText("版本 8");
  expect(sessionStorage.length).toBe(0);
  expect(user.request.mock.calls.map(([path]) => path)).toEqual([
    ...Array(4).fill(`/operations/${key}`),
    reviewPath,
  ]);
});

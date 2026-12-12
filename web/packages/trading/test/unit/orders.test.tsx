import { journal } from "@lpmm/session/intent";
import { act, fireEvent, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, test, vi } from "vitest";
import {
  allOrders,
  confirmationCSV,
  downloadConfirmation,
  type OrdersGateway,
  orderQuery,
} from "../../src/archive";
import { Orders } from "../../src/Orders";
import { deferred, fixture, receipt } from "./fixture";

const order = receipt("C-1");
const subject = fixture().account.subject;
const button = (name: string | RegExp) => screen.getByRole("button", { name });
const detail = () => within(screen.getByRole("region", { name: "订单详情" }));
const present = (text: string) => expect(document.body).toHaveTextContent(text);
const missing = { code: "NOT_FOUND", requestId: "X" };

function setup(canDownload = true) {
  const gateway = {
    list: vi.fn<OrdersGateway["list"]>().mockResolvedValue({ items: [order], nextCursor: "next" }),
    detail: vi.fn<OrdersGateway["detail"]>().mockResolvedValue(order),
    lookup: vi.fn<OrdersGateway["lookup"]>().mockResolvedValue(order),
    confirmation: vi.fn<OrdersGateway["confirmation"]>().mockResolvedValue(confirmationCSV(order)),
  };
  const props = {
    canDownload,
    subject,
    gateway,
    name: "机构 A",
    pairs: ["BTC/USDT", "ETH/USDT"],
    authorizationVersion: "V1",
  };
  return { gateway, props, user: userEvent.setup() };
}
function files() {
  const create = vi.fn(() => "blob:test");
  const revoke = vi.fn();
  vi.stubGlobal("URL", { createObjectURL: create, revokeObjectURL: revoke });
  const click = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => {});
  return { create, revoke, click };
}
afterEach(() => {
  vi.unstubAllGlobals();
  sessionStorage.clear();
});

test("客户确认单固定十个字段，公式、跨行、目录、未批准字段和伪造下载一律失败", () => {
  const csv = confirmationCSV(order);
  expect(csv).toBe(
    "\ufefforderId,clientOrderId,fillId,quoteId,pair,side,quantity,price,amount,filledAt\r\nO-1,C-1,F-1,Q-1,BTC/USDT,BUY,0.05,70090.00,3504.50,2026-12-12T13:00:05.120Z\r\n",
  );
  for (const id of [
    "=1+1",
    "+123",
    "-SUM(A1)",
    "@A1",
    " =1",
    "\ufeff=1",
    "\t=2",
    "x\r\n=3",
    "../other",
    "A/B",
    "a,b",
    "A.xlsx",
  ]) {
    expect(() => confirmationCSV({ ...order, orderId: id })).toThrow();
  }
  const privateReceipt = { ...order, internalCost: "123" };
  expect(() => confirmationCSV(privateReceipt)).toThrow();
  const { create, revoke, click } = files();
  expect(() => downloadConfirmation(order, `${csv}=1\r\n`)).toThrow("确认单内容不一致");
  expect(() => downloadConfirmation(order, csv.replace("O-1", "O-2"))).toThrow("确认单内容不一致");
  expect(create).not.toHaveBeenCalled();
  downloadConfirmation(order, csv.slice(1));
  expect(click.mock.contexts[0]).toHaveProperty("download", "confirmation-O-1.csv");
  expect(revoke).toHaveBeenCalledWith("blob:test");
  expect(document.querySelector("a")).toBeNull();
});
test("日历使用 UTC 左闭右开端点，过大日期与逆序范围不能发送", () => {
  expect(orderQuery({ ...allOrders, start: "2024-02-29", end: "2024-02-29" }, "")).toMatchObject({
    from: "2024-02-29T00:00:00.000Z",
    to: "2024-03-01T00:00:00.000Z",
  });
  expect(() => orderQuery({ ...allOrders, end: "9999-12-31" }, "")).toThrow();
  for (const day of ["2026-02-29", "2024-04-31", "0000-01-01", "abcd"]) {
    expect(() => orderQuery({ ...allOrders, start: day }, "")).toThrow();
    expect(() => orderQuery({ ...allOrders, end: day }, "")).toThrow();
  }
});
test("筛选归首页，游标前后翻页沿用已提交筛选，查询原号防止路径替换", async () => {
  const { gateway, user, props } = setup();
  render(<Orders {...props} />);
  await screen.findByText("O-1");
  await user.click(button("下一页"));
  expect(gateway.list.mock.calls.at(-1)?.[0].cursor).toBe("next");
  await user.click(button("上一页"));
  expect(gateway.list.mock.calls.at(-1)?.[0].cursor).toBe("");
  await user.selectOptions(screen.getByLabelText("交易币对"), "ETH/USDT");
  fireEvent.change(screen.getByLabelText("开始日期"), { target: { value: "2026-12-12" } });
  fireEvent.change(screen.getByLabelText("结束日期"), { target: { value: "2026-12-11" } });
  await user.click(button("筛选"));
  present("结束日期不能早于开始日期");
  expect(gateway.list).toHaveBeenCalledTimes(3);
  fireEvent.change(screen.getByLabelText("结束日期"), { target: { value: "2026-12-12" } });
  gateway.list.mockResolvedValueOnce({ items: [], nextCursor: "" });
  await user.click(button("筛选"));
  expect(gateway.list.mock.calls.at(-1)?.[0]).toEqual({
    pair: "ETH/USDT",
    cursor: "",
    from: "2026-12-12T00:00:00.000Z",
    to: "2026-12-13T00:00:00.000Z",
    limit: 5,
  });
  present("暂无匹配");
  await user.click(button("重置"));
  expect(gateway.list.mock.calls.at(-1)?.[0].pair).toBe("");
  const id = screen.getByRole("textbox");
  await user.type(id, "../other");
  const form = id.closest("form");
  if (!form) throw Error("缺少查证表单");
  fireEvent.submit(form);
  expect(gateway.lookup).not.toHaveBeenCalled();
  await user.clear(id);
  await user.type(id, "C-1{Enter}");
  expect(gateway.lookup).toHaveBeenCalledTimes(1);
  expect(detail().getByText("C-1")).toBeVisible();
});
test("查空、错号和限频保留原锁，只有同号回执可解锁", async () => {
  const { gateway, user, props } = setup();
  const ledger = journal(subject);
  ledger.reserve("C-1");
  gateway.lookup
    .mockResolvedValueOnce(missing)
    .mockResolvedValueOnce(receipt("C-OTHER"))
    .mockResolvedValueOnce({ code: "RATE_LIMITED", requestId: "X" });
  render(<Orders {...props} />);
  expect(screen.getByRole("textbox")).toHaveAttribute("readonly");
  for (let step = 0; step < 3; step++) {
    await user.click(button("查询原单"));
    expect(ledger.pending()).toBe("C-1");
    expect(gateway.list).not.toHaveBeenCalled();
    expect(document.body).not.toHaveTextContent("C-OTHER");
  }
  await user.click(button("查询原单"));
  expect(ledger.pending()).toBeNull();
  expect(detail().getByText("F-1")).toBeVisible();
});
test("离开交易后收到原单明确拒绝，成交记录结束待查，放弃旧的在途读取", async () => {
  const { gateway, user, props } = setup();
  const ledger = journal(subject);
  ledger.reserve("C-1");
  const pending = deferred<typeof order>();
  gateway.lookup.mockReturnValueOnce(pending.promise);
  render(<Orders {...props} />);
  await user.click(button("查询原单"));
  act(() => ledger.reject("OTHER"));
  expect(screen.getByRole("textbox")).toHaveAttribute("readonly");
  await act(async () => ledger.reject("C-1"));
  await act(async () => pending.resolve(order));
  expect(screen.getByRole("textbox")).not.toHaveAttribute("readonly");
  expect(screen.getByRole("textbox")).toHaveValue("");
  expect(gateway.list).toHaveBeenCalledTimes(1);
  expect(detail().getByText("请选择订单号")).toBeVisible();
});
test("损坏的本地待查记录不进入查询", () => {
  const { gateway, props } = setup();
  vi.spyOn(Storage.prototype, "getItem").mockImplementationOnce(() => {
    throw new Error("blocked");
  });
  render(<Orders {...props} />);
  present("无法恢复待查编号");
  expect(gateway.list).not.toHaveBeenCalled();
});
test("只读无导出权限，不展示非选定订单", async () => {
  const { gateway, user, props } = setup(false);
  gateway.detail.mockResolvedValueOnce({ ...order, orderId: "O-2" });
  render(<Orders {...props} />);
  await user.click(await screen.findByText("O-1"));
  present("尚未查到");
  expect(document.body).not.toHaveTextContent("O-2");
  await user.click(button("O-1"));
  present("当前账户仅可查看订单");
  expect(screen.queryByText(/下载/)).toBeNull();
  expect(gateway.confirmation).not.toHaveBeenCalled();
});
test("下载时重新请求，响应不符拒绝保存，权限撤销清空列表与详情", async () => {
  const { gateway, user, props } = setup();
  render(<Orders {...props} />);
  await user.click(await screen.findByText("O-1"));
  const { create } = files();
  gateway.confirmation.mockResolvedValueOnce("forged");
  await user.click(button(/下载确认单/));
  expect(create).not.toHaveBeenCalled();
  present("无法核验返回内容");
  await user.click(button(/下载确认单/));
  present("确认单下载已开始");
  expect(create).toHaveBeenCalledTimes(1);
  gateway.confirmation.mockResolvedValueOnce({ code: "FORBIDDEN", requestId: "X" });
  await user.click(button(/下载确认单/));
  expect(create).toHaveBeenCalledTimes(1);
  present("无权访问成交记录");
  expect(screen.queryByText("O-1")).toBeNull();
});
test.each(["resolve", "reject"])("授权版本更换取消在途文件，忽略旧响应 %s", async (mode) => {
  const { gateway, user, props } = setup();
  const wait = deferred<string>();
  gateway.confirmation.mockReturnValueOnce(wait.promise);
  const view = render(<Orders {...props} />);
  await user.click(await screen.findByText("O-1"));
  const { create } = files();
  await user.click(button(/下载确认单/));
  gateway.list.mockResolvedValueOnce({ code: "UNAUTHENTICATED", requestId: "X" });
  view.rerender(<Orders {...props} authorizationVersion="V2" />);
  expect(gateway.confirmation.mock.calls[0]?.[1].aborted).toBe(true);
  await act(async () => {
    if (mode === "resolve") wait.resolve(confirmationCSV(order));
    else wait.reject(new Error("late"));
  });
  present("无权访问成交记录");
  expect(create).not.toHaveBeenCalled();
  expect(document.body).not.toHaveTextContent("O-1");
});

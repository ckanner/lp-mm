import type { Quote } from "@lpmm/contracts";
import { journal } from "@lpmm/session/intent";
import { act, fireEvent, render, renderHook, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, test, vi } from "vitest";
import { ResultPanel } from "../../src/Common";
import { Customer } from "../../src/Customer";
import { Dealer } from "../../src/Dealer";
import { useTrade } from "../../src/trade";
import { deferred, fixture, market, quote, receipt, request } from "./fixture";

afterEach(() => {
  sessionStorage.clear();
  vi.useRealTimers();
});
const button = (name: string | RegExp) => screen.getByRole("button", { name });
const present = (text: string) => expect(document.body).toHaveTextContent(text);

test("询价流授权范围更新后不保留原机构。点档和改草稿不请求核价或成交", async () => {
  const a = fixture(),
    b = fixture("B");
  const user = userEvent.setup();
  const view = render(<Dealer inquiries={[a.inquiry, b.inquiry]} />);
  await user.click(button(/卖 2/));
  const box = screen.getByRole("textbox");
  expect(box).toHaveValue("0.10");
  expect(a.gateway.quote).not.toHaveBeenCalled();
  expect(a.gateway.place).not.toHaveBeenCalled();
  await user.click(button("生成客户报价"));
  expect(a.gateway.quote.mock.calls[0]?.[0]).toEqual({ ...request, quantity: "0.10" });
  expect(button("确认买入 BTC")).toBeEnabled();
  await user.click(button("卖出"));
  present("本次应收");
  expect(screen.queryByText(/已核单价/)).toBeNull();
  await user.clear(box);
  await user.type(box, "1e2");
  expect(button("生成客户报价")).toBeDisabled();
  expect(box).toBeInvalid();
  await user.click(button(/买 1/));
  expect(box).toHaveValue("0.05");
  await user.click(button(/机构 B/));
  view.rerender(<Dealer inquiries={[a.inquiry]} />);
  expect(document.body).not.toHaveTextContent("机构 B");
  view.rerender(<Dealer inquiries={[]} />);
  present("暂无可用询价");
});
test("前次核价延迟返回只能丢弃，切机构、改量和重试均不复用原价", async () => {
  const a = fixture(),
    b = fixture("B");
  const delayed = deferred<Quote>();
  a.gateway.quote.mockReturnValueOnce(delayed.promise);
  const user = userEvent.setup();
  render(<Dealer inquiries={[a.inquiry, { ...b.inquiry, internal: true }]} />);
  await user.click(button("生成客户报价"));
  expect(button("正在核价")).toBeDisabled();
  await user.click(button(/机构 B/));
  expect(a.gateway.quote.mock.calls[0]?.[1].aborted).toBe(true);
  await act(async () => delayed.resolve(quote));
  expect(screen.queryByText(/已核单价/)).toBeNull();
  await user.click(button("生成内部报价"));
  await user.clear(screen.getByRole("textbox"));
  expect(screen.queryByText(/已核单价/)).toBeNull();
  expect(a.gateway.place).not.toHaveBeenCalled();
  expect(b.gateway.place).not.toHaveBeenCalled();
});
test("正式报价数量不足禁确认，授权报价失效后只能重新核价", async () => {
  vi.useFakeTimers();
  const { inquiry, gateway } = fixture();
  gateway.quote.mockResolvedValueOnce({ ...quote, levels: [], remainingQuantity: "0.00" });
  render(
    <Dealer
      inquiries={[
        {
          ...inquiry,
          source: { ...inquiry.source, clock: { ...inquiry.source.clock, lifetime: 60000 } },
        },
      ]}
    />,
  );
  await act(async () => {
    fireEvent.click(button("生成客户报价"));
  });
  present("当前可用数量不足");
  expect(button("确认买入 BTC")).toBeDisabled();
  act(() => vi.advanceTimersByTime(30000));
  await act(async () => {
    fireEvent.click(button("重新核价"));
  });
  expect(button("确认买入 BTC")).toBeEnabled();
  await act(async () => {
    fireEvent.click(button("确认买入 BTC"));
  });
  present("已成交");
  expect(gateway.place).toHaveBeenCalledTimes(1);
});
test("提交核价前复查行情时效，空盘口与到期均停用", () => {
  vi.useFakeTimers();
  const { gateway, inquiry } = fixture();
  render(<Dealer inquiries={[{ ...inquiry, source: { ...inquiry.source, SELL: [] } }]} />);
  present("买盘暂无深度");
  vi.setSystemTime(Date.now() + 30000);
  fireEvent.click(button("生成客户报价"));
  expect(gateway.quote).not.toHaveBeenCalled();
  act(() => vi.advanceTimersByTime(250));
  present("行情已过期");
  expect(button(/卖 1/)).toBeDisabled();
  expect(button("生成客户报价")).toBeDisabled();
});
test("客户数量金额二选一，更换方向与币对使旧价和输入失效", async () => {
  const a = fixture(),
    b = fixture();
  const other = { ...b, market: { ...b.market, base: "ETH" } };
  const user = userEvent.setup();
  render(<Customer markets={[a, other]} />);
  await user.click(button("买入"));
  await user.type(screen.getByRole("textbox"), "0.05");
  await user.click(button("获取报价"));
  expect(a.gateway.quote.mock.calls[0]?.[0]).toEqual({ ...request, quantity: "0.05" });
  present("3,504.50 USDT");
  await user.clear(screen.getByRole("textbox"));
  await user.type(screen.getByRole("textbox"), "0.20");
  expect(button("确认买入 BTC")).toBeDisabled();
  await user.click(button("卖出"));
  present("等待询价");
  await user.selectOptions(screen.getByLabelText("询价方式"), "amount");
  const amount = screen.getByRole("textbox");
  await user.type(amount, "0.001");
  expect(button("获取报价")).toBeDisabled();
  await user.clear(amount);
  await user.type(amount, "3504.50");
  a.gateway.quote.mockResolvedValueOnce({ ...quote, side: "SELL" });
  await user.click(button("获取报价"));
  expect(a.gateway.quote.mock.calls[1]?.[0]).toEqual({
    ...request,
    side: "SELL",
    amount: "3504.50",
  });
  expect(screen.getByRole("textbox")).toHaveValue("");
  present("本次应收");
  await user.selectOptions(screen.getByLabelText("交易币对"), "ETH/USDT");
  expect(screen.queryByText("报价 Q-1")).toBeNull();
  await user.selectOptions(screen.getByLabelText("询价方式"), "amount");
  await user.selectOptions(screen.getByLabelText("询价方式"), "quantity");
  await user.click(button("获取报价"));
  expect(b.gateway.quote.mock.calls[0]?.[0]).toEqual({ side: "BUY", pair: "ETH/USDT" });
  present("暂时无法报价");
  expect(a.gateway.place).not.toHaveBeenCalled();
});
test("受限、离线、无报价和其他错误均只显示允许的客户文案", async () => {
  const a = fixture();
  const offline = vi.spyOn(navigator, "onLine", "get").mockReturnValue(false);
  render(<Customer markets={[a]} />);
  const user = userEvent.setup();
  await user.click(button("获取报价"));
  present("当前离线");
  offline.mockReturnValue(true);
  a.gateway.quote
    .mockResolvedValueOnce({ code: "PRIVATE_REASON", requestId: "X" })
    .mockResolvedValueOnce({ code: "INVENTORY_UNKNOWN", requestId: "Y" })
    .mockResolvedValueOnce({ code: "MARKET_CLOSED", requestId: "X" })
    .mockResolvedValueOnce({ ...quote, levels: [], remainingQuantity: "0" });
  await user.click(button("获取报价"));
  present("暂时无法报价");
  expect(document.body).not.toHaveTextContent("PRIVATE_REASON");
  expect(screen.queryByText(/询价请求号/)).toBeNull();
  await user.click(button("获取报价"));
  present("场所账户余额未知");
  present("Venue balances are unknown");
  expect(screen.getByRole("alert")).toHaveTextContent("询价请求号 Y");
  await user.click(button("获取报价"));
  present("当前休市");
  expect(screen.getByRole("alert")).toHaveTextContent("询价请求号 X");
  await user.click(button("获取报价"));
  expect(screen.queryByText(/询价请求号/)).toBeNull();
  present("本张报价已无余量");
  expect(button("确认买入 BTC")).toBeDisabled();
  await user.click(button("重新询价"));
  present("等待询价");
});
test("按档和自填争用一把锁，原号查空后保留查询入口，查回后停在回执", async () => {
  const a = fixture();
  const user = userEvent.setup();
  const wait = deferred<undefined>();
  a.gateway.place.mockRejectedValueOnce(new Error("timeout"));
  a.gateway.lookup.mockReturnValueOnce(wait.promise);
  render(<Customer markets={[a]} initial={{ snapshot: a.opening, receipt: receipt("prev") }} />);
  const row = screen.getByRole("cell", { name: "70,090.00" });
  await user.click(row);
  expect(a.gateway.place).not.toHaveBeenCalled();
  const quick = button(/按档买入 0.05/);
  const custom = button("确认买入 BTC");
  await act(async () => {
    quick.click();
    custom.click();
  });
  expect(a.gateway.place).toHaveBeenCalledTimes(1);
  present("成交结果待核实");
  expect(screen.queryByRole("textbox")).toBeNull();
  await user.click(button("查询原单"));
  present("正在查询原单");
  expect(button("查询原单")).toBeDisabled();
  await act(async () => wait.resolve(undefined));
  expect(button("查询原单")).toBeEnabled();
  await user.click(button("查询原单"));
  present("成交号F-1");
  expect(a.gateway.lookup).toHaveBeenLastCalledWith(
    a.gateway.place.mock.calls[0]?.[0].clientOrderId,
  );
  a.gateway.refresh.mockResolvedValueOnce({
    ...quote,
    revision: "4",
    usedQuantity: "0.10",
    remainingQuantity: "0.10",
    levels: [{ quantity: "0.10", price: "70130.00" }],
  });
  await user.click(button("再次成交"));
  expect(screen.getByRole("textbox")).toHaveValue("");
  expect(button("确认买入 BTC")).toBeDisabled();
  const recent = screen.getByRole("region", { name: "上笔成交" });
  expect(within(recent).getByText("O-1")).toBeVisible();
  expect(a.gateway.place).toHaveBeenCalledTimes(1);
});
test("原号恢复仅允许查证，未知拒绝码只见客户提示", async () => {
  const a = fixture();
  const user = userEvent.setup();
  journal(a.account.subject).reserve("OLD");
  render(<Customer markets={[a]} />);
  await user.click(button("查询原单"));
  present("请核查以下原始成交信息");
  expect(screen.queryByText("再次成交")).toBeNull();
  await user.click(button("重新询价"));
  await user.click(button("获取报价"));
  a.gateway.place.mockImplementationOnce(async ({ clientOrderId }) => ({
    state: "rejected",
    clientOrderId,
    next: "correct",
    problem: { code: "INVALID_REQUEST", requestId: "X" },
  }));
  await user.click(button(/按档买入 0.05/));
  present("请求未通过");
  await user.click(button("重新询价"));
  present("等待询价");
});
test("安全记录不可用时隐藏交易控件，若没有确认结果则不渲染任何回执", () => {
  const a = fixture();
  const trade = renderHook(() => useTrade(a.account, market));
  const view = render(
    <ResultPanel trade={trade.result.current} name="A" market={market} onReset={vi.fn()} />,
  );
  expect(view.container).toBeEmptyDOMElement();
  vi.spyOn(Storage.prototype, "getItem").mockImplementationOnce(() => {
    throw new Error("quota");
  });
  view.rerender(<Customer markets={[a]} />);
  present("交易暂不可用");
  expect(screen.queryByRole("button")).toBeNull();
});
test("空卖盘不允许借用买盘核价", () => {
  const { inquiry } = fixture();
  render(<Dealer inquiries={[{ ...inquiry, source: { ...inquiry.source, BUY: [] } }]} />);
  present("卖盘暂无深度");
  expect(button("生成客户报价")).toBeDisabled();
});

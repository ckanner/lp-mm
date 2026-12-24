import type { Reply } from "@lpmm/session/identity";
import { act, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { depth } from "../../../../test/marketSample";
import { MarketDepth } from "../../src/live/MarketDepth";
import { access, reply } from "../liveSample";

beforeEach(() => vi.useFakeTimers());
afterEach(() => vi.useRealTimers());
const advance = (ms: number) =>
  act(async () => {
    await vi.advanceTimersByTimeAsync(ms);
  });
const toggle = () => fireEvent.click(screen.getByRole("button", { name: "BTC/USDT 订单簿" }));
const buy = () => screen.getByRole("table", { name: "买盘" });
test("展开才拉取交易员只读原始档位，隐去掉线盘口，自动恢复，收起后停止", async () => {
  const client = access("dealer");
  const first = depth();
  client.request
    .mockResolvedValueOnce(reply(first))
    .mockResolvedValueOnce(reply({ code: "NO_QUOTE" }, 422))
    .mockImplementationOnce(async () => reply(depth("testnet")))
    .mockRejectedValueOnce(Error("network"))
    .mockImplementationOnce(async () => reply(depth("local")))
    .mockImplementationOnce(async () => reply(depth("kraken")));
  render(<MarketDepth access={client} />);
  expect(client.request).not.toHaveBeenCalled();
  toggle();
  expect(screen.getByRole("status")).toHaveTextContent("正在读取盘口");
  await advance(0);
  expect(client.request.mock.calls[0]).toEqual([
    "/trader/depth",
    { signal: expect.any(AbortSignal) },
  ]);
  expect(screen.getByText("币安公开行情")).toBeVisible();
  expect(screen.getByText(/UTC/)).toHaveAttribute("datetime", first.observedAt);
  expect(within(buy()).getByText("69,999.99")).toBeVisible();
  expect(within(buy()).getByText("0.0301").querySelector("i")).toHaveStyle("width:100%");
  expect(within(screen.getByRole("table", { name: "卖盘" })).getByText("70,001.01")).toBeVisible();
  await advance(1000);
  expect(screen.queryByRole("table")).toBeNull();
  expect(screen.getByRole("status")).toHaveTextContent("行情暂不可用");
  await advance(3000);
  expect(screen.getByText("币安现货测试网")).toBeVisible();
  await advance(1000);
  expect(screen.queryByRole("table")).toBeNull();
  await advance(3000);
  // A simulated book is never shown as a market.
  expect(screen.queryByRole("table")).toBeNull();
  expect(screen.getByRole("status")).toHaveTextContent("行情暂不可用");
  await advance(3000);
  expect(screen.getByText("Kraken 公开行情")).toBeVisible();
  toggle();
  await advance(8000);
  expect(screen.queryByRole("table")).toBeNull();
  expect(client.request).toHaveBeenCalledTimes(6);
});

test("切换行情来源时整簿替换，来源不明则隐藏，恢复后重新标注来源", async () => {
  const client = access("dealer");
  client.request
    .mockResolvedValueOnce(reply(depth("bitstamp")))
    .mockResolvedValueOnce(
      reply({
        ...depth("kraken"),
        bids: [{ price: "69995.00", quantity: "0.045" }],
        asks: [{ price: "70003.00", quantity: "0.02" }],
      }),
    )
    .mockResolvedValueOnce(reply(depth("multi")))
    .mockImplementationOnce(async () => reply(depth("bitstamp")));
  render(<MarketDepth access={client} />);
  toggle();
  await advance(0);
  expect(screen.getByText("行情来源")).toHaveTextContent("Bitstamp 公开行情");
  expect(within(buy()).getByText("69,999.99")).toBeVisible();
  await advance(1000);
  expect(screen.getByText("行情来源")).toHaveTextContent("Kraken 公开行情");
  expect(screen.queryByText("Bitstamp 公开行情")).toBeNull();
  expect(screen.queryByText("69,999.99")).toBeNull();
  expect(screen.queryByText("70,001.01")).toBeNull();
  expect(within(buy()).getByText("69,995.00")).toBeVisible();
  expect(within(screen.getByRole("table", { name: "卖盘" })).getByText("70,003.00")).toBeVisible();
  await advance(1000);
  expect(screen.getByRole("status")).toHaveTextContent("行情暂不可用");
  expect(screen.queryByText("行情来源")).toBeNull();
  expect(screen.queryByRole("table")).toBeNull();
  await advance(3000);
  expect(screen.getByText("行情来源")).toHaveTextContent("Bitstamp 公开行情");
  expect(within(buy()).getByText("69,999.99")).toBeVisible();
});

test("挂起的读取不重叠，显示期限扣除网络延迟，切到后台取消旧请求并丢弃迟到快照", async () => {
  const client = access("dealer");
  function held() {
    let resolve: (value: Reply) => void = () => {};
    const promise = new Promise<Reply>((done) => {
      resolve = done;
    });
    return { promise, resolve };
  }
  const pending = held();
  const aborted = held();
  const fresh = depth("testnet");
  client.request
    .mockResolvedValueOnce(reply(depth()))
    .mockReturnValueOnce(pending.promise)
    .mockReturnValueOnce(aborted.promise)
    .mockResolvedValueOnce(reply(fresh));
  const hidden = vi.spyOn(document, "hidden", "get").mockReturnValue(false);
  const view = render(<MarketDepth access={client} />);
  toggle();
  await advance(4750);
  expect(buy()).toBeVisible();
  await advance(1250);
  expect(client.request).toHaveBeenCalledTimes(2);
  expect(screen.queryByRole("table")).toBeNull();
  await act(async () => pending.resolve(reply(depth("kraken"))));
  expect(screen.queryByRole("table")).toBeNull();
  await advance(1000);
  expect(client.request).toHaveBeenCalledTimes(3);
  hidden.mockReturnValue(true);
  fireEvent(document, new Event("visibilitychange"));
  expect(client.request.mock.calls[2]?.[1]?.signal?.aborted).toBe(true);
  await advance(4000);
  expect(client.request).toHaveBeenCalledTimes(3);
  hidden.mockReturnValue(false);
  fireEvent(document, new Event("visibilitychange"));
  await advance(0);
  await act(async () => aborted.resolve(reply(depth("kraken"))));
  expect(screen.getByText("币安现货测试网")).toBeVisible();
  view.unmount();
  await advance(5000);
  expect(client.request).toHaveBeenCalledTimes(4);
});

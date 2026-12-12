import { act, fireEvent, render, renderHook, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, test, vi } from "vitest";
import { NoAccess } from "../../src/Access";
import { AmountInput, AmountText, decimal, grouped, units } from "../../src/Amount";
import {
  calibrate,
  clockStart,
  isLive,
  QuoteClock,
  secondsLeft,
  useCountdown,
} from "../../src/Clock";

afterEach(() => {
  vi.useRealTimers();
});

test("十进制文本保留精度与末尾零，不接受隐式舍入或格式化输入", () => {
  for (const input of [
    "",
    " ",
    "1 ",
    "-1",
    "+1",
    "01",
    ".5",
    "1.",
    "1,000",
    "1e5",
    "１",
    "1.123",
    "9".repeat(39),
  ])
    expect(units(input, 2)).toBeUndefined();
  expect(units("0.10", 2)).toBe(10n);
  expect(units("7", 0)).toBe(7n);
  expect(units("7.0", 0)).toBeUndefined();
  expect(units("9".repeat(38), 0)).toBe(10n ** 38n - 1n);
  expect(units("0.000000000000000001", 18)).toBe(1n);
  expect(decimal(100n, 0)).toBe("100");
  expect(decimal(-5n, 2)).toBe("-0.05");
  expect(decimal(350450n, 2)).toBe("3504.50");
  expect(grouped("100000.00123456789")).toBe("100,000.00123456789");
  render(<AmountText value="100000000000000001.20" unit="EUR" />);
  expect(document.body).toHaveTextContent("100,000,000,000,000,001.20 EUR");
});

test("十进制键盘、输入法与粘贴只改变文本，错误说明关联字段", async () => {
  const change = vi.fn();
  const field = { label: "追加数量", unit: "BTC", onValue: change };
  const user = userEvent.setup();
  const view = render(<AmountInput {...field} value="" />);
  const box = screen.getByRole("textbox", { name: "追加数量" });
  expect(box).toHaveAttribute("inputmode", "decimal");
  await user.click(box);
  fireEvent.compositionStart(box);
  fireEvent.keyDown(box, { key: "Enter", isComposing: true });
  fireEvent.compositionEnd(box);
  expect(change).not.toHaveBeenCalled();
  await user.paste("1e3");
  expect(change).toHaveBeenCalledWith("1e3");
  view.rerender(<AmountInput {...field} value="1e3" issue="格式错误" />);
  expect(box).toBeInvalid();
  expect(box).toHaveAccessibleDescription("单位 BTC。格式错误");
});
test("服务器校准会扣除往返时延，系统回拨、隐藏及切回不会延长有效期", () => {
  vi.useFakeTimers();
  const start = clockStart();
  const clock = calibrate(start, {
    serverTime: "2026-12-12T00:00:00.000Z",
    expiresAt: "2026-12-12T00:00:07.000Z",
  });
  vi.advanceTimersByTime(1250);
  const { result, unmount } = renderHook(() => useCountdown(clock));
  expect(result.current).toBe(6);
  vi.setSystemTime(start.wall - 1000);
  act(() => vi.advanceTimersByTime(1000));
  expect(result.current).toBe(5);
  vi.setSystemTime(start.wall + 7000);
  act(() => document.dispatchEvent(new Event("visibilitychange")));
  expect(result.current).toBe(0);
  expect(secondsLeft(clock)).toBe(0);
  unmount();
  expect(vi.getTimerCount()).toBe(0);
  expect(renderHook(() => useCountdown(undefined)).result.current).toBeUndefined();
});
test("倒计时只在临期与过期等状态变化时播报", () => {
  const { rerender } = render(<QuoteClock seconds={undefined} />);
  expect(screen.getByRole("status")).toHaveTextContent("时间未同步");
  rerender(<QuoteClock seconds={NaN} />);
  expect(screen.getByRole("status")).toHaveTextContent("时间未同步");
  rerender(<QuoteClock seconds={10} />);
  expect(screen.getByRole("timer")).toHaveTextContent("剩余 10 秒");
  expect(screen.getByRole("status")).toBeEmptyDOMElement();
  rerender(<QuoteClock seconds={5} />);
  expect(screen.getByRole("status")).toHaveTextContent("报价即将过期");
  rerender(<QuoteClock seconds={0} />);
  expect(screen.getByRole("status")).toHaveTextContent("报价已过期");
});
test("没有授权时不泄露业务数据或动作", () => {
  render(<NoAccess area="交易平台" />);
  expect(screen.getByRole("heading")).toHaveTextContent("无权访问交易平台");
  expect(screen.queryByRole("button")).toBeNull();
});

test("仅有效正秒数允许下单", () => {
  for (const seconds of [undefined, 0, -1, NaN, Infinity]) expect(isLive(seconds)).toBe(false);
  expect(isLive(1)).toBe(true);
});

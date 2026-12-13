import { act, fireEvent, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, test, vi } from "vitest";
import { localMonitoring } from "../../src/monitoring";
import OperationsSample from "../../src/OperationsSample";

const button = (name: string | RegExp) => screen.getByRole("button", { name });
const present = (text: string) => expect(document.body).toHaveTextContent(text);
afterEach(() => vi.useRealTimers());
test("穿透每条腿、外单、成交键、分录与凭据。外部证据缺失不标平账", async () => {
  const { gateway } = localMonitoring();
  const signal = new AbortController().signal;
  for (const id of [
    "O-2088",
    "H-7016",
    "S-2088",
    "L-2088",
    "E-418",
    "J-8204",
    "V-418",
    "B-801",
    "Q-2087",
  ]) {
    const trace = await gateway.trace(id, signal);
    expect(trace?.orderId).toBe("O-2088");
    expect(trace?.legs[0]?.external[0]).toMatchObject({
      requested: "0.10",
      confirmed: "0.04",
      held: "0.06",
    });
    expect(trace?.batch?.checks.filter((row) => row.code.startsWith("RECON-"))).toHaveLength(8);
    expect(trace?.batch?.checks.filter((row) => row.code.startsWith("STL-"))).toHaveLength(4);
    expect(trace?.batch?.checks.find((row) => row.code === "RECON-02")?.state).toBe("UNVERIFIED");
    expect(trace?.batch?.checks.find((row) => row.code === "RECON-03")?.state).toBe("DIFFERENCE");
  }
  expect((await gateway.trace("IN-881", signal))?.orderId).toBe("O-5816");
  expect(await gateway.trace("H-OTHER", signal)).toBeUndefined();
});
test("价格与交收页面按各自编号打开正确订单。锚定段没有换汇假单", async () => {
  const user = userEvent.setup();
  render(<OperationsSample writable={false} />);
  await user.click(button("查看履约单 S-5816"));
  present("客户订单 O-5816");
  present("54,670.20 HKD");
  present("仅用于估值，没有实际换汇委托");
  present("IN-881");
  present("FX-800");
  await user.click(button("价格梯"));
  await user.click(button("查看关联订单 O-2088"));
  present("客户订单 O-2088");
  expect(screen.getByRole("searchbox", { name: /订单、交易腿/ })).not.toHaveAccessibleDescription(
    /仅按外单号/,
  );
  present("H-7016");
  present("E-418");
  present("J-8204");
  await user.click(button("返回敞口"));
  present("-2.80 USDT");
  present("外单 H-7016");
  await user.click(button("查看外单 H-7016"));
  present("关联编号 H-7016");
  expect(screen.getByRole("searchbox", { name: /订单、交易腿/ })).toHaveAccessibleDescription(
    /仅按外单号/,
  );
  await user.click(button("返回敞口"));
  await user.click(button("穿透 H-7016"));
  present("关联编号 H-7016");
  present("客户订单 O-2088");
  expect(screen.queryByText("编辑配置")).toBeNull();
});
test("带内原期限不因抵消或刷新后移。旧版本和过期数据不指示可新增量", async () => {
  vi.useFakeTimers();
  render(<OperationsSample writable />);
  await act(async () => button("敞口").click());
  present("已记账净头寸");
  expect(screen.getByRole("table", { name: "各币种头寸与保证金" })).toHaveTextContent("118,500.00");
  present("0.06 BTC");
  present("0.00 BTC");
  present("20.00 USDT");
  present("带内等待");
  const due = screen.getByText(/原到期/).textContent;
  act(() => vi.advanceTimersByTime(10000));
  await act(async () => button("刷新风险").click());
  present("到期待处理");
  present("30.00 USDT");
  expect(screen.getByText(/原到期/).textContent).toBe(due);
  for (const value of ["old", "expired", "failure"]) {
    fireEvent.change(screen.getByLabelText("风险读取场景"), { target: { value } });
    await act(async () => button("刷新风险").click());
    present("数据已过期");
    present("待刷新");
    expect(document.body).not.toHaveTextContent("30.00 USDT");
  }
  fireEvent.change(screen.getByLabelText("风险读取场景"), { target: { value: "normal" } });
  await act(async () => button("刷新风险").click());
  present("30.00 USDT");
  expect(screen.queryByText(/数据已过期/)).toBeNull();
});

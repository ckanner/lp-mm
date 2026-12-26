import type { Quote } from "@lpmm/contracts";
import type { RiskSnapshot } from "@lpmm/ui/Exposure";
import { act, fireEvent, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, test, vi } from "vitest";
import { acceptControl, type CommandState, type HaltGateway, phaseOf } from "../../src/control";
import { Dealer } from "../../src/Dealer";
import { checkChange, type ManualPolicy, validChange } from "../../src/manual";
import { type RiskGateway, TraderDesk } from "../../src/TraderDesk";
import { deferred, fixture, market, quote } from "./fixture";

const button = (name: string | RegExp) => screen.getByRole("button", { name });
const present = (text: string) => expect(document.body).toHaveTextContent(text);
afterEach(() => {
  sessionStorage.clear();
  vi.useRealTimers();
});
const change = {
  targetId: "A",
  quoteId: quote.quoteId,
  quantity: "0.05",
  price: "70080.00",
  reason: "批量成交调整",
};
const derived = {
  ...quote,
  quoteId: "M-8",
  usedQuantity: "0",
  maxQuantity: change.quantity,
  remainingQuantity: change.quantity,
  levels: [{ quantity: change.quantity, price: change.price }],
};
test("买卖两方向成本红线、偏离闭区间与十进制精度独立校验", () => {
  const buy = (price: string) => checkChange(price, "100.00", "99.99", "BUY", market, "5");
  const sell = (price: string) => checkChange(price, "100.00", "100.01", "SELL", market, "5");
  expect(buy("100.0001").issue).toContain("精度");
  expect(buy("0").issue).toContain("正数");
  expect(buy("100").issue).toContain("不同");
  expect(buy("99.98").issue).toContain("成本");
  expect(sell("100.02").issue).toContain("成本");
  expect(buy("100.05")).toEqual({ difference: "0.05", issue: undefined });
  expect(sell("99.95")).toEqual({ difference: "-0.05", issue: undefined });
  expect(sell("99.94").issue).toContain("授权范围");
  expect(buy("100.06").issue).toContain("授权范围");
  expect(
    checkChange(
      "999999999999999999.99",
      "999999999999999999.98",
      "999999999999999999.98",
      "BUY",
      market,
      "1",
    ).difference,
  ).toBe("0.01");
});
test("派生报价必须有独立编号、未用、单档等量同价且不延长原有效期", () => {
  const valid = (patch: Partial<Quote>) =>
    validChange(quote, change, { ...derived, ...patch }, market);
  expect(valid({})).toBe(true);
  for (const patch of [
    { quoteId: quote.quoteId },
    { expiresAt: "2026-12-12T13:00:30.001Z" },
    { serverTime: "2026-12-12T12:59:59.999Z" },
    { usedQuantity: "0.01" },
    { levels: [] },
    { levels: quote.levels },
    { levels: [{ quantity: "0.06", price: change.price }] },
    { levels: [{ quantity: change.quantity, price: "70081.00" }] },
  ])
    expect(valid(patch)).toBe(false);
});
test("编辑改价可取消，异常派生价失效，不会回退旧报价或代为提交", async () => {
  const { gateway, inquiry } = fixture();
  const derive = vi
    .fn<ManualPolicy["derive"]>()
    .mockResolvedValue({ ...derived, levels: [{ quantity: "0.05", price: "70082" }] });
  const user = userEvent.setup();
  render(<Dealer inquiries={[{ ...inquiry, manual: { maxDeviationBps: "5", derive } }]} />);
  await user.click(button("生成客户报价"));
  await user.click(button("手工改价"));
  expect(screen.queryByText(/确认买入/)).toBeNull();
  await user.click(button("取消改价"));
  expect(derive).not.toHaveBeenCalled();
  await user.click(button("手工改价"));
  const input = screen.getByLabelText("拟改后单价");
  await user.type(input, "70080.00");
  expect(button("生成单档手工报价")).toBeDisabled();
  await user.type(screen.getByLabelText("改价原因"), " 批量成交调整 ");
  await user.click(button("生成单档手工报价"));
  expect(derive.mock.calls[0]?.[0]).toEqual(change);
  present("暂时无法报价");
  expect(screen.queryByText(/确认买入/)).toBeNull();
  expect(gateway.place).not.toHaveBeenCalled();
});
test("改价途中切换主体，取消原请求并丢弃迟到结果", async () => {
  const { gateway, inquiry } = fixture();
  const delayed = deferred<Quote>();
  const derive = vi.fn<ManualPolicy["derive"]>().mockReturnValue(delayed.promise);
  const user = userEvent.setup();
  render(
    <Dealer
      inquiries={[{ ...inquiry, manual: { maxDeviationBps: "5", derive } }, fixture("B").inquiry]}
    />,
  );
  await user.click(button("生成客户报价"));
  await user.click(button("手工改价"));
  fireEvent.change(screen.getByLabelText("拟改后单价"), { target: { value: change.price } });
  fireEvent.change(screen.getByLabelText("改价原因"), { target: { value: change.reason } });
  await user.click(button("生成单档手工报价"));
  await user.click(button(/机构 B/));
  expect(derive.mock.calls[0]?.[1].aborted).toBe(true);
  await act(async () => delayed.resolve(derived));
  expect(document.body).not.toHaveTextContent(derived.quoteId);
  expect(gateway.place).not.toHaveBeenCalled();
});

const required = ["spot", "fx"];
const running: CommandState = {
  scope: "ALL",
  revision: "1",
  commandId: "",
  phase: "RUNNING",
  requestedAt: "",
  nodes: required.map((id) => ({ id, state: "RUNNING", at: "" })),
};
const stopped: CommandState = {
  scope: "ALL",
  revision: "3",
  commandId: "stop",
  phase: "STOPPED",
  requestedAt: quote.serverTime,
  nodes: required.map((id) => ({ id, state: "STOPPED", at: quote.serverTime })),
};
const states = (state: CommandState["nodes"][number]["state"], at = "") =>
  required.map((id) => ({ id, state, at }));
test("停发要求全部必需执行端回执、正确指令、版本与时间", () => {
  expect(phaseOf(running, required)).toBe("RUNNING");
  expect(phaseOf(stopped, required)).toBe("STOPPED");
  expect(phaseOf({ ...stopped, phase: "STOPPING" }, required)).toBe("STOPPING");
  expect(phaseOf({ ...stopped, phase: "RECEIVED" }, required)).toBe("RECEIVED");
  for (const patch of [
    { commandId: "" },
    { nodes: [] },
    { nodes: states("PENDING") },
    { nodes: states("UNKNOWN") },
    { nodes: states("STOPPED", "2026-12-12T12:59:00.000Z") },
    { nodes: states("STOPPED").slice(1) },
    { nodes: stopped.nodes.map((node) => ({ ...node, id: "spot" })) },
    { phase: "RUNNING" as const },
    { phase: "RUNNING" as const, commandId: "" },
  ])
    expect(phaseOf({ ...stopped, ...patch }, required)).toBe("UNKNOWN");
  for (const invalid of [
    ["fx", "other"],
    ["fx", "fx"],
  ])
    expect(phaseOf(stopped, invalid)).toBe("UNKNOWN");
  expect(acceptControl(stopped, stopped)).toBe(true);
  expect(acceptControl(running, running)).toBe(false);
  expect(acceptControl(stopped, { ...stopped, commandId: "other" })).toBe(false);
  expect(acceptControl(stopped, { ...stopped, revision: "2" })).toBe(false);
  expect(acceptControl(stopped, { ...stopped, phase: "RUNNING" })).toBe(false);
});

const risk: RiskSnapshot = {
  revision: "4",
  asOf: quote.serverTime,
  serverTime: quote.serverTime,
  expiresAt: quote.expiresAt,
  aggregate: { asset: "USDT", exposure: "12.30", limit: "1000.00", combined: "12.30" },
  positions: [],
  balances: [],
};
function renderDesk() {
  const positions = vi.fn<RiskGateway>().mockResolvedValue(risk);
  const halt = vi.fn<HaltGateway["halt"]>().mockResolvedValue(stopped);
  const inspect = vi.fn<HaltGateway["inspect"]>().mockResolvedValue(stopped);
  const port = { required, current: () => running, halt, inspect };
  const result = render(
    <TraderDesk inquiries={[fixture().inquiry]} port={port} positions={positions} />,
  );
  return { ...result, positions, halt, inspect };
}
test("停发响应丢失后立刻阻止新增，连续点击只产生一条指令，误投响应不得恢复", async () => {
  const { halt, inspect } = renderDesk();
  const delayed = deferred<CommandState>();
  halt.mockReturnValue(delayed.promise);
  const stop = button("一键停止新对冲");
  act(() => {
    stop.click();
    stop.click();
  });
  present("正在等待控制端回应");
  present("暂停新报价与提交");
  expect(halt).toHaveBeenCalledTimes(1);
  const id = halt.mock.calls[0]?.[0];
  if (!id) throw Error("缺停发命令编号");
  await act(async () => delayed.reject(Error("timeout")));
  present("停发状态待核实");
  expect(screen.getAllByText("待核实")).toHaveLength(2);
  await act(async () => button("查询停发进度").click());
  present("停发状态待核实");
  expect(inspect.mock.calls[0]?.[0]).toBe(id);
  inspect.mockResolvedValue({ ...stopped, commandId: id });
  await act(async () => button("查询停发进度").click());
  present("全部执行端已停发");
  expect(button("已停发")).toBeDisabled();
  expect(halt).toHaveBeenCalledTimes(1);
});
test("停发结果未知时可以原编号重发，也可以新编号重新急停，两者都以本次回执为准", async () => {
  const { halt, inspect } = renderDesk();
  halt.mockRejectedValue(Error("timeout"));
  await act(async () => button("一键停止新对冲").click());
  const first = halt.mock.calls[0]?.[0];
  if (!first) throw Error("缺停发命令编号");
  present(`停发指令 ${first} 结果未知，发出后 60 秒内仍可能生效，请按尚未停发处理`);
  const resend = button("以原编号重发");
  act(() => {
    resend.click();
    resend.click();
    button("重新急停").click();
  });
  expect(screen.queryByRole("button", { name: "以原编号重发" })).toBeNull();
  await act(async () => {});
  expect(halt.mock.calls).toEqual([[first], [first]]);
  await act(async () => button("重新急停").click());
  const next = halt.mock.calls[2]?.[0];
  expect(next).toMatch(/^[a-z0-9-]{36}$/);
  expect(next).not.toBe(first);
  present(`停发指令 ${next} 结果未知`);
  halt.mockImplementation(async (commandId) => ({ ...stopped, commandId, phase: "RECEIVED" }));
  await act(async () => button("以原编号重发").click());
  expect(halt.mock.calls[3]).toEqual([next]);
  present("控制端已收到停发请求");
  expect(screen.queryByRole("button", { name: "重新急停" })).toBeNull();
  expect(button("查询停发进度")).toBeEnabled();
  expect(inspect).not.toHaveBeenCalled();
});
test("离开工作台后查询终止，迟到响应无效", async () => {
  const { unmount, inspect } = renderDesk();
  await act(async () => button("一键停止新对冲").click());
  const read = deferred<CommandState>();
  inspect.mockReturnValue(read.promise);
  fireEvent.click(button("查询停发进度"));
  unmount();
  expect(inspect.mock.calls[0]?.[1].aborted).toBe(true);
  await act(async () => read.resolve(stopped));
});
test("风险快照保留最后可信时点，老版本、重复刷新、服务端已过期和读失败均不可新增", async () => {
  const { positions } = renderDesk();
  await act(async () => button("持仓与敞口").click());
  present("暂无持仓快照");
  present("修订 4");
  await act(async () => button("刷新快照").click());
  present("版本较旧");
  present("数据已过期");
  positions.mockResolvedValueOnce({ ...risk, revision: "5", serverTime: risk.expiresAt });
  await act(async () => button("刷新快照").click());
  present("修订 5");
  present("数据已过期");
  positions.mockRejectedValueOnce(Error("offline"));
  await act(async () => button("刷新快照").click());
  present("修订 5");
  present("暂时无法读取");
  positions.mockResolvedValueOnce({ ...risk, revision: "6" });
  await act(async () => button("刷新快照").click());
  expect(screen.queryByRole("alert")).toBeNull();
  present("修订 6");
});
test("风险页切换和刷新取消旧读，跨页成功或失败均不能覆盖新状态", async () => {
  const { positions } = renderDesk();
  const first = deferred<RiskSnapshot>(),
    next = deferred<RiskSnapshot>();
  positions.mockReturnValueOnce(first.promise).mockReturnValueOnce(next.promise);
  fireEvent.click(button("持仓与敞口"));
  fireEvent.click(button("刷新快照"));
  expect(positions.mock.calls[0]?.[0].aborted).toBe(true);
  await act(async () => first.resolve(risk));
  expect(screen.queryByText("修订 4")).toBeNull();
  fireEvent.click(button("返回报价"));
  await act(async () => next.reject(Error("late")));
  expect(screen.queryByText(/暂时无法读取/)).toBeNull();
});

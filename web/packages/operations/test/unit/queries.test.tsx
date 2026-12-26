import { act, fireEvent, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, test, vi } from "vitest";
import {
  contains,
  NoReadAccess,
  type QueryGateway,
  type RiskReport,
  type TraceReport,
  validReference,
} from "../../src/queries";
import { Supervision } from "../../src/Supervision";
import { Trace } from "../../src/Trace";

const clock = {
  revision: "2",
  serverTime: "2026-12-12T13:00:00.000Z",
  asOf: "2026-12-12T12:59:49.000Z",
  expiresAt: "2026-12-12T13:00:01.000Z",
};
const sample: RiskReport = {
  ...clock,
  source: "本地监控",
  halted: true,
  aggregate: { asset: "USD", limit: "20000.00", exposure: "3600.00", combined: "3600.00" },
  alerts: [],
  positions: [],
  balances: [],
  differences: [],
};
const order: TraceReport = {
  ...clock,
  orderId: "O-1",
  quoteId: "Q-1",
  obligationId: "S-1",
  side: "SELL",
  party: "本地测试",
  pair: "ETH/USDT",
  quantity: "0.20",
  price: "3000.00",
  amount: "600.00",
  filledAt: clock.asOf,
  legs: [
    { id: "L-1", type: "SPOT", pair: "ETH/USDT", price: "3000.00", quantity: "0.20", external: [] },
    {
      id: "L-2",
      type: "FX",
      pair: "USD/HKD",
      price: "7.80",
      quantity: "600.00",
      external: [
        {
          id: "H-1",
          state: "OPEN",
          revision: "3",
          side: "SELL",
          confirmed: "0.00",
          held: "600.00",
          requested: "600.00",
          lastEvent: clock.asOf,
          venue: "演示场所",
          fills: [],
        },
      ],
    },
  ],
  entries: [],
  evidence: [],
  batch: {
    zone: "UTC",
    id: "B-1",
    asOf: clock.asOf,
    entity: "本地企业",
    cursor: "P-1",
    checks: [],
  },
};
const gateway = () => ({
  risk: vi.fn<QueryGateway["risk"]>().mockResolvedValue(sample),
  trace: vi.fn<QueryGateway["trace"]>().mockResolvedValue(order),
});
const button = (name: string | RegExp) => screen.getByRole("button", { name });
const present = (text: string) => expect(document.body).toHaveTextContent(text);
function delayed<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason: Error) => void;
  const promise = new Promise<T>((done, fail) => {
    resolve = done;
    reject = fail;
  });
  return { promise, resolve, reject };
}
afterEach(() => vi.useRealTimers());
test("只接受合法编号。外单、报价和履约单必须出现在同一追踪链中", () => {
  for (const id of ["", "../x", "H/1", "首", "_X", "x".repeat(65)])
    expect(validReference(id)).toBe(false);
  for (const id of ["O-1", "Q-1", "H-1", "S-1", "B-1", "L-2"]) {
    expect(validReference(id)).toBe(true);
    expect(contains(order, id)).toBe(true);
  }
  expect(contains(order, "O-2")).toBe(false);
});
test("空持仓与缺差异不虚构记录。版本回退、超时和传输失败保留旧时点，撤读权立即清空", async () => {
  vi.useFakeTimers();
  const port = gateway();
  await act(async () => {
    render(<Supervision gateway={port} visit={vi.fn()} />);
  });
  present("当前无告警记录");
  present("暂无差异记录");
  present("暂无持仓快照");
  present("暂停新增");
  expect(screen.queryByText(/数据已过期/)).toBeNull();
  act(() => vi.advanceTimersByTime(1000));
  present("数据已过期");
  port.risk.mockResolvedValueOnce({ ...sample, revision: "1", source: "旧源" });
  await act(async () => button("刷新风险").click());
  present("返回版本未更新");
  present("本地监控");
  expect(document.body).not.toHaveTextContent("旧源");
  for (const asOf of ["2026-12-12T12:00:00.000Z", "2026-12-12T14:00:00.000Z"]) {
    port.risk.mockResolvedValueOnce({ ...sample, asOf, revision: "5", source: "错误时间" });
    await act(async () => button("刷新风险").click());
    expect(document.body).not.toHaveTextContent("错误时间");
  }
  port.risk.mockRejectedValueOnce(Error("offline"));
  await act(async () => button("刷新风险").click());
  present("读取失败");
  present("本地监控");
  port.risk.mockRejectedValueOnce(new NoReadAccess());
  await act(async () => button("刷新风险").click());
  present("查阅权限已失效");
  expect(document.body).not.toHaveTextContent("本地监控");
});
test("晚到的旧读即便给出更高修订也丢弃。离开后失败不能覆盖新页", async () => {
  const port = gateway(),
    a = delayed<RiskReport>(),
    b = delayed<RiskReport>();
  port.risk.mockReturnValueOnce(a.promise);
  const view = render(<Supervision gateway={port} visit={vi.fn()} />);
  await act(async () => button("刷新风险").click());
  expect(port.risk.mock.calls[0]?.[0].aborted).toBe(true);
  await act(async () => a.resolve({ ...sample, revision: "99", source: "迟到" }));
  expect(document.body).not.toHaveTextContent("迟到");
  port.risk.mockReturnValueOnce(b.promise);
  fireEvent.click(button("刷新风险"));
  view.unmount();
  expect(port.risk.mock.calls[2]?.[0].aborted).toBe(true);
  await act(async () => b.reject(Error("late")));
});
test("记录切换时清理旧明细。返回错误目标、查无记录和过期回执不能作为新事实", async () => {
  const port = gateway(),
    user = userEvent.setup(),
    visit = vi.fn();
  render(<Trace gateway={port} initial="O-1" visit={visit} />);
  await screen.findByText("尚无可见的入账分录");
  present("尚无可见的关联凭证");
  present("委托卖出");
  present("尚无可见的关联外单");
  await user.click(button("刷新链路"));
  present("仅供历史核对");
  const field = screen.getByRole("searchbox");
  fireEvent.change(field, { target: { value: "../" } });
  expect(button("查询链路")).toBeDisabled();
  fireEvent.submit(button("查询链路").closest("form") as HTMLFormElement);
  expect(port.trace).toHaveBeenCalledTimes(2);
  fireEvent.change(field, { target: { value: "O-2" } });
  await user.click(button("查询链路"));
  present("未找到匹配");
  expect(document.body).not.toHaveTextContent("本地测试");
  port.trace.mockResolvedValueOnce(undefined);
  await user.click(button("刷新链路"));
  present("未找到匹配");
});

import { act, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import { wide } from "../../../../test/opsBusiness";
import { positionRisk } from "../../../../test/positionTrace";
import Operations from "../../src/live/Operations";
import { operator, reply } from "../operator";

const client = () => operator({ role: "ops-reader", grants: [...wide, "RISK_READ"] });
const frame = (revision: number, alarm = false, expired = false) => {
  const original = positionRisk();
  return reply({
    ...original,
    revision: String(revision),
    expiresAt: expired ? original.asOf : original.expiresAt,
    source: "LEDGER",
    positions: [],
    balances: [
      {
        asset: "USD",
        net: alarm ? "-100" : "-99.99",
        bank: null,
        broker: null,
        margin: null,
        custody: null,
        client: null,
        venue: null,
      },
    ],
    alerts: alarm
      ? [
          {
            id: "USD-SHORT",
            reference: "USD_SHORT",
            since: original.asOf,
            source: "美元净敞口",
            text: "美元净空头 100 USD 已达上限",
            observedOnly: true,
          },
        ]
      : [],
  });
};
function delayed() {
  let resolve!: (value: ReturnType<typeof reply>) => void;
  const promise = new Promise<ReturnType<typeof reply>>((finish) => {
    resolve = finish;
  });
  return { promise, resolve };
}
const alerts = () => screen.getByRole("region", { name: "风险告警" });
const advance = async (ms: number) => {
  await act(async () => {
    await vi.advanceTimersByTimeAsync(ms);
  });
};
const refresh = async () => {
  await act(async () => screen.getByRole("button", { name: "刷新风险" }).click());
};
const visibility = async () => {
  await act(async () => {
    fireEvent(document, new Event("visibilitychange"));
  });
};
afterEach(() => vi.useRealTimers());

test("风险轮询从上次完成后计时，慢读不叠加，手动刷新抢先且拒绝迟到结果", async () => {
  vi.useFakeTimers();
  const access = client();
  const slow = delayed();
  const leaving = delayed();
  access.request
    .mockResolvedValueOnce(frame(1))
    .mockReturnValueOnce(slow.promise)
    .mockResolvedValueOnce(frame(2, true))
    .mockResolvedValueOnce(frame(3))
    .mockReturnValueOnce(leaving.promise);
  const view = render(<Operations access={access} />);
  await advance(0);
  expect(alerts()).toHaveTextContent("当前无告警记录");
  await advance(1999);
  expect(access.request).toHaveBeenCalledTimes(1);
  await advance(1);
  expect(access.request).toHaveBeenCalledTimes(2);
  expect(screen.queryByText("正在读取敞口…")).toBeNull();
  await advance(60000);
  expect(access.request).toHaveBeenCalledTimes(2);
  expect(alerts()).toHaveTextContent("上次快照无告警");
  expect(alerts()).not.toHaveTextContent("当前无告警");
  await refresh();
  expect(access.request.mock.calls[1]?.[1]?.signal?.aborted).toBe(true);
  expect(alerts()).toHaveTextContent("美元净空头 100 USD");
  await act(async () => slow.resolve(frame(99)));
  expect(alerts()).toHaveTextContent("美元净空头 100 USD");
  await advance(1999);
  expect(access.request).toHaveBeenCalledTimes(3);
  await advance(1);
  expect(alerts()).toHaveTextContent("当前无告警记录");
  await advance(2000);
  expect(access.request).toHaveBeenCalledTimes(5);
  view.unmount();
  expect(access.request.mock.calls[4]?.[1]?.signal?.aborted).toBe(true);
  await act(async () => leaving.resolve(frame(100, true)));
  await advance(60000);
  expect(access.request.mock.calls.map(([url, opts]) => [url, opts?.body])).toEqual(
    Array(5).fill(["/risk", undefined]),
  );
});

test("风险轮询在失败和倒退后有界退避，已过期估值不忙等，更新后恢复正常周期", async () => {
  vi.useFakeTimers();
  const access = client();
  access.request
    .mockResolvedValueOnce(frame(2, true))
    .mockRejectedValueOnce(Error("offline"))
    .mockResolvedValueOnce(frame(1))
    .mockResolvedValueOnce(reply({}, 404))
    .mockResolvedValueOnce(reply({}, 503))
    .mockRejectedValueOnce(Error("offline"))
    .mockResolvedValueOnce(frame(3, false, true))
    .mockResolvedValueOnce(frame(4));
  const view = render(<Operations access={access} />);
  await advance(0);
  await advance(2000);
  expect(alerts()).toHaveTextContent("美元净空头 100 USD");
  expect(alerts()).toHaveTextContent("告警来自上次快照");
  expect(document.body).toHaveTextContent("读取失败");
  let count = 2;
  for (const wait of [4000, 8000, 16000, 30000, 30000, 2000]) {
    await advance(wait - 1);
    expect(access.request).toHaveBeenCalledTimes(count);
    await advance(1);
    count++;
    expect(access.request).toHaveBeenCalledTimes(count);
    if (count === 3) {
      expect(document.body).toHaveTextContent("返回版本未更新");
      expect(alerts()).toHaveTextContent("告警来自上次快照");
    }
    if (count === 4) expect(screen.queryByText(/美元净空头/)).toBeNull();
    if (count === 7) expect(alerts()).toHaveTextContent("上次快照无告警");
  }
  expect(alerts()).toHaveTextContent("当前无告警记录");
  expect(document.body).not.toHaveTextContent("数据已过期");
  view.unmount();
  await advance(25000);
  expect(access.request).toHaveBeenCalledTimes(8);
});

test("风险页隐藏即暂停，返回立即重查，撤权清屏后禁止自动重试", async () => {
  vi.useFakeTimers();
  const hidden = vi.spyOn(document, "hidden", "get").mockReturnValue(true);
  const access = client();
  const slow = delayed();
  access.request
    .mockResolvedValueOnce(frame(1))
    .mockReturnValueOnce(slow.promise)
    .mockResolvedValueOnce(frame(2, true))
    .mockResolvedValueOnce(reply({}, 403))
    .mockRejectedValueOnce(Error("offline"))
    .mockResolvedValueOnce(frame(3))
    .mockResolvedValueOnce(frame(4, true));
  const view = render(<Operations access={access} />);
  await advance(5000);
  expect(access.request).not.toHaveBeenCalled();
  hidden.mockReturnValue(false);
  await visibility();
  expect(alerts()).toHaveTextContent("当前无告警记录");
  await advance(2000);
  expect(access.request).toHaveBeenCalledTimes(2);
  hidden.mockReturnValue(true);
  await visibility();
  expect(access.request.mock.calls[1]?.[1]?.signal?.aborted).toBe(true);
  await act(async () => slow.resolve(frame(50)));
  await advance(60000);
  expect(access.request).toHaveBeenCalledTimes(2);
  hidden.mockReturnValue(false);
  await visibility();
  expect(alerts()).toHaveTextContent("美元净空头");
  hidden.mockReturnValue(true);
  await visibility();
  await advance(60000);
  expect(access.request).toHaveBeenCalledTimes(3);
  hidden.mockReturnValue(false);
  await visibility();
  expect(document.body).toHaveTextContent("查阅权限已失效");
  expect(screen.queryByRole("region", { name: "风险告警" })).toBeNull();
  expect(document.body).not.toHaveTextContent("美元净空头");
  hidden.mockReturnValue(true);
  await visibility();
  hidden.mockReturnValue(false);
  await visibility();
  await advance(60000);
  expect(access.request).toHaveBeenCalledTimes(4);
  await refresh();
  await advance(60000);
  expect(access.request).toHaveBeenCalledTimes(5);
  await refresh();
  expect(alerts()).toHaveTextContent("当前无告警记录");
  await advance(2000);
  expect(alerts()).toHaveTextContent("美元净空头");
  expect(access.request).toHaveBeenCalledTimes(7);
  view.unmount();
  hidden.mockRestore();
});

test("手动刷新取消原定的轮询，授权变更后撤掉原帧和在途读取，不沿用对方版本", async () => {
  vi.useFakeTimers();
  const old = client(),
    slow = delayed(),
    pending = delayed();
  old.request
    .mockResolvedValueOnce(frame(8))
    .mockResolvedValueOnce(frame(9, true))
    .mockReturnValueOnce(slow.promise);
  const view = render(<Operations access={old} />);
  await advance(1900);
  await refresh();
  expect(alerts()).toHaveTextContent("美元净空头 100 USD");
  await advance(1999);
  expect(old.request).toHaveBeenCalledTimes(2);
  await advance(1);
  expect(old.request).toHaveBeenCalledTimes(3);
  const next = operator({ ...old.profile, authorizationVersion: "4" });
  next.request.mockReturnValueOnce(pending.promise).mockResolvedValueOnce(frame(2, true));
  view.rerender(<Operations access={next} />);
  expect(old.request.mock.calls[2]?.[1]?.signal?.aborted).toBe(true);
  expect(screen.queryByRole("region", { name: "风险告警" })).toBeNull();
  await act(async () => pending.resolve(frame(1)));
  expect(alerts()).toHaveTextContent("当前无告警记录");
  await act(async () => slow.resolve(frame(99, true)));
  expect(alerts()).toHaveTextContent("当前无告警记录");
  await advance(2000);
  expect(alerts()).toHaveTextContent("美元净空头 100 USD");
  expect(next.request).toHaveBeenCalledTimes(2);
  expect(old.request).toHaveBeenCalledTimes(3);
  const revoked = operator({ ...next.profile, authorizationVersion: "5", grants: [] });
  view.rerender(<Operations access={revoked} />);
  await advance(10000);
  expect(screen.queryByRole("region", { name: "风险告警" })).toBeNull();
  expect(next.request).toHaveBeenCalledTimes(2);
  expect(revoked.request).not.toHaveBeenCalled();
});

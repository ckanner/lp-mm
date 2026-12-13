import { allOrders, orderQuery } from "@lpmm/trading/archive";
import { act, render, screen } from "@testing-library/react";
import { expect, test, vi } from "vitest";
import { archiveSample } from "../../src/archiveSample";
import { Review } from "../../src/Review";

test("本地成交记录独立载入，仅获取本机构数据", async () => {
  window.history.replaceState(null, "", "/?sample=orders");
  const network = vi.spyOn(globalThis, "fetch");
  render(<Review />);
  await act(async () => vi.dynamicImportSettled());
  expect(await screen.findByText("O-3096")).toBeVisible();
  expect(screen.queryByText("澄海资本")).toBeNull();
  expect(network).not.toHaveBeenCalled();
});

test("相同时刻的记录按订单号排序，错配游标和他客编号均不能获取确认单", async () => {
  const signal = new AbortController().signal;
  const filter = orderQuery(allOrders, "");
  const first = await archiveSample.list(filter, signal);
  if (!("items" in first)) throw Error("列表缺失");
  expect(first.items.map((item) => item.orderId)).toEqual([
    "O-3096",
    "O-3095",
    "O-3094",
    "O-3093",
    "O-3092",
  ]);
  const next = await archiveSample.list({ ...filter, cursor: first.nextCursor }, signal);
  expect(next).toMatchObject({
    nextCursor: "",
    items: [{ orderId: "O-3091" }, { orderId: "O-3090" }],
  });
  const daily = orderQuery({ start: "2026-12-11", end: "2026-12-11", pair: "USDT/HKD" }, "");
  expect(await archiveSample.list(daily, signal)).toMatchObject({ items: [{ orderId: "O-3091" }] });
  expect(await archiveSample.list({ ...daily, cursor: first.nextCursor }, signal)).toMatchObject({
    code: "INVALID_REQUEST",
  });
  expect(await archiveSample.detail("O-3096", signal)).toMatchObject({ clientOrderId: "C-3096" });
  expect(await archiveSample.lookup("C-3096", signal)).toMatchObject({ orderId: "O-3096" });
  expect(await archiveSample.confirmation("O-3096", signal)).toContain("O-3096,C-3096,F-3096");
  for (const read of [archiveSample.detail, archiveSample.lookup, archiveSample.confirmation]) {
    expect(await read("OTHER", signal)).toMatchObject({ code: "NOT_FOUND" });
  }
});

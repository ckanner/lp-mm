import type { OrderResult, Quote } from "@lpmm/contracts";
import { act, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, expect, test } from "vitest";
import { QuoteDraft } from "../../src/Dealer";
import { deferred, filled, fixture, quote } from "./fixture";

afterEach(() => sessionStorage.clear());
const button = (name: string) => screen.getByRole("button", { name });
function scene() {
  const { inquiry, gateway } = fixture();
  const draft = (blocked: boolean) => <QuoteDraft item={inquiry} blocked={blocked} />;
  const view = render(draft(false));
  return {
    gateway,
    pause: () => view.rerender(draft(true)),
    resume: () => view.rerender(draft(false)),
  };
}
test("跨停发边界恢复后，已经签发的旧报价必须重新核价", async () => {
  const view = scene();
  await act(async () => button("生成客户报价").click());
  expect(button("确认买入 BTC")).toBeEnabled();
  view.pause();
  expect(screen.getByText("暂停新报价与提交")).toBeVisible();
  view.resume();
  expect(screen.queryByRole("button", { name: "确认买入 BTC" })).toBeNull();
  expect(button("生成客户报价")).toBeEnabled();
  expect(view.gateway.quote).toHaveBeenCalledTimes(1);
  expect(view.gateway.place).not.toHaveBeenCalled();
});
test("跨停发边界丢弃在途核价，恢复后不得应用迟到报价", async () => {
  const view = scene(),
    delayed = deferred<Quote>();
  view.gateway.quote.mockReturnValueOnce(delayed.promise);
  fireEvent.click(button("生成客户报价"));
  view.pause();
  expect(view.gateway.quote.mock.calls[0]?.[1].aborted).toBe(true);
  view.resume();
  await act(async () => delayed.resolve(quote));
  expect(screen.queryByRole("button", { name: "确认买入 BTC" })).toBeNull();
  expect(button("生成客户报价")).toBeEnabled();
  expect(view.gateway.place).not.toHaveBeenCalled();
});
test("停发只阻断新增，请求已经提交时保留原单号和成交回执", async () => {
  const view = scene(),
    delayed = deferred<OrderResult>();
  view.gateway.place.mockReturnValueOnce(delayed.promise);
  await act(async () => button("生成客户报价").click());
  fireEvent.click(button("确认买入 BTC"));
  const order = view.gateway.place.mock.calls[0]?.[0];
  if (!order) throw Error("缺少原单");
  view.pause();
  expect(screen.getByText(order.clientOrderId)).toBeVisible();
  await act(async () => delayed.resolve(filled(order)));
  expect(screen.getByText("O-1")).toBeVisible();
  view.resume();
  expect(screen.getByText(order.clientOrderId)).toBeVisible();
  expect(view.gateway.place).toHaveBeenCalledTimes(1);
});

import { act, fireEvent, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, test, vi } from "vitest";
import DealerSample from "../../src/DealerSample";
import { localHalt, localManual, localRisk } from "../../src/dealerDesk";
import { delegatedReceipts } from "../../src/sampleAccount";
import { btc, localVenue } from "../../src/venue";

afterEach(() => {
  sessionStorage.clear();
  delegatedReceipts.clear();
  vi.useRealTimers();
});
const button = (name: string | RegExp) => screen.getByRole("button", { name });
const present = (text: string) => expect(document.body).toHaveTextContent(text);

test("交易员手工报价独立编号、单档仅一次成交。内部账户无改价入口", async () => {
  const user = userEvent.setup();
  render(<DealerSample />);
  await user.click(button("生成客户报价"));
  await user.click(button("手工改价"));
  present("直接交易腿 BTC/USDT");
  present("原单价 70090.00");
  const input = screen.getByLabelText("拟改后单价");
  await user.type(input, "70019.99");
  expect(input).toBeInvalid();
  present("优于成本");
  await user.clear(input);
  await user.type(input, "70080.00");
  expect(button("生成单档手工报价")).toBeDisabled();
  await user.type(screen.getByLabelText("改价原因"), "委托大额交易");
  await user.click(button("生成单档手工报价"));
  present("原因为委托大额交易");
  present("报价 Q-D-");
  present("7,008.00 USDT");
  present("60.00 USDT");
  expect(screen.queryByText(/已成交/)).toBeNull();
  expect(screen.queryByText("手工改价")).toBeNull();
  await user.click(button("确认买入 BTC"));
  present("已成交");
  present("70,080.00 USDT");
  present("7,008.00 USDT");
  expect(screen.queryByText("再次成交")).toBeNull();
  await user.click(screen.getByText("交易员改价记录"));
  present("DEMO-DEALER");
  present("委托大额交易");
  await user.click(button("重新询价"));
  expect(document.body).not.toHaveTextContent("委托大额交易");
  await user.click(button(/南湾资产/));
  await user.click(button("生成客户报价"));
  present("0.0075 HKD");
  await user.click(button("手工改价"));
  await user.type(screen.getByLabelText("拟改后单价"), "7.7910");
  await user.type(screen.getByLabelText("改价原因"), "外汇委托");
  await user.click(button("生成单档手工报价"));
  present("0.0055 HKD");
  present("1,558,200.00 HKD");
  await user.click(button(/内部账户/));
  await user.click(button("生成内部报价"));
  expect(screen.queryByText("手工改价")).toBeNull();
  await user.click(button("确认买入 ETH"));
  expect(delegatedReceipts.size).toBe(1);
  expect([...delegatedReceipts.values()][0]).toMatchObject({
    price: "70080.00",
    amount: "7008.00",
    pair: "BTC/USDT",
  });
  expect(JSON.stringify([...delegatedReceipts.values()])).not.toMatch(
    /DEMO-DEALER|委托大额交易|M-|70090/,
  );
});
test("模拟服务端另行复核委托目标、有效期、改价原因、数量、成本与偏离，已用报价不能派生", async () => {
  const venue = localVenue(
    btc,
    { BUY: [{ quantity: "0.1", price: "70090.00" }], SELL: [] },
    { outcome: "normal", single: true },
    new Map(),
  );
  const { derive } = localManual(
    "A",
    btc,
    { BUY: [{ quantity: "0.10", price: "70000", indicative: "70090" }], SELL: [] },
    venue,
  );
  const signal = new AbortController().signal;
  const quote = await venue.gateway.quote(
    { side: "BUY", pair: "BTC/USDT", quantity: "0.05" },
    signal,
  );
  if ("code" in quote) throw Error(quote.code);
  const change = {
    targetId: "A",
    quoteId: quote.quoteId,
    quantity: "0.05",
    price: "70080.00",
    reason: "委托调整",
  };
  await expect(derive({ ...change, targetId: "B" }, signal)).resolves.toMatchObject({
    code: "FORBIDDEN",
  });
  await expect(derive({ ...change, quoteId: "unavailable" }, signal)).resolves.toMatchObject({
    code: "NO_QUOTE",
  });
  for (const patch of [
    { quantity: "0.11" },
    { reason: " " },
    { reason: "a".repeat(121) },
    { price: "69999.99" },
    { price: "80000" },
  ])
    await expect(derive({ ...change, ...patch }, signal)).resolves.toMatchObject({
      code: "INVALID_AMOUNT",
    });
  await expect(derive(change, AbortSignal.abort())).rejects.toBeTruthy();
  vi.useFakeTimers();
  vi.setSystemTime(Date.now() + 31000);
  await expect(derive(change, signal)).resolves.toMatchObject({ code: "NO_QUOTE" });
  vi.useRealTimers();
  const delayed = derive(change, signal);
  await venue.gateway.place({
    clientOrderId: "O-A",
    quoteId: quote.quoteId,
    quantity: "0.05",
    seenPrice: "70090.00",
  });
  await expect(delayed).resolves.toMatchObject({ code: "NO_QUOTE" });
  await expect(derive(change, signal)).resolves.toMatchObject({ code: "NO_QUOTE" });
  const next = await venue.gateway.quote({ side: "BUY", pair: "BTC/USDT" }, signal);
  if ("code" in next) throw Error(next.code);
  const manual = await derive({ ...change, quoteId: next.quoteId }, signal);
  if ("code" in manual) throw Error(manual.code);
  expect(manual.quoteId).not.toBe(next.quoteId);
  await expect(derive({ ...change, quoteId: manual.quoteId }, signal)).resolves.toMatchObject({
    code: "FORBIDDEN",
  });
});
test("模拟风险使用原状态时间，到期重新读取才展示可新增量，停发后仍保留外单占用", async () => {
  vi.useFakeTimers();
  vi.setSystemTime(Date.now() - 60000);
  render(<DealerSample />);
  await act(async () => button("持仓与敞口").click());
  present("已记账净头寸");
  expect(screen.getByRole("table", { name: "各币种头寸与保证金" })).toHaveTextContent("68,000.00");
  present("状态待核实 · 只查原单，不重发");
  present("带内等待");
  present("外单 H-7016");
  expect(screen.queryByRole("button", { name: /穿透|查看外单/ })).toBeNull();
  present("未知");
  act(() => vi.advanceTimersByTime(91000));
  present("数据已过期");
  present("待刷新");
  await act(async () => button("刷新快照").click());
  present("到期待处理");
  expect(screen.queryByText("待刷新")).toBeNull();
  const signal = new AbortController().signal;
  const snapshot = await localRisk(signal);
  expect(snapshot.positions[1]).toMatchObject({ reason: "DUE", sendable: "0.12" });
  await act(async () => button("一键停止新对冲").click());
  present("控制端已收到停发请求");
  present("已暂停");
  present("存量外单继续查证");
  const id = localHalt.current().commandId;
  expect(await localHalt.halt("another")).toMatchObject({ commandId: id });
  await expect(localHalt.inspect("another", signal)).rejects.toThrow("指令不匹配");
  await act(async () => button("查询停发进度").click());
  present("各执行端停发中");
  present("待确认");
  present("已停发");
  expect(screen.queryByText("全部执行端已停发")).toBeNull();
  await act(async () => button("查询停发进度").click());
  present("全部执行端已停发");
  fireEvent.click(button("返回报价"));
  present("暂停新报价与提交");
});

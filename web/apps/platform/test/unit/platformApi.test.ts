import { expect, test } from "vitest";
import { portfolio } from "../../src/live/platformApi";
import { access, btc, first, intent, quote, receipt, reply, unavailable } from "../liveSample";

const signal = new AbortController().signal;
const filters = { pair: "BTC/USDT", from: "", to: "", limit: 5, cursor: "" };

test("平台接口绑定目标账户及协议精度，订单只传四项公开字段", async () => {
  const client = access();
  const api = portfolio(client, first);
  const { gateway } = api.trading(btc);
  const data = quote();
  client.request.mockResolvedValueOnce(reply({ items: [btc] }));
  expect(await api.directory(signal)).toEqual([btc]);
  client.request.mockResolvedValueOnce(reply(data));
  expect(await gateway.quote({ pair: "BTC/USDT", side: "BUY" }, signal)).toEqual(data);
  await expect(gateway.quote({ pair: "USDT/HKD", side: "BUY" }, signal)).rejects.toThrow();
  client.request.mockResolvedValueOnce(reply(receipt));
  expect(await gateway.place(intent)).toMatchObject({ state: "filled", receipt });
  expect(client.request.mock.calls[2]).toEqual([
    "/orders",
    { account: "AC1", body: JSON.stringify(intent) },
  ]);
  client.request.mockResolvedValueOnce(reply(data));
  expect(await gateway.refresh("Q-71", signal)).toEqual(data);
  expect(client.request.mock.calls[3]).toEqual(["/quotes/Q-71", { account: "AC1", signal }]);
  expect(() => gateway.refresh("../orders", signal)).toThrow("编号不合法");
  expect(client.request.mock.calls.every(([, input]) => input?.account === "AC1")).toBe(true);
});
test("下单回执未知只查原号，查空、异号仍保留，变价验证同一报价", async () => {
  const client = access(),
    api = portfolio(client, first);
  const { gateway } = api.trading(btc);
  client.request.mockResolvedValueOnce(reply({ items: [] }, 500));
  await expect(api.directory(signal)).rejects.toThrow();
  client.request.mockResolvedValueOnce(unavailable);
  expect(await gateway.refresh("Q-71", signal)).toMatchObject({ code: "NOT_FOUND" });
  client.request.mockResolvedValueOnce(
    reply({ code: "PRICE_CHANGED", requestId: "P", currentQuote: quote() }, 409),
  );
  expect(await gateway.place(intent)).toMatchObject({ state: "rejected", next: "refresh" });
  client.request.mockResolvedValueOnce(reply({ code: "RESULT_UNKNOWN", requestId: "P" }, 503));
  expect(await gateway.place(intent)).toMatchObject({ state: "unresolved" });
  client.request
    .mockResolvedValueOnce(unavailable)
    .mockResolvedValueOnce(reply({ ...receipt, clientOrderId: "OTHER" }))
    .mockResolvedValueOnce(reply(receipt));
  expect(await gateway.lookup(intent.clientOrderId)).toBeUndefined();
  expect(await gateway.lookup(intent.clientOrderId)).toBeUndefined();
  expect(await gateway.lookup(intent.clientOrderId)).toEqual(receipt);
  expect(client.request.mock.calls.slice(-3).map(([url]) => url)).toEqual(
    Array(3).fill("/orders/by-client-id/C-71"),
  );
});
test("记录查询使用过滤条件和游标，详情与导出分别鉴权", async () => {
  const client = access(),
    api = portfolio(client, first).archive();
  const page = { items: [receipt], nextCursor: "" };
  client.request
    .mockResolvedValueOnce(reply(page))
    .mockResolvedValueOnce(reply(receipt))
    .mockResolvedValueOnce(reply(receipt))
    .mockResolvedValueOnce({ status: 200, body: "csv" });
  expect(await api.list(filters, signal)).toEqual(page);
  expect(client.request.mock.calls[0]?.[1]?.query?.toString()).toBe("pair=BTC%2FUSDT&limit=5");
  expect(await api.detail("O-71", signal)).toEqual(receipt);
  expect(await api.lookup("C-71", signal)).toEqual(receipt);
  expect(await api.confirmation("O-71", signal)).toBe("csv");
  expect(client.request.mock.calls[3]).toEqual([
    "/orders/O-71/confirmation",
    { account: "AC1", signal, csv: true },
  ]);
  client.request.mockResolvedValue(unavailable);
  for (const response of [
    await api.list(filters, signal),
    await api.detail("O-71", signal),
    await api.confirmation("O-71", signal),
  ]) {
    expect(response).toMatchObject({ code: "NOT_FOUND" });
  }
});

test("新目录数量缩为四位后仍能原号查证、读详情和翻页，新委托保留较窄限制", async () => {
  const client = access();
  const api = portfolio(client, first);
  const reduced = { ...btc, precision: { quantity: 4, amount: 2, price: 2 } };
  const old = {
    ...receipt,
    quantity: "0.00012345",
    usedQuantity: "0.00012345",
    price: "70090.001",
    amount: "8.65261",
  };
  const page = { items: [old], nextCursor: "" };
  const { gateway } = api.trading(reduced);
  const history = api.archive();
  client.request
    .mockResolvedValueOnce(reply(old))
    .mockResolvedValueOnce(reply(old))
    .mockResolvedValueOnce(reply(page));
  expect(await gateway.lookup(intent.clientOrderId)).toEqual(old);
  expect(await history.detail("O-71", signal)).toEqual(old);
  expect(await history.list(filters, signal)).toEqual(page);
  await expect(gateway.place({ ...intent, quantity: old.quantity })).rejects.toThrow();
  expect(client.request).toHaveBeenCalledTimes(3);
});

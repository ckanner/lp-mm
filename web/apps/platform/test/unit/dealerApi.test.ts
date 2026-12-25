import { pending } from "@lpmm/session/pending";
import { afterEach, expect, test } from "vitest";
import { halt, ladder, risk, running } from "../../../../test/dealerSample";
import { control, inquiry } from "../../src/live/dealerApi";
import { portfolio } from "../../src/live/platformApi";
import { access, btc, first, quote, reply, unavailable } from "../liveSample";

const signal = new AbortController().signal;
afterEach(() => sessionStorage.clear());
test("真实交易员行情按原账户与币对读取，内部交易和未获授权不得手工改价", async () => {
  const client = access("dealer"),
    account = portfolio(client, first).trading(btc);
  client.request
    .mockResolvedValueOnce(reply(ladder()))
    .mockResolvedValueOnce(reply(ladder()))
    .mockResolvedValueOnce(reply({ ...ladder(), manualAllowed: false }));
  const active = await inquiry(client, account, btc, false, signal);
  expect(client.request.mock.calls[0]).toEqual([
    "/trader/ladder",
    { account: first.id, query: new URLSearchParams({ pair: "BTC/USDT" }), signal },
  ]);
  expect(active.source.BUY).toEqual(ladder().buy);
  expect(active.manual?.maxDeviationBps).toBe("8");
  expect((await inquiry(client, account, btc, true, signal)).manual).toBeUndefined();
  expect((await inquiry(client, account, btc, false, signal)).manual).toBeUndefined();
  const change = {
    targetId: first.id,
    quoteId: "Q-71",
    quantity: "0.10",
    price: "70089.00",
    reason: "客户约价",
  };
  const signed = {
    ...quote(),
    quoteId: "Q-new",
    levels: [{ quantity: "0.10", price: change.price }],
  };
  client.request.mockResolvedValueOnce(reply(signed)).mockResolvedValueOnce(unavailable);
  await expect(active.manual?.derive(change, signal)).resolves.toEqual(signed);
  expect(client.request.mock.calls[3]).toEqual([
    "/trader/quotes/manual",
    { account: first.id, signal, body: JSON.stringify(change) },
  ]);
  await expect(active.manual?.derive(change, signal)).resolves.toMatchObject({ code: "NOT_FOUND" });
  await expect(active.manual?.derive({ ...change, targetId: "SELF" }, signal)).rejects.toThrow();
  expect(client.request).toHaveBeenCalledTimes(5);
  client.request.mockResolvedValueOnce(reply({ ...ladder(), buy: [] }));
  const sell = await inquiry(client, account, btc, false, signal, "0.01");
  expect(sell.side).toBe("SELL");
  expect(sell.quantity).toBe("0.01");
});
test("全局控制和持仓不携带当前客户，未收齐回执不能解除停发原号", async () => {
  const client = access("dealer");
  const feed = control(client);
  const record = pending(client.profile, "controls");
  expect(feed.unknown()).toMatchObject({ revision: "0", phase: "UNKNOWN", commandId: "" });
  const progress = halt("K", false);
  client.request
    .mockResolvedValueOnce(reply(running))
    .mockResolvedValueOnce(reply(risk()))
    .mockResolvedValueOnce(reply(progress))
    .mockResolvedValueOnce(reply(progress))
    .mockResolvedValueOnce(reply(halt("K")))
    .mockResolvedValueOnce(reply(halt("K")));
  expect(await feed.read(signal)).toEqual(running);
  expect((await feed.positions(signal)).balances[0]).toMatchObject({
    asset: "BTC",
    net: "6.70",
    venue: "8",
    broker: null,
  });
  expect(await feed.halt("K", signal)).toEqual(progress);
  expect(record.read()?.operationId).toBe("K");
  expect(await feed.read(signal)).toEqual(halt("K"));
  expect(record.read()).toBeUndefined();
  expect(client.request.mock.calls).toEqual([
    ["/trader/control", { signal }],
    ["/trader/positions", { signal }],
    ["/trader/halt", { body: JSON.stringify({ commandId: "K" }) }],
    ["/trader/control", { signal }],
    ["/trader/halt/K", { signal }],
    ["/trader/control", { signal }],
  ]);
});
test("停发未知结果重载只查原指令并复核全局，伪造范围和旧版本保留原号", async () => {
  const client = access("dealer"),
    record = pending(client.profile, "controls");
  const initial = control(client);
  client.request.mockRejectedValueOnce(Error("timeout"));
  await expect(initial.halt("K", signal)).rejects.toThrow();
  expect(record.read()?.operationId).toBe("K");
  const feed = control(client),
    waiting = halt("K", false),
    complete = halt("K");
  expect(feed.unknown().commandId).toBe("K");
  client.request.mockResolvedValueOnce(reply(waiting)).mockResolvedValueOnce(reply(waiting));
  await expect(feed.read(signal)).resolves.toEqual(waiting);
  client.request.mockResolvedValueOnce(reply(halt("other")));
  await expect(feed.read(signal)).rejects.toThrow("指令不一致");
  for (const bad of [
    { ...waiting, revision: "7" },
    { ...waiting, commandId: "other" },
    { ...waiting, phase: "RECEIVED" },
    { ...waiting, requestedAt: "2026-12-12T13:00:01.000Z" },
    { ...complete, required: ["A"], nodes: [complete.nodes[0]] },
    {
      ...complete,
      required: ["A", "D"],
      nodes: [complete.nodes[0], { ...complete.nodes[1], id: "D" }],
    },
    { ...waiting, nodes: waiting.nodes.map((item) => ({ ...item, state: "PENDING", at: "" })) },
    {
      ...waiting,
      nodes: waiting.nodes.map((item) => ({ ...item, at: "2026-12-12T13:01:12.000Z" })),
    },
  ]) {
    client.request.mockResolvedValueOnce(reply(waiting)).mockResolvedValueOnce(reply(bad));
    await expect(feed.read(signal)).rejects.toThrow();
    expect(record.read()?.operationId).toBe("K");
  }
  client.request
    .mockResolvedValueOnce(reply(waiting))
    .mockResolvedValueOnce(reply({ ...complete, revision: waiting.revision }));
  expect((await feed.read(signal)).phase).toBe("STOPPED");
  expect(record.read()).toBeUndefined();
  expect(
    client.request.mock.calls
      .slice(1)
      .every(
        ([path, input]) => ["/trader/halt/K", "/trader/control"].includes(path) && !input?.body,
      ),
  ).toBe(true);
});
test("历史停发已确认但有更新的恢复指令，以全局事实为准，旧的快照不得重新覆盖", async () => {
  const client = access("dealer"),
    feed = control(client);
  const record = pending(client.profile, "controls");
  const active = { ...running, revision: "10" };
  const previous = halt("K");
  client.request.mockResolvedValueOnce(reply(previous)).mockResolvedValueOnce(reply(active));
  expect(await feed.halt("K", signal)).toEqual(active);
  expect(record.read()).toBeUndefined();
  client.request.mockResolvedValueOnce(reply(previous));
  await expect(feed.read(signal)).rejects.toThrow("范围或版本");
  client.request.mockResolvedValueOnce(reply(previous)).mockResolvedValueOnce(reply(active));
  expect(await feed.read(signal, "K")).toEqual(active);
  expect(client.request.mock.calls.map(([path]) => path)).toEqual([
    "/trader/halt",
    "/trader/control",
    "/trader/control",
    "/trader/halt/K",
    "/trader/control",
  ]);
});
test("历史原号与最新状态分开核验，初读异常仍可停发，控制读失败绝不显示已停", async () => {
  const client = access("dealer"),
    feed = control(client),
    record = pending(client.profile, "controls");
  const ack = halt("K");
  client.request
    .mockResolvedValueOnce(unavailable)
    .mockResolvedValueOnce(reply(ack))
    .mockResolvedValueOnce(unavailable);
  await expect(feed.read(signal)).rejects.toThrow();
  await expect(feed.halt("K", signal)).rejects.toThrow();
  expect(feed.unknown().commandId).toBe("K");
  // Pressed anew without an answer, then the original once more.
  client.request.mockResolvedValueOnce(unavailable);
  await expect(feed.halt("different", signal)).rejects.toThrow();
  expect(feed.unknown().commandId).toBe("different");
  expect(record.read()?.operationId).toBe("different");
  client.request.mockResolvedValueOnce(unavailable);
  await expect(feed.halt("K", signal)).rejects.toThrow();
  expect(record.read()?.operationId).toBe("K");
  client.request.mockResolvedValueOnce(reply(ack)).mockResolvedValueOnce(reply(running));
  await expect(feed.read(signal)).rejects.toThrow("范围或版本");
  expect(feed.unknown().phase).toBe("UNKNOWN");
  client.request.mockResolvedValueOnce(reply(ack)).mockResolvedValueOnce(reply(ack));
  expect(await feed.read(signal)).toEqual(ack);
  expect(client.request.mock.calls.flatMap(([, input]) => input?.body ?? [])).toEqual(
    ["K", "different", "K"].map((commandId) => JSON.stringify({ commandId })),
  );
});
test("指令记录损坏不发新命令；读取已取消时不释放原始指令号", async () => {
  const client = access("dealer"),
    feed = control(client);
  const record = pending(client.profile, "controls");
  record.reserve("K", "halt");
  const done = halt("K"),
    controller = new AbortController();
  client.request.mockResolvedValueOnce(reply(done)).mockImplementationOnce(async () => {
    controller.abort();
    return reply(done);
  });
  await expect(feed.read(controller.signal)).rejects.toThrow();
  expect(record.read()?.operationId).toBe("K");
  const key = sessionStorage.key(0);
  if (!key) throw Error();
  sessionStorage.setItem(key, "{");
  expect(feed.unknown().phase).toBe("UNKNOWN");
  await expect(feed.halt("different", signal)).rejects.toThrow();
  expect(client.request.mock.calls).toHaveLength(2);
});

test("同版本停发确认不能退回处理中，失真的原号回执不能授权恢复", async () => {
  const client = access("dealer"),
    feed = control(client);
  const done = halt("K");
  client.request
    .mockResolvedValueOnce(reply(done))
    .mockResolvedValueOnce(reply({ ...done, phase: "STOPPING" }));
  expect((await feed.read(signal)).phase).toBe("STOPPED");
  await expect(feed.read(signal)).rejects.toThrow("已有回执冲突");
  client.request.mockResolvedValueOnce(
    reply({ ...done, nodes: [done.nodes[0], { ...done.nodes[1], state: "PENDING" }] }),
  );
  await expect(feed.read(signal, "K")).rejects.toThrow("回执不完整");
  expect(client.request.mock.calls.map(([path]) => path)).toEqual([
    "/trader/control",
    "/trader/control",
    "/trader/halt/K",
  ]);
});

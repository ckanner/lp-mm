import type { OrderResult, Quote, Receipt } from "@lpmm/contracts";
import { journal } from "@lpmm/session/intent";
import { act, renderHook } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import { quoteSide } from "../../src/pricing";
import { useTrade } from "../../src/trade";
import { deferred, fixture, market, quote, receipt, request } from "./fixture";

afterEach(() => {
  sessionStorage.clear();
  vi.useRealTimers();
});
function prepare(open = true) {
  const { gateway, account, opening } = fixture();
  const hook = renderHook(() => useTrade(account, market, open ? opening : undefined));
  return { ...hook, account, gateway, opening, ledger: journal(account.subject) };
}

test("不接受未知交易方向", () => expect(() => quoteSide("N/A")).toThrow("方向不合法"));
test("发单前在同一批次锁定主体与所见单价，禁止确认、按档和键盘事件穿透", async () => {
  const { gateway, result, ledger } = prepare();
  const { submit } = result.current;
  const nextId = vi.spyOn(crypto, "randomUUID");
  await act(async () =>
    Promise.all([submit("0.05"), submit("0.15"), submit("0.10")]).then(() => {}),
  );
  expect(gateway.place).toHaveBeenCalledTimes(1);
  expect(nextId).toHaveBeenCalledTimes(1);
  const intent = gateway.place.mock.calls[0]?.[0];
  expect(intent).toMatchObject({ quantity: "0.05", quoteId: "Q-1", seenPrice: "70090.00" });
  expect(Object.isFrozen(intent)).toBe(true);
  expect(result.current.stage).toMatchObject({ kind: "filled", review: false });
  expect(ledger.pending()).toBeNull();
  await act(async () => {
    await submit("0.05");
    await result.current.submit("0.05");
    await result.current.lookup();
  });
  expect(gateway.place).toHaveBeenCalledTimes(1);
  expect(gateway.lookup).not.toHaveBeenCalled();
});
test("到期瞬间与越界输入在事件处理器内再次复核", async () => {
  vi.useFakeTimers();
  const { gateway, result } = prepare();
  await act(async () => {
    await result.current.submit("0.21");
  });
  vi.setSystemTime(Date.now() + 30000);
  await act(async () => {
    await result.current.submit("0.05");
  });
  expect(gateway.place).not.toHaveBeenCalled();
});
test("离线时既不排队下单也不发询价，联网后不自动发送", async () => {
  const online = vi.spyOn(navigator, "onLine", "get").mockReturnValue(false);
  const { result, gateway } = prepare();
  await act(() => result.current.submit("0.05"));
  expect(result.current.stage.kind).toBe("offline");
  await act(() => result.current.request(request));
  online.mockReturnValue(true);
  window.dispatchEvent(new Event("online"));
  expect(gateway.place).not.toHaveBeenCalled();
  expect(gateway.quote).not.toHaveBeenCalled();
});
test("仅新询价的公开拒绝可按请求号追查，刷新、改价和服务异常不冒用", async () => {
  const { gateway, result, opening } = prepare(false);
  for (const code of ["NO_QUOTE", "INVENTORY_UNKNOWN", "LIMIT_EXCEEDED", "MARKET_CLOSED"]) {
    gateway.quote.mockResolvedValueOnce({ code, requestId: "try-1" });
    await act(() => result.current.request(request));
    expect(result.current.stage).toEqual({ kind: "failed", code, requestId: "try-1" });
  }
  const other = { code: "NO_QUOTE", requestId: "other" };
  gateway.refresh.mockResolvedValueOnce(other);
  await act(() => result.current.request(request, opening));
  expect(result.current.stage).toEqual({ kind: "failed", code: other.code });
  await act(() =>
    result.current.request(request, undefined, {
      issue: async () => other,
      valid: () => false,
    }),
  );
  expect(result.current.stage).toEqual({ kind: "failed", code: other.code });
  gateway.quote.mockResolvedValueOnce({ code: "RESULT_UNKNOWN", requestId: "pending" });
  await act(() => result.current.request(request));
  expect(result.current.stage).toEqual({ kind: "failed", code: "RESULT_UNKNOWN" });
});

test("过时询价与刷新回滚被拒，错误只带公开码和询价号", async () => {
  const { gateway, result, opening } = prepare(false);
  for (const response of [
    { ...quote, quoteId: "OTHER" },
    { ...quote, revision: "2" },
    { ...quote, pair: "ETH/USDT" },
    { ...quote, side: "SELL" },
  ]) {
    gateway.refresh.mockResolvedValueOnce(response);
    await act(() => result.current.request(request, opening));
    expect(result.current.stage).toEqual({ kind: "failed", code: "NO_QUOTE" });
  }
  gateway.quote
    .mockRejectedValueOnce(new Error("private failure"))
    .mockResolvedValueOnce({ requestId: "X", code: "MARKET_CLOSED" });
  await act(() => result.current.request(request));
  expect(result.current.stage).toEqual({ kind: "failed", code: "NO_QUOTE" });
  await act(() => result.current.request(request));
  expect(result.current.stage).toEqual({ kind: "failed", code: "MARKET_CLOSED", requestId: "X" });
  await act(() => result.current.request(request, opening));
  expect(result.current.stage.kind).toBe("ready");
});
test.each(["resolve", "reject"])("用户撤销时中止读取并忽略迟到响应 %s", async (mode) => {
  const { result, gateway } = prepare(false);
  const pending = deferred<Quote>();
  gateway.quote.mockReturnValueOnce(pending.promise);
  const send = result.current.request;
  let first: Promise<void>;
  act(() => {
    first = send(request);
    send(request);
  });
  await act(() => result.current.request(request));
  expect(gateway.quote).toHaveBeenCalledTimes(1);
  act(() => result.current.clear());
  expect(gateway.quote.mock.calls[0]?.[1].aborted).toBe(true);
  await act(async () => {
    if (mode === "resolve") pending.resolve(quote);
    else pending.reject(new Error("cancelled"));
    await first;
  });
  expect(result.current.stage.kind).toBe("draft");
});
test("提交前其他视图已记录原号时退回原单查询，不覆盖旧意图", async () => {
  const { result, gateway, ledger } = prepare();
  ledger.reserve("OLD");
  await act(() => result.current.submit("0.05"));
  expect(result.current.stage).toEqual({ kind: "pending", phase: "unknown", id: "OLD" });
  expect(gateway.place).not.toHaveBeenCalled();
});
test("浏览器无法安全保存原号时禁止发送", async () => {
  const { result, gateway } = prepare();
  vi.spyOn(Storage.prototype, "setItem").mockImplementationOnce(() => {
    throw new Error("quota");
  });
  await act(() => result.current.submit("0.05"));
  expect(result.current.stage.kind).toBe("unavailable");
  expect(gateway.place).not.toHaveBeenCalled();
  vi.spyOn(Storage.prototype, "getItem").mockImplementationOnce(() => {
    throw new Error("blocked");
  });
  expect(prepare().result.current.stage.kind).toBe("unavailable");
});
test("超时、查空、断线、错误原号均只允许继续查原单，过期后仍可找回", async () => {
  vi.useFakeTimers();
  const { result, gateway, ledger } = prepare();
  gateway.place.mockRejectedValueOnce(new Error("timeout"));
  await act(() => result.current.submit("0.05"));
  const id = ledger.pending();
  expect(id).toBeTruthy();
  const unknown = { kind: "pending", phase: "unknown", id };
  expect(result.current.stage).toEqual(unknown);
  act(() => result.current.clear());
  await act(() => result.current.request(request));
  expect(gateway.quote).not.toHaveBeenCalled();
  expect(result.current.stage).toEqual(unknown);
  vi.advanceTimersByTime(35000);
  gateway.lookup
    .mockResolvedValueOnce(undefined)
    .mockRejectedValueOnce(new Error("disconnect"))
    .mockResolvedValueOnce(receipt("wrong"));
  for (let i = 0; i < 3; i++) {
    const read = result.current.lookup;
    await act(async () => {
      await Promise.all([read(), read()]);
    });
    expect(result.current.stage).toEqual(unknown);
    expect(ledger.pending()).toBe(id);
  }
  await act(() => result.current.lookup());
  expect(result.current.stage).toMatchObject({
    kind: "filled",
    review: false,
    receipt: { clientOrderId: id },
  });
  expect(gateway.lookup).toHaveBeenCalledTimes(4);
  expect(gateway.place).toHaveBeenCalledTimes(1);
  expect(ledger.pending()).toBeNull();
});
test.each([
  ["quoteId", "Q-OTHER"],
  ["pair", "ETH/USDT"],
  ["side", "SELL"],
  ["quantity", "0.06"],
  ["price", "1.00"],
])("同号原始回执的 %s 不同需人工复核", async (field, value) => {
  const { gateway, result } = prepare();
  gateway.place.mockImplementationOnce(async (order) => ({
    state: "filled",
    receipt: { ...receipt(order.clientOrderId), [field]: value },
    requiresReview: false,
  }));
  await act(() => result.current.submit("0.05"));
  expect(result.current.stage).toMatchObject({ kind: "filled", review: true });
});
test.each(["resolve", "reject"])(
  "代客切换后旧订单迟到不更新新主体，返回原账户仍须查原号 %s",
  async (mode) => {
    const { gateway, result, ledger, unmount } = prepare();
    const pending = deferred<OrderResult>();
    gateway.place.mockReturnValueOnce(pending.promise);
    let first: Promise<void>;
    act(() => {
      first = result.current.submit("0.05");
    });
    const id = ledger.pending();
    unmount();
    const other = fixture("B");
    expect(renderHook(() => useTrade(other.account, market)).result.current.stage.kind).toBe(
      "draft",
    );
    await act(async () => {
      if (mode === "resolve")
        pending.resolve({ state: "filled", receipt: receipt(String(id)), requiresReview: false });
      else pending.reject(new Error("late"));
      await first;
    });
    const restored = prepare();
    expect(restored.result.current.stage).toEqual({ kind: "pending", phase: "unknown", id });
    await act(() => restored.result.current.lookup());
    expect(restored.result.current.stage).toMatchObject({ kind: "filled", review: true });
  },
);
test.each(["resolve", "reject"])("未决查证期间切换，保持原账户的锁 %s", async (mode) => {
  const { result, ledger, gateway, unmount } = prepare();
  gateway.place.mockResolvedValueOnce({ state: "unresolved", clientOrderId: "X", next: "lookup" });
  await act(() => result.current.submit("0.05"));
  const id = ledger.pending();
  const pending = deferred<Receipt>();
  gateway.lookup.mockReturnValueOnce(pending.promise);
  let read!: Promise<void>;
  act(() => {
    read = result.current.lookup();
  });
  await act(() => result.current.lookup());
  expect(gateway.lookup).toHaveBeenCalledTimes(1);
  unmount();
  if (mode === "resolve") pending.resolve(receipt(String(id)));
  else pending.reject(new Error("late"));
  await read;
  expect(ledger.pending()).toBe(id);
});
test("明确拒绝先刷新，用户再确认保留原号和新价格，成功后新意图重新生成编号", async () => {
  const { result, gateway, opening } = prepare();
  gateway.place.mockImplementationOnce(async ({ clientOrderId }) => ({
    state: "rejected",
    clientOrderId,
    next: "refresh",
    problem: { requestId: "R", code: "PRICE_CHANGED", currentQuote: quote },
  }));
  await act(() => result.current.submit("0.05"));
  expect(result.current.stage.kind).toBe("rejected");
  gateway.refresh.mockResolvedValueOnce({
    ...quote,
    revision: "4",
    levels: [{ quantity: "0.15", price: "70091.00" }],
  });
  await act(() => result.current.request(request, opening));
  expect(gateway.place).toHaveBeenCalledTimes(1);
  await act(() => result.current.submit("0.05"));
  const first = gateway.place.mock.calls[0]?.[0];
  expect(gateway.place.mock.calls[1]?.[0]).toEqual({ ...first, seenPrice: "70091.00" });
  act(() => result.current.clear());
  await act(() => result.current.request(request));
  await act(() => result.current.submit("0.05"));
  expect(gateway.place.mock.calls[2]?.[0].clientOrderId).not.toBe(first?.clientOrderId);
});

test.each(["before", "during", "error", "wrong", "superseded"])(
  "卸载后只解除同一主体同号的明确拒绝，已重开的查证也不再锁死 %s",
  async (mode) => {
    const { result, ledger, gateway, unmount } = prepare();
    const reply = deferred<OrderResult>();
    gateway.place.mockReturnValueOnce(reply.promise);
    let posting!: Promise<void>;
    act(() => {
      posting = result.current.submit("0.05");
    });
    const id = String(ledger.pending());
    unmount();
    const other = fixture("B");
    const otherLedger = journal(other.account.subject);
    otherLedger.reserve(id);
    const otherView = renderHook(() => useTrade(other.account, market));
    const read = deferred<Receipt | undefined>();
    const reopened = mode === "during" || mode === "error" ? prepare() : undefined;
    let lookup: Promise<void> | undefined;
    if (reopened) {
      reopened.gateway.lookup.mockReturnValueOnce(read.promise);
      act(() => {
        lookup = reopened.result.current.lookup();
      });
    }
    if (mode === "superseded") {
      ledger.release(id);
      ledger.reserve("NEWER");
    }
    await act(async () => {
      reply.resolve({
        state: "rejected",
        clientOrderId: mode === "wrong" ? "OTHER" : id,
        next: "requote",
        problem: { requestId: "R", code: "LIMIT_EXCEEDED" },
      });
      await posting;
    });
    if (reopened) {
      expect(reopened.result.current.stage.kind).toBe("draft");
      await act(async () => {
        if (mode === "error") read.reject(new Error("late error"));
        else read.resolve(undefined);
        await lookup;
      });
      expect(reopened.result.current.stage.kind).toBe("draft");
      expect(reopened.gateway.place).not.toHaveBeenCalled();
    }
    expect(otherLedger.pending()).toBe(id);
    expect(otherView.result.current.stage.kind).toBe("pending");
    const expected = mode === "superseded" ? "NEWER" : mode === "wrong" ? id : null;
    expect(ledger.pending()).toBe(expected);
    expect(prepare(false).result.current.stage.kind).toBe(expected ? "pending" : "draft");
    expect(gateway.place).toHaveBeenCalledTimes(1);
  },
);

import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { type Input, refusalOf } from "../../src/api";
import { createConversion, type Offer, type Plan, placeOf, termsOf } from "../../src/conversion";
import { issueOf } from "../../src/issue";
import { WalletFailure } from "../../src/session";
import { fundsServer } from "../funds";
import { account, gatewayOf } from "../sample";

beforeEach(() => {
  localStorage.clear();
  vi.useFakeTimers({ now: Date.parse("2026-12-24T03:30:00.000Z") });
});
afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

const lost = new TypeError("lost");
const key = placeOf(account.uid);
const plan: Plan = { from: "USD", amount: "100" };
const sell: Plan = { from: "USDT", amount: "50" };

function start(
  server = fundsServer((name, until, limit) => new WalletFailure(name, until, [], limit)),
) {
  const { funds, handlers } = server;
  const gateway = gatewayOf(account, handlers);
  const conversion = createConversion(gateway);
  conversion.own(account.uid);
  const stop = conversion.listen();
  const count = (name: string) => gateway.call.mock.calls.filter(([call]) => call === name).length;
  const inputs = () =>
    gateway.call.mock.calls
      .filter(([name]) => name === "submitConversion")
      .map(([, input]) => input as Input<"submitConversion">);
  const numbers = () => new Set(inputs().map((row) => row.clientOrderId));
  /** What was sent first is there, and has been since before its quote expired. */
  function arrive() {
    const now = Date.now();
    vi.setSystemTime(now - 60000);
    const order = handlers.submitConversion(inputs()[0] as Input<"submitConversion">);
    vi.setSystemTime(now);
    return order;
  }
  /** The next confirmation is lost, whether or not the server has made the conversion. */
  async function sendLost(done: boolean, what = plan) {
    await conversion.quote(what, account);
    gateway.call.mockImplementationOnce(async (_, input) => {
      if (done) handlers.submitConversion(input as Input<"submitConversion">);
      throw lost;
    });
    return conversion.submit(account);
  }
  async function send(what = plan) {
    await conversion.quote(what, account);
    return conversion.submit(account);
  }
  const offer = () => conversion.read().offer as Offer;
  const refuseOnce = (...given: ConstructorParameters<typeof WalletFailure>) =>
    gateway.call.mockRejectedValueOnce(new WalletFailure(...given));
  return {
    conversion,
    gateway,
    funds,
    handlers,
    server,
    stop,
    count,
    inputs,
    numbers,
    arrive,
    send,
    sendLost,
    offer,
    refuseOnce,
  };
}
type Page = ReturnType<typeof start>;
/** An answer that waits until it is let go. */
function hold() {
  let settle = () => {};
  const wait = new Promise<void>((resolve) => {
    settle = resolve;
  });
  return { wait, settle };
}

test("报价原样来自服务端，确认只发编号与报价编号；磁盘上只有编号", async () => {
  const { conversion, gateway, funds, inputs } = start();
  const listener = vi.fn();
  const quiet = conversion.subscribe(listener);
  expect(conversion.read()).toEqual({ before: undefined, open: false });
  await conversion.quote(plan, account);
  expect(gateway.call.mock.calls[0]?.[1]).toEqual({
    fromCurrency: "USD",
    toCurrency: "USDT",
    fromAmount: "100",
  });
  const { offer } = conversion.read();
  expect(offer?.quote).toMatchObject({ fromAmount: "100.00", feeCurrency: "USDT", rate: "1.002" });
  expect(offer?.seconds).toBe(15);
  // Nothing is kept before something is sent.
  expect(localStorage).toHaveLength(0);
  expect(await conversion.submit(account)).toBe("done");
  const [input] = inputs();
  expect(input).toEqual({
    clientOrderId: localStorage.getItem(key),
    quoteId: offer?.quote.quoteId,
  });
  expect({ ...localStorage }).toEqual({ [key]: input?.clientOrderId });
  expect(key).toMatch(/^lpmm:conversion:wallet:[0-9a-f]{32}$/);
  expect(placeOf("U0002")).not.toBe(key);
  const { order, ...rest } = conversion.read();
  expect(order).toBe(funds.conversions[0]);
  expect(rest).toMatchObject({ offer: undefined, verdict: undefined, open: false });
  expect(listener).toHaveBeenCalled();
  quiet();
  listener.mockClear();
  conversion.next(order as never);
  expect(listener).not.toHaveBeenCalled();
  expect(localStorage).toHaveLength(0);
  expect(conversion.read().order).toBeUndefined();
});

test("两个方向都按整数复算，舍入边界的报价照样采用", async () => {
  const { conversion, funds, offer } = start();
  for (const [what, rate, got, fee] of [
    [plan, "1.002", "99.600798", "0.199601"],
    [{ from: "USD", amount: "33.33" }, "1.000000000001", "33.263339", "0.066660"],
    [sell, "0.998", "49.80", "0.10"],
    [{ from: "USDT", amount: "33.333333" }, "0.999999999999", "33.26", "0.07"],
    // More digits than a floating-point number holds.
    [
      { from: "USD", amount: "123456789012.34" },
      "1.002",
      "122963947539.236846",
      "246420736.551577",
    ],
  ] as const) {
    funds.convert.maximum = funds.convert.depth = "200000000000";
    funds.convert.rate = { ...funds.convert.rate, [what.from]: rate };
    await conversion.quote(what, account);
    expect(offer().quote).toMatchObject({ toAmount: got, feeAmount: fee, rate });
  }
});

test("报价答的不是所问的方向或金额，或金额与汇率对不上时作废，原报价也不留", async () => {
  const { conversion, gateway, handlers, offer } = start();
  const asked = { fromCurrency: "USD", toCurrency: "USDT", fromAmount: "100" } as const;
  for (const change of [
    { fromAmount: "100.01" },
    { toAmount: "99.600799" },
    { toAmount: "99.600797" },
    { feeAmount: "0.199600" },
    { rate: "1.001" },
  ]) {
    await conversion.quote(plan, account);
    expect(offer()).toBeDefined();
    gateway.call.mockImplementationOnce(
      async () => ({ ...handlers.quoteConversion(asked), ...change }) as never,
    );
    await expect(conversion.quote(plan, account), JSON.stringify(change)).rejects.toThrow(
      "unexpected quote",
    );
    expect(conversion.read()).toMatchObject({ offer: undefined, plan });
  }
  // Each adds up, but it is another amount or the other direction.
  gateway.call.mockImplementationOnce(
    async () => handlers.quoteConversion({ ...asked, fromAmount: "101" }) as never,
  );
  await expect(conversion.quote(plan, account)).rejects.toThrow("unexpected quote");
  gateway.call.mockImplementationOnce(
    async () =>
      handlers.quoteConversion({
        fromCurrency: "USDT",
        toCurrency: "USD",
        fromAmount: "100",
      }) as never,
  );
  await expect(conversion.quote(plan, account)).rejects.toThrow("unexpected quote");
});

test("剩余时间从发出请求前算起，扣掉整个往返，本机时钟前后调与休眠都不会多给", async () => {
  const { conversion, gateway, handlers, inputs, offer } = start();
  const slow = async (spent: number) => {
    gateway.call.mockImplementationOnce(async (_, input) => {
      const quote = handlers.quoteConversion(input as Input<"quoteConversion">);
      await vi.advanceTimersByTimeAsync(spent);
      return quote;
    });
    await conversion.quote(plan, account);
  };
  await slow(4000);
  expect(offer().seconds).toBe(11);
  // The clock of the device is wrong by an hour. Only differences of the server count.
  const right = Date.now();
  vi.setSystemTime(right - 3600000);
  await slow(0);
  expect(offer().seconds).toBe(15);
  await vi.advanceTimersByTimeAsync(5000);
  // Turned back again while the quote is shown.
  vi.setSystemTime(right - 7200000);
  await vi.advanceTimersByTimeAsync(9999);
  expect(await conversion.submit(account)).toBe("done");
  conversion.next(conversion.read().order as never);
  await slow(0);
  // The device slept: only the wall clock went on.
  vi.setSystemTime(Date.now() + 15000);
  expect(await conversion.submit(account)).toBe("late");
  expect(inputs()).toHaveLength(1);
  // Turning the clock back wins no time either.
  await slow(0);
  await vi.advanceTimersByTimeAsync(5000);
  vi.setSystemTime(Date.now() - 3600000);
  await vi.advanceTimersByTimeAsync(10000);
  expect(await conversion.submit(account)).toBe("late");
  expect(inputs()).toHaveLength(1);
});

test("到手已过期的报价不显示，时刻相等也算过期", async () => {
  const { conversion, gateway, handlers, funds } = start();
  for (const life of [0, -1]) {
    funds.convert.life = life;
    await conversion.quote(plan, account);
    expect(conversion.read()).toMatchObject({ offer: undefined, ended: "late", plan });
  }
  funds.convert.life = 15000;
  gateway.call.mockImplementationOnce(async (_, input) => {
    const quote = handlers.quoteConversion(input as Input<"quoteConversion">);
    await vi.advanceTimersByTimeAsync(15000);
    return quote;
  });
  await conversion.quote(plan, account);
  expect(conversion.read()).toMatchObject({ offer: undefined, ended: "late" });
});

test("到期前一毫秒可以确认，到期时与晚一秒点击都不发请求", async () => {
  for (const [wait, sent] of [
    [14999, 1],
    [15000, 0],
    [15001, 0],
    [16000, 0],
  ] as const) {
    localStorage.clear();
    const { conversion, inputs } = start();
    await conversion.quote(plan, account);
    await vi.advanceTimersByTimeAsync(wait);
    expect(await conversion.submit(account)).toBe(sent ? "done" : "late");
    expect(inputs()).toHaveLength(sent);
    if (!sent) expect(conversion.read()).toMatchObject({ offer: undefined, ended: "late" });
    // An unused number is not made up.
    expect(localStorage).toHaveLength(sent);
  }
});

test("到期由页面告知，不自动重新询价；重新询价后旧报价与过期说明都不在", async () => {
  const { conversion, count, offer } = start();
  await conversion.quote(plan, account);
  const first = offer().quote.quoteId;
  conversion.expire();
  expect(conversion.read()).toMatchObject({ offer: undefined, ended: "late", plan });
  await vi.advanceTimersByTimeAsync(60000);
  expect(count("quoteConversion")).toBe(1);
  await conversion.quote(plan, account);
  expect(offer().quote.quoteId).not.toBe(first);
  expect(conversion.read().ended).toBeUndefined();
});

test("改了金额或方向，迟到的旧报价不采用；后问的报价盖过先问的", async () => {
  const { conversion, gateway, handlers, offer } = start();
  const alone = hold();
  gateway.call.mockImplementationOnce(async (_, input) => {
    await alone.wait;
    return handlers.quoteConversion(input as Input<"quoteConversion">);
  });
  const only = conversion.quote(plan, account);
  conversion.edit();
  alone.settle();
  await only;
  expect(conversion.read().offer).toBeUndefined();
  const late = hold();
  const slow = () =>
    gateway.call.mockImplementationOnce(async (_, input) => {
      const quote = handlers.quoteConversion(input as Input<"quoteConversion">);
      await late.wait;
      return quote;
    });
  slow();
  const first = conversion.quote(plan, account);
  conversion.edit();
  slow();
  const second = conversion.quote(plan, account);
  await conversion.quote(sell, account);
  late.settle();
  await Promise.all([first, second]);
  expect(offer().quote.fromCurrency).toBe("USDT");
  conversion.edit();
  expect(conversion.read()).toMatchObject({ offer: undefined, ended: undefined });
});

test("显示报价期间定时读兑换条件：停兑、条件变过、方向缺失或重复即作废，读取失败不作废", async () => {
  const change: readonly [string, (page: Page) => void][] = [
    ["停兑", ({ funds }) => funds.shake("USD", false)],
    // Over by now, but the quote stays worthless.
    ["停过又恢复", ({ funds }) => funds.shake("USD")],
    [
      "停兑却没换版本",
      ({ gateway, handlers }) =>
        void gateway.call.mockImplementationOnce(async () => ({
          directions: handlers
            .readConvertTerms()
            .directions.map((row) => ({ ...row, open: false })),
        })),
    ],
    [
      "缺一个方向",
      ({ gateway, handlers }) =>
        void gateway.call.mockImplementationOnce(async () => ({
          directions: handlers.readConvertTerms().directions.slice(1),
        })),
    ],
    [
      "方向重复",
      ({ gateway, handlers }) =>
        void gateway.call.mockImplementationOnce(async () => {
          const { directions } = handlers.readConvertTerms();
          return { directions: [...directions, directions[0]] } as never;
        }),
    ],
  ];
  for (const [name, happen] of change) {
    const page = start();
    const { conversion, count, offer } = page;
    await conversion.quote(plan, account);
    const tell = vi.fn();
    conversion.watch(account, offer(), tell);
    await vi.advanceTimersByTimeAsync(499);
    expect(count("readConvertTerms")).toBe(0);
    await vi.advanceTimersByTimeAsync(501);
    expect(count("readConvertTerms")).toBe(2);
    expect(offer()).toBeDefined();
    happen(page);
    await vi.advanceTimersByTimeAsync(500);
    expect(conversion.read(), name).toMatchObject({ offer: undefined, ended: "changed", plan });
    // It stops there.
    await vi.advanceTimersByTimeAsync(5000);
    expect(count("readConvertTerms")).toBe(3);
    expect(tell).not.toHaveBeenCalled();
  }
});

test("另一个方向变了不影响本报价；读取失败继续读，受限时等到可以再读的时刻", async () => {
  const { conversion, funds, count, offer, refuseOnce, gateway } = start();
  await conversion.quote(plan, account);
  funds.shake("USDT", false);
  const tell = vi.fn();
  const stop = conversion.watch(account, offer(), tell);
  gateway.call.mockRejectedValueOnce(lost);
  await vi.advanceTimersByTimeAsync(1000);
  expect(tell.mock.calls).toEqual([[lost]]);
  expect(count("readConvertTerms")).toBe(2);
  refuseOnce("RATE_LIMITED", new Date(Date.now() + 3500).toISOString());
  await vi.advanceTimersByTimeAsync(500);
  expect(tell).toHaveBeenCalledTimes(2);
  await vi.advanceTimersByTimeAsync(2999);
  expect(count("readConvertTerms")).toBe(3);
  await vi.advanceTimersByTimeAsync(1);
  expect(count("readConvertTerms")).toBe(4);
  expect(offer()).toBeDefined();
  stop();
  await vi.advanceTimersByTimeAsync(5000);
  expect(count("readConvertTerms")).toBe(4);
});

test("停止查看条件后，在途的答复与失败都不再起作用", async () => {
  const { conversion, funds, gateway, handlers, offer } = start();
  await conversion.quote(plan, account);
  const tell = vi.fn();
  for (const fails of [false, true]) {
    const late = hold();
    gateway.call.mockImplementationOnce(async () => {
      await late.wait;
      if (fails) throw lost;
      return handlers.readConvertTerms() as never;
    });
    const stop = conversion.watch(account, offer(), tell);
    await vi.advanceTimersByTimeAsync(500);
    funds.shake("USD", false);
    stop();
    late.settle();
    await vi.advanceTimersByTimeAsync(5000);
    expect(tell).not.toHaveBeenCalled();
    expect(offer()).toBeDefined();
  }
});

test("条件里一个方向恰有一项才算数", () => {
  const row = { fromCurrency: "USD", toCurrency: "USDT", open: false, termsRevision: "a" };
  expect(termsOf([row] as never, "USD")).toBe(row);
  expect(termsOf([row] as never, "USDT")).toBeUndefined();
  expect(termsOf([row, row] as never, "USD")).toBeUndefined();
});

test("每种拒绝各有去处：过期与失效换说明，其余业务拒绝回到填写，暂时性的保留报价", async () => {
  for (const [code, ended, kept] of [
    ["QUOTE_EXPIRED", "late", false],
    ["QUOTE_INVALIDATED", "changed", false],
    ["CONVERT_UNAVAILABLE", undefined, false],
    ["CONVERT_LIMIT", undefined, false],
    ["INSUFFICIENT_BALANCE", undefined, false],
    ["OUTSTANDING_DUE", undefined, false],
    ["ACCOUNT_SUSPENDED", undefined, false],
    ["KYC_REQUIRED", undefined, false],
    ["INVALID_REQUEST", undefined, false],
    ["UNAUTHENTICATED", undefined, true],
    ["RATE_LIMITED", undefined, true],
    ["UNAVAILABLE", undefined, true],
  ] as const) {
    localStorage.clear();
    const { conversion, refuseOnce, numbers, inputs } = start();
    await conversion.quote(plan, account);
    refuseOnce(code);
    await expect(conversion.submit(account), code).rejects.toThrow(code);
    const state = conversion.read();
    expect(state, code).toMatchObject({ ended, doubt: undefined, open: false, plan });
    expect(Boolean(state.offer), code).toBe(kept);
    // Refused or not, the number stays.
    expect(localStorage.getItem(key)).toBe(inputs()[0]?.clientOrderId);
    if (!kept) await conversion.quote(plan, account);
    expect(await conversion.submit(account), code).toBe("done");
    expect(numbers().size).toBe(1);
  }
});

test("限额写的是别的币种时不显示它，同币种的原样保留", async () => {
  const { conversion, refuseOnce } = start();
  const limit = (currency: "USD" | "USDT") => ({ amount: "10", currency });
  const failing = () => conversion.quote(plan, account).catch((error) => refusalOf(error)?.limit);
  refuseOnce("AMOUNT_BELOW_MINIMUM", undefined, [], limit("USDT"));
  expect(await failing()).toBeUndefined();
  refuseOnce("AMOUNT_BELOW_MINIMUM", undefined, [], limit("USD"));
  expect(await failing()).toEqual(limit("USD"));
});

test("服务端先判重放再判过期：已成交而答复丢失的，过期后仍找回同一笔", async () => {
  const { conversion, funds, numbers, offer, inputs, handlers } = start();
  await conversion.quote(plan, account);
  const quote = offer().quote.quoteId;
  expect(await conversion.submit(account)).toBe("done");
  await vi.advanceTimersByTimeAsync(3600000);
  expect(handlers.submitConversion(inputs()[0] as Input<"submitConversion">)).toBe(
    funds.conversions[0],
  );
  expect(funds.conversions[0]?.quoteId).toBe(quote);
  expect(numbers().size).toBe(1);
});

test("答复丢失就转为不明并查原单，间隔 1、2、4、8 秒，查到即成交回执", async () => {
  const { conversion, sendLost, count, funds, arrive } = start();
  await expect(sendLost(false)).rejects.toBe(lost);
  expect(conversion.read()).toMatchObject({ doubt: "unclear", open: true });
  expect(conversion.read().offer).toBeDefined();
  expect(count("lookupConversion")).toBe(1);
  const tell = vi.fn();
  const stop = conversion.follow(account, tell, false);
  expect(tell).toHaveBeenLastCalledWith({ error: undefined, over: false });
  let looked = 1;
  for (const wait of [1000, 2000, 4000, 8000, 8000]) {
    await vi.advanceTimersByTimeAsync(wait - 1);
    expect(count("lookupConversion")).toBe(looked);
    await vi.advanceTimersByTimeAsync(1);
    expect(count("lookupConversion")).toBe(++looked);
    expect(tell.mock.lastCall?.[0].error).toBeInstanceOf(WalletFailure);
  }
  // Never by itself: what is sent again is up to the customer.
  expect(count("submitConversion")).toBe(1);
  arrive();
  await vi.advanceTimersByTimeAsync(8000);
  expect(conversion.read()).toMatchObject({
    order: funds.conversions[0],
    verdict: undefined,
    doubt: undefined,
    open: true,
  });
  const all = count("lookupConversion");
  await vi.advanceTimersByTimeAsync(600000);
  expect(count("lookupConversion")).toBe(all);
  stop();
});

test("丢了答复但已成交：当场查到，就是本次这一笔", async () => {
  const { conversion, sendLost, funds } = start();
  expect(await sendLost(true)).toBe("done");
  expect(conversion.read()).toMatchObject({ order: funds.conversions[0], verdict: undefined });
});

test("没有客户操作时合计最多查两分钟，切走不重新计时，客户再查才重来；限流时等够再查", async () => {
  const { conversion, sendLost, count, refuseOnce } = start();
  await expect(sendLost(false)).rejects.toBe(lost);
  const tell = vi.fn();
  const first = conversion.follow(account, tell, false);
  await vi.advanceTimersByTimeAsync(60000);
  first();
  const half = count("lookupConversion");
  await vi.advanceTimersByTimeAsync(600000);
  expect(count("lookupConversion")).toBe(half);
  const second = conversion.follow(account, tell, false);
  await vi.advanceTimersByTimeAsync(60000);
  expect(tell.mock.lastCall?.[0].over).toBe(true);
  const all = count("lookupConversion");
  expect(all).toBeGreaterThan(half + 4);
  await vi.advanceTimersByTimeAsync(600000);
  expect(count("lookupConversion")).toBe(all);
  second();
  refuseOnce("RATE_LIMITED", new Date(Date.now() + 30000).toISOString());
  const third = conversion.follow(account, tell, true);
  await vi.advanceTimersByTimeAsync(29999);
  expect(count("lookupConversion")).toBe(all + 1);
  expect(tell.mock.lastCall?.[0].over).toBe(false);
  await vi.advanceTimersByTimeAsync(1);
  expect(count("lookupConversion")).toBe(all + 2);
  third();
});

test("离开后在途的查询既不写入也不再安排下一次", async () => {
  const { conversion, sendLost, gateway, count } = start();
  await expect(sendLost(false)).rejects.toBe(lost);
  const late = hold();
  gateway.call.mockImplementationOnce(async () => {
    await late.wait;
    throw lost;
  });
  const tell = vi.fn();
  const stop = conversion.follow(account, tell, true);
  stop();
  late.settle();
  const all = count("lookupConversion");
  await vi.advanceTimersByTimeAsync(600000);
  expect(tell).not.toHaveBeenCalled();
  expect(count("lookupConversion")).toBe(all);
});

test("结果不明时再次确认沿用同一编号同一报价，最多成交一笔", async () => {
  const { conversion, sendLost, inputs, funds, arrive } = start();
  await expect(sendLost(false)).rejects.toBe(lost);
  expect(await conversion.submit(account)).toBe("done");
  expect(arrive()).toBe(funds.conversions[0]);
  expect(inputs()[1]).toEqual(inputs()[0]);
  expect(funds.conversions).toHaveLength(1);
});

test("报价过期仍查不到：编号不换，先查原单再询价，不说没有成交", async () => {
  const { conversion, sendLost, count, inputs, numbers, funds, refuseOnce } = start();
  await expect(sendLost(false)).rejects.toBe(lost);
  const id = localStorage.getItem(key);
  await vi.advanceTimersByTimeAsync(15000);
  expect(await conversion.submit(account)).toBe("late");
  expect(conversion.read()).toMatchObject({ doubt: "unclear", offer: undefined, open: true });
  expect(inputs()).toHaveLength(1);
  // That it is not there has to be known. No answer is no reason to go on.
  refuseOnce("UNAVAILABLE");
  await expect(conversion.quote(plan, account)).rejects.toThrow("UNAVAILABLE");
  expect(count("quoteConversion")).toBe(1);
  await conversion.quote({ from: "USD", amount: "60" }, account);
  expect(conversion.read()).toMatchObject({ doubt: undefined, open: true });
  expect(await conversion.submit(account)).toBe("done");
  expect([...numbers()]).toEqual([id]);
  expect(funds.conversions).toHaveLength(1);
});

test("重新询价前查到了原单，就不再询价", async () => {
  const { conversion, sendLost, count, arrive, funds } = start();
  await expect(sendLost(false)).rejects.toBe(lost);
  arrive();
  await conversion.quote({ from: "USD", amount: "60" }, account);
  expect(count("quoteConversion")).toBe(1);
  expect(conversion.read().order).toBe(funds.conversions[0]);
});

test("不明之后换了报价：查到的是先前那笔，写明本次没有成交", async () => {
  const { conversion, sendLost, arrive, funds } = start();
  await expect(sendLost(false)).rejects.toBe(lost);
  await conversion.quote({ from: "USD", amount: "60" }, account);
  arrive();
  // The server has another quote under that number.
  expect(await conversion.submit(account)).toBe("earlier");
  expect(conversion.read()).toMatchObject({ order: funds.conversions[0], verdict: "earlier" });

  // The same after a refusal that is only about the last request.
  localStorage.clear();
  const page = start();
  await expect(page.sendLost(false)).rejects.toBe(lost);
  await page.conversion.quote({ from: "USD", amount: "60" }, account);
  page.arrive();
  page.refuseOnce("INSUFFICIENT_BALANCE");
  expect(await page.conversion.submit(account)).toBe("earlier");
});

test("先前不明后来被拒：先查原单，查不到就既写拒绝也写结果未知", async () => {
  const { conversion, sendLost, refuseOnce, offer } = start();
  await expect(sendLost(false)).rejects.toBe(lost);
  for (const [code, kept] of [
    ["UNAVAILABLE", true],
    ["QUOTE_INVALIDATED", false],
  ] as const) {
    refuseOnce(code);
    await expect(conversion.submit(account)).rejects.toThrow(code);
    expect(conversion.read()).toMatchObject({ doubt: "unclear", open: true });
    expect(Boolean(offer())).toBe(kept);
  }
});

test("限流时另一页可能已用同一编号成交：查一次，查不到才算没有，查不了就是不明", async () => {
  const { conversion, refuseOnce, handlers, gateway, offer, funds } = start();
  await conversion.quote(plan, account);
  refuseOnce("RATE_LIMITED");
  refuseOnce("UNAVAILABLE");
  await expect(conversion.submit(account)).rejects.toThrow("RATE_LIMITED");
  expect(conversion.read()).toMatchObject({ doubt: "unclear", open: true });
  gateway.call.mockImplementationOnce(async (_, input) => {
    handlers.submitConversion(input as Input<"submitConversion">);
    throw new WalletFailure("RATE_LIMITED");
  });
  const { quoteId } = offer().quote;
  expect(await conversion.submit(account)).toBe("done");
  expect(funds.conversions).toMatchObject([{ quoteId }]);
});

test("CONFLICT 却查不到：保留编号，可再查，查到后写明不是本次", async () => {
  const { conversion, gateway, refuseOnce, handlers, inputs, sendLost, funds } = start();
  await expect(sendLost(false)).rejects.toBe(lost);
  await conversion.quote({ from: "USD", amount: "60" }, account);
  refuseOnce("CONFLICT");
  await expect(conversion.submit(account)).rejects.toThrow("lookup");
  expect(conversion.read()).toMatchObject({ doubt: "stuck", offer: undefined, open: true });
  handlers.submitConversion(inputs()[0] as Input<"submitConversion">);
  gateway.call.mockImplementationOnce(
    async () => ({ ...funds.conversions[0], clientOrderId: "x" }) as never,
  );
  const tell = vi.fn();
  const stop = conversion.follow(account, tell, true);
  await vi.advanceTimersByTimeAsync(0);
  expect(tell.mock.lastCall?.[0].error).toEqual(new TypeError("unexpected order"));
  expect(conversion.read().order).toBeUndefined();
  await vi.advanceTimersByTimeAsync(1000);
  expect(conversion.read()).toMatchObject({ order: funds.conversions[0], verdict: "earlier" });
  stop();
});

test("第一次就答 CONFLICT：另一页用同一编号成交过，查到后也不冒认", async () => {
  const { conversion, handlers, refuseOnce, inputs, funds } = start();
  await conversion.quote(plan, account);
  refuseOnce("INSUFFICIENT_BALANCE");
  await expect(conversion.submit(account)).rejects.toThrow("INSUFFICIENT_BALANCE");
  const { quoteId } = handlers.quoteConversion({
    fromCurrency: "USD",
    toCurrency: "USDT",
    fromAmount: "30",
  });
  handlers.submitConversion({ clientOrderId: `${inputs()[0]?.clientOrderId}`, quoteId });
  await conversion.quote(plan, account);
  expect(await conversion.submit(account)).toBe("earlier");
  expect(funds.conversions).toHaveLength(1);
});

test("成交的答复与确认过的报价不符时如实写明，不说成已按报价成交", async () => {
  for (const change of [
    { toAmount: "99.600797", feeAmount: "0.199602" },
    { fromAmount: "101.00" },
    { feeAmount: "0.199602" },
    { rate: "1.001" },
    // These add up, each at another rate.
    { fromAmount: "200.00", rate: "2.004" },
    { toAmount: "99.501296", rate: "1.003" },
    { feeAmount: "0.299301", rate: "1.001" },
    { fromCurrency: "USDT" },
    { toCurrency: "USD" },
  ]) {
    localStorage.clear();
    const { conversion, gateway, handlers } = start();
    await conversion.quote(plan, account);
    gateway.call.mockImplementationOnce(
      async (_, input) =>
        ({ ...handlers.submitConversion(input as Input<"submitConversion">), ...change }) as never,
    );
    expect(await conversion.submit(account), JSON.stringify(change)).toBe("unlike");
    expect(conversion.read()).toMatchObject({ order: change, verdict: "unlike", offer: undefined });
  }
  localStorage.clear();
  const { conversion, gateway, handlers } = start();
  await conversion.quote(plan, account);
  gateway.call.mockImplementationOnce(async (_, input) => ({
    ...handlers.submitConversion(input as Input<"submitConversion">),
    clientOrderId: "x",
  }));
  // Somebody else's order is no answer at all.
  expect(await conversion.submit(account)).toBe("done");
});

test("刷新后先凭编号查上次的兑换，查到即停在那一笔；不断言是哪张报价", async () => {
  const first = start();
  await expect(first.sendLost(false)).rejects.toBe(lost);
  const { conversion, gateway, funds } = start(first.server);
  expect(conversion.read()).toEqual({ before: first.inputs()[0]?.clientOrderId, open: false });
  const tell = vi.fn();
  const stop = conversion.follow(account, tell, false);
  await vi.advanceTimersByTimeAsync(0);
  expect(tell).toHaveBeenCalledTimes(1);
  first.arrive();
  await vi.advanceTimersByTimeAsync(1000);
  expect(conversion.read()).toMatchObject({
    before: undefined,
    order: funds.conversions[0],
    verdict: undefined,
  });
  expect(gateway.call.mock.calls.every(([name]) => name === "lookupConversion")).toBe(true);
  stop();
});

test("刷新后没查到，继续兑换沿用原编号，先前那笔晚到也不会成交两笔", async () => {
  const first = start();
  await expect(first.sendLost(false)).rejects.toBe(lost);
  const { conversion, numbers, funds, refuseOnce } = start(first.server);
  conversion.resume();
  expect(conversion.read()).toMatchObject({ before: undefined, open: true });
  await conversion.quote(plan, account);
  refuseOnce("INSUFFICIENT_BALANCE");
  await expect(conversion.submit(account)).rejects.toThrow("INSUFFICIENT_BALANCE");
  // The one before may still be on its way.
  expect(conversion.read().doubt).toBe("unclear");
  await conversion.quote(plan, account);
  first.arrive();
  expect(await conversion.submit(account)).toBe("earlier");
  expect(numbers()).toEqual(first.numbers());
  expect(funds.conversions).toHaveLength(1);
});

test("同一标签页离开再回来，继续时仍记得自己提交过什么；没有编号时继续就是从头来", async () => {
  const { conversion, sendLost, funds, arrive } = start();
  conversion.resume();
  expect(conversion.read().open).toBe(false);
  await expect(sendLost(false)).rejects.toBe(lost);
  conversion.clear();
  expect(conversion.read().before).toBeDefined();
  conversion.resume();
  arrive();
  await conversion.quote(plan, account);
  expect(conversion.read()).toMatchObject({ order: funds.conversions[0], verdict: undefined });

  localStorage.clear();
  const twice = start();
  await expect(twice.sendLost(false)).rejects.toBe(lost);
  await expect(twice.sendLost(false, { from: "USD", amount: "60" })).rejects.toBe(lost);
  twice.conversion.clear();
  twice.conversion.resume();
  twice.arrive();
  await twice.conversion.quote(plan, account);
  // The last one that was confirmed here is not the one that is there.
  expect(twice.conversion.read().verdict).toBe("earlier");
});

test("另一标签页留下编号时，空闲的本页改为先查，自己提交过或正在显示回执时不变", async () => {
  const { conversion, stop, sendLost } = start();
  const hear = (name: string | null) =>
    window.dispatchEvent(new StorageEvent("storage", { key: name }));
  const other = "1".repeat(36);
  localStorage.setItem(key, other);
  hear("lpmm:withdrawal:wallet:x");
  expect(conversion.read().before).toBeUndefined();
  hear(key);
  expect(conversion.read().before).toBe(other);
  localStorage.clear();
  hear(key);
  await expect(sendLost(false)).rejects.toBe(lost);
  hear(key);
  expect(conversion.read().before).toBeUndefined();
  stop();
  localStorage.clear();
  const done = start();
  await done.send();
  done.stop();
  const shown = start(done.server);
  const quiet = shown.conversion.follow(account, () => {}, true);
  await vi.advanceTimersByTimeAsync(0);
  expect(shown.conversion.read().order).toBeDefined();
  hear(key);
  expect(shown.conversion.read().before).toBeUndefined();
  quiet();
  shown.stop();
  localStorage.clear();
  const closed = start();
  closed.stop();
  localStorage.setItem(key, other);
  hear(key);
  expect(closed.conversion.read().before).toBeUndefined();
});

test("两个标签页共用编号同时确认，最多成交一笔，后到的看到原单", async () => {
  const one = start();
  const two = start(one.server);
  await one.conversion.quote(plan, account);
  await two.conversion.quote(sell, account);
  const outcomes = await Promise.all([
    one.conversion.submit(account),
    two.conversion.submit(account),
  ]);
  expect(outcomes).toEqual(["done", "earlier"]);
  expect(one.funds.conversions).toHaveLength(1);
  expect(two.numbers()).toEqual(one.numbers());
  expect(two.conversion.read()).toMatchObject({ verdict: "earlier" });
});

test("两个标签页的确认排队发送：后一个等前一个有了结果，再核对剩余时间与是否还在本页，等太久就不发", async () => {
  const lock = vi.spyOn(navigator.locks, "request");
  for (const [before, spent, leaves, outcome] of [
    [0, 1000, false, "earlier"],
    [5000, 11000, false, "late"],
    [0, 1000, true, "form.queued"],
    [0, 14900, false, "earlier"],
    [0, 15000, false, "form.queued"],
  ] as const) {
    localStorage.clear();
    const one = start();
    const two = start(one.server);
    await one.conversion.quote(plan, account);
    await two.conversion.quote(sell, account);
    await vi.advanceTimersByTimeAsync(before);
    const late = hold();
    one.gateway.call.mockImplementationOnce(async (_, input) => {
      const order = one.handlers.submitConversion(input as Input<"submitConversion">);
      await late.wait;
      return order;
    });
    const first = one.conversion.submit(account);
    const second = two.conversion.submit(account).catch((error) => {
      expect(issueOf(error)).toEqual({ kind: "unsent", text: "form.queued" });
      return error.text;
    });
    await vi.advanceTimersByTimeAsync(spent);
    expect(two.inputs()).toHaveLength(0);
    if (spent === 15000) expect(await second).toBe(outcome);
    else {
      // The page does not turn to the other order with a confirmation still in line.
      window.dispatchEvent(new StorageEvent("storage", { key }));
      expect(two.conversion.read().before).toBeUndefined();
    }
    if (leaves) two.conversion.clear();
    late.settle();
    expect(await first).toBe("done");
    expect(await second).toBe(outcome);
    expect(two.inputs()).toHaveLength(outcome === "earlier" ? 1 : 0);
    expect(two.conversion.read().ended).toBe(outcome === "late" ? "late" : undefined);
    expect(one.funds.conversions).toHaveLength(1);
  }
  expect(new Set(lock.mock.calls.map(([name]) => name))).toEqual(new Set([key]));
});

test("浏览器没有锁就与存不了编号一样：不提供兑换，也什么都不发送", async () => {
  const { conversion, inputs } = start();
  await conversion.quote(plan, account);
  expect(conversion.keeps()).toBe(true);
  Reflect.deleteProperty(navigator, "locks");
  expect(conversion.keeps()).toBe(false);
  const error = await conversion.submit(account).catch((failure) => failure);
  expect(issueOf(error)).toEqual({ kind: "unsent", text: "form.locks" });
  expect(inputs()).toHaveLength(0);
  expect(localStorage).toHaveLength(0);
});

test("另一标签页已查到并开始下一笔时，先查自己的编号，不把本报价用新编号再提一次", async () => {
  const { conversion, sendLost, arrive, inputs, funds, refuseOnce } = start();
  await expect(sendLost(false)).rejects.toBe(lost);
  const other = "0".repeat(36);
  localStorage.setItem(key, other);
  refuseOnce("UNAVAILABLE");
  await expect(conversion.submit(account)).rejects.toThrow("UNAVAILABLE");
  await expect(conversion.submit(account)).rejects.toThrow("lookup");
  arrive();
  expect(await conversion.submit(account)).toBe("earlier");
  expect(inputs()).toHaveLength(1);
  const { order } = conversion.read();
  expect(order).toBe(funds.conversions[0]);
  // The number of the other tab is not removed.
  conversion.next(order as never);
  expect(conversion.read().before).toBe(other);
});

test("浏览器不能保存编号时什么都不发送；存着的不是编号就当没有", async () => {
  const { conversion, inputs } = start();
  localStorage.setItem(key, "100 USDT");
  conversion.clear();
  expect(conversion.read().before).toBeUndefined();
  expect(conversion.keeps()).toBe(true);
  expect(Object.keys({ ...localStorage })).toEqual([key]);
  await conversion.quote(plan, account);
  const denied = vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
    throw new DOMException("denied", "SecurityError");
  });
  expect(conversion.keeps()).toBe(false);
  const error = await conversion.submit(account).catch((failure) => failure);
  expect(issueOf(error)).toEqual({ kind: "unsent", text: "convert.storage" });
  expect(inputs()).toHaveLength(0);
  // It was never sent, so a number of another tab is still news.
  denied.mockRestore();
  localStorage.setItem(key, "5".repeat(36));
  window.dispatchEvent(new StorageEvent("storage", { key }));
  expect(conversion.read().before).toBe("5".repeat(36));
});

test("换人或退出即清，迟到的答复不再改动页面；同一客户再登录凭编号找回", async () => {
  const { conversion, gateway, handlers, inputs, funds } = start();
  await conversion.quote(plan, account);
  conversion.own(account.uid);
  expect(conversion.read().offer).toBeDefined();
  const late = hold();
  gateway.call.mockImplementationOnce(async (_, input) => {
    await late.wait;
    return handlers.submitConversion(input as Input<"submitConversion">);
  });
  const sending = conversion.submit(account);
  conversion.own(undefined);
  expect(conversion.read()).toEqual({ before: undefined, open: false });
  late.settle();
  expect(await sending).toBe("done");
  expect(conversion.read().order).toBeUndefined();
  conversion.own("U0002");
  expect(conversion.read().before).toBeUndefined();
  conversion.own(account.uid);
  expect(conversion.read().before).toBe(inputs()[0]?.clientOrderId);
  expect(funds.conversions).toHaveLength(1);

  // What was open for one customer is not open for the next.
  localStorage.clear();
  const left = start();
  await expect(left.sendLost(false)).rejects.toBe(lost);
  left.conversion.own("U0002");
  expect(left.conversion.read()).toEqual({ before: undefined, open: false });

  // The same for a lookup.
  const asked = hold();
  gateway.call.mockImplementationOnce(async (_, input) => {
    await asked.wait;
    return handlers.lookupConversion(input as Input<"lookupConversion">);
  });
  const stop = conversion.follow(account, () => {}, true);
  conversion.clear();
  asked.settle();
  await vi.advanceTimersByTimeAsync(0);
  expect(conversion.read().order).toBeUndefined();
  stop();
});

test("离开页面后：只有明确被拒才算被拒，其余都算结果未知", async () => {
  const leave = async (page: Page, name: "INSUFFICIENT_BALANCE" | "CONFLICT", late = false) => {
    await page.conversion.quote(plan, account);
    page.gateway.call.mockImplementationOnce(async () => {
      page.conversion.clear();
      if (late) page.arrive();
      throw new WalletFailure(name);
    });
    return page.conversion.submit(account).catch((error) => refusalOf(error)?.code);
  };
  expect(await leave(start(), "INSUFFICIENT_BALANCE")).toBe("INSUFFICIENT_BALANCE");
  localStorage.clear();
  expect(await leave(start(), "CONFLICT")).toBeUndefined();
  for (const late of [true, false]) {
    localStorage.clear();
    const page = start();
    await expect(page.sendLost(false)).rejects.toBe(lost);
    expect(await leave(page, "INSUFFICIENT_BALANCE", late)).toBeUndefined();
    expect(page.conversion.read().order).toBeUndefined();
    expect(localStorage.getItem(key)).toBe(page.inputs()[0]?.clientOrderId);
  }
  localStorage.clear();
  const other = start();
  await expect(other.sendLost(false)).rejects.toBe(lost);
  localStorage.setItem(key, "2".repeat(36));
  other.arrive();
  other.gateway.call.mockImplementationOnce(async (_, input) => {
    const order = other.handlers.lookupConversion(input as Input<"lookupConversion">);
    other.conversion.clear();
    return order;
  });
  expect(await other.conversion.submit(account)).toBe("earlier");
  expect(other.conversion.read().order).toBeUndefined();
});

import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { type Input, refusalOf } from "../../src/api";
import { issueOf } from "../../src/issue";
import { wantedOf } from "../../src/recipient";
import { WalletFailure } from "../../src/session";
import { createWithdrawal, type Plan, placeOf } from "../../src/withdrawal";
import { address, code, fundPassword, fundsServer } from "../funds";
import { account, gatewayOf } from "../sample";

beforeEach(() => {
  localStorage.clear();
  vi.useFakeTimers();
});
afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

const lost = new TypeError("lost");
const secrets = { fundPassword, otp: code };
const key = placeOf(account.uid);
const chain = { chain: { network: "TRC20", address } };
const bank = {
  bank: {
    rail: "USD_SWIFT",
    holderName: "Ada Lovelace",
    bankName: "Example Bank",
    accountNumber: "HK0012345678",
    swiftCode: "EXMPHKHH",
  },
};

function start(
  server = fundsServer((name, until, limit) => new WalletFailure(name, until, [], limit)),
) {
  const { funds, handlers } = server;
  const saved = funds.saved[0] ?? funds.keep("Cold wallet", chain);
  const gateway = gatewayOf(account, handlers);
  const withdrawal = createWithdrawal(gateway);
  withdrawal.own(account.uid);
  const stop = withdrawal.listen();
  const plan: Plan = {
    rail: "TRC20",
    amount: "100",
    bearer: "",
    email: account.email,
    to: { saved },
  };
  const inputs = () =>
    gateway.call.mock.calls
      .filter(([name]) => name === "submitWithdrawal")
      .map(([, input]) => input as Input<"submitWithdrawal">);
  const numbers = () => new Set(inputs().map((row) => row.clientWithdrawalId));
  /** The next submission is lost, whether or not the server has accepted it. */
  function lose(done: boolean) {
    gateway.call.mockImplementationOnce(async (_, input) => {
      if (done) handlers.submitWithdrawal(input as Input<"submitWithdrawal">);
      throw lost;
    });
  }
  async function send(change: Partial<Plan> = {}, proof = {}) {
    await withdrawal.preview({ ...plan, ...change }, account);
    return withdrawal.submit({ ...secrets, ...proof }, account);
  }
  /** As send, with an outcome that is lost. */
  async function sendLost(done: boolean, change: Partial<Plan> = {}) {
    await withdrawal.preview({ ...plan, ...change }, account);
    lose(done);
    return withdrawal.submit(secrets, account);
  }
  return {
    withdrawal,
    gateway,
    funds,
    handlers,
    saved,
    plan,
    inputs,
    numbers,
    lose,
    send,
    sendLost,
    stop,
    server,
  };
}

test("费用只取服务端预览，提交带回同一费率版本；磁盘上只有编号", async () => {
  const { withdrawal, inputs, send, gateway } = start();
  const listener = vi.fn();
  const quiet = withdrawal.subscribe(listener);
  expect(withdrawal.read()).toEqual({ before: undefined });
  expect(await send()).toBe("sent");
  const [input] = inputs();
  expect(input).toEqual({
    clientWithdrawalId: localStorage.getItem(key),
    amount: "100",
    feeRevision: "4",
    beneficiaryId: "B1",
    saveBeneficiary: false,
    contactEmail: account.email,
    ...secrets,
  });
  expect(gateway.call.mock.calls[0]?.[1]).toEqual({ rail: "TRC20", amount: "100" });
  expect({ ...localStorage }).toEqual({ [key]: input?.clientWithdrawalId });
  // Nor does the key tell whose it is.
  expect(key).toMatch(/^lpmm:withdrawal:wallet:[0-9a-f]{32}$/);
  expect(key).not.toContain(account.uid);
  expect(placeOf("U0002")).not.toBe(key);
  const { order, offer, to } = withdrawal.read();
  expect(order).toMatchObject({ requestedAmount: "100.000000", netAmount: "98.000000" });
  expect([offer, to]).toEqual([undefined, undefined]);
  listener.mockClear();
  quiet();
  withdrawal.clear();
  expect(listener).not.toHaveBeenCalled();
});

test("任何明确拒绝都不换编号，被拒后沿用原编号再提交，至多一笔", async () => {
  const { withdrawal, funds, handlers, gateway, numbers, send } = start();
  for (const [name, proof] of [
    ["OTP_INVALID", { otp: "000000" }],
    ["FUND_PASSWORD_INVALID", { fundPassword: "wrong password" }],
  ] as const)
    await expect(send({}, proof)).rejects.toThrow(name);
  for (const name of ["INSUFFICIENT_BALANCE", "UNAUTHENTICATED"] as const) {
    gateway.call.mockImplementationOnce(async () =>
      handlers.previewWithdrawal({ rail: "TRC20", amount: "100" }),
    );
    gateway.call.mockRejectedValueOnce(new WalletFailure(name));
    await expect(send()).rejects.toThrow(name);
  }
  // Nothing was ever without an answer, so there is nothing to look up.
  expect(withdrawal.read().doubt).toBeUndefined();
  expect(withdrawal.read().order).toBeUndefined();
  expect(gateway.call.mock.calls.some(([name]) => name === "lookupWithdrawal")).toBe(false);
  expect(await send({ amount: "50" })).toBe("sent");
  expect(numbers().size).toBe(1);
  expect(funds.orders).toHaveLength(1);
});

test("RATE_LIMITED 一律先查原单：另一标签页用同一编号提交过时显示那一笔，确定没有才说受限", async () => {
  const { withdrawal, gateway, handlers, plan, inputs, send, funds } = start();
  const limited = async (look?: Error, arrives?: Input<"submitWithdrawal">) => {
    await withdrawal.preview(plan, account);
    gateway.call.mockImplementationOnce(async () => {
      if (arrives) handlers.submitWithdrawal(arrives);
      throw new WalletFailure("RATE_LIMITED");
    });
    if (look) gateway.call.mockRejectedValueOnce(look);
    return withdrawal.submit(secrets, account);
  };
  const looks = () =>
    gateway.call.mock.calls.filter(([name]) => name === "lookupWithdrawal").length;
  await expect(send({}, { otp: "000000" })).rejects.toThrow("OTP_INVALID");
  expect(looks()).toBe(0);
  // Nothing under the number: that is a limit, and nothing else.
  await expect(limited()).rejects.toThrow("RATE_LIMITED");
  expect(looks()).toBe(1);
  expect(withdrawal.read().doubt).toBeUndefined();
  // Without an answer to that, nobody knows, whatever the server refuses next.
  for (const look of [lost, new WalletFailure("RATE_LIMITED")]) {
    await expect(limited(look)).rejects.toThrow("RATE_LIMITED");
    expect(withdrawal.read()).toMatchObject({ doubt: "unclear", offer: { plan } });
    for (const name of ["INVALID_REQUEST", "UNAUTHENTICATED"] as const) {
      gateway.call.mockRejectedValueOnce(new WalletFailure(name));
      gateway.call.mockRejectedValueOnce(look);
      await expect(withdrawal.submit(secrets, account)).rejects.toThrow(name);
      expect(withdrawal.read().doubt, name).toBe("unclear");
    }
  }
  // A clear answer settles it, asked for by the customer or after the next refusal.
  gateway.call.mockRejectedValueOnce(lost);
  await expect(withdrawal.find(account)).rejects.toBe(lost);
  expect(withdrawal.read().doubt).toBe("unclear");
  await withdrawal.find(account);
  expect(withdrawal.read().doubt).toBeUndefined();
  expect(withdrawal.read().order).toBeUndefined();
  const settled = looks();
  await expect(send({}, { otp: "000000" })).rejects.toThrow("OTP_INVALID");
  expect(looks()).toBe(settled);
  await expect(limited(lost)).rejects.toThrow("RATE_LIMITED");
  await expect(send({}, { otp: "000000" })).rejects.toThrow("OTP_INVALID");
  expect(withdrawal.read().doubt).toBeUndefined();
  // What is lost on the way may still arrive. Then nothing found is no answer.
  await expect(limited(lost)).rejects.toThrow("RATE_LIMITED");
  gateway.call.mockRejectedValueOnce(lost);
  await expect(withdrawal.submit(secrets, account)).rejects.toBe(lost);
  await expect(limited(lost)).rejects.toThrow("RATE_LIMITED");
  await expect(withdrawal.find(account)).rejects.toThrow("lookup");
  expect(withdrawal.read().doubt).toBe("unclear");
  const [input] = inputs() as [Input<"submitWithdrawal">];
  expect(await limited(undefined, { ...input, amount: "60", otp: code })).toBe("earlier");
  expect(withdrawal.read()).toMatchObject({ order: funds.orders[0], doubt: undefined });
  expect(funds.orders).toHaveLength(1);
});

test("限额的币种与所选渠道不符时只说过低或过高，不带金额", async () => {
  const { withdrawal, gateway, plan } = start();
  const until = "2026-12-24T08:00:00.000Z";
  const limit = (currency: "USD" | "USDT") =>
    new WalletFailure("AMOUNT_BELOW_MINIMUM", until, ["amount"], { amount: "10", currency });
  const caught = async (call: Promise<unknown>) => refusalOf(await call.catch((error) => error));
  gateway.call.mockRejectedValueOnce(limit("USDT"));
  const kept = await caught(withdrawal.preview(plan, account));
  expect(kept?.limit).toEqual({ amount: "10", currency: "USDT" });
  gateway.call.mockRejectedValueOnce(limit("USD"));
  const asked = await caught(withdrawal.preview(plan, account));
  await withdrawal.preview(plan, account);
  gateway.call.mockRejectedValueOnce(limit("USD"));
  const sent = await caught(withdrawal.submit(secrets, account));
  for (const refusal of [asked, sent]) {
    expect(refusal).toMatchObject({
      code: "AMOUNT_BELOW_MINIMUM",
      retryAt: until,
      fields: ["amount"],
    });
    expect(refusal?.limit).toBeUndefined();
  }
});

test("答复丢失先查原单；查不到时不自动重发，客户以同一编号再提交，只有一笔", async () => {
  const { withdrawal, funds, inputs, numbers, sendLost, send } = start();
  await expect(sendLost(false)).rejects.toBe(lost);
  expect(withdrawal.read()).toMatchObject({ doubt: "unclear" });
  expect(withdrawal.read().order).toBeUndefined();
  expect(inputs()).toHaveLength(1);
  expect(await sendLost(true)).toBe("found");
  expect(withdrawal.read()).toMatchObject({ doubt: undefined, offer: undefined });
  expect(numbers().size).toBe(1);
  expect(funds.orders).toHaveLength(1);
  // Only now the next one takes another number.
  const { order } = withdrawal.read();
  if (!order) throw new Error("no order");
  withdrawal.next(order);
  expect(localStorage.getItem(key)).toBeNull();
  expect(await send()).toBe("sent");
  expect(numbers().size).toBe(2);
});

test("此前有过结果未知的提交时，任何拒绝都先查原单，查到即显示，不当成没有提现", async () => {
  for (const name of [
    "RATE_LIMITED",
    "OTP_INVALID",
    "INSUFFICIENT_BALANCE",
    "FEE_CHANGED",
  ] as const) {
    localStorage.clear();
    const { withdrawal, gateway, handlers, inputs, plan, sendLost, numbers } = start();
    await expect(sendLost(false)).rejects.toBe(lost);
    await withdrawal.preview(plan, account);
    gateway.call.mockImplementationOnce(async () => {
      // The first request arrives late, and then the second one is refused.
      handlers.submitWithdrawal(inputs()[0] as Input<"submitWithdrawal">);
      throw new WalletFailure(name);
    });
    expect(await withdrawal.submit(secrets, account), name).toBe("found");
    expect(withdrawal.read().order?.clientWithdrawalId).toBe(inputs()[0]?.clientWithdrawalId);
    expect(numbers().size).toBe(1);
  }
});

test("此前结果未知、再提交被拒且查不到：说明本次被拒，同时保留此前未确认的提示", async () => {
  const { withdrawal, gateway, plan, sendLost, inputs, send, funds } = start();
  await expect(sendLost(false)).rejects.toBe(lost);
  await withdrawal.preview(plan, account);
  gateway.call.mockRejectedValueOnce(new WalletFailure("RATE_LIMITED"));
  await expect(withdrawal.submit(secrets, account)).rejects.toThrow("RATE_LIMITED");
  expect(withdrawal.read()).toMatchObject({ doubt: "unclear", offer: { plan } });
  expect(await send()).toBe("sent");
  expect(new Set(inputs().map((row) => row.clientWithdrawalId)).size).toBe(1);
  expect(funds.orders).toHaveLength(1);
});

test("先后两次内容不同，都没有答复：查到的与本次相符、与前一次不符，才算本次的", async () => {
  const { withdrawal, sendLost, numbers, funds } = start();
  await expect(sendLost(false)).rejects.toBe(lost);
  withdrawal.edit();
  expect(withdrawal.read().offer).toBeUndefined();
  expect(await sendLost(true, { amount: "60" })).toBe("found");
  expect(funds.orders).toMatchObject([{ requestedAmount: "60.000000" }]);
  expect(numbers().size).toBe(1);
});

test("编号下的原单金额、渠道或尾号不同时不冒认；内容不同答 CONFLICT 也去查", async () => {
  const { withdrawal, funds, handlers, gateway, plan, sendLost, inputs, saved } = start();
  await expect(sendLost(false)).rejects.toBe(lost);
  handlers.submitWithdrawal(inputs()[0] as Input<"submitWithdrawal">);
  await withdrawal.preview({ ...plan, amount: "60" }, account);
  expect(await withdrawal.submit(secrets, account)).toBe("earlier");
  expect(withdrawal.read()).toMatchObject({
    order: { requestedAmount: "100.000000" },
    offer: { plan: { amount: "60" } },
  });
  expect(funds.orders).toHaveLength(1);
  // Lost again, and the order that is found differs in one thing at a time.
  for (const change of [
    { requestedAmount: "99.000000" },
    { feeAmount: "1.000000" },
    { rail: "SOL" },
    { displayTarget: "****0000" },
    { displayTarget: "****" },
    { chargeBearer: "SHA" },
  ]) {
    localStorage.clear();
    const next = start();
    await next.withdrawal.preview({ ...plan, to: { saved } }, account);
    gateway.call.mockClear();
    next.gateway.call.mockRejectedValueOnce(lost);
    next.gateway.call.mockImplementationOnce(async (_, input) => {
      const { clientWithdrawalId } = input as Input<"lookupWithdrawal">;
      return { ...funds.orders[0], ...change, clientWithdrawalId } as never;
    });
    expect(await next.withdrawal.submit(secrets, account), JSON.stringify(change)).toBe("earlier");
  }
});

test("不符的答复晚到：页面正显示这一笔时补上标记，已经另办一笔时不影响", async () => {
  for (const at of ["shown", "looking", "next"] as const) {
    localStorage.clear();
    const { withdrawal, gateway, plan, handlers, funds } = start();
    await withdrawal.preview(plan, account);
    let answer = () => {};
    gateway.call.mockImplementationOnce(async (_, input) => {
      const order = handlers.submitWithdrawal(input as Input<"submitWithdrawal">);
      await new Promise<void>((resolve) => {
        answer = resolve;
      });
      return { ...order, feeAmount: "3.000000" };
    });
    const sending = withdrawal.submit(secrets, account);
    withdrawal.clear();
    const stop = at === "looking" ? () => {} : withdrawal.follow(account, () => {}, false);
    await vi.advanceTimersByTimeAsync(0);
    const { order } = withdrawal.read();
    expect(order).toBe(at === "looking" ? undefined : funds.orders[0]);
    stop();
    if (at === "next" && order) withdrawal.next(order);
    expect(withdrawal.read().unlike).toBeFalsy();
    answer();
    expect(await sending).toBe("unlike");
    expect(Boolean(withdrawal.read().unlike), at).toBe(at !== "next");
  }
});

test("别的标签页用同一编号提交过时：冲突就去查，被拒后查到的也不冒认", async () => {
  const { withdrawal, plan, handlers, inputs, send, funds } = start();
  await expect(send({}, { otp: "000000" })).rejects.toThrow("OTP_INVALID");
  const input = inputs()[0] as Input<"submitWithdrawal">;
  // Nothing was ever without an answer here, and still there is an order.
  handlers.submitWithdrawal({ ...input, amount: "60", otp: code });
  await withdrawal.preview(plan, account);
  expect(await withdrawal.submit(secrets, account)).toBe("earlier");
  expect(withdrawal.read().order).toBe(funds.orders[0]);

  localStorage.clear();
  const next = start();
  await expect(next.sendLost(false)).rejects.toBe(lost);
  await next.withdrawal.preview({ ...next.plan, amount: "60" }, account);
  next.gateway.call.mockImplementationOnce(async (_, given) => {
    next.handlers.submitWithdrawal({
      ...(given as Input<"submitWithdrawal">),
      contactEmail: "x@example.test",
    });
    throw new WalletFailure("RATE_LIMITED");
  });
  expect(await next.withdrawal.submit(secrets, account)).toBe("earlier");
});

test("两次未知的填写都像查到的那笔时，不断言是本次", async () => {
  const { withdrawal, sendLost } = start();
  await expect(sendLost(false)).rejects.toBe(lost);
  expect(await sendLost(true, { email: "other@example.test" })).toBe("earlier");
  expect(withdrawal.read().offer).toBeDefined();
});

test("CONFLICT 却查不到：保留编号，可再查，查到后才继续", async () => {
  const { withdrawal, gateway, plan, funds, handlers, sendLost, inputs } = start();
  await expect(sendLost(false)).rejects.toBe(lost);
  const [first] = inputs();
  await withdrawal.preview({ ...plan, amount: "60" }, account);
  gateway.call.mockRejectedValueOnce(new WalletFailure("CONFLICT"));
  await expect(withdrawal.submit(secrets, account)).rejects.toThrow("lookup");
  expect(withdrawal.read().doubt).toBe("stuck");
  await expect(withdrawal.find(account)).rejects.toThrow("lookup");
  gateway.call.mockRejectedValueOnce(new WalletFailure("UNAVAILABLE"));
  await expect(withdrawal.find(account)).rejects.toThrow("UNAVAILABLE");
  gateway.call.mockImplementationOnce(
    async () => ({ ...funds.orders[0], clientWithdrawalId: "x" }) as never,
  );
  await expect(withdrawal.find(account)).rejects.toThrow("unexpected order");
  expect(withdrawal.read().order).toBeUndefined();
  handlers.submitWithdrawal(first as Input<"submitWithdrawal">);
  await withdrawal.find(account);
  expect(withdrawal.read()).toMatchObject({
    doubt: undefined,
    order: { clientWithdrawalId: first?.clientWithdrawalId },
  });
});

test("费率变更：不静默改数，换成新费用等客户重新确认；取不到新费用就回到填写", async () => {
  const { withdrawal, funds, gateway, plan, send, numbers } = start();
  await withdrawal.preview(plan, account);
  funds.fee = { ...funds.fee, revision: "5", amount: "3" };
  await expect(withdrawal.submit(secrets, account)).rejects.toThrow("FEE_CHANGED");
  expect(funds.orders).toHaveLength(0);
  expect(withdrawal.read().offer?.terms).toMatchObject({
    feeRevision: "5",
    feeAmount: "3.000000",
    netAmount: "97.000000",
  });
  funds.fee = { ...funds.fee, revision: "6" };
  gateway.call.mockRejectedValueOnce(new WalletFailure("FEE_CHANGED"));
  gateway.call.mockRejectedValueOnce(lost);
  await expect(withdrawal.submit(secrets, account)).rejects.toThrow("FEE_CHANGED");
  expect(withdrawal.read().offer).toBeUndefined();
  expect(await send()).toBe("sent");
  expect(numbers().size).toBe(1);
});

test("预览答的不是所问的渠道、金额或费用承担时不采用", async () => {
  const { withdrawal, gateway, handlers, plan } = start();
  const asked = { rail: "TRC20", amount: "100" };
  for (const change of [{ rail: "SOL" }, { requestedAmount: "101" }, { chargeBearer: "SHA" }]) {
    gateway.call.mockImplementationOnce(
      async () => ({ ...handlers.previewWithdrawal(asked), ...change }) as never,
    );
    await expect(withdrawal.preview(plan, account)).rejects.toThrow("unexpected terms");
  }
  expect(withdrawal.read().offer).toBeUndefined();
});

test("新目标按填写的户名与银行建单，保存时才带名称与令牌，费用承担随国际电汇", async () => {
  const { withdrawal, funds, handlers, inputs, send } = start();
  const values = {
    label: "Payroll",
    "USD_SWIFT.holderName": "Ada Lovelace",
    "USD_SWIFT.bankName": "Example Bank",
    "USD_SWIFT.accountNumber": "HK0012345678",
    "USD_SWIFT.swiftCode": "EXMPHKHH",
  };
  const wanted = wantedOf("USD_SWIFT", values);
  const plan = { rail: "USD_SWIFT", amount: "100.00", bearer: "OUR" } as const;
  await send({ ...plan, to: { wanted, keep: false } }, { mailToken: "unused" });
  const content = {
    ...bank,
    amount: "100.00",
    feeRevision: "4",
    contactEmail: account.email,
    chargeBearer: "OUR",
    ...secrets,
  };
  expect(inputs()[0]).toEqual({
    ...content,
    saveBeneficiary: false,
    clientWithdrawalId: expect.any(String),
  });
  const { order } = withdrawal.read();
  if (!order) throw new Error("no order");
  expect(order).toMatchObject({ chargeBearer: "OUR", displayTarget: "****5678" });
  withdrawal.next(order);
  handlers.sendBeneficiaryMail(wanted.request);
  const mailToken = funds.token;
  await send({ ...plan, to: { wanted, keep: true } }, { mailToken });
  expect(inputs()[1]).toEqual({
    ...content,
    saveBeneficiary: true,
    label: "Payroll",
    mailToken,
    clientWithdrawalId: expect.any(String),
  });
  expect(funds.saved.map((row) => row.label)).toEqual(["Cold wallet", "Payroll"]);
});

test("新目标没有答复时按填写的完整地址核对尾号", async () => {
  const to = (address: string) => ({
    wanted: wantedOf("TRC20", { "TRC20.address": address }),
    keep: false,
  });
  const { withdrawal, gateway, plan, sendLost } = start();
  expect(await sendLost(true, { to: to(address) })).toBe("found");
  const { order } = withdrawal.read();
  if (!order) throw new Error("no order");
  withdrawal.next(order);
  await withdrawal.preview({ ...plan, to: to(address) }, account);
  gateway.call.mockRejectedValueOnce(lost);
  gateway.call.mockImplementationOnce(async (_, input) => {
    const { clientWithdrawalId } = input as Input<"lookupWithdrawal">;
    return { ...order, clientWithdrawalId, displayTarget: "****0000" };
  });
  expect(await withdrawal.submit(secrets, account)).toBe("earlier");
});

test("刷新后凭编号找回；不知道当时填了什么，就不说成本次的那一笔", async () => {
  const first = start();
  await expect(first.sendLost(false)).rejects.toBe(lost);
  const [input] = first.inputs();
  // The page is loaded again.
  const { withdrawal, gateway, plan, funds } = start(first.server);
  expect(withdrawal.read()).toEqual({ before: input?.clientWithdrawalId });
  withdrawal.resume();
  await withdrawal.preview(plan, account);
  gateway.call.mockRejectedValueOnce(new WalletFailure("OTP_INVALID"));
  await expect(withdrawal.submit(secrets, account)).rejects.toThrow("OTP_INVALID");
  // The one before may still be on its way.
  expect(withdrawal.read().doubt).toBe("unclear");
  first.handlers.submitWithdrawal(input as Input<"submitWithdrawal">);
  gateway.call.mockRejectedValueOnce(new WalletFailure("OTP_INVALID"));
  expect(await withdrawal.submit(secrets, account)).toBe("earlier");
  gateway.call.mockRejectedValueOnce(lost);
  expect(await withdrawal.submit(secrets, account)).toBe("earlier");
  expect(funds.orders).toHaveLength(1);
});

test("刷新后先查上次的编号，没查到就逐次放慢再查，查到即停在那一笔", async () => {
  const first = start();
  await expect(first.sendLost(false)).rejects.toBe(lost);
  const { withdrawal, gateway } = start(first.server);
  const tell = vi.fn();
  const stop = withdrawal.follow(account, tell, false);
  await vi.advanceTimersByTimeAsync(0);
  expect(tell).toHaveBeenCalledTimes(1);
  expect(tell.mock.lastCall?.[0].error).toBeInstanceOf(WalletFailure);
  await vi.advanceTimersByTimeAsync(5000);
  expect(tell).toHaveBeenCalledTimes(2);
  first.handlers.submitWithdrawal(first.inputs()[0] as Input<"submitWithdrawal">);
  await vi.advanceTimersByTimeAsync(9999);
  expect(withdrawal.read().order).toBeUndefined();
  await vi.advanceTimersByTimeAsync(1);
  expect(withdrawal.read().order).toBe(first.funds.orders[0]);
  expect(withdrawal.read().before).toBeUndefined();
  expect(gateway.call.mock.calls.every(([name]) => name === "lookupWithdrawal")).toBe(true);
  stop();
});

test("会话失效或请求无法解码时编号不丢，同一客户再登录凭它查到原单", async () => {
  for (const name of ["UNAUTHENTICATED", "INVALID_REQUEST"] as const) {
    localStorage.clear();
    const { withdrawal, gateway, handlers, inputs, plan, sendLost, funds } = start();
    await expect(sendLost(false)).rejects.toBe(lost);
    await withdrawal.preview(plan, account);
    gateway.call.mockRejectedValueOnce(new WalletFailure(name));
    if (name === "UNAUTHENTICATED") gateway.call.mockRejectedValueOnce(new WalletFailure(name));
    await expect(withdrawal.submit(secrets, account)).rejects.toThrow(name);
    const [first] = inputs();
    expect(localStorage.getItem(key)).toBe(first?.clientWithdrawalId);
    handlers.submitWithdrawal(first as Input<"submitWithdrawal">);
    withdrawal.own(undefined);
    withdrawal.own(account.uid);
    const { before } = withdrawal.read();
    expect(before).toBe(first?.clientWithdrawalId);
    expect(handlers.lookupWithdrawal({ clientWithdrawalId: `${before}` })).toBe(funds.orders[0]);
  }
});

test("另一标签页已查到并开始下一笔时，先查自己的编号，不把旧内容用新编号再提一次", async () => {
  const { withdrawal, funds, plan, sendLost, inputs, handlers, numbers } = start();
  await expect(sendLost(false)).rejects.toBe(lost);
  handlers.submitWithdrawal(inputs()[0] as Input<"submitWithdrawal">);
  const other = "0".repeat(36);
  localStorage.setItem(key, other);
  await withdrawal.preview(plan, account);
  expect(await withdrawal.submit(secrets, account)).toBe("earlier");
  expect(inputs()).toHaveLength(1);
  expect(funds.orders).toHaveLength(1);
  const { order } = withdrawal.read();
  if (!order) throw new Error("no order");
  withdrawal.next(order);
  expect(withdrawal.read().before).toBe(other);
  expect(numbers().size).toBe(1);
});

test("另一标签页留下编号时本页随即改为先查，自己提交过或正在显示时不受影响", async () => {
  const { withdrawal, stop, sendLost } = start();
  const hear = (name: string | null) =>
    window.dispatchEvent(new StorageEvent("storage", { key: name }));
  const other = "1".repeat(36);
  localStorage.setItem(key, other);
  hear("lpmm:locale:wallet");
  expect(withdrawal.read().before).toBeUndefined();
  hear(key);
  expect(withdrawal.read().before).toBe(other);
  localStorage.removeItem(key);
  const closed = start();
  closed.stop();
  const heard = vi.fn();
  closed.withdrawal.subscribe(heard);
  hear(key);
  expect(heard).not.toHaveBeenCalled();
  expect(withdrawal.read().before).toBeUndefined();
  await expect(sendLost(false)).rejects.toBe(lost);
  hear(key);
  expect(withdrawal.read().before).toBeUndefined();
  stop();
  localStorage.clear();
  const later = start();
  await later.send();
  later.stop();
  const shown = start(later.server);
  const quiet = shown.withdrawal.follow(account, () => {}, true);
  await vi.advanceTimersByTimeAsync(0);
  expect(shown.withdrawal.read().order).toBeDefined();
  hear(key);
  expect(shown.withdrawal.read().before).toBeUndefined();
  quiet();
  shown.stop();
});

test("浏览器不能保存编号时什么都不发送；存着的不是编号就当没有", async () => {
  const { withdrawal, plan, inputs } = start();
  localStorage.setItem(key, "100 USDT");
  withdrawal.clear();
  expect(withdrawal.read().before).toBeUndefined();
  expect(withdrawal.keeps()).toBe(true);
  expect(Object.keys({ ...localStorage })).toEqual([key]);
  await withdrawal.preview(plan, account);
  const denied = () => {
    throw new DOMException("denied", "SecurityError");
  };
  vi.spyOn(Storage.prototype, "setItem").mockImplementation(denied);
  expect(withdrawal.keeps()).toBe(false);
  await expect(withdrawal.submit(secrets, account)).rejects.toThrow("denied");
  vi.spyOn(Storage.prototype, "getItem").mockImplementation(denied);
  withdrawal.clear();
  expect(withdrawal.read().before).toBeUndefined();
  expect(inputs()).toHaveLength(0);
});

test("编号写不进磁盘就不算用过：另一标签页存着的编号仍会先查，之后也沿用它", async () => {
  const { withdrawal, plan, inputs, send } = start();
  const other = "4".repeat(36);
  localStorage.setItem(key, other);
  await withdrawal.preview(plan, account);
  const denied = vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
    throw new DOMException("denied", "SecurityError");
  });
  await expect(withdrawal.submit(secrets, account)).rejects.toThrow("denied");
  expect(inputs()).toHaveLength(0);
  denied.mockRestore();
  window.dispatchEvent(new StorageEvent("storage", { key }));
  expect(withdrawal.read().before).toBe(other);
  withdrawal.resume();
  expect(await send()).toBe("sent");
  expect(inputs()[0]?.clientWithdrawalId).toBe(other);
});

test("换人或退出即清，迟到的答复不再改动页面；同一客户再登录凭编号找回", async () => {
  const { withdrawal, gateway, plan, funds, handlers, inputs } = start();
  await withdrawal.preview(plan, account);
  withdrawal.own(account.uid);
  expect(withdrawal.read().offer).toBeDefined();
  let settle = () => {};
  const late = () =>
    new Promise<void>((resolve) => {
      settle = resolve;
    });
  gateway.call.mockImplementationOnce(async (_, input) => {
    await late();
    return handlers.submitWithdrawal(input as Input<"submitWithdrawal">);
  });
  const sending = withdrawal.submit(secrets, account);
  withdrawal.own(undefined);
  expect(withdrawal.read()).toEqual({ before: undefined });
  settle();
  expect(await sending).toBe("sent");
  expect(withdrawal.read().order).toBeUndefined();
  withdrawal.own("U0002");
  expect(withdrawal.read().before).toBeUndefined();
  withdrawal.own(account.uid);
  expect(withdrawal.read().before).toBe(inputs()[0]?.clientWithdrawalId);
  expect(funds.orders).toHaveLength(1);

  // The same for a preview, a loss and a lookup.
  gateway.call.mockImplementationOnce(async (_, input) => {
    await late();
    return handlers.previewWithdrawal(input as Input<"previewWithdrawal">);
  });
  const asking = withdrawal.preview(plan, account);
  withdrawal.clear();
  settle();
  await asking;
  expect(withdrawal.read().offer).toBeUndefined();
  await withdrawal.preview(plan, account);
  gateway.call.mockImplementationOnce(async () => {
    await late();
    throw lost;
  });
  const losing = withdrawal.submit(secrets, account);
  withdrawal.clear();
  settle();
  await expect(losing).rejects.toThrow("lookup");
  expect(withdrawal.read().order).toBeUndefined();
  gateway.call.mockImplementationOnce(async (_, input) => {
    await late();
    return handlers.lookupWithdrawal(input as Input<"lookupWithdrawal">);
  });
  const finding = withdrawal.find(account);
  withdrawal.clear();
  settle();
  await finding;
  expect(withdrawal.read().order).toBeUndefined();
});

test("进度轮询逐次放慢到一分钟，结束即停；读取失败照实告知并继续", async () => {
  const { withdrawal, gateway, funds, send } = start();
  await send();
  const reads = () => gateway.call.mock.calls.filter(([name]) => name === "readWithdrawal").length;
  const tell = vi.fn();
  const stop = withdrawal.follow(account, tell, false);
  await vi.advanceTimersByTimeAsync(4999);
  expect(reads()).toBe(0);
  await vi.advanceTimersByTimeAsync(1);
  expect(reads()).toBe(1);
  expect(tell).toHaveBeenLastCalledWith({ error: undefined, over: false });
  gateway.call.mockRejectedValueOnce(lost);
  await vi.advanceTimersByTimeAsync(9999);
  expect(reads()).toBe(1);
  await vi.advanceTimersByTimeAsync(1);
  expect(tell).toHaveBeenLastCalledWith({ error: lost, over: false });
  for (const [at, count] of [
    [20000, 3],
    [40000, 4],
    [60000, 5],
    [60000, 6],
  ] as const) {
    await vi.advanceTimersByTimeAsync(at - 1);
    expect(reads()).toBe(count - 1);
    await vi.advanceTimersByTimeAsync(1);
    expect(reads()).toBe(count);
  }
  gateway.call.mockImplementationOnce(
    async () => ({ ...funds.orders[0], withdrawalId: "W0" }) as never,
  );
  await vi.advanceTimersByTimeAsync(60000);
  expect(tell.mock.lastCall?.[0].error).toBeInstanceOf(TypeError);
  funds.move("COMPLETED", { settledAmount: "98.000000", chargedFeeAmount: "2.000000" });
  await vi.advanceTimersByTimeAsync(60000);
  expect(withdrawal.read().order?.displayStatus).toBe("COMPLETED");
  const last = reads();
  await vi.advanceTimersByTimeAsync(600000);
  expect(reads()).toBe(last);
  stop();
  // Asked by the customer, also after the end.
  const again = withdrawal.follow(account, tell, true);
  await vi.advanceTimersByTimeAsync(0);
  expect(reads()).toBe(last + 1);
  again();
});

test("离开页面即停止轮询，在途的答复不再写入", async () => {
  const { withdrawal, gateway, funds, handlers, send } = start();
  await send();
  const tell = vi.fn();
  let settle = () => {};
  gateway.call.mockImplementationOnce(async (_, input) => {
    await new Promise<void>((resolve) => {
      settle = resolve;
    });
    return handlers.readWithdrawal(input as Input<"readWithdrawal">);
  });
  const stop = withdrawal.follow(account, tell, true);
  stop();
  funds.move("FAILED_REFUNDED", { refundedAmount: "100.000000" });
  settle();
  await vi.advanceTimersByTimeAsync(600000);
  expect(tell).not.toHaveBeenCalled();
  expect(withdrawal.read().order?.displayStatus).toBe("PROCESSING");
  const calls = gateway.call.mock.calls.length;
  withdrawal.follow(account, tell, false)();
  await vi.advanceTimersByTimeAsync(600000);
  expect(gateway.call.mock.calls).toHaveLength(calls);
});

test("没有客户操作时轮询合计最多十分钟，切走再回来不重新计时，客户刷新才重新开始", async () => {
  const { withdrawal, gateway, send } = start();
  await send();
  const reads = () => gateway.call.mock.calls.filter(([name]) => name === "readWithdrawal").length;
  const tell = vi.fn();
  const first = withdrawal.follow(account, tell, false);
  await vi.advanceTimersByTimeAsync(300000);
  first();
  expect(tell).toHaveBeenLastCalledWith({ error: undefined, over: false });
  // In the background the page follows nothing, and that time does not count.
  const before = reads();
  await vi.advanceTimersByTimeAsync(3600000);
  expect(reads()).toBe(before);
  const second = withdrawal.follow(account, tell, false);
  await vi.advanceTimersByTimeAsync(300000);
  expect(tell).toHaveBeenLastCalledWith({ error: undefined, over: true });
  const all = reads();
  expect(all).toBeGreaterThan(before + 5);
  await vi.advanceTimersByTimeAsync(3600000);
  expect(reads()).toBe(all);
  second();
  tell.mockClear();
  withdrawal.follow(account, tell, false)();
  expect(tell.mock.calls).toEqual([[{ error: undefined, over: true }]]);
  const third = withdrawal.follow(account, tell, true);
  await vi.advanceTimersByTimeAsync(5000);
  expect(reads()).toBe(all + 2);
  expect(tell).toHaveBeenLastCalledWith({ error: undefined, over: false });
  third();
});

test("换到别的页面再回来、再次提交都是客户的操作，轮询重新计时", async () => {
  const { withdrawal, send, sendLost } = start();
  const tell = vi.fn();
  const waited = async () => {
    const stop = withdrawal.follow(account, tell, false);
    await vi.advanceTimersByTimeAsync(0);
    expect(tell.mock.lastCall?.[0].over).toBe(false);
    await vi.advanceTimersByTimeAsync(600000);
    expect(tell.mock.lastCall?.[0].over).toBe(true);
    return stop;
  };
  await expect(sendLost(false)).rejects.toBe(lost);
  withdrawal.clear();
  const stop = await waited();
  // The page lets go only after it has been left.
  withdrawal.clear();
  stop();
  (await waited())();
  withdrawal.resume();
  await send();
  withdrawal.follow(account, tell, false)();
  expect(tell.mock.lastCall?.[0].over).toBe(false);
});

test("离开页面后：查到原单、答 CONFLICT、此前有未知提交或编号不是本页的，都算结果未知，不算被拒", async () => {
  const leave = async (
    { withdrawal, gateway, plan, handlers }: ReturnType<typeof start>,
    name: "OTP_INVALID" | "CONFLICT" | "RATE_LIMITED",
    late?: Input<"submitWithdrawal">,
  ) => {
    await withdrawal.preview(plan, account);
    gateway.call.mockImplementationOnce(async () => {
      withdrawal.clear();
      if (late) handlers.submitWithdrawal(late);
      throw new WalletFailure(name);
    });
    return withdrawal.submit(secrets, account).catch((error) => refusalOf(error)?.code);
  };
  // Nothing was open: that is a refusal, and nothing else.
  expect(await leave(start(), "OTP_INVALID")).toBe("OTP_INVALID");
  localStorage.clear();
  expect(await leave(start(), "RATE_LIMITED")).toBe("RATE_LIMITED");
  // Another tab has used the number that this one has made.
  localStorage.clear();
  const shared = start();
  await expect(shared.send({}, { otp: "000000" })).rejects.toThrow("OTP_INVALID");
  const [mine] = shared.inputs() as [Input<"submitWithdrawal">];
  expect(await leave(shared, "RATE_LIMITED", { ...mine, otp: code })).toBeUndefined();
  for (const [name, arrives] of [
    ["OTP_INVALID", true],
    ["OTP_INVALID", false],
    ["CONFLICT", true],
  ] as const) {
    localStorage.clear();
    const page = start();
    await expect(page.sendLost(false)).rejects.toBe(lost);
    const [first] = page.inputs();
    expect(await leave(page, name, arrives ? first : undefined), name).toBeUndefined();
    expect(page.funds.orders).toHaveLength(arrives ? 1 : 0);
    expect(localStorage.getItem(key)).toBe(first?.clientWithdrawalId);
  }
  localStorage.clear();
  expect(await leave(start(), "CONFLICT")).toBeUndefined();
  localStorage.setItem(key, "2".repeat(36));
  expect(await leave(start(), "OTP_INVALID")).toBeUndefined();
});

test("受理的答复与确认过的金额、渠道或尾号不符时，不说成已提交，也不留下可再提交的内容", async () => {
  for (const change of [
    { requestedAmount: "900.000000" },
    { feeAmount: "3.000000" },
    { rail: "SOL" },
    { displayTarget: "****0000" },
  ]) {
    localStorage.clear();
    const { withdrawal, gateway, plan, handlers } = start();
    await withdrawal.preview(plan, account);
    gateway.call.mockImplementationOnce(async (_, input) => ({
      ...handlers.submitWithdrawal(input as Input<"submitWithdrawal">),
      ...change,
    }));
    expect(await withdrawal.submit(secrets, account), JSON.stringify(change)).toBe("unlike");
    const { offer, to, ...rest } = withdrawal.read();
    expect([offer, to]).toEqual([undefined, undefined]);
    expect(rest).toMatchObject({ order: change, unlike: true });
    // It stays so after a look at another page, but does not mark an order of another tab.
    withdrawal.clear();
    expect(withdrawal.read()).toMatchObject({ before: expect.any(String), unlike: true });
    localStorage.setItem(key, "3".repeat(36));
    withdrawal.clear();
    expect(withdrawal.read().unlike).toBeFalsy();
  }
});

test("两个标签页的确认排队：后一个先查前一个的编号，查到就不提交，前一个被拒才用同一编号继续", async () => {
  const lock = vi.spyOn(navigator.locks, "request");
  for (const [name, refused, after, outcome] of [
    ["前一笔已受理", false, undefined, "earlier"],
    ["前一笔被拒", true, undefined, "sent"],
    ["排队时离开", false, "wait", "form.queued"],
    ["查询时离开，前一笔已受理", false, "lookup", "earlier"],
    ["查询时离开，前一笔被拒", true, "lookup", "form.queued"],
    ["查询没有答复", false, "lost", "form.queued"],
    ["查询受限", false, "limited", "RATE_LIMITED"],
  ] as const) {
    localStorage.clear();
    const one = start();
    const two = start(one.server);
    await one.withdrawal.preview(one.plan, account);
    await two.withdrawal.preview({ ...two.plan, amount: "60" }, account);
    let answer = () => {};
    one.gateway.call.mockImplementationOnce(async (_, input) => {
      await new Promise<void>((resolve) => {
        answer = resolve;
      });
      if (refused) throw new WalletFailure("OTP_INVALID");
      return one.handlers.submitWithdrawal(input as Input<"submitWithdrawal">);
    });
    const first = one.withdrawal.submit(secrets, account).catch(() => {});
    const second = two.withdrawal
      .submit(secrets, account)
      .catch((error) => refusalOf(error)?.code ?? error.text);
    await vi.advanceTimersByTimeAsync(1000);
    // The page does not turn to the other order with a confirmation still in line.
    window.dispatchEvent(new StorageEvent("storage", { key }));
    expect(two.withdrawal.read().before, name).toBeUndefined();
    expect(two.inputs(), name).toHaveLength(0);
    two.gateway.call.mockClear();
    if (after === "wait") two.withdrawal.clear();
    else if (after)
      two.gateway.call.mockImplementationOnce(async (_, input) => {
        if (after === "lost") throw lost;
        if (after === "limited") throw new WalletFailure("RATE_LIMITED");
        two.withdrawal.clear();
        return two.handlers.lookupWithdrawal(input as Input<"lookupWithdrawal">);
      });
    answer();
    await first;
    expect(await second, name).toBe(outcome);
    expect(two.inputs(), name).toHaveLength(outcome === "sent" ? 1 : 0);
    expect(one.funds.orders, name).toHaveLength(refused && outcome !== "sent" ? 0 : 1);
    const { order, offer } = two.withdrawal.read();
    expect(order, name).toBe(after ? undefined : one.funds.orders[0]);
    // What was not sent stays for another try.
    if (!after && !refused) expect(offer?.plan.amount).toBe("60");
    if (outcome === "sent") expect(two.numbers()).toEqual(one.numbers());
  }
  expect(new Set(lock.mock.calls.map(([name]) => name))).toEqual(new Set([key]));
});

test("等另一个标签页太久就不再等：什么都没发，填写还在，之后可以再试", async () => {
  const one = start();
  const two = start(one.server);
  await one.withdrawal.preview(one.plan, account);
  await two.withdrawal.preview({ ...two.plan, amount: "60" }, account);
  let answer = () => {};
  one.gateway.call.mockImplementationOnce(async (_, input) => {
    await new Promise<void>((resolve) => {
      answer = resolve;
    });
    return one.handlers.submitWithdrawal(input as Input<"submitWithdrawal">);
  });
  const first = one.withdrawal.submit(secrets, account);
  const second = two.withdrawal.submit(secrets, account).catch(issueOf);
  await vi.advanceTimersByTimeAsync(14999);
  expect(vi.getTimerCount()).toBe(1);
  await vi.advanceTimersByTimeAsync(1);
  expect(await second).toEqual({ kind: "unsent", text: "form.queued" });
  expect(two.inputs()).toHaveLength(0);
  expect(two.withdrawal.read()).toMatchObject({ offer: { plan: { amount: "60" } } });
  answer();
  expect(await first).toBe("sent");
  expect(await two.withdrawal.submit(secrets, account)).toBe("earlier");
  expect(one.funds.orders).toHaveLength(1);
});

test("浏览器没有锁就与存不了编号一样：不提供提现，也什么都不发送", async () => {
  const { withdrawal, plan, inputs } = start();
  await withdrawal.preview(plan, account);
  Reflect.deleteProperty(navigator, "locks");
  expect(withdrawal.keeps()).toBe(false);
  expect(await withdrawal.submit(secrets, account).catch(issueOf)).toEqual({
    kind: "unsent",
    text: "form.locks",
  });
  expect(inputs()).toHaveLength(0);
  expect(localStorage).toHaveLength(0);
});

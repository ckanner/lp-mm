import { expect, test, vi } from "vitest";
import { gateway, send } from "../../src/gateway";
import { WalletFailure } from "../../src/session";
import { account, token } from "../sample";

const never = new AbortController().signal;
function answer(status: number, body: unknown, type = "application/json") {
  return new Response(typeof body === "string" ? body : JSON.stringify(body), {
    status,
    headers: { "Content-Type": type },
  });
}
const problem = (code: string) => ({ code, requestId: "R1", fields: [] });

test("读取会话只走同源钱包接口，并绑定当前页面的会话", async () => {
  const mock = vi.spyOn(globalThis, "fetch").mockImplementation(async () => answer(200, account));
  expect(await gateway.read(never)).toEqual(account);
  expect(await gateway.read(never, account)).toEqual(account);
  const [first, second] = mock.mock.calls;
  expect(first?.[0]).toBe("/wallet/v1/session");
  expect(first?.[1]).toMatchObject({
    method: "GET",
    credentials: "same-origin",
    mode: "same-origin",
    redirect: "error",
    cache: "no-store",
    headers: { Accept: "application/json" },
  });
  expect(first?.[1]?.body).toBeUndefined();
  expect(first?.[1]?.headers).not.toHaveProperty("X-CSRF-Token");
  expect(second?.[1]?.headers).toMatchObject({ "X-CSRF-Token": account.csrf });
});

test("未登录返回空会话，其余拒绝保留服务端代码", async () => {
  const mock = vi.spyOn(globalThis, "fetch");
  mock.mockResolvedValueOnce(answer(401, problem("UNAUTHENTICATED")));
  expect(await gateway.read(never)).toBeNull();
  mock.mockResolvedValueOnce(answer(503, problem("UNAVAILABLE")));
  await expect(gateway.read(never)).rejects.toMatchObject({ code: "UNAVAILABLE" });
  mock.mockResolvedValueOnce(answer(429, problem("RATE_LIMITED")));
  await expect(gateway.read(never)).rejects.toBeInstanceOf(WalletFailure);
});

test("响应类型、问题代码、状态或消息不合契约时不当作登录结果", async () => {
  const mock = vi.spyOn(globalThis, "fetch");
  for (const reply of [
    answer(200, "<html></html>", "text/html"),
    answer(200, { ...account, scope: "ADMIN" }),
    answer(200, { ...account, balance: "100.00" }),
    answer(401, problem("UNAVAILABLE")),
    answer(503, problem("UNAUTHENTICATED")),
    answer(503, problem("DESK_DISABLED")),
    answer(502, ""),
    answer(200, "a".repeat(65537)),
  ]) {
    mock.mockResolvedValueOnce(reply);
    const error = await gateway.read(never).catch((reason) => reason);
    expect(error).toBeInstanceOf(Error);
    expect(error).not.toBeInstanceOf(WalletFailure);
  }
});

test("退出只发送一次，断线不重放", async () => {
  const mock = vi.spyOn(globalThis, "fetch");
  mock.mockResolvedValueOnce(new Response(null, { status: 204 }));
  await gateway.signOut(never, account);
  expect(mock.mock.calls[0]?.[0]).toBe("/wallet/v1/session/logout");
  expect(mock.mock.calls[0]?.[1]).toMatchObject({
    method: "POST",
    body: "{}",
    headers: { "Content-Type": "application/json", "X-CSRF-Token": account.csrf },
  });
  mock.mockRejectedValueOnce(new TypeError("offline"));
  await expect(gateway.signOut(never, account)).rejects.toThrow("offline");
  expect(mock).toHaveBeenCalledTimes(2);
});

test("页面取消即中止请求", async () => {
  const controller = new AbortController();
  const mock = vi
    .spyOn(globalThis, "fetch")
    .mockResolvedValueOnce(new Response(null, { status: 204 }));
  await send("GET /wallet/v1/assets", { signal: controller.signal });
  const signal = mock.mock.calls[0]?.[1]?.signal;
  expect(signal?.aborted).toBe(false);
  controller.abort();
  expect(signal?.aborted).toBe(true);
});

test("写请求按契约编码，绑定会话，只发一次，令牌与密码不进地址", async () => {
  const mock = vi.spyOn(globalThis, "fetch");
  mock.mockResolvedValueOnce(answer(200, { resendAt: "2026-12-24T00:01:00.000Z" }));
  const input = { email: account.email, password: "correct horse", locale: "zh-CN" };
  expect(await gateway.call("register", input)).toEqual({ resendAt: "2026-12-24T00:01:00.000Z" });
  expect(mock.mock.calls[0]).toMatchObject([
    "/wallet/v1/registration",
    { method: "POST", body: JSON.stringify(input), referrerPolicy: "no-referrer" },
  ]);
  expect(mock.mock.calls[0]?.[1]?.headers).not.toHaveProperty("X-CSRF-Token");
  mock.mockResolvedValueOnce(new Response(null, { status: 204 }));
  expect(await gateway.call("verifyEmail", { token }, account)).toEqual({});
  expect(mock.mock.calls[1]).toMatchObject([
    "/wallet/v1/email/verify",
    { body: JSON.stringify({ token }), headers: { "X-CSRF-Token": account.csrf } },
  ]);
  mock.mockRejectedValueOnce(new TypeError("offline"));
  await expect(gateway.call("sendVerification", {}, account)).rejects.toThrow("offline");
  expect(mock.mock.calls[2]?.[1]?.body).toBe("{}");
  expect(mock).toHaveBeenCalledTimes(3);
});

test("读取与删除不带正文", async () => {
  const mock = vi
    .spyOn(globalThis, "fetch")
    .mockImplementation(async () => answer(404, problem("NOT_FOUND")));
  for (const [name, method] of [
    ["readEmailChange", "GET"],
    ["readRecovery", "GET"],
    ["cancelEmailChange", "DELETE"],
  ] as const) {
    await expect(gateway.call(name, {}, account)).rejects.toMatchObject({ code: "NOT_FOUND" });
    expect(mock.mock.lastCall?.[1]?.method).toBe(method);
    expect(mock.mock.lastCall?.[1]).not.toHaveProperty("body");
  }
});

test("不合契约的输入不发送，答复正文多或少都不当作成功，拒绝带可重试时间", async () => {
  const mock = vi.spyOn(globalThis, "fetch");
  await expect(gateway.call("forgotPassword", { email: "nobody" })).rejects.toMatchObject({
    code: "INVALID_REQUEST",
  });
  expect(mock).not.toHaveBeenCalled();
  mock.mockResolvedValueOnce(answer(200, {}));
  await expect(gateway.call("verifyEmail", { token })).rejects.toBeInstanceOf(TypeError);
  mock.mockResolvedValueOnce(new Response(null, { status: 204 }));
  await expect(gateway.call("sendVerification", {})).rejects.toBeInstanceOf(TypeError);
  const retryAt = "2026-12-24T00:15:00.000Z";
  mock.mockResolvedValueOnce(answer(429, { ...problem("RATE_LIMITED"), retryAt }));
  await expect(gateway.call("sendVerification", {})).rejects.toMatchObject({
    code: "RATE_LIMITED",
    retryAt,
  });
});

test("时间取自最近一次答复的 Date，之后只算经过的时长，本机往回改时间不影响", async () => {
  vi.useFakeTimers();
  try {
    const reply = answer(200, account);
    reply.headers.set("Date", "Thu, 24 Dec 2026 00:00:00 GMT");
    const mock = vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(reply);
    await gateway.read(never);
    const start = Date.parse("2026-12-24T00:00:00.000Z");
    expect(gateway.now()).toBe(start);
    vi.advanceTimersByTime(5000);
    expect(gateway.now()).toBe(start + 5000);
    vi.setSystemTime(Date.now() - 3600000);
    expect(gateway.now()).toBe(start + 5000);
    // Without the header the last known time goes on.
    mock.mockResolvedValueOnce(answer(200, account));
    await gateway.read(never);
    expect(gateway.now()).toBe(start + 5000);
  } finally {
    vi.useRealTimers();
  }
});

import { expect, test, vi } from "vitest";
import { gateway, send } from "../../src/gateway";
import { WalletFailure } from "../../src/session";
import { account } from "../sample";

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

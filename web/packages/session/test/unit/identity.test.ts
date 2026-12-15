import { afterEach, expect, test, vi } from "vitest";
import { RateLimited, SignInRequired, send } from "../../src/http";
import { authenticate } from "../../src/identity";
import { expiry, response, session } from "../samples";

const signal = () => new AbortController().signal;
const auth = (revoked = vi.fn()) => ({ area: "platform" as const, revoked, signal: signal() });
const credentials = { username: "test", password: "temporary-test", otp: "001234" };
afterEach(() => vi.useRealTimers());

test("只发送同源凭据并禁止重定向，写操作绑定 CSRF 与授权目标", async () => {
  const account = "AC-07";
  const user = session("dealer");
  const api = vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(response(user));
  const lease = await authenticate(auth(), credentials);
  expect(lease.access.profile).not.toHaveProperty("csrf");
  expect(api.mock.calls[0]).toMatchObject([
    "/v1/session/login",
    {
      method: "POST",
      body: JSON.stringify(credentials),
      mode: "same-origin",
      redirect: "error",
      credentials: "same-origin",
      cache: "no-store",
      referrerPolicy: "no-referrer",
    },
  ]);
  expect(api.mock.calls[0]?.[1]?.headers).not.toHaveProperty("X-CSRF-Token");
  api.mockResolvedValueOnce(response({}, 200));
  await lease.access.request("/orders", { account, body: "{}" });
  expect(api.mock.calls[1]).toMatchObject([
    "/v1/orders",
    { method: "POST", headers: { "X-CSRF-Token": user.csrf, "X-Account-ID": account } },
  ]);
  api.mockResolvedValueOnce(response({}));
  await lease.access.request("/pairs", {
    account,
    signal: signal(),
    query: new URLSearchParams({ pair: "BTC/USD" }),
  });
  expect(api.mock.calls[2]).toMatchObject([
    "/v1/pairs?pair=BTC%2FUSD",
    { method: "GET", headers: { "X-Account-ID": account } },
  ]);
  expect(api.mock.calls[2]?.[1]?.headers).toHaveProperty("X-CSRF-Token", user.csrf);
  api.mockResolvedValueOnce(response({}));
  await lease.access.request("/trader/control");
  expect(api.mock.calls[3]?.[1]?.headers).not.toHaveProperty("X-Account-ID");
  api.mockResolvedValueOnce(response({}));
  await lease.access.request("/trader/positions");
  expect(api.mock.calls[4]?.[1]?.headers).not.toHaveProperty("X-Account-ID");
  api.mockResolvedValueOnce(response({}));
  await lease.access.request("/trader/depth");
  expect(api.mock.calls[5]).toMatchObject([
    "/v1/trader/depth",
    { method: "GET", headers: { "X-CSRF-Token": user.csrf } },
  ]);
  expect(api.mock.calls[5]?.[1]?.headers).not.toHaveProperty("X-Account-ID");
  for (const target of [undefined, "", "AC-08"])
    await expect(
      lease.access.request("/quotes", target === undefined ? {} : { account: target }),
    ).rejects.toThrow();
  expect(api).toHaveBeenCalledTimes(6);
});
test("客户不能读取场所订单簿", async () => {
  const api = vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(response(session()));
  const { access } = await authenticate(auth());
  await expect(access.request("/trader/depth")).rejects.toThrow("交易员权限");
  expect(api).toHaveBeenCalledTimes(1);
});
test("禁止异常路径、无会话写入、越权交易员与只读操作，两个入口角色互斥", async () => {
  const api = vi
    .spyOn(globalThis, "fetch")
    .mockResolvedValueOnce(response(session("platform-reader")));
  const { access } = await authenticate(auth());
  for (const path of [
    "/session",
    "/session/logout",
    "/trader/ladder",
    "//external",
    "/orders?q=1",
    "/orders/../quotes",
    "/orders/%2f",
  ])
    await expect(access.request(path, { account: "AC-07" })).rejects.toThrow();
  await expect(access.request("/orders", { account: "AC-07", body: "{}" })).rejects.toThrow("只读");
  await expect(send("ops", "/cash-events", { body: "{}" })).rejects.toBeInstanceOf(SignInRequired);
  expect(api).toHaveBeenCalledTimes(1);
  api.mockResolvedValueOnce(response(session("operator")));
  await expect(authenticate(auth())).rejects.toBeInstanceOf(SignInRequired);
  api.mockResolvedValueOnce(response(session()));
  await expect(authenticate({ ...auth(), area: "ops" })).rejects.toBeInstanceOf(SignInRequired);
  api.mockResolvedValueOnce(response(session("operator")));
  const ops = await authenticate({ ...auth(), area: "ops" });
  api.mockResolvedValueOnce(response({}));
  await ops.access.request("/cash-events", { body: "{}" });
  expect(api.mock.calls[4]?.[0]).toBe("/ops/v1/cash-events");
});
test("响应必须是受限 UTF-8 流，内容类型与下载匹配，不能静默退回 HTML", async () => {
  const api = vi.spyOn(globalThis, "fetch");
  for (const invalid of [
    new Response(null),
    new Response("html", { headers: { "Content-Type": "text/html" } }),
    new Response(new Uint8Array([0xff]), { headers: { "Content-Type": "application/json" } }),
    new Response("中".repeat(22000), { headers: { "Content-Type": "application/json" } }),
    new Response(new Uint8Array([1])),
  ]) {
    api.mockResolvedValueOnce(invalid);
    await expect(send("platform", "/session", {})).rejects.toThrow();
  }
  api.mockResolvedValueOnce(
    new Response(invalidStream(), { headers: { "Content-Type": "application/json" } }),
  );
  await expect(send("platform", "/session", {})).rejects.toThrow();
  api.mockResolvedValueOnce(
    new Response("csv", { headers: { "Content-Type": "text/csv; charset=UTF-8" } }),
  );
  expect(await send("platform", "/orders/ID/confirmation", { csv: true }, session())).toEqual({
    status: 200,
    body: "csv",
  });
  api.mockResolvedValueOnce(response({}, 404));
  expect((await send("platform", "/orders/ID/confirmation", { csv: true }, session())).status).toBe(
    404,
  );
});
function invalidStream() {
  return new ReadableStream({
    start(controller) {
      controller.enqueue(new TextEncoder().encode("a".repeat(35000)));
      controller.enqueue(new TextEncoder().encode("b".repeat(35000)));
      controller.close();
    },
  });
}
test("临期和撤权后停止后续请求，读回迟到也拒绝，不能重开旧会话", async () => {
  vi.useFakeTimers({ toFake: ["Date"] });
  const revoked = vi.fn();
  const api = vi
    .spyOn(globalThis, "fetch")
    .mockResolvedValueOnce(response(session("customer", { expiresAt: expiry(-5) })));
  await expect(authenticate(auth())).rejects.toBeInstanceOf(SignInRequired);
  api.mockResolvedValueOnce(response(session("customer", { expiresAt: expiry(100) })));
  const lease = await authenticate(auth(revoked));
  api.mockImplementationOnce(async () => {
    vi.setSystemTime(Date.now() + 101);
    return response({});
  });
  await expect(lease.access.request("/orders", { account: "AC-07" })).rejects.toThrow();
  await expect(lease.access.request("/orders", { account: "AC-07" })).rejects.toThrow();
  expect(revoked).toHaveBeenCalledTimes(1);
  api.mockResolvedValueOnce(response(session()));
  const second = await authenticate(auth(revoked));
  api.mockResolvedValueOnce(response({}, 403));
  await expect(second.access.request("/orders", { account: "AC-07" })).rejects.toBeInstanceOf(
    SignInRequired,
  );
  expect(revoked).toHaveBeenCalledTimes(2);
});
test("续期不能变更主体，429 和 503 不能作为登录成功，注销要求 204", async () => {
  const api = vi.spyOn(globalThis, "fetch");
  api.mockResolvedValueOnce(response({}, 429));
  await expect(authenticate(auth())).rejects.toBeInstanceOf(RateLimited);
  api.mockResolvedValueOnce(response({}, 503));
  await expect(authenticate(auth())).rejects.toThrow("无法确认会话");
  api.mockResolvedValueOnce(response(session()));
  const lease = await authenticate(auth());
  for (const overrides of [{ principal: "ZZ" }, { organization: "B" }]) {
    api.mockResolvedValueOnce(response(session("customer", overrides)));
    await expect(lease.renew(signal())).rejects.toBeInstanceOf(SignInRequired);
  }
  api.mockResolvedValueOnce(response(session("customer", { authorizationVersion: "3" })));
  expect((await lease.renew(signal())).access.profile.authorizationVersion).toBe("3");
  api.mockResolvedValueOnce(response({}));
  await expect(lease.logout(signal())).rejects.toThrow();
  api.mockResolvedValueOnce(response(null, 204));
  await lease.logout(signal());
  expect(api.mock.calls.at(-1)).toMatchObject([
    "/v1/session/logout",
    { body: "{}", headers: { "X-CSRF-Token": "A".repeat(43) } },
  ]);
  await expect(lease.access.request("/orders", { account: "AC-07" })).rejects.toThrow();
});

test("受保护 GET 和下载用同一会话令牌，初读例外，失去原会话的请求本地拒绝", async () => {
  const user = session("operator");
  const api = vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(response(user));
  const lease = await authenticate({ ...auth(), area: "ops" });
  expect(api.mock.calls[0]?.[1]?.headers).not.toHaveProperty("X-CSRF-Token");
  api.mockResolvedValueOnce(response({}));
  await lease.access.request("/cash-events");
  expect(api.mock.calls[1]?.[1]?.headers).toHaveProperty("X-CSRF-Token", user.csrf);
  api.mockResolvedValueOnce(new Response("csv", { headers: { "Content-Type": "text/csv" } }));
  await lease.access.request("/confirmation", { csv: true });
  expect(api.mock.calls[2]?.[1]?.headers).toHaveProperty("X-CSRF-Token", user.csrf);
  await expect(send("ops", "/cash-events", {})).rejects.toBeInstanceOf(SignInRequired);
  expect(api).toHaveBeenCalledTimes(3);
});
test("回到前台必须复核授权快照，错误码、令牌变化、权限变化及在途撤销不能解锁旧页", async () => {
  const user = session();
  const api = vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(response(user));
  const lease = await authenticate(auth());
  api.mockResolvedValueOnce(response(user));
  await lease.verify(signal());
  expect(api.mock.calls[1]).toMatchObject([
    "/v1/session",
    { headers: { "X-CSRF-Token": user.csrf } },
  ]);
  for (const r of [
    response({}, 503),
    response({ ...user, expiresAt: expiry(500) }),
    response({ ...user, csrf: "E".repeat(43) }),
    response({ ...user, authorizationVersion: "9" }),
    response({ ...user, principal: "OTHER" }),
  ]) {
    api.mockResolvedValueOnce(r);
    await expect(lease.verify(signal())).rejects.toBeInstanceOf(SignInRequired);
  }
  api.mockImplementationOnce(async () => {
    lease.close();
    return response(user);
  });
  await expect(lease.verify(signal())).rejects.toThrow();
});
test("仅服务端闲置截止后移时允许继续使用，但客户端不因此延长原会话", async () => {
  vi.useFakeTimers({ toFake: ["Date"] });
  const original = session("operator", { expiresAt: expiry(30000) });
  const api = vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(response(original));
  const revoked = vi.fn();
  const lease = await authenticate({ ...auth(revoked), area: "ops" });
  api.mockResolvedValueOnce(response({ ...original, expiresAt: expiry(45000) }));
  await lease.verify(signal());
  expect(lease.access.profile.expiresAt).toBe(original.expiresAt);
  api.mockResolvedValueOnce(response({ ...original, expiresAt: expiry(20000) }));
  await expect(lease.verify(signal())).rejects.toBeInstanceOf(SignInRequired);
  api.mockResolvedValueOnce(
    response({ ...original, expiresAt: expiry(60000), grants: ["CONFIG_READ"] }),
  );
  await expect(lease.verify(signal())).rejects.toBeInstanceOf(SignInRequired);
  vi.setSystemTime(Date.now() + 30001);
  await expect(lease.access.request("/cash-events")).rejects.toThrow();
  expect(revoked).toHaveBeenCalledTimes(1);
  expect(api).toHaveBeenCalledTimes(4);
});

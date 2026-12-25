import { problemStatus, walletValues } from "@lpmm/contracts/wallet";
import { expect, test, vi } from "vitest";
import { gateway, send } from "../../src/gateway";
import { WalletFailure } from "../../src/session";
import { digestOf, everyRow, fileOf } from "../history";
import { draftOf, paperOf } from "../kyc";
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
    limit: undefined,
  });
  const limits = { limitAmount: "10.00", limitCurrency: "USD" };
  mock.mockResolvedValueOnce(answer(422, { ...problem("AMOUNT_BELOW_MINIMUM"), ...limits }));
  await expect(
    gateway.call("previewWithdrawal", { rail: "USD_ABA", amount: "1" }),
  ).rejects.toMatchObject({
    code: "AMOUNT_BELOW_MINIMUM",
    limit: { amount: "10.00", currency: "USD" },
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

test("附件以文件本身为正文，编号进路径，位置与所属人进查询参数，只发一次", async () => {
  const mock = vi.spyOn(globalThis, "fetch");
  const attachmentId = "3f1c2b6e-8a4d-4c1b-9e5f-0a1b2c3d4e5f";
  const ownerId = "7d2e9c41-5b3a-4f6d-8c7e-1f2a3b4c5d6e";
  const paper = paperOf(1, "passport", { attachmentId });
  const file = new File(["sample"], "private name.png", { type: "image/png" });
  mock.mockImplementation(async () => answer(200, paper));
  expect(await gateway.upload({ attachmentId, slot: "passport" }, file, account, never)).toEqual(
    paper,
  );
  await gateway.upload({ attachmentId, slot: "ownerId", ownerId }, file, account, never);
  const path = `/wallet/v1/kyc/attachments/${attachmentId}`;
  expect(mock.mock.calls.map(([url]) => url)).toEqual([
    `${path}?slot=passport`,
    `${path}?slot=ownerId&ownerId=${ownerId}`,
  ]);
  const [, options] = mock.mock.calls[0] ?? [];
  expect(options).toMatchObject({
    method: "PUT",
    headers: { "Content-Type": "image/png", "X-CSRF-Token": account.csrf },
  });
  expect(options?.body).toBe(file);
  mock.mockClear();
  await expect(
    gateway.upload({ attachmentId: "../session", slot: "passport" }, file, account, never),
  ).rejects.toMatchObject({ code: "INVALID_REQUEST" });
  expect(mock).not.toHaveBeenCalled();
});

test("上传等满站点的时限，其余请求十秒；页面取消即中止上传", async () => {
  const limits = vi.spyOn(AbortSignal, "timeout");
  const attachmentId = "3f1c2b6e-8a4d-4c1b-9e5f-0a1b2c3d4e5f";
  const mock = vi
    .spyOn(globalThis, "fetch")
    .mockImplementation(async () => answer(200, paperOf(1, "passport", { attachmentId })));
  const controller = new AbortController();
  const file = new File(["sample"], "a.png", { type: "image/png" });
  await gateway.upload({ attachmentId, slot: "passport" }, file, account, controller.signal);
  controller.abort();
  expect(mock.mock.calls[0]?.[1]?.signal?.aborted).toBe(true);
  mock.mockImplementation(async () => new Response(null, { status: 204 }));
  await gateway.call("deleteAttachment", { attachmentId }, account);
  expect(limits.mock.calls).toEqual([[35000], [10000]]);
  expect(mock.mock.lastCall).toMatchObject([
    `/wallet/v1/kyc/attachments/${attachmentId}`,
    { method: "DELETE" },
  ]);
  expect(mock.mock.lastCall?.[1]).not.toHaveProperty("body");
});

test("开户草稿的答复按自身上限接收，拒绝带上需更正的项目名", async () => {
  const draft = draftOf("company");
  const long = "样".repeat(4000);
  const fields = { ...draft.fields, businessDescription: long, fundsSource: long };
  const more = { ...fields, accountPurpose: long, customerProfile: long, regulatoryAction: "true" };
  const big = { ...draft, fields: { ...more, operatingStreet: "1", website: "none" } };
  const owners = Array.from({ length: 6 }, (_, i) => ({
    ownerId: paperOf(i, "").attachmentId,
    fields: { name: "Kim", controlDescription: long },
  }));
  const reply = { ...big, owners };
  expect(new TextEncoder().encode(JSON.stringify(reply)).length).toBeGreaterThan(65536);
  const mock = vi.spyOn(globalThis, "fetch").mockResolvedValueOnce(answer(200, reply));
  expect(await gateway.call("readKycDraft", {}, account)).toEqual(reply);
  const refusal = { ...problem("KYC_INCOMPLETE"), fields: ["city", "attachments.passport"] };
  mock.mockResolvedValueOnce(answer(problemStatus("KYC_INCOMPLETE"), refusal));
  await expect(gateway.call("readKycDraft", {}, account)).rejects.toMatchObject({
    code: "KYC_INCOMPLETE",
    fields: ["city", "attachments.passport"],
  });
});

test("上传名额已满时按 Retry-After 给出可重试时刻，站点没有正文也认得出确定没有收下", async () => {
  const mock = vi.spyOn(globalThis, "fetch");
  const file = new File(["sample"], "a.png", { type: "image/png" });
  const purpose = { attachmentId: "3f1c2b6e-8a4d-4c1b-9e5f-0a1b2c3d4e5f", slot: "passport" };
  const busy = (body: string | null, wait: string | null, type?: string) =>
    new Response(body, {
      status: 503,
      headers: {
        ...(type ? { "Content-Type": type } : {}),
        ...(wait ? { "Retry-After": wait } : {}),
      },
    });
  const refused = JSON.stringify(problem("UNAVAILABLE"));
  for (const reply of [busy(null, "10"), busy(refused, "10", "application/json")]) {
    mock.mockResolvedValueOnce(reply);
    const error = await gateway.upload(purpose, file, account, never).catch((reason) => reason);
    expect(error).toMatchObject({ code: "UNAVAILABLE" });
    const left = Date.parse(error.retryAt) - gateway.now();
    expect(left).toBeGreaterThan(9000);
    expect(left).toBeLessThanOrEqual(10000);
  }
  // Without the header, or with nonsense in it, nothing is certain.
  for (const reply of [busy(null, null), busy(null, "soon"), busy(null, "0")]) {
    mock.mockResolvedValueOnce(reply);
    const error = await gateway.upload(purpose, file, account, never).catch((reason) => reason);
    expect(error).toBeInstanceOf(Error);
    expect(error).not.toBeInstanceOf(WalletFailure);
  }
  // Nor is any other status, and a fault that the service itself names has no time.
  for (const status of [413, 502, 500]) {
    mock.mockResolvedValueOnce(new Response(null, { status, headers: { "Retry-After": "10" } }));
    const error = await gateway.upload(purpose, file, account, never).catch((reason) => reason);
    expect(error).not.toBeInstanceOf(WalletFailure);
  }
  mock.mockResolvedValueOnce(busy(refused, null, "application/json"));
  const fault = await gateway.upload(purpose, file, account, never).catch((reason) => reason);
  expect(fault).toMatchObject({ code: "UNAVAILABLE", retryAt: undefined });
  // Another request is never refused that way.
  mock.mockResolvedValueOnce(busy(null, "10"));
  const other = await gateway.call("readKyc", {}, account).catch((reason) => reason);
  expect(other).not.toBeInstanceOf(WalletFailure);
  // Only a refusal for the moment has such a time.
  const missing = answer(404, problem("NOT_FOUND"));
  missing.headers.set("Retry-After", "10");
  mock.mockResolvedValueOnce(missing);
  const gone = await gateway.upload(purpose, file, account, never).catch((reason) => reason);
  expect(gone).toMatchObject({ code: "NOT_FOUND", retryAt: undefined });
  const closed = problem("UPLOADS_CLOSED");
  mock.mockResolvedValueOnce(answer(422, closed));
  await expect(gateway.upload(purpose, file, account, never)).rejects.toMatchObject({
    code: "UPLOADS_CLOSED",
    retryAt: undefined,
  });
});

test("导出：绑定会话，条件进地址；只收下完整的表格，其余都算没有完成", async () => {
  const mock = vi.spyOn(globalThis, "fetch");
  const timeout = vi.spyOn(AbortSignal, "timeout");
  const asked = {
    from: "2026-01-01T00:00:00.000Z",
    to: "2026-01-02T00:00:00.000Z",
    zone: "America/New_York",
    locale: "zh-CN",
    type: "DEPOSIT",
  };
  const file = fileOf(everyRow, asked.zone, "zh-CN");
  const csv = "text/csv; charset=utf-8";
  /** A reply whose digest is that of `text`, or whatever else is given. */
  async function table(body: string, text = body, digest?: string) {
    const reply = answer(200, body, csv);
    reply.headers.set("Content-Digest", digest ?? (await digestOf(text)));
    return reply;
  }
  mock.mockResolvedValueOnce(await table(file));
  expect(await gateway.history(asked, account, never)).toBe(file);
  const [target, options] = mock.mock.calls[0] ?? [];
  expect(target).toBe(`/wallet/v1/transactions/export?${new URLSearchParams(asked)}`);
  expect(options).toMatchObject({
    method: "GET",
    headers: { Accept: "text/csv, application/json", "X-CSRF-Token": account.csrf },
  });
  expect(options).not.toHaveProperty("body");
  expect(timeout).toHaveBeenCalledWith(35000);
  const english = fileOf(everyRow, asked.zone, "en-US");
  mock.mockResolvedValueOnce(await table(english));
  const spoken = { ...asked, locale: "en-US" };
  expect(await gateway.history(spoken, account, never)).toBe(english);
  const { bytes } = walletValues.transactionExport;
  const size = new TextEncoder().encode(file).length;
  const padded = (more: number) => file.replace('"C2"', `"C2${"a".repeat(bytes - size + more)}"`);
  mock.mockResolvedValueOnce(await table(padded(0)));
  expect(await gateway.history(asked, account, never)).toBe(padded(0));
  const digest = await digestOf(file);
  const typed = (type: string) => {
    const reply = answer(200, file, type);
    reply.headers.set("Content-Digest", digest);
    return reply;
  };
  const line = file.indexOf("\r\n", file.length / 2) + 2;
  for (const [name, reply] of Object.entries({
    类型是消息: typed("application/json"),
    类型是网页: typed("text/html"),
    缺后半且止于行末: await table(file.slice(0, line), file),
    改了一个字: await table(file.replace("998.003992", "998.003993"), file),
    没有摘要: answer(200, file, csv),
    摘要是空的: await table(file, file, ""),
    只有另一种摘要: await table(file, file, digest.replace("sha-256", "sha-512")),
    网页带着自己的摘要: await table("\u{feff}<html></html>\r\n"),
    只有标记与换行: await table("\u{feff}\r\n"),
    没有表头: await table(`\u{feff}${file.slice(file.indexOf("\r\n") + 2)}`),
    表头是另一种语言: await table(fileOf(everyRow, asked.zone, "en-US")),
    太大: await table(padded(1)),
    拒绝却写成表格: answer(422, problem("EXPORT_TOO_LARGE"), csv),
    没有内容: new Response(null, { status: 204 }),
  })) {
    mock.mockResolvedValueOnce(reply);
    const error = await gateway.history(asked, account, never).catch((reason) => reason);
    expect(error, name).toBeInstanceOf(Error);
    expect(error, name).not.toBeInstanceOf(WalletFailure);
  }
  mock.mockResolvedValueOnce(answer(422, problem("EXPORT_TOO_LARGE")));
  await expect(gateway.history(asked, account, never)).rejects.toMatchObject({
    code: "EXPORT_TOO_LARGE",
  });
  mock.mockClear();
  await expect(gateway.history({ ...asked, zone: "Local" }, account, never)).rejects.toMatchObject({
    code: "INVALID_REQUEST",
  });
  expect(mock).not.toHaveBeenCalled();
});

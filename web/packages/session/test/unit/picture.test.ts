import { expect, test, vi } from "vitest";
import { send } from "../../src/http";
import { session } from "../samples";

const path = "/wallet/attachment-views",
  body = "{}",
  reviewer = session("operator");
const mark = [0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a];
const png = (size = 16) =>
  new Uint8Array(size)
    .fill(7)
    .fill(0, 8, 9)
    .map((v, i) => mark[i] ?? v);
const picture = (bytes: Uint8Array<ArrayBuffer>, headers = {}, status = 200) =>
  new Response(bytes, {
    status,
    headers: {
      "Content-Type": "image/png",
      "X-Page-Count": "3",
      "X-Page-Plain": "true",
      "X-Page-Expires": "2026-12-20T08:02:01.000Z",
      ...headers,
    },
  });

test("附件图像只在内存里成为 data 地址，并带出服务端给的页数、单色与到期", async () => {
  const mock = vi.spyOn(globalThis, "fetch").mockResolvedValue(picture(png()));
  const made = vi.fn();
  vi.stubGlobal("caches", { open: made });
  const reply = await send("ops", path, { body }, reviewer);
  expect(reply.status).toBe(200);
  expect(reply.sheet).toEqual({
    pages: "3",
    plain: "true",
    expiresAt: "2026-12-20T08:02:01.000Z",
  });
  const [, data] = /^data:image\/png;base64,([A-Za-z0-9+/=]+)$/.exec(reply.body) ?? [];
  expect([...atob(String(data))].map((c) => c.charCodeAt(0))).toEqual([...png()]);
  const [, options] = mock.mock.calls[0] ?? [];
  expect(options).toMatchObject({
    cache: "no-store",
    headers: { Accept: "image/png, application/json", "X-CSRF-Token": reviewer.csrf },
  });
  expect(made).not.toHaveBeenCalled();
  expect(localStorage.length + sessionStorage.length).toBe(0);
  vi.unstubAllGlobals();
});

test("大图分段拼接后逐字节一致，超过 8 MiB、不是 PNG 或缺页码信息都不当作图像", async () => {
  const mock = vi.spyOn(globalThis, "fetch");
  const large = png(100003);
  mock.mockResolvedValueOnce(picture(large));
  const { body: address } = await send("ops", path, { body }, reviewer);
  expect(atob(address.slice(22)).length).toBe(large.length);
  mock.mockResolvedValueOnce(picture(png(8 * 1024 * 1024)));
  await expect(send("ops", path, { body }, reviewer)).resolves.toBeTruthy();
  mock.mockResolvedValueOnce(picture(png(8 * 1024 * 1024 + 1)));
  await expect(send("ops", path, { body }, reviewer)).rejects.toThrow("响应过大");
  mock.mockResolvedValueOnce(picture(new Uint8Array(16)));
  await expect(send("ops", path, { body }, reviewer)).rejects.toThrow("响应类型不符");
  const bare = new Response(png(), { headers: { "Content-Type": "image/png" } });
  mock.mockResolvedValueOnce(bare);
  expect((await send("ops", path, { body }, reviewer)).sheet).toEqual({
    pages: "",
    plain: "",
    expiresAt: "",
  });
});

test("别的接口、别的站点、读取请求和错误状态都不接受图像", async () => {
  const mock = vi.spyOn(globalThis, "fetch");
  for (const [area, route, input, status] of [
    ["ops", "/wallet/field-views", { body }, 200],
    ["platform", path, { body }, 200],
    ["ops", path, {}, 200],
    ["ops", path, { body }, 409],
  ] as const) {
    // As text these bytes are not valid, whatever the type says.
    mock.mockResolvedValueOnce(picture(png(), {}, status));
    await expect(send(area, route, input, reviewer)).rejects.toThrow();
  }
  mock.mockResolvedValueOnce(
    new Response("{}", { headers: { "Content-Type": "application/json" } }),
  );
  expect(await send("ops", path, { body }, reviewer)).toEqual({ status: 200, body: "{}" });
});

test("只有申请详情与资料原文允许 512 KiB，名单、恢复申请和错误响应仍是 64 KiB", async () => {
  const mock = vi.spyOn(globalThis, "fetch");
  const reply = (size: number, status = 200) =>
    new Response("a".repeat(size), { status, headers: { "Content-Type": "application/json" } });
  const most = 512 * 1024;
  for (const [route, input] of [
    ["/wallet/applications/APP1", {}],
    ["/wallet/field-views", { body }],
  ] as const) {
    mock.mockResolvedValueOnce(reply(most));
    expect((await send("ops", route, input, reviewer)).body).toHaveLength(most);
    mock.mockResolvedValueOnce(reply(most + 1));
    await expect(send("ops", route, input, reviewer)).rejects.toThrow("响应过大");
    mock.mockResolvedValueOnce(reply(65537, 409));
    await expect(send("ops", route, input, reviewer)).rejects.toThrow("响应过大");
  }
  for (const [area, route] of [
    ["ops", "/wallet/customers"],
    ["ops", "/wallet/recoveries/R1"],
    ["ops", "/wallet/applications/APP1/decisions"],
    ["platform", "/wallet/applications/APP1"],
  ] as const) {
    mock.mockResolvedValueOnce(reply(65537));
    await expect(send(area, route, {}, reviewer)).rejects.toThrow("响应过大");
  }
});

test("图像画好后有 60 秒传完，画好之前、被拒时与其他接口仍是 10 秒", async () => {
  const limits: { ms: number; end: AbortController }[] = [];
  vi.spyOn(AbortSignal, "timeout").mockImplementation((ms) => {
    const end = new AbortController();
    limits.push({ ms, end });
    return end.signal;
  });
  const late = new DOMException("late", "TimeoutError");
  const mock = vi.spyOn(globalThis, "fetch");
  // A reply whose content stops half way, until its request is given up.
  const slow = (type: string, status = 200) =>
    mock.mockImplementationOnce(async (_, options) => {
      const content = new ReadableStream<Uint8Array>({
        start(out) {
          out.enqueue(status === 200 && type === "image/png" ? png() : new Uint8Array([123]));
          options?.signal?.addEventListener("abort", () => out.error(options.signal?.reason));
        },
      });
      return new Response(content, { status, headers: { "Content-Type": type } });
    });
  const settled = async (reply: Promise<unknown>) => {
    let done = false;
    const mark = () => {
      done = true;
    };
    reply.then(mark, mark);
    await new Promise((go) => setTimeout(go));
    return done;
  };
  slow("image/png");
  let reply = send("ops", path, { body }, reviewer);
  await vi.waitFor(() => expect(limits.map((row) => row.ms)).toEqual([10000, 60000]));
  limits[0]?.end.abort(late);
  expect(await settled(reply)).toBe(false);
  limits[1]?.end.abort(late);
  await expect(reply).rejects.toBe(late);
  // Whoever leaves does not wait for that long either.
  slow("image/png");
  const leaving = new AbortController();
  reply = send("ops", path, { body, signal: leaving.signal }, reviewer);
  await vi.waitFor(() => expect(limits).toHaveLength(4));
  leaving.abort(late);
  await expect(reply).rejects.toBe(late);
  for (const [route, type, status] of [
    [path, "application/json", 200],
    [path, "image/png", 409],
    ["/wallet/field-views", "application/json", 200],
  ] as const) {
    limits.length = 0;
    slow(type, status);
    reply = send("ops", route, { body }, reviewer);
    expect(await settled(reply)).toBe(false);
    expect(limits.map((row) => row.ms)).toEqual([10000]);
    limits[0]?.end.abort(late);
    await expect(reply).rejects.toBe(late);
  }
  // Nothing has been drawn yet.
  limits.length = 0;
  mock.mockImplementationOnce(
    (_, options) =>
      new Promise((_, refuse) => {
        options?.signal?.addEventListener("abort", () => refuse(options.signal?.reason));
      }),
  );
  reply = send("ops", path, { body }, reviewer);
  expect(await settled(reply)).toBe(false);
  limits[0]?.end.abort(late);
  await expect(reply).rejects.toBe(late);
});

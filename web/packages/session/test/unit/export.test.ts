import { expect, test, vi } from "vitest";
import { send } from "../../src/http";
import { session } from "../samples";

test("仅运营余额导出的成功 POST 允许 12 MiB，普通请求及错误响应保留 64 KiB", async () => {
  const mock = vi.spyOn(globalThis, "fetch"),
    operator = session("operator");
  const reply = (size: number, status = 200) =>
    new Response("a".repeat(size), { status, headers: { "Content-Type": "application/json" } });
  const path = "/balances/export",
    body = "{}",
    boundary = 12 * 1024 * 1024;
  mock.mockResolvedValueOnce(reply(boundary));
  expect((await send("ops", path, { body }, operator)).body).toHaveLength(boundary);
  for (const [area, route, input, size, status] of [
    ["ops", path, { body }, boundary + 1, 200],
    ["ops", path, { body }, 65537, 409],
    ["ops", path, { body, query: new URLSearchParams({ file: "extra" }) }, 65537, 200],
    ["ops", path, {}, 65537, 200],
    ["ops", "/balances", { body }, 65537, 200],
    ["platform", path, { body }, 65537, 200],
  ] as const) {
    mock.mockResolvedValueOnce(reply(size, status));
    await expect(send(area, route, input, operator)).rejects.toThrow("响应过大");
  }
});

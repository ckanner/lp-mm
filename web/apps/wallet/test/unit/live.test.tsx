import { screen } from "@testing-library/react";
import { expect, test, vi } from "vitest";

test("正式入口去掉查询参数，保留页面片段，只请求钱包会话", async () => {
  localStorage.setItem("lpmm:locale:wallet", "zh-CN");
  document.body.innerHTML = '<div id="root"></div>';
  window.history.replaceState(null, "", "/app?case=active#/register");
  const fetched = vi.spyOn(globalThis, "fetch").mockImplementation(
    async () =>
      new Response('{"code":"UNAUTHENTICATED","requestId":"R1","fields":[]}', {
        status: 401,
        headers: { "Content-Type": "application/json" },
      }),
  );
  await import("../../src/live");
  await screen.findByRole("heading", { level: 1, name: "注册" });
  expect(window.location.search).toBe("");
  expect(window.location.hash).toBe("#/register");
  expect(new Set(fetched.mock.calls.map(([url]) => url))).toEqual(new Set(["/wallet/v1/session"]));
});

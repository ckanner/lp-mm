import { screen } from "@testing-library/react";
import { beforeEach, expect, test, vi } from "vitest";

// Every test opens the page anew.
beforeEach(() => vi.resetModules());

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

test("邮件链接的令牌在挂载前就离开地址栏，只留在内存，不自动提交", async () => {
  const token = "T".repeat(43);
  localStorage.setItem("lpmm:locale:wallet", "zh-CN");
  document.body.innerHTML = '<div id="root"></div>';
  window.history.replaceState(null, "", `/app#/verify-email?token=${token}`);
  const seen: string[] = [];
  const fetched = vi.spyOn(globalThis, "fetch").mockImplementation(async () => {
    seen.push(window.location.href);
    return new Response('{"code":"UNAUTHENTICATED","requestId":"R1","fields":[]}', {
      status: 401,
      headers: { "Content-Type": "application/json" },
    });
  });
  await import("../../src/live");
  await screen.findByRole("heading", { level: 1, name: "登录" });
  expect(screen.getByText(/请先登录收到邮件的账户/)).toBeVisible();
  expect(seen.length).toBeGreaterThan(0);
  for (const text of [
    ...seen,
    window.location.href,
    document.documentElement.outerHTML,
    JSON.stringify([{ ...localStorage, ...sessionStorage }, fetched.mock.calls]),
  ])
    expect(text).not.toContain(token);
  expect(new Set(fetched.mock.calls.map(([url]) => url))).toEqual(new Set(["/wallet/v1/session"]));
});

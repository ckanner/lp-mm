import { readFileSync } from "node:fs";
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

test("测试环境提示默认显示，只有站点明确写明生产才不显示", async () => {
  localStorage.setItem("lpmm:locale:wallet", "zh-CN");
  const session = {
    uid: "U0001",
    email: "customer@example.test",
    emailVerified: true,
    locale: "zh-CN",
    csrf: "A".repeat(43),
    expiresAt: "2099-01-01T00:00:00.000Z",
    identityRevision: "3",
    fundPasswordSet: true,
    totpEnabled: true,
    kycStatus: "PENDING_INTERNAL",
    registeredAt: "2026-12-01T02:00:00.000Z",
    scope: "FULL",
  };
  vi.spyOn(globalThis, "fetch").mockImplementation(async (url) => {
    const known = url === "/wallet/v1/session";
    const body = known ? session : { code: "NOT_FOUND", requestId: "R1", fields: [] };
    return new Response(JSON.stringify(body), {
      status: known ? 200 : 404,
      headers: { "Content-Type": "application/json" },
    });
  });
  const page = readFileSync("apps/wallet/index.html", "utf8");
  const [built] = /<meta name="lpmm-environment"[^>]*>/.exec(page) ?? [];
  expect(built).toBe('<meta name="lpmm-environment" content="sandbox" />');
  for (const [mark, warned] of [
    [built, true],
    ["", true],
    ['<meta name="lpmm-environment" content="Production" />', true],
    ['<meta name="lpmm-environment" content="production" />', false],
  ] as const) {
    vi.resetModules();
    document.head.innerHTML = mark ?? "";
    document.body.innerHTML = '<div id="root"></div>';
    window.history.replaceState(null, "", "/app#/onboarding");
    await import("../../src/live");
    await screen.findByText(/审核期间不能修改资料/);
    expect(screen.queryAllByText(/只能使用合成资料/)).toHaveLength(warned ? 1 : 0);
  }
});

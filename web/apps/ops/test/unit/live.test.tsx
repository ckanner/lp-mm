import { act, screen } from "@testing-library/react";
import { expect, test, vi } from "vitest";

test("ops 正式入口只查同源会话，URL 样例参数不可授予身份", async () => {
  const api = vi
    .spyOn(globalThis, "fetch")
    .mockImplementation(async () => new Response("", { status: 401 }));
  window.history.replaceState({}, "", "/?sample=operator#token");
  document.body.innerHTML = '<div id="root"></div>';
  await act(async () => {
    await import("../../src/live");
  });
  expect(window.location.pathname + window.location.search + window.location.hash).toBe("/app");
  expect(await screen.findByRole("heading", { name: "登录" })).toBeVisible();
  expect(api.mock.calls.map(([url]) => url)).toContain("/ops/v1/session");
  expect(screen.queryByText(/本地样例/)).toBeNull();
});

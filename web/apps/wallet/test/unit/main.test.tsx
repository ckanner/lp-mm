import { screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { expect, test, vi } from "vitest";
import { sampleGateway } from "../../src/sample";

const signal = new AbortController().signal;

test("离线入口标明样例，不发请求，退出后回到登录", async () => {
  localStorage.setItem("lpmm:locale:wallet", "zh-CN");
  document.body.innerHTML = '<div id="root"></div>';
  window.history.replaceState(null, "", "/app?case=active");
  const fetched = vi.spyOn(globalThis, "fetch");
  await import("../../src/main");
  await screen.findByRole("heading", { level: 1, name: "资产" });
  expect(screen.getByText(/离线样例/)).toBeVisible();
  await userEvent.click(screen.getByRole("button", { name: "退出登录" }));
  await screen.findByRole("heading", { level: 1, name: "登录" });
  expect(fetched).not.toHaveBeenCalled();
});

test("离线样例逐一给出守卫状态，断线样例第二次恢复", async () => {
  const read = (name: string | null) => sampleGateway(name).read(signal);
  expect(await read(null)).toBeNull();
  expect(await read("unknown")).toBeNull();
  expect(await read("unverified")).toMatchObject({ emailVerified: false });
  expect(await read("recovery")).toMatchObject({ scope: "RECOVERY" });
  const offline = sampleGateway("offline");
  await expect(offline.read(signal)).rejects.toMatchObject({ code: "UNAVAILABLE" });
  expect(await offline.read(signal)).toMatchObject({ kycStatus: "ACTIVE" });
});

test("离线样例没有任何记录，也不接受任何提交", async () => {
  const { call, now, upload, history } = sampleGateway("active");
  await expect(upload({} as never, {} as never, {} as never, signal)).rejects.toMatchObject({
    code: "UNAVAILABLE",
  });
  await expect(history({} as never, {} as never, signal)).rejects.toMatchObject({
    code: "UNAVAILABLE",
  });
  await expect(call("readRecovery", {})).rejects.toMatchObject({ code: "NOT_FOUND" });
  await expect(call("sendVerification", {})).rejects.toMatchObject({ code: "UNAVAILABLE" });
  expect(Math.abs(now() - Date.now())).toBeLessThan(1000);
});

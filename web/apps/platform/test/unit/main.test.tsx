import { act, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { expect, test, vi } from "vitest";

test("交易入口只读，切换询价时完整替换方向、主体和币种", async () => {
  const fetch = vi.spyOn(globalThis, "fetch");
  const user = userEvent.setup();
  window.history.replaceState({}, "", "/?sample=readonly");
  document.body.innerHTML = '<div id="root"></div>';
  await act(async () => {
    await import("../../src/main");
  });
  expect(await screen.findByRole("heading", { name: "询价工作台" })).toBeVisible();
  expect(screen.getByRole("heading", { name: "澄海资本" })).toBeVisible();
  expect(screen.getByText("7,009.00 USDT")).toBeVisible();
  await user.click(screen.getByRole("button", { name: /南湾资产/ }));
  expect(screen.getByRole("heading", { name: "南湾资产" })).toBeVisible();
  expect(screen.getByText("1,557,800.00 HKD")).toBeVisible();
  expect(screen.queryByText("7,009.00 USDT")).toBeNull();
  expect(screen.getByText("预计应收")).toBeVisible();
  await user.click(screen.getByRole("button", { name: /内部账户/ }));
  expect(screen.getByText("7,168.20 USDT")).toBeVisible();
  expect(screen.queryByText("交收单")).toBeNull();
  expect(fetch).not.toHaveBeenCalled();
});

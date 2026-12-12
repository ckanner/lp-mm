import { act, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { expect, test, vi } from "vitest";

test("运营入口切换两类交收凭据，始终只读", async () => {
  const fetch = vi.spyOn(globalThis, "fetch");
  const user = userEvent.setup();
  document.body.innerHTML = '<div id="root"></div>';
  await act(async () => {
    await import("../../src/main");
  });
  expect(screen.getByRole("heading", { name: "交收复核" })).toBeVisible();
  expect(screen.getByText("24,670.20 HKD")).toBeVisible();
  expect(screen.getByText(/关联订单 O-5816/)).toBeVisible();
  expect(screen.getByText("0.10 BTC")).toBeVisible();
  await user.click(screen.getByRole("button", { name: /河湾资产/ }));
  expect(screen.getByRole("heading", { name: "河湾资产" })).toBeVisible();
  expect(screen.queryByText("24,670.20 HKD")).toBeNull();
  expect(screen.getByText("500,000.00 USD")).toBeVisible();
  expect(screen.getByText(/到账凭据 IN-109/)).toBeVisible();
  expect(screen.queryByText("询价工作台")).toBeNull();
  expect(fetch).not.toHaveBeenCalled();
});

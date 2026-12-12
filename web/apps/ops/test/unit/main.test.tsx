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
test("运营只读入口拦截平台和未授权角色", async () => {
  const { Review } = await import("../../src/main");
  const { render } = await import("@testing-library/react");
  document.body.innerHTML = "";
  const view = render(<Review assignedRole="dealer" />);
  expect(view.container).toHaveTextContent("无权访问内网运营");
  expect(screen.queryByText("远岸投资")).toBeNull();
  view.rerender(<Review assignedRole={null} />);
  expect(screen.queryByRole("button")).toBeNull();
});

import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { expect, test } from "vitest";
import { Desk, mount } from "../../src/Desk";

const records = [
  { id: "A-01", name: "甲", context: "BTC / USDT", status: "买入", value: "0.10 BTC" },
  { id: "B-02", name: "乙", context: "EUR / USD", status: "卖出", value: "1,000 EUR" },
];

test("键盘选择、筛选与空列表不显示旧明细", async () => {
  const user = userEvent.setup();
  render(
    <Desk area="交易平台" title="询价" listTitle="待报价" records={records}>
      {(item) => <p>明细 {item.id}</p>}
    </Desk>,
  );
  expect(screen.getByText("明细 A-01")).toBeVisible();
  await user.tab();
  const input = screen.getByRole("searchbox", { name: "搜索记录" });
  expect(input).toHaveFocus();
  await user.tab();
  await user.tab();
  await user.keyboard("{Enter}");
  expect(screen.getByRole("button", { name: /乙/ })).toHaveAttribute("aria-pressed", "true");
  expect(screen.getByText("明细 B-02")).toBeVisible();
  await user.type(input, "  btC");
  expect(screen.getByText("明细 A-01")).toBeVisible();
  expect(screen.queryByText("明细 B-02")).toBeNull();
  await user.type(input, "z");
  expect(screen.getByText("没有匹配的记录")).toBeVisible();
  expect(screen.queryByText("明细 A-01")).toBeNull();
  await user.click(screen.getByRole("button", { name: "清空搜索" }));
  expect(screen.getByRole("button", { name: /甲/ })).toBeVisible();
  expect(input).toHaveFocus();
  await user.type(input, "b-02");
  expect(screen.getByText("明细 B-02")).toBeVisible();
});
test("入口容器丢失时停止挂载", () => {
  expect(() => mount(<div />)).toThrow("缺少入口容器");
});

import { act, fireEvent, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { expect, test } from "vitest";
import OperationsSample from "../../src/OperationsSample";

const button = (name: string | RegExp) => screen.getByRole("button", { name });
const present = (text: string) => expect(document.body).toHaveTextContent(text);
const fill = (name: string, value: string) =>
  fireEvent.change(screen.getByLabelText(name), { target: { value } });
async function open(writable = true) {
  const user = userEvent.setup();
  render(<OperationsSample writable={writable} />);
  await user.click(button("持仓管理"));
  await user.click(button("资金登记与冲正"));
  return user;
}
test("登记回执丢失期间锁定写入和模块导航，原号查回后可追踪冲正和审计", async () => {
  const user = await open();
  await user.selectOptions(screen.getByLabelText("下次登记响应"), "lost");
  fill("核对流水金额", "24670.20");
  fill("核对证据编号", "EV-882");
  fill("登记原因", "第二笔来款");
  await user.click(button("核对登记"));
  const submit = button("确认登记");
  await act(async () => {
    submit.click();
    submit.click();
  });
  present("结果待核实");
  expect(button("确认登记")).toBeDisabled();
  expect(button("对账差异")).toBeDisabled();
  expect(button("敞口")).toBeDisabled();
  await user.click(button("查询原操作"));
  present("J-CASH-83");
  present("待认领来款");
  expect(screen.getByLabelText("下次登记响应")).toHaveValue("normal");
  fill("核对证据编号", "COR-882");
  fill("冲正原因", "银行退回证明");
  await user.click(button("核对冲正"));
  await user.click(button("确认冲正"));
  const original = screen.getByRole("region", { name: "原始凭证" }),
    reversed = screen.getByRole("region", { name: "冲正凭证" });
  expect(original).toHaveTextContent("J-CASH-83");
  expect(original).toHaveTextContent("第二笔来款");
  expect(reversed).toHaveTextContent("引用原凭证 J-CASH-83");
  expect(reversed).toHaveTextContent("J-CASH-84");
  expect(screen.queryByText("核对冲正")).toBeNull();
  expect(
    within(screen.getByRole("region", { name: "变更审计" })).getAllByText(/运营员 08/),
  ).toHaveLength(2);
  await user.click(button("订单穿透"));
  const search = screen.getByRole("searchbox", { name: /订单、交易腿/ });
  fireEvent.change(search, { target: { value: "J-CASH-84" } });
  await user.click(button("查询链路"));
  present("客户订单 O-5816");
  present("COR-882");
});
test("差异核查仅追加跟进意见，换凭证、不附同一外部证据不通过", async () => {
  const user = await open();
  await user.click(button("对账差异"));
  present("RECON-03");
  present("-2.80 USDT");
  present("资金复核组");
  await user.click(screen.getByText(/逐币借贷复核/));
  present("14.00 USDT");
  present("2.80 USDT");
  present("11.20 USDT");
  fill("核对证据编号", "EV-FEE-418");
  fill("跟进原因", "核对实际账单");
  await user.click(button("核对跟进"));
  await user.click(button("确认跟进"));
  present("等待独立复验");
  present("-2.80 USDT");
  present("核对实际账单");
  await user.click(button(/RECON-02/));
  expect(screen.getByLabelText("核对证据编号")).toHaveValue("");
  await user.click(button("资金登记与冲正"));
  await user.click(button(/IN-901/));
  present("待认领来款");
  await user.click(button(/OUT-883/));
  present("已付");
  await user.selectOptions(screen.getByLabelText("下次登记响应"), "denied");
  fill("核对流水金额", "0.10");
  fill("核对证据编号", "EV-883");
  fill("登记原因", "外部交付已发生");
  await user.click(button("核对登记"));
  await user.click(button("确认登记"));
  present("操作未获授权");
  expect(screen.queryByText("核对登记")).toBeNull();
  await user.click(button("各项配置"));
  expect(screen.queryByText("编辑配置")).toBeNull();
});
test("内部只读仅能查询，不出现登记、冲正或跟进", async () => {
  const user = await open(false);
  expect(screen.queryByText("核对登记")).toBeNull();
  await user.click(button(/IN-881/));
  present("J-8303");
  expect(screen.queryByText("核对冲正")).toBeNull();
  await user.click(button("对账差异"));
  expect(screen.queryByText("核对跟进")).toBeNull();
});

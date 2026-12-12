import { act, fireEvent, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { expect, test } from "vitest";
import OperationsSample from "../../src/OperationsSample";

const button = (name: string | RegExp) => screen.getByRole("button", { name });
const present = (text: string) => expect(document.body).toHaveTextContent(text);
const fill = (name: string | RegExp, value: string) =>
  fireEvent.change(screen.getByLabelText(name), { target: { value } });
function open(writable = true) {
  render(<OperationsSample writable={writable} />);
  const user = userEvent.setup();
  async function register(id: string, amount: string, proof: string) {
    await user.click(button(`查看流水 ${id}`));
    fill("核对流水金额", amount);
    fill("核对证据编号", proof);
    fill("登记原因", "核对已发生的流水");
    await user.click(button("核对登记"));
    await user.click(button("确认登记"));
    await user.click(button("对手方管理"));
  }
  async function prepare(id: string, amount: string) {
    await user.click(button(`分配 ${id}`));
    fill(/本次分配金额/, amount);
    fill("分配原因", "按原始凭证分配");
    await user.click(button("核对分配"));
  }
  return { user, register, prepare };
}
test("登记与分配分开，查回原操作后补交付，冲正恢复受限状态", async () => {
  const { user, register, prepare } = open();
  present("部分已收");
  expect(screen.queryByText("分配 IN-882")).toBeNull();
  await register("IN-882", "24670.20", "EV-882");
  await user.click(button("分配 IN-882"));
  fill(/本次分配金额/, "24670.21");
  fill("分配原因", "核实");
  expect(button("核对分配")).toBeDisabled();
  present("金额或精度超出范围");
  await user.click(button("取消分配"));
  await user.selectOptions(screen.getByLabelText("下次分配响应"), "lost");
  await prepare("IN-882", "24670.20");
  const submit = button("确认分配");
  await act(async () => {
    submit.click();
    submit.click();
  });
  present("结果待核实");
  expect(submit).toBeDisabled();
  expect(button("编辑配置")).toBeDisabled();
  expect(button("持仓管理")).toBeDisabled();
  expect(button("查看流水 OUT-883")).toBeDisabled();
  await user.click(button("查询原操作"));
  present("待交付");
  present("保留整笔原占用");
  present("分配已记录");
  present("履约分配 · IN-882");
  await register("OUT-883", "0.10", "EV-883");
  await prepare("OUT-883", "0.10");
  await user.click(button("确认分配"));
  present("已结清");
  present("仅释放本单原占用一次");
  expect(screen.queryByText("分配 OUT-883")).toBeNull();
  await user.click(button("查看流水 IN-882"));
  fill("核对证据编号", "COR-882");
  fill("冲正原因", "银行退回");
  await user.click(button("核对冲正"));
  await user.click(button("确认冲正"));
  await user.click(button("对手方管理"));
  present("冲回待核查");
  present("冻结新增");
  present("24,670.20 HKD");
  present("0.00000000 BTC");
  present("J-CASH-85");
});
test("同一履约版本竞争不得重放，撤权后停止配置与分配", async () => {
  const { user, register, prepare } = open();
  await register("IN-882", "24670.20", "EV-882");
  for (const mode of ["conflict", "denied"]) {
    await user.selectOptions(screen.getByLabelText("下次分配响应"), mode);
    await prepare("IN-882", "200");
    await user.click(button("确认分配"));
    present(mode === "conflict" ? "履约版本已变化" : "授权已失效");
  }
  expect(screen.queryByText("编辑配置")).toBeNull();
  expect(screen.queryByText("分配 IN-882")).toBeNull();
});
test("预存评级、冻结与抵付仅改变能力，不虚增现金", async () => {
  const { user } = open();
  await user.click(button(/河湾资产/));
  const scenario = screen.getByLabelText("预存样例");
  present("2,000,000.00");
  present("1,200,000.00");
  present("尚有新增空间");
  for (const [mode, text] of [
    ["lower", "700,000.00"],
    ["missing", "评级缺失"],
    ["withdrawal", "达到硬上限"],
    ["offset", "1,600,000.00"],
  ] as const) {
    await user.selectOptions(scenario, mode);
    present(text);
    present("500,000.00 USD");
  }
  await user.click(button(/远岸投资/));
  present("履约单 S-5816");
});
test("内部只读可检索收付凭证，不可分配或改变预存", async () => {
  const { user } = open(false);
  expect(screen.queryByLabelText("下次分配响应")).toBeNull();
  await user.click(button("查看流水 IN-881"));
  present("J-8303");
  expect(screen.queryByText("核对冲正")).toBeNull();
  await user.click(button("对手方管理"));
  await user.click(button(/河湾资产/));
  present("合格本金");
  expect(screen.queryByLabelText("预存样例")).toBeNull();
});

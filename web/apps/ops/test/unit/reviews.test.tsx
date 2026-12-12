import { act, fireEvent, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { expect, test } from "vitest";
import OperationsSample from "../../src/OperationsSample";

const button = (name: string) => screen.getByRole("button", { name });
const field = (name: string, value: string) =>
  fireEvent.change(screen.getByLabelText(name), { target: { value } });
const present = (text: string) => expect(document.body).toHaveTextContent(text);
async function open(writable = true) {
  const user = userEvent.setup();
  render(<OperationsSample writable={writable} />);
  await user.click(button("持仓管理"));
  await user.click(button("外单核查"));
  return user;
}
function evidence(id: string) {
  field("已验证凭据编号", id);
  field("核查原因", "核对场所返回成交与累计");
}
test("查空与凭据校验，核对后须显式提交，查回原号后终态禁止重写", async () => {
  const user = await open();
  const scenario = screen.getByLabelText(/本地回报场景/);
  await user.selectOptions(scenario, "empty");
  await user.click(button("查询场所原单"));
  present("原单暂未查到，继续保留占用");
  present("0.06");
  await user.click(button("查询场所原单"));
  present("13:09:00");
  expect(button("核对凭据")).toBeDisabled();
  evidence("FORGED");
  present("未找到该外单的已验证凭据");
  expect(button("核对凭据")).toBeDisabled();
  evidence("V-419");
  field("核查原因", "  ");
  expect(button("核对凭据")).toBeDisabled();
  evidence("V-419");
  await user.click(button("核对凭据"));
  await user.click(button("返回修改"));
  await user.selectOptions(scenario, "lost");
  await user.click(button("核对凭据"));
  const submit = button("确认提交凭据");
  await act(async () => {
    submit.click();
    submit.click();
  });
  present("结果待核实");
  expect(button("订单穿透")).toBeDisabled();
  expect(button("查询场所原单")).toBeDisabled();
  expect(submit).toBeDisabled();
  await user.click(button("查询原操作"));
  present("全部成交");
  present("凭据已记录");
  present("成交 E-419");
  present("外单核查 · V-419");
  expect(screen.queryByLabelText("已验证凭据编号")).toBeNull();
});
test("过期人工撤余结论不能覆盖先到的成交", async () => {
  const user = await open();
  await user.selectOptions(screen.getByLabelText(/本地回报场景/), "fill-first");
  evidence("V-CANCEL");
  await user.click(button("核对凭据"));
  present("已撤余量 · 最终累计 0.04 BTC");
  await user.click(button("确认提交凭据"));
  present("已取回最新版本");
  present("全部成交");
  present("版本 4");
  expect(screen.queryByLabelText("核查原因")).toBeNull();
});
test("撤单缺明细继续保留占用，证据冲突不写，同键不重复", async () => {
  const user = await open();
  for (const [id, message] of [
    ["V-418", "未重复入账"],
    ["V-MISMATCH", "未写入"],
    ["V-GAP", "仍缺逐笔明细"],
    ["V-PART", "已释放 0.04 BTC"],
  ] as const) {
    evidence(id);
    await user.click(button("核对凭据"));
    await user.click(button("确认提交凭据"));
    present(message);
  }
  present("余量已撤");
});
test("操作时撤权立即清除复核表单", async () => {
  const user = await open();
  await user.selectOptions(screen.getByLabelText(/本地回报场景/), "denied");
  evidence("V-419");
  await user.click(button("核对凭据"));
  await user.click(button("确认提交凭据"));
  present("核查权限已失效");
  present("内部只读");
  expect(screen.queryByLabelText("核查原因")).toBeNull();
});
test("只读可以查原单，不能写凭据或切换回报场景", async () => {
  const user = await open(false);
  expect(screen.queryByLabelText(/本地回报场景/)).toBeNull();
  expect(screen.queryByLabelText("核查原因")).toBeNull();
  await user.click(button("查询场所原单"));
  present("已按原单更新最近查证时间");
});

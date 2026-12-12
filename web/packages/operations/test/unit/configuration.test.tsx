import { act, fireEvent, render, renderHook, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { expect, test, vi } from "vitest";
import { Console } from "../../src/Console";
import {
  type Catalogue,
  type ConfigGateway,
  display,
  type Identity,
  type Reply,
  type Resource,
  validate,
  validReason,
} from "../../src/configuration";
import { Progress, useOperation } from "../../src/useOperation";

const principal: Identity = {
  principal: "测试运营员",
  authorizationVersion: "1",
  role: "operator",
  write: ["CP-01", "CP-02"],
};
const cap: Resource = {
  id: "CP-01",
  name: "测试机构",
  section: "parties",
  field: "授信上限",
  version: "1",
  value: "10000.00",
  unit: "USD",
  rules: { kind: "number", scale: 2, min: "0.01", max: "200000.00" },
  note: "测试",
  facts: [["结算模式", "授信后结算"]],
};
const kind: Resource = {
  ...cap,
  id: "CP-02",
  name: "示例客户",
  field: "交易状态",
  value: "on",
  unit: "",
  rules: {
    kind: "choice",
    options: [
      { value: "on", title: "开启" },
      { value: "off", title: "暂停" },
    ],
  },
};
const catalogue: Catalogue = {
  revision: "1",
  asOf: "2026-12-12T12:00:00.000Z",
  items: [cap, kind, { ...cap, id: "L", section: "settings" }],
  audit: [],
};
const button = (name: string | RegExp) => screen.getByRole("button", { name });
const present = (text: string) => expect(document.body).toHaveTextContent(text);
function service() {
  const save = vi.fn<ConfigGateway["save"]>().mockImplementation(async (input) => ({
    operationId: input.operationId,
    result: { status: "invalid" },
  }));
  const lookup = vi.fn<ConfigGateway["lookup"]>();
  return { save, lookup };
}
function deferred<T>() {
  let resolve!: (value: T) => void;
  const promise = new Promise<T>((done) => {
    resolve = done;
  });
  return { promise, resolve };
}
test("金额与选项先做精度和许可范围校验，不把相同值当成变更", () => {
  expect(display(cap)).toBe("10,000.00 USD");
  expect(display(kind)).toBe("开启");
  expect(display(kind, "bad")).toBe("未知选项");
  expect(validate({ ...kind, disabled: "未确认" }, "off")).toBe("未确认");
  expect(validate({ ...cap, rules: { kind: "fixed" } }, "123")).toContain("核查");
  expect(validate(kind, "bad")).toContain("允许范围");
  expect(validate(kind, "on")).toContain("当前值");
  expect(validate(kind, "off")).toBeUndefined();
  expect(validate(cap, "10000")).toContain("当前值");
  for (const value of ["", "-1", "1.999", "1e2", "0", "200000.01", "0001"])
    expect(validate(cap, value)).toBeTruthy();
  expect(validate(cap, "200000.00")).toBeUndefined();
  for (const [min, max] of [
    ["x", "1"],
    ["0", "x"],
  ] as const)
    expect(
      validate({ ...cap, rules: { kind: "number", scale: 2, min, max } }, "0.50"),
    ).toBeTruthy();
  expect(validReason("   ")).toBe(false);
  expect(validReason("x".repeat(120))).toBe(true);
  expect(validReason("x".repeat(121))).toBe(false);
});
test("角色与动作同时校验。换授权版本销毁草稿，外部主体完全拒绝访问", async () => {
  const gateway = service();
  const view = render(<Console identity={principal} catalogue={catalogue} gateway={gateway} />);
  const user = userEvent.setup();
  await user.click(button("编辑配置"));
  await user.type(screen.getByLabelText("变更原因"), "不应保留");
  view.rerender(
    <Console
      identity={{ ...principal, authorizationVersion: "2" }}
      catalogue={catalogue}
      gateway={gateway}
    />,
  );
  expect(screen.queryByDisplayValue("不应保留")).toBeNull();
  await user.click(button("各项配置"));
  expect(screen.queryByText("编辑配置")).toBeNull();
  await user.click(button("敞口"));
  present("暂无授权的核查对象");
  view.rerender(
    <Console
      identity={{ ...principal, role: "ops-reader" }}
      catalogue={catalogue}
      gateway={gateway}
    />,
  );
  expect(screen.queryByText("编辑配置")).toBeNull();
  view.rerender(
    <Console
      identity={{ ...principal, role: "customer" }}
      catalogue={catalogue}
      gateway={gateway}
    />,
  );
  present("无权访问内网运营");
  expect(screen.queryByText("测试机构")).toBeNull();
  expect(gateway.save).not.toHaveBeenCalled();
});
test("提交前复核可返回和取消。服务端拒绝后保留原值，禁止隐式再次提交", async () => {
  const gateway = service(),
    user = userEvent.setup();
  render(<Console identity={principal} catalogue={catalogue} gateway={gateway} />);
  await user.click(button("编辑配置"));
  await user.click(button("取消编辑"));
  await user.click(button(/示例客户/));
  await user.click(button("编辑配置"));
  await user.selectOptions(screen.getByLabelText("交易状态"), "off");
  expect(button("核对变更")).toBeDisabled();
  await user.type(screen.getByLabelText("变更原因"), "  收款待确认  ");
  await user.click(button("核对变更"));
  await user.click(button("返回修改"));
  expect(screen.getByLabelText("交易状态")).toHaveValue("off");
  await user.click(button("核对变更"));
  const confirm = button("确认保存");
  await act(async () => {
    confirm.click();
    confirm.click();
  });
  expect(gateway.save).toHaveBeenCalledTimes(1);
  expect(gateway.save.mock.calls[0]?.[0]).toMatchObject({
    reason: "收款待确认",
    resourceId: "CP-02",
    expectedVersion: "1",
    value: "off",
  });
  present("服务端未接受此次变更");
  expect(within(screen.getByRole("region", { name: "当前记录" })).getByText("开启")).toBeVisible();
});
test("未知只按原操作号查，不一致、空值和重复查询都不能覆盖已知状态", async () => {
  const gateway = service(),
    user = userEvent.setup();
  gateway.save.mockRejectedValue(Error("offline"));
  render(<Console identity={principal} catalogue={catalogue} gateway={gateway} />);
  await user.click(button("编辑配置"));
  const field = screen.getByLabelText("授信上限（USD）");
  fireEvent.change(field, { target: { value: "100.00" } });
  await user.type(screen.getByLabelText("变更原因"), "测试");
  await user.click(button("核对变更"));
  await user.click(button("确认保存"));
  present("结果待核实");
  expect(button("各项配置")).toBeDisabled();
  expect(button("确认保存")).toBeDisabled();
  const id = gateway.save.mock.calls[0]?.[0].operationId;
  if (!id) throw Error("无操作号");
  const read = deferred<Reply>();
  gateway.lookup.mockReturnValueOnce(read.promise);
  const retry = button("查询原操作");
  act(() => {
    retry.click();
    retry.click();
  });
  present("正在核对原操作");
  expect(gateway.lookup).toHaveBeenCalledTimes(1);
  expect(gateway.lookup).toHaveBeenCalledWith(id);
  await act(async () =>
    read.resolve({ operationId: "other", result: { status: "saved", current: catalogue } }),
  );
  await user.click(button("查询原操作"));
  present("结果待核实");
  gateway.lookup.mockResolvedValue({ operationId: id, result: { status: "denied" } });
  await user.click(button("查询原操作"));
  present("权限已被撤销");
  expect(screen.queryByText("编辑配置")).toBeNull();
  expect(gateway.save).toHaveBeenCalledTimes(1);
});
test("在途时离开页面，迟到写回不更新新主体，两次读取只派发一次", async () => {
  const read = vi.fn<ConfigGateway["lookup"]>(),
    done = vi.fn();
  const { result, unmount } = renderHook(() => useOperation(read, done));
  const pending = deferred<Reply>();
  const write = vi.fn(() => pending.promise);
  act(() => {
    result.current.recover();
    result.current.submit(write);
    result.current.submit(write);
    result.current.recover();
  });
  expect(read).not.toHaveBeenCalled();
  expect(write).toHaveBeenCalledTimes(1);
  const id = result.current.id;
  if (!id) throw Error("无操作号");
  render(<Progress operation={result.current} />);
  present("正在提交");
  unmount();
  await act(async () => pending.resolve({ operationId: id, result: { status: "invalid" } }));
  expect(done).not.toHaveBeenCalled();
});
test("服务端旧版响应不能覆盖最新目录", async () => {
  const gateway = service(),
    user = userEvent.setup();
  gateway.save.mockImplementation(async ({ operationId }) => ({
    operationId,
    result: { status: "saved", current: { ...catalogue, items: [], revision: "0" } },
  }));
  render(<Console identity={principal} catalogue={catalogue} gateway={gateway} />);
  await user.click(button("编辑配置"));
  fireEvent.change(screen.getByLabelText("授信上限（USD）"), { target: { value: "125.00" } });
  await user.type(screen.getByLabelText("变更原因"), "复核");
  await user.click(button("核对变更"));
  await user.click(button("确认保存"));
  present("回传的版本较旧");
  present("10,000.00 USD");
});

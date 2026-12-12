import type { Amendment, Identity } from "@lpmm/operations/configuration";
import { act, fireEvent, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, test, vi } from "vitest";
import { localOperations } from "../../src/localOperations";
import OperationsSample from "../../src/OperationsSample";

afterEach(() => window.history.replaceState(null, "", "/"));
const button = (name: string | RegExp) => screen.getByRole("button", { name });
const present = (text: string) => expect(document.body).toHaveTextContent(text);
const principal: Identity = {
  principal: "运营员 08",
  authorizationVersion: "1",
  role: "operator",
  write: ["CP-011", "PAIR-03", "ROLE-21", "ALERT-01"],
};
const command: Amendment = {
  resourceId: "CP-011",
  expectedVersion: "18",
  operationId: "U-1",
  value: "3000000.00",
  reason: "调整授信",
};
const control = () => localOperations(principal, vi.fn());
test("模拟服务按角色和资源清单分别拦截写入。新资产缺关键参数，拒绝直接打开", async () => {
  for (const role of ["ops-reader", "customer", null] as const) {
    const { gateway, snapshot } = localOperations({ ...principal, role }, vi.fn());
    await expect(gateway.save(command)).resolves.toMatchObject({ result: { status: "denied" } });
    expect(snapshot().revision).toBe("32");
  }
  const { gateway, snapshot } = control();
  for (const resourceId of ["NOT-FOUND", "CP-012"])
    await expect(gateway.save({ ...command, resourceId })).resolves.toMatchObject({
      result: { status: "denied" },
    });
  for (const patch of [
    { operationId: "" },
    { value: "1e2" },
    { reason: "  " },
    { expectedVersion: "1", resourceId: "PAIR-03", value: "OPEN" },
  ]) {
    await expect(gateway.save({ ...command, ...patch })).resolves.toMatchObject({
      result: { status: "invalid" },
    });
  }
  expect(snapshot().revision).toBe("32");
});
test("两人写同版本只有一条审计，同号异参拒绝，丢失回执按原号查，不再新增", async () => {
  const { gateway, snapshot, scenario } = control();
  const start = snapshot();
  expect(await gateway.lookup("missing")).toBeUndefined();
  const [one, two] = await Promise.all([
    gateway.save(command),
    gateway.save({ ...command, operationId: "U-2", value: "3100000.00" }),
  ]);
  expect(one.result.status).toBe("saved");
  expect(two.result.status).toBe("conflict");
  const replay = await gateway.save({
    value: command.value,
    operationId: "U-1",
    expectedVersion: "18",
    reason: command.reason,
    resourceId: "CP-011",
  });
  expect(replay).toEqual(one);
  for (const patch of [
    { resourceId: "ROLE-21" },
    { reason: "改动" },
    { value: "1" },
    { expectedVersion: "19" },
  ]) {
    await expect(gateway.save({ ...command, ...patch })).resolves.toMatchObject({
      result: { status: "invalid" },
    });
  }
  expect(snapshot().audit.length).toBe(start.audit.length + 1);
  expect(snapshot().audit[0]).toMatchObject({
    actor: principal.principal,
    reason: command.reason,
    oldValue: "2,500,000.00 USD",
    newValue: "3,000,000.00 USD",
    version: "19",
  });
  expect(start.items[0]?.value).toBe("2500000.00");
  scenario("lost");
  await expect(
    gateway.save({ ...command, operationId: "U-3", expectedVersion: "19", value: "2400000" }),
  ).rejects.toThrow("回执中断");
  await expect(gateway.lookup("U-3")).resolves.toMatchObject({ result: { status: "saved" } });
  expect(snapshot().revision).toBe("34");
  scenario("revoked");
  await expect(gateway.save(command)).resolves.toMatchObject({ result: { status: "denied" } });
  await expect(gateway.lookup("U-3")).resolves.toMatchObject({ result: { status: "denied" } });
});
test("外部先行更新返回当前版本，不会自动合并金额、整数阈值与角色", async () => {
  const { gateway, snapshot, scenario } = control();
  for (const patch of [
    {},
    { expectedVersion: "19" },
    { resourceId: "ALERT-01", expectedVersion: "7", value: "90" },
    { resourceId: "ALERT-01", expectedVersion: "8", value: "90" },
    { resourceId: "ROLE-21", expectedVersion: "3", value: "OPERATOR" },
  ]) {
    scenario("concurrent");
    await expect(gateway.save({ ...command, ...patch })).resolves.toMatchObject({
      result: { status: "conflict" },
    });
    expect(snapshot().audit[0]?.actor).toBe("运营员 02");
  }
  expect(snapshot().revision).toBe("37");
});
test("展示差异与操作原因，版本冲突后手动重新进入，审计跨模块按原操作号检索", async () => {
  const user = userEvent.setup();
  render(<OperationsSample writable />);
  const next = screen.getByLabelText("下次保存结果");
  await user.selectOptions(next, "concurrent");
  async function submit(value: string) {
    await user.click(button("编辑配置"));
    fireEvent.change(screen.getByLabelText("机构授信上限（USD）"), { target: { value } });
    await user.type(screen.getByLabelText("变更原因"), "授信复审");
    await user.click(button("核对变更"));
    const preview = screen.getByRole("region", { name: "核对变更" });
    expect(preview).toHaveTextContent("变更前");
    expect(preview).toHaveTextContent("变更后");
    expect(preview).toHaveTextContent("运营员 08");
    expect(preview).toHaveTextContent("授信复审");
    await user.click(button("确认保存"));
  }
  await submit("2300000.00");
  present("版本冲突");
  present("2,200,000.00 USD");
  present("运营员 02");
  expect(next).toHaveValue("normal");
  await user.selectOptions(next, "lost");
  await submit("2000000.00");
  present("结果待核实");
  expect(button("持仓管理")).toBeDisabled();
  await user.click(button("查询原操作"));
  present("已生效");
  present("2,000,000.00 USD");
  const op = screen
    .getByText(/已生效。操作号/)
    .textContent?.split(" ")
    .at(-1);
  if (!op) throw Error("缺少已提交操作号");
  await user.click(button("价格梯"));
  present("加权成本");
  present("机构大额交易委托");
  expect(screen.queryByText("编辑配置")).toBeNull();
  const audit = screen.getByRole("region", { name: "变更审计" });
  fireEvent.change(within(audit).getByRole("searchbox"), { target: { value: op } });
  await user.click(within(audit).getByText(op));
  expect(audit).toHaveTextContent("授信复审");
  expect(audit).toHaveTextContent("2,200,000.00 USD");
  expect(audit).toHaveTextContent("2,000,000.00 USD");
  await user.click(button("币对管理"));
  await user.click(button(/RLUSD/));
  expect(button("编辑配置")).toBeDisabled();
  present("缺少独立价格源");
});
test("只读样例可核查六模块，既无操作项也无模拟写入。非法样例拒绝展示", async () => {
  document.body.innerHTML = '<div id="root"></div>';
  window.history.replaceState(null, "", "/?sample=wrong");
  const main = await act(async () => import("../../src/main"));
  present("无权访问内网运营");
  document.body.innerHTML = "";
  window.history.replaceState(null, "", "/?sample=reader");
  const fetch = vi.spyOn(globalThis, "fetch");
  render(<main.ReviewHost />);
  await screen.findByRole("heading", { name: "对手方管理" });
  const user = userEvent.setup();
  const nav = screen.getByRole("navigation", { name: "运营六模块" });
  expect(within(nav).getAllByRole("button")).toHaveLength(6);
  for (const name of ["对手方管理", "各项配置", "价格梯", "敞口", "币对管理", "持仓管理"]) {
    await user.click(button(name));
    expect(screen.getByRole("heading", { name })).toBeVisible();
    expect(screen.queryByText("编辑配置")).toBeNull();
    expect(screen.queryByText("下次保存结果")).toBeNull();
  }
  expect(fetch).not.toHaveBeenCalled();
});

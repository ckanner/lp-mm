import * as wire from "@lpmm/contracts/operations";
import { fireEvent, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, test } from "vitest";
import sample from "../../../../test/fixtures/operations.json";
import {
  active,
  configuration,
  issuer,
  near,
  partyUsers,
  policyGrants,
  rating,
  template,
  venue,
} from "../../../../test/opsPolicy";
import { receipt } from "../../../../test/opsReceipts";
import { changed, checkPage } from "../../src/live/Catalogue";
import { checkUsers } from "../../src/live/Customers";
import { menu } from "../../src/live/navigation";
import Operations from "../../src/live/Operations";
import { managed, transactions } from "../../src/live/transactions";
import { operator, policyContext, reply, supervisor } from "../operator";

afterEach(() => sessionStorage.clear());
test("用户列表、外单核查与原号回执均须服务端提供严格的读取时点", () => {
  for (const asOf of [undefined, null, "", "2026-02-29T13:00:00.000Z", "2026-12-12T13:00:00Z"]) {
    expect(() => wire.users({ ...sample.users, asOf })).toThrow();
    expect(() => wire.reviewCase({ ...sample.reviewCase, asOf })).toThrow();
    expect(() =>
      wire.reviewed({ ...sample.reviewed, current: { ...sample.reviewed.current, asOf } }),
    ).toThrow();
  }
  expect(wire.users(sample.users).asOf).toBe(sample.users.asOf);
  expect(wire.reviewCase(sample.reviewCase).asOf).toBe(sample.reviewCase.asOf);
  expect(wire.reviewed(sample.reviewed).current.asOf).toBe(sample.reviewed.current.asOf);
});
const button = (name: string | RegExp) => screen.getByRole("button", { name });
const field = (label: string, value: string) =>
  fireEvent.change(screen.getByLabelText(label), { target: { value } });
const grants = ["USER_ADMIN"];
const { operationId, ...input } = wire.userChange(sample.userChange);
const command = { kind: "user", input } as const;
test("用户管理只向有 USER_ADMIN 的运营员开放，内部、自身、未授权机构和冒充身份写入均拒绝", () => {
  for (const profile of [
    { role: "ops-reader" as const, grants },
    { grants: [] },
    { grants, accounts: [] },
    { grants, accounts: [{ id: "CP-011", internal: true, name: "自营" }] },
  ]) {
    const client = operator(profile);
    expect(menu(client)).toHaveLength(0);
    expect(managed(client)).toHaveLength(0);
    expect(() => transactions(client).submit(command)).toThrow("缺少操作授权");
    expect(client.request).not.toHaveBeenCalled();
  }
  const client = operator({ grants, accounts: issuer });
  expect(managed(client).map((row) => row.id)).toEqual(["CP-011", "CP-022"]);
  for (const patch of [
    { party: "INTERNAL" },
    { party: "UNASSIGNED" },
    { principal: "OP-1" },
    { role: "operator" as never },
    { password: "x" },
    { otp: "000000" },
  ])
    expect(() =>
      transactions(client).submit({ kind: "user", input: { ...input, ...patch } }),
    ).toThrow();
  expect(sessionStorage.length).toBe(0);
  expect(client.request).not.toHaveBeenCalled();
  const resource = operator({ grants: ["CONFIG_READ", "RISK_READ", "OPS_ALL_PARTIES"] });
  expect(menu(resource).some((row) => row.section === "positions")).toBe(false);
  expect(
    menu(operator()).some((row) => row.section === "positions" && row.tool === "catalogue"),
  ).toBe(true);
});
test("客户读写字段强制机构、角色、布尔和版本，拒绝密钥字段或重复主体", () => {
  const current = sample.users.items[0];
  for (const patch of [{ party: "other" }, { principal: "OP-1" }])
    expect(() =>
      checkUsers(
        wire.users({ ...sample.users, items: [{ ...current, ...patch }] }),
        "CP-011",
        "OP-1",
      ),
    ).toThrow();
  expect(() =>
    checkUsers(wire.users({ ...sample.users, items: [current, current] }), "CP-011", "OP-1"),
  ).toThrow();
  for (const patch of [
    { role: "operator" },
    { otp: "123456" },
    { locked: "true" },
    { enabled: 0 },
    { version: "0" },
    { principal: "" },
  ])
    expect(() => wire.users({ ...sample.users, items: [{ ...current, ...patch }] })).toThrow();
  for (const key of ["enabled", "unlock"]) {
    const row = { ...sample.userChange };
    Reflect.deleteProperty(row, key);
    expect(() => wire.userChange(row)).toThrow();
  }
  for (const resourceId of [
    "CONFIG_READ",
    "USER_ADMIN",
    "CREDIT_LIMIT-abcdef",
    "VENUE_ENABLED-abcdefghijklmnopqrstuvwx",
  ])
    expect(() => wire.change({ ...sample.change, resourceId })).toThrow();
  expect(operationId).toBe(sample.userChanged.operationId);
});
test("用户回执核对原主体、作用对象、动作、版本和原操作号，误返锁定待查", async () => {
  for (const patch of [
    { resourceId: "P2" },
    { resourceId: "OP-1" },
    { kind: "CONFIGURE" },
    { section: "parties" },
    { version: "7" },
  ]) {
    const client = operator({ grants });
    client.request.mockImplementationOnce(async (_, params) => {
      const op = JSON.parse(params?.body ?? "{}").operationId;
      return reply({
        ...sample.userChanged,
        operationId: op,
        audit: { ...sample.userChanged.audit, ...patch, operationId: op },
      });
    });
    const gateway = transactions(client),
      result = await gateway.submit(command);
    expect(result.kind).toBe("unknown");
    expect(gateway.current()?.operationId).toBe(result.pointer.operationId);
    sessionStorage.clear();
  }
});
test("客户开通需变更角色和状态后确认，不展示初始密码或动态口令字段，按原号查审计", async () => {
  const client = operator({ grants, accounts: issuer }),
    user = userEvent.setup();
  let id = "";
  client.request
    .mockResolvedValueOnce(reply(sample.users))
    .mockImplementationOnce(async (_, params) => {
      id = JSON.parse(params?.body ?? "{}").operationId;
      return reply(receipt("user", id));
    })
    .mockResolvedValueOnce(reply(active))
    .mockImplementationOnce(async () => reply({ ...sample.userChanged.audit, operationId: id }));
  render(<Operations access={client} />);
  await screen.findByLabelText("客户角色");
  expect(screen.getByText(/客户用户快照/)).toHaveTextContent("2026-12-12 13:00:00.000 UTC");
  expect(screen.getByLabelText("客户机构").querySelectorAll("option")).toHaveLength(2);
  expect(client.request.mock.calls[0]?.[1]?.query?.toString()).toBe("party=CP-011&limit=50");
  expect(screen.queryByLabelText(/密码|动态口令/)).toBeNull();
  expect(screen.queryByLabelText("解除登录锁定")).toBeNull();
  field("操作原因", input.reason);
  expect(button("复核用户变更")).toBeDisabled();
  await user.selectOptions(screen.getByLabelText("客户角色"), "customer");
  await user.selectOptions(screen.getByLabelText("使用状态"), "enabled");
  await user.click(button("复核用户变更"));
  expect(screen.getByText("客户只读 → 客户交易")).toBeVisible();
  expect(screen.getByText("已停用 → 已开通")).toBeVisible();
  expect(client.request).toHaveBeenCalledTimes(1);
  await user.click(button("确认用户变更"));
  expect(await screen.findByLabelText("客户角色")).toHaveValue("customer");
  expect(screen.getByLabelText("使用状态")).toHaveValue("enabled");
  expect(JSON.parse(client.request.mock.calls[1]?.[1]?.body ?? "{}")).toEqual({
    ...input,
    operationId: id,
  });
  field("操作号", id);
  await user.click(button("查询操作号"));
  await user.click(await screen.findByText(/操作记录/));
  expect(screen.getByText(input.reason)).toBeVisible();
  expect(client.request.mock.calls.at(-1)?.[1]?.query?.get("operationId")).toBe(id);
  client.request.mockResolvedValueOnce(reply(partyUsers));
  field("客户机构", "CP-022");
  await screen.findByLabelText("解除登录锁定");
  expect(screen.getByLabelText("操作号")).toHaveValue("");
  expect(screen.queryByText(/操作记录|已核实操作回执/)).toBeNull();
  expect(screen.queryByText("client-01")).toBeNull();
});
test("切机构清空待确认，解锁不改原角色，版本冲突回到该机构重读，不自动补发", async () => {
  const client = operator({ grants, accounts: issuer }),
    user = userEvent.setup();
  client.request
    .mockResolvedValueOnce(reply(sample.users))
    .mockResolvedValueOnce(reply(partyUsers))
    .mockResolvedValueOnce(reply(sample.issue, 409))
    .mockResolvedValueOnce(reply(partyUsers))
    .mockResolvedValueOnce(reply({ ...sample.users, items: [] }));
  render(<Operations access={client} />);
  await screen.findByLabelText("客户角色");
  field("使用状态", "enabled");
  field("操作原因", "启用用户");
  await user.click(button("复核用户变更"));
  field("客户机构", "CP-022");
  await screen.findByLabelText("解除登录锁定");
  expect(screen.getByLabelText("操作原因")).toHaveValue("");
  expect(screen.queryByRole("button", { name: "确认用户变更" })).toBeNull();
  expect(screen.queryByText("client-01")).toBeNull();
  field("操作原因", "验明身份");
  await user.click(screen.getByLabelText("解除登录锁定"));
  await user.click(button("复核用户变更"));
  expect(screen.getByText("解除锁定")).toBeVisible();
  await user.click(button("确认用户变更"));
  expect(await screen.findByText(/版本已变化/)).toBeVisible();
  expect(await screen.findByLabelText("解除登录锁定")).not.toBeChecked();
  expect(screen.getByLabelText("客户机构")).toHaveValue("CP-022");
  expect(JSON.parse(client.request.mock.calls[2]?.[1]?.body ?? "{}")).toEqual({
    operationId: expect.any(String),
    party: "CP-022",
    principal: "client-02",
    expectedVersion: "8",
    role: "customer",
    enabled: true,
    unlock: true,
    reason: "验明身份",
  });
  expect(client.request.mock.calls[3]?.[1]?.query?.get("party")).toBe("CP-022");
  field("客户机构", "CP-011");
  expect(await screen.findByText(/暂无可见的机构用户/)).toBeVisible();
  expect(screen.getByText(/客户用户快照/)).toHaveTextContent("2026-12-12 13:00:00.000 UTC");
  expect(client.request.mock.calls.filter(([, req]) => !!req?.body)).toHaveLength(1);
});
test("资源号、审批名单和类型必须匹配，未批准评级或模板、错误通道开关及越限金额不可提交", () => {
  const check = (row: unknown) => {
    const data = wire.catalogue(configuration(row)),
      item = data.items[0];
    if (!item) throw new TypeError();
    checkPage(data, item.section);
    return item;
  };
  for (const row of [
    venue,
    rating,
    near,
    template,
    { ...template, value: "CUSTOM" },
    { ...template, value: template.options[0] },
    { ...rating, editable: false, options: [] },
  ])
    check(row);
  for (const row of [
    { ...rating, mode: "CREDIT" },
    { ...rating, value: "" },
    { ...rating, options: ["AA"] },
    { ...rating, options: ["A", "A"] },
    { ...template, options: [" "] },
    { ...template, options: [" 评级"] },
    { ...template, options: ["x".repeat(129)] },
    { ...template, value: "未知模板" },
    { ...venue, options: ["true", "yes"] },
    { ...venue, resourceId: near.resourceId },
  ])
    expect(() => check(row)).toThrow();
  for (const row of [rating, venue, template]) {
    const current = check(row);
    expect(changed(current, "other")).toBe(false);
    expect(changed(current, current.value)).toBe(false);
  }
  expect(changed(check(near), "500000.01")).toBe(false);
  expect(changed(check(near), "499999.99")).toBe(true);
});
test("机构评级和报价模板旧入口只读，临近线与通道保留原权限", async () => {
  const client = supervisor(policyGrants),
    user = userEvent.setup();
  client.request
    .mockResolvedValueOnce(reply(policyContext))
    .mockResolvedValueOnce(reply(configuration(rating, near)))
    .mockResolvedValueOnce(reply(configuration(venue)))
    .mockResolvedValueOnce(reply(configuration(template)))
    .mockResolvedValueOnce(reply(sample.issue, 409));
  render(<Operations access={client} />);
  expect(await screen.findByRole("button", { name: "核对机构评级明细" })).toBeVisible();
  expect(screen.queryByLabelText("新的机构评级")).toBeNull();
  await user.click(button(/临近线/));
  expect(screen.getByText(/按机构计量币种/)).toBeVisible();
  await user.click(button("各项配置"));
  expect(await screen.findByLabelText("新的交易通道")).toHaveValue("true");
  expect(screen.getByText(/停用通道只影响/)).toBeVisible();
  await user.click(button("价格梯"));
  const link = await screen.findByRole("button", { name: "核对报价模板明细" });
  expect(screen.queryByLabelText("新的报价模板")).toBeNull();
  expect(screen.getAllByText("自定义配置").length).toBeGreaterThan(0);
  await user.click(link);
  expect(
    client.request.mock.calls.some(
      ([path, opts]) => path === "/rules" && opts?.query?.get("id") === template.resourceId,
    ),
  ).toBe(true);
  expect(client.request.mock.calls.every(([, opts]) => !opts?.body)).toBe(true);
});

test("报价模板只读时正确区分自定义与具名模板", async () => {
  for (const value of ["CUSTOM", "一级阶梯"]) {
    const client = supervisor(policyGrants);
    client.request
      .mockResolvedValueOnce(reply(policyContext))
      .mockResolvedValueOnce(reply(configuration(rating)))
      .mockResolvedValueOnce(reply(configuration({ ...template, value })));
    const view = render(<Operations access={client} />);
    await screen.findByRole("button", { name: "核对机构评级明细" });
    await userEvent.click(button("价格梯"));
    await screen.findByRole("button", { name: "核对报价模板明细" });
    expect(screen.getAllByText(value === "CUSTOM" ? "自定义配置" : value).length).toBeGreaterThan(
      0,
    );
    expect(screen.queryByLabelText("新的报价模板")).toBeNull();
    view.unmount();
  }
});

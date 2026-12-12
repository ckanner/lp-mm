import * as wire from "@lpmm/contracts/operations";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, test } from "vitest";
import fixture from "../../../../test/fixtures/operations-new.json";
import { wide } from "../../../../test/opsBusiness";
import { menu } from "../../src/live/navigation";
import Operations from "../../src/live/Operations";
import { checkStaff } from "../../src/live/Staff";
import { type Command, canManageStaff, transactions } from "../../src/live/transactions";
import { operator, reply } from "../operator";

const scope = ["OPS_CONTEXT", ...wide];
const grants = [...scope, "STAFF_READ", "STAFF_ADMIN", "AUDIT_READ"];
const access = (permissions = grants) =>
  operator({ organization: "issuer", principal: "finance", grants: permissions });
const person = wire.staffMember(fixture.staff.items[0]);
const { operationId, ...input } = wire.staffChange(fixture.staffChange);
const action: Extract<Command, { kind: "staff" }> = { kind: "staff", current: person, input };
const signal = new AbortController().signal;
const button = (name: string | RegExp) => screen.getByRole("button", { name });
const select = (name: string) => screen.getByRole("combobox", { name });
const editReason = () =>
  fireEvent.change(screen.getByLabelText("操作原因"), { target: { value: input.reason } });
afterEach(() => sessionStorage.clear());

test("内部人员和审计须同时获业务时区、双全域及各自读取授权", () => {
  expect(menu(access()).map((row) => row.tool)).toEqual(["staff", "actions", "changes"]);
  for (const missing of scope)
    expect(menu(access(grants.filter((value) => value !== missing)))).toEqual([]);
  expect(menu(access([...scope, "STAFF_ADMIN", "USER_ADMIN"])).map((row) => row.tool)).toEqual([
    "users",
  ]);
  expect(menu(access([...scope, "AUDIT_READ"])).map((row) => row.tool)).toEqual([
    "actions",
    "changes",
  ]);
});

test("人员契约排除凭据、重复账号和错误负责人，锁定和可编辑性必须显式返回", () => {
  for (const patch of [
    { principal: "" },
    { enabled: 1 },
    { editable: undefined },
    { role: "customer" },
    { otp: "secret" },
    { version: "0" },
    { locked: "no" },
  ])
    expect(() => wire.staffMember({ ...person, ...patch })).toThrow();
  const page = wire.staff(fixture.staff);
  expect(() => checkStaff({ ...page, items: [person, person] })).toThrow();
  expect(() => checkStaff({ ...page, items: [{ ...person, tradingLead: true }] })).toThrow();
  for (const key of ["enabled", "unlock"]) {
    const raw = { ...fixture.staffChange };
    Reflect.deleteProperty(raw, key);
    expect(() => wire.staffChange(raw)).toThrow();
  }
});

test("内部人员不改自己、负责人和受保护账号，无权时无表单与写请求", () => {
  const client = access();
  for (const current of [
    { ...person, principal: "finance" },
    { ...person, role: "operator" as const, tradingLead: true },
    { ...person, editable: false },
  ]) {
    expect(canManageStaff(client, current)).toBe(false);
    expect(() =>
      transactions(client).submit({
        ...action,
        current,
        input: { ...input, principal: current.principal },
      }),
    ).toThrow();
  }
  for (const viewer of [
    access([...scope, "STAFF_READ"]),
    operator({ role: "ops-reader", grants }),
  ]) {
    expect(canManageStaff(viewer, person)).toBe(false);
    expect(() => transactions(viewer).submit(action)).toThrow();
  }
  expect(client.request).not.toHaveBeenCalled();
  expect(sessionStorage.length).toBe(0);
});
test("人员命令与列表原版本、目标和站点一致，禁止携额外提权字段、重复启用及伪解锁", () => {
  const client = access(),
    gateway = transactions(client);
  for (const patch of [
    { role: "dealer" as const },
    { principal: "other" },
    { expectedVersion: "2" },
    { enabled: true },
    { unlock: true },
    { grants: ["STAFF_ADMIN"] },
    { tradingLead: true },
  ]) {
    const cmd = { ...action, input: { ...input, ...patch } };
    expect(() => gateway.submit(cmd)).toThrow();
  }
  expect(() => gateway.submit({ ...action, current: { ...person, role: "dealer" } })).toThrow();
  expect(client.request).not.toHaveBeenCalled();
  expect(gateway.current()).toBeUndefined();
});

test("内部账号最小字段、同号回查、回执主体和版本约束", async () => {
  const client = access(),
    gateway = transactions(client);
  client.request.mockRejectedValueOnce(Error()).mockResolvedValueOnce(reply(fixture.staffChanged));
  expect((await gateway.submit(action, operationId)).kind).toBe("unknown");
  expect(JSON.parse(client.request.mock.calls[0]?.[1]?.body ?? "{}")).toEqual(fixture.staffChange);
  expect(Object.values(sessionStorage)).toEqual([JSON.stringify([operationId, "staff"])]);
  expect((await gateway.inspect(signal)).kind).toBe("saved");
  expect(client.request.mock.calls.map(([path]) => path)).toEqual([
    "/staff",
    "/operations/staff-test",
  ]);
  for (const patch of [
    { kind: "USER_ADMIN" },
    { section: "parties" },
    { resourceId: "finance" },
    { resourceId: "other" },
    { version: "1" },
    { actor: "wrong" },
  ]) {
    client.request.mockResolvedValueOnce(
      reply({ ...fixture.staffChanged, audit: { ...fixture.staffChanged.audit, ...patch } }),
    );
    expect((await gateway.submit(action, operationId)).kind).toBe("unknown");
    client.request.mockResolvedValueOnce(reply(fixture.staffChanged));
    expect((await gateway.inspect(signal)).kind).toBe("saved");
  }
});

test("改岗停用须二次确认，成功定位原人员，审计跳转保留过滤但无密码和动态口令", async () => {
  const client = access(),
    user = userEvent.setup();
  const manager = {
    ...person,
    role: "operator",
    principal: "head",
    tradingLead: true,
    editable: false,
  };
  const updated = { ...person, role: "operator", version: "2", enabled: false };
  client.request
    .mockResolvedValueOnce(reply(fixture.context))
    .mockResolvedValueOnce(reply(fixture.staff))
    .mockImplementationOnce(async (_, options) => {
      const { operationId: id } = JSON.parse(options?.body ?? "{}");
      return reply({
        ...fixture.staffChanged,
        operationId: id,
        audit: { ...fixture.staffChanged.audit, operationId: id, newValue: "operator/disabled" },
      });
    })
    .mockResolvedValueOnce(reply({ ...fixture.staff, items: [manager, updated] }))
    .mockResolvedValueOnce(reply(fixture.auditLog));
  render(<Operations access={client} />);
  await screen.findByRole("combobox", { name: "内部角色" });
  expect(button("复核人员变更")).toBeDisabled();
  expect(screen.queryByLabelText(/登录密码|动态口令|授予权限/)).toBeNull();
  await user.selectOptions(select("内部角色"), "operator");
  await user.selectOptions(select("使用状态"), "disabled");
  editReason();
  await user.click(button("复核人员变更"));
  expect(screen.getByText("内部只读 → 运营操作")).toBeVisible();
  expect(screen.getByText("收回原授权，须重新授权")).toBeVisible();
  expect(client.request).toHaveBeenCalledTimes(2);
  await user.click(button("确认人员变更"));
  await screen.findByText(/已核实操作回执/);
  expect(select("内部角色")).toHaveValue("operator");
  expect(JSON.parse(client.request.mock.calls[2]?.[1]?.body ?? "{}")).toEqual({
    ...fixture.staffChange,
    role: "operator",
    operationId: expect.any(String),
  });
  await user.click(button(/head/));
  expect(screen.queryByLabelText("操作原因")).toBeNull();
  await user.click(button(/analyst/));
  await user.click(button("查该人员的变更记录"));
  await screen.findByText("STAFF_ADMIN");
  expect(client.request.mock.calls.at(-1)?.[1]?.query?.toString()).toBe(
    "scope=operations&action=STAFF_ADMIN&resourceId=analyst&limit=50",
  );
});

test("交易员仅可原岗位解锁，返回错版本后重新定位，记录移页给出明确提示", async () => {
  const client = access([...scope, "STAFF_READ", "STAFF_ADMIN"]),
    user = userEvent.setup();
  client.request
    .mockResolvedValueOnce(reply(fixture.context))
    .mockResolvedValueOnce(
      reply({ ...fixture.staff, items: [{ ...person, role: "dealer", locked: true }] }),
    )
    .mockResolvedValueOnce(reply({ requestId: "r1", code: "VERSION_CONFLICT" }, 409))
    .mockResolvedValueOnce(reply({ ...fixture.staff, items: [] }));
  render(<Operations access={client} />);
  await screen.findByText(/交易员只可启停/);
  expect(screen.queryByLabelText("内部角色")).toBeNull();
  expect(screen.queryByRole("button", { name: "查该人员的变更记录" })).toBeNull();
  await user.click(screen.getByLabelText("解除登录锁定"));
  editReason();
  await user.click(button("复核人员变更"));
  await user.click(button("确认人员变更"));
  expect(await screen.findByText(/本页未包含原操作对象/)).toBeVisible();
  expect(JSON.parse(client.request.mock.calls[2]?.[1]?.body ?? "{}")).toEqual({
    ...fixture.staffChange,
    role: "dealer",
    unlock: true,
    enabled: true,
    operationId: expect.any(String),
  });
});
test("只读带有错误写权仍无改岗动作，未登录本人的数据不可写", async () => {
  const client = operator({
    principal: "finance",
    organization: "issuer",
    role: "ops-reader",
    grants,
  });
  client.request
    .mockResolvedValueOnce(reply(fixture.context))
    .mockResolvedValueOnce(reply(fixture.staff));
  render(<Operations access={client} />);
  await waitFor(() => expect(screen.getByText(/仅可查看此人员/)).toBeVisible());
  expect(screen.queryByRole("combobox")).toBeNull();
  expect(client.request).toHaveBeenCalledTimes(2);
});

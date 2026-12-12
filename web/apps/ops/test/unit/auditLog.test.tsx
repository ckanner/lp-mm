import { auditLog } from "@lpmm/contracts/operations";
import { businessTime, utcTime } from "@lpmm/ui/BusinessTime";
import { fireEvent, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { expect, test } from "vitest";
import sample from "../../../../test/fixtures/operations-new.json";
import { wide } from "../../../../test/opsBusiness";
import { auditQuery, checkAudit, toUTC } from "../../src/live/auditQueries";
import Operations from "../../src/live/Operations";
import { operator, reply } from "../operator";

const hk = businessTime(sample.context.zone);
const empty = { actor: "", action: "", resourceId: "", from: "", until: "" };
const filled = {
  actor: " finance ",
  action: "CREDIT_LIMIT",
  resourceId: "limit-1",
  from: "2026-12-12T20:30",
  until: "2026-12-12T20:31",
};
const filters = {
  scope: "configuration",
  actor: "finance",
  action: "CREDIT_LIMIT",
  resourceId: "limit-1",
  from: sample.context.asOf,
  until: "2026-12-12T12:31:00.000Z",
};
const first = {
  ...sample.auditLog.items[0],
  section: "parties",
  kind: filled.action,
  resourceId: filled.resourceId,
  oldValue: "200000",
  newValue: "0",
};
const page = { ...sample.auditLog, items: [first] };
const log = auditLog(page);
const button = (name: string) => screen.getByRole("button", { name });
const access = () =>
  operator({
    organization: "issuer",
    role: "ops-reader",
    grants: ["OPS_CONTEXT", "AUDIT_READ", ...wide],
  });

test("营业时区分钟双向校验，拒绝不可能日期、夏令时跳时与折返", () => {
  expect(toUTC(hk, filled.from)).toBe(filters.from);
  expect(toUTC(utcTime, "9999-12-31T23:59")).toBe("9999-12-31T23:59:00.000Z");
  const us = businessTime("America/New_York");
  for (const invalid of [
    "mon",
    "2026-02-29T12:01",
    "2026-13-12T11:12",
    "2026-12-12T24:00",
    "2026-03-08T02:30",
    "2026-11-01T01:30",
  ])
    expect(toUTC(us, invalid)).toBeUndefined();
  expect(toUTC(us, "2026-03-08T03:30")).toBe("2026-03-08T07:30:00.000Z");
});
test("审计筛选仅按完整编号和合法半开区间发送", () => {
  expect(auditQuery("configuration", filled, hk)).toEqual(filters);
  const resourceId = `ledger/${"A".repeat(121)}:USD`;
  expect(auditQuery("operations", { ...empty, resourceId }, hk)).toEqual({
    scope: "operations",
    resourceId,
  });
  expect(auditQuery("operations", { ...empty, resourceId: `x${resourceId}` }, hk)).toBeUndefined();
  expect(auditQuery("operations", empty, hk)).toEqual({ scope: "operations" });
  expect(
    auditQuery("operations", { ...empty, resourceId: "ledger-1:v.1", from: filled.from }, hk),
  ).toEqual({ scope: "operations", resourceId: "ledger-1:v.1", from: filters.from });
  for (const patch of [
    { actor: "bad name" },
    { action: "bad*" },
    { resourceId: "x y" },
    { resourceId: "venue/account" },
    { from: filled.until },
    { until: "2026-12-12T20:29" },
    { until: "2026-02-30T20:00" },
  ])
    expect(auditQuery("operations", { ...filled, ...patch }, hk)).toBeUndefined();
});

test("配置仅含已生效、可追溯的授权变更，响应严格匹配人员动作资源及时段", () => {
  checkAudit(log, filters);
  for (const section of [
    "parties",
    "settings",
    "prices",
    "risk",
    "pairs",
    "positions",
    "venues",
    "dictionaries",
    "externals",
    "accounts",
    "recipients",
    "registry",
    "beneficiaries",
    "controls",
  ])
    checkAudit(auditLog({ ...page, items: [{ ...first, section, resourceId: "VENUE:main" }] }), {
      scope: "configuration",
    });
  for (const patch of [
    { section: "users" },
    { section: "balances" },
    { section: "cash" },
    { operationId: "" },
    { actor: "" },
    { resourceId: "" },
    { reason: " " },
    { result: "DENIED" },
  ]) {
    const data = auditLog({ ...page, items: [{ ...first, ...patch }] });
    expect(() => checkAudit(data, { scope: "configuration" })).toThrow();
  }
  for (const patch of [
    { actor: "other" },
    { action: "OTHER" },
    { resourceId: "wrong" },
    { from: filters.until },
    { until: filters.from },
  ])
    expect(() => checkAudit(log, { ...filters, ...patch })).toThrow();
  for (const patch of [
    { address: "" },
    { resourceId: "venue/account" },
    { result: "PENDING" },
    { secret: "must not appear" },
    { at: "2026-02-30T20:29:00.000Z" },
  ])
    expect(() => auditLog({ ...page, items: [{ ...first, ...patch }] })).toThrow();
  const earlier = { ...first, at: "2026-12-12T12:29:59.999Z" };
  expect(() =>
    checkAudit(auditLog({ ...page, items: [earlier, first] }), { scope: "operations" }),
  ).toThrow();
  expect(() => checkAudit({ ...log, asOf: earlier.at }, { scope: "operations" })).toThrow();
});

test("首屏可看登录前失败和拒绝，重复尝试逐条保留，操作视图不展示配置值", async () => {
  const client = access(),
    user = userEvent.setup();
  const attempt = {
    ...first,
    section: "login",
    kind: "LOGIN",
    actor: "",
    operationId: "",
    resourceId: "",
    reason: "",
    result: "DENIED",
    oldValue: "DO-NOT-SHOW",
    newValue: "ALSO-HIDDEN",
  };
  client.request
    .mockResolvedValueOnce(reply(sample.context))
    .mockResolvedValueOnce(
      reply({ ...page, items: [attempt, { ...attempt, result: "FAILED" }], nextCursor: "opaque" }),
    )
    .mockResolvedValueOnce(reply({ ...page, items: [] }));
  render(<Operations access={client} />);
  await screen.findByText("本页 2 条");
  expect(screen.getAllByText("登录前")).toHaveLength(2);
  expect(screen.getByText("已拒绝")).toBeVisible();
  expect(screen.getByText("失败")).toBeVisible();
  expect(screen.queryByText(/DO-NOT-SHOW|ALSO-HIDDEN/)).toBeNull();
  expect(screen.getAllByText("未记录")).toHaveLength(6);
  expect(client.request.mock.calls[1]?.[1]?.query?.toString()).toBe("scope=operations&limit=50");
  await user.click(button("下一页"));
  await screen.findByText(/暂无已授权/);
  expect(client.request.mock.calls[2]?.[1]?.query?.toString()).toBe(
    "scope=operations&limit=50&cursor=opaque",
  );
});

test("改筛选立即撤下旧结果，无效查询无请求，清空回到第一页，零与缺失分开", async () => {
  const client = access(),
    user = userEvent.setup();
  client.request
    .mockResolvedValueOnce(reply(sample.context))
    .mockResolvedValueOnce(reply(sample.auditLog))
    .mockResolvedValueOnce(reply(page))
    .mockResolvedValueOnce(reply({ ...page, items: [{ ...first, oldValue: "", newValue: "" }] }))
    .mockResolvedValueOnce(reply({ ...page, items: [] }));
  render(<Operations access={client} />);
  await screen.findByText("STAFF_ADMIN");
  await user.click(button("配置变更记录"));
  await screen.findByText("CREDIT_LIMIT");
  expect(client.request.mock.calls[2]?.[1]?.query?.toString()).toBe("scope=configuration&limit=50");
  await user.click(screen.getByText("CREDIT_LIMIT"));
  expect(screen.getByText("200000")).toBeVisible();
  expect(screen.getByText("0")).toBeVisible();
  const field = (name: string, value: string) =>
    fireEvent.change(screen.getByLabelText(name), { target: { value } });
  field("经办人", "invalid!");
  expect(screen.queryByText("200000")).toBeNull();
  expect(button("查询记录")).toBeDisabled();
  expect(screen.getByText(/请核对筛选编号/)).toBeVisible();
  fireEvent.submit(button("查询记录"));
  expect(client.request).toHaveBeenCalledTimes(3);
  field("经办人", filled.actor);
  field("资源编号", filled.resourceId);
  field("操作类型", filled.action);
  field("起始时间（包含）", filled.from);
  field("结束时间（不含）", filled.until);
  expect(screen.getByText(/筛选已更改/)).toBeVisible();
  await user.click(button("查询记录"));
  await screen.findByText("CREDIT_LIMIT");
  expect(client.request.mock.calls[3]?.[1]?.query?.toString()).toBe(
    new URLSearchParams({ ...filters, limit: "50" }).toString(),
  );
  expect(screen.getAllByText("未设置")).toHaveLength(2);
  await user.click(button("清空筛选"));
  await screen.findByText(/暂无已授权/);
  expect(screen.getByLabelText("资源编号")).toHaveValue("");
  expect(client.request.mock.calls[4]?.[1]?.query?.toString()).toBe("scope=configuration&limit=50");
});

test("查阅银行原号仅留在操作记录，不能进入配置变更", async () => {
  const client = access();
  const event = {
    ...first,
    section: "recipients",
    kind: "BANK_REVEAL",
    oldValue: "MASKED",
    newValue: "DISCLOSED_ONCE",
  };
  const data = auditLog({ ...page, items: [event] });
  expect(() => checkAudit(data, { scope: "configuration" })).toThrow();
  client.request.mockResolvedValueOnce(reply(sample.context)).mockResolvedValueOnce(reply(data));
  render(<Operations access={client} />);
  expect(await screen.findByText("BANK_REVEAL")).toBeVisible();
  expect(screen.queryByText(/MASKED|DISCLOSED_ONCE/)).toBeNull();
});

test("场所开关修改可按资源追溯改前改后，内部只读无写入", async () => {
  const user = userEvent.setup(),
    client = access();
  const resourceId = "SOURCE_ENABLED-111111111111111111111111";
  const row = {
    ...first,
    section: "venues",
    kind: "RULE_MANAGE",
    resourceId,
    oldValue: "true",
    newValue: "false",
  };
  client.request
    .mockResolvedValueOnce(reply(sample.context))
    .mockResolvedValueOnce(reply(sample.auditLog))
    .mockResolvedValueOnce(reply({ ...page, items: [] }))
    .mockResolvedValueOnce(reply({ ...page, items: [row] }));
  render(<Operations access={client} />);
  await screen.findByText("STAFF_ADMIN");
  await user.click(button("配置变更记录"));
  fireEvent.change(screen.getByLabelText("资源编号"), { target: { value: resourceId } });
  await user.click(button("查询记录"));
  await user.click(await screen.findByText("RULE_MANAGE"));
  expect(screen.getByText(resourceId)).toBeVisible();
  expect(screen.getByText("true")).toBeVisible();
  expect(screen.getByText("false")).toBeVisible();
  expect(client.request.mock.calls[3]?.[1]?.query?.toString()).toBe(
    `scope=configuration&resourceId=${resourceId}&limit=50`,
  );
  expect(client.request.mock.calls.every(([, opts]) => opts?.body === undefined)).toBe(true);
});

test("外单核查冲突和待核实不能显示为成功，保留原操作理由", async () => {
  const client = access();
  const review = {
    ...first,
    section: "external",
    kind: "EXTERNAL_REVIEW",
    reason: "独立查询有差异",
    result: "EXECUTION_MISMATCH",
  };
  client.request
    .mockResolvedValueOnce(reply(sample.context))
    .mockResolvedValueOnce(
      reply({ ...page, items: [review, { ...review, operationId: "review2", result: "VERIFY" }] }),
    );
  render(<Operations access={client} />);
  await screen.findByText("本页 2 条");
  expect(screen.getByText("成交不符，已隔离")).toBeVisible();
  expect(screen.getByText("等待核实")).toBeVisible();
  expect(screen.queryByText("成功")).toBeNull();
  expect(screen.getAllByText("独立查询有差异")).toHaveLength(2);
});

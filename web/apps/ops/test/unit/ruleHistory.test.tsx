import { webcrypto } from "node:crypto";
import { BusinessTime, businessTime } from "@lpmm/ui/BusinessTime";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import sample from "../../../../test/fixtures/rule-history.json";
import { AuditLog } from "../../src/live/AuditLog";
import { operator, reply } from "../operator";

const rights = ["OPS_CONTEXT", "AUDIT_READ", "CONFIG_READ", "OPS_ALL_PARTIES", "OPS_ALL_ACCOUNTS"];
const page = {
  asOf: "2026-12-12T12:00:00.000Z",
  nextCursor: "",
  items: [
    {
      kind: "RULE_MANAGE",
      section: "prices",
      operationId: "rename",
      actor: "finance",
      at: "2026-12-12T11:00:00.000Z",
      result: "SUCCESS",
      address: "本地",
      reason: "核实签署版本",
      resourceId: "QUOTE_TEMPLATE-37c99d806da82730ae1c599e",
      oldValue: "",
      newValue: "small",
    },
  ],
};

test("自定义模板不应标为未设置，初次展开只读标题，按需取当时参数", async () => {
  const access = operator({ grants: rights });
  access.request.mockResolvedValueOnce(reply(page));
  render(
    <AuditLog
      desk={{ target: "", access, open: vi.fn(), submit: vi.fn() }}
      scope="configuration"
    />,
  );
  fireEvent.click(await screen.findByText("RULE_MANAGE"));
  expect(screen.queryByText("未设置")).toBeNull();
  expect(screen.getByText(/自定义阶梯/)).toBeVisible();
  expect(screen.getByRole("button", { name: /查看当时参数/ })).toBeVisible();
  expect(access.request).toHaveBeenCalledTimes(1);
});
beforeEach(() => {
  vi.stubGlobal("crypto", webcrypto);
});
afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});
const {
  QUOTE_TEMPLATE: template,
  SCHEDULE: schedule,
  RATING: rating,
  LEGACY_UNAVAILABLE: legacy,
} = sample;
type Row = (typeof sample)[keyof typeof sample];
function header(row: Row, nextCursor = "") {
  const {
    actor,
    effectiveAt: at,
    section,
    kind,
    oldValue,
    newValue,
    reason,
    operationId,
    resourceId,
  } = row.audit;
  return {
    asOf: schedule.audit.effectiveAt,
    nextCursor,
    items: [
      {
        actor,
        at,
        section,
        kind,
        oldValue,
        newValue,
        reason,
        operationId,
        resourceId,
        address: "受控入口",
        result: "SUCCESS",
      },
    ],
  };
}
function create(grants = rights, principal = "viewer", version = "3") {
  return operator({
    organization: "issuer",
    principal,
    grants,
    role: "ops-reader",
    authorizationVersion: version,
  });
}
const desk = (
  access: ReturnType<typeof create>,
  scope: "operations" | "configuration" = "configuration",
) => (
  <BusinessTime value={businessTime("Asia/Hong_Kong")}>
    <AuditLog desk={{ target: "", open: vi.fn(), submit: vi.fn(), access }} scope={scope} />
  </BusinessTime>
);
const details = () => screen.queryByRole("region", { name: "变更时参数" });
const request = () => fireEvent.click(screen.getByRole("button", { name: /查看当时参数/ }));
const collapse = () => fireEvent.click(screen.getByRole("button", { name: /收起当时参数/ }));
const expand = async (row: Row) => {
  fireEvent.click(await screen.findByText(row.audit.kind));
  request();
};
test("逐笔历史明细只查询原经办动作和编号，模板、时段、倍率取当时值与业务时区", async () => {
  for (const row of [template, rating, schedule]) {
    const client = create(),
      { audit, detail } = row;
    const { actor, operationId, resourceId } = audit;
    client.request.mockResolvedValueOnce(reply(header(row))).mockResolvedValueOnce(reply(row));
    const view = render(desk(client));
    await expand(row);
    const ui = within(await screen.findByRole("region", { name: "变更时参数" }));
    expect(client.request).toHaveBeenCalledTimes(2);
    expect(client.request.mock.calls[1]?.[0]).toBe("/rule-history");
    expect(client.request.mock.calls[1]?.[1]?.query?.toString()).toBe(
      new URLSearchParams({ operationId, actor, resourceId }).toString(),
    );
    expect(client.request.mock.calls.every(([, opts]) => opts?.body === undefined)).toBe(true);
    expect(ui.getByText(detail.detailFingerprint)).toBeVisible();
    expect(ui.getByText(businessTime("Asia/Hong_Kong").at(audit.effectiveAt))).toBeVisible();
    expect(ui.getByText("配置版本").nextElementSibling).toHaveTextContent(
      `${detail.boardBefore} → ${detail.boardAfter}`,
    );
    if (detail.sourceAfter)
      expect(ui.getByText("来源版本").nextElementSibling).toHaveTextContent(
        `${detail.sourceBefore} → ${detail.sourceAfter}`,
      );
    else expect(ui.queryByText("来源版本")).toBeNull();
    if ("tiers" in detail.current) {
      expect(ui.getByText(detail.pair)).toBeVisible();
      expect(ui.getByText("主体").nextElementSibling).toHaveTextContent(detail.subject);
      expect(ui.getByText("客户").nextElementSibling).toHaveTextContent(detail.party);
      for (const [prefix, value] of [
        ["改前", template.detail.current],
        ["改后", template.detail.selected],
      ] as const) {
        for (const [index, tier] of value.tiers.entries()) {
          expect(ui.getByText(`${prefix}第 ${index + 1} 档`).nextElementSibling).toHaveTextContent(
            `数量至 ${tier.through} ${detail.pair.split("/")[0]} · 附加 ${tier.extraBps} 基点`,
          );
        }
      }
    } else if ("multiplier" in detail.current) {
      expect(ui.getByText("改前预存倍率").nextElementSibling).toHaveTextContent(
        `${rating.detail.current.multiplier} 倍`,
      );
      expect(ui.getByText("改后预存倍率").nextElementSibling).toHaveTextContent(
        `${rating.detail.selected.multiplier} 倍`,
      );
      expect(ui.queryByText("主体")).toBeNull();
    } else {
      expect(ui.getByText(detail.account)).toBeVisible();
      expect(ui.getByText(detail.instrument)).toBeVisible();
      expect(ui.getByText(detail.venue)).toBeVisible();
      expect(ui.getByText("改后盘口深度").nextElementSibling).toHaveTextContent(
        `${schedule.detail.selected.maxLevels} 档`,
      );
      expect(ui.getAllByText(/GMT\+08:00/).length).toBeGreaterThan(0);
    }
    collapse();
    expect(details()).toBeNull();
    view.unmount();
  }
});
test("旧审批没有精确快照时不得按现有名称反查，同名记录仍保留申请编号", async () => {
  const client = create();
  const row = { ...legacy, audit: { ...legacy.audit, oldValue: legacy.audit.newValue } };
  client.request.mockResolvedValueOnce(reply(header(row))).mockResolvedValueOnce(reply(row));
  render(desk(client));
  await expand(row);
  expect(await screen.findByText(/旧记录没有完整的历史快照/)).toHaveTextContent(
    "上方时间为申请时间",
  );
  expect(screen.queryByText("生效时间")).toBeNull();
  expect(screen.getByText(row.audit.operationId)).toBeVisible();
  expect(details()).toBeNull();
  expect(client.request.mock.calls.map(([path]) => path)).toEqual(["/audit-log", "/rule-history"]);
});
test("错误身份、事件、时刻或改前改后即使单项有效仍不得展示，失败可原条件重查", async () => {
  const client = create(),
    row = legacy;
  const other = "RATING-111111111111111111111111";
  const alt = "QUOTE_TEMPLATE-222222222222222222222222";
  const rate = row.audit.section === "parties";
  const patch = [
    { actor: "someone-else" },
    { operationId: "another" },
    { resourceId: rate ? other : alt },
    { kind: row.audit.kind === "RULE_MANAGE" ? row.audit.resourceId.split("-")[0] : "RULE_MANAGE" },
    { effectiveAt: "2001-04-24T14:18:00.000Z" },
    { reason: "其他审批" },
    { oldValue: "unrelated-old" },
    { newValue: "unrelated-new" },
  ];
  client.request.mockResolvedValueOnce(reply(header(row)));
  for (const fix of patch)
    client.request.mockResolvedValueOnce(reply({ ...row, audit: { ...row.audit, ...fix } }));
  client.request
    .mockResolvedValueOnce(reply({}, 403))
    .mockResolvedValueOnce(reply({}, 409))
    .mockResolvedValueOnce(reply(row));
  render(desk(client));
  await expand(row);
  for (let i = 0; i < patch.length + 2; i++) {
    await screen.findByText(/未取得可核实的记录/);
    expect(screen.queryByText(/旧记录没有完整/)).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "重新查询" }));
  }
  expect(await screen.findByText(/旧记录没有完整/)).toBeVisible();
  const queries = client.request.mock.calls
    .slice(1)
    .map(([path, init]) => `${path}?${init?.query}`);
  expect(new Set(queries).size).toBe(1);
});
test("同号错客户、主体、品种或场所账户一律拒绝，无法计算时不展示历史参数", async () => {
  const cases = [
    [template, [{ party: "different" }, { subject: "other" }, { pair: "BTC/EUR" }]],
    [rating, [{ party: "other" }]],
    [schedule, [{ venue: "else" }, { instrument: "ETH/JPY" }, { account: "other" }]],
  ] as const;
  for (const [row, patches] of cases) {
    const client = create();
    client.request.mockResolvedValueOnce(reply(header(row)));
    for (const patch of patches)
      client.request.mockResolvedValueOnce(reply({ ...row, detail: { ...row.detail, ...patch } }));
    client.request.mockResolvedValueOnce(reply(row));
    const view = render(desk(client));
    fireEvent.click(await screen.findByText(row.audit.kind));
    for (const _patch of patches) {
      request();
      expect(await screen.findByText(/无法核实历史参数与该配置对象/)).toBeVisible();
      expect(screen.queryByText(row.detail.detailFingerprint)).toBeNull();
      collapse();
    }
    request();
    expect(await screen.findByRole("region", { name: "变更时参数" })).toBeVisible();
    view.unmount();
  }
  vi.stubGlobal("crypto", {});
  const offline = create();
  offline.request
    .mockResolvedValueOnce(reply(header(template)))
    .mockResolvedValueOnce(reply(template));
  render(desk(offline));
  await expand(template);
  expect(await screen.findByText(/无法核实历史参数与该配置对象/)).toBeVisible();
  expect(details()).toBeNull();
});
test("移除任一全域或读取授权后不得发送历史请求，操作记录和非具名项不提供明细入口", async () => {
  for (const grant of rights) {
    const client = create(rights.filter((g) => g !== grant));
    client.request.mockResolvedValueOnce(reply(header(template)));
    const view = render(desk(client));
    if (grant === "CONFIG_READ") {
      fireEvent.click(await screen.findByText(template.audit.kind));
      expect(client.request).toHaveBeenCalledTimes(1);
    } else {
      expect(await screen.findByText(/审计查询授权已失效/)).toBeVisible();
      expect(client.request).not.toHaveBeenCalled();
    }
    expect(screen.queryByText(/查看当时参数/)).toBeNull();
    view.unmount();
  }
  const client = create(),
    row = header(template);
  client.request
    .mockResolvedValueOnce(reply(row))
    .mockResolvedValueOnce(
      reply({
        ...row,
        items: row.items.map((x) => ({
          ...x,
          section: "risk",
          resourceId: "LONG_CAP-111111111111111111111111",
        })),
      }),
    )
    .mockResolvedValueOnce(
      reply({ ...row, items: row.items.map((x) => ({ ...x, result: "DENIED" })) }),
    );
  const view = render(desk(client, "operations"));
  fireEvent.click(await screen.findByText(template.audit.kind));
  expect(screen.queryByText(/查看当时参数|自定义阶梯/)).toBeNull();
  view.rerender(desk(client));
  fireEvent.click(await screen.findByText(template.audit.kind));
  expect(screen.queryByText(/查看当时参数/)).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: "查询记录" }));
  expect(await screen.findByText(/未取得可核实的记录/)).toBeVisible();
  expect(client.request.mock.calls.map(([path]) => path)).toEqual([
    "/audit-log",
    "/audit-log",
    "/audit-log",
  ]);
});
test("翻页与返回必须重读历史，折叠、编辑筛选和撤权均取消未完成请求", async () => {
  const client = create();
  const next = header(template),
    first = header(rating, "piece");
  let finish = () => {};
  client.request
    .mockResolvedValueOnce(reply(first))
    .mockResolvedValueOnce(reply(rating))
    .mockResolvedValueOnce(reply(next))
    .mockResolvedValueOnce(reply(template))
    .mockResolvedValueOnce(reply(first))
    .mockResolvedValueOnce(reply(rating))
    .mockImplementationOnce(
      async () =>
        new Promise((resolve) => {
          finish = () => resolve(reply(rating));
        }),
    )
    .mockResolvedValueOnce(reply(rating));
  const view = render(desk(client));
  await expand(rating);
  await screen.findByText(rating.detail.detailFingerprint);
  fireEvent.click(screen.getByRole("button", { name: "下一页" }));
  await screen.findByText(template.audit.operationId);
  expect(details()).toBeNull();
  expect(client.request.mock.calls.at(-1)?.[1]?.query?.get("cursor")).toBe("piece");
  await expand(template);
  await screen.findByText(template.detail.detailFingerprint);
  fireEvent.click(screen.getByRole("button", { name: "上一页" }));
  await screen.findByText(rating.audit.operationId);
  expect(details()).toBeNull();
  await expand(rating);
  await screen.findByRole("region", { name: "变更时参数" });
  fireEvent.click(screen.getByText(rating.audit.kind));
  await waitFor(() => expect(screen.queryByText(rating.detail.detailFingerprint)).toBeNull());
  await expand(rating);
  const signal = client.request.mock.calls.at(-1)?.[1]?.signal;
  expect(signal?.aborted).toBe(false);
  fireEvent.change(screen.getByLabelText("经办人"), { target: { value: "clerk" } });
  expect(signal?.aborted).toBe(true);
  await act(async () => finish());
  expect(screen.queryByText(rating.detail.detailFingerprint)).toBeNull();
  const nextIdentity = create(rights, "editor", "4");
  nextIdentity.request.mockResolvedValueOnce(reply(first)).mockResolvedValueOnce(reply(rating));
  view.rerender(desk(nextIdentity));
  fireEvent.click(screen.getByRole("button", { name: "清空筛选" }));
  await expand(rating);
  await screen.findByText(rating.detail.detailFingerprint);
  const readOnly = create(
    rights.filter((grant) => grant !== "CONFIG_READ"),
    "editor",
    "5",
  );
  readOnly.request.mockResolvedValueOnce(reply(first));
  view.rerender(desk(readOnly));
  expect(screen.queryByText(rating.detail.detailFingerprint)).toBeNull();
  fireEvent.click(await screen.findByText(rating.audit.kind));
  expect(screen.queryByText(/查看当时参数/)).toBeNull();
  expect(readOnly.request).toHaveBeenCalledTimes(1);
});
test("身份或授权版本变更必须重新确认，异步摘要迟到后不得恢复旧参数", async () => {
  let resolve = (_value: ArrayBuffer) => {};
  const digest = vi.fn(
    async () =>
      new Promise<ArrayBuffer>((done) => {
        resolve = done;
      }),
  );
  vi.stubGlobal("crypto", { subtle: { digest } });
  const a = create(),
    b = create(rights, "viewer", "4"),
    c = create(rights, "other", "4");
  for (const client of [a, b, c])
    client.request
      .mockResolvedValueOnce(reply(header(template)))
      .mockResolvedValueOnce(reply(template));
  const view = render(desk(a));
  await expand(template);
  expect(await screen.findByText(/正在核对历史记录/)).toBeVisible();
  // The loading message precedes the asynchronous response. Switch identity
  // only after verification has really begun, even on a busy runner.
  await waitFor(() => expect(digest).toHaveBeenCalledTimes(1));
  expect(screen.queryByText(template.detail.detailFingerprint)).toBeNull();
  view.rerender(desk(b));
  expect(await screen.findByText(template.audit.operationId)).toBeInTheDocument();
  expect(b.request).toHaveBeenCalledTimes(1);
  await act(async () => resolve(new ArrayBuffer(32)));
  expect(screen.queryByText(/无法核实历史参数/)).toBeNull();
  expect(details()).toBeNull();
  await expand(template);
  await screen.findByText(/正在核对历史记录/);
  await waitFor(() => expect(digest).toHaveBeenCalledTimes(2));
  view.rerender(desk(c));
  await screen.findByText(template.audit.kind);
  expect(c.request).toHaveBeenCalledTimes(1);
  await act(async () => resolve(new ArrayBuffer(32)));
  expect(screen.queryByText(/正在核对历史记录/)).toBeNull();
  expect(screen.queryByText(/无法核实历史参数/)).toBeNull();
  expect(details()).toBeNull();
  await expand(template);
  await screen.findByText(/正在核对历史记录/);
  await waitFor(() => expect(digest).toHaveBeenCalledTimes(3));
  collapse();
  await act(async () => resolve(new ArrayBuffer(32)));
  expect(screen.queryByText(/无法核实历史参数/)).toBeNull();
});

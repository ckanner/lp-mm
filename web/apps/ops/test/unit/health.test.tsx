import { health } from "@lpmm/contracts/operations";
import { act, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { expect, test } from "vitest";
import sample from "../../../../test/fixtures/operations-new.json";
import { observe, reading, withoutDetails } from "../../../../test/healthSample";
import { checkHealth, Health } from "../../src/live/Health";
import { menu } from "../../src/live/navigation";
import Operations from "../../src/live/Operations";
import { operator, reply } from "../operator";

const grants = ["OPS_CONTEXT", "HEALTH_READ"];
const base = health(sample.health);

const access = (detail = true) =>
  operator({
    organization: "issuer",
    role: "ops-reader",
    grants: detail ? [...grants, "HEALTH_DETAIL"] : grants,
  });
const detect = () => screen.getByRole("button", { name: "重新检测" });
const empty = withoutDetails(reading());
function data(patch: object) {
  const snapshot = reading();
  const first = snapshot.items[0];
  if (!first) throw new Error("缺少主进程采样");
  Object.assign(first, patch);
  return health(snapshot);
}
test("健康菜单只要求上下文和健康读取，诊断授权不能替代读取", () => {
  expect(menu(access(false))).toEqual([{ tool: "health" }]);
  for (const missing of grants)
    expect(
      menu(operator({ grants: [...grants.filter((value) => value !== missing), "HEALTH_DETAIL"] })),
    ).toEqual([]);
});

test("检查项拒绝错法人、重复、回退、未来时间和缺正常证据的绿灯", () => {
  const user = access();
  checkHealth(base, user);
  const newer = { ...base, revision: String(BigInt(base.revision) + 1n) };
  checkHealth(newer, user, base);
  const future = "2026-12-12T12:30:01.000Z";
  expect(() => checkHealth(base, user, { ...base, revision: "1", asOf: future })).toThrow();
  expect(() => checkHealth(base, user, base)).toThrow();
  expect(() => checkHealth(base, user, newer)).toThrow();
  const plain = withoutDetails(reading());
  const observed = plain.items.find((row) => row.id === "reconciliation");
  if (!observed) throw new Error("缺少对账采样");
  observed.lastHealthyAt = future;
  expect(() => checkHealth(health(plain), access(false))).toThrow();
  observed.lastHealthyAt = "";
  expect(() => checkHealth(health(plain), access(false))).toThrow();
  expect(() => checkHealth(health({ ...base, entity: "other" }), user)).toThrow();
  expect(() =>
    checkHealth(base, operator({ organization: "issuer", grants: ["HEALTH_DETAIL"] })),
  ).toThrow();
  for (const patch of [
    { state: "ONLINE", lastHealthyAt: "" },
    { lastHealthyAt: future },
    { state: "INACTIVE" },
    { kind: "OTHER" },
    { id: "" },
    { impact: "" },
    { summary: "" },
    { name: "" },
    { raw: "forbidden" },
  ])
    expect(() => checkHealth(data(patch), user)).toThrow();
});
test("仅接受十三个固定检查对象，缺项、串类和替代项不得形成局部绿灯", () => {
  const user = access();
  checkHealth({ ...base, items: [...base.items].reverse() }, user);
  for (const item of base.items) {
    const rest = base.items.filter((entry) => entry.id !== item.id);
    expect(() => checkHealth({ ...base, items: rest }, user)).toThrow();
    expect(() =>
      checkHealth({ ...base, items: [...rest, { ...item, id: "unlisted" }] }, user),
    ).toThrow();
  }
  expect(() => checkHealth(data({ id: "database", kind: "DATABASE" }), user)).toThrow();
  expect(() => checkHealth(data({ kind: "CEX_TRADE" }), user)).toThrow();
  expect(() => checkHealth(data({ lastHealthyAt: "2026-12-12T12:29:59.999Z" }), user)).toThrow();
});
test("诊断字段与值分别限制，拒绝无权、重复、凭据、接口原文和越界数字", () => {
  const user = access(),
    code = { label: "code", value: "ONLINE" };
  expect(() => checkHealth(base, access(false))).toThrow();
  checkHealth(health(empty), access(false));
  checkHealth(
    data({
      diagnostics: [code, { label: "latencyMs", value: "0" }, { label: "attempts", value: "1" }],
    }),
    user,
  );
  for (const diagnostics of [
    [],
    [code, code],
    [code, { label: "token" }],
    [code, { label: "latencyMs", value: "TIMEOUT" }],
    [code, { label: "attempts", value: "9".repeat(19) }],
    [{ ...code, value: "ok" }],
    [{ ...code, value: "A".repeat(33) }],
    [{ ...code, value: "https://example.invalid" }],
    [{ ...code, value: "DISCONNECTED" }],
    [{ ...code, value: "" }],
    [{ ...code, key: "sensitive" }],
  ])
    expect(() => checkHealth(data({ diagnostics }), user)).toThrow();
  const malformed = reading();
  const alert = malformed.items.find((row) => row.id === "alert");
  if (!alert) throw new Error("缺少告警采样");
  alert.diagnostics = [];
  expect(() => checkHealth(health(malformed), user)).toThrow();
});
test("过期上报可保留原采样状态，不得丢失过期证据或把旧状态冒充当前绿灯", () => {
  const client = access();
  const sample = reading(5000);
  const row = observe(sample, "binance-trade", "TIMEOUT", "检测超时", "ONLINE");
  row.diagnostics.push({ label: "lagMs", value: "0" });
  checkHealth(health(sample), client);
  const stale = (code: string, age?: string, lag?: string) => [
    { label: "code", value: code },
    ...(age === undefined ? [] : [{ label: "ageMs", value: age }]),
    ...(lag === undefined ? [] : [{ label: "lagMs", value: lag }]),
  ];
  for (const diagnostics of [
    stale("ONLINE", "5000"),
    stale("DISCONNECTED", "5000"),
    stale("ONLINE", undefined, "1"),
    stale("ONLINE", "5000", "5001"),
    stale("ONLINE", "10", "1"),
    stale("ONLINE", "5001", "0"),
    stale("INVALID", "5000", "1"),
  ]) {
    row.diagnostics = diagnostics;
    expect(() => checkHealth(health(sample), client)).toThrow();
  }
  row.diagnostics = stale("ONLINE", "4999", "4999");
  checkHealth(health(sample), client);
  row.state = "ONLINE";
  expect(() => checkHealth(health(sample), client)).toThrow();
  row.diagnostics = stale("ONLINE");
  expect(() => checkHealth(health(sample), client)).toThrow();
  row.diagnostics = stale("ONLINE", "5000");
  checkHealth(health(sample), client);
  row.state = "TIMEOUT";
  row.diagnostics = stale("TIMEOUT", "50");
  checkHealth(health(sample), client);
});
test("手动快照先撤下旧绿灯，失败重试与版本倒退不恢复旧结果，无后台轮询", async () => {
  const user = userEvent.setup(),
    client = access();
  let resume = () => {};
  const offline = reading(10);
  observe(offline, "binance-trade", "OFFLINE", "服务离线");
  client.request
    .mockResolvedValueOnce(reply(sample.context))
    .mockResolvedValueOnce(reply(base))
    .mockReturnValueOnce(
      new Promise((resolve) => {
        resume = () => resolve(reply({ raw: "secret" }, 503));
      }),
    )
    .mockResolvedValueOnce(reply(base))
    .mockResolvedValueOnce(reply({ ...reading(1), items: [base.items[0]] }))
    .mockResolvedValueOnce(reply(offline));
  render(<Operations access={client} />);
  await screen.findByText("主系统");
  const live = within(screen.getByRole("article", { name: "主系统" }));
  expect(screen.getByText(/行情和交易接口分别检测/)).toHaveTextContent(
    "账实是否相符请查看对账结果",
  );
  expect(live.getByText("在线")).toBeVisible();
  expect(screen.getAllByRole("article")).toHaveLength(13);
  expect(screen.getAllByText("暂无正常记录")).toHaveLength(9);
  // 送审停在哪里、为什么停，不打开诊断也能看到。
  const vendor = within(screen.getByRole("article", { name: "身份核验通道" }));
  expect(vendor.getByText("外部渠道")).toBeVisible();
  expect(vendor.getByText("未配置渠道凭据，已停止送审")).toBeVisible();
  expect(screen.getByText("无法提交或查询币安委托")).toBeVisible();
  expect(screen.getAllByText("未知")).toHaveLength(9);
  await user.click(live.getByText("查看诊断明细"));
  expect(live.getByText("ONLINE")).toBeVisible();
  expect(live.getByText("2026-12-12 20:30:00.000 Asia/Hong_Kong")).toBeVisible();
  expect(screen.queryByRole("button", { name: /重启|切换|重发|模拟/ })).toBeNull();
  expect(client.request).toHaveBeenCalledTimes(2);
  await user.click(detect());
  expect(detect()).toBeDisabled();
  expect(screen.queryByText("主系统")).toBeNull();
  await act(async () => resume());
  await screen.findByRole("alert");
  expect(screen.queryByText(/secret/)).toBeNull();
  for (let n = 0; n < 2; n++) {
    await user.click(detect());
    await screen.findByRole("alert");
    expect(screen.queryByText("主系统")).toBeNull();
  }
  await user.click(detect());
  await screen.findByText("离线");
  expect(client.request.mock.calls.map(([path]) => path)).toEqual([
    "/context",
    "/health",
    "/health",
    "/health",
    "/health",
    "/health",
  ]);
  for (const [, options] of client.request.mock.calls)
    expect(options).toEqual({ signal: expect.any(AbortSignal) });
});
test("普通读取不出现诊断，误发明细则整份快照不可见", async () => {
  const client = access(false),
    user = userEvent.setup();
  client.request.mockResolvedValueOnce(reply(empty)).mockResolvedValueOnce(reply(reading(1)));
  render(<Health access={client} />);
  await screen.findByText("主系统");
  expect(screen.queryByText("查看诊断明细")).toBeNull();
  await user.click(detect());
  await screen.findByRole("alert");
  expect(screen.queryByText("ONLINE")).toBeNull();
  expect(screen.queryByText("主系统")).toBeNull();
});
test("旧检测分别迟到成功和失败均不能覆盖当前断线回执", async () => {
  for (const outcome of ["resolve", "reject"]) {
    const old = access(),
      current = access();
    let finish = () => {};
    old.request.mockReturnValueOnce(
      new Promise((resolve, reject) => {
        finish = () => (outcome === "resolve" ? resolve(reply(reading(1000))) : reject(Error()));
      }),
    );
    const offline = reading();
    observe(offline, "broker", "DISCONNECTED", "连接中断");
    current.request.mockResolvedValueOnce(reply(offline));
    const view = render(<Health access={old} />);
    view.rerender(<Health access={current} />);
    await screen.findByText("已断开");
    expect(old.request.mock.calls[0]?.[1]?.signal?.aborted).toBe(true);
    await act(async () => finish());
    expect(screen.getByText("已断开")).toBeVisible();
    expect(screen.queryByRole("alert")).toBeNull();
    view.unmount();
  }
});

test("健康详情按最近采样解释超时，未接入卡显示未知，扫描有待办时使用服务端说明", async () => {
  const client = access();
  const snapshot = reading(5000);
  const stale = observe(snapshot, "binance-trade", "TIMEOUT", "检测超时", "ONLINE");
  stale.diagnostics.push({ label: "lagMs", value: "42" });
  observe(snapshot, "sweep", "UNKNOWN", "有待处理事项，请核查队列");
  client.request.mockResolvedValueOnce(reply(snapshot));
  render(<Health access={client} />);
  const time = within(await screen.findByRole("article", { name: "币安交易接口" }));
  expect(time.getByText("超时")).toBeVisible();
  await userEvent.setup().click(time.getByText("查看诊断明细"));
  expect(time.getByText("采样状态码")).toBeVisible();
  expect(time.getByText("ONLINE")).toBeVisible();
  expect(time.getByText("42")).toBeVisible();
  expect(time.getByText(/上次采样已过期/)).toBeVisible();
  expect(time.queryByText("在线")).toBeNull();
  expect(screen.getByRole("note")).toHaveTextContent("兜底扫描状态需核实");
  expect(screen.getByRole("note")).toHaveTextContent("有待处理事项，请核查队列");
  const sweep = within(screen.getByRole("article", { name: "兜底扫描" }));
  expect(sweep.getByText(/有待处理事项/)).toBeVisible();
  expect(screen.getAllByText("未知")).toHaveLength(9);
});

test("缺少扫描采样时只提示核实，断开和过期保留同一场所的最近正常时间，恢复时撤下提示", async () => {
  const client = access(false);
  const missing = reading(1000);
  const scan = observe(missing, "sweep", "UNKNOWN", "未接入或未取到数据");
  scan.lastHealthyAt = "";
  observe(missing, "kraken-market", "DISCONNECTED", "连接已断开");
  const restored = reading(6000);
  observe(restored, "kraken-market", "TIMEOUT", "检测超时");
  client.request
    .mockResolvedValueOnce(reply(withoutDetails(missing)))
    .mockResolvedValueOnce(reply(withoutDetails(restored)));
  render(<Health access={client} />);
  const note = await screen.findByRole("note");
  expect(note).toHaveTextContent("未接入或未取到数据");
  expect(note).not.toHaveTextContent("待处理事项");
  const market = () => within(screen.getByRole("article", { name: "Kraken 行情" }));
  const last = "2026-12-12 12:30:00.000 UTC";
  expect(market().getByText("已断开")).toBeVisible();
  expect(market().getByText(last)).toHaveAttribute("datetime", base.asOf);
  await userEvent.setup().click(detect());
  expect(market().getByText("超时")).toBeVisible();
  expect(market().getByText(last)).toHaveAttribute("datetime", base.asOf);
  expect(screen.queryByRole("note")).toBeNull();
  expect(screen.queryByText("查看诊断明细")).toBeNull();
});

import { health } from "@lpmm/contracts/operations";
import { act, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { expect, test } from "vitest";
import sample from "../../../../test/fixtures/operations-new.json";
import { checkHealth, Health } from "../../src/live/Health";
import { menu } from "../../src/live/navigation";
import Operations from "../../src/live/Operations";
import { operator, reply } from "../operator";

const grants = ["OPS_CONTEXT", "HEALTH_READ"];
const base = health(sample.health);
const first = sample.health.items[0];
const access = (detail = true) =>
  operator({
    organization: "issuer",
    role: "ops-reader",
    grants: detail ? [...grants, "HEALTH_DETAIL"] : grants,
  });
const detect = () => screen.getByRole("button", { name: "重新检测" });
const empty = {
  ...sample.health,
  items: sample.health.items.map((row) => ({ ...row, diagnostics: [] })),
};
const data = (patch: object) => health({ ...base, items: [{ ...first, ...patch }] });

test("健康菜单只要求上下文和健康读取，诊断授权不能替代读取", () => {
  expect(menu(access(false))).toEqual([{ tool: "health" }]);
  for (const missing of grants)
    expect(
      menu(operator({ grants: [...grants.filter((value) => value !== missing), "HEALTH_DETAIL"] })),
    ).toEqual([]);
});
test("检查项拒绝错法人、重复、回退、未来时间和缺正常证据的绿灯", () => {
  const user = access();
  checkHealth(base, user, base);
  expect(() => checkHealth(base, user, { ...base, asOf: "2026-12-12T12:30:01.000Z" })).toThrow();
  for (const patch of [
    { entity: "other" },
    { asOf: "2026-12-12T12:29:59.000Z" },
    { revision: "1" },
    { items: [] },
    { items: [first, first] },
  ])
    expect(() => checkHealth(health({ ...base, ...patch }), user, base)).toThrow();
  for (const patch of [
    { state: "ONLINE", lastHealthyAt: "" },
    { lastHealthyAt: "2026-12-12T12:30:00.001Z" },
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
test("诊断字段与值分别限制，拒绝无权、重复、凭据、接口原文和越界数字", () => {
  const user = access(),
    code = { label: "code", value: "OK" };
  expect(() => checkHealth(base, access(false))).toThrow();
  checkHealth(health(empty), access(false));
  checkHealth(
    data({
      diagnostics: [
        code,
        ...["latencyMs", "ageMs", "lagMs", "attempts"].map((label) => ({ label, value: "0" })),
      ],
    }),
    user,
  );
  for (const diagnostics of [
    [code, code],
    [{ ...code, label: "token" }],
    [{ ...code, value: "ok" }],
    [{ ...code, value: "A".repeat(33) }],
    [{ ...code, value: "https://example.invalid" }],
    [{ label: "latencyMs", value: "TIMEOUT" }],
    [{ label: "lagMs", value: "9".repeat(19) }],
    [{ ...code, value: "" }],
    [{ ...code, key: "sensitive" }],
  ])
    expect(() => checkHealth(data({ diagnostics }), user)).toThrow();
});
test("手动快照先撤下旧绿灯，失败重试与版本倒退不恢复旧结果，无后台轮询", async () => {
  const user = userEvent.setup(),
    client = access();
  let resume = () => {};
  client.request
    .mockResolvedValueOnce(reply(sample.context))
    .mockResolvedValueOnce(reply(base))
    .mockReturnValueOnce(
      new Promise((resolve) => {
        resume = () => resolve(reply({ raw: "secret" }, 503));
      }),
    )
    .mockResolvedValueOnce(reply({ ...base, revision: "1" }))
    .mockResolvedValueOnce(
      reply({
        ...base,
        revision: "3",
        items: [{ ...first, state: "OFFLINE", summary: "服务离线" }],
      }),
    );
  render(<Operations access={client} />);
  await screen.findByText("主系统");
  const live = within(screen.getByRole("article", { name: "主系统" }));
  expect(live.getByText("在线")).toBeVisible();
  expect(screen.getByText("暂无正常记录")).toBeVisible();
  expect(screen.getByText("无法提交或查询币安委托")).toBeVisible();
  expect(screen.getByText("未知")).toBeVisible();
  await user.click(live.getByText("查看诊断明细"));
  expect(live.getByText("OK")).toBeVisible();
  expect(live.getByText("2026-12-12 20:30:00.000 Asia/Hong_Kong")).toBeVisible();
  expect(screen.queryByRole("button", { name: /重启|切换|重发|模拟/ })).toBeNull();
  expect(client.request).toHaveBeenCalledTimes(2);
  await user.click(detect());
  expect(detect()).toBeDisabled();
  expect(screen.queryByText("主系统")).toBeNull();
  await act(async () => resume());
  await screen.findByRole("alert");
  expect(screen.queryByText(/secret/)).toBeNull();
  await user.click(detect());
  await screen.findByRole("alert");
  expect(screen.queryByText("主系统")).toBeNull();
  await user.click(detect());
  await screen.findByText("离线");
  expect(client.request.mock.calls.map(([path]) => path)).toEqual([
    "/context",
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
  client.request.mockResolvedValueOnce(reply(empty)).mockResolvedValueOnce(reply(base));
  render(<Health access={client} />);
  await screen.findByText("在线");
  expect(screen.queryByText("查看诊断明细")).toBeNull();
  await user.click(detect());
  await screen.findByRole("alert");
  expect(screen.queryByText("OK")).toBeNull();
  expect(screen.queryByText("主系统")).toBeNull();
});
test("旧检测分别迟到成功和失败均不能覆盖当前断线回执", async () => {
  for (const outcome of ["resolve", "reject"]) {
    const old = access(),
      current = access();
    let finish = () => {};
    old.request.mockReturnValueOnce(
      new Promise((resolve, reject) => {
        finish = () => (outcome === "resolve" ? resolve(reply(base)) : reject(Error()));
      }),
    );
    current.request.mockResolvedValueOnce(
      reply(data({ state: "DISCONNECTED", summary: "连接中断" })),
    );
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

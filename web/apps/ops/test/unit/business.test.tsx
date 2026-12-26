import { pending } from "@lpmm/session/pending";
import { act, fireEvent, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, test } from "vitest";
import sample from "../../../../test/fixtures/operations.json";
import { wide } from "../../../../test/opsBusiness";
import { verifyContext } from "../../src/live/business";
import { monitoring } from "../../src/live/monitoring";
import { destination, groups, menu, navigation, openTool, pageId } from "../../src/live/navigation";
import Operations from "../../src/live/Operations";
import { Queue } from "../../src/live/Remote";
import { all, operator, reply, supervisor } from "../operator";

const context = {
  entity: "ORG1",
  zone: "Asia/Hong_Kong",
  asOf: "2026-12-12T12:30:00.000Z",
  revision: "9",
};
const grants = ["OPS_CONTEXT", "CONFIG_READ"];
const button = (name: string | RegExp) => screen.getByRole("button", { name });
afterEach(() => sessionStorage.clear());

test("八组结构只展开已授权的实页，六个配置键和旧待查记录仍可定位", () => {
  expect(Object.values(groups)).toEqual([
    "资金运营",
    "配置体检",
    "字典和账户",
    "规则和开关",
    "对账",
    "交易运营",
    "钱包合规",
    "系统",
  ]);
  const routes = menu(operator());
  const paths: string[] = [];
  const open = openTool(menu(operator({ grants: ["CASH_READ"] })), (page) => paths.push(page.tool));
  open("review", "H-1");
  open("settlement", "S-1");
  open("cash", "cash-in");
  expect(paths).toEqual(["cash"]);
  expect(navigation(routes).map((row) => row.label)).toEqual([
    "资金运营",
    "规则和开关",
    "对账",
    "交易运营",
  ]);
  const pointers = [
    "parties",
    "settings",
    "prices",
    "risk",
    "pairs",
    "positions",
    "users",
    "settlement",
    "cash",
    "differences",
    "review",
  ] as const;
  for (const page of pointers) {
    const entry = destination(routes, { page, operationId: "original" });
    expect(entry && pageId(entry.place)).toBe(page);
  }
  for (const role of ["customer", "platform-reader", "dealer"] as const)
    expect(menu(operator({ role }))).toEqual([]);
  const client = operator({ grants: ["OPS_CONTEXT", "CHECKS_READ"] });
  render(<Operations access={client} />);
  expect(screen.queryByRole("navigation")).toBeNull();
  expect(client.request).not.toHaveBeenCalled();
});

test("同一法人使用单一业务时区，拒绝同版改时区、旧时点、回退版本和错误格式", () => {
  const parse = (patch: Partial<typeof context>) =>
    verifyContext(JSON.stringify({ ...context, ...patch }), context.entity, context);
  for (const patch of [
    { entity: "OTHER" },
    { asOf: "2026-12-11T00:00:00.000Z" },
    { revision: "8" },
    { revision: "0" },
    { zone: "UTC" },
    { zone: "Bad/Region", revision: "10" },
    { zone: "Asia/../UTC" },
    { zone: "+08:00" },
    { zone: `Asia/${"a".repeat(62)}` },
  ])
    expect(() => parse(patch)).toThrow();
  expect(parse({ revision: "10", zone: "UTC" }).clock.zone).toBe("UTC");
  expect(parse({ asOf: "2026-12-13T00:00:00.000Z" }).clock.at(context.asOf)).toBe(
    "2026-12-12 20:30:00.000 Asia/Hong_Kong",
  );
  expect(() =>
    verifyContext(`{"entity":"ORG1",${JSON.stringify(context).slice(1)}`, "ORG1"),
  ).toThrow();
});

test("业务上下文鉴权后才拉首屏，失败和回退先清屏，重读按同版展示，不带主体参数", async () => {
  const client = operator({ grants });
  client.request
    .mockResolvedValueOnce(reply({}, 503))
    .mockResolvedValueOnce(reply(context))
    .mockResolvedValueOnce(reply(sample.catalogue))
    .mockResolvedValueOnce(reply({ ...context, revision: "8" }))
    .mockResolvedValueOnce(reply({ ...context, revision: "10", zone: "UTC" }))
    .mockResolvedValueOnce(reply(sample.catalogue));
  const user = userEvent.setup();
  const view = render(<Operations access={client} />);
  await screen.findByRole("alert");
  expect(view.container.querySelector(".ops-watermark")).toHaveAttribute(
    "data-stamp",
    "ORG1  /  OP-1",
  );
  expect(client.request).toHaveBeenCalledTimes(1);
  expect(client.request.mock.calls[0]?.[1]).toEqual({ signal: expect.any(AbortSignal) });
  await user.click(button("重查业务时区"));
  await screen.findByText(/快照 2026-12-12 21:00:00.000 Asia\/Hong_Kong/);
  expect(screen.getByRole("group", { name: "规则和开关" })).toBeVisible();
  expect(screen.queryByRole("group", { name: "资金运营" })).toBeNull();
  await user.click(button(/核对时区/));
  await screen.findByRole("alert");
  expect(screen.queryByText(/远岸贸易/)).toBeNull();
  await user.click(button("重查业务时区"));
  await screen.findByText(/快照 2026-12-12 13:00:00.000 UTC/);
  expect(client.request.mock.calls.map(([url]) => url)).toEqual([
    "/context",
    "/context",
    "/catalogue",
    "/context",
    "/context",
    "/catalogue",
  ]);
});

test("撤权后旧时区请求成功或失败均不覆盖新用户，只保留新水印", async () => {
  for (const outcome of ["success", "failure"]) {
    const old = operator({ grants }),
      next = operator({ principal: "OP-2", authorizationVersion: "4", grants });
    let finish = () => {};
    old.request.mockReturnValueOnce(
      new Promise<ReturnType<typeof reply>>((resolve, reject) => {
        finish = () => (outcome === "success" ? resolve(reply(context)) : reject(Error()));
      }),
    );
    next.request
      .mockResolvedValueOnce(reply({ ...context, zone: "UTC" }))
      .mockResolvedValueOnce(reply(sample.catalogue));
    const view = render(<Operations access={old} />);
    expect(screen.getByRole("status")).toHaveTextContent("业务时区");
    view.rerender(<Operations access={next} />);
    await screen.findByText(/快照 .* UTC/);
    expect(old.request.mock.calls[0]?.[1]?.signal?.aborted).toBe(true);
    await act(async () => {
      finish();
    });
    expect(screen.getByText(/快照 .* UTC/)).toBeVisible();
    expect(view.container.querySelector(".ops-watermark")).toHaveAttribute(
      "data-stamp",
      "ORG1  /  OP-2",
    );
    expect(old.request).toHaveBeenCalledTimes(1);
    view.unmount();
  }
});

test("同主体旧请求晚到的成功与失败都不能改变新校验", async () => {
  for (const outcome of ["success", "failure"]) {
    const old = operator({ grants }),
      next = operator({ grants });
    let finish = () => {};
    old.request.mockReturnValueOnce(
      new Promise<ReturnType<typeof reply>>((resolve, reject) => {
        finish = () =>
          outcome === "success" ? resolve(reply({ ...context, revision: "10" })) : reject(Error());
      }),
    );
    next.request
      .mockResolvedValueOnce(reply({ ...context, zone: "UTC" }))
      .mockResolvedValueOnce(reply(sample.catalogue));
    const view = render(<Operations access={old} />);
    view.rerender(<Operations access={next} />);
    await screen.findByText(/快照 .* UTC/);
    await act(async () => finish());
    expect(screen.getByText(/快照 .* UTC/)).toBeVisible();
    view.unmount();
  }
});

test("只收回授权也须卸载已打开的详情与旧导航", async () => {
  const before = operator();
  before.request
    .mockResolvedValueOnce(reply(sample.catalogue))
    .mockResolvedValueOnce(reply(sample.cashPage));
  const after = operator({ grants: [] });
  const view = render(<Operations access={before} />);
  await userEvent.setup().click(button("资金登记与冲正"));
  await screen.findByText(/已核实收付/);
  view.rerender(<Operations access={after} />);
  expect(screen.queryByText(/已核实收付/)).toBeNull();
  expect(screen.getByText("暂无可用的运营模块")).toBeVisible();
  expect(after.request).not.toHaveBeenCalled();
});

test("对账和穿透的原批次按当时日切显示，历史时区不依赖当前显示设置", async () => {
  const client = operator({ grants: ["OPS_CONTEXT", ...all] });
  const asOf = "2026-12-12T16:01:00.123Z";
  const batch = { ...sample.batch, asOf, zone: context.zone };
  const list = {
    ...sample.batches,
    items: sample.batches.items.map((row) => ({ ...row, asOf, zone: context.zone })),
  };
  client.request
    .mockResolvedValueOnce(reply(sample.trace))
    .mockResolvedValueOnce(reply({ ...sample.trace, batch: { ...batch, zone: "Unknown/Where" } }));
  await expect(
    monitoring(client).trace(sample.trace.orderId, new AbortController().signal),
  ).resolves.toMatchObject({ orderId: sample.trace.orderId, batch: { zone: "UTC" } });
  await expect(
    monitoring(client).trace(sample.trace.orderId, new AbortController().signal),
  ).rejects.toThrow();
  const recon = operator({ grants: ["RECON_READ", ...wide] });
  recon.request
    .mockResolvedValueOnce(reply(list))
    .mockResolvedValueOnce(reply({ ...batch, zone: "UTC" }))
    .mockResolvedValueOnce(reply({ ...batch, asOf: context.asOf }))
    .mockResolvedValueOnce(reply(batch));
  const user = userEvent.setup();
  render(<Operations access={recon} />);
  for (let i = 0; i < 2; i++) {
    const retry = await screen.findByRole("button", { name: "重新查询" });
    expect(recon.request.mock.calls).toHaveLength(i + 2);
    await user.click(retry);
  }
  await screen.findByText(/证据截止.*2026-12-13 00:01:00.123 Asia\/Hong_Kong/);
  expect(button(/B-801/)).toHaveTextContent("2026-12-13");
  expect(recon.request.mock.calls.map(([path]) => path)).not.toContain("/context");
});

test("未决普通操作可浏览授权记录，确认表单全部锁定，只查原申请", async () => {
  const client = supervisor();
  const record = pending(client.profile, "operations");
  record.reserve("first-attempt", "parties");
  client.request
    .mockResolvedValueOnce(reply(context))
    .mockResolvedValueOnce(reply(sample.catalogue))
    .mockResolvedValueOnce(reply(sample.cashPage))
    .mockResolvedValueOnce(reply({}, 503));
  const user = userEvent.setup();
  render(<Operations access={client} />);
  await screen.findByRole("button", { name: /核对时区/ });
  expect(client.request).toHaveBeenCalledTimes(1);
  await user.click(button("对手方管理"));
  await screen.findByText(/原申请待核实/);
  expect(screen.queryByLabelText("新的授信额度")).toBeNull();
  await user.click(button("资金登记与冲正"));
  await screen.findByText(/已核实收付/);
  expect(screen.queryByLabelText("操作原因")).toBeNull();
  await user.click(button("查询原操作"));
  expect(await screen.findByText(/原操作号.*first-attempt/)).toBeVisible();
  expect(record.read()?.operationId).toBe("first-attempt");
  expect(client.request.mock.calls.map(([path]) => path)).toEqual([
    "/context",
    "/catalogue",
    "/cash-events",
    "/operations/first-attempt",
  ]);
});

test("二次确认默认焦点在返回修改，预览申请号与唯一写请求一致", async () => {
  const client = supervisor();
  client.request
    .mockResolvedValueOnce(reply(context))
    .mockResolvedValueOnce(reply(sample.catalogue))
    .mockRejectedValueOnce(Error());
  const user = userEvent.setup();
  render(<Operations access={client} />);
  fireEvent.change(await screen.findByLabelText("新的授信额度"), {
    target: { value: "2800000.00" },
  });
  fireEvent.change(screen.getByLabelText("操作原因"), { target: { value: "复核限额" } });
  await user.click(button("复核变更"));
  expect(button("返回修改")).toHaveFocus();
  const id = () =>
    within(screen.getByText("申请编号").parentElement as HTMLElement).getByText(/^[a-f0-9-]{36}$/)
      .textContent;
  const first = id();
  await user.keyboard("{Enter}");
  expect(client.request).toHaveBeenCalledTimes(2);
  await user.click(button("复核变更"));
  const second = id();
  expect(second).not.toBe(first);
  await user.click(button("确认变更"));
  expect(JSON.parse(client.request.mock.calls[2]?.[1]?.body ?? "{}").operationId).toBe(second);
  expect(client.request).toHaveBeenCalledTimes(3);
});
test("列表强制每页不超 200，过量响应不渲染", async () => {
  const client = operator();
  client.request.mockResolvedValueOnce(
    reply({ items: Array.from({ length: 201 }, () => 1), nextCursor: "" }),
  );
  render(
    <Queue
      path="/catalogue"
      filter={{}}
      limit={501}
      access={client}
      decode={(body) => body as { items: number[]; nextCursor: string }}
      check={() => {}}
    >
      {() => <p>错误数据</p>}
    </Queue>,
  );
  expect(await screen.findByRole("alert")).toBeVisible();
  expect(client.request.mock.calls[0]?.[1]?.query?.get("limit")).toBe("200");
  expect(screen.queryByText("错误数据")).toBeNull();
});

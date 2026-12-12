import * as wire from "@lpmm/contracts/operations";
import { pending } from "@lpmm/session/pending";
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, test, vi } from "vitest";
import examples from "../../../../test/fixtures/operations.json";
import { receipt } from "../../../../test/opsReceipts";
import { changed, checkPage } from "../../src/live/Catalogue";
import Operations from "../../src/live/Operations";
import { Remote } from "../../src/live/Remote";
import { operator, policyContext, reply, supervisor } from "../operator";

const button = (name: string | RegExp) => screen.getByRole("button", { name });
const catalogue = wire.catalogue(examples.catalogue);
const first = catalogue.items[0];
if (!first) throw new Error("缺少目录样例");
const row = first;
const pair = {
  ...row,
  resourceId: "PAIR_ENABLED-110000000000000000000000",
  section: "pairs",
  kind: "PAIR_ENABLED",
  value: "true",
  enabled: true,
  pair: "BTC/USDT",
  currency: "",
  partyId: "",
  options: ["true", "false"],
  used: "",
} as const;
const page = (...items: (typeof row)[]) => ({ ...catalogue, items, audit: [] });
const select = (label: string, value: string) =>
  fireEvent.change(screen.getByLabelText(label), { target: { value } });
afterEach(() => sessionStorage.clear());

test("目录受模块、类型、业务键、精度和允许值共同约束", () => {
  checkPage(page(row), "parties");
  checkPage(page(pair), "pairs");
  checkPage(page({ ...pair, value: "false" }), "pairs");
  checkPage(
    page({
      ...row,
      section: "positions",
      kind: "POSITION",
      resourceId: "POSITION-100000000000000000000000",
      value: "-0.01",
    }),
    "positions",
  );
  for (const broken of [
    page(row, row),
    page({ ...row, section: "risk" }),
    page({ ...row, kind: "PAIR_BPS" }),
    page({ ...row, kind: "PAIR_BPS", resourceId: "PAIR_BPS-100000000000000000000000" }),
    page({ ...row, value: "1.001" }),
  ])
    expect(() => checkPage(broken, "parties")).toThrow();
  for (const invalid of [
    { ...pair, value: "T" },
    { ...pair, options: [] },
  ])
    expect(() => checkPage(page(invalid), "pairs")).toThrow();
  expect(changed(pair, "true")).toBe(false);
  expect(changed(pair, "false")).toBe(true);
  expect(changed(pair, "1")).toBe(false);
  for (const amount of ["2500000", "5000000.01", "not a number", "1.000"])
    expect(changed(row, amount)).toBe(false);
  expect(changed(row, "5000000")).toBe(true);
  expect(changed({ ...row, minimum: "", maximum: "" }, "10000000")).toBe(true);
  expect(changed({ ...row, minimum: "2" }, "1")).toBe(false);
  expect(changed({ ...row, minimum: "0.001" }, "1")).toBe(false);
  expect(changed({ ...row, maximum: "9.123" }, "1")).toBe(false);
  const risk = wire.catalogue(
    page({
      ...row,
      pair: "BTC",
      section: "risk",
      kind: "LONG_LIMIT",
      resourceId: "LONG_LIMIT-111111111111111111111111",
      used: "-3",
    }),
  );
  expect(risk.items[0]?.pair).toBe("BTC");
  expect(wire.catalogue(page(pair)).items[0]?.pair).toBe("BTC/USDT");
});
test("内部只读可查六模块与审计，无授予读取权限时完全不发请求", async () => {
  const client = operator({ role: "ops-reader" }),
    user = userEvent.setup();
  client.request
    .mockResolvedValueOnce(reply(catalogue))
    .mockResolvedValueOnce(reply({ ...examples.audit, operationId: "bad" }))
    .mockResolvedValueOnce(reply({ ...examples.audit, currency: "" }));
  const view = render(<Operations access={client} />);
  await screen.findByText(/仅供核查/);
  expect(screen.queryByLabelText("新的授信额度")).toBeNull();
  const input = screen.getByLabelText("操作号");
  await user.type(input, "../");
  expect(button("查询操作号")).toBeDisabled();
  fireEvent.submit(input.closest("form") as HTMLFormElement);
  await user.clear(input);
  await user.type(input, "set-01");
  await user.click(button("查询操作号"));
  await user.click(await screen.findByRole("button", { name: "重新查询" }));
  expect(client.request.mock.calls.at(-1)?.[1]?.query?.get("operationId")).toBe("set-01");
  expect(screen.getAllByText(/操作记录 set-01/)).toHaveLength(2);
  client.request.mockResolvedValueOnce(reply(page()));
  await user.click(button("各项配置"));
  expect(screen.getByText(/暂无已授权的配置/)).toBeVisible();
  expect(client.request.mock.calls.at(-1)?.[1]?.query?.get("section")).toBe("settings");
  view.unmount();
  const none = operator({ grants: [], accounts: [] });
  render(<Operations access={none} />);
  expect(screen.getByText("暂无可用的运营模块")).toBeVisible();
  expect(none.request).not.toHaveBeenCalled();
});
test("配置变更复核后才提交，版本冲突重新查目录，不允许自动套用原变更", async () => {
  const client = supervisor(),
    user = userEvent.setup();
  const other = {
    ...row,
    resourceId: "DEPOSIT_LIMIT-100000000000000000000000",
    partyId: "",
    kind: "DEPOSIT_LIMIT",
    displayName: "备用额度",
  } as const;
  client.request
    .mockResolvedValueOnce(reply(policyContext))
    .mockResolvedValueOnce(reply(page({ ...row, minimum: "", maximum: "" }, other)))
    .mockResolvedValueOnce(reply(examples.issue, 409))
    .mockResolvedValueOnce(reply(page({ ...row, version: "19", value: "22.00" })));
  render(<Operations access={client} />);
  const field = "新的授信额度";
  await screen.findByLabelText(field);
  await user.click(button(/备用额度/));
  expect(screen.getByText(/仅供核查/)).toBeVisible();
  await user.click(button(/远岸贸易/));
  select(field, "1.123");
  expect(screen.getByRole("alert")).toBeVisible();
  expect(button("复核变更")).toBeDisabled();
  select(field, "3000000.00");
  select("操作原因", "更新\n额度");
  expect(button("复核变更")).toBeDisabled();
  select("操作原因", " 更新额度 ");
  await user.click(button("复核变更"));
  expect(client.request).toHaveBeenCalledTimes(2);
  await user.click(button("返回修改"));
  expect(screen.getByLabelText(field)).toHaveValue("3000000.00");
  await user.click(button("复核变更"));
  await user.click(button("确认变更"));
  expect(await screen.findByText(/版本已变化/)).toBeVisible();
  expect(await screen.findByLabelText(field)).toHaveValue("22.00");
  expect(client.request.mock.calls.map(([path]) => path)).toEqual([
    "/context",
    "/catalogue",
    "/configuration/changes",
    "/catalogue",
  ]);
  expect(JSON.parse(client.request.mock.calls[2]?.[1]?.body ?? "{}")).toEqual({
    operationId: expect.any(String),
    resourceId: "CREDIT_LIMIT-0da03369831c06c21d1e838b",
    expectedVersion: "18",
    value: "3000000.00",
    reason: "更新额度",
  });
});
test("游标翻页、禁用的净持仓和只读资源，重复游标必须拦截", async () => {
  const client = operator(),
    user = userEvent.setup();
  const firstPage = { ...page({ ...row, editable: false }), nextCursor: "P1" };
  client.request
    .mockResolvedValueOnce(reply(firstPage))
    .mockResolvedValueOnce(reply(firstPage))
    .mockResolvedValueOnce(reply(page()))
    .mockResolvedValueOnce(reply(firstPage))
    .mockResolvedValueOnce(
      reply(
        page({
          ...row,
          section: "positions",
          kind: "POSITION",
          resourceId: "POSITION-100000000000000000000000",
          value: "-1.00",
          used: "",
          enabled: false,
        }),
      ),
    );
  render(<Operations access={client} />);
  await user.click(await screen.findByRole("button", { name: "下一页" }));
  expect(client.request.mock.calls[1]?.[1]?.query?.get("cursor")).toBe("P1");
  await user.click(button("重新查询"));
  expect(button("下一页")).toBeDisabled();
  await user.click(button("上一页"));
  expect(button("上一页")).toBeDisabled();
  await user.click(button("持仓管理"));
  expect(screen.getByText(/仅供核查/)).toBeVisible();
});
test("交易开关未知时只显示原操作号，重载查空继续锁，查询成功后按原模块重载", async () => {
  const client = supervisor(["CONFIG_READ", "PAIR_ENABLED-110000000000000000000000"]),
    user = userEvent.setup();
  client.request
    .mockResolvedValueOnce(reply(policyContext))
    .mockResolvedValueOnce(reply(page()))
    .mockResolvedValueOnce(reply(page(pair)))
    .mockRejectedValueOnce(Error());
  const view = render(<Operations access={client} />);
  await screen.findByText(/当前模块暂无/);
  await user.click(button("币对管理"));
  await user.selectOptions(await screen.findByLabelText("新的交易开关"), "false");
  select("操作原因", "停用");
  await user.click(button("复核变更"));
  await user.click(button("确认变更"));
  expect(screen.getByText("操作结果待核实")).toBeVisible();
  const id = JSON.parse(client.request.mock.calls[3]?.[1]?.body ?? "{}").operationId;
  view.unmount();
  const revoked = operator();
  const lost = render(<Operations access={revoked} />);
  expect(screen.getByText(/原操作授权已失效/)).toBeVisible();
  expect(screen.queryByRole("button", { name: "查询原操作" })).toBeNull();
  expect(revoked.request).not.toHaveBeenCalled();
  lost.unmount();
  const restored = supervisor(["CONFIG_READ", pair.resourceId]);
  restored.request
    .mockResolvedValueOnce(reply(policyContext))
    .mockResolvedValueOnce(reply({ code: "NOT_FOUND", requestId: "r-1" }, 404))
    .mockResolvedValueOnce(
      reply({
        ...examples.changed,
        operationId: id,
        audit: {
          ...examples.audit,
          operationId: id,
          section: "pairs",
          resourceId: "PAIR_ENABLED-110000000000000000000000",
          kind: "PAIR_ENABLED",
          oldValue: "true",
          newValue: "false",
        },
      }),
    )
    .mockResolvedValueOnce(reply(page({ ...pair, value: "false" })));
  render(<Operations access={restored} />);
  expect(restored.request).toHaveBeenCalledTimes(1);
  await user.click(button("查询原操作"));
  await user.click(button("查询原操作"));
  expect(await screen.findByText(/已核实操作回执/)).toBeVisible();
  expect(restored.request.mock.calls.map(([path]) => path)).toEqual([
    "/context",
    `/operations/${id}`,
    `/operations/${id}`,
    "/catalogue",
  ]);
  expect(restored.request.mock.calls.at(-1)?.[1]?.query?.get("section")).toBe("pairs");
  expect(sessionStorage.length).toBe(0);
});
test("读取失败可重试，迟到响应不会重绘已离开的模块", async () => {
  const client = operator(),
    user = userEvent.setup();
  let accept: (value: ReturnType<typeof reply>) => void = () => {},
    reject: (error: Error) => void = () => {};
  client.request
    .mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          accept = resolve;
        }),
    )
    .mockImplementationOnce(
      () =>
        new Promise((_, fail) => {
          reject = fail;
        }),
    )
    .mockResolvedValueOnce(reply({}, 503))
    .mockResolvedValueOnce(reply(page()));
  render(<Operations access={client} />);
  await user.click(button("各项配置"));
  await user.click(button("价格梯"));
  await act(async () => {
    accept(reply(catalogue));
    reject(Error());
  });
  await user.click(button("重新查询"));
  expect(screen.getByText(/暂无已授权的配置/)).toBeVisible();
  expect(screen.queryByText("远岸贸易")).toBeNull();
});
test("损坏的本地操作指针与不可用存储会停止写入", async () => {
  const client = operator();
  const record = pending(client.profile, "operations");
  record.reserve("OP1", "parties");
  sessionStorage.setItem(String(sessionStorage.key(0)), "broken");
  const view = render(<Operations access={client} />);
  expect(screen.getByRole("alert")).toHaveTextContent("已暂停操作");
  view.unmount();
  sessionStorage.clear();
  record.reserve("OP2", "cash");
  render(<Operations access={client} />);
  sessionStorage.clear();
  await userEvent.setup().click(button("查询原操作"));
  expect(screen.getByRole("alert")).toHaveTextContent("已暂停操作");
  expect(client.request).not.toHaveBeenCalled();
});
test("不额外核验的读请求仍强制使用契约，组件卸载时取消原操作查询", async () => {
  const client = operator();
  client.request.mockResolvedValueOnce(reply(examples.audit));
  const view = render(
    <Remote path="/audit" access={client} decode={wire.audit}>
      {(item) => <span>{item.operationId}</span>}
    </Remote>,
  );
  expect(await screen.findByText("set-01")).toBeVisible();
  view.unmount();
  const store = pending(client.profile, "operations");
  store.reserve("OP", "cash");
  let accept: (value: ReturnType<typeof reply>) => void = () => {};
  client.request.mockImplementationOnce(
    () =>
      new Promise((resolve) => {
        accept = resolve;
      }),
  );
  const next = render(<Operations access={client} />);
  const query = button("查询原操作");
  act(() => {
    query.click();
    query.click();
  });
  await screen.findByText("正在核查操作回执…");
  expect(client.request).toHaveBeenCalledTimes(2);
  next.unmount();
  await act(async () => accept(reply({}, 404)));
  expect(client.request.mock.calls[1]?.[1]?.signal?.aborted).toBe(true);
  expect(store.read()?.operationId).toBe("OP");
});
test("原号确认运营资金回到资金页，登录入口按真实会话加载", async () => {
  const client = operator(),
    store = pending(client.profile, "operations");
  store.reserve("F1", "cash");
  client.request
    .mockResolvedValueOnce(reply(receipt("record", "F1")))
    .mockResolvedValueOnce(reply(examples.cashPage));
  const view = render(<Operations access={client} />);
  await userEvent.setup().click(button("查询原操作"));
  await waitFor(() => expect(client.request).toHaveBeenCalledTimes(2));
  expect(client.request.mock.calls[1]?.[0]).toBe("/cash-events");
  view.unmount();
  vi.spyOn(globalThis, "fetch").mockImplementation(
    async (url) =>
      new Response(
        JSON.stringify(
          url === "/ops/v1/session" ? { ...client.profile, csrf: "A".repeat(43) } : page(),
        ),
        { headers: { "Content-Type": "application/json" } },
      ),
  );
  document.body.innerHTML = '<div id="root"></div>';
  await act(async () => {
    await import("../../src/live");
  });
  expect(await screen.findByText("操作审计")).toBeVisible();
});

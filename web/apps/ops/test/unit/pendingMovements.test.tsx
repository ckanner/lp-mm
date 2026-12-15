import type { PendingItem, PendingLeg } from "@lpmm/contracts/movements";
import { act, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import { context } from "../../../../test/paymentExamples";
import Operations from "../../src/live/Operations";
import { PendingMovements } from "../../src/live/PendingMovements";
import { operator, reply } from "../operator";

const reads = ["OPS_CONTEXT", "CASH_READ", "REGISTRY_READ"];
const grants = [...reads, "LEDGER_venue-usdt", "LEDGER_suspense"];
const all = [...reads, "OPS_ALL_PARTIES", "OPS_ALL_ACCOUNTS"];
const party = "client-1";
const accounts = [{ id: party, internal: false, name: "示例客户" }];
const asOf = "2021-01-03T01:00:00.123Z";
const recordedAt = "2021-01-03T00:00:00.000Z";
const before = "2021-01-02T23:59:57.001Z";
const id = (digit: string) => `P-${digit.repeat(32)}`;
const incoming: PendingLeg = {
  legId: "in",
  externalId: "spot",
  ledgerKey: "venue-usdt",
  occurredAt: before,
  amount: "3503.5",
  currency: "USDT",
  channel: "ETHEREUM",
  network: "ETHEREUM",
};
const deposit: PendingItem = {
  pendingId: id("b"),
  recordedAt,
  party,
  kind: "RECEIPT",
  legs: [incoming],
};
const debit: PendingLeg = {
  ...incoming,
  legId: "out",
  externalId: "bank",
  ledgerKey: "bank-hkd",
  amount: "-54670.2",
  currency: "HKD",
  channel: "local",
  network: "",
};
const credit: PendingLeg = {
  ...debit,
  legId: "in",
  amount: "7009",
  currency: "USD",
  ledgerKey: "bank-usd",
  occurredAt: "2021-01-02T23:59:59.002Z",
};
const exchange: PendingItem = {
  pendingId: id("c"),
  recordedAt,
  party: "",
  kind: "EXCHANGE",
  legs: [debit, credit],
};
const page = (items: readonly PendingItem[], nextCursor = "") => ({ asOf, items, nextCursor });
const button = (name: string) => screen.getByRole("button", { name });
const click = (name: string) => fireEvent.click(button(name));
const fill = (name: string, value: string) =>
  fireEvent.change(screen.getByLabelText(name), { target: { value } });
const note = (digit: string) => screen.queryByText(new RegExp(id(digit)));
const pending = "/movements/pending";

function delayedReply() {
  type Reply = ReturnType<typeof reply>;
  let deliver: (value: Reply) => void;
  const promise = new Promise<Reply>((resolve) => {
    deliver = resolve;
  });
  return { promise, resolve: (value: Reply) => deliver(value) };
}

async function open(writable = false) {
  const access = operator({
    organization: context.entity,
    accounts,
    role: writable ? "operator" : "ops-reader",
    grants: writable ? [...all, "CASH_REGISTER"] : grants,
  });
  access.request.mockImplementation(async (path, options) => {
    if (path === "/context") return reply(context);
    if (path === "/cash-events")
      return reply({ asOf, revision: "1", sources: [], journal: [], nextCursor: "" });
    if (path === "/movements") return reply(page([]));
    if (path === pending)
      return reply(
        page(writable && !options?.query?.has("party") ? [exchange, deposit] : [deposit]),
      );
    throw new Error("意料外请求");
  });
  const view = render(<Operations access={access} />);
  await screen.findByText(/已核实收付/);
  click("资金业务登记");
  await screen.findByText(/暂无符合条件的已登记业务/);
  expect(access.request.mock.calls.some(([path]) => path === pending)).toBe(false);
  click("待核对");
  await screen.findByText(new RegExp(id("b")));
  return { access, ...view };
}

afterEach(() => {
  vi.useRealTimers();
});

test("待核对逐组展示，显示导入与各腿发生时间；筛选、切换只发授权读取", async () => {
  const { access } = await open(true);
  expect(screen.queryByText("新增登记")).toBeNull();
  const rows = screen.getAllByRole("article");
  expect(rows).toHaveLength(2);
  if (!rows[0]) throw new Error("未找到换汇组");
  const fx = within(rows[0]);
  expect(fx.getByRole("heading")).toHaveTextContent("换汇 · 自有");
  expect(rows[0]).toHaveTextContent("导入于 2021-01-03 08:00:00.000 Asia/Hong_Kong");
  expect(rows[0]).toHaveTextContent("转出 -54,670.2 HKD");
  expect(rows[0]).toHaveTextContent("转入 7,009 USD");
  expect(rows[0]).toHaveTextContent("银行 · local");
  expect(rows[0]).toHaveTextContent("我方账户 bank · 账本 bank-usd");
  expect(rows[0]).toHaveTextContent("发生于 2021-01-03 07:59:57.001 Asia/Hong_Kong");
  expect(rows[0]).toHaveTextContent("发生于 2021-01-03 07:59:59.002 Asia/Hong_Kong");
  expect(rows[1]).toHaveTextContent(party);
  expect(rows[1]).toHaveTextContent("链上 · ETHEREUM");
  expect(rows[1]).toHaveTextContent("转入 3,503.5 USDT");
  fill("客户编号", ` ${party} `);
  expect(note("c")).toBeNull();
  expect(screen.getByText("筛选已更改，请查询待核对。")).toBeVisible();
  fill("资金类型", "RECEIPT");
  fill("资金币种", "USDT");
  fill("导入起时（含）", "2021-01-03T08:00");
  fill("导入止时（不含）", "2021-01-03T08:00");
  expect(button("查询待核对")).toBeDisabled();
  fill("导入止时（不含）", "2021-01-03T08:01");
  click("查询待核对");
  await screen.findByText(new RegExp(id("b")));
  expect(note("c")).toBeNull();
  click("查看已登记");
  await screen.findByText(/暂无符合条件的已登记业务/);
  expect(button("新增登记")).toBeVisible();
  expect(access.request.mock.calls.map(([path]) => path)).toEqual([
    "/context",
    "/cash-events",
    "/movements",
    pending,
    pending,
    "/movements",
  ]);
  const queries = access.request.mock.calls.filter(([path]) => path === pending);
  expect(queries.map(([, options]) => Object.fromEntries(options?.query ?? []))).toEqual([
    { limit: "50" },
    {
      kind: "RECEIPT",
      party,
      currency: "USDT",
      from: recordedAt,
      until: "2021-01-03T00:01:00.000Z",
      limit: "50",
    },
  ]);
  expect(access.request.mock.calls.every(([, options]) => options?.body === undefined)).toBe(true);
});

test("限域只读用户不能查询其他客户，撤权立即卸载在途请求", async () => {
  const { access, rerender } = await open();
  fill("客户编号", "other");
  expect(button("查询待核对")).toBeDisabled();
  fill("客户编号", party);
  const late = delayedReply();
  access.request.mockReturnValueOnce(late.promise);
  click("查询待核对");
  expect(note("b")).toBeNull();
  const signal = access.request.mock.calls.at(-1)?.[1]?.signal;
  expect(signal?.aborted).toBe(false);
  const revoked = operator({
    role: "ops-reader",
    authorizationVersion: "4",
    grants: ["OPS_CONTEXT"],
  });
  rerender(<Operations access={revoked} />);
  expect(signal?.aborted).toBe(true);
  await act(() => late.resolve(reply(page([deposit]))));
  expect(screen.queryByText("资金业务登记")).toBeNull();
  expect(note("b")).toBeNull();
  expect(revoked.request).not.toHaveBeenCalled();
});

test("授权相近账本不能读本金户，页内出现一组越权即拒收整页", async () => {
  const access = operator({ grants: [...grants, "LEDGER_other-usdt-2"], accounts });
  const hidden = {
    ...deposit,
    pendingId: id("a"),
    legs: [{ ...incoming, ledgerKey: "other-usdt" }],
  };
  access.request.mockResolvedValue(reply(page([deposit, hidden])));
  render(<PendingMovements access={access} filter={{}} />);
  expect(await screen.findByRole("alert")).toHaveTextContent("未取得可核实");
  expect(screen.queryByRole("article")).toBeNull();
});

test("客户权限仍有效但移除本金户后立即隐藏原记录，重查不能恢复", async () => {
  const { access, rerender } = await open();
  expect(note("b")).toBeVisible();
  const profile = { ...access.profile, grants: [...reads, "LEDGER_suspense"] };
  rerender(<Operations access={{ ...access, profile }} />);
  expect(note("b")).toBeNull();
  await screen.findByText(/已核实收付/);
  click("资金业务登记");
  await screen.findByText(/暂无符合条件的已登记业务/);
  click("待核对");
  expect(await screen.findByRole("alert")).toHaveTextContent("未取得可核实");
  expect(note("b")).toBeNull();
  expect(access.request.mock.calls.filter(([path]) => path === pending)).toHaveLength(2);
});

test("已过期或缺读权不发请求，到期时清除已有记录", async () => {
  vi.useFakeTimers();
  vi.setSystemTime(Date.parse(asOf));
  const until = new Date(Date.now() + 150).toISOString();
  const access = operator({ grants, accounts, expiresAt: until });
  access.request.mockResolvedValue(reply(page([deposit])));
  const view = render(<PendingMovements access={access} filter={{}} />);
  await act(async () => {
    await vi.advanceTimersByTimeAsync(149);
  });
  expect(note("b")).toBeVisible();
  await act(async () => {
    await vi.advanceTimersByTimeAsync(1);
  });
  expect(note("b")).toBeNull();
  expect(screen.getByRole("alert")).toHaveTextContent("授权已失效");
  view.unmount();
  render(<PendingMovements access={access} filter={{}} />);
  expect(access.request).toHaveBeenCalledTimes(1);
  const denied = operator({ grants: ["CASH_READ"] });
  render(<PendingMovements access={denied} filter={{}} />);
  expect(denied.request).not.toHaveBeenCalled();
});

test("同一次读取的授权已变更时拒绝迟到响应", async () => {
  const access = operator({ grants, accounts });
  const late = delayedReply();
  access.request.mockReturnValueOnce(late.promise);
  render(<PendingMovements access={access} filter={{}} />);
  Object.assign(access.profile, { authorizationVersion: "17" });
  await act(() => late.resolve(reply(page([deposit]))));
  expect(note("b")).toBeNull();
  expect(screen.getByRole("alert")).toHaveTextContent("未取得可核实");
});

test("币种匹配其中一腿仍显示全组，双腿同币划转待查不预判登记结果", async () => {
  const access = operator({ grants: all });
  const topup = {
    ...exchange,
    kind: "TOP_UP" as const,
    pendingId: id("a"),
    legs: [debit, { ...credit, currency: "HKD", amount: "54670.2", ledgerKey: "another" }],
  };
  access.request.mockResolvedValue(reply(page([exchange, topup])));
  render(<PendingMovements access={access} filter={{ currency: "HKD" }} />);
  await screen.findByText(new RegExp(id("a")));
  expect(screen.getByText(/7,009 USD/)).toBeVisible();
  expect(screen.getByText(/回补 CEX/)).toBeVisible();
});

test("同一导入毫秒按核对号倒序翻页，冲突清除旧页并按相同条件重读首页", async () => {
  const access = operator({ grants: all });
  const first = reply(page([exchange], "after-c"));
  access.request
    .mockResolvedValueOnce(first)
    .mockResolvedValueOnce(reply(page([deposit])))
    .mockResolvedValueOnce(first)
    .mockResolvedValueOnce(reply({ code: "VERSION_CONFLICT", requestId: "read-4" }, 409))
    .mockResolvedValueOnce(reply(page([])));
  render(<PendingMovements access={access} filter={{ from: before }} />);
  await screen.findByText(new RegExp(id("c")));
  click("下一页");
  expect(note("c")).toBeNull();
  await screen.findByText(new RegExp(id("b")));
  expect(button("下一页")).toBeDisabled();
  click("上一页");
  await screen.findByText(new RegExp(id("c")));
  click("下一页");
  expect(await screen.findByRole("alert")).toHaveTextContent("待核对记录已变化");
  expect(screen.queryByRole("article")).toBeNull();
  expect(screen.queryByText("下一页")).toBeNull();
  click("重读首页");
  await screen.findByText("暂无符合条件的待核对收付。");
  const query = { limit: "50", from: before };
  const next = { ...query, cursor: "after-c" };
  expect(
    access.request.mock.calls.map(([, options]) => Object.fromEntries(options?.query ?? [])),
  ).toEqual([query, next, query, next, query]);
});

const older = { ...deposit, recordedAt: before };
test.each([
  ["游标重复", page([older], "start")],
  ["核对号跨页重复", page([{ ...older, pendingId: exchange.pendingId }])],
  ["导入时刻相同但核对号返前", page([{ ...deposit, pendingId: id("d") }])],
  ["快照变化", { ...page([older]), asOf: recordedAt }],
  ["旧游标返回空页", page([])],
])("次页拒绝%s，清除本页与旧页", async (_reason, data) => {
  const access = operator({ grants: all });
  access.request
    .mockResolvedValueOnce(reply(page([exchange], "start")))
    .mockResolvedValueOnce(reply(data));
  render(<PendingMovements access={access} filter={{}} />);
  await screen.findByText(new RegExp(id("c")));
  click("下一页");
  expect(await screen.findByRole("alert")).toHaveTextContent("未取得可核实");
  expect(screen.queryByRole("article")).toBeNull();
  expect(button("重读首页")).toBeEnabled();
});

test.each([
  ["有后页的空首页", page([], "after")],
  ["未授权的自有业务", page([exchange])],
  ["非授权客户", page([{ ...deposit, party: "other" }])],
  ["授权到期之后的快照", { ...page([deposit]), asOf: "9999-01-01T00:00:00.000Z" }],
  ["导入晚于快照", { ...page([deposit]), asOf: before }],
  ["发生晚于导入", page([{ ...deposit, legs: [{ ...incoming, occurredAt: asOf }] }])],
  ["同页复用核对号", page([deposit, older])],
  ["按错误时间排序", page([{ ...older, pendingId: id("a") }, deposit])],
  ["原件标识混入", { ...page([deposit]), items: [{ ...deposit, proof: "untrusted" }] }],
  ["入账方向不符", page([{ ...deposit, legs: [{ ...incoming, amount: "-3503.5" }] }])],
  ["通道和链不符", page([{ ...deposit, legs: [{ ...incoming, channel: "BITCOIN" }] }])],
])("待核对拒收%s且不显示不完整结果", async (_reason, result) => {
  const access = operator({ grants, accounts });
  access.request.mockResolvedValue(reply(result));
  render(<PendingMovements access={access} filter={{}} />);
  await screen.findByRole("alert");
  expect(screen.queryByRole("article")).toBeNull();
  expect(document.body).not.toHaveTextContent("untrusted");
});

test.each([
  ["kind", "DELIVERY"],
  ["party", "other"],
  ["currency", "HKD"],
  ["from", asOf],
  ["until", recordedAt],
])("拒收超出 %s 筛选的记录", async (key, value) => {
  const access = operator({ grants: all });
  access.request.mockResolvedValue(reply(page([deposit])));
  render(<PendingMovements access={access} filter={{ [key]: value }} />);
  await screen.findByRole("alert");
  expect(screen.queryByRole("article")).toBeNull();
});

test("只在本页精确核对完整编号，同额同户也不混选，翻页清空且不外发编号", async () => {
  const access = operator({ grants, accounts });
  const twin = { ...deposit, pendingId: id("a") };
  access.request
    .mockResolvedValueOnce(reply(page([deposit, twin], "next")))
    .mockResolvedValueOnce(reply(page([{ ...deposit, pendingId: id("0") }])));
  render(<PendingMovements access={access} filter={{}} />);
  const find = "在本页查核对号";
  const clear = "显示本页全部";
  await screen.findByLabelText(find);
  expect(button(clear)).toBeDisabled();
  expect(screen.getAllByRole("article")).toHaveLength(2);
  for (const value of [id("b").slice(0, -1), `${id("b")}0`, id("B")]) {
    fill(find, value);
    expect(screen.getByRole("status")).toHaveTextContent("请输入完整核对号");
    expect(screen.queryByRole("article")).toBeNull();
  }
  fill(find, id("0"));
  expect(screen.getByRole("status")).toHaveTextContent("本页没有匹配项");
  expect(screen.queryByRole("article")).toBeNull();
  fill(find, id("a"));
  expect(screen.getByRole("article")).toHaveTextContent(id("a"));
  expect(screen.getByRole("status")).toHaveTextContent("本页匹配 1 组");
  expect(note("b")).toBeNull();
  click(clear);
  expect(screen.getAllByRole("article")).toHaveLength(2);
  fill(find, id("b"));
  expect(screen.getByRole("article")).toHaveTextContent(id("b"));
  expect(access.request).toHaveBeenCalledTimes(1);
  click("下一页");
  expect(await screen.findByLabelText(find)).toHaveValue("");
  expect(screen.getByRole("article")).toHaveTextContent(id("0"));
  expect(access.request).toHaveBeenCalledTimes(2);
  expect(access.request.mock.calls[1]?.[1]?.query?.toString()).toBe("limit=50&cursor=next");
});

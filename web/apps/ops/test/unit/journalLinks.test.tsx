import * as wire from "@lpmm/contracts/books";
import { fireEvent, render, screen } from "@testing-library/react";
import { expect, test } from "vitest";
import {
  cash,
  context,
  corrected,
  grants,
  initialDeposit,
  proof,
  reason,
  rebooked,
  reversal,
  voided,
} from "../../../../test/bookExamples";
import book from "../../../../test/fixtures/books.json";
import pg from "../../../../test/fixtures/journal-links.json";
import { checkJournal, linkKey } from "../../src/live/books";
import Operations from "../../src/live/Operations";
import { operator, reply } from "../operator";

const read = () =>
  operator({
    role: "ops-reader",
    organization: context.entity,
    grants: ["OPS_CONTEXT", "OPS_ALL_PARTIES", "OPS_ALL_ACCOUNTS", "JOURNAL_READ"],
  });
const cursor = (end: number) => `L.${end}.${"c".repeat(64)}`;
const links = Array.from({ length: 103 }, (_, n) => ({
  type: "ORDER",
  reference: `O${1001 + n}`,
  party: "client",
}));
const part = (start: number, count = 103) => ({
  ...book.journal,
  links: links.slice(start, Math.min(count, start + 50)),
  linkCount: count,
  ...(start + 50 < count ? { nextLinkCursor: cursor(start + 50) } : {}),
});
const first = part(0),
  middle = part(50),
  last = part(100);
const click = async (name: string | RegExp) =>
  fireEvent.click(await screen.findByRole("button", { name }));
const page = (row: unknown, nextCursor = "") => ({ ...book.journals, items: [row], nextCursor });

test("旧动作单页兼容乱序，禁止截断超过 50 条的关联或用无计数游标混入", () => {
  const actor = read();
  const check = (row: unknown) => checkJournal(wire.journal(row), actor);
  check({ ...book.journal, links: links.slice(0, 50).reverse() });
  expect(() => check({ ...book.journal, links: links.slice(0, 51) })).toThrow();
  expect(() => check({ ...book.journal, nextLinkCursor: cursor(50) })).toThrow();
});
test("长关联清点总数、首屏长度、C 序及真实游标格式", () => {
  const actor = read();
  const check = (row: unknown) => checkJournal(wire.journal(row), actor);
  check(first);
  check({ ...first, linkCount: 51 });
  check({ ...first, linkCount: 2147483647 });
  for (const linkCount of [0, 50, 51.1, 2147483648, "103", null])
    expect(() => wire.journal({ ...first, linkCount })).toThrow();
  for (const invalidSize of [49, 51])
    expect(() =>
      check({
        ...first,
        links: links.slice(0, invalidSize),
        nextLinkCursor: cursor(invalidSize),
      }),
    ).toThrow();
  for (const nextLinkCursor of [
    null,
    undefined,
    "",
    cursor(51),
    cursor(50).toUpperCase(),
    cursor(0),
    `${cursor(50)}0`,
    cursor(50).replace(".50.", ".050."),
    "L.50.unsafe",
  ])
    expect(() => check({ ...first, nextLinkCursor })).toThrow();
  for (const invalid of [
    [],
    links.slice(0, 49),
    links.slice(0, 51),
    [...first.links].reverse(),
    [...links.slice(0, 49), links[48]],
  ])
    expect(() => check({ ...first, links: invalid })).toThrow();
});

test("大单关联翻组不丢原件或冲正入口，按对方凭证定位", async () => {
  for (const [item, title, target] of [
    [corrected, "查看冲正凭证 J-CASH-8", "J-CASH-8"],
    [
      {
        ...cash,
        id: "J-CASH-8",
        kind: "REVERSAL",
        source: "CORRECTION",
        reversible: false,
        blockedReason: "REVERSAL",
        reverses: cash.id,
      },
      "查看原凭证 J-CASH-6",
      cash.id,
    ],
  ] as const) {
    const access = read();
    const details = (at: number) => ({
      ...part(at, 53),
      ...item,
      links: links.slice(at, 53).slice(0, 50),
    });
    const seen: string[] = [];
    access.request.mockImplementation(async (path, req) => {
      if (path === "/context") return reply(context);
      const next = req?.query?.get("cursor");
      if (path === "/journals") {
        if (req?.query?.get("referenceType") === "JOURNAL") {
          seen.push(req.query.get("reference") ?? "");
          return reply({ ...book.journals, items: [] });
        }
        return reply(page(details(0)));
      }
      return reply(details(next ? 50 : 0));
    });
    const view = render(<Operations access={access} />);
    await click(new RegExp(item.id));
    expect(await screen.findByText("关联 1–50 / 53")).toBeVisible();
    expect(screen.getByRole("button", { name: title })).toHaveAccessibleDescription(/清除当前筛选/);
    await click("下一组关联");
    expect(await screen.findByText("关联 51–53 / 53")).toBeVisible();
    expect(
      screen.getByRole("region", { name: "本组关联编号" }).querySelectorAll("button"),
    ).toHaveLength(3);
    await click(title);
    expect(seen).toEqual([target]);
    view.unmount();
  }
});

test("上下游分组翻页始终保留当前流水筛选和列表游标", async () => {
  const access = read();
  const calls: string[] = [];
  access.request.mockImplementation(async (path, req) => {
    if (path === "/context") return reply(context);
    const id = req?.query?.get("cursor");
    calls.push(`${path}?${req?.query}`);
    if (path === "/journals")
      return reply(id ? { ...book.journals, items: [] } : page(first, "row-2"));
    return reply(!id ? first : id === cursor(50) ? middle : last);
  });
  render(<Operations access={access} />);
  await click(/J-5/);
  expect(await screen.findByText("关联 1–50 / 103")).toBeVisible();
  expect(screen.getByRole("region", { name: "本组关联编号" })).toHaveAttribute("tabindex", "0");
  expect(screen.getByRole("button", { name: "上一组关联" })).toBeDisabled();
  await click("下一组关联");
  expect(await screen.findByText("关联 51–100 / 103")).toBeVisible();
  expect(screen.getByRole("button", { name: "下一组关联" })).toHaveFocus();
  expect(screen.queryByText(/O1001/)).toBeNull();
  await click("下一组关联");
  expect(await screen.findByText("关联 101–103 / 103")).toBeVisible();
  expect(screen.getByRole("button", { name: "上一组关联" })).toHaveFocus();
  expect(screen.getByRole("button", { name: "下一组关联" })).toBeDisabled();
  await click("上一组关联");
  await screen.findByText("关联 51–100 / 103");
  expect(screen.getByRole("button", { name: "上一组关联" })).toHaveFocus();
  await click("上一组关联");
  await screen.findByText("关联 1–50 / 103");
  expect(screen.getByRole("button", { name: "下一组关联" })).toHaveFocus();
  await click("下一页");
  await screen.findByText("当前条件下暂无记账动作。");
  expect(calls).toEqual([
    "/journals?limit=200",
    "/journals/J-5?",
    `/journals/J-5?cursor=${cursor(50)}`,
    `/journals/J-5?cursor=${cursor(100)}`,
    `/journals/J-5?cursor=${cursor(50)}`,
    "/journals/J-5?",
    "/journals?limit=200&cursor=row-2",
  ]);
  expect(access.request.mock.calls.every(([, req]) => !req?.body)).toBe(true);
});
function watermark(row: wire.Journal) {
  const final = row.links.at(-1);
  if (!final) throw new Error("缺明细样例");
  return linkKey(final);
}
const header = wire.journal(pg.first);
const path = `/journals/${header.id}`;
const pageOf = (row: unknown) => ({ ...page(row), asOf: header.at });

test("分组按字段和 ASCII 顺序核对，前缀、同号不同机构及完整末组不丢失", () => {
  const actor = read();
  const check = (row: unknown, offset = 0, last = "") =>
    checkJournal(wire.journal(row), actor, offset, last);
  const prior = watermark(header);
  check(header);
  check(pg.last, 50, prior);
  const ties = [
    { type: "CLIENT_ORDER", reference: "A", party: "B" },
    { type: "CLIENT_ORDER", reference: "A", party: "a" },
    { type: "CLIENT_ORDER", reference: "A.", party: "A" },
    { type: "CLIENT_ORDER", reference: "Z", party: "" },
    { type: "CLIENT_ORDER", reference: "a", party: "" },
  ];
  check({ ...first, links: [...ties, ...first.links.slice(ties.length)] });
  expect(() =>
    check({ ...first, links: [...ties.reverse(), ...first.links.slice(ties.length)] }),
  ).toThrow();
  check(part(50, 100), 50, watermark(wire.journal(first)));
  const repeated = header.links.at(-1);
  for (const row of [
    { ...pg.last, links: [repeated, ...pg.last.links.slice(1)] },
    { ...pg.last, links: [header.links[0], ...pg.last.links.slice(1)] },
    { ...pg.last, links: [...pg.last.links].reverse() },
    { ...pg.last, links: pg.last.links.slice(0, 2) },
    { ...pg.last, links: [...pg.last.links, ...pg.last.links] },
    { ...pg.last, links: [] },
    { ...pg.last, nextLinkCursor: cursor(53) },
    { ...pg.last, linkCount: undefined },
  ])
    expect(() => check(row, 50, prior)).toThrow();
  expect(() =>
    check({ ...middle, nextLinkCursor: cursor(50) }, 50, watermark(wire.journal(first))),
  ).toThrow();
  expect(() => check({ ...last, linkCount: 100, links: [] }, 100, "")).toThrow();
});

test("初次详情严格绑定列表中的原始关联、版本和冲正资格，陈旧列表按原条件重读", async () => {
  const access = read();
  const changed = header.links.map((item, index) =>
    index === 0 ? { ...item, reference: "client-order-0" } : item,
  );
  const queries: unknown[] = [];
  const replies = [
    { ...header, links: changed },
    { ...header, linkCount: 54 },
    { ...header, nextLinkCursor: cursor(50) },
    { ...header, blockedReason: "RESERVED" },
    {
      ...header,
      status: "REVERSED",
      version: "2",
      reversedBy: "J-CASH-30",
      blockedReason: "ALREADY_REVERSED",
    },
    header,
  ];
  access.request.mockImplementation(async (p, options) => {
    if (p === "/context") return reply(context);
    if (p === "/journals") {
      queries.push(Object.fromEntries(options?.query ?? []));
      return reply(pageOf(header));
    }
    return reply(replies.shift());
  });
  render(<Operations access={access} />);
  await screen.findByText(header.id);
  fireEvent.change(screen.getByLabelText("动作类型"), { target: { value: "RECEIPT" } });
  await click("查询首页");
  for (let i = 0; i < 5; i++) {
    await click(/J-CASH-4/);
    await screen.findByText(/未取得可核实/);
    expect(screen.queryByRole("region", { name: "记账明细" })).toBeNull();
    expect(screen.queryByRole("button", { name: "下一组关联" })).toBeNull();
    await click("重读流水列表");
  }
  await click(/J-CASH-4/);
  await screen.findByText("关联 1–50 / 53");
  expect(queries).toEqual([{ limit: "200" }, ...Array(6).fill({ limit: "200", kind: "RECEIPT" })]);
  expect(access.request.mock.calls.filter(([p]) => p === path)).toHaveLength(6);
});
test("关联续页的授权丢失、漂移、漏项或重复均撤下历史明细，只准手动重读首组", async () => {
  const access = read();
  const newCursor = cursor(50);
  const repeated = header.links.at(-1);
  const changed = pg.last.entries.map((x) => ({ ...x, ledgerKey: "other" }));
  const invalid = [
    reply({ code: "VERSION_CONFLICT", requestId: "R-1" }, 409),
    reply({ code: "FORBIDDEN", requestId: "R-2" }, 403),
    reply({ ...pg.last, links: [repeated, ...pg.last.links.slice(1)] }),
    reply({ ...pg.last, entries: changed }),
    reply({ ...pg.last, linkCount: 52, links: pg.last.links.slice(0, 2) }),
    reply({ ...pg.last, id: "J-CASH-1" }),
    reply({ ...pg.last, blockedReason: "RESERVED" }),
    reply({
      ...pg.last,
      status: "REVERSED",
      version: "2",
      reversedBy: "J-CASH-30",
      blockedReason: "ALREADY_REVERSED",
    }),
  ];
  const calls: unknown[] = [];
  const replies = [...invalid];
  let fresh = false;
  access.request.mockImplementation(async (p, options) => {
    if (p === "/context") return reply(context);
    if (p === "/journals") return reply(pageOf(header));
    const query = Object.fromEntries(options?.query ?? []);
    calls.push([p, query]);
    if (!query.cursor) return reply(fresh ? { ...header, nextLinkCursor: newCursor } : header);
    return replies.shift() ?? reply(pg.last);
  });
  render(<Operations access={access} />);
  await click(/J-CASH-4/);
  for (let i = 0; i < invalid.length; i++) {
    await screen.findByText("关联 1–50 / 53");
    await click("下一组关联");
    const error = await screen.findByRole("alert");
    expect(error).toHaveTextContent(i === 0 ? "原动作或关联版本已变化" : "未取得可核实");
    expect(screen.queryByRole("region", { name: "记账明细" })).toBeNull();
    expect(screen.queryByText(/Q7/)).toBeNull();
    expect(calls).toHaveLength(2 * (i + 1));
    expect(calls.slice(-2)).toEqual([
      [path, {}],
      [path, { cursor: header.nextLinkCursor }],
    ]);
    await click("重读首组关联");
  }
  await screen.findByText("关联 1–50 / 53");
  await click("下一组关联");
  await screen.findByText("关联 51–53 / 53");
  expect(screen.getByText(/报价.*Q9/)).toBeVisible();
  expect(screen.queryByRole("button", { name: "复核原动作冲正" })).toBeNull();
  fresh = true;
  await click("上一组关联");
  await screen.findByRole("button", { name: "重读流水列表" });
  expect(access.request.mock.calls.every(([, options]) => !options?.body)).toBe(true);
});

test("冲正依据仍核对整笔原动作。切关联页清除在编草稿，末组不将分页字段写入命令", async () => {
  const access = operator({ organization: context.entity, grants: ["OPS_CONTEXT", ...grants] });
  const original = { ...cash, links: first.links, linkCount: 51, nextLinkCursor: cursor(50) };
  const tail = { ...cash, links: links.slice(50, 51), linkCount: 51 };
  const writes: unknown[] = [];
  access.request.mockImplementation(async (p, options) => {
    if (p === "/context") return reply(context);
    if (p === "/cash-events") return reply({}, 404);
    if (p === "/journals") return reply(page(original));
    if (p === "/reversals") {
      const body = JSON.parse(String(options?.body)),
        operationId = body.operationId;
      writes.push(body);
      return reply({
        ...reversal,
        operationId,
        journal: { ...reversal.journal, operationId },
        audit: { ...reversal.audit, operationId },
      });
    }
    return reply(options?.query?.has("cursor") ? tail : original);
  });
  render(<Operations access={access} />);
  await click("流水与追踪");
  await click(/J-CASH-6/);
  const set = (key: string, value: string) =>
    fireEvent.change(screen.getByLabelText(key), { target: { value } });
  await screen.findByText("关联 1–50 / 51");
  set("更正凭据编号", "initial");
  set("操作原因", "草稿");
  await click("下一组关联");
  await screen.findByText("关联 51–51 / 51");
  expect(screen.getByLabelText("更正凭据编号")).toHaveValue("");
  expect(screen.getByLabelText("操作原因")).toHaveValue("");
  set("更正凭据编号", proof);
  set("操作原因", reason);
  await click("复核原动作冲正");
  expect(screen.getAllByText(/借.*cash/)).toHaveLength(2);
  expect(screen.getAllByText(/贷.*deposit/)).toHaveLength(2);
  expect(writes).toEqual([]);
  await click("确认原动作冲正");
  await screen.findByText(/已核实操作回执/);
  expect(writes).toEqual([
    { journalId: cash.id, expectedVersion: "1", operationId: expect.any(String), proof, reason },
  ]);
});
test("关联明细迟到时不从筛选框抢回键盘焦点", async () => {
  const access = read();
  let ready = () => {};
  const pending = new Promise<void>((resolve) => {
    ready = resolve;
  });
  access.request.mockImplementation(async (p, options) => {
    if (p === "/context") return reply(context);
    if (p === "/journals") return reply(pageOf(header));
    if (!options?.query?.has("cursor")) return reply(header);
    await pending;
    return reply(pg.last);
  });
  render(<Operations access={access} />);
  await click(/J-CASH-4/);
  await click("下一组关联");
  const control = screen.getByLabelText("动作类型");
  control.focus();
  ready();
  await screen.findByText("关联 51–53 / 53");
  expect(control).toHaveFocus();
});

test("重登按更正前凭证追溯时清空客户，核销和冲正链接不得误标为重登", async () => {
  const access = read();
  const queries: Record<string, string>[] = [];
  const allocated = {
    ...book.journal,
    kind: "ALLOCATION",
    source: "SETTLEMENT",
    links: [
      { type: "JOURNAL", reference: "J-CASH-12", party: "client" },
      { type: "ORDER", reference: "O1", party: "new-client" },
      { type: "CLIENT_ORDER", reference: "local-order", party: "client" },
    ],
  };
  const chain = [rebooked, voided, initialDeposit];
  access.request.mockImplementation(async (path, req) => {
    if (path === "/context") return reply(context);
    if (path !== "/journals") {
      return reply([...chain, allocated].find((item) => path === `/journals/${item.id}`));
    }
    const params = Object.fromEntries(req?.query ?? []);
    queries.push(params);
    return reply({
      ...book.journals,
      items: params.reference ? chain : params.party ? [rebooked] : [allocated],
    });
  });
  render(<Operations access={access} />);
  await click(new RegExp(allocated.id));
  expect(await screen.findByRole("button", { name: /动作编号.*J-CASH-12 client/ })).toBeVisible();
  fireEvent.change(screen.getByLabelText("客户机构"), { target: { value: "new-client" } });
  await click("查询首页");
  await click(/J-CASH-9/);
  expect(
    await screen.findByRole("button", { name: /更正前凭证.*J-CASH-6/ }),
  ).toHaveAccessibleDescription(/清除当前筛选/);
  await click(/更正前凭证.*J-CASH-6/);
  await click(/J-CASH-8/);
  expect(await screen.findByRole("button", { name: /动作编号.*J-CASH-6/ })).toBeVisible();
  expect(screen.getByLabelText("客户机构")).toHaveValue("");
  expect(screen.getByLabelText("追踪编号")).toHaveValue(cash.id);
  expect(queries.slice(-2)).toEqual([
    { party: "new-client", limit: "200" },
    { referenceType: "JOURNAL", reference: cash.id, limit: "200" },
  ]);
  expect(screen.queryByText("原动作冲正")).toBeNull();
  for (const [id, op] of [
    [/J-CASH-9/, "reg-other"],
    [/J-CASH-6.*已冲正/, "reg-a"],
  ] as const) {
    await click(id);
    await click(new RegExp(`申请编号.*${op}`));
    expect(await screen.findByRole("button", { name: /J-CASH-9/ })).toBeVisible();
    expect(queries.at(-1)).toEqual({ referenceType: "OPERATION", reference: op, limit: "200" });
  }
  await click("清除条件");
  await click(new RegExp(allocated.id));
  await click(/客户原始订单号.*local-order/);
  expect(queries.at(-1)).toEqual({
    referenceType: "CLIENT_ORDER",
    reference: "local-order",
    party: "client",
    limit: "200",
  });
  await click("清除条件");
  await click(new RegExp(allocated.id));
  await click(/系统订单号.*O1/);
  expect(queries.at(-1)).toEqual({ referenceType: "ORDER", reference: "O1", limit: "200" });
  await click("清除条件");
  await click(new RegExp(allocated.id));
  await click(/动作编号.*J-CASH-12/);
  expect(queries.at(-1)).toEqual({
    referenceType: "JOURNAL",
    reference: "J-CASH-12",
    limit: "200",
  });
});

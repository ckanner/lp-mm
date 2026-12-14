import { checkup } from "@lpmm/contracts/checkup";
import { read } from "@lpmm/contracts/operations";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { expect, test, vi } from "vitest";
import sample from "../../../../test/fixtures/checkup.json";
import fixtures from "../../../../test/fixtures/operations.json";
import business from "../../../../test/fixtures/operations-new.json";
import board from "../../../../test/fixtures/policyboard.json";
import { Checkup } from "../../src/live/Checkup";
import { inspect, locationOf } from "../../src/live/inspection";
import { menu, openTool, pageId } from "../../src/live/navigation";
import Operations from "../../src/live/Operations";
import { operator, reply } from "../operator";

const grants = [
  "OPS_CONTEXT",
  "CHECKS_READ",
  "REGISTRY_READ",
  "BENEFICIARY_READ",
  "CONFIG_READ",
  "OPS_ALL_PARTIES",
  "OPS_ALL_ACCOUNTS",
];
const actor = () => operator({ grants, organization: "issuer", role: "ops-reader", accounts: [] });
const desk = (access = actor()) => ({ access, target: "", submit: vi.fn(), open: vi.fn() });
const collect = (session: ReturnType<typeof actor>, after = "") =>
  inspect(session, new AbortController().signal, after);
const readOne = (payload: unknown) => {
  const client = actor();
  client.request.mockResolvedValueOnce(reply(payload));
  return collect(client);
};
const [binding, anchor] = sample.items;
const green = { ...sample, red: 0, yellow: 0, complete: true, items: [] };
const first = { ...sample, items: sample.items.slice(0, 2), nextCursor: "FOLLOW-1" };
const later = { ...sample, items: sample.items.slice(2) };
const button = (name: string | RegExp) => screen.getByRole("button", { name });

test("体检和向导要求同一法人的双全域和联合读权，重新解析跳转权限", () => {
  expect(menu(actor()).map(pageId)).toEqual(expect.arrayContaining(["checkup", "guides"]));
  for (const absent of grants) {
    const ids = menu(operator({ grants: grants.filter((grant) => grant !== absent) })).map(pageId);
    expect(ids).not.toContain("checkup");
    expect(ids).not.toContain("guides");
  }
  const visit = vi.fn();
  openTool(menu(operator({ grants: ["CONFIG_READ"] })), visit)("recipients", "", {
    via: "checkup",
    label: "客户",
    returnTarget: "ALL",
  });
  expect(visit).not.toHaveBeenCalled();
});

test("Go 体检报告严格核对枚举和六位时点，拒绝缺失、重复键与超长字节", () => {
  const dto = checkup(sample);
  expect(dto.candidates).toEqual(["EUR", "JPY"]);
  expect(dto.simulatedCurrency).toBe("");
  expect(checkup({ ...sample, simulatedCurrency: "JPY" }).simulatedCurrency).toBe("JPY");
  expect(checkup({ ...sample, candidates: [] }).candidates).toEqual([]);
  expect(dto.items).toHaveLength(12);
  expect(dto.guides).toHaveLength(5);
  const raw = JSON.stringify(sample);
  const padded = raw.padEnd(raw.length + 65536 - new TextEncoder().encode(raw).length);
  expect(read(checkup, padded)).toEqual(sample);
  expect(() => read(checkup, `${padded} `)).toThrow();
  expect(() => read(checkup, raw.replace('"red":', '"r\\u0065d":0,"red":'))).toThrow();
  for (const patch of [
    { simulatedCurrency: undefined },
    { simulatedCurrency: "EUR", candidates: [] },
    { simulatedCurrency: "USD" },
    { simulatedCurrency: "GBP", candidates: ["USD"] },
    { candidates: ["EUR", "EUR"] },
    { candidates: ["JPY", "EUR"] },
    { candidates: ["BTC"] },
    { candidates: ["eur"] },
    { candidates: [""] },
    { candidates: undefined },
    { red: "7" },
    { red: -1 },
    { yellow: 1.5 },
    { yellow: Number.MAX_SAFE_INTEGER + 1 },
    { revision: sample.revision.toUpperCase() },
    { revision: "a".repeat(63) },
    { asOf: "2025-02-29T12:13:14.000001Z" },
    { asOf: "2025-02-28T12:13:14.000Z" },
    { complete: undefined },
    { settingsRevision: null },
    { nextCursor: null },
    { items: null },
    { guides: null },
    { extra: false },
  ])
    expect(() => checkup({ ...sample, ...patch })).toThrow();
  for (const patch of [
    { code: "FUTURE" },
    { severity: "GREEN" },
    { description: "" },
    { revision: "bad" },
    { resourceId: undefined },
    { section: "https://example.invalid" },
    { url: "/help" },
    { pair: "USD" },
    { currency: "usd" },
    { party: "p/c" },
    { id: "!" },
  ]) {
    expect(() => checkup({ ...sample, items: [{ ...binding, ...patch }] })).toThrow();
  }
});

test("七红五黄与告警定位逐项绑定，不接受伪完成、错版、错色和错页", async () => {
  const report = await readOne(sample);
  expect(report.items.map(locationOf)).toEqual([
    "编号 orphan",
    "币种 USDT",
    "币种 EUR",
    "客户 client　·　主体 customer　·　币对 BTC/EUR",
    "客户 client　·　主体 customer　·　币对 BTC/EUR　·　标的 EUR/USD",
    "标的 BTC/USDT",
    "场所 spot　·　标的 BTC/USDT",
    "客户 client",
    "币种 USDT",
    "客户 client",
    "标的 EUR/USD",
    "场所 spot　·　标的 BTC/USDT",
  ]);
  const one = (patch: object) => ({
    ...sample,
    red: 1,
    yellow: 0,
    items: [{ ...binding, ...patch }],
  });
  expect(
    (await readOne(one({ code: "NO_ROUTE", section: "pairs", resourceId: "" }))).items.map(
      locationOf,
    ),
  ).toEqual(["法人全局"]);
  await readOne(
    one({ ...anchor, section: "pairs", party: "client", pair: "BTC/USD", currency: undefined }),
  );
  for (const bad of [
    { ...sample, complete: true },
    { ...green, complete: false },
    { ...green, settingsRevision: "" },
    one({ asOf: "2026-12-12T15:00:00.000000Z" }),
    one({ revision: "b".repeat(64) }),
    one({ section: "recipients", party: "p" }),
    one({ id: "C-A" }),
    one({ resourceId: "" }),
    one({ resourceId: "12345678" }),
    one({ resourceId: "12345678", venue: "spot" }),
    one({ ...anchor, resourceId: "sidecar" }),
    { ...one({ severity: "YELLOW" }), red: 0, yellow: 1, complete: true },
    one({ code: "POSITION_BAND", section: "risk", resourceId: "" }),
    {
      ...one({ code: "NO_RECIPIENT", section: "recipients", severity: "YELLOW", resourceId: "" }),
      red: 0,
      yellow: 1,
      complete: true,
    },
    { ...sample, items: [binding, { ...anchor, id: binding?.id }, ...sample.items.slice(2)] },
    { ...sample, items: sample.items.toReversed() },
    { ...sample, red: 8 },
    { ...sample, yellow: 6 },
  ])
    await expect(readOne(bad)).rejects.toThrow();
});

test("向导固定五种场景，拒绝跳过字典、体检或指向任意网址", async () => {
  const [venue, ...other] = sample.guides;
  for (const guides of [
    other,
    [venue, venue, ...other.slice(1)],
    [{ ...venue, steps: venue?.steps.slice(1) }, ...other],
    [{ ...venue, steps: venue?.steps.filter((step) => step.section !== "checkup") }, ...other],
    [
      {
        ...venue,
        steps: venue?.steps.map((step) => ({ ...step, section: "https://invalid.example" })),
      },
      ...other,
    ],
    [{ ...venue, url: "//invalid.example" }, ...other],
  ]) {
    await expect(readOne({ ...green, guides })).rejects.toThrow();
  }
});

test("跨页校验同版、单调时点、连贯顺序、总数、游标与单页大小", async () => {
  const follow = async (...pages: unknown[]) => {
    const session = actor();
    for (const page of pages) session.request.mockResolvedValueOnce(reply(page));
    // Supplying extra valid pages makes an accidental extra fetch observable.
    session.request.mockResolvedValueOnce(reply(later));
    const report = await collect(session);
    expect(
      session.request.mock.calls.map(([path, args]) => [path, args?.query?.toString(), args?.body]),
    ).toEqual([
      ["/checkup", "limit=50", undefined],
      ["/checkup", "limit=50&cursor=FOLLOW-1", undefined],
    ]);
    return report;
  };
  const time = (stamp: string) => ({
    ...later,
    asOf: stamp,
    items: later.items.map((item) => ({ ...item, asOf: stamp })),
  });
  const next = "2026-12-12T15:00:00.000002Z";
  expect((await follow(first, time(next))).asOf).toBe(next);
  for (const page of [
    time("2026-12-12T15:00:00.000000Z"),
    { ...later, settingsRevision: "11" },
    {
      ...later,
      revision: "a".repeat(64),
      items: later.items.map((row) => ({ ...row, revision: "a".repeat(64) })),
    },
    { ...later, red: 8 },
    { ...later, yellow: 7 },
    { ...later, items: [anchor, ...later.items] },
  ])
    await expect(follow(first, page)).rejects.toThrow();
  const invalid = async (...pages: unknown[]) => {
    const session = actor();
    for (const page of pages) session.request.mockResolvedValueOnce(reply(page));
    return collect(session);
  };
  for (const patch of [
    { red: 9 },
    { yellow: 6 },
    { items: [] },
    { nextCursor: " " },
    { nextCursor: "c".repeat(513) },
  ])
    await expect(invalid({ ...first, ...patch }, later)).rejects.toThrow();
  await expect(
    invalid(
      first,
      { ...later, items: later.items.slice(0, 3), nextCursor: first.nextCursor },
      { ...later, items: later.items.slice(3) },
    ),
  ).rejects.toThrow();
  await expect(invalid({ ...first, red: 1, yellow: 0 })).rejects.toThrow();
  await expect(invalid({ ...sample, red: 51, yellow: 0, items: many(51) })).rejects.toThrow();
});
function many(count: number) {
  return Array.from({ length: count }, (_, i) => ({
    ...binding,
    id: `C-${i.toString(16).padStart(32, "0")}`,
    resourceId: `R-${i}`,
  }));
}

test("重查先移除旧绿灯，异常、版本冲突、时点回退需从头重查，黄项不阻断", async () => {
  const user = userEvent.setup(),
    ctx = desk();
  let finish = () => {};
  ctx.access.request
    .mockResolvedValueOnce(reply(green))
    .mockReturnValueOnce(
      new Promise((resolve) => {
        finish = () => resolve(reply(green, 409));
      }),
    )
    .mockResolvedValueOnce(reply({ ...green, asOf: "2026-12-12T15:00:00.000000Z" }))
    .mockResolvedValueOnce(reply({ ...sample, settingsRevision: "" }))
    .mockResolvedValueOnce(reply({ ...green, yellow: 5, items: sample.items.slice(7) }));
  render(<Checkup page="checkup" desk={ctx} />);
  await screen.findByText("红项清零");
  expect(screen.getByText("当前范围没有体检项。")).toBeVisible();
  await user.click(screen.getByText("核对快照编号"));
  expect(screen.getByText(sample.revision)).toBeVisible();
  await user.click(button("重新体检"));
  expect(button("重新体检")).toBeDisabled();
  expect(screen.queryByText("红项清零")).toBeNull();
  await act(async () => finish());
  expect(screen.getByRole("alert")).toBeVisible();
  await user.click(button("重新体检"));
  expect(await screen.findByRole("alert")).toBeVisible();
  await user.click(button("重新体检"));
  await screen.findByText("当前配置未完成");
  expect(screen.getByText(/配置版本 未提供/)).toBeVisible();
  await user.click(button("重新体检"));
  expect(await screen.findByText("红项清零")).toBeVisible();
  expect(screen.getByText("NO_RECIPIENT")).toBeVisible();
  expect(ctx.submit).not.toHaveBeenCalled();
});

test("被替换的请求不能续读，也不能恢复过期的绿灯", async () => {
  for (const response of [green, first]) {
    const current = desk(),
      old = desk();
    let done = () => {};
    old.access.request.mockReturnValueOnce(
      new Promise((resolve) => {
        done = () => resolve(reply(response));
      }),
    );
    current.access.request.mockResolvedValueOnce(reply(sample));
    const view = render(<Checkup page="checkup" desk={old} />);
    view.rerender(<Checkup page="checkup" desk={current} />);
    await screen.findByText("当前配置未完成");
    expect(old.access.request.mock.calls[0]?.[1]?.signal?.aborted).toBe(true);
    await act(async () => done());
    expect(screen.getByText("当前配置未完成")).toBeVisible();
    expect(screen.queryByRole("alert")).toBeNull();
    expect(old.access.request).toHaveBeenCalledTimes(1);
    view.unmount();
  }
});

test("完整报告在本地分页与筛选，不额外取数", async () => {
  const user = userEvent.setup(),
    ctx = desk();
  ctx.access.request.mockResolvedValueOnce(
    reply({ ...green, complete: false, red: 26, items: many(26) }),
  );
  render(<Checkup page="checkup" desk={ctx} />);
  await screen.findByText("1–25 / 26");
  expect(button("上一页")).toBeDisabled();
  await user.click(button("下一页"));
  expect(screen.getByText("编号 R-25")).toBeVisible();
  expect(button("下一页")).toBeDisabled();
  await user.click(button("上一页"));
  expect(screen.getByText("编号 R-0")).toBeVisible();
  await user.click(button("黄项"));
  expect(screen.getByText("当前范围没有体检项。")).toBeVisible();
  await user.click(button("红项"));
  expect(screen.getAllByRole("listitem")).toHaveLength(25);
  expect(ctx.access.request).toHaveBeenCalledTimes(1);
});

test.each([
  ["ACCOUNT_BINDING", "externals", "externals", "", "orphan"],
  ["ANCHOR_RATE", "settings", "rules", "settings"],
  ["ANCHOR_RATE", "pairs", "rules", "settings"],
  ["FIAT_BANK", "externals", "externals"],
  ["MISSING_SPREAD", "prices", "rules", "prices"],
  ["TIER_LIMIT", "prices", "rules", "prices"],
  ["NO_ROUTE", "pairs", "rules", "pairs"],
  ["POSITION_LIMIT", "risk", "rules", "risk"],
  ["VENUE_FEE", "settings", "rules", "venues"],
  ["CUSTOMER_LIMIT", "parties", "rules", "parties"],
  ["DEPEG_THRESHOLD", "settings", "rules", "settings"],
  ["NO_RECIPIENT", "recipients", "recipients"],
  ["POSITION_BAND", "risk", "rules", "risk"],
  ["STALE_SPEC", "settings", "rules", "venues"],
])("体检定位 %s / %s 到 %s", async (code, section, page, category = "", id = "") => {
  const ctx = desk(),
    user = userEvent.setup();
  const source = sample.items.find(
    (item) => item.code === (code === "TIER_LIMIT" ? "MISSING_SPREAD" : code),
  );
  const red = source?.severity === "RED" ? 1 : 0;
  const item = {
    ...source,
    code,
    section,
    resourceId: id,
    instrument: code === "NO_ROUTE" ? undefined : source?.instrument,
    ...(code === "ANCHOR_RATE" && section === "pairs"
      ? { party: "client", pair: "BTC/USD", currency: undefined }
      : {}),
  };
  ctx.access.request.mockResolvedValueOnce(
    reply({ ...sample, complete: !red, red, yellow: 1 - red, items: [item] }),
  );
  render(<Checkup page="checkup" desk={ctx} />);
  const row = await screen.findByRole("listitem");
  await user.click(within(row).getByRole("button"));
  expect(ctx.open).toHaveBeenCalledExactlyOnceWith(
    page,
    id,
    expect.objectContaining({
      via: "checkup",
      returnTarget: `ALL@${source?.id}`,
      ruleSection: category || undefined,
    }),
  );
  expect(ctx.submit).not.toHaveBeenCalled();
});

test("场所尚未开户允许空号，受阻腿到在用币对并保留标的", async () => {
  const user = userEvent.setup(),
    ctx = desk();
  ctx.access.request.mockResolvedValueOnce(
    reply({
      ...sample,
      items: [{ ...binding, resourceId: "", venue: "spot" }, ...sample.items.slice(1)],
    }),
  );
  render(<Checkup page="checkup" desk={ctx} />);
  await screen.findByText("当前配置未完成");
  await user.click(button(/前往外部账户，外部/));
  expect(ctx.open).toHaveBeenLastCalledWith(
    "externals",
    "",
    expect.objectContaining({ label: expect.stringContaining("场所 spot") }),
  );
  await user.click(button(/前往在用币对/));
  expect(ctx.open).toHaveBeenLastCalledWith(
    "activePairs",
    "",
    expect.objectContaining({ label: expect.stringContaining("标的 EUR/USD") }),
  );
});

test("按体检项进入规则分区，拒绝读取不回退旧目录，返回保留筛选和只读权限", async () => {
  const user = userEvent.setup(),
    access = actor();
  const calls: string[] = [];
  access.request.mockImplementation(async (path, options) => {
    if (path === "/context") return reply(business.context);
    if (path === "/checkup") return reply(sample);
    if (path === "/catalogue") return reply({ ...fixtures.catalogue, items: [] });
    calls.push(`${path}?${options?.query ?? ""}`);
    if (calls.length === 1) return reply({ code: "FORBIDDEN", requestId: "Q-1" }, 403);
    return reply({
      ...board.rules,
      items: board.rules.items
        .filter((row) => row.kind === "LONG_BAND")
        .map((row) => ({ ...row, instrument: "EUR/USD", version: sample.settingsRevision })),
    });
  });
  render(<Operations access={access} />);
  await user.click(await screen.findByRole("button", { name: "体检结果" }));
  await user.click(await screen.findByRole("button", { name: "黄项" }));
  await user.click(button(/前往全局与业务开关，USDT/));
  expect(await screen.findByRole("alert")).toHaveTextContent("核对权限");
  expect(screen.getByLabelText("配置类别")).toHaveValue("settings");
  expect(screen.queryByText("脱锚上界")).toBeNull();
  await user.click(button("返回体检结果"));
  expect(button("黄项")).toHaveAttribute("aria-pressed", "true");
  await user.click(button(/前往敞口和止损，持仓带/));
  expect(screen.getByText(/来自体检结果.*EUR\/USD/)).toBeVisible();
  expect(screen.getByLabelText("配置类别")).toHaveValue("risk");
  await user.click(await screen.findByRole("button", { name: /多头持仓带/ }));
  expect(await screen.findByText(/当前参数只可查阅/)).toBeVisible();
  expect(screen.queryByLabelText("新值")).toBeNull();
  expect(calls).toEqual([
    "/rules?section=settings&limit=50",
    "/rules?section=risk&limit=50",
    `/rules?section=risk&id=${board.rules.items.find((row) => row.kind === "LONG_BAND")?.resourceId}&limit=50`,
  ]);
  await user.click(button("返回体检结果"));
  expect(button("黄项")).toHaveAttribute("aria-pressed", "true");
  expect(access.request.mock.calls.every(([, options]) => options?.body === undefined)).toBe(true);
});

test("受控跳转传递原客户与外部户定位，配置向导只导航不下发写请求", async () => {
  const user = userEvent.setup(),
    access = actor();
  const empty = { ...business.context, nextCursor: "", items: [] };
  const calls: string[] = [];
  access.request.mockImplementation(async (path, options) => {
    calls.push(`${path}?${options?.query ?? ""}`);
    if (path === "/checkup") return reply(sample);
    if (path === "/context") return reply(business.context);
    if (path === "/catalogue") return reply({ ...fixtures.catalogue, items: [] });
    if (path === "/rules") return reply({ ...board.rules, items: [] });
    return reply({ entity: empty.entity, asOf: empty.asOf, nextCursor: "", items: [] });
  });
  render(<Operations access={access} />);
  await user.click(await screen.findByRole("button", { name: "体检结果" }));
  await screen.findByText("当前配置未完成");
  expect(screen.getByText("2026-12-12 23:00:00.000001 Asia/Hong_Kong")).toBeVisible();
  await user.click(button(/前往外部账户，外部/));
  expect(calls.at(-1)).toContain("/externals?id=orphan");
  await user.click(button("清除限定编号 orphan"));
  expect(screen.getByText("条件已更改，请查询目录。")).toBeVisible();
  await user.click(button("查询目录"));
  expect(calls.at(-1)).toBe("/externals?limit=10");
  await user.click(button("返回体检结果"));
  await user.click(button("黄项"));
  expect(screen.getAllByRole("listitem")).toHaveLength(5);
  await user.click(button(/前往收款白名单/));
  expect(screen.getByLabelText("客户机构编号")).toHaveValue("client");
  expect(calls.at(-1)).toContain("/recipients?ownerKind=CUSTOMER&party=client");
  await user.click(button("返回体检结果"));
  expect(button("黄项")).toHaveAttribute("aria-pressed", "true");
  await user.click(button("配置向导"));
  for (const guide of sample.guides) {
    await user.click(button(guide.title));
    const list = within(screen.getByRole("list", { name: guide.title }));
    expect(list.getAllByRole("listitem")).toHaveLength(guide.steps.length);
    for (const step of guide.steps) expect(list.getByText(step.label)).toBeVisible();
  }
  await user.click(button("新开法币"));
  expect(button("前往币对管理")).toBeVisible();
  await user.click(button("前往全局与业务开关"));
  expect(calls.at(-1)).toBe("/rules?section=settings&limit=50");
  expect(screen.getByText(/来自配置向导.*PAIR-07/)).toBeVisible();
  await user.click(button("返回配置向导"));
  expect(button("新开法币")).toHaveAttribute("aria-pressed", "true");
  await user.click(button("前往敞口和止损"));
  expect(calls.at(-1)).toBe("/rules?section=risk&limit=50");
  await user.click(button("返回配置向导"));
  await user.click(button("前往价格与档位"));
  expect(calls.at(-1)).toBe("/rules?section=prices&limit=50");
  await user.click(button("返回配置向导"));
  await user.click(button("新增场所"));
  await user.click(button("前往场所与时段"));
  expect(calls.at(-1)).toBe("/rules?section=venues&limit=50");
  await user.click(button("返回配置向导"));
  expect(button("新增场所")).toHaveAttribute("aria-pressed", "true");
  await user.click(button("前往全局与业务开关"));
  expect(calls.at(-1)).toBe("/rules?section=settings&limit=50");
  await user.click(button("返回配置向导"));
  await user.click(button("前往体检结果"));
  expect(screen.getByText(/来自配置向导.*重新体检/)).toBeVisible();
  expect(access.request.mock.calls.every(([, options]) => options?.body === undefined)).toBe(true);
});
test("体检跨页往返按原诊断编号恢复，变更后重新定位不能借用旧页下标", async () => {
  const ctx = desk(),
    user = userEvent.setup();
  const report = { ...green, complete: false, red: 26, items: many(26) };
  ctx.access.request
    .mockResolvedValueOnce(reply(report))
    .mockResolvedValueOnce(reply(report))
    .mockResolvedValueOnce(reply({ ...report, red: 1, items: many(1) }));
  const view = render(<Checkup page="checkup" desk={ctx} />);
  await screen.findByText("1–25 / 26");
  await user.click(button("红项"));
  await user.click(button("下一页"));
  await user.click(button(/前往外部账户/));
  const key = ctx.open.mock.calls[0]?.[2].returnTarget;
  expect(key).toBe(`RED@${report.items[25]?.id}`);
  view.unmount();
  const next = render(<Checkup page="checkup" desk={{ ...ctx, target: key }} />);
  expect(await screen.findByText("编号 R-25")).toBeVisible();
  expect(button("红项")).toHaveAttribute("aria-pressed", "true");
  await waitFor(() => expect(button(/前往外部账户/)).toHaveFocus());
  next.unmount();
  render(<Checkup page="checkup" desk={{ ...ctx, target: key }} />);
  expect(await screen.findByText("编号 R-0")).toBeVisible();
  expect(screen.queryByText("编号 R-25")).toBeNull();
  expect(screen.getByText(/原体检项已变化/)).toBeVisible();
});

test("盘口异常精确指向客户、主体、币对、场所和交易腿，拒绝错色及残缺定位", async () => {
  const item = {
    ...binding,
    resourceId: "",
    code: "BOOK_INVALID",
    section: "pairs",
    party: "client",
    subject: "agent",
    pair: "BTC/USDT",
    instrument: "BTC/USDT",
    venue: "alpha",
    description: "当前启用场所的盘口无效，可能导致整笔报价被拒绝",
  };
  const report = { ...sample, red: 1, yellow: 0, items: [item] };
  for (const patch of [
    { severity: "YELLOW" },
    { party: undefined },
    { subject: undefined },
    { pair: undefined },
    { instrument: undefined },
    { venue: undefined },
    { section: "settings" },
    { currency: "BTC" },
    { resourceId: "wrong" },
  ])
    await expect(readOne({ ...report, items: [{ ...item, ...patch }] })).rejects.toThrow();
  const ctx = desk();
  ctx.access.request.mockResolvedValueOnce(reply(report));
  render(<Checkup page="checkup" desk={ctx} />);
  await screen.findByText(item.description);
  await userEvent.setup().click(button(/前往在用币对/));
  expect(ctx.open).toHaveBeenLastCalledWith(
    "activePairs",
    "",
    expect.objectContaining({
      scope: expect.objectContaining({
        code: "BOOK_INVALID",
        party: "client",
        subject: "agent",
        venue: "alpha",
        pair: "BTC/USDT",
        instrument: "BTC/USDT",
      }),
    }),
  );
});

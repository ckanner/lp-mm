import * as api from "@lpmm/contracts/policyboard";
import { act, fireEvent, render, screen } from "@testing-library/react";
import { expect, test, vi } from "vitest";
import { rules as anchorPage, eur, terms, usd } from "../../../../test/anchorExamples";
import data from "../../../../test/fixtures/policyboard.json";
import { grants, item } from "../../../../test/policyExamples";
import { PolicyBoard } from "../../src/live/PolicyBoard";
import { locate, matchesRule, type Target, verifySelected } from "../../src/live/ruleTargets";
import { operator, reply, supervisor } from "../operator";

const market = data["active-pairs"];
const asOf = market.asOf;
const scope = {
  asOf,
  party: "client",
  subject: "client",
  pair: "BTC/USDT",
  instrument: "BTC/USDT",
  venue: "alpha",
};
const switchRule = api.rule(item("PAIR_ENABLED"));
const channel = api.rule(item("VENUE_ENABLED"));
const band = api.rule(item("LONG_BAND"));
const source = api.rule(item("SOURCE_ENABLED"));
const request = (code: Target["code"]): Target => ({ ...scope, code });
const clock = { ...data.rules, asOf };
const signal = new AbortController().signal;
const section = "settings";
const client = () =>
  supervisor([...grants, source.resourceId, channel.resourceId, item("MARKET_TTL").resourceId]);
const filter = (kind: Target["code"], patch: Partial<Target> = {}) =>
  data.rules.items
    .map((row) => api.rule(row))
    .filter((row) => matchesRule({ ...request(kind), ...patch }, row))
    .map((r) => r.kind);

test("结构化体检定位限定客户、主体、客户币对、每条腿及场所，不使用显示名称", () => {
  expect(filter("ANCHOR_RATE")).toEqual(["ANCHOR_RATE"]);
  expect(filter("DEPEG_THRESHOLD")).toEqual(["DEPEG_LOWER", "DEPEG_UPPER"]);
  expect(filter("TIER_LIMIT")).toEqual(["QUOTE_TEMPLATE", "TIER_1", "TIER_2", "TIER_3"]);
  expect(filter("MISSING_SPREAD")).toEqual(["CUSTOMER_BPS", "GLOBAL_BPS", "PAIR_BPS"]);
  expect(filter("MISSING_SPREAD", { venue: "beta" })).toEqual(["GLOBAL_BPS", "PAIR_BPS"]);
  const second = { ...api.rule(item("CUSTOMER_BPS")), venue: "beta" };
  expect(matchesRule(request("MISSING_SPREAD"), second)).toBe(false);
  expect(matchesRule({ ...request("MISSING_SPREAD"), venue: undefined }, second)).toBe(true);
  expect(matchesRule({ ...request("MISSING_SPREAD"), venue: "beta" }, second)).toBe(true);
  expect(filter("POSITION_BAND")).toEqual(["LONG_BAND", "SHORT_BAND"]);
  expect(filter("POSITION_LIMIT")).toEqual(["LONG_BAND", "LONG_CAP", "SHORT_BAND", "SHORT_CAP"]);
  expect(filter("CUSTOMER_LIMIT")).toEqual(["CREDIT_LIMIT"]);
  expect(filter("NO_ROUTE")).toEqual(["PAIR_ENABLED"]);
  expect(filter("CHANNEL")).toEqual(["VENUE_ENABLED"]);
  expect(filter("SOURCE")).toEqual(["SCHEDULE", "SOURCE_ENABLED"]);
  expect(filter("STALE_SPEC")).toEqual(["MARKET_TTL"]);
  expect(filter("VENUE_FEE")).toEqual(["FEE_RATE"]);
  expect(filter("VENUE_FEE", { instrument: undefined })).toEqual(["FEE_RATE"]);
  expect(filter("FIAT_BANK")).toEqual([]);
  for (const patch of [
    { party: "client-A" },
    { pair: "BTC/EUR" },
    { subject: "client2" },
    { subject: undefined },
    { instrument: "BTC/EUR" },
  ])
    expect(filter("CHANNEL", patch)).toEqual([]);
  for (const code of ["TIER_LIMIT", "MISSING_SPREAD"] as const)
    expect(filter(code, { subject: undefined })).toEqual([]);
  for (const code of ["SOURCE", "STALE_SPEC", "VENUE_FEE"] as const) {
    expect(filter(code, { venue: "other" })).toEqual([]);
    expect(filter(code, { instrument: "ETH/USD" })).toEqual([]);
  }
  expect(filter("NO_ROUTE", { party: undefined, pair: undefined })).toEqual([]);
  expect(filter("POSITION_LIMIT", { instrument: "USD/CHF" })).toEqual([]);
  expect(filter("POSITION_BAND", { instrument: "USD/CHF" })).toEqual([]);
  expect(matchesRule(request("POSITION_LIMIT"), { ...band, party: "other" })).toBe(false);
  expect(matchesRule(request("POSITION_BAND"), { ...band, party: "other" })).toBe(false);
  expect(matchesRule(request("NO_ROUTE"), { ...switchRule, subject: "internal" })).toBe(false);
  for (const candidate of [{ account: "" }, { venue: "" }, { instrument: "" }])
    expect(matchesRule(request("CHANNEL"), { ...channel, ...candidate })).toBe(false);
  for (const key of ["party", "subject", "pair", "venue", "instrument", "account"])
    expect(
      matchesRule(request("ANCHOR_RATE"), { ...api.rule(item("ANCHOR_RATE")), [key]: "other" }),
    ).toBe(false);
});
const target = { ...request("CHANNEL"), settingsRevision: "1" };
const anchor = {
  code: "ANCHOR_RATE",
  section: "pairs",
  party: "client",
  pair: "BTC/USD",
  asOf: anchorPage.asOf,
  settingsRevision: "1",
} as const;
const fiat = { ...anchor, currency: "USD" };
test("锚定只认全局三项与单币开关的准确来源、维度和业务键", () => {
  const rows = anchorPage.items.map((row) => api.rule(row));
  const selected = (target: Target) =>
    rows.filter((row) => matchesRule(target, row)).map((row) => [row.kind, row.instrument]);
  expect(selected(anchor)).toEqual([
    ["ANCHOR_RATE", ""],
    ["DEPEG_LOWER", ""],
    ["DEPEG_UPPER", ""],
  ]);
  expect(selected(fiat)).toEqual([["FIAT_ENABLED", "USD"]]);
  expect(selected({ ...fiat, pair: "BTC/EUR", currency: "EUR" })).toEqual([
    ["FIAT_ENABLED", "EUR"],
  ]);
  expect(selected({ code: "ANCHOR_RATE", section: "settings", currency: "USDT", asOf })).toEqual([
    ["ANCHOR_RATE", ""],
  ]);
  const row = api.rule(usd);
  const rate = api.rule(item("ANCHOR_RATE"));
  for (const key of ["party", "subject", "pair", "venue", "account"]) {
    expect(matchesRule(fiat, { ...row, [key]: "other" })).toBe(false);
    expect(matchesRule(anchor, { ...rate, [key]: "other" })).toBe(false);
  }
  expect(matchesRule(fiat, { ...row, source: "ops_policy_versions" })).toBe(false);
  expect(matchesRule(fiat, { ...row, kind: "VENUE_ENABLED" })).toBe(false);
  expect(matchesRule(anchor, { ...rate, source: "fiat_versions" })).toBe(false);
  expect(matchesRule(anchor, { ...rate, instrument: "USD" })).toBe(false);
  expect(matchesRule(anchor, { ...rate, kind: "HALT" })).toBe(false);
});
test("锚定目标重号异号重复、版本过期或时点倒退时拒绝整页", async () => {
  for (const [target, row] of [
    [anchor, terms[0]],
    [fiat, usd],
  ] as const) {
    if (!row) throw Error();
    for (const patch of [
      { items: [row, { ...row, resourceId: `${row.kind}-${"4".repeat(24)}` }] },
      { items: [eur, { ...row, version: "2" }] },
      { items: [row], asOf: "2026-12-13T05:21:12.999999Z" },
    ]) {
      const access = client();
      access.request.mockResolvedValueOnce(reply({ ...anchorPage, ...patch }));
      await expect(locate(access, signal, target, section, "0")).rejects.toThrow();
    }
  }
});
const other = {
  ...channel,
  subject: "other",
  resourceId: "VENUE_ENABLED-111111111111111111111111",
};
const first = { ...clock, items: [other], nextCursor: "N" };
const last = { ...clock, items: [channel] };
test("同版分页查找严格验证游标、跨页重号、时间、版本和页数，异常不得回退", async () => {
  const good = client();
  good.request.mockResolvedValueOnce(reply(first)).mockResolvedValueOnce(reply(last));
  const located = await locate(good, signal, target, section, "0");
  expect(located.items).toEqual([channel]);
  expect(good.request.mock.calls.map(([path, init]) => path + "?" + init?.query)).toEqual([
    "/rules?section=settings&limit=50",
    "/rules?section=settings&limit=50&cursor=N",
  ]);
  for (const page of [
    { ...last, items: [other] },
    { ...last, revision: "a".repeat(64) },
    { ...last, asOf: data.rules.asOf },
    { ...last, nextCursor: "N" },
    { ...last, nextCursor: "n q" },
    { ...last, nextCursor: "n".repeat(513) },
    { ...last, items: [], nextCursor: "third" },
    { ...last, items: [{ ...channel, version: "2" }] },
    { ...last, items: [{ ...channel, version: "1" }], asOf: "2026-12-12T18:12:36.622062Z" },
    {
      ...last,
      items: Array.from({ length: 51 }, (_, i) => ({
        ...channel,
        resourceId: "VENUE_ENABLED-" + String(i).padStart(24, "0"),
      })),
    },
  ]) {
    const bad = client();
    bad.request.mockResolvedValueOnce(reply(first)).mockResolvedValueOnce(reply(page));
    await expect(locate(bad, signal, target, section, "0")).rejects.toThrow();
  }
  let index = 0;
  const overflow = client();
  overflow.request.mockImplementation(async () =>
    reply({
      ...first,
      nextCursor: String(++index),
      items: [{ ...other, resourceId: "VENUE_ENABLED-" + String(index).padStart(24, "0") }],
    }),
  );
  await expect(locate(overflow, signal, target, section, "0")).rejects.toThrow();
  expect(index).toBe(40);
  const cancelled = client();
  const controller = new AbortController();
  cancelled.request.mockImplementationOnce(async () => {
    controller.abort();
    return reply(first);
  });
  await expect(locate(cancelled, controller.signal, target, section, "0")).rejects.toThrow();
  expect(cancelled.request).toHaveBeenCalledTimes(1);
});
test("详情必须按唯一编号精确重读，资源同名或同号但账户、余额版本、授权发生变化也必须阻断", () => {
  expect(verifySelected(api.rules(last), channel, asOf, "0").selected).toEqual(channel);
  for (const patch of [
    { items: [] },
    { items: [channel, other] },
    { nextCursor: "x" },
    { asOf: data.rules.asOf },
    ...[
      { account: "another" },
      { subject: "else" },
      { version: "2" },
      { value: "false" },
      { options: ["false"] },
      { editable: true, options: ["true"] },
      { resourceId: other.resourceId },
    ].map((change) => ({ items: [{ ...channel, ...change }] })),
  ])
    expect(() => verifySelected(api.rules({ ...last, ...patch }), channel, asOf, "0")).toThrow();
});
test("在用币对跨页定位需独立读权与客户主体和腿完全一致", async () => {
  const check = request("NO_ROUTE");
  for (const grants of [
    [],
    ["OPS_ALL_ACCOUNTS", "OPS_ALL_PARTIES", "OPS_CONTEXT", "CONFIG_READ"],
  ]) {
    const access = operator({ grants });
    await expect(locate(access, signal, check, "", "0")).rejects.toThrow();
    expect(access.request).not.toHaveBeenCalled();
  }
  const user = client();
  user.request
    .mockResolvedValueOnce(
      reply({ ...market, items: [{ ...market.items[0], subject: "other" }], nextCursor: "later" }),
    )
    .mockResolvedValueOnce(reply(market));
  expect((await locate(user, signal, check, "", "0")).items).toEqual(market.items);
  user.request.mockResolvedValueOnce(reply(market));
  expect((await locate(user, signal, request("BOOK_INVALID"), "", "0")).items).toEqual(
    market.items,
  );
  await expect(locate(user, signal, request("SOURCE"), "", "0")).rejects.toThrow();
  for (const patch of [
    { party: "other" },
    { pair: "BTC/USD" },
    { instrument: "EUR/USD" },
    { subject: undefined },
  ]) {
    user.request.mockResolvedValueOnce(reply(market));
    expect((await locate(user, signal, { ...check, ...patch }, "", "0")).items).toHaveLength(0);
  }
});
function deskFor(scope: Target, ruleSection?: "settings" | "venues") {
  return {
    access: client(),
    open: vi.fn(),
    submit: vi.fn(),
    target: "",
    origin: { via: "checkup" as const, label: "定位", returnTarget: "RED", scope, ruleSection },
  };
}
const press = (name: string | RegExp) => fireEvent.click(screen.getByRole("button", { name }));
test("受阻腿只读入口到精确通道；展开重新核验同号同版后才可核对场所", async () => {
  const desk = deskFor({ ...request("NO_ROUTE"), settingsRevision: "1" });
  desk.access.request.mockResolvedValueOnce(reply(market));
  const view = render(<PolicyBoard desk={desk} page="activePairs" />);
  await screen.findByText("配置可用");
  press("核对 BTC/USDT 通道");
  const next = desk.open.mock.calls[0]?.[2];
  expect(next).toMatchObject({
    via: "activePairs",
    ruleSection: "settings",
    scope: {
      code: "CHANNEL",
      instrument: "BTC/USDT",
      subject: "client",
      party: "client",
      pair: "BTC/USDT",
      settingsRevision: "1",
    },
  });
  expect(next.previous).toEqual(desk.origin);
  view.unmount();
  const editable = { ...channel, editable: true, options: ["true", "false"] };
  const snapshot = { ...last, items: [editable] };
  desk.access.request
    .mockResolvedValueOnce(reply(first))
    .mockResolvedValueOnce(reply(snapshot))
    .mockResolvedValueOnce(reply({ ...snapshot, items: [{ ...editable, account: "changed" }] }))
    .mockResolvedValueOnce(reply(snapshot));
  render(<PolicyBoard desk={{ ...desk, origin: next }} page="rules" />);
  await screen.findByText(channel.name);
  expect(screen.getAllByRole("article")).toHaveLength(1);
  expect(screen.queryByLabelText("新值")).toBeNull();
  press(/客户场所开关/);
  expect(await screen.findByRole("alert")).toHaveTextContent("未取得可核实");
  expect(screen.queryByLabelText("新值")).toBeNull();
  expect(desk.access.request.mock.calls.at(-1)?.[1]?.query?.get("id")).toBe(channel.resourceId);
  press("重新查询");
  expect(await screen.findByLabelText("新值")).toBeVisible();
  press("核对此通道的场所源和时段");
  expect(desk.open).toHaveBeenLastCalledWith(
    "rules",
    "",
    expect.objectContaining({
      previous: next,
      via: "rules",
      ruleSection: "venues",
      scope: {
        code: "SOURCE",
        venue: "alpha",
        instrument: "BTC/USDT",
        asOf,
        settingsRevision: "1",
      },
    }),
  );
  expect(desk.submit).not.toHaveBeenCalled();
});
test("同一场所不同腿、账户与策略版本分离，未知来源和规格更新均不允许改写", async () => {
  const desk = deskFor({ ...request("SOURCE"), settingsRevision: "1" }, "venues");
  desk.access.request.mockResolvedValueOnce(
    reply({
      ...clock,
      items: [
        source,
        { ...source, venue: "else", resourceId: "SOURCE_ENABLED-111111111111111111111111" },
      ],
    }),
  );
  const view = render(<PolicyBoard desk={desk} page="rules" />);
  await screen.findByText(/仅按场所和标的/);
  expect(screen.getAllByRole("article")).toHaveLength(1);
  expect(screen.getByLabelText("配置类别")).toBeDisabled();
  view.unmount();
  const stale = deskFor(request("STALE_SPEC"), "venues");
  const ttl = { ...item("MARKET_TTL"), editable: true, options: ["5", "10"] };
  const answer = reply({ ...clock, items: [ttl] });
  stale.access.request.mockResolvedValueOnce(answer).mockResolvedValueOnce(answer);
  render(<PolicyBoard desk={stale} page="rules" />);
  await screen.findByText(/不能|无法刷新规格/);
  press(/行情有效期/);
  await screen.findByText(/当前参数只可查阅/);
  expect(screen.queryByLabelText("新值")).toBeNull();
});
test("版本冲突先收起候选，重试重读首段，离开后不接受迟到结果", async () => {
  const desk = deskFor(target, "settings");
  let finish = () => {};
  desk.access.request
    .mockResolvedValueOnce(reply(first))
    .mockResolvedValueOnce(reply({ code: "VERSION_CONFLICT", requestId: "x" }, 409))
    .mockResolvedValueOnce(reply({ ...clock, items: [] }))
    .mockImplementationOnce(
      async () =>
        new Promise((resolve) => {
          finish = () => resolve(reply(last));
        }),
    );
  const view = render(<PolicyBoard desk={desk} page="rules" />);
  expect(await screen.findByRole("alert")).toHaveTextContent("未能确认相同版本");
  expect(screen.queryByRole("article")).toBeNull();
  press("重新读取");
  await screen.findByText(/未找到与原对象精确匹配/);
  expect(desk.access.request.mock.calls.at(-1)?.[1]?.query?.get("cursor")).toBeNull();
  press("重新读取");
  expect(screen.getByText(/正在核对原对象/)).toBeVisible();
  view.unmount();
  expect(desk.access.request.mock.calls.at(-1)?.[1]?.signal?.aborted).toBe(true);
  await act(async () => finish());
});
test("场所页面只向合法外部账户编号提供定位，传递账户与版本，不能按显示名匹配", async () => {
  const desk = { access: client(), open: vi.fn(), submit: vi.fn(), target: "" };
  const venues = data["venue-status"];
  const row = venues.items[0];
  if (!row) throw Error();
  desk.access.request.mockResolvedValueOnce(
    reply({ ...venues, items: [row, { ...row, externalId: "12345678" }] }),
  );
  render(<PolicyBoard desk={desk} page="venues" />);
  expect(await screen.findByText(/外部账户编号不可定位/)).toBeVisible();
  expect(screen.queryByRole("button", { name: /12345678/ })).toBeNull();
  press(/核对外部账户/);
  expect(desk.open).toHaveBeenCalledExactlyOnceWith(
    "externals",
    row.externalId,
    expect.objectContaining({
      venueRef: {
        externalId: row.externalId,
        venue: row.venue,
        account: row.account,
        version: row.version,
        kind: row.kind,
        asOf: venues.asOf,
      },
    }),
  );
});

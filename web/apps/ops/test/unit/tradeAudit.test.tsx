import { auditLog } from "@lpmm/contracts/operations";
import { BusinessTime, businessTime } from "@lpmm/ui/BusinessTime";
import { fireEvent, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { expect, test, vi } from "vitest";
import sample from "../../../../test/fixtures/operations-new.json";
import { AuditLog } from "../../src/live/AuditLog";
import { auditMark, auditQuery, checkAudit } from "../../src/live/auditQueries";
import { operator, reply } from "../operator";

const [quote, legacy, request] = sample.tradeAudit.items;
if (!quote?.trade.adjustment || !legacy || !request) throw new Error("missing audit example");
const manual = quote,
  change = quote.trade.adjustment,
  expired = legacy,
  refused = request;
const clock = businessTime(sample.context.zone);
const trading = { scope: "trading" };
const rights = ["OPS_CONTEXT", "AUDIT_READ", "RISK_READ", "OPS_ALL_PARTIES", "OPS_ALL_ACCOUNTS"];
function reader(grants = rights) {
  return operator({ organization: "issuer", role: "ops-reader", grants });
}
function page(...items: unknown[]) {
  return { ...sample.tradeAudit, items };
}
function view(access: ReturnType<typeof reader>) {
  return (
    <BusinessTime value={clock}>
      <AuditLog desk={{ access, target: "", open: vi.fn(), submit: vi.fn() }} scope="operations" />
    </BusinessTime>
  );
}
const button = (name: string) => screen.getByRole("button", { name });
const opened = () => within(screen.getByRole("region", { name: "历史记录" }));
const enter = async () => {
  await screen.findByText("STAFF_ADMIN");
  fireEvent.click(button("改价与拒绝记录"));
};

test("交易日志必须符合交易身份、同一原档和精确数量合同，普通审计拒绝跨范围", () => {
  const data = auditLog(sample.tradeAudit);
  expect(data).toEqual(sample.tradeAudit);
  checkAudit(data, trading);
  expect(auditMark(data, "trading", []).ids).toEqual(["T503", "T502", "T501"]);
  for (const scope of ["operations", "configuration"])
    expect(() => checkAudit(data, { scope })).toThrow();
  expect(() => checkAudit(auditLog(sample.auditLog), trading)).toThrow();
  expect(() => auditMark(auditLog(page(expired, expired)), "trading", [])).toThrow();
  for (const patch of [
    { actor: "" },
    { resourceId: "Q0" },
    { resourceId: "Q100" },
    { resourceId: "Q9223372036854775807" },
    { address: "other" },
    { operationId: "X" },
    { kind: "FILLED" },
    { result: "DENIED" },
    { section: "prices" },
    { trade: undefined },
    { trade: null },
    { reason: "\n" },
    { reason: " " },
    { reason: "\u3000" },
    { reason: "请查 12345678" },
    { reason: "请查 １２３４-５６７８" },
    { reason: "请查 1234:56_7/8" },
    { reason: 2 },
    { reason: "价".repeat(171) },
    { trade: { ...manual.trade, eventId: "T01" } },
    { trade: { ...manual.trade, eventId: "A1" } },
    { trade: { ...manual.trade, channel: "CUSTOMER" } },
    { trade: { ...manual.trade, party: "not/allowed" } },
    { trade: { ...manual.trade, adjustment: undefined } },
    { trade: { ...manual.trade, snapshot: "not public" } },
  ])
    expect(() => auditLog(page({ ...manual, ...patch }))).toThrow();
  for (const patch of [
    { priorPrice: "0" },
    { price: "70050.00" },
    { quantity: "-0.05" },
    { pair: "BTC/BTC" },
    { parentId: "Q" },
    { price: 70050 },
  ])
    expect(() =>
      auditLog(
        page({ ...manual, trade: { ...manual.trade, adjustment: { ...change, ...patch } } }),
      ),
    ).toThrow();
  for (const patch of [{ result: "SUCCESS" }, { kind: "NO_QUOTE" }, { reason: "BOOK_STALE" }])
    expect(() => auditLog(page({ ...expired, ...patch }))).toThrow();
  for (const bad of [null, "x", { ...sample.auditLog.items[0], section: "trading" }])
    expect(() => auditLog(page(bad))).toThrow();
});

test("按改价人、机构、原报价与请求号精确过滤，不允许同号拒绝冒充报价", () => {
  const form = {
    actor: " dealer.1 ",
    party: "client",
    resourceId: "Q100",
    action: "QUOTE_ADJUSTED",
    from: "",
    until: "",
  };
  expect(auditQuery("trading", form, clock)).toEqual({
    ...trading,
    actor: "dealer.1",
    party: "client",
    resourceId: "Q100",
    action: "QUOTE_ADJUSTED",
  });
  for (const patch of [
    { actor: "a/b" },
    { party: "client/1" },
    { party: ".client" },
    { party: "a".repeat(65) },
    { resourceId: "x:y" },
    { resourceId: "x".repeat(65) },
    { action: "QUOTE" },
    { action: "REJECT_" },
  ])
    expect(auditQuery("trading", { ...form, ...patch }, clock)).toBeUndefined();
  for (const party of ["client.1", "client.1:HK", `c${".".repeat(63)}`]) {
    expect(auditQuery("trading", { ...form, party }, clock)?.party).toEqual(party);
    for (const scope of ["operations", "configuration"] as const)
      expect(auditQuery(scope, { ...form, actor: "dealer", party }, clock)).toBeUndefined();
  }
  expect(auditQuery("operations", { ...form, actor: "dealer" }, clock)).toBeUndefined();
  const first = auditLog(page(manual));
  checkAudit(first, { ...trading, actor: "dealer", party: "client", resourceId: "Q100" });
  checkAudit(first, { ...trading, resourceId: "Q101" });
  checkAudit(auditLog(page(refused)), {
    ...trading,
    actor: "alice",
    action: "REJECT_QUOTE_BOOK_STALE",
    resourceId: "try-1",
  });
  expect(() => checkAudit(first, { ...trading, party: "another" })).toThrow();
  expect(() => checkAudit(first, { ...trading, resourceId: "Q99" })).toThrow();
  expect(() => checkAudit(auditLog(page(expired)), { ...trading, resourceId: "Q100" })).toThrow();
});

test("授权只读用户用键盘按改价人追查当档价格及原因，派生不当作成交", async () => {
  const access = reader(),
    user = userEvent.setup();
  access.request
    .mockResolvedValueOnce(reply(sample.auditLog))
    .mockResolvedValueOnce(reply(sample.tradeAudit))
    .mockResolvedValueOnce(reply(page(manual)))
    .mockResolvedValueOnce(reply(sample.auditLog));
  render(view(access));
  await screen.findByText("STAFF_ADMIN");
  button("改价与拒绝记录").focus();
  await user.keyboard("{Enter}");
  await screen.findByText("已派生报价");
  expect(access.request.mock.calls[1]?.[1]?.query?.toString()).toBe("scope=trading&limit=50");
  const buttonRow = opened().getByText("手工改价");
  await user.click(buttonRow);
  for (const text of [
    "Q100",
    "70070",
    "0.05",
    "70050",
    "买入",
    "按授权调整该档",
    "BTC/USDT",
    "T503",
  ])
    expect(opened().getByText(text)).toBeVisible();
  expect(opened().getByText(/是否成交请核对原单/)).toBeVisible();
  expect(opened().queryByText("成功")).toBeNull();
  function field(name: string, value: string) {
    fireEvent.change(screen.getByLabelText(name), { target: { value } });
  }
  field("操作者", "dealer");
  field("目标机构", "client");
  field("交易事件码", "QUOTE_ADJUSTED");
  field("报价号或拒绝关联号", "Q100");
  await user.click(button("查询记录"));
  await screen.findByText("已派生报价");
  expect(access.request.mock.calls[2]?.[1]?.query?.toString()).toBe(
    "scope=trading&actor=dealer&action=QUOTE_ADJUSTED&resourceId=Q100&party=client&limit=50",
  );
  await user.click(button("后台操作"));
  await screen.findByText("STAFF_ADMIN");
  expect(screen.queryByText("已派生报价")).toBeNull();
  expect(
    access.request.mock.calls.every(
      ([path, opts]) => path === "/audit-log" && opts?.body === undefined,
    ),
  ).toBe(true);
});

test("只有明确的五种询价拒绝显示请求号，旧码只显示关联号和原码", async () => {
  const access = reader();
  const cases = [
    ["BOOK_STALE", "行情已过期"],
    ["NO_ROUTE", "所需交易腿无可用来源"],
    ["MARKET_CLOSED", "市场休市"],
    ["DIRECTION_LIMIT", "方向额度受限"],
    ["RISK_VALUATION", "风险估值不可用"],
  ] as const;
  const items = cases.map(([cause], i) => ({
    ...refused,
    kind: `REJECT_QUOTE_${cause}`,
    reason: `QUOTE_${cause}`,
    trade: { ...refused.trade, eventId: `T${400 - i}` },
  }));
  const unknown = {
    ...refused,
    kind: "REJECT_OTHER",
    reason: "OTHER",
    trade: { ...refused.trade, eventId: "T1" },
  };
  const sale = {
    ...manual,
    reason: "特殊\u200B文本",
    trade: { ...manual.trade, adjustment: { ...change, side: "SELL" } },
  };
  access.request
    .mockResolvedValueOnce(reply(sample.auditLog))
    .mockResolvedValueOnce(reply(page(sale, expired, ...items, unknown)));
  render(view(access));
  await enter();
  await screen.findByText("已派生报价");
  for (const summary of opened().getAllByText(/交易请求|手工改价/)) fireEvent.click(summary);
  expect(opened().getByText("卖出")).toBeVisible();
  expect(opened().getByText("特殊[U+200B]文本")).toBeVisible();
  expect(opened().getAllByText("询价请求号")).toHaveLength(5);
  expect(opened().getAllByText("关联编号（请求、报价或订单）")).toHaveLength(2);
  for (const [, label] of cases) expect(opened().getByText(label)).toBeVisible();
  for (const text of ["报价已过期", "REJECT_QUOTE_EXPIRED", "OTHER", "REJECT_OTHER"])
    expect(opened().getByText(text)).toBeVisible();
});

test("仅有格式符的历史备注可核对，隐藏长数字不会丢失同页拒绝", async () => {
  const access = reader();
  const masked = {
    ...manual,
    reason: "原备注含长数字，已隐藏",
    trade: { ...manual.trade, eventId: "T810" },
  };
  access.request
    .mockResolvedValueOnce(reply(sample.auditLog))
    .mockResolvedValueOnce(reply(page(masked, { ...manual, reason: "\uFEFF" }, expired)));
  render(view(access));
  await enter();
  await screen.findByText("交易请求");
  for (const summary of opened().getAllByText(/交易请求|手工改价/)) fireEvent.click(summary);
  expect(opened().getByText("[U+FEFF]")).toBeVisible();
  expect(opened().getByText("原备注含长数字，已隐藏")).toBeVisible();
  expect(opened().getByText("报价已过期")).toBeVisible();
});

test("撤去交易权限后立即清空价格，配置审计和客户均无入口", async () => {
  const initial = reader();
  initial.request
    .mockResolvedValueOnce(reply(sample.auditLog))
    .mockResolvedValueOnce(reply(page(manual)));
  const rendered = render(view(initial));
  await enter();
  await screen.findByText("已派生报价");
  const config = reader([...rights.filter((v) => v !== "RISK_READ"), "CONFIG_READ"]);
  config.request.mockResolvedValueOnce(reply(sample.auditLog));
  rendered.rerender(view(config));
  expect(screen.queryByText("已派生报价")).toBeNull();
  await screen.findByText("STAFF_ADMIN");
  expect(screen.queryByRole("button", { name: "改价与拒绝记录" })).toBeNull();
  expect(config.request.mock.calls[0]?.[1]?.query?.toString()).toBe("scope=operations&limit=50");
  for (const access of [
    reader(rights.filter((g) => g !== "OPS_ALL_PARTIES")),
    operator({ role: "customer", grants: rights }),
  ]) {
    rendered.rerender(view(access));
    expect(screen.getByRole("alert")).toBeVisible();
    expect(access.request).not.toHaveBeenCalled();
  }
});

test("同毫秒的拒绝可分页，旧事件号重现时拒绝整页", async () => {
  const access = reader();
  access.request
    .mockResolvedValueOnce(reply(sample.auditLog))
    .mockResolvedValueOnce(reply({ ...page(expired), nextCursor: "one" }))
    .mockResolvedValueOnce(
      reply({
        ...page({ ...expired, trade: { ...expired.trade, eventId: "T501" } }),
        nextCursor: "two",
      }),
    )
    .mockResolvedValueOnce(reply(page(expired)));
  render(view(access));
  await enter();
  await screen.findByText("已拒绝");
  fireEvent.click(button("下一页"));
  await screen.findByText("第 2 页");
  fireEvent.click(button("下一页"));
  expect(await screen.findByRole("alert")).toHaveTextContent("未取得可核实的记录");
  expect(screen.queryByText("已拒绝")).toBeNull();
});

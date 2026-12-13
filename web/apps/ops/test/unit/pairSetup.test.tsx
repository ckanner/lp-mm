import { webcrypto } from "node:crypto";
import * as wire from "@lpmm/contracts/policyboard";
import { businessTime } from "@lpmm/ui/BusinessTime";
import { act, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import checkup from "../../../../test/fixtures/checkup.json";
import sample from "../../../../test/fixtures/pair-setup.json";
import { item } from "../../../../test/policyExamples";
import { AuditLog } from "../../src/live/AuditLog";
import { Checkup } from "../../src/live/Checkup";
import { PolicyBoard } from "../../src/live/PolicyBoard";
import {
  checkRules,
  displayValue,
  maySet,
  preparePolicy,
  verifyPolicy,
} from "../../src/live/policy";
import { PendingWrite } from "../../src/live/Remote";
import { selectionFacts } from "../../src/live/selectionFacts";
import { transactions } from "../../src/live/transactions";
import { operator, reply, supervisor } from "../operator";

const { page, change, receipt, history } = sample;
const { resourceId: id, value, reason, operationId } = change;
const raw = page.items[0];
const offered = raw?.detail.options[0];
if (!raw || !offered) throw new Error("缺少独立批准的首配样例");
const row = wire.rule(raw);
const summary = { ...raw, detail: undefined };
const intent = { kind: "rule", row, input: { value, reason } } as const;
const at = "2026-12-13T22:43:55.120Z";
const actor = "installer";
const registry = "REGISTRY_READ";
const manager = (exclude = "", reader = false) => {
  const { profile } = supervisor([
    "CONFIG_READ",
    "AUDIT_READ",
    "CHECKS_READ",
    "BENEFICIARY_READ",
    registry,
    id,
  ]);
  return operator({
    ...profile,
    role: reader ? "ops-reader" : "operator",
    principal: actor,
    organization: "issuer",
    accounts: [],
    grants: profile.grants.filter((g) => g !== exclude),
  });
};
const desk = (access = manager(), target = id) => ({
  access,
  target,
  open: vi.fn(),
  submit: vi.fn(),
});
const button = (name: string | RegExp) => screen.getByRole("button", { name });
const click = (name: string | RegExp) => fireEvent.click(button(name));
const select = (selected = value) =>
  fireEvent.change(screen.getByLabelText("获批组合"), { target: { value: selected } });
const note = () =>
  fireEvent.change(screen.getByLabelText("操作原因"), { target: { value: reason } });
const panel = () => screen.getByRole("region", { name: "法币币对首配核对" });
const query = (access: ReturnType<typeof manager>) =>
  access.request.mock.calls.map(([path, options]) => `${path}?${options?.query}`);
beforeEach(() => {
  vi.useFakeTimers({ toFake: ["Date"] });
  vi.setSystemTime(new Date(at));
  vi.stubGlobal("crypto", webcrypto);
});
afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
  sessionStorage.clear();
});

test("首配必须核对全法人、客户币对、原值、敏感来源与有效批准", () => {
  const read = (patch: object, access = manager(), asOf = page.asOf) =>
    checkRules(
      wire.rules({ ...page, asOf, items: [{ ...raw, ...patch }] }),
      { id, section: "pairs" },
      "0",
      access,
    );
  read({});
  read({ editable: false });
  for (const patch of [
    { source: "ops_resources" },
    { sensitive: false },
    { unit: "" },
    { party: "" },
    { pair: "BTC" },
    { subject: "client" },
    { instrument: "BTC/EUR" },
    { account: "extra" },
    { venue: "fx" },
    { value: "created" },
    { version: "0" },
    { options: [], detail: { ...raw.detail, options: [] }, editable: false },
  ]) {
    expect(() => read(patch)).toThrow();
  }
  expect(() => read({}, manager(), offered.setup.until)).toThrow();
  expect(displayValue(row, row.value)).toBe("未配置");
  expect(displayValue(row, value)).toBe("local-set 模板");
  const blocked = manager(registry);
  expect(() => read({}, blocked)).toThrow();
  expect(maySet(blocked, row, value)).toBe(false);
  expect(() => preparePolicy(blocked, operationId, intent)).toThrow();
  const access = manager();
  expect(maySet(access, row, value)).toBe(true);
  expect(maySet(access, wire.rule({ ...raw, editable: false }), value)).toBe(false);
  expect(maySet(access, wire.rule(summary), value)).toBe(false);
  expect(maySet(access, row, "other")).toBe(false);
  expect(() =>
    transactions(access).submit(
      {
        kind: "change",
        section: "pairs",
        input: {
          resourceId: id,
          expectedVersion: "1",
          value,
          reason,
        },
      },
      operationId,
    ),
  ).toThrow();
  expect(access.request).not.toHaveBeenCalled();
  const input = preparePolicy(access, operationId, intent);
  expect(input.path).toBe("/rules");
  expect(JSON.parse(input.body)).toEqual(change);
  vi.setSystemTime(Date.parse(offered.setup.until));
  expect(() => preparePolicy(access, operationId, intent)).toThrow();
});

test("法币向导首配仅列获批组合，不显示开关或写入空白表单", async () => {
  const ctx = desk(manager(), "FIAT");
  ctx.access.request
    .mockResolvedValueOnce(reply(checkup))
    .mockResolvedValueOnce(reply({ ...page, items: [item("PAIR_ENABLED")], nextCursor: "more" }))
    .mockResolvedValueOnce(reply({ ...page, items: [item("PAIR_ENABLED"), summary] }))
    .mockResolvedValueOnce(reply(page));
  const view = render(<Checkup desk={ctx} page="guides" />);
  fireEvent.click(await screen.findByRole("button", { name: "核对获批首配" }));
  expect(ctx.open).toHaveBeenCalledExactlyOnceWith(
    "rules",
    "",
    expect.objectContaining({
      ruleSection: "pairs",
      via: "guides",
      returnTarget: "FIAT",
    }),
  );
  expect(button("前往币对管理")).toBeVisible();
  view.unmount();
  const origin = ctx.open.mock.calls[0]?.[2];
  render(<PolicyBoard page="rules" desk={{ ...ctx, target: "", origin }} />);
  expect(screen.getByLabelText("配置类别")).toBeDisabled();
  await screen.findByText(/本页没有可见的首配组合/);
  expect(screen.queryByRole("button", { name: /客户币对开关/ })).toBeNull();
  expect(screen.queryByLabelText("操作原因")).toBeNull();
  click("下一页");
  fireEvent.click(await screen.findByRole("button", { name: /法币币对首配/ }));
  await screen.findByLabelText("获批组合");
  expect(screen.getAllByRole("article")).toHaveLength(1);
  expect(query(ctx.access)).toEqual([
    "/checkup?limit=50",
    "/rules?section=pairs&limit=50",
    "/rules?section=pairs&limit=50&cursor=more",
    `/rules?section=pairs&id=${id}&limit=50`,
  ]);
  expect(ctx.submit).not.toHaveBeenCalled();
});

test("模拟缺少产品时跨页仅列该法币获批首配，无命中不回退到首行或同币开关", async () => {
  const first = {
    ...page,
    items: [
      { ...summary, resourceId: `PAIR_SETUP-${"b".repeat(24)}`, pair: "BTC/JPY" },
      { ...item("PAIR_ENABLED"), pair: "BTC/EUR" },
    ],
  };
  const ctx = desk(manager(), "");
  const origin = {
    via: "checkup",
    label: "模拟启用 EUR · 该法币没有可检查的启用产品",
    returnTarget: `RED@C-${"a".repeat(32)}@EUR`,
    ruleSection: "pairs",
    scope: {
      code: "NO_ROUTE",
      section: "pairs",
      currency: "EUR",
      asOf: checkup.asOf,
      settingsRevision: row.version,
    },
  } as const;
  ctx.access.request
    .mockResolvedValueOnce(reply({ ...first, nextCursor: "more" }))
    .mockResolvedValueOnce(
      reply({
        ...page,
        items: [
          { ...summary, resourceId: `PAIR_SETUP-${"c".repeat(24)}`, party: "other" },
          summary,
        ],
      }),
    )
    .mockResolvedValueOnce(reply(page))
    .mockResolvedValueOnce(reply(first));
  render(<PolicyBoard page="rules" desk={{ ...ctx, origin }} />);
  await screen.findByText(/仅列出以 EUR 计价的获批首配组合/);
  expect(screen.getAllByRole("article")).toHaveLength(2);
  expect(button(/法币币对首配.*other.*BTC\/EUR/)).toBeVisible();
  expect(screen.queryByRole("button", { name: /JPY|客户币对开关/ })).toBeNull();
  expect(screen.queryByLabelText("获批组合")).toBeNull();
  click(/法币币对首配.*client.*BTC\/EUR/);
  await screen.findByLabelText("获批组合");
  select();
  expect(screen.getByText("EUR/USD · 除以汇率")).toBeVisible();
  click("重新读取");
  await screen.findByText(/未找到与原对象精确匹配/);
  click("按新开法币向导核对");
  expect(ctx.open).toHaveBeenCalledExactlyOnceWith("guides", "FIAT", origin);
  expect(screen.queryByRole("article")).toBeNull();
  expect(screen.queryByLabelText("获批组合")).toBeNull();
  expect(query(ctx.access)).toEqual([
    "/rules?section=pairs&limit=50",
    "/rules?section=pairs&limit=50&cursor=more",
    `/rules?section=pairs&id=${id}&limit=50`,
    "/rules?section=pairs&limit=50",
  ]);
  expect(ctx.submit).not.toHaveBeenCalled();
});

test("获批组合逐主体展示路线、精度、各档及影响，改选清空理由，二次确认只交原意图", async () => {
  const ctx = desk();
  const extra = { ...offered, value: "another" };
  const detail = { ...raw.detail, options: [offered, extra] };
  const current = { ...raw, detail, options: [value, extra.value] };
  ctx.access.request.mockResolvedValueOnce(reply({ ...page, items: [current] }));
  render(<PolicyBoard page="rules" desk={ctx} />);
  fireEvent.click(await screen.findByRole("button", { name: /法币币对首配/ }));
  expect(screen.getByLabelText("获批组合")).toHaveValue("");
  note();
  expect(button("复核币对首配")).toBeDisabled();
  select();
  expect(screen.getByLabelText("操作原因")).toHaveValue("");
  note();
  select(extra.value);
  expect(screen.getByLabelText("操作原因")).toHaveValue("");
  select();
  const facts = () => {
    const scope = within(panel());
    for (const label of [
      "issuer",
      /建立客户产品及 2 个主体.*仍关闭/,
      "EUR · 保持关闭，版本 1 不变",
      "每 1 BTC 以 EUR 计价",
      "数量 8 位 · 价格 2 位 · 金额 2 位",
      "BTC/USDT",
      "EUR/USD · 除以汇率",
      /锚定汇率 1.*0\.99.*1\.01/,
      "300000 USDT",
      /22:43:54\.153472 UTC 至 .*23:43:54\.153472 UTC/,
      /23:43:53\.994243 UTC.*不含/,
      "client",
      "dealer",
      /币对 11 基点.*改价偏离上限 30 基点/,
      /币对 14 基点.*基准 12 基点/,
      /报价 30000 毫秒.*仅可成交一次.*86400 秒/,
      /允许分次成交/,
      /binance-fixture.*loopback:legs:desk.*点差 10 基点/,
      /binance-fixture.*点差 未单设/,
    ]) {
      expect(scope.getByText(label)).toBeVisible();
    }
    expect(scope.getAllByText(/多头 200000 USD.*空头 200000 USD/)).toHaveLength(2);
    expect(scope.getAllByText(/EUR\/USD.*fx-EUR.*paper-fx-EUR/)).toHaveLength(2);
    expect(scope.getAllByText(/数量至 .* BTC · 附加 0 基点/)).toHaveLength(6);
  };
  facts();
  note();
  click("复核币对首配");
  expect(ctx.submit).not.toHaveBeenCalled();
  facts();
  expect(screen.queryByLabelText("获批组合")).toBeNull();
  click("返回修改");
  expect(screen.getByLabelText("获批组合")).toHaveValue(value);
  click("复核币对首配");
  click("确认币对首配");
  expect(ctx.submit).toHaveBeenCalledExactlyOnceWith(
    { ...intent, row: current },
    expect.stringMatching(/^[a-f0-9-]{36}$/),
  );
});

test("未满足账户、只读、资源缺权或原申请待查时仍能核对脱敏组合，不能创建", async () => {
  for (const restriction of ["missing", "reader", "field", "pending"]) {
    const ctx = desk(manager(restriction === "field" ? id : "", restriction === "reader"));
    const missing = restriction === "missing";
    ctx.access.request.mockResolvedValueOnce(
      reply({
        ...page,
        items: [
          missing
            ? { ...raw, editable: false, description: "请先核对双币结算与待分配户，法币仍关闭。" }
            : raw,
        ],
      }),
    );
    const view = render(
      <PendingWrite value={restriction === "pending"}>
        <PolicyBoard page="rules" desk={ctx} />
      </PendingWrite>,
    );
    fireEvent.click(await screen.findByRole("button", { name: /法币币对首配/ }));
    if (missing) expect(screen.getByText(/请先核对双币结算/)).toBeVisible();
    expect(screen.getByText(/仅可查阅/)).toBeVisible();
    select();
    expect(screen.getByText("dealer")).toBeVisible();
    expect(screen.queryByLabelText("操作原因")).toBeNull();
    expect(screen.queryByRole("button", { name: /复核币对首配|确认币对首配/ })).toBeNull();
    expect(ctx.submit).not.toHaveBeenCalled();
    view.unmount();
  }
});

test.each(["timer", "click"])("首配复核遇到批准截止，定时及点击分别拦截 %s", async (kind) => {
  const ctx = desk();
  ctx.access.request.mockResolvedValueOnce(reply(page));
  render(<PolicyBoard page="rules" desk={ctx} />);
  fireEvent.click(await screen.findByRole("button", { name: /法币币对首配/ }));
  const cutoff = Date.parse(offered.setup.until);
  vi.useFakeTimers();
  vi.setSystemTime(cutoff - 501);
  select();
  note();
  click("复核币对首配");
  expect(button("确认币对首配")).toBeEnabled();
  if (kind === "timer")
    await act(async () => {
      vi.advanceTimersByTime(501);
    });
  else {
    vi.setSystemTime(cutoff);
    click("确认币对首配");
  }
  expect(screen.getByRole("alert")).toHaveTextContent("组合已失效");
  expect(screen.queryByRole("button", { name: "确认币对首配" })).toBeNull();
  expect(ctx.submit).not.toHaveBeenCalled();
});

test("无兑换腿、新建关闭行、反向零小数及微秒交收均按原值显示", () => {
  const option = row.detail?.options[0];
  if (!option || !("setup" in option)) throw Error("首配项缺失");
  const setup = { ...option.setup, always: true, sessions: [], fiatVersion: "0" };
  const facts = (patch: Partial<typeof option.setup>, pair: string) =>
    Object.fromEntries(
      selectionFacts("原", { ...option, setup: { ...setup, ...patch } }, businessTime("UTC"), pair),
    );
  const usd = facts(
    {
      currency: "USD",
      spot: "",
      fx: "",
      fxOp: "NONE",
      subjects: setup.subjects.map((s) => ({
        ...s,
        routes: [],
        settleWithinUs: "13",
        pairBps: "0",
      })),
    },
    "USDT/USD",
  );
  expect(usd).toMatchObject({
    原现货腿: "无需现货腿",
    原兑换腿: "无需兑换腿",
    原产品时段: "全天",
    原法币开关: "USD · 新建第 1 版并保持关闭",
    "原主体 1 · 点差": expect.stringContaining("币对 0 基点"),
    "原主体 1 · 报价与交收": expect.stringContaining("交收时限 0.000013 秒"),
  });
  const jpy = facts(
    { currency: "JPY", fx: "USD/JPY", fxOp: "MULTIPLY", amountScale: 0 },
    "BTC/JPY",
  );
  expect(jpy.原兑换腿).toBe("USD/JPY · 乘以汇率");
  expect(jpy.原精度).toContain("金额 0 位");
});

test("首配同名替换与明确拒绝清除旧意图，超时查原编号并复核组合及授权", async () => {
  const access = manager(),
    service = transactions(access),
    signal = new AbortController().signal;
  const issue = { operationId, requestId: "request-1" };
  const changeReceipt = (patch: object) => ({ ...receipt, audit: { ...receipt.audit, ...patch } });
  for (const patch of [{ currency: "USD" }, { oldValue: "0" }, { newValue: "user/input" }])
    expect(() => verifyPolicy(JSON.stringify(changeReceipt(patch)), "rules")).toThrow();
  access.request
    .mockResolvedValueOnce(
      reply({ ...issue, operationId: "before", code: "VERSION_CONFLICT" }, 409),
    )
    .mockResolvedValueOnce(reply({ ...issue, code: "RESULT_UNKNOWN" }, 503))
    .mockResolvedValueOnce(reply(changeReceipt({ newValue: "another" })))
    .mockResolvedValueOnce(reply(receipt));
  expect(await service.submit(intent, "before")).toMatchObject({
    kind: "rejected",
    message: expect.stringContaining("版本已变化"),
  });
  expect(service.current()).toBeUndefined();
  expect(await service.submit(intent, operationId)).toMatchObject({ kind: "unknown" });
  expect(service.current()).toEqual({ page: "rules", operationId });
  expect(() => service.submit(intent, "NO-RETRY")).toThrow();
  const resumed = transactions(access);
  expect((await resumed.inspect(signal)).kind).toBe("unknown");
  expect(resumed.current()?.operationId).toBe(operationId);
  const recovered = await resumed.inspect(signal);
  expect(recovered).toMatchObject({
    kind: "saved",
    resource: id,
    message: expect.stringContaining("配置版本 2，首配时法人法币仍关闭"),
  });
  expect(resumed.current()).toBeUndefined();
  expect(
    access.request.mock.calls.map(([path, o]) => [path, o?.body ? JSON.parse(o.body) : null]),
  ).toEqual([
    ["/rules", { ...change, operationId: "before" }],
    ["/rules", change],
    [`/operations/${operationId}`, null],
    [`/operations/${operationId}`, null],
  ]);
  const revoked = "revoked";
  access.request.mockResolvedValueOnce(
    reply({ ...issue, operationId: revoked, code: "RESULT_UNKNOWN" }, 503),
  );
  await service.submit(intent, revoked);
  const reduced = manager(registry);
  reduced.request.mockResolvedValueOnce(
    reply({ ...receipt, operationId: revoked, audit: { ...receipt.audit, operationId: revoked } }),
  );
  const denied = transactions(reduced);
  expect((await denied.inspect(signal)).kind).toBe("unknown");
  expect(denied.current()?.operationId).toBe(revoked);
});

test("创建后按客户币对重读，不再取已消耗的候选明细", async () => {
  const ctx = desk();
  ctx.access.request.mockResolvedValueOnce(reply({ ...page, items: [item("PAIR_ENABLED")] }));
  render(<PolicyBoard page="rules" desk={{ ...ctx, pin: { id, version: "2" } }} />);
  await screen.findByRole("article");
  expect(screen.getByLabelText("配置类别")).toHaveValue("pairs");
  expect(query(ctx.access)).toEqual(["/rules?section=pairs&limit=50"]);
});

test("首配历史核实法人和原申请后显示当时全部主体，不重建现有模板或授予写权", async () => {
  const { actor, effectiveAt: at, section, kind, oldValue, newValue, resourceId } = history.audit;
  const record = {
    asOf: at,
    items: [
      {
        actor,
        at,
        section,
        kind,
        oldValue,
        newValue,
        resourceId,
        operationId,
        reason,
        address: "本地",
        result: "SUCCESS",
      },
    ],
    nextCursor: "",
  };
  for (const absent of [registry, ""]) {
    const ctx = desk(manager(absent, true), "");
    ctx.access.request.mockResolvedValueOnce(reply(record)).mockResolvedValueOnce(reply(history));
    const view = render(<AuditLog desk={ctx} scope="configuration" />);
    fireEvent.click(await screen.findByText("RULE_MANAGE"));
    if (absent) {
      expect(screen.queryByRole("button", { name: /查看当时参数/ })).toBeNull();
      expect(ctx.access.request).toHaveBeenCalledTimes(1);
    } else {
      click(/查看当时参数 · 法币币对首配/);
      const snapshot = within(await screen.findByRole("region", { name: "变更时参数" }));
      for (const field of [
        "改前 · 未配置",
        "改后 · local-set",
        "产品与主体策略版本",
        "0 → 1",
        "1 → 2",
        "EUR/USD · 除以汇率",
        "client",
        "dealer",
        change.detailFingerprint,
      ]) {
        expect(snapshot.getAllByText(field).length).toBeGreaterThan(0);
      }
      expect(snapshot.getAllByText(/数量至/)).toHaveLength(6);
      expect(snapshot.queryByText("主体", { exact: true })).toBeNull();
      expect(screen.queryByRole("button", { name: /复核币对首配|确认币对首配/ })).toBeNull();
      expect(query(ctx.access)[1]).toBe(
        `/rule-history?operationId=${operationId}&actor=${actor}&resourceId=${id}`,
      );
      expect(ctx.access.request).toHaveBeenCalledTimes(2);
    }
    view.unmount();
  }
});

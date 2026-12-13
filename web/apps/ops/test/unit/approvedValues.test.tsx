import * as w from "@lpmm/contracts/policyboard";
import { BusinessTime, businessTime } from "@lpmm/ui/BusinessTime";
import { fireEvent, render, screen } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import commands from "../../../../test/fixtures/board-commands.json";
import sample from "../../../../test/fixtures/rule-details.json";
import { reason, spread } from "../../../../test/policyExamples";
import { PolicyBoard } from "../../src/live/PolicyBoard";
import { checkRules, maySet, preparePolicy } from "../../src/live/policy";
import { transactions } from "../../src/live/transactions";
import { reply, supervisor } from "../operator";

function checked<T>(input: T | undefined): T {
  if (input === undefined) throw new Error("缺少复核样例");
  return input;
}
const template = checked(sample.QUOTE_TEMPLATE.items[0]);
const rating = checked(sample.RATING.items[0]);
const schedule = checked(sample.SCHEDULE.items[0]);
const old = template.detail.current;
const small = checked(template.detail.options[0]);
const pause = checked(schedule.detail.options[0]);
const normal = schedule.detail.current;
const current = rating.detail.current;
const manager = () =>
  supervisor([
    "CONFIG_READ",
    template.resourceId,
    rating.resourceId,
    schedule.resourceId,
    spread.resourceId,
  ]);
afterEach(() => sessionStorage.clear());

test("超长变更只凭本次明细申请号和明确回滚解锁，查回、错号及普通操作继续保留", async () => {
  const submit = {
    kind: "rule",
    row: w.rule(schedule),
    input: { value: pause.value, reason },
  } as const;
  const requestId = "R-oversize";
  const code = "REPORT_TOO_LARGE";
  const operationId = "rule-history-8";
  const issue = { code, requestId, currentVersion: "", operationId };
  const access = manager();
  const writes = transactions(access);
  access.request.mockResolvedValueOnce(reply(issue, 422));
  expect(await writes.submit(submit, operationId)).toMatchObject({
    kind: "rejected",
    message: expect.stringContaining("变更记录过长"),
  });
  expect(writes.current()).toBeUndefined();
  access.request.mockResolvedValueOnce(reply({ code: "INVALID_CONFIG", requestId }, 422));
  expect((await writes.submit(submit, "rule-history-9")).kind).toBe("rejected");
  expect(access.request).toHaveBeenCalledTimes(2);
  for (const [body, status, command] of [
    [{ code, requestId }, 422, submit],
    [{ ...issue, operationId: "another" }, 422, submit],
    [issue, 503, submit],
    [issue, 422, { kind: "rule", row: w.rule(spread), input: { value: "20", reason } }],
  ] as const) {
    sessionStorage.clear();
    access.request.mockResolvedValueOnce(reply(body, status));
    expect((await writes.submit(command, operationId)).kind).toBe("unknown");
    expect(writes.current()?.operationId).toBe(operationId);
    access.request.mockResolvedValueOnce(reply(issue, 422));
    expect((await writes.inspect(new AbortController().signal)).kind).toBe("unknown");
    expect(writes.current()?.operationId).toBe(operationId);
  }
});

test("整笔核对类型、原值、候选顺序及摘要，列表和单查不能互换", () => {
  for (const page of Object.values(sample)) {
    const row = checked(page.items[0]);
    const id = row.resourceId;
    const wire = w.rules(page);
    checkRules(wire, { id }, "0");
    const summary = { ...row, detail: undefined };
    checkRules(w.rules({ ...page, items: [summary] }), {}, "0");
    expect(() => checkRules(wire, {}, "0")).toThrow();
    expect(() => checkRules(w.rules({ ...page, items: [summary] }), { id }, "0")).toThrow();
    expect(() => checkRules({ ...wire, nextCursor: "hidden" }, { id }, "0")).toThrow();
    const detail = row.detail;
    for (const patch of [
      { fingerprint: detail.fingerprint.slice(1) },
      { fingerprint: "A".repeat(64) },
      { fingerprint: "x".repeat(64) },
      { marker: "unapproved" },
      { current: null },
      { options: [] },
      { current: { ...detail.current, value: "other" } },
      { options: detail.options.map((x) => ({ ...x, value: "replacement" })) },
    ])
      expect(() => w.rule({ ...row, detail: { ...detail, ...patch } })).toThrow();
    expect(() => w.rule({ ...spread, detail })).toThrow();
    expect(() =>
      w.rule({ ...row, detail: { ...detail, current: { ...detail.current, note: "unknown" } } }),
    ).toThrow();
  }
  expect(() => w.rule({ ...rating, options: [...rating.options].reverse() })).toThrow();
  const mixed = { ...current, value: small.value };
  expect(() => w.rule({ ...template, detail: { ...template.detail, options: [mixed] } })).toThrow();
  expect(() =>
    w.rule({ ...template, options: [""], detail: { ...template.detail, options: [old] } }),
  ).toThrow();
  for (const [row, count, option] of [
    [template, 32, small],
    [schedule, 128, pause],
    [rating, 32, current],
  ] as const) {
    const check = (n: number) => {
      const keys = Array.from({ length: n }, (_, i) => `v${i}`);
      return w.rule({
        ...row,
        options: keys,
        detail: { ...row.detail, options: keys.map((value) => ({ ...option, value })) },
      });
    };
    expect(check(count).options).toHaveLength(count);
    expect(() => check(count + 1)).toThrow();
  }
});
test("旧五档可查，新候选至多四档，数量严格递增且基点不递减", () => {
  const choose = (tiers: unknown[]) =>
    w.rule({ ...template, detail: { ...template.detail, options: [{ ...small, tiers }] } });
  const one = { through: "0.000000000000000001", extraBps: "1" };
  const two = { through: "0.000000000000000002", extraBps: "2" };
  const tick = { through: "99999999999999999999.999999999999999998", extraBps: "2" };
  const next = {
    through: "99999999999999999999.999999999999999999",
    extraBps: "9999.999999999999999999",
  };
  expect(choose([one, two, tick, next]).detail).toBeDefined();
  for (const tiers of [
    [],
    old.tiers,
    [...old.tiers, two],
    [one, one],
    [two, one],
    [one, { ...two, extraBps: "0.99" }],
    [{ ...one, through: "0" }],
    [{ ...one, through: 1 }],
    [{ ...one, extraBps: "10000" }],
    [{ ...one, extraBps: "-1" }],
    [{ ...one, through: "1".repeat(39) }],
    [{ ...one, through: "0.0000000000000000001" }],
  ])
    expect(() => choose(tiers)).toThrow();
  for (const multiplier of ["0", "-1", "1.0000000000000000000", 1])
    expect(() =>
      w.rule({ ...rating, detail: { ...rating.detail, current: { ...current, multiplier } } }),
    ).toThrow();
  const changed = { ...current, value: "A.old" };
  expect(
    w.rule({ ...rating, value: changed.value, detail: { ...rating.detail, current: changed } })
      .value,
  ).toBe("A.old");
  expect(() =>
    w.rule({
      ...rating,
      options: [changed.value],
      detail: { ...rating.detail, options: [changed] },
    }),
  ).toThrow();
});
test("营业和暂停窗口分开排序，UTC 微秒不丢失，全天仍可暂停", () => {
  const valid = (patch: object) =>
    w.rule({ ...schedule, detail: { ...schedule.detail, current: { ...normal, ...patch } } });
  const window = checked(pause.pauses[0]);
  const later = { start: window.end, end: "2026-01-01T00:00:00.000457Z" };
  valid({ pauses: [window, later] });
  valid({ always: false, sessions: [window, later] });
  for (const patch of [
    { zone: "Z" },
    { sessions: [window] },
    { always: false, sessions: [] },
    { pauses: [window, window] },
    { pauses: [later, window] },
    { always: false, sessions: [later, window] },
    { pauses: [{ ...later, start: later.end }] },
    { pauses: [{ ...window, start: "1970-01-01T00:00:00.000000Z" }] },
    { pauses: [{ ...window, start: "2026-01-01T00:00:00.000Z" }] },
    { maxLevels: "2" },
    { maxLevels: 1.5 },
    { maxLevels: 0 },
    { maxLevels: 1001 },
  ])
    expect(() => valid(patch)).toThrow();
  valid({ maxLevels: 1 });
  valid({ maxLevels: 1000 });
});
test("旧配置写入口不得绕过摘要，批准参数只上传预览过的版本摘要和选项", () => {
  const access = manager();
  for (const example of [template, rating, schedule]) {
    const row = w.rule(example);
    const value = checked(example.detail.options[0]).value;
    const list = w.rule({ ...example, detail: undefined });
    const prepare = (candidate: w.Rule) =>
      preparePolicy(access, "OP-8", { kind: "rule", row: candidate, input: { value, reason } });
    expect(maySet(access, list, value)).toBe(false);
    expect(() => prepare(list)).toThrow();
    const result = JSON.parse(prepare(row).body);
    expect(result).toEqual({
      operationId: "OP-8",
      oldValue: row.value,
      value,
      expectedVersion: row.version,
      resourceId: row.resourceId,
      reason,
      detailFingerprint: example.detail.fingerprint,
    });
    for (const detailFingerprint of [undefined, "", example.detail.fingerprint.toUpperCase()])
      expect(() => w.change({ ...result, detailFingerprint })).toThrow();
    expect(() =>
      transactions(access).submit({
        kind: "change",
        section: "prices",
        input: { value, reason, expectedVersion: row.version, resourceId: row.resourceId },
      }),
    ).toThrow();
  }
  expect(() =>
    w.change({ ...commands.ruleChange, detailFingerprint: rating.detail.fingerprint }),
  ).toThrow();
  expect(access.request).not.toHaveBeenCalled();
});
test("复核页同时展示两组实际档位、预存倍率或微秒时窗，改选不沿用理由", async () => {
  for (const [page, before, after] of [
    [sample.QUOTE_TEMPLATE, "数量至 0.4 BTC · 附加 2.5 基点", "数量至 0.02 BTC · 附加 1 基点"],
    [sample.RATING, "4 倍", "1.5 倍"],
    [sample.SCHEDULE, "全天开放，扣除暂停时段", /00:00:00\.000123 UTC 至 .*00:00:00\.000456 UTC/],
  ] as const) {
    const row = checked(page.items[0]);
    const submit = vi.fn();
    const access = manager();
    access.request.mockResolvedValue(reply(page));
    const target = row.resourceId;
    const view = render(
      <PolicyBoard page="rules" desk={{ access, submit, open: vi.fn(), target }} />,
    );
    fireEvent.click(await screen.findByRole("button", { name: new RegExp(row.name) }));
    expect(await screen.findByText(before)).toBeVisible();
    const value = checked(row.detail.options[0]).value;
    fireEvent.change(screen.getByLabelText("操作原因"), { target: { value: reason } });
    fireEvent.change(screen.getByLabelText("新值"), { target: { value } });
    expect(screen.getByLabelText("操作原因")).toHaveValue("");
    expect(screen.getByText(after)).toBeVisible();
    fireEvent.change(screen.getByLabelText("操作原因"), { target: { value: reason } });
    fireEvent.click(screen.getByRole("button", { name: "复核参数变更" }));
    expect(screen.getByText(before)).toBeVisible();
    expect(screen.getByText(after)).toBeVisible();
    expect(submit).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole("button", { name: "确认参数变更" }));
    expect(submit).toHaveBeenCalledWith(
      { kind: "rule", row, input: { reason, value } },
      expect.any(String),
    );
    view.unmount();
  }
});

test("具名配置必须核对对象、来源、计量单位和资金敏感标记", () => {
  for (const [example, fields] of [
    [
      template,
      [
        { party: "" },
        { subject: "" },
        { pair: "BTC" },
        { source: "ops_policy_versions" },
        { unit: "bps" },
      ],
    ],
    [rating, [{ party: "" }, { unit: "BTC" }]],
    [
      schedule,
      [
        { source: "ops_resources" },
        { unit: "" },
        { venue: "" },
        { instrument: "USD" },
        { account: "" },
      ],
    ],
  ] as const) {
    for (const changes of [{ sensitive: false }, ...fields]) {
      const current = w.rule({ ...example, ...changes });
      const data = w.rules({ ...sample.SCHEDULE, items: [current] });
      expect(() => checkRules(data, { id: current.resourceId }, "0")).toThrow();
      expect(() =>
        preparePolicy(manager(), "OP-8", {
          kind: "rule",
          row: current,
          input: { value: checked(current.options[0]), reason },
        }),
      ).toThrow();
    }
  }
});
test("具名列表选中后按资源和分区重读完整参数，版本回退不能提交", async () => {
  for (const example of Object.values(sample)) {
    const row = checked(example.items[0]);
    const access = manager(),
      submit = vi.fn();
    const read = { ...example, items: [{ ...row, detail: undefined }] };
    access.request
      .mockResolvedValueOnce(reply(read))
      .mockResolvedValueOnce(reply({ ...example, items: [{ ...row, version: "2" }] }))
      .mockResolvedValueOnce(reply(example));
    const view = render(
      <PolicyBoard page="rules" desk={{ access, submit, open: vi.fn(), target: "" }} />,
    );
    const toggle = await screen.findByRole("button", { name: new RegExp(row.name) });
    fireEvent.click(toggle);
    expect(await screen.findByRole("alert")).toBeVisible();
    expect(screen.queryByLabelText("新值")).toBeNull();
    fireEvent.click(toggle);
    fireEvent.click(toggle);
    expect(await screen.findByLabelText("新值")).toBeEnabled();
    expect(access.request).toHaveBeenCalledTimes(3);
    for (const [path, init] of access.request.mock.calls.slice(1)) {
      expect(path).toBe("/rules");
      expect(init?.query?.get("id")).toBe(row.resourceId);
      expect(init?.query?.get("section")).toBe(row.section);
      expect(init?.body).toBeUndefined();
    }
    expect(submit).not.toHaveBeenCalled();
    view.unmount();
  }
});

test("夏令时回拨时区分同一当地时间的两次出现", async () => {
  const access = manager();
  const pauses = [{ start: "2026-11-01T05:30:00.000123Z", end: "2026-11-01T06:30:00.000123Z" }];
  const detail = { ...schedule.detail, current: { ...normal, pauses } };
  access.request.mockResolvedValue(reply({ ...sample.SCHEDULE, items: [{ ...schedule, detail }] }));
  render(
    <BusinessTime value={businessTime("America/New_York")}>
      <PolicyBoard
        page="rules"
        desk={{ access, submit: vi.fn(), open: vi.fn(), target: schedule.resourceId }}
      />
    </BusinessTime>,
  );
  fireEvent.click(await screen.findByRole("button", { name: new RegExp(schedule.name) }));
  expect(
    await screen.findByText(
      "2026-11-01 01:30:00.000123 America/New_York (GMT-04:00) 至 2026-11-01 01:30:00.000123 America/New_York (GMT-05:00)",
    ),
  ).toBeVisible();
});

test("时段只剩当前定义仍能查看全部窗口，不出现同值写入入口", async () => {
  const access = manager(),
    submit = vi.fn();
  const current = {
    ...schedule,
    editable: false,
    options: [],
    detail: { ...schedule.detail, options: [] },
  };
  access.request.mockResolvedValue(reply({ ...sample.SCHEDULE, items: [current] }));
  render(
    <PolicyBoard
      page="rules"
      desk={{ access, submit, open: vi.fn(), target: schedule.resourceId }}
    />,
  );
  fireEvent.click(await screen.findByRole("button", { name: new RegExp(schedule.name) }));
  expect(await screen.findByText(/当前参数只可查阅/)).toBeVisible();
  expect(screen.getByText(/全天开放，扣除暂停时段/)).toBeVisible();
  expect(screen.queryByLabelText("新值")).toBeNull();
  expect(submit).not.toHaveBeenCalled();
});

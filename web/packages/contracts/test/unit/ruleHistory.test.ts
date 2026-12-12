import { expect, test } from "vitest";
import sample from "../../../../test/fixtures/rule-history.json";
import { read } from "../../src/operations";
import { historyKind, ruleHistory } from "../../src/policyboard";

const {
  QUOTE_TEMPLATE: template,
  SCHEDULE: schedule,
  RATING: rating,
  LEGACY_UNAVAILABLE: legacy,
} = sample;
const recorded = [template, schedule, rating];
const rejected = (value: unknown) => expect(() => ruleHistory(value)).toThrow();
test("历史明细绑定成功规则类型与分区，旧记录缺证据不能借用新内容", () => {
  for (const row of Object.values(sample)) {
    expect(read(ruleHistory, JSON.stringify(row))).toEqual(row);
    expect(historyKind(row.audit)).toBe(row.audit.resourceId.split("-")[0]);
    for (const patch of [
      { section: "cash" },
      { kind: "BANK_REVEAL" },
      { resourceId: "OTHER-1234" },
      { resourceId: row.audit.resourceId.slice(0, -1) },
      { resourceId: `${row.audit.resourceId}0` },
      { resourceId: `${row.audit.resourceId.slice(0, -1)}x` },
    ])
      rejected({ ...row, audit: { ...row.audit, ...patch } });
    rejected({ ...row, status: "PROVISIONAL" });
    rejected({ ...row, unverified: true });
    expect(() =>
      read(ruleHistory, JSON.stringify(row).replace("{", '{ "a\\u0075dit":null,')),
    ).toThrow();
  }
  expect(() => read(ruleHistory, JSON.stringify(template) + " ".repeat(65536))).toThrow();
  for (const base of [rating, template]) {
    const audit = { ...base.audit, kind: base.detail.kind, oldValue: base.audit.newValue };
    expect(ruleHistory({ status: "LEGACY_UNAVAILABLE", audit }).detail).toBeUndefined();
    rejected({ ...base, audit: { ...base.audit, kind: base.detail.kind } });
  }
  rejected({ ...legacy, audit: { ...schedule.audit, kind: "SCHEDULE" } });
  rejected({ ...legacy, detail: template.detail });
  rejected({ ...legacy, detail: null });
  rejected({ ...legacy, status: "RECORDED" });
  rejected({ ...rating, status: "LEGACY_UNAVAILABLE" });
  rejected({ ...template, audit: { ...template.audit, kind: "RATING" } });
});
test("变更版本逐一递增，审计版本、资源、币种和原新选项须同时吻合", () => {
  for (const row of recorded) {
    const { audit, detail } = row;
    rejected({ ...row, detail: undefined });
    for (const patch of [
      { kind: "RULE" },
      { kind: row === rating ? "QUOTE_TEMPLATE" : "RATING" },
      { resourceId: "other" },
      { boardBefore: "0" },
      { boardBefore: "01" },
      { boardAfter: "" },
      { boardAfter: 2 },
      { boardBefore: detail.boardAfter },
      { boardAfter: String(BigInt(detail.boardAfter) + 1n) },
      { detailFingerprint: "z".repeat(64) },
      { detailFingerprint: "a".repeat(65) },
      { current: { ...detail.current, value: "different" } },
      { selected: { ...detail.selected, value: "different" } },
      { current: { ...detail.current, draft: true } },
      { current: { ...rating.detail.current, value: audit.oldValue, mismatch: true } },
      { selected: { ...template.detail.selected, value: "" } },
      { selected: undefined },
      { selected: null },
      { internal: "unapproved" },
    ])
      rejected({ ...row, detail: { ...detail, ...patch } });
    for (const patch of [
      { version: detail.boardBefore },
      { oldValue: audit.newValue },
      { newValue: "" },
      { currency: "BTC" },
      { oldValue: "wrong" },
      { newValue: "wrong" },
    ])
      rejected({ ...row, audit: { ...audit, ...patch } });
    rejected({
      ...row,
      audit: { ...audit, newValue: audit.oldValue },
      detail: { ...detail, selected: detail.current },
    });
    const source = row === rating ? template.detail : rating.detail;
    rejected({
      ...row,
      detail: { ...detail, selected: { ...source.selected, value: audit.newValue } },
    });
    rejected({
      ...row,
      detail: { ...detail, current: { ...source.current, value: audit.oldValue } },
    });
  }
  // Versions outside the safe integer range must retain every increment.
  const next = "9007199254740993";
  const high = {
    ...rating,
    audit: { ...rating.audit, version: next },
    detail: { ...rating.detail, boardBefore: "9007199254740992", boardAfter: next },
  };
  expect(ruleHistory(high)).toEqual(high);
  rejected({ ...high, detail: { ...high.detail, boardBefore: next } });
});
test("改前允许五档自定义，改后必须是合规四档内的具名模板", () => {
  const tiers = Array.from({ length: 5 }, (_, i) => ({ through: String(i + 1), extraBps: "0" }));
  const approved = { ...template.detail.selected, tiers: tiers.slice(0, 4) };
  for (const value of ["", "CUSTOM"]) {
    const history = {
      ...template,
      audit: { ...template.audit, oldValue: value },
      detail: { ...template.detail, current: { value, tiers }, selected: approved },
    };
    expect(ruleHistory(history)).toEqual(history);
    rejected({ ...history, detail: { ...history.detail, selected: { ...approved, tiers } } });
    rejected({
      ...history,
      audit: { ...history.audit, newValue: "" },
      detail: { ...history.detail, selected: { value: "", tiers: [tiers[0]] } },
    });
  }
  for (const current of [
    { ...rating.detail.current, multiplier: "0" },
    { ...rating.detail.current, multiplier: 4 },
  ]) {
    rejected({ ...rating, detail: { ...rating.detail, current } });
  }
  const old = "A:1";
  expect(
    ruleHistory({
      ...rating,
      audit: { ...rating.audit, oldValue: old },
      detail: { ...rating.detail, current: { ...rating.detail.current, value: old } },
    }),
  ).toBeDefined();
  rejected({
    ...rating,
    audit: { ...rating.audit, newValue: old },
    detail: { ...rating.detail, selected: { ...rating.detail.selected, value: old } },
  });
});
test("报价阶梯与评级必须绑定原客户、版本和适用范围，时段只允许具体场所账户与标的", () => {
  for (const row of [rating, template]) {
    const target =
      row === rating
        ? [{ subject: "other" }, { pair: "BTC/USD" }]
        : [{ subject: "" }, { pair: "" }, { pair: "USD" }];
    for (const patch of [
      ...target,
      { party: "" },
      { instrument: "BTC/USDT" },
      { account: "acct" },
      { venue: "other" },
      { sourceBefore: "" },
      { sourceAfter: "" },
      { sourceBefore: row.detail.sourceAfter },
      { sourceBefore: "0" },
      { sourceAfter: "01" },
    ])
      rejected({ ...row, detail: { ...row.detail, ...patch } });
  }
  for (const patch of [
    { party: "other" },
    { subject: "other" },
    { pair: "BTC/USDT" },
    { venue: "" },
    { account: "" },
    { instrument: "" },
    { instrument: "BTC" },
    { sourceBefore: "1" },
    { sourceAfter: "2" },
  ])
    rejected({ ...schedule, detail: { ...schedule.detail, ...patch } });
  const period = { start: "2026-01-01T00:00:00.000000Z", end: "2026-01-01T00:00:01.000000Z" };
  for (const patch of [
    { always: true, sessions: [period] },
    { always: false, sessions: [] },
    { zone: "Europe/Madrid" },
    { maxLevels: 0 },
  ]) {
    rejected({
      ...schedule,
      detail: { ...schedule.detail, current: { ...schedule.detail.current, ...patch } },
    });
  }
});

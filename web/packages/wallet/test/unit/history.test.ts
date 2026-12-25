import {
  encodeWallet,
  type MessageKey,
  TransactionPageSchema,
  TransactionSchema,
  translate,
  WithdrawalSchema,
  walletValues,
} from "@lpmm/contracts/wallet";
import { afterEach, expect, test, vi } from "vitest";
import {
  choices,
  dayOf,
  everything,
  feeOf,
  filterOf,
  flawOf,
  isTable,
  nameOf,
  none,
  paidOf,
  returnedOf,
  rowOf,
  save,
  shift,
  startOf,
  stateOf,
  zoneOf,
} from "../../src/history";
import {
  conversions,
  deposits,
  everyRow,
  fileOf,
  numbersIn,
  orders,
  type Row,
  recordOf,
} from "../history";

const t = (key: MessageKey) => translate("zh-CN", key);
afterEach(() => vi.useRealTimers());

test("测试用的记录都合契约，覆盖三类记录的全部明细状态", () => {
  for (const order of orders) encodeWallet(WithdrawalSchema, order);
  for (const row of everyRow) encodeWallet(TransactionSchema, row);
  encodeWallet(TransactionPageSchema, { items: everyRow.slice(0, 20) as Row[], nextCursor: "" });
  const { depositStatuses, withdrawalStatuses, convertStatuses } = walletValues;
  const known = [depositStatuses, withdrawalStatuses, convertStatuses].flatMap(Object.keys);
  expect(new Set(everyRow.map((row) => row.detailStatus))).toEqual(new Set(known));
});

test("设备时区不被契约接受时改用 UTC", () => {
  const says = (timeZone: string) =>
    vi.spyOn(Intl.DateTimeFormat.prototype, "resolvedOptions").mockReturnValueOnce({
      ...new Intl.DateTimeFormat().resolvedOptions(),
      timeZone,
    });
  says("Asia/Shanghai");
  expect(zoneOf()).toBe("Asia/Shanghai");
  for (const bad of ["Etc/Unknown", "+08:00", "Local", ""]) {
    says(bad);
    expect(zoneOf()).toBe("UTC");
  }
});

test("本地日换算成起止时刻：东西时区、夏令时起止与午夜跳时", () => {
  for (const [zone, date, start, hours] of [
    ["UTC", "2026-12-25", "2026-12-25T00:00:00.000Z", 24],
    ["Asia/Shanghai", "2026-12-25", "2026-12-24T16:00:00.000Z", 24],
    ["Asia/Kolkata", "2026-12-25", "2026-12-24T18:30:00.000Z", 24],
    ["Pacific/Kiritimati", "2026-12-25", "2026-12-24T10:00:00.000Z", 24],
    ["Etc/GMT+12", "2026-12-25", "2026-12-25T12:00:00.000Z", 24],
    ["America/New_York", "2026-12-25", "2026-12-25T05:00:00.000Z", 24],
    ["America/New_York", "2026-03-08", "2026-03-08T05:00:00.000Z", 23],
    ["America/New_York", "2026-11-01", "2026-11-01T04:00:00.000Z", 25],
    // The clocks go from midnight to one o'clock.
    ["Africa/Cairo", "2026-04-24", "2026-04-23T22:00:00.000Z", 23],
    ["UTC", "2026-12-31", "2026-12-31T00:00:00.000Z", 24],
  ] as const) {
    const { from = "", to = "" } = filterOf({ ...everything, from: date, to: date }, zone);
    expect(from, `${zone} ${date}`).toBe(start);
    expect(Date.parse(to) - Date.parse(from), `${zone} ${date}`).toBe(hours * 3600000);
    expect(dayOf(Date.parse(from), zone)).toBe(date);
    expect(dayOf(Date.parse(from) - 1, zone)).toBe(shift(date, -1));
    expect(dayOf(Date.parse(to) - 1, zone)).toBe(date);
  }
  expect(startOf("2027-01-01", "UTC")).toBe("2027-01-01T00:00:00.000Z");
  expect(shift("2028-02-28", 1)).toBe("2028-02-29");
  expect(dayOf(Date.parse("0999-06-01T00:00:00.000Z"), "UTC")).toMatch(/^0999-/);
});

test("只带上选过的条件", () => {
  expect(filterOf(everything, "UTC")).toEqual({});
  expect(filterOf({ ...everything, type: "DEPOSIT", currency: "USD" }, "UTC")).toEqual({
    type: "DEPOSIT",
    currency: "USD",
  });
  expect(filterOf({ ...everything, status: "FAILED", to: "2026-12-25" }, "UTC")).toEqual({
    status: "FAILED",
    to: "2026-12-26T00:00:00.000Z",
  });
  expect(choices.currency).toEqual(["USD", "USDT"]);
});

test("日期不完整、颠倒、缺少或过长时指出是哪一个", () => {
  const { days } = walletValues.transactionExport;
  const from = "2026-01-01";
  const last = shift(from, days - 1);
  for (const [first, second, bounded, flaw] of [
    ["", "", false, undefined],
    [from, "", false, undefined],
    ["", from, false, undefined],
    [from, from, false, undefined],
    [from, "2030-01-01", false, undefined],
    [from, last, true, undefined],
    [from, shift(last, 1), true, ["to", "transactions.tooLong"]],
    ["", from, true, ["from", "form.required"]],
    [from, "", true, ["to", "form.required"]],
    ["2026-01-02", from, false, ["to", "transactions.dateOrder"]],
    ["?", from, false, ["from", "transactions.dateInvalid"]],
    [from, "12026-01-01", false, ["to", "transactions.dateInvalid"]],
  ] as const)
    expect(flawOf({ from: first, to: second }, bounded), `${first} ${second}`).toEqual(flaw);
});

test("每种状态各写什么：未知不是失败，没有实收不写零，费用分预计、实收与未收取", () => {
  const seen = everyRow.map((row) => [
    row.detailStatus,
    t(stateOf(row)),
    paidOf(row),
    feeOf(row, t),
  ]);
  expect(Object.fromEntries(seen.map(([name, ...rest]) => [name, rest.join(" | ")]))).toEqual({
    FROZEN_EVALUATING: "处理中 | — | 2.00 USD（预计）",
    PENDING_REVIEW: "处理中 | — | 2.00 USD（预计）",
    PENDING_PAYOUT: "处理中 | — | 2.00 USD（预计）",
    DISPATCHING: "处理中 | — | 2.00 USD（预计）",
    SENT_PROCESSING: "处理中 | — | 2.00 USD（预计）",
    PARTIAL_SETTLED: "处理中 | 3.00 USD | 2.00 USD（预计）",
    UNKNOWN_RECONCILING: "处理中 | — | 2.00 USD（预计）",
    COMPLETED: "成功 | 8.00 USD | 2.00 USD",
    BOUNCED_RECORDED: "已被银行退回 | 8.00 USD | 2.00 USD",
    REJECTED_REFUNDED: "失败 | — | 未收取",
    FAILED_REFUNDED: "失败 | — | 未收取",
    PARTIAL_REFUNDED: "部分到账 | 3.00 USD | 1.00 USD",
    OBSERVED: "处理中 | — | 0.00 USD",
    CONFIRMING: "处理中 | — | 0.00 USD",
    KYT_PENDING: "处理中 | — | 0.00 USD",
    COMPLIANCE_HOLD: "处理中 | — | 2.00 USD",
    RETURNING: "处理中 | — | 0.00 USD",
    AVAILABLE: "成功 | 100.00 USD | 0.00 USD",
    RETURNED: "失败 | — | 2.00 USD",
    REVERSED: "失败 | — | 0.00 USD",
    FILLED: "成功 | 998.003992 USDT | 0.000000 USDT",
  });
  expect(none).toBe("—");
});

test("银行退汇写在状态上，部分退回另有说法；只有充值才有退回汇款方", () => {
  const partial = recordOf(orders.at(-1) as (typeof orders)[number]);
  expect(partial.detailStatus).toBe("PARTIAL_REFUNDED");
  expect(stateOf(partial)).toBe("transactions.partlyPaid");
  expect(stateOf({ ...partial, returnedAmount: "3.00" })).toBe("transactions.bounced");
  const part = { ...partial, returnedAmount: "2.99" };
  expect(stateOf(part)).toBe("transactions.partlyBounced");
  expect(returnedOf(part)).toBeUndefined();
  expect(deposits.map(returnedOf).filter(Boolean)).toEqual(["28.00 USD", "98.00 USD"]);
  expect(conversions.map(returnedOf)).toEqual([undefined, undefined]);
});

test("提现单换算成记录，与契约写明的投影逐项相同", () => {
  for (const order of orders) expect(rowOf(order)).toEqual(recordOf(order));
  const usdt = { ...orders[7], currency: "USDT", rail: "TRC20" } as (typeof orders)[number];
  expect(rowOf(usdt)).toEqual(recordOf(usdt));
});

test("只认整份表格：表头逐列相符，每行列数齐全，引号里的逗号、换行与引号不算分隔", () => {
  const file = fileOf(everyRow, "Asia/Shanghai", "zh-CN");
  expect(isTable(file, "zh-CN")).toBe(true);
  expect(isTable(fileOf(everyRow, "UTC", "en-US"), "en-US")).toBe(true);
  // A heading alone: nothing matched, and that is an answer as well.
  const heading = fileOf([], "UTC", "zh-CN");
  expect(isTable(heading, "zh-CN")).toBe(true);
  expect(numbersIn(file)).toEqual(everyRow.map((row) => row.transactionId));
  const line = file.slice(heading.length, file.indexOf("\r\n", heading.length) + 2);
  const { length } = walletValues.transactionExport.columns;
  const hard = `${Array(length).fill('"a, ""b""\r\n""c"').join(",")}\r\n`;
  expect(isTable(heading + hard, "zh-CN")).toBe(true);
  for (const [name, text] of Object.entries({
    空: "",
    只有开头标记: "\u{feff}",
    只有标记与换行: "\u{feff}\r\n",
    没有开头标记: file.slice(1),
    开头是别的字符: `x${file.slice(1)}`,
    两行并成一行: heading + line.replace("\r\n", ",") + line,
    缺的一格由下一行补上: heading + line.replace(/^"[^"]*",/, "") + line.replace("\r\n", ',""\r\n'),
    网页: `\u{feff}<!doctype html><html></html>\r\n`,
    没有表头: `\u{feff}${line}`,
    另一种语言的表头: fileOf(everyRow, "UTC", "en-US"),
    表头缺一列: file.replace(/^(\u{feff})"[^"]*",/u, "$1"),
    表头多一列: heading.replace("\r\n", ',""\r\n') + line,
    少了最后的换行: file.slice(0, -2),
    只到一行的中间: file.slice(0, -40),
    只到一格之后: `${file}"C9",`,
    某行缺一列: heading + line.replace(/^"[^"]*",/, ""),
    某行多一列: heading + line.replace("\r\n", ',""\r\n'),
    没有加引号: heading + line.replaceAll('"', ""),
    引号不成对: heading + line.replace('"', '""'),
    中间夹着别的内容: `${heading}{"code":"UNAVAILABLE"}\r\n${line}`,
    只用换行符: file.replaceAll("\r\n", "\n"),
  }))
    expect(isTable(text, "zh-CN"), name).toBe(false);
});

test("文件名只有日期；保存后稍等再收回地址", async () => {
  vi.useFakeTimers();
  const blobs: Blob[] = [];
  const revoke = vi.fn();
  vi.stubGlobal(
    "URL",
    Object.assign(URL, {
      createObjectURL: (blob: Blob) => `blob:${blobs.push(blob)}`,
      revokeObjectURL: revoke,
    }),
  );
  const names: string[] = [];
  vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(function (
    this: HTMLAnchorElement,
  ) {
    names.push(`${this.download} ${this.href}`);
  });
  expect(nameOf("2026-01-01", "2026-12-25")).toBe("transactions-2026-01-01-2026-12-25.csv");
  save('\u{feff}"a"\r\n', "x.csv");
  expect(names).toEqual(["x.csv blob:1"]);
  expect(blobs[0]).toMatchObject({ type: "text/csv;charset=utf-8", size: 8 });
  expect(revoke).not.toHaveBeenCalled();
  vi.advanceTimersByTime(60000);
  expect(revoke).toHaveBeenCalledWith("blob:1");
  vi.unstubAllGlobals();
});

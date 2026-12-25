import { type MessageKey, translate, walletValues } from "@lpmm/contracts/wallet";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import type { Gateway, Input } from "../../src/api";
import { formatTime } from "../../src/format";
import { dayOf, save, shift, zoneOf } from "../../src/history";
import { type Session, WalletFailure } from "../../src/session";
import { WalletApp } from "../../src/WalletApp";
import { fundsServer } from "../funds";
import { deposits, everyRow, fileOf, orders, type Row } from "../history";
import { account, gatewayOf, linksOf } from "../sample";

vi.mock("../../src/history", async (load) => ({
  ...(await load<typeof import("../../src/history")>()),
  save: vi.fn(),
}));
const zh = (key: MessageKey, params = {}) => translate("zh-CN", key, params);
let hidden = false;
beforeEach(() => {
  hidden = false;
  localStorage.clear();
  vi.mocked(save).mockClear();
  vi.spyOn(navigator, "language", "get").mockReturnValue("zh-CN");
  vi.spyOn(document, "hidden", "get").mockImplementation(() => hidden);
  // Not part of jsdom.
  Object.assign(HTMLDialogElement.prototype, {
    showModal(this: HTMLDialogElement) {
      if (this.open) throw new Error("open already");
      this.open = true;
    },
    close(this: HTMLDialogElement) {
      this.open = false;
      this.dispatchEvent(new Event("close"));
    },
  });
});
afterEach(() => {
  vi.unstubAllGlobals();
  vi.unstubAllEnvs();
});
function later<T>() {
  let resolve: (value: T) => void = () => {};
  let reject: (error: unknown) => void = () => {};
  const promise = new Promise<T>((done, failed) => {
    resolve = done;
    reject = failed;
  });
  return { promise, resolve, reject };
}
const own: Session = { ...account, locale: "zh-CN" };
const lost = new TypeError("lost");

async function open(rows: readonly Row[] = everyRow, size = 50, strict = false) {
  window.history.replaceState(null, "", "/app#/transactions");
  const { funds, handlers, history } = fundsServer((name) => new WalletFailure(name));
  funds.history = rows;
  funds.orders = [...orders];
  funds.size = size;
  const gateway = gatewayOf(own, handlers);
  gateway.history.mockImplementation(async (asked) => history(asked));
  const view = render(<WalletApp gateway={gateway} links={linksOf()} />, {
    reactStrictMode: strict,
  });
  await screen.findByRole("heading", { level: 1, name: zh("page.transactions") });
  const asked = (name: string) =>
    gateway.call.mock.calls.filter(([call]) => call === name).map(([, input]) => input);
  return { ...view, funds, handlers, gateway, asked };
}
const see = (key: MessageKey, params = {}) => screen.findByText(zh(key, params));
const button = (key: MessageKey) => screen.getByRole("button", { name: zh(key) });
const press = (key: MessageKey) => userEvent.click(button(key));
const lines = () => screen.getAllByRole("row").slice(1);
const settled = (count: number) => waitFor(() => expect(lines()).toHaveLength(count));
const pick = (key: MessageKey, value: string) =>
  userEvent.selectOptions(screen.getByLabelText(zh(key)), value);
const date = (key: MessageKey, value: string, nth = 0) =>
  fireEvent.input(screen.getAllByLabelText(zh(key))[nth] as HTMLElement, { target: { value } });
const alarm = (key: MessageKey, params = {}) =>
  waitFor(() => expect(screen.getByRole("alert")).toHaveTextContent(zh(key, params)));
const look = (next: boolean) =>
  act(async () => {
    hidden = next;
    document.dispatchEvent(new Event("visibilitychange"));
  });
/** Opens the details of the line that shows this state. */
async function details(id: string) {
  const line = lines()[everyRow.findIndex((row) => row.transactionId === id)] as HTMLElement;
  const opener = within(line).getByRole("button");
  await userEvent.click(opener);
  return { opener, dialog: await screen.findByRole("dialog") };
}
const factsOf = (dialog: HTMLElement) =>
  Object.fromEntries(
    within(dialog)
      .getAllByRole("term")
      .map((term) => [term.textContent, term.nextElementSibling?.textContent]),
  );

test("列表：逐行写出类型、渠道、金额、费用、本地时间与状态，注明读取时刻，不自行轮询", async () => {
  const { asked } = await open(everyRow, 50, true);
  await settled(everyRow.length);
  const cells = (line?: HTMLElement) =>
    [...(line?.children ?? [])].map((cell) => cell.textContent?.replace(/\s+/g, " "));
  const time = formatTime(everyRow[0]?.createdAt ?? "", "zh-CN");
  expect(cells(lines()[0])).toEqual([
    `${zh("transactionType.CONVERT")}${zh("rail.INTERNAL")}`,
    `${zh("csv.requestedAmount")}200.000000 USDT`,
    `${zh("csv.actualAmount")}199.40 USD`,
    `${zh("withdraw.fee")}0.40 USD`,
    `${zh("transactions.time")}${time}`,
    zh("displayStatus.COMPLETED"),
    zh("action.details"),
  ]);
  expect(screen.getByRole("status")).toHaveTextContent(`已显示 ${everyRow.length} 笔`);
  const before = asked("readTransactions").length;
  expect(asked("readTransactions")).toContainEqual({});
  await userEvent.click(button("assets.refresh"));
  await settled(everyRow.length);
  expect(asked("readTransactions")).toHaveLength(before + 1);
  expect(button("assets.refresh")).toHaveFocus();
});

test("没有记录、没有符合条件的记录与读取失败分别说明，失败绝不写成没有记录", async () => {
  const { gateway } = await open([]);
  expect(await see("transactions.empty")).toBeVisible();
  await pick("csv.type", "DEPOSIT");
  expect(screen.getByText(zh("transactions.empty"))).toBeVisible();
  await press("transactions.apply");
  expect(await see("transactions.noMatch")).toBeVisible();
  for (const [error, key] of [
    [lost, "problem.UNAVAILABLE"],
    [new WalletFailure("INVALID_REQUEST"), "problem.INVALID_REQUEST"],
  ] as const) {
    gateway.call.mockRejectedValueOnce(error);
    await press("assets.refresh");
    await alarm(key);
    expect(screen.getByRole("status")).toBeEmptyDOMElement();
    expect(screen.queryByRole("table")).toBeNull();
  }
  await press("transactions.clear");
  expect(await see("transactions.empty")).toBeVisible();
  expect(screen.getByLabelText(zh("csv.type"))).toHaveValue("");
  expect(screen.queryByRole("alert")).toBeNull();
});

test("筛选：点了才请求，日期按本地日换算，切走再回来仍在，清除后全部恢复", async () => {
  vi.spyOn(Intl.DateTimeFormat.prototype, "resolvedOptions").mockReturnValue({
    ...new Intl.DateTimeFormat().resolvedOptions(),
    timeZone: "America/New_York",
  });
  const { asked } = await open();
  await settled(everyRow.length);
  const fold = button("transactions.filter");
  expect(fold).toHaveAttribute("aria-expanded", "false");
  await userEvent.click(fold);
  expect(fold).toHaveAttribute("aria-expanded", "true");
  await pick("csv.type", "WITHDRAWAL");
  await pick("csv.status", "COMPLETED");
  await pick("transactions.currency", "USD");
  date("transactions.from", "2026-12-24");
  date("transactions.to", "2026-12-23");
  expect(asked("readTransactions")).toHaveLength(1);
  await press("transactions.apply");
  expect(await see("transactions.dateOrder")).toBeVisible();
  expect(screen.getByLabelText(zh("transactions.to"))).toHaveFocus();
  expect(screen.getByLabelText(zh("transactions.to"))).toBeInvalid();
  expect(asked("readTransactions")).toHaveLength(1);
  date("transactions.from", "2026-12-23");
  await press("transactions.apply");
  await settled(3);
  expect(asked("readTransactions")[1]).toEqual({
    type: "WITHDRAWAL",
    status: "COMPLETED",
    currency: "USD",
    from: "2026-12-23T05:00:00.000Z",
    to: "2026-12-24T05:00:00.000Z",
  });
  expect(screen.getByRole("table")).toHaveTextContent(zh("transactions.bounced"));
  expect(await see("transactions.completedHint")).toBeVisible();
  expect(window.location.href + JSON.stringify({ ...localStorage, ...sessionStorage })).not.toMatch(
    /WITHDRAWAL|2026-12-23/,
  );
  screen.getByLabelText(zh("transactions.from")).focus();
  await look(true);
  expect(screen.queryByRole("table")).toBeNull();
  await look(false);
  await settled(3);
  expect(asked("readTransactions")[2]).toEqual(asked("readTransactions")[1]);
  expect(screen.getByLabelText(zh("csv.type"))).toHaveValue("WITHDRAWAL");
  expect(screen.getByLabelText(zh("transactions.to"))).toHaveValue("2026-12-23");
  expect(screen.getByLabelText(zh("transactions.from"))).toHaveFocus();
  await press("transactions.clear");
  await settled(everyRow.length);
  expect(asked("readTransactions").at(-1)).toEqual({});
  expect(screen.getByLabelText(zh("transactions.from"))).toHaveValue("");
});

test("筛选生效后写出全部条件，没有应用的不写，清除后不再写", async () => {
  await open();
  await settled(everyRow.length);
  const line = () => screen.queryByText(/^当前筛选/)?.textContent;
  await pick("csv.type", "WITHDRAWAL");
  await pick("csv.status", "COMPLETED");
  await pick("transactions.currency", "USD");
  date("transactions.from", "2026-12-23");
  date("transactions.to", "2026-12-24");
  expect(line()).toBeUndefined();
  await press("transactions.apply");
  await see("transactions.completedHint");
  const all = "当前筛选：提现, 成功, USD, 起始日期 2026-12-23, 结束日期（含当天） 2026-12-24";
  expect(line()).toBe(all);
  await pick("csv.type", "DEPOSIT");
  expect(line()).toBe(all);
  await press("transactions.clear");
  await settled(everyRow.length);
  expect(line()).toBeUndefined();
});

test("日期只填了一半时不当作没有填", async () => {
  const { asked } = await open();
  await settled(everyRow.length);
  const input = screen.getByLabelText<HTMLInputElement>(zh("transactions.from"));
  Object.defineProperty(input, "validity", { value: { badInput: true } });
  await press("transactions.apply");
  expect(await see("transactions.dateInvalid")).toBeVisible();
  expect(input).toHaveFocus();
  expect(asked("readTransactions")).toHaveLength(1);
});

test("翻页：接在后面，焦点到新的第一行；失败保留已有内容，可再试", async () => {
  const { gateway, asked } = await open(everyRow, 10);
  await settled(10);
  const more = button("recipients.more");
  gateway.call.mockRejectedValueOnce(lost);
  await userEvent.click(more);
  await alarm("problem.UNAVAILABLE");
  expect(lines()).toHaveLength(10);
  await userEvent.click(more);
  await settled(20);
  expect(screen.queryByRole("alert")).toBeNull();
  expect(within(lines()[10] as HTMLElement).getByRole("button")).toHaveFocus();
  // Twice in a row asks once.
  const waiting = later<void>();
  const answer = gateway.call.getMockImplementation() as Gateway["call"];
  gateway.call.mockImplementationOnce(async (name, input, by) => {
    await waiting.promise;
    return answer(name, input as Input<typeof name>, by);
  });
  await userEvent.dblClick(button("recipients.more"));
  expect(button("recipients.more")).toHaveAttribute("aria-disabled", "true");
  waiting.resolve();
  await settled(everyRow.length);
  expect(within(lines()[20] as HTMLElement).getByRole("button")).toHaveFocus();
  expect(screen.queryByRole("button", { name: zh("recipients.more") })).toBeNull();
  const cursors = asked("readTransactions").map((input) => (input as { cursor?: string }).cursor);
  expect(cursors.map((cursor) => cursor?.split("-")[0])).toEqual([undefined, "10", "10", "20"]);
});

test("翻页时客户已去别处，焦点不被拉回来", async () => {
  await open(everyRow, 10);
  await settled(10);
  const more = button("recipients.more");
  button("recipients.more").focus();
  fireEvent.click(more);
  button("assets.refresh").focus();
  await settled(20);
  expect(button("assets.refresh")).toHaveFocus();
});

test("游标失效时说明并从第一页重来，不接着翻", async () => {
  const { gateway, asked } = await open(everyRow, 10);
  await settled(10);
  await press("recipients.more");
  await settled(20);
  gateway.call.mockRejectedValueOnce(new WalletFailure("INVALID_REQUEST"));
  await press("recipients.more");
  expect(await see("transactions.anew")).toBeVisible();
  await settled(10);
  expect(asked("readTransactions").at(-1)).toEqual({});
  await press("recipients.more");
  await settled(20);
  expect(screen.getByText(zh("transactions.anew"))).toBeVisible();
  await press("assets.refresh");
  await waitFor(() => expect(screen.queryByText(zh("transactions.anew"))).toBeNull());
});

test("迟到的旧答复与旧失败都不盖掉新结果", async () => {
  const { gateway, unmount } = await open(everyRow);
  await settled(everyRow.length);
  for (const answer of [
    (late: ReturnType<typeof later<never>>) =>
      late.resolve({ items: deposits, nextCursor: "" } as never),
    (late: ReturnType<typeof later<never>>) => late.reject(lost),
  ]) {
    const late = later<never>();
    gateway.call.mockImplementationOnce(() => late.promise);
    await press("assets.refresh");
    expect(await see("form.loading")).toBeVisible();
    expect(screen.queryByRole("table")).toBeNull();
    await press("assets.refresh");
    await settled(everyRow.length);
    await act(async () => answer(late));
    expect(lines()).toHaveLength(everyRow.length);
    expect(screen.queryByRole("alert")).toBeNull();
  }
  unmount();
});

test("会话失效时先核对一次，仍然失效才说明", async () => {
  const { gateway } = await open(everyRow);
  await settled(everyRow.length);
  gateway.call.mockRejectedValueOnce(new WalletFailure("UNAUTHENTICATED"));
  await press("assets.refresh");
  await waitFor(() => expect(gateway.read).toHaveBeenCalledTimes(2));
  await settled(everyRow.length);
  gateway.call.mockRejectedValueOnce(new WalletFailure("UNAUTHENTICATED"));
  await press("assets.refresh");
  await alarm("problem.UNAUTHENTICATED");
  expect(gateway.read).toHaveBeenCalledTimes(2);
});

test("详情：充值与兑换读取最新状态，双时区，编号可复制，关闭后回到列表", async () => {
  // Where the machine itself runs on UTC, both times would read the same.
  vi.stubEnv("TZ", "Asia/Shanghai");
  const { funds, asked } = await open(everyRow, 50, true);
  await settled(everyRow.length);
  const now = deposits[5] as Row;
  funds.history = everyRow.map((row) =>
    row.transactionId === "D5" ? { ...now, transactionId: "D5" } : row,
  );
  const { dialog } = await details("D5");
  const heading = within(dialog).getByRole("heading", { level: 2 });
  expect(heading).toHaveTextContent(
    zh("transactions.detail", { type: zh("transactionType.DEPOSIT") }),
  );
  expect(heading).toHaveFocus();
  await within(dialog).findByText(zh("detailStatus.AVAILABLE"));
  expect(asked("readTransaction")[0]).toEqual({ transactionId: "D5" });
  const { createdAt, completedAt = "" } = now;
  expect(factsOf(dialog)).toEqual({
    [zh("csv.requestedAmount")]: "100.00 USD",
    [zh("csv.actualAmount")]: "100.00 USD",
    [zh("withdraw.fee")]: "0.00 USD",
    [zh("csv.rail")]: zh("rail.USD_SWIFT"),
    [zh("csv.createdLocal")]: formatTime(createdAt, "zh-CN", "Asia/Shanghai"),
    [zh("csv.createdUtc")]: formatTime(createdAt, "zh-CN", "UTC"),
    [zh("csv.completedLocal")]: formatTime(completedAt, "zh-CN", "Asia/Shanghai"),
    [zh("csv.completedUtc")]: formatTime(completedAt, "zh-CN", "UTC"),
    [zh("csv.transactionId")]: `D5${zh("action.copy")}`,
  });
  await press("transactions.close");
  expect(screen.queryByRole("dialog")).toBeNull();
  const conversion = await details("C1");
  await waitFor(() => expect(asked("readTransaction")).toContainEqual({ transactionId: "C1" }));
  await waitFor(() => expect(factsOf(conversion.dialog)[zh("csv.rate")]).toBe("1.002"));
  await press("transactions.close");
  const back = await details("D7");
  await waitFor(() => expect(within(back.dialog).queryByText(zh("form.loading"))).toBeNull());
  expect(factsOf(back.dialog)).toMatchObject({
    [zh("transactions.returned")]: "98.00 USD",
    [zh("withdraw.reason")]: zh("failureReason.DEPOSIT_RETURNED"),
    [zh("csv.actualAmount")]: "—",
  });
});

test("详情：提现另读提现单，写出资金去向与脱敏目标；未知状态写处理中，不给重新提交的入口", async () => {
  const { asked } = await open();
  await settled(everyRow.length);
  const { dialog } = await details("W9");
  expect(await within(dialog).findByText(zh("withdraw.result"))).toBeVisible();
  expect(asked("readWithdrawal")).toEqual([{ withdrawalId: "W9" }]);
  expect(asked("readTransaction")).toEqual([]);
  expect(factsOf(dialog)).toMatchObject({
    [zh("withdraw.target")]: "****6789",
    [zh("withdraw.settled")]: "8.00 USD",
    [zh("withdraw.charged")]: "2.00 USD",
    [zh("withdraw.refunded")]: "0.00 USD",
    [zh("withdraw.returned")]: "8.00 USD",
  });
  expect(dialog).toHaveTextContent(zh("withdraw.returnedHint"));
  expect(dialog).toHaveTextContent(zh("transactions.bounced"));
  await press("transactions.close");
  const unknown = await details("W7");
  await within(unknown.dialog).findByText("****6789");
  expect(unknown.dialog).toHaveTextContent(zh("displayStatus.PROCESSING"));
  expect(unknown.dialog).not.toHaveTextContent(zh("displayStatus.FAILED"));
  expect(within(unknown.dialog).getAllByRole("button")).toHaveLength(2);
});

test("详情读不到时仍显示列表已有的内容", async () => {
  const { funds, gateway } = await open();
  await settled(everyRow.length);
  const late = later<never>();
  gateway.call.mockImplementationOnce(() => late.promise);
  const { dialog } = await details("W8");
  expect(within(dialog).getByText(zh("form.loading"))).toBeVisible();
  expect(factsOf(dialog)[zh("csv.actualAmount")]).toBe("8.00 USD");
  await act(async () => late.reject(lost));
  await alarm("problem.UNAVAILABLE");
  expect(factsOf(dialog)[zh("csv.actualAmount")]).toBe("8.00 USD");
  await press("shell.retry");
  await within(dialog).findByText("****6789");
  await press("transactions.close");
  funds.history = [];
  funds.orders = [];
  for (const id of ["W8", "D6"]) {
    const { dialog } = await details(id);
    await within(dialog).findByText(zh("problem.NOT_FOUND"));
    expect(factsOf(dialog)[zh("csv.requestedAmount")]).toBe(
      id === "W8" ? "10.00 USD" : "100.00 USD",
    );
    await press("transactions.close");
  }
});

test("详情答复的编号不符时按读取失败处理，不显示别人的内容，可重试", async () => {
  const { gateway } = await open();
  await settled(everyRow.length);
  for (const [id, wrong] of [
    ["W9", { ...orders[7], withdrawalId: "W8", displayTarget: "****0000" }],
    ["D6", { ...deposits[6], transactionId: "D7" }],
  ] as const) {
    gateway.call.mockResolvedValueOnce(wrong as never);
    const { dialog } = await details(id);
    await alarm("problem.UNAVAILABLE");
    expect(factsOf(dialog)[zh("csv.transactionId")]).toBe(`${id}${zh("action.copy")}`);
    expect(dialog).not.toHaveTextContent("****0000");
    await press("shell.retry");
    await waitFor(() => expect(screen.queryByRole("alert")).toBeNull());
    await waitFor(() => expect(within(dialog).queryByText(zh("form.loading"))).toBeNull());
    expect(factsOf(dialog)[zh("csv.transactionId")]).toBe(`${id}${zh("action.copy")}`);
    await press("transactions.close");
  }
});

const today = () => dayOf(Date.now(), zoneOf());
const start = () => press("transactions.exportStart");

test("导出：默认近 90 天，沿用列表筛选，文件名不带身份，重复点击只发一次", async () => {
  const { gateway } = await open();
  await settled(everyRow.length);
  await pick("csv.type", "DEPOSIT");
  await pick("csv.status", "COMPLETED");
  await pick("transactions.currency", "USD");
  await press("transactions.apply");
  await settled(1);
  await press("action.export");
  expect(screen.getByRole("main")).toHaveTextContent(
    zh("transactions.exportPicked", { picked: "充值, 成功, USD" }),
  );
  const [from, to] = [shift(today(), -89), today()];
  expect(screen.getAllByLabelText(zh("transactions.from"))[1]).toHaveValue(from);
  expect(screen.getAllByLabelText(zh("transactions.to"))[1]).toHaveValue(to);
  const waiting = later<void>();
  const answer = gateway.history.getMockImplementation() as Gateway["history"];
  gateway.history.mockImplementationOnce(async (...request) => {
    await waiting.promise;
    return answer(...request);
  });
  await userEvent.dblClick(button("transactions.exportStart"));
  expect(save).not.toHaveBeenCalled();
  waiting.resolve();
  const name = `transactions-${from}-${to}.csv`;
  expect(await see("transactions.exported", { name })).toBeVisible();
  expect(gateway.history).toHaveBeenCalledTimes(1);
  const [asked, by] = gateway.history.mock.calls[0] ?? [];
  expect(asked).toMatchObject({
    type: "DEPOSIT",
    status: "COMPLETED",
    currency: "USD",
    zone: zoneOf(),
    locale: "zh-CN",
  });
  expect(dayOf(Date.parse(asked?.from ?? ""), zoneOf())).toBe(from);
  expect(dayOf(Date.parse(asked?.to ?? ""), zoneOf())).toBe(shift(to, 1));
  expect(by).toEqual(own);
  const row = deposits.filter(({ transactionId }) => transactionId === "D6");
  expect(save).toHaveBeenCalledWith(fileOf(row, zoneOf(), "zh-CN"), name);
  // It has finished, so nothing was interrupted.
  await look(true);
  await look(false);
  await settled(1);
  expect(button("action.export")).toHaveAttribute("aria-expanded", "true");
  expect(screen.queryByRole("alert")).toBeNull();
});

test("导出：没有筛选时只带日期；列表筛过日期就以它为准", async () => {
  const { gateway } = await open();
  await settled(everyRow.length);
  date("transactions.from", "2026-12-24");
  date("transactions.to", "2026-12-24");
  await press("transactions.apply");
  await press("action.export");
  await start();
  await see("transactions.exported", { name: "transactions-2026-12-24-2026-12-24.csv" });
  expect(Object.keys(gateway.history.mock.calls[0]?.[0] ?? {}).sort()).toEqual([
    "from",
    "locale",
    "to",
    "zone",
  ]);
  expect(screen.getByRole("main")).not.toHaveTextContent("只包含列表当前筛选的");
});

test("导出：日期缺少、颠倒或过长时不发请求，指出是哪一项", async () => {
  const { gateway } = await open();
  await settled(everyRow.length);
  await press("action.export");
  const { days } = walletValues.transactionExport;
  for (const [from, to, key, wrong] of [
    ["", "2026-12-24", "form.required", "transactions.from"],
    ["2026-12-24", "2026-12-23", "transactions.dateOrder", "transactions.to"],
    ["2025-01-01", "2026-12-23", "transactions.tooLong", "transactions.to"],
  ] as const) {
    date("transactions.from", from, 1);
    date("transactions.to", to, 1);
    await start();
    expect(await see(key, { days: `${days}` })).toBeVisible();
    expect(screen.getAllByLabelText(zh(wrong))[1]).toHaveFocus();
  }
  expect(gateway.history).not.toHaveBeenCalled();
});

test("导出：失败、超限与受限各有说明，都不生成文件，之后可再导出", async () => {
  const { gateway } = await open();
  await settled(everyRow.length);
  await press("action.export");
  gateway.history.mockRejectedValueOnce(lost);
  await start();
  await alarm("transactions.exportFailed");
  gateway.history.mockRejectedValueOnce(new WalletFailure("EXPORT_TOO_LARGE"));
  await start();
  await alarm("problem.EXPORT_TOO_LARGE");
  expect(save).not.toHaveBeenCalled();
  await start();
  await waitFor(() => expect(save).toHaveBeenCalledTimes(1));
  expect(screen.queryByRole("alert")).toBeNull();
  const retryAt = new Date(Date.now() + 60000).toISOString();
  gateway.history.mockRejectedValueOnce(new WalletFailure("RATE_LIMITED", retryAt));
  await start();
  await waitFor(() => expect(screen.getByRole("alert")).toHaveTextContent("操作过于频繁"));
  expect(screen.getByRole("timer")).toBeVisible();
  await start();
  expect(gateway.history).toHaveBeenCalledTimes(4);
  expect(save).toHaveBeenCalledTimes(1);
});

test("导出：会话失效时先核对一次，仍然失效才说明", async () => {
  const { gateway } = await open();
  await settled(everyRow.length);
  await press("action.export");
  gateway.history.mockRejectedValue(new WalletFailure("UNAUTHENTICATED"));
  await start();
  await waitFor(() => expect(gateway.read).toHaveBeenCalledTimes(2));
  await settled(everyRow.length);
  // Nobody has left the page, so it does not say so.
  await alarm("transactions.exportChecked");
  await start();
  await alarm("problem.UNAUTHENTICATED");
  expect(screen.queryByText(zh("transactions.exportChecked"))).toBeNull();
  expect(gateway.read).toHaveBeenCalledTimes(2);
  expect(save).not.toHaveBeenCalled();
});

test("导出途中改了筛选：请求中止，答复再到也不保存，说明原因；条件没变时继续", async () => {
  const { gateway } = await open();
  await settled(everyRow.length);
  await press("action.export");
  const late = later<string>();
  gateway.history.mockImplementationOnce(() => late.promise);
  await start();
  await press("transactions.apply");
  await settled(everyRow.length);
  expect(gateway.history.mock.lastCall?.[2].aborted).toBe(false);
  expect(button("transactions.exporting")).toBeVisible();
  await pick("csv.type", "DEPOSIT");
  expect(gateway.history.mock.lastCall?.[2].aborted).toBe(false);
  await press("transactions.apply");
  await settled(deposits.length);
  expect(gateway.history.mock.lastCall?.[2].aborted).toBe(true);
  await alarm("transactions.exportFiltered");
  await act(async () => late.resolve("late"));
  expect(save).not.toHaveBeenCalled();
  // The next one is for the new filter, and nothing is said any more.
  await start();
  await waitFor(() => expect(save).toHaveBeenCalledTimes(1));
  expect(gateway.history.mock.lastCall?.[0]).toMatchObject({ type: "DEPOSIT" });
  expect(screen.queryByRole("alert")).toBeNull();
  const [, name] = vi.mocked(save).mock.lastCall ?? [];
  expect(await see("transactions.exported", { name })).toBeVisible();
  await press("transactions.apply");
  await settled(deposits.length);
  expect(await see("transactions.exported", { name })).toBeVisible();
  // That file is not one of all records.
  await press("transactions.clear");
  await settled(everyRow.length);
  expect(screen.queryByText(zh("transactions.exported", { name }))).toBeNull();
  expect(screen.queryByRole("alert")).toBeNull();
});

test("导出途中切走、离开本页或退出：请求中止，答复再到也不保存，回来时说明", async () => {
  const { gateway } = await open();
  await settled(everyRow.length);
  await press("action.export");
  const pending = () => {
    const late = later<string>();
    gateway.history.mockImplementationOnce(() => late.promise);
    return late;
  };
  const signal = () => gateway.history.mock.lastCall?.[2];
  const late = pending();
  await start();
  expect(button("transactions.exporting")).toHaveAttribute("aria-disabled", "true");
  await look(true);
  expect(signal()?.aborted).toBe(true);
  await act(async () => late.resolve("late"));
  await look(false);
  await alarm("transactions.exportStopped");
  const failing = pending();
  await start();
  await waitFor(() => expect(screen.queryByRole("alert")).toBeNull());
  act(() => {
    window.history.replaceState(null, "", "#/account");
    window.dispatchEvent(new Event("hashchange"));
  });
  expect(signal()?.aborted).toBe(true);
  await act(async () => failing.reject(lost));
  act(() => {
    window.history.replaceState(null, "", "#/transactions");
    window.dispatchEvent(new Event("hashchange"));
  });
  await settled(everyRow.length);
  expect(button("action.export")).toHaveAttribute("aria-expanded", "false");
  await press("action.export");
  expect(screen.queryByRole("alert")).toBeNull();
  const last = pending();
  await start();
  await press("action.signOut");
  expect(signal()?.aborted).toBe(true);
  await act(async () => last.resolve("late"));
  expect(save).not.toHaveBeenCalled();
});

test("收起导出后不再展开，收起时正在进行的导出也停止并说明", async () => {
  const { gateway } = await open();
  await settled(everyRow.length);
  await press("action.export");
  gateway.history.mockImplementationOnce(() => new Promise(() => {}));
  await start();
  await press("action.export");
  expect(gateway.history.mock.lastCall?.[2].aborted).toBe(true);
  expect(screen.queryByText(zh("transactions.exporting"))).toBeNull();
  await alarm("transactions.exportFolded");
  await look(true);
  await look(false);
  await settled(everyRow.length);
  expect(button("action.export")).toHaveAttribute("aria-expanded", "false");
});

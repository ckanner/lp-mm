import { brand, type MessageKey, type ProblemCode, translate } from "@lpmm/contracts/wallet";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import type { Input } from "../../src/api";
import { placeOf } from "../../src/conversion";
import { formatTime } from "../../src/format";
import { type Session, WalletFailure } from "../../src/session";
import { WalletApp } from "../../src/WalletApp";
import { fundsServer } from "../funds";
import { account, gatewayOf, linksOf } from "../sample";

const zh = (key: MessageKey, params = {}) => translate("zh-CN", key, params);
beforeEach(() => {
  vi.restoreAllMocks();
  localStorage.clear();
  vi.spyOn(navigator, "language", "get").mockReturnValue("zh-CN");
});
afterEach(() => void vi.useRealTimers());
const own: Session = { ...account, locale: "zh-CN" };
const lost = new TypeError("lost");
const key = placeOf(account.uid);
const newServer = () =>
  fundsServer((name, until, limit) => new WalletFailure(name, until, [], limit));

function open(server = newServer(), path = "/convert") {
  window.history.replaceState(null, "", `/app#${path}`);
  const { funds, handlers } = server;
  const gateway = gatewayOf(own, handlers);
  const view = render(<WalletApp gateway={gateway} links={linksOf()} />);
  const inputs = () =>
    gateway.call.mock.calls
      .filter(([name]) => name === "submitConversion")
      .map(([, input]) => input as Input<"submitConversion">);
  const count = (name: string) => gateway.call.mock.calls.filter(([call]) => call === name).length;
  /** The answer to the next call of that name, whatever else is read in between. */
  function next(name: string, answer: (input: never) => unknown) {
    const real = gateway.call.getMockImplementation() as (...given: unknown[]) => Promise<unknown>;
    let used = false;
    gateway.call.mockImplementation((async (...given: unknown[]) => {
      if (used || given[0] !== name) return real(...given);
      used = true;
      return answer(given[1] as never);
    }) as never);
  }
  const fail = (name: string, error: unknown) => next(name, () => Promise.reject(error));
  const refuse = (name: string, code: ProblemCode) => fail(name, new WalletFailure(code));
  /** What was sent first is there, and has been since before its quote expired. */
  function arrive() {
    const clock = vi.spyOn(Date, "now").mockReturnValue(Date.now() - 60000);
    handlers.submitConversion(inputs()[0] as Input<"submitConversion">);
    clock.mockRestore();
  }
  return { ...view, funds, handlers, gateway, inputs, count, next, fail, refuse, arrive, server };
}
const step = (name: MessageKey) => screen.findByRole("heading", { level: 2, name: zh(name) });
const see = (name: MessageKey, params = {}) => screen.findByText(zh(name, params));
const gone = (name: MessageKey) => expect(screen.queryByText(zh(name))).toBeNull();
const button = (name: MessageKey) => screen.getByRole("button", { name: zh(name) });
const press = (name: MessageKey) => userEvent.click(button(name));
const field = (name: MessageKey) => screen.getByLabelText<HTMLInputElement>(zh(name));
async function fill(name: MessageKey, text: string) {
  await userEvent.clear(field(name));
  await userEvent.type(field(name), text);
}
const alarm = (name: MessageKey, params = {}) =>
  waitFor(() => expect(screen.getByRole("alert")).toHaveTextContent(zh(name, params)));
const fact = (name: MessageKey) => screen.getByText(zh(name)).nextSibling;
const visit = (path: string) =>
  act(() => {
    window.history.replaceState(null, "", `#/${path}`);
    window.dispatchEvent(new Event("hashchange"));
  });
const kept = () =>
  [
    document.documentElement.outerHTML,
    window.location.href,
    JSON.stringify({ ...localStorage, ...sessionStorage, state: window.history.state }),
  ].join(" ");
/** An answer that waits until it is let go. */
function hold() {
  let settle = () => {};
  const wait = new Promise<void>((resolve) => {
    settle = resolve;
  });
  return { wait, release: () => act(async () => settle()) };
}
/** From here on the time is that of the test. */
const freeze = () => vi.useFakeTimers({ now: Date.parse("2026-12-24T03:30:00.000Z") });
const pass = (ms: number) => act(() => vi.advanceTimersByTimeAsync(ms));
const click = async (name: MessageKey, detail = 1) => {
  fireEvent.click(button(name), { detail });
  await pass(0);
};
const at = (name: MessageKey) =>
  expect(screen.getByRole("heading", { level: 2, name: zh(name) })).toBeVisible();

async function quote(amount = "100") {
  await step("convert.fill");
  await fill("convert.amountUsd", amount);
  await press("action.getQuote");
  await step("convert.confirm");
}
/** The same in the time of the test. */
async function quoteNow(amount = "100") {
  await pass(0);
  fireEvent.change(field("convert.amountUsd"), { target: { value: amount } });
  await click("action.getQuote");
  at("convert.confirm");
}
/** Another tab makes a conversion under the number of this one. */
function overtake({ handlers, inputs }: ReturnType<typeof open>) {
  const asked = { fromCurrency: "USD", toCurrency: "USDT", fromAmount: "30" } as const;
  const { quoteId } = handlers.quoteConversion(asked);
  handlers.submitConversion({ clientOrderId: `${inputs()[0]?.clientOrderId}`, quoteId });
}

test("主流程：填写、核对、成交回执，数字全部来自服务端，成交后重读余额", async () => {
  const { inputs, funds, count } = open();
  await step("convert.fill");
  expect(screen.getByRole("radio", { name: zh("convert.buy") })).toBeChecked();
  expect(await see("convert.range", { min: "10.00 USD", max: "1,000.00 USD" })).toBeVisible();
  for (const wrong of ["0", "1,000", "1e3", "1.001", "-5"]) {
    await fill("convert.amountUsd", wrong);
    await press("action.getQuote");
    expect(await see("withdraw.amountInvalid")).toBeVisible();
  }
  expect(count("quoteConversion")).toBe(0);
  await quote();
  expect(await see("convert.summary", { paid: "100.00 USD", got: "99.600798 USDT" })).toBeVisible();
  expect(fact("convert.paid")).toHaveTextContent("100.00 USD");
  expect(fact("convert.got")).toHaveTextContent("99.600798 USDT");
  expect(fact("convert.fee")).toHaveTextContent("0.199601 USDT");
  expect(fact("convert.rate")).toHaveTextContent("1 USDT = 1.002 USD");
  for (const text of ["convert.spread", "convert.promise"] as const)
    expect(await see(text)).toBeVisible();
  expect(screen.getByRole("timer")).toHaveTextContent(/^剩余 1[345] 秒$/);
  gone("convert.open");
  expect(inputs()).toHaveLength(0);
  const before = count("readAssets");
  await press("convert.submit");
  await step("convert.order");
  expect(await see("notice.conversionDone")).toBeVisible();
  const [order] = funds.conversions;
  expect(fact("convert.number")).toHaveTextContent(`${order?.orderId}`);
  expect(fact("convert.filledAt")).toHaveTextContent(formatTime(`${order?.filledAt}`, "zh-CN"));
  expect(fact("convert.got")).toHaveTextContent("99.600798 USDT");
  gone("convert.earlier");
  await waitFor(() => expect(count("readAssets")).toBeGreaterThan(before));
  const main = within(screen.getByRole("main"));
  expect(main.getByRole("link", { name: zh("page.transactions") })).toBeVisible();
  // A reload shows it again, so nobody does it twice.
  expect(localStorage.getItem(key)).toBe(inputs()[0]?.clientOrderId);
  expect(JSON.stringify({ ...localStorage })).not.toMatch(/99\.6|1\.002|Q\d/);

  await press("convert.another");
  await step("convert.fill");
  expect(field("convert.amountUsd")).toHaveValue("");
  expect(localStorage.getItem(key)).toBeNull();
});

test("换方向：另一币种的余额、限额与金额栏，原来填的不带过去", async () => {
  const { gateway } = open();
  await step("convert.fill");
  await fill("convert.amountUsd", "100");
  await userEvent.click(screen.getByRole("radio", { name: zh("convert.sell") }));
  const range = { min: "10.000000 USDT", max: "1,000.000000 USDT" };
  expect(await see("convert.range", range)).toBeVisible();
  expect(field("convert.amountUsdt")).toHaveValue("");
  await fill("convert.amountUsdt", "50");
  await press("action.getQuote");
  await step("convert.confirm");
  expect(fact("convert.got")).toHaveTextContent("49.80 USD");
  expect(gateway.call.mock.calls.find(([name]) => name === "quoteConversion")?.[1]).toEqual({
    fromCurrency: "USDT",
    toCurrency: "USD",
    fromAmount: "50",
  });
  await press("action.change");
  await step("convert.fill");
  expect(screen.getByRole("radio", { name: zh("convert.sell") })).toBeChecked();
  expect(field("convert.amountUsdt")).toHaveValue("50");
});

test("询价的每种拒绝各有说明，留在填写页，改动后说明消失", async () => {
  const { refuse, fail, funds, next, handlers } = open();
  await step("convert.fill");
  await fill("convert.amountUsd", "5");
  await press("action.getQuote");
  await alarm("form.belowMinimum", { limit: "10.00 USD" });
  await fill("convert.amountUsd", "1001");
  expect(screen.queryByRole("alert")).toBeNull();
  await press("action.getQuote");
  await alarm("form.aboveMaximum", { limit: "1,000.00 USD" });
  await fill("convert.amountUsd", "900");
  await press("action.getQuote");
  await alarm("problem.CONVERT_LIMIT");
  // Too much, and no word on how much would do.
  expect(screen.getByRole("alert")).not.toHaveTextContent(/\d/);
  await fill("convert.amountUsd", "100");
  for (const code of ["RATE_LIMITED", "UNAVAILABLE", "INVALID_REQUEST"] as const) {
    refuse("quoteConversion", code);
    await press("action.getQuote");
    await alarm(`problem.${code}`);
    expect(screen.queryByRole("button", { name: zh("shell.checkSession") })).toBeNull();
  }
  for (const code of ["ACCOUNT_SUSPENDED", "KYC_REQUIRED"] as const) {
    refuse("quoteConversion", code);
    await press("action.getQuote");
    await alarm(`problem.${code}`);
    expect(button("shell.checkSession")).toBeVisible();
  }
  fail("quoteConversion", lost);
  await press("action.getQuote");
  await alarm("convert.quoteUnknown");
  // It does not add up, so it is not shown.
  next("quoteConversion", (input) => ({ ...handlers.quoteConversion(input), rate: "1.001" }));
  await press("action.getQuote");
  await alarm("convert.quoteUnknown");
  gone("convert.rate");
  funds.due = true;
  await press("action.getQuote");
  await alarm("convert.due");
  expect(screen.getByRole("link", { name: zh("withdraw.support") })).toHaveAttribute(
    "href",
    `mailto:${brand.supportEmail}`,
  );
});

test("停兑：询价被拒后重读条件并收起金额栏，另一个方向仍可用，刷新后恢复", async () => {
  const { funds } = open();
  await step("convert.fill");
  await fill("convert.amountUsd", "100");
  funds.shake("USD", false);
  await press("action.getQuote");
  expect(await see("convert.closed")).toBeVisible();
  expect(screen.queryByLabelText(zh("convert.amountUsd"))).toBeNull();
  await userEvent.click(screen.getByRole("radio", { name: zh("convert.sell") }));
  gone("convert.closed");
  expect(field("convert.amountUsdt")).toBeVisible();
  await userEvent.click(screen.getByRole("radio", { name: zh("convert.buy") }));
  expect(await see("convert.closed")).toBeVisible();
  funds.shake("USD");
  await press("assets.refresh");
  await waitFor(() => expect(field("convert.amountUsd")).toBeVisible());
  gone("convert.closed");
});

test("读不到兑换条件时照实说明，仍可询价；遇会话失效就核对会话", async () => {
  const { fail, refuse, gateway } = open(newServer(), "/assets");
  await screen.findByRole("heading", { level: 1, name: zh("page.assets") });
  fail("readConvertTerms", lost);
  visit("convert");
  expect(await see("convert.termsFailed")).toBeVisible();
  gone("convert.limits");
  expect(field("convert.amountUsd")).toBeVisible();
  const reads = gateway.read.mock.calls.length;
  refuse("readConvertTerms", "UNAUTHENTICATED");
  await press("assets.refresh");
  await waitFor(() => expect(gateway.read.mock.calls.length).toBeGreaterThan(reads));
});

test("离开后才到的条件答复不再写入", async () => {
  const page = open(newServer(), "/assets");
  await screen.findByRole("heading", { level: 1, name: zh("page.assets") });
  for (const fails of [false, true]) {
    const late = hold();
    page.next("readConvertTerms", async () => {
      await late.wait;
      if (fails) throw new WalletFailure("UNAUTHENTICATED");
      return page.handlers.readConvertTerms();
    });
    visit("convert");
    await step("convert.fill");
    visit("assets");
    const reads = page.gateway.read.mock.calls.length;
    await late.release();
    expect(page.gateway.read.mock.calls).toHaveLength(reads);
  }
});

test("倒计时到 0 即作废：数字不再显示，金额保留，不自动重新询价，一键重新获取", async () => {
  freeze();
  const { count, inputs } = open();
  await quoteNow();
  const timer = () => screen.getByRole("timer");
  expect(timer()).toHaveTextContent("剩余 15 秒");
  expect(timer()).toHaveAttribute("data-soon", "false");
  await pass(10000);
  expect(timer()).toHaveTextContent("剩余 5 秒");
  expect(timer()).toHaveAttribute("data-soon", "true");
  button("convert.submit").focus();
  await pass(4750);
  expect(timer()).toHaveTextContent("剩余 1 秒");
  await pass(250);
  expect(screen.getByRole("heading", { level: 2, name: zh("convert.late") })).toHaveFocus();
  expect(screen.queryByText("99.600798 USDT")).toBeNull();
  expect(screen.queryByRole("button", { name: zh("convert.submit") })).toBeNull();
  expect(screen.getByText(zh("convert.lateHint", { paid: "100.00 USD" }))).toBeVisible();
  await pass(60000);
  expect(count("quoteConversion")).toBe(1);
  button("convert.again").focus();
  await click("convert.again");
  expect(timer()).toHaveTextContent("剩余 15 秒");
  expect(screen.getByRole("heading", { level: 2, name: zh("convert.confirm") })).toHaveFocus();
  expect(inputs()).toHaveLength(0);
  await click("convert.submit");
  at("convert.order");
});

test("最后一刻的点击按点击时的剩余时间算，不看上一次刷新的数字", async () => {
  freeze();
  const { inputs } = open();
  await quoteNow();
  await pass(14900);
  // Nothing has been drawn since, but the time went on.
  vi.setSystemTime(Date.now() + 100);
  expect(screen.getByRole("timer")).toHaveTextContent("剩余 1 秒");
  await click("convert.submit");
  expect(inputs()).toHaveLength(0);
  at("convert.late");
  expect(screen.queryByRole("alert")).toBeNull();
  gone("notice.conversionDone");
});

test("播报恰好三次：到手、剩 5 秒、已过期；到手不足 5 秒只报两次，发送期间不变", async () => {
  freeze();
  const heard: string[] = [];
  let last = "";
  const watcher = new MutationObserver(() => {
    const text = document.querySelector("p.visually-hidden[role=status]")?.textContent ?? "";
    if (last !== text) heard.push(text);
    last = text;
  });
  watcher.observe(document.body, { childList: true, subtree: true, characterData: true });
  const { funds, next } = open();
  const arrived = (seconds: string) =>
    zh("convert.arrived", { paid: "100.00 USD", got: "99.600798 USDT", seconds });
  const wait = async (ms: number) => {
    for (let spent = 0; spent < ms; spent += 250) await pass(250);
  };
  const said = () => heard.splice(0).filter(Boolean);
  await quoteNow();
  await wait(20000);
  expect(said()).toEqual([arrived("15"), zh("convert.soon"), zh("convert.late")]);
  funds.convert.life = 4000;
  await click("convert.again");
  await wait(5000);
  expect(said()).toEqual([arrived("4"), zh("convert.late")]);
  funds.convert.life = 15000;
  await click("convert.again");
  const late = hold();
  next("submitConversion", async () => {
    await late.wait;
    throw new WalletFailure("UNAVAILABLE");
  });
  await click("convert.submit");
  await wait(11000);
  expect(screen.queryByRole("timer")).toBeNull();
  expect(said()).toEqual([arrived("15")]);
  await late.release();
  await wait(250);
  expect(screen.getByRole("timer")).toHaveTextContent("剩余 4 秒");
  expect(said()).toEqual([zh("convert.soon")]);
  watcher.disconnect();
});

test("发送后才到期：不转为过期，由服务端裁定", async () => {
  freeze();
  const { next, handlers } = open();
  await quoteNow();
  await pass(14000);
  const late = hold();
  next("submitConversion", async (input) => {
    const order = handlers.submitConversion(input);
    await late.wait;
    return order;
  });
  await click("convert.submit");
  await pass(5000);
  gone("convert.late");
  await late.release();
  await pass(0);
  at("convert.order");
});

test("报价显示期间条件变化即作废；确认在途时不读条件；条件读取失败不作废", async () => {
  freeze();
  const { funds, count, refuse, gateway, next } = open();
  await quoteNow();
  const reads = count("readConvertTerms");
  await pass(1000);
  expect(count("readConvertTerms")).toBe(reads + 2);
  const asked = gateway.read.mock.calls.length;
  refuse("readConvertTerms", "UNAUTHENTICATED");
  await pass(500);
  expect(gateway.read.mock.calls).toHaveLength(asked + 1);
  refuse("readConvertTerms", "UNAVAILABLE");
  await pass(500);
  expect(gateway.read.mock.calls).toHaveLength(asked + 1);
  const late = hold();
  next("submitConversion", async () => {
    await late.wait;
    throw new WalletFailure("UNAVAILABLE");
  });
  const before = count("readConvertTerms");
  await click("convert.submit");
  await pass(3000);
  expect(count("readConvertTerms")).toBe(before);
  await late.release();
  funds.shake("USD");
  await pass(500);
  at("convert.changed");
  expect(screen.getByText(zh("convert.changedHint", { paid: "100.00 USD" }))).toBeVisible();
  await click("action.change");
  expect(field("convert.amountUsd")).toHaveValue("100");
});

test("双击的第二下、连点与在途时的点击只发一次确认", async () => {
  freeze();
  const { inputs, next, handlers } = open();
  await quoteNow();
  // Meant for the button that was here before.
  await click("convert.submit", 2);
  expect(inputs()).toHaveLength(0);
  const late = hold();
  next("submitConversion", async (input) => {
    await late.wait;
    return handlers.submitConversion(input);
  });
  const submit = button("convert.submit");
  for (let round = 0; round < 3; round += 1) fireEvent.click(submit, { detail: 1 });
  await pass(0);
  fireEvent.click(submit, { detail: 1 });
  await click("action.change");
  expect(inputs()).toHaveLength(1);
  at("convert.confirm");
  await late.release();
  await pass(0);
  expect(inputs()).toHaveLength(1);
  at("convert.order");
});

test("确认的每种拒绝：说明一次，去处正确，编号不换", async () => {
  for (const [code, title, shown] of [
    ["QUOTE_EXPIRED", "convert.late", undefined],
    ["QUOTE_INVALIDATED", "convert.changed", undefined],
    ["CONVERT_UNAVAILABLE", "convert.fill", "problem.CONVERT_UNAVAILABLE"],
    ["CONVERT_LIMIT", "convert.fill", "problem.CONVERT_LIMIT"],
    ["INSUFFICIENT_BALANCE", "convert.fill", "problem.INSUFFICIENT_BALANCE"],
    ["UNAVAILABLE", "convert.confirm", "problem.UNAVAILABLE"],
    ["RATE_LIMITED", "convert.confirm", "problem.RATE_LIMITED"],
  ] as const) {
    localStorage.clear();
    const { refuse, unmount, inputs } = open();
    await quote();
    refuse("submitConversion", code);
    await press("convert.submit");
    if (shown) await alarm(shown);
    await step(title);
    if (!shown) expect(screen.queryByRole("alert")).toBeNull();
    if (title !== "convert.confirm")
      await press(title === "convert.fill" ? "action.getQuote" : "convert.again");
    await step("convert.confirm");
    await press("convert.submit");
    await step("convert.order");
    expect(new Set(inputs().map((row) => row.clientOrderId)).size).toBe(1);
    unmount();
  }
});

test("重新询价失败时在原处说明", async () => {
  const { refuse, fail } = open();
  await quote();
  refuse("submitConversion", "QUOTE_EXPIRED");
  await press("convert.submit");
  await step("convert.late");
  fail("quoteConversion", lost);
  await press("convert.again");
  await alarm("convert.quoteUnknown");
  refuse("quoteConversion", "CONVERT_LIMIT");
  await press("convert.again");
  await alarm("problem.CONVERT_LIMIT");
});

test("答复丢失：写明还没有查到，继续查，查到即回执；可用同一编号再次确认", async () => {
  freeze();
  const { fail, inputs, arrive } = open();
  await quoteNow();
  fail("submitConversion", lost);
  await click("convert.submit");
  at("convert.unclear");
  expect(screen.getByText(zh("convert.unclearHint"))).toBeVisible();
  expect(screen.getByRole("timer")).toBeVisible();
  expect(screen.queryByRole("alert")).toBeNull();
  await click("recipients.lookup");
  expect(screen.getByText(zh("withdraw.missed"))).toBeVisible();
  fail("submitConversion", lost);
  await click("convert.sendAgain");
  expect(inputs()).toHaveLength(2);
  expect(inputs()[1]).toEqual(inputs()[0]);
  // The time is up, and still nothing is said to have failed.
  await pass(15000);
  expect(screen.getByText(zh("convert.unclearLate"))).toBeVisible();
  expect(screen.queryByRole("button", { name: zh("convert.sendAgain") })).toBeNull();
  expect(document.body).not.toHaveTextContent("没有成交");
  arrive();
  await pass(8000);
  at("convert.order");
});

test("不明时重新询价：丢失或被拒照实说明，取得后提示沿用同一编号；也可改金额", async () => {
  freeze();
  const { fail, refuse, inputs } = open();
  await quoteNow();
  fail("submitConversion", lost);
  await click("convert.submit");
  await pass(15250);
  fail("quoteConversion", lost);
  await click("convert.again");
  expect(screen.getByRole("alert")).toHaveTextContent(zh("convert.quoteUnknown"));
  refuse("quoteConversion", "CONVERT_LIMIT");
  await click("convert.again");
  expect(screen.getByRole("alert")).toHaveTextContent(zh("problem.CONVERT_LIMIT"));
  await click("action.change");
  expect(screen.getByText(zh("convert.open"))).toBeVisible();
  await quoteNow("60");
  expect(screen.getByText(zh("convert.open"))).toBeVisible();
  await click("convert.submit");
  at("convert.order");
  expect(inputs()).toHaveLength(2);
  expect(new Set(inputs().map((row) => row.clientOrderId)).size).toBe(1);
});

test("不明时再确认被拒，拒绝的原因也写出来", async () => {
  const { fail, refuse } = open();
  await quote();
  fail("submitConversion", lost);
  await press("convert.submit");
  await step("convert.unclear");
  refuse("submitConversion", "INSUFFICIENT_BALANCE");
  await press("convert.sendAgain");
  await alarm("problem.INSUFFICIENT_BALANCE");
  await step("convert.unclear");
  expect(await see("convert.unclearLate")).toBeVisible();
});

test("两分钟后停止自动查询并说明；查询时会话失效就核对会话", async () => {
  freeze();
  const { fail, refuse, gateway, count } = open();
  await quoteNow();
  fail("submitConversion", lost);
  await click("convert.submit");
  const reads = gateway.read.mock.calls.length;
  refuse("lookupConversion", "UNAUTHENTICATED");
  await pass(1000);
  expect(gateway.read.mock.calls).toHaveLength(reads + 1);
  await pass(120000);
  expect(screen.getByText(new RegExp(zh("convert.lookupOver")))).toBeVisible();
  const all = count("lookupConversion");
  await pass(60000);
  expect(count("lookupConversion")).toBe(all);
  await click("recipients.lookup");
  expect(count("lookupConversion")).toBe(all + 1);
  expect(screen.queryByText(new RegExp(zh("convert.lookupOver")))).toBeNull();
});

test("同一编号下已有另一笔：回执写明是之前那笔，再兑换时金额还在", async () => {
  const page = open();
  await quote();
  page.refuse("submitConversion", "INSUFFICIENT_BALANCE");
  await press("convert.submit");
  await step("convert.fill");
  overtake(page);
  await press("action.getQuote");
  await step("convert.confirm");
  await press("convert.submit");
  await step("convert.order");
  expect(await see("notice.conversionEarlier")).toBeVisible();
  expect(await see("convert.earlier")).toBeVisible();
  expect(fact("convert.paid")).toHaveTextContent("30.00 USD");
  await press("convert.another");
  await step("convert.fill");
  expect(field("convert.amountUsd")).toHaveValue("100");
});

test("CONFLICT 却查不到：写明可再查并给客服邮箱，不给重新询价", async () => {
  const page = open();
  await quote();
  page.refuse("submitConversion", "CONFLICT");
  await press("convert.submit");
  await step("convert.stuck");
  expect(await see("convert.stuckHint", { supportEmail: brand.supportEmail })).toBeVisible();
  for (const name of ["convert.again", "action.change", "convert.sendAgain"] as const)
    expect(screen.queryByRole("button", { name: zh(name) })).toBeNull();
  overtake(page);
  await press("recipients.lookup");
  await step("convert.order");
  expect(await see("convert.earlier")).toBeVisible();
});

test("成交内容与报价不符时写明请核对", async () => {
  const { next, handlers } = open();
  await quote();
  next("submitConversion", (input) => ({
    ...handlers.submitConversion(input),
    toAmount: "99.600797",
    feeAmount: "0.199602",
  }));
  await press("convert.submit");
  await step("convert.order");
  expect(await see("notice.conversionUnlike")).toBeVisible();
  expect(await see("convert.unlike", { supportEmail: brand.supportEmail })).toBeVisible();
});

test("刷新后先查上次的兑换：查不到可再查或继续，查到即回执；报价与金额都不在", async () => {
  const first = open();
  await quote();
  first.fail("submitConversion", lost);
  await press("convert.submit");
  await step("convert.unclear");
  first.unmount();
  const page = open(first.server);
  await step("convert.before");
  await alarm("convert.notFound", { supportEmail: brand.supportEmail });
  expect(kept()).not.toMatch(/99\.600798|100\.00/);
  await press("convert.resume");
  await step("convert.fill");
  expect(await see("convert.open")).toBeVisible();
  expect(field("convert.amountUsd")).toHaveValue("");
  page.unmount();
  first.arrive();
  open(first.server);
  await step("convert.order");
  gone("convert.earlier");
});

test("上次的兑换查了两分钟仍没有：说明已停止，再查一次重新开始", async () => {
  localStorage.setItem(key, "1".repeat(36));
  freeze();
  const { count } = open();
  await pass(125000);
  expect(screen.getByRole("alert")).toHaveTextContent(zh("convert.lookupOver"));
  const all = count("lookupConversion");
  await click("recipients.lookup");
  expect(count("lookupConversion")).toBe(all + 1);
  expect(screen.getByRole("alert")).not.toHaveTextContent(zh("convert.lookupOver"));
});

test("在途时离开：别的页面写明结果未知，回到兑换页先查原单", async () => {
  const { next } = open();
  await quote();
  const late = hold();
  next("submitConversion", async () => {
    await late.wait;
    throw lost;
  });
  await press("convert.submit");
  visit("assets");
  await screen.findByRole("heading", { level: 1, name: zh("page.assets") });
  await late.release();
  expect(await see("notice.conversionUnknown")).toBeVisible();
  visit("convert");
  await step("convert.before");
});

test("浏览器不能保存编号时不给填写，更不能提交", async () => {
  vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
    throw new DOMException("denied", "SecurityError");
  });
  open();
  expect(await see("convert.storage")).toBeVisible();
  expect(within(screen.getByRole("main")).queryByRole("radio")).toBeNull();
  expect(screen.queryByRole("button", { name: zh("action.getQuote") })).toBeNull();
});

test("浏览器没有锁时同样不给填写；上次的兑换仍可查", async () => {
  Reflect.deleteProperty(navigator, "locks");
  const first = open();
  expect(await see("form.locks")).toBeVisible();
  gone("convert.storage");
  expect(within(screen.getByRole("main")).queryByRole("radio")).toBeNull();
  first.unmount();
  localStorage.setItem(key, "1".repeat(36));
  open();
  await step("convert.before");
  await alarm("convert.notFound", { supportEmail: brand.supportEmail });
  await press("convert.resume");
  expect(await see("form.locks")).toBeVisible();
});

test("确认时编号存不下来：写明没有提交与原因，不写结果未知，报价还在", async () => {
  const { inputs } = open();
  await quote();
  vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
    throw new DOMException("denied", "SecurityError");
  });
  await press("convert.submit");
  expect(await see("form.unsent")).toBeVisible();
  expect(await see("convert.storage")).toBeVisible();
  gone("convert.unknown");
  await step("convert.confirm");
  expect(inputs()).toHaveLength(0);
  visit("assets");
  await screen.findByRole("heading", { level: 1, name: zh("page.assets") });
  gone("notice.conversionUnknown");
});

test("询价在途时离开：答复丢失什么都不提示，明确被拒照常提示，都不说兑换结果未知", async () => {
  for (const [error, text] of [
    [lost, undefined],
    [new WalletFailure("UNAVAILABLE"), "notice.refused"],
  ] as const) {
    const { next, unmount } = open();
    await step("convert.fill");
    await fill("convert.amountUsd", "100");
    const late = hold();
    next("quoteConversion", async () => {
      await late.wait;
      throw error;
    });
    await press("action.getQuote");
    visit("assets");
    await screen.findByRole("heading", { level: 1, name: zh("page.assets") });
    await late.release();
    gone("notice.conversionUnknown");
    gone("form.unknown");
    if (text) expect(await see(text, { page: zh("page.convert") })).toBeVisible();
    else expect(screen.queryByText(zh("notice.refused", { page: zh("page.convert") }))).toBeNull();
    unmount();
  }
});

test("排队时离开：别的页面写明没有完成，不说兑换结果未知", async () => {
  const { inputs } = open();
  await quote();
  const other = hold();
  navigator.locks.request(key, { signal: new AbortController().signal }, () => other.wait);
  await press("convert.submit");
  visit("assets");
  await screen.findByRole("heading", { level: 1, name: zh("page.assets") });
  await other.release();
  expect(await see("notice.refused", { page: zh("page.convert") })).toBeVisible();
  gone("notice.conversionUnknown");
  expect(inputs()).toHaveLength(0);
});

test("结果不明时又遇待追偿：说的是不能兑换，收起重新询价，仍可查原单", async () => {
  const { fail, refuse } = open();
  await quote();
  fail("submitConversion", lost);
  await press("convert.submit");
  await step("convert.unclear");
  refuse("submitConversion", "OUTSTANDING_DUE");
  await press("convert.sendAgain");
  await alarm("convert.due");
  await step("convert.unclear");
  gone("problem.OUTSTANDING_DUE");
  expect(screen.getByRole("link", { name: zh("withdraw.support") })).toBeVisible();
  expect(screen.queryByRole("button", { name: zh("convert.again") })).toBeNull();
  expect(button("recipients.lookup")).toBeVisible();
});

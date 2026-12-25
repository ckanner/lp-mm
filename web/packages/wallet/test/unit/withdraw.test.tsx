import { brand, type MessageKey, translate } from "@lpmm/contracts/wallet";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, expect, test, vi } from "vitest";
import type { Input } from "../../src/api";
import { formatTime } from "../../src/format";
import { type Session, WalletFailure } from "../../src/session";
import { WalletApp } from "../../src/WalletApp";
import { address, code, fundPassword, fundsServer } from "../funds";
import { account, gatewayOf, linksOf } from "../sample";

const zh = (key: MessageKey, params = {}) => translate("zh-CN", key, params);
beforeEach(() => {
  vi.restoreAllMocks();
  localStorage.clear();
  vi.spyOn(navigator, "language", "get").mockReturnValue("zh-CN");
});
const own: Session = { ...account, locale: "zh-CN" };
const lost = new TypeError("lost");
const key = `lpmm:withdrawal:wallet:${account.uid}`;
const newServer = () => fundsServer((name, until) => new WalletFailure(name, until));

function open(session: Partial<Session> = {}, server = newServer(), path = "/withdraw") {
  window.history.replaceState(null, "", `/app#${path}`);
  const { funds, handlers } = server;
  const gateway = gatewayOf({ ...own, ...session }, handlers);
  const view = render(<WalletApp gateway={gateway} links={linksOf()} />);
  const inputs = () =>
    gateway.call.mock.calls
      .filter(([name]) => name === "submitWithdrawal")
      .map(([, input]) => input as Input<"submitWithdrawal">);
  const count = (name: string) => gateway.call.mock.calls.filter(([call]) => call === name).length;
  /** The next call is lost before the server has seen it. */
  const lose = () => gateway.call.mockRejectedValueOnce(lost);
  /** What was sent first arrives late. */
  const arrive = () => handlers.submitWithdrawal(inputs()[0] as Input<"submitWithdrawal">);
  const numbers = () => new Set(inputs().map((row) => row.clientWithdrawalId)).size;
  return { ...view, funds, handlers, gateway, inputs, numbers, count, lose, arrive };
}
const bank = {
  bank: {
    rail: "USD_SWIFT",
    holderName: "Ada Lovelace",
    bankName: "Example Bank",
    accountNumber: "HK0012345678",
    swiftCode: "EXMPHKHH",
  },
};
function saved() {
  const server = newServer();
  server.funds.keep("Cold wallet", { chain: { network: "TRC20", address } });
  return server;
}
const step = (name: MessageKey) => screen.findByRole("heading", { level: 2, name: zh(name) });
const see = (name: MessageKey, params = {}) => screen.findByText(zh(name, params));
const gone = (name: MessageKey) => expect(screen.queryByText(zh(name))).toBeNull();
const button = (name: string) => screen.getByRole("button", { name });
const press = (name: MessageKey) => userEvent.click(button(zh(name)));
const field = (name: MessageKey) => screen.getByLabelText<HTMLInputElement>(zh(name));
async function fill(name: MessageKey, text: string) {
  await userEvent.clear(field(name));
  await userEvent.type(field(name), text);
}
const alarm = (name: MessageKey, params = {}) =>
  waitFor(() => expect(screen.getByRole("alert")).toHaveTextContent(zh(name, params)));
const fact = (name: MessageKey) => screen.getByText(zh(name)).nextSibling;
const actions = () => within(screen.getByRole("main")).queryAllByRole("button");
const kept = () =>
  [
    document.documentElement.outerHTML,
    window.location.href,
    JSON.stringify({ ...localStorage, ...sessionStorage, state: window.history.state }),
  ].join(" ");
const visit = (path: string) =>
  act(() => {
    window.history.replaceState(null, "", `#/${path}`);
    window.dispatchEvent(new Event("hashchange"));
  });
/** An answer that waits until it is let go. */
function hold() {
  let settle = () => {};
  const wait = new Promise<void>((resolve) => {
    settle = resolve;
  });
  return { wait, release: () => act(async () => settle()) };
}

async function pick() {
  await userEvent.click(await screen.findByRole("button", { name: /^提现到这里/ }));
  await step("withdraw.fill");
}
async function preview(amount = "100") {
  await fill("withdraw.amountUsdt", amount);
  await press("withdraw.preview");
  await step("withdraw.confirm");
}
async function prove(otp = code) {
  await userEvent.type(field("page.fundPassword"), fundPassword);
  await userEvent.type(field("form.code"), otp);
  await press("withdraw.submit");
}

test("两步确认：先看服务端给出的费用再确认，受理后显示进度，密码与动态码不留", async () => {
  const { inputs, numbers, funds } = open({}, saved());
  await pick();
  await waitFor(() => expect(screen.getByRole("heading", { level: 2 })).toHaveFocus());
  expect(field("withdraw.email")).toHaveValue(account.email);
  for (const wrong of ["0", "1,000", "1e3", "1.0000001", "-5"]) {
    await fill("withdraw.amountUsdt", wrong);
    await press("withdraw.preview");
    expect(await see("withdraw.amountInvalid")).toBeVisible();
  }
  await fill("withdraw.email", "nobody");
  await fill("withdraw.amountUsdt", "100");
  await press("withdraw.preview");
  expect(await see("form.emailInvalid")).toBeVisible();
  await fill("withdraw.email", " pay@example.test ");
  await preview();
  expect(fact("withdraw.requested")).toHaveTextContent("100.000000 USDT");
  expect(fact("withdraw.fee")).toHaveTextContent("2.000000 USDT");
  expect(fact("withdraw.net")).toHaveTextContent("98.000000 USDT");
  expect(fact("withdraw.limits")).toHaveTextContent("10.000000 USDT 至 1,000.000000 USDT");
  expect(fact("withdraw.revision")).toHaveTextContent("4");
  expect(fact("withdraw.email")).toHaveTextContent("pay@example.test");
  expect(fact("withdraw.target")).toHaveTextContent("****tDeC");
  gone("wire.holder");
  gone("withdraw.bearer");
  expect(inputs()).toHaveLength(0);
  await prove();
  await step("withdraw.order");
  expect(await see("notice.withdrawalSent")).toBeVisible();
  expect(await see("detailStatus.PENDING_REVIEW")).toBeVisible();
  expect(await see("withdraw.pending")).toBeVisible();
  gone("withdraw.result");
  gone("withdraw.completedAt");
  const createdAt = formatTime("2026-12-24T03:30:00.000Z", "zh-CN");
  expect(fact("withdraw.createdAt")).toHaveTextContent(createdAt);
  expect(funds.orders).toHaveLength(1);
  for (const secret of [fundPassword, code]) expect(kept()).not.toContain(secret);
  expect(localStorage).toHaveLength(1);
  expect(localStorage.getItem(key)).toBe(inputs()[0]?.clientWithdrawalId);

  // The next one takes another number, and starts from nothing.
  await press("withdraw.another");
  await pick();
  expect(field("withdraw.amountUsdt")).toHaveValue("");
  await preview("50");
  await prove();
  await step("withdraw.order");
  expect(numbers()).toBe(2);
});

test("修改时填写的内容还在，密码不在；被拒后仍用原编号", async () => {
  const { inputs, numbers } = open({}, saved());
  await pick();
  await preview();
  await prove("000000");
  await alarm("problem.OTP_INVALID");
  gone("withdraw.unclear");
  expect(field("form.code")).toHaveValue("");
  await userEvent.type(field("page.fundPassword"), "half typed");
  await press("action.change");
  await step("withdraw.fill");
  expect(screen.queryByRole("alert")).toBeNull();
  expect(field("withdraw.amountUsdt")).toHaveValue("100");
  await preview("60");
  expect(field("page.fundPassword")).toHaveValue("");
  await prove();
  await step("withdraw.order");
  expect(inputs().map((row) => row.amount)).toEqual(["100", "60"]);
  expect(numbers()).toBe(1);
});

test("费率变更时显示新费用，要求重新输入密码再确认", async () => {
  const { funds, inputs } = open({}, saved());
  await pick();
  await preview();
  funds.fee = { ...funds.fee, revision: "5", amount: "3" };
  await prove();
  await alarm("problem.FEE_CHANGED");
  expect(fact("withdraw.fee")).toHaveTextContent("3.000000 USDT");
  expect(fact("withdraw.net")).toHaveTextContent("97.000000 USDT");
  expect(field("page.fundPassword")).toHaveValue("");
  expect(funds.orders).toHaveLength(0);
  await prove();
  await step("withdraw.order");
  expect(inputs().map((row) => row.feeRevision)).toEqual(["4", "5"]);
});

test("预览被拒或没有答复时留在填写页", async () => {
  const { lose } = open({}, saved());
  await pick();
  await fill("withdraw.amountUsdt", "5");
  await press("withdraw.preview");
  await alarm("problem.AMOUNT_BELOW_MINIMUM");
  lose();
  await press("withdraw.preview");
  await alarm("withdraw.previewUnknown");
  await press("withdraw.other");
  await step("withdraw.choose");
});

test("断线：说明可能仍在处理，可查原单；再提交被拒也先查，沿用编号，只有一笔", async () => {
  const { gateway, funds, numbers, lose, arrive, count } = open({}, saved());
  await pick();
  await preview();
  lose();
  await prove();
  await alarm("withdraw.unknown");
  expect(await see("withdraw.unclear")).toBeVisible();
  await press("action.checkOrder");
  await alarm("withdraw.unknown");
  expect(count("lookupWithdrawal")).toBe(2);
  await prove("000000");
  await alarm("problem.OTP_INVALID");
  // That says nothing about the one before.
  expect(await see("withdraw.unclear")).toBeVisible();
  arrive();
  // Too many conflicts: then the server refuses the same content as well.
  gateway.call.mockRejectedValueOnce(new WalletFailure("RATE_LIMITED"));
  await prove();
  await step("withdraw.order");
  expect(await see("notice.withdrawalFound")).toBeVisible();
  expect(funds.orders).toHaveLength(1);
  expect(numbers()).toBe(1);
});

test("编号已有别的提现时先核对那一笔，本次填写保留，由客户决定继续", async () => {
  const { funds, numbers, lose, arrive } = open({}, saved());
  await pick();
  await preview();
  lose();
  await prove();
  await alarm("withdraw.unknown");
  arrive();
  await press("action.change");
  await preview("60");
  await prove();
  await step("withdraw.order");
  expect(await see("notice.withdrawalEarlier")).toBeVisible();
  expect(await see("withdraw.earlier")).toBeVisible();
  expect(fact("withdraw.requested")).toHaveTextContent("100.000000 USDT");
  gone("withdraw.another");
  await press("withdraw.goOn");
  await step("withdraw.confirm");
  expect(fact("withdraw.requested")).toHaveTextContent("60.000000 USDT");
  await press("action.change");
  expect(field("withdraw.amountUsdt")).toHaveValue("60");
  await preview("60");
  await prove();
  expect(await see("notice.withdrawalSent")).toBeVisible();
  expect(funds.orders).toHaveLength(2);
  expect(numbers()).toBe(2);
});

test("冲突却查不到时给出客服并可再查；放弃本次填写后只留那一笔", async () => {
  const { gateway, lose, arrive } = open({}, saved());
  await pick();
  await preview();
  lose();
  await prove();
  await alarm("withdraw.unknown");
  await press("action.change");
  await preview("60");
  gateway.call.mockRejectedValueOnce(new WalletFailure("CONFLICT"));
  await prove();
  const stuck = await screen.findByText(/已有对应的提现单/);
  expect(stuck).toHaveTextContent(brand.supportEmail);
  arrive();
  await press("action.checkOrder");
  await step("withdraw.order");
  await press("withdraw.discard");
  gone("withdraw.earlier");
  await press("withdraw.another");
  await step("withdraw.choose");
});

test("刷新后先查上一次的编号；查不到时不自动重发，继续时沿用", async () => {
  const id = "0".repeat(36);
  localStorage.setItem(key, id);
  const { inputs, count } = open({}, saved());
  await step("withdraw.before");
  await alarm("withdraw.notFound");
  await press("recipients.lookup");
  await alarm("withdraw.notFound");
  expect(count("lookupWithdrawal")).toBe(2);
  expect(inputs()).toHaveLength(0);
  await press("withdraw.resume");
  await pick();
  await preview();
  await prove();
  await step("withdraw.order");
  expect(inputs()[0]?.clientWithdrawalId).toBe(id);
});

test("刷新后查到原单即显示；答的是别的编号时不采用", async () => {
  const server = saved();
  const first = open({}, server);
  await pick();
  await preview();
  await prove();
  await step("withdraw.order");
  first.unmount();
  const second = open({}, server);
  await step("withdraw.order");
  expect(await see("detailStatus.PENDING_REVIEW")).toBeVisible();
  gone("withdraw.earlier");
  second.unmount();
  localStorage.setItem(key, "1".repeat(36));
  server.handlers.lookupWithdrawal = () => server.funds.orders[0] as never;
  open({}, server);
  await alarm("withdraw.notFound");
});

test("会话在提交时失效：重新登录后凭原编号查到那一笔", async () => {
  const { gateway, lose, arrive, inputs, handlers } = open({}, saved());
  await pick();
  await preview();
  lose();
  await prove();
  await alarm("withdraw.unknown");
  gateway.call.mockRejectedValueOnce(new WalletFailure("UNAUTHENTICATED"));
  gateway.call.mockRejectedValueOnce(new WalletFailure("UNAUTHENTICATED"));
  gateway.read.mockResolvedValue(null);
  await prove();
  await screen.findByRole("heading", { level: 1, name: zh("page.signIn") });
  expect(kept()).not.toMatch(/tDeC|USDT/);
  expect(localStorage.getItem(key)).toBe(inputs()[0]?.clientWithdrawalId);
  arrive();
  gateway.read.mockResolvedValue(own);
  Object.assign(handlers, { signIn: () => own });
  await fill("form.email", account.email);
  await fill("form.password", "correct horse");
  await press("action.signIn");
  await screen.findByRole("heading", { level: 1, name: zh("page.assets") });
  visit("withdraw");
  await step("withdraw.order");
  expect(await see("detailStatus.PENDING_REVIEW")).toBeVisible();
});

test("进度按状态写明三项去向，合计、退汇与失败原因分别说明", async () => {
  const { funds } = open({}, saved());
  await pick();
  await preview();
  await prove();
  await step("withdraw.order");
  const refresh = () => press("withdraw.refresh");
  const region = () => within(screen.getByRole("region", { name: zh("withdraw.result") }));
  const amounts = () =>
    region()
      .getAllByRole("definition")
      .map((row) => row.textContent);

  funds.move("UNKNOWN_RECONCILING");
  await refresh();
  expect(await see("detailStatus.UNKNOWN_RECONCILING")).toBeVisible();
  expect(await see("withdraw.pending")).toBeVisible();
  gone("withdraw.result");

  funds.move("PARTIAL_SETTLED", { settledAmount: "40.000000" });
  await refresh();
  expect(await see("withdraw.rest")).toBeVisible();
  expect(amounts()).toEqual(["40.000000 USDT", "0.000000 USDT", "0.000000 USDT"]);

  funds.move("PARTIAL_REFUNDED", {
    settledAmount: "40.000000",
    chargedFeeAmount: "1.000000",
    refundedAmount: "59.000000",
    failureReasonCode: "NETWORK_REJECTED",
  });
  await refresh();
  expect(await see("withdraw.sum")).toBeVisible();
  expect(amounts()).toEqual(["40.000000 USDT", "1.000000 USDT", "59.000000 USDT"]);
  expect(await see("failureReason.NETWORK_REJECTED")).toBeVisible();
  const completedAt = formatTime("2026-12-24T04:00:00.000Z", "zh-CN");
  expect(fact("withdraw.completedAt")).toHaveTextContent(completedAt);
  gone("withdraw.pending");
  gone("withdraw.returned");

  funds.move("BOUNCED_RECORDED", {
    settledAmount: "98.000000",
    chargedFeeAmount: "2.000000",
    refundedAmount: "0.000000",
    returnedAmount: "97.500000",
    failureReasonCode: "RETURNED_TO_SENDER",
  });
  await refresh();
  expect(await see("withdraw.returnedHint")).toBeVisible();
  expect(amounts()).toEqual(["98.000000 USDT", "2.000000 USDT", "0.000000 USDT", "97.500000 USDT"]);
});

test("读不到进度时说明可能不是最新；登录失效时核对会话", async () => {
  const { gateway, lose } = open({}, saved());
  await pick();
  await preview();
  await prove();
  await step("withdraw.order");
  lose();
  await press("withdraw.refresh");
  expect(await see("withdraw.stale")).toBeVisible();
  await press("withdraw.refresh");
  await waitFor(() => gone("withdraw.stale"));
  gateway.call.mockRejectedValueOnce(new WalletFailure("UNAUTHENTICATED"));
  gateway.read.mockResolvedValue(null);
  await press("withdraw.refresh");
  await screen.findByRole("heading", { level: 1, name: zh("page.signIn") });
  expect(screen.queryByText("100.000000 USDT")).toBeNull();
});

async function fillBank() {
  await press("withdraw.new");
  await step("withdraw.fill");
  await press("withdraw.preview");
  expect(field("recipients.rail")).toHaveFocus();
  await userEvent.selectOptions(field("recipients.rail"), "USD_SWIFT");
  await fill("wire.holder", "Ada Lovelace");
  await fill("wire.bank", "Example Bank");
  await fill("wire.account", "HK0012345678");
  await fill("wire.swift", "EXMPHKHH");
  await userEvent.selectOptions(field("withdraw.bearer"), "OUR");
  await fill("withdraw.amountUsd", "100");
  expect(screen.queryByLabelText(zh("recipients.label"))).toBeNull();
}

test("新的国际电汇目标：选费用承担，不保存时不要名称也不发信", async () => {
  const { inputs, funds, count } = open();
  await see("recipients.empty");
  await fillBank();
  await userEvent.selectOptions(field("withdraw.keep"), "no");
  await press("withdraw.preview");
  await step("withdraw.confirm");
  expect(await see("chargeBearer.OUR")).toBeVisible();
  expect(screen.getByText("HK0012345678")).toBeVisible();
  gone("recipients.label");
  await prove();
  await step("withdraw.order");
  expect(await see("chargeBearer.OUR")).toBeVisible();
  expect(inputs()[0]).toMatchObject({ saveBeneficiary: false, chargeBearer: "OUR" });
  expect(inputs()[0]).not.toHaveProperty("label");
  expect(count("sendBeneficiaryMail")).toBe(0);
  expect(funds.saved).toHaveLength(0);
});

test("同时保存收款方式：先邮件确认，令牌只对这个目标有效；户名不同的已存在时说明去处", async () => {
  const { funds, inputs, gateway } = open();
  funds.resendAt = () => new Date(0).toISOString();
  await see("recipients.empty");
  await fillBank();
  await userEvent.selectOptions(field("withdraw.keep"), "yes");
  await fill("recipients.label", "Payroll");
  await press("withdraw.preview");
  await step("withdraw.confirm");
  expect(await see("withdraw.mail")).toBeVisible();
  expect(screen.queryByLabelText(zh("page.fundPassword"))).toBeNull();
  await press("recipients.send");
  expect(await see("recipients.sent", { email: account.email })).toBeVisible();
  // The tab that the letter opened hands the token over.
  const other = new BroadcastChannel("lpmm:recipient:wallet");
  const hand = () => other.postMessage({ id: "1", uid: account.uid, token: funds.token });
  const ready = () => screen.findByLabelText(zh("page.fundPassword"));
  hand();
  await ready();

  // The same target: still good. Another one: another letter.
  await press("action.change");
  await fill("withdraw.amountUsd", "120");
  await press("withdraw.preview");
  await step("withdraw.confirm");
  await ready();
  await press("action.change");
  await fill("wire.holder", "Ada King");
  await press("withdraw.preview");
  expect(await see("withdraw.mail")).toBeVisible();
  await press("recipients.send");
  await see("recipients.sent", { email: account.email });
  expect(await see("withdraw.mail")).toBeVisible();
  hand();
  await ready();

  gateway.call.mockRejectedValueOnce(new WalletFailure("TOKEN_INVALID"));
  await prove();
  await alarm("problem.TOKEN_INVALID");
  expect(screen.queryByLabelText(zh("page.fundPassword"))).toBeNull();
  await press("action.resend");
  await waitFor(() => expect(screen.queryByRole("alert")).toBeNull());
  await see("sent.again");
  hand();
  await ready();
  funds.keep("Older", bank);
  await prove();
  await alarm("problem.BENEFICIARY_EXISTS");
  expect(await see("withdraw.existsHint")).toBeVisible();
  expect(inputs().every((row) => row.label === "Payroll")).toBe(true);
  other.close();
});

test("已保存的银行目标显示户名与银行，国际电汇仍要选费用承担", async () => {
  const server = newServer();
  server.funds.keep("Payroll", bank);
  const { inputs } = open({}, server);
  await pick();
  expect(fact("wire.holder")).toHaveTextContent("Ada Lovelace");
  expect(fact("wire.bank")).toHaveTextContent("Example Bank");
  await fill("withdraw.amountUsd", "100.00");
  await press("withdraw.preview");
  expect(field("withdraw.bearer")).toHaveFocus();
  await userEvent.selectOptions(field("withdraw.bearer"), "SHA");
  await press("withdraw.preview");
  await step("withdraw.confirm");
  await prove();
  await step("withdraw.order");
  expect(inputs()[0]).toMatchObject({ beneficiaryId: "B1", chargeBearer: "SHA" });
});

test("有款项待核对：说明原因并给出客服，不提供重试", async () => {
  const { funds, count } = open({}, saved());
  await pick();
  funds.due = true;
  await fill("withdraw.amountUsdt", "100");
  await press("withdraw.preview");
  await alarm("problem.OUTSTANDING_DUE");
  const link = screen.getByRole("link", { name: zh("withdraw.support") });
  expect(link).toHaveAttribute("href", `mailto:${brand.supportEmail}`);
  expect(actions()).toEqual([]);
  expect(count("previewWithdrawal")).toBe(1);
});

test("冷静期：说明解除时间，提现与添加收款方式都没有入口；提交时才得知也一样", async () => {
  const until = new Date(Math.ceil(Date.now() / 60000) * 60000 + 3600000).toISOString();
  const time = formatTime(until, "zh-CN");
  const first = open({ cooldownUntil: until }, saved());
  expect(await see("account.cooldown", { time })).toBeVisible();
  expect(first.count("readBeneficiaries")).toBe(0);
  expect(actions()).toEqual([]);
  first.unmount();
  const second = open({ cooldownUntil: until }, saved(), "/recipients");
  expect(await see("account.cooldown", { time })).toBeVisible();
  expect(await screen.findByText("Cold wallet")).toBeVisible();
  expect(screen.queryByRole("button", { name: zh("recipients.new") })).toBeNull();
  second.unmount();
  const third = open({}, saved());
  await pick();
  await preview();
  third.funds.cooldown = until;
  await prove();
  await alarm("account.cooldown", { time });
  gone("withdraw.support");
  expect(actions()).toEqual([]);
  third.unmount();
  localStorage.clear();
  // Without a time only the reason is known.
  const { gateway } = open({}, saved());
  await pick();
  await fill("withdraw.amountUsdt", "100");
  gateway.call.mockRejectedValueOnce(new WalletFailure("SECURITY_COOLDOWN"));
  await press("withdraw.preview");
  await alarm("problem.SECURITY_COOLDOWN");
});

test("未设资金密码与动态码时给出去处；浏览器不能保存编号时不许提现", async () => {
  const first = open({ fundPasswordSet: false, totpEnabled: false }, saved());
  expect(await see("problem.FUND_PASSWORD_REQUIRED")).toBeVisible();
  expect(await see("problem.TOTP_REQUIRED")).toBeVisible();
  expect(first.count("readBeneficiaries")).toBe(0);
  first.unmount();
  vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
    throw new DOMException("denied", "SecurityError");
  });
  open({}, saved());
  expect(await see("withdraw.storage")).toBeVisible();
  expect(screen.queryByRole("button", { name: zh("withdraw.new") })).toBeNull();
});

test("提交途中按钮不再响应；离开页面后回来先查原单，退出即清", async () => {
  const { gateway, handlers, inputs, funds } = open({}, saved());
  await pick();
  await preview();
  const { wait, release } = hold();
  gateway.call.mockImplementationOnce(async (_, input) => {
    await wait;
    return handlers.submitWithdrawal(input as Input<"submitWithdrawal">);
  });
  await prove();
  await press("form.sending");
  await press("action.change");
  await step("withdraw.confirm");
  expect(inputs()).toHaveLength(1);
  visit("account");
  await release();
  visit("withdraw");
  await step("withdraw.order");
  expect(funds.orders).toHaveLength(1);
  await press("action.signOut");
  await screen.findByRole("heading", { level: 1, name: zh("page.signIn") });
  expect(kept()).not.toMatch(/tDeC|USDT/);
  expect(localStorage.getItem(key)).toBe(inputs()[0]?.clientWithdrawalId);
});

test("没有提交就离开页面，填写的内容不留", async () => {
  open({}, saved());
  await pick();
  await preview();
  visit("account");
  await screen.findByRole("heading", { level: 1, name: zh("page.account") });
  visit("withdraw");
  await step("withdraw.choose");
  expect(kept()).not.toContain("98.000000");
});

test("取费用的途中不能更换收款方式", async () => {
  const { gateway } = open({}, saved());
  await pick();
  await fill("withdraw.amountUsdt", "100");
  const { wait, release } = hold();
  gateway.call.mockImplementationOnce(async () => {
    await wait;
    throw lost;
  });
  await press("withdraw.preview");
  await press("withdraw.other");
  await step("withdraw.fill");
  await release();
  await alarm("withdraw.previewUnknown");
});

import { expect, type Page, test } from "@playwright/test";
import type { Input } from "../../packages/wallet/src/api";
import { address, code, fundPassword } from "../../packages/wallet/test/funds";
import { buttonTab } from "./buttonTab";
import { open, type Reader, readable, reader, start, stored } from "./walletPage";
import { Refusal, type WalletServer } from "./walletServer";

const target = { chain: { network: "TRC20", address } };
const bank = {
  bank: {
    rail: "USD_SWIFT",
    holderName: "Ada Lovelace",
    bankName: "Example Bank",
    accountNumber: "HK0012345678",
    swiftCode: "EXMPHKHH",
  },
};
async function pick(on: Reader, label = "Cold wallet") {
  await on.button(`${on.t("withdraw.pick")} ${label}`).click();
  await on.step("withdraw.fill");
}
async function preview(on: Reader, amount = "100") {
  await on.field("withdraw.amountUsdt").fill(amount);
  await on.press("withdraw.preview");
  await on.step("withdraw.confirm");
}
async function prove(on: Reader, otp = code) {
  await on.field("page.fundPassword").fill(fundPassword);
  await on.field("form.code").fill(otp);
  await on.press("withdraw.submit");
}
const refresh = async (on: Reader, page: Page) => {
  await on.press("withdraw.refresh");
  await page.waitForLoadState("networkidle");
};
/** Every number that the page has sent. The next one can be lost on the way or on the way back. */
function watch(server: WalletServer) {
  const seen: string[] = [];
  const submit = (input: unknown) =>
    server.bank.handlers.submitWithdrawal(input as Input<"submitWithdrawal">);
  const lose = (done: boolean) =>
    server.next.set("submitWithdrawal", (input) => {
      seen.push((input as Input<"submitWithdrawal">).clientWithdrawalId);
      if (done) submit(input);
      return "drop";
    });
  return { seen, lose };
}

for (const width of [375, 1440])
  for (const locale of ["zh-CN", "en-US"] as const) {
    test(`提现 · ${width} px · ${locale} · 选收款方式、看费用、确认，进度与资金去向`, async ({
      context,
      page,
    }) => {
      test.setTimeout(120000);
      const server = await start(context);
      const { funds } = server.bank;
      funds.keep("Payroll", bank);
      const on = await open(page, "withdraw", locale, width);
      await on.step("withdraw.choose");
      await expect(on.main.getByText("****5678")).toBeVisible();
      await on.inspect("wallet-withdraw-choose");
      await pick(on, "Payroll");
      await on.field("withdraw.amountUsd").fill("1,000");
      await on.press("withdraw.preview");
      await expect(on.field("withdraw.bearer")).toBeFocused();
      await on.see("withdraw.amountInvalid");
      await on.see("withdraw.available");
      await on.see("withdraw.availableHint");
      await expect(on.main.getByText("1,250.50 USD", { exact: true })).toBeVisible();
      await on.inspect("wallet-withdraw-fill");
      await on.field("withdraw.bearer").selectOption("OUR");
      await on.field("withdraw.amountUsd").fill("1000.01");
      await on.press("withdraw.preview");
      await on.alarm("form.aboveMaximum", { limit: "1,000.00 USD" });
      await on.inspect("wallet-withdraw-limit");
      await on.field("withdraw.amountUsd").fill("1000");
      await on.press("withdraw.preview");
      await on.step("withdraw.confirm");
      for (const text of ["1,000.00 USD", "2.00 USD", "998.00 USD"])
        await expect(on.main.getByText(text, { exact: true })).toBeVisible();
      await on.see("chargeBearer.OUR");
      expect(server.sent("submitWithdrawal")).toBe(0);
      await on.inspect("wallet-withdraw-confirm");
      await prove(on);
      await on.step("withdraw.order");
      await on.notice("notice.withdrawalSent");
      await on.see("withdraw.pending");
      await on.inspect("wallet-withdraw-order");

      funds.move("UNKNOWN_RECONCILING");
      await refresh(on, page);
      await on.see("detailStatus.UNKNOWN_RECONCILING");
      await on.see("withdraw.pending");
      funds.move("PARTIAL_REFUNDED", {
        settledAmount: "600.00",
        chargedFeeAmount: "1.20",
        refundedAmount: "398.80",
        returnedAmount: "50.00",
        failureReasonCode: "BANK_REJECTED",
      });
      await refresh(on, page);
      await on.see("withdraw.sum");
      for (const text of ["600.00 USD", "1.20 USD", "398.80 USD", "50.00 USD"])
        await expect(on.main.getByText(text, { exact: true })).toBeVisible();
      await on.see("failureReason.BANK_REJECTED");
      await on.see("withdraw.returnedHint");
      await expect(on.main.getByText("998.00 USD", { exact: true })).toHaveCount(0);
      await on.inspect("wallet-withdraw-result");
      expect(funds.orders).toHaveLength(1);
      const kept = await stored(page);
      for (const text of ["1000", "5678", "Payroll", fundPassword, code])
        expect(kept).not.toContain(text);
      expect(server.outside).toEqual([]);
    });
  }

test("提现 · 断线后刷新：先查原编号，不自动重发，再次提交沿用编号，只有一笔", async ({
  context,
  page,
}) => {
  const server = await start(context);
  const { funds } = server.bank;
  funds.keep("Cold wallet", target);
  const { seen, lose } = watch(server);
  const on = await open(page, "withdraw", "zh-CN", 375);
  await pick(on);
  await preview(on);
  lose(false);
  await prove(on);
  await on.alarm("withdraw.unknown");
  await on.see("withdraw.unclear");
  await on.inspect("wallet-withdraw-unknown");
  await page.reload();
  await on.step("withdraw.before");
  await on.alarm("withdraw.notFound");
  await on.inspect("wallet-withdraw-before");
  // Nothing is sent again on its own.
  await page.waitForTimeout(1500);
  expect(server.sent("submitWithdrawal")).toBe(1);
  await on.press("withdraw.resume");
  await pick(on);
  await preview(on);
  // This time it arrives, and only the answer is lost.
  lose(true);
  await prove(on);
  await on.step("withdraw.order");
  await on.notice("notice.withdrawalEarlier");
  await on.see("withdraw.earlier");
  await on.inspect("wallet-withdraw-earlier");
  expect(new Set(seen).size).toBe(1);
  expect(funds.orders.map((row) => row.clientWithdrawalId)).toEqual([seen[0]]);
  await page.reload();
  await on.step("withdraw.order");
  await on.press("withdraw.another");
  await on.step("withdraw.choose");
  expect(await stored(page)).not.toContain(`${seen[0]}`);
  expect(server.outside).toEqual([]);
});

test("提现 · 离线时不发送，动态码错误与费率变更都要重新输入并确认", async ({ context, page }) => {
  const server = await start(context);
  const { funds } = server.bank;
  funds.keep("Cold wallet", target);
  const on = await open(page, "withdraw");
  await pick(on);
  await preview(on);
  await context.setOffline(true);
  await prove(on);
  await on.alarm("form.offline");
  expect(server.sent("submitWithdrawal")).toBe(0);
  await context.setOffline(false);
  await prove(on, "000000");
  await on.alarm("problem.OTP_INVALID");
  await expect(on.field("page.fundPassword")).toHaveValue("");
  await expect(on.field("form.code")).toHaveValue("");
  funds.fee = { ...funds.fee, revision: "5", amount: "3" };
  await prove(on);
  await on.alarm("problem.FEE_CHANGED");
  await expect(on.main.getByText("3.000000 USDT", { exact: true })).toBeVisible();
  await expect(on.main.getByText("97.000000 USDT", { exact: true })).toBeVisible();
  expect(funds.orders).toHaveLength(0);
  await prove(on);
  await on.step("withdraw.order");
  expect(funds.orders).toMatchObject([{ feeAmount: "3.000000" }]);
  // The server takes another fee than it has shown. That is no way to a second withdrawal.
  await on.press("withdraw.another");
  await pick(on);
  await preview(on);
  server.next.set("submitWithdrawal", () => {
    funds.fee = { ...funds.fee, amount: "9" };
  });
  await prove(on);
  await on.step("withdraw.order");
  await on.notice("notice.withdrawalUnlike");
  await on.see("withdraw.unlike");
  await expect(on.main.getByRole("button")).toHaveText([on.t("withdraw.refresh")]);
  await on.inspect("wallet-withdraw-unlike");
  expect(funds.orders).toHaveLength(2);
  expect(server.outside).toEqual([]);
});

test("提现 · 新目标同时保存：另一标签页打开邮件链接后回到本页继续", async ({ context, page }) => {
  const server = await start(context);
  const { funds } = server.bank;
  const on = await open(page, "withdraw", "zh-CN", 375);
  await on.press("withdraw.new");
  await on.step("withdraw.fill");
  await on.field("recipients.rail").selectOption("TRC20");
  await on.field("recipients.address").fill(address);
  await on.field("withdraw.amountUsdt").fill("100");
  await on.field("withdraw.keep").selectOption("yes");
  await on.field("recipients.label").fill("Cold wallet");
  await on.inspect("wallet-withdraw-new");
  await on.press("withdraw.preview");
  await on.step("withdraw.confirm");
  await on.see("withdraw.mail");
  await expect(on.field("page.fundPassword")).toHaveCount(0);
  await on.press("recipients.send");
  await on.see("recipients.sent", { email: server.account.email });
  await on.inspect("wallet-withdraw-letter");
  const second = await context.newPage();
  await second.goto(server.link("recipients"));
  await reader(second, "zh-CN", 375).notice("notice.handedOver");
  await second.close();
  await prove(on);
  await on.step("withdraw.order");
  expect(funds.saved.map((row) => row.label)).toEqual(["Cold wallet"]);
  const kept = await stored(page);
  for (const text of [address, funds.token, "Cold wallet"]) expect(kept).not.toContain(text);
  expect(server.outside).toEqual([]);
});

test("提现 · 另一标签页提交后本页先查同一笔，退出后两页都清空，再登录仍能找回", async ({
  context,
  page,
}) => {
  const server = await start(context);
  const { funds } = server.bank;
  funds.keep("Cold wallet", target);
  const on = await open(page, "withdraw");
  await pick(on);
  const other = await context.newPage();
  const there = await open(other, "withdraw");
  await pick(there);
  await preview(there);
  await prove(there);
  await there.step("withdraw.order");
  await page.bringToFront();
  // The number gets here before the order gets to the server, so the first look may be too
  // early. The page looks again by itself after five seconds.
  await expect(
    on.main.getByRole("heading", { level: 2, name: on.t("withdraw.order") }),
  ).toBeVisible({ timeout: 12000 });
  await on.see("detailStatus.PENDING_REVIEW");
  expect(funds.orders).toHaveLength(1);
  await other.getByRole("button", { name: on.t("action.signOut") }).click();
  for (const each of [page, other]) {
    await expect(each.getByRole("heading", { level: 1, name: on.t("page.signIn") })).toBeVisible();
    expect(await readable(each)).not.toMatch(/tDeC|100\.000000/);
  }
  server.signIn();
  await page.reload();
  await page
    .getByRole("navigation")
    .getByRole("link", { name: on.t("page.withdraw") })
    .click();
  await on.step("withdraw.order");
  expect(server.sent("submitWithdrawal")).toBe(1);
});

test("提现 · 有款项待核对、冷静期与未设密码时说明原因，不留重试入口", async ({ context, page }) => {
  const server = await start(context);
  const { funds } = server.bank;
  funds.keep("Cold wallet", target);
  const on = await open(page, "withdraw", "zh-CN", 375);
  await pick(on);
  funds.due = true;
  await on.field("withdraw.amountUsdt").fill("100");
  await on.press("withdraw.preview");
  await on.alarm("problem.OUTSTANDING_DUE");
  await expect(on.main.getByRole("link", { name: on.t("withdraw.support") })).toBeVisible();
  await expect(on.main.getByRole("button")).toHaveCount(0);
  await on.inspect("wallet-withdraw-due");
  funds.due = false;
  funds.cooldown = new Date(Date.now() + 7200000).toISOString();
  await page.reload();
  await pick(on);
  await on.field("withdraw.amountUsdt").fill("100");
  await on.press("withdraw.preview");
  await expect(on.main.getByRole("alert")).toContainText("安全冷静期至");
  await expect(on.main.getByRole("button")).toHaveCount(0);
  await on.inspect("wallet-withdraw-cooldown");
  server.account.fund = undefined;
  await page.reload();
  await on.see("problem.FUND_PASSWORD_REQUIRED");
  await expect(on.button(on.t("withdraw.new"))).toHaveCount(0);
  expect(server.sent("submitWithdrawal")).toBe(0);
});

test("提现 · 不能提现时仍可查询此前未确认的一笔，编号冲突又查不到时只留查询与客服", async ({
  context,
  page,
}) => {
  const server = await start(context);
  const { funds } = server.bank;
  funds.keep("Cold wallet", target);
  const { lose } = watch(server);
  const on = await open(page, "withdraw", "zh-CN", 375);
  const left = () => on.main.getByRole("button").allTextContents();
  await pick(on);
  await preview(on);
  lose(false);
  await prove(on);
  await on.alarm("withdraw.unknown");
  funds.due = true;
  await prove(on);
  await on.alarm("problem.OUTSTANDING_DUE");
  await on.see("withdraw.unclear");
  await on.press("action.checkOrder");
  await on.see("withdraw.missed");
  await on.alarm("problem.OUTSTANDING_DUE");
  expect(await left()).toEqual([on.t("action.checkOrder")]);
  await on.inspect("wallet-withdraw-due-unclear");
  funds.due = false;
  await page.reload();
  await on.alarm("withdraw.notFound");
  await on.press("withdraw.resume");
  await pick(on);
  await preview(on);
  server.next.set("submitWithdrawal", () => {
    throw new Refusal("CONFLICT");
  });
  await prove(on);
  await on.alarm("withdraw.unknown");
  await expect(on.main.getByText(on.t("withdraw.stuck"), { exact: true })).toBeVisible();
  expect(await left()).toEqual([on.t("action.checkOrder")]);
  await expect(
    on.main.getByRole("heading", { level: 2, name: on.t("withdraw.confirm") }),
  ).toBeFocused();
  await on.inspect("wallet-withdraw-stuck");
  expect(funds.orders).toHaveLength(0);
  expect(server.outside).toEqual([]);
});

test("提现 · 进度十分钟后不再自动更新并说明，手动刷新后继续", async ({ context, page }) => {
  test.setTimeout(60000);
  const server = await start(context);
  server.bank.funds.keep("Cold wallet", target);
  await page.clock.install();
  const on = await open(page, "withdraw", "zh-CN", 375);
  await pick(on);
  await preview(on);
  await prove(on);
  await on.step("withdraw.order");
  await on.see("withdraw.pending");
  const paused = on.main.getByText(on.t("withdraw.paused"), { exact: true });
  // Every answer has to come in before the next wait begins.
  await expect(async () => {
    await page.clock.runFor(30000);
    await page.waitForLoadState("networkidle");
    await expect(paused).toBeVisible({ timeout: 100 });
  }).toPass({ timeout: 45000, intervals: [50] });
  const reads = server.sent("readWithdrawal");
  expect(reads).toBeGreaterThan(5);
  expect(reads).toBeLessThan(14);
  await on.inspect("wallet-withdraw-paused");
  await page.clock.runFor(300000);
  await page.waitForLoadState("networkidle");
  expect(server.sent("readWithdrawal")).toBe(reads);
  await on.press("withdraw.refresh");
  await on.see("withdraw.pending");
  expect(server.sent("readWithdrawal")).toBe(reads + 1);
});

test("提现 · 只用键盘完成两步确认与再办一笔，焦点不丢失", async ({
  browserName,
  context,
  page,
}) => {
  const tab = buttonTab(browserName);
  const server = await start(context);
  server.bank.funds.keep("Cold wallet", target);
  const on = await open(page, "withdraw");
  const focused = (key: Parameters<Reader["t"]>[0]) =>
    expect(on.main.getByRole("heading", { level: 2, name: on.t(key) })).toBeFocused();
  await on.button(`${on.t("withdraw.pick")} Cold wallet`).focus();
  await page.keyboard.press("Enter");
  await focused("withdraw.fill");
  await page.keyboard.press(tab);
  await expect(on.field("withdraw.amountUsdt")).toBeFocused();
  await page.keyboard.type("100");
  await page.keyboard.press("Enter");
  await focused("withdraw.confirm");
  await page.keyboard.press(tab);
  await page.keyboard.type(fundPassword);
  await page.keyboard.press(tab);
  await page.keyboard.type(code);
  await page.keyboard.press("Enter");
  await focused("withdraw.order");
  await page.keyboard.press(tab);
  await expect(on.button(on.t("withdraw.refresh"))).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(on.button(on.t("withdraw.refresh"))).toBeFocused();
  await page.keyboard.press(tab);
  await page.keyboard.press("Enter");
  await focused("withdraw.choose");
  expect(server.sent("submitWithdrawal")).toBe(1);
});

test("提现 · 两个标签页各填一笔同时确认，只受理一笔，后到的看到原单且没有再用动态码", async ({
  context,
  page,
}) => {
  const server = await start(context);
  const { funds } = server.bank;
  funds.keep("Cold wallet", target);
  const other = await context.newPage();
  const on = await open(page, "withdraw");
  const beside = await open(other, "withdraw");
  for (const [one, amount] of [
    [on, "100"],
    [beside, "60"],
  ] as const) {
    await pick(one);
    await preview(one, amount);
    await one.field("page.fundPassword").fill(fundPassword);
    await one.field("form.code").fill(code);
  }
  // Closer together than two hands could do it. This server would take the code twice, so
  // nothing but the shared number keeps the second one out.
  const buttons = await Promise.all(
    [on, beside].map((one) =>
      one.button(on.t("withdraw.submit")).evaluateHandle((node) => node as HTMLElement),
    ),
  );
  await Promise.all(buttons.map((button) => button.evaluate((node) => node.click())));
  for (const one of [on, beside]) await one.step("withdraw.order");
  expect(funds.orders).toHaveLength(1);
  expect(server.sent("submitWithdrawal")).toBe(1);
  const paid = `${funds.orders[0]?.requestedAmount} USDT`;
  for (const one of [on, beside])
    await expect(one.main.getByText(paid, { exact: true })).toBeVisible();
  // One of them says that this is not what was filled in there.
  const told = [page, other].map((one) => one.getByText(on.t("withdraw.earlier"), { exact: true }));
  const counts = await Promise.all(told.map((one) => one.count()));
  expect(counts.toSorted()).toEqual([0, 1]);
});

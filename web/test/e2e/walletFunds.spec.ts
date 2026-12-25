import { AxeBuilder } from "@axe-core/playwright";
import { type BrowserContext, expect, type Page, test } from "@playwright/test";
import {
  formatAmount,
  type Locale,
  type MessageKey,
  translate,
} from "../../packages/contracts/src/wallet";
import {
  address,
  chains,
  checksummed,
  code,
  fundPassword,
  wire,
} from "../../packages/wallet/test/funds";
import { buttonTab } from "./buttonTab";
import { origin, WalletServer } from "./walletServer";

function reader(page: Page, locale: Locale, width: number) {
  const t = (key: MessageKey, params = {}) => translate(locale, key, params);
  const main = page.getByRole("main");
  const button = (name: string) => main.getByRole("button", { name, exact: true });
  return {
    t,
    main,
    button,
    press: (key: MessageKey) => button(t(key)).click(),
    see: (key: MessageKey, params = {}) =>
      expect(main.getByText(t(key, params), { exact: true }).first()).toBeVisible(),
    notice: (key: MessageKey) =>
      expect(page.getByText(t(key), { exact: true }).first()).toBeVisible(),
    step: (key: MessageKey) =>
      expect(main.getByRole("heading", { level: 2, name: t(key), exact: true })).toBeVisible(),
    alarm: (key: MessageKey, params = {}) =>
      expect(main.getByRole("alert").first()).toHaveText(t(key, params)),
    field: (key: MessageKey) => main.getByLabel(t(key), { exact: true }),
    /** Fits the screen, is readable by assistive technology, and is on record. */
    async inspect(name: string) {
      const wide = () => document.documentElement.scrollWidth <= innerWidth;
      expect(await page.evaluate(wide)).toBe(true);
      const report = await new AxeBuilder({ page })
        .withTags(["wcag2a", "wcag2aa", "wcag21aa", "wcag22aa"])
        .analyze();
      expect(report.violations.map((v) => v.id)).toEqual([]);
      // A choice is pressed by its label. Firefox lays out in 1/60 px.
      const targets =
        "main button, main a, main select, main .kyc-choice, main .wallet-field > input";
      for (const height of await page
        .locator(targets)
        .evaluateAll((all) => all.map((node) => node.getBoundingClientRect().height)))
        expect(height).toBeGreaterThanOrEqual(44 - 1 / 60);
      await page.screenshot({
        path: `artifacts/browser/wallet-funds-${name}-${locale}-${width}.png`,
        fullPage: true,
      });
    },
  };
}
type Reader = ReturnType<typeof reader>;

async function start(context: BrowserContext) {
  const server = new WalletServer();
  server.account.fund = fundPassword;
  server.account.totp = true;
  await server.attach(context);
  server.signIn();
  return server;
}
async function open(page: Page, path: string, locale: Locale = "zh-CN", width = 1440) {
  await page.addInitScript((value) => localStorage.setItem("lpmm:locale:wallet", value), locale);
  await page.setViewportSize({ width, height: 812 });
  await page.goto(`${origin}/app#/${path}`);
  return reader(page, locale, width);
}
/** What a script, an extension or the next user of this browser could read. */
const readable = (page: Page) =>
  page.evaluate(() =>
    [
      document.documentElement.outerHTML,
      window.location.href,
      JSON.stringify({ ...localStorage, ...sessionStorage, state: window.history.state }),
    ].join(" "),
  );
const stored = (page: Page) =>
  page.evaluate(() => JSON.stringify({ ...localStorage, ...sessionStorage }));

async function ask(on: Reader, wallet = address) {
  await on.press("recipients.new");
  await on.field("recipients.rail").selectOption("TRC20");
  await on.field("recipients.label").fill("Cold wallet");
  await on.field("recipients.address").fill(wallet);
  await on.press("recipients.send");
  await on.step("sent.title");
}
async function prove(on: Reader, password = fundPassword) {
  await on.field("page.fundPassword").fill(password);
  await on.field("form.code").fill(code);
  await on.press("action.add");
}
const numbers = (server: WalletServer) =>
  server.bank.funds.saved.map((row) => row.clientBeneficiaryId);

for (const width of [375, 1440])
  for (const locale of ["zh-CN", "en-US"] as const) {
    test(`资金 · ${width} px · ${locale} · 总览、充值资料、添加与删除收款方式`, async ({
      context,
      page,
    }) => {
      test.setTimeout(120000);
      const server = await start(context);
      const on = await open(page, "assets", locale, width);
      await expect(on.main.getByText("1,670.62 USD")).toBeVisible();
      await on.see("assets.estimateNote");
      await expect(on.main.getByRole("region", { name: "USDT" })).toContainText("320.123456 USDT");
      await on.inspect("assets");

      const nav = page.getByRole("navigation");
      await nav.getByRole("link", { name: on.t("page.deposit"), exact: true }).click();
      await on.see("deposit.sandbox");
      for (const value of Object.values(wire))
        await expect(on.main.getByText(value, { exact: true })).toBeVisible();
      for (const chain of chains) await expect(on.main.getByText(chain.address)).toHaveCount(0);
      await on.inspect("deposit");
      await on.main.getByRole("radio", { name: on.t("rail.ERC20"), exact: true }).check();
      await expect(on.main.getByText(checksummed)).toBeVisible();
      await expect(on.main.getByText(`${formatAmount("10", "USDT")} USDT`)).toBeVisible();
      await on.inspect("deposit-chain");

      await nav.getByRole("link", { name: on.t("page.account"), exact: true }).click();
      await on.main
        .getByRole("link", { name: `${on.t("action.manage")} ${on.t("page.recipients")}` })
        .click();
      await on.see("recipients.empty");
      await on.inspect("recipients-empty");
      await on.press("recipients.new");
      await on.press("recipients.send");
      await expect(on.field("recipients.rail")).toBeFocused();
      await on.field("recipients.rail").selectOption("USD_SWIFT");
      await on.field("recipients.label").fill("example.com");
      await on.field("wire.holder").fill("Ada  Lovelace");
      await on.field("wire.bank").fill("Example Bank");
      await on.field("wire.account").fill("hk00 1234 5678");
      await on.field("wire.swift").fill("exmp hk hh");
      await on.press("recipients.send");
      await expect(on.field("recipients.label")).toBeFocused();
      await on.see("recipients.labelInvalid");
      await expect(on.field("wire.account")).toHaveValue("HK0012345678");
      await expect(on.field("wire.swift")).toHaveValue("EXMPHKHH");
      await on.inspect("recipients-form");
      await on.field("recipients.label").fill("Payroll");
      await on.press("recipients.send");
      await on.step("sent.title");
      await on.see("recipients.sent", { email: server.account.email });
      await on.inspect("recipients-letter");

      // The link opens another tab, which hands over to this one.
      const second = await context.newPage();
      await second.goto(server.link("recipients"));
      await reader(second, locale, width).notice("notice.handedOver");
      expect(await readable(second)).not.toContain(server.bank.funds.token);
      await second.close();
      await on.step("recipients.confirm");
      await expect(on.main.getByText("HK0012345678")).toBeVisible();
      await on.inspect("recipients-confirm");
      await prove(on);
      await on.notice("notice.recipientAdded");
      await expect(on.main.getByText("****5678")).toBeVisible();
      await on.inspect("recipients-list");
      const left = await readable(page);
      for (const value of ["HK0012345678", fundPassword, server.bank.funds.token])
        expect(left).not.toContain(value);

      const remove = on.t("action.delete");
      await on.button(`${remove} Payroll`).click();
      expect(server.sent("deleteBeneficiary")).toBe(0);
      await on.inspect("recipients-delete");
      await on.button(`${on.t("recipients.delete")} Payroll`).click();
      await on.notice("notice.recipientDeleted");
      await on.see("recipients.empty");
      expect(server.sent("deleteBeneficiary")).toBe(1);
      expect(server.sent("addBeneficiary")).toBe(1);
      expect(server.outside).toEqual([]);
    });
  }

test("资金 · 读取失败可重试，未开放的渠道逐项说明，不出现示例", async ({ context, page }) => {
  const server = await start(context);
  server.next.set("readAssets", () => "drop");
  const on = await open(page, "assets");
  await expect(on.main.getByRole("alert")).toBeVisible();
  expect(await on.main.textContent()).not.toMatch(/USD|\d/);
  await on.press("shell.retry");
  await expect(on.main.getByText("1,670.62 USD")).toBeVisible();
  const { items, asOf } = server.bank.funds.overview;
  server.bank.funds.overview = { items, asOf };
  await on.press("assets.refresh");
  await on.see("assets.none");
  await expect(on.main.getByText("1,670.62 USD")).toHaveCount(0);

  server.bank.funds.instructions = { chains: chains.slice(1, 2) };
  await page.goto(`${origin}/app#/deposit`);
  await on.see("shell.notOpen");
  await expect(on.main.getByRole("radio", { name: on.t("rail.TRC20"), exact: true })).toBeEnabled();
  for (const network of ["ERC20", "SOL"])
    await expect(on.main.getByRole("radio", { name: new RegExp(network, "i") })).toBeDisabled();
  server.bank.funds.instructions = { chains: [] };
  await page.reload();
  await expect(on.main.getByText(on.t("shell.notOpen"), { exact: true })).toHaveCount(2);
  await expect(on.main.getByRole("radio")).toHaveCount(0);
  expect(server.outside).toEqual([]);
});

test("资金 · 复制充值资料有结果反馈，不能复制时请客户手动复制", async ({ context, page }) => {
  await start(context);
  await page.addInitScript(() => {
    const copied: string[] = [];
    Object.defineProperty(navigator, "clipboard", {
      value: {
        writeText: async (text: string) => {
          if (copied.length) throw new Error("denied");
          copied.push(text);
          document.title = text;
        },
      },
    });
  });
  const on = await open(page, "deposit", "zh-CN", 375);
  const account = on.button("复制 账号");
  await account.click();
  await on.see("copy.done");
  await expect(page).toHaveTitle(wire.accountNumber);
  await on.button("复制 附言").click();
  await on.see("copy.failed");
  await expect(on.main.getByText(wire.reference, { exact: true })).toBeVisible();
});

test("资金 · 原页面已关闭：在新标签页重新填写，与邮件不一致时须重新发信", async ({
  context,
  page,
}) => {
  const server = await start(context);
  await ask(await open(page, "recipients"));
  await page.close();
  const second = await context.newPage();
  const on = await open(second, `recipients?token=${server.bank.funds.token}`);
  await on.see("recipients.again");
  await expect(second).toHaveURL(`${origin}/app#/recipients`);
  await on.field("recipients.rail").selectOption("TRC20");
  await on.field("recipients.label").fill("Cold wallet");
  await on.field("recipients.address").fill(chains[2]?.address ?? "");
  await prove(on);
  await on.alarm("problem.TOKEN_INVALID");
  await on.see("recipients.tokenHint");
  expect(numbers(server)).toEqual([]);
  await on.press("action.change");
  await on.field("recipients.address").fill(address);
  await on.press("recipients.send");
  await on.step("sent.title");
  await second.goto(server.link("recipients"));
  await on.step("recipients.confirm");
  await prove(on);
  await on.notice("notice.recipientAdded");
  expect(numbers(server)).toHaveLength(1);
  expect(await stored(second)).not.toContain(address);
  expect(server.outside).toEqual([]);
});

test("资金 · 提交时断线：先查原编号，查不到须客户再次提交，始终只有一条", async ({
  context,
  page,
}) => {
  const server = await start(context);
  const on = await open(page, "recipients");
  await ask(on);
  await page.goto(server.link("recipients"));
  await on.step("recipients.confirm");
  await prove(on, "wrong password");
  await on.alarm("problem.FUND_PASSWORD_INVALID");
  await expect(on.field("page.fundPassword")).toHaveValue("");
  await expect(on.field("form.code")).toHaveValue("");
  const seen: string[] = [];
  const keep = (input: unknown) =>
    seen.push((input as { clientBeneficiaryId: string }).clientBeneficiaryId);
  server.next.set("addBeneficiary", (input) => {
    keep(input);
    return "drop";
  });
  await prove(on);
  await on.alarm("recipients.unknown");
  expect(server.sent("lookupBeneficiary")).toBe(1);
  // Nothing is sent again on its own.
  await page.waitForTimeout(1500);
  expect(server.sent("addBeneficiary")).toBe(2);
  // This time it arrives, and only the answer is lost.
  server.next.set("addBeneficiary", (input) => {
    keep(input);
    server.bank.handlers.addBeneficiary(
      input as Parameters<typeof server.bank.handlers.addBeneficiary>[0],
    );
    return "drop";
  });
  await prove(on);
  await on.notice("notice.recipientFound");
  await expect(on.main.getByText("Cold wallet")).toBeVisible();
  expect(new Set(seen).size).toBe(1);
  expect(numbers(server)).toEqual([seen[0]]);
  // The same target again is refused, and nothing is added.
  await ask(on);
  await page.goto(server.link("recipients"));
  await on.step("recipients.confirm");
  await prove(on);
  await on.alarm("problem.BENEFICIARY_EXISTS");
  expect(numbers(server)).toHaveLength(1);
  expect(server.outside).toEqual([]);
});

test("资金 · 另一标签页退出后，填写中的目标当场清除，链接也不再可用", async ({ context, page }) => {
  const server = await start(context);
  const on = await open(page, "recipients", "zh-CN", 375);
  await ask(on);
  expect(await readable(page)).toContain(address);
  expect(await stored(page)).not.toContain(address);
  const other = await context.newPage();
  await other.goto(`${origin}/app#/account`);
  await other.getByRole("button", { name: on.t("action.signOut") }).click();
  await expect(page.getByRole("heading", { level: 1, name: on.t("page.signIn") })).toBeVisible();
  expect(await readable(page)).not.toContain(address);
  await other.goto(server.link("recipients"));
  await expect(other.getByRole("heading", { level: 1, name: on.t("page.signIn") })).toBeVisible();
  expect(await readable(other)).not.toContain(server.bank.funds.token);
  expect(await readable(page)).not.toContain(server.bank.funds.token);
});

test("资金 · 只用键盘选择网络、添加与删除收款方式，焦点不丢失", async ({
  browserName,
  context,
  page,
}) => {
  const tab = buttonTab(browserName);
  const server = await start(context);
  const on = await open(page, "deposit");
  await on.main.getByRole("radio", { name: on.t("rail.TRC20"), exact: true }).focus();
  await page.keyboard.press("Space");
  await expect(on.main.getByText(address)).toBeVisible();
  await page.goto(`${origin}/app#/recipients`);
  await on.button(on.t("recipients.new")).focus();
  await page.keyboard.press("Enter");
  await expect(on.main.getByRole("heading", { name: on.t("recipients.new") })).toBeFocused();
  await on.field("recipients.rail").focus();
  await page.keyboard.press("T");
  // Some engines open the list and others choose at once.
  await on.field("recipients.rail").selectOption("TRC20");
  await page.keyboard.press(tab);
  await expect(on.field("recipients.label")).toBeFocused();
  await page.keyboard.type("Cold wallet");
  await page.keyboard.press(tab);
  await page.keyboard.type(address);
  await page.keyboard.press("Enter");
  await expect(on.main.getByRole("heading", { name: on.t("sent.title") })).toBeFocused();
  await page.goto(server.link("recipients"));
  await on.step("recipients.confirm");
  await on.field("page.fundPassword").focus();
  await page.keyboard.type(fundPassword);
  await page.keyboard.press(tab);
  await page.keyboard.type(code);
  await page.keyboard.press("Enter");
  await expect(on.main.getByRole("heading", { name: on.t("recipients.saved") })).toBeFocused();
  await on.button("删除 Cold wallet").press("Enter");
  await expect(on.button("确认删除 Cold wallet")).toBeFocused();
  await page.keyboard.press(tab);
  await page.keyboard.press("Enter");
  await expect(on.button("删除 Cold wallet")).toBeFocused();
  await page.keyboard.press("Enter");
  await page.keyboard.press("Enter");
  await expect(on.main.getByRole("heading", { name: on.t("recipients.saved") })).toBeFocused();
  await on.see("recipients.empty");
});

test("资金 · 未设资金密码与身份验证器时给出去处，开户未完成时没有入口", async ({
  context,
  page,
}) => {
  const server = await start(context);
  server.account.fund = undefined;
  server.account.totp = false;
  const on = await open(page, "recipients", "zh-CN", 375);
  await on.see("problem.FUND_PASSWORD_REQUIRED");
  await on.see("problem.TOTP_REQUIRED");
  await expect(on.button(on.t("recipients.new"))).toHaveCount(0);
  await on.inspect("recipients-needs");
  server.kyc.status = "PENDING_INTERNAL";
  await page.goto(`${origin}/app#/account`);
  await page.reload();
  await on.see("account.needActive");
  await expect(on.main.getByRole("link", { name: /收款方式/ })).toHaveCount(0);
  await page.goto(`${origin}/app#/recipients`);
  await expect(
    page.getByRole("heading", { level: 1, name: on.t("page.onboarding") }),
  ).toBeVisible();
});

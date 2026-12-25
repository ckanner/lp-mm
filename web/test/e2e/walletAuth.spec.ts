import { AxeBuilder } from "@axe-core/playwright";
import {
  type BrowserContext,
  expect,
  type Locator,
  type Page,
  type Route,
  test,
} from "@playwright/test";
import { type Locale, type MessageKey, translate } from "../../packages/contracts/src/wallet";
import { buttonTab } from "./buttonTab";
import { customer, origin, password, Refusal, totp, WalletServer } from "./walletServer";

const fund = "fund password";

/** The steps of one customer in one language. */
function reader(page: Page, locale: Locale, width: number) {
  const t = (key: MessageKey, params = {}) => translate(locale, key, params);
  const field = (key: MessageKey) => page.getByLabel(t(key), { exact: true });
  const button = (key: MessageKey) => page.getByRole("button", { name: t(key), exact: true });
  return {
    t,
    field,
    button,
    title: (key: MessageKey) =>
      expect(page.getByRole("heading", { level: 1, name: t(key), exact: true })).toBeVisible(),
    see: (key: MessageKey, params = {}) =>
      expect(page.getByText(t(key, params), { exact: true })).toBeVisible(),
    alarm: (key: MessageKey) => expect(page.getByRole("alert")).toHaveText(t(key)),
    async fill(values: Partial<Record<MessageKey, string>>) {
      for (const [key, value] of Object.entries(values)) await field(key as MessageKey).fill(value);
    },
    press: (key: MessageKey) => button(key).click(),
    /** Fits the screen, is readable by assistive technology, and is on record. */
    async inspect(name: string) {
      expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(
        true,
      );
      const report = await new AxeBuilder({ page })
        .withTags(["wcag2a", "wcag2aa", "wcag21aa", "wcag22aa"])
        .analyze();
      expect(report.violations.map((v) => v.id)).toEqual([]);
      // Firefox lays out in 1/60 px and reports the difference of two rounded edges, such as 43.99997.
      for (const target of await page.locator("main button, main a, main input").all())
        expect((await target.boundingBox())?.height).toBeGreaterThanOrEqual(44 - 1 / 60);
      await page.screenshot({
        path: `artifacts/browser/wallet-auth-${name}-${locale}-${width}.png`,
        fullPage: true,
      });
    },
  };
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
async function open(context: BrowserContext, page: Page, locale: Locale, width: number) {
  await page.addInitScript((value) => localStorage.setItem("lpmm:locale:wallet", value), locale);
  await page.setViewportSize({ width, height: 812 });
  const server = new WalletServer();
  await server.attach(context);
  const logs: string[] = [];
  page.on("console", (message) => logs.push(message.text()));
  page.on("pageerror", (error) => logs.push(error.message));
  return { server, logs, ...reader(page, locale, width) };
}

for (const width of [375, 1280])
  for (const locale of ["zh-CN", "en-US"] as const) {
    test(`钱包认证 · ${width} px · ${locale} · 注册、验证、登录、找回到重新登录`, async ({
      context,
      page,
    }) => {
      test.setTimeout(90000);
      const { server, logs, ...on } = await open(context, page, locale, width);
      await page.goto(`${origin}/app#/register`);
      await on.title("page.register");
      await on.press("action.register");
      await expect(on.field("form.email")).toBeFocused();
      await on.inspect("register-invalid");
      await on.fill({
        "form.email": customer,
        "form.password": password,
        "form.repeatPassword": password,
      });
      await on.press("action.register");
      await on.see("sent.register", { email: customer });
      await on.inspect("register-sent");
      expect(await readable(page)).not.toContain(password);

      // The letter opens while nobody is signed in. Its token stays usable.
      const verify = server.letters.get("verify-email") as string;
      await page.goto(server.link("verify-email"));
      await on.title("page.signIn");
      await on.see("link.signIn");
      expect(await readable(page)).not.toContain(verify);
      await on.inspect("sign-in-letter");
      await on.fill({ "form.email": customer, "form.password": "wrong password" });
      await on.press("action.signIn");
      await on.alarm("problem.INVALID_CREDENTIALS");
      await on.fill({ "form.password": password });
      await on.press("action.signIn");
      await on.title("page.verifyEmail");
      await on.inspect("verify-letter");
      expect(server.sent("verifyEmail")).toBe(0);
      await on.press("page.verifyEmail");
      await on.title("page.assets");
      await on.see("notice.emailVerified");
      expect(server.sent("verifyEmail")).toBe(1);

      await on.press("action.signOut");
      await on.title("page.signIn");
      await page.goto(`${origin}/app#/forgot-password`);
      // The page changes just after the address. Until then the sign-in form has the same field.
      await on.title("page.forgotPassword");
      await on.fill({ "form.email": customer });
      await on.press("forgot.send");
      await on.see("sent.forgot", { email: customer });
      await expect(on.button("action.resend")).toHaveAttribute("aria-disabled", "true");
      await on.button("action.resend").focus();
      await page.keyboard.press("Enter");
      expect(server.sent("forgotPassword")).toBe(1);
      await on.inspect("forgot-sent");
      const link = server.link("reset-password");
      await page.goto(link);
      await on.title("page.resetPassword");
      await expect(page).toHaveURL(`${origin}/app#/reset-password`);
      await on.inspect("reset");
      const changed = "another horse";
      await on.fill({ "form.newPassword": changed, "form.repeatNewPassword": changed });
      await on.press("action.resetPassword");
      await on.title("page.signIn");
      await on.see("notice.passwordReset");
      await on.inspect("sign-in-after-reset");

      // The same letter works once.
      await page.goto(link);
      await on.fill({ "form.newPassword": changed, "form.repeatNewPassword": changed });
      await on.press("action.resetPassword");
      await on.alarm("problem.TOKEN_INVALID");
      await on.inspect("reset-spent");
      await on.press("action.back");
      await on.see("link.missing");

      await page.goto(`${origin}/app#/sign-in`);
      await on.fill({ "form.email": customer, "form.password": changed });
      await on.press("action.signIn");
      await on.title("page.assets");
      expect(server.outside).toEqual([]);
      // A browser reports refused requests itself. Nothing secret may be in there.
      for (const secret of [password, changed, verify, link.split("token=")[1] as string])
        expect(logs.join(" ")).not.toContain(secret);
    });

    test(`钱包安全设置 · ${width} px · ${locale} · 资金密码、动态码、邮箱、密码与恢复`, async ({
      context,
      page,
    }) => {
      test.setTimeout(120000);
      const { server, ...on } = await open(context, page, locale, width);
      server.signIn();
      await page.goto(`${origin}/app#/account`);
      await on.title("page.account");
      await on.inspect("account");
      const enter = (action: MessageKey, label: MessageKey) =>
        page.getByRole("link", { name: `${on.t(action)} ${on.t(label)}`, exact: true }).click();

      await enter("action.set", "page.fundPassword");
      await on.title("page.fundPassword");
      await on.inspect("fund-password");
      await on.fill({
        "form.loginPassword": password,
        "form.newFundPassword": fund,
        "form.repeatFundPassword": fund,
      });
      await on.press("security.saveFund");
      await on.title("page.account");
      await on.see("notice.fundPassword");
      await expect(page).toHaveURL(`${origin}/app#/account`);

      // The new session of the last change also carries the next one.
      await enter("action.bind", "page.authenticator");
      await on.fill({ "form.loginPassword": password });
      await on.press("totp.begin");
      await expect(page.getByRole("img", { name: on.t("totp.qr") })).toBeVisible();
      await expect(page.getByText(totp.secret, { exact: true })).toBeVisible();
      await on.inspect("authenticator");
      await on.fill({ "form.code": "000000" });
      await on.press("action.bind");
      await on.alarm("problem.OTP_INVALID");
      await expect(on.field("form.code")).toHaveValue("");
      await on.fill({ "form.code": "123 456" });
      await on.press("action.bind");
      await on.title("page.account");
      await on.see("notice.authenticator");
      expect(await readable(page)).not.toContain(totp.secret);
      await on.inspect("account-secured");

      await enter("action.change", "account.email");
      await on.fill({
        "form.newEmail": "new@example.test",
        "form.loginPassword": password,
        "form.code": "123456",
      });
      await on.press("email.start");
      await on.see("email.pending", { email: "new@example.test" });
      await on.inspect("email-pending");
      await page.goto(server.link("change-email"));
      await on.press("email.confirm");
      await on.see("email.confirmed");
      await page.goto(server.link("change-email"));
      await on.press("email.confirm");
      await on.title("page.signIn");
      await on.see("notice.emailChanged");

      await on.fill({ "form.email": "new@example.test", "form.password": password });
      await on.press("action.signIn");
      await on.alarm("problem.OTP_REQUIRED");
      await expect(on.field("form.code")).toBeFocused();
      await on.inspect("sign-in-code");
      await on.fill({ "form.code": "123456" });
      await on.press("action.signIn");
      await on.title("page.assets");

      await page.goto(`${origin}/app#/recovery`);
      await on.press("recovery.send");
      await on.see("recovery.sent", { email: "new@example.test" });
      await page.goto(server.link("recovery"));
      await on.fill({
        "form.loginPassword": password,
        "form.newFundPassword": "third password",
        "form.repeatFundPassword": "third password",
      });
      await on.inspect("recovery");
      await on.press("recovery.submit");
      await on.see("recoveryStatus.PENDING_REVIEW");
      await on.inspect("recovery-pending");

      await page.goto(`${origin}/app#/change-password`);
      await on.fill({
        "form.loginPassword": password,
        "form.newPassword": "another horse",
        "form.repeatNewPassword": "another horse",
        "form.code": "123456",
      });
      await on.press("page.changePassword");
      await on.title("page.signIn");
      await on.see("notice.passwordChanged");

      await on.fill({ "form.email": "new@example.test", "form.password": "another horse" });
      await on.press("action.signIn");
      await on.press("signIn.lost");
      await on.title("page.recovery");
      await on.see("recovery.totpClosed");
      await on.inspect("recovery-session");
      expect(server.outside).toEqual([]);
    });
  }

test("钱包认证 · 锁定倒计时按服务端时间，本机时钟快一天也不提前放行", async ({ context, page }) => {
  await page.clock.install({ time: Date.now() + 86400000 });
  const { server, ...on } = await open(context, page, "zh-CN", 375);
  await page.goto(`${origin}/app#/sign-in`);
  await on.fill({ "form.email": customer, "form.password": password });
  server.next.set("signIn", () => {
    throw new Refusal("ACCOUNT_LOCKED", 900);
  });
  await on.press("action.signIn");
  await expect(page.getByRole("alert")).toHaveText(
    /^尝试次数过多，账户已锁定至 \d{4}年\d+月\d+日 \d\d:\d\d /,
  );
  await on.see("signIn.lockedHint");
  await expect(page.getByRole("timer")).toHaveText(/1[45]:\d\d 后可重试/);
  await expect(on.button("action.signIn")).toHaveAttribute("aria-disabled", "true");
  await on.inspect("sign-in-locked");
  await on.field("form.password").press("Enter");
  expect(server.sent("signIn")).toBe(1);
  await page.clock.fastForward(901000);
  await on.see("form.waitOver");
  await on.press("action.signIn");
  await on.title("page.assets");
  expect(server.sent("signIn")).toBe(2);
});

test("钱包认证 · 断线后结果未知只核对，离线不发送，退出后其他标签页即时清空", async ({
  context,
  page,
}) => {
  const { server, ...on } = await open(context, page, "zh-CN", 375);
  await page.goto(`${origin}/app#/sign-in`);
  await on.fill({ "form.email": customer, "form.password": password });
  // Another tab has done something. However slow the answer, nothing moves or gets lost.
  const heading = page.getByRole("heading", { level: 1, name: on.t("page.signIn"), exact: true });
  const checking = page.getByText(on.t("shell.checking"), { exact: true });
  const topOf = async (target: Locator) => (await target.boundingBox())?.y ?? Number.NaN;
  for (const width of [1440, 375]) {
    await page.setViewportSize({ width, height: 812 });
    const asked: Route[] = [];
    await page.route("**/wallet/v1/session", (route) => {
      asked.push(route);
    });
    await on.field("form.password").focus();
    const before = await topOf(on.field("form.email"));
    await page.evaluate(() => new BroadcastChannel("lpmm:session:wallet").postMessage("changed"));
    await expect(checking).toBeVisible();
    expect(await topOf(on.field("form.email"))).toBe(before);
    const box = await checking.boundingBox();
    expect((box?.y ?? Number.NaN) + (box?.height ?? 0)).toBeLessThanOrEqual(await topOf(heading));
    await on.inspect(`sign-in-checking-${width}`);
    await expect.poll(() => asked.length).toBe(1);
    await asked[0]?.abort("connectionreset");
    await on.alarm("problem.UNAVAILABLE");
    await expect(on.field("form.password")).toBeFocused();
    expect(await topOf(page.getByRole("alert"))).toBeLessThan(await topOf(on.field("form.email")));
    await on.inspect(`sign-in-check-failed-${width}`);
    await on.press("shell.retry");
    await expect(checking).toBeVisible();
    await expect.poll(() => asked.length).toBe(2);
    await asked[1]?.fallback();
    await expect(checking).toHaveCount(0);
    await expect(heading).toBeFocused();
    expect(await topOf(on.field("form.email"))).toBe(before);
    await expect(on.field("form.email")).toHaveValue(customer);
    await expect(on.field("form.password")).toHaveValue(password);
    await page.unroute("**/wallet/v1/session");
  }
  await context.setOffline(true);
  await on.see("shell.offline");
  await on.press("action.signIn");
  await on.alarm("form.offline");
  await on.inspect("sign-in-offline");
  expect(server.sent("signIn")).toBe(0);
  await context.setOffline(false);
  await expect(page.getByText(on.t("shell.offline"))).toHaveCount(0);
  // The server signs the customer in, but the answer is lost on the way.
  server.next.set("signIn", () => {
    server.signIn();
    return "drop";
  });
  await on.press("action.signIn");
  await on.alarm("form.unknown");
  await on.inspect("sign-in-unknown");
  await on.press("form.check");
  await on.title("page.assets");
  expect(server.sent("signIn")).toBe(1);

  const other = await context.newPage();
  await other.goto(`${origin}/app#/account`);
  await expect(other.getByText(customer)).toBeVisible();
  await on.press("action.signOut");
  await on.title("page.signIn");
  await expect(other.getByText(customer)).toHaveCount(0);
  await expect(other.getByRole("heading", { level: 1, name: on.t("page.signIn") })).toBeVisible();
});

test("钱包认证 · 只用键盘登录并设置资金密码", async ({ context, page, browserName }) => {
  const tab = buttonTab(browserName);
  const { server, ...on } = await open(context, page, "zh-CN", 375);
  await page.goto(`${origin}/app#/sign-in`);
  await on.title("page.signIn");
  await on.field("form.email").focus();
  await page.keyboard.type(customer);
  await page.keyboard.press(tab);
  await page.keyboard.type(password);
  await page.keyboard.press("Enter");
  await on.title("page.assets");
  await page.goto(`${origin}/app#/fund-password`);
  await on.field("form.loginPassword").focus();
  for (const text of [password, fund, fund]) {
    await page.keyboard.type(text);
    await page.keyboard.press(tab);
  }
  await expect(on.button("form.show")).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(on.field("form.newFundPassword")).toHaveAttribute("type", "text");
  await page.keyboard.press(tab);
  await expect(on.button("security.saveFund")).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(page.getByRole("heading", { level: 1, name: on.t("page.account") })).toBeFocused();
  expect(server.sent("setFundPassword")).toBe(1);
});

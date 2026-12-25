import { type MessageKey, translate } from "@lpmm/contracts/wallet";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, expect, test, vi } from "vitest";
import type { Output } from "../../src/api";
import { minuteOf } from "../../src/Form";
import { formatTime } from "../../src/format";
import { type Session, WalletFailure } from "../../src/session";
import { WalletApp } from "../../src/WalletApp";
import { account, gatewayOf, linksOf, token } from "../sample";

const zh = (key: MessageKey, params = {}) => translate("zh-CN", key, params);
let hidden = false;
let connected = true;
beforeEach(() => {
  hidden = false;
  connected = true;
  localStorage.clear();
  vi.spyOn(navigator, "language", "get").mockReturnValue("zh-CN");
  vi.spyOn(navigator, "onLine", "get").mockImplementation(() => connected);
  vi.spyOn(document, "hidden", "get").mockImplementation(() => hidden);
});

const own: Session = { ...account, locale: "zh-CN", totpEnabled: false, fundPasswordSet: false };
const both = { totpEnabled: true, fundPasswordSet: true };
const secret = "correct horse";
const soon = (seconds: number) => new Date(Date.now() + seconds * 1000).toISOString();
const mail = async () => ({ resendAt: soon(60) });
const no = (code: ConstructorParameters<typeof WalletFailure>[0], at?: string) => () =>
  Promise.reject(new WalletFailure(code, at));
const lost = () => Promise.reject(new TypeError("offline"));

function open(
  path: string,
  session: Session | null,
  answers: Parameters<typeof gatewayOf>[1] = {},
) {
  window.history.replaceState(null, "", `/app#${path}`);
  const gateway = gatewayOf(session, answers);
  const links = linksOf();
  render(<WalletApp gateway={gateway} links={links} />);
  return { gateway, links };
}
/** What was sent. The landing page also reads the assets, which other tests look at. */
const sentBy = ({ call }: ReturnType<typeof gatewayOf>) =>
  call.mock.calls.filter(([name]) => name !== "readAssets");
const title = (key: MessageKey) => screen.findByRole("heading", { level: 1, name: zh(key) });
const field = (key: MessageKey) => screen.getByLabelText<HTMLInputElement>(zh(key));
const type = (key: MessageKey, text: string) => userEvent.type(field(key), text);
const button = (key: MessageKey) => screen.getByRole("button", { name: zh(key) });
const press = (key: MessageKey) => userEvent.click(button(key));
const see = (key: MessageKey, params = {}) => screen.findByText(zh(key, params));
const alarm = async (key: MessageKey) =>
  waitFor(() => expect(screen.getByRole("alert")).toHaveTextContent(zh(key)));
const look = (next: boolean) =>
  act(async () => {
    hidden = next;
    document.dispatchEvent(new Event("visibilitychange"));
  });
/** Everything a script, a log or an extension could read from this page. */
const visible = () =>
  [
    document.documentElement.outerHTML,
    window.location.href,
    JSON.stringify({ ...localStorage, ...sessionStorage }),
  ].join(" ");

test("登录：先在本页指出缺项并聚焦，再提交一次，进入首页", async () => {
  const { gateway } = open("/sign-in", null, { signIn: async () => own });
  await title("page.signIn");
  await press("action.signIn");
  expect(field("form.email")).toHaveFocus();
  expect(field("form.email")).toBeInvalid();
  expect(field("form.email")).toHaveAccessibleDescription(zh("form.required"));
  expect(gateway.call).not.toHaveBeenCalled();
  await type("form.email", ` ${own.email}`);
  expect(field("form.email")).toBeValid();
  await type("form.password", secret);
  expect(visible()).not.toContain(secret);
  await userEvent.keyboard("{Enter}");
  await title("page.assets");
  expect(sentBy(gateway)).toEqual([["signIn", { email: own.email, password: secret }]]);
});

test("登录：密码管理器直接填入的值同样有效，显示与隐藏密码", async () => {
  const { gateway } = open("/sign-in", null, { signIn: no("INVALID_CREDENTIALS") });
  await title("page.signIn");
  field("form.email").value = own.email;
  field("form.password").value = secret;
  expect(field("form.password").type).toBe("password");
  await press("form.show");
  expect(field("form.password").type).toBe("text");
  await press("form.hide");
  expect(field("form.password").type).toBe("password");
  await press("action.signIn");
  await alarm("problem.INVALID_CREDENTIALS");
  expect(field("form.password").value).toBe(secret);
  expect(gateway.call).toHaveBeenCalledOnce();
});

test("登录：需要动态码时补一栏并聚焦，用过即清空，丢失时进入账户恢复", async () => {
  const signIn = vi
    .fn()
    .mockImplementationOnce(no("OTP_REQUIRED"))
    .mockImplementationOnce(no("OTP_INVALID"))
    .mockResolvedValueOnce({ ...own, scope: "RECOVERY" });
  const { gateway } = open("/sign-in", null, { signIn, readRecovery: no("NOT_FOUND") });
  await title("page.signIn");
  expect(screen.queryByLabelText(zh("form.code"))).toBeNull();
  await type("form.email", own.email);
  await type("form.password", secret);
  await press("action.signIn");
  await alarm("problem.OTP_REQUIRED");
  expect(field("form.code")).toHaveFocus();
  await type("form.code", "123 456");
  await press("action.signIn");
  await alarm("problem.OTP_INVALID");
  expect(field("form.code").value).toBe("");
  await press("signIn.lost");
  await title("page.recovery");
  expect(await see("recovery.totpClosed")).toBeVisible();
  const input = { email: own.email, password: secret };
  expect(gateway.call.mock.calls.slice(0, 3).map(([, sent]) => sent)).toEqual([
    input,
    { ...input, otp: "123456" },
    { ...input, recovery: true },
  ]);
});

test("登录：锁定期间按服务端时间倒计时，不可提交，到点说明可以重试", async () => {
  const { gateway } = open("/sign-in", null, {
    signIn: () => no("ACCOUNT_LOCKED", new Date(gateway.now() + 2000).toISOString())(),
  });
  // This device is an hour slow. Only the server's clock counts.
  gateway.now.mockImplementation(() => Date.now() + 3600000);
  await title("page.signIn");
  await type("form.email", own.email);
  await type("form.password", secret);
  await press("action.signIn");
  const alert = await screen.findByRole("alert");
  expect(alert.textContent).toMatch(/^尝试次数过多，账户已锁定至 \d{4}年\d+月\d+日 \d\d:\d\d \S+$/);
  expect(screen.getByText(zh("signIn.lockedHint"))).toBeVisible();
  expect(screen.getByRole("timer")).toHaveTextContent(zh("form.wait", { time: "0:02" }));
  expect(button("action.signIn")).toHaveAttribute("aria-disabled", "true");
  await press("action.signIn");
  expect(gateway.call).toHaveBeenCalledOnce();
  await waitFor(() => expect(screen.getByText(zh("form.waitOver"))).toBeVisible(), {
    timeout: 4000,
  });
  await press("action.signIn");
  expect(gateway.call).toHaveBeenCalledTimes(2);
});

test("登录：结果未知只提供核对，离线时不发送", async () => {
  const { gateway } = open("/sign-in", null, { signIn: lost });
  await title("page.signIn");
  await type("form.email", own.email);
  await type("form.password", secret);
  connected = false;
  act(() => {
    window.dispatchEvent(new Event("offline"));
  });
  expect(screen.getByText(zh("shell.offline"))).toBeVisible();
  await press("action.signIn");
  await alarm("form.offline");
  expect(gateway.call).not.toHaveBeenCalled();
  connected = true;
  act(() => {
    window.dispatchEvent(new Event("online"));
  });
  expect(screen.queryByText(zh("shell.offline"))).toBeNull();
  await press("action.signIn");
  await alarm("form.unknown");
  // Still nobody: the button is gone, so the focus goes to the heading.
  await press("form.check");
  await waitFor(() => expect(screen.queryByText(zh("shell.checking"))).toBeNull());
  expect(await title("page.signIn")).toHaveFocus();
  await press("action.signIn");
  await alarm("form.unknown");
  gateway.read.mockResolvedValueOnce(own);
  await press("form.check");
  await title("page.assets");
  // One request for each press.
  expect(sentBy(gateway)).toHaveLength(2);
});

test("注册：不透露是否已注册，成功后清掉密码，未知时先看邮箱", async () => {
  const register = vi.fn().mockImplementationOnce(lost).mockImplementationOnce(mail);
  const { gateway } = open("/register", null, { register });
  await title("page.register");
  await type("form.email", own.email);
  await type("form.password", "1234567");
  await type("form.repeatPassword", "other");
  await press("action.register");
  expect(field("form.password")).toHaveAccessibleDescription(
    `${zh("form.passwordHint")} ${zh("form.passwordWeak")}`,
  );
  expect(field("form.password")).toHaveFocus();
  expect(field("form.repeatPassword")).toBeInvalid();
  await userEvent.clear(field("form.password"));
  await type("form.password", secret);
  await userEvent.clear(field("form.repeatPassword"));
  await type("form.repeatPassword", secret);
  await press("action.register");
  await alarm("sent.unknown");
  expect(screen.queryByRole("button", { name: zh("form.check") })).toBeNull();
  await press("action.register");
  expect(await screen.findByRole("heading", { level: 2 })).toHaveFocus();
  expect(screen.getByText(zh("sent.register", { email: own.email }))).toBeVisible();
  expect(gateway.call.mock.lastCall?.[1]).toEqual({
    email: own.email,
    password: secret,
    locale: "zh-CN",
  });
  expect(visible()).not.toContain(secret);
});

test("提交途中按钮写明进行中，重复按只发送一次", async () => {
  let reply = (_: Session) => {};
  const signIn = () =>
    new Promise<Session>((resolve) => {
      reply = resolve;
    });
  const { gateway } = open("/sign-in", null, { signIn });
  await title("page.signIn");
  await type("form.email", own.email);
  await type("form.password", secret);
  await press("action.signIn");
  await press("form.sending");
  await userEvent.type(field("form.email"), "{Enter}");
  expect(gateway.call).toHaveBeenCalledOnce();
  await act(async () => reply(own));
  await title("page.assets");
});

test("忘记密码：等到服务端允许的时刻才能重新发送", async () => {
  const forgotPassword = vi
    .fn()
    .mockImplementationOnce(async () => ({ resendAt: soon(2) }))
    .mockImplementationOnce(mail);
  const { gateway } = open("/forgot-password", null, { forgotPassword });
  await title("page.forgotPassword");
  await type("form.email", own.email);
  await press("forgot.send");
  await see("sent.forgot", { email: own.email });
  expect(screen.queryByText(zh("forgot.recentHint"))).toBeNull();
  expect(button("action.resend")).toHaveAttribute("aria-disabled", "true");
  await press("action.resend");
  expect(gateway.call).toHaveBeenCalledOnce();
  await screen.findByText(zh("form.waitOver"), {}, { timeout: 4000 });
  await press("action.resend");
  await see("sent.again");
  expect(gateway.call.mock.lastCall).toEqual(["forgotPassword", { email: own.email }]);
  expect(button("action.resend")).toHaveAttribute("aria-disabled", "true");
});

test("重置密码：链接只在内存，完成后回到登录页，再点邮件外的入口须重新打开链接", async () => {
  const resetPassword = vi
    .fn()
    .mockImplementationOnce(lost)
    .mockImplementationOnce(async () => ({}));
  const { gateway, links } = open(`/reset-password?token=${token}`, null, { resetPassword });
  await title("page.resetPassword");
  expect(window.location.hash).toBe("#/reset-password");
  await type("form.newPassword", secret);
  await type("form.repeatNewPassword", secret);
  expect(visible()).not.toContain(token);
  expect(gateway.call).not.toHaveBeenCalled();
  await press("action.resetPassword");
  await alarm("reset.unknown");
  await press("action.resetPassword");
  await title("page.signIn");
  expect(await see("notice.passwordReset")).toBeVisible();
  expect(gateway.call.mock.lastCall?.[1]).toEqual({ token, newPassword: secret });
  expect(links.read()).toBeUndefined();
  act(() => {
    window.location.hash = "#/reset-password";
  });
  await title("page.resetPassword");
  expect(screen.getByText(zh("link.missing"))).toBeVisible();
  expect(screen.queryByText(zh("notice.passwordReset"))).toBeNull();
});

test("重置密码：链接失效时不再给表单，可以重新申请", async () => {
  const { links } = open(`/reset-password?token=${token}`, null, {
    resetPassword: no("TOKEN_INVALID"),
  });
  await title("page.resetPassword");
  await type("form.newPassword", secret);
  await type("form.repeatNewPassword", secret);
  await press("action.resetPassword");
  await alarm("problem.TOKEN_INVALID");
  expect(screen.queryByLabelText(zh("form.newPassword"))).toBeNull();
  await press("action.back");
  expect(links.read()).toBeUndefined();
  expect(
    within(screen.getByRole("main")).getByRole("link", { name: zh("page.forgotPassword") }),
  ).toHaveAttribute("href", "#/forgot-password");
});

test("验证链接：未登录先引导登录，登录后仍须确认，完成后按最新会话进入首页", async () => {
  const unverified = { ...own, emailVerified: false };
  const { gateway, links } = open(`/verify-email?token=${token}`, null, {
    signIn: async () => unverified,
    verifyEmail: async () => ({}),
  });
  await title("page.signIn");
  expect(screen.getByText(zh("link.signIn"))).toBeVisible();
  await type("form.email", own.email);
  await type("form.password", secret);
  await press("action.signIn");
  await title("page.verifyEmail");
  expect(gateway.call).toHaveBeenCalledOnce();
  gateway.read.mockResolvedValue(own);
  await press("page.verifyEmail");
  await title("page.assets");
  expect(await see("notice.emailVerified")).toBeVisible();
  expect(sentBy(gateway).at(-1)).toEqual(["verifyEmail", { token }, unverified]);
  expect(links.read()).toBeUndefined();
});

test("验证链接属于另一账户：不当作退出，保留令牌，换账户后继续", async () => {
  const other = { ...own, uid: "U0002", csrf: "C".repeat(43), emailVerified: false };
  const verifyEmail = vi.fn().mockImplementationOnce(no("UNAUTHENTICATED"));
  const { gateway, links } = open(`/verify-email?token=${token}`, own, {
    signIn: async () => other,
    verifyEmail,
  });
  await title("page.verifyEmail");
  await press("page.verifyEmail");
  await alarm("link.other");
  expect(gateway.read).toHaveBeenCalledTimes(2);
  expect(screen.getByRole("button", { name: zh("action.signOut") })).toBeVisible();
  expect(screen.queryByRole("button", { name: zh("page.verifyEmail") })).toBeNull();
  await press("link.switch");
  await title("page.signIn");
  expect(links.read()?.token).toBe(token);
  await type("form.email", "other@example.test");
  await type("form.password", secret);
  await press("action.signIn");
  await title("page.verifyEmail");
  expect(button("page.verifyEmail")).toBeVisible();
});

test("验证链接遇到已失效的会话时引导登录，暂不处理则回到首页", async () => {
  const { gateway } = open(`/verify-email?token=${token}`, own, {
    signIn: async () => own,
    verifyEmail: no("UNAUTHENTICATED"),
  });
  await title("page.verifyEmail");
  gateway.read.mockResolvedValueOnce(null);
  await press("page.verifyEmail");
  await title("page.signIn");
  expect(screen.getByText(zh("link.signIn"))).toBeVisible();
  await type("form.email", own.email);
  await type("form.password", secret);
  await press("action.signIn");
  await title("page.verifyEmail");
  await press("link.later");
  await title("page.assets");
});

test("未验证邮箱：可重新发送，已在别处验证时核对登录状态", async () => {
  const sendVerification = vi.fn().mockImplementationOnce(mail);
  const { gateway } = open("/verify-email", { ...own, emailVerified: false }, { sendVerification });
  await title("page.verifyEmail");
  expect(screen.getByText(zh("page.verifyEmail.hint", { email: own.email }))).toBeVisible();
  sendVerification.mockReset();
  sendVerification.mockImplementationOnce(no("CONFLICT")).mockImplementationOnce(mail);
  await press("action.resend");
  await alarm("problem.CONFLICT");
  await press("shell.checkSession");
  await title("page.verifyEmail");
  expect(screen.queryByRole("alert")).toBeNull();
  await press("action.resend");
  await see("verify.sent", { email: own.email });
  expect(gateway.call).toHaveBeenCalledTimes(2);
});

test("个人中心列出安全设置，未验证邮箱时不给出资金密码与动态码入口", async () => {
  const names = () =>
    screen
      .getAllByRole("link")
      .map((link) => link.getAttribute("aria-label"))
      .filter(Boolean);
  open("/account", { ...own, ...both });
  await title("page.account");
  expect(names()).toEqual([
    "修改 邮箱",
    "修改 登录密码",
    "修改 资金密码",
    "更换 身份验证器",
    "管理 收款方式",
  ]);
  expect(screen.getByText(zh("account.bound"))).toBeVisible();
  expect(screen.getByText(zh("account.recipients"))).toBeVisible();
});

test("个人中心：开户审核通过前不能管理收款方式", async () => {
  open("/account", { ...own, kycStatus: "PENDING_INTERNAL" });
  await title("page.account");
  expect(screen.getByText(zh("account.needActive"))).toBeVisible();
  expect(screen.queryByRole("link", { name: /收款方式/ })).toBeNull();
});

test("个人中心：未设置与未验证的状态", async () => {
  const { gateway } = open("/account", { ...own, emailVerified: false });
  await title("page.account");
  expect(screen.getByRole("link", { name: "立即验证 邮箱" })).toBeVisible();
  expect(screen.getAllByText(zh("account.needEmail"))).toHaveLength(3);
  expect(screen.queryByRole("link", { name: /资金密码|身份验证器/ })).toBeNull();
  gateway.read.mockResolvedValue(own);
  await look(true);
  await look(false);
  expect(await screen.findByRole("link", { name: "设置 资金密码" })).toBeVisible();
  expect(screen.getByRole("link", { name: "绑定 身份验证器" })).toBeVisible();
});

test("修改登录密码：错误说成登录密码，成功后转到登录页并说明", async () => {
  const changePassword = vi
    .fn()
    .mockImplementationOnce(no("INVALID_CREDENTIALS"))
    .mockImplementationOnce(async () => ({}));
  const { gateway } = open("/change-password", { ...own, ...both }, { changePassword });
  await title("page.changePassword");
  await type("form.loginPassword", "old password");
  await type("form.newPassword", secret);
  await type("form.repeatNewPassword", secret);
  await type("form.code", "123456");
  await press("page.changePassword");
  await alarm("security.passwordWrong");
  await type("form.code", "654321");
  await press("page.changePassword");
  await title("page.signIn");
  expect(await see("notice.passwordChanged")).toBeVisible();
  expect(screen.queryByRole("alert")).toBeNull();
  expect(gateway.call.mock.lastCall?.[1]).toEqual({
    currentPassword: "old password",
    newPassword: secret,
    otp: "654321",
  });
});

test("已在别处绑定动态码时，按服务端要求补一栏", async () => {
  const { gateway } = open("/change-password", own, { changePassword: no("OTP_REQUIRED") });
  await title("page.changePassword");
  expect(screen.queryByLabelText(zh("form.code"))).toBeNull();
  await type("form.loginPassword", "old password");
  await type("form.newPassword", secret);
  await type("form.repeatNewPassword", secret);
  await press("page.changePassword");
  await alarm("problem.OTP_REQUIRED");
  expect(field("form.code")).toHaveFocus();
  await press("page.changePassword");
  expect(field("form.code")).toBeInvalid();
  expect(gateway.call).toHaveBeenCalledOnce();
});

test("设置资金密码：首次不问当前密码，换发的会话立即生效", async () => {
  const renewed = { ...own, fundPasswordSet: true, csrf: "B".repeat(43), identityRevision: "4" };
  const { gateway } = open("/fund-password", own, { setFundPassword: async () => renewed });
  await title("page.fundPassword");
  expect(screen.queryByLabelText(zh("form.currentFundPassword"))).toBeNull();
  expect(screen.queryByText(zh("security.forgotFund"))).toBeNull();
  await type("form.loginPassword", "old password");
  await type("form.newFundPassword", secret);
  await type("form.repeatFundPassword", secret);
  await press("security.saveFund");
  await title("page.account");
  expect(await see("notice.fundPassword")).toBeVisible();
  expect(screen.getByRole("link", { name: "修改 资金密码" })).toBeVisible();
  expect(gateway.call.mock.calls).toEqual([
    ["setFundPassword", { loginPassword: "old password", newFundPassword: secret }, own],
  ]);
  expect(gateway.read).toHaveBeenCalledOnce();
});

test("修改资金密码须填当前密码，并可进入恢复", async () => {
  const { gateway } = open(
    "/fund-password",
    { ...own, ...both },
    {
      setFundPassword: no("FUND_PASSWORD_INVALID"),
    },
  );
  await title("page.fundPassword");
  expect(screen.getByRole("link", { name: zh("security.forgotFund") })).toHaveAttribute(
    "href",
    "#/recovery",
  );
  await type("form.loginPassword", "old password");
  await type("form.currentFundPassword", "old fund");
  await type("form.newFundPassword", secret);
  await type("form.repeatFundPassword", secret);
  await type("form.code", "123456");
  await press("security.saveFund");
  await alarm("problem.FUND_PASSWORD_INVALID");
  expect(gateway.call.mock.lastCall?.[1]).toEqual({
    loginPassword: "old password",
    currentFundPassword: "old fund",
    newFundPassword: secret,
    otp: "123456",
  });
});

const enrollment = (seconds: number): Output<"enrollTotp"> => ({
  enrollmentId: "E1",
  secret: "JBSWY3DPEHPK3PXP",
  otpauthUri: "otpauth://totp/Octoport:customer?secret=JBSWY3DPEHPK3PXP",
  expiresAt: soon(seconds),
});

test("绑定动态码：二维码在本页画出，切去验证器再回来不丢，完成后回到个人中心", async () => {
  const renewed = { ...own, totpEnabled: true, csrf: "B".repeat(43), identityRevision: "4" };
  const { gateway } = open("/authenticator", own, {
    enrollTotp: async () => enrollment(600),
    confirmTotp: async () => renewed,
  });
  await title("page.authenticator");
  await type("form.loginPassword", secret);
  await press("totp.begin");
  await screen.findByRole("img", { name: zh("totp.qr") });
  expect(screen.getByText("JBSWY3DPEHPK3PXP")).toBeVisible();
  expect(screen.getByRole("timer")).toHaveTextContent(/\d+:\d\d/);
  await type("form.code", "123");
  await look(true);
  for (const value of ["JBSWY3DPEHPK3PXP", own.email]) expect(visible()).not.toContain(value);
  expect(screen.queryByRole("img")).toBeNull();
  await look(false);
  await screen.findByRole("img", { name: zh("totp.qr") });
  expect(field("form.code").value).toBe("123");
  expect(field("form.code")).toHaveFocus();
  await type("form.code", "456");
  await press("action.bind");
  await title("page.account");
  expect(await see("notice.authenticator")).toBeVisible();
  expect(gateway.call.mock.calls.map(([, input]) => input)).toEqual([
    { loginPassword: secret },
    { enrollmentId: "E1", otp: "123456" },
  ]);
  expect(visible()).not.toContain("JBSWY3DPEHPK3PXP");
});

test("更换动态码：须填原动态码，到期后只能重新开始", async () => {
  const { gateway } = open(
    "/authenticator",
    { ...own, ...both },
    {
      enrollTotp: async () => enrollment(1),
    },
  );
  await title("page.authenticator");
  expect(screen.getByText(zh("totp.replace"))).toBeVisible();
  await type("form.loginPassword", secret);
  await type("form.code", "123456");
  await press("totp.begin");
  expect(await screen.findByText(zh("totp.over"), {}, { timeout: 4000 })).toBeVisible();
  expect(screen.queryByRole("img")).toBeNull();
  await press("totp.restart");
  expect(field("form.loginPassword").value).toBe("");
  expect(gateway.call.mock.lastCall?.[1]).toEqual({ loginPassword: secret, currentOtp: "123456" });
});

const change = (part: Partial<Output<"changeEmail">> = {}): Output<"changeEmail"> => ({
  changeId: "C1",
  newEmail: "new@example.test",
  oldRequired: true,
  oldConfirmed: false,
  newConfirmed: false,
  status: "PENDING",
  expiresAt: soon(1800),
  resendAt: soon(-1),
  ...part,
});

test("更换邮箱：发起后显示两侧进度，可取消并重新发起", async () => {
  const { gateway } = open("/change-email", own, {
    readEmailChange: no("NOT_FOUND"),
    changeEmail: async () => change({ oldConfirmed: true }),
    cancelEmailChange: async () => change({ status: "CANCELLED", resendAt: soon(60) }),
  });
  await title("page.changeEmail");
  await waitFor(() => field("form.newEmail"));
  await type("form.newEmail", own.email.toUpperCase());
  await type("form.loginPassword", secret);
  await press("email.start");
  expect(field("form.newEmail")).toHaveAccessibleDescription(zh("form.sameEmail"));
  await userEvent.clear(field("form.newEmail"));
  await type("form.newEmail", "new@example.test");
  await press("email.start");
  await see("email.pending", { email: "new@example.test" });
  const sides = [...document.querySelectorAll(".facts div")].map((row) => row.textContent);
  expect(sides).toEqual([
    zh("email.oldSide") + zh("email.confirmed"),
    zh("email.newSide") + zh("email.waiting"),
  ]);
  expect(gateway.call.mock.lastCall?.[1]).toEqual({
    newEmail: "new@example.test",
    password: secret,
  });
  await press("email.cancel");
  const status = zh("emailChangeStatus.CANCELLED");
  await see("email.last", { email: "new@example.test", status });
  expect(field("form.loginPassword").value).toBe("");
  expect(button("email.start")).toHaveAttribute("aria-disabled", "true");
});

test("更换邮箱：读取失败可重试，原邮箱未验证时不要求它确认", async () => {
  const readEmailChange = vi
    .fn()
    .mockImplementationOnce(lost)
    .mockImplementationOnce(async () => change({ oldRequired: false }));
  const { gateway } = open("/change-email", { ...own, ...both }, { readEmailChange });
  await alarm("problem.UNAVAILABLE");
  await press("shell.retry");
  await see("email.notNeeded");
  readEmailChange.mockImplementationOnce(no("UNAUTHENTICATED"));
  gateway.read.mockResolvedValueOnce(own).mockResolvedValueOnce(null);
  await look(true);
  await look(false);
  // The session ended between the two reads.
  await title("page.signIn");
  expect(screen.getByRole("alert")).toHaveTextContent(zh("problem.UNAUTHENTICATED"));
});

test("换邮箱链接：一侧确认后看进度，两侧确认后转到登录页", async () => {
  const confirmEmailChange = vi
    .fn()
    .mockImplementationOnce(async () => change({ oldConfirmed: true }))
    .mockImplementationOnce(async () =>
      change({ oldConfirmed: true, newConfirmed: true, status: "COMPLETED" }),
    );
  const { links } = open(`/change-email?token=${token}`, own, {
    confirmEmailChange,
    readEmailChange: async () => change({ oldConfirmed: true }),
  });
  await title("page.changeEmail");
  await press("email.confirm");
  await see("email.pending", { email: "new@example.test" });
  expect(links.read()).toBeUndefined();
  act(() => {
    window.history.replaceState(null, "", `#/change-email?token=${"U".repeat(43)}`);
    window.dispatchEvent(new Event("hashchange"));
  });
  await press("email.confirm");
  await title("page.signIn");
  expect(await see("notice.emailChanged")).toBeVisible();
});

test("读取途中离开页面，迟到的答复不生效", async () => {
  const replies: ((value: Output<"readRecovery">) => void)[] = [];
  const failures: ((error: Error) => void)[] = [];
  const readRecovery = () =>
    new Promise<Output<"readRecovery">>((resolve, reject) => {
      replies.push(resolve);
      failures.push(reject);
    });
  const { gateway } = open("/recovery", { ...own, ...both }, { readRecovery });
  await title("page.recovery");
  expect(screen.getByRole("status")).toHaveTextContent(zh("form.loading"));
  await look(true);
  await act(async () => failures[0]?.(new WalletFailure("UNAUTHENTICATED")));
  await look(false);
  await title("page.recovery");
  await look(true);
  const request = { recoveryId: "R1", kind: "LOST_TOTP", submittedAt: soon(-60) };
  await act(async () => replies[1]?.({ ...request, status: "PENDING_REVIEW" }));
  expect(screen.queryByText(zh("recovery.request"))).toBeNull();
  await look(false);
  await act(async () => replies[2]?.({ ...request, status: "REJECTED", decidedAt: soon(-1) }));
  expect(await see("recoveryStatus.REJECTED")).toBeVisible();
  expect(screen.getByText(zh("recovery.decidedAt"))).toBeVisible();
  expect(gateway.read).toHaveBeenCalledTimes(3);
});

test("忘记资金密码：先确认邮箱，再提交，审核中不能重复申请", async () => {
  const request = {
    recoveryId: "R1",
    kind: "LOST_FUND_PASSWORD",
    status: "PENDING_REVIEW",
    submittedAt: soon(0),
  };
  const session = { ...own, fundPasswordSet: true };
  let submitted = false;
  const { gateway, links } = open("/recovery", session, {
    readRecovery: () => (submitted ? request : no("NOT_FOUND")()),
    sendRecoveryMail: mail,
    startRecovery: async () => {
      submitted = true;
      return request;
    },
  });
  await see("recovery.fundHint");
  expect(screen.queryByText(zh("recovery.totpClosed"))).toBeNull();
  await press("recovery.send");
  await see("recovery.sent", { email: own.email });
  act(() => {
    window.history.replaceState(null, "", `#/recovery?token=${token}`);
    window.dispatchEvent(new Event("hashchange"));
  });
  await waitFor(() => field("form.newFundPassword"));
  await type("form.loginPassword", "old password");
  await type("form.newFundPassword", secret);
  await type("form.repeatFundPassword", secret);
  await press("recovery.submit");
  expect(gateway.call.mock.calls.find(([name]) => name === "startRecovery")).toEqual([
    "startRecovery",
    {
      kind: "LOST_FUND_PASSWORD",
      loginPassword: "old password",
      mailToken: token,
      newFundPassword: secret,
    },
    session,
  ]);
  await waitFor(() => expect(links.read()).toBeUndefined());
  expect(await see("recoveryStatus.PENDING_REVIEW")).toBeVisible();
  expect(screen.queryByRole("button", { name: zh("recovery.send") })).toBeNull();
});

test("读到的内容不抢走别处的焦点", async () => {
  let reply = (_: Output<"changeEmail">) => {};
  const readEmailChange = () =>
    new Promise<Output<"changeEmail">>((resolve) => {
      reply = resolve;
    });
  open("/change-email", own, { readEmailChange });
  await title("page.changeEmail");
  const skip = button("shell.skip");
  skip.focus();
  await act(async () => reply(change()));
  await see("email.pending", { email: "new@example.test" });
  expect(skip).toHaveFocus();
});

test("没有资金密码时说明不需要恢复", async () => {
  open("/recovery", own, { readRecovery: no("NOT_FOUND") });
  expect(await see("recovery.noFund")).toBeVisible();
});

test("动态码锁定一整天：写明到哪天几点，不建议改密码，恢复入口照常可用", async () => {
  const until = Date.parse("2098-01-02T03:04:05.000Z");
  const signIn = vi
    .fn()
    .mockImplementationOnce(no("OTP_REQUIRED"))
    .mockImplementationOnce(no("ACCOUNT_LOCKED", new Date(until).toISOString()))
    .mockResolvedValueOnce({ ...own, scope: "RECOVERY" });
  const { gateway } = open("/sign-in", null, { signIn, readRecovery: no("NOT_FOUND") });
  gateway.now.mockImplementation(() => until - 86400000);
  await title("page.signIn");
  await type("form.email", own.email);
  await type("form.password", secret);
  await press("action.signIn");
  await alarm("problem.OTP_REQUIRED");
  await type("form.code", "123456");
  await press("action.signIn");
  // Rounded up to the minute, so that nobody comes back too early.
  const time = formatTime("2098-01-02T03:05:00.000Z", "zh-CN");
  await waitFor(() =>
    expect(screen.getByRole("alert")).toHaveTextContent(zh("form.locked", { time })),
  );
  expect(screen.getByRole("timer")).toHaveTextContent(zh("form.wait", { time: "24:00:00" }));
  expect(screen.queryByText(zh("signIn.lockedHint"))).toBeNull();
  await press("signIn.lost");
  await title("page.recovery");
});

test("找回邮件达到每日上限时写明具体时间，没有时间的拒绝沿用原文", async () => {
  const retryAt = "2099-01-02T03:04:00.000Z";
  const forgotPassword = vi
    .fn()
    .mockImplementationOnce(no("RATE_LIMITED"))
    .mockImplementationOnce(no("ACCOUNT_LOCKED"))
    .mockImplementationOnce(no("RATE_LIMITED", retryAt));
  open("/forgot-password", null, { forgotPassword });
  await title("page.forgotPassword");
  await type("form.email", own.email);
  await press("forgot.send");
  await alarm("problem.RATE_LIMITED");
  expect(screen.getByText(zh("forgot.recentHint"))).toBeVisible();
  // Nothing to get around: the main button is not held back.
  expect(screen.queryByText(zh("forgot.networkRetry"))).toBeNull();
  await press("forgot.send");
  await alarm("problem.ACCOUNT_LOCKED");
  expect(screen.queryByText(zh("forgot.recentHint"))).toBeNull();
  await press("forgot.send");
  const time = formatTime(retryAt, "zh-CN");
  await waitFor(() =>
    expect(screen.getByRole("alert")).toHaveTextContent(zh("form.limited", { time })),
  );
  expect(button("forgot.send")).toHaveAttribute("aria-disabled", "true");
});

test("找回邮件的间隔很长时写明具体时间，并提示先看邮箱或换个网络", async () => {
  const resendAt = "2099-01-02T03:04:05.000Z";
  const forgotPassword = vi
    .fn()
    .mockImplementationOnce(async () => ({ resendAt }))
    .mockImplementationOnce(no("RATE_LIMITED"));
  const { gateway } = open("/forgot-password", null, { forgotPassword });
  gateway.now.mockImplementation(() => Date.parse(resendAt) - 900000);
  await title("page.forgotPassword");
  await type("form.email", own.email);
  await press("forgot.send");
  await see("sent.next", { time: formatTime("2099-01-02T03:05:00.000Z", "zh-CN") });
  expect(screen.getByText(zh("forgot.recentHint"))).toBeVisible();
  expect(screen.getByRole("timer")).toHaveTextContent(zh("form.wait", { time: "15:00" }));
  // A letter has just left. No way around that pause.
  expect(screen.queryByText(zh("forgot.networkRetry"))).toBeNull();
});

test("找回被限流时可说明已换网络立即重试，一次点击只发一次，成功后入口消失", async () => {
  const retryAt = soon(1800);
  let refuse = (_: Error) => {};
  const forgotPassword = vi
    .fn()
    .mockImplementationOnce(no("RATE_LIMITED", retryAt))
    .mockImplementationOnce(
      () =>
        new Promise((_, reject) => {
          refuse = reject;
        }),
    )
    .mockImplementationOnce(mail);
  const { gateway } = open("/forgot-password", null, { forgotPassword });
  await title("page.forgotPassword");
  await type("form.email", own.email);
  expect(screen.queryByText(zh("forgot.networkRetry"))).toBeNull();
  await press("forgot.send");
  expect(await see("forgot.networkHint")).toBeVisible();
  expect(button("forgot.send")).toHaveAttribute("aria-disabled", "true");
  await press("forgot.send");
  expect(gateway.call).toHaveBeenCalledOnce();
  await userEvent.dblClick(button("forgot.networkRetry"));
  expect(gateway.call).toHaveBeenCalledTimes(2);
  expect(button("forgot.networkRetry")).toHaveAttribute("aria-disabled", "true");
  await act(async () => refuse(new WalletFailure("RATE_LIMITED", retryAt)));
  expect(button("forgot.networkRetry")).toHaveFocus();
  // Refused again, it takes a rest.
  expect(button("forgot.networkRetry")).toHaveAttribute("aria-disabled", "true");
  expect(screen.queryByText(zh("forgot.networkHint"))).toBeNull();
  expect(screen.getByText(/^0:(30|29|28) 后可重试$/)).toBeVisible();
  await press("forgot.networkRetry");
  expect(gateway.call).toHaveBeenCalledTimes(2);
  const later = Date.now() + 31000;
  vi.spyOn(Date, "now").mockImplementation(() => later);
  expect(await see("forgot.networkHint")).toBeVisible();
  await press("forgot.networkRetry");
  await see("sent.forgot", { email: own.email });
  expect(gateway.call).toHaveBeenCalledTimes(3);
  expect(gateway.call.mock.lastCall?.[1]).toEqual({ email: own.email });
  expect(screen.queryByText(zh("forgot.networkRetry"))).toBeNull();
  expect(button("action.resend")).toHaveAttribute("aria-disabled", "true");
  expect(screen.getByRole("heading", { level: 2 })).toHaveFocus();
});

test("剩余等待不超过 2 分钟时没有换网络重试的入口", async () => {
  open("/forgot-password", null, { forgotPassword: no("RATE_LIMITED", soon(119)) });
  await title("page.forgotPassword");
  await type("form.email", own.email);
  await press("forgot.send");
  await screen.findByRole("alert");
  expect(button("forgot.send")).toHaveAttribute("aria-disabled", "true");
  expect(screen.queryByText(zh("forgot.networkRetry"))).toBeNull();
  expect(screen.getByText(zh("forgot.recentHint"))).toBeVisible();
});

test("离线时点换网络重试：不发送，保留限流提示与等待，并说明没有提交", async () => {
  const retryAt = soon(1800);
  const forgotPassword = vi
    .fn()
    .mockImplementationOnce(no("RATE_LIMITED", retryAt))
    .mockImplementationOnce(mail);
  const { gateway } = open("/forgot-password", null, { forgotPassword });
  await title("page.forgotPassword");
  await type("form.email", own.email);
  await press("forgot.send");
  await see("forgot.networkHint");
  connected = false;
  await press("forgot.networkRetry");
  const time = formatTime(minuteOf(Date.parse(retryAt)), "zh-CN");
  expect(screen.getAllByRole("alert").map((alert) => alert.textContent)).toEqual([
    zh("form.limited", { time }),
    zh("form.offline"),
  ]);
  expect(gateway.call).toHaveBeenCalledOnce();
  expect(button("forgot.send")).toHaveAttribute("aria-disabled", "true");
  connected = true;
  await press("forgot.networkRetry");
  await see("sent.forgot", { email: own.email });
});

test("重新发送被限流时同样可以换网络重试，成功后焦点落在结果上", async () => {
  const forgotPassword = vi
    .fn()
    .mockImplementationOnce(async () => ({ resendAt: soon(-1) }))
    .mockImplementationOnce(no("RATE_LIMITED", soon(1800)))
    .mockImplementationOnce(mail);
  open("/forgot-password", null, { forgotPassword });
  await title("page.forgotPassword");
  await type("form.email", own.email);
  await press("forgot.send");
  await see("sent.forgot", { email: own.email });
  await press("action.resend");
  await press("forgot.networkRetry");
  expect(await see("sent.again")).toHaveFocus();
  expect(screen.queryByText(zh("forgot.networkRetry"))).toBeNull();
  expect(button("action.resend")).toHaveAttribute("aria-disabled", "true");
});

test("重新发送找回邮件被限流时提示先看邮箱", async () => {
  const forgotPassword = vi
    .fn()
    .mockImplementationOnce(async () => ({ resendAt: soon(-1) }))
    .mockImplementationOnce(no("RATE_LIMITED"));
  open("/forgot-password", null, { forgotPassword });
  await title("page.forgotPassword");
  await type("form.email", own.email);
  await press("forgot.send");
  await see("sent.forgot", { email: own.email });
  await press("action.resend");
  await alarm("problem.RATE_LIMITED");
  expect(screen.getByText(zh("forgot.recentHint"))).toBeVisible();
});

test("重发验证邮件被限流时不提找回邮件，也没有绕过等待的入口", async () => {
  // Long enough for the way around, had this page one.
  const sendVerification = no("RATE_LIMITED", soon(1800));
  open("/verify-email", { ...own, emailVerified: false }, { sendVerification });
  await title("page.verifyEmail");
  await press("action.resend");
  await screen.findByRole("alert");
  expect(button("action.resend")).toHaveAttribute("aria-disabled", "true");
  expect(screen.queryByText(zh("forgot.networkRetry"))).toBeNull();
  expect(screen.queryByText(zh("forgot.recentHint"))).toBeNull();
});

test("登录：换了邮箱后，上一个邮箱的动态码要求与锁定不再适用", async () => {
  const signIn = vi
    .fn()
    .mockImplementationOnce(no("OTP_REQUIRED"))
    .mockImplementationOnce(no("ACCOUNT_LOCKED", soon(86400)))
    .mockImplementationOnce(no("OTP_REQUIRED"));
  const { gateway } = open("/sign-in", null, { signIn });
  await title("page.signIn");
  await type("form.email", own.email);
  await type("form.password", secret);
  await press("action.signIn");
  await alarm("problem.OTP_REQUIRED");
  await type("form.code", "123");
  await type("form.email", "x");
  expect(screen.queryByLabelText(zh("form.code"))).toBeNull();
  expect(screen.queryByRole("alert")).toBeNull();
  await press("action.signIn");
  await screen.findByRole("timer");
  // Another password does not change whose account is locked.
  await type("form.password", "x");
  expect(button("action.signIn")).toHaveAttribute("aria-disabled", "true");
  await type("form.email", "y");
  expect(button("action.signIn")).toHaveAttribute("aria-disabled", "false");
  await press("action.signIn");
  await alarm("problem.OTP_REQUIRED");
  expect(gateway.call.mock.lastCall?.[1]).toEqual({
    email: `${own.email}xy`,
    password: `${secret}x`,
  });
  expect(field("form.code")).toHaveFocus();
  expect(field("form.code").value).toBe("");
});

test("离开页面后才到的拒绝：在当前页面说明是哪一页没有完成", async () => {
  let refuse = (_: Error) => {};
  const setFundPassword = () =>
    new Promise<Session>((_, reject) => {
      refuse = reject;
    });
  open("/fund-password", own, { setFundPassword, readEmailChange: no("NOT_FOUND") });
  await title("page.fundPassword");
  await type("form.loginPassword", "old password");
  await type("form.newFundPassword", secret);
  await type("form.repeatFundPassword", secret);
  await press("security.saveFund");
  act(() => {
    window.location.hash = "#/change-email";
  });
  await title("page.changeEmail");
  await act(async () => refuse(new WalletFailure("INVALID_CREDENTIALS")));
  expect(await see("notice.refused", { page: zh("page.fundPassword") })).toBeVisible();
  expect(window.location.hash).toBe("#/change-email");
});

test("迟到的成功换发会话后，另一页保留非密码字段，清掉密码，焦点移到标题", async () => {
  const session = { ...own, ...both };
  const renewed = { ...session, csrf: "B".repeat(43), identityRevision: "4" };
  let reply = (_: Session) => {};
  const setFundPassword = () =>
    new Promise<Session>((resolve) => {
      reply = resolve;
    });
  open("/fund-password", session, { setFundPassword, readEmailChange: no("NOT_FOUND") });
  await title("page.fundPassword");
  await type("form.loginPassword", "old password");
  await type("form.currentFundPassword", "old fund");
  await type("form.newFundPassword", secret);
  await type("form.repeatFundPassword", secret);
  await type("form.code", "123456");
  await press("security.saveFund");
  act(() => {
    window.location.hash = "#/change-email";
  });
  await waitFor(() => field("form.newEmail"));
  await type("form.newEmail", "new@example.test");
  await type("form.code", "123");
  await type("form.loginPassword", secret);
  await act(async () => reply(renewed));
  expect(await see("notice.fundPassword")).toBeVisible();
  expect(await title("page.changeEmail")).toHaveFocus();
  await waitFor(() => field("form.newEmail"));
  expect(field("form.newEmail").value).toBe("new@example.test");
  expect(field("form.loginPassword").value).toBe("");
  expect(field("form.code").value).toBe("");
  expect(window.location.hash).toBe("#/change-email");
});

test("登录途中改了邮箱，上一个邮箱的锁定不显示在新邮箱下", async () => {
  let refuse = (_: Error) => {};
  const signIn = () =>
    new Promise<Session>((_, reject) => {
      refuse = reject;
    });
  open("/sign-in", null, { signIn });
  await title("page.signIn");
  await type("form.email", own.email);
  await type("form.password", secret);
  await press("action.signIn");
  await type("form.email", "x");
  await act(async () => refuse(new WalletFailure("ACCOUNT_LOCKED", soon(86400))));
  expect(screen.queryByRole("alert")).toBeNull();
  expect(button("action.signIn")).toHaveAttribute("aria-disabled", "false");
});

test("从后台返回后焦点回到原来的输入框，读取较慢的页面也一样", async () => {
  const { gateway } = open(
    "/change-email",
    { ...own, ...both },
    { readEmailChange: no("NOT_FOUND") },
  );
  await waitFor(() => field("form.newEmail"));
  await type("form.newEmail", "new@example.test");
  field("form.code").focus();
  await look(true);
  await look(false);
  await waitFor(() => expect(field("form.code")).toHaveFocus());
  expect(field("form.newEmail").value).toBe("new@example.test");
  // Somebody who has moved on while the page was reading is left alone.
  let reply = (_: Error) => {};
  gateway.call.mockImplementationOnce(
    () =>
      new Promise((_, reject) => {
        reply = reject;
      }),
  );
  await look(true);
  await look(false);
  expect(await title("page.changeEmail")).toHaveFocus();
  button("shell.skip").focus();
  await act(async () => reply(new WalletFailure("NOT_FOUND")));
  await waitFor(() => field("form.code"));
  expect(button("shell.skip")).toHaveFocus();
  // Without a field in use, the title takes the focus as before.
  await look(true);
  await look(false);
  expect(await title("page.changeEmail")).toHaveFocus();
  await waitFor(() => field("form.code"));
  expect(field("form.code")).not.toHaveFocus();
});

test("已要求动态码的页面从后台返回，焦点仍在离开时的输入框", async () => {
  // Signed in, the form is taken away in the background and made anew.
  open("/change-password", own, { changePassword: no("OTP_REQUIRED") });
  await title("page.changePassword");
  await type("form.loginPassword", "old password");
  await type("form.newPassword", secret);
  await type("form.repeatNewPassword", secret);
  await press("page.changePassword");
  await alarm("problem.OTP_REQUIRED");
  field("form.newPassword").focus();
  await look(true);
  expect(screen.queryByLabelText(zh("form.newPassword"))).toBeNull();
  await look(false);
  await title("page.changePassword");
  expect(field("form.code")).toBeVisible();
  expect(field("form.newPassword")).toHaveFocus();
});

test("在后台收到下一步时，不去找已经没有的输入框", async () => {
  let reply = (_: Output<"enrollTotp">) => {};
  const enrollTotp = () =>
    new Promise<Output<"enrollTotp">>((resolve) => {
      reply = resolve;
    });
  open("/authenticator", own, { enrollTotp });
  await title("page.authenticator");
  await type("form.loginPassword", `${secret}{Enter}`);
  await look(true);
  await act(async () => reply(enrollment(600)));
  await look(false);
  await screen.findByRole("img", { name: zh("totp.qr") });
  expect(await title("page.authenticator")).toHaveFocus();
});

test("读取一直答登录失效而会话仍有效时，只核对一次，之后给出重试", async () => {
  const { gateway } = open("/recovery", own, { readRecovery: no("UNAUTHENTICATED") });
  await alarm("problem.UNAUTHENTICATED");
  expect(gateway.read).toHaveBeenCalledTimes(2);
  expect(gateway.call).toHaveBeenCalledTimes(2);
  await press("shell.retry");
  await alarm("problem.UNAUTHENTICATED");
  expect(gateway.read).toHaveBeenCalledTimes(2);
  expect(gateway.call).toHaveBeenCalledTimes(3);
  gateway.read.mockResolvedValueOnce(null);
  await press("shell.checkSession");
  await title("page.signIn");
});

test("取消换邮箱时该单已经结束：按没有处理中的单展示，其他拒绝照常说明", async () => {
  const cancelEmailChange = vi
    .fn()
    .mockImplementationOnce(no("UNAVAILABLE"))
    .mockImplementationOnce(lost)
    .mockImplementationOnce(no("NOT_FOUND"));
  open("/change-email", own, { readEmailChange: async () => change(), cancelEmailChange });
  await see("email.pending", { email: "new@example.test" });
  await press("email.cancel");
  await alarm("problem.UNAVAILABLE");
  await press("email.cancel");
  await alarm("form.unknown");
  await press("email.cancel");
  await waitFor(() => field("form.newEmail"));
  expect(screen.queryByRole("alert")).toBeNull();
  expect(screen.queryByText(/new@example\.test/)).toBeNull();
});

test("恢复申请未通过或逾期：说明原因并可重新提交", async () => {
  const request = {
    recoveryId: "R1",
    kind: "LOST_FUND_PASSWORD",
    status: "REJECTED",
    submittedAt: soon(-604800),
  };
  open(
    "/recovery",
    { ...own, fundPasswordSet: true },
    {
      readRecovery: async () => request,
      sendRecoveryMail: mail,
    },
  );
  expect(await see("recovery.rejectedHint")).toBeVisible();
  expect(screen.getByText(zh("recoveryStatus.REJECTED"))).toBeVisible();
  await press("recovery.again");
  await see("recovery.sent", { email: own.email });
});

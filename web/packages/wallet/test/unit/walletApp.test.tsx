import { brand, type Locale, translate, walletValues } from "@lpmm/contracts/wallet";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { hrefOf, pages } from "../../src/route";
import { type Gateway, type Session, WalletFailure } from "../../src/session";
import { useText } from "../../src/text";
import { WalletApp } from "../../src/WalletApp";
import { account, gatewayOf, linksOf, token } from "../sample";

const zh = (key: Parameters<typeof translate>[1], params = {}) => translate("zh-CN", key, params);
let language = "zh-CN";
beforeEach(() => {
  language = "zh-CN";
  localStorage.clear();
  window.history.replaceState(null, "", "/app");
  vi.spyOn(navigator, "language", "get").mockImplementation(() => language);
});
afterEach(() => vi.unstubAllGlobals());
function open(session: Session | null, overrides: Partial<Gateway> = {}, sample = false) {
  const gateway: Gateway = { ...gatewayOf(session), ...overrides };
  return render(<WalletApp gateway={gateway} links={linksOf()} sample={sample} />);
}
const chinese = { ...account, locale: "zh-CN" };
const title = (name: string) => screen.findByRole("heading", { level: 1, name });
function go(hash: string) {
  act(() => {
    window.history.replaceState(null, "", hash);
    window.dispatchEvent(new Event("hashchange"));
  });
}

test("未登录只见登录、注册和忘记密码，深链接回到登录并改正地址", async () => {
  window.history.replaceState(null, "", "/app#/assets");
  open(null);
  expect(screen.getByRole("status")).toHaveTextContent(zh("shell.checking"));
  await title(zh("page.signIn"));
  expect(window.location.hash).toBe("#/sign-in");
  expect(document.title).toBe(`${zh("page.signIn")} · ${brand.name}`);
  const nav = within(screen.getByRole("navigation", { name: zh("shell.navigation") }));
  expect(nav.getAllByRole("link").map((link) => link.textContent)).toEqual([
    zh("page.signIn"),
    zh("page.register"),
    zh("page.forgotPassword"),
  ]);
  expect(screen.queryByRole("button", { name: zh("action.signOut") })).toBeNull();
  expect(screen.queryByRole("alert")).toBeNull();
});

test("受限会话各自落点说明原因，页面均已开放", async () => {
  for (const [change, page, params] of [
    [{ emailVerified: false }, "verifyEmail", { email: account.email }],
    [{ kycStatus: "PENDING_INTERNAL" }, "onboarding", {}],
    [{ scope: "RECOVERY" }, "recovery", {}],
    [{ kycStatus: "SUSPENDED" }, "suspended", {}],
  ] as const) {
    window.history.replaceState(null, "", "/app#/withdraw");
    const { unmount } = open(null, {
      ...gatewayOf(
        { ...chinese, ...change },
        {
          readRecovery: () => Promise.reject(new WalletFailure("NOT_FOUND")),
          readKyc: () => Promise.reject(new WalletFailure("NOT_FOUND")),
        },
      ),
    });
    await title(zh(`page.${page}`));
    expect(screen.getByText(zh(`page.${page}.hint`, params))).toBeVisible();
    expect(screen.queryByRole("heading", { name: zh("shell.notOpen") })).toBeNull();
    expect(window.location.hash).toBe(hrefOf(page));
    // The same landing for another closed page keeps the address right as well.
    go("#/withdraw");
    expect(window.location.hash).toBe(hrefOf(page));
    unmount();
  }
});

test("读不到数据时各页不出现数字、限额或地址", async () => {
  open(chinese);
  await title(zh("page.assets"));
  for (const page of ["assets", "deposit", "withdraw", "convert"] as const) {
    go(hrefOf(page));
    await title(zh(`page.${page}`));
    expect(screen.getByRole("link", { current: "page" })).toHaveTextContent(zh(`page.${page}`));
    expect(screen.getByRole("main").textContent).not.toMatch(/\d|0x|T[A-Za-z0-9]{33}/);
  }
  go(hrefOf("convert"));
  expect(await screen.findByText(zh("convert.termsFailed"))).toBeVisible();
});

test("个人中心只显示会话返回的资料，冷静期结束后不再提示", async () => {
  window.history.replaceState(null, "", "/app#/account");
  const until = new Date(Date.now() + 3600000).toISOString();
  open({ ...chinese, cooldownUntil: until });
  await title(zh("page.account"));
  for (const text of [account.email, account.uid, zh("kycStatus.ACTIVE")])
    expect(screen.getByText(text)).toBeVisible();
  expect(screen.getByText(/冷静期/)).toBeVisible();
});

test("已结束的冷静期不提示", async () => {
  window.history.replaceState(null, "", "/app#/account");
  open({ ...chinese, cooldownUntil: "2026-01-01T00:00:00.000Z" });
  await title(zh("page.account"));
  expect(screen.queryByText(/冷静期/)).toBeNull();
});

test("未知页面给出返回首页的空态", async () => {
  window.history.replaceState(null, "", "/app#/unknown");
  open(chinese);
  await title(zh("page.missing"));
  expect(window.location.hash).toBe("#/unknown");
  const home = screen.getByRole("link", { name: zh("shell.home") });
  expect(home).toHaveAttribute("href", "#/");
  go("#/");
  await title(zh("page.assets"));
});

test("换页后焦点落在标题，首次打开不抢焦点，跳过按钮进入正文", async () => {
  open(chinese);
  await title(zh("page.assets"));
  expect(document.body).toHaveFocus();
  go("#/convert");
  expect(await title(zh("page.convert"))).toHaveFocus();
  await userEvent.click(screen.getByRole("button", { name: zh("shell.skip") }));
  expect(screen.getByRole("main")).toHaveFocus();
});

test("链接刚打开、事件尚未到达时页面重绘，令牌仍被读入", async () => {
  window.history.replaceState(null, "", "/app#/convert");
  const links = linksOf();
  render(<WalletApp gateway={gatewayOf(chinese)} links={links} />);
  await title(zh("page.convert"));
  window.history.replaceState(null, "", `#/verify-email?token=${token}`);
  await userEvent.click(screen.getByRole("button", { name: "English" }));
  await title("Assets");
  expect(links.read()).toBeUndefined();
  act(() => {
    window.dispatchEvent(new Event("hashchange"));
  });
  expect(links.read()?.token).toBe(token);
  await title(translate("en-US", "page.verifyEmail"));
  expect(window.location.hash).toBe("#/verify-email");
});

test("连接失败可重试，每次点击只查一次", async () => {
  const read = vi
    .fn<Gateway["read"]>()
    .mockRejectedValueOnce(new WalletFailure("RATE_LIMITED"))
    .mockResolvedValueOnce(chinese);
  open(null, { read });
  await title(zh("shell.unavailable"));
  expect(screen.getByRole("alert")).toHaveTextContent(zh("problem.RATE_LIMITED"));
  expect(screen.queryByRole("navigation")).toBeNull();
  await userEvent.click(screen.getByRole("button", { name: zh("shell.retry") }));
  expect(await title(zh("page.assets"))).toHaveFocus();
  expect(read).toHaveBeenCalledTimes(2);
});

test("退出未确认时只提供核对，会话确已结束时说明重新登录", async () => {
  const read = vi
    .fn<Gateway["read"]>()
    .mockResolvedValueOnce(chinese)
    .mockResolvedValueOnce(chinese)
    .mockResolvedValueOnce(null);
  const signOut = vi.fn<Gateway["signOut"]>().mockRejectedValue(new TypeError("offline"));
  open(null, { read, signOut });
  await userEvent.click(await screen.findByRole("button", { name: zh("action.signOut") }));
  await title(zh("shell.signOutUnknown"));
  expect(screen.getByRole("alert")).toHaveTextContent(zh("shell.signOutUnknownHint"));
  expect(screen.queryByText(account.email)).toBeNull();
  await userEvent.click(screen.getByRole("button", { name: zh("shell.checkSession") }));
  await title(zh("page.assets"));
  expect(signOut).toHaveBeenCalledOnce();
  act(() => {
    document.dispatchEvent(new Event("visibilitychange"));
  });
  await title(zh("page.signIn"));
  expect(screen.getByRole("alert")).toHaveTextContent(zh("problem.UNAUTHENTICATED"));
});

test("重新核对期间遮住正文", async () => {
  let reply = (_: Session | null) => {};
  const read = vi
    .fn<Gateway["read"]>()
    .mockResolvedValueOnce(chinese)
    .mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          reply = resolve;
        }),
    );
  open(null, { read });
  await title(zh("page.assets"));
  act(() => {
    document.dispatchEvent(new Event("visibilitychange"));
  });
  expect(screen.queryByRole("heading", { level: 1 })).toBeNull();
  expect(screen.getByRole("status")).toBeVisible();
  await act(async () => reply(chinese));
  await title(zh("page.assets"));
  expect(screen.queryByRole("status")).toBeNull();
});

/** A guest on a page, and another tab that has done something. Each check waits for its answer. */
async function guestOn(path: string, name: string) {
  const heard: (() => void)[] = [];
  vi.stubGlobal(
    "BroadcastChannel",
    class {
      readonly name: string;
      constructor(name: string) {
        this.name = name;
      }
      set onmessage(hear: () => void) {
        if (this.name === "lpmm:session:wallet") heard.push(hear);
      }
      close() {}
    },
  );
  const waiting: { resolve: (session: Session | null) => void; reject: (error: Error) => void }[] =
    [];
  const read = vi
    .fn<Gateway["read"]>()
    .mockResolvedValueOnce(null)
    .mockImplementation(() => new Promise((resolve, reject) => waiting.push({ resolve, reject })));
  window.history.replaceState(null, "", `/app${path}`);
  open(null, { read });
  await title(name);
  return {
    read,
    hear: () =>
      act(() => {
        for (const hear of heard) hear();
      }),
    reply: (session: Session | null) => act(async () => waiting.at(-1)?.resolve(session)),
    fail: (error: Error) => act(async () => waiting.at(-1)?.reject(error)),
  };
}

test("未登录时重新核对，正在填写的内容、焦点和输入都不中断", async () => {
  const { read, hear, reply } = await guestOn("#/forgot-password", zh("page.forgotPassword"));
  const field = screen.getByLabelText(zh("form.email"));
  await userEvent.type(field, "ann@");
  hear();
  expect(read).toHaveBeenCalledTimes(2);
  expect(screen.getByRole("status")).toHaveTextContent(zh("shell.checking"));
  // It takes no room, so the field does not move.
  expect(screen.getByRole("status")).toHaveClass("wallet-checking");
  await userEvent.keyboard("example.");
  await reply(null);
  await userEvent.keyboard("test");
  expect(field).toBeVisible();
  expect(field).toHaveFocus();
  expect(field).toHaveValue("ann@example.test");
});

test("未登录时核对失败，表单和内容都在，提示在上方，重试后焦点不丢失", async () => {
  const { read, hear, reply, fail } = await guestOn("#/forgot-password", zh("page.forgotPassword"));
  const field = screen.getByLabelText(zh("form.email"));
  await userEvent.type(field, "ann@");
  hear();
  await userEvent.keyboard("example.");
  await fail(new TypeError("offline"));
  await userEvent.keyboard("test");
  expect(field).toBeVisible();
  expect(field).toHaveValue("ann@example.test");
  const heading = await title(zh("page.forgotPassword"));
  const alert = screen.getByRole("alert");
  expect(alert).toHaveTextContent(zh("problem.UNAVAILABLE"));
  expect(alert.compareDocumentPosition(field)).toBe(Node.DOCUMENT_POSITION_FOLLOWING);
  // The button goes with the message, and the focus must not go with the button.
  for (const answer of [() => fail(new WalletFailure("RATE_LIMITED")), () => reply(null)]) {
    await userEvent.click(screen.getByRole("button", { name: zh("shell.retry") }));
    expect(screen.queryByRole("alert")).toBeNull();
    expect(document.body).toHaveFocus();
    await answer();
    expect(heading).toHaveFocus();
    expect(field).toHaveValue("ann@example.test");
  }
  expect(screen.queryByRole("alert")).toBeNull();
  expect(read).toHaveBeenCalledTimes(4);
});

test("核对有结论之前不改写地址，登录的打开原来要去的页，未登录的才回到登录", async () => {
  const { hear, reply, fail } = await guestOn("#/register", zh("page.register"));
  hear();
  go("#/account");
  await title(zh("page.signIn"));
  expect(window.location.hash).toBe("#/account");
  await fail(new TypeError("offline"));
  expect(window.location.hash).toBe("#/account");
  hear();
  await reply(null);
  expect(window.location.hash).toBe("#/sign-in");
  hear();
  go("#/account");
  await reply(chinese);
  await title(zh("page.account"));
  expect(window.location.hash).toBe("#/account");
});

test("后台页面的整个文档没有邮箱、编号和状态，语言保持账户设置", async () => {
  let hidden = false;
  vi.spyOn(document, "hidden", "get").mockImplementation(() => hidden);
  const look = (next: boolean) =>
    act(async () => {
      hidden = next;
      document.dispatchEvent(new Event("visibilitychange"));
    });
  const replies: ((session: Session) => void)[] = [];
  const read = () => new Promise<Session>((resolve) => replies.push(resolve));
  const text = () => `${document.title} ${document.documentElement.outerHTML}`;
  const personal = [account.email, account.uid, translate("en-US", "kycStatus.ACTIVE")];
  window.history.replaceState(null, "", "/app#/account");
  open(null, { read });
  // The first answer meets a page that is already in the background.
  await look(true);
  await act(async () => replies[0]?.(account));
  for (const value of personal) expect(text()).not.toContain(value);
  await look(false);
  await act(async () => replies[1]?.(account));
  await title("Account");
  for (const value of personal) expect(text()).toContain(value);
  await look(true);
  for (const value of personal) expect(text()).not.toContain(value);
  expect(document.documentElement.lang).toBe("en-US");
  // Back for a moment, and away again before the server answers.
  await look(false);
  await look(true);
  await act(async () => replies[2]?.(account));
  for (const value of personal) expect(text()).not.toContain(value);
  expect(screen.getByRole("status")).toHaveTextContent(translate("en-US", "shell.checking"));
});

test("中英切换立即生效并记住，优先级为本机选择、账户语言、浏览器", async () => {
  open(account);
  await title("Assets");
  expect(document.documentElement.lang).toBe("en-US");
  await userEvent.click(screen.getByRole("button", { name: "中文" }));
  await title(zh("page.assets"));
  expect(document.documentElement.lang).toBe("zh-CN");
  expect(localStorage.getItem("lpmm:locale:wallet")).toBe("zh-CN");
  expect(screen.getByRole("button", { name: "中文" })).toHaveAttribute("aria-pressed", "true");
  act(() => {
    localStorage.setItem("lpmm:locale:wallet", "en-US");
    window.dispatchEvent(new Event("storage"));
  });
  await title("Assets");
});

test("浏览器语言决定首次语言，存储被禁用时选择仍对本页有效", async () => {
  language = "fr-FR";
  const denied = () => {
    throw new DOMException("denied");
  };
  vi.spyOn(Storage.prototype, "getItem").mockImplementation(denied);
  vi.spyOn(Storage.prototype, "setItem").mockImplementation(denied);
  open(null, {}, true);
  await title("Sign in");
  expect(screen.getByText(translate("en-US", "shell.sample"))).toBeVisible();
  await userEvent.click(screen.getByRole("button", { name: "中文" }));
  await title(zh("page.signIn"));
});

test("每个页面和状态在两种语言都有文案，缺键即失败", () => {
  const names = [...pages, "missing"] as const;
  for (const locale of walletValues.locales as readonly Locale[]) {
    for (const page of names) expect(translate(locale, `page.${page}`)).not.toBe("");
    for (const status of walletValues.kycStatuses)
      expect(translate(locale, `kycStatus.${status}`)).not.toBe("");
    expect(() => translate(locale, "page.absent" as "page.assets")).toThrow();
  }
});

function Orphan() {
  return <p>{useText().locale}</p>;
}

test("文案组件脱离语言环境时直接报错", async () => {
  vi.spyOn(console, "error").mockImplementation(() => {});
  await waitFor(() => expect(() => render(<Orphan />)).toThrow("TextProvider"));
});

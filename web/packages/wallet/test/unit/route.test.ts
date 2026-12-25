import { walletValues } from "@lpmm/contracts/wallet";
import { expect, test } from "vitest";
import {
  allowed,
  entryOf,
  hrefOf,
  menu,
  pageAt,
  pages,
  replacePage,
  resolve,
} from "../../src/route";
import { account } from "../sample";

test("未登录、恢复会话、暂停、未验证邮箱、开户未完成各有落点", () => {
  for (const [session, landing] of [
    [undefined, "signIn"],
    [{ ...account, scope: "RECOVERY" }, "recovery"],
    [{ ...account, scope: "RECOVERY", kycStatus: "SUSPENDED" }, "recovery"],
    [{ ...account, scope: "ADMIN" }, "recovery"],
    [{ ...account, kycStatus: "SUSPENDED", emailVerified: false }, "suspended"],
    [{ ...account, emailVerified: false }, "verifyEmail"],
    [{ ...account, emailVerified: false, kycStatus: "UNSUBMITTED" }, "verifyEmail"],
    [account, "assets"],
  ] as const) {
    expect(allowed(session)[0]).toBe(landing);
    for (const hash of ["", "#", "#/"]) expect(resolve(hash, session)).toBe(landing);
    for (const page of pages) {
      const open = allowed(session).includes(page);
      expect(resolve(hrefOf(page), session), `${landing} ${page}`).toBe(open ? page : landing);
    }
  }
});

test("只有已开通账户能打开资金页面", () => {
  const funds = ["assets", "deposit", "withdraw", "convert", "transactions"] as const;
  for (const kycStatus of walletValues.kycStatuses) {
    const open = allowed({ ...account, kycStatus });
    for (const page of funds) expect(open.includes(page), kycStatus).toBe(kycStatus === "ACTIVE");
  }
});

test("未知页面不猜测去向，参数不影响识别", () => {
  expect(resolve("#/admin", account)).toBe("missing");
  expect(resolve("#/assets/", account)).toBe("missing");
  expect(resolve("#/convert?pair=1", account)).toBe("convert");
});

test("设置页不进菜单，归在个人中心名下；重置密码只从邮件或忘记密码进入", () => {
  expect(menu(undefined)).toEqual(["signIn", "register", "forgotPassword"]);
  expect(menu({ ...account, emailVerified: false })).toEqual(["verifyEmail", "account"]);
  expect(menu({ ...account, kycStatus: "PENDING_INTERNAL" })).toEqual(["onboarding", "account"]);
  expect(menu({ ...account, scope: "RECOVERY" })).toEqual([]);
  expect(menu(account)).toHaveLength(6);
  expect(entryOf("fundPassword")).toBe("account");
  expect(entryOf("recipients")).toBe("account");
  expect(entryOf("assets")).toBe("assets");
  expect(entryOf("missing")).toBe("missing");
  const unverified = allowed({ ...account, emailVerified: false });
  expect(unverified).toContain("changeEmail");
  for (const page of ["fundPassword", "authenticator", "recovery"] as const) {
    expect(unverified).not.toContain(page);
    expect(allowed({ ...account, kycStatus: "UNSUBMITTED" })).toContain(page);
  }
});

test("邮件链接的页面成为落点，但不放宽暂停与恢复会话，重置密码不要求登录", () => {
  expect(resolve("", account, "changeEmail")).toBe("changeEmail");
  expect(resolve(hrefOf("verifyEmail"), account, "verifyEmail")).toBe("verifyEmail");
  expect(resolve(hrefOf("verifyEmail"), account)).toBe("assets");
  expect(resolve(hrefOf("verifyEmail"), undefined, "verifyEmail")).toBe("signIn");
  for (const change of [{ scope: "RECOVERY" }, { kycStatus: "SUSPENDED" }]) {
    const session = { ...account, ...change };
    expect(allowed(session, "changeEmail")).toEqual(allowed(session));
    expect(resolve("", session, "resetPassword")).toBe("resetPassword");
  }
  expect(resolve("", undefined, "resetPassword")).toBe("resetPassword");
  expect(resolve("", account, "recipients")).toBe("recipients");
  // An account that is not open yet has nowhere to use it.
  const early = { ...account, kycStatus: "PENDING_INTERNAL" };
  expect(resolve(hrefOf("recipients"), early, "recipients")).toBe("onboarding");
});

test("完成的表单不留在历史里，页面随即得知", () => {
  window.history.replaceState(null, "", "/app#/fund-password");
  const before = window.history.length;
  const seen: string[] = [];
  const look = () => seen.push(window.location.hash);
  window.addEventListener("hashchange", look);
  replacePage("account");
  window.removeEventListener("hashchange", look);
  expect(seen).toEqual(["#/account"]);
  expect(window.history.length).toBe(before);
  expect(pageAt("#/account")).toBe("account");
  expect(pageAt("#/nowhere")).toBeUndefined();
});

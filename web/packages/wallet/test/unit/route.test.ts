import { walletValues } from "@lpmm/contracts/wallet";
import { expect, test } from "vitest";
import { allowed, hrefOf, pages, resolve } from "../../src/route";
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

import { AxeBuilder } from "@axe-core/playwright";
import { expect, type Page, test } from "@playwright/test";
import { translate } from "../../packages/contracts/src/wallet";
import { buttonTab } from "./buttonTab";

const sample = "http://127.0.0.1:4177";
const live = "http://127.0.0.1:4178";
type Names = readonly [zh: string, en: string];
const states: readonly (readonly [string, Names])[] = [
  ["guest", ["登录", "Sign in"]],
  ["unverified", ["验证邮箱", "Verify your email"]],
  ["onboarding", ["开户审核", "Account application"]],
  ["recovery", ["账户恢复", "Account recovery"]],
  ["suspended", ["账户已暂停", "Account suspended"]],
  ["offline", ["暂时无法连接", "Cannot connect"]],
  ["active", ["资产", "Assets"]],
];
const links: readonly (readonly [string, Names])[] = [
  ["assets", ["资产", "Assets"]],
  ["deposit", ["充值", "Deposit"]],
  ["convert", ["兑换", "Convert"]],
  ["transactions", ["交易记录", "Transactions"]],
  ["account", ["个人中心", "Account"]],
];

async function fits(page: Page) {
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
}
async function accessible(page: Page) {
  const report = await new AxeBuilder({ page })
    .withTags(["wcag2a", "wcag2aa", "wcag21aa", "wcag22aa"])
    .analyze();
  expect(report.violations.map((v) => v.id)).toEqual([]);
}
const title = (page: Page, name: string) =>
  expect(page.getByRole("heading", { level: 1, name, exact: true })).toBeVisible();

for (const width of [375, 1280]) {
  for (const locale of ["zh-CN", "en-US"] as const) {
    const say = ([zh, en]: Names) => (locale === "zh-CN" ? zh : en);
    test(`钱包框架 · ${width} px · ${locale} · 各守卫落点与占位页`, async ({ page }) => {
      // Twelve full accessibility scans. One slow engine must not cut them short.
      test.setTimeout(90000);
      const outside: string[] = [];
      page.on("pageerror", (error) => outside.push(error.message));
      page.on("request", (request) => {
        const kind = request.resourceType();
        if (!request.url().startsWith(sample) || ["fetch", "xhr"].includes(kind))
          outside.push(request.url());
      });
      await page.addInitScript(
        (value) => localStorage.setItem("lpmm:locale:wallet", value),
        locale,
      );
      await page.setViewportSize({ width, height: 812 });
      for (const [state, names] of states) {
        await page.goto(`${sample}/app?case=${state}#/withdraw`);
        await title(page, say(state === "active" ? ["提现", "Withdraw"] : names));
        await expect(page.locator("html")).toHaveAttribute("lang", locale);
        await fits(page);
        await accessible(page);
        await page.screenshot({
          path: `artifacts/browser/wallet-${state}-${locale}-${width}.png`,
          fullPage: true,
        });
      }
      const nav = page.getByRole("navigation");
      for (const [hash, names] of links) {
        const link = nav.getByRole("link", { name: say(names), exact: true });
        await link.click();
        await title(page, say(names));
        await expect(page).toHaveURL(new RegExp(`#/${hash}$`));
        await expect(link).toHaveAttribute("aria-current", "page");
        const closed = say(["尚未开放", "Not available yet"]);
        // The sample has no server, so nothing is found. It never makes up an amount.
        await expect(
          hash === "account"
            ? page.getByText(translate(locale, "account.recipientsHint"), { exact: true })
            : ["assets", "deposit", "transactions"].includes(hash)
              ? page.getByText(translate(locale, "problem.NOT_FOUND"), { exact: true })
              : hash === "withdraw"
                ? page.getByText(translate(locale, "problem.FUND_PASSWORD_REQUIRED"), {
                    exact: true,
                  })
                : page.getByRole("heading", { name: closed }),
        ).toBeVisible();
        if (hash !== "account")
          expect(await page.getByRole("main").textContent()).not.toMatch(
            // The filter names both currencies.
            hash === "transactions" ? /\d/ : /\d|USDT?|0x/,
          );
        for (const box of await nav.getByRole("link").all())
          expect((await box.boundingBox())?.height).toBeGreaterThanOrEqual(44);
        await fits(page);
        await accessible(page);
      }
      await page.screenshot({
        path: `artifacts/browser/wallet-account-${locale}-${width}.png`,
        fullPage: true,
      });
      await page.goBack();
      await title(page, say(["交易记录", "Transactions"]));
      expect(outside).toEqual([]);
    });
  }
}

for (const width of [375, 1280]) {
  test(`钱包框架 · ${width} px · 只用键盘切换语言、换页、跳过导航与退出`, async ({
    page,
    browserName,
  }) => {
    const tab = buttonTab(browserName);
    await page.setViewportSize({ width, height: 812 });
    await page.goto(`${sample}/app?case=active`);
    await title(page, "资产");
    await page.keyboard.press(tab);
    const skip = page.getByRole("button", { name: "跳到主要内容" });
    await expect(skip).toBeFocused();
    await expect(skip).toBeInViewport();
    await page.keyboard.press("Enter");
    await expect(page.getByRole("main")).toBeFocused();

    await page.reload();
    await title(page, "资产");
    for (const name of [/跳到/, /Octoport/, /中文/, /English/])
      await test.step(String(name), async () => {
        await page.keyboard.press(tab);
        await expect(page.locator(":focus")).toHaveText(name);
      });
    await page.keyboard.press("Enter");
    await title(page, "Assets");
    for (const name of ["Sign out", "Assets", "Deposit", "Withdraw"]) {
      await page.keyboard.press(tab);
      await expect(page.locator(":focus")).toHaveText(name);
    }
    await page.keyboard.press("Enter");
    const heading = page.getByRole("heading", { level: 1, name: "Withdraw" });
    await expect(heading).toBeFocused();
    await page.reload();
    await title(page, "Withdraw");
    await page.getByRole("button", { name: "Sign out" }).press("Enter");
    await title(page, "Sign in");
    await expect(page).toHaveURL(/#\/sign-in$/);
  });
}

const session = {
  uid: "U0001",
  email: "customer@example.test",
  emailVerified: true,
  locale: "zh-CN",
  csrf: "A".repeat(43),
  identityRevision: "1",
  fundPasswordSet: false,
  totpEnabled: false,
  kycStatus: "ACTIVE",
  registeredAt: "2026-12-01T02:00:00.000Z",
  scope: "FULL",
};
const problem = (status: number, code: string) => ({
  status,
  json: { code, requestId: "R1", fields: [] },
});

test("正式钱包入口 · 后台页面不含邮箱，核对途中切走也不露出，回到前台确认后恢复", async ({
  page,
}) => {
  await page.addInitScript(() => {
    let hidden = false;
    Object.defineProperty(document, "hidden", { get: () => hidden });
    Object.defineProperty(document, "visibilityState", {
      get: () => (hidden ? "hidden" : "visible"),
    });
    window.addEventListener("test:look", (event) => {
      hidden = (event as CustomEvent<boolean>).detail;
      document.dispatchEvent(new Event("visibilitychange"));
    });
  });
  const look = (hidden: boolean) =>
    page.evaluate(
      (detail) => window.dispatchEvent(new CustomEvent("test:look", { detail })),
      hidden,
    );
  // Hold every session answer until the page is in the state under test.
  const waiting: (() => Promise<void>)[] = [];
  await page.route("**/wallet/v1/session", (route) => {
    const expiresAt = new Date(Date.now() + 600000).toISOString();
    // The page may already have given up on this request.
    waiting.push(() => route.fulfill({ json: { ...session, expiresAt } }).catch(() => {}));
  });
  const answer = async (count: number) => {
    await expect.poll(() => waiting.length).toBe(count);
    await waiting[count - 1]?.();
  };
  const bare = async () => {
    // Give a late answer the time to be rendered before reading the document.
    await page.evaluate(() => new Promise((done) => setTimeout(done, 200)));
    const content = `${await page.title()} ${await page.content()}`;
    for (const value of [session.email, session.uid, "已开通"])
      expect(content).not.toContain(value);
  };
  await page.goto(`${live}/app#/account`);
  await expect.poll(() => waiting.length).toBe(1);
  await look(true);
  await answer(1);
  await bare();
  await look(false);
  await answer(2);
  await title(page, "个人中心");
  await expect(page.getByText(session.email)).toBeVisible();
  expect(await page.content()).toContain("已开通");
  await look(true);
  await bare();
  await look(false);
  await expect.poll(() => waiting.length).toBe(3);
  await look(true);
  await answer(3);
  await bare();
  await look(false);
  await answer(4);
  await expect(page.getByText(session.email)).toBeVisible();
  await expect(page).toHaveURL(`${live}/app#/account`);
});

test("正式钱包入口 · 断线重试、退出未确认与其他标签页清空，写请求只发一次", async ({
  context,
  page,
}) => {
  const calls: string[] = [];
  let mode: "down" | "in" | "out" = "down";
  let confirmed = false;
  await context.route("**/*", (route) => {
    const request = route.request();
    const url = new URL(request.url());
    if (url.origin !== live) {
      calls.push("外部请求");
      return route.abort();
    }
    if (!["fetch", "xhr"].includes(request.resourceType())) return route.continue();
    calls.push(`${request.method()} ${url.pathname}`);
    if (url.pathname === "/wallet/v1/session/logout") {
      if (request.headers()["x-csrf-token"] !== session.csrf) calls.push("缺少会话绑定");
      if (!confirmed) return route.abort("connectionreset");
      mode = "out";
      return route.fulfill({ status: 204 });
    }
    if (mode === "down") return route.fulfill(problem(503, "UNAVAILABLE"));
    if (mode === "out") return route.fulfill(problem(401, "UNAUTHENTICATED"));
    return route.fulfill({
      json: { ...session, expiresAt: new Date(Date.now() + 600000).toISOString() },
    });
  });
  await page.goto(`${live}/app?case=active#/account`);
  await title(page, "暂时无法连接");
  await expect(page).toHaveURL(`${live}/app#/account`);
  await expect(page.getByText("离线样例")).toHaveCount(0);
  mode = "in";
  await page.getByRole("button", { name: "重试" }).press("Enter");
  await title(page, "个人中心");
  await expect(page.getByText(session.email)).toBeVisible();

  const other = await context.newPage();
  await other.goto(`${live}/app#/account`);
  await expect(other.getByText(session.email)).toBeVisible();
  await page.bringToFront();
  await expect(page.getByText(session.email)).toBeVisible();

  await page.getByRole("button", { name: "退出登录" }).click();
  await title(page, "退出结果尚未确认");
  await expect(page.getByText(session.email)).toHaveCount(0);
  const logouts = () => calls.filter((call) => call.startsWith("POST")).length;
  expect(logouts()).toBe(1);
  await page.getByRole("button", { name: "核对登录状态" }).click();
  await title(page, "个人中心");
  expect(logouts()).toBe(1);

  confirmed = true;
  await page.getByRole("button", { name: "退出登录" }).click();
  await title(page, "登录");
  await title(other, "登录");
  await expect(other.getByText(session.email)).toHaveCount(0);
  await expect(other.getByRole("alert")).toHaveText("登录已失效，请重新登录");
  expect(logouts()).toBe(2);
  expect(new Set(calls)).toEqual(
    new Set(["GET /wallet/v1/session", "POST /wallet/v1/session/logout"]),
  );
});

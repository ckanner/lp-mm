import { AxeBuilder } from "@axe-core/playwright";
import { expect, test } from "@playwright/test";
import { widths } from "./opsJourney";

for (const app of ["platform", "ops"] as const) {
  const origin = app === "platform" ? "http://127.0.0.1:4175" : "http://127.0.0.1:4176";
  const prefix = app === "platform" ? "/v1" : "/ops/v1";
  const auth = `${prefix}/session`;
  for (const width of widths) {
    test(`正式入口 ${app} · ${width} px · 会话、双因子、续期与注销`, async ({ page }) => {
      const errors: string[] = [];
      let attempts = 0;
      const profile = {
        principal: "tester",
        organization: "ORG1",
        authorizationVersion: "3",
        account: app === "platform" ? "AC1" : "",
        role: app === "platform" ? "platform-reader" : "ops-reader",
        accounts: app === "ops" ? [] : [{ id: "AC1", name: "测试授权账户", internal: false }],
        expiresAt: new Date(Date.now() + 600000).toISOString(),
        grants: [],
        tradingLead: false,
        csrf: "A".repeat(43),
      };
      page.on("pageerror", (error) => errors.push(error.message));
      await page.setViewportSize({ width, height: 900 });
      await page.route("**/*", (route) => {
        const req = route.request();
        const url = new URL(req.url());
        if (url.origin !== origin) {
          errors.push("非同源");
          return route.abort();
        }
        if (!["xhr", "fetch"].includes(req.resourceType())) return route.continue();
        const path = url.pathname;
        if (app === "platform" && path === "/v1/pairs" && req.method() === "GET")
          return route.fulfill({ status: 200, json: { items: [] } });
        if (app === "platform" && path === "/v1/orders" && req.method() === "GET")
          return route.fulfill({ status: 200, json: { items: [], nextCursor: "" } });
        if (url.search) errors.push("会话不应带查询参数");
        const headers = req.headers();
        if (path === auth && req.method() === "GET")
          return route.fulfill({ status: 401, json: { code: "UNAUTHENTICATED", requestId: "s1" } });
        if (path === `${auth}/login` && req.method() === "POST") {
          attempts++;
          if (headers["x-csrf-token"]) errors.push("登录不应沿用旧 CSRF");
          if (
            JSON.stringify(req.postDataJSON()) !==
            JSON.stringify({ username: "tester", password: "test-only", otp: "012345" })
          )
            errors.push("登录字段不符");
          if (attempts === 1)
            return route.fulfill({
              status: 401,
              json: { code: "UNAUTHENTICATED", requestId: "s2" },
            });
          return route.fulfill({ status: 200, json: profile });
        }
        if (path === `${auth}/renew` || path === `${auth}/logout`) {
          if (
            req.method() !== "POST" ||
            req.postData() !== "{}" ||
            headers["x-csrf-token"] !== profile.csrf
          )
            errors.push("令牌或载荷不符");
          if (path.endsWith("/renew")) {
            profile.csrf = "E".repeat(43);
            profile.authorizationVersion = "4";
            return route.fulfill({ status: 200, json: profile });
          }
          return route.fulfill({ status: 204 });
        }
        errors.push(path);
        return route.abort();
      });
      await page.goto(`${origin}/app?sample=operator#ignored`);
      const login = page.getByRole("button", { name: "登录" });
      await expect(login).toBeVisible();
      await expect(page).toHaveURL(`${origin}/app`);
      await expect(page.getByRole("link", { name: /样例/ })).toHaveCount(0);
      await page.keyboard.press("Tab");
      await expect(page.getByLabel("账号")).toBeFocused();
      await login.click();
      await expect(page.getByRole("alert")).toBeVisible();
      expect(attempts).toBe(0);
      expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(
        true,
      );
      if (width === 390 || width === 1280) {
        await page.screenshot({
          path: `artifacts/browser/auth-${app}-${width}.png`,
          fullPage: true,
        });
        const report = await new AxeBuilder({ page })
          .withTags(["wcag2a", "wcag2aa", "wcag21aa", "wcag22aa"])
          .analyze();
        expect(report.violations.map((v) => v.id)).toEqual([]);
      }
      for (let attempt = 0; attempt < 2; attempt++) {
        await page.getByLabel("账号").fill("tester");
        await page.getByLabel("密码").fill("test-only");
        await page.getByLabel("六位动态口令").fill("012345");
        await login.press("Enter");
        if (!attempt) {
          await expect(page.getByText(/不正确/)).toBeVisible();
          await expect(page.getByLabel("密码")).toHaveValue("");
        }
      }
      await expect(
        page.getByText(app === "ops" ? /tester.*内部只读/ : /tester.*客户只读/),
      ).toBeVisible();
      await page.getByRole("button", { name: "续期" }).press("Enter");
      await page.getByRole("button", { name: "退出" }).click();
      await expect(page.getByText("已安全退出。")).toBeVisible();
      await expect(page.getByText("测试授权账户")).toHaveCount(0);
      expect(await page.evaluate(() => [localStorage.length, sessionStorage.length])).toEqual([
        0, 0,
      ]);
      expect(attempts).toBe(2);
      expect(errors).toEqual([]);
    });
  }
}

import { AxeBuilder } from "@axe-core/playwright";
import { expect, test } from "@playwright/test";
import sample from "../fixtures/operations.json" with { type: "json" };
import { business } from "../opsBusiness";
import { widths } from "./opsJourney";

const origin = "http://127.0.0.1:4176";
for (const width of widths) {
  test(`BG01 · ${width} px · 授权菜单、时区回退、未知写入只读浏览和原号恢复`, async ({ page }) => {
    await page.setViewportSize({ width, height: 900 });
    const profile = {
      role: "operator",
      organization: "ORG1",
      principal: "OP-1",
      account: "",
      grants: [
        "RULE_MANAGE",
        "REGISTRY_READ",
        "JOURNAL_READ",
        "OPS_CONTEXT",
        "CONFIG_READ",
        sample.catalogue.items[0]?.resourceId,
        ...business,
      ],
      authorizationVersion: "3",
      tradingLead: true,
      accounts: [],
      csrf: "A".repeat(43),
      expiresAt: new Date(Date.now() + 600000).toISOString(),
    };
    const errors: string[] = [],
      attempts: string[] = [];
    let revision = "12",
      queries = 0;
    page.on("pageerror", (e) => errors.push(e.message));
    await page.route("**/*", (route) => {
      const req = route.request(),
        url = new URL(req.url()),
        path = url.pathname;
      if (url.origin !== origin || /demo|Sample/.test(path)) {
        errors.push("非正式内网路径");
        return route.abort();
      }
      if (!["fetch", "xhr"].includes(req.resourceType())) return route.continue();
      const method = req.method();
      if (path === "/ops/v1/session" && method === "GET") return route.fulfill({ json: profile });
      if (req.headers()["x-csrf-token"] !== profile.csrf || req.headers()["x-account-id"])
        errors.push("会话绑定错误");
      if (method === "GET") {
        if (path === "/ops/v1/context" && !url.search)
          return route.fulfill({
            json: {
              entity: profile.organization,
              zone: "Asia/Hong_Kong",
              asOf: "2026-12-12T12:30:00.000Z",
              revision,
            },
          });
        if (path === "/ops/v1/catalogue" && url.searchParams.get("section") === "parties")
          return route.fulfill({ json: sample.catalogue });
        if (path === "/ops/v1/cash-events") return route.fulfill({ json: sample.cashPage });
        if (path === `/ops/v1/operations/${attempts[0]}`) {
          queries++;
          return route.fulfill({
            json: {
              ...sample.changed,
              operationId: attempts[0],
              audit: { ...sample.changed.audit, operationId: attempts[0] },
            },
          });
        }
      }
      if (method === "POST" && path === "/ops/v1/configuration/changes") {
        attempts.push(req.postDataJSON().operationId);
        return route.abort("timedout");
      }
      errors.push(path);
      return route.abort();
    });
    const button = (name: string | RegExp) =>
      page.getByRole("button", { name, exact: typeof name === "string" });
    const checkpoint = async (state: string) => {
      expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(
        true,
      );
      if (width !== 390 && width !== 1280) return;
      await page.screenshot({
        path: `artifacts/browser/BG01-${state}-${width}.png`,
        fullPage: true,
      });
      const report = await new AxeBuilder({ page })
        .withTags(["wcag2a", "wcag2aa", "wcag21aa", "wcag22aa"])
        .analyze();
      expect(report.violations.map((row) => [row.id, row.nodes.map((n) => n.target)])).toEqual([]);
    };
    await page.goto(`${origin}/app`);
    await expect(page.getByText(/快照 2026-12-12 21:00:00.000 Asia.Hong_Kong/)).toBeVisible();
    await expect(page.locator(".ops-watermark")).toHaveAttribute("data-stamp", "ORG1  /  OP-1");
    await expect(page.getByRole("navigation").locator("legend")).toHaveText([
      "资金运营",
      "字典和账户",
      "规则和开关",
      "对账",
      "交易运营",
    ]);
    await checkpoint("menu");
    revision = "11";
    await button(/核对时区/).press("Enter");
    await expect(page.getByText(/版本无法核实/)).toBeVisible();
    await expect(page.getByLabel("新的授信额度")).toHaveCount(0);
    revision = "13";
    await button("重查业务时区").press("Enter");
    await page.getByLabel("新的授信额度").fill("2650000.00");
    await page.getByLabel("操作原因").fill("已复核机构额度");
    await button("复核变更").press("Enter");
    await expect(button("返回修改")).toBeFocused();
    const preview = await page.getByText(/^[a-f0-9-]{36}$/).textContent();
    expect(attempts).toEqual([]);
    await button("确认变更").press("Enter");
    await expect(button("查询原操作")).toBeVisible();
    expect(attempts).toEqual([preview]);
    await page.reload();
    await button("资金登记与冲正").press("Enter");
    await expect(page.getByText(/已核实收付/)).toBeVisible();
    await expect(page.getByText(/原申请待核实/)).toBeVisible();
    await expect(page.getByLabel("操作原因")).toHaveCount(0);
    await expect(page.getByText(/只登记已发生的收付/)).toBeVisible();
    await checkpoint("hold");
    await button("查询原操作").press("Enter");
    await expect(page.getByText(/已核实操作回执/)).toBeVisible();
    await expect(button("对手方管理")).toHaveAttribute("aria-current", "page");
    expect(queries).toBe(1);
    expect(attempts).toEqual([preview]);
    expect(await page.evaluate(() => localStorage.length + sessionStorage.length)).toBe(0);
    expect(errors).toEqual([]);
  });
}

import { AxeBuilder } from "@axe-core/playwright";
import { expect, test } from "@playwright/test";
import sample from "../fixtures/operations.json" with { type: "json" };
import { widths } from "./opsJourney";

const origin = "http://127.0.0.1:4176";
for (const width of widths) {
  test(`正式运营 · ${width} px · 授权复核、未知写入重载同号查证与只读隔离`, async ({ page }) => {
    await page.setViewportSize({ width, height: 900 });
    const errors: string[] = [];
    const token = "A".repeat(43);
    const profile = {
      role: "operator",
      organization: "ORG1",
      principal: "OP-1",
      account: "",
      authorizationVersion: "4",
      csrf: token,
      expiresAt: new Date(Date.now() + 600000).toISOString(),
      grants: [
        "RULE_MANAGE",
        "OPS_CONTEXT",
        "OPS_ALL_PARTIES",
        "OPS_ALL_ACCOUNTS",
        "CONFIG_READ",
        "CREDIT_LIMIT-0da03369831c06c21d1e838b",
      ],
      tradingLead: true,
      accounts: [],
    };
    let operationId = "",
      writes = 0,
      queries = 0,
      directories = 0;
    const audit = () => ({
      ...sample.audit,
      operationId,
      oldValue: "2500000.00",
      newValue: "2600000.00",
      version: "19",
      reason: "季度授信复核",
    });
    page.on("pageerror", (e) => errors.push(e.message));
    await page.route("**/*", (route) => {
      const req = route.request(),
        url = new URL(req.url()),
        headers = req.headers();
      if (url.origin !== origin || /Sample|demo/.test(url.pathname)) {
        errors.push("跨站或离线模块");
        return route.abort();
      }
      if (!["xhr", "fetch"].includes(req.resourceType())) return route.continue();
      const path = url.pathname,
        post = req.method() === "POST";
      if (headers["x-account-id"]) errors.push("不得指定交易账户");
      if (path === "/ops/v1/session" && !post) return route.fulfill({ json: profile });
      if (path === "/ops/v1/context" && !url.search)
        return route.fulfill({
          json: {
            entity: profile.organization,
            zone: "UTC",
            asOf: "2026-12-12T13:00:00.000Z",
            revision: "8",
          },
        });
      if (path === "/ops/v1/catalogue" && !post && url.searchParams.get("section") === "parties") {
        directories++;
        const current = queries > 1;
        return route.fulfill({
          json: {
            ...sample.catalogue,
            revision: current ? "33" : "32",
            items: sample.catalogue.items.map((item) => ({
              ...item,
              value: current ? "2600000.00" : "2500000.00",
              version: current ? "19" : "18",
            })),
            audit: [],
          },
        });
      }
      if (path === "/ops/v1/configuration/changes" && post) {
        writes++;
        const body = req.postDataJSON();
        operationId = body.operationId;
        if (
          headers["x-csrf-token"] !== token ||
          body.value !== "2600000.00" ||
          body.expectedVersion !== "18" ||
          body.reason !== "季度授信复核" ||
          body.resourceId !== "CREDIT_LIMIT-0da03369831c06c21d1e838b" ||
          Object.keys(body).length !== 5
        )
          errors.push("写入字段不符");
        return route.abort("timedout");
      }
      if (path === `/ops/v1/operations/${operationId}` && !post) {
        queries++;
        return queries === 1
          ? route.fulfill({ status: 404, json: { code: "NOT_FOUND", requestId: "req-7" } })
          : route.fulfill({
              json: { ...sample.changed, operationId, revision: "33", audit: audit() },
            });
      }
      if (path === "/ops/v1/audit" && !post && url.searchParams.get("operationId") === operationId)
        return route.fulfill({ json: audit() });
      errors.push(path);
      return route.abort();
    });
    const button = (name: string) => page.getByRole("button", { name, exact: true });
    const shot = async (name: string) => {
      expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(
        true,
      );
      if (width !== 390 && width !== 1280) return;
      await page.screenshot({
        path: `artifacts/browser/live-ops-${name}-${width}.png`,
        fullPage: true,
      });
      const report = await new AxeBuilder({ page })
        .withTags(["wcag2a", "wcag2aa", "wcag21aa", "wcag22aa"])
        .analyze();
      expect(report.violations.map((v) => [v.id, v.nodes.map((node) => node.target)])).toEqual([]);
    };
    await page.goto(`${origin}/app?sample=dealer`);
    await page.getByLabel("新的授信额度").fill("2600000.00");
    await page.getByLabel("操作原因").fill("季度授信复核");
    await button("复核变更").press("Enter");
    expect(writes).toBe(0);
    await shot("confirm");
    await button("确认变更").press("Enter");
    await expect(button("查询原操作")).toBeVisible();
    expect(operationId).toMatch(/^[A-Za-z0-9_-]{1,64}$/);
    expect(await page.evaluate(() => [Object.values(sessionStorage), localStorage.length])).toEqual(
      [[JSON.stringify([operationId, "parties"])], 0],
    );
    await page.reload();
    await expect(button("查询原操作")).toBeVisible();
    await expect(page.getByLabel("新的授信额度")).toHaveCount(0);
    await button("查询原操作").press("Enter");
    await expect(button("查询原操作")).toBeVisible();
    expect(directories).toBe(1);
    await button("查询原操作").click();
    await expect(page.getByText(/已核实操作回执/)).toBeVisible();
    await expect(page.getByLabel("新的授信额度")).toHaveValue("2600000.00");
    expect(await page.evaluate(() => sessionStorage.length)).toBe(0);
    profile.role = "ops-reader";
    profile.authorizationVersion = "5";
    await page.reload();
    await expect(page.getByText(/仅供核查/)).toBeVisible();
    await expect(page.getByLabel("新的授信额度")).toHaveCount(0);
    await page.getByLabel("操作号", { exact: true }).fill(operationId);
    await button("查询操作号").press("Enter");
    await page.getByText(/操作记录/).click();
    await expect(page.getByText("季度授信复核")).toBeVisible();
    await shot("audit");
    expect({ writes, queries, directories, errors }).toEqual({
      writes: 1,
      queries: 2,
      directories: 3,
      errors: [],
    });
  });
}

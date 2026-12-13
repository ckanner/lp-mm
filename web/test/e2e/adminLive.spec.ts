import { AxeBuilder } from "@axe-core/playwright";
import { expect, test } from "@playwright/test";
import sample from "../fixtures/operations.json" with { type: "json" };
import {
  active,
  configuration,
  issuer,
  near,
  partyUsers,
  policyGrants,
  rating,
  template,
  venue,
} from "../opsPolicy";
import { receipt } from "../opsReceipts";
import { widths } from "./opsJourney";

const origin = "http://127.0.0.1:4176";
for (const width of widths) {
  test(`运营权限 · ${width} px · 客户开通、原号查回、解锁停用和受控策略`, async ({ page }) => {
    test.setTimeout(60000);
    await page.setViewportSize({ width, height: 900 });
    const errors: string[] = [];
    const profile = {
      role: "operator",
      organization: "ORG1",
      principal: "OP-1",
      account: "",
      authorizationVersion: "4",
      csrf: "A".repeat(43),
      expiresAt: new Date(Date.now() + 600000).toISOString(),
      grants: [
        "RULE_MANAGE",
        "OPS_CONTEXT",
        "OPS_ALL_PARTIES",
        "OPS_ALL_ACCOUNTS",
        ...policyGrants,
      ],
      tradingLead: true,
      accounts: issuer,
    };
    const writes: string[] = [];
    let queries = 0;
    const activated = () => receipt("user", writes[0] ?? "");
    const unlock = "核实身份后解锁并停用";
    const revise = "审批完成，停用该交易通道";
    page.on("pageerror", (event) => errors.push(event.message));
    await page.route("**/*", (route) => {
      const request = route.request(),
        url = new URL(request.url()),
        headers = request.headers();
      if (url.origin !== origin || /Sample|demo/.test(url.pathname)) {
        errors.push("越界访问");
        return route.abort();
      }
      if (!["fetch", "xhr"].includes(request.resourceType())) return route.continue();
      if (headers["x-account-id"] || !url.pathname.startsWith("/ops/v1/"))
        errors.push("未使用运营会话");
      const path = url.pathname.slice(7);
      if (request.method() === "GET") {
        if (path === "/session") return route.fulfill({ json: profile });
        if (path === "/context" && !url.search)
          return route.fulfill({
            json: {
              entity: profile.organization,
              zone: "UTC",
              asOf: "2026-12-12T13:00:00.000Z",
              revision: "8",
            },
          });
        if (path === "/catalogue") {
          const section = url.searchParams.get("section");
          if (section === "parties") return route.fulfill({ json: configuration(rating, near) });
          if (section === "prices") return route.fulfill({ json: configuration(template) });
          if (section === "settings")
            return route.fulfill({
              json: configuration(
                writes.length === 3
                  ? { ...venue, version: "19", value: "false", enabled: false }
                  : venue,
              ),
            });
        }
        if (path === "/customer-users") {
          expect(profile.role).toBe("operator");
          expect(url.searchParams.get("limit")).toBe("50");
          const party = url.searchParams.get("party");
          if (party === "CP-011") return route.fulfill({ json: queries ? active : sample.users });
          if (party === "CP-022")
            return route.fulfill({
              json:
                writes.length < 2
                  ? partyUsers
                  : {
                      ...partyUsers,
                      items: partyUsers.items.map((row) => ({
                        ...row,
                        version: "9",
                        enabled: false,
                        locked: false,
                      })),
                    },
            });
        }
        if (path === `/operations/${writes[0]}`) {
          queries++;
          return route.fulfill({ json: activated() });
        }
        if (path === "/audit" && url.searchParams.get("operationId") === writes[0])
          return route.fulfill({ json: { ...sample.userChanged.audit, operationId: writes[0] } });
      }
      if (request.method() === "POST") {
        const body = request.postDataJSON(),
          operationId = body.operationId;
        expect(headers["x-csrf-token"]).toBe(profile.csrf);
        expect(operationId).toMatch(/^[a-z0-9-]{36}$/);
        expect(writes).not.toContain(operationId);
        writes.push(operationId);
        if (path === "/customer-users" && writes.length === 1) {
          expect(body).toEqual({ ...sample.userChange, operationId });
          return route.abort("timedout");
        }
        if (path === "/customer-users" && writes.length === 2) {
          expect(body).toEqual({
            operationId,
            party: "CP-022",
            principal: "client-02",
            expectedVersion: "8",
            role: "customer",
            enabled: false,
            unlock: true,
            reason: unlock,
          });
          const audit = {
            ...sample.userChanged.audit,
            operationId,
            resourceId: "client-02",
            version: "9",
            oldValue: "customer / enabled / locked",
            newValue: "customer / disabled",
            reason: unlock,
          };
          return route.fulfill({ json: { ...sample.userChanged, operationId, audit } });
        }
        if (path === "/configuration/changes" && writes.length === 3) {
          expect(body).toEqual({
            operationId,
            resourceId: venue.resourceId,
            expectedVersion: "18",
            value: "false",
            reason: revise,
          });
          const audit = {
            ...sample.changed.audit,
            operationId,
            resourceId: venue.resourceId,
            kind: "VENUE_ENABLED",
            section: "settings",
            version: "19",
            oldValue: "true",
            newValue: "false",
            reason: revise,
          };
          return route.fulfill({ json: { ...sample.changed, operationId, audit } });
        }
      }
      errors.push(path);
      return route.abort();
    });
    const button = (name: string) => page.getByRole("button", { name, exact: true });
    const select = (name: string) => page.getByRole("combobox", { name, exact: true });
    const enter = (name: string) => button(name).press("Enter");
    const reason = (value: string) =>
      page.getByRole("textbox", { name: "操作原因", exact: true }).fill(value);
    const shot = async (name: string) => {
      expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(
        true,
      );
      if (width !== 390 && width !== 1280) return;
      await page.screenshot({
        path: `artifacts/browser/live-admin-${name}-${width}.png`,
        fullPage: true,
      });
      const result = await new AxeBuilder({ page })
        .withTags(["wcag2a", "wcag2aa", "wcag21aa", "wcag22aa"])
        .analyze();
      expect(
        result.violations.map((row) => [row.id, row.nodes.map((node) => node.target)]),
      ).toEqual([]);
    };
    await page.goto(`${origin}/app`);
    await expect(button("持仓管理")).toHaveCount(0);
    await expect(select("新的机构评级")).toHaveCount(0);
    await expect(button("核对机构评级明细")).toBeVisible();
    await shot("rating");
    await enter("客户用户");
    await expect(page.getByText(/客户用户快照/)).toContainText("2026-12-12 13:00:00.000 UTC");
    await expect(select("客户机构").locator("option")).toHaveCount(2);
    await expect(page.getByLabel(/密码|口令/)).toHaveCount(0);
    await select("客户角色").selectOption("customer");
    await select("使用状态").selectOption("enabled");
    await reason(sample.userChange.reason);
    await shot("customers");
    await enter("复核用户变更");
    await expect(page.getByText("客户只读 → 客户交易")).toBeVisible();
    await shot("approve");
    expect(writes).toHaveLength(0);
    await enter("确认用户变更");
    await expect(button("查询原操作")).toBeVisible();
    expect(await page.evaluate(() => [Object.values(sessionStorage), localStorage.length])).toEqual(
      [[JSON.stringify([writes[0], "users"])], 0],
    );
    await page.reload();
    await enter("查询原操作");
    await expect(select("客户机构")).toHaveValue("");
    await expect(page.getByText(/原用户名.*client-01/)).toBeVisible();
    await expect(select("使用状态")).toHaveCount(0);
    await select("客户机构").selectOption("CP-011");
    await expect(select("使用状态")).toHaveValue("enabled");
    await page.getByRole("textbox", { name: "操作号", exact: true }).fill(String(writes[0]));
    await enter("查询操作号");
    await page.getByText(/操作记录/).click();
    await expect(page.getByText(sample.userChange.reason)).toBeVisible();
    await enter("退出原号定位");
    await select("客户机构").selectOption("CP-022");
    await expect(page.getByRole("heading", { name: "client-02" })).toBeVisible();
    await expect(page.getByText(/操作记录|已核实操作回执/)).toHaveCount(0);
    await expect(page.getByRole("textbox", { name: "操作号", exact: true })).toHaveValue("");
    await select("使用状态").selectOption("disabled");
    await page.getByRole("checkbox", { name: "解除登录锁定" }).press("Space");
    await reason(unlock);
    await shot("unlock");
    await enter("复核用户变更");
    await enter("确认用户变更");
    await expect(select("客户机构")).toHaveValue("CP-022");
    await expect(select("使用状态")).toHaveValue("disabled");
    await expect(page.getByRole("checkbox")).toHaveCount(0);
    await enter("价格梯");
    await expect(select("新的报价模板")).toHaveCount(0);
    await expect(button("核对报价模板明细")).toBeVisible();
    await shot("template");
    await enter("各项配置");
    await select("新的交易通道").selectOption("false");
    await reason(revise);
    await enter("复核变更");
    await shot("venue");
    await enter("确认变更");
    await expect(select("新的交易通道")).toHaveValue("false");
    expect(await page.evaluate(() => sessionStorage.length)).toBe(0);
    profile.role = "ops-reader";
    profile.authorizationVersion = "5";
    await page.reload();
    await expect(page.getByText(/仅供核查/)).toBeVisible();
    await expect(button("客户用户")).toHaveCount(0);
    await expect(select("新的机构评级")).toHaveCount(0);
    expect(writes).toHaveLength(3);
    expect({ queries, errors }).toEqual({ queries: 1, errors: [] });
  });
}

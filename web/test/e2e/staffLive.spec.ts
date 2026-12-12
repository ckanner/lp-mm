import { expect, test } from "@playwright/test";
import sample from "../fixtures/operations-new.json" with { type: "json" };
import { wide } from "../opsBusiness";
import { openConsole } from "./consoleJourney";
import { widths } from "./opsJourney";

for (const width of widths) {
  test(`BG02 · ${width} px · 岗位复核、授权审计、配置时段与只读隔离`, async ({ page }) => {
    const posts: unknown[] = [],
      filters: string[] = [];
    const grants = [...wide, "STAFF_READ", "STAFF_ADMIN", "AUDIT_READ"];
    const audit = sample.auditLog.items[0];
    const config = {
      ...audit,
      kind: "CREDIT_LIMIT",
      section: "parties",
      resourceId: "limit-1",
      reason: "授信复核",
      oldValue: "200000",
      newValue: "0",
    };
    const { button, profile, errors, checkpoint } = await openConsole(
      page,
      width,
      grants,
      (req, url) => {
        const path = url.pathname;
        if (path === "/ops/v1/staff") {
          if (req.method() === "GET" && url.search === "?limit=50")
            return {
              json: posts.length
                ? {
                    ...sample.staff,
                    items: sample.staff.items.map((row) => ({
                      ...row,
                      version: "2",
                      enabled: false,
                    })),
                  }
                : sample.staff,
            };
          if (req.method() === "POST" && !url.search) {
            const payload = req.postDataJSON(),
              operationId = payload.operationId;
            posts.push(payload);
            return {
              json: {
                ...sample.staffChanged,
                operationId,
                audit: { ...sample.staffChanged.audit, operationId },
              },
            };
          }
        }
        if (req.method() === "GET" && path === "/ops/v1/audit-log") {
          filters.push(url.searchParams.toString());
          const row =
            url.searchParams.get("scope") === "configuration"
              ? config
              : url.searchParams.has("resourceId")
                ? audit
                : {
                    ...audit,
                    operationId: "",
                    kind: "LOGIN",
                    section: "login",
                    actor: "",
                    resourceId: "",
                    result: "DENIED",
                    reason: "",
                    oldValue: "PRIVATE-VALUE",
                    newValue: "PRIVATE-VALUE",
                  };
          return { json: { ...sample.auditLog, items: [row] } };
        }
        return undefined;
      },
    );
    await expect(page.getByLabel("内部角色")).toHaveValue("ops-reader");
    await expect(page.getByRole("navigation").locator("legend")).toHaveText(["系统"]);
    await page.getByLabel("使用状态").selectOption("disabled");
    await page.getByLabel("操作原因").fill(sample.staffChange.reason);
    await button("复核人员变更").press("Enter");
    await expect(button("返回修改")).toBeFocused();
    const key = await page.getByText(/^[a-f0-9-]{36}$/).textContent();
    expect(posts).toEqual([]);
    await checkpoint("BG02-review");
    await button("确认人员变更").press("Enter");
    await expect(page.getByText(/已核实操作回执/)).toBeVisible();
    expect(posts).toEqual([{ ...sample.staffChange, operationId: key }]);
    await expect(page.getByLabel("使用状态")).toHaveValue("disabled");
    await button("查该人员的变更记录").press("Enter");
    await expect(page.getByText("STAFF_ADMIN", { exact: true })).toBeVisible();
    expect(filters).toEqual(["scope=operations&action=STAFF_ADMIN&resourceId=analyst&limit=50"]);
    await button("清空筛选").press("Enter");
    await expect(page.getByText("登录前")).toBeVisible();
    await page.locator("summary").press("Enter");
    await expect(page.getByText("PRIVATE-VALUE")).toHaveCount(0);
    await expect(page.getByText("已拒绝")).toBeVisible();
    await button("配置变更记录").press("Enter");
    await expect(page.getByText("CREDIT_LIMIT", { exact: true })).toBeVisible();
    await page.getByLabel("经办人").fill("finance");
    await page.getByLabel("操作类型").fill("CREDIT_LIMIT");
    await page.getByLabel("资源编号").fill("limit-1");
    await page.getByLabel("起始时间（包含）").fill("2026-12-12T20:30");
    await page.getByLabel("结束时间（不含）").fill("2026-12-12T20:29");
    await expect(button("查询记录")).toBeDisabled();
    await page.getByLabel("结束时间（不含）").fill("2026-12-12T20:31");
    await button("查询记录").press("Enter");
    await page.locator("summary").press("Enter");
    await expect(page.getByText("200000", { exact: true })).toBeVisible();
    await expect(page.getByText("0", { exact: true })).toBeVisible();
    expect(filters.slice(1)).toEqual([
      "scope=operations&limit=50",
      "scope=configuration&limit=50",
      new URLSearchParams({
        scope: "configuration",
        actor: "finance",
        action: "CREDIT_LIMIT",
        resourceId: "limit-1",
        from: sample.context.asOf,
        until: "2026-12-12T12:31:00.000Z",
        limit: "50",
      }).toString(),
    ]);
    await checkpoint("BG02-changes");
    profile.role = "ops-reader";
    profile.principal = "viewer";
    profile.grants = profile.grants.filter((g) => g !== "STAFF_ADMIN");
    await page.reload();
    await expect(page.getByText(/仅可查看此人员/)).toBeVisible();
    await expect(page.getByLabel("内部角色")).toHaveCount(0);
    expect(posts).toHaveLength(1);
    expect(errors).toEqual([]);
  });
}

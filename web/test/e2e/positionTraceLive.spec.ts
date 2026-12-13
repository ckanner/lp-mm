import { expect, test } from "@playwright/test";
import { wide } from "../opsBusiness";
import { bothKeys, positionRisk, sameKeyTrace } from "../positionTrace";
import { openConsole } from "./consoleJourney";

for (const [width, role] of [
  [390, "ops-reader"],
  [1280, "operator"],
] as const) {
  test(`T39 · ${width} · ${role} · 无告警按外单穿透，未关联可返回，收回详情权后只留原号`, async ({
    page,
  }) => {
    const traces: string[] = [];
    const { profile, errors, button, checkpoint } = await openConsole(
      page,
      width,
      [...wide, "RISK_READ", "EXTERNAL_READ"],
      (request, url) => {
        if (request.method() !== "GET" || url.search) return;
        if (url.pathname === "/ops/v1/risk") {
          if (!traces.length) return { json: positionRisk() };
          if (traces.length === 1) return { json: positionRisk("H-8011", "R-8") };
          return { json: positionRisk("H-8002", "H-8002") };
        }
        if (url.pathname === "/ops/v1/traces/H-8002") {
          traces.push(url.pathname);
          return { json: traces.length === 1 ? bothKeys() : sameKeyTrace };
        }
        if (url.pathname !== "/ops/v1/traces/H-8011") return;
        traces.push(url.pathname);
        return { status: 404, json: { code: "NOT_FOUND", requestId: "unlinked" } };
      },
    );
    await expect(page.getByText("当前无告警记录")).toBeVisible();
    if (role === "ops-reader") {
      profile.role = role;
      profile.authorizationVersion = "4";
      await page.reload();
    }
    await expect(page.locator(".access-header")).toContainText(
      role === "ops-reader" ? "内部只读" : "运营操作",
    );
    const card = page.locator(".position-card"),
      balances = page.getByRole("table", { name: "各币种头寸与保证金" }),
      link = button("查看外单 H-8002");
    await expect(link).toBeVisible();
    await expect(card.getByRole("heading")).toHaveText("EUR/USD");
    await expect(card).toContainText("状态待核实 · 只查原单，不重发");
    await expect(card).toContainText("原到期 2026-12-12 20:59:00.000 Asia/Hong_Kong");
    await card.locator("summary").press("Enter");
    await expect(card).toContainText("2026-12-12 20:59:01.000 Asia/Hong_Kong");
    await expect(card.locator(".position-stats strong")).toHaveText([
      "600 EUR",
      "600 EUR",
      "0 EUR",
    ]);
    await expect(balances.locator("td")).toHaveText(["600", "未知", "未知", "-400", "未知"]);
    await expect(button("穿透 H-8002")).toHaveCount(0);
    await checkpoint("T39-position");
    await link.press("Enter");
    const fx = page.getByRole("region", { name: "交易腿 L-2088-FX" });
    await expect(fx).toContainText("本机回报索引 FIX-41");
    await expect(page.getByRole("searchbox")).toHaveValue("H-8002");
    await expect(page.locator(".ops-fill mark")).toHaveCount(0);
    const target = fx.locator(".ops-heading mark");
    await expect(target).toHaveText("H-8002");
    await button("定位首个匹配项").press("Enter");
    await expect(target).toBeInViewport();
    await expect(button("核查外单 H-8002")).toHaveCount(0);
    await expect(page.getByText("尚无可见的入账分录")).toBeVisible();
    await button("返回敞口").press("Enter");
    await expect(page.getByText(/风险规则 R-8/)).toBeVisible();
    await expect(button("穿透 R-8")).toHaveCount(0);
    await button("查看外单 H-8011").press("Enter");
    await expect(page.getByText(/未找到匹配的授权记录/)).toBeVisible();
    await expect(page.getByRole("heading", { name: /客户订单/ })).toHaveCount(0);
    await button("返回敞口").press("Enter");
    await expect(link).toBeVisible();
    await expect(button("穿透 H-8002")).toBeVisible();
    await expect(balances.locator("td")).toHaveText(["600", "未知", "未知", "-400", "未知"]);
    await button("穿透 H-8002").press("Enter");
    await expect(page.getByText(/未找到匹配的授权记录/)).toBeVisible();
    await expect(page.getByText(/O-2088|H-7016|V-418/)).toHaveCount(0);
    const manual = page.getByRole("searchbox");
    await expect(manual).toHaveValue("H-8002");
    await expect(manual).toHaveAccessibleDescription(/仅按外单号.*查询链路.*所有编号/);
    await manual.press("Enter");
    await expect(page.getByRole("heading", { name: /客户订单.*O-2088/ })).toBeVisible();
    await expect(page.locator(".ops-fill mark")).toHaveText("H-8002");
    await expect(button("核查外单 H-7016")).toBeVisible();
    await expect(manual).not.toHaveAccessibleDescription(/仅按外单号/);
    await button("返回敞口").press("Enter");
    await expect(link).toBeVisible();
    profile.grants = ["OPS_CONTEXT", ...wide, "RISK_READ"];
    profile.authorizationVersion = "5";
    await page.reload();
    await expect(card.getByText("外单 H-8002", { exact: true })).toBeVisible();
    await expect(page.getByText("关联编号 H-8002")).toBeVisible();
    await expect(link).toHaveCount(0);
    await expect(button("穿透 H-8002")).toHaveCount(0);
    await expect(button("订单穿透")).toBeVisible();
    expect(traces).toEqual([
      "/ops/v1/traces/H-8002",
      "/ops/v1/traces/H-8011",
      "/ops/v1/traces/H-8002",
      "/ops/v1/traces/H-8002",
    ]);
    expect(errors).toEqual([]);
  });
}

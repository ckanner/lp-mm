import { expect, test } from "@playwright/test";
import sample from "../fixtures/operations.json" with { type: "json" };
import { wide } from "../opsBusiness";
import { executionKey, fxTrace, spotReview } from "../traceFX";
import { longFill } from "../traceReferences";
import { openConsole } from "./consoleJourney";

for (const [width, role] of [
  [390, "ops-reader"],
  [1280, "operator"],
] as const) {
  test(`T39 · ${width} · ${role} · 外汇净仓与现货分列，重查保留未决占用，仅现货跳核查`, async ({
    page,
  }) => {
    const reads: string[] = [];
    const { profile, button, errors, checkpoint } = await openConsole(
      page,
      width,
      [...wide, "RISK_READ", "CASH_READ", "EXTERNAL_READ", "EXTERNAL_REVIEW"],
      (request, url) => {
        if (request.method() !== "GET") return;
        if (url.pathname === "/ops/v1/risk") return { json: { ...sample.risk, differences: [] } };
        if (url.pathname === "/ops/v1/traces") {
          const reference = url.searchParams.get("reference");
          if (reference !== executionKey && reference !== longFill) return;
          reads.push(url.search);
          return { json: fxTrace(reads.length > 1) };
        }
        if (url.pathname !== "/ops/v1/external-orders/H-7016/review" || url.search) return;
        reads.push(url.pathname);
        return { json: spotReview };
      },
    );
    await expect(button("穿透 H-7016")).toBeVisible();
    if (role === "ops-reader") {
      profile.role = role;
      profile.authorizationVersion = "4";
      await page.reload();
    }
    await expect(page.locator(".access-header")).toContainText(
      role === "ops-reader" ? "内部只读" : "运营操作",
    );
    await button("订单穿透").press("Enter");
    const input = page.getByRole("searchbox", { name: /订单、交易腿/ });
    await input.fill(executionKey);
    await input.press("Enter");
    const fx = page.getByRole("region", { name: "交易腿 L-2088-FX" });
    const spot = page.getByRole("region", { name: "交易腿 L-2088-SPOT" });
    await expect(page.getByRole("heading", { name: "关联凭证索引" })).toBeVisible();
    await expect(fx).toContainText(/净仓外单.*H-8002/);
    await expect(fx).toContainText("执行中");
    await expect(input).toBeFocused();
    await expect(fx.locator("mark")).toHaveText(executionKey);
    await expect(spot).toContainText(longFill);
    await expect(spot).not.toContainText(/FIX-81|本机回报索引/);
    await expect(page.locator(".ops-trace .ops-value strong")).toHaveText("600 EUR");
    await expect(page.getByText(/交易腿对应的持仓版本/)).toContainText(
      /多笔客户订单.*分录.*整笔对冲.*保留占用/,
    );
    for (let attempt = 0; attempt < 2; attempt++) {
      if (attempt) {
        const refresh = button("刷新链路");
        await refresh.press("Enter");
        await expect(fx).toContainText("回报待核实");
        await expect(refresh).toBeFocused();
        await expect(fx).not.toContainText(/执行中|回报中断|撤余确认/);
      }
      await expect(fx.locator("dd")).toHaveText([
        "1,000 EUR",
        "400 EUR",
        "600 EUR",
        attempt ? /20:59:55\.000 Asia\/Hong_Kong/ : /20:59:03\.000 Asia\/Hong_Kong/,
      ]);
      await expect(fx.locator(".ops-fill")).toHaveCount(1);
      await expect(fx.locator(".ops-fill")).toContainText(
        /本机回报索引 FIX-41.*不能代替经纪商原始凭证/,
      );
      await expect(page.locator(".ops-journal")).toHaveCount(7);
      await expect(button("核查外单 H-8002")).toHaveCount(0);
      await expect(button("核查外单 H-7016")).toBeVisible();
    }
    const fee = page.locator(".ops-journal").filter({ hasText: "J-102-5" });
    await fee.locator("summary").press("Enter");
    await expect(fee.locator("dd")).toHaveText(["expense", "position", "0.04 USD"]);
    await expect(fee).toContainText(executionKey);
    await checkpoint("T39-fx");
    await input.fill(longFill);
    await input.press("Enter");
    await expect(spot.locator("mark")).toHaveText(longFill);
    await expect(fx.locator("mark")).toHaveCount(0);
    const jump = button("定位首个匹配项");
    await jump.press("Enter");
    await expect(spot.locator("mark")).toBeInViewport();
    await expect(jump).toBeFocused();
    await button("核查外单 H-7016").press("Enter");
    await expect(page.getByRole("region", { name: "外单核查详情" })).toContainText("H-7016");
    await expect(page.getByLabel("场所凭据编号")).toHaveCount(role === "operator" ? 1 : 0);
    expect(reads).toEqual([
      `?reference=${executionKey}`,
      `?reference=${executionKey}`,
      `?reference=${encodeURIComponent(longFill)}`,
      "/ops/v1/external-orders/H-7016/review",
    ]);
    expect(errors).toEqual([]);
  });
}

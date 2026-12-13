import { expect, test } from "@playwright/test";
import sample from "../fixtures/operations.json" with { type: "json" };
import { wide } from "../opsBusiness";
import { cursorFor } from "../tracePages";
import { longFill, longVoucher, referencePages } from "../traceReferences";
import { openConsole } from "./consoleJourney";

for (const [width, role] of [
  [390, "ops-reader"],
  [1280, "operator"],
] as const) {
  test(`T39 · ${width} · ${role} · 128 位成交号仅按参数读取，逐页命中与自主定位`, async ({
    page,
  }) => {
    const frames = referencePages(),
      reads: string[] = [];
    const { profile, button, errors } = await openConsole(
      page,
      width,
      [...wide, "RISK_READ", "CASH_READ", "EXTERNAL_READ"],
      (req, url) => {
        if (req.method() !== "GET") return;
        if (url.pathname === "/ops/v1/risk") return { json: { ...sample.risk, differences: [] } };
        if (url.pathname !== "/ops/v1/traces" || url.searchParams.get("reference") !== longFill)
          return;
        const index = ["", cursorFor(200), cursorFor(400)].indexOf(
          url.searchParams.get("cursor") ?? "",
        );
        const frame = frames[index];
        if (!frame) return;
        reads.push(url.search);
        return { json: frame };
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
    await expect(input).toHaveAccessibleDescription(/最多 128 个字符/);
    for (const bad of [`${longFill}Z`, "X?cursor=A", "X%2F1", " X", "/X"]) {
      await input.fill(bad);
      await expect(input).toHaveValue(bad);
      await expect(button("查询链路")).toBeDisabled();
    }
    expect(reads).toEqual([]);
    await input.fill(longFill);
    await input.press("Enter");
    const match = page.locator(".ops-fill mark");
    await expect(match).toHaveText(longFill);
    await expect(page.locator(".ops-fill")).toHaveCount(400);
    await expect(page.locator(".ops-evidence")).toContainText(longVoucher);
    await expect(page.locator(".ops-journal summary")).toContainText(longFill);
    await expect(input).toBeFocused();
    await expect(match).not.toBeInViewport();
    const jump = button("定位首个匹配项");
    await jump.press("Enter");
    await expect(match).toBeInViewport();
    await expect(jump).toBeFocused();
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(
      true,
    );
    const ref = `?reference=${encodeURIComponent(longFill)}`;
    const expected = [ref, `${ref}&cursor=${cursorFor(200)}`, `${ref}&cursor=${cursorFor(400)}`];
    expect(reads).toEqual(expected);
    profile.grants = ["OPS_CONTEXT", "RISK_READ", "OPS_ALL_PARTIES"];
    profile.authorizationVersion = "5";
    await page.reload();
    await expect(page.getByRole("heading", { name: "暂无可用的运营模块" })).toBeVisible();
    await expect(button("订单穿透")).toHaveCount(0);
    await expect(page.locator(".ops-fill")).toHaveCount(0);
    expect(reads).toEqual(expected);
    expect(errors).toEqual([]);
  });
}

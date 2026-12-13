import { expect, test } from "@playwright/test";
import sample from "../fixtures/operations.json" with { type: "json" };
import { wide } from "../opsBusiness";
import { cursorFor, tracePages } from "../tracePages";
import { openConsole } from "./consoleJourney";

for (const width of [390, 1280]) {
  test(`T39 · ${width} · 穿透续页有冲突或缺件时不留半份原单，按原号从头刷新`, async ({ page }) => {
    const frames = tracePages(),
      seen: string[] = [];
    let attempt = 0;
    const { button, errors, checkpoint } = await openConsole(
      page,
      width,
      [...wide, "RISK_READ", "EXTERNAL_READ", "CASH_READ", "RECON_READ"],
      (request, url) => {
        if (request.method() !== "GET") return;
        if (url.pathname === "/ops/v1/risk") return { json: sample.risk };
        if (url.pathname !== "/ops/v1/traces/H-7016") return;
        const cursors = ["", cursorFor(1), cursorFor(3), cursorFor(5)];
        const index = cursors.indexOf(url.searchParams.get("cursor") ?? "");
        const row = frames[index];
        if (!row) return;
        seen.push(url.search);
        if (!index) attempt++;
        if (attempt === 1 && index === 1) return { json: sample.issue, status: 409 };
        if (attempt === 3 && index === 3)
          return { json: { code: "NOT_FOUND", requestId: "t39" }, status: 404 };
        return { json: { ...row, batch: { ...row.batch, entity: "issuer" } } };
      },
    );
    await button("穿透 H-7016").press("Enter");
    await expect(page.getByText(/追溯资料已变化.*原编号/)).toBeVisible();
    const order = page.getByRole("heading", { name: /客户订单\s+O-2088/ });
    await expect(order).toHaveCount(0);
    await expect(button("核查外单 H-7016")).toHaveCount(0);
    await button("刷新链路").press("Enter");
    await expect(order).toBeVisible();
    await expect(button("核查外单 H-7016")).toHaveCount(1);
    await expect(button("核查外单 H-7017")).toHaveCount(1);
    await expect(button("核查外单 H-7018")).toHaveCount(0);
    await expect(page.locator(".ops-external")).toHaveCount(3);
    await expect(page.locator(".ops-fill strong")).toHaveText(["E-418", "E-419", "E-420"]);
    await expect(page.getByText(/J-CASH-83.*IN-882/)).toBeVisible();
    await expect(page.getByText(/V-882.*IN-882/)).toBeVisible();
    await expect(page.getByText(/仅含批次摘要/)).toBeVisible();
    await expect(page.getByText(/最后可信时点.*修订 4/)).toBeVisible();
    await checkpoint("T39-trace");
    await button("刷新链路").press("Enter");
    await expect(page.getByText(/未找到匹配的授权记录/)).toBeVisible();
    await expect(order).toHaveCount(0);
    await expect(page.locator(".ops-fill")).toHaveCount(0);
    const pass = ["", ...[1, 3, 5].map((n) => `?cursor=${cursorFor(n)}`)];
    expect(seen).toEqual([...pass.slice(0, 2), ...pass, ...pass]);
    expect(errors).toEqual([]);
  });
}

import { expect, test } from "@playwright/test";
import sample from "../fixtures/operations.json" with { type: "json" };
import records from "../fixtures/operations-new.json" with { type: "json" };
import { wide } from "../opsBusiness";
import { openConsole } from "./consoleJourney";

for (const width of [390, 1280]) {
  test(`W08/W10 · ${width} px · 运营按改价人追原档，按请求号读拒绝，撤权清屏`, async ({ page }) => {
    const seen: string[] = [];
    const [adjustment, expired, stale] = records.tradeAudit.items;
    if (!adjustment) throw new Error("缺历史报价");
    const party = "client.1:HK";
    const { button, profile, checkpoint, errors } = await openConsole(
      page,
      width,
      [...wide, "CONFIG_READ", "AUDIT_READ", "RISK_READ"],
      (request, url) => {
        if (request.method() !== "GET") return;
        if (url.pathname === "/ops/v1/catalogue")
          return { json: { ...sample.catalogue, items: [], audit: [] } };
        if (url.pathname !== "/ops/v1/audit-log") return;
        const q = url.searchParams;
        if (q.get("scope") === "operations") return { json: records.auditLog };
        if (q.get("scope") !== "trading") return;
        seen.push(q.toString());
        const log = (...items: unknown[]) => ({ json: { ...records.tradeAudit, items } });
        if (
          q.get("actor") === "dealer" &&
          q.get("resourceId") === "Q100" &&
          q.get("action") === "QUOTE_ADJUSTED" &&
          q.get("party") === party
        )
          return log({ ...adjustment, trade: { ...adjustment.trade, party } });
        if (q.get("actor") === "alice" && q.get("resourceId") === "try-1" && !q.has("action"))
          return log(stale);
        return q.size === 2 ? log(expired) : undefined;
      },
    );
    await button("操作记录").press("Enter");
    await button("改价与拒绝记录").press("Enter");
    await expect(button("改价与拒绝记录")).toHaveAttribute("aria-pressed", "true");
    await expect(button("后台操作")).toHaveAttribute("aria-pressed", "false");
    const region = page.getByRole("region", { name: "历史记录" });
    const open = () => region.locator("summary").press("Enter");
    await expect(region.getByText("已拒绝")).toBeVisible();
    await open();
    await expect(region.getByText("关联编号（请求、报价或订单）")).toBeVisible();
    await expect(region.getByText("询价请求号")).toHaveCount(0);
    await page.getByLabel("操作者", { exact: true }).fill("dealer");
    await page.getByLabel("交易事件码", { exact: true }).fill("QUOTE_ADJUSTED");
    await page.getByLabel("报价号或拒绝关联号").fill("Q100");
    await page.getByLabel("目标机构", { exact: true }).fill(party);
    await button("查询记录").press("Enter");
    await expect(region.getByText("已派生报价", { exact: true })).toBeVisible();
    await open();
    for (const value of [party, "Q100", "Q101", "70070", "70050", "按授权调整该档"])
      await expect(region.getByText(value, { exact: true })).toBeVisible();
    await expect(region.getByText(/是否成交请核对原单/)).toBeVisible();
    await checkpoint("W10-dealer-quote");
    await page.getByLabel("操作者", { exact: true }).fill("alice");
    await page.getByLabel("交易事件码", { exact: true }).fill("");
    await page.getByLabel("报价号或拒绝关联号").fill("try-1");
    await page.getByLabel("目标机构", { exact: true }).fill("");
    await button("查询记录").press("Enter");
    await expect(region.getByText("已拒绝")).toBeVisible();
    await open();
    for (const value of ["询价请求号", "try-1", "行情已过期", "REJECT_QUOTE_BOOK_STALE"])
      await expect(region.getByText(value, { exact: true })).toBeVisible();
    await expect(region.getByText("70050")).toHaveCount(0);
    await checkpoint("W08-quote-refusal");
    profile.role = "ops-reader";
    profile.authorizationVersion = "4";
    profile.grants = profile.grants.filter((g) => g !== "RISK_READ");
    await page.reload();
    await button("操作记录").press("Enter");
    await expect(region.getByText("STAFF_ADMIN")).toBeVisible();
    await expect(button("改价与拒绝记录")).toHaveCount(0);
    await expect(page.getByText("try-1")).toHaveCount(0);
    expect(seen).toEqual([
      "scope=trading&limit=50",
      "scope=trading&actor=dealer&action=QUOTE_ADJUSTED&resourceId=Q100&party=client.1%3AHK&limit=50",
      "scope=trading&actor=alice&resourceId=try-1&limit=50",
    ]);
    expect(errors).toEqual([]);
  });
}

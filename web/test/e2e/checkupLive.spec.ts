import { expect, test } from "@playwright/test";
import sample from "../fixtures/checkup.json" with { type: "json" };
import operations from "../fixtures/operations.json" with { type: "json" };
import board from "../fixtures/policyboard.json" with { type: "json" };
import { openConsole } from "./consoleJourney";
import { widths } from "./opsJourney";

const grants = [
  "CHECKS_READ",
  "CONFIG_READ",
  "REGISTRY_READ",
  "BENEFICIARY_READ",
  "OPS_ALL_PARTIES",
  "OPS_ALL_ACCOUNTS",
];
const empty = { entity: "issuer", asOf: `${sample.asOf.slice(0, 23)}Z`, items: [], nextCursor: "" };
const first = { ...sample, items: sample.items.slice(0, 7), nextCursor: "rest" };
const next = { ...sample, items: sample.items.slice(7) };
for (const width of widths) {
  test(`BG06 / BG07 · ${width} · 同版体检、按项定位与法币向导`, async ({ page }) => {
    let conflict = true;
    const queries: string[] = [];
    const { profile, button, checkpoint, errors } = await openConsole(
      page,
      width,
      grants,
      (request, url) => {
        if (request.method() !== "GET") return undefined;
        if (url.pathname === "/ops/v1/catalogue")
          return { json: { ...operations.catalogue, items: [] } };
        if (url.pathname === "/ops/v1/rules") {
          const section = url.searchParams.get("section");
          const id = url.searchParams.get("id");
          if (!section || url.searchParams.get("limit") !== "50") return undefined;
          return {
            json: {
              ...board.rules,
              items: board.rules.items
                .filter((row) => row.section === section && (!id || row.resourceId === id))
                .map((row) => ({
                  ...row,
                  version: sample.settingsRevision,
                  venue: row.venue ? "spot" : "",
                })),
            },
          };
        }
        if (url.pathname === "/ops/v1/checkup") {
          queries.push(url.search);
          if (url.search === "?limit=50") return { json: first };
          if (url.search !== "?limit=50&cursor=rest") return undefined;
          if (conflict)
            return { status: 409, json: { code: "VERSION_CONFLICT", requestId: "R-98" } };
          return { json: next };
        }
        if (url.pathname === "/ops/v1/externals" && url.searchParams.get("id") === "orphan")
          return { json: empty };
        if (
          url.pathname === "/ops/v1/recipients" &&
          url.searchParams.get("ownerKind") === "CUSTOMER" &&
          url.searchParams.get("party") === "client"
        )
          return { json: empty };
        return undefined;
      },
    );
    await button("体检结果").press("Enter");
    await expect(page.getByRole("alert")).toContainText("未取得完整的同版体检");
    await expect(page.getByText("红项清零", { exact: true })).toHaveCount(0);
    conflict = false;
    await button("重新体检").press("Enter");
    const findings = page.getByRole("list", { name: "体检明细" });
    await expect(findings.getByRole("listitem")).toHaveCount(12);
    expect(queries).toEqual([
      "?limit=50",
      "?limit=50&cursor=rest",
      "?limit=50",
      "?limit=50&cursor=rest",
    ]);
    await button("红项").press("Space");
    await expect(findings.getByRole("listitem")).toHaveCount(7);
    await checkpoint("BG06-alert");
    await button(/前往外部账户，外部/).press("Enter");
    await expect(button("清除限定编号 orphan")).toBeVisible();
    await button("返回体检结果").press("Enter");
    await expect(button("红项")).toHaveAttribute("aria-pressed", "true");
    await button(/前往全局与业务开关，缺少本版/).press("Enter");
    await expect(page.getByLabel("配置类别")).toHaveValue("settings");
    await expect(button(/锚定汇率/)).toBeVisible();
    await button("返回体检结果").press("Enter");
    await expect(button("红项")).toHaveAttribute("aria-pressed", "true");
    await button(/前往敞口和止损，双向持仓上限/).press("Enter");
    await expect(page.getByLabel("配置类别")).toHaveValue("risk");
    await expect(page.getByText(/来自体检结果.*BTC\/USDT/)).toBeVisible();
    await button(/多头数量上限/).press("Space");
    await expect(page.getByText(/当前参数只可查阅/)).toBeVisible();
    await expect(page.getByLabel("新值")).toHaveCount(0);
    await checkpoint("BG06-position");
    await button("返回体检结果").press("Enter");
    await button("黄项").press("Enter");
    await expect(findings.getByRole("listitem")).toHaveCount(5);
    await button(/前往收款白名单/).press("Enter");
    await expect(page.getByLabel("客户机构编号")).toHaveValue("client");
    await button("配置向导").press("Enter");
    await button("新开法币").press("Enter");
    await expect(page.getByText(/完成 PAIR-07/)).toBeVisible();
    await checkpoint("BG07-fiat");
    await button("前往全局与业务开关").press("Enter");
    await expect(page.getByRole("heading", { name: "开关和参数" })).toBeVisible();
    await expect(page.getByLabel("配置类别")).toHaveValue("settings");
    await button("返回配置向导").press("Enter");
    await expect(button("新开法币")).toHaveAttribute("aria-pressed", "true");
    await button("前往体检结果").press("Enter");
    await expect(findings.getByRole("listitem")).toHaveCount(12);
    profile.role = "ops-reader";
    await page.reload();
    await button("体检结果").press("Enter");
    await expect(findings.getByRole("listitem")).toHaveCount(12);
    await button(/前往场所与时段，场所费率/).press("Enter");
    await expect(page.getByLabel("配置类别")).toHaveValue("venues");
    await expect(button(/场所手续费率/)).toBeVisible();
    await button("返回体检结果").press("Enter");
    await expect(findings.getByRole("listitem")).toHaveCount(12);
    profile.grants = profile.grants.filter((grant) => grant !== "OPS_ALL_PARTIES");
    await page.reload();
    await expect(button("对手方管理")).toBeVisible();
    await expect(button("体检结果")).toHaveCount(0);
    await expect(button("配置向导")).toHaveCount(0);
    expect(errors).toEqual([]);
  });
}

import { expect, test } from "@playwright/test";
import diagnostics from "../fixtures/checkup.json" with { type: "json" };
import operations from "../fixtures/operations.json" with { type: "json" };
import sample from "../fixtures/policyboard.json" with { type: "json" };
import { grants, item } from "../policyExamples";
import { openConsole } from "./consoleJourney";
import { widths } from "./opsJourney";

const check = diagnostics.items.find((row) => row.code === "NO_ROUTE");
const anchor = diagnostics.items.find((row) => row.code === "ANCHOR_RATE");
if (!check || !anchor) throw Error();
const alerts = Array.from({ length: 25 }, (_, i) => ({
  ...anchor,
  id: `C-${i.toString(16).padStart(32, "0")}`,
}));
const report = {
  ...diagnostics,
  settingsRevision: "1",
  red: 26,
  yellow: 0,
  items: [...alerts, { ...check, subject: "client", pair: "BTC/USDT", instrument: "BTC/USDT" }],
};
const channel = item("VENUE_ENABLED"),
  source = item("SOURCE_ENABLED"),
  pair = sample["active-pairs"];
const segment = { ...sample.rules, asOf: pair.asOf };
const active = pair.items.map((row) => ({
  ...row,
  blocked: true,
  legs: row.legs.map((leg) => ({ ...leg, blocked: true, venues: [] })),
}));
for (const width of widths) {
  test(`BG06 · ${width} px · 跨页定位报价腿、通道与场所，版本冲突不转入其他客户`, async ({
    page,
  }) => {
    test.setTimeout(60000);
    let outdated = true;
    const queries: string[] = [];
    const { button, errors, checkpoint } = await openConsole(
      page,
      width,
      [...grants, "CHECKS_READ", "BENEFICIARY_READ", source.resourceId],
      (req, url) => {
        if (req.method() !== "GET") return undefined;
        const { pathname, searchParams: q } = url;
        if (pathname === "/ops/v1/catalogue")
          return { json: { ...operations.catalogue, items: [] } };
        if (pathname === "/ops/v1/checkup") return { json: report };
        if (pathname === "/ops/v1/active-pairs") {
          if (q.get("cursor") === "second") return { json: { ...pair, items: active } };
          return {
            json: {
              ...pair,
              items: active.map((row) => ({ ...row, subject: "another" })),
              nextCursor: "second",
            },
          };
        }
        if (pathname !== "/ops/v1/rules" || q.get("limit") !== "50") return undefined;
        queries.push(url.search);
        const id = q.get("id");
        if (q.get("section") === "settings") {
          if (id === channel.resourceId) return { json: { ...segment, items: [channel] } };
          if (q.get("cursor") === "more") {
            if (outdated)
              return { status: 409, json: { code: "VERSION_CONFLICT", requestId: "later" } };
            return { json: { ...segment, items: [channel] } };
          }
          return {
            json: {
              ...segment,
              nextCursor: "more",
              items: [
                {
                  ...channel,
                  party: "another",
                  resourceId: "VENUE_ENABLED-111111111111111111111111",
                },
              ],
            },
          };
        }
        if (q.get("section") === "venues" && (!id || id === source.resourceId))
          return { json: { ...segment, items: [source] } };
        return undefined;
      },
    );
    const press = (name: string | RegExp) => button(name).press("Enter");
    await press("体检结果");
    await press("红项");
    await press("下一页");
    await expect(page.getByText("26–26 / 26")).toBeVisible();
    await press(/前往在用币对/);
    await expect(page.getByRole("article")).toHaveCount(1);
    await expect(page.getByText(/another/)).toHaveCount(0);
    await press("核对 BTC/USDT 通道");
    await expect(page.getByRole("alert")).toContainText("未能确认相同版本");
    await expect(page.getByRole("article")).toHaveCount(0);
    expect(queries).toEqual([
      "?section=settings&limit=50",
      "?section=settings&limit=50&cursor=more",
    ]);
    outdated = false;
    await press("重新读取");
    await expect(page.getByRole("article")).toHaveCount(1);
    await expect(page.getByText(/another/)).toHaveCount(0);
    await press(/客户场所开关/);
    await expect(page.getByText(channel.resourceId, { exact: true })).toBeVisible();
    expect(queries.at(-1)).toBe(`?section=settings&id=${channel.resourceId}&limit=50`);
    await checkpoint("BG06-route");
    await press("核对此通道的场所源和时段");
    await press(/场所开关.*资金敏感/);
    await expect(page.getByText(source.resourceId, { exact: true })).toBeVisible();
    await expect(page.getByText(/当前参数只可查阅/)).toBeVisible();
    await expect(page.getByLabel("新值")).toHaveCount(0);
    await checkpoint("BG06-source");
    await press("返回开关和参数");
    await expect(button(/客户场所开关/)).toBeVisible();
    await press("返回在用币对");
    await expect(button("核对 BTC/USDT 通道")).toBeVisible();
    await press("返回体检结果");
    await expect(button("红项")).toHaveAttribute("aria-pressed", "true");
    await expect(page.getByText("26–26 / 26")).toBeVisible();
    await expect(button(/前往在用币对/)).toBeFocused();
    expect(errors).toEqual([]);
  });
}

const brokenBook = {
  ...check,
  code: "BOOK_INVALID",
  party: "client",
  subject: "client",
  pair: "BTC/USDT",
  instrument: "BTC/USDT",
  venue: "alpha",
  description: "当前启用场所的盘口无效，可能导致整笔报价被拒绝",
};
for (const width of widths) {
  test(`BG06 · ${width} px · 坏档保留健康备路，核对原客户和币对后返回体检`, async ({ page }) => {
    const { button, errors, checkpoint } = await openConsole(
      page,
      width,
      [...grants, "CHECKS_READ", "BENEFICIARY_READ"],
      (req, url) => {
        if (req.method() !== "GET") return undefined;
        if (url.pathname === "/ops/v1/catalogue")
          return { json: { ...operations.catalogue, items: [] } };
        if (url.pathname === "/ops/v1/checkup")
          return { json: { ...report, red: 1, items: [brokenBook] } };
        if (url.pathname === "/ops/v1/active-pairs")
          return {
            json: {
              ...pair,
              items: [
                { ...pair.items[0], party: "another" },
                {
                  ...pair.items[0],
                  blocked: true,
                  bookInvalid: true,
                  legs: [
                    { instrument: "BTC/USDT", venues: ["beta"], blocked: true, bookInvalid: true },
                  ],
                },
              ],
            },
          };
        return undefined;
      },
    );
    await button("体检结果").press("Enter");
    await expect(page.getByText(brokenBook.description)).toBeVisible();
    await button(/前往在用币对/).press("Enter");
    await expect(page.getByRole("article")).toHaveCount(1);
    await expect(page.getByText(/another/)).toHaveCount(0);
    await expect(page.getByText("盘口异常，报价受阻")).toBeVisible();
    await expect(page.getByText(/至少一侧有可用深度/)).toContainText("询价时复核");
    await expect(page.getByText(/即使还有其他场所/)).toBeVisible();
    await expect(page.getByRole("article")).toContainText("通过检查的场所　beta");
    await expect(page.getByText(/该腿无可用场所|配置可用/)).toHaveCount(0);
    await checkpoint("BG06-book-invalid");
    await button("返回体检结果").press("Enter");
    await expect(button(/前往在用币对/)).toBeFocused();
    expect(errors).toEqual([]);
  });
}

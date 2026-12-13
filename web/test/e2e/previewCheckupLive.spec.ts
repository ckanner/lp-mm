import { expect, test } from "@playwright/test";
import { banks, grants } from "../anchorExamples";
import sample from "../fixtures/checkup.json" with { type: "json" };
import anchors from "../fixtures/checkup-anchors.json" with { type: "json" };
import operations from "../fixtures/operations.json" with { type: "json" };
import { openConsole } from "./consoleJourney";

// Synthetic HTTP envelopes. Keep the unrelated yellow finding visible in both modes.
function item(code: string) {
  const row = sample.items.find((entry) => entry.code === code);
  if (!row) throw Error(code);
  return row;
}
const disabled = {
  ...anchors.fiat,
  pair: "BTC/EUR",
  currency: "EUR",
  revision: sample.revision,
  asOf: sample.asOf,
};
const limit = item("CUSTOMER_LIMIT");
const current = { ...sample, red: 1, yellow: 1, items: [disabled, limit] };
const revision = "f".repeat(64);
const preview = {
  ...current,
  simulatedCurrency: "EUR",
  revision,
  red: 3,
  items: [
    item("FIAT_BANK"),
    item("MISSING_SPREAD"),
    { ...item("NO_ROUTE"), party: "second" },
    limit,
  ].map((row) => ({ ...row, revision })),
};
const now = "?limit=50",
  eur = `${now}&currency=EUR`,
  rest = `${eur}&cursor=next`;
const yen = `${now}&currency=JPY`;

for (const width of [390, 1280]) {
  test(`BG06/07 · ${width} px · 模拟法币两页同版、定位再返、失效回现状，全程只读`, async ({
    page,
  }) => {
    let conflict = true;
    const queries: string[] = [];
    const { profile, button, errors, checkpoint } = await openConsole(
      page,
      width,
      grants,
      (request, url) => {
        if (request.method() !== "GET" || request.postData() !== null) return undefined;
        const { pathname, search } = url;
        if (pathname === "/ops/v1/catalogue")
          return { json: { ...operations.catalogue, items: [] } };
        if (pathname === "/ops/v1/externals" && search === "?kind=BANK&limit=10") {
          queries.push("bank");
          return { json: { ...banks, items: [] } };
        }
        if (pathname !== "/ops/v1/checkup") return undefined;
        queries.push(search);
        if (search === now) return { json: current };
        if (search === eur)
          return { json: { ...preview, items: preview.items.slice(0, 2), nextCursor: "next" } };
        if (search === rest)
          return conflict
            ? { status: 409, json: { code: "VERSION_CONFLICT", requestId: "conflict-1" } }
            : { json: { ...preview, items: preview.items.slice(2) } };
        if (search === yen)
          return { status: 422, json: { code: "INVALID_CONFIG", requestId: "changed-1" } };
        return undefined;
      },
    );
    const mode = page.getByRole("combobox", { name: "体检范围" });
    const details = page.getByRole("list", { name: "体检明细" });
    const press = (name: string | RegExp) => button(name).press("Enter");
    await press("体检结果");
    await expect(details.getByText(disabled.description)).toBeVisible();
    await expect(mode).toHaveValue("");
    await expect(mode.getByRole("option")).toHaveText([
      "现状体检",
      "EUR · 模拟启用",
      "JPY · 模拟启用",
    ]);
    await mode.press("e");
    await expect(page.getByRole("heading", { name: "模拟启用 EUR" })).toBeVisible();
    await expect(page.getByRole("alert")).toContainText("返回现状");
    await expect(details).toHaveCount(0);
    await expect(page.getByText("核对快照编号")).toHaveCount(0);
    expect(queries).toEqual([now, eur, rest]);
    conflict = false;
    await press("重新体检");
    await expect(details.getByRole("listitem")).toHaveCount(4);
    await expect(page.getByText(/未更改开关.*不授予开通权限/)).toBeVisible();
    await expect(page.getByText(/红项 3.*黄项 1/)).toBeVisible();
    await expect(page.getByText(/配置版本 12/)).toBeVisible();
    await expect(page.locator(".check-head time")).toHaveAttribute("datetime", sample.asOf);
    await expect(page.getByText(disabled.description)).toHaveCount(0);
    await expect(details.getByText(/客户 client.*BTC\/EUR/)).toBeVisible();
    await expect(details.getByText(/客户 second.*EUR\/USD/)).toBeVisible();
    await expect(details.getByText(limit.description)).toBeVisible();
    await page.getByText("核对快照编号").press("Enter");
    await expect(page.getByText(revision)).toBeVisible();
    await checkpoint("BG06-preview");
    await button("红项").press("Space");
    await expect(details.getByRole("listitem")).toHaveCount(3);
    const jump = /前往外部账户，模拟启用 EUR.*币种 EUR/;
    await press(jump);
    await expect(page.getByText(/来自体检结果.*模拟启用 EUR/)).toBeVisible();
    await expect(page.getByText(/请核对 EUR 收付款绑定/)).toBeVisible();
    await expect(button("新增外部账户")).toHaveCount(0);
    await press("返回体检结果");
    await expect(button(jump)).toBeFocused();
    await expect(mode).toHaveValue("EUR");
    await expect(button("红项")).toHaveAttribute("aria-pressed", "true");
    await mode.press("j");
    await expect(page.getByRole("heading", { name: "模拟启用 JPY" })).toBeVisible();
    await expect(page.getByRole("alert")).toContainText("返回现状");
    await expect(details).toHaveCount(0);
    await expect(page.getByText(revision)).toHaveCount(0);
    await checkpoint("BG06-preview-expired");
    await press("返回现状");
    await expect(mode).toHaveValue("");
    await expect(button("全部")).toHaveAttribute("aria-pressed", "true");
    await expect(details.getByRole("listitem")).toHaveCount(2);
    await expect(details.getByText(disabled.description)).toBeVisible();
    await expect(page.getByRole("heading", { name: /模拟启用/ })).toHaveCount(0);
    profile.grants = profile.grants.filter((grant) => grant !== "OPS_ALL_ACCOUNTS");
    await page.reload();
    await expect(button("对手方管理")).toBeVisible();
    await expect(button("体检结果")).toHaveCount(0);
    await expect(mode).toHaveCount(0);
    expect(queries).toEqual([now, eur, rest, eur, rest, "bank", eur, rest, yen, now]);
    expect(errors).toEqual([]);
  });
}

test("BG06 · 模拟未配置的币种，按法币向导核对现状，再回模拟目标", async ({ page }) => {
  const calls: string[] = [];
  const { button, errors } = await openConsole(page, 390, grants, (request, url) => {
    if (request.method() !== "GET") return undefined;
    if (url.pathname === "/ops/v1/catalogue")
      return { json: { ...operations.catalogue, items: [] } };
    if (url.pathname === "/ops/v1/rules" && url.search === "?section=pairs&limit=50") {
      calls.push(url.search);
      return { json: { asOf: sample.asOf, revision: sample.revision, items: [], nextCursor: "" } };
    }
    if (url.pathname !== "/ops/v1/checkup") return undefined;
    calls.push(url.search);
    if (url.search === now)
      return { json: { ...sample, complete: true, red: 0, yellow: 0, items: [] } };
    if (url.search !== yen) return undefined;
    const missing = {
      id: `C-${"a".repeat(32)}`,
      description: "该法币没有可检查的启用产品",
      severity: "RED",
      code: "NO_ROUTE",
      section: "pairs",
      resourceId: "",
      currency: "JPY",
      revision,
      asOf: sample.asOf,
    };
    return {
      json: { ...sample, simulatedCurrency: "JPY", revision, red: 1, yellow: 0, items: [missing] },
    };
  });
  await button("体检结果").press("Enter");
  const mode = page.getByRole("combobox", { name: "体检范围" });
  await mode.press("j");
  const jump = /前往客户币对，模拟启用 JPY.*币种 JPY/;
  await button(jump).press("Enter");
  await expect(page.getByText(/仅列出以 JPY 计价的获批首配组合/)).toBeVisible();
  await button("按新开法币向导核对").press("Enter");
  await expect(button("新开法币")).toHaveAttribute("aria-pressed", "true");
  await expect(page.getByText("现状体检", { exact: true })).toBeVisible();
  await expect(page.getByText("红项清零")).toBeVisible();
  await button("前往体检结果").press("Enter");
  await expect(mode).toHaveValue("");
  await button("返回配置向导").press("Enter");
  await expect(button("新开法币")).toHaveAttribute("aria-pressed", "true");
  await button("返回体检结果").press("Enter");
  await expect(button(jump)).toBeFocused();
  await expect(mode).toHaveValue("JPY");
  expect(calls).toEqual([now, yen, "?section=pairs&limit=50", now, now, now, yen]);
  expect(errors).toEqual([]);
});

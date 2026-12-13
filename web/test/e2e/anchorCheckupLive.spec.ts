import { expect, test } from "@playwright/test";
import { banks, eur, grants, report, rules, terms, usd } from "../anchorExamples";
import diagnostics from "../fixtures/checkup-anchors.json" with { type: "json" };
import operations from "../fixtures/operations.json" with { type: "json" };
import { openConsole } from "./consoleJourney";
import { widths } from "./opsJourney";

for (const width of widths) {
  test(`BG06 · ${width} px · 锚定批准条款、法币停用与银行覆盖分别按原对象核对`, async ({
    page,
  }) => {
    test.setTimeout(60000);
    let finding: keyof typeof diagnostics = "terms";
    let conflict = true;
    let missing = true;
    const queries: string[] = [];
    const { profile, button, checkpoint, errors } = await openConsole(
      page,
      width,
      [...grants, "EXTERNAL_MANAGE", "BANK_REVEAL"],
      (request, url) => {
        if (request.method() !== "GET") return undefined;
        const { pathname, search } = url;
        if (pathname === "/ops/v1/catalogue")
          return { json: { ...operations.catalogue, items: [] } };
        if (pathname === "/ops/v1/checkup" && search === "?limit=50")
          return { json: report(finding) };
        if (pathname === "/ops/v1/externals" && search === "?kind=BANK&limit=10")
          return { json: banks };
        if (pathname !== "/ops/v1/rules") return undefined;
        queries.push(search);
        if (search === "?section=settings&limit=50")
          return { json: { ...rules, items: [eur, terms[0]], nextCursor: "more" } };
        if (search === "?section=settings&limit=50&cursor=more") {
          if (conflict)
            return { status: 409, json: { code: "VERSION_CONFLICT", requestId: "R-44" } };
          return { json: { ...rules, items: missing ? terms.slice(1) : [...terms.slice(1), usd] } };
        }
        if (search === `?section=settings&id=${usd.resourceId}&limit=50`)
          return { json: { ...rules, items: [usd] } };
        return undefined;
      },
    );
    const press = (name: string | RegExp) => button(name).press("Enter");
    const rows = page.getByRole("article");
    const launch = /前往全局与业务开关，币对的锚定授权/;
    await press("体检结果");
    await press("红项");
    await press(launch);
    await expect(page.getByRole("alert")).toContainText("未能确认相同版本");
    await expect(rows).toHaveCount(0);
    conflict = false;
    await press("重新读取");
    await expect(rows).toHaveCount(3);
    for (const row of terms) await expect(page.getByText(row.name, { exact: true })).toBeVisible();
    await expect(page.getByText("法币开关", { exact: true })).toHaveCount(0);
    await expect(page.getByLabel("配置类别")).toBeDisabled();
    await expect(page.getByText(/来自体检结果.*客户 client.*BTC\/USD/)).toBeVisible();
    await checkpoint("BG06-anchor");
    await press("返回体检结果");
    await expect(button(launch)).toBeFocused();
    await expect(button("红项")).toHaveAttribute("aria-pressed", "true");

    finding = "fiat";
    await press("重新体检");
    await expect(page.getByText(/原体检项已变化/)).toBeVisible();
    const fiat = /前往全局与业务开关.*BTC\/USD.*币种 USD/;
    await press(fiat);
    await expect(page.getByText(/未找到与原对象精确匹配/)).toBeVisible();
    await expect(rows).toHaveCount(0);
    missing = false;
    await press("重新读取");
    await expect(rows).toHaveCount(1);
    await press(/法币开关.*标的 USD/);
    await expect(page.getByText(usd.resourceId, { exact: true })).toBeVisible();
    await expect(page.getByText(/当前参数只可查阅/)).toBeVisible();
    await expect(page.getByLabel("新值")).toHaveCount(0);
    await expect(page.getByText("标的 EUR", { exact: true })).toHaveCount(0);
    await checkpoint("BG06-fiat-switch");
    expect(queries.at(-1)).toBe(`?section=settings&id=${usd.resourceId}&limit=50`);
    await press("返回体检结果");
    await expect(button(fiat)).toBeFocused();

    finding = "bank";
    await press("重新体检");
    const bank = /前往外部账户，当前已有同币种银行户/;
    await press(bank);
    await expect(page.getByText(/请核实报价批准版.*无需重复开户/)).toBeVisible();
    await expect(page.getByText(/USD only in name/)).toHaveCount(0);
    await expect(button("新增外部账户")).toHaveCount(0);
    const category = page.getByRole("combobox", { name: "类别", exact: true });
    await expect(category).toHaveValue("BANK");
    await expect(category.getByRole("option")).toHaveCount(1);
    await press(/Regional/);
    await expect(page.getByText("外部账户编号", { exact: true })).toBeVisible();
    await expect(page.getByRole("combobox", { name: "账户操作" })).toHaveCount(0);
    await expect(page.getByRole("option", { name: "查看完整银行账号" })).toHaveCount(0);
    await expect(page.getByLabel("操作原因")).toHaveCount(0);
    await checkpoint("BG06-fiat-bank");
    await press("返回体检结果");
    await expect(button(bank)).toBeFocused();
    profile.grants = profile.grants.filter((grant) => grant !== "CHECKS_READ");
    await page.reload();
    await expect(button("对手方管理")).toBeVisible();
    await expect(button("体检结果")).toHaveCount(0);
    await expect(page.getByText(diagnostics.bank.description)).toHaveCount(0);
    expect(errors).toEqual([]);
  });
}

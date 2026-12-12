import { expect, test } from "@playwright/test";
import { openOperations, origin, reviewOperations, widths } from "./opsJourney";

for (const width of widths) {
  test(`内网运营 · ${width} px · 权限、并发改版、原操作查询、审计和撤权`, async ({
    page,
  }, info) => {
    const { button, detail, errors, size } = await openOperations(page, width);
    await info.attach("运营入口脚本 gzip 字节", { body: String(size), contentType: "text/plain" });
    const menu = page.getByRole("navigation", { name: "运营六模块" });
    await expect(menu.getByRole("button")).toHaveCount(6);
    const next = page.getByLabel("下次保存结果");
    async function edit(value: string) {
      await button("编辑配置").press("Enter");
      const field = page.getByLabel("机构授信上限（USD）");
      await field.fill("1e7");
      await expect(button("核对变更")).toBeDisabled();
      await field.fill(value);
      await page.getByLabel("变更原因").fill("季度授信复审");
      await button("核对变更").press("Enter");
      await expect(page.getByRole("region", { name: "核对变更" })).toContainText("季度授信复审");
    }
    await next.selectOption("concurrent");
    await edit("2750000.00");
    await reviewOperations(page, width, "confirm");
    await button("确认保存").click();
    await expect(page.getByText(/版本冲突/)).toBeVisible();
    await expect(detail).toContainText("2,200,000.00 USD");
    await expect(detail).not.toContainText("2,750,000.00 USD");
    await next.selectOption("lost");
    await edit("2700000.00");
    await button("确认保存").press("Enter");
    await expect(button("确认保存")).toBeDisabled();
    await expect(button("价格梯")).toBeDisabled();
    await button("查询原操作").press("Enter");
    await expect(detail).toContainText("2,700,000.00 USD");
    const op = (await page.getByText(/已生效。操作号/).textContent())?.split(" ").at(-1);
    if (!op) throw Error("缺少操作号");
    await button("价格梯").click();
    await expect(detail).toContainText("加权成本");
    await expect(button("编辑配置")).toHaveCount(0);
    await page.getByRole("searchbox", { name: "操作号" }).fill(op);
    await page.locator("summary").filter({ hasText: op }).press("Enter");
    const audit = page.getByRole("region", { name: "变更审计" });
    await expect(audit.getByText("季度授信复审")).toBeVisible();
    await expect(audit).toContainText("2,200,000.00 USD");
    await expect(audit).toContainText("2,700,000.00 USD");
    await reviewOperations(page, width, "audit");
    await button("币对管理").press("Enter");
    await button(/RLUSD/).click();
    await expect(button("编辑配置")).toBeDisabled();
    await expect(detail).toContainText("缺少独立价格源");
    await reviewOperations(page, width, "disabled");
    await button("各项配置").click();
    await button(/预警策略/).click();
    await next.selectOption("revoked");
    await button("编辑配置").click();
    await page.getByLabel("额度临近线（%）").fill("90");
    await page.getByLabel("变更原因").fill("调整预警比例");
    await button("核对变更").click();
    await button("确认保存").click();
    await expect(page.getByText(/权限已被撤销/)).toBeVisible();
    await expect(button("编辑配置")).toHaveCount(0);
    await expect(detail).toContainText("80 %");
    await page.getByRole("link", { name: "只读样例" }).click();
    for (const name of ["对手方管理", "各项配置", "价格梯", "敞口", "币对管理", "持仓管理"]) {
      await button(name).press("Enter");
      await expect(page.getByRole("heading", { name, exact: true })).toBeVisible();
      await expect(button(/编辑配置|核对变更|确认保存|发起转账|代客成交/)).toHaveCount(0);
    }
    await page.goto(`${origin}/?sample=customer&role=operator`);
    await expect(page.getByRole("heading", { name: "无权访问内网运营" })).toBeVisible();
    await expect(menu).toHaveCount(0);
    expect(errors).toEqual([]);
  });
}

import { readFile } from "node:fs/promises";
import { AxeBuilder } from "@axe-core/playwright";
import { expect, test } from "@playwright/test";
import { widths } from "./opsJourney";

const origin = "http://127.0.0.1:4175";
for (const width of widths) {
  test(`正式客户 · ${width} px · 真实 HTTP 适配、原单未知恢复、客户只读下载与撤权`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 900 });
    const errors: string[] = [];
    const token = "A".repeat(43);
    let role = "customer",
      id = "",
      inquiries = 0,
      posts = 0,
      queries = 0,
      deny = false;
    const receipt = () => ({
      orderId: "O71",
      clientOrderId: id,
      fillId: "F71",
      quoteId: "Q71",
      pair: "BTC/USDT",
      side: "BUY",
      quantity: "0.10",
      price: "70090.00",
      amount: "7009.00",
      filledAt: "2026-12-12T13:00:00.000Z",
      usedQuantity: "0.10",
      remainingQuantity: "0.00",
      remainingLevels: [],
      revision: "2",
    });
    page.on("pageerror", (e) => errors.push(e.message));
    await page.route("**/*", (route) => {
      const req = route.request(),
        url = new URL(req.url()),
        headers = req.headers();
      if (url.origin !== origin || /Sample|Operations|demo/.test(url.pathname)) {
        errors.push("跨站或离线模块");
        return route.abort();
      }
      if (!["xhr", "fetch"].includes(req.resourceType())) return route.continue();
      const path = url.pathname;
      if (path === "/v1/session" && req.method() === "GET")
        return route.fulfill({
          json: {
            role,
            organization: "O",
            principal: "C",
            account: "A",
            authorizationVersion: "1",
            csrf: token,
            expiresAt: new Date(Date.now() + 600000).toISOString(),
            grants: [],
            tradingLead: false,
            accounts: [{ id: "A", name: "授权客户甲", internal: false }],
          },
        });
      if (headers["x-account-id"] !== "A") errors.push("账户不符");
      if (req.method() === "POST" && headers["x-csrf-token"] !== token) errors.push("CSRF 缺失");
      if (deny) return route.fulfill({ status: 403, json: { code: "FORBIDDEN", requestId: "X" } });
      if (path === "/v1/pairs")
        return route.fulfill({
          json: {
            items: [
              { base: "BTC", counter: "USDT", precision: { quantity: 8, price: 2, amount: 2 } },
            ],
          },
        });
      if (path === "/v1/quotes" && req.method() === "POST") {
        if (
          JSON.stringify(req.postDataJSON()) !== JSON.stringify({ pair: "BTC/USDT", side: "BUY" })
        )
          errors.push("报价字段不符");
        if (++inquiries === 1)
          return route.fulfill({ status: 422, json: { code: "NO_QUOTE", requestId: "try-1" } });
        return route.fulfill({
          json: {
            quoteId: "Q71",
            pair: "BTC/USDT",
            side: "BUY",
            serverTime: new Date().toISOString(),
            expiresAt: new Date(Date.now() + 30000).toISOString(),
            usedQuantity: "0.00",
            remainingQuantity: "0.10",
            maxQuantity: "0.10",
            levels: [{ quantity: "0.10", price: "70090.00" }],
            revision: "1",
          },
        });
      }
      if (path === "/v1/orders" && req.method() === "POST") {
        posts++;
        const data = req.postDataJSON();
        id = data.clientOrderId;
        if (
          data.quoteId !== "Q71" ||
          data.quantity !== "0.10" ||
          data.seenPrice !== "70090.00" ||
          Object.keys(data).length !== 4
        )
          errors.push("订单字段不符");
        return route.abort("timedout");
      }
      if (path === `/v1/orders/by-client-id/${id}` && req.method() === "GET") {
        queries++;
        return queries === 1
          ? route.fulfill({ status: 404, json: { code: "NOT_FOUND", requestId: "N" } })
          : route.fulfill({ json: receipt() });
      }
      if (path === "/v1/orders" && req.method() === "GET")
        return route.fulfill({ json: { items: [receipt()], nextCursor: "" } });
      if (path === "/v1/orders/O71") return route.fulfill({ json: receipt() });
      if (path === "/v1/orders/O71/confirmation")
        return route.fulfill({
          contentType: "text/csv; charset=utf-8",
          body: `orderId,clientOrderId,fillId,quoteId,pair,side,quantity,price,amount,filledAt\r\nO71,${id},F71,Q71,BTC/USDT,BUY,0.10,70090.00,7009.00,2026-12-12T13:00:00.000Z\r\n`,
        });
      errors.push(path);
      return route.abort();
    });
    const button = (name: string | RegExp) => page.getByRole("button", { name });
    const desk = page.locator("main");
    await page.goto(`${origin}/app?sample=dealer`);
    await button("获取报价").press("Enter");
    const alert = page.getByRole("alert").filter({ hasText: "询价请求号" });
    await expect(alert).toContainText("暂时无法报价，请稍后重试。");
    await expect(alert.getByText("try-1", { exact: true })).toBeVisible();
    await expect(desk).not.toContainText(/行情已过期|QUOTE_BOOK_STALE/);
    expect([inquiries, posts]).toEqual([1, 0]);
    await button("获取报价").press("Enter");
    await expect(button(/按档买入/)).toBeEnabled();
    await expect(page.getByText("try-1", { exact: true })).toHaveCount(0);
    expect(inquiries).toBe(2);
    expect(posts).toBe(0);
    await expect(desk).not.toContainText(/成本|点差|内部|评级|对冲|模拟/);
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(
      true,
    );
    if (width === 390 || width === 1280) {
      await page.screenshot({ path: `artifacts/browser/live-client-${width}.png`, fullPage: true });
      const report = await new AxeBuilder({ page })
        .withTags(["wcag2a", "wcag2aa", "wcag21aa", "wcag22aa"])
        .analyze();
      expect(report.violations.map((v) => v.id)).toEqual([]);
    }
    await button(/按档买入/).press("Enter");
    await expect(button("查询原单")).toBeVisible();
    expect(id).toMatch(/^[A-Za-z0-9_-]{1,64}$/);
    await page.reload();
    await expect(desk).toContainText(id);
    await button("查询原单").press("Enter");
    await expect(button("查询原单")).toBeEnabled();
    await expect(button(/获取报价|按档买入|重新询价/)).toHaveCount(0);
    await button("查询原单").click();
    await expect(desk).toContainText("7,009.00 USDT");
    expect(posts).toBe(1);
    expect(queries).toBe(2);
    role = "platform-reader";
    await page.reload();
    await button("O71").click();
    await expect(button("深度下单")).toHaveCount(0);
    const download = page.waitForEvent("download");
    await button(/下载确认单/).press("Enter");
    const file = await download;
    expect(file.suggestedFilename()).toBe("confirmation-O71.csv");
    expect(await readFile(await file.path(), "utf8")).toContain(`O71,${id},F71,Q71`);
    deny = true;
    await button("筛选").click();
    await expect(button("登录")).toBeVisible();
    await expect(page.getByText("授权客户甲")).toHaveCount(0);
    expect(errors).toEqual([]);
  });
}

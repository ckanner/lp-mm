import { AxeBuilder } from "@axe-core/playwright";
import { expect, test } from "@playwright/test";
import { halt, ladder, risk, running, stamp } from "../dealerSample";
import { depth } from "../marketSample";
import { widths } from "./opsJourney";

const origin = "http://127.0.0.1:4175";
for (const width of widths) {
  test(`正式交易员 · ${width} px · 代客改价、自营隔离、风险快照与停发原号恢复`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 900 });
    const errors: string[] = [];
    const token = "A".repeat(43);
    const profile = {
      role: "dealer",
      organization: "O",
      principal: "TRAD7",
      account: "",
      authorizationVersion: "4",
      csrf: token,
      expiresAt: new Date(Date.now() + 600000).toISOString(),
      grants: ["RISK_READ"],
      tradingLead: false,
      accounts: [
        { id: "A", name: "远岸贸易", internal: false },
        { id: "I", name: "自营一组", internal: true },
      ],
    };
    const quote = {
      quoteId: "Q71",
      pair: "BTC/USDT",
      side: "BUY",
      ...stamp(),
      usedQuantity: "0.00",
      remainingQuantity: "0.10",
      maxQuantity: "0.10",
      levels: [{ quantity: "0.10", price: "70090.00" }],
      revision: "1",
    };
    let depthSource = "binance";
    let commandId = "",
      posts = 0,
      queries = 0,
      drained = false,
      manual = 0,
      checks = 0,
      orders = 0,
      target = "A";
    page.on("pageerror", (e) => errors.push(e.message));
    await page.route("**/*", (route) => {
      const req = route.request(),
        url = new URL(req.url()),
        headers = req.headers(),
        isPost = req.method() === "POST";
      if (url.origin !== origin || /Sample|Operations|demo/.test(url.pathname)) {
        errors.push("跨站或演示模块");
        return route.abort();
      }
      if (!["xhr", "fetch"].includes(req.resourceType())) return route.continue();
      const path = url.pathname;
      if (path !== "/v1/session" && headers["x-csrf-token"] !== token) errors.push("CSRF 缺失");
      if (path === "/v1/session" && !isPost) return route.fulfill({ json: profile });
      if (path === "/v1/trader/depth" && req.method() === "GET") {
        if (headers["x-account-id"] || url.search) errors.push("场所行情混入主体或查询条件");
        if (!depthSource) return route.fulfill({ status: 422, json: { code: "NO_QUOTE" } });
        const book = depth(depthSource);
        if (depthSource === "bitstamp") {
          book.bids = [{ price: "69995.00", quantity: "0.012345678912345678" }];
        }
        return route.fulfill({ json: book });
      }
      if (
        ["/v1/trader/halt", "/v1/trader/control", "/v1/trader/positions"].some(
          (item) => path === item || path.startsWith(`${item}/`),
        )
      ) {
        if (headers["x-account-id"]) errors.push("全局接口混入交易主体");
        if (path === "/v1/trader/control" && !isPost) {
          checks++;
          return route.fulfill({ json: queries ? halt(commandId, drained) : running });
        }
        if (path === "/v1/trader/positions" && !isPost) return route.fulfill({ json: risk() });
        if (path === "/v1/trader/halt" && isPost) {
          posts++;
          commandId = req.postDataJSON().commandId;
          return route.abort("timedout");
        }
        if (path === `/v1/trader/halt/${commandId}` && !isPost) {
          queries++;
          return route.fulfill({ json: halt(commandId, drained) });
        }
      }
      if (headers["x-account-id"] !== target) errors.push(`账户不符 ${path}`);
      if (path === "/v1/pairs" && !isPost)
        return route.fulfill({
          json: {
            items: [
              { base: "BTC", counter: "USDT", precision: { quantity: 8, price: 2, amount: 2 } },
            ],
          },
        });
      if (path === "/v1/trader/ladder" && !isPost && url.searchParams.get("pair") === "BTC/USDT")
        return route.fulfill({ json: ladder() });
      if (path === "/v1/quotes" && isPost) {
        if (
          JSON.stringify(req.postDataJSON()) !==
          JSON.stringify({ pair: "BTC/USDT", side: "BUY", quantity: "0.10" })
        )
          errors.push("报价请求不符");
        return route.fulfill({ json: quote });
      }
      if (path === "/v1/trader/quotes/manual" && isPost) {
        manual++;
        const body = req.postDataJSON();
        if (
          JSON.stringify(body) !==
          JSON.stringify({
            targetId: "A",
            quoteId: "Q71",
            quantity: "0.10",
            price: "70085.00",
            reason: "约定费率",
          })
        )
          errors.push("改价请求不符");
        return route.fulfill({
          json: {
            ...quote,
            quoteId: "Q72",
            levels: [{ quantity: body.quantity, price: body.price }],
          },
        });
      }
      if (path === "/v1/orders" && isPost) {
        orders++;
        const item = req.postDataJSON();
        if (
          item.quoteId !== "Q72" ||
          item.seenPrice !== "70085.00" ||
          item.quantity !== "0.10" ||
          target !== "A"
        )
          errors.push("订单价格或主体不符");
        return route.fulfill({
          json: {
            clientOrderId: item.clientOrderId,
            orderId: "O71",
            fillId: "F71",
            quoteId: "Q72",
            pair: quote.pair,
            side: "BUY",
            quantity: item.quantity,
            price: item.seenPrice,
            amount: "7008.50",
            filledAt: new Date().toISOString(),
            usedQuantity: item.quantity,
            remainingQuantity: "0.00",
            remainingLevels: [],
            revision: "2",
          },
        });
      }
      errors.push(path);
      return route.abort();
    });
    const button = (name: string | RegExp) => page.getByRole("button", { name });
    const assertWidth = async () =>
      expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(
        true,
      );
    const picture = async (name: string) => {
      await assertWidth();
      if (width !== 390 && width !== 1280) return;
      await page.evaluate(() => window.scrollTo(0, 0));
      await page.screenshot({
        path: `artifacts/browser/live-dealer-${name}-${width}.png`,
        fullPage: true,
      });
      const report = await new AxeBuilder({ page })
        .withTags(["wcag2a", "wcag2aa", "wcag21aa", "wcag22aa"])
        .analyze();
      expect(report.violations.map((v) => [v.id, v.nodes.map((n) => n.target)])).toEqual([]);
    };
    await page.goto(`${origin}/app?sample=operator`);
    await button(/卖 1，填入买入/).press("Enter");
    const toggle = button("BTC/USDT 订单簿");
    await toggle.press("Enter");
    await expect(page.getByRole("table", { name: "买盘" })).toContainText("69,999.99");
    await expect(page.getByRole("table", { name: "卖盘" })).toContainText("70,001.01");
    await expect(page.getByText("币安公开行情")).toBeVisible();
    depthSource = "bitstamp";
    await expect(page.getByText("Bitstamp 公开行情")).toBeVisible();
    await expect(page.getByText(/来源切换后请重新核对报价/)).toBeVisible();
    const quantity = page.getByText("0.012345678912345678");
    await expect(quantity).toBeVisible();
    expect(await quantity.evaluate((cell) => cell.scrollWidth <= cell.clientWidth)).toBe(true);
    await picture("depth");
    depthSource = "kraken";
    await expect(page.getByText("Kraken 公开行情")).toBeVisible();
    await expect(quantity).toHaveCount(0);
    if (width === 390) {
      depthSource = "local";
      await expect(page.getByText(/行情暂不可用/)).toBeVisible();
      await expect(page.getByRole("table", { name: "买盘" })).toHaveCount(0);
      depthSource = "";
      await expect(page.getByText(/行情暂不可用/)).toBeVisible();
      await expect(page.getByText("Kraken 公开行情")).toHaveCount(0);
      await expect(page.getByRole("table", { name: "买盘" })).toHaveCount(0);
      depthSource = "binance";
      await expect(page.getByText("币安公开行情")).toBeVisible();
    }
    await expect(page.getByLabel(/买入数量/)).toHaveValue("0.10");
    await toggle.press("Enter");
    await expect(page.getByRole("table", { name: "买盘" })).toHaveCount(0);
    expect(orders).toBe(0);
    await button("生成客户报价").press("Enter");
    await button("手工改价").press("Enter");
    await page.getByLabel(/拟改后单价/).fill("70085.00");
    await page.getByLabel("改价原因").fill("约定费率");
    await picture("manual");
    await button("生成单档手工报价").press("Enter");
    await expect(button("确认买入 BTC")).toBeEnabled();
    expect(manual).toBe(1);
    expect(orders).toBe(0);
    await button("确认买入 BTC").press("Enter");
    await page.getByText("交易员改价记录").click();
    await expect(page.locator("main")).toContainText("7,008.50 USDT");
    await expect(page.getByText("行情编号")).toBeVisible();
    target = "I";
    await page.getByLabel("交易主体").selectOption("I");
    await expect(button("生成内部报价")).toBeDisabled();
    await button(/卖 1，填入买入/).click();
    await button("生成内部报价").click();
    await expect(button("确认买入 BTC")).toBeVisible();
    await expect(button("手工改价")).toHaveCount(0);
    await button("持仓与敞口").click();
    const balances = page.getByRole("table", { name: "各币种头寸与保证金" });
    await expect(balances.getByText("6.70", { exact: true })).toBeVisible();
    await expect(page.getByRole("table", { name: "各币种头寸与保证金" }).locator("td")).toHaveText([
      "6.70",
      "0",
      "8",
      "未知",
      "0",
      "-0.06",
      "1.24",
    ]);
    await picture("risk");
    await button("一键停止新对冲").press("Enter");
    await expect(page.getByText("停发状态待核实")).toBeVisible();
    expect(commandId).toMatch(/^[A-Za-z0-9_-]{1,64}$/);
    expect(await page.evaluate(() => Object.values(sessionStorage))).toEqual([
      JSON.stringify([commandId, "halt"]),
    ]);
    target = "A";
    await page.reload();
    await expect(page.getByText("各执行端停发中")).toBeVisible();
    await expect(page.getByText("暂停新报价与提交")).toBeVisible();
    // The nodes finish here, not after some number of reads: a slow run polls more.
    drained = true;
    await button("查询停发进度").press("Enter");
    await expect(page.getByText("全部执行端已停发")).toBeVisible();
    await expect(button("已停发")).toBeDisabled();
    expect(await page.evaluate(() => sessionStorage.length)).toBe(0);
    await assertWidth();
    expect(checks).toBeGreaterThanOrEqual(3);
    // Reading the original command may repeat. Sending it may not.
    // A page left open reads every five seconds, never in a tight loop.
    expect(queries).toBeGreaterThanOrEqual(2);
    expect(queries).toBeLessThan(15);
    expect({ posts, orders, errors }).toEqual({ posts: 1, orders: 1, errors: [] });
  });
}

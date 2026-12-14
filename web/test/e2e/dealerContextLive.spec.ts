import { expect, type Page, type Route, test } from "@playwright/test";
import { ladder, running, stamp } from "../dealerSample";

const origin = "http://127.0.0.1:4175";
const btc = "BTC/USDT",
  hkd = "USDT/HKD";
const client = "A",
  other = "B";
const quotes = "/v1/quotes",
  manual = "/v1/trader/quotes/manual";

function market(account: string, pair: string) {
  if (pair === hkd)
    return {
      ...ladder(hkd),
      serial: "B-HKD",
      buy: [{ quantity: "200000.00", price: "7.7910", indicative: "7.7920" }],
      sell: [{ quantity: "200000.00", price: "7.7900", indicative: "7.7890" }],
    };
  return {
    ...ladder(),
    serial: `${account}-BTC`,
    buy: [
      { quantity: "0.05", price: "70000.00", indicative: "70070.00" },
      { quantity: "0.10", price: "70040.00", indicative: "70090.00" },
    ],
    sell: [
      { quantity: "0.05", price: "69990.00", indicative: "69920.00" },
      { quantity: "0.10", price: "69980.00", indicative: "69915.00" },
    ],
  };
}

function quote(quoteId: string, quantity: string, price: string, pair = btc) {
  return {
    ...stamp(),
    quoteId,
    pair,
    side: pair === btc ? "BUY" : "SELL",
    usedQuantity: "0.00",
    remainingQuantity: quantity,
    maxQuantity: quantity,
    levels: [{ quantity, price }],
    revision: "1",
  };
}

// Production UI, synthetic HTTP. The fourth BTC response stays at the
// transport boundary until the other firm's HKD quote is already usable.
// Exercise a transport that completes despite cancellation. Keep the default
// browser cancellation test too. Only the next quotation may opt into this
// behavior. A stream marker proves the real HTTP reader consumed the old body.
async function observeOldQuote(page: Page, delayed: boolean) {
  await page.evaluate(
    ({ path, delayed }) => {
      const send = window.fetch;
      window.fetch = async (url, options) => {
        if (url !== path || options?.method !== "POST") return send(url, options);
        window.fetch = send;
        const status = document.documentElement.dataset;
        const signal = options.signal;
        if (!signal || signal.aborted) throw new Error("缺少有效的旧报价取消信号");
        status.oldQuoteSignal = "pending";
        signal.addEventListener(
          "abort",
          () => {
            status.oldQuoteSignal = signal.reason?.name;
          },
          { once: true },
        );
        if (!delayed) return send(url, options);
        status.oldQuote = "intercepted";
        const response = await send(url, { ...options, signal: null });
        if (
          !signal?.aborted ||
          signal.reason?.name !== "AbortError" ||
          !response.body ||
          !response.ok
        ) {
          status.oldQuote = "unexpected";
          throw new Error("未验证旧报价请求撤销后成功返回");
        }
        status.oldQuote = "delivered";
        const body = response.body.pipeThrough(
          new TransformStream({
            flush() {
              status.oldQuote = "consumed";
            },
          }),
        );
        return new Response(body, { headers: response.headers, status: response.status });
      };
    },
    { path: quotes, delayed },
  );
}

async function scenario(page: Page, delayed: boolean) {
  const errors: string[] = [];
  const writes: unknown[] = [];
  const csrf = "A".repeat(43);
  const requests: string[] = [];
  const profile = {
    organization: "issuer",
    principal: "dealer",
    account: "",
    role: "dealer",
    authorizationVersion: "1",
    csrf,
    expiresAt: new Date(Date.now() + 600_000).toISOString(),
    grants: ["RISK_READ"],
    tradingLead: false,
    accounts: [
      { id: other, name: "南湾资产", internal: false },
      { id: client, name: "远岸贸易", internal: false },
    ],
  };
  let late: { route: Route; response: ReturnType<typeof quote> } | undefined;
  const replies = [
    quote("A-first", "0.10", "70090.00"),
    quote("A-small", "0.05", "70070.00"),
    quote("A-base", "0.10", "70090.00"),
  ];
  const revised = quote("A-revised", "0.10", "70085.00");
  revised.expiresAt = new Date(Date.parse(revised.serverTime) + 30000).toISOString();
  page.on("pageerror", (e) => errors.push(e.message));
  await page.route("**/*", (route) => {
    const req = route.request(),
      url = new URL(req.url()),
      path = url.pathname,
      headers = req.headers();
    const account = headers["x-account-id"],
      method = req.method();
    if (url.origin !== origin || /demo|Sample/.test(path)) {
      errors.push("Unexpected origin or sample");
      return route.abort();
    }
    if (!["xhr", "fetch"].includes(req.resourceType())) return route.continue();
    if (path !== "/v1/session" && headers["x-csrf-token"] !== csrf)
      errors.push("Missing authorization context");
    if (method === "GET") {
      if (path === "/v1/session") return route.fulfill({ json: profile });
      if (path === "/v1/trader/control" && !account) return route.fulfill({ json: running });
      const items = [
        { base: "BTC", counter: "USDT", precision: { quantity: 8, price: 2, amount: 2 } },
      ];
      if (account === other)
        items.push({
          base: "USDT",
          counter: "HKD",
          precision: { quantity: 2, price: 4, amount: 2 },
        });
      if (path === "/v1/pairs" && (account === client || account === other))
        return route.fulfill({ json: { items } });
      const pair = url.searchParams.get("pair");
      if (
        path === "/v1/trader/ladder" &&
        (account === client || account === other) &&
        (pair === btc || (pair === hkd && account === other))
      ) {
        requests.push(`${account}:${pair}:${url.searchParams.get("quantity") ?? ""}`);
        return route.fulfill({ json: market(account, pair) });
      }
    }
    if (method === "POST") {
      writes.push({ path, account, body: req.postDataJSON() });
      if (path === manual && account === client) return route.fulfill({ json: revised });
      if (path === quotes && account === client) {
        const response = replies.shift();
        if (response) return route.fulfill({ json: response });
        if (!late) {
          late = { route, response: quote("A-late", "0.10", "70090.00") };
          return;
        }
      }
      if (path === quotes && account === other)
        return route.fulfill({ json: quote("B-current", "200000.00", "7.7890", hkd) });
    }
    errors.push(`${method} ${path}`);
    return route.abort();
  });
  return {
    errors,
    writes,
    requests,
    release: async (engine: "chromium" | "firefox" | "webkit") => {
      if (!late) throw new Error("未捕获待处理的旧机构报价");
      const { route, response } = late;
      await route.fulfill({ json: response });
      if (!delayed) {
        const failure = {
          chromium: "net::ERR_ABORTED",
          firefox: "NS_BINDING_ABORTED",
          webkit: process.platform === "linux" ? "Load request cancelled" : "cancelled",
        };
        await expect.poll(() => route.request().failure()?.errorText).toBe(failure[engine]);
        return;
      }
      await expect(page.locator("html")).toHaveAttribute("data-old-quote", "consumed");
      expect(route.request().failure()).toBeNull();
      await page.evaluate(
        () =>
          new Promise<void>((resolve) =>
            requestAnimationFrame(() => requestAnimationFrame(() => resolve())),
          ),
      );
    },
  };
}

for (const [width, delayed] of [
  [390, false],
  [1280, false],
  [390, true],
  [1280, true],
] as const) {
  test(`S10 / S11 · ${width} px · 代客核价与跨机构跨币对切换 · ${delayed ? "旧报价迟到" : "旧请求中止"}`, async ({
    browserName,
    page,
  }) => {
    await page.setViewportSize({ width, height: 900 });

    const { writes, errors, requests, release } = await scenario(page, delayed);
    const ticket = page.locator(".ticket"),
      source = page.locator(".source");
    const button = (name: string | RegExp) =>
      page.getByRole("button", { name, exact: typeof name === "string" });
    const confirm = button(/^确认(买入|卖出)/);
    const buy = page.getByRole("textbox", { name: "买入数量", exact: true });
    const sell = page.getByRole("textbox", { name: "卖出数量", exact: true });
    const institution = page.getByLabel("交易主体");
    const instrument = page.getByLabel("交易币对");
    const lines = ticket.locator(".ticket-lines");
    const total = ticket.locator(".ticket-total");
    const readOnly = async (value: string) => {
      await expect(total.locator("strong")).toHaveText(value);
      await expect(
        total.locator("input,textarea,select,[contenteditable],[role=textbox]"),
      ).toHaveCount(0);
      expect(
        await total
          .locator("strong")
          .evaluate((el) => el instanceof HTMLElement && el.isContentEditable),
      ).toBe(false);
    };
    const draft = async () => {
      await expect(ticket.getByText("草稿", { exact: true })).toBeVisible();
      await expect(ticket.locator(".quote-line")).toHaveCount(0);
      await expect(confirm).toHaveCount(0);
      await expect(button("手工改价")).toHaveCount(0);
    };
    const sign = async (id: string) => {
      await button("生成客户报价").press("Enter");
      await expect(ticket.locator(".quote-line")).toContainText(id);
      await expect(button("确认买入 BTC")).toBeEnabled();
    };
    await page.goto(`${origin}/app`);
    await expect(ticket.locator(".ticket-owner")).toContainText("B-BTC");
    await institution.selectOption(client);
    await expect(ticket.locator(".ticket-owner")).toContainText("远岸贸易 · A-BTC");
    await expect(instrument).toHaveValue(btc);
    await expect(source).toContainText("BTC / USDT");
    await button("卖 1，填入买入 0.05").press("Enter");
    await expect(buy).toHaveValue("0.05");
    await draft();
    await button("卖 2，填入买入 0.10").click();
    await expect(buy).toHaveValue("0.10");
    await expect(buy).toHaveAccessibleDescription("单位 BTC。");
    await expect(lines.locator("dd")).toHaveText([
      "70,040.00 USDT",
      "70,020.00 USDT",
      "70.00 USDT",
      "70,090.00 USDT",
    ]);
    await expect(lines).toContainText("预计对客单价");
    await expect(total).toContainText("本次应付");
    await readOnly("7,009.00 USDT");
    // Switch rows first so a missed click on the price cell cannot pass.
    await button("卖 1，填入买入 0.05").press("Enter");
    await expect(buy).toHaveValue("0.05");
    await readOnly("3,503.50 USDT");
    const cell = source.getByRole("cell", { name: "70,040.00", exact: true });
    await cell.scrollIntoViewIfNeeded();
    const point = await cell.evaluate((el) => {
      const box = el.getBoundingClientRect();
      const x = box.left + box.width / 2,
        y = box.top + box.height / 2;
      if (document.elementFromPoint(x, y)?.closest("tr") !== el.closest("tr"))
        throw new Error("遮挡行情");
      return { x, y };
    });
    const hit = () =>
      page.evaluate(({ x, y }) => {
        const button = document.elementFromPoint(x, y)?.closest("button");
        return button?.getAttribute("aria-label") ?? null;
      }, point);
    expect(await hit()).toBe("卖 2，填入买入 0.10");
    await page.mouse.move(point.x, point.y);
    await page.mouse.down();
    const pressed = await hit();
    await page.mouse.up();
    expect(pressed).toBe("卖 2，填入买入 0.10");
    await expect(buy).toHaveValue("0.10");
    await readOnly("7,009.00 USDT");
    await buy.press("Enter");
    await draft();
    expect(writes).toEqual([]);

    await sign("A-first");
    await expect(lines).toContainText("已核单价");
    await expect(lines.locator("dd").last()).toHaveText("70,090.00 USDT");
    await readOnly("7,009.00 USDT");
    await buy.fill("0.05");
    await draft();
    await readOnly("3,503.50 USDT");
    await sign("A-small");
    await button("卖出").press("Enter");
    await draft();
    await expect(sell).toHaveValue("0.05");
    await expect(total).toContainText("本次应收");
    await expect(lines.locator("dd").last()).toHaveText("69,920.00 USDT");
    await readOnly("3,496.00 USDT");
    await button("卖 2，填入买入 0.10").click();
    await sign("A-base");
    await button("手工改价").press("Enter");
    await page.getByLabel("拟改后单价").fill("70085.00");
    await page.getByLabel("改价原因").fill("客户确认费率");
    await expect(confirm).toHaveCount(0);
    await button("生成单档手工报价").click();
    await expect(ticket.locator(".quote-line")).toContainText("A-revised");
    await expect(lines.locator("dd").last()).toHaveText("70,085.00 USDT");
    await readOnly("7,008.50 USDT");
    await expect(button("确认买入 BTC")).toBeEnabled();
    // Expire the derived price, keeping both session and market data live.
    await page.clock.setFixedTime(Date.now() + 31000);
    await expect(ticket.getByText("报价已过期")).toBeVisible();
    await expect(confirm).toHaveCount(0);
    await expect(button("手工改价")).toHaveCount(0);

    await observeOldQuote(page, delayed);
    await button("重新核价").press("Enter");
    await expect(button("正在核价")).toBeDisabled();
    await expect.poll(() => writes.length).toBe(5);
    await expect(page.locator("html")).toHaveAttribute("data-old-quote-signal", "pending");
    await institution.selectOption(other);
    await expect(ticket.locator(".ticket-owner")).toContainText("南湾资产 · B-BTC");
    await expect(page.locator("html")).toHaveAttribute("data-old-quote-signal", "AbortError");
    await draft();
    await expect(buy).toHaveValue("");
    await page.getByLabel("参考数量 BTC").fill("0.07");
    await button("卖 1，填入买入 0.05").click();
    await expect(buy).toHaveValue("0.05");
    await instrument.selectOption(hkd);
    await expect(ticket.locator(".ticket-owner")).toContainText("南湾资产 · B-HKD");
    await expect(page.getByLabel("参考数量 USDT")).toHaveValue("");
    await expect(buy).toHaveValue("");
    await expect(source).toContainText("USDT / HKD");
    await button("买 1，填入卖出 200000.00").press("Enter");
    await draft();
    await expect(sell).toHaveValue("200000.00");
    await expect(sell).toHaveAccessibleDescription("单位 USDT。");
    await expect(button("卖出")).toHaveAttribute("aria-pressed", "true");
    await expect(lines.locator("dd").first()).toHaveText("7.7900 HKD");
    await expect(total).toContainText("本次应收");
    await readOnly("1,557,800.00 HKD");
    await button("生成客户报价").press("Enter");
    await expect(button("确认卖出 USDT")).toBeEnabled();
    await expect(ticket.locator(".quote-line")).toContainText("B-current");
    await release(browserName);
    await expect(institution).toHaveValue(other);
    await expect(instrument).toHaveValue(hkd);
    await expect(ticket.locator(".ticket-owner")).toContainText("南湾资产 · B-HKD");
    await expect(lines.locator("dd").last()).toHaveText("7.7890 HKD");
    await expect(sell).toHaveValue("200000.00");
    await readOnly("1,557,800.00 HKD");
    await expect(ticket.locator(".quote-line")).toContainText("B-current");
    await expect(confirm).toHaveAccessibleName("确认卖出 USDT");
    await expect(ticket).not.toContainText(/BTC|远岸贸易|A-late|70,090|客户确认费率/);
    expect(requests).toEqual(["B:BTC/USDT:", "A:BTC/USDT:", "B:BTC/USDT:", "B:USDT/HKD:"]);
    const a = (quantity: string) => ({
      path: quotes,
      account: client,
      body: { pair: btc, quantity, side: "BUY" },
    });
    expect(writes).toEqual([
      a("0.10"),
      a("0.05"),
      a("0.10"),
      {
        path: manual,
        account: client,
        body: {
          targetId: client,
          quoteId: "A-base",
          quantity: "0.10",
          price: "70085.00",
          reason: "客户确认费率",
        },
      },
      a("0.10"),
      { path: quotes, account: other, body: { pair: hkd, quantity: "200000.00", side: "SELL" } },
    ]);
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(
      true,
    );
    expect(errors).toEqual([]);
  });
}

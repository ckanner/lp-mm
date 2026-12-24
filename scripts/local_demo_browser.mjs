// Optional pinned Chromium for the ephemeral local rehearsal. The parent
// launches this script with a clean environment, no trace or browser profile.
import { createHash, X509Certificate } from "node:crypto";
import { readFileSync } from "node:fs";
import { createRequire } from "node:module";
import { once } from "node:events";
import sample from "../web/test/fixtures/operations-new.json" with { type: "json" };

const require = createRequire(new URL("../web/package.json", import.meta.url));
const { chromium } = require("@playwright/test");
const origins = ["https://platform.localhost:5173", "https://ops.localhost:5174"];

// Matches SMOKE_STAGES. Never propagate error text, URLs, responses or credentials.
let failureStage = 21;

function verify(ok) {
  if (!ok) throw new Error("回环浏览器校验失败");
}

async function readOps(page, path, action, filter = () => true) {
  const [response] = await Promise.all([
    page.waitForResponse((r) => {
      const url = new URL(r.url());
      return url.origin === origins[1] && url.pathname === "/ops/v1/" + path && filter(url.searchParams);
    }),
    action(),
  ]);
  verify(response.ok() && response.request().method() === "GET");
  return response.json();
}

async function checkHealth(page, submit) {
  const url = origins[1] + "/ops/v1/health";
  const observed = [];
  const track = (request) => {
    if (request.url() === url) observed.push(request.method());
  };
  page.on("request", track);
  const roster = sample.health.items;
  const cards = page.getByRole("region", { name: "系统健康检查" });
  let previous;
  for (const label of ["系统健康", "重新检测"]) {
    const result = await readOps(page, "health", () => submit(label), (params) => !params.size);
    verify(result.entity === sample.context.entity && result.items.length === roster.length);
    if (previous) verify(result.asOf >= previous.asOf && BigInt(result.revision) > BigInt(previous.revision));
    previous = result;
    // The local fixture and the business-day cut both use Hong Kong time.
    const local = new Date(Date.parse(result.asOf) + 8 * 3600000).toISOString();
    const stamp = local.slice(0, -1).replace("T", " ") + " " + sample.context.zone;
    const time = page.locator(".health-head time");
    await page.locator(".health-head").getByText(stamp, { exact: true }).waitFor();
    verify(await time.getAttribute("datetime") === result.asOf);
    verify(await cards.getByRole("article").count() === roster.length);
    for (const expected of roster) {
      const row = result.items.find((v) => v.id === expected.id);
      verify(row?.kind === expected.kind && row.state === expected.state && row.diagnostics.length === 0);
      verify(row.state === "ONLINE" ? row.lastHealthyAt && row.lastHealthyAt <= result.asOf : !row.lastHealthyAt);
      const card = cards.getByRole("article", { name: expected.name, exact: true });
      verify(await card.getAttribute("data-state") === row.state);
    }
    verify(await cards.locator("details").count() === 0);
  }
  verify(observed.length === 2 && observed.every((method) => method === "GET"));
  page.off("request", track);
}

async function checkAccounts(page, submit) {
  await readOps(page, "accounts", () => submit("账本账户"));
  const list = page.getByRole("region", { name: "账本账户", exact: true });
  const detail = page.getByRole("region", { name: "账本账户详情", exact: true });
  await list.waitFor();
  await page.getByRole("combobox", { name: "类别", exact: true }).selectOption("CLIENT");
  const result = await readOps(page, "accounts", () => submit("查询目录"),
      (params) => params.get("kind") === "CLIENT" && params.get("limit") === "50");
  await list.getByText("8 项", { exact: true }).waitFor();
  verify(result.entity === sample.context.entity && !result.nextCursor && result.items.length === 8);
  verify(await list.getByRole("button").count() === 8);
  await page.getByText(/导入开户请按原始开户凭据核查/).waitFor();
  verify(await page.getByRole("button", { name: /新增账本账户|停用账本账户/ }).count() === 0);
  const keys = new Map();
  for (const [i, item] of result.items.entries()) {
    verify(item.role === "CLIENT" && item.status === "ACTIVE" && item.balance === "0");
    const dimension = [item.owner, item.subaccount, item.currency].join("/");
    keys.set(dimension, item.ledgerKey);
    await list.getByRole("button").nth(i).press("Enter");
    await detail.getByRole("heading", { name: item.name, exact: true }).waitFor();
    await detail.getByText(item.ledgerKey, { exact: true }).waitFor();
    await detail.getByText("0 " + item.currency, { exact: true }).waitFor();
  }
  for (const owner of ["client", "internal"]) {
    for (const sub of ["SETTLEMENT", "UNALLOCATED"]) {
      const ledger = keys.get(owner + "/" + sub + "/BTC");
      verify(ledger && ledger === keys.get(owner + "/" + sub + "/USDT"));
    }
  }
  verify(new Set(keys.values()).size === 4);
}

async function check(page, role, identity, whileActive) {
  const index = role === "ops-reader" ? 1 : 0;
  const label = { "platform-reader": "客户只读", "ops-reader": "内部只读", dealer: "交易员" }[role];
  const [login, name] = index === 0
    ? ["/v1/session/login", "platform"]
    : ["/ops/v1/session/login", "ops"];
  failureStage = { "platform-reader": 22, dealer: 23, "ops-reader": 27 }[role];
  const user = identity[role];
  await page.getByLabel("账号", { exact: true }).fill(user.username);
  await page.getByLabel("密码", { exact: true }).fill(user.password);
  await page.getByLabel("六位动态口令", { exact: true }).fill(user.otp);
  const submit = (text) => page.getByRole("button", { name: text, exact: true }).press("Enter");
  // Switching to positions unmounts the dealer ticket and aborts a pending
  // ladder read. Observe the actual reference book before leaving the ticket.
  const [response, control, ladder] = await Promise.all([
    page.waitForResponse(origins[index] + login),
    role === "dealer" ? page.waitForResponse(origins[0] + "/v1/trader/control") : null,
    role === "dealer" ? page.waitForResponse((r) => {
      const url = new URL(r.url());
      return url.origin === origins[0] && url.pathname === "/v1/trader/ladder"
        && url.searchParams.size === 1 && url.searchParams.get("pair") === "BTC/USDT";
    }) : null,
    submit("登录"),
  ]);
  verify(response.status() === 200 && (await response.json()).role === role);
  await page.locator(".access-header").getByText(label, { exact: false }).first().waitFor();
  const cookies = await page.context().cookies();
  verify(cookies.length === 1 && cookies.every((c) => c.name === "__Host-lpmm-" + name
      && c.secure && c.httpOnly && c.sameSite === "Strict" && c.path === "/"));
  verify((await page.context().cookies(origins[1 - index])).length === 0);
  let ladderAt;
  if (role === "dealer") {
    failureStage = 24;
    verify(ladder.status() === 200 && ladder.request().method() === "GET"
      && await ladder.request().headerValue("x-account-id") === "client");
    const book = await ladder.json();
    verify(book.pair === "BTC/USDT" && book.source === "lpmm-fixture" && /^[a-f0-9]{64}$/.test(book.serial));
    // The first marginal prices are the venue book. The adjusted customer
    // price is verified separately when the actual customer requests it.
    verify(book.buy[0].quantity === "0.05" && book.buy[0].price === "70000"
      && book.sell[0].quantity === "0.05" && book.sell[0].price === "69990");
    verify(Date.parse(book.serverTime) < Date.parse(book.expiresAt));
    await page.getByRole("button", { name: /卖 1，填入买入/ }).waitFor();
    ladderAt = book.serverTime;
    verify(control.ok() && control.request().method() === "GET");
    const state = await control.json();
    verify(state.scope === "ALL" && state.revision === "1" && state.phase === "RUNNING");
    const halt = page.getByRole("button", { name: "一键停止新对冲", exact: true });
    await halt.waitFor();
    verify(await halt.isEnabled());
    failureStage = 25;
    let revision = 0n;
    for (const action of ["持仓与敞口", "刷新快照"]) {
      const [read] = await Promise.all([
        page.waitForResponse(origins[0] + "/v1/trader/positions"),
        submit(action),
      ]);
      verify(read.ok() && read.request().method() === "GET");
      const risk = await read.json();
      // This is a fresh, untraded ledger. A successful empty snapshot must
      // be distinguishable from a failed read or an unchanged projection.
      verify(Array.isArray(risk.positions) && risk.positions.length === 0);
      verify(risk.aggregate.asset === "USD" && !("exposure" in risk.aggregate) && !("limit" in risk.aggregate));
      verify(BigInt(risk.revision) > revision);
      revision = BigInt(risk.revision);
      await page.getByText("暂无持仓快照", { exact: true }).waitFor();
      await page.getByText("修订 " + risk.revision, { exact: true }).waitFor();
      await page.getByText(/合计风险占用\s*\/\s*限额\s+未知\s*\/\s*未知 USD/).waitFor();
    }
  }
  if (whileActive) await whileActive();
  if (index === 1) {
    failureStage = 28;
    await checkHealth(page, submit);
    failureStage = 29;
    await checkAccounts(page, submit);
    failureStage = 30;
    await submit("分层对账");
    const batch = page.getByRole("button", { name: /B-[1-9][0-9]*/ }).first();
    const id = (await batch.innerText()).match(/B-[1-9][0-9]*/)[0];
    const read = async (act) => {
      const [result] = await Promise.all([
        page.waitForResponse((r) => new URL(r.url()).pathname === "/ops/v1/reconciliations/" + id + "/board"),
        act(),
      ]);
      verify(result.ok() && result.request().method() === "GET");
      const row = await result.json();
      verify(row.batch === id && row.checks.length === 13 && row.layers.length === 5 && row.asOf);
      return row.asOf;
    };
    const cut = await read(() => batch.press("Enter"));
    await page.getByText("核对口径", { exact: true }).nth(2).waitFor();
    verify((await read(() => submit("刷新批次"))) === cut);
  }
  failureStage = 31;
  const [logout] = await Promise.all([
    page.waitForResponse(origins[index] + login.replace("/login", "/logout")),
    submit("退出"),
  ]);
  verify(logout.ok());
  await page.getByRole("button", { name: "登录", exact: true }).waitFor();
  verify((await page.context().cookies()).length === 0);
  return ladderAt;
}

async function main() {
  const [mode, action] = process.argv.slice(2);
  const smoke = action === "smoke";
  verify(process.argv.length === (smoke ? 4 : 3));
  verify(mode === "open-hedge" || (!smoke && ["open", "open-platform", "open-ops"].includes(mode)));
  const identity = smoke ? JSON.parse(readFileSync(0, "utf8")) : undefined;
  const cert = new X509Certificate(readFileSync(process.env.LPMM_LOCAL_CERT));
  const key = cert.publicKey.export({ type: "spki", format: "der" });
  const pin = createHash("sha256").update(key).digest("base64");
  const browser = await chromium.launch({
    headless: smoke,
    channel: process.env.LPMM_CHROME === "1" ? "chrome" : "chromium",
    env: Object.fromEntries(["PATH", "HOME", "LANG", "TMPDIR"].map((k) => [k, process.env[k]])),
    args: [
      "--disable-background-networking",
      "--no-proxy-server",
      "--ignore-certificate-errors-spki-list=" + pin,
      "--host-resolver-rules=MAP platform.localhost 127.0.0.1, MAP ops.localhost 127.0.0.1, MAP * ~NOTFOUND, EXCLUDE 127.0.0.1",
    ],
  });
  try {
    let valid = true;
    async function isolated() {
      const ctx = await browser.newContext({
        serviceWorkers: "block", ignoreHTTPSErrors: false, locale: "zh-CN",
      });
      ctx.setDefaultTimeout(10000);
      await ctx.route("**/*", (route) => {
        if (origins.includes(new URL(route.request().url()).origin)) return route.continue();
        valid = false;
        return route.abort();
      });
      return ctx;
    }
    async function visit(ctx, origin, title) {
      const page = await ctx.newPage();
      page.on("pageerror", () => { valid = false; });
      verify((await page.goto(origin + "/app"))?.ok());
      if (title) await page.evaluate((text) => { document.title = text; }, title);
      return page;
    }
    const main = await isolated();
    const dual = mode === "open-hedge";
    const customer = mode === "open-ops" ? undefined : await visit(main, origins[0], dual && "客户交易 · LP-MM 本机演示");
    const ops = mode === "open-platform" ? undefined : await visit(main, origins[1]);
    const dealer = dual ? await visit(await isolated(), origins[0], "交易员 · LP-MM 本机演示") : undefined;
    if (smoke) {
      // Logging out in one same-origin window must not displace the other.
      let ladderAt;
      await check(customer, "platform-reader", identity, async () => {
        verify(dealer.context() !== main && (await dealer.context().cookies()).length === 0);
        ladderAt = await check(dealer, "dealer", identity);
        failureStage = 26;
        verify((await main.cookies(origins[0])).length === 1);
        await customer.locator(".access-header").getByText("客户只读").first().waitFor();
        const [orders] = await Promise.all([
          customer.waitForResponse((reply) => {
            const url = new URL(reply.url());
            return url.origin === origins[0] && url.pathname === "/v1/orders";
          }),
          customer.getByRole("button", { name: "重置", exact: true }).press("Enter"),
        ]);
        verify(orders.ok() && orders.request().method() === "GET");
        const rows = await orders.json();
        verify(Array.isArray(rows.items) && rows.items.length === 0);
        verify(await customer.getByRole("button", { name: "深度下单" }).count() === 0);
      });
      await check(ops, "ops-reader", identity);
      failureStage = 32;
      verify(valid);
      // The parent only needs this public time to locate the reference
      // read between the first two cuts. Never emit identities or bodies.
      process.stdout.write(ladderAt);
    } else {
      await once(browser, "disconnected");
    }
  } finally {
    await browser.close();
  }
}
main().catch(() => { process.exitCode = failureStage; });

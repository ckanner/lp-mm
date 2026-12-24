// Disposable local acceptance only. No network fixtures, stored profiles or real accounts.
import assert from "node:assert/strict";
import { createHash, X509Certificate } from "node:crypto";
import { readFileSync } from "node:fs";
import { setTimeout as delay } from "node:timers/promises";
import { chromium, expect } from "@playwright/test";
import { held, nextCode, roles } from "./connected/fixture.ts";
import * as film from "./service-film.mjs";

// Fixed acceptance origins match check_services.PORTS. Never use an ambient dev session.
const platform = "https://platform.localhost:5573";
const ops = "https://ops.localhost:5574";
const base = "/ops/v1";
let stage = "检查一次性测试身份";

function code(user, role) {
  // Convert the generated Base32 seed to the existing test issuer's input format.
  const encoded = user.totpSha256Base32;
  assert.match(encoded, /^[A-Z2-7]{52}$/);
  const digits = [...encoded]
    .map((c) => "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567".indexOf(c).toString(2).padStart(5, "0"))
    .join("");
  const bytes = Buffer.from(digits.match(/.{8}/g).map((value) => Number.parseInt(value, 2)));
  const secret = bytes.toString("base64");
  bytes.fill(0);
  return nextCode({ username: user.username, secret }, role);
}

function press(page, name) {
  return film.click(page.getByRole("button", { name, exact: typeof name === "string" }));
}
function text(page, name, value) {
  return page.getByRole("textbox", { name, exact: true }).fill(value);
}
function select(page, name, value) {
  return page.getByRole("combobox", { name, exact: true }).selectOption(value);
}
async function action(page, path, method, run) {
  const [response] = await Promise.all([
    page.waitForResponse(
      (r) => new URL(r.url()).pathname === path && r.request().method() === method,
    ),
    run(),
  ]);
  if (!response.ok()) stage += ` HTTP ${response.status()}`;
  assert(response.ok());
  assert.equal(await response.headerValue("cache-control"), "no-store");
  if (response.status() === 204) return;
  return response.json();
}

async function login(browser, role, user, origin) {
  const url = origin === platform ? "/v1" : base;
  const context = await browser.newContext({
    locale: "zh-CN",
    viewport: film.filming ? { width: 1440, height: 900 } : undefined,
    serviceWorkers: "block",
    ignoreHTTPSErrors: false,
  });
  context.setDefaultTimeout(10000);
  const page = await context.newPage();
  let clean = true;
  page.on("pageerror", () => {
    clean = false;
  });
  await context.route("**/*", (r) => {
    if (new URL(r.request().url()).origin === origin) return r.continue();
    clean = false;
    return r.abort();
  });
  assert((await page.goto(origin + "/app"))?.ok());
  await page.getByLabel("账号", { exact: true }).fill(user.username);
  await page.getByLabel("密码", { exact: true }).fill(user.password);
  await page.getByLabel("六位动态口令", { exact: true }).fill(await code(user, role));
  const account = await action(page, url + "/session/login", "POST", () => press(page, "登录"));
  assert.equal(account.role, role);
  assert.equal(account.principal, user.username);
  return {
    page,
    logout: async () => {
      await action(page, url + "/session/logout", "POST", () => press(page, "退出"));
      await page.getByRole("button", { name: "登录", exact: true }).waitFor();
      assert.equal((await context.cookies()).length, 0);
      assert(clean);
      await context.close();
    },
  };
}

async function customer(page) {
  stage = "客户询价";
  await select(page, "交易币对", "BTC/USDT");
  await text(page, "询价数量（选填）", "0.05");
  const quote = await action(page, "/v1/quotes", "POST", () => press(page, "获取报价"));
  assert.equal(quote.levels[0].price, "70070");
  await film.scene(2);
  stage = "客户成交";
  const row = await action(page, "/v1/orders", "POST", () => press(page, "确认买入 BTC"));
  assert.equal(row.quoteId, quote.quoteId);
  assert.equal(row.quantity, "0.05");
  assert.equal(row.amount, "3503.5");
  await page.getByText(row.orderId, { exact: true }).waitFor();
  await film.scene(3);
  stage = "客户查询原单";
  await press(page, "成交记录");
  await page.getByRole("button", { name: row.orderId, exact: true }).waitFor();
  await text(page, "客户订单号", row.clientOrderId);
  const found = await action(page, `/v1/orders/by-client-id/${row.clientOrderId}`, "GET", () =>
    press(page, "查询原单"),
  );
  assert.deepEqual(found, row);
  await expect(page.getByRole("region", { name: "订单详情" })).toContainText(row.fillId);
  return row;
}

async function post(page, path, title) {
  await text(page, "操作原因", "常驻测试库按原单核对");
  await press(page, `复核${title}`);
  const receipt = await action(page, base + path, "POST", () => press(page, `确认${title}`));
  assert.equal(receipt.status, "APPLIED");
  assert.equal(receipt.operationId, receipt.audit.operationId);
  await page.getByText(/已核实操作回执/).waitFor();
  return receipt;
}

async function record(page, { out, asset, amount, source }) {
  const label = out ? "付款" : "收款";
  stage = label + "登记";
  await press(page, "新增登记");
  if (out) {
    await select(page, "登记类型", "DELIVERY");
    await press(page, "生成");
  }
  await select(page, "客户机构", "client");
  await select(page, label + "账户", "alpha-demo");
  await select(page, label + "币种", asset);
  await select(page, label + "网络", out ? "BITCOIN" : "ETHEREUM");
  await text(page, label + "金额", out ? "-" + amount : amount);
  if (out) await select(page, "收款方", "wallet");
  else await text(page, "来源编号", "user-credit");
  await text(page, label + "流水号", (out ? "b" : "a").repeat(64));
  await text(page, label + "凭据编号", source);
  await text(page, "操作原因", "常驻测试库核对既有收付凭据");
  stage = label + "预览";
  const pre = await action(page, base + "/movements/preview", "POST", () =>
    press(page, "预览登记"),
  );
  stage = label + "预览可提交";
  assert(pre.canSubmit);
  stage = label + "预览净额";
  assert.equal(pre.netAfter, "0");
  if (pre.warnings.length) await page.getByLabel("已核对全部警告").press("Space");
  stage = label + "确认";
  const row = await action(page, base + "/movements", "POST", () => press(page, "确认登记"));
  assert.equal(row.operationId, pre.operationId);
  assert.equal(row.journal.source, source);
  assert.equal(row.journal.amount, amount);
  assert.equal(row.journal.asset, asset);
  await page
    .getByText(new RegExp("凭证.*" + row.journal.id))
    .first()
    .waitFor();
  return row.journal.id;
}

async function settle(page, trade) {
  stage = "运营查询原单链路";
  await press(page, "订单穿透");
  await page
    .getByRole("searchbox", { name: "订单、交易腿、外单、成交或凭证编号" })
    .fill(trade.orderId);
  const trace = await action(page, base + "/traces/" + trade.orderId, "GET", () =>
    press(page, "查询链路"),
  );
  assert.equal(trace.orderId, trade.orderId);
  assert.equal(trace.amount, trade.amount);
  await page.getByRole("heading", { name: "客户订单 " + trade.orderId }).waitFor();
  const obligation = trace.obligationId;
  const facts = [
    { source: "payment", amount: trade.amount, asset: "USDT", out: false },
    { source: "delivery", amount: trade.quantity, asset: "BTC", out: true },
  ];
  await film.scene(5);
  stage = "进入资金业务登记";
  await press(page, "资金业务登记");
  for (const item of facts) {
    await delay(1050);
    if (item.out) await film.scene(6);
    item.journal = await record(page, item);
  }
  await film.scene(7);
  stage = "进入履约核销";
  await press(page, "履约核销");
  await text(page, "履约单号", obligation);
  const status = async (run, expected) => {
    const [row, cap] = await Promise.all([
      action(page, base + "/obligations/" + obligation, "GET", run),
      action(page, base + "/counterparties/client/capacity", "GET", () => undefined),
    ]);
    assert.equal(row.id, obligation);
    assert.equal(row.state, expected);
    assert.equal(cap.capacity.used, expected === "CLOSED" ? "0" : held.used);
    assert.equal(cap.capacity.daily, held.used);
    return row;
  };
  let current = await status(() => press(page, "查询履约单号"), "RECEIVABLE");
  for (const item of facts) {
    await delay(1050);
    if (item.out) await film.scene(8);
    stage = item.out ? "交付核销、占用释放" : "收款核销、保留占用";
    const source = current.sources.find((r) => r.id === item.source);
    assert.equal(source.journal, item.journal);
    await press(page, new RegExp(item.source));
    await text(page, `本次核销金额 · ${item.asset}`, item.amount);
    current = await status(
      () => post(page, "/allocations", "核销"),
      item.out ? "CLOSED" : "DELIVERY",
    );
  }
}

async function credit(page) {
  await film.scene(9);
  stage = "对手方管理与授信";
  await action(page, base + "/catalogue", "GET", () => press(page, "对手方管理"));
  stage = "授信行选择";
  await press(page, /client.*授信额度/);
  stage = "授信变更输入框";
  await text(page, "新的授信额度", "150000");
  stage = "授信变更及操作回执";
  const row = await post(page, "/configuration/changes", "变更");
  assert.match(row.audit.oldValue, /^200000(?:\.0+)?$/);
  assert.match(row.audit.newValue, /^150000(?:\.0+)?$/);
}

async function main() {
  assert(!process.env.DEBUG && !process.env.PWDEBUG);
  const users = JSON.parse(readFileSync(0, "utf8"));
  assert.deepEqual(Object.keys(users).sort(), [...roles].sort());
  assert.equal(users.customer.username, "buyer");
  assert.equal(users.operator.username, "finance");
  const cert = new X509Certificate(readFileSync(process.env.LPMM_LOCAL_CERT));
  const pin = createHash("sha256")
    .update(cert.publicKey.export({ type: "spki", format: "der" }))
    .digest("base64");
  stage = "启动隔离浏览器";
  const browser = await chromium.launch({
    headless: true,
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
    stage = "客户登录";
    const buyer = await login(browser, "customer", users.customer, platform);
    await film.begin(buyer.page, 1);
    const trade = await customer(buyer.page);
    await film.finish();
    await buyer.logout();
    stage = "运营登录";
    const operator = await login(browser, "operator", users.operator, ops);
    await film.begin(operator.page, 4);
    await settle(operator.page, trade);
    await delay(1050);
    await credit(operator.page);
    stage = "运营退出";
    await film.finish();
    await operator.logout();
    await film.captions(browser);
    console.log("客户询价成交、原号查回、运营穿透、两笔收付、双边核销与授信变更通过");
  } finally {
    await browser.close();
  }
}

main().catch(() => {
  console.error(`常驻浏览器验收失败 · ${stage}`);
  process.exitCode = 1;
});

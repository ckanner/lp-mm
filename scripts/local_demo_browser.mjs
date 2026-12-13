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

async function check(page, index, identity) {
  const [role, label, login, name] = index === 0
    ? ["platform-reader", "客户只读", "/v1/session/login", "platform"]
    : ["ops-reader", "内部只读", "/ops/v1/session/login", "ops"];
  const user = identity[role];
  await page.getByLabel("账号", { exact: true }).fill(user.username);
  await page.getByLabel("密码", { exact: true }).fill(user.password);
  await page.getByLabel("六位动态口令", { exact: true }).fill(user.otp);
  const submit = (text) => page.getByRole("button", { name: text, exact: true }).press("Enter");
  const [response] = await Promise.all([
    page.waitForResponse(origins[index] + login),
    submit("登录"),
  ]);
  verify(response.status() === 200 && (await response.json()).role === role);
  await page.locator(".access-header").getByText(label, { exact: false }).first().waitFor();
  const cookies = await page.context().cookies();
  verify(cookies.length === 1 && cookies.every((c) => c.name === "__Host-lpmm-" + name
      && c.secure && c.httpOnly && c.sameSite === "Strict" && c.path === "/"));
  verify((await page.context().cookies(origins[1 - index])).length === 0);
  if (index === 1) {
    await checkHealth(page, submit);
    await checkAccounts(page, submit);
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
  await submit("退出");
  await page.getByRole("button", { name: "登录", exact: true }).waitFor();
  verify((await page.context().cookies()).length === 0);
}

async function main() {
  const smoke = process.argv[2] === "smoke";
  verify(smoke || process.argv[2] === "open");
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
    const ctx = await browser.newContext({
      serviceWorkers: "block", ignoreHTTPSErrors: false, locale: "zh-CN",
    });
    ctx.setDefaultTimeout(10000);
    let valid = true;
    await ctx.route("**/*", (route) => {
      if (origins.includes(new URL(route.request().url()).origin)) return route.continue();
      valid = false;
      return route.abort();
    });
    for (const [index, origin] of origins.entries()) {
      const page = await ctx.newPage();
      page.on("pageerror", () => { valid = false; });
      verify((await page.goto(origin + "/app"))?.ok());
      if (smoke) await check(page, index, identity);
    }
    if (smoke) verify(valid);
    else await once(browser, "disconnected");
  } finally {
    await browser.close();
  }
}
main().catch(() => { process.exitCode = 1; });

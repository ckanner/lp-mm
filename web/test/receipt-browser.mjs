// BG09. check_receipts.py supplies a disposable signer scope or a one-time local login via stdin.
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { createHash, generateKeyPairSync, sign, X509Certificate } from "node:crypto";
import { readFileSync } from "node:fs";
import { setTimeout as delay } from "node:timers/promises";
import { chromium, expect } from "@playwright/test";
import { held } from "./connected/fixture.ts";

const origin = "https://ops.localhost:5474";
const party = "test-receipt";
const amount = "1.25";
const proof = "receipt-check";
const reference = "d".repeat(64);
let stage = "隔离验收初始化";

// The private test key never leaves this process. Keep the signed wire order independent of Go.
function samples([instance, counter, lifetime = 600000]) {
  const { publicKey, privateKey } = generateKeyPairSync("ed25519");
  const now = Date.now();
  const policy = JSON.stringify({
    Instance: instance,
    Entity: "issuer",
    Verifier: "receipt-source",
    Party: party,
    ExternalID: "alpha-demo",
    ExternalVersion: "1",
    LedgerKey: "inventory",
    Counter: counter,
    Source: "user-credit",
    PublicKey: Buffer.from(publicKey.export({ format: "jwk" }).x, "base64url").toString("hex"),
    ValidFrom: new Date(now - 10000).toISOString(),
    ValidUntil: new Date(now + lifetime).toISOString(),
  });
  function issue(changes = {}, key = privateKey) {
    const Receipt = {
      Policy: createHash("sha256").update(policy).digest("hex"),
      Kind: "RECEIPT",
      Currency: "USDT",
      Network: "ETHEREUM",
      Proof: proof,
      Reference: reference,
      Amount: amount,
      OccurredAt: new Date(now).toISOString(),
      IssuedAt: new Date(now).toISOString(),
      ...changes,
    };
    const Signature = sign(
      null,
      Buffer.from(`lpmm/receipt/v1\n${JSON.stringify(Receipt)}`),
      key,
    ).toString("hex");
    return JSON.stringify({ Receipt, Signature });
  }
  return {
    policy,
    valid: issue(),
    prior: issue({ Reference: "a1".repeat(32), Proof: "prior-receipt" }),
    fresh: issue({ Reference: "b2".repeat(32), Proof: "fresh-receipt" }),
    wrongSigner: issue({}, generateKeyPairSync("ed25519").privateKey),
    sameReference: issue({ Proof: "other-receipt" }),
    sameProof: issue({ Reference: "e".repeat(64), Amount: "2.5" }),
    revoked: issue({ Reference: "f".repeat(64), Proof: "revoked-receipt" }),
  };
}

const press = (page, name) => page.getByRole("button", { name, exact: true }).press("Enter");
const text = (page, name, value) => page.getByRole("textbox", { name, exact: true }).fill(value);
const select = (page, name, value) =>
  page.getByRole("combobox", { name, exact: true }).selectOption(value);
async function action(page, name, method, path, expected) {
  const [response] = await Promise.all([
    page.waitForResponse(
      (r) => new URL(r.url()).pathname === `/ops/v1${path}` && r.request().method() === method,
    ),
    press(page, name),
  ]);
  if (expected ? response.status() !== expected : !response.ok()) {
    stage += ` HTTP ${response.status()}`;
    throw Error();
  }
  assert.equal(await response.headerValue("cache-control"), "no-store");
  return response.status() === 204 ? null : response.json();
}

async function pending(page, before) {
  stage = before ? "查凭据唯一性" : "核对登记后移出";
  const result = await action(page, "待核对", "GET", "/movements/pending");
  assert.equal(result.nextCursor, "");
  const rows = result.items.filter((r) => r.party === party);
  const all = page.locator(".pay-pending article");
  const list = all.filter({ hasText: party });
  assert.equal(rows.length, before ? 1 : 0);
  await expect(all).toHaveCount(result.items.length);
  await expect(list).toHaveCount(rows.length);
  await expect(page.getByRole("button", { name: "新增登记" })).toHaveCount(0);
  assert(!JSON.stringify(result).includes(reference));
  assert(!JSON.stringify(result).includes(proof));
  if (before) {
    const [row] = rows;
    assert.equal(row.kind, "RECEIPT");
    assert.equal(row.legs.length, 1);
    assert.equal(row.legs[0].amount, amount);
    assert.equal(row.legs[0].currency, "USDT");
    assert.equal(row.legs[0].network, "ETHEREUM");
    assert.equal(row.legs[0].externalId, "alpha-demo");
    await expect(list).toContainText(row.pendingId);
    await expect(list).toContainText("1.25 USDT");
  }
  return result.items.filter((row) => row.party !== party);
}

async function register(page) {
  stage = "进入登记及选择临时商户";
  await action(page, "查看已登记", "GET", "/movements");
  await press(page, "新增登记");
  await press(page, "按完整机构编号输入");
  await text(page, "客户机构", party);
  await select(page, "收款账户", "alpha-demo");
  await select(page, "收款币种", "USDT");
  await select(page, "收款网络", "ETHEREUM");
  await text(page, "收款金额", "1.26");
  await text(page, "来源编号", "user-credit");
  await text(page, "收款流水号", reference);
  await text(page, "收款凭据编号", proof);
  await text(page, "操作原因", "核对独立收款原件");
  stage = "错误金额拒绝";
  const failure = await action(page, "预览登记", "POST", "/movements/preview", 422);
  assert.equal(failure.code, "EVIDENCE_MISMATCH");
  await expect(page.getByText(/未发出登记请求/)).toBeVisible();
  await expect(page.getByRole("button", { name: "确认登记" })).toHaveCount(0);
  stage = "按原金额预览";
  await text(page, "收款金额", amount);
  const pre = await action(page, "预览登记", "POST", "/movements/preview");
  assert(pre.canSubmit);
  assert.equal(pre.netBefore, "0");
  assert.equal(pre.netAfter, "-1.25");
  assert.deepEqual(pre.warnings, ["EXCESS"]);
  await expect(page.getByRole("button", { name: "确认登记" })).toBeDisabled();
  await page.getByLabel("已核对全部警告").press("Space");
  stage = "核对凭证与原件";
  const posted = await action(page, "确认登记", "POST", "/movements");
  assert.equal(posted.operationId, pre.operationId);
  assert.equal(posted.journal.source, proof);
  assert.equal(posted.journal.amount, amount);
  assert.equal(posted.journal.asset, "USDT");
  await page
    .getByText(new RegExp(`凭证.*${posted.journal.id}`))
    .first()
    .waitFor();
}

const credit = { name: "cash-in", currency: "USDT", amount: "3503.5", ref: "e1" };
const debit = { name: "cash-out", currency: "BTC", amount: "-0.05", ref: "e2" };
const sha = (text) => createHash("sha256").update(text).digest("hex");

function settlement([instance, counter]) {
  const { publicKey, privateKey } = generateKeyPairSync("ed25519");
  const now = Date.now();
  const target = sha(
    JSON.stringify([
      "target/v1",
      "issuer",
      "CUSTOMER",
      "client",
      "BTC",
      "BITCOIN",
      "BITCOIN",
      "bc1qrp33g0q5c5txsp9arysrx4k6zdkfs4nce4xj0gdcccefvpysxf3qccfmv3",
      "",
      "",
      "",
    ]),
  );
  return [
    credit,
    { ...debit, name: "bad-target", target: "0".repeat(64) },
    { ...debit, name: "bad-version", version: "2" },
    debit,
    { name: "btc-in", currency: "BTC", amount: "0.001", ref: "e3" },
  ].map((row) => {
    const out = row.amount.startsWith("-");
    const Route = {
      Kind: out ? "DELIVERY" : "RECEIPT",
      Currency: row.currency,
      Network: row.currency === "BTC" ? "BITCOIN" : "ETHEREUM",
      RecipientID: out ? "wallet" : "",
      RecipientVersion: out ? (row.version ?? "1") : "",
      TargetRef: out ? (row.target ?? target) : "",
    };
    const policy = JSON.stringify({
      Instance: instance,
      Entity: "issuer",
      Verifier: "receipt-source",
      Party: "client",
      ExternalID: "alpha-demo",
      ExternalVersion: "1",
      LedgerKey: "inventory",
      Counter: counter,
      Source: out ? "" : "user-credit",
      PublicKey: Buffer.from(publicKey.export({ format: "jwk" }).x, "base64url").toString("hex"),
      ValidFrom: new Date(now - 10000).toISOString(),
      ValidUntil: new Date(now + 600000).toISOString(),
      Route,
    });
    const Receipt = {
      Policy: sha(policy),
      Kind: Route.Kind,
      Currency: Route.Currency,
      Network: Route.Network,
      Proof: row.name,
      Reference: row.ref.repeat(32),
      Amount: row.amount,
      OccurredAt: new Date(now).toISOString(),
      IssuedAt: new Date(now).toISOString(),
    };
    const Signature = sign(
      null,
      Buffer.from(`lpmm/receipt/v2\n${JSON.stringify(Receipt)}`),
      privateKey,
    ).toString("hex");
    return {
      name: row.name,
      amount: row.amount,
      policy,
      envelope: JSON.stringify({ Receipt, Signature }),
    };
  });
}

function check(digests, row, status, remaining, candidate = "-") {
  stage = `逐笔对账 ${row.name} ${status}`;
  const digest = digests[row.name];
  assert.match(digest, /^[0-9a-f]{64}$/);
  const root = process.cwd();
  assert.match(root, /^\/(private\/)?tmp\/lpmm-receipt-[a-zA-Z0-9_-]+\/host$/);
  const output = execFileSync(
    `${root}/lpmm`,
    ["--runtime", root, "--action", "receipt-reconcile"],
    {
      input: digest,
      encoding: "utf8",
      timeout: 10000,
      stdio: ["pipe", "pipe", "ignore"],
    },
  );
  const prefix = `${status} ${digest} ${remaining} ${candidate} `;
  assert(output.startsWith(prefix));
  const pending = output.slice(prefix.length).trim();
  assert.match(pending, /^P-[0-9a-f]{32}$/);
  return pending;
}

async function registerClient(page, row) {
  const out = row === debit;
  const label = out ? "付款" : "收款";
  stage = `${row.name} 核对签名原件并入账`;
  await delay(1050);
  await press(page, "新增登记");
  if (out) {
    await select(page, "登记类型", "DELIVERY");
    await press(page, "生成");
  }
  await select(page, "客户机构", "client");
  await select(page, `${label}账户`, "alpha-demo");
  await select(page, `${label}币种`, row.currency);
  await select(page, `${label}网络`, out ? "BITCOIN" : "ETHEREUM");
  await text(page, `${label}金额`, row.amount);
  if (out) await select(page, "收款方", "wallet");
  else await text(page, "来源编号", "user-credit");
  await text(page, `${label}流水号`, row.ref.repeat(32));
  await text(page, `${label}凭据编号`, row.name);
  await text(page, "操作原因", "按签名原件复核收付");
  const pre = await action(page, "预览登记", "POST", "/movements/preview");
  assert(pre.canSubmit);
  assert.equal(pre.netAfter, "0");
  const summary = page.getByRole("region", { name: "登记复核" });
  await expect(summary).toContainText(out ? "我方已付 -0.05 BTC" : "我方已收 3,503.5 USDT");
  await expect(summary).toContainText("我方账户 alpha-demo · 账本 inventory");
  if (pre.warnings.length) await page.getByLabel("已核对全部警告").press("Space");
  const posted = await action(page, "确认登记", "POST", "/movements");
  assert.equal(posted.operationId, pre.operationId);
  assert.equal(posted.journal.source, row.name);
  assert.equal(posted.journal.amount, row.amount.replace("-", ""));
  assert.equal(posted.journal.asset, row.currency);
  await page
    .getByText(new RegExp(`凭证.*${posted.journal.id}`))
    .first()
    .waitFor();
  return posted.journal.id;
}

async function settle(page, order, digests) {
  await action(page, "查看已登记", "GET", "/movements");
  const incoming = await registerClient(page, credit);
  const outgoing = await registerClient(page, debit);
  stage = "按客户订单反查履约单";
  await press(page, "订单穿透");
  await page.getByRole("searchbox", { name: "订单、交易腿、外单、成交或凭证编号" }).fill(order);
  const trace = await action(page, "查询链路", "GET", `/traces/${order}`);
  const id = trace.obligationId;
  assert.match(id, /^S-[1-9]\d*$/);
  check(digests, credit, "READY", "3503.5", id);
  check(digests, debit, "UNMATCHED", "0.05");
  await press(page, "履约核销");
  await text(page, "履约单号", id);
  async function refresh(run, expected) {
    const [query, capacity] = await Promise.all([
      page.waitForResponse((r) => new URL(r.url()).pathname === `/ops/v1/obligations/${id}`),
      page.waitForResponse(
        (r) => new URL(r.url()).pathname === "/ops/v1/counterparties/client/capacity",
      ),
      run(),
    ]);
    assert(query.ok() && capacity.ok());
    const row = await query.json();
    assert.equal(row.id, id);
    assert.equal(row.state, expected);
    const cap = (await capacity.json()).capacity;
    assert.equal(cap.used, expected === "CLOSED" ? "0" : held.used);
    assert.equal(cap.daily, held.used);
    return row;
  }
  let current = await refresh(() => press(page, "查询履约单号"), "RECEIVABLE");
  for (const [item, part, expected, left] of [
    [credit, "1000", "PARTIAL", "2503.5"],
    [credit, "2503.5", "DELIVERY", "0"],
    [debit, "0.02", "DELIVERING", "0.03"],
    [debit, "0.03", "CLOSED", "0"],
  ]) {
    stage = `分次核销 ${expected}`;
    await delay(1050);
    const source = current.sources.find((r) => r.id === item.name);
    assert.equal(source.journal, item === credit ? incoming : outgoing);
    await page.getByRole("button", { name: new RegExp(item.name) }).press("Enter");
    await text(page, `本次核销金额 · ${item.currency}`, part);
    await text(page, "操作原因", "按原单逐次核销");
    await press(page, "复核核销");
    current = await refresh(async () => {
      const receipt = await action(page, "确认核销", "POST", "/allocations");
      assert.equal(receipt.status, "APPLIED");
      assert.equal(receipt.operationId, receipt.audit.operationId);
      await page.getByText(/已核实操作回执/).waitFor();
    }, expected);
    if (left !== "0") check(digests, item, "PARTIAL", left, id);
    if (expected === "DELIVERY") {
      check(digests, credit, "ALLOCATED", "0");
      check(digests, debit, "READY", "0.05", id);
    }
  }
  check(digests, credit, "SETTLED", "0");
  check(digests, debit, "SETTLED", "0");
}

async function verify([user, order, digests], registration) {
  if (registration) assert(order === null && digests === null);
  else assert(order && digests);
  assert.equal(user.username, "finance");
  const cert = new X509Certificate(readFileSync(process.env.LPMM_LOCAL_CERT));
  const pin = createHash("sha256")
    .update(cert.publicKey.export({ type: "spki", format: "der" }))
    .digest("base64");
  const browser = await chromium.launch({
    headless: true,
    channel: process.env.LPMM_CHROME === "1" ? "chrome" : "chromium",
    args: [
      "--disable-background-networking",
      "--no-proxy-server",
      `--ignore-certificate-errors-spki-list=${pin}`,
      "--host-resolver-rules=MAP ops.localhost 127.0.0.1, MAP * ~NOTFOUND, EXCLUDE 127.0.0.1",
    ],
  });
  try {
    const context = await browser.newContext({
      locale: "zh-CN",
      serviceWorkers: "block",
      ignoreHTTPSErrors: false,
    });
    context.setDefaultTimeout(10000);
    const page = await context.newPage();
    let clean = true,
      posts = 0;
    page.on("pageerror", () => {
      clean = false;
    });
    await context.route("**/*", (route) => {
      const req = route.request();
      const url = new URL(req.url());
      if (url.origin !== origin) {
        clean = false;
        return route.abort();
      }
      if (req.method() === "POST" && url.pathname === "/ops/v1/movements") posts++;
      return route.continue();
    });
    stage = "运营登录";
    assert((await page.goto(`${origin}/app`))?.ok());
    for (const [name, value] of [
      ["账号", user.username],
      ["密码", user.password],
      ["六位动态口令", user.otp],
    ])
      await page.getByLabel(name, { exact: true }).fill(value);
    const identity = await action(page, "登录", "POST", "/session/login");
    assert.equal(identity.principal, user.username);
    assert.equal(identity.role, "operator");
    await press(page, "资金业务登记");
    const other = await pending(page, true);
    for (const item of registration ? [] : [credit, debit]) {
      const id = check(digests, item, "PENDING", item.amount.replace("-", ""));
      const matches = other.filter((r) => r.pendingId === id);
      assert.equal(matches.length, 1);
      assert.equal(matches[0].legs[0].amount, item.amount);
      await text(page, "在本页查核对号", id);
      const matched = page.locator(".pay-pending article");
      await expect(matched).toHaveCount(1);
      await expect(matched).toContainText(id);
      await expect(matched).toContainText(item === credit ? "转入 3,503.5 USDT" : "转出 -0.05 BTC");
      await press(page, "显示本页全部");
    }
    await register(page);
    assert.deepEqual(await pending(page, false), other);
    assert.equal(posts, 1);
    if (!registration) {
      await settle(page, order, digests);
      assert.equal(posts, 3);
    }
    stage = "安全退出";
    await action(page, "退出", "POST", "/session/logout");
    await expect(page.getByRole("button", { name: "登录", exact: true })).toBeVisible();
    assert.equal((await context.cookies()).length, 0);
    assert(clean);
    console.log("独立收款唯一待核对、错额拒绝、正确登记一次及移出通过");
  } finally {
    await browser.close();
  }
}

try {
  assert(!process.env.DEBUG && !process.env.PWDEBUG);
  const input = JSON.parse(readFileSync(0, "utf8"));
  if (process.argv[2] === "samples") process.stdout.write(JSON.stringify(samples(input)));
  else if (process.argv[2] === "settlement")
    process.stdout.write(JSON.stringify(settlement(input)));
  else {
    assert(["registration", "verify"].includes(process.argv[2]));
    await verify(input, process.argv[2] === "registration");
  }
} catch {
  console.error(`收款凭据浏览器验收失败 · ${stage}`);
  process.exitCode = 1;
}

import { createHash } from "node:crypto";
import { expect, type Locator, type Page, type Response, test } from "@playwright/test";
import { checkup } from "../../packages/contracts/src/checkup";
import { auditLog, changed } from "../../packages/contracts/src/operations";
import { change, ruleHistory, rules } from "../../packages/contracts/src/policyboard";
import { button, journey, press, response, select, text } from "./browser";
import { loadFixture } from "./fixture";
import { verifyOriginal } from "./operations";

// The second role must observe the committed result of the first.
test.describe.configure({ mode: "serial" });
const base = "/ops/v1";
const route = `${base}/rules`;
const kind = "PAIR_SETUP";
const pair = "BTC/EUR";
const value = "local-set";
const reason = "核实客户与交易员的欧元报价腿，单独保留法币关闭状态";
const hash = (text: string) => createHash("sha256").update(text).digest("hex");
const resourceId = `${kind}-${hash("issuer|PAIR_SETUP|client||BTC/EUR").slice(0, 24)}`;
const target = {
  kind,
  resourceId,
  pair,
  party: "client",
  subject: "",
  instrument: "",
  venue: "",
  account: "",
};

function posts(page: Page) {
  const writes: string[] = [];
  page.on("request", (req) => {
    if (req.method() === "POST") writes.push(new URL(req.url()).pathname);
  });
  return writes;
}

async function inspect(
  page: Page,
  action: () => Promise<unknown>,
  version: string,
  simulate: boolean,
  diagnostic: "" | "NO_ROUTE" | "ANCHOR_RATE",
) {
  const reply = await response(page, `${base}/checkup`, "GET", action);
  expect(Object.fromEntries(new URL(reply.url()).searchParams)).toEqual(
    simulate ? { limit: "50", currency: "EUR" } : { limit: "50" },
  );
  const found = checkup(await reply.json());
  expect(found).toMatchObject({
    settingsRevision: version,
    simulatedCurrency: simulate ? "EUR" : "",
    candidates: ["EUR"],
    complete: !diagnostic,
    red: diagnostic ? 1 : 0,
    yellow: 0,
    nextCursor: "",
  });
  if (diagnostic) {
    expect(found.items).toMatchObject([
      {
        severity: "RED",
        section: "pairs",
        code: diagnostic,
        currency: "EUR",
        ...(diagnostic === "ANCHOR_RATE" ? { pair, party: "client" } : {}),
        asOf: found.asOf,
        revision: found.revision,
      },
    ]);
    const row = page.getByRole("list", { name: "体检明细" }).getByRole("listitem");
    await expect(row).toHaveCount(1);
    await expect(row).toContainText(diagnostic);
  } else {
    expect(found.items).toEqual([]);
    await expect(page.getByText("当前范围没有体检项。")).toBeVisible();
  }
  await expect(page.getByRole("combobox", { name: "体检范围" })).toHaveValue(simulate ? "EUR" : "");
  const marker = simulate
    ? diagnostic
      ? "模拟发现红项"
      : "模拟结果无红项"
    : diagnostic
      ? "当前配置未完成"
      : "红项清零";
  await expect(page.getByText(marker, { exact: true })).toBeVisible();
  await expect(page.locator(".check-version code")).toHaveText(found.revision);
  if (simulate) {
    await expect(page.getByRole("heading", { name: "模拟启用 EUR" })).toBeVisible();
    await expect(page.getByText(/未更改开关，体检结果不授予开通权限/)).toBeVisible();
    await expect(page.getByText("红项清零", { exact: true })).toHaveCount(0);
  } else {
    await expect(button(page, "返回现状")).toHaveCount(0);
  }
  return found;
}

function fact(view: Locator, label: string) {
  return view
    .locator("dl.facts > div")
    .filter({ has: view.page().getByText(label, { exact: true }) })
    .locator("dd");
}
async function terms(view: Locator, label: "组合" | "改后") {
  await expect(fact(view, `${label}配置影响`)).toHaveText(
    "建立客户产品及 2 个主体的首版策略，法人法币仍关闭",
  );
  await expect(fact(view, `${label}法币开关`)).toHaveText("EUR · 保持关闭，版本 1 不变");
  await expect(fact(view, `${label}兑换腿`)).toHaveText("EUR/USD · 除以汇率");
  await expect(fact(view, `${label}主体 1`)).toHaveText("client");
  await expect(fact(view, `${label}主体 2`)).toHaveText("dealer");
  await expect(fact(view, `${label}主体 1 · 路线 1`)).toContainText("点差 10 基点");
  await expect(fact(view, `${label}主体 2 · 报价与交收`)).toContainText("仅可成交一次");
  await expect(view.getByText(/EUR\/USD.*fx-EUR.*paper-fx-EUR/)).toHaveCount(2);
  await expect(view.getByText(/数量至 .* BTC · 附加 0 基点/)).toHaveCount(6);
}

async function openSetup(page: Page) {
  const list = await response(page, route, "GET", () => press(page, /前往客户币对，模拟启用 EUR/));
  expect(new URL(list.url()).searchParams.get("section")).toBe("pairs");
  const data = rules(await list.json());
  expect(data.items.filter((row) => row.kind === kind)).toMatchObject([
    { ...target, value: "UNCONFIGURED", version: "1", editable: true, options: [value] },
  ]);
  await expect(page.getByText(/仅列出以 EUR 计价的获批首配组合/)).toBeVisible();
  await expect(page.getByRole("article")).toHaveCount(1);
  await expect(button(page, /客户币对开关/)).toHaveCount(0);
  const reply = await response(page, route, "GET", () =>
    press(page, /法币币对首配.*client.*BTC\/EUR/),
  );
  expect(Object.fromEntries(new URL(reply.url()).searchParams)).toEqual({
    section: "pairs",
    id: resourceId,
    limit: "50",
  });
  const result = rules(await reply.json());
  expect(result.items).toHaveLength(1);
  const detail = result.items[0]?.detail;
  if (!detail) throw Error("没有审批摘要");
  expect(detail.current).toEqual({ value: "UNCONFIGURED" });
  expect(detail.options).toMatchObject([
    {
      value,
      setup: {
        currency: "EUR",
        fiatVersion: "1",
        spot: "BTC/USDT",
        fx: "EUR/USD",
        fxOp: "DIVIDE",
        quantityScale: 8,
        priceScale: 2,
        amountScale: 2,
        anchorRate: "1",
        always: false,
        subjects: [
          { subject: "client", pairBps: "11", singleUse: false },
          { subject: "dealer", pairBps: "14", singleUse: true },
        ],
      },
    },
  ]);
  expect(JSON.stringify(result)).not.toMatch(
    /test-stock|verified-local|BankKey|ClientAccount|TradingAccount|_setupGrants/,
  );
  const panel = page.getByRole("region", { name: "法币币对首配核对" });
  await expect(button(page, "复核币对首配")).toBeDisabled();
  await select(page, "获批组合", value);
  await terms(panel, "组合");
  await text(page, "操作原因", reason);
  await press(page, "复核币对首配");
  await terms(panel, "组合");
  await expect(fact(panel, "法人")).toHaveText("issuer");
  await expect(fact(panel, "资源编号")).toHaveText(resourceId);
  await expect(fact(panel, "原版本")).toHaveText("1");
  await expect(fact(panel, "当前值")).toHaveText("未配置");
  await expect(fact(panel, "操作原因")).toHaveText(reason);
  const operationId = (await fact(panel, "申请编号").textContent())?.trim();
  if (!operationId || !/^[a-f0-9-]{36}$/.test(operationId)) throw Error("复核编号无效");
  return { operationId, detail };
}

async function submit(page: Page, { operationId, detail }: Awaited<ReturnType<typeof openSetup>>) {
  const post = await response(page, route, "POST", () => press(page, "确认币对首配"));
  const input = post.request().postDataJSON();
  const detailFingerprint = detail.fingerprint;
  const oldValue = "UNCONFIGURED";
  const actor = "finance";
  expect(change(input)).toEqual({
    operationId,
    resourceId,
    expectedVersion: "1",
    value,
    oldValue,
    detailFingerprint,
    reason,
  });
  expect(input).toEqual(change(input));
  const receipt = changed(await post.json());
  expect(receipt).toMatchObject({
    operationId,
    status: "APPLIED",
    audit: {
      operationId,
      resourceId,
      section: "pairs",
      actor,
      kind: "RULE_MANAGE",
      oldValue,
      newValue: value,
      version: "2",
      reason,
    },
  });
  await expect(page.getByRole("status").filter({ hasText: operationId })).toContainText(
    "首配时法人法币仍关闭。开通须另行授权",
  );
  await expect(button(page, "确认币对首配")).toHaveCount(0);
  await verifyOriginal(page, operationId, receipt);
  const audit = await response(page, `${base}/audit-log`, "GET", () => press(page, "配置变更记录"));
  const listed = auditLog(await audit.json());
  expect(listed.items.filter((item) => item.resourceId === resourceId)).toMatchObject([
    {
      actor,
      operationId,
      section: "pairs",
      kind: "RULE_MANAGE",
      result: "SUCCESS",
      oldValue,
      newValue: value,
      reason,
      at: receipt.audit.effectiveAt,
    },
  ]);
  await page
    .locator("details.live-record")
    .filter({ hasText: operationId })
    .locator("summary")
    .press("Enter");
  const result = await response(page, `${base}/rule-history`, "GET", () =>
    press(page, "查看当时参数 · 法币币对首配"),
  );
  expect(Object.fromEntries(new URL(result.url()).searchParams)).toEqual({
    operationId,
    resourceId,
    actor,
  });
  expect(ruleHistory(await result.json())).toEqual({
    audit: receipt.audit,
    status: "RECORDED",
    detail: {
      ...target,
      boardBefore: "1",
      boardAfter: "2",
      sourceBefore: "0",
      sourceAfter: "1",
      detailFingerprint,
      current: detail.current,
      selected: detail.options[0],
    },
  });
  const history = page.getByRole("region", { name: "变更时参数" });
  await expect(fact(history, "产品与主体策略版本")).toHaveText("0 → 1");
  await expect(history.locator("code")).toHaveText(detailFingerprint);
  await terms(history, "改后");
  await expect(history.getByRole("button")).toHaveCount(0);
}

const simulate = (page: Page) => select(page, "体检范围", "EUR");
test("首配复核", async ({ page }) => {
  const writes = posts(page);
  await journey(page, loadFixture(), "operator", async (count) => {
    await test.step("未配产品时模拟启用，按币种定位获批首配", async () => {
      const authorized = await page.evaluate(async (resource) => {
        const session = await fetch("/ops/v1/session", {
          mode: "same-origin",
          cache: "no-store",
          redirect: "error",
        });
        if (!session.ok) return false;
        const { organization, principal, role, tradingLead, grants } = await session.json();
        return (
          organization === "issuer" &&
          principal === "finance" &&
          role === "operator" &&
          tradingLead === true &&
          grants.includes(resource) &&
          grants.includes("RULE_MANAGE") &&
          !grants.some((id: string) => id.startsWith("FIAT_ENABLED-"))
        );
      }, resourceId);
      expect(authorized).toBe(true);
      const live = await inspect(page, () => press(page, "体检结果"), "1", false, "");
      const missing = await inspect(page, () => simulate(page), "1", true, "NO_ROUTE");
      expect(missing.revision).not.toBe(live.revision);
      await expect(page.getByText("该法币没有可检查的启用产品")).toBeVisible();
    });
    const selection = await test.step("逐主体核对价格、路线与关闭中的法币开关", async () => {
      const selection = await openSetup(page);
      expect(writes).toEqual([`${base}/session/login`]);
      return selection;
    });
    await test.step("仅提交一次并按原号核对首配快照", async () => {
      await submit(page, selection);
      expect(count("/rules")).toBe(1);
    });
    await test.step("现状有红项，模拟无红，返回现状仍关闭", async () => {
      const live = await inspect(page, () => press(page, "体检结果"), "2", false, "ANCHOR_RATE");
      const preview = await inspect(page, () => simulate(page), "2", true, "");
      expect(preview.revision).not.toBe(live.revision);
      const again = await inspect(page, () => press(page, "返回现状"), "2", false, "ANCHOR_RATE");
      expect(again.revision).toBe(live.revision);
      expect(again.items[0]?.id).toBe(live.items[0]?.id);
      expect(again.asOf > preview.asOf && preview.asOf > live.asOf).toBe(true);
      expect(writes).toEqual([`${base}/session/login`, route]);
    });
  });
  expect(writes).toEqual([`${base}/session/login`, route, `${base}/session/logout`]);
});

// The target pair must not be selectable. Submit the same documented quote
// body from the logged-in page, keeping its CSRF value inside the browser.
async function refused(page: Page, side: "BUY" | "SELL") {
  const body = { pair, side, quantity: "0.05" };
  const reply = await response(
    page,
    "/v1/quotes",
    "POST",
    () =>
      page.evaluate(async (input) => {
        const local = { mode: "same-origin", cache: "no-store", redirect: "error" } as const;
        const session = await fetch("/v1/session", local);
        if (!session.ok) throw Error("客户登录已失效");
        const { csrf } = await session.json();
        const blocked = await fetch("/v1/quotes", {
          ...local,
          method: "POST",
          headers: {
            "X-CSRF-Token": csrf,
            "X-Account-ID": "client",
            "Content-Type": "application/json",
            Accept: "application/json",
          },
          body: JSON.stringify(input),
          signal: AbortSignal.timeout(8000),
        });
        // Finish reading in Chromium before the runner rechecks the wire response.
        await blocked.arrayBuffer();
      }, body),
    422,
  );
  expect(reply.request().postDataJSON()).toEqual(body);
  expect(await reply.request().headerValue("x-account-id")).toBe("client");
  const requestId = await reply.headerValue("x-request-id");
  expect(requestId).toBeTruthy();
  expect(await reply.json()).toEqual({ code: "NO_QUOTE", requestId });
  return requestId;
}

test("法币禁报", async ({ page }) => {
  const fixture = loadFixture();
  const writes = posts(page);
  const directory: Response[] = [];
  page.on("response", (reply) => {
    if (new URL(reply.url()).pathname === "/v1/pairs" && reply.request().method() === "GET")
      directory.push(reply);
  });
  await journey(page, fixture, "customer", async (count) => {
    await test.step("已开币对正常询价，未开币对不可选", async () => {
      await expect(page.getByRole("combobox", { name: "交易币对" })).toBeVisible();
      const [pairs] = directory;
      if (!pairs || directory.length !== 1) throw Error("未取得本次客户币对目录");
      expect(pairs.status()).toBe(200);
      expect(await pairs.headerValue("cache-control")).toBe("no-store");
      expect((await pairs.json()).items).toMatchObject([{ base: "BTC", counter: "USDT" }]);
      await expect(page.getByRole("combobox", { name: "交易币对" }).locator("option")).toHaveText([
        "BTC / USDT",
      ]);
      await select(page, "交易币对", fixture.pair);
      await text(page, "询价数量（选填）", fixture.quantity);
      const market = await response(page, "/v1/quotes", "POST", () => press(page, "获取报价"));
      expect(await market.request().headerValue("x-account-id")).toBe(fixture.party);
      const quote = await market.json();
      expect(quote.pair).toBe("BTC/USDT");
      expect(quote.levels[0]).toMatchObject({ quantity: "0.05", price: "70070" });
      await expect(button(page, "确认买入 BTC")).toBeEnabled();
      expect(count("/orders")).toBe(0);
    });
    await test.step("同一客户双向直询未开币对均无报价", async () => {
      const buy = await refused(page, "BUY");
      const sell = await refused(page, "SELL");
      expect(buy).not.toBe(sell);
      expect(count("/quotes")).toBe(3);
      expect(count("/orders")).toBe(0);
    });
  });
  expect(writes).toEqual([
    "/v1/session/login",
    "/v1/quotes",
    "/v1/quotes",
    "/v1/quotes",
    "/v1/session/logout",
  ]);
});

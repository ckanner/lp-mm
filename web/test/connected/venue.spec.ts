import { createHash, randomUUID } from "node:crypto";
import { constants } from "node:fs";
import { lstat, open, writeFile } from "node:fs/promises";
import { isAbsolute, join } from "node:path";
import { expect, type Locator, type Page, type Response, test } from "@playwright/test";
import { journal, journals } from "../../packages/contracts/src/books";
import {
  auditLog,
  issue,
  read,
  review,
  reviewCase,
  reviewed,
} from "../../packages/contracts/src/operations";
import { decodeRisk } from "../../packages/contracts/src/trader";
import { decodeReceipt } from "../../packages/contracts/src/trading";
import {
  button,
  forbidden,
  journey,
  origins,
  press,
  response,
  select,
  text,
  wrap,
} from "./browser";
import { loadFixture } from "./fixture";
import { verifyOriginal } from "./operations";

const api = "/ops/v1";
const proof = "verified-partial";
const reason = "已核对原号、独立场所凭据及部分成交，余量继续在途";
const fill = { fillId: "sim-39-1-1", quantity: "0.02", price: "70000", proof };
type Case = ReturnType<typeof reviewCase>;
type Receipt = ReturnType<typeof reviewed>;
type Order = ReturnType<typeof order>;

function checkpoint<T>(title: string, check: () => Promise<T>) {
  return test.step(title, async () => {
    const evidence = await check();
    if (evidence === undefined) throw Error("外单核查步骤缺少完成证据");
    return evidence;
  });
}

function order() {
  const external = process.env.LPMM_REVIEW_ID;
  if (
    process.env.LPMM_MATERIALS_PHASE !== "venue" ||
    !external ||
    !/^H-[1-9]\d{0,18}$/.test(external)
  )
    throw Error("缺少本轮场所核查阶段或外单号");
  const fixture = loadFixture();
  if (!("trade" in fixture)) throw Error("未提供本轮合成成交");
  const trade = decodeReceipt(JSON.stringify(fixture.trade), { quantity: 8, price: 2, amount: 2 });
  expect(trade).toMatchObject({
    clientOrderId: "demo-only",
    orderId: expect.stringMatching(/^O[1-9]\d*$/),
    fillId: expect.stringMatching(/^F[1-9]\d*$/),
    pair: fixture.pair,
    quantity: fixture.quantity,
    side: "BUY",
    price: "70070",
    amount: "3503.5",
  });
  // Independently bind the venue's idempotency key to the customer intent.
  // The numeric H- order id supplied by the launcher is only a lookup key.
  const key = createHash("sha256")
    .update(["issuer", trade.pair, trade.clientOrderId].join("\0"))
    .digest("hex");
  return {
    fixture,
    trade,
    external,
    clientId: `H-${key.slice(0, 34)}`,
    path: `/external-orders/${external}/review`,
  };
}

// Only fixed markers cross this private rendezvous. Fetch the proof from the
// application after the issuer completes its independent original-ID lookup.
async function authorizeLookup() {
  const dir = process.env.LPMM_VENUE_SYNC;
  if (!dir || !isAbsolute(dir)) throw Error("缺少本轮场所同步目录");
  const root = await lstat(dir);
  if (!root.isDirectory() || root.uid !== process.getuid?.() || (root.mode & 0o077) !== 0)
    throw Error("场所同步目录隔离异常");
  const done = join(dir, "done");
  async function verified() {
    const file = await open(
      done,
      constants.O_RDONLY | constants.O_NOFOLLOW | constants.O_NONBLOCK,
    ).catch((error: NodeJS.ErrnoException) => {
      if (error.code !== "ENOENT") throw Error("无法核实场所查证信号");
    });
    if (!file) return false;
    try {
      const state = await file.stat();
      if (
        !state.isFile() ||
        state.nlink !== 1 ||
        state.uid !== root.uid ||
        state.size !== 9 ||
        (await file.readFile("utf8")) !== "VERIFIED\n"
      )
        throw Error("场所查证信号无效");
      return true;
    } finally {
      await file.close();
    }
  }
  if (await verified()) throw Error("查证不得早于首次拒绝");
  await writeFile(join(dir, "ready"), "READY\n", { flag: "wx", mode: 0o600 });
  await expect.poll(verified, { timeout: 25000, intervals: [50, 100, 200] }).toBe(true);
  return true;
}

async function scope(page: Page) {
  expect(new URL(page.url()).origin).toBe(origins.ops);
  const scoped = await page.evaluate(async () => {
    const session = await fetch("/ops/v1/session", {
      mode: "same-origin",
      cache: "no-store",
      redirect: "error",
    });
    if (!session.ok) return false;
    const { organization, principal, role, tradingLead, grants } = await session.json();
    const expected = [
      "OPS_CONTEXT",
      "OPS_ALL_PARTIES",
      "OPS_ALL_ACCOUNTS",
      "EXTERNAL_READ",
      "EXTERNAL_REVIEW",
      "AUDIT_READ",
    ];
    return (
      organization === "issuer" &&
      principal === "finance" &&
      role === "operator" &&
      tradingLead === false &&
      Array.isArray(grants) &&
      grants.length === expected.length &&
      expected.every((grant) => grants.includes(grant))
    );
  });
  expect(scoped).toBe(true);
  await expect(page.getByRole("navigation", { name: "运营模块" }).getByRole("button")).toHaveText([
    "外单核查",
    "操作记录",
    "配置变更记录",
  ]);
  await expect(page.locator(".ops-sync")).toContainText("Asia/Hong_Kong");
  await forbidden(page, "ops", "/catalogue?section=prices", null);
  await forbidden(page, "ops", "/cash-events", null);
  await press(page, "外单核查");
}

function fact(view: Locator, label: string) {
  return view
    .locator("dl.facts > div")
    .filter({ has: view.page().getByText(label, { exact: true }) })
    .locator("dd");
}
function local(stamp: string | null) {
  if (!stamp) return "未知";
  // The isolated issuer's business zone is UTC+08 for this rehearsal.
  return `${new Date(Date.parse(stamp) + 8 * 3600_000).toISOString().slice(0, -1).replace("T", " ")} Asia/Hong_Kong`;
}
function details(page: Page) {
  return page.getByRole("region", { name: "外单核查详情" });
}
async function rowFacts(page: Page, target: Order, row: Case) {
  const { external, clientId, trade } = target;
  expect(row).toMatchObject({
    externalId: external,
    clientId,
    venue: "alpha",
    account: "demo",
    pair: trade.pair,
    side: trade.side,
    requested: trade.quantity,
    released: "0",
    sendable: null,
  });
  expect(row.asOf >= trade.filledAt).toBe(true);
  const view = details(page);
  const header = view.locator(":scope > .ops-heading");
  await expect(header.getByRole("heading", { level: 2 })).toHaveText(`${external} · ${trade.pair}`);
  await expect(header.locator("span")).toHaveText(`版本 ${row.revision}`);
  const stamp = view.locator(":scope > .live-stamp time");
  await expect(stamp).toHaveAttribute("datetime", row.asOf);
  await expect(stamp).toHaveText(local(row.asOf));
  await expect(view.locator(".ops-value span")).toHaveText("已发买入");
  await expect(view.locator(".ops-value strong")).toHaveText(`${trade.quantity} BTC`);
  await expect(fact(view, "场所 / 账户")).toHaveText("alpha / demo");
  await expect(fact(view, "场所原号")).toHaveText(clientId);
  await expect(fact(view, "已确认成交")).toHaveText(`${row.confirmed} BTC`);
  await expect(fact(view, "仍在途")).toHaveText(`${row.held} BTC`);
  await expect(fact(view, "已释放")).toHaveText("0 BTC");
  await expect(fact(view, "当前可新增")).toHaveText("未知");
  await expect(fact(view, "最后事件")).toHaveText(local(row.lastEvent));
  await expect(fact(view, "最近查证")).toHaveText(local(row.checkedAt));
}

async function query(page: Page, target: Order) {
  await expect(page.getByRole("textbox", { name: "外单号", exact: true })).toHaveValue(
    target.external,
  );
  const reply = await response(page, api + target.path, "GET", () => press(page, "查询外单号"));
  return result(page, target, reply);
}
async function result(page: Page, target: Order, reply: Response) {
  expect(reply.status()).toBe(200);
  expect(new URL(reply.url()).search).toBe("");
  const row = read(reviewCase, await reply.text());
  await rowFacts(page, target, row);
  return row;
}
function unchanged(row: Case, prior: Case) {
  expect(row.asOf >= prior.asOf).toBe(true);
  expect(row).toEqual({ ...prior, asOf: row.asOf });
}

async function held(page: Page, row: Case, verified: boolean) {
  expect(row).toMatchObject({
    state: "UNVERIFIED",
    revision: "1",
    confirmed: "0",
    held: "0.05",
    fills: [],
    reason: "PENDING_CHECK",
    proof: verified ? proof : "",
    lastEvent: null,
    checkedAt: verified ? expect.any(String) : null,
  });
  await expect(details(page)).toContainText("未确认，保留原占用");
  const history = page.getByRole("region", { name: "已确认成交明细" });
  await expect(history).toContainText("0 笔");
  await expect(history).toContainText("暂无可核实的逐笔成交");
  await expect(history.locator(".live-note")).toHaveCount(0);
  await expect(button(page, "确认凭据核查")).toHaveCount(0);
  if (!verified) {
    expect(row).toMatchObject({ preview: null });
    await expect(page.getByRole("region", { name: "待核查成交明细" })).toHaveCount(0);
    await expect(page.getByRole("textbox", { name: "场所凭据编号" })).toHaveCount(0);
    await expect(button(page, "复核凭据核查")).toHaveCount(0);
    await expect(page.getByRole("main")).not.toContainText(proof);
  }
}

// In this one-fill scenario the simulator's evidence and trade timestamps
// are identical. No value comes from the rendezvous or from an editable field.
async function preview(page: Page, row: Case) {
  if (
    !("preview" in row) ||
    !row.preview ||
    typeof row.preview !== "object" ||
    !("at" in row.preview) ||
    typeof row.preview.at !== "string" ||
    !row.checkedAt
  )
    throw Error("缺少独立查证的逐笔明细");
  const { at } = row.preview;
  expect(row.preview).toEqual({
    remoteId: "sim-39-1",
    status: "PARTIAL",
    filled: fill.quantity,
    at,
    fills: [
      {
        fillId: fill.fillId,
        quantity: fill.quantity,
        price: fill.price,
        at,
        fee: "0",
        feeAsset: "",
        comparison: "NEW",
      },
    ],
  });
  const view = page.getByRole("region", { name: "待核查成交明细" });
  await expect(view).toContainText("尚未入账");
  await expect(fact(view, "凭据")).toHaveText(proof);
  await summary(view);
  const entry = await item(view, at);
  await expect(fact(entry, "手续费")).toHaveText("0");
  await expect(view.locator("input,select,textarea,button,[contenteditable]")).toHaveCount(0);
  return at;
}
async function summary(view: Locator) {
  await expect(fact(view, "场所订单号")).toHaveText("sim-39-1");
  await expect(fact(view, "场所状态")).toHaveText("部分成交");
  await expect(fact(view, "场所累计成交")).toHaveText("0.02 BTC");
}
async function item(view: Locator, at: string) {
  const entry = view.locator(".live-note");
  await expect(entry).toHaveCount(1);
  await expect(entry.locator("strong")).toHaveText(fill.fillId);
  await expect(fact(entry, "数量")).toHaveText("0.02 BTC");
  await expect(fact(entry, "单价")).toHaveText("70,000 USDT");
  await expect(fact(entry, "成交时点")).toHaveText(local(at));
  return entry;
}

// Exercise the business refusals with the same grants as the real review.
// Only replay after verifying the saved result. Do not retry unknown writes.
async function submit(page: Page, target: Order, body: string, status: 200 | 422) {
  expect(new URL(page.url()).origin).toBe(origins.ops);
  const { operationId } = read(review, body);
  const result = await page.evaluate(
    async ({ path, body, operationId }) => {
      const options = { mode: "same-origin", cache: "no-store", redirect: "error" } as const;
      const session = await fetch("/ops/v1/session", options);
      if (!session.ok) throw Error("场所核查会话已失效");
      const { csrf } = await session.json();
      const headers = { "X-CSRF-Token": csrf };
      const reply = await fetch(path, {
        ...options,
        method: "POST",
        body,
        headers: { ...headers, "Content-Type": "application/json" },
      });
      const original =
        reply.status === 422
          ? await fetch(`/ops/v1/operations/${operationId}`, { ...options, headers })
          : undefined;
      return {
        status: reply.status,
        body: await reply.text(),
        original: original && { status: original.status, body: await original.text() },
      };
    },
    { path: api + target.path, body, operationId },
  );
  expect(result.status).toBe(status);
  if (status === 422) {
    const error = read(issue, result.body);
    expect(error.code).toBe("EVIDENCE_MISMATCH");
    if (error.operationId !== undefined) expect(error.operationId).toBe(operationId);
    if (result.original?.status !== 404) throw Error("拒绝后原号仍可查到回执或未获明确结论");
    const absent = read(issue, result.original.body);
    expect(absent.code).toBe("NOT_FOUND");
    if (absent.operationId !== undefined) expect(absent.operationId).toBe(operationId);
  }
  return result.body;
}
async function refuse(page: Page, target: Order, prior: Case, reference: string) {
  const request = review({
    operationId: randomUUID(),
    expectedVersion: prior.revision,
    proof: reference,
    reason: "核查独立场所原始凭据",
  });
  await submit(page, target, JSON.stringify(request), 422);
  const fresh = await query(page, target);
  unchanged(fresh, prior);
  await held(page, fresh, !!prior.proof);
  return fresh;
}

async function confirm(page: Page, target: Order, row: Case) {
  const input = page.getByRole("textbox", { name: "场所凭据编号" });
  await expect(input).toHaveValue("");
  await expect(page.getByRole("textbox", { name: "操作原因" })).toHaveValue("");
  await text(page, "场所凭据编号", row.proof);
  await expect(button(page, "复核凭据核查")).toBeDisabled();
  await text(page, "操作原因", reason);
  await press(page, "复核凭据核查");
  const view = details(page).locator(".ops-edit");
  await expect(view.getByRole("heading", { name: "请核对凭据核查内容" })).toBeVisible();
  await expect(fact(view, "原外单")).toHaveText(target.external);
  await expect(fact(view, "场所原号")).toHaveText(target.clientId);
  await expect(fact(view, "场所")).toHaveText("alpha");
  await expect(fact(view, "账户")).toHaveText("demo");
  await expect(fact(view, "交易对")).toHaveText("BTC/USDT");
  await expect(fact(view, "方向")).toHaveText("买入 BTC，支付 USDT");
  await expect(fact(view, "已入账成交")).toHaveText("0 BTC");
  await expect(fact(view, "待核新增成交")).toHaveText("1 笔 · 0.02 BTC");
  await expect(fact(view, "新增计价金额（不含费）")).toHaveText("1,400 USDT");
  await expect(fact(view, "新增手续费")).toHaveText("0");
  await expect(fact(view, "核查提示")).toHaveText("仅计新成交，以核查回执为准。");
  await expect(view.locator("input,select,textarea,[contenteditable]")).toHaveCount(0);
  await expect(fact(view, "版本")).toHaveText(row.revision);
  await expect(fact(view, "仍在途")).toHaveText("0.05 BTC");
  await expect(fact(view, "原凭据")).toHaveText(row.proof);
  await expect(fact(view, "操作原因")).toHaveText(reason);
  await summary(view);
  await preview(page, row);
  const operationId = (await fact(view, "申请编号").textContent())?.trim();
  if (!operationId || !/^[a-f0-9-]{36}$/.test(operationId)) throw Error("复核申请编号无效");
  const [fresh, post] = await Promise.all([
    page.waitForResponse(
      (r) => new URL(r.url()).pathname === api + target.path && r.request().method() === "GET",
      { timeout: 12000 },
    ),
    response(page, api + target.path, "POST", () => press(page, "确认凭据核查")),
  ]);
  const body = post.request().postData();
  if (!body) throw Error("缺少原始操作");
  expect(read(review, body)).toEqual({
    operationId,
    expectedVersion: row.revision,
    proof: row.proof,
    reason,
  });
  expect(await post.request().headerValue("x-account-id")).toBeNull();
  const receipt = read(reviewed, await post.text());
  expect(receipt).toMatchObject({
    operationId,
    status: "APPLIED",
    audit: {
      actor: "finance",
      operationId,
      resourceId: target.external,
      section: "external",
      kind: "EXTERNAL_REVIEW",
      version: "2",
      oldValue: "UNVERIFIED",
      newValue: "OPEN",
      currency: "",
      reason,
    },
  });
  await expect(page.getByRole("status").filter({ hasText: operationId })).toContainText(
    "已核实操作回执",
  );
  await expect(button(page, "查询原操作")).toHaveCount(0);
  const current = await result(page, target, fresh);
  expect(receipt.current.asOf >= row.asOf).toBe(true);
  unchanged(current, reviewCase(receipt.current));
  return { body, receipt, current };
}
async function applied(page: Page, row: Case, at: string) {
  expect(row).toMatchObject({
    state: "OPEN",
    revision: "2",
    confirmed: "0.02",
    held: "0.03",
    reason: "CONFIRMED",
    lastEvent: expect.any(String),
    proof: "",
    checkedAt: null,
    preview: null,
  });
  expect(row.fills).toEqual([{ ...fill, at }]);
  await expect(details(page)).toContainText("执行中");
  await expect(page.getByRole("region", { name: "待核查成交明细" })).toHaveCount(0);
  await expect(button(page, "复核凭据核查")).toHaveCount(0);
  await expect(button(page, "确认凭据核查")).toHaveCount(0);
  const history = page.getByRole("region", { name: "已确认成交明细" });
  await expect(history).toContainText("1 笔");
  const record = await item(history, at);
  await expect(fact(record, "凭据")).toHaveText(proof);
}

async function history(page: Page, receipt: Receipt) {
  const { operationId, audit } = receipt;
  const route = `${api}/audit-log`;
  const initial = await response(page, route, "GET", () => press(page, "操作记录"));
  expect(new URL(initial.url()).searchParams.get("scope")).toBe("operations");
  await text(page, "经办人", audit.actor);
  await text(page, "操作类型", audit.kind);
  await text(page, "资源编号", audit.resourceId);
  const reply = await response(page, route, "GET", () => press(page, "查询记录"));
  expect(Object.fromEntries(new URL(reply.url()).searchParams)).toEqual({
    scope: "operations",
    limit: "50",
    actor: audit.actor,
    action: audit.kind,
    resourceId: audit.resourceId,
  });
  const log = read(auditLog, await reply.text());
  expect(log.nextCursor).toBe("");
  // Access attempts may repeat. There must be only one committed command
  // for this external order after the rejection, approval and exact replay.
  expect(log.items.filter((entry) => entry.section === "external")).toMatchObject([
    {
      operationId,
      actor: audit.actor,
      kind: audit.kind,
      resourceId: audit.resourceId,
      at: audit.effectiveAt,
      reason,
      result: "SUCCESS",
      oldValue: "UNVERIFIED",
      newValue: "OPEN",
    },
  ]);
  const entry = page
    .getByRole("region", { name: "历史记录" })
    .locator("details.live-record")
    .filter({ hasText: operationId });
  await expect(entry).toHaveCount(1);
  const heading = entry.locator("summary");
  await expect(heading).toContainText("EXTERNAL_REVIEW");
  await expect(heading).toContainText(audit.actor);
  await expect(heading.locator("[data-result=SUCCESS]")).toHaveText("成功");
  await expect(heading.locator("time")).toHaveText(local(audit.effectiveAt));
  await heading.press("Enter");
  await expect(fact(entry, "业务分区")).toHaveText("external");
  await expect(fact(entry, "资源编号")).toHaveText(audit.resourceId);
  await expect(fact(entry, "申请编号")).toHaveText(operationId);
  await expect(fact(entry, "原因")).toHaveText(reason);
  await expect(entry.getByRole("button")).toHaveCount(0);
  return operationId;
}

// A second authorized user can trace the booking, but cannot inherit the
// finance user's write grants or read a private copy of their receipt.
async function traceBooking(reader: Page, external: string, operationId: string) {
  expect(operationId).toMatch(/^[a-f0-9-]{36}$/);
  const path = api + "/journals";
  await response(reader, path, "GET", () => press(reader, "流水与追踪"));
  await select(reader, "追踪方式", "OPERATION");
  await text(reader, "追踪编号", operationId);
  const query = { referenceType: "OPERATION", reference: operationId, limit: "200" };
  const first = await response(reader, path, "GET", () => press(reader, "查询首页"));
  expect(Object.fromEntries(new URL(first.url()).searchParams)).toEqual(query);
  const result = journals(await first.json());
  expect(result.nextCursor).toBe("");
  expect(result.items).toHaveLength(1);
  const [entry] = result.items;
  if (!entry) throw Error("本次核查未定位到成交凭证");
  expect(entry).toMatchObject({
    kind: "VENUE_FILL",
    source: "HEDGE",
    status: "POSTED",
    reversible: false,
    blockedReason: "UNSUPPORTED",
    version: "1",
  });
  expect(entry.links.filter((l) => l.type === "OPERATION")).toEqual([
    { type: "OPERATION", reference: operationId, party: "" },
  ]);
  expect(entry.links).toContainEqual({ type: "HEDGE", reference: external, party: "" });
  expect(entry.entries).toHaveLength(4);
  for (const [category, currency, side, amount] of [
    ["VENUE", "BTC", "D", "0.02"],
    ["TRADING", "BTC", "C", "-0.02"],
    ["TRADING", "USDT", "D", "1400"],
    ["VENUE", "USDT", "C", "-1400"],
  ]) {
    expect(entry.entries).toContainEqual(
      expect.objectContaining({ category, currency, side, amount }),
    );
  }
  const section = reader.getByRole("region", { name: "记账动作" });
  const article = section
    .getByRole("article")
    .filter({ has: reader.getByText(entry.id, { exact: true }) });
  const detail = await response(reader, path + "/" + entry.id, "GET", () =>
    article.getByRole("button", { name: /分录/ }).press("Enter"),
  );
  expect(journal(await detail.json())).toEqual(entry);
  const view = article.getByRole("region", { name: "记账明细" });
  await expect(view.getByText(/逐币核对.*合计 0/)).toBeVisible();
  await expect(view.getByRole("button", { name: /对冲单号/ })).toContainText(external);
  await expect(button(reader, "复核原动作冲正")).toHaveCount(0);
  const back = view.getByRole("button", { name: /申请编号/ });
  await expect(back).toContainText(operationId);
  await wrap(reader, 390);
  const revisit = await response(reader, path, "GET", () => back.press("Enter"));
  expect(Object.fromEntries(new URL(revisit.url()).searchParams)).toEqual(query);
  const again = journals(await revisit.json());
  expect(again.items).toEqual([entry]);
  expect(again.nextCursor).toBe("");
  return entry.id;
}

async function financeReview(page: Page, target: Order) {
  const path = target.path;
  let operationId = "";
  const writes: string[] = [];
  page.on("request", (request) => {
    if (request.method() === "POST") writes.push(new URL(request.url()).pathname);
  });
  await journey(page, target.fixture, "operator", async (count) => {
    const initial = await checkpoint("核实外单范围与原号未决占用", async () => {
      await scope(page);
      await text(page, "外单号", target.external);
      const row = await query(page, target);
      await held(page, row, false);
      expect(count(path)).toBe(0);
      return row;
    });
    const before = await checkpoint("无独立凭据拒绝核查且不入账", async () => {
      const row = await refuse(page, target, initial, proof);
      expect(count(path)).toBe(1);
      return row;
    });
    await checkpoint("等待独立场所查证原号", async () => {
      const verified = await authorizeLookup();
      expect(count(path)).toBe(1);
      await expect(details(page).locator(".live-stamp time")).toHaveAttribute(
        "datetime",
        before.asOf,
      );
      return verified;
    });
    const checked = await checkpoint("重查凭据并拒绝错件", async () => {
      const row = await query(page, target);
      await held(page, row, true);
      expect(
        row.asOf >= before.asOf &&
          !!row.checkedAt &&
          row.checkedAt >= before.asOf &&
          row.checkedAt <= row.asOf,
      ).toBe(true);
      const at = await preview(page, row);
      expect(at >= target.trade.filledAt).toBe(true);
      await text(page, "操作原因", "核对凭据编号与原外单");
      await text(page, "场所凭据编号", "unrelated");
      await expect(button(page, "复核凭据核查")).toBeDisabled();
      await expect(button(page, "确认凭据核查")).toHaveCount(0);
      const fresh = await refuse(page, target, row, "unrelated");
      expect(count(path)).toBe(2);
      expect(await preview(page, fresh)).toBe(at);
      return { row: fresh, at };
    });
    const appliedOrder = await checkpoint("网页确认部分成交并保留未决余量", async () => {
      const saved = await confirm(page, target, checked.row);
      expect(count(path)).toBe(3);
      await applied(page, saved.current, checked.at);
      await verifyOriginal(page, saved.receipt.operationId, saved.receipt);
      return saved;
    });
    operationId = await checkpoint("原号重放不重复成交并核实审计", async () => {
      const { receipt, body, current } = appliedOrder;
      const replay = read(reviewed, await submit(page, target, body, 200));
      expect(replay).toEqual(receipt);
      expect(count(path)).toBe(4);
      const after = await query(page, target);
      unchanged(after, current);
      await applied(page, after, checked.at);
      await wrap(page, 390);
      return history(page, receipt);
    });
  });
  expect(writes).toEqual([
    `${api}/session/login`,
    api + path,
    api + path,
    api + path,
    api + path,
    `${api}/session/logout`,
  ]);
  return operationId;
}

async function dealerPosition(page: Page, target: Order, pending: "0.05" | "0.03") {
  const initial = pending === "0.05";
  const reply = await response(page, "/v1/trader/positions", "GET", () =>
    press(page, initial ? "持仓与敞口" : "刷新快照"),
  );
  expect(new URL(reply.url()).origin).toBe(origins.platform);
  expect(await reply.request().headerValue("x-account-id")).toBeNull();
  const frame = decodeRisk(await reply.text());
  expect(frame.positions).toHaveLength(1);
  const totals = [
    ["BTC", initial ? "1.95" : "1.97", initial ? "2" : "2.02"],
    ["USDT", initial ? "203503.5" : "202103.5", initial ? "200000" : "198600"],
  ];
  expect(frame.balances.map(({ asset, net, venue }) => [asset, net, venue])).toEqual(totals);
  const balances = page.getByRole("table", { name: "各币种头寸与保证金" });
  await expect(balances.locator('td[data-label="已记账净头寸"]')).toHaveText(
    initial ? ["1.95", "203,503.5"] : ["1.97", "202,103.5"],
  );
  const [row] = frame.positions;
  if (!row?.since || !row.dueAt) throw Error("缺少原持仓到期或在途起点");
  expect(row).toMatchObject({
    pair: target.trade.pair,
    externalOrderId: target.external,
    side: "BUY",
    net: `-${pending}`,
    pending,
    sendable: "0",
    reason: "UNVERIFIED",
    dueAt: target.trade.filledAt,
  });
  expect(row.dueAt < row.since && row.since <= frame.asOf).toBe(true);
  const card = page.locator(".position-card");
  await expect(card.getByRole("heading")).toHaveText(row.pair);
  await expect(card).toContainText(`外单 ${target.external}`);
  const utc = (stamp: string) => `${stamp.slice(0, -1).replace("T", " ")} UTC`;
  await expect(card).toContainText(`原到期 ${utc(row.dueAt)}`);
  if (initial) await card.locator("summary").press("Enter");
  await expect(fact(card, "状态开始")).toBeVisible();
  await expect(fact(card, "状态开始")).toHaveText(utc(row.since));
  // A stale valuation can remain visible, but cannot authorize a new hedge.
  if (!initial) {
    expect(frame.expiresAt <= frame.asOf).toBe(true);
    await expect(page.getByText(/数据已过期/)).toBeVisible();
  }
  await expect(card.locator(".position-stats strong")).toHaveText([
    `-${pending} BTC`,
    `${pending} BTC`,
    frame.expiresAt <= frame.serverTime ? "待刷新" : /^(?:0\s*BTC|待刷新)$/,
  ]);
  await wrap(page, 390);
  return { since: row.since, revision: BigInt(frame.revision) };
}

test("原号外单查证与部分成交", async ({ page, browser }) => {
  const target = order();
  // Keep the dealer signed in through the booking, without sharing any
  // browser storage or authentication with either operations session.
  const dealer = await browser.newPage({ serviceWorkers: "block" });
  const dealerWrites: string[] = [];
  dealer.on("request", (request) => {
    if (request.method() === "POST") dealerWrites.push(new URL(request.url()).pathname);
  });
  let operationId = "";
  try {
    await journey(dealer, target.fixture, "dealer", async () => {
      const before = await checkpoint("交易员核对原到期和全部在途", () =>
        dealerPosition(dealer, target, "0.05"),
      );
      operationId = await financeReview(page, target);
      await checkpoint("交易员重读同一外单的部分成交余量", async () => {
        const after = await dealerPosition(dealer, target, "0.03");
        expect(after.since).toBe(before.since);
        expect(after.revision > before.revision).toBe(true);
        return after;
      });
    });
  } finally {
    await dealer.close();
  }
  expect(dealerWrites).toEqual(["/v1/session/login", "/v1/session/logout"]);
  const reader = await page.context().newPage();
  const readerWrites: string[] = [];
  reader.on("request", (request) => {
    if (request.method() === "POST") readerWrites.push(new URL(request.url()).pathname);
  });
  await journey(reader, target.fixture, "ops-reader", async () => {
    await checkpoint("只读按核查申请查新增成交并反查原申请", () =>
      traceBooking(reader, target.external, operationId),
    );
  });
  expect(readerWrites).toEqual([`${api}/session/login`, `${api}/session/logout`]);
});

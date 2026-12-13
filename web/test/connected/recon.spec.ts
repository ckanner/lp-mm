import { createHash } from "node:crypto";
import { constants } from "node:fs";
import { lstat, open, writeFile } from "node:fs/promises";
import { isAbsolute, join } from "node:path";
import { expect, type Locator, type Page, type Response, test } from "@playwright/test";
import {
  auditLog,
  batches,
  changed,
  issue,
  read,
  reviewCase,
} from "../../packages/contracts/src/operations";
import {
  type Page as Board,
  batchPattern,
  page as boardPage,
  checks,
  layers,
  verify,
} from "../../packages/contracts/src/reconboard";
import { decodeReceipt } from "../../packages/contracts/src/trading";
import { button, forbidden, journey, origins, press, response, text, wrap } from "./browser";
import { loadFixture } from "./fixture";
import { verifyOriginal } from "./operations";

const api = "/ops/v1";
const zone = "Asia/Hong_Kong";
const proof = "recon-corrected";
const reason = "核对本批场所可用余额及独立更正，保留原差额";
const kind = "RECON_VERIFY";
type Target = ReturnType<typeof target>;
type Receipt = ReturnType<typeof changed>;
type Batch = ReturnType<typeof batches>["items"][number];

function checkpoint<T>(title: string, check: () => Promise<T>) {
  return test.step(title, async () => {
    const value = await check();
    if (value === undefined) throw Error("本批对账缺少完成证据");
    return value;
  });
}
function target() {
  const batch = process.env.LPMM_RECON_BATCH;
  const cut = process.env.LPMM_RECON_CUT;
  const external = process.env.LPMM_REVIEW_ID;
  if (
    process.env.LPMM_MATERIALS_PHASE !== "recon" ||
    !cut ||
    !/^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{6}Z$/.test(cut) ||
    !batch ||
    !batchPattern.test(batch) ||
    !external ||
    !/^H-[1-9]\d{0,18}$/.test(external)
  )
    throw Error("缺少本轮核实阶段、批次、截点或外单");
  const fixture = loadFixture();
  if (!("trade" in fixture)) throw Error("缺少本轮客户成交");
  const trade = decodeReceipt(JSON.stringify(fixture.trade), { quantity: 8, price: 2, amount: 2 });
  expect(trade).toMatchObject({
    clientOrderId: "demo-only",
    side: "BUY",
    pair: fixture.pair,
    quantity: fixture.quantity,
    price: "70070",
    amount: "3503.5",
  });
  const client = createHash("sha256")
    .update(["issuer", trade.pair, trade.clientOrderId].join("\0"))
    .digest("hex");
  const base = `/reconciliations/${batch}`;
  return {
    fixture,
    trade,
    batch,
    external,
    clientId: `H-${client.slice(0, 34)}`,
    finding: `D-${batch.slice(2)}-1`,
    board: `${base}/board`,
    write: `${base}/verifications`,
  };
}

// The browser receives no correction material. The independent source may
// proceed only after the real form submission failed and had no receipt.
async function correction() {
  const dir = process.env.LPMM_RECON_SYNC;
  if (!dir || !isAbsolute(dir)) throw Error("缺少本轮对账同步目录");
  const root = await lstat(dir);
  if (!root.isDirectory() || root.uid !== process.getuid?.() || (root.mode & 0o077) !== 0)
    throw Error("对账同步目录隔离异常");
  const done = join(dir, "done");
  async function verified() {
    const file = await open(
      done,
      constants.O_RDONLY | constants.O_NOFOLLOW | constants.O_NONBLOCK,
    ).catch((error: NodeJS.ErrnoException) => {
      if (error.code !== "ENOENT") throw Error("无法核对更正导入信号");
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
        throw Error("更正导入信号无效");
      return true;
    } finally {
      await file.close();
    }
  }
  if (await verified()) throw Error("更正不能早于缺件拒绝");
  await writeFile(join(dir, "ready"), "READY\n", { flag: "wx", mode: 0o600 });
  await expect.poll(verified, { timeout: 25000, intervals: [50, 100, 200] }).toBe(true);
  return true;
}

function fact(view: Locator, name: string) {
  return view
    .locator("dl.facts > div")
    .filter({ has: view.page().getByText(name, { exact: true }) })
    .locator("dd");
}
function local(stamp: string) {
  // Keep all six digits of a reconciliation cut. Audit times carry three.
  const time = new Date(Date.parse(stamp) + 8 * 3600_000)
    .toISOString()
    .slice(0, 19)
    .replace("T", " ");
  return `${time}${stamp.slice(19, -1)} ${zone}`;
}
function params(reply: Response) {
  return Object.fromEntries(new URL(reply.url()).searchParams);
}
async function scope(page: Page) {
  expect(new URL(page.url()).origin).toBe(origins.ops);
  const scoped = await page.evaluate(async () => {
    const response = await fetch("/ops/v1/session", {
      mode: "same-origin",
      cache: "no-store",
      redirect: "error",
    });
    if (!response.ok) return false;
    const { organization, principal, role, tradingLead, grants } = await response.json();
    const expected = [
      "OPS_CONTEXT",
      "OPS_ALL_PARTIES",
      "OPS_ALL_ACCOUNTS",
      "EXTERNAL_READ",
      "EXTERNAL_REVIEW",
      "AUDIT_READ",
      "RECON_READ",
      "RECON_VERIFY",
    ];
    return (
      organization === "issuer" &&
      principal === "finance" &&
      role === "operator" &&
      tradingLead === false &&
      Array.isArray(grants) &&
      grants.length === expected.length &&
      expected.every((g) => grants.includes(g))
    );
  });
  expect(scoped).toBe(true);
  await expect(page.getByRole("navigation", { name: "运营模块" }).getByRole("button")).toHaveText([
    "对账差异",
    "分层对账",
    "外单核查",
    "操作记录",
    "配置变更记录",
  ]);
  await expect(page.locator(".ops-sync")).toContainText(zone);
  await forbidden(page, "ops", "/catalogue?section=prices", null);
  await forbidden(page, "ops", "/cash-events", null);
}
async function exposure(page: Page, run: Target) {
  await press(page, "外单核查");
  await text(page, "外单号", run.external);
  const reply = await response(page, `${api}/external-orders/${run.external}/review`, "GET", () =>
    press(page, "查询外单号"),
  );
  const row = read(reviewCase, await reply.text());
  expect(row).toMatchObject({
    externalId: run.external,
    clientId: run.clientId,
    venue: "alpha",
    account: "demo",
    pair: run.trade.pair,
    side: run.trade.side,
    requested: run.trade.quantity,
    state: "OPEN",
    revision: "2",
    confirmed: "0.02",
    held: "0.03",
    released: "0",
    preview: null,
    checkedAt: null,
    proof: "",
    fills: [{ fillId: "sim-39-1-1", quantity: "0.02", price: "70000", proof: "verified-partial" }],
  });
  const view = page.getByRole("region", { name: "外单核查详情" });
  await expect(fact(view, "场所原号")).toHaveText(run.clientId);
  await expect(fact(view, "场所 / 账户")).toHaveText("alpha / demo");
  await expect(fact(view, "已确认成交")).toHaveText("0.02 BTC");
  await expect(fact(view, "仍在途")).toHaveText("0.03 BTC");
  await expect(fact(view, "已释放")).toHaveText("0 BTC");
  await expect(button(page, "复核凭据核查")).toHaveCount(0);
  return row;
}

// Scheduled runs may precede the selected run. Follow real page cursors and
// match the full id rather than assuming that the first row is our cut.
async function selectBatch(page: Page, run: Target) {
  const path = `${api}/reconciliations`;
  let responsePage = await response(page, path, "GET", () => press(page, "分层对账"));
  const cursors = new Set<string>();
  for (;;) {
    const list = read(batches, await responsePage.text());
    const row = list.items.find((item) => item.id === run.batch);
    if (row) {
      expect(row).toMatchObject({ entity: "issuer", owner: "finance", zone, findingCount: "1" });
      expect(row.checks.filter((c) => c.state === "ALERT")).toMatchObject([{ code: "RECON-03" }]);
      const choice = page
        .getByRole("region", { name: "选择对账批次" })
        .getByRole("button")
        .filter({ has: page.getByText(row.id, { exact: true }) });
      await expect(choice).toHaveCount(1);
      await expect(choice).toContainText(local(row.asOf));
      const first = await response(page, api + run.board, "GET", () => choice.press("Enter"));
      return { row, first };
    }
    if (!list.nextCursor || cursors.has(list.nextCursor)) throw Error("未找到本轮固定批次");
    cursors.add(list.nextCursor);
    responsePage = await response(page, path, "GET", () => press(page, "下一页"));
    expect(params(responsePage).cursor).toBe(list.nextCursor);
  }
}

async function summary(
  page: Page,
  row: Batch,
  reply: Response,
  explained: boolean,
  query: Record<string, string>,
) {
  expect(reply.status()).toBe(200);
  expect(params(reply)).toEqual({ ...query, limit: "50" });
  const report = read(boardPage, await reply.text());
  expect(report).toMatchObject({
    batch: row.id,
    entity: "issuer",
    zone,
    owner: "finance",
    state: "DIFFERENCE",
    bankScope: "NO_ENABLED_BANKS",
    day: local(row.asOf).slice(0, 10),
  });
  expect(report.asOf).toBe(process.env.LPMM_RECON_CUT);
  expect(Date.parse(report.asOf)).toBe(Date.parse(row.asOf));
  const totals = (layer: string, count: number, code = "") => {
    const red = layer === "EXTERNAL" && (code === "" || code === "RECON-03");
    return {
      layer,
      code,
      count: String(count),
      state: red ? "DIFFERENCE" : count ? "MATCH" : "EMPTY",
      differences: red ? "1" : "0",
      missing: "0",
      unexplained: red && !explained ? "1" : "0",
    };
  };
  const layerCounts = [18, 8, 4, 12, 6] as const;
  const checkCounts = [1, 12, 4, 18, 1, 4, 2, 0, 0, 1, 1, 0, 4] as const;
  expect(report.layers).toEqual(layers.map((layer, i) => totals(layer, layerCounts[i] ?? -1)));
  expect(report.checks).toEqual(
    Object.entries(checks).map(([code, layer], i) => totals(layer, checkCounts[i] ?? -1, code)),
  );
  const dashboard = page.locator(".recon-summary");
  await expect(dashboard.locator('[data-state="DIFFERENCE"]')).toContainText("有差异");
  await expect(dashboard).toContainText(local(report.asOf));
  await expect(dashboard).toContainText("已确认无启用银行户");
  await expect(
    page.getByRole("heading", { name: `对账批次 ${row.id}`, exact: true }),
  ).toBeVisible();
  await expect(button(page, /三层.*外部.*有差异/)).toContainText(`未解释 ${explained ? 0 : 1}`);
  return report;
}

async function detail(page: Page, run: Target, report: Board, explained: boolean) {
  expect(report.nextCursor).toBe("");
  const [line] = report.items;
  if (!line || report.items.length !== 1) throw Error("原红差缺失或不唯一");
  expect(line).toMatchObject({
    id: run.finding,
    version: "1",
    layer: "EXTERNAL",
    code: "RECON-03",
    asset: "BTC",
    field: "AVAILABLE",
    venue: "alpha",
    account: "demo",
    reference: "inventory",
    expected: "2.02",
    observed: "2.03",
    difference: "0.01",
    tolerance: "0",
    severity: "RED",
    state: "DIFFERENCE",
    reason: "DIFFERENCE",
  });
  const issueButton = page
    .getByRole("region", { name: "对账明细" })
    .getByRole("button", { name: /RECON-03.*可用/ });
  await expect(issueButton).toContainText("0.01");
  await expect(issueButton.locator('[data-state="DIFFERENCE"]')).toHaveText(
    explained ? "红 · 差异 已核实" : "红 · 差异",
  );
  await issueButton.press("Enter");
  const view = page.getByRole("region", { name: "明细组成" });
  await expect(view.getByRole("heading")).toHaveText(`${run.finding} · 版本 1`);
  for (const [label, value] of Object.entries({
    核对字段: "AVAILABLE",
    机构或场所: "alpha",
    账户: "demo",
    关联编号: "inventory",
    币种或币对: "BTC",
    预期: "2.02",
    实测: "2.03",
    "实测－预期": "0.01",
    允许差额: "0",
  }))
    await expect(fact(view, label)).toHaveText(value);
  await expect(button(page, /录入实际余额|更正实际余额|查看相关流水|追加跟进/)).toHaveCount(0);
  const notice = view.locator(".live-note");
  if (explained) {
    const evidence = line.verification;
    if (!evidence) throw Error("缺少本批核实记录");
    expect(evidence).toMatchObject({ actor: "finance", proof, reason, journalId: "" });
    expect(evidence.at >= report.asOf).toBe(true);
    await expect(notice).toHaveCount(1);
    await expect(notice.locator("strong")).toHaveText(`已核实 finance ${local(evidence.at)}`);
    await expect(notice).toContainText(reason);
    await expect(notice).toContainText(`凭据 ${proof} 独立外部更正`);
    await expect(button(page, "补充核实记录")).toHaveCount(0);
  } else {
    expect(line.verification).toBeNull();
    await expect(notice).toHaveCount(0);
    await expect(button(page, "补充核实记录")).toBeVisible();
  }
}

async function show(page: Page, run: Target, row: Batch, first: Response, explained: boolean) {
  const path = api + run.board;
  const initial = await summary(page, row, first, explained, { view: "layer" });
  const filtered = await response(page, path, "GET", () => press(page, /三层.*外部.*有差异/));
  const inventory = await summary(page, row, filtered, explained, {
    view: "layer",
    layer: "EXTERNAL",
  });
  expect(inventory.asOf).toBe(initial.asOf);
  expect(inventory.nextCursor).toBe("");
  const parts = inventory.items.filter((item) => item.code === "RECON-03");
  expect(parts).toHaveLength(4);
  for (const [asset, field, value] of [
    ["BTC", "FROZEN", "0"],
    ["USDT", "AVAILABLE", "196500"],
    ["USDT", "FROZEN", "2100"],
  ] as const) {
    expect(parts.filter((x) => x.asset === asset && x.field === field)).toMatchObject([
      {
        venue: "alpha",
        account: "demo",
        reference: "inventory",
        expected: value,
        observed: value,
        tolerance: "0",
        state: "MATCH",
      },
    ]);
  }
  const issues = await response(page, path, "GET", () => press(page, "异常清单"));
  const report = await summary(page, row, issues, explained, { view: "issues", layer: "EXTERNAL" });
  expect(report.asOf).toBe(initial.asOf);
  await detail(page, run, report, explained);
  return report;
}
async function refresh(page: Page, run: Target, row: Batch, prior: Board, explained: boolean) {
  const reply = await response(page, api + run.board, "GET", () => press(page, "刷新批次"));
  const board = await summary(page, row, reply, explained, { view: "issues", layer: "EXTERNAL" });
  expect(board).toEqual(prior);
  await detail(page, run, board, explained);
  return board;
}

// GET a rejected application's original id, or replay the one successful
// request byte for byte. Keep the session token in the live browser context.
async function original(page: Page, path: string, body?: string) {
  expect(new URL(page.url()).origin).toBe(origins.ops);
  return page.evaluate(
    async ({ path, body }) => {
      const options = { mode: "same-origin", cache: "no-store", redirect: "error" } as const;
      const session = await fetch("/ops/v1/session", options);
      if (!session.ok) throw Error("核实会话已失效");
      const { csrf } = await session.json();
      const headers: Record<string, string> = { "X-CSRF-Token": csrf };
      if (body) headers["Content-Type"] = "application/json";
      const result = await fetch(path, {
        ...options,
        headers,
        ...(body ? { method: "POST", body } : {}),
      });
      return { status: result.status, body: await result.text() };
    },
    { path: api + path, body },
  );
}
async function confirm(page: Page, run: Target, current: Board, alias: string, status: 200 | 422) {
  await press(page, "补充核实记录");
  const detail = page.getByRole("region", { name: "明细组成" });
  const form = detail.locator(".ops-edit");
  await expect(form.getByLabel("关联凭证（选填）")).toHaveValue("");
  await expect(form.getByLabel("核实凭据编号")).toHaveValue("");
  await expect(form.getByLabel("操作原因")).toHaveValue("");
  await text(page, "核实凭据编号", alias);
  await expect(button(page, "复核差异核实")).toBeDisabled();
  await text(page, "操作原因", reason);
  await press(page, "复核差异核实");
  await expect(form.getByRole("heading", { name: "请核对差异核实内容" })).toBeVisible();
  for (const [label, value] of Object.entries({
    原批次: run.batch,
    原始截点: local(current.asOf),
    业务日期: current.day,
    对象: run.finding,
    账户: "demo",
    币种或币对: "BTC",
    当前版本: "1",
    原实测: "2.03",
    关联凭证: "独立外部更正",
    凭据编号: alias,
    操作原因: reason,
  }))
    await expect(fact(form, label)).toHaveText(value);
  const operationId = (await fact(form, "申请编号").textContent())?.trim();
  if (
    !operationId ||
    !/^[a-f0-9]{8}-[a-f0-9]{4}-4[a-f0-9]{3}-[89ab][a-f0-9]{3}-[a-f0-9]{12}$/.test(operationId)
  )
    throw Error("核实申请号无效");
  const [fresh, post] = await Promise.all([
    page.waitForResponse(
      (r) => new URL(r.url()).pathname === api + run.board && r.request().method() === "GET",
      { timeout: 12000 },
    ),
    response(page, api + run.write, "POST", () => press(page, "确认差异核实"), status),
  ]);
  const body = post.request().postData();
  if (!body) throw Error("缺少核实命令");
  expect(await post.request().headerValue("x-account-id")).toBeNull();
  expect(read(verify, body)).toStrictEqual({
    operationId,
    batch: run.batch,
    findingId: run.finding,
    expectedVersion: "1",
    proof: alias,
    reason,
  });
  await expect(page.getByRole("status").filter({ hasText: operationId })).toContainText(
    status === 200 ? "已核实操作回执" : "证据内容不符，未保存",
  );
  await expect(button(page, "查询原操作")).toHaveCount(0);
  return { operationId, body, fresh, post };
}
async function denied(page: Page, run: Target, row: Batch, current: Board, alias: string) {
  const { operationId, post, fresh } = await confirm(page, run, current, alias, 422);
  const problem = read(issue, await post.text());
  expect(problem.code).toBe("EVIDENCE_MISMATCH");
  if (problem.operationId !== undefined) expect(problem.operationId).toBe(operationId);
  const absent = await original(page, `/operations/${operationId}`);
  expect(absent.status).toBe(404);
  const missing = read(issue, absent.body);
  expect(missing.code).toBe("NOT_FOUND");
  if (missing.operationId !== undefined) expect(missing.operationId).toBe(operationId);
  expect(await show(page, run, row, fresh, false)).toEqual(current);
  return operationId;
}
async function apply(page: Page, run: Target, row: Batch, current: Board) {
  const { operationId, post, fresh, body } = await confirm(page, run, current, proof, 200);
  const receipt = read(changed, await post.text());
  expect(receipt).toMatchObject({
    operationId,
    status: "APPLIED",
    audit: {
      operationId,
      actor: "finance",
      kind,
      section: "reconciliations",
      resourceId: run.finding,
      version: "1",
      oldValue: "OPEN",
      newValue: "VERIFIED",
      currency: "BTC",
      reason,
    },
  });
  await verifyOriginal(page, operationId, receipt);
  const final = await show(page, run, row, fresh, true);
  // A verification only appends an explanation. It must never replace the
  // external amount, turn the row green or silently change another check.
  const clear = (items: Board["layers"]) => items.map((item) => ({ ...item, unexplained: "0" }));
  expect(final).toEqual({
    ...current,
    layers: clear(current.layers),
    checks: clear(current.checks),
    items: current.items.map((item) => ({ ...item, verification: final.items[0]?.verification })),
  });
  return { body, receipt, final };
}

async function history(page: Page, receipt: Receipt) {
  const { operationId, audit } = receipt;
  const path = `${api}/audit-log`;
  const initial = await response(page, path, "GET", () => press(page, "操作记录"));
  expect(params(initial).scope).toBe("operations");
  await text(page, "经办人", audit.actor);
  await text(page, "操作类型", kind);
  await text(page, "资源编号", audit.resourceId);
  const query = await response(page, path, "GET", () => press(page, "查询记录"));
  expect(params(query)).toEqual({
    scope: "operations",
    limit: "50",
    actor: audit.actor,
    action: kind,
    resourceId: audit.resourceId,
  });
  const log = read(auditLog, await query.text());
  expect(log.nextCursor).toBe("");
  // Access attempts may repeat, but only one accepted action is authorized.
  expect(
    log.items.filter(
      (record) => record.section === "reconciliations" && record.result === "SUCCESS",
    ),
  ).toMatchObject([
    {
      operationId,
      actor: audit.actor,
      kind,
      resourceId: audit.resourceId,
      reason,
      at: audit.effectiveAt,
      oldValue: "OPEN",
      newValue: "VERIFIED",
    },
  ]);
  const entry = page
    .getByRole("region", { name: "历史记录" })
    .locator("details.live-record")
    .filter({ hasText: operationId })
    .filter({ has: page.locator('[data-result="SUCCESS"]') });
  await expect(entry).toHaveCount(1);
  const heading = entry.locator("summary");
  await expect(heading).toContainText(kind);
  await expect(heading).toContainText(audit.actor);
  await expect(heading.locator("time")).toHaveText(local(audit.effectiveAt));
  await heading.press("Enter");
  await expect(fact(entry, "业务分区")).toHaveText("reconciliations");
  await expect(fact(entry, "资源编号")).toHaveText(audit.resourceId);
  await expect(fact(entry, "申请编号")).toHaveText(operationId);
  await expect(fact(entry, "原因")).toHaveText(reason);
  return operationId;
}

test("固定批次对账差异与独立更正", async ({ page }) => {
  const run = target();
  const writes: string[] = [];
  page.on("request", (req) => {
    if (req.method() === "POST") writes.push(new URL(req.url()).pathname);
  });
  await journey(page, run.fixture, "operator", async (count) => {
    const prior = await checkpoint("核对权限与原外单未决余量", async () => {
      await scope(page);
      const order = await exposure(page, run);
      expect(count(run.write)).toBe(0);
      return order;
    });
    const { row, current } = await checkpoint("直查本批原始红差和未解释数", async () => {
      const { row, first } = await selectBatch(page, run);
      expect(Date.parse(row.asOf) >= Date.parse(run.trade.filledAt)).toBe(true);
      const current = await show(page, run, row, first, false);
      expect(count(run.write)).toBe(0);
      return { row, current };
    });
    const absent = await checkpoint("无独立更正拒绝核实且原号无回执", async () => {
      const rejected = await denied(page, run, row, current, proof);
      expect(count(run.write)).toBe(1);
      return rejected;
    });
    await checkpoint("等待独立来源导入本批更正", async () => {
      await correction();
      const unchanged = await refresh(page, run, row, current, false);
      expect(count(run.write)).toBe(1);
      return unchanged;
    });
    const saved = await checkpoint("拒绝错件后网页核实并保留原差", async () => {
      const wrong = await denied(page, run, row, current, "unrelated");
      expect(count(run.write)).toBe(2);
      const result = await apply(page, run, row, current);
      expect(new Set([absent, wrong, result.receipt.operationId]).size).toBe(3);
      expect(count(run.write)).toBe(3);
      return result;
    });
    await checkpoint("原号重放不增解释且审计唯一", async () => {
      const replay = await original(page, run.write, saved.body);
      expect(replay.status).toBe(200);
      expect(read(changed, replay.body)).toEqual(saved.receipt);
      expect(count(run.write)).toBe(4);
      await verifyOriginal(page, saved.receipt.operationId, saved.receipt);
      await refresh(page, run, row, saved.final, true);
      await wrap(page, 390);
      const now = await exposure(page, run);
      expect(now.asOf >= prior.asOf).toBe(true);
      expect(now).toEqual({ ...prior, asOf: now.asOf });
      return history(page, saved.receipt);
    });
  });
  expect(writes).toEqual([
    `${api}/session/login`,
    ...Array(4).fill(api + run.write),
    `${api}/session/logout`,
  ]);
});

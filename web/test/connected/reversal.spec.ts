import { constants } from "node:fs";
import { lstat, open, writeFile } from "node:fs/promises";
import { isAbsolute, join } from "node:path";
import { setTimeout as delay } from "node:timers/promises";
import { expect, type Locator, type Page, type Response, test } from "@playwright/test";

import {
  type Journal,
  journal,
  journals,
  movementReceipt,
} from "../../packages/contracts/src/books";
import { page as movements, submit } from "../../packages/contracts/src/movements";
import {
  auditLog,
  capacity,
  cashPage,
  issue,
  read,
  reversal,
} from "../../packages/contracts/src/operations";
import { accounts } from "../../packages/contracts/src/registry";
import { decodeReceipt } from "../../packages/contracts/src/trading";
import { button, journey, origins, press, response, text, wrap } from "./browser";
import { held as cost, loadFixture } from "./fixture";
import { facts, linked, record, terms, verifyOriginal } from "./operations";
import type { Receipt } from "./platform";

const api = "/ops/v1";
const zone = "Asia/Hong_Kong";
const proof = "payment-correction";
const reason = "按独立更正核实未核销收款，追加反向凭证";
const registerReason = "联调核对已发生的收付";
const kind = "CASH_REVERSE";
const uuid = /^[a-f0-9]{8}-[a-f0-9]{4}-4[a-f0-9]{3}-[89ab][a-f0-9]{3}-[a-f0-9]{12}$/;
type Posted = ReturnType<typeof posting>;
type Position = Awaited<ReturnType<typeof terms>>;

function checkpoint<T>(title: string, check: () => Promise<T>) {
  return test.step(title, async () => {
    const result = await check();
    if (result === undefined) throw Error("业务步骤缺少完成证据");
    return result;
  });
}

// Respect the local site's 30 requests/second budget, including session reads.
// Only pace a new step after a burst. Responses and rendered facts are the gates.
function pacing(page: Page) {
  const times: number[] = [];
  page.on("request", (r) => {
    if (new URL(r.url()).pathname.startsWith(`${api}/`)) times.push(performance.now());
  });
  return async () => {
    const recent = times.at(-12);
    if (recent !== undefined) {
      const wait = recent + 1050 - performance.now();
      if (wait > 0) await delay(wait);
    }
  };
}

async function correction() {
  const dir = process.env.LPMM_REVERSAL_SYNC;
  if (!dir || !isAbsolute(dir)) throw Error("缺少本轮冲正同步目录");
  const root = await lstat(dir);
  if (!root.isDirectory() || root.uid !== process.getuid?.() || (root.mode & 0o077) !== 0)
    throw Error("冲正同步目录隔离异常");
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
    const { organization, principal, role, tradingLead, grants, accounts } = await response.json();
    const expected = [
      "OPS_CONTEXT",
      "OPS_ALL_PARTIES",
      "OPS_ALL_ACCOUNTS",
      "CASH_READ",
      "CASH_REGISTER",
      "CASH_REVERSE",
      "REGISTRY_READ",
      "JOURNAL_READ",
      "AUDIT_READ",
      "RISK_READ",
      "SETTLEMENT_READ",
    ];
    return (
      organization === "issuer" &&
      principal === "finance" &&
      role === "operator" &&
      tradingLead === false &&
      Array.isArray(accounts) &&
      accounts.length === 2 &&
      accounts.some((a) => a.id === "client" && a.internal === false) &&
      accounts.some((a) => a.id === "internal" && a.internal === true) &&
      Array.isArray(grants) &&
      grants.length === expected.length &&
      expected.every((g) => grants.includes(g))
    );
  });
  expect(scoped).toBe(true);
  await expect(page.locator(".ops-sync")).toContainText(zone);
  await expect(button(page, /外单核查|收款白名单|分层对账|余额与待结算/)).toHaveCount(0);
}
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
async function lookup(page: Page, party: string, trade: Receipt) {
  const report = await linked(page, trade.orderId);
  const { orderId, quoteId, pair, side, quantity, price, amount, filledAt } = trade;
  expect(report).toMatchObject({
    orderId,
    quoteId,
    party,
    pair,
    side,
    quantity,
    price,
    amount,
    filledAt,
  });
  const id = report.obligationId;
  expect(id).toMatch(/^S-[1-9]\d*$/);
  const position = await terms(page, id, party, () => press(page, `查看履约 ${id}`));
  return { report, position };
}

async function held(page: Page, party: string, trade: Receipt, first?: Posted, reverse?: Posted) {
  const { report, position } = await lookup(page, party, trade);
  const { row, cap } = position;
  expect(report.evidence).toHaveLength(0);
  expect(row).toMatchObject({
    state: "RECEIVABLE",
    reserve: cost.used,
    incoming: { asset: "USDT", requested: "3503.5", settled: "0", open: "3503.5" },
    outgoing: { asset: "BTC", requested: "0.05", settled: "0", open: "0.05" },
    allocations: [],
    nextCursor: "",
  });
  expect(cap).toMatchObject({
    mode: "CREDIT",
    asset: "USD",
    capacity: { limit: "200000", used: cost.used, daily: cost.used, available: cost.available },
  });
  await checkFacts(page.locator(".live-book"), {
    原始占用编号: row.usageId,
    原始占用: `${cost.shown} USD`,
    尚未收取: "3,503.5 USDT",
    尚未交付: "0.05 BTC",
  });
  if (first) {
    const remaining = reverse ? "0" : "3503.5";
    const correction = reverse?.journal.id ?? "";
    expect(row.sources).toMatchObject([
      {
        id: "payment",
        direction: "IN",
        asset: "USDT",
        account: "inventory",
        proof: "payment",
        journal: first.journal.id,
        amount: "3503.5",
        remaining,
        maximum: remaining,
        correction,
      },
    ]);
    await checkFacts(page.getByRole("region", { name: "收付凭证详情" }), {
      来源账户别名: "inventory",
      凭据: "payment",
      入账凭证: first.journal.id,
      原金额: "3,503.5 USDT",
      未分配: reverse ? "0 USDT" : "3,503.5 USDT",
      冲回凭证: correction || "—",
    });
  } else expect(row.sources).toEqual([]);
  await expect(button(page, "复核核销")).toHaveCount(0);
  await viewCapacity(page, position);
  return {
    id: row.id,
    usage: row.usageId,
    version: row.version,
    reserve: row.reserve,
    policy: row.policyVersion,
    incoming: row.incoming,
    outgoing: row.outgoing,
    capacity: cap.capacity,
  };
}
async function viewCapacity(page: Page, position: Position) {
  const result = await response(
    page,
    `${api}/counterparties/${position.row.party}/capacity`,
    "GET",
    () => press(page, "查看机构交易能力"),
  );
  const { capacity: metrics } = capacity(await result.json());
  expect(metrics).toEqual(position.cap.capacity);
  const view = page.getByRole("region", { name: "机构交易能力" });
  await expect(view.getByText(`${cost.shown} USD`, { exact: true })).toBeVisible();
  await expect(
    view.locator(".capacity-values > div").filter({ hasText: "未结占用" }).locator("strong"),
  ).toHaveText(cost.shown);
}

async function balances(page: Page, registered: boolean) {
  const reply = await response(page, `${api}/accounts`, "GET", () => press(page, "账本账户"));
  const { items, nextCursor } = read(accounts, await reply.text());
  expect(nextCursor).toBe("");
  const rows = page.getByRole("region", { name: "账本账户", exact: true }).getByRole("button");
  const view = page.getByRole("region", { name: "账本账户详情" });
  await expect(rows).toHaveCount(items.length);
  async function key(
    currency: "USDT" | "BTC",
    sub: "UNALLOCATED" | "SETTLEMENT" | "VENUE",
    balance: string,
  ) {
    const found = items.filter(
      (row) =>
        row.status === "ACTIVE" &&
        row.currency === currency &&
        (sub === "VENUE"
          ? row.role === "VENUE" && row.externalId === "alpha-demo"
          : row.role === "CLIENT" && row.owner === "client" && row.subaccount === sub),
    );
    const [item] = found;
    if (found.length !== 1 || !item) throw Error("账本账户未唯一定位");
    expect(item.balance).toBe(balance);
    const entry = rows.nth(items.indexOf(item));
    await entry.press("Enter");
    await expect(entry).toHaveAttribute("aria-pressed", "true");
    await expect(fact(view, "账本键")).toHaveText(item.ledgerKey);
    await expect(fact(view, "子账户")).toHaveText(item.subaccount);
    await expect(view.locator(".ops-value strong")).toHaveText(
      `${balance.replace(/\B(?=(\d{3})+(?!\d))/g, ",")} ${currency}`,
    );
    return item.ledgerKey;
  }
  const pending = await key("USDT", "UNALLOCATED", registered ? "-3503.5" : "0");
  const settled = await key("USDT", "SETTLEMENT", "3503.5");
  const inventory = await key("USDT", "VENUE", registered ? "203503.5" : "200000");
  expect(await key("BTC", "UNALLOCATED", "0")).toBe(pending);
  expect(await key("BTC", "SETTLEMENT", "-0.05")).toBe(settled);
  expect(await key("BTC", "VENUE", "2")).toBe(inventory);
  expect(inventory).toBe("inventory");
  expect(new Set([pending, settled, inventory]).size).toBe(3);
  return pending;
}

function posting(
  receipt: ReturnType<typeof movementReceipt>,
  operationId: string,
  pending: string,
  reverses = "",
) {
  const { journal: line, current } = receipt;
  if (!line || !current) throw Error("缺少登记或冲正的可核实分录");
  const debit = reverses ? pending : "inventory",
    credit = reverses ? "inventory" : pending;
  const note = reverses ? reason : registerReason;
  expect(operationId).toMatch(uuid);
  expect(line.id).toMatch(/^J-CASH-[1-9]\d*$/);
  expect(line.id).not.toBe(reverses);
  expect(current).toEqual({
    journalId: line.id,
    reverses,
    kind: "RECEIPT",
    status: reverses ? "REVERSED" : "POSTED",
  });
  expect(receipt).toMatchObject({
    operationId,
    status: "APPLIED",
    audit: {
      actor: "finance",
      operationId,
      section: "cash",
      kind: reverses ? kind : "CASH_REGISTER",
      reason: note,
      currency: "USDT",
      oldValue: reverses ? "POSTED" : "UNPOSTED",
      newValue: current.status,
      version: reverses ? "2" : "1",
      resourceId: reverses || operationId,
    },
  });
  expect(line).toMatchObject({
    operationId,
    actor: "finance",
    version: "1",
    source: "payment",
    proof: reverses ? proof : "payment",
    reason: note,
    asset: "USDT",
    amount: "3503.5",
    debit,
    credit,
    reverses,
  });
  return { ...receipt, journal: line, current };
}

async function register(page: Page, pending: string) {
  const empty = await response(page, `${api}/movements`, "GET", () => press(page, "资金业务登记"));
  expect(read(movements, await empty.text())).toMatchObject({ items: [], nextCursor: "" });
  const created = await record(page, "client", facts[0], pending);
  if (!created.body) throw Error("缺少登记命令");
  const input = read(submit, created.body);
  expect(input).toMatchObject({
    kind: "RECEIPT",
    party: "client",
    reason: registerReason,
    memo: "",
    legs: [
      {
        legId: "in",
        externalId: "alpha-demo",
        externalVersion: "1",
        ledgerKey: "inventory",
        currency: "USDT",
        amount: "3503.5",
        source: "user-credit",
        proof: "payment",
        network: "ETHEREUM",
        channel: "ETHEREUM",
        recipientId: "",
        recipientVersion: "",
        revealId: "",
        reference: "a".repeat(64),
      },
    ],
  });
  expect(input.fee).toBeUndefined();
  expect(input.broker).toBeUndefined();
  const result = posting(movementReceipt(created.receipt), input.operationId, pending);
  expect(result.journal.id).toBe(created.id);
  await verifyOriginal(page, input.operationId, result);
  return result;
}

async function checkMovement(page: Page, first: Posted) {
  const reply = await response(page, `${api}/movements`, "GET", () => press(page, "资金业务登记"));
  expect(read(movements, await reply.text())).toMatchObject({
    nextCursor: "",
    items: [
      {
        operationId: first.operationId,
        kind: "RECEIPT",
        status: "REVERSED",
        journalId: first.journal.id,
        party: "client",
        legs: [
          {
            legId: "in",
            ledgerKey: "inventory",
            externalId: "alpha-demo",
            amount: "3503.5",
            currency: "USDT",
            network: "ETHEREUM",
            source: "user-credit",
          },
        ],
      },
    ],
  });
  const entry = page.locator(".pay-history article");
  await expect(entry).toHaveCount(1);
  await expect(entry.locator(".ops-heading strong")).toHaveText("已冲正");
  await expect(entry.locator(".pay-record b")).toHaveText("已收 3,503.5 USDT");
  await expect(
    entry.getByRole("button", { name: `查看凭证 ${first.journal.id}`, exact: true }),
  ).toBeVisible();
}

async function checkFacts(view: Locator, values: Record<string, string>) {
  for (const [name, value] of Object.entries(values))
    await expect(fact(view, name)).toHaveText(value);
}

async function cash(
  page: Page,
  first: Posted,
  approved: boolean,
  reverse?: Posted,
  refresh?: Response,
) {
  const reply =
    refresh ??
    (await response(page, `${api}/cash-events`, "GET", () => press(page, "资金登记与冲正")));
  expect(reply.status()).toBe(200);
  const data = read(cashPage, await reply.text());
  expect(data.nextCursor).toBe("");
  expect(data.sources).toMatchObject([
    {
      entity: "issuer",
      id: "payment",
      party: "client",
      account: "inventory",
      related: first.journal.id,
      proof: "payment",
      correction: approved ? proof : "",
      direction: "IN",
      purpose: "RECEIPT",
      asset: "USDT",
      amount: "3503.5",
    },
  ]);
  const events = reverse ? [first.journal, reverse.journal] : [first.journal];
  expect(data.journal).toEqual(events);
  const view = page.getByRole("region", { name: "外部流水详情" });
  await expect(view.locator(".ops-value strong")).toHaveText("3,503.5 USDT");
  await checkFacts(view, { 归属法人: "issuer", 账户: "inventory", 外部凭据: "payment" });
  await expect(view.locator("details.live-record")).toHaveCount(events.length);
  for (const line of events) {
    const record = view.locator("details.live-record").filter({
      has: view
        .page()
        .getByText((line.reverses ? "反向凭证 " : "登记凭证 ") + line.id, { exact: true }),
    });
    await record.locator("summary").press("Enter");
    await checkFacts(record, {
      借方: line.debit,
      贷方: line.credit,
      金额: "3,503.5 USDT",
      证据: line.proof,
      原凭证: line.reverses || "—",
      操作号: line.operationId,
      操作人: "finance",
      操作原因: line.reason,
      记账时间: local(line.at),
    });
  }
  if (reverse) await expect(view).toContainText("原记录已冲正");
  if (approved && !reverse) {
    await expect(view).toContainText(`已核实冲回证据 ${proof}`);
    await expect(button(page, "复核冲正")).toBeDisabled();
  } else {
    await expect(button(page, "复核冲正")).toHaveCount(0);
    await expect(view.getByLabel("核对冲回凭据编号")).toHaveCount(0);
  }
  return { sources: data.sources, journal: data.journal };
}

async function openJournal(page: Page, row: Journal, expected: Posted) {
  const table = page.getByRole("region", { name: "记账动作" });
  const id = expected.journal.id;
  const article = table.getByRole("article").filter({ has: page.getByText(id, { exact: true }) });
  await expect(
    article.getByText(row.status === "POSTED" ? "已记账" : "已冲正", { exact: true }),
  ).toBeVisible();
  const detail = await response(page, `${api}/journals/${id}`, "GET", () =>
    article.getByRole("button", { name: /分录/ }).press("Enter"),
  );
  expect(read(journal, await detail.text())).toEqual(row);
  const view = article.getByRole("region", { name: "记账明细" });
  await expect(view.getByRole("heading", { name: `原始分录 ${id}`, exact: true })).toBeVisible();
  await expect(view.locator(".book-net")).toHaveText("逐币核对 USDT 合计 0");
  expect(row.links).toContainEqual({
    type: "OPERATION",
    reference: expected.operationId,
    party: "client",
  });
  expect(
    row.links.some((link) => ["ORDER", "CLIENT_ORDER", "OBLIGATION"].includes(link.type)),
  ).toBe(false);
  const { debit, credit } = expected.journal;
  expect(row.entries).toHaveLength(2);
  expect(row.entries).toEqual(
    expect.arrayContaining([
      {
        ledgerKey: debit,
        side: "D",
        currency: "USDT",
        amount: "3503.5",
        category: debit === "inventory" ? "VENUE" : "CLIENT",
      },
      {
        ledgerKey: credit,
        side: "C",
        currency: "USDT",
        amount: "-3503.5",
        category: credit === "inventory" ? "VENUE" : "CLIENT",
      },
    ]),
  );
  for (const [index, entry] of row.entries.entries()) {
    const debit = entry.side === "D";
    await expect(
      fact(view, `${index + 1} ${debit ? "借" : "贷"} · ${entry.ledgerKey}`),
    ).toContainText(`${debit ? "" : "-"}3,503.5 USDT`);
  }
  await expect(view.getByRole("button", { name: "复核原动作冲正" })).toHaveCount(
    row.reversible ? 1 : 0,
  );
}

async function books(page: Page, first: Posted, reverse?: Posted) {
  const list = await response(page, `${api}/journals`, "GET", () => press(page, "流水与追踪"));
  const all = read(journals, await list.text());
  expect(all.nextCursor).toBe("");
  expect(all.items.filter((row) => row.kind === "CLIENT_TRADE")).toHaveLength(1);
  expect(all.items.filter((row) => row.kind === "ALLOCATION")).toHaveLength(0);
  const entries = all.items.filter((row) => row.id.startsWith("J-CASH-"));
  expect(entries).toHaveLength(reverse ? 2 : 1);
  const before = entries.find((item) => item.id === first.journal.id);
  if (!before) throw Error("未保留登记原件");
  expect(before).toMatchObject({
    kind: "RECEIPT",
    source: "MOVEMENT",
    status: reverse ? "REVERSED" : "POSTED",
    version: reverse ? "2" : "1",
    reversible: !reverse,
    blockedReason: reverse ? "ALREADY_REVERSED" : "",
    reverses: "",
    reversedBy: reverse?.journal.id ?? "",
  });
  await openJournal(page, before, first);
  if (reverse) {
    const after = entries.find((item) => item.id === reverse.journal.id);
    if (!after) throw Error("缺少反向分录");
    expect(after).toMatchObject({
      kind: "REVERSAL",
      source: "CORRECTION",
      status: "POSTED",
      version: "1",
      reversible: false,
      blockedReason: "REVERSAL",
      reverses: before.id,
      reversedBy: "",
    });
    await openJournal(page, after, reverse);
  }
  return { before, entries };
}

async function confirm(page: Page, first: Posted, alias: string, via: "journals" | "cash-events") {
  const live = via === "cash-events";
  const title = live ? "冲正" : "原动作冲正";
  const label = live ? "核对冲回凭据编号" : "更正凭据编号";
  const form = page.locator(".ops-edit");
  await expect(form.getByLabel(label)).toHaveValue("");
  await expect(form.getByLabel("操作原因")).toHaveValue("");
  await text(page, label, alias);
  await expect(button(page, `复核${title}`)).toBeDisabled();
  await text(page, "操作原因", reason);
  await press(page, `复核${title}`);
  await expect(form.getByRole("heading", { name: `请核对${title}内容` })).toBeVisible();
  const { id, credit, debit } = first.journal;
  if (live)
    await checkFacts(form, {
      原凭证: id,
      客户机构: "client",
      原借方: debit,
      原贷方: credit,
      原金额: "3,503.5 USDT",
      冲正借方: credit,
      冲正贷方: debit,
      冲正依据: alias,
    });
  else await checkFacts(form, { 原动作: id, 更正凭据: alias });
  await expect(fact(form, "操作原因")).toHaveText(reason);
  const operationId = (await fact(form, "申请编号").textContent())?.trim();
  if (!operationId || !uuid.test(operationId)) throw Error("冲正申请号无效");
  const [fresh, post] = await Promise.all([
    page.waitForResponse(
      (r) => new URL(r.url()).pathname === `${api}/${via}` && r.request().method() === "GET",
      { timeout: 12000 },
    ),
    response(page, `${api}/reversals`, "POST", () => press(page, `确认${title}`), live ? 200 : 422),
  ]);
  const body = post.request().postData();
  if (!body) throw Error("缺少冲正命令");
  expect(await post.request().headerValue("x-account-id")).toBeNull();
  expect(read(reversal, body)).toStrictEqual({
    operationId,
    journalId: id,
    expectedVersion: "1",
    proof: alias,
    reason,
  });
  await expect(page.getByRole("status").filter({ hasText: operationId })).toContainText(
    live ? "已核实操作回执" : "证据内容不符，未保存",
  );
  await expect(button(page, "查询原操作")).toHaveCount(0);
  expect(fresh.status()).toBe(200);
  return { operationId, body, fresh, post };
}

async function denied(page: Page, first: Posted, baseline: Journal, alias: string) {
  const { operationId, post, fresh } = await confirm(page, first, alias, "journals");
  const problem = read(issue, await post.text());
  expect(problem.code).toBe("EVIDENCE_MISMATCH");
  if (problem.operationId !== undefined) expect(problem.operationId).toBe(operationId);
  const absent = await original(page, `/operations/${operationId}`);
  expect(absent.status).toBe(404);
  const missing = read(issue, absent.body);
  expect(missing.code).toBe("NOT_FOUND");
  if (missing.operationId !== undefined) expect(missing.operationId).toBe(operationId);
  expect(params(fresh)).toMatchObject({ referenceType: "JOURNAL", reference: first.journal.id });
  const list = read(journals, await fresh.text());
  expect(list.nextCursor).toBe("");
  expect(list.items.filter((row) => row.id.startsWith("J-CASH-"))).toEqual([baseline]);
  await openJournal(page, baseline, first);
  return operationId;
}

async function apply(page: Page, first: Posted) {
  const { operationId, post, fresh, body } = await confirm(page, first, proof, "cash-events");
  const receipt = posting(
    read(movementReceipt, await post.text()),
    operationId,
    first.journal.credit,
    first.journal.id,
  );
  const entries = await cash(page, first, true, receipt, fresh);
  await verifyOriginal(page, operationId, receipt);
  return { receipt, body, entries };
}

async function history(page: Page, receipt: Posted) {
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
    log.items.filter((record) => record.section === "cash" && record.result === "SUCCESS"),
  ).toMatchObject([
    {
      operationId,
      actor: audit.actor,
      kind,
      resourceId: audit.resourceId,
      reason,
      at: audit.effectiveAt,
      oldValue: "POSTED",
      newValue: "REVERSED",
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
  await expect(fact(entry, "业务分区")).toHaveText("cash");
  await expect(fact(entry, "资源编号")).toHaveText(audit.resourceId);
  await expect(fact(entry, "申请编号")).toHaveText(operationId);
  await expect(fact(entry, "原因")).toHaveText(reason);
  return operationId;
}

test("未核销收款与独立冲正", async ({ page }) => {
  if (process.env.LPMM_MATERIALS_PHASE !== "reversal") throw Error("未指定独立冲正验收阶段");
  const fixture = loadFixture();
  if (!("trade" in fixture)) throw Error("缺少本轮客户成交");
  const trade = decodeReceipt(JSON.stringify(fixture.trade), { quantity: 8, price: 2, amount: 2 });
  expect(trade).toMatchObject({
    clientOrderId: "demo-only",
    pair: fixture.pair,
    quantity: fixture.quantity,
    side: "BUY",
    amount: "3503.5",
    price: "70070",
  });
  const pace = pacing(page);
  const writes: string[] = [];
  page.on("request", (request) => {
    if (request.method() === "POST") writes.push(new URL(request.url()).pathname);
  });
  await journey(page, fixture, "operator", async (count) => {
    const { hold, pending } = await checkpoint("核实原客户单占用与未分配账户", async () => {
      await scope(page);
      const hold = await held(page, fixture.party, trade);
      const pending = await balances(page, false);
      expect(count("/movements")).toBe(0);
      return { hold, pending };
    });
    const { first, baseline } = await checkpoint("网页登记收款且不核销", async () => {
      await pace();
      const first = await register(page, pending);
      expect(count("/movements/preview")).toBe(1);
      expect(count("/movements")).toBe(1);
      expect(count("/allocations")).toBe(0);
      await pace();
      expect(await held(page, fixture.party, trade, first)).toEqual(hold);
      expect(await balances(page, true)).toBe(pending);
      await cash(page, first, false);
      const baseline = await books(page, first);
      return { first, baseline };
    });
    const absent = await checkpoint("无独立更正拒绝冲正且原号无回执", async () => {
      await pace();
      const id = await denied(page, first, baseline.before, proof);
      expect(count("/reversals")).toBe(1);
      await cash(page, first, false);
      expect(await balances(page, true)).toBe(pending);
      return id;
    });
    await checkpoint("等待独立来源核准原收款更正", async () => {
      await correction();
      await pace();
      await cash(page, first, true);
      const current = await books(page, first);
      expect(current).toEqual(baseline);
      expect(count("/reversals")).toBe(1);
      return current;
    });
    const saved = await checkpoint("错件拒绝后网页追加反向凭证", async () => {
      await pace();
      const wrong = await denied(page, first, baseline.before, "unrelated");
      expect(count("/reversals")).toBe(2);
      await cash(page, first, true);
      await pace();
      const result = await apply(page, first);
      expect(new Set([first.operationId, absent, wrong, result.receipt.operationId]).size).toBe(4);
      expect(count("/reversals")).toBe(3);
      await wrap(page, 390);
      await wrap(page, 1280);
      const final = await books(page, first, result.receipt);
      expect(final.before.entries).toEqual(baseline.before.entries);
      expect(final.before.at).toBe(baseline.before.at);
      return { ...result, final };
    });
    await checkpoint("原号重放且原件与反向分录唯一", async () => {
      await pace();
      const replay = await original(page, "/reversals", saved.body);
      expect(replay.status).toBe(200);
      expect(read(movementReceipt, replay.body)).toEqual(saved.receipt);
      expect(count("/reversals")).toBe(4);
      await verifyOriginal(page, saved.receipt.operationId, saved.receipt);
      await verifyOriginal(page, first.operationId, first);
      await pace();
      expect(await cash(page, first, true, saved.receipt)).toEqual(saved.entries);
      expect(await books(page, first, saved.receipt)).toEqual(saved.final);
      await checkMovement(page, first);
      return history(page, saved.receipt);
    });
    await checkpoint("待分配归零但原交易占用不释放", async () => {
      await pace();
      expect(await balances(page, false)).toBe(pending);
      const current = await held(page, fixture.party, trade, first, saved.receipt);
      expect(current).toEqual(hold);
      expect(count("/allocations")).toBe(0);
      return current;
    });
  });
  expect(writes).toEqual([
    `${api}/session/login`,
    `${api}/movements/preview`,
    `${api}/movements`,
    ...Array(4).fill(`${api}/reversals`),
    `${api}/session/logout`,
  ]);
});

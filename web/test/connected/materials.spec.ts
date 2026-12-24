import { constants } from "node:fs";
import { lstat, open, writeFile } from "node:fs/promises";
import { isAbsolute, join } from "node:path";
import { setTimeout as delay } from "node:timers/promises";
import { expect, type Page, test } from "@playwright/test";
import { journal, journals, movementReceipt } from "../../packages/contracts/src/books";
import { request as movement, page as movements } from "../../packages/contracts/src/movements";
import { allocated, capacity, issue } from "../../packages/contracts/src/operations";
import { accounts } from "../../packages/contracts/src/registry";
import { decodeReceipt } from "../../packages/contracts/src/trading";
import { button, journey, origins, press, response, select, text } from "./browser";
import { held, loadFixture } from "./fixture";
import { facts, linked, record, submit, terms, verifyOriginal } from "./operations";
import type { Receipt } from "./platform";

const api = "/ops/v1";
type Source = (typeof facts)[number];
type Position = Awaited<ReturnType<typeof terms>>;
type Posting = {
  id: string;
  operation: string;
  debit: string;
  credit: string;
  source: Source;
  path: "/movements" | "/allocations";
  body: string | null;
  receipt: unknown;
};

// The reporter separately checks the complete ordered list. Require each
// checkpoint to return the evidence obtained at its end, even on early exit.
function checkpoint<T>(title: string, check: () => Promise<T>) {
  return test.step(title, async () => {
    const result = await check();
    if (result === undefined) throw Error("业务步骤缺少完成证据");
    return result;
  });
}

// Only the Playwright worker sees this directory. No business data crosses
// the barrier while the launcher checks the committed receipt in PostgreSQL.
async function verifySettlement(stage: "collected" | "settled") {
  const base = process.env.LPMM_AFTER_SYNC;
  if (!base || !isAbsolute(base)) throw Error("缺少本轮核销同步目录");
  const dir = stage === "collected" ? base : join(base, "settled");
  const root = await lstat(dir);
  if (!root.isDirectory() || root.uid !== process.getuid?.() || (root.mode & 0o077) !== 0)
    throw Error("核销同步目录隔离异常");
  const done = join(dir, "done");
  async function verified() {
    const file = await open(
      done,
      constants.O_RDONLY | constants.O_NOFOLLOW | constants.O_NONBLOCK,
    ).catch((error: NodeJS.ErrnoException) => {
      if (error.code !== "ENOENT") throw Error("无法核实核销信号");
    });
    if (!file) return false;
    try {
      const state = await file.stat();
      if (
        !state.isFile() ||
        state.nlink !== 1 ||
        state.uid !== root.uid ||
        (state.mode & 0o077) !== 0 ||
        state.size !== 9 ||
        (await file.readFile("utf8")) !== "VERIFIED\n"
      )
        throw Error("核销信号无效");
      return true;
    } finally {
      await file.close();
    }
  }
  if (await verified()) throw Error("核验不能早于本次核销");
  await writeFile(join(dir, "ready"), "READY\n", { flag: "wx", mode: 0o600 });
  await expect.poll(verified, { timeout: 25000, intervals: [50, 100, 200] }).toBe(true);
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

function exposure({ row, cap }: Position, state: "RECEIVABLE" | "DELIVERY" | "CLOSED") {
  const closed = state === "CLOSED";
  const received = state !== "RECEIVABLE";
  expect(row).toMatchObject({
    state,
    reserve: held.used,
    incoming: {
      asset: "USDT",
      requested: "3503.5",
      settled: received ? "3503.5" : "0",
      open: received ? "0" : "3503.5",
    },
    outgoing: {
      asset: "BTC",
      requested: "0.05",
      settled: closed ? "0.05" : "0",
      open: closed ? "0" : "0.05",
    },
    nextCursor: "",
  });
  expect(cap).toMatchObject({
    mode: "CREDIT",
    asset: "USD",
    capacity: {
      limit: "200000",
      used: closed ? "0" : held.used,
      daily: held.used,
      available: closed ? "200000" : held.available,
    },
  });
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
  await expect(view.getByText(`${held.shown} USD`, { exact: true })).toBeVisible();
  await expect(
    view.locator(".capacity-values > div").filter({ hasText: "未结占用" }).locator("strong"),
  ).toHaveText(position.row.state === "CLOSED" ? "0" : held.shown);
}

async function ledgers(page: Page, party: string) {
  const reply = await response(page, `${api}/accounts`, "GET", () => press(page, "账本账户"));
  const { items } = accounts(await reply.json());
  await expect(page.getByRole("region", { name: "账本账户", exact: true })).toBeVisible();
  return (currency: string) => {
    function key(sub: "SETTLEMENT" | "UNALLOCATED" | "VENUE") {
      const matched = items.filter(
        (row) =>
          row.status === "ACTIVE" &&
          row.currency === currency &&
          (sub === "VENUE"
            ? row.role === "VENUE" && row.externalId === "alpha-demo"
            : row.role === "CLIENT" && row.owner === party && row.subaccount === sub),
      );
      if (matched.length !== 1 || !matched[0]) throw Error("缺少唯一的开户账本");
      if (sub === "UNALLOCATED") expect(matched[0].balance).toBe("0");
      return matched[0].ledgerKey;
    }
    const client = key("SETTLEMENT"),
      pending = key("UNALLOCATED"),
      venue = key("VENUE");
    expect(new Set([client, pending, venue]).size).toBe(3);
    return { client, pending, venue };
  };
}

async function orderBooks(page: Page, party: string, trade: Receipt) {
  await response(page, `${api}/journals`, "GET", () => press(page, "流水与追踪"));
  await select(page, "追踪方式", "CLIENT_ORDER");
  await text(page, "客户机构", party);
  await text(page, "追踪编号", trade.clientOrderId);
  const reply = await response(page, `${api}/journals`, "GET", () => press(page, "查询首页"));
  expect(Object.fromEntries(new URL(reply.url()).searchParams)).toMatchObject({
    referenceType: "CLIENT_ORDER",
    reference: trade.clientOrderId,
    party,
  });
  const result = journals(await reply.json());
  expect(result.nextCursor).toBe("");
  expect(result.items.filter((row) => row.kind === "CLIENT_TRADE")).toHaveLength(1);
  return result.items;
}

async function openJournal(page: Page, id: string) {
  const table = page.getByRole("region", { name: "记账动作" });
  const article = table.getByRole("article").filter({ has: page.getByText(id, { exact: true }) });
  await expect(article.getByText("已记账", { exact: true })).toBeVisible();
  const detail = await response(page, `${api}/journals/${id}`, "GET", () =>
    article.getByRole("button", { name: /分录/ }).press("Enter"),
  );
  const row = journal(await detail.json());
  expect(row.id).toBe(id);
  const view = article.getByRole("region", { name: "记账明细" });
  await expect(view.getByRole("heading", { name: `原始分录 ${id}`, exact: true })).toBeVisible();
  await expect(view.getByText(/逐币核对.*合计 0/)).toBeVisible();
  return { row, view };
}

async function verifyBooks(
  page: Page,
  party: string,
  trade: Receipt,
  obligation: string,
  postings: Posting[],
) {
  const items = await orderBooks(page, party, trade);
  expect(items).toHaveLength(5);
  expect(new Set(postings.map((row) => row.id)).size).toBe(4);
  expect(new Set(postings.map((row) => row.operation)).size).toBe(4);
  for (const { id, operation, debit, credit, source, path } of postings) {
    const { row } = await openJournal(page, id);
    expect(row).toEqual(items.find((item) => item.id === id));
    const allocation = path === "/allocations";
    expect(row).toMatchObject({
      kind: allocation ? "ALLOCATION" : source.purpose,
      status: "POSTED",
      reversible: false,
    });
    expect(row.links).toEqual(
      expect.arrayContaining([
        { type: "OPERATION", reference: operation, party },
        { type: "ORDER", reference: trade.orderId, party },
        { type: "CLIENT_ORDER", reference: trade.clientOrderId, party },
        { type: "QUOTE", reference: trade.quoteId, party },
      ]),
    );
    if (allocation)
      expect(row.links).toContainEqual({ type: "OBLIGATION", reference: obligation, party });
    const { asset: currency, amount } = source;
    expect(row.entries).toHaveLength(2);
    expect(row.entries).toEqual(
      expect.arrayContaining([
        expect.objectContaining({ ledgerKey: debit, currency, side: "D", amount }),
        expect.objectContaining({ ledgerKey: credit, currency, side: "C", amount: `-${amount}` }),
      ]),
    );
  }
  return items;
}

async function noMovements(page: Page, action: string) {
  const reply = await response(page, `${api}/movements`, "GET", () => press(page, action));
  const list = movements(await reply.json());
  expect(list.items).toHaveLength(0);
  expect(list.nextCursor).toBe("");
  await expect(page.getByText("暂无符合条件的已登记业务。")).toBeVisible();
}

async function noReceipt(page: Page, operation: string) {
  expect(new URL(page.url()).origin).toBe(origins.ops);
  const absent = await page.evaluate(async (id) => {
    const options = { mode: "same-origin", redirect: "error", cache: "no-store" } as const;
    const session = await fetch("/ops/v1/session", options);
    if (!session.ok) return false;
    const { csrf } = await session.json();
    const result = await fetch(`/ops/v1/operations/${id}`, {
      ...options,
      headers: { "X-CSRF-Token": csrf },
    });
    if (result.status !== 404) return false;
    const problem = await result.json();
    return (
      problem.code === "NOT_FOUND" &&
      !!problem.requestId &&
      (!problem.operationId || problem.operationId === id) &&
      Object.keys(problem).every((key) =>
        ["code", "requestId", "currentVersion", "operationId"].includes(key),
      )
    );
  }, operation);
  expect(absent).toBe(true);
}

type Attempt = "missing" | "currency" | "source" | "party" | "amount";
async function denied(
  page: Page,
  kind: Attempt,
  customer: string,
  alternate: string,
  keys: Awaited<ReturnType<typeof ledgers>>,
) {
  // The alternate party also has opened accounts. A currency switch uses its
  // own live ledger and network so this reaches the evidence comparison.
  const party = kind === "party" ? alternate : customer;
  const currency = kind === "currency" ? "BTC" : "USDT";
  const network = currency === "BTC" ? "BITCOIN" : "ETHEREUM";
  const source = kind === "source" ? "other-credit" : "user-credit";
  const amount = kind === "amount" ? "3503.51" : "3503.5";
  const proof = "payment",
    reference = "a".repeat(64);
  await press(page, "新增登记");
  if (kind === "party") {
    await press(page, "按完整机构编号输入");
    await text(page, "客户机构", party);
  } else await select(page, "客户机构", party);
  await select(page, "收款账户", "alpha-demo");
  await select(page, "收款币种", currency);
  await select(page, "收款网络", network);
  await text(page, "收款金额", amount);
  await text(page, "来源编号", source);
  await text(page, "收款流水号", reference);
  await text(page, "收款凭据编号", proof);
  await text(page, "操作原因", "联调核对已发生的收付");
  const missing = kind === "missing";
  const preview = await response(
    page,
    `${api}/movements/preview`,
    "POST",
    () => press(page, "预览登记"),
    missing ? 404 : 422,
  );
  const request = movement(preview.request().postDataJSON());
  expect(request.operationId).toMatch(/^[a-f0-9-]{36}$/);
  expect(request).toMatchObject({
    kind: "RECEIPT",
    party,
    legs: [
      {
        legId: "in",
        externalId: "alpha-demo",
        ledgerKey: keys(currency).venue,
        currency,
        channel: network,
        network,
        source,
        amount,
        proof,
        reference,
      },
    ],
  });
  const problem = issue(await preview.json());
  expect(problem.code).toBe(missing ? "NOT_FOUND" : "EVIDENCE_MISMATCH");
  if (problem.operationId) expect(problem.operationId).toBe(request.operationId);
  await expect(page.getByRole("alert").filter({ hasText: "未发出登记请求" })).toBeVisible();
  await expect(page.locator(".pay-id")).toContainText(request.operationId);
  await expect(button(page, "确认登记")).toHaveCount(0);
  await noReceipt(page, request.operationId);
  await noMovements(page, "取消登记");
  return request.operationId;
}

async function observePosting(page: Page, party: string, item: Posting) {
  const { id, operation, source, debit, credit } = item;
  const { asset: currency, amount, direction, purpose } = source;
  const incoming = direction === "IN";
  const display = incoming ? "3,503.5 USDT" : "0.05 BTC";
  const history = page.getByRole("article").filter({ has: button(page, `查看凭证 ${id}`) });
  await expect(history.getByText("已登记", { exact: true })).toBeVisible();
  await expect(
    history.getByText(`已${incoming ? "收" : "付"}　${incoming ? "" : "-"}${display}`, {
      exact: true,
    }),
  ).toBeVisible();
  await expect(history).toContainText(operation);
  const found = await response(page, `${api}/journals`, "GET", () => press(page, `查看凭证 ${id}`));
  expect(Object.fromEntries(new URL(found.url()).searchParams)).toMatchObject({
    referenceType: "JOURNAL",
    reference: id,
  });
  const list = journals(await found.json());
  const { row, view } = await openJournal(page, id);
  expect(row).toEqual(list.items.find((x) => x.id === id));
  expect(row).toMatchObject({
    id,
    kind: purpose,
    source: "MOVEMENT",
    status: "POSTED",
    reversible: false,
  });
  expect(row.links).toContainEqual({ type: "OPERATION", reference: operation, party });
  expect(row.entries).toHaveLength(2);
  expect(row.entries).toEqual(
    expect.arrayContaining([
      expect.objectContaining({ ledgerKey: debit, currency, side: "D", amount }),
      expect.objectContaining({ ledgerKey: credit, currency, side: "C", amount: `-${amount}` }),
    ]),
  );
  const lines = view.locator("dl.facts > div");
  await expect(lines).toHaveCount(2);
  for (const [key, sign] of [
    [debit, ""],
    [credit, "-"],
  ] as const) {
    const entry = lines.filter({ hasText: key }).locator("dd");
    await expect(entry).toBeVisible();
    expect((await entry.textContent())?.split("·")[0]?.trim()).toBe(sign + display);
  }
  await expect(button(page, "复核原动作冲正")).toHaveCount(0);
  await response(page, `${api}/movements`, "GET", () => press(page, "返回资金业务登记"));
  return row.id;
}

// Synthetic-only regression. None of these requests is eligible for replay
// until its successful receipt has been read back under the same identity.
async function replay(page: Page, postings: Posting[]) {
  expect(new URL(page.url()).origin).toBe(origins.ops);
  for (const { path, operation, body, receipt } of postings) {
    if (!body || JSON.parse(body).operationId !== operation) throw Error("缺少原操作请求");
    const result = await page.evaluate(
      async ({ path, body }) => {
        const options = { mode: "same-origin", cache: "no-store", redirect: "error" } as const;
        const session = await fetch("/ops/v1/session", options);
        if (!session.ok) return null;
        const { csrf } = await session.json();
        const reply = await fetch(`/ops/v1${path}`, {
          ...options,
          method: "POST",
          headers: { "Content-Type": "application/json", "X-CSRF-Token": csrf },
          body,
        });
        return reply.status === 200 ? reply.json() : null;
      },
      { path, body },
    );
    expect(result).toEqual(receipt);
  }
}

test("独立原件与同笔客户成交", async ({ page }) => {
  const phase = process.env.LPMM_MATERIALS_PHASE;
  if (phase !== "before" && phase !== "after") throw Error("未指定独立原件验收阶段");
  const fixture = loadFixture();
  if (!("trade" in fixture)) throw Error("未提供本轮合成成交");
  const trade = decodeReceipt(JSON.stringify(fixture.trade), { quantity: 8, price: 2, amount: 2 });
  const { party, pair, quantity } = fixture;
  expect(trade).toMatchObject({ pair, quantity, side: "BUY", amount: "3503.5", price: "70070" });
  const pace = pacing(page);
  const postings: Posting[] = [];
  await journey(page, fixture, "operator", async (count) => {
    const initial = await checkpoint("穿透本轮成交，核实原始占用与同日累计", async () => {
      const { report, position } = await lookup(page, party, trade);
      exposure(position, "RECEIVABLE");
      expect(report.evidence).toHaveLength(0);
      expect(position.row.allocations).toHaveLength(0);
      await viewCapacity(page, position);
      return position;
    });
    const prior = initial.row;
    const baseline = await checkpoint("核对登记、原始流水和两币待分配账户", async () => {
      await pace();
      const journals = await orderBooks(page, party, trade);
      expect(journals).toHaveLength(1);
      const keys = await ledgers(page, party);
      // OpenClientAccounts binds each subaccount to one cross-currency ledger
      // key. Both (key, currency) rows must exist and independently be zero.
      expect(keys("BTC").pending).toBe(keys("USDT").pending);
      await noMovements(page, "资金业务登记");
      return { journals, keys };
    });
    const rejected = new Set<string>();
    async function refuse(reason: Attempt) {
      await pace();
      const id = await denied(page, reason, party, fixture.internalAccount, baseline.keys);
      expect(rejected.has(id)).toBe(false);
      rejected.add(id);
      return id;
    }
    if (phase === "before") {
      await checkpoint("导入前合法预览缺件，原号无回执", () => refuse("missing"));
    } else {
      await checkpoint("同凭据错币拒绝，原号无回执", () => refuse("currency"));
      await checkpoint("同凭据错来源拒绝，原号无回执", () => refuse("source"));
      await checkpoint("同凭据错客户拒绝，原号无回执", () => refuse("party"));
      await checkpoint("同凭据错金额拒绝，原号无回执", () => refuse("amount"));
    }
    const previews = phase === "before" ? 1 : 4;
    const keys = await checkpoint("拒绝后重查原单、流水与两币待分配", async () => {
      expect(rejected.size).toBe(previews);
      expect(count("/movements/preview")).toBe(previews);
      expect(count("/movements") + count("/cash-events") + count("/allocations")).toBe(0);
      await pace();
      expect(await orderBooks(page, party, trade)).toEqual(baseline.journals);
      const current = await ledgers(page, party);
      for (const asset of ["USDT", "BTC"]) expect(current(asset)).toEqual(baseline.keys(asset));
      const { report, position } = await lookup(page, party, trade);
      exposure(position, "RECEIVABLE");
      expect(report.evidence).toHaveLength(0);
      expect(position.row).toEqual({ ...prior, asOf: position.row.asOf });
      expect(position.cap).toEqual({ ...initial.cap, asOf: position.cap.asOf });
      return current;
    });
    if (phase === "before") return;
    await checkpoint("按本轮客户开户及外部账户核对收款和交付分录", async () => {
      await noMovements(page, "资金业务登记");
      for (const source of facts) {
        await pace();
        const { pending, venue } = keys(source.asset);
        const result = await record(page, party, source, pending);
        const receipt = movementReceipt(result.receipt);
        expect(rejected.has(receipt.operationId)).toBe(false);
        const [debit, credit] = source.direction === "IN" ? [venue, pending] : [pending, venue];
        expect(receipt.journal).toMatchObject({ debit, credit, operationId: receipt.operationId });
        await verifyOriginal(page, receipt.operationId, receipt);
        postings.push({
          id: result.id,
          operation: receipt.operationId,
          debit,
          credit,
          source,
          path: "/movements",
          body: result.body,
          receipt,
        });
      }
      expect(count("/cash-events")).toBe(0);
      expect(count("/movements/preview")).toBe(previews + 2);
      expect(count("/movements")).toBe(2);
      expect(postings).toHaveLength(2);
      return postings.length;
    });
    const closed = await checkpoint(
      "仅收款不释放，交付核销后原占用归零且当日累计不回退",
      async () => {
        await pace();
        await press(page, "履约核销");
        await text(page, "履约单号", prior.id);
        let position = await terms(page, prior.id, party, () => press(page, "查询履约单号"));
        exposure(position, "RECEIVABLE");
        expect(position.row.usageId).toBe(prior.usageId);
        for (const source of facts) {
          await pace();
          const { row } = position;
          const { venue, pending, client } = keys(source.asset);
          const original = postings.find(
            (post) => post.source.id === source.id && post.path === "/movements",
          );
          if (!original) throw Error("缺少收付原始回执");
          expect(row.sources.find((item) => item.id === source.id)).toMatchObject({
            proof: source.id,
            journal: original.id,
            account: venue,
            direction: source.direction,
            asset: source.asset,
            amount: source.amount,
            maximum: source.amount,
          });
          await press(page, new RegExp(source.id));
          await expect(page.getByRole("region", { name: "收付凭证详情" })).toContainText(venue);
          await text(page, `本次核销金额 · ${source.asset}`, source.amount);
          position = await terms(page, prior.id, party, async () => {
            const result = await submit(page, "/allocations", "核销", "原始收付与客户履约逐笔核对");
            const { operationId, current } = allocated(result.receipt);
            expect(result.input).toMatchObject({
              source: source.id,
              journal: original.id,
              obligationId: prior.id,
              expectedVersion: row.version,
              cashVersion: row.cashVersion,
              policyVersion: row.policyVersion,
              amount: source.amount,
            });
            expect(current.allocations).toEqual([
              {
                operationId,
                amount: source.amount,
                source: source.id,
                journal: expect.stringMatching(/^J-[1-9]\d*$/),
              },
            ]);
            const [debit, credit] =
              source.direction === "IN" ? [pending, client] : [client, pending];
            const assigned = current.allocations[0];
            if (!assigned) throw Error("缺少本次核销凭证");
            postings.push({
              id: assigned.journal,
              operation: operationId,
              debit,
              credit,
              source,
              path: "/allocations",
              body: result.body,
              receipt: result.receipt,
            });
          });
          exposure(position, source.direction === "IN" ? "DELIVERY" : "CLOSED");
          expect(position.row.usageId).toBe(prior.usageId);
          // The POST contains this allocation only. Compare its business
          // values with the independent history read, without trusting replay.
          const saved = allocated(postings.at(-1)?.receipt).current;
          const {
            id,
            usageId,
            state,
            version,
            policyVersion,
            cashVersion,
            reserve,
            incoming,
            outgoing,
            dueAt,
          } = position.row;
          expect(saved).toMatchObject({
            allocationOnly: true,
            id,
            party,
            usageId,
            state,
            version,
            policyVersion,
            cashVersion,
            reserve,
            incoming,
            outgoing,
            dueAt,
          });
          expect(position.row.allocations).toHaveLength(row.allocations.length + 1);
          expect(position.row.allocations).toContainEqual(saved.allocations[0]);
          if (source.direction === "IN") {
            expect(count("/allocations")).toBe(1);
            await verifySettlement("collected");
          }
        }
        expect(count("/allocations")).toBe(2);
        await expect(button(page, "复核核销")).toHaveCount(0);
        await viewCapacity(page, position);
        return position;
      },
    );
    const booked = await checkpoint("以客户原单核对五笔关联流水和四个稳定操作号", async () => {
      await pace();
      return verifyBooks(page, party, trade, prior.id, postings);
    });
    await checkpoint("已查实成功后逐笔原样回放，流水与履约、资金和策略版本均不变", async () => {
      await pace();
      await verifySettlement("settled");
      await replay(page, postings);
      expect(count("/movements/preview")).toBe(previews + 2);
      expect(count("/movements")).toBe(4);
      expect(count("/allocations")).toBe(4);
      const latest = await response(page, `${api}/journals`, "GET", () => press(page, "查询首页"));
      const fresh = journals(await latest.json());
      expect(fresh.nextCursor).toBe("");
      expect(fresh.items).toEqual(booked);
      const { position } = await lookup(page, party, trade);
      expect(position.row).toEqual({ ...closed.row, asOf: position.row.asOf });
      expect(position.cap).toEqual({ ...closed.cap, asOf: position.cap.asOf });
      return position;
    });
  });

  if (phase === "before") return;
  const observer = await page.context().newPage();
  const observerPace = pacing(observer);
  await journey(observer, fixture, "ops-reader", async (count) => {
    const originals = await checkpoint("内部只读重查同笔履约和两张收付凭证", async () => {
      const { report, position } = await lookup(observer, party, trade);
      exposure(position, "CLOSED");
      expect(report.evidence).toHaveLength(2);
      const receipts = postings.filter((post) => post.path === "/movements");
      expect(receipts.map((post) => post.source.id)).toEqual(["payment", "delivery"]);
      const reply = await response(observer, `${api}/movements`, "GET", () =>
        press(observer, "资金业务登记"),
      );
      const list = movements(await reply.json());
      expect(list.nextCursor).toBe("");
      expect(list.items).toHaveLength(2);
      for (const item of receipts) {
        expect(report.evidence).toContainEqual({
          id: item.id,
          source: position.row.id,
          asset: item.source.asset,
          amount: item.source.amount,
        });
        expect(list.items.find((row) => row.journalId === item.id)).toMatchObject({
          operationId: item.operation,
          kind: item.source.purpose,
          party,
          status: "POSTED",
          legs: [
            {
              currency: item.source.asset,
              amount:
                item.source.direction === "IN" ? item.source.amount : "-" + item.source.amount,
            },
          ],
        });
        await expect(button(observer, `查看凭证 ${item.id}`)).toBeVisible();
      }
      await expect(button(observer, "新增登记")).toHaveCount(0);
      return receipts;
    });
    const [inbound, outbound] = originals;
    if (!inbound || !outbound || inbound.id === outbound.id) throw Error("两张登记凭证未分开");
    await observerPace();
    const received = await checkpoint("内部只读打开收款原始分录", () =>
      observePosting(observer, party, inbound),
    );
    await observerPace();
    const delivered = await checkpoint("内部只读打开交付原始分录", () =>
      observePosting(observer, party, outbound),
    );
    expect([received, delivered]).toEqual([inbound.id, outbound.id]);
    expect(
      count("/movements") +
        count("/movements/preview") +
        count("/allocations") +
        count("/reversals"),
    ).toBe(0);
  });
});

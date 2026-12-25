import { createHash, randomUUID } from "node:crypto";
import { readFile } from "node:fs/promises";
import { expect, type Page, test } from "@playwright/test";
import { pendingPage } from "../../packages/contracts/src/movements";
import type * as api from "../../packages/contracts/src/operations";
import { ruleHistory, rules } from "../../packages/contracts/src/policyboard";
import movementCases from "../fixtures/movements.json" with { type: "json" };
import { button, forbidden, journey, press, response, select, text, wrap } from "./browser";
import type { Fixture } from "./fixture";
import type { Receipt } from "./platform";

type Book = ReturnType<typeof api.obligation>;
type Policy = ReturnType<typeof api.capacity>;
type Credit = ReturnType<typeof api.catalogue>["items"][number];
const base = "/ops/v1";
const money = /^3503\.50*$/,
  zero = /^0(?:\.0+)?$/;
export const facts = [
  { id: "payment", asset: "USDT", amount: "3503.5", direction: "IN", purpose: "RECEIPT" },
  { id: "delivery", asset: "BTC", amount: "0.05", direction: "OUT", purpose: "DELIVERY" },
] as const;
function contains(list: readonly Credit[], party: string) {
  const credit = list.find((row) => row.kind === "CREDIT_LIMIT" && row.partyId === party);
  if (!credit) throw new Error("缺少授权机构授信配置");
  return credit;
}
export async function submit(page: Page, path: string, title: string, reason: string) {
  await text(page, "操作原因", reason);
  await press(page, `复核${title}`);
  const result = await response(page, base + path, "POST", () => press(page, `确认${title}`));
  expect(await result.request().headerValue("x-account-id")).toBeNull();
  const input = result.request().postDataJSON(),
    id = input.operationId;
  const receipt = await result.json();
  expect(id).toMatch(/^[a-z0-9-]{36}$/);
  expect(receipt.operationId).toBe(id);
  expect(receipt.audit.operationId).toBe(id);
  expect(receipt.audit.reason).toBe(reason);
  expect(receipt.status).toBe("APPLIED");
  await expect(page.getByText(/已核实操作回执/)).toBeVisible();
  await verifyOriginal(page, id, receipt);
  return { input, receipt, body: result.request().postData() };
}
export async function verifyOriginal(page: Page, id: string, receipt: unknown) {
  const stored = await page.evaluate(async (id) => {
    const session = await fetch("/ops/v1/session", {
      mode: "same-origin",
      cache: "no-store",
      redirect: "error",
    });
    if (!session.ok) return null;
    const { csrf } = await session.json();
    const result = await fetch(`/ops/v1/operations/${id}`, {
      headers: { "X-CSRF-Token": csrf },
      mode: "same-origin",
      redirect: "error",
      cache: "no-store",
    });
    return result.ok ? result.json() : null;
  }, id);
  expect(stored).toEqual(receipt);
}
async function venueHealth(
  page: Page,
  action: "系统健康" | "重新检测",
  state: "ONLINE" | "DISCONNECTED",
  detail: boolean,
) {
  const reply = await response(page, `${base}/health`, "GET", () => press(page, action));
  const snapshot: ReturnType<typeof api.health> = await reply.json();
  const row = snapshot.items.find((item) => item.id === "binance-trade");
  if (!row) throw Error("缺少模拟交易接口");
  expect(row.state).toBe(state);
  expect(Date.parse(row.lastHealthyAt)).toBeLessThanOrEqual(Date.parse(snapshot.asOf));
  const cards = page.getByRole("region", { name: "系统健康检查" });
  const card = cards.getByRole("article", { name: "币安交易接口" });
  await expect(cards.getByRole("heading", { name: "主数据库" })).toBeVisible();
  await expect(cards.getByRole("article")).toHaveCount(13);
  await expect(page.getByText("查看诊断明细")).toHaveCount(detail ? 12 : 0);
  await expect(button(page, /重启|切主|切换主|测试发单/)).toHaveCount(0);
  if (detail) {
    await card.locator("summary").press("Enter");
    await expect(card.getByText(state, { exact: true })).toBeVisible();
  } else {
    expect(snapshot.items.every((item) => item.diagnostics.length === 0)).toBe(true);
  }
  // The monitor has already advanced. Inspecting diagnostics must retain
  // this snapshot until the next explicit refresh.
  const online = state === "ONLINE";
  await expect(card.getByText(online ? "在线" : "已断开", { exact: true })).toBeVisible();
  await expect(card.getByText(online ? "已响应" : "连接已断开")).toBeVisible();
  await expect(card.getByText("无法提交或查询币安委托")).toBeVisible();
  await expect(card.locator("time")).toBeVisible();
  await expect(card.locator("time")).toHaveAttribute("datetime", row.lastHealthyAt);
  await expect(page.locator(".health-head time")).toBeVisible();
  await expect(page.locator(".health-head time")).toHaveAttribute("datetime", snapshot.asOf);
  return { last: Date.parse(row.lastHealthyAt), at: Date.parse(snapshot.asOf) };
}

const pauseReason = "核验场所暂停的审批快照";
async function scheduleRecord(page: Page) {
  const log = await response(page, base + "/audit-log", "GET", () => press(page, "配置变更记录"));
  const records: ReturnType<typeof api.auditLog> = await log.json();
  const row = records.items.find((item) => item.reason === pauseReason);
  if (!row) throw Error("找不到首笔时段回执");
  expect(row).toMatchObject({
    actor: "finance",
    oldValue: "normal",
    newValue: "pause",
    kind: "RULE_MANAGE",
    result: "SUCCESS",
  });
  await page
    .locator("details.live-record")
    .filter({ hasText: row.operationId })
    .locator("summary")
    .press("Enter");
  const reply = await response(page, base + "/rule-history", "GET", () =>
    press(page, "查看当时参数 · 场所时段"),
  );
  expect(Object.fromEntries(new URL(reply.url()).searchParams)).toEqual({
    operationId: row.operationId,
    resourceId: row.resourceId,
    actor: row.actor,
  });
  const record = ruleHistory(await reply.json());
  expect(record.status).toBe("RECORDED");
  expect(record.audit).toMatchObject({
    operationId: row.operationId,
    resourceId: row.resourceId,
    actor: row.actor,
    reason: pauseReason,
    version: "4",
  });
  const region = page.getByRole("region", { name: "变更时参数" });
  await expect(region.getByText("改前 · normal")).toBeVisible();
  await expect(region.getByText("改后 · pause")).toBeVisible();
  await expect(region.getByText("改后暂停 1")).toBeVisible();
  await expect(region.getByText("3 → 4")).toBeVisible();
  await expect(region.getByRole("button")).toHaveCount(0);
  await wrap(page, 390);
  await wrap(page, 1280);
  return record;
}
async function audit(page: Page, id: string, expected: unknown) {
  await text(page, "操作号", id);
  const result = await response(page, `${base}/audit`, "GET", () => press(page, "查询操作号"));
  expect(await result.json()).toEqual(expected);
  await expect(page.getByText(`操作记录 ${id}`).last()).toBeVisible();
}
async function catalogue(page: Page, name: string, section: string) {
  const reply = await response(page, `${base}/catalogue`, "GET", () => press(page, name));
  expect(new URL(reply.url()).searchParams.get("section")).toBe(section);
  const items: ReturnType<typeof api.catalogue> = await reply.json();
  expect(items.items.every((item) => item.section === section)).toBe(true);
  await expect(page.getByText(/目录版本/)).toBeVisible();
  return items.items;
}
export async function linked(page: Page, id: string) {
  await press(page, "订单穿透");
  await page.getByRole("searchbox", { name: "订单、交易腿、外单、成交或凭证编号" }).fill(id);
  const reply = await response(page, `${base}/traces/${id}`, "GET", () => press(page, "查询链路"));
  const linked: ReturnType<typeof api.trace> = await reply.json();
  expect(linked.orderId).toBe(id);
  expect(linked.amount).toMatch(money);
  await expect(page.getByRole("heading", { name: `客户订单 ${id}` })).toBeVisible();
  return linked;
}
export function terms(
  page: Page,
  obligation: string,
  party: string,
  action: () => Promise<unknown>,
) {
  return Promise.all([
    page.waitForResponse((r) => new URL(r.url()).pathname === `${base}/obligations/${obligation}`, {
      timeout: 12000,
    }),
    page.waitForResponse(
      (r) => new URL(r.url()).pathname === `${base}/counterparties/${party}/capacity`,
      { timeout: 12000 },
    ),
    action(),
  ]).then(async ([terms, policy]) => {
    expect([terms.status(), policy.status()]).toEqual([200, 200]);
    const row: Book = await terms.json(),
      cap: Policy = await policy.json();
    expect([row.party, row.id, cap.party, cap.policyVersion, cap.cashVersion]).toEqual([
      party,
      obligation,
      party,
      row.policyVersion,
      row.cashVersion,
    ]);
    await expect(button(page, "查看机构交易能力")).toBeVisible();
    return { row, cap };
  });
}
function registration(id: (typeof facts)[number], party: string) {
  return {
    eventId: id.id,
    party,
    account: "cash",
    statement: "statement",
    line: id.id,
    proof: `proof-${id.id}`,
    asset: id.asset,
    amount: id.amount,
    direction: id.direction,
    purpose: id.purpose,
    at: "2025-01-01T00:00:00.123Z",
  };
}
async function pendingReceipts(
  page: Page,
  party: string,
  posted: number,
  ids: Map<string, string>,
) {
  const reply = await response(page, base + "/movements/pending", "GET", () =>
    press(page, "待核对"),
  );
  const result = pendingPage(await reply.json());
  const expected = facts.slice(posted);
  expect(result.nextCursor).toBe("");
  expect(result.items).toHaveLength(expected.length);
  const list = page.locator(".pay-pending article");
  await expect(button(page, "新增登记")).toHaveCount(0);
  if (expected.length === 0)
    await expect(page.getByText("暂无符合条件的待核对收付。")).toBeVisible();
  await expect(list).toHaveCount(expected.length);
  for (const source of expected) {
    const item = result.items.find((row) => row.kind === source.purpose);
    if (!item) throw new Error("独立导入的收付缺失");
    if (posted) expect(item.pendingId).toBe(ids.get(source.id));
    else ids.set(source.id, item.pendingId);
    expect(item.party).toBe(party);
    expect(item.legs).toHaveLength(1);
    const incoming = source.direction === "IN";
    expect(item.legs[0]).toMatchObject({
      externalId: "alpha-demo",
      legId: incoming ? "in" : "out",
      currency: source.asset,
      network: incoming ? "ETHEREUM" : "BITCOIN",
      amount: incoming ? source.amount : "-" + source.amount,
    });
    const shown = list.filter({ hasText: item.pendingId });
    await expect(shown).toContainText(source.asset);
    await expect(shown).toContainText(incoming ? "转入" : "转出");
  }
  await response(page, base + "/movements", "GET", () => press(page, "查看已登记"));
}
export async function record(
  page: Page,
  party: string,
  source: (typeof facts)[number],
  counter: string,
) {
  const pay = source.direction === "OUT",
    label = pay ? "付款" : "收款";
  await press(page, "新增登记");
  if (pay) {
    await select(page, "登记类型", "DELIVERY");
    await press(page, "生成");
  }
  await select(page, "客户机构", party);
  await select(page, label + "账户", "alpha-demo");
  await select(page, label + "币种", source.asset);
  await select(page, label + "网络", pay ? "BITCOIN" : "ETHEREUM");
  const amount = pay ? "-" + source.amount : source.amount;
  await text(page, label + "金额", amount);
  if (pay) await select(page, "收款方", "wallet");
  else await text(page, "来源编号", "user-credit");
  await text(page, label + "流水号", (pay ? "b" : "a").repeat(64));
  await text(page, label + "凭据编号", source.id);
  await text(page, "操作原因", "联调核对已发生的收付");
  const pre = await response(page, base + "/movements/preview", "POST", () =>
    press(page, "预览登记"),
  );
  const quote = await pre.json();
  expect(quote.canSubmit).toBe(true);
  expect(quote.netBefore).toBe(amount);
  expect(quote.netAfter).toBe("0");
  expect(quote.entries).toHaveLength(2);
  expect(quote.snapshot).toMatch(/^[a-f0-9]{64}$/);
  if (quote.warnings.length) await page.getByLabel("已核对全部警告").press("Space");
  const result = await response(page, base + "/movements", "POST", () => press(page, "确认登记"));
  expect(result.request().postDataJSON()).toEqual({
    ...pre.request().postDataJSON(),
    snapshot: quote.snapshot,
  });
  const receipt = await result.json();
  const { journal, operationId, current } = receipt;
  expect(operationId).toBe(quote.operationId);
  expect(current).toMatchObject({ kind: source.purpose, status: "POSTED", journalId: journal.id });
  expect(journal).toMatchObject({
    source: source.id,
    proof: source.id,
    amount: source.amount,
    asset: source.asset,
  });
  const key = quote.legs[0].ledgerKey;
  expect([journal.debit, journal.credit]).toEqual(pay ? [counter, key] : [key, counter]);
  await expect(page.getByText(new RegExp("凭证.*" + journal.id)).first()).toBeVisible();
  return {
    id: journal.id as string,
    receipt: receipt as unknown,
    body: result.request().postData(),
  };
}
async function books(page: Page, admin: boolean) {
  const journals = await response(page, base + "/journals", "GET", () => press(page, "流水与追踪"));
  const { items } = await journals.json();
  const cash = items.find(({ id }: { id: string }) => id.startsWith("J-CASH-"));
  expect(cash).toBeTruthy();
  const proof = await response(page, base + "/journals/" + cash.id, "GET", () =>
    press(page, new RegExp(cash.id + "\\b")),
  );
  const journal = await proof.json();
  expect(journal.id).toBe(cash.id);
  expect(journal.entries.length).toBeGreaterThanOrEqual(2);
  await expect(page.getByText(/逐币核对.*合计 0/)).toBeVisible();
  if (!admin) await expect(button(page, "复核原动作冲正")).toHaveCount(0);
  if (admin) {
    const original = items.find(({ reversible }: { reversible: boolean }) => reversible);
    expect(original).toBeTruthy();
    if (original.id !== cash.id)
      await response(page, base + "/journals/" + original.id, "GET", () =>
        press(page, new RegExp(original.id + "\\b")),
      );
    await text(page, "更正凭据编号", "confirm-correction");
    const { receipt } = await submit(page, "/reversals", "原动作冲正", "已再次核对独立更正凭据");
    expect(receipt.current.reverses).toBe(original.id);
    expect(receipt.current.status).toBe("REVERSED");
  }
  const balance = await response(page, base + "/balances", "GET", () =>
    press(page, "余额与待结算"),
  );
  const list = await balance.json();
  expect(list.items.length).toBeGreaterThan(0);
  if (admin) {
    await press(page, "导出 CSV");
    const [download, result] = await Promise.all([
      page.waitForEvent("download", { timeout: 10000 }),
      response(page, base + "/balances/export", "POST", () => press(page, "确认导出")),
    ]);
    const { receipt, download: file } = await result.json();
    const bytes = await readFile(await download.path());
    expect(download.suggestedFilename()).toBe(file.filename);
    expect(createHash("sha256").update(bytes).digest("hex")).toBe(file.sha256);
    expect(bytes.toString("base64")).toBe(file.data);
    expect(receipt.audit.newValue).toBe(file.sha256);
    expect(file.rows).toBeGreaterThanOrEqual(list.items.length);
    expect(result.request().postDataJSON().snapshot).toBe(list.snapshot);
    await expect(page.getByText(/发起下载/)).toBeVisible();
    await download.delete();
  } else {
    await expect(button(page, "导出 CSV")).toHaveCount(0);
  }
  await response(page, base + "/reconciliations", "GET", () => press(page, "分层对账"));
  const batch = await response(page, base + "/reconciliations/B-1/board", "GET", () =>
    press(page, /B-1\b/),
  );
  expect((await batch.json()).batch).toBe("B-1");
  await response(page, base + "/reconciliations/B-1/board", "GET", () => press(page, "异常清单"));
  await expect(button(page, "异常清单")).toHaveAttribute("aria-pressed", "true");
  if (!admin) await expect(button(page, /复核银行观测|补充核实记录/)).toHaveCount(0);
  await wrap(page, 390);
}

export async function operator(page: Page, fixture: Fixture, trade: Receipt) {
  const party = fixture.party,
    operation = new Map<string, string>();
  await journey(page, fixture, "operator", async (count) => {
    await test.step("六模块目录、机构授信变更与操作审计", async () => {
      await expect(page.getByText(/目录版本/)).toBeVisible();
      await catalogue(page, "各项配置", "settings");
      await catalogue(page, "价格梯", "prices");
      await catalogue(page, "敞口", "risk");
      await catalogue(page, "币对管理", "pairs");
      await catalogue(page, "持仓管理", "positions");
      const credit = contains(await catalogue(page, "对手方管理", "parties"), party);
      expect(credit.value).toMatch(/^200000(?:\.0+)?$/);
      await press(page, /client.*授信额度/);
      await text(page, "新的授信额度", "199999");
      const { input, receipt } = await submit(
        page,
        "/configuration/changes",
        "变更",
        "联调核对授信版本",
      );
      expect(input.resourceId).toBe(credit.resourceId);
      expect(input.expectedVersion).toBe(credit.version);
      expect(receipt.audit.oldValue).toMatch(/^200000(?:\.0+)?$/);
      expect(receipt.audit.newValue).toMatch(/^199999(?:\.0+)?$/);
      await audit(page, receipt.operationId, receipt.audit);
    });
    await test.step("在用币对、场所、持仓带变更与同版体检", async () => {
      const inspection = async (version: string) => {
        const result = await response(page, base + "/checkup", "GET", () =>
          press(page, "体检结果"),
        );
        const report = await result.json();
        expect(report.settingsRevision).toBe(version);
        expect(report.guides).toHaveLength(5);
        await expect(
          page.getByText(report.complete ? "红项清零" : "当前配置未完成", { exact: true }),
        ).toBeVisible();
        await expect(button(page, "重新体检")).toBeEnabled();
        return report;
      };
      const before = await inspection("2");
      const pairs = await response(page, base + "/active-pairs", "GET", () =>
        press(page, "在用币对"),
      );
      expect((await pairs.json()).items).toHaveLength(2);
      const venues = await response(page, base + "/venue-status", "GET", () =>
        press(page, "场所状态"),
      );
      expect((await venues.json()).items[0].venue).toBe("alpha");
      await response(page, base + "/rules", "GET", () => press(page, "开关和参数"));
      await select(page, "配置类别", "risk");
      await press(page, /空头持仓带/);
      await select(page, "新值", "0.1");
      const { input, receipt } = await submit(page, "/rules", "参数变更", "联调核对持仓带上下界");
      expect(input.oldValue).toBe("0");
      expect(receipt.audit).toMatchObject({
        currency: "BTC",
        kind: "RULE_MANAGE",
        newValue: "0.1",
        version: "3",
      });
      expect(count("/rules")).toBe(1);
      const after = await inspection("3");
      expect(after.revision).not.toBe(before.revision);
      await response(page, base + "/checkup", "GET", () => press(page, "重新体检"));
      await expect(button(page, "重新体检")).toBeEnabled();
      await wrap(page, 390);
      await wrap(page, 1280);
    });
    await test.step("停用再恢复同一时段，审计能核实第一次暂停的完整边界", async () => {
      await response(page, base + "/rules", "GET", () => press(page, "开关和参数"));
      const change = async (before: string, value: string, version: string, reason: string) => {
        const detail = await response(page, base + "/rules", "GET", () =>
          press(page, /场所开放与暂停时段/),
        );
        const row = rules(await detail.json()).items[0];
        if (!row?.detail) throw Error("场所时段未提供已批准的值");
        expect(row.value).toBe(before);
        expect(row.version).toBe(version);
        await select(page, "新值", value);
        const { input, receipt } = await submit(page, "/rules", "参数变更", reason);
        expect(input).toMatchObject({
          oldValue: before,
          value,
          detailFingerprint: row.detail.fingerprint,
          expectedVersion: version,
          resourceId: row.resourceId,
        });
        expect(receipt).not.toHaveProperty("_ruleHistory");
        expect(receipt).not.toHaveProperty("_ruleDigest");
        return {
          operationId: input.operationId,
          current: row.detail.current,
          selected: row.detail.options.find((entry) => entry.value === value),
          detailFingerprint: row.detail.fingerprint,
        };
      };
      const original = await change("normal", "pause", "3", pauseReason);
      await response(page, base + "/rules", "GET", () => press(page, /清除限定编号/));
      await change("pause", "normal", "4", "核实历史不随当前时段改变");
      expect(count("/rules")).toBe(3);
      const first = await scheduleRecord(page);
      const { operationId, ...frozen } = original;
      expect(first.audit.operationId).toBe(operationId);
      expect(first.detail).toMatchObject(frozen);
    });
    await test.step("开通预绑定职员，查审计及脱敏健康状态", async () => {
      const staff = await response(page, `${base}/staff`, "GET", () =>
        press(page, "内部用户和角色"),
      );
      const list: ReturnType<typeof api.staff> = await staff.json();
      expect(list.items.some((p) => p.principal === "assistant1" && !p.enabled && p.editable)).toBe(
        true,
      );
      await press(page, /assistant1/);
      await select(page, "使用状态", "enabled");
      await submit(page, "/staff", "人员变更", "开通核对");
      await expect(page.getByLabel("使用状态")).toHaveValue("enabled");
      await press(page, "查该人员的变更记录");
      await expect(page.getByText("STAFF_ADMIN", { exact: true })).toBeVisible();
      await press(page, "配置变更记录");
      await expect(page.getByText("CREDIT_LIMIT", { exact: true })).toBeVisible();
      let reads = 0;
      page.on("request", (req) => {
        if (new URL(req.url()).pathname === `${base}/health` && req.method() === "GET") reads++;
      });
      const online = await venueHealth(page, "系统健康", "ONLINE", true);
      expect(reads).toBe(1);
      const down = await venueHealth(page, "重新检测", "DISCONNECTED", true);
      expect(reads).toBe(2);
      expect(down.at).toBeGreaterThan(online.at);
      expect(down.last).toBe(online.last);
      const recovered = await venueHealth(page, "重新检测", "ONLINE", true);
      expect(reads).toBe(3);
      expect(recovered.at).toBeGreaterThan(down.at);
      expect(recovered.last).toBeGreaterThan(online.last);
    });
    await test.step("仅开通预绑定客户用户，无凭据交换", async () => {
      const list = await response(page, `${base}/customer-users`, "GET", () =>
        press(page, "客户用户"),
      );
      const users: ReturnType<typeof api.users> = await list.json();
      const candidate = users.items.find((item) => item.principal === "candidate");
      expect(candidate?.enabled).toBe(false);
      await press(page, /candidate/);
      await select(page, "使用状态", "enabled");
      const { input, receipt } = await submit(
        page,
        "/customer-users",
        "用户变更",
        "联调开通预绑定测试用户",
      );
      expect(input).toEqual({
        principal: "candidate",
        party,
        expectedVersion: candidate?.version,
        role: candidate?.role,
        enabled: true,
        unlock: false,
        operationId: receipt.operationId,
        reason: "联调开通预绑定测试用户",
      });
      await press(page, /candidate/);
      await expect(page.getByRole("combobox", { name: "使用状态" })).toHaveValue("enabled");
      await audit(page, receipt.operationId, receipt.audit);
    });
    await test.step("银行原号经授权查看并主动清除", async () => {
      await press(page, "外部账户");
      await expect(page.getByText("•••• 5001")).toBeVisible();
      await text(page, "核验依据编号", "proof-bank");
      await text(page, "操作原因", "回环核对尾号");
      await press(page, "复核查看完整银行账号");
      const reply = await response(page, base + "/bank-reveals", "POST", () =>
        press(page, "确认查看完整银行账号"),
      );
      expect((await reply.headerValue("cache-control"))?.includes("no-store")).toBe(true);
      await expect(button(page, "隐藏并返回")).toBeVisible();
      const full = await page
        .locator(".bank-disclosure strong")
        .evaluate((n) => n.textContent?.length === 12 && n.textContent.endsWith("5001"));
      expect(full).toBe(true);
      await press(page, "隐藏并返回");
      await expect(page.locator(".bank-disclosure")).toHaveCount(0);
      await expect(page.getByText("•••• 5001")).toBeVisible();
    });
    await test.step("按维度预览并新增费用户", async () => {
      await press(page, "账本账户");
      await press(page, "新增账本账户");
      await select(page, "账户类别", "FEE");
      await text(page, "子账户", "maker");
      await select(page, "币种", "USD");
      const preview = await response(page, base + "/accounts/preview", "GET", () =>
        press(page, "预览账户名"),
      );
      const summary = await preview.json();
      await expect(page.getByText(summary.name, { exact: true })).toBeVisible();
      await text(page, "核验依据编号", "proof-ledger");
      await submit(page, "/accounts", "新增账本账户", "联调费用户");
      await expect(page.getByRole("heading", { name: summary.name, exact: true })).toBeVisible();
    });
    await test.step("按所有权登记自有链上收款方", async () => {
      await press(page, "收款白名单");
      await press(page, /payee/);
      await expect(page.getByText("•••• 1234")).toBeVisible();
      await press(page, "新增收款方");
      await select(page, "收款方归属", "OWN");
      await text(page, "收款方编号", "sample-self");
      await select(page, "收款币种", "BTC");
      await select(page, "链或银行通道", "BITCOIN");
      const address = "bc1qw508d6qejxtdg4y5r3zarvary0c5xw7kv8f3t4";
      await text(page, "链上地址", address);
      await text(page, "核验依据编号", "proof-chain");
      await submit(page, "/recipients", "新增收款方", "联调链上地址");
      await expect(page.getByText(address, { exact: true })).toBeVisible();
    });
    let obligation = "";
    await test.step("敞口、订单穿透与待交收原始占用", async () => {
      await catalogue(page, "敞口", "risk");
      const risk = await response(page, `${base}/risk`, "GET", () => press(page, "风险监控"));
      expect(
        (await risk.json()).positions.some((item: { pair: string }) => item.pair === trade.pair),
      ).toBe(true);
      await expect(page.locator("main")).toContainText(trade.pair);
      await catalogue(page, "持仓管理", "positions");
      const report = await linked(page, trade.orderId);
      expect(report.quoteId).toBe(trade.quoteId);
      expect(report.party).toBe(party);
      obligation = report.obligationId;
      expect(obligation).toMatch(/^S-[1-9]\d*$/);
      const { cap, row } = await terms(page, obligation, party, () =>
        press(page, `查看履约 ${obligation}`),
      );
      expect(row.state).toBe("RECEIVABLE");
      expect(row.reserve).toMatch(money);
      expect(cap.capacity.used).toMatch(money);
    });
    await test.step("核对两笔预置凭据后登记，逐笔复核借贷方向", async () => {
      await catalogue(page, "持仓管理", "positions");
      await response(page, base + "/movements", "GET", () => press(page, "资金业务登记"));
      const ids = new Map<string, string>();
      await pendingReceipts(page, party, 0, ids);
      for (const [index, source] of facts.entries()) {
        operation.set(source.id, (await record(page, party, source, "suspense")).id);
        await pendingReceipts(page, party, index + 1, ids);
      }
      expect(new Set(ids.values()).size).toBe(2);
      expect(count("/movements/pending")).toBe(0);
      expect(count("/cash-events")).toBe(0);
      expect(count("/movements/preview")).toBe(2);
      expect(count("/movements")).toBe(2);
    });
    await test.step("核销来款仅减少应收，交付核销后才释放原占用", async () => {
      await catalogue(page, "对手方管理", "parties");
      await press(page, "履约核销");
      await text(page, "履约单号", obligation);
      let current = await terms(page, obligation, party, () => press(page, "查询履约单号"));
      for (const source of facts) {
        const prior = current.row;
        await press(page, new RegExp(source.id));
        await text(page, `本次核销金额 · ${source.asset}`, source.amount);
        current = await terms(page, obligation, party, async () => {
          const { input } = await submit(
            page,
            "/allocations",
            "核销",
            "联调按已登记的履约事实分配",
          );
          expect(input).toMatchObject({
            source: source.id,
            journal: operation.get(source.id),
            obligationId: obligation,
            expectedVersion: prior.version,
            policyVersion: prior.policyVersion,
            cashVersion: prior.cashVersion,
            amount: source.amount,
          });
        });
        const { cap, row } = current;
        expect(row.incoming.open).toMatch(zero);
        if (source.id === "payment") {
          expect(row.state).toBe("DELIVERY");
          expect(row.outgoing.open).toMatch(/^0\.050*$/);
          expect(cap.capacity.used).toMatch(money);
        } else {
          expect(row.state).toBe("CLOSED");
          expect(row.outgoing.open).toMatch(zero);
          expect(cap.capacity.used).toMatch(zero);
        }
      }
      expect(count("/allocations")).toBe(2);
      await expect(button(page, "复核核销")).toHaveCount(0);
      await wrap(page, 390);
    });
    await test.step("逐币核对分录、校验 CSV 文件与分层批次", async () => {
      await books(page, true);
      expect(count("/balances/export")).toBe(1);
    });
  });
}

export async function observer(page: Page, fixture: Fixture, trade: Receipt) {
  await journey(page, fixture, "ops-reader", async () => {
    let credit: Credit | undefined;
    await test.step("内部只读查看结清、凭证和独立对账入口", async () => {
      await expect(page.getByText(/目录版本/)).toBeVisible();
      await expect(button(page, "客户用户")).toHaveCount(0);
      await catalogue(page, "持仓管理", "positions");
      const linkedTrade = await linked(page, trade.orderId);
      expect(linkedTrade.entries.length).toBeGreaterThan(0);
      expect(linkedTrade.evidence.length).toBeGreaterThanOrEqual(2);
      const id = linkedTrade.obligationId;
      const { cap, row } = await terms(page, id, fixture.party, () =>
        press(page, `查看履约 ${id}`),
      );
      expect(row.state).toBe("CLOSED");
      expect(cap.capacity.used).toMatch(zero);
      await expect(button(page, "复核核销")).toHaveCount(0);
      await catalogue(page, "持仓管理", "positions");
      await response(page, `${base}/cash-events`, "GET", () => press(page, "资金登记与冲正"));
      await expect(button(page, /payment/)).toBeVisible();
      await expect(button(page, /复核冲正|复核登记/)).toHaveCount(0);
      await response(page, `${base}/reconciliations`, "GET", () => press(page, "对账差异"));
      await expect(button(page, /B-1\b/)).toBeVisible();
      await books(page, false);
      await press(page, "外单核查");
      await expect(page.getByRole("textbox", { name: "外单号" })).toBeVisible();
      await expect(button(page, "复核凭据核查")).toHaveCount(0);
      credit = contains(await catalogue(page, "对手方管理", "parties"), fixture.party);
      expect(credit.value).toMatch(/^199999(?:\.0+)?$/);
      await expect(button(page, "复核变更")).toHaveCount(0);
    });
    await test.step("独立只读人员核同一经办人的历史快照", async () => {
      await scheduleRecord(page);
    });
    await test.step("内部只读无法管理职员或查看详细诊断", async () => {
      await venueHealth(page, "系统健康", "ONLINE", false);
      await press(page, "内部用户和角色");
      await press(page, /assistant1/);
      await expect(page.getByText(/仅可查看此人员/)).toBeVisible();
      await forbidden(page, "ops", "/staff", {
        operationId: randomUUID(),
        principal: "assistant1",
        role: "operator",
        expectedVersion: "2",
        enabled: true,
        unlock: false,
        reason: "非法改岗",
      });
    });
    await test.step("只读查看脱敏外部账户", async () => {
      await press(page, "外部账户");
      await expect(page.getByText("•••• 5001")).toBeVisible();
      await expect(button(page, /查看完整银行账号/)).toHaveCount(0);
    });
    await test.step("内部只读直接提交财务和配置操作被拒，授信版本未变", async () => {
      if (!credit) throw new Error("缺少只读授信快照");
      const reason = "联调核对只读权限";
      await forbidden(page, "ops", "/configuration/changes", {
        operationId: randomUUID(),
        resourceId: credit.resourceId,
        expectedVersion: credit.version,
        value: "199998",
        reason,
      });
      await forbidden(page, "ops", "/movements/preview", movementCases.exchange);
      await forbidden(page, "ops", "/movements", {
        ...movementCases.receipt,
        snapshot: movementCases.receiptPreview.snapshot,
      });
      await forbidden(page, "ops", "/cash-events", {
        ...registration(facts[0], fixture.party),
        operationId: randomUUID(),
        reason,
      });
      await forbidden(page, "ops", `/customer-users?party=${fixture.party}`, null);
      await catalogue(page, "各项配置", "settings");
      const fresh = contains(await catalogue(page, "对手方管理", "parties"), fixture.party);
      expect([fresh.version, fresh.value]).toEqual([credit.version, credit.value]);
    });
  });
}

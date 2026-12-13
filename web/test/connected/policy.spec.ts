import { createHash } from "node:crypto";
import { constants } from "node:fs";
import { lstat, open, writeFile } from "node:fs/promises";
import { isAbsolute, join } from "node:path";
import { expect, type Locator, type Page, type Response, test } from "@playwright/test";
import { auditLog, catalogue, changed, issue } from "../../packages/contracts/src/operations";
import { change, ruleHistory, rules } from "../../packages/contracts/src/policyboard";
import { button, journey, origins, press, response, select, text } from "./browser";
import { loadFixture } from "./fixture";
import { verifyOriginal } from "./operations";

const api = "/ops/v1";
const route = `${api}/rules`;
const pair = "BTC/USDT";
const target = { party: "client", subject: "client", pair };
const custom = {
  value: "",
  tiers: ["0.05", "0.1", "0.2"].map((through) => ({ through, extraBps: "0" })),
};
const first = { value: "small", tiers: [{ through: "0.02", extraBps: "1" }] };
const next = { value: "small", tiers: [{ through: "0.03", extraBps: "17" }] };
const oldReason = "首次复核报价模板数量档和附加点差";
const reason = "复核替换后的报价数量档和附加点差";
const hash = (value: string) => createHash("sha256").update(value).digest("hex");
const resourceId = `QUOTE_TEMPLATE-${hash(`issuer|QUOTE_TEMPLATE|client|client|${pair}`).slice(0, 24)}`;
type Review = { operationId: string; detailFingerprint: string; reason: string };

function checkpoint<T>(title: string, check: () => Promise<T>) {
  return test.step(title, async () => {
    const evidence = await check();
    if (evidence === undefined) throw Error("审批步骤缺少完成证据");
    return evidence;
  });
}

// Node alone sees the private rendezvous. Never transmit an approval, a
// credential or a URL through this channel. The actual choice arrives by GET.
async function replaceApproval() {
  const dir = process.env.LPMM_POLICY_SYNC;
  if (!dir || !isAbsolute(dir)) throw Error("缺少本轮审批同步目录");
  const root = await lstat(dir);
  if (!root.isDirectory() || root.uid !== process.getuid?.() || (root.mode & 0o077) !== 0)
    throw Error("审批同步目录隔离异常");
  const done = join(dir, "done");
  async function acknowledged() {
    const file = await open(
      done,
      constants.O_RDONLY | constants.O_NOFOLLOW | constants.O_NONBLOCK,
    ).catch((error: NodeJS.ErrnoException) => {
      if (error.code !== "ENOENT") throw Error("无法核实本轮审批信号");
    });
    if (!file) return false;
    try {
      const state = await file.stat();
      if (!state.isFile() || state.nlink !== 1 || state.uid !== root.uid || state.size > 9)
        throw Error("审批完成信号无效");
      const flag = await file.readFile("utf8");
      if (flag !== "REPLACED\n") throw Error("审批完成信号不完整");
      return true;
    } finally {
      await file.close();
    }
  }
  if (await acknowledged()) throw Error("审批不得早于首次复核");
  await writeFile(join(dir, "ready"), "READY\n", { flag: "wx", mode: 0o600 });
  await expect.poll(acknowledged, { timeout: 25000, intervals: [50, 100, 200] }).toBe(true);
  return true;
}

async function authorization(page: Page) {
  expect(new URL(page.url()).origin).toBe(origins.ops);
  const scoped = await page.evaluate(async (resource) => {
    const session = await fetch("/ops/v1/session", {
      mode: "same-origin",
      cache: "no-store",
      redirect: "error",
    });
    if (!session.ok) return false;
    const { organization, principal, role, tradingLead, grants } = await session.json();
    const expected = [
      "OPS_CONTEXT",
      "CONFIG_READ",
      "AUDIT_READ",
      "OPS_ALL_PARTIES",
      "OPS_ALL_ACCOUNTS",
      "RULE_MANAGE",
      resource,
      "RESUME_SENDING",
    ];
    return (
      organization === "issuer" &&
      principal === "finance" &&
      role === "operator" &&
      tradingLead === true &&
      Array.isArray(grants) &&
      grants.length === expected.length &&
      expected.every((grant) => grants.includes(grant))
    );
  }, resourceId);
  expect(scoped).toBe(true);
  await expect(page.getByText(/目录版本/)).toBeVisible();
  for (const [label, section] of [
    ["价格梯", "prices"],
    ["对手方管理", "parties"],
  ] as const) {
    const reply = await response(page, `${api}/catalogue`, "GET", () => press(page, label));
    expect(new URL(reply.url()).searchParams.get("section")).toBe(section);
    const directory = catalogue(await reply.json());
    expect(directory.nextCursor).toBe("");
    expect(JSON.stringify(directory)).not.toContain("private");
    for (const row of directory.items.filter((item) =>
      ["QUOTE_TEMPLATE", "RATING"].includes(item.kind),
    ))
      expect(row).toMatchObject({ editable: false, options: [], reason: "READ_ONLY" });
    if (section === "prices") {
      expect(directory.items.find((item) => item.resourceId === resourceId)).toMatchObject({
        kind: "QUOTE_TEMPLATE",
        partyId: "client",
        pair,
        version: "2",
        value: "",
      });
      await press(page, /client.*报价模板/);
      const template = page.getByRole("region", { name: "当前配置" });
      await expect(template).toContainText(resourceId);
      await expect(button(page, "核对报价模板明细")).toBeVisible();
      await expect(button(page, "复核变更")).toHaveCount(0);
    } else {
      // A CREDIT client has no rating. Only a real DEPOSIT item can exercise
      // the rating-specific projection above.
      expect(
        directory.items
          .filter((item) => item.kind === "CREDIT_LIMIT")
          .map((item) => item.partyId)
          .sort(),
      ).toEqual(["client", "internal"]);
    }
    await expect(page.getByRole("main")).not.toContainText("private");
  }
}

function rowButton(page: Page, name: string) {
  return page
    .getByRole("region", { name: "开关和参数明细" })
    .getByRole("button")
    .filter({ has: page.getByText(name, { exact: true }) })
    .filter({ has: page.getByText("客户 client · 主体 client · 品种 BTC/USDT", { exact: true }) });
}

async function scope(page: Page) {
  await authorization(page);
  let reply = await response(page, route, "GET", () => press(page, "开关和参数"));
  const all = [];
  let revision = "";
  for (let n = 0; ; n++) {
    if (n >= 5) throw Error("隔离审批规则集超出预期");
    const data = rules(await reply.json());
    expect(JSON.stringify(data)).not.toContain("private");
    if (revision) expect(data.revision).toBe(revision);
    revision = data.revision;
    all.push(...data.items);
    if (!data.nextCursor) break;
    reply = await response(page, route, "GET", () => press(page, "下一页"));
    expect(new URL(reply.url()).searchParams.get("cursor")).toBe(data.nextCursor);
  }
  expect(all.filter((row) => row.editable).map((row) => row.resourceId)).toEqual([resourceId]);
  const prices = await response(page, route, "GET", () => select(page, "配置类别", "prices"));
  expect(new URL(prices.url()).searchParams.get("section")).toBe("prices");
  const list = rules(await prices.json());
  expect(list.nextCursor).toBe("");
  expect(list.items.filter((row) => row.editable).map((row) => row.resourceId)).toEqual([
    resourceId,
  ]);
  expect(list.items.find((row) => row.resourceId === resourceId)).toMatchObject({
    ...target,
    kind: "QUOTE_TEMPLATE",
    version: "1",
    value: "",
    options: ["small"],
  });
  expect(
    list.items.find((row) => row.kind === "GLOBAL_BPS" && row.party === "client"),
  ).toMatchObject({
    ...target,
    value: "10",
    options: ["10", "20"],
    editable: false,
  });
  await rowButton(page, "基准点差").press("Enter");
  const readonly = page.getByRole("region", { name: "配置核对" });
  await expect(readonly).toContainText("当前参数只可查阅");
  await expect(readonly.getByRole("combobox")).toHaveCount(0);
  await expect(readonly.getByRole("textbox")).toHaveCount(0);
  await expect(button(page, "复核参数变更")).toHaveCount(0);
  return resourceId;
}

// Same-name replacement advances the source from 2 to 3, not the board.
// Only the final accepted edit advances the board (1 → 2) and source (3 → 4).
async function readTemplate(reply: Response, source: 2 | 3 | 4) {
  expect(reply.status()).toBe(200);
  expect(Object.fromEntries(new URL(reply.url()).searchParams)).toEqual({
    ...(source === 2 ? { section: "prices" } : {}),
    id: resourceId,
    limit: "50",
  });
  const result = rules(await reply.json());
  expect(result.nextCursor).toBe("");
  expect(result.items).toHaveLength(1);
  const candidate = source === 2 ? first : next;
  const current = source === 4 ? next : custom;
  const version = source === 4 ? "2" : "1";
  const fingerprint = hash(
    JSON.stringify(["issuer", resourceId, version, source, [current, candidate]]),
  );
  expect(result.items[0]).toMatchObject({
    ...target,
    resourceId,
    kind: "QUOTE_TEMPLATE",
    section: "prices",
    source: "ops_resources",
    version,
    value: current.value,
    editable: true,
    options: ["small"],
    detail: { fingerprint, current, options: [candidate] },
  });
  expect(JSON.stringify(result)).not.toContain("private");
  return fingerprint;
}

function fact(view: Locator, label: string) {
  return view
    .locator("dl.facts > div")
    .filter({ has: view.page().getByText(label, { exact: true }) })
    .locator("dd");
}
async function tiers(view: Locator, label: string, data: typeof custom) {
  await expect(view.locator("dt").filter({ hasText: `${label}第 ` })).toHaveCount(
    data.tiers.length,
  );
  for (const [index, { through, extraBps }] of data.tiers.entries())
    await expect(fact(view, `${label}第 ${index + 1} 档`)).toHaveText(
      `数量至 ${through} BTC · 附加 ${extraBps} 基点`,
    );
}
async function review(
  page: Page,
  candidate: typeof first,
  detailFingerprint: string,
  note: string,
): Promise<Review> {
  const view = page.getByRole("region", { name: "配置核对" });
  const options = view.getByRole("combobox", { name: "新值" });
  await expect(options).toHaveValue("");
  await expect(options.locator("option")).toHaveText(["选择已批准的值", "small"]);
  await expect(view.getByRole("textbox", { name: "操作原因" })).toHaveValue("");
  await expect(button(page, "复核参数变更")).toBeDisabled();
  await expect(button(page, "确认参数变更")).toHaveCount(0);
  await expect(fact(view, "当前值")).toHaveText("自定义配置");
  await tiers(view, "当前", custom);
  await options.selectOption("small");
  await expect(options).toHaveValue("small");
  await tiers(view, "拟用", candidate);
  await text(page, "操作原因", note);
  await press(page, "复核参数变更");
  await expect(view.getByRole("heading", { name: "请核对参数变更内容" })).toBeVisible();
  await expect(fact(view, "资源编号")).toHaveText(resourceId);
  await expect(fact(view, "原版本")).toHaveText("1");
  await expect(fact(view, "操作原因")).toHaveText(note);
  await expect(fact(view, "拟改为")).toHaveText("small");
  await tiers(view, "当前", custom);
  await tiers(view, "拟用", candidate);
  const operationId = (await fact(view, "申请编号").textContent())?.trim();
  if (!operationId || !/^[a-f0-9-]{36}$/.test(operationId)) throw Error("复核申请编号无效");
  await expect(button(page, "确认参数变更")).toBeEnabled();
  return { operationId, detailFingerprint, reason: note };
}

async function confirm(page: Page, reviewed: Review, status: 200 | 409) {
  // The actual UI remounts this resource after either a definitive rejection
  // or a save. Do not manufacture a refresh or substitute a direct API write.
  const [read, post] = await Promise.all([
    page.waitForResponse(
      (reply) => {
        const url = new URL(reply.url());
        return (
          url.pathname === route &&
          reply.request().method() === "GET" &&
          url.searchParams.get("id") === resourceId
        );
      },
      { timeout: 12000 },
    ),
    response(page, route, "POST", () => press(page, "确认参数变更"), status),
  ]);
  expect(change(post.request().postDataJSON())).toEqual({
    ...reviewed,
    resourceId,
    expectedVersion: "1",
    oldValue: "",
    value: "small",
  });
  await expect(button(page, "确认参数变更")).toHaveCount(0);
  await expect(button(page, "查询原操作")).toHaveCount(0);
  await expect(page.getByRole("status").filter({ hasText: reviewed.operationId })).toBeVisible();
  return { read, post };
}
async function absent(page: Page, id: string) {
  const missing = await page.evaluate(async (id) => {
    const options = { mode: "same-origin", cache: "no-store", redirect: "error" } as const;
    const session = await fetch("/ops/v1/session", options);
    if (!session.ok) return false;
    const { csrf } = await session.json();
    const result = await fetch(`/ops/v1/operations/${id}`, {
      ...options,
      headers: { "X-CSRF-Token": csrf },
    });
    if (result.status !== 404) return false;
    const value = await result.json();
    return (
      value.code === "NOT_FOUND" &&
      !!value.requestId &&
      (!value.operationId || value.operationId === id) &&
      Object.keys(value).every((key) =>
        ["requestId", "code", "operationId", "currentVersion"].includes(key),
      )
    );
  }, id);
  expect(missing).toBe(true);
}
async function history(page: Page, approved: Review, receipt: ReturnType<typeof changed>) {
  const { operationId, detailFingerprint } = approved;
  const records = await response(page, `${api}/audit-log`, "GET", () =>
    press(page, "配置变更记录"),
  );
  expect(new URL(records.url()).searchParams.get("scope")).toBe("configuration");
  const log = auditLog(await records.json());
  expect(log.nextCursor).toBe("");
  expect(log.items.filter((row) => row.resourceId === resourceId)).toMatchObject([
    {
      operationId,
      actor: "finance",
      kind: "RULE_MANAGE",
      result: "SUCCESS",
      section: "prices",
      oldValue: "",
      newValue: "small",
      reason,
      at: receipt.audit.effectiveAt,
    },
  ]);
  await page
    .locator("details.live-record")
    .filter({ hasText: operationId })
    .locator("summary")
    .press("Enter");
  const reply = await response(page, `${api}/rule-history`, "GET", () =>
    press(page, "查看当时参数 · 报价阶梯"),
  );
  expect(Object.fromEntries(new URL(reply.url()).searchParams)).toEqual({
    operationId,
    resourceId,
    actor: "finance",
  });
  const audit = ruleHistory(await reply.json());
  expect(audit).toEqual({
    audit: receipt.audit,
    status: "RECORDED",
    detail: {
      kind: "QUOTE_TEMPLATE",
      resourceId,
      ...target,
      account: "",
      venue: "",
      instrument: "",
      boardBefore: "1",
      boardAfter: "2",
      sourceBefore: "3",
      sourceAfter: "4",
      detailFingerprint,
      current: custom,
      selected: next,
    },
  });
  const view = page.getByRole("region", { name: "变更时参数" });
  await expect(fact(view, "配置版本")).toHaveText("1 → 2");
  await expect(fact(view, "来源版本")).toHaveText("3 → 4");
  await expect(view.locator("code")).toHaveText(detailFingerprint);
  await expect(view.getByText("改前 · 自定义阶梯")).toBeVisible();
  await expect(view.getByText("改后 · small")).toBeVisible();
  await tiers(view, "改前", custom);
  await tiers(view, "改后", next);
  await expect(view.getByRole("button")).toHaveCount(0);
  return audit.status;
}

test("审批同名替换与模板生效", async ({ page }) => {
  const fixture = loadFixture();
  expect(fixture.pair).toBe(pair);
  const writes: string[] = [];
  page.on("request", (request) => {
    if (request.method() === "POST") writes.push(new URL(request.url()).pathname);
  });
  await journey(page, fixture, "operator", async (count) => {
    await checkpoint("核实唯一可写模板和授权范围", () => scope(page));
    const old = await checkpoint("核对自定义三档与首次批准候选", async () => {
      const reply = await response(page, route, "GET", () =>
        rowButton(page, "报价数量档模板").press("Enter"),
      );
      const fingerprint = await readTemplate(reply, 2);
      return review(page, first, fingerprint, oldReason);
    });
    await checkpoint("等待独立签发方替换同名审批", async () => {
      expect(count("/rules")).toBe(0);
      await replaceApproval();
      expect(count("/rules")).toBe(0);
      const view = page.getByRole("region", { name: "配置核对" });
      await expect(fact(view, "申请编号")).toHaveText(old.operationId);
      await tiers(view, "拟用", first);
      return old.operationId;
    });
    const fresh = await checkpoint("旧摘要提交被拒，原号无回执", async () => {
      const { post, read } = await confirm(page, old, 409);
      expect(issue(await post.json())).toMatchObject({
        code: "VERSION_CONFLICT",
        currentVersion: "1",
      });
      await expect(page.getByRole("status").filter({ hasText: old.operationId })).toContainText(
        "版本已变化，未保存",
      );
      await absent(page, old.operationId);
      expect(count("/rules")).toBe(1);
      const fingerprint = await readTemplate(read, 3);
      expect(fingerprint).not.toBe(old.detailFingerprint);
      return fingerprint;
    });
    const approved = await checkpoint("重读新档位并独立确认", async () => {
      const row = rowButton(page, "报价数量档模板");
      await expect(row).toHaveAttribute("aria-expanded", "false");
      await expect(row).toContainText("版本 1");
      await row.press("Enter");
      await expect(page.getByRole("main")).not.toContainText(oldReason);
      await expect(page.getByRole("main")).not.toContainText("数量至 0.02 BTC");
      const updated = await review(page, next, fresh, reason);
      expect(updated.operationId).not.toBe(old.operationId);
      expect(count("/rules")).toBe(1);
      return updated;
    });
    await checkpoint("核实版本二和原号审批快照", async () => {
      const { read, post } = await confirm(page, approved, 200);
      expect(count("/rules")).toBe(2);
      const receipt = changed(await post.json());
      expect(receipt).toMatchObject({
        operationId: approved.operationId,
        status: "APPLIED",
        audit: {
          actor: "finance",
          operationId: approved.operationId,
          resourceId,
          section: "prices",
          kind: "RULE_MANAGE",
          version: "2",
          oldValue: "",
          newValue: "small",
          currency: "",
          reason,
        },
      });
      await expect(
        page.getByRole("status").filter({ hasText: approved.operationId }),
      ).toContainText("已核实操作回执");
      await verifyOriginal(page, approved.operationId, receipt);
      await readTemplate(read, 4);
      const row = rowButton(page, "报价数量档模板");
      await expect(row).toContainText("版本 2");
      await row.press("Enter");
      const view = page.getByRole("region", { name: "配置核对" });
      await expect(fact(view, "原版本")).toHaveText("2");
      await expect(fact(view, "当前值")).toHaveText("small");
      await tiers(view, "当前", next);
      await expect(view.getByRole("option", { name: "small" })).toBeDisabled();
      const status = await history(page, approved, receipt);
      expect(writes).toEqual([`${api}/session/login`, route, route]);
      return status;
    });
  });
  expect(writes).toEqual([`${api}/session/login`, route, route, `${api}/session/logout`]);
});

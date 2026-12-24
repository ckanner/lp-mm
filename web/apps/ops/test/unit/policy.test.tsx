import { read } from "@lpmm/contracts/operations";
import * as w from "@lpmm/contracts/policyboard";
import { pending } from "@lpmm/session/pending";
import { afterEach, expect, test } from "vitest";
import examples from "../../../../test/fixtures/board-commands.json";
import operations from "../../../../test/fixtures/operations.json";
import base from "../../../../test/fixtures/policyboard.json";
import {
  applied,
  evidence,
  grants,
  halt,
  item,
  reason,
  resume,
  spread,
  stopped,
  tier,
} from "../../../../test/policyExamples";
import { destination, menu, pageId } from "../../src/live/navigation";
import {
  checkPairs,
  checkRules,
  checkVenues,
  displayValue,
  enabledControl,
  maySet,
  type PolicyCommand,
  preparePolicy,
  rulePermission,
  verifyPolicy,
} from "../../src/live/policy";
import { type Command, transactions } from "../../src/live/transactions";
import { operator, reply, supervisor } from "../operator";

afterEach(() => sessionStorage.clear());
const actions: Readonly<Record<PolicyCommand["kind"], PolicyCommand>> = {
  rule: { kind: "rule", row: w.rule(spread), input: { value: "20", reason } },
  halt: { kind: "halt", input: { reason } },
  resume: { kind: "resume", row: w.rule(resume), input: { reason, proof: evidence } },
  restore: { kind: "restore", row: w.rule(stopped), input: { reason } },
};
const paths = { rule: "/rules", resume: "/resume", restore: "/restore-risk", halt: "/halt" };
const extra = {
  rule: { expectedVersion: "1", resourceId: spread.resourceId, oldValue: "10", value: "20" },
  halt: {},
  resume: { expectedVersion: "5", proof: evidence },
  restore: { expectedVersion: "11", positionVersion: "8", instrument: "BTC/USDT" },
};
const operationId = "CMD-007";
const permission = (absent: string) =>
  operator({
    tradingLead: true,
    grants: [...grants, "OPS_CONTEXT"].filter((value) => value !== absent),
  });
const invoke = (command: PolicyCommand, access = supervisor(grants)) =>
  preparePolicy(access, operationId, command);
const inspector = (patch: object, filter: Record<string, string> = {}, minimum = "0") =>
  checkRules(w.rules({ ...base.rules, items: [patch] }), filter, minimum);

test("开关与在用列表只接受法人全域角色，旧配置变更与新申请共享负责人权限", () => {
  const active = supervisor(grants);
  expect(menu(active).map(pageId)).toEqual(
    expect.arrayContaining(["rules", "activePairs", "venues"]),
  );
  for (const missing of [
    "OPS_ALL_PARTIES",
    "OPS_ALL_ACCOUNTS",
    "CONFIG_READ",
    "OPS_CONTEXT",
    "REGISTRY_READ",
  ]) {
    const user = permission(missing);
    expect(menu(user).map(pageId).includes("rules")).toBe(missing === "REGISTRY_READ");
    expect(menu(user).map(pageId)).not.toContain("activePairs");
    expect(menu(user).map(pageId)).not.toContain("venues");
  }
  const legacy: Command = {
    kind: "change",
    section: "parties",
    input: { expectedVersion: "1", value: "100", resourceId: operations.change.resourceId, reason },
  };
  for (const patch of [
    { role: "ops-reader" as const },
    { tradingLead: false },
    {
      grants: [...grants, "OPS_CONTEXT", legacy.input.resourceId].filter(
        (grant) => grant !== "RULE_MANAGE",
      ),
    },
  ]) {
    const user = operator({
      grants: [...grants, "OPS_CONTEXT", legacy.input.resourceId],
      tradingLead: true,
      ...patch,
    });
    expect(() => transactions(user).submit(legacy)).toThrow();
    for (const action of Object.values(actions))
      if (!patch.grants || action.kind === "rule") expect(() => invoke(action, user)).toThrow();
    expect(user.request).not.toHaveBeenCalled();
  }
  expect(rulePermission(active, spread.resourceId)).toBe(true);
  expect(rulePermission(permission(spread.resourceId), spread.resourceId)).toBe(false);
  expect(maySet(active, w.rule(spread), "20")).toBe(true);
  for (const value of ["10", "10000", "20.1", "", "1e2"])
    expect(maySet(active, w.rule(spread), value)).toBe(false);
  expect(maySet(active, w.rule({ ...spread, editable: false }), "20")).toBe(false);
  expect(maySet(permission(spread.resourceId), w.rule(spread), "20")).toBe(false);
  expect(enabledControl(active, w.rule(stopped))).toBe(true);
  expect(enabledControl(active, w.rule({ ...stopped, version: "0" }))).toBe(false);
  for (const missing of [stopped.resourceId, "RESUME_RISK"])
    expect(enabledControl(permission(missing), w.rule(stopped))).toBe(false);
  expect(enabledControl(permission("RESUME_SENDING"), w.rule(resume))).toBe(false);
});

test("真实规则快照严格核对来源、规则编号、单位、选项、版本与定位", () => {
  const rules = read(w.rules, JSON.stringify(base.rules));
  checkRules(rules, {}, "0");
  expect(rules.items.length).toBeGreaterThan(40);
  inspector(spread, { id: spread.resourceId, section: "prices" });
  inspector(resume, {}, "5");
  for (const invalid of [
    { kind: "FAKE" },
    { section: "venues" },
    { source: "positions" },
    { positionVersion: "9" },
    { version: "0" },
    { value: "10000" },
    { value: 10 },
    { unit: "%" },
    { options: [] },
    { options: ["20", "20"] },
    { asOf: "" },
    { actor: "\n" },
    { actor: "" },
    { updatedAt: "" },
    { resourceId: "GLOBAL_BPS-x" },
    { resourceId: tier.resourceId },
    { updatedAt: "2027-12-12T15:00:00.000001Z" },
  ])
    expect(() => inspector({ ...spread, ...invalid })).toThrow();
  for (const row of [
    { ...halt, resourceId: "X" },
    { ...halt, source: "positions" },
    { ...halt, options: ["false"] },
    { ...halt, value: "" },
    { ...halt, editable: true },
    { ...halt, value: "YES" },
    { ...stopped, positionVersion: undefined },
    { ...stopped, instrument: "USD" },
    { ...item("QUOTE_TTL"), unit: "USD" },
    { ...item("QUOTE_TTL"), value: "12.5" },
    { ...tier, editable: true, options: ["1"] },
    ...[" / 0", "0", "0 / 1 / 2", "x / 1", "0 / x"].map((value) => ({ ...tier, value })),
  ])
    expect(() => inspector(row)).toThrow();
  expect(() => inspector(spread, { section: "settings" })).toThrow();
  expect(() => inspector(spread, { id: "other" })).toThrow();
  expect(() => inspector(resume, {}, "6")).toThrow();
  expect(() => checkRules(w.rules({ ...base.rules, items: [halt, halt] }), {}, "0")).toThrow();
  const quote = w.rule(item("PAIR_ENABLED"));
  for (const [row, value, label] of [
    [quote, "true", "启用"],
    [quote, "false", "停用"],
    [w.rule(halt), "true", "已下达停发"],
    [w.rule(halt), "false", "允许发送"],
    [w.rule(stopped), "true", "止损中"],
    [w.rule(stopped), "false", "未止损"],
    [w.rule(spread), "10", "10 bps"],
    [w.rule(spread), "", "未配置"],
  ] as const)
    expect(displayValue(row, value)).toBe(label);
});

test("在用币对分别展示存量报价和阻断，空场所、重复腿、缺正常证据及未来时间不误报", () => {
  const pairs = base["active-pairs"],
    venues = base["venue-status"],
    row = pairs.items[0],
    venue = venues.items[0];
  const leg = { instrument: "BTC/USDT", venues: [], blocked: true };
  const page = (patch: object) => w.activePairs({ ...pairs, items: [{ ...row, ...patch }] });
  checkPairs(w.activePairs(pairs));
  checkPairs(page({ legs: [leg], blocked: true, quoting: true }));
  const badBook = { ...leg, venues: ["beta"], bookInvalid: true };
  checkPairs(page({ legs: [badBook], blocked: true, bookInvalid: true }));
  for (const patch of [
    { enabled: false },
    { legs: [leg] },
    { legs: [badBook], blocked: true },
    { legs: [leg], blocked: true, bookInvalid: true },
    { legs: [{ ...badBook, blocked: false }], blocked: true, bookInvalid: true },
    { legs: [leg], blocked: true, bookInvalid: false },
    { legs: [{ ...badBook, bookInvalid: false }], blocked: true },
    { legs: [{ ...leg, blocked: false }] },
    { legs: [leg, leg], blocked: true },
    { legs: [{ ...leg, venues: ["a", "a"] }] },
    { section: "venues" },
    { legs: null },
  ])
    expect(() => checkPairs(page(patch))).toThrow();
  expect(() => checkPairs(w.activePairs({ ...pairs, items: [row, row] }))).toThrow();
  checkVenues(w.venues(venues));
  for (const patch of [
    { lastMarketAt: "2027-01-01T00:00:00.000000Z" },
    { lastHealthyAt: "2027-01-01T00:00:00.000000Z" },
    { kind: "BANK" },
    { section: "settings" },
    { account: null },
  ])
    expect(() => checkVenues(w.venues({ ...venues, items: [{ ...venue, ...patch }] }))).toThrow();
  expect(() => checkVenues(w.venues({ ...venues, items: [venue, venue] }))).toThrow();
});

test("四种控制命令逐项绑定原值、版本、恢复证据、路由和写后重查目标", async () => {
  for (const command of Object.values(actions)) {
    const client = supervisor(grants),
      service = transactions(client, command.kind === "halt" ? "controls" : "operations");
    const response = applied(command.kind, operationId);
    client.request.mockResolvedValueOnce(reply(response));
    const result = await service.submit(command, operationId);
    expect(result.kind).toBe("saved");
    expect(client.request.mock.calls[0]?.[0]).toBe(paths[command.kind]);
    expect(JSON.parse(client.request.mock.calls[0]?.[1]?.body ?? "{}")).toEqual({
      operationId,
      reason,
      ...extra[command.kind],
    });
    expect(service.current()).toBeUndefined();
    if (command.kind !== "halt")
      expect(destination(menu(client), result.pointer, command)?.target).toBe(
        command.row.resourceId,
      );
    expect(() => invoke(command, permission(response.audit.kind))).toThrow();
    expect(() =>
      invoke({ ...command, input: { ...command.input, reason: " 复核" } } as PolicyCommand),
    ).toThrow();
  }
  for (const cmd of [
    { kind: "rule", row: w.rule(spread), input: { reason, value: "10000" } },
    { kind: "restore", row: w.rule(resume), input: { reason } },
    { kind: "resume", row: w.rule(stopped), input: { reason, proof: evidence } },
    { kind: "resume", row: w.rule(halt), input: { reason, proof: evidence } },
    { kind: "resume", row: w.rule(resume), input: { reason, proof: "?secret" } },
  ] as const)
    expect(() => invoke(cmd)).toThrow();
  const user = supervisor([...grants, operations.change.resourceId]);
  pending(user.profile, "controls").reserve("unknown", "halt");
  expect(() => invoke(actions.rule, user)).toThrow();
  expect(() =>
    transactions(user).submit({ kind: "change", section: "parties", input: operations.change }),
  ).toThrow();
  expect(() => transactions(user, "controls").submit(actions.rule)).toThrow();
  expect(user.request).not.toHaveBeenCalled();
});

test("控制回执拒绝错页、错操作、版本倒退、跨资源与伪恢复", () => {
  const verify = (kind: keyof typeof actions, patch: object = {}, original = true) => {
    const receipt = applied(kind, operationId);
    return verifyPolicy(
      JSON.stringify({ ...receipt, audit: { ...receipt.audit, ...patch } }),
      kind === "halt" ? "halt" : "rules",
      original ? actions[kind] : undefined,
    );
  };
  for (const action of Object.values(actions)) verify(action.kind, {}, false);
  for (const oldValue of ["RUNNING", "HALTED", ""]) verify("halt", { oldValue });
  expect(() => verifyPolicy(JSON.stringify(applied("rule", operationId)), "halt")).toThrow();
  expect(() => verifyPolicy(JSON.stringify(applied("halt", operationId)), "rules")).toThrow();
  for (const [key, patches] of [
    [
      "halt",
      [
        { oldValue: "STOPPED" },
        { newValue: "RUNNING" },
        { currency: "USD" },
        { section: "parties" },
        { resourceId: "other" },
      ],
    ],
    [
      "resume",
      [{ oldValue: "RUNNING" }, { newValue: "HALTED" }, { version: "5" }, { kind: "OTHER" }],
    ],
    [
      "restore",
      [
        { section: "settings" },
        { resourceId: "unknown" },
        { oldValue: "HALTED" },
        { newValue: "RUNNING" },
        { currency: "BTC" },
        { version: "10" },
        { resourceId: `RESUME_RISK-${"1".repeat(24)}` },
      ],
    ],
    [
      "rule",
      [
        { section: "unknown" },
        { resourceId: "bad" },
        { resourceId: "GLOBAL_BPS-abc" },
        { oldValue: "7" },
        { newValue: "15" },
        { currency: "USD" },
        { reason: "错因" },
        { version: "1" },
        { newValue: "10" },
        { kind: "UNSAFE" },
      ],
    ],
  ] as const)
    for (const patch of patches) expect(() => verify(key, patch)).toThrow();
  for (const [section, resourceId] of [
    ["risk", stopped.resourceId],
    ["settings", "HALT-012345678901234567890123"],
    ["prices", tier.resourceId],
  ])
    expect(() => verify("rule", { section, resourceId }, false)).toThrow();
});

test("调低美元上限的回执提示持仓带将被收紧，提示只认美元上限", async () => {
  const lowered = operations.limitLowered;
  const { resourceId } = lowered.audit;
  const client = supervisor([...grants, resourceId]);
  const service = transactions(client);
  const command = {
    kind: "rule",
    row: { ...w.rule(item("LONG_USD")), editable: true, options: ["150000"], version: "18" },
    input: { value: "150000", reason: lowered.audit.reason },
  } as const;
  const receipt = { ...lowered, audit: { ...lowered.audit, oldValue: command.row.value } };
  const { notice, ...plain } = receipt;
  client.request.mockResolvedValueOnce(reply(receipt)).mockResolvedValueOnce(reply(plain));
  const shown = [];
  for (let i = 0; i < 2; i++) {
    const result = await service.submit(command, lowered.operationId);
    expect(result).toMatchObject({ kind: "saved", resource: resourceId });
    shown.push(result.kind === "saved" && result.message);
  }
  expect(notice).toBe("BAND_TIGHTENED");
  expect(shown[0]).toContain("自动收紧持仓带");
  expect(shown[1]).toBe("已核实操作回执。版本 34");
  const verify = (audit: object) =>
    verifyPolicy(JSON.stringify({ ...receipt, audit: { ...receipt.audit, ...audit } }), "rules");
  verify({ resourceId: resourceId.replace("LONG", "SHORT") });
  for (const audit of [
    { resourceId: resourceId.replace("USD", "BAND") },
    { ...applied("restore", "OP").audit, operationId: lowered.operationId },
  ])
    expect(() => verify(audit)).toThrow();
});

test("两条待查互不覆盖，停发版本和主体验证完成后才释放原号", async () => {
  const client = supervisor(grants);
  const regular = transactions(client),
    emergency = transactions(client, "controls", "5"),
    signal = new AbortController().signal;
  client.request.mockRejectedValueOnce(Error()).mockRejectedValueOnce(Error());
  expect((await regular.submit(actions.rule, "normal")).kind).toBe("unknown");
  expect((await emergency.submit(actions.halt, "stop")).kind).toBe("unknown");
  expect(regular.current()).toEqual({ operationId: "normal", page: "rules" });
  expect(emergency.current()).toEqual({ operationId: "stop", page: "halt" });
  const answer = applied("halt", "stop");
  for (const patch of [{ version: "4" }, { actor: "other" }, { operationId: "other" }]) {
    client.request.mockResolvedValueOnce(
      reply({ ...answer, audit: { ...answer.audit, ...patch } }),
    );
    expect((await emergency.inspect(signal)).kind).toBe("unknown");
    expect(emergency.current()?.operationId).toBe("stop");
  }
  client.request
    .mockResolvedValueOnce(reply(answer))
    .mockResolvedValueOnce(reply(applied("rule", "normal")));
  expect((await emergency.inspect(signal)).kind).toBe("saved");
  expect(regular.current()?.operationId).toBe("normal");
  expect(await regular.inspect(signal)).toMatchObject({
    kind: "saved",
    resource: spread.resourceId,
  });
  expect(client.request.mock.calls.map(([path]) => path)).toEqual([
    "/rules",
    "/halt",
    ...Array(4).fill("/operations/stop"),
    "/operations/normal",
  ]);
});

test("开关与恢复的四个 Go 请求样例字段严格匹配，拒绝由浏览器指定身份或另带持仓事实", () => {
  for (const [decoder, sample] of [
    [w.change, examples.ruleChange],
    [w.halt, examples.halt],
    [w.resume, examples.resume],
    [w.restore, examples.restore],
  ] as const) {
    expect(decoder(sample)).toEqual(sample);
    expect(() => decoder({ ...sample, principal: "other" })).toThrow();
    expect(() => decoder({ ...sample, reason: "" })).toThrow();
  }
  expect(() => w.change({ ...examples.ruleChange, oldValue: undefined })).toThrow();
  expect(() => w.resume({ ...examples.resume, proof: undefined })).toThrow();
  expect(() => w.restore({ ...examples.restore, positionVersion: undefined })).toThrow();
});

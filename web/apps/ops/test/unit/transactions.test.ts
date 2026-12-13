import * as api from "@lpmm/contracts/operations";
import { pending } from "@lpmm/session/pending";
import { afterEach, expect, test } from "vitest";
import sample from "../../../../test/fixtures/operations.json";
import { receipt, reviewOutcome } from "../../../../test/opsReceipts";
import { type Command, transactions } from "../../src/live/transactions";
import { all, operator, reply, supervisor } from "../operator";

const remove = <T extends { operationId: string }>({ operationId: _id, ...rest }: T) => rest;
const user: Command = { kind: "user", input: remove(api.userChange(sample.userChange)) };
const change: Command = {
  kind: "change",
  section: "parties",
  input: remove(api.change(sample.change)),
};
const reverse: Command = {
  kind: "reverse",
  sourceId: sample.posted.journal.source,
  purpose: "RECEIPT",
  original: sample.posted.journal,
  input: remove(api.reversal(sample.reversal)),
};
const follow: Command = {
  kind: "follow",
  batch: sample.batch.id,
  input: remove(api.followup(sample.followup)),
};
const review: Command = {
  kind: "review",
  externalId: sample.reviewCase.externalId,
  clientId: sample.reviewCase.clientId,
  input: remove(api.review(sample.review)),
};
const allocate: Command = {
  kind: "allocate",
  purpose: "RECEIPT",
  sourceAccount: "BANK-HK",
  asset: "USDT",
  party: sample.obligation.party,
  input: remove(api.allocation(sample.allocation)),
};
type OriginalCommand = Extract<Command, { kind: Parameters<typeof receipt>[0] }>;
const cases: [OriginalCommand, string, string][] = [
  [user, "/customer-users", "users"],
  [change, "/configuration/changes", "parties"],
  [reverse, "/reversals", "cash-reversal"],
  [follow, "/reconciliations/B-801/findings/D-801-1/notes", "differences"],
  [review, "/external-orders/H-7016/review", "review"],
  [allocate, "/allocations", "settlement"],
];
const authorized = () => supervisor([...all, "REGISTRY_READ", "JOURNAL_READ"]);
const signal = new AbortController().signal;
afterEach(() => sessionStorage.clear());
test.each(cases)(
  "写操作 $kind 仅发送约定字段，写前原主体锁，回执后释放 %s",
  async (command, path, page) => {
    const client = authorized(),
      gateway = transactions(client);
    let key = "";
    client.request.mockImplementationOnce(async (_path, input) => {
      key = JSON.parse(input?.body ?? "{}").operationId;
      expect(Object.values(sessionStorage)).toEqual([JSON.stringify([key, page])]);
      return reply(receipt(command.kind, key));
    });
    const result = await gateway.submit(command);
    expect(result.kind).toBe("saved");
    expect(result.pointer).toEqual({ operationId: key, page });
    expect(client.request.mock.calls[0]?.[0]).toBe(path);
    expect(JSON.parse(client.request.mock.calls[0]?.[1]?.body ?? "{}")).toEqual({
      ...command.input,
      operationId: key,
    });
    expect(gateway.current()).toBeUndefined();
  },
);
test.each(cases)("缺少角色、读权或动作授权不能生成写请求 %s", async (command) => {
  for (const profile of [
    { role: "ops-reader" as const },
    { grants: ["CONFIG_READ", "CASH_READ", "RECON_READ", "SETTLEMENT_READ", "EXTERNAL_READ"] },
    {
      grants: [
        "CREDIT_LIMIT-0da03369831c06c21d1e838b",
        "CASH_REGISTER",
        "CASH_REVERSE",
        "SETTLEMENT_ALLOCATE",
        "EXTERNAL_REVIEW",
        "RECON_FOLLOWUP",
      ],
    },
  ]) {
    const client = operator(profile),
      gateway = transactions(client);
    expect(() => gateway.submit(command)).toThrow("缺少操作授权");
    expect(client.request).not.toHaveBeenCalled();
    expect(gateway.current()).toBeUndefined();
  }
});
test("路径注入与多余身份字段均在锁前拒绝", () => {
  const client = authorized(),
    gateway = transactions(client);
  expect(() => gateway.submit({ ...follow, batch: "../" })).toThrow();
  expect(() => gateway.submit({ ...review, externalId: "other/id" })).toThrow();
  const input = { ...change.input, principal: "OTHER" };
  expect(() => gateway.submit({ ...change, input })).toThrow();
  expect(client.request).not.toHaveBeenCalled();
  expect(gateway.current()).toBeUndefined();
});
test("超时、查空、错误主体或响应号不匹配仍锁原号，重新登录仅查询", async () => {
  const client = authorized(),
    gateway = transactions(client);
  client.request.mockRejectedValueOnce(Error());
  const result = await gateway.submit(change),
    key = result.pointer.operationId;
  expect(result.kind).toBe("unknown");
  expect(() => gateway.submit(change)).toThrow("先核查原操作");
  expect(JSON.stringify(sessionStorage)).not.toMatch(
    /2500000|凭证|密码|otp|csrf|银行|CREDIT_LIMIT-0da03369831c06c21d1e838b/i,
  );
  expect(transactions(operator({ principal: "P2" })).current()).toBeUndefined();
  const expired = operator({ authorizationVersion: "8" });
  expect(() => transactions(expired).inspect(signal)).toThrow("原操作授权已失效");
  expect(expired.request).not.toHaveBeenCalled();
  const renewed = authorized();
  const next = transactions(renewed),
    audit = { ...sample.audit, operationId: key };
  for (const response of [
    reply({ code: "NOT_FOUND", requestId: "r1" }, 404),
    reply({ code: "VERSION_CONFLICT", requestId: "r1" }, 409),
    reply({ ...sample.changed, audit }),
    reply({ ...sample.changed, operationId: key }),
    reply({ ...sample.changed, operationId: key, audit: { ...audit, actor: "P2" } }),
    reply({ ...sample.changed, operationId: key, audit: { ...audit, section: "settings" } }),
    reply(receipt("allocate", key)),
  ]) {
    renewed.request.mockResolvedValueOnce(response);
    expect((await next.inspect(signal)).kind).toBe("unknown");
    expect(next.current()?.operationId).toBe(key);
  }
  renewed.request.mockResolvedValueOnce(reply(receipt("change", key)));
  expect((await next.inspect(signal)).kind).toBe("saved");
  expect(next.current()).toBeUndefined();
  expect(
    renewed.request.mock.calls.every(
      ([path, input]) => path === `/operations/${key}` && !input?.body,
    ),
  ).toBe(true);
  expect(() => next.inspect(signal)).toThrow("待查记录不存在");
});
test("明确冲突及拒绝解除锁，幂等冲突、状态未知与错误号不匹配保留锁", async () => {
  for (const [status, code, known] of [
    [409, "VERSION_CONFLICT", true],
    [409, "DUPLICATE_CASH_EVENT", true],
    [409, "OPERATION_MISMATCH", false],
    [422, "INVALID_CONFIG", true],
    [503, "RESULT_UNKNOWN", false],
    [429, "RATE_LIMITED", false],
  ] as const) {
    const client = authorized(),
      gateway = transactions(client);
    client.request.mockResolvedValueOnce(reply({ code, requestId: "r-9" }, status));
    expect((await gateway.submit(change)).kind).toBe(known ? "rejected" : "unknown");
    expect(!!gateway.current()).toBe(!known);
    sessionStorage.clear();
  }
  const client = authorized(),
    gateway = transactions(client);
  client.request.mockResolvedValueOnce(reply({ ...sample.issue, operationId: "other" }, 409));
  expect((await gateway.submit(change)).kind).toBe("unknown");
  expect(gateway.current()).toBeDefined();
});
test("资金回执、分配和审批必须与原指令目标一致，异常凭据拒绝解锁", async () => {
  for (const [command, field, patch] of [
    [reverse, "journal", { actor: "P2" }],
    [reverse, "journal", { operationId: "different" }],
    [reverse, "journal", { reason: "9".repeat(8) }],
    [reverse, "journal", { proof: "9".repeat(8) }],
    [reverse, "journal", { reverses: "J-8" }],
    [follow, "finding", { notes: [] }],
    [follow, "finding", { id: "D-4" }],
    [follow, "finding", { batch: "B-4" }],
    [change, "audit", { resourceId: "CP-other" }],
    [reverse, "journal", { source: "wrong-source" }],
    [review, "current", { externalId: "H-9" }],
    [allocate, "current", { id: "S-9" }],
  ] as const) {
    const client = authorized(),
      gateway = transactions(client);
    client.request.mockImplementationOnce(async (_path, input) => {
      const row = receipt(command.kind, JSON.parse(input?.body ?? "{}").operationId);
      return reply({
        ...row,
        [field]: { ...Reflect.get(row, field), ...patch },
        // A receipt and its audit row can agree with each other while
        // pointing at a different order from the one actually submitted.
        ...(command.kind === "review" ? { audit: { ...row.audit, resourceId: "H-9" } } : {}),
        ...(command.kind === "allocate" ? { audit: { ...row.audit, resourceId: "S-9" } } : {}),
      });
    });
    expect((await gateway.submit(command)).kind, JSON.stringify(patch)).toBe("unknown");
    expect(gateway.current()).toBeDefined();
    sessionStorage.clear();
  }
});
test("外单核查冲突回执只确认已隔离，不提示成交成功", async () => {
  const client = authorized(),
    gateway = transactions(client);
  client.request.mockImplementationOnce(async (_, input) =>
    reply(reviewOutcome("EXECUTION_MISMATCH", JSON.parse(input?.body ?? "{}").operationId)),
  );
  expect(await gateway.submit(review)).toMatchObject({
    kind: "rejected",
    message: expect.stringContaining("保留占用"),
  });
  expect(gateway.current()).toBeUndefined();
});
test.each(cases)("同主体恢复只按原操作号和原模块核验每种回执 %s", async (command) => {
  const client = authorized(),
    gateway = transactions(client);
  client.request.mockRejectedValueOnce(new Error());
  const { pointer } = await gateway.submit(command);
  const second =
      command.kind === "reverse" || command.kind === "change"
        ? authorized()
        : operator({ authorizationVersion: "7" }),
    resumed = transactions(second);
  second.request.mockResolvedValueOnce(reply(receipt(command.kind, pointer.operationId)));
  expect((await resumed.inspect(signal)).kind).toBe("saved");
  expect(second.request.mock.calls).toEqual([[`/operations/${pointer.operationId}`, { signal }]]);
  expect(gateway.current()).toBeUndefined();
});

test("旧冲正缺权时阻断提交及回查，身份变化保留原锁，旧登记只能查原号", async () => {
  const client = authorized();
  const record = pending(client.profile, "operations");
  for (const missing of [
    "OPS_CONTEXT",
    "OPS_ALL_PARTIES",
    "OPS_ALL_ACCOUNTS",
    "CASH_READ",
    "CASH_REVERSE",
    "JOURNAL_READ",
    "REGISTRY_READ",
  ]) {
    const access = operator({
      ...client.profile,
      grants: client.profile.grants.filter((x) => x !== missing),
    });
    expect(() => transactions(access).submit(reverse)).toThrow("缺少操作授权");
    for (const page of ["cash-reversal", "journals"] as const) {
      record.reserve("previous", page);
      expect(() => transactions(access).inspect(signal)).toThrow("原操作授权已失效");
      expect(access.request).not.toHaveBeenCalled();
      record.release("previous");
    }
  }
  record.reserve("previous", "cash");
  client.request.mockResolvedValueOnce(reply({ code: "MOVEMENT_REQUIRED", requestId: "a" }, 422));
  expect(await transactions(client).inspect(signal)).toMatchObject({
    kind: "unknown",
    note: expect.stringContaining("只能按原操作号查询"),
  });
  const reader = operator({ grants: ["CASH_REGISTER", "CASH_READ"] });
  reader.request.mockResolvedValueOnce(reply(receipt("reverse", "previous")));
  expect((await transactions(reader).inspect(signal)).kind).toBe("unknown");
  expect(record.read()?.operationId).toBe("previous");
});

test("本次外单回执须关联场所原号、递增外单版及同版状态，不接受缺明细的历史件", async () => {
  const { clientId, preview, ...old } = sample.reviewed.current;
  for (const [patch, audit] of [
    [old, {}],
    [{ ...old, clientId: clientId + "-wrong", preview }, {}],
    [sample.reviewCase, { newValue: sample.reviewCase.state, version: sample.reviewCase.revision }],
    [{ ...sample.reviewed.current, revision: "3" }, { version: "3" }],
    [{ ...sample.reviewed.current, revision: "2" }, { version: "2" }],
    [
      {
        ...sample.reviewed.current,
        // Valid cumulative evidence with both trades already posted still
        // cannot appear as a pending proof on a fresh write receipt.
        preview: {
          ...sample.reviewCase.preview,
          fills: sample.reviewCase.preview.fills.map((f) => ({ ...f, comparison: "SAME" })),
        },
        proof: "P",
        checkedAt: sample.reviewCase.checkedAt,
      },
      {},
    ],
    [sample.reviewed.current, { version: "3" }],
    [sample.reviewed.current, { newValue: "FILLED" }],
  ] as const) {
    const client = authorized(),
      gateway = transactions(client);
    client.request.mockImplementationOnce(async (_path, input) => {
      const original = receipt("review", JSON.parse(input?.body ?? "{}").operationId);
      return reply({ ...original, current: patch, audit: { ...original.audit, ...audit } });
    });
    expect((await gateway.submit(review)).kind).toBe("unknown");
    expect(gateway.current()).toBeDefined();
    sessionStorage.clear();
  }
});

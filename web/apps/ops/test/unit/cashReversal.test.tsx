import { pending } from "@lpmm/session/pending";
import { fireEvent, render, screen } from "@testing-library/react";
import { afterEach, expect, test } from "vitest";
import movements from "../../../../test/fixtures/movements.json";
import sample from "../../../../test/fixtures/operations.json";
import Operations from "../../src/live/Operations";
import { type Command, transactions } from "../../src/live/transactions";
import { operator, policyContext, reply } from "../operator";

const grants = [
  "OPS_CONTEXT",
  "CASH_READ",
  "CASH_REVERSE",
  "REGISTRY_READ",
  "JOURNAL_READ",
  "OPS_ALL_PARTIES",
  "OPS_ALL_ACCOUNTS",
];
const received = movements.receiptResponse;
const original = received.journal;
const proof = "approved-correction",
  reason = "核对未分配收款后冲正",
  operationId = "reverse-12";
const access = () => operator({ grants, principal: original.actor });
const request = { journalId: original.id, expectedVersion: "1", reason, proof };
const correction = {
  kind: "reverse",
  sourceId: original.source,
  purpose: "RECEIPT",
  original,
  input: request,
} as const satisfies Command;

// Start with the recorded Go single-leg payment. ReverseMovement keeps
// the customer's journal alongside current, unlike a treasury transfer.
function managed(id = operationId) {
  const base = movements.reversalResponse;
  const journalId = "J-CASH-7";
  return {
    ...base,
    operationId: id,
    current: { ...base.current, kind: received.current.kind, reverses: original.id, journalId },
    audit: {
      ...base.audit,
      operationId: id,
      reason,
      currency: original.asset,
      resourceId: original.id,
    },
    journal: {
      ...original,
      id: journalId,
      operationId: id,
      reason,
      proof,
      reverses: original.id,
      debit: original.credit,
      credit: original.debit,
      at: base.audit.effectiveAt,
    },
  };
}
const signal = new AbortController().signal;
afterEach(() => sessionStorage.clear());

test("新版客户冲正 POST 确认回执，按原流水定位且不存证明或分录", async () => {
  const client = access(),
    gateway = transactions(client);
  client.request.mockResolvedValueOnce(reply(managed()));
  const result = await gateway.submit(correction, operationId);
  expect(result).toMatchObject({
    kind: "saved",
    resource: original.source,
    pointer: { operationId, page: "cash-reversal" },
  });
  expect(gateway.current()).toBeUndefined();
  expect(client.request.mock.calls).toEqual([["/reversals", { body: expect.any(String) }]]);
  expect(JSON.parse(client.request.mock.calls[0]?.[1]?.body ?? "{}")).toStrictEqual({
    ...request,
    operationId,
  });
});

test("新版客户冲正断线重挂后仅 GET 原号，确认后解除写锁", async () => {
  const client = access();
  client.request.mockRejectedValueOnce(new Error());
  expect((await transactions(client).submit(correction, operationId)).kind).toBe("unknown");
  expect(Object.values(sessionStorage)).toEqual([JSON.stringify([operationId, "cash-reversal"])]);
  const resumed = access();
  resumed.request.mockResolvedValueOnce(reply(managed()));
  const result = await transactions(resumed).inspect(signal);
  expect(result).toMatchObject({ kind: "saved", resource: original.source });
  expect(transactions(resumed).current()).toBeUndefined();
  expect(resumed.request.mock.calls).toEqual([[`/operations/${operationId}`, { signal }]]);
});

const modern = managed();
const legacy = {
  ...modern,
  current: undefined,
  audit: { ...modern.audit, oldValue: original.amount, newValue: "0" },
};
const statement = {
  ...sample.cashPage,
  sources: sample.cashPage.sources.map((row) => ({
    ...row,
    id: original.source,
    proof: original.proof,
    related: original.id,
    asset: original.asset,
    amount: original.amount,
    account: original.debit,
    correction: proof,
  })),
  journal: [original],
};

test("旧待查指针可以恢复旧单腿冲正，不能把新版回执当作旧登记", async () => {
  const client = operator({ grants: [...grants, "CASH_REGISTER"], principal: original.actor });
  const store = pending(client.profile, "operations");
  store.reserve(operationId, "cash");
  const gateway = transactions(client);
  client.request.mockResolvedValueOnce(reply(modern)).mockResolvedValueOnce(reply(legacy));
  expect((await gateway.inspect(signal)).kind).toBe("unknown");
  expect(await gateway.inspect(signal)).toMatchObject({ kind: "saved", resource: original.source });
  expect(store.read()).toBeUndefined();
});

test("旧登记查证不能误认无冲正引用的反向回执", async () => {
  const client = operator({ grants: [...grants, "CASH_REGISTER"], principal: original.actor });
  const store = pending(client.profile, "operations");
  store.reserve(operationId, "cash");
  const gateway = transactions(client);
  const registered = {
    ...legacy,
    journal: { ...legacy.journal, reverses: "" },
    audit: {
      ...legacy.audit,
      kind: "CASH_REGISTER",
      version: "1",
      resourceId: original.source,
      oldValue: "0",
      newValue: original.amount,
    },
  };
  for (const patch of [
    { version: "2" },
    { currency: "JPY" },
    { oldValue: original.amount },
    { newValue: "0" },
    { resourceId: original.id },
    { reason: "未核实" },
  ]) {
    client.request.mockResolvedValueOnce(
      reply({ ...registered, audit: { ...registered.audit, ...patch } }),
    );
    expect((await gateway.inspect(signal)).kind).toBe("unknown");
  }
  for (const patch of [
    { id: "J-9" },
    { version: "2" },
    { debit: registered.journal.credit },
    { debit: " " },
    { credit: " " },
  ]) {
    client.request.mockResolvedValueOnce(
      reply({ ...registered, journal: { ...registered.journal, ...patch } }),
    );
    expect((await gateway.inspect(signal)).kind).toBe("unknown");
  }
  expect(store.read()).toEqual({ operationId, page: "cash" });
  client.request.mockResolvedValueOnce(reply(registered));
  expect((await gateway.inspect(signal)).kind).toBe("saved");
});

test("一次提交的原件快照仅供本会话校验，外部改写不能冒充原凭证", async () => {
  const client = access(),
    service = transactions(client),
    attempt = structuredClone(correction);
  const altered = { ...modern, journal: { ...modern.journal, proof: "different" } };
  client.request
    .mockRejectedValueOnce(Error())
    .mockResolvedValueOnce(reply(altered))
    .mockResolvedValueOnce(reply(modern));
  expect((await service.submit(attempt, operationId)).kind).toBe("unknown");
  const key = sessionStorage.key(0) ?? "";
  expect(sessionStorage.getItem(key)).toBe(JSON.stringify([operationId, "cash-reversal"]));
  attempt.input.proof = "different";
  const again = transactions(client);
  expect((await again.inspect(signal)).kind).toBe("unknown");
  expect((await again.inspect(signal)).kind).toBe("saved");
  expect(service.current()).toBeUndefined();
});
test("现金冲正只接受本笔原件，借贷、金额、币种、来源和理由都要与确认内容一致", async () => {
  const wrong = "J-CASH-11";
  const journal = modern.journal;
  for (const mismatch of [
    {
      ...modern,
      current: { ...modern.current, reverses: wrong },
      audit: { ...modern.audit, resourceId: wrong },
      journal: { ...journal, reverses: wrong },
    },
    {
      ...modern,
      audit: { ...modern.audit, reason: "其他原因" },
      journal: { ...journal, reason: "其他原因" },
    },
    {
      ...modern,
      audit: { ...modern.audit, currency: "JPY" },
      journal: { ...journal, asset: "JPY" },
    },
    { ...modern, current: { ...modern.current, kind: "DELIVERY" } },
    ...[
      { proof: "elsewhere" },
      { source: "other" },
      { amount: "2" },
      { debit: "other" },
      { credit: "other" },
      { debit: original.debit, credit: original.credit },
    ].map((p) => ({ ...modern, journal: { ...journal, ...p } })),
  ]) {
    const client = access(),
      gateway = transactions(client);
    client.request
      .mockResolvedValueOnce(reply(mismatch))
      .mockResolvedValueOnce(reply(mismatch))
      .mockResolvedValueOnce(reply(modern));
    expect((await gateway.submit(correction, operationId)).kind).toBe("unknown");
    expect((await transactions(client).inspect(signal)).kind).toBe("unknown");
    expect(gateway.current()).toEqual({ operationId, page: "cash-reversal" });
    expect((await gateway.inspect(signal)).kind).toBe("saved");
  }
  const client = access();
  for (const patch of [{ expectedVersion: "2" }, { proof: "00000000" }, { reason: "00000000" }]) {
    expect(() =>
      transactions(client).submit({ ...correction, input: { ...request, ...patch } }),
    ).toThrow();
  }
  expect(client.request).not.toHaveBeenCalled();
  expect(transactions(client).current()).toBeUndefined();
});

test("冲正查证拒绝错件、混合代际、借贷歧义或缺失分录，留原号直到完整回执返回", async () => {
  const client = access();
  pending(client.profile, "operations").reserve(operationId, "cash-reversal");
  const gateway = transactions(client),
    bad = "J-CASH-9";
  const mismatch = [
    { ...modern, current: undefined },
    { ...legacy, audit: { ...legacy.audit, oldValue: "3" } },
    { ...legacy, audit: { ...legacy.audit, newValue: "1" } },
    { ...modern, audit: legacy.audit },
    { ...modern, current: null },
    { ...modern, journal: undefined },
    { ...modern, journal: undefined, current: { ...modern.current, kind: "TRANSFER" } },
    {
      ...modern,
      journal: { ...modern.journal, reverses: "" },
      audit: { ...modern.audit, kind: "CASH_REGISTER" },
    },
    { ...legacy, journal: { ...legacy.journal, id: original.id } },
    { ...legacy, journal: { ...legacy.journal, id: "J-3" } },
    {
      ...modern,
      audit: { ...modern.audit, actor: "P2" },
      journal: { ...modern.journal, actor: "P2" },
    },
    {
      ...modern,
      audit: { ...modern.audit, reason: "00000000" },
      journal: { ...modern.journal, reason: "00000000" },
    },
    ...[{ kind: "TRANSFER" }, { status: "POSTED" }, { reverses: bad }, { journalId: bad }].map(
      (p) => ({ ...modern, current: { ...modern.current, ...p } }),
    ),
    ...[
      { version: "1" },
      { currency: "JPY" },
      { reason: "错位" },
      { actor: "P2" },
      { section: "risk" },
      { kind: "CASH_REGISTER" },
      { resourceId: bad },
      { operationId: "other" },
      { oldValue: "UNPOSTED" },
      { newValue: "POSTED" },
    ].map((p) => ({ ...modern, audit: { ...modern.audit, ...p } })),
    ...[
      { id: bad },
      { reverses: bad },
      { actor: "P2" },
      { operationId: "other" },
      { version: "2" },
      { source: "broken/source" },
      { debit: " " },
      { credit: " " },
      { debit: original.debit },
      { proof: "00000000" },
      { reason: "错位" },
      { asset: "EUR" },
    ].map((p) => ({ ...modern, journal: { ...modern.journal, ...p } })),
  ];
  for (const [index, response] of mismatch.entries()) {
    client.request.mockResolvedValueOnce(reply(response));
    expect((await gateway.inspect(signal)).kind, String(index)).toBe("unknown");
    expect(gateway.current()).toEqual({ operationId, page: "cash-reversal" });
  }
  client.request.mockResolvedValueOnce(reply(legacy));
  expect(await gateway.inspect(signal)).toMatchObject({ kind: "saved", resource: original.source });
  expect(
    client.request.mock.calls.every(
      ([path, input]) => path === `/operations/${operationId}` && input?.body === undefined,
    ),
  ).toBe(true);
  expect(gateway.current()).toBeUndefined();
});

test.each([false, true])(
  "收付历史页核实新版反向凭证并自动重读，是否先断开 %s",
  async (interrupted) => {
    const client = access();
    let receipt: ReturnType<typeof managed> | undefined;
    client.request.mockImplementation(async (path, input) => {
      if (path === "/context") return reply(policyContext);
      if (path === "/cash-events") {
        if (!receipt) return reply(statement);
        // Another source can sort ahead of this one while the write is in flight.
        const unrelated = sample.cashPage.sources.map((row) => ({
          ...row,
          related: "",
          correction: "",
        }));
        return reply({
          ...statement,
          sources: [...unrelated, ...statement.sources],
          journal: [original, receipt.journal],
        });
      }
      if (path === "/reversals") {
        const command = JSON.parse(input?.body ?? "{}");
        receipt = managed(command.operationId);
        if (interrupted) throw Error("断线");
        return reply(receipt);
      }
      if (receipt && path === `/operations/${receipt.operationId}`) return reply(receipt);
      throw Error("未知请求");
    });
    const view = render(<Operations access={client} />);
    fireEvent.change(await screen.findByLabelText("核对冲回凭据编号"), {
      target: { value: proof },
    });
    fireEvent.change(screen.getByLabelText("操作原因"), { target: { value: reason } });
    fireEvent.click(screen.getByRole("button", { name: "复核冲正" }));
    expect(screen.getByText("冲正借方").nextElementSibling).toHaveTextContent(original.credit);
    expect(screen.getByText("冲正贷方").nextElementSibling).toHaveTextContent(original.debit);
    fireEvent.click(screen.getByRole("button", { name: "确认冲正" }));
    if (interrupted) {
      await screen.findByText("操作结果待核实");
      view.unmount();
      render(<Operations access={client} />);
      fireEvent.click(await screen.findByRole("button", { name: "查询原操作" }));
    }
    expect(await screen.findByText(/已核实操作回执/)).toBeVisible();
    expect(await screen.findByText(/反向凭证.*J-CASH-7/)).toBeVisible();
    expect(screen.queryByText("查询原操作")).toBeNull();
    expect(screen.queryByText("复核冲正")).toBeNull();
    expect(transactions(client).current()).toBeUndefined();
    const calls = client.request.mock.calls;
    expect(calls.filter(([path]) => path === "/cash-events")).toHaveLength(2);
    expect(calls.filter(([path]) => path.startsWith("/operations/"))).toHaveLength(
      interrupted ? 1 : 0,
    );
    expect(calls.filter(([, input]) => input?.body)).toHaveLength(1);
  },
);

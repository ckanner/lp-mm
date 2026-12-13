import { webcrypto } from "node:crypto";
import * as w from "@lpmm/contracts/books";
import { changed, read } from "@lpmm/contracts/operations";
import { pending } from "@lpmm/session/pending";
import { businessTime } from "@lpmm/ui/BusinessTime";
import { afterEach, expect, test, vi } from "vitest";
import {
  cash,
  context,
  corrected,
  csv,
  exported,
  grants,
  operationId,
  proof,
  reason,
  reversal,
} from "../../../../test/bookExamples";
import sample from "../../../../test/fixtures/books.json";
import {
  type Correction,
  type ExportCommand,
  eligible,
  materialize,
  prepareCorrection,
  prepareExport,
  verifyCorrection,
  verifyExport,
} from "../../src/live/bookActions";
import {
  bookReference,
  checkBalances,
  checkJournal,
  checkJournals,
  filters,
} from "../../src/live/books";
import { menu, pageId } from "../../src/live/navigation";
import { transactions } from "../../src/live/transactions";
import { operator, reply } from "../operator";

afterEach(() => {
  sessionStorage.clear();
  vi.unstubAllGlobals();
});
const clock = businessTime(context.zone);
const actor = (missing = "", reader = false) =>
  operator({
    organization: "issuer",
    grants: [...grants, "OPS_CONTEXT"].filter((grant) => grant !== missing),
    role: reader ? "ops-reader" : "operator",
  });
const correction: Correction = { kind: "correct", row: w.journal(cash), input: { reason, proof } };
const command: ExportCommand = {
  kind: "export",
  filter: { tab: "settlement" },
  snapshot: sample.settlement.snapshot,
  zone: context.zone,
  asOf: sample.settlement.asOf,
};
const action = (value: unknown) => verifyCorrection(JSON.stringify(value), correction);
test("流水按法人和账户双全域读，登记冲正、导出和原始号分权", () => {
  const read = actor("", true);
  expect(menu(read).map(pageId)).toEqual(expect.arrayContaining(["journals", "balances"]));
  expect(eligible(read, correction.row)).toBe(false);
  expect(eligible(actor(), correction.row)).toBe(true);
  expect(eligible(actor(), w.journal(corrected))).toBe(false);
  for (const missing of grants.concat("OPS_CONTEXT")) {
    const user = actor(missing),
      routes = menu(user).map(pageId);
    if (["OPS_ALL_ACCOUNTS", "OPS_ALL_PARTIES", "OPS_CONTEXT", "BALANCE_READ"].includes(missing)) {
      expect(routes).not.toContain("balances");
      expect(() => prepareExport(user, operationId, command)).toThrow();
    }
    if (["OPS_ALL_ACCOUNTS", "OPS_ALL_PARTIES", "OPS_CONTEXT", "JOURNAL_READ"].includes(missing))
      expect(routes).not.toContain("journals");
    if (!missing.startsWith("BALANCE_"))
      expect(() => prepareCorrection(user, operationId, correction)).toThrow();
  }
  for (const user of [read, actor("BALANCE_EXPORT")])
    expect(() => transactions(user).submit(command, operationId)).toThrow();
  expect(() =>
    prepareCorrection(actor(), operationId, { ...correction, input: { reason, proof: "*" } }),
  ).toThrow();
});
test("账务筛选核对时区、时段、编号、原客户和场所，禁止跨主体猜单", () => {
  const range = { from: "2026-12-12T08:00", until: "2026-12-12T09:30" };
  expect(
    filters({ ...range, ledgerKey: "J:A/B", currency: " USD ", kind: "FEE", party: "" }, clock),
  ).toEqual({
    from: "2026-12-12T00:00:00.000Z",
    until: "2026-12-12T01:30:00.000Z",
    ledgerKey: "J:A/B",
    currency: "USD",
    kind: "FEE",
  });
  for (const [kind, key] of [
    ["JOURNAL", "J-5"],
    ["JOURNAL", "J-CASH-6"],
    ["HEDGE", "H-9"],
    ["ORDER", "O1"],
    ["OPERATION", "fund"],
    ["CLIENT_ORDER", "source-1"],
  ] as const)
    expect(bookReference(kind, key, "client")).toBe(true);
  const client = { referenceType: "CLIENT_ORDER", reference: "order-id", party: "client" };
  expect(filters(client, clock)).toEqual(client);
  for (const input of [
    { ...range, until: range.from },
    { from: "2026-02-29T09:00" },
    { from: "1900-01-01T12:00" },
    { party: "client", venue: "alpha" },
    { party: "." },
    { venue: "-" },
    { currency: "usdt" },
    { ledgerKey: "#" },
    { kind: "bad" },
    { ...client, party: "" },
    { referenceType: "ORDER" },
    { reference: "O1" },
    { referenceType: "JOURNAL", reference: "J-0" },
    { referenceType: "unknown", reference: "abc" },
    { referenceType: "ORDER", reference: "O9223372036854775808" },
  ])
    expect(filters(input, clock)).toBeUndefined();
});
test("动作按币种严格配平，借贷符号、来源、冲正链与筛选上下文不允许错配", () => {
  const user = actor(),
    journal = sample.journal;
  checkJournals(read(w.journals, JSON.stringify(sample.journals)), {}, user, clock);
  expect(checkJournal(w.journal(journal), user)).toEqual(["BTC", "USDT"]);
  checkJournal(w.journal(sample.cashJournal), user);
  checkJournal(w.journal(corrected), user);
  const back = {
    ...cash,
    kind: "REVERSAL",
    id: "J-CASH-8",
    source: "CORRECTION",
    reverses: cash.id,
    reversible: false,
    blockedReason: "REVERSAL",
  };
  checkJournal(w.journal(back), user);
  for (const bad of [
    { ...back, reverses: back.id },
    { ...back, reverses: "" },
    { ...back, blockedReason: "UNSUPPORTED" },
    { ...cash, source: "LEDGER" },
    { ...cash, status: "REVERSED" },
    { ...cash, version: "2" },
    { ...cash, blockedReason: "FORBIDDEN" },
    { ...cash, reversible: false, blockedReason: "REVERSAL" },
    { ...corrected, reversedBy: cash.id },
    { ...corrected, blockedReason: "ALLOCATED" },
    { ...journal, blockedReason: "", reversible: true },
    { ...journal, id: "J-0" },
    { ...journal, kind: "invalid" },
    { ...journal, bank: "123" },
    { ...journal, links: journal.links.concat(journal.links) },
    { ...journal, entries: [] },
    { ...cash, entries: cash.entries.map((e) => ({ ...e, side: e.side === "D" ? "C" : "D" })) },
    ...[
      { amount: "0" },
      { side: "C" },
      { currency: "EUR" },
      { amount: "0.080000000000000001" },
    ].map((p) => ({
      ...journal,
      entries: journal.entries.map((entry, i) => (i ? entry : { ...entry, ...p })),
    })),
  ])
    expect(() => checkJournal(w.journal(bad), user)).toThrow();
  expect(() => checkJournal(w.journal(cash), actor("", true))).toThrow();
  const inspect = (patch: object, query: Record<string, string> = {}) =>
    checkJournals(
      w.journals({ ...sample.journals, items: [journal], ...patch }),
      query,
      user,
      clock,
    );
  inspect(
    {},
    {
      ledgerKey: "desk",
      currency: "BTC",
      from: journal.at,
      until: sample.journals.asOf,
      kind: "VENUE_FILL",
    },
  );
  for (const patch of [
    { entity: "other" },
    { zone: "UTC" },
    { items: [journal, journal] },
    { items: sample.journals.items.toReversed() },
    { asOf: "2025-01-01T00:00:00.000Z" },
  ])
    expect(() => inspect(patch)).toThrow();
  for (const query of [
    { currency: "JPY" },
    { ledgerKey: "expense", currency: "BTC" },
    { kind: "DEPOSIT" },
    { until: journal.at },
    { from: sample.journals.asOf },
  ])
    expect(() => inspect({}, query)).toThrow();
});
test("三页签按快照绑定，零限额、账龄、单侧试算不能伪造可释放额度", () => {
  const user = actor(),
    book = sample.settlement;
  const validate = (value: unknown, tab: string, patch: Record<string, string> = {}) =>
    checkBalances(w.balances(value), { tab, ...patch }, user, clock);
  for (const page of [sample.balances, book, sample.settlementPartial, sample.fees])
    validate(page, page.tab);
  const row = sample.settlementPartial.items[1];
  const testRow = (patch: object) =>
    validate({ ...sample.settlementPartial, items: [{ ...row, ...patch }] }, "settlement");
  testRow({ limit: "0", utilizationPct: null });
  testRow({ used: "1", limit: "20000", utilizationPct: "0" });
  testRow({ used: "3", limit: "20000", utilizationPct: "0.02" });
  testRow({ openIn: "0", oldestAt: null, ageDays: null });
  testRow({
    shadowRelease: null,
    shadowState: "UNAVAILABLE",
    used: null,
    limitAsset: "",
    limit: null,
    utilizationPct: null,
  });
  for (const patch of [
    { party: "" },
    { oldestAt: null },
    { ageDays: null },
    { ageDays: "1" },
    { openIn: null },
    { shadowRelease: null },
    { unallocated: "1" },
    { limit: null },
    { limitAsset: "" },
    { limit: "0" },
    { utilizationPct: "1.76" },
    { used: null },
    { shadowState: "NONE" },
    { oldestAt: "2027-01-01T00:00:00.000Z" },
  ])
    expect(() => testRow(patch)).toThrow();
  for (const patch of [
    { entity: "other" },
    { zone: "UTC" },
    { tab: "fees" },
    { tab: "fees", items: [] },
    { snapshot: "bad" },
    { items: sample.fees.items },
    { items: [{ ...book.items[2], category: "MARGIN" }] },
  ])
    expect(() => validate({ ...book, ...patch }, "settlement")).toThrow();
  expect(() => validate(book, "settlement", { currency: "JPY" })).toThrow();
  for (const patch of [
    { ledgerKey: "" },
    { openIn: "0" },
    { day: "2026-02-29" },
    { kind: "BROKER" },
  ])
    expect(() =>
      validate(
        { ...sample.balances, items: [{ ...sample.balances.items[0], ...patch }] },
        "balances",
      ),
    ).toThrow();
  expect(() =>
    validate({ ...sample.fees, items: [{ ...sample.fees.items[0], day: "" }] }, "fees"),
  ).toThrow();
});
test("冲正回单同时支持历史单腿与完整多腿，不得跨原动作或回执", () => {
  action(reversal);
  const multi = {
    ...reversal,
    journal: undefined,
    current: { ...reversal.current, kind: "TRANSFER" },
  };
  verifyCorrection(JSON.stringify(multi));
  const legacy = {
    ...reversal,
    current: undefined,
    audit: { ...reversal.audit, oldValue: "50", newValue: "0" },
  };
  action(legacy);
  for (const bad of [
    multi,
    { ...reversal, current: { ...reversal.current, kind: "DELIVERY" } },
    { ...reversal, journal: undefined },
    {
      ...reversal,
      audit: { ...reversal.audit, reason: "不同" },
      journal: { ...reversal.journal, reason: "不同" },
    },
    { ...legacy, journal: undefined },
    { ...legacy, audit: { ...legacy.audit, oldValue: "0" } },
    ...[
      { resourceId: "J-CASH-5" },
      { resourceId: "J-6" },
      { kind: "CASH_REGISTER" },
      { newValue: "POSTED" },
      { reason: "不同" },
    ].map((p) => ({ ...reversal, audit: { ...reversal.audit, ...p } })),
    ...[
      { status: "POSTED" },
      { journalId: cash.id },
      { journalId: "J-CASH-72" },
      { reverses: "other" },
    ].map((p) => ({ ...reversal, current: { ...reversal.current, ...p } })),
    ...[{ actor: "other" }, { operationId: "other" }, { proof: "x" }, { reverses: "J-CASH-1" }].map(
      (p) => ({ ...reversal, journal: { ...reversal.journal, ...p } }),
    ),
  ])
    expect(() => action(bad)).toThrow();
});
test("冲正逐笔反向核对原分录，旧版客户回执不抵其他业务", () => {
  const legacy = {
    ...reversal,
    current: undefined,
    audit: { ...reversal.audit, oldValue: "50", newValue: "0" },
  };
  const { entries } = cash;
  const transfer: Correction = { ...correction, row: w.journal({ ...cash, kind: "TRANSFER" }) };
  const multi = {
    ...reversal,
    journal: undefined,
    current: { ...reversal.current, kind: "TRANSFER" },
  };
  verifyCorrection(JSON.stringify(multi), transfer);
  expect(() => verifyCorrection(JSON.stringify(legacy), transfer)).toThrow();
  for (const base of [reversal, legacy]) {
    const read = (entries: unknown) =>
      verifyCorrection(JSON.stringify(base), {
        ...correction,
        row: w.journal({ ...cash, entries }),
      });
    read([...entries].reverse().map((row) => ({ ...row, amount: row.amount + ".00" })));
    expect(() => read([...entries, ...entries])).toThrow();
    expect(() =>
      read(entries.map((e) => (e.side === "C" ? { ...e, amount: "150" } : e))),
    ).toThrow();
    for (const side of ["C", "D"]) {
      expect(() => read(entries.map((e) => ({ ...e, side })))).toThrow();
    }
    for (const index of [0, 1]) {
      for (const change of [
        { currency: "JPY" },
        { ledgerKey: "other" },
        { amount: index ? "-51" : "51" },
      ])
        expect(() =>
          read(entries.map((e, i) => (i === index ? { ...e, ...change } : e))),
        ).toThrow();
    }
    for (const [journal, audit] of [
      [{ amount: "51" }, base.current ? {} : { oldValue: "51" }],
      [{ asset: "JPY" }, { currency: "JPY" }],
      [{ debit: reversal.journal.credit, credit: reversal.journal.debit }, {}],
    ] as const) {
      expect(() =>
        action({
          ...base,
          journal: { ...base.journal, ...journal },
          audit: { ...base.audit, ...audit },
        }),
      ).toThrow();
    }
  }
});
test("流水更正首次及原号重查都拒绝错金额，查空也不解除待查", async () => {
  const access = actor(),
    api = transactions(access);
  const bad = { ...reversal, journal: { ...reversal.journal, amount: "51" } };
  access.request
    .mockResolvedValueOnce(reply(bad))
    .mockResolvedValueOnce(reply(bad))
    .mockResolvedValueOnce(reply({ code: "NOT_FOUND", operationId }, 404))
    .mockResolvedValueOnce(reply(reversal));
  expect((await api.submit(correction, operationId)).kind).toBe("unknown");
  const again = transactions(access),
    signal = new AbortController().signal;
  expect((await again.inspect(signal)).kind).toBe("unknown");
  expect((await again.inspect(signal)).kind).toBe("unknown");
  expect(again.current()).toEqual({ operationId, page: "journals" });
  expect((await again.inspect(signal)).kind).toBe("saved");
  expect(again.current()).toBeUndefined();
});
test("流水冲正重新登录只读原号，不能拿审计与币种不符的回执解锁", async () => {
  const first = actor();
  first.request.mockRejectedValueOnce(Error());
  expect((await transactions(first).submit(correction, operationId)).kind).toBe("unknown");
  expect(Object.values(sessionStorage)).toEqual([JSON.stringify([operationId, "journals"])]);
  const renewed = actor();
  const api = transactions(renewed),
    signal = new AbortController().signal;
  renewed.request
    .mockResolvedValueOnce(
      reply({
        ...reversal,
        journal: { ...reversal.journal, asset: "JPY" },
      }),
    )
    .mockResolvedValueOnce(reply(reversal));
  expect((await api.inspect(signal)).kind).toBe("unknown");
  expect((await api.inspect(signal)).kind).toBe("saved");
  expect(renewed.request.mock.calls.map(([path]) => path)).toEqual([
    `/operations/${operationId}`,
    `/operations/${operationId}`,
  ]);
});
test("原冲正回执待查只使用当前主体的原操作号，跨操作回执不得解除", async () => {
  const access = actor(),
    api = transactions(access);
  access.request
    .mockRejectedValueOnce(Error())
    .mockResolvedValueOnce(
      reply({ ...reversal, audit: { ...reversal.audit, operationId: "other" } }),
    )
    .mockResolvedValueOnce(reply(reversal));
  expect((await api.submit(correction, operationId)).kind).toBe("unknown");
  expect((await api.inspect(new AbortController().signal)).kind).toBe("unknown");
  expect(api.current()).toEqual({ operationId, page: "journals" });
  expect(await api.inspect(new AbortController().signal)).toMatchObject({
    kind: "saved",
    resource: cash.id,
  });
  expect(access.request.mock.calls.map(([path]) => path)).toEqual([
    "/reversals",
    `/operations/${operationId}`,
    `/operations/${operationId}`,
  ]);
  expect(api.current()).toBeUndefined();
});
test("导出请求只带原筛选及快照，原号查询不重发文件", async () => {
  const user = actor(),
    api = transactions(user);
  expect(JSON.parse(prepareExport(user, operationId, command).body)).toEqual({
    operationId,
    tab: "settlement",
    snapshot: command.snapshot,
  });
  for (const filter of [
    { tab: "balances", venue: "desk" },
    { tab: "fees", from: context.asOf, until: context.asOf },
    { tab: "settlement", venue: "alpha", party: "client" },
    { tab: "fees", cursor: "x" },
    { tab: "settlement", category: "BANK" },
  ])
    expect(() => prepareExport(user, operationId, { ...command, filter })).toThrow();
  const result = exported("settlement", operationId);
  const verify = (data: unknown) => verifyExport(JSON.stringify(data), command);
  verify(result);
  verify({ receipt: result.receipt });
  for (const patch of [
    { kind: "EXPORT" },
    { section: "cash" },
    { newValue: "bad" },
    { version: "2" },
    { resourceId: "fees" },
  ])
    expect(() =>
      verify({
        ...result,
        receipt: { ...result.receipt, audit: { ...result.receipt.audit, ...patch } },
      }),
    ).toThrow();
  for (const patch of [
    { filename: "../x" },
    { filename: "lp-mm-fees.csv" },
    { sha256: "a".repeat(64) },
    { rows: -1 },
    { rows: 1.2 },
    { data: "" },
    { data: "a".repeat(11184813) },
  ])
    expect(() => verify({ ...result, download: { ...result.download, ...patch } })).toThrow();
  const raw = JSON.stringify(result);
  expect(() => w.readExport(raw.replace('"rows":', '"r\\u006fws":1,"rows":'))).toThrow();
  expect(() => read(changed, raw.padEnd(65537))).toThrow();
  expect(() => w.readExport(raw.padEnd(12582913))).toThrow();
  expect(
    w.readExport(raw.padEnd(12582912 - (new TextEncoder().encode(raw).length - raw.length)))
      .download?.filename,
  ).toBe("lp-mm-settlement.csv");
  user.request.mockRejectedValueOnce(Error()).mockResolvedValueOnce(reply(result.receipt));
  expect((await api.submit(command, operationId)).kind).toBe("unknown");
  expect(pending(user.profile, "operations").read()?.operationId).toBe(operationId);
  expect(await api.inspect(new AbortController().signal)).toMatchObject({
    kind: "saved",
    resource: "settlement",
    message: expect.stringContaining("首次响应"),
  });
  expect(user.request.mock.calls[1]?.[0]).toBe(`/operations/${operationId}`);
  user.request.mockResolvedValueOnce(reply({ receipt: result.receipt }));
  expect((await api.submit(command, operationId)).kind).toBe("saved");
});
test("CSV 仅接受标准 Base64、Go 原始摘要、限定主体与受保护文本，异常保留原申请", async () => {
  vi.stubGlobal("crypto", webcrypto);
  for (const tab of ["balances", "fees", "settlement"] as const) {
    const file = w.file(exported(tab, operationId).download);
    expect(file.sha256).toBe(sample[`${tab}Export` as const].sha256);
    const result = await materialize(
      file,
      { ...command, filter: { tab }, asOf: sample[tab].asOf },
      "issuer",
    );
    expect(result.name).toBe(`lp-mm-${tab}.csv`);
  }
  const file = w.file(exported("settlement", operationId).download),
    body = csv("settlement");
  for (const malformed of [
    body.slice(1),
    body.slice(0, -2),
    body.replace("entity", "field"),
    body.replace("'issuer", "=1+1"),
    body.replace("issuer", "other"),
    body.replace("'BTC", "'BTC,123"),
  ]) {
    const entry = w.file(exported("settlement", operationId, "OP-1", malformed).download);
    await expect(materialize(entry, command, "issuer")).rejects.toThrow();
  }
  for (const patch of [
    { data: `${file.data}\n` },
    { data: btoa("a".repeat(8388609)) },
    { sha256: "1".repeat(64) },
    { rows: 20 },
  ])
    await expect(materialize({ ...file, ...patch }, command, "issuer")).rejects.toThrow();
  await expect(
    materialize(file, { ...command, filter: { tab: "settlement", currency: "EUR" } }, "issuer"),
  ).rejects.toThrow();
  const user = actor(),
    api = transactions(user);
  const envelope = exported("settlement", operationId);
  user.request.mockResolvedValueOnce(
    reply({ ...envelope, download: { ...file, data: btoa("spoof") } }),
  );
  expect((await api.submit(command, operationId)).kind).toBe("unknown");
  expect(api.current()?.operationId).toBe(operationId);
});

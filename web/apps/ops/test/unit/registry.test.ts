import { auditLog } from "@lpmm/contracts/operations";
import * as w from "@lpmm/contracts/registry";
import { afterEach, expect, test } from "vitest";
import ops from "../../../../test/fixtures/operations-new.json";
import fixture from "../../../../test/fixtures/registry.json";
import { dimensions } from "../../src/live/Accounts";
import { menu } from "../../src/live/navigation";
import { activeCodes } from "../../src/live/RegistryControls";
import {
  checkAccounts,
  checkCodes,
  checkExternals,
  partyAllowed,
  type Registration,
  registration,
  validAlias,
  validBank,
  validDictionary,
  validDimensions,
  validObjectId,
  validReference,
  verifyRegistration,
} from "../../src/live/registry";
import { transactions } from "../../src/live/transactions";
import { operator, reply } from "../operator";
import {
  access,
  account,
  bank,
  beneficiary,
  edit,
  entity,
  first,
  receipt,
  rights,
  venue,
} from "../registrySample";

afterEach(() => sessionStorage.clear());
const data = w.dictionaries(fixture.dictionaries);
const ext = w.externals(fixture.externals);
const ledgers = w.accounts(fixture.accounts);
const ledger = w.account(fixture.accounts.items[0]);
const create = {
  kind: "registry",
  page: "dictionaries",
  input: { ...edit, action: "CREATE", kind: "VENUE", code: "new", name: "测试" },
} as const;
const open = {
  kind: "registry",
  page: "accounts",
  row: account,
  input: { ...edit, ...dimensions(account), action: "CREATE" },
} as const;
const alias = {
  kind: "registry",
  page: "externals",
  input: {
    ...edit,
    action: "CREATE" as const,
    kind: "CEX" as const,
    name: "演练",
    id: "account-1",
    provider: "spot",
    accountAlias: "demo",
    assets: ["BTC"],
  },
} satisfies Registration;
const show = {
  kind: "registry",
  page: "externals",
  row: bank,
  input: { ...edit, id: bank.id, expectedVersion: "1", action: "REVEAL", target: "EXTERNAL" },
} as const;
const stop = {
  kind: "registry",
  page: "externals",
  row: venue,
  input: { ...edit, id: venue.id, expectedVersion: "1", action: "DISABLE" },
} as const;
const expectFailure = (fn: () => unknown) => expect(fn).toThrow();

test("字典、外部与账本只在有业务时区及读取授权时显示，管理写逐项隔离", () => {
  const limited = access(["OPS_CONTEXT", "REGISTRY_READ"]);
  expect(menu(limited).map((row) => row.tool)).toEqual(["dictionaries", "externals", "accounts"]);
  for (const grant of ["REGISTRY_READ", "OPS_CONTEXT"]) expect(menu(access([grant]))).toEqual([]);
  for (const cmd of [open, create, alias, show, stop]) {
    const request = registration(access(), "entry", cmd);
    for (const target of [
      limited,
      operator({ role: "ops-reader", grants: rights, organization: entity }),
      access(rights.filter((g) => g !== request.grant)),
    ]) {
      expectFailure(() => transactions(target).submit(cmd));
      expect(target.request).not.toHaveBeenCalled();
    }
  }
});
test("字典项编码、渠道、币种、状态及显示名与已授权筛选一致", () => {
  checkCodes(data, entity, {});
  const page = {
    ...data,
    items: data.items.filter((row) => row.kind === "CURRENCY" && row.code === "BTC"),
  };
  checkCodes(page, entity, { kind: "CURRENCY", status: "ACTIVE", id: "BTC" });
  for (const filter of [{ kind: "VENUE" }, { id: "USD" }, { status: "DISABLED" }])
    expectFailure(() => checkCodes(page, entity, filter));
  for (const patch of [
    { kind: "CHANNEL" },
    { channelType: "BANK" },
    { kind: "ENTITY" },
    { kind: "CHANNEL", channelType: "CHAIN" },
    { kind: "CURRENCY", code: "btc" },
  ]) {
    expectFailure(() =>
      checkCodes(w.dictionaries({ ...page, items: [{ ...page.items[0], ...patch }] }), entity, {}),
    );
  }
  expectFailure(() => checkCodes(page, "other", {}));
  expectFailure(() => checkCodes(data, "other", {}));
  expectFailure(() => checkCodes({ ...data, items: [...data.items, ...data.items] }, entity, {}));
  expect(validDictionary("CHANNEL", "ETHEREUM", entity, "CHAIN")).toBe(true);
  expect(validDictionary("VENUE", "", entity)).toBe(false);
  for (const code of ["?", "a".repeat(65)])
    expectFailure(() => w.dictionary({ ...data.items[0], code }));
  for (const name of [" ", "7".repeat(8), "q".repeat(121), "x\ny", " trailing"])
    expect(w.safeName(name)).toBe(false);
  expect(w.safeName("对手方")).toBe(true);
});
test("只使用启用字典页，整组查不全、条目重复、循环游标与取消均不可继续", async () => {
  const client = access(),
    query = new AbortController();
  const load = () => activeCodes(client, query.signal);
  const first = {
    ...data,
    asOf: "2026-12-12T13:01:00.000Z",
    items: data.items.slice(0, 1),
    nextCursor: "abc",
  };
  client.request
    .mockResolvedValueOnce(reply(first))
    .mockResolvedValueOnce(reply({ ...data, items: data.items.slice(1) }));
  expect(await load()).toEqual({ entries: data.items, reads: [first.asOf, data.asOf] });
  expect(client.request.mock.calls[1]?.[1]?.query?.toString()).toBe(
    "status=ACTIVE&limit=100&cursor=abc",
  );
  for (const page of [first, { ...first, nextCursor: "" }, { ...first, nextCursor: "bad " }]) {
    client.request.mockResolvedValueOnce(reply(first)).mockResolvedValueOnce(reply(page));
    await expect(load()).rejects.toThrow();
  }
  client.request.mockResolvedValueOnce(reply({}, 403));
  await expect(load()).rejects.toThrow();
  query.abort();
  client.request.mockResolvedValueOnce(reply(data));
  expect(await load()).toBeUndefined();
});
test("同一账本键的不同币种保留两行，拒绝错类别、错过滤、无效微秒及意外字段", () => {
  checkAccounts(ledgers, entity, { kind: "BANK", id: ledger.ledgerKey });
  checkAccounts({ ...ledgers, items: [ledger] }, entity, { currency: "USD" });
  for (const field of [{ kind: "FEE" }, { id: "other" }, { currency: "JPY" }])
    expectFailure(() => checkAccounts(ledgers, entity, field));
  for (const patch of [
    { category: "FEE" },
    { updatedAt: "2026-02-30T00:00:00.123456Z" },
    { updatedAt: "2026-02-28T00:00:00.123Z" },
    { balance: 0 },
    { number: beneficiary.number },
  ]) {
    expectFailure(() =>
      checkAccounts(w.accounts({ ...ledgers, items: [{ ...ledger, ...patch }] }), entity, {}),
    );
  }
});
test("外部账户关联合同要求法人、归属、币种、别名、状态、经纪商配对和掩码", () => {
  checkExternals(ext, entity, {});
  const validate = (rows: unknown[], filter: Record<string, string> = {}) =>
    checkExternals(w.externals({ ...ext, items: rows }), entity, filter);
  validate([bank], { search: "REGION", kind: "BANK", id: bank.id });
  validate([venue], { search: "V" });
  for (const filter of [{ id: "no" }, { kind: "BROKER" }, { search: "xxx" }])
    expectFailure(() => validate([bank], filter));
  for (const patch of [
    { bank: undefined },
    { bank: { ...bank.bank, number: beneficiary.number } },
    { bank: { ...bank.bank, last4: "123" } },
    { accounts: [] },
    { accountAlias: "7".repeat(8) },
    { kind: "CEX" },
  ]) {
    expectFailure(() => validate([{ ...bank, ...patch }]));
  }
  for (const patch of [
    { owner: "other" },
    { subaccount: "other" },
    { externalId: "other" },
    { status: "DISABLED" },
    { currency: "BTC" },
    { category: "VENUE", role: "VENUE" },
  ]) {
    // Keep the bank label consistent with the patched fields. Decode
    // outside expectFailure so a wire-format rejection cannot satisfy
    // an ownership, alias, status or currency assertion.
    const row = { ...ledger, ...patch };
    const name = [row.role, row.owner, row.subaccount, row.currency].join(" / ");
    const page = w.externals({ ...ext, items: [{ ...bank, accounts: [{ ...row, name }] }] });
    expectFailure(() => checkExternals(page, entity, {}));
  }
  const position = {
    ...ledger,
    role: "BROKER_POSITION",
    category: "BROKER",
    subaccount: "bank1.position",
  };
  const margin = {
    ...position,
    ledgerKey: "A-2",
    role: "BROKER_MARGIN",
    subaccount: "bank1.margin",
  };
  const broker = { ...bank, kind: "BROKER", bank: undefined, accounts: [position, margin] };
  validate([broker]);
  expectFailure(() => validate([{ ...broker, accounts: [position] }]));
  expectFailure(() =>
    validate([{ ...broker, accounts: [position, { ...position, ledgerKey: "A-3" }] }]),
  );
});
test("机构权限与手工账户维度不能越过关联自动建户，预览后不能替换任一字段", () => {
  const restricted = access(["OPS_ALL_ACCOUNTS"]);
  expect(partyAllowed(restricted, "client")).toBe(true);
  expect(partyAllowed(restricted, "unassigned")).toBe(false);
  expect(partyAllowed(access(), "other")).toBe(true);
  const client = {
    ...dimensions(account),
    role: "CLIENT" as const,
    owner: "client",
    subaccount: "SETTLEMENT",
  };
  expect(validDimensions(restricted, client)).toBe(true);
  for (const patch of [{ owner: " " }, { owner: "unknown" }, { subaccount: "FEE" }])
    expect(validDimensions(restricted, { ...client, ...patch })).toBe(false);
  expect(validDimensions(access(["OPS_ALL_PARTIES"]), client)).toBe(false);
  expect(validDimensions(restricted, account)).toBe(false);
  expect(validDimensions(access(), account)).toBe(true);
  for (const patch of [
    { role: "BANK" as const },
    { subaccount: "8".repeat(8) },
    { subaccount: "?" },
    { currency: "btc" },
    { owner: "another" },
  ])
    expect(validDimensions(access(), { ...account, ...patch })).toBe(false);
  for (const patch of [
    { role: "TRADING" },
    { subaccount: "changed" },
    { currency: "JPY" },
    { owner: "another" },
    { status: "ACTIVE" },
    { balance: "1" },
  ])
    expectFailure(() =>
      registration(access(), "entry", { ...open, row: { ...account, ...patch } } as Registration),
    );
});
test("字典与外部写严格限定版本及字段，禁止全号混入证据、重复资产和多余凭据", () => {
  const invoke = (cmd: Registration, patch: object) =>
    registration(access(), "entry", { ...cmd, input: { ...cmd.input, ...patch } } as Registration);
  for (const patch of [
    { code: "bad code" },
    { kind: "CHANNEL" },
    { kind: "ENTITY" },
    { kind: "CHANNEL", channelType: "CHAIN" },
    { channelType: "BANK" },
    { name: undefined },
    { expectedVersion: "1" },
    { proof: "8".repeat(10) },
    { reason: "8".repeat(12) },
    { apiKey: "blocked" },
  ])
    expectFailure(() => invoke(create, patch));
  for (const patch of [
    { assets: [] },
    { assets: ["BTC", "BTC"] },
    { assets: Array(33).fill("BTC") },
    { kind: "BANK" },
    { bank: beneficiary },
    { kind: "BANK", bank: beneficiary },
    { accountAlias: "9".repeat(8) },
    { id: "8".repeat(10) },
  ])
    expectFailure(() => invoke(alias, patch));
  for (const patch of [
    { number: "0".repeat(8) },
    { number: "0" },
    { region: "hk" },
    { holder: "" },
    { bankName: "" },
  ])
    expectFailure(() =>
      invoke(alias, { kind: "BANK", assets: ["USD"], bank: { ...beneficiary, ...patch } }),
    );
  for (const patch of [{ id: "other" }, { expectedVersion: "2" }])
    expectFailure(() => invoke(stop, patch));
  for (const row of [
    undefined,
    { ...venue, status: "DISABLED" },
    { ...venue, accounts: [{ ...ledger, balance: "-1" }] },
  ])
    expectFailure(() => registration(access(), "entry", { ...stop, row } as Registration));
  expectFailure(() =>
    registration(access(), "entry", {
      ...show,
      row: venue,
      input: { ...show.input, id: venue.id },
    }),
  );
  expect(validAlias("")).toBe(false);
  expect(validReference(" ")).toBe(false);
  expect(validObjectId(" ")).toBe(false);
  for (const patch of [
    { number: "0".repeat(8) },
    { number: "bad" },
    { region: "hk" },
    { holder: "" },
    { bankName: "" },
  ])
    expect(validBank({ ...beneficiary, ...patch })).toBe(false);
});
test("银行揭示仅首次本号本资源返回，丢失回执只查曾用申请号，禁止回放明文", async () => {
  const client = access(),
    gateway = transactions(client);
  client.request.mockRejectedValueOnce(Error());
  expect((await gateway.submit(show, "entry")).kind).toBe("unknown");
  expect(Object.values(sessionStorage)).toEqual([JSON.stringify(["entry", "externals"])]);
  const result = first();
  client.request.mockResolvedValueOnce(reply(result)).mockResolvedValueOnce(reply(result.receipt));
  const signal = new AbortController().signal;
  expect((await gateway.inspect(signal)).kind).toBe("unknown");
  expect(await gateway.inspect(signal)).toMatchObject({ kind: "saved" });
  expect(client.request.mock.calls.map(([path]) => path)).toEqual([
    "/bank-reveals",
    "/operations/entry",
    "/operations/entry",
  ]);
  expect(sessionStorage.length).toBe(0);
  expect(
    verifyRegistration(JSON.stringify({ receipt: result.receipt }), "externals", show).disclosure,
  ).toBeUndefined();
  for (const patch of [
    { number: "2".repeat(12) },
    { revealId: "other" },
    { expiresAt: result.receipt.audit.effectiveAt },
  ]) {
    expectFailure(() =>
      verifyRegistration(
        JSON.stringify({ ...result, disclosure: { ...result.disclosure, ...patch } }),
        "externals",
        show,
      ),
    );
  }
  for (const patch of [
    { kind: "EXTERNAL_MANAGE" },
    { section: "accounts" },
    { resourceId: "other" },
    { version: "2" },
  ]) {
    expectFailure(() =>
      verifyRegistration(
        JSON.stringify({
          ...result,
          receipt: { ...result.receipt, audit: { ...result.receipt.audit, ...patch } },
        }),
        "externals",
        show,
      ),
    );
  }
  expectFailure(() =>
    verifyRegistration(JSON.stringify(receipt("accounts", "BANK_REVEAL", "ledger")), "accounts"),
  );
  expectFailure(() =>
    verifyRegistration(
      JSON.stringify(receipt("accounts", "ACCOUNT_MANAGE", "A:USD")),
      "accounts",
      create,
    ),
  );
});

test("账本派生名称按完整维度解码，手工预览、外部绑定与停用历史键保持可追溯", () => {
  const owner = "v".repeat(64),
    subaccount = "a".repeat(64);
  const name = ["VENUE", owner, subaccount, "BTC"].join(" / ");
  const full = {
    ...account,
    role: "VENUE",
    owner,
    subaccount,
    name,
    currency: "BTC",
    category: "VENUE",
  };
  expect(w.preview(full).name).toBe(name);
  const many = {
    ...fixture.accounts.items[0],
    ...full,
    updatedAt: ledger.updatedAt,
    status: "ACTIVE",
    version: "1",
  };
  expect(w.account(many).name).toBe(name);
  expect(
    w.externals({ ...fixture.externals, items: [{ ...venue, accounts: [many] }] }).items[0]
      ?.accounts[0]?.name,
  ).toBe(name);
  expect(() => w.preview({ ...full, name: "X".repeat(229) })).toThrow();
  expect(() => w.preview({ ...full, name: " " })).toThrow();
  expect(() => w.preview({ ...full, name: "a\nb" })).toThrow();
  expect(() => w.external({ ...venue, name })).toThrow();
});

test("历史登记的长数字不能进入名称、银行标识或账本显示名，业务编号和原始凭据保留", () => {
  for (const value of [
    "1234_5678",
    "1234:5678",
    "1234/5678",
    "１２３４.５６７８",
    "١٢٣٤–٥٦٧٨",
    "12 34 56 78",
    "12\u200b345678",
  ]) {
    expect(w.safeRegistryText(value)).toBe(false);
    expectFailure(() => w.external({ ...bank, name: value }));
    expectFailure(() => w.bankView({ ...bank.bank, holder: value }));
    expectFailure(() => w.dictionary({ ...data.items[0], name: value }));
    expectFailure(() =>
      registration(access(), "op", { ...create, input: { ...create.input, reason: value } }),
    );
  }
  expect(w.safeRegistryText("记录 1234/567")).toBe(true);
  expect(w.safeName("旧说明 1234/5678")).toBe(true);
  expect(validBank(beneficiary)).toBe(true);
  const alias = "BR-2026_1213";
  expect(validAlias(alias, false)).toBe(true);
  expect(validAlias(alias, true)).toBe(false);
  expect(validObjectId(alias)).toBe(true);
  expectFailure(() =>
    checkExternals(
      {
        ...ext,
        items: [
          {
            ...bank,
            accountAlias: alias,
            accounts: bank.accounts.map((row) => ({ ...row, subaccount: alias })),
          },
        ],
      },
      entity,
      {},
    ),
  );
  expectFailure(() =>
    w.account({ ...ledger, subaccount: alias, name: `BANK / wire / ${alias} / USD` }),
  );
  expectFailure(() =>
    w.account({ ...ledger, subaccount: "BANK-HIDDEN", name: `BANK / wire / ${alias} / USD` }),
  );
  expect(w.account({ ...ledger, owner: alias, name: `BANK / ${alias} / bank1 / USD` }).owner).toBe(
    alias,
  );
});

test("普通日志与历史回执分资源核对原因和字典值，金额、业务号及旧付款说明可读", () => {
  const value = "批次 1234_5678";
  const saved = receipt("dictionaries", "DICTIONARY_MANAGE", "VENUE:20261213");
  const row = ops.auditLog.items[0];
  const log = (patch: object) => auditLog({ ...ops.auditLog, items: [{ ...row, ...patch }] });
  const received = (patch: object) => w.applied({ ...saved, audit: { ...saved.audit, ...patch } });
  for (const section of ["accounts", "dictionaries", "recipients", "externals"]) {
    expectFailure(() => log({ section, reason: value }));
    expectFailure(() => received({ section, reason: value }));
    expect(received({ section, reason: "原备注含长数字，已隐藏" }).audit.resourceId).toBe(
      "VENUE:20261213",
    );
  }
  for (const patch of [{ oldValue: value }, { newValue: value }]) {
    expectFailure(() => log({ section: "dictionaries", ...patch }));
    expectFailure(() => received(patch));
  }
  expect(
    log({ section: "settings", oldValue: "12345678.123", newValue: "87654321" }).items[0]?.newValue,
  ).toBe("87654321");
  expect(received({ section: "movements", reason: value }).audit.reason).toBe(value);
  expectFailure(() => received({ section: "movements", reason: "12345678" }));
});

import * as w from "@lpmm/contracts/movements";
import * as registry from "@lpmm/contracts/registry";
import { pending } from "@lpmm/session/pending";
import { afterEach, expect, test } from "vitest";
import data from "../../../../test/fixtures/movements.json";
import bank from "../../../../test/fixtures/payment-registry.json";
import {
  all,
  client,
  grants,
  hash,
  recipients,
  saved,
  shown,
} from "../../../../test/paymentExamples";
import { boundCurrencies, currencies } from "../../src/live/movementDraft";
import { netAfter, preview, rate, verifyPreview } from "../../src/live/movementPlan";
import {
  canSelect,
  checked,
  checkHistory,
  type Directory,
  type Payment,
  precision,
  validAmount,
  validate,
} from "../../src/live/movements";
import {
  approved,
  type DisclosureRequest,
  prepareDisclosure,
  prepareMovement,
  type RegistrationRequest,
  verifyDisclosure,
  verifyMovement,
} from "../../src/live/movementWrites";
import { destination, menu, pageId } from "../../src/live/navigation";
import { transactions } from "../../src/live/transactions";
import { operator, reply } from "../operator";

afterEach(() => sessionStorage.clear());
const profile = (scope = all, reader = false) =>
  operator({
    organization: "issuer",
    principal: "console",
    role: reader ? "ops-reader" : "operator",
    grants: ["OPS_CONTEXT", ...scope],
    accounts: [client],
  });
const actor = profile();
const directory: Directory = {
  codes: registry.dictionaries(bank.dictionaries).items,
  externals: registry.externals(bank.externals).items,
  recipients: registry.recipients(recipients).items,
};
const incoming = checked(data.receipt.legs[0]);
const payout = checked(bank.delivery.legs[0]);
const [fxOut, fxIn] = data.exchange.legs;
const debit = checked(fxOut),
  credit = checked(fxIn);
const expiresAt = new Date(Date.now() + 3600000).toISOString();
const receipt = { request: w.request(data.receipt), directory };
const delivery = { request: w.request(bank.delivery), directory, expiresAt };
const exchange = { request: w.request(data.exchange), directory, expiresAt };
const target: Payment = {
  request: w.request({ ...bank.delivery, legs: [{ ...payout, revealId: "" }] }),
  directory,
};
const disclosure: DisclosureRequest = { kind: "payee", payment: target, proof: bank.reveal.proof };
const registration: RegistrationRequest = {
  kind: "move",
  payment: receipt,
  confirmed: true,
  plan: w.preview(data.receiptPreview),
};
const sent: RegistrationRequest = {
  kind: "move",
  payment: delivery,
  confirmed: true,
  plan: w.preview(bank.preview),
};
const swapped: RegistrationRequest = {
  kind: "move",
  payment: exchange,
  confirmed: true,
  plan: w.preview(data.exchangePreview),
};
const broker = {
  externalId: "fx",
  externalVersion: "1",
  pair: "EUR/USD",
  currency: "USD",
  quantity: "10",
  pnl: "-3",
  price: "1.01",
  fee: "0",
  reference: "ext-4",
};
const close = {
  operationId: "close-fx",
  party: "",
  kind: "BROKER_CLOSE",
  legs: [],
  memo: "",
  reason: "核对",
  broker,
};
const brokerPlan = {
  ...data.receiptPreview,
  operationId: close.operationId,
  kind: close.kind,
  party: "",
  netBefore: "",
  netAfter: "",
  legs: [],
  entries: [],
  snapshot: "",
  canSubmit: false,
  warnings: ["BROKER_UNCONFIRMED"],
};
const toPayment = (raw: unknown): Payment => ({ request: w.request(raw), directory, expiresAt });
const check = (raw: unknown) => validate(actor, toPayment(raw), "preview");
const chain = checked(directory.externals.find((x) => x.id === "v"));
const btcKey = checked(chain.accounts.find((x) => x.currency === "BTC")).ledgerKey;
const outChain = {
  ...payout,
  externalId: "v",
  ledgerKey: btcKey,
  currency: "BTC",
  network: "BITCOIN",
  channel: "BITCOIN",
  recipientId: "customer-btc",
  amount: "-0.00000001",
  reference: `0x${hash}`,
  revealId: "",
};
const inChain = {
  ...incoming,
  externalId: "v",
  ledgerKey: btcKey,
  currency: "BTC",
  network: "BITCOIN",
  channel: "BITCOIN",
  amount: "0.00000001",
  reference: hash,
};
test("权限区分客户范围、自有全域、收款方查询及银行核验，任何权限变化需重新核对", () => {
  expect(menu(actor).map(pageId)).toContain("movements");
  expect(menu(profile(grants, true)).map(pageId)).toContain("movements");
  const routes = menu(actor);
  expect(destination(routes, { page: "payee", operationId: "one" }, disclosure)?.place.tool).toBe(
    "movements",
  );
  expect(destination(routes, { page: "movements", operationId: "two" }, registration)?.target).toBe(
    data.receipt.operationId,
  );
  for (const scope of [
    "OPS_CONTEXT",
    "REGISTRY_READ",
    "CASH_READ",
    "CASH_REGISTER",
    "BANK_REVEAL",
    "BENEFICIARY_READ",
  ]) {
    const service = operator({
      ...actor.profile,
      grants: actor.profile.grants.filter((x) => x !== scope),
    });
    expect(() => prepareDisclosure(service, bank.reveal.operationId, disclosure)).toThrow();
    if (["OPS_CONTEXT", "REGISTRY_READ", "CASH_READ"].includes(scope))
      expect(menu(service).map(pageId)).not.toContain("movements");
  }
  validate(profile(grants), delivery, "preview");
  validate(profile(["REGISTRY_READ", "CASH_READ", "CASH_REGISTER"]), receipt, "preview");
  expect(() => validate(profile(grants, true), delivery, "preview")).toThrow();
  expect(() => validate(profile(grants), exchange, "preview")).toThrow();
  expect(() =>
    validate(operator({ ...profile(grants).profile, accounts: [] }), receipt, "preview"),
  ).toThrow();
  expect(canSelect(profile(grants), "CAPITAL_IN")).toBe(false);
  expect(() => check({ ...data.exchange, party: "client" })).toThrow();
  expect(() => check({ ...bank.delivery, party: "" })).toThrow();
});
test("登记列表只收口径内的完整组合，按授权、账龄、币种、动作和原号过滤", () => {
  const page = w.page(data.page);
  const query = {
    from: "2026-11-01T00:00:00.000Z",
    until: "2027-01-01T00:00:00.000Z",
    currency: "USD",
  };
  checkHistory(page, actor, query);
  const only = w.page(bank.page);
  checkHistory(only, profile(grants), { kind: "DELIVERY", party: "client" });
  checkHistory(
    {
      ...page,
      items: [{ ...checked(page.items[1]), fee: { ...data.exchange.fee, currency: "GBP" } }],
    },
    actor,
    { currency: "GBP" },
  );
  for (const patch of [
    { currency: "GBP" },
    { kind: "RECEIPT" },
    { party: "client" },
    { from: "2027" },
    { until: "2026" },
  ])
    expect(() => checkHistory(page, actor, patch)).toThrow();
  expect(() => checkHistory(page, profile(grants), {})).toThrow();
  expect(() => checkHistory(page, profile([]), {})).toThrow();
  expect(() =>
    checkHistory({ ...page, items: [...page.items, ...page.items] }, actor, {}),
  ).toThrow();
  const row = checked(page.items[0]);
  for (const patch of [
    { journalId: "J-1" },
    { at: "2026-12-13T00:00:00.000Z" },
    { at: "2025-01-01T00:00:00.000Z" },
    { memo: "extra" },
    { legs: [] },
  ])
    expect(() =>
      checkHistory(w.page({ ...page, items: [{ ...row, ...patch }] }), actor, {}),
    ).toThrow();
});
test("收正付负、法币和链上精度按规范文本校验，来源凭据不容纳银行原号，流水号独立处理", () => {
  expect(["JPY", "HKD", "BTC", "ETH", "USDT", "zzz"].map(precision)).toEqual([0, 2, 8, 18, 6, -1]);
  for (const amount of ["-0", "0", "+1", " 1", "1.002", "-2", "0.00", "00.1", "1e2"])
    expect(validAmount(amount, "USD", "in")).toBe(false);
  check(data.receipt);
  check(bank.delivery);
  check(data.exchange);
  check({ ...data.receipt, kind: "DEPOSIT", memo: "已核实" });
  check({ ...data.receipt, kind: "CAPITAL_IN", party: "" });
  check({ ...data.receipt, legs: [inChain] });
  check({ ...bank.delivery, legs: [outChain] });
  const number = "9".repeat(8);
  check({ ...data.receipt, legs: [{ ...incoming, reference: number }] });
  for (const patch of [
    { memo: number },
    { reason: number },
    { memo: " " },
    { memo: "长".repeat(501) },
    { memo: "\n" },
    { snapshot: "a".repeat(64) },
    { reason: "" },
    { broker },
    { fee: data.exchange.fee },
  ])
    expect(() => check({ ...data.receipt, ...patch })).toThrow();
  for (const patch of [
    { amount: "1.00" },
    { amount: "-1" },
    { amount: "0" },
    { reference: "0x" },
    { recipientId: "own" },
    { recipientVersion: "1" },
    { source: "" },
    { proof: `ref-${number}` },
    { source: number },
    { revealId: "forged" },
    { legId: "out" },
    { network: "wire" },
    { channel: "other" },
    { currency: "EUR", externalId: "unknown" },
  ])
    expect(() => check({ ...data.receipt, legs: [{ ...incoming, ...patch }] })).toThrow();
  for (const patch of [
    { source: "other" },
    { amount: "1" },
    { recipientId: "" },
    { recipientId: "own" },
    { recipientVersion: "2" },
    { revealId: "" },
  ])
    expect(() => check({ ...bank.delivery, legs: [{ ...payout, ...patch }] })).toThrow();
  for (const patch of [
    { currency: "USD" },
    { reference: "0x12" },
    { network: "ETHEREUM" },
    { channel: "ETHEREUM" },
    { revealId: "x" },
    { ledgerKey: "missing" },
    { externalVersion: "2" },
    { externalId: "b" },
  ])
    expect(() => check({ ...bank.delivery, legs: [{ ...outChain, ...patch }] })).toThrow();
  expect(() =>
    validate(actor, { ...delivery, directory: { ...directory, codes: [] } }, "preview"),
  ).toThrow();
  expect(() =>
    validate(
      actor,
      {
        ...delivery,
        directory: { ...directory, codes: directory.codes.filter((x) => x.kind !== "CHANNEL") },
      },
      "preview",
    ),
  ).toThrow();
  expect(() =>
    validate(actor, { ...delivery, directory: { ...directory, recipients: [] } }, "preview"),
  ).toThrow();
});
test("划转及换汇分腿校验，证明与同网流水不能复用，手续费另列并计入原账户", () => {
  const arrival = { ...credit, currency: "USD", amount: "20" };
  const transfer = { ...data.exchange, kind: "TRANSFER", legs: [debit, arrival] };
  check(transfer);
  for (const patch of [
    { legs: [debit] },
    { legs: [debit, { ...arrival, amount: "19" }] },
    { legs: [debit, { ...arrival, ledgerKey: debit.ledgerKey }] },
    { legs: [debit, credit] },
    { legs: [debit, { ...arrival, proof: debit.proof }] },
    { legs: [debit, { ...arrival, reference: `0x${debit.reference.toUpperCase()}` }] },
    { kind: "EXCHANGE" },
    { kind: "TOP_UP" },
    { fee: { ...data.exchange.fee, externalId: "v" } },
    { fee: { ...data.exchange.fee, amount: "1.00" } },
    { fee: { ...data.exchange.fee, ledgerKey: "other" } },
  ])
    expect(() => check({ ...transfer, ...patch })).toThrow();
  const cash = { ...data.exchange, kind: "CAPITAL_OUT", legs: [debit], fee: undefined };
  check(cash);
  const account = {
    ...chain,
    id: "v2",
    accounts: chain.accounts.map((a) => ({ ...a, externalId: "v2", ledgerKey: "target" })),
  };
  const own = {
    ...checked(directory.recipients.find((x) => x.id === "customer-btc")),
    ownerKind: "OWN" as const,
    party: "",
    id: "own-chain",
  };
  const topUp = {
    ...data.exchange,
    kind: "TOP_UP",
    fee: undefined,
    legs: [
      { ...outChain, recipientId: own.id },
      { ...inChain, reference: "b".repeat(64), externalId: account.id, ledgerKey: "target" },
    ],
  };
  const payment = {
    request: w.request(topUp),
    directory: { ...directory, externals: [...directory.externals, account], recipients: [own] },
  };
  validate(actor, payment, "preview");
  expect(() =>
    validate(
      actor,
      {
        ...payment,
        directory: { ...payment.directory, recipients: [{ ...own, network: "ETHEREUM" }] },
      },
      "preview",
    ),
  ).toThrow();
  const pair = w.preview({
    ...data.exchangePreview,
    kind: "TRANSFER",
    rate: "",
    warnings: [],
    legs: data.exchangePreview.legs.map((x, i) =>
      i ? { ...x, currency: "USD", amount: "20" } : x,
    ),
    entries: [
      data.exchangePreview.entries[0],
      { ...data.exchangePreview.entries[2], currency: "USD", amount: "20" },
      ...data.exchangePreview.entries.slice(4),
    ],
  });
  verifyPreview(w.request(transfer), pair);
});
test("经纪商凭据仅可预览，币对、价格、损益精度齐全仍不能提交", () => {
  check(close);
  expect(() => validate(actor, toPayment(close), "submit")).toThrow();
  verifyPreview(w.request(close), w.preview(brokerPlan));
  for (const patch of [
    { legs: [incoming] },
    { broker: undefined },
    { fee: data.exchange.fee },
    { broker: { ...broker, pair: "USD/USD" } },
    { broker: { ...broker, currency: "EUR" } },
    { broker: { ...broker, pair: "BTC/USD" } },
    { broker: { ...broker, fee: "0.001" } },
    { broker: { ...broker, pnl: "1.111" } },
    { broker: { ...broker, externalVersion: "3" } },
  ])
    expect(() => check({ ...close, ...patch })).toThrow();
  expect(() =>
    prepareMovement(actor, close.operationId, {
      kind: "move",
      plan: w.preview(brokerPlan),
      payment: toPayment(close),
      confirmed: true,
    }),
  ).toThrow();
});
test("净额精确到原单位，方向及超额须显式提示，银行零与未知值有别", () => {
  expect(netAfter("9007199254740993.01", "-0.02")).toBe("9007199254740993.03");
  verifyPreview(receipt.request, registration.plan);
  verifyPreview(delivery.request, sent.plan);
  for (const patch of [
    { netBefore: "-2", netAfter: "-3", warnings: ["OPPOSITE"] },
    { netBefore: "1", netAfter: "0", warnings: [] },
    { netBefore: "-0.999", netAfter: "-1.999", warnings: ["EXCESS", "OPPOSITE"] },
  ])
    verifyPreview(receipt.request, w.preview({ ...registration.plan, ...patch }));
  for (const patch of [
    { netAfter: "1" },
    { netBefore: "" },
    { operationId: "bad" },
    { party: "bad" },
    { kind: "DEPOSIT" },
    { rate: "1" },
    { canSubmit: false },
    { snapshot: "" },
    { warnings: [] },
    { warnings: ["EXCESS", "EXCESS"] },
    { warnings: ["INSUFFICIENT_BALANCE"] },
    { warnings: ["RATE_DEVIATION"] },
    { legs: [] },
  ])
    expect(() =>
      verifyPreview(receipt.request, w.preview({ ...registration.plan, ...patch })),
    ).toThrow();
  for (const [kind, category] of [
    ["DEPOSIT", "MARGIN"],
    ["CAPITAL_IN", "EQUITY"],
  ]) {
    const party = kind === "DEPOSIT" ? "client" : "";
    verifyPreview(
      w.request({ ...data.receipt, kind, party }),
      w.preview({
        ...registration.plan,
        kind,
        party,
        netBefore: "",
        netAfter: "",
        warnings: [],
        entries: [registration.plan.entries[0], { ...registration.plan.entries[1], category }],
      }),
    );
  }
});
test("分录顺序、金额、借贷、对手科目、费用与逐腿签名完全匹配", () => {
  const verify = (patch: object) =>
    verifyPreview(exchange.request, w.preview({ ...swapped.plan, ...patch }));
  verify({});
  const { legs, entries } = swapped.plan;
  for (const patch of [
    { amount: "-19" },
    { occurredAt: "2030-01-01T00:00:00.000Z" },
    { externalId: "wrong" },
    { recipientId: "payee" },
    { network: "chain" },
    { ledgerKey: "other" },
  ])
    expect(() => verify({ legs: [{ ...legs[0], ...patch }, legs[1]] })).toThrow();
  for (const [index, patch] of [
    [0, { category: "VENUE" }],
    [0, { currency: "EUR" }],
    [0, { ledgerKey: "else" }],
    [0, { amount: "20" }],
    [0, { side: "D" }],
    [1, { side: "C" }],
    [1, { amount: "18" }],
    [1, { category: "CLIENT" }],
    [1, { ledgerKey: debit.ledgerKey }],
    [4, { amount: "-2" }],
    [5, { category: "EQUITY" }],
  ] as const)
    expect(() =>
      verify({ entries: entries.map((row, i) => (i === index ? { ...row, ...patch } : row)) }),
    ).toThrow();
  for (const patch of [
    { entries: [...entries, ...entries] },
    { entries: entries.slice(0, 4) },
    { netAfter: "0" },
    { entries: entries.slice(0, 5) },
  ])
    expect(() => verify(patch)).toThrow();
});
test("换汇显示半偶舍入，偏离阈值按未舍入的交叉乘积严格判断", () => {
  expect(rate("-20", "18")).toBe("0.9");
  expect(rate("-2", "0.000000000000000005")).toBe("0.000000000000000002");
  expect(rate("-2", "0.000000000000000007")).toBe("0.000000000000000004");
  expect(rate("-3", "2")).toBe("0.666666666666666667");
  const verify = (patch: object) =>
    verifyPreview(exchange.request, w.preview({ ...swapped.plan, ...patch }));
  verify({ marketRate: "1", thresholdBps: "1000", warnings: [] });
  verify({ marketRate: "1", thresholdBps: "999.999", warnings: ["RATE_DEVIATION"] });
  for (const patch of [
    { marketRate: "1", thresholdBps: "999", warnings: [] },
    { marketRate: "1", thresholdBps: "1000", warnings: ["RATE_DEVIATION"] },
    { marketRate: "1" },
    { thresholdBps: "1" },
    { rate: "0.90001" },
    { warnings: [] },
  ])
    expect(() => verify(patch)).toThrow();
});
test("银行揭示与登记号、腿、收款方和金额绑定，失效或未授权凭证不能提交", () => {
  const id = bank.reveal.operationId;
  const reason = "复核 2026_1213";
  expect(() =>
    validate(actor, { ...target, request: { ...target.request, reason } }, "reveal"),
  ).toThrow();
  validate(actor, { ...receipt, request: { ...receipt.request, reason } }, "preview");
  expect(JSON.parse(prepareDisclosure(actor, id, disclosure).body)).toEqual(bank.reveal);
  expect(() => prepareDisclosure(actor, bank.delivery.operationId, disclosure)).toThrow();
  expect(() => prepareDisclosure(actor, id, { ...disclosure, proof: "8".repeat(8) })).toThrow();
  expect(() => prepareDisclosure(actor, id, { ...disclosure, payment: delivery })).toThrow();
  expect(() => prepareDisclosure(actor, id, { ...disclosure, payment: receipt })).toThrow();
  const example = shown(id);
  const read = (v: unknown) => verifyDisclosure(JSON.stringify(v), disclosure);
  read(example);
  read({ receipt: example.receipt });
  verifyDisclosure(JSON.stringify(example.receipt));
  for (const patch of [
    { kind: "CASH_REGISTER" },
    { resourceId: "wrong" },
    { reason: "other" },
    { version: "2" },
    { oldValue: "?" },
    { newValue: "?" },
  ])
    expect(() =>
      read({
        ...example,
        receipt: { ...example.receipt, audit: { ...example.receipt.audit, ...patch } },
      }),
    ).toThrow();
  for (const patch of [
    { number: "8".repeat(10) },
    { expiresAt: "2025-01-01T00:00:00.000Z" },
    { revealId: "other" },
  ])
    expect(() => read({ ...example, disclosure: { ...example.disclosure, ...patch } })).toThrow();
  const approvedPayment = approved(target, example.disclosure);
  expect(approvedPayment.request).toEqual(delivery.request);
  expect(JSON.stringify(approvedPayment).includes(example.disclosure.number)).toBe(false);
  validate(actor, approvedPayment, "submit");
  expect(() =>
    validate(actor, { ...delivery, expiresAt: "2025-01-01T00:00:00.000Z" }, "submit"),
  ).toThrow();
  expect(() => validate(actor, { directory, request: delivery.request }, "submit")).toThrow();
});
test("预览没有认领号，确认要同号和快照，缺警告确认不能发出", async () => {
  const access = profile();
  access.request.mockResolvedValueOnce(reply(sent.plan));
  const controller = new AbortController();
  expect(await preview(access, delivery, controller.signal)).toEqual(sent.plan);
  expect(JSON.parse(checked(access.request.mock.calls[0]?.[1]?.body))).toEqual(bank.delivery);
  const command = prepareMovement(access, bank.delivery.operationId, sent);
  expect(JSON.parse(command.body)).toEqual({ ...bank.delivery, snapshot: bank.preview.snapshot });
  expect(() => prepareMovement(access, "wrong", sent)).toThrow();
  expect(() =>
    prepareMovement(access, bank.delivery.operationId, { ...sent, confirmed: false }),
  ).toThrow();
  access.request.mockResolvedValueOnce(reply({}, 409));
  await expect(preview(access, delivery, controller.signal)).rejects.toThrow();
  access.request.mockResolvedValueOnce(reply(sent.plan));
  controller.abort();
  expect(await preview(access, delivery, controller.signal)).toBeUndefined();
});
test("资金回执逐项核对原号、方向、凭证、借贷和币种，错一项都不能解锁", () => {
  const verify = (body: unknown, command?: RegistrationRequest) =>
    verifyMovement(JSON.stringify(body), command);
  verify(bank.receipt, sent);
  verify(bank.receipt);
  verify(data.receiptResponse, registration);
  const fx = saved(exchange.request.operationId, "EXCHANGE");
  verify(fx, swapped);
  verify(fx);
  const original = data.receiptResponse;
  expect(() => verify({ ...original, journal: undefined })).toThrow();
  expect(() => verify({ ...fx, journal: original.journal })).toThrow();
  for (const patch of [
    { amount: "7" },
    { actor: "?" },
    { operationId: "unknown" },
    { proof: "other", source: "other" },
    { version: "2" },
    { credit: "else" },
    { debit: "else" },
    { asset: "GBP" },
    { reverses: "J-1" },
    { id: "J-CASH-7" },
  ])
    expect(() =>
      verify({ ...original, journal: { ...original.journal, ...patch } }, registration),
    ).toThrow();
  for (const patch of [
    { kind: "UNKNOWN" },
    { oldValue: "?" },
    { newValue: "?" },
    { version: "2" },
    { section: "other" },
    { resourceId: "wrong" },
    { reason: "9".repeat(8) },
  ])
    expect(() =>
      verify({ ...original, audit: { ...original.audit, ...patch } }, registration),
    ).toThrow();
  for (const patch of [
    { journalId: "J-2" },
    { reverses: "J-CASH-2" },
    { status: "REVERSED" },
    { kind: "DEPOSIT" },
  ])
    expect(() =>
      verify({ ...original, current: { ...original.current, ...patch } }, registration),
    ).toThrow();
  expect(() => verify({ ...fx, audit: { ...fx.audit, currency: "USD" } }, swapped)).toThrow();
});
test("未知操作只留申请号和定位，重挂用原号恢复，银行揭示不重放原号", async () => {
  const access = profile(),
    id = data.receipt.operationId;
  access.request
    .mockRejectedValueOnce(Error("offline"))
    .mockResolvedValueOnce(reply(data.receiptResponse));
  const result = await transactions(access).submit(registration, id);
  expect(result.kind).toBe("unknown");
  expect(Object.values(sessionStorage)).toEqual([JSON.stringify([id, "movements"])]);
  const other = transactions(profile(grants, true));
  expect(other.current()).toBeUndefined();
  expect((await transactions(access).inspect(new AbortController().signal)).kind).toBe("saved");
  expect(access.request.mock.calls.map((x) => x[0])).toEqual(["/movements", `/operations/${id}`]);
  const example = shown(bank.reveal.operationId);
  pending(access.profile, "operations").reserve(bank.reveal.operationId, "payee");
  access.request.mockResolvedValueOnce(reply(example.receipt));
  const replay = await transactions(access).inspect(new AbortController().signal);
  expect(replay.kind).toBe("saved");
  expect(replay).not.toHaveProperty("payment");
  expect(replay).not.toHaveProperty("disclosure");
  access.request.mockResolvedValueOnce(reply(example));
  const displayed = await transactions(access).submit(disclosure, bank.reveal.operationId);
  expect(displayed.kind).toBe("saved");
  expect(displayed).toHaveProperty("payment");
});
test("链上来源须匹配场所科目，不能把同币种同方向的银行行替换为链上入账", () => {
  const leg = { ...inChain, amount: "1" };
  const request = w.request({ ...data.receipt, legs: [leg] });
  const original = data.receiptPreview;
  const entries = original.entries.map((row, i) =>
    i
      ? { ...row, currency: "BTC" }
      : { ...row, currency: "BTC", ledgerKey: btcKey, category: "VENUE" },
  );
  const change = {
    ...original,
    legs: [
      {
        ...original.legs[0],
        currency: "BTC",
        externalId: "v",
        ledgerKey: btcKey,
        network: "BITCOIN",
        channel: "BITCOIN",
      },
    ],
    entries,
  };
  verifyPreview(request, w.preview(change));
  expect(() =>
    verifyPreview(
      request,
      w.preview({ ...change, entries: [{ ...entries[0], category: "BANK" }, entries[1]] }),
    ),
  ).toThrow();
});

test("扣费币种须同类、同户并已启用，收付本金另查网络", () => {
  const venue = checked(directory.externals.find((x) => x.id === "v"));
  const btc = checked(venue.accounts.find((x) => x.currency === "BTC"));
  const raw = checked(directory.codes.find((x) => x.kind === "CURRENCY" && x.code === "BTC"));
  const selected = { ...venue, accounts: [btc] };
  const listing = { ...directory, codes: [raw] };
  expect(boundCurrencies(listing, selected)).toEqual([raw]);
  const asset = (code: string, kind: "CEX" | "BANK") =>
    boundCurrencies(
      { ...listing, codes: [{ ...raw, code }] },
      {
        ...selected,
        kind,
        accounts: [{ ...btc, currency: code }],
      },
    );
  expect(
    boundCurrencies(listing, { ...selected, accounts: [{ ...btc, currency: "ETH" }] }),
  ).toEqual([]);
  expect(asset("BNB", "CEX")).toEqual([]);
  expect(asset("JPY", "BANK")).toEqual([{ ...raw, code: "JPY" }]);
  expect(currencies(listing, selected)).toEqual([]);
  expect(currencies(directory, selected)).toEqual([raw]);
  expect(boundCurrencies(listing)).toEqual([]);
  expect(currencies(listing)).toEqual([]);
  expect(boundCurrencies(listing, { ...selected, status: "DISABLED" })).toEqual([]);
  expect(boundCurrencies(listing, { ...selected, kind: "BANK" })).toEqual([]);
  expect(boundCurrencies(listing, { ...selected, kind: "BROKER" })).toEqual([]);
  expect(
    boundCurrencies(listing, { ...selected, accounts: [{ ...btc, status: "DISABLED" }] }),
  ).toEqual([]);
  expect(boundCurrencies(listing, { ...selected, accounts: [] })).toEqual([]);
  expect(
    boundCurrencies({ ...listing, codes: [{ ...raw, status: "DISABLED" }] }, selected),
  ).toEqual([]);
  expect(boundCurrencies({ ...listing, codes: [{ ...raw, kind: "VENUE" }] }, selected)).toEqual([]);
});

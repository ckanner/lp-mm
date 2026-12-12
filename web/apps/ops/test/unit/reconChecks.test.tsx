import { read } from "@lpmm/contracts/operations";
import * as w from "@lpmm/contracts/reconboard";
import { afterEach, expect, test } from "vitest";
import raw from "../../../../test/fixtures/reconboard.json";
import {
  bankReceipt,
  brief,
  explained,
  grants,
  layer,
  operationId,
  proof,
  reason,
  selected,
} from "../../../../test/reconExamples";
import { destination, menu, pageId } from "../../src/live/navigation";
import { checkBoard, checkLine, compact, validBank } from "../../src/live/reconChecks";
import { type ReconAction, reconAction, verifyRecon } from "../../src/live/reconWrites";
import { transactions } from "../../src/live/transactions";
import { operator, reply } from "../operator";

afterEach(() => sessionStorage.clear());
const actor = (remove = "", reader = false) =>
  operator({
    role: reader ? "ops-reader" : "operator",
    organization: "issuer",
    grants: ["OPS_CONTEXT", ...grants].filter((g) => g !== remove),
  });
const cut = { ...brief, batch: brief.id };
const missing = w.page(raw.missing),
  difference = w.page(raw.difference),
  verified = w.page(raw.verified),
  full = w.page(raw.full);
function row(page: w.Page, code: w.Code = "RECON-09") {
  const r = page.items.find((item) => item.code === code);
  if (!r) throw Error("缺少样例");
  return r;
}
const input = { reason, proof };
const observation: ReconAction = {
  kind: "observe",
  row: row(missing),
  page: missing,
  input: { ...input, amount: "2.00" },
};
const explanation: ReconAction = {
  kind: "explain",
  row: row(difference),
  page: difference,
  input: { ...input, journalId: "J-CASH-1" },
};
test("对账要同时有本法人、全机构、全账户及读取权，银行录入与解释授权分别检查", () => {
  const profile = actor("", true);
  expect(menu(profile).map(pageId)).toContain("reconboard");
  for (const missing of ["OPS_CONTEXT", "RECON_READ", "OPS_ALL_ACCOUNTS", "OPS_ALL_PARTIES"]) {
    const access = actor(missing);
    expect(menu(access).map(pageId)).not.toContain("reconboard");
    expect(() => reconAction(access, operationId, observation)).toThrow();
  }
  for (const [action, privilege] of [
    [observation, "RECON_BANK"],
    [explanation, "RECON_VERIFY"],
  ] as const) {
    expect(() => transactions(actor(privilege)).submit(action, operationId)).toThrow();
    expect(() => transactions(profile).submit(action, operationId)).toThrow();
    expect(destination(menu(profile), { page: "reconboard", operationId }, action)?.target).toBe(
      "B-1",
    );
  }
  const other = operator({ ...actor().profile, organization: "wrong" });
  expect(() => reconAction(other, operationId, observation)).toThrow();
  expect(() => reconAction(actor(), operationId, { ...observation, page: difference })).toThrow();
  expect(() =>
    reconAction(actor(), operationId, { ...observation, row: row(missing, "RECON-04") }),
  ).toThrow();
  expect(() =>
    reconAction(actor(), operationId, { ...observation, row: row(full), page: full }),
  ).toThrow();
  for (const page of [verified, missing])
    expect(() =>
      reconAction(actor(), operationId, { ...explanation, page, row: row(page) }),
    ).toThrow();
});
test("PG19 五层十三项同截点、同责任人、同批次，错误汇总和筛选不得更新屏幕", () => {
  for (const source of Object.values(raw)) {
    const page = read(w.page, JSON.stringify(source));
    checkBoard(page, { entity: "issuer", batch: "B-1" }, layer);
  }
  checkBoard(verified, cut, layer);
  const check = (patch: object) => checkBoard(w.page({ ...raw.missing, ...patch }), cut, layer);
  const changes = (k: "layers" | "checks", patch: object) => ({
    [k]: raw.missing[k].map((r, index) => (index ? r : { ...r, ...patch })),
  });
  for (const patch of [
    { entity: "other" },
    { owner: "someone" },
    { batch: "B-2" },
    { batch: "B-01" },
    { asOf: "2026-12-12T10:00:00.000000Z" },
    { asOf: "2026-12-12T19:13:13.000000Z" },
    { asOf: brief.asOf },
    { day: "2026-02-29" },
    { day: "2026-12-12" },
    { zone: "UTC" },
    { layers: [] },
    { checks: [] },
    { state: "MATCH" },
    { bankScope: "NO_ENABLED_BANKS" },
    { items: [] },
    { items: raw.missing.items.toReversed() },
    { items: raw.missing.items.concat(raw.missing.items) },
    { nextCursor: "over" },
    { nextCursor: "x", items: [] },
    { unknown: "" },
    changes("layers", { state: "UNKNOWN" }),
    changes("layers", { code: "RECON-01" }),
    changes("layers", { count: "5" }),
    changes("layers", { unexplained: "2" }),
    changes("layers", { layer: "TRADING" }),
    changes("checks", { layer: "TRIAL" }),
    changes("checks", { code: "RECON-02" }),
    changes("checks", { code: "RECON-05" }),
    changes("checks", { code: "RECON-99" }),
    changes("checks", { state: "UNKNOWN" }),
    changes("checks", { missing: "2" }),
    changes("checks", { unexplained: "1" }),
  ])
    expect(() => check(patch), JSON.stringify(patch)).toThrow();
  for (const zone of ["+08:00", "Bad/Zone"])
    expect(() =>
      checkBoard({ ...missing, zone }, { batch: "B-1", entity: "issuer" }, layer),
    ).toThrow();
  const issues = w.page(selected(raw.full, new URLSearchParams("view=issues")));
  checkBoard(issues, { batch: "B-1", entity: "issuer" }, { view: "issues" });
  expect(issues.items.map((r) => r.severity)).toEqual(["RED", "YELLOW"]);
  const currency = w.page(selected(raw.full, new URLSearchParams("view=currency&asset=BTC")));
  checkBoard(currency, { batch: "B-1", entity: "issuer" }, { view: "currency", asset: "BTC" });
  for (const filter of [
    { view: "layer", asset: "USD" },
    { view: "issues" },
    { view: "currency" },
    { view: "layer", layer: "ORDER" },
  ] as const)
    expect(() => checkBoard(full, full, filter)).toThrow();
  const page = w.page(selected(raw.full, new URLSearchParams("view=layer")));
  checkBoard(page, full, layer);
  checkBoard(
    w.page(selected(raw.full, new URLSearchParams("view=layer&cursor=cursor.50"))),
    full,
    layer,
    false,
  );
  const one = w.page(selected(raw.missing, new URLSearchParams("view=layer&layer=EXTERNAL")));
  checkBoard(one, cut, { view: "layer", layer: "EXTERNAL" });
});
test("银行范围未签或无快照留黄，签署空范围才可为空，真零与缺失不能互换", () => {
  for (const bankScope of ["NO_SNAPSHOT", "UNCONFIRMED"] as const) {
    const scope = {
      ...row(missing),
      id: "K-1-0",
      field: "SCOPE",
      asset: "",
      venue: "",
      account: "",
      reference: "",
      expected: "",
      reason: bankScope,
    };
    const data = w.page({
      ...missing,
      bankScope,
      items: missing.items.map((x) => (x.code === "RECON-09" ? scope : x)),
    });
    checkBoard(data, cut, layer);
    expect(() => checkLine(data, { ...scope, account: "cash" })).toThrow();
  }
  const clear = { count: "0", missing: "0", state: "EMPTY" };
  const none = w.page({
    ...missing,
    bankScope: "NO_ENABLED_BANKS",
    state: "MATCH",
    layers: missing.layers.map((x) => (x.layer === "EXTERNAL" ? { ...x, ...clear } : x)),
    checks: missing.checks.map((x) => (x.code === "RECON-09" ? { ...x, ...clear } : x)),
    items: missing.items.filter((x) => x.code !== "RECON-09"),
  });
  checkBoard(none, cut, layer);
  for (const bankScope of ["CAPTURED", "UNCONFIRMED"] as const)
    expect(() => checkBoard({ ...none, bankScope }, cut, layer)).toThrow();
  const absent = row(missing);
  for (const patch of [
    { field: "MAPPING" },
    { field: "SCOPE" },
    { reason: "UNMAPPED" },
    { expected: "" },
    { asset: "BTC" },
    { account: "" },
    { version: "1" },
    { observed: "0" },
    { recordedBy: "actor" },
    { proof: "proof" },
    { difference: "0" },
    { state: "MATCH" },
    { severity: "NONE" },
    { verification: row(verified).verification },
  ])
    expect(() => checkLine(missing, w.line({ ...absent, ...patch }))).toThrow();
  const actual = row(w.page(raw.matchedZero));
  for (const patch of [
    { id: "K-3-1" },
    { id: "K-1-0" },
    { id: "D-1-1" },
    { proof: "" },
    { recordedAt: "" },
    { recordedBy: "" },
    { difference: null },
    { observed: "" },
    { observed: "-0" },
    { observed: "0.001" },
    { field: "MAPPING" },
    { expected: "1" },
  ])
    expect(() => checkLine(missing, w.line({ ...actual, ...patch }))).toThrow();
});
test("逐分量核对方向、差额与容差，冲正失效须恢复未解释数，原红项保留", () => {
  const r = row(difference),
    red = row(verified);
  for (const patch of [
    { difference: "-2" },
    { difference: "2.01" },
    { observed: "1" },
    { severity: "YELLOW" },
    { state: "UNKNOWN" },
    { reason: "TOLERATED", state: "MATCH", severity: "NONE" },
    { reason: "MISSING_INTERNAL" },
    { tolerance: "" },
    { tolerance: "2" },
    { verification: { ...red.verification, at: "2026-01-01T00:00:00.000000Z" } },
  ])
    expect(() => checkLine(difference, w.line({ ...r, ...patch }))).toThrow();
  const negative = w.line({ ...r, observed: "-2", difference: "-2" });
  checkLine(difference, negative);
  const tolerance = w.line({
    ...negative,
    tolerance: "2",
    reason: "TOLERATED",
    state: "MATCH",
    severity: "NONE",
  });
  checkLine(difference, tolerance);
  const combined = w.line({
    ...r,
    id: "D-1-99",
    field: "AVAILABLE",
    code: "RECON-03",
    reason: "COMBINED_DIFFERENCE",
    tolerance: "2",
    recordedAt: "",
    recordedBy: "",
    proof: "",
  });
  checkLine(full, combined);
  expect(() =>
    checkLine(difference, w.line({ ...r, tolerance: "2", reason: "COMBINED_DIFFERENCE" })),
  ).toThrow();
  expect(() => checkLine(full, { ...combined, difference: null })).toThrow();
  checkLine(full, { ...combined, reason: "MISSING_INTERNAL", expected: "", difference: null });
  for (const patch of [
    { code: "RECON-05" },
    { field: "" },
    { tolerance: "" },
    { version: "0" },
    { proof: "x" },
    { recordedBy: "x" },
    { recordedAt: r.recordedAt },
  ])
    expect(() => checkLine(full, w.line({ ...combined, ...patch }))).toThrow();
  checkBoard(verified, cut, layer);
  checkBoard(w.page(raw.reopened), cut, layer);
  for (const page of [
    { ...verified, items: difference.items },
    { ...difference, items: verified.items },
    { ...verified, items: missing.items },
    { ...difference, items: w.page(raw.matchedZero).items },
  ]) {
    expect(() => checkBoard(page, cut, layer)).toThrow();
  }
});
test("银行观测保留原微秒、日期和账户，带符号法币按精度录入，核实只能关联真实凭证", () => {
  for (const amount of ["-2", "0", "0.00", "-5.50", "1.01"])
    expect(validBank(amount, "USD")).toBe(true);
  expect(validBank("-3", "JPY")).toBe(true);
  expect(compact("1.00")).toBe("1");
  expect(compact("-0.20")).toBe("-0.2");
  for (const [amount, asset] of [
    ["-0", "USD"],
    ["-0.00", "USD"],
    ["1.01", "JPY"],
    ["+2", "USD"],
    ["2e3", "USD"],
    ["1", "BTC"],
    ["0.001", "USD"],
  ] as const)
    expect(validBank(amount, asset)).toBe(false);
  const packet = (x: ReconAction) => reconAction(actor(), operationId, x);
  const bank = packet(observation);
  expect(bank.path).toBe("/reconciliations/B-1/banks");
  expect(JSON.parse(bank.body)).toEqual({
    ...input,
    operationId,
    batch: "B-1",
    asOf: missing.asOf,
    day: missing.day,
    asset: "USD",
    expectedVersion: "0",
    account: "cash",
    amount: "2",
  });
  expect(() => packet({ ...observation, input: { ...input, amount: "-0" } })).toThrow();
  const proofAction = packet(explanation);
  expect(proofAction.path).toBe("/reconciliations/B-1/verifications");
  expect(JSON.parse(proofAction.body)).toEqual({
    ...input,
    operationId,
    batch: "B-1",
    findingId: "K-1-1",
    expectedVersion: "1",
    journalId: "J-CASH-1",
  });
  for (const journalId of ["", "J-3", "J-CASH-0", "J-CASH-01"])
    expect(() => packet({ ...explanation, input: { ...input, journalId } })).toThrow();
  expect(JSON.parse(packet({ ...explanation, input }).body)).not.toHaveProperty("journalId");
});
test("银行观测、核实凭据与原因均拒绝连续八位数，原号不得通过响应回传", () => {
  const bad = `bank-${"9".repeat(8)}`;
  for (const patch of [{ reason: bad }, { proof: bad }]) {
    expect(() =>
      reconAction(actor(), operationId, {
        ...observation,
        input: { ...input, amount: "2", ...patch },
        kind: "observe",
      }),
    ).toThrow();
    expect(() =>
      reconAction(actor(), operationId, {
        ...explanation,
        input: { ...input, ...patch },
        kind: "explain",
      }),
    ).toThrow();
    const item = row(verified);
    expect(() => w.line({ ...item, verification: { ...item.verification, ...patch } })).toThrow();
  }
  expect(() => w.line({ ...row(verified), proof: bad })).toThrow();
  const ack = bankReceipt(operationId);
  expect(() =>
    verifyRecon(JSON.stringify({ ...ack, audit: { ...ack.audit, reason: bad } })),
  ).toThrow();
  const date = "source-2026-12-12";
  expect(w.safeAlias(date)).toBe(true);
  expect(w.note("核对 2026-12-12")).toBe("核对 2026-12-12");
});
test("回执绑定动作、版本、币种和原观测，重查只读原号，错值不得清除待查", async () => {
  const good = bankReceipt(operationId),
    done = explained(operationId);
  const validate = (patch: object, request: ReconAction = observation) => {
    const response = request.kind === "observe" ? good : done;
    return verifyRecon(
      JSON.stringify({ ...response, audit: { ...response.audit, ...patch } }),
      request,
    );
  };
  validate({});
  validate({}, explanation);
  for (const bad of [
    { section: "cash" },
    { kind: "OTHER" },
    { resourceId: "D-1-1" },
    { resourceId: "K-1-0" },
    { newValue: "-0" },
    { oldValue: "0" },
    { version: "2" },
    { currency: "GBP" },
    { reason: "其他" },
    { newValue: "0" },
  ])
    expect(() => validate(bad)).toThrow();
  for (const bad of [
    { kind: "OTHER" },
    { oldValue: "0" },
    { version: "2" },
    { newValue: "APPLIED" },
  ])
    expect(() => validate(bad, explanation)).toThrow();
  expect(() => verifyRecon(JSON.stringify(done), observation)).toThrow();
  expect(() => verifyRecon(JSON.stringify(good), explanation)).toThrow();
  verifyRecon(JSON.stringify(done));
  const user = actor(),
    api = transactions(user);
  user.request
    .mockResolvedValueOnce(reply({ ...good, audit: { ...good.audit, newValue: "3" } }))
    .mockResolvedValueOnce(reply(good));
  expect((await api.submit(observation, operationId)).kind).toBe("unknown");
  expect(api.current()).toEqual({ page: "reconboard", operationId });
  expect(await api.inspect(new AbortController().signal)).toMatchObject({
    kind: "saved",
    resource: "B-1",
  });
  expect(user.request.mock.calls[1]?.[0]).toBe(`/operations/${operationId}`);
});

test("未绑定外部银行以负序号占位，仅允许空账面、黄项和原始外部编号", () => {
  const page = w.page(raw.unmapped);
  checkBoard(page, cut, layer);
  const item = row(page);
  const check = (patch: Partial<w.Line>) => checkLine(page, { ...item, ...patch });
  expect(() => check({})).not.toThrow();
  for (const patch of [
    { id: "K-1-1" },
    { id: "K-1--0" },
    { id: "K-1--01" },
    { id: "K-2--1" },
    { id: "K-1---1" },
    { expected: "0" },
    { venue: "" },
    { reference: "" },
    { account: "fake" },
    { field: "BALANCE" },
    { reason: "MISSING_EXTERNAL" },
    { version: "1" },
    { observed: "0" },
    { severity: "RED" },
  ] as const)
    expect(() => check(patch)).toThrow();
  // A binding can outlive an inactive ledger, leaving only the currency.
  expect(() => check({ asset: "USD" })).not.toThrow();
  // Conversely a real ledger without a bank binding keeps its own key/value.
  const onlyLedger = { id: "K-1-42", asset: "USD", account: "cash", expected: "0", reference: "" };
  expect(() => check(onlyLedger)).not.toThrow();
  expect(() => check({ ...onlyLedger, id: "K-1--42" })).toThrow();
  expect(() => check({ ...onlyLedger, reason: "MISSING_EXTERNAL" })).toThrow();
  expect(() => checkLine(page, { ...row(page, "RECON-04"), id: "M-1--1" })).toThrow();
  expect(() => reconAction(actor(), operationId, { ...observation, row: item, page })).toThrow();
  expect(() => reconAction(actor(), operationId, { ...explanation, row: item, page })).toThrow();
});

test("同额收款不能核实冻结差异，旧收款解释须拒绝，独立更正可核", () => {
  const available = w.line({
    ...row(difference),
    id: "D-1-99",
    code: "RECON-03",
    field: "AVAILABLE",
    recordedAt: "",
    recordedBy: "",
    proof: "",
  });
  const frozen = { ...available, field: "FROZEN" };
  const submit = (r: w.Line, body: { proof: string; reason: string; journalId?: string }) =>
    reconAction(actor(), operationId, {
      kind: "explain",
      page: { ...difference, items: [r] },
      row: r,
      input: body,
    });
  const receipt = { ...input, journalId: "J-CASH-1" };
  expect(JSON.parse(submit(available, receipt).body).journalId).toBe("J-CASH-1");
  expect(() => submit(frozen, receipt)).toThrow();
  expect(JSON.parse(submit(frozen, input).body)).not.toHaveProperty("journalId");
  const verification = row(verified).verification;
  if (!verification) throw Error("缺少核实回执");
  expect(() => checkLine(difference, { ...frozen, verification })).toThrow();
  checkLine(difference, { ...frozen, verification: { ...verification, journalId: "" } });
});

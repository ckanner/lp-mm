import * as w from "@lpmm/contracts/reconboard";
import { fireEvent, render, screen } from "@testing-library/react";
import { expect, test, vi } from "vitest";
import desks from "../../../../test/fixtures/exchange-desks.json";
import missing from "../../../../test/fixtures/missing-obligation.json";
import data from "../../../../test/fixtures/reconboard.json";
import { grants } from "../../../../test/reconExamples";
import { ReconRows } from "../../src/live/ReconRows";
import { checkBoard, checkLine } from "../../src/live/reconChecks";
import { bankable, explainable } from "../../src/live/reconWrites";
import { operator } from "../operator";

const page = w.page(data.full);
function view(raw: unknown, source = page) {
  const row = w.line(raw);
  const desk = {
    access: operator({
      organization: "issuer",
      role: "ops-reader",
      grants: [
        "OPS_CONTEXT",
        ...grants,
        "JOURNAL_READ",
        "EXTERNAL_READ",
        "REGISTRY_READ",
        "SETTLEMENT_READ",
      ],
    }),
    open: vi.fn(),
    submit: vi.fn(),
    target: "",
  };
  const shown = render(<ReconRows desk={desk} page={{ ...source, items: [row] }} />);
  fireEvent.click(screen.getByRole("button", { name: new RegExp(row.code) }));
  return { ...desk, ...shown };
}
const button = (name: string | RegExp) => screen.getByRole("button", { name });
const unavailable = () =>
  expect(
    screen.queryByRole("button", {
      name: /查流水|相关流水|查看履约|查看场所订单|核对原始成交|核对外部账户/,
    }),
  ).toBeNull();
test("缺失履约的原始占用编号只承认 SQL 持有记录，禁止泛化问号或误读为场所单", () => {
  const row = w.line(missing);
  checkLine(page, row);
  expect(row.reference).toBe("B1/H1/S?");
  w.line({ ...missing, reference: "B9223372036854775807/H9223372036854775807/S?" });
  for (const patch of [
    { reference: "B1/H1/S1" },
    { reference: "B1/H0/S?" },
    { reference: "B0/H1/S?" },
    { reference: "B1/H1/S?/J1" },
    { reference: "B01/H1/S?" },
    { reference: "B1/H1/S?x" },
    { reference: "B1/H1/S??" },
    { reference: "B9223372036854775808/H1/S?" },
    { reference: "B1/H9223372036854775808/S?" },
    { reference: "B1/H1/S?\n" },
    { code: "SETTLE-03" },
    { layer: "TRADING" },
    { field: "USED" },
    { observed: "MISSING" },
    { reason: "MISSING_INTERNAL" },
    { state: "UNKNOWN" },
    { severity: "NONE" },
    { difference: "0" },
  ])
    expect(() => w.line({ ...missing, ...patch })).toThrow();
  expect(() => w.line({ ...page.items[0], reference: "?" })).toThrow();
  const shown = view(row);
  expect(screen.getByText(/占用未关联履约/)).toBeVisible();
  unavailable();
  expect(shown.open).not.toHaveBeenCalled();
});
test("仅外部资料存在时关联号即使形似内部订单或账本也不能用于跳转", () => {
  for (const [code, reference] of [
    ["RECON-02", "H1/F1"],
    ["RECON-03", "BTC"],
    ["RECON-08", "broker"],
  ]) {
    const row = page.items.find((x) => x.code === code);
    const shown = view({
      ...row,
      reference,
      id: "D-1-456",
      expected: "",
      observed: "10",
      reason: "MISSING_INTERNAL",
      difference: null,
      severity: "RED",
      state: "DIFFERENCE",
    });
    unavailable();
    expect(screen.getByText(/只有外部编号/)).toBeVisible();
    shown.unmount();
  }
});
test("分录、核销、已用额度从原始批次提取可定位账户、动作及客户，不混用对冲与占用编号", () => {
  const rows = [
    [
      "RECON-04",
      "ENTRIES",
      "broker-margin",
      "USD",
      { ledgerKey: "broker-margin", currency: "USD" },
    ],
    ["RECON-08", "POSITION", "broker-pos", "USD", { ledgerKey: "broker-pos", currency: "USD" }],
    ["SETTLE-01", "EVIDENCE", "S8/A2/V3/J9", "USD", { referenceType: "JOURNAL", reference: "J-9" }],
    ["SETTLE-02", "EVIDENCE", "S8/A2/V3/J7", "BTC", { referenceType: "JOURNAL", reference: "J-7" }],
    ["SETTLE-03", "ELIGIBLE", "V1/J6", "USD", { referenceType: "JOURNAL", reference: "J-6" }],
    ["SETTLE-03", "PROOF", "J11", "USD", { referenceType: "JOURNAL", reference: "J-11" }],
    ["SETTLE-04", "USED", "client", "USD", { party: "client", currency: "USD" }],
  ] as const;
  for (const [code, field, reference, asset, ledger] of rows) {
    const shown = view({ ...page.items.find((x) => x.code === code), field, reference, asset });
    fireEvent.click(button("查看相关流水"));
    expect(shown.open).toHaveBeenCalledWith("journals", "", expect.objectContaining({ ledger }));
    if (field === "EVIDENCE") {
      fireEvent.click(button("查看履约 S-8"));
      expect(shown.open).toHaveBeenLastCalledWith("settlement", "S-8", expect.any(Object));
    }
    shown.unmount();
  }
});
test("占用核对只按真实履约号定位，试算只按明确币种定位，非法凭证不能误跳", () => {
  const hold = page.items.find((x) => x.field === "HOLD");
  const shown = view(hold);
  fireEvent.click(button("查看履约 S-1"));
  expect(shown.open).toHaveBeenCalledWith("settlement", "S-1", expect.any(Object));
  expect(screen.queryByRole("button", { name: /查看场所订单/ })).toBeNull();
  shown.unmount();
  for (const [code, field, reference] of [
    ["RECON-04", "TRIAL", "USD"],
    ["SETTLE-04", "DAILY", "2026-12-13"],
    ["SETTLE-04", "USED", "wrong/key"],
    ["SETTLE-04", "HOLD", "B1/H1/S9223372036854775808"],
    ["SETTLE-03", "PROOF", "J9223372036854775808"],
    ["SETTLE-03", "PROOF", "J01"],
  ]) {
    const proof = view({
      ...page.items.find((x) => x.code === code),
      field,
      reference,
      asset: "USD",
    });
    expect(screen.queryByRole("button", { name: /查看履约|查看相关流水/ })).toBeNull();
    fireEvent.click(button("按 USD 查流水"));
    expect(proof.open).toHaveBeenCalledWith(
      "journals",
      "",
      expect.objectContaining({ ledger: { ledgerKey: "", currency: "USD" } }),
    );
    proof.unmount();
  }
});

test("未映射的旧户按账本精度只读，不能冒充银行余额或补核", () => {
  const frame = w.page(desks);
  const btc = frame.items.find((x) => x.code === "RECON-09" && x.asset === "BTC");
  if (!btc) throw Error("缺少未映射旧户");
  expect(btc).toMatchObject({
    field: "MAPPING",
    reason: "UNMAPPED",
    state: "UNKNOWN",
    severity: "YELLOW",
  });
  checkLine(frame, btc);
  checkLine(frame, w.line({ ...btc, expected: "-0.000000000000000001" }));
  expect(bankable(btc)).toBe(false);
  expect(explainable(btc)).toBe(false);
  for (const patch of [
    { asset: "" },
    { asset: "BTC/USD" },
    { expected: "-0" },
    { expected: "" },
    { expected: "1e-5" },
    { expected: "0.0000000000000000001" },
    { field: "BALANCE", reason: "MISSING_EXTERNAL" },
  ])
    expect(() => checkLine(frame, w.line({ ...btc, ...patch }))).toThrow();
});
test("交易错户按冻结的交易户和基础币分别查账，不能降为相同总额或报价币", () => {
  const frame = w.page(desks);
  checkBoard(frame, { entity: frame.entity, batch: frame.batch }, { view: "layer" });
  const rows = frame.items.filter((x) => x.code === "RECON-05");
  expect(rows.map((r) => [r.account, r.difference])).toEqual([
    ["desk2", "-10"],
    ["exchange", "10"],
  ]);
  for (const row of rows) {
    const shown = view(row, frame);
    expect(
      screen.getByText(`本行只核对交易户 ${row.account} 的 EUR 余额。同币种的其他差异须分别核实。`),
    ).toBeVisible();
    fireEvent.click(button("查看相关流水"));
    expect(shown.open).toHaveBeenCalledWith("journals", "", {
      via: "reconboard",
      label: row.id,
      returnTarget: frame.batch,
      ledger: { ledgerKey: row.account, currency: "EUR" },
    });
    shown.unmount();
  }
  for (const patch of [
    { reference: "other" },
    { field: "ENTRIES" },
    { venue: "alpha" },
    { asset: "EUR" },
    { id: "M-7-1", reason: "", state: "MATCH", severity: "NONE", observed: "-18", difference: "0" },
    { difference: null },
  ])
    expect(() => checkLine(frame, w.line({ ...rows[0], ...patch }))).toThrow();
});
test("旧交易总额和无归属的风险腿不得擅自跳到某个同币种交易户", () => {
  const total = page.items.find((x) => x.code === "RECON-05");
  if (!total) throw Error("缺少历史交易总额");
  const old = view(total);
  expect(screen.queryByText(/本行只核对交易户/)).toBeNull();
  unavailable();
  old.unmount();
  const unknown = w.line({
    ...total,
    id: "D-1-22",
    state: "DIFFERENCE",
    severity: "RED",
    observed: "UNMAPPED",
    reason: "DIFFERENCE",
  });
  checkLine(page, unknown);
  view(unknown);
  expect(screen.getByText(/交易户或标的归属不清/)).toBeVisible();
  unavailable();
});

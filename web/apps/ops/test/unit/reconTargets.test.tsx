import * as w from "@lpmm/contracts/reconboard";
import { fireEvent, render, screen } from "@testing-library/react";
import { expect, test, vi } from "vitest";
import missing from "../../../../test/fixtures/missing-obligation.json";
import data from "../../../../test/fixtures/reconboard.json";
import { grants } from "../../../../test/reconExamples";
import { ReconRows } from "../../src/live/ReconRows";
import { checkLine } from "../../src/live/reconChecks";
import { operator } from "../operator";

const page = w.page(data.full);
function view(raw: unknown) {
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
  const shown = render(<ReconRows desk={desk} page={{ ...page, items: [row] }} />);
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

import { fireEvent, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { expect, test, vi } from "vitest";
import { Cash } from "../../src/Cash";
import { CheckEntries, compareEntries, type LedgerProof } from "../../src/CheckEntries";
import type { PanelContext } from "../../src/Console";
import {
  type CashGateway,
  type CashResult,
  type CashSnapshot,
  type Evidence,
  matchesAmount,
  sameExternal,
} from "../../src/ledger";

const source: Evidence = {
  entity: "HK",
  id: "IN",
  account: "BANK",
  statement: "BANK-88",
  line: "01",
  amount: "100",
  purpose: "RECEIPT",
  direction: "IN",
  party: "A",
  asset: "JPY",
  scale: 0,
  proof: "EV-88",
  at: "2026-12-12T13:00:00.000Z",
  related: "S-1",
  correction: "COR-88",
};
const current: CashSnapshot = {
  asOf: source.at,
  revision: "1",
  sources: [source],
  journal: [],
  findings: [],
};
const context: PanelContext = {
  section: "positions",
  target: undefined,
  visit: vi.fn(),
  writable: true,
  can: () => true,
  locked: false,
  hold: vi.fn(),
  record: vi.fn(),
  revoke: vi.fn(),
};
const button = (name: string) => screen.getByRole("button", { name });
const present = (text: string) => expect(document.body).toHaveTextContent(text);
test("外部业务键由法人、资金账户、外部流水、明细构成。金额和精度按币种核对", () => {
  expect(sameExternal(source, { ...source, id: "alias" })).toBe(true);
  for (const field of ["entity", "account", "statement", "line"])
    expect(sameExternal(source, { ...source, [field]: "wrong" })).toBe(false);
  expect(matchesAmount(source, "100")).toBe(true);
  for (const value of ["100.0", "1e2", "0", "-1", "99", ""])
    expect(matchesAmount(source, value)).toBe(false);
});
test("空目录、无差异不虚构凭证，无操作入口", () => {
  const cash: CashGateway = {
    current: () => ({ ...current, sources: [] }),
    save: vi.fn(),
    lookup: vi.fn(),
  };
  const view = render(<Cash cash={cash} context={context} differences={false} />);
  present("暂无可见流水");
  view.rerender(<Cash cash={cash} context={context} differences />);
  present("暂无对账差异");
  expect(screen.queryByRole("button")).toBeNull();
});
test("核对金额、证据编号和原因后才允许复核。冲突、重复和凭据拒绝不能显示登记成功", async () => {
  const user = userEvent.setup();
  const save = vi.fn<CashGateway["save"]>();
  const cash: CashGateway = { current: () => current, save, lookup: vi.fn() };
  render(<Cash cash={cash} context={context} differences={false} />);
  const field = screen.getByLabelText("核对流水金额");
  await user.type(field, "100.0");
  expect(field).toBeInvalid();
  present("金额或精度");
  const proof = screen.getByLabelText("核对证据编号");
  await user.type(proof, "other");
  present("证据编号与当前记录不符");
  fireEvent.change(field, { target: { value: "100" } });
  fireEvent.change(proof, { target: { value: source.proof } });
  expect(button("核对登记")).toBeDisabled();
  await user.type(screen.getByLabelText("登记原因"), "复核");
  await user.click(button("核对登记"));
  await user.click(button("返回修改"));
  await user.click(button("核对登记"));
  for (const [result, expected] of [
    [{ status: "conflict", current: { ...current, revision: "0" } }, "返回版本较旧"],
    [{ status: "duplicate", current }, "未重复入账"],
    [{ status: "invalid" }, "凭据、金额或原因不符"],
    [{ status: "conflict", current }, "记录版本已更新"],
  ] as [CashResult, string][]) {
    save.mockImplementationOnce(async ({ operationId }) => ({ operationId, result }));
    await user.click(button("确认登记"));
    present(expected);
    expect(screen.queryByText(/已记录。操作号/)).toBeNull();
  }
  expect(context.record).not.toHaveBeenCalled();
});

test("逐币、逐凭证验算，不允许靠不同货币、不同凭证或零金额伪配平", () => {
  const debit = {
    journal: "J-1",
    account: "VENUE",
    asset: "BTC",
    amount: "1.00",
    side: "DEBIT",
  } as const;
  const credit = { ...debit, account: "TRADING", side: "CREDIT" } as const;
  const valid: LedgerProof = {
    reference: "核对",
    base: "BTC",
    counter: "USD",
    scale: { BTC: 2, USD: 2 },
    lines: [debit, credit],
  };
  expect(compareEntries(valid)).toMatchObject({ quantity: "-1.00", gross: "0.00" });
  for (const proof of [
    { ...valid, base: "same" },
    { ...valid, counter: "same" },
    { ...valid, counter: "BTC" },
    { ...valid, lines: [] },
    { ...valid, lines: [debit] },
    { ...valid, lines: [debit, { ...credit, asset: "USD" }] },
    { ...valid, lines: [debit, { ...credit, journal: "J-2" }] },
    { ...valid, lines: [debit, { ...credit, asset: "EUR" }] },
    { ...valid, lines: [debit, { ...credit, amount: "0.00" }] },
    { ...valid, lines: [{ ...debit, account: "EXPENSE" as const }, credit] },
  ])
    expect(compareEntries(proof)).toBeUndefined();
  render(<CheckEntries proof={{ ...valid, lines: [] }} />);
  present("无法逐币配平");
});

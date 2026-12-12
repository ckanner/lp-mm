import { fireEvent, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { expect, test, vi } from "vitest";
import type { PanelContext } from "../../src/Console";
import { SettlementPanel } from "../../src/SettlementPanel";
import {
  allowed,
  type Obligation,
  type SettlementBook,
  type SettlementGateway,
  type Source,
} from "../../src/settlement";

const source: Source = {
  id: "IN",
  journal: "J1",
  proof: "V1",
  direction: "IN",
  asset: "USD",
  scale: 2,
  amount: "10.00",
  remaining: "10.00",
  maximum: "5.00",
  correction: "",
};
const side = { asset: "USD", requested: "5.00", settled: "0.00", open: "5.00", scale: 2 };
const obligation: Obligation = {
  id: "S2",
  usageId: "U2",
  reserve: "5.00",
  incoming: side,
  outgoing: { ...side, asset: "HKD" },
  state: "RECEIVABLE",
  sources: [source],
  allocations: [],
};
const current: SettlementBook = {
  party: "CP",
  version: "2",
  policyVersion: "6",
  cashVersion: "10",
  asOf: "2026-12-12T13:00:00.000Z",
  obligation,
  capacity: {
    limit: "100.00",
    line: "80.00",
    daily: "5.00",
    used: "5.00",
    available: "75.00",
    gap: "0.00",
    status: "READY",
  },
};
const context: PanelContext = {
  section: "parties",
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
const fill = (field: string | RegExp, value: string) =>
  fireEvent.change(screen.getByLabelText(field), { target: { value } });
test("允许金额取证据和义务较小值，未入账与冲正凭证始终拒绝", () => {
  expect(allowed(source, "5")).toBe(true);
  for (const amount of ["0", "-1", "5.01", "1.001", "1e-2"])
    expect(allowed(source, amount)).toBe(false);
  for (const change of [{ journal: "" }, { correction: "J2" }, { maximum: "0" }])
    expect(allowed({ ...source, ...change }, "1")).toBe(false);
});
test("冲突回执核对机构、义务及三个版本，旧结果不能覆盖", async () => {
  const user = userEvent.setup();
  const gateway: SettlementGateway = { current: () => current, save: vi.fn(), lookup: vi.fn() };
  render(<SettlementPanel context={context} party="CP" gateway={gateway} />);
  for (const change of [
    { party: "diff" },
    { obligation: { ...obligation, id: "S1" } },
    { version: "1" },
    { cashVersion: "9" },
    { policyVersion: "5" },
    {},
  ]) {
    gateway.save = async ({ operationId }) => ({
      operationId,
      result: Object.keys(change).length
        ? { status: "conflict", current: { ...current, ...change } }
        : { status: "invalid" },
    });
    await user.click(button("分配 IN"));
    fill(/本次分配金额/, "5");
    fill("分配原因", "核实凭证");
    await user.click(button("核对分配"));
    await user.click(button("确认分配"));
    expect(document.body).toHaveTextContent(
      Object.keys(change).length ? "保留原记录" : "分配未生效",
    );
  }
  expect(context.record).not.toHaveBeenCalled();
});
test("未核实预存不显示有效凭证", () => {
  const book = {
    ...current,
    capacity: {
      ...current.capacity,
      deposit: {
        verified: "0",
        principal: "0",
        multiple: "1",
        withdrawal: "0",
        offset: "0",
        proof: "",
      },
    },
  };
  const gateway: SettlementGateway = { current: () => book, save: vi.fn(), lookup: vi.fn() };
  render(<SettlementPanel context={context} party="CP" gateway={gateway} />);
  expect(screen.getByText("尚未核实")).toBeVisible();
});

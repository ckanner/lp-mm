import * as w from "@lpmm/contracts/reconboard";
import { fireEvent, render, screen } from "@testing-library/react";
import { expect, test, vi } from "vitest";
import missing from "../../../../test/fixtures/missing-obligation.json";
import literal from "../../../../test/fixtures/recon-literal.json";
import raw from "../../../../test/fixtures/reconboard.json";
import { grants } from "../../../../test/reconExamples";
import { ReconRows } from "../../src/live/ReconRows";
import { checkBoard, checkLine } from "../../src/live/reconChecks";
import { operator } from "../operator";

const page = w.page(raw.full);
const btn = (name: string | RegExp) => screen.getByRole("button", { name });
function show(item: unknown) {
  // Replace only the original red order row. The sealed counts, sort order
  // and all other layers still have to pass the normal board checks.
  const board = w.page({
    ...page,
    items: page.items.map((row) => (row.id === "D-1-1" ? item : row)),
  });
  checkBoard(board, { entity: board.entity, batch: board.batch }, { view: "layer" });
  const desk = {
    access: operator({
      organization: board.entity,
      role: "ops-reader",
      grants: ["OPS_CONTEXT", ...grants, "JOURNAL_READ", "EXTERNAL_READ", "RISK_READ"],
    }),
    open: vi.fn(),
    submit: vi.fn(),
    target: "",
  };
  const view = render(<ReconRows desk={desk} page={{ ...board, items: [w.line(item)] }} />);
  fireEvent.click(btn(/RECON-02/));
  return { ...view, ...desk };
}

test("合法原号与缺失履约标记同名时保留原文和查单入口，纯数字编号也不用金额减法", () => {
  for (const [source, name, target, id] of [
    [literal.remote, "查看场所订单 H-1", "review", "H-1"],
    [{ ...literal.fill, asset: "BTC/USDT" }, "追溯外汇外单 H-7", "trace", "H-7"],
    [literal.digits, "查看场所订单 H-1", "review", "H-1"],
    [{ ...literal.digits, observed: "124" }, "查看场所订单 H-1", "review", "H-1"],
  ] as const) {
    const view = show(source);
    expect(screen.getByText("预期").nextElementSibling?.textContent).toBe(source.expected);
    expect(screen.getByText("实测").nextElementSibling?.textContent).toBe(source.observed);
    expect(btn(/RECON-02/)).toHaveTextContent(/原号比对.*红/);
    expect(screen.getByText("核对方式").nextElementSibling).toHaveTextContent("按原号逐字比对");
    expect(view.container).not.toHaveTextContent(/占用未关联履约|实测－预期|无可比差额/);
    fireEvent.click(btn(name));
    expect(view.open).toHaveBeenCalledWith(
      target,
      id,
      expect.objectContaining({ returnTarget: "B-1" }),
    );
    fireEvent.click(btn("查看相关流水"));
    expect(view.open).toHaveBeenLastCalledWith(
      "journals",
      "",
      expect.objectContaining({ ledger: { referenceType: "HEDGE", reference: id } }),
    );
    view.unmount();
  }
});

test("等待远端原号时区分内部占位和场所原文，只允许在预期侧提示未确认", () => {
  const view = show(literal.awaiting);
  expect(screen.getByText("预期").nextElementSibling).toHaveTextContent("尚未确认远端单号");
  expect(screen.getByText("实测").nextElementSibling?.textContent).toBe("UNKNOWN");
  expect(view.container).not.toHaveTextContent("[UNCONFIRMED]");
  expect(() => w.line({ ...literal.awaiting, field: "ORDER_ID" })).toThrow();
  expect(() => w.line({ ...literal.awaiting, observed: "[UNCONFIRMED]" })).toThrow();
  expect(() => w.line({ ...literal.awaiting, expected: "[other]" })).toThrow();
  checkLine(
    page,
    w.line({
      ...literal.awaiting,
      observed: "",
      reason: "MISSING_EXTERNAL",
      state: "UNKNOWN",
      severity: "YELLOW",
    }),
  );
});

test("仅有外部记录的同名原号仍不能跳内部订单或履约", () => {
  const view = show({
    ...literal.remote,
    expected: "",
    observed: "NO_OBLIGATION",
    reason: "MISSING_INTERNAL",
    orderKind: undefined,
  });
  expect(screen.getByText(/只有外部编号/)).toBeVisible();
  expect(view.container).not.toHaveTextContent(
    /占用未关联履约|查看相关流水|查看场所订单|追溯外汇外单|查看履约/,
  );
  expect(view.open).not.toHaveBeenCalled();
});

test("原号相符、差异及两侧各自缺失须和结论一致，不能填造数字差额", () => {
  for (const sample of [literal.remote, literal.fill]) {
    const matched = {
      ...sample,
      id: "M-1-9",
      expected: "NO_OBLIGATION",
      observed: "NO_OBLIGATION",
      reason: "",
      state: "MATCH",
      severity: "NONE",
    };
    const absent = {
      ...sample,
      expected: "NO_OBLIGATION",
      observed: "",
      reason: "MISSING_EXTERNAL",
      state: "UNKNOWN",
      severity: "YELLOW",
    };
    const outside = {
      ...sample,
      expected: "",
      observed: "NO_OBLIGATION",
      reason: "MISSING_INTERNAL",
      orderKind: undefined,
    };
    for (const good of [
      matched,
      absent,
      outside,
      { ...sample, expected: "001", observed: "1" },
      { ...sample, expected: "9".repeat(38), observed: "0.000000000000000001" },
      { ...sample, expected: "MISSING_INTERNAL", observed: "UNMAPPED" },
    ]) {
      checkLine(page, w.line(good));
    }
    for (const bad of [
      { ...matched, observed: "other" },
      { ...matched, expected: "", observed: "" },
      { ...sample, expected: sample.observed },
      { ...sample, expected: "" },
      { ...sample, observed: "" },
      { ...absent, observed: "other" },
      { ...outside, expected: "wrong" },
      { ...sample, expected: "123", observed: "124", difference: "1" },
      { ...sample, expected: "123", observed: "123.0", difference: "0" },
      { ...sample, code: "RECON-01" },
      { ...sample, layer: "SETTLEMENT" },
      { ...sample, field: "FEE" },
      { ...sample, expected: "?" },
      { ...sample, observed: "?" },
      { ...sample, reference: missing.reference },
    ])
      expect(() => checkLine(page, w.line(bad))).toThrow();
  }
  expect(() => w.line({ ...missing, expected: "NO_OBLIGATION" })).toThrow();
  const amount = { ...literal.digits, field: "QUANTITY", difference: "0" };
  expect(() => checkLine(page, w.line(amount))).toThrow();
  checkLine(page, w.line({ ...amount, observed: "124", difference: "1" }));
});

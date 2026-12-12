import { act, fireEvent, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { expect, test, vi } from "vitest";
import type { PanelContext } from "../../src/Console";
import { Review } from "../../src/ExternalReview";
import type { ReviewCase, ReviewGateway } from "../../src/review";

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
const at = "2026-12-12T13:00:00.000Z";
const item: ReviewCase = {
  external: {
    id: "H-9",
    side: "SELL",
    state: "UNVERIFIED",
    revision: "5",
    venue: "B",
    requested: "0.10",
    confirmed: "0.00",
    held: "0.10",
    lastEvent: at,
    fills: [],
  },
  account: "M-10",
  asset: "BTC",
  pair: "BTC/USD",
  checkedAt: at,
  released: "0.00",
  sendable: "0.00",
  evidence: [],
};
const button = (name: string) => screen.getByRole("button", { name });
const present = (text: string) => expect(document.body).toHaveTextContent(text);

test("原单读取中禁用核查，断网、跨单和过期结果均保留最后可信版本", async () => {
  const user = userEvent.setup();
  let finish: (value: ReviewCase) => void = () => {};
  const gateway: ReviewGateway = {
    current: () => item,
    proofs: [],
    inspect: () =>
      new Promise((resolve) => {
        finish = resolve;
      }),
    save: vi.fn(),
    lookup: vi.fn(),
  };
  render(<Review context={context} gateway={gateway} />);
  present("卖出");
  for (const changed of [{ id: "H-99" }, { revision: "4" }]) {
    await user.click(button("查询场所原单"));
    expect(button("查证中…")).toBeDisabled();
    await act(async () => finish({ ...item, external: { ...item.external, ...changed } }));
    present("保留最后可信证据");
    present("版本 5");
  }
  gateway.inspect = vi.fn().mockRejectedValue(new Error("offline"));
  await user.click(button("查询场所原单"));
  present("查证中断");
});
test("异单回执和旧版本均禁止覆盖，确认后查回也检查外单及版本", async () => {
  const user = userEvent.setup();
  const gateway: ReviewGateway = {
    current: () => item,
    proofs: [{ proof: "V1", at, cumulative: "0.00" }],
    inspect: vi.fn(),
    save: vi.fn().mockRejectedValue(new Error()),
    lookup: vi.fn(),
  };
  render(<Review context={context} gateway={gateway} />);
  for (const changed of [{ id: "H-10" }, { revision: "3" }]) {
    gateway.lookup = async (operationId) => ({
      operationId,
      result: {
        status: "conflict",
        current: { ...item, external: { ...item.external, ...changed } },
      },
    });
    fireEvent.change(screen.getByLabelText("已验证凭据编号"), { target: { value: "V1" } });
    fireEvent.change(screen.getByLabelText("核查原因"), { target: { value: "核实撤单" } });
    await user.click(button("核对凭据"));
    await user.click(button("确认提交凭据"));
    await user.click(button("查询原操作"));
    present("外单或版本不匹配");
    present("版本 5");
  }
});

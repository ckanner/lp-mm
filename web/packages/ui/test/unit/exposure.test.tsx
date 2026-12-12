import { render, screen } from "@testing-library/react";
import { expect, test } from "vitest";
import { Exposure, type RiskSnapshot } from "../../src/Exposure";

test("可用量未知、快照过时及明确停发分别提示，未知限额不可渲染成数字零", () => {
  const snapshot: RiskSnapshot = {
    revision: "1",
    serverTime: "2026-12-12T13:00:00.000Z",
    asOf: "2026-12-12T12:59:59.000Z",
    expiresAt: "2026-12-12T13:00:30.000Z",
    positions: [
      {
        pair: "BTC/USDT",
        net: "-2",
        band: null,
        pending: "1",
        side: "BUY",
        sendable: null,
        averagePrice: "70000",
        realized: "0",
        unrealized: null,
        limit: null,
        reason: "OVER_BAND",
        since: null,
      },
    ],
    balances: [],
    aggregate: { asset: "USDT", exposure: null, limit: null },
  };
  const view = render(<Exposure snapshot={snapshot} stale={false} blocked={false} />);
  expect(document.body).toHaveTextContent("未知 / 未知 USDT");
  expect(document.body).toHaveTextContent("状态始于 未知");
  expect(document.body).toHaveTextContent("持仓带 未知");
  expect(screen.getByText("可新增买入").nextElementSibling).toHaveTextContent("未知");
  view.rerender(<Exposure snapshot={snapshot} stale={true} blocked={false} />);
  expect(screen.getByText("可新增买入").nextElementSibling).toHaveTextContent("待刷新");
  view.rerender(<Exposure snapshot={snapshot} stale={false} blocked={true} />);
  expect(screen.getByText("可新增买入").nextElementSibling).toHaveTextContent("已暂停");
});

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
    aggregate: { asset: "USDT", exposure: null, limit: null, combined: null },
  };
  const view = render(<Exposure snapshot={snapshot} stale={false} blocked={false} />);
  expect(document.body).toHaveTextContent("机构风险占用 / 限额 未知 / 未知 USDT");
  expect(document.body).toHaveTextContent("含兑换合计敞口 未知 USDT");
  expect(document.body).toHaveTextContent("状态始于 未知");
  expect(document.body).toHaveTextContent("持仓带 未知");
  expect(document.body).toHaveTextContent("未实现损益不可用（缺少当前行情）");
  expect(screen.getByText("可新增买入").nextElementSibling).toHaveTextContent("未知");
  view.rerender(<Exposure snapshot={snapshot} stale={true} blocked={false} />);
  expect(screen.getByText("可新增买入").nextElementSibling).toHaveTextContent("待刷新");
  view.rerender(<Exposure snapshot={snapshot} stale={false} blocked={true} />);
  expect(screen.getByText("可新增买入").nextElementSibling).toHaveTextContent("已暂停");
});

test("两站按币种显示账面净头寸与原余额，不重算保证金，区分负数、零和未知", () => {
  const base = { bank: null, broker: null, venue: null, margin: null, custody: null, client: null };
  const frame: RiskSnapshot = {
    revision: "1",
    serverTime: "2026-12-12T13:00:00.000Z",
    asOf: "2026-12-12T12:59:59.000Z",
    expiresAt: "2026-12-12T13:00:30.000Z",
    aggregate: { asset: "USD", exposure: "333", limit: null, combined: "5333.5" },
    positions: [],
    balances: [
      { ...base, asset: "BTC", net: "1.95", venue: "2" },
      { ...base, asset: "USDT", net: "203503.5", venue: "200000" },
      { ...base, asset: "ETH", net: "-9007199254740993.123456789123456789" },
      {
        asset: "USD",
        net: "-10",
        bank: "100",
        venue: "15",
        broker: "-40",
        margin: "20",
        custody: "35",
        client: "-100",
      },
      { ...base, asset: "GBP", net: "0" },
      { ...base, asset: "HKD", net: null, venue: "10" },
    ],
  };
  const view = render(<Exposure snapshot={frame} stale={false} blocked={false} />);
  const table = screen.getByRole("table", { name: "各币种头寸与保证金" }) as HTMLTableElement;
  const rows = () =>
    Array.from(table.rows, (row) => Array.from(row.cells, (cell) => cell.textContent));
  expect(rows()).toEqual([
    ["币种", "已记账净头寸", "银行", "交易所", "经纪商", "托管资产", "客户往来", "保证金"],
    ["BTC", "1.95", "未知", "2", "未知", "未知", "未知", "未知"],
    ["USDT", "203,503.5", "未知", "200,000", "未知", "未知", "未知", "未知"],
    [
      "ETH",
      "-9,007,199,254,740,993.123456789123456789",
      "未知",
      "未知",
      "未知",
      "未知",
      "未知",
      "未知",
    ],
    ["USD", "-10", "100", "15", "-40", "35", "-100", "20"],
    ["GBP", "0", "未知", "未知", "未知", "未知", "未知", "未知"],
    ["HKD", "未知", "未知", "10", "未知", "未知", "未知", "未知"],
  ]);
  expect(
    Array.from(table.querySelectorAll("tbody tr:first-child td"), (cell) =>
      cell.getAttribute("data-label"),
    ),
  ).toEqual(rows()[0]?.slice(1));
  expect(document.body).toHaveTextContent("未接入或无法核对的余额显示为未知");
  expect(document.body).toHaveTextContent("客户应收应付和保证金");
  expect(document.body).toHaveTextContent("托管资产与客户往来之和减去保证金即为净头寸");
  expect(document.body).toHaveTextContent("不等于可用余额");
  // The limit is set against the institutions alone.
  expect(document.body).toHaveTextContent("机构风险占用 / 限额 333 / 未知 USD");
  expect(document.body).toHaveTextContent("含兑换合计敞口 5,333.5 USD");
  view.rerender(<Exposure snapshot={frame} stale blocked />);
  expect(rows()[1]?.[1]).toBe("1.95");
  view.rerender(<Exposure snapshot={{ ...frame, balances: [] }} stale={false} blocked={false} />);
  expect(document.body).toHaveTextContent("净头寸未知");
});

import { reviewCase } from "@lpmm/contracts/operations";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, expect, test } from "vitest";
import sample from "../../../../test/fixtures/operations.json";
import {
  externalId,
  externalScope,
  largeOrder,
  part,
  required,
  reviewReason,
} from "../../../../test/reviewPages";
import Operations from "../../src/live/Operations";
import { matchReview } from "../../src/live/ReviewDetails";
import { reviewAmounts } from "../../src/live/reviewAmounts";
import { operator, reply } from "../operator";

const order = sample.reviewCase;
const original = required(order.preview.fills[0]);
const fresh = required(order.preview.fills[1]);
const amountLabel = "新增计价金额（不含费）";
const normal = "仅计新成交，以核查回执为准。";
const feeConflict = "手续费币种冲突，仅核实原始回报。";

afterEach(() => sessionStorage.clear());

async function confirm(...pages: unknown[]) {
  const access = operator({ grants: externalScope });
  for (const data of pages) access.request.mockResolvedValueOnce(reply(data));
  render(<Operations access={access} />);
  const click = (name: string) => fireEvent.click(screen.getByRole("button", { name }));
  const edit = (name: string, value: string) =>
    fireEvent.change(screen.getByLabelText(name), { target: { value } });
  edit("外单号", externalId);
  click("查询外单号");
  await screen.findByLabelText("场所凭据编号");
  edit("场所凭据编号", order.proof);
  edit("操作原因", reviewReason);
  click("复核凭据核查");
  const submit = screen.getByRole("button", { name: "确认凭据核查" });
  expect(submit).toBeEnabled();
  const panel = required(submit.closest(".ops-edit"));
  expect(panel.querySelector("input,textarea,select")).toBeNull();
  expect(access.request).toHaveBeenCalledTimes(pages.length);
  const facts = new Map<string, string>();
  for (const dt of panel.querySelectorAll("dl.facts dt")) {
    const label = required(dt.textContent);
    expect(facts.has(label)).toBe(false);
    facts.set(label, required(dt.nextElementSibling?.textContent));
  }
  cleanup();
  return Object.fromEntries(facts);
}

function report(fills: (typeof fresh)[], filled: string) {
  return { ...order, preview: { ...order.preview, filled, fills } };
}

test("外单复核框锁定场所账户、交易对和买入方向，排除已入账的数量金额及手续费", async () => {
  const facts = await confirm(
    report([{ ...original, fee: "0.00008", feeAsset: "BTC" }, fresh], "0.06"),
  );
  expect(facts).toMatchObject({
    原外单: order.externalId,
    场所原号: order.clientId,
    场所: "SPOT-A",
    账户: "A-01",
    交易对: "BTC/USDT",
    方向: "买入 BTC，支付 USDT",
    场所订单号: order.preview.remoteId,
    已入账成交: "0.04 BTC",
    场所累计成交: "0.06 BTC",
    仍在途: "0.06 BTC",
    核查提示: normal,
    待核新增成交: "1 笔 · 0.02 BTC",
    [amountLabel]: "1,399.98 USDT",
    新增手续费: "0.00002 BTC",
    原凭据: order.proof,
    操作原因: reviewReason,
  });
});

test("卖出逐笔计价超安全整数且尾数达十八位，费用另计", async () => {
  const data = report(
    [
      { ...fresh, quantity: "0.03", price: "9007199254740993.01", fee: "0.0002", feeAsset: "USDT" },
      original,
      {
        ...fresh,
        fillId: "T-2",
        quantity: "0.029999999999999999",
        price: "1",
        fee: "0.000000000000000001",
        feeAsset: "USDT",
      },
    ],
    "0.099999999999999999",
  );
  expect(await confirm({ ...data, side: "SELL" })).toMatchObject({
    方向: "卖出 BTC，收取 USDT",
    核查提示: normal,
    待核新增成交: "2 笔 · 0.059999999999999999 BTC",
    [amountLabel]: "270,215,977,642,229.820299999999999999 USDT",
    新增手续费: "0.000200000000000001 USDT",
  });
});

test("大件外单收齐三页，乱序同号跨页和当前组都不改变应核对的小计", async () => {
  const data = largeOrder(57, 124);
  const { fills } = required(data.preview);
  for (const [index, fee] of [
    [0, "0.0003"],
    [57, "0.000002"],
    [123, "0.000001"],
  ] as const) {
    Object.assign(required(fills[index]), { fee, feeAsset: "USDT" });
  }
  required(fills[123]).price = "70001";
  expect(await confirm(part(data, 0), part(data, 50), part(data, 100))).toMatchObject({
    场所累计成交: "0.00124 BTC",
    已入账成交: "0.00057 BTC",
    核查提示: normal,
    待核新增成交: "67 笔 · 0.00067 BTC",
    [amountLabel]: "46.90001 USDT",
    新增手续费: "0.000003 USDT",
  });
});

test("场所回报全为同号或首次未成交，明确只核状态，已记的成交与费用不重复", async () => {
  for (const data of [
    report([{ ...original, fee: "0.00001", feeAsset: "BTC" }], "0.04"),
    largeOrder(0, 0),
  ])
    expect(await confirm(data)).toMatchObject({
      核查提示: "仅核实状态，无新增成交。",
      待核新增成交: "0 笔 · 0 BTC",
      [amountLabel]: "0 USDT",
      新增手续费: "0",
    });
});

test("可新增委托为零也能核实恰好填满在途的成交，不能当成另发额度", async () => {
  const complete = report([original, { ...fresh, quantity: "0.06" }], "0.1");
  expect(
    await confirm({
      ...complete,
      sendable: "0",
      state: "OPEN",
      preview: { ...complete.preview, status: "FILLED" },
    }),
  ).toMatchObject({
    核查提示: normal,
    场所状态: "完整成交",
    场所累计成交: "0.1 BTC",
    待核新增成交: "1 笔 · 0.06 BTC",
    [amountLabel]: "4,199.94 USDT",
  });
});

test("跨币手续费按币种分别相加，提示独立回报不能作为已批准的记账金额", async () => {
  const data = report(
    [
      original,
      fresh,
      { ...fresh, fillId: "T-2", fee: "0.01", feeAsset: "USDT" },
      { ...fresh, fillId: "T-3", quantity: "0.01", fee: "0.00001" },
    ],
    "0.09",
  );
  expect(await confirm(data)).toMatchObject({
    待核新增成交: "3 笔 · 0.05 BTC",
    [amountLabel]: "3,499.95 USDT",
    核查提示: feeConflict,
    新增手续费: "0.00003 BTC、0.01 USDT",
  });
  // One fee basis applies to the original order even when the earlier fee
  // does not enter the new subtotal.
  for (const conflict of [
    report([{ ...original, fee: "0.1", feeAsset: "USDT" }, fresh], "0.06"),
    { ...order, side: "SELL" },
    report([original, { ...fresh, feeAsset: "ETH" }], "0.06"),
  ])
    expect((await confirm(conflict)).核查提示).toBe(feeConflict);
});

test("买入手续费逐笔判断，合计正常也不能掩盖某一笔已无净收币", async () => {
  for (const [fee, total] of [
    ["0.02", "0.02002 BTC"],
    ["0.020000000000000001", "0.020020000000000001 BTC"],
  ] as const) {
    const data = report([original, { ...fresh, fillId: "T-2", fee }, fresh], "0.08");
    expect(reviewAmounts(matchReview(reviewCase(data))).conflict).toBe(true);
    expect(await confirm(data)).toMatchObject({
      核查提示: "单笔手续费不低于买入数量，仅核实原始回报。",
      待核新增成交: "2 笔 · 0.04 BTC",
      新增手续费: total,
    });
  }
  for (const entry of [
    { ...fresh, fee: "0.019999999999999999" },
    { ...fresh, fee: "5", feeAsset: "USDT" },
  ]) {
    const data = report([original, entry], "0.06");
    expect(reviewAmounts(matchReview(reviewCase(data))).conflict).toBe(false);
    expect((await confirm(data)).核查提示).toBe(normal);
  }
});

const unknown = {
  待核新增成交: "未知",
  [amountLabel]: "未知",
  新增手续费: "未知",
};
test("冲突、漏报旧号、超在途或同币对仅核实，不按累计减已入账猜新增", async () => {
  for (const [data, reason] of [
    [report([fresh], "0.02"), "场所漏报已入账成交"],
    [report([{ ...original, comparison: "DIFFERENT" }, fresh], "0.06"), "同号成交明细冲突"],
    [report([{ ...original, price: "69999" }, fresh], "0.06"), "同号成交明细冲突"],
    [{ ...order, held: "0.01", released: "0.05" }, "新增数量超过在途数量"],
    [{ ...order, pair: "BTC/BTC" }, "交易对币种冲突"],
  ] as const) {
    expect(await confirm(data)).toMatchObject({
      ...unknown,
      核查提示: `${reason}，仅核实凭据。`,
    });
  }
});

test("逐笔计价检查小数与位数上限，合计正好整分也不能掩盖两笔超精度", async () => {
  const fraction = (quantity: string, price: string, fillId = fresh.fillId) => ({
    ...fresh,
    quantity,
    price,
    fillId,
    fee: "0",
    feeAsset: "",
  });
  for (const data of [
    report([original, fraction("0.000000000000000001", "0.1")], "0.040000000000000001"),
    report([original, fraction("0.021", "9".repeat(38))], "0.061"),
    { ...order, pair: "BTC/JPY" },
    {
      ...report([original, fraction("0.001", "69999"), fraction("0.019", "69999", "T-2")], "0.06"),
      pair: "BTC/USD",
    },
  ])
    expect(await confirm(data)).toMatchObject({
      ...unknown,
      核查提示: "逐笔计价金额超出入账精度或范围，仅核实凭据。",
    });
  expect(await confirm({ ...order, pair: "BTC/USD" })).toMatchObject({
    核查提示: normal,
    [amountLabel]: "1,399.98 USD",
  });
  const added = report([original, fraction("0.02", "70000")], "0.06");
  expect(await confirm({ ...added, pair: "BTC/JPY" })).toMatchObject({
    核查提示: normal,
    [amountLabel]: "1,400 JPY",
    新增手续费: "0",
  });
});

test("原件未完整时禁止把首页或缺失预览当作零笔", () => {
  for (const input of [part(largeOrder(0, 51), 0), largeOrder(4, null)]) {
    const data = reviewCase(input);
    const result = reviewAmounts(matchReview(data));
    expect(result.conflict).toBe(true);
    expect(Object.fromEntries(result.facts)).toEqual({
      ...unknown,
      核查提示: "场所明细不完整，仅核实凭据。",
    });
  }
});

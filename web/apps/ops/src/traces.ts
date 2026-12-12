import type { TraceReport } from "@lpmm/operations/queries";

const asOf = "2026-12-12T13:04:30.000Z";
const facts = { asOf, revision: "61", serverTime: asOf, expiresAt: "2026-12-12T13:05:00.000Z" };
const clear = [
  {
    code: "RECON-01",
    label: "净量与持仓变化",
    state: "MATCHED",
    reason: "同向口径下的客户腿与已确认对冲成交可以解释持仓变化。",
  },
  {
    code: "RECON-02",
    label: "外单累计量",
    state: "MATCHED",
    reason: "已收到最终回报，逐笔成交与场所累计量一致。",
  },
  {
    code: "RECON-03",
    label: "场所余额",
    state: "MATCHED",
    reason: "已核对相同截止时点的可用与冻结金额。",
  },
  { code: "RECON-04", label: "法人逐币平衡", state: "MATCHED", reason: "各币种借贷分别平衡。" },
  {
    code: "RECON-05",
    label: "基础币与敞口",
    state: "MATCHED",
    reason: "基础币交易户与对应标的净敞口方向相反。",
  },
  { code: "RECON-06", label: "持仓流水", state: "MATCHED", reason: "期初加变动等于当前持仓。" },
  {
    code: "RECON-07",
    label: "客户成交金额",
    state: "MATCHED",
    reason: "按成交时腿价、点差与舍入规则还原金额。",
  },
  {
    code: "RECON-08",
    label: "经纪商未了结头寸",
    state: "MATCHED",
    reason: "经纪商报告已核对，保证金分开列示。",
  },
  {
    code: "STL-01",
    label: "履约应收",
    state: "MATCHED",
    reason: "原应收扣除已分配净款等于未收金额。",
  },
  {
    code: "STL-02",
    label: "履约应付",
    state: "MATCHED",
    reason: "原应付扣除已核实的交付净额等于未交金额。",
  },
  {
    code: "STL-03",
    label: "预存合格本金",
    state: "MATCHED",
    reason: "无重复认领，抵付部分不计入合格本金。",
  },
  {
    code: "STL-04",
    label: "未结占用",
    state: "MATCHED",
    reason: "机构占用与未核销义务的原始计量金额一致。",
  },
] as const;
const partial: TraceReport = {
  ...facts,
  orderId: "O-2088",
  quoteId: "Q-2087",
  party: "示例机构 A",
  side: "BUY",
  quantity: "0.10",
  price: "70080.00",
  amount: "7008.00",
  pair: "BTC/USDT",
  filledAt: "2026-12-12T13:02:09.000Z",
  obligationId: "S-2088",
  legs: [
    {
      id: "L-2088",
      pair: "BTC/USDT",
      type: "SPOT",
      quantity: "0.10",
      price: "70080.00",
      external: [
        {
          id: "H-7016",
          revision: "3",
          venue: "现货 A",
          side: "BUY",
          state: "UNVERIFIED",
          requested: "0.10",
          confirmed: "0.04",
          held: "0.06",
          lastEvent: "2026-12-12T13:02:12.000Z",
          fills: [
            {
              fillId: "E-418",
              quantity: "0.04",
              price: "70000.00",
              at: "2026-12-12T13:02:11.000Z",
            },
          ],
        },
      ],
    },
  ],
  entries: [
    {
      id: "J-8201",
      asset: "BTC",
      amount: "0.10",
      debit: "BTC 交易户",
      credit: "客户应付",
      source: "O-2088",
    },
    {
      id: "J-8202",
      asset: "USDT",
      amount: "7008.00",
      debit: "客户应收",
      credit: "USDT 交易户",
      source: "O-2088",
    },
    {
      id: "J-8203",
      asset: "BTC",
      amount: "0.04",
      debit: "现货 A 账户",
      credit: "BTC 交易户",
      source: "E-418",
    },
    {
      id: "J-8204",
      asset: "USDT",
      amount: "2800.00",
      debit: "USDT 交易户",
      credit: "现货 A 账户",
      source: "E-418",
    },
  ],
  evidence: [{ id: "V-418", source: "成交 E-418", asset: "BTC", amount: "0.04" }],
  batch: {
    zone: "UTC",
    id: "B-801",
    asOf,
    entity: "演示香港主体",
    cursor: "spot-A-418",
    checks: clear.map((row) => {
      if (row.code === "RECON-02")
        return {
          ...row,
          state: "UNVERIFIED",
          reason: "H-7016 只有 E-418 已确认，剩余 0.06 BTC 保留占用，禁止补发。",
        };
      if (row.code === "RECON-03")
        return {
          ...row,
          state: "DIFFERENCE",
          reason: "现货 A 的 USDT 账单与账面相差 −2.80，待核对手续费凭据。",
        };
      return row;
    }),
  },
};
const customer: TraceReport = {
  ...facts,
  orderId: "O-5816",
  quoteId: "Q-5816",
  party: "远岸投资",
  side: "BUY",
  quantity: "0.10",
  price: "546702.00",
  amount: "54670.20",
  pair: "BTC/HKD",
  filledAt: "2026-12-12T11:20:00.000Z",
  obligationId: "S-5816",
  legs: [
    {
      id: "L-5816-1",
      pair: "BTC/USDT",
      type: "SPOT",
      quantity: "0.10",
      price: "70090.00",
      external: [
        {
          id: "H-7017",
          revision: "2",
          venue: "现货 A",
          side: "BUY",
          state: "FILLED",
          requested: "0.10",
          confirmed: "0.10",
          held: "0.00",
          lastEvent: "2026-12-12T11:20:00.320Z",
          fills: [
            {
              fillId: "E-420",
              quantity: "0.10",
              price: "70020.00",
              at: "2026-12-12T11:20:00.320Z",
            },
          ],
        },
      ],
    },
    {
      id: "L-5816-2",
      pair: "USDT/USD",
      type: "ANCHOR",
      quantity: "7009.00",
      price: "1.00",
      external: [],
    },
    {
      id: "L-5816-3",
      pair: "USD/HKD",
      type: "FX",
      quantity: "7009.00",
      price: "7.8000",
      external: [
        {
          id: "H-8019",
          revision: "2",
          venue: "外汇 B",
          side: "BUY",
          state: "FILLED",
          requested: "7009.00",
          confirmed: "7009.00",
          held: "0.00",
          lastEvent: "2026-12-12T11:20:00.471Z",
          fills: [
            {
              fillId: "FX-800",
              quantity: "7009.00",
              price: "7.7990",
              at: "2026-12-12T11:20:00.471Z",
            },
          ],
        },
      ],
    },
  ],
  entries: [
    {
      id: "J-8301",
      asset: "BTC",
      amount: "0.10",
      debit: "BTC 交易户",
      credit: "客户应付",
      source: "O-5816",
    },
    {
      id: "J-8302",
      asset: "HKD",
      amount: "54670.20",
      debit: "客户应收",
      credit: "HKD 交易户",
      source: "O-5816",
    },
    {
      id: "J-8303",
      asset: "HKD",
      amount: "30000.00",
      debit: "银行户",
      credit: "客户应收",
      source: "IN-881",
    },
  ],
  evidence: [{ id: "IN-881", source: "远岸首笔来款", asset: "HKD", amount: "30000.00" }],
  batch: {
    zone: "UTC",
    id: "B-802",
    asOf,
    entity: "演示香港主体",
    cursor: "fx-B-800",
    checks: clear,
  },
};
export const traces = [partial, customer];

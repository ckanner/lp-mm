import { Desk, Facts } from "@lpmm/ui/Desk";

const inquiries = [
  {
    id: "R-3208",
    name: "澄海资本",
    context: "BTC / USDT",
    status: "客户买入",
    value: "0.10 BTC",
    time: "13:04:30",
    price: "70,090.00 USDT",
    amount: "7,009.00 USDT",
  },
  {
    id: "R-3207",
    name: "南湾资产",
    context: "USDT / HKD",
    status: "客户卖出",
    value: "200,000.00 USDT",
    time: "13:04:21",
    price: "7.7890 HKD",
    amount: "1,557,800.00 HKD",
  },
  {
    id: "R-3206",
    name: "内部账户 01",
    context: "ETH / USDT",
    status: "内部买入",
    value: "2.00 ETH",
    time: "13:03:58",
    price: "3,584.10 USDT",
    amount: "7,168.20 USDT",
  },
] as const;

export default function Readonly() {
  return (
    <Desk area="交易平台" title="询价工作台" listTitle="询价记录" records={inquiries}>
      {(item) => (
        <>
          <p className="context">
            {item.context}　·　{item.time} UTC
          </p>
          <div className="highlight">
            <span>{item.status === "客户卖出" ? "预计应收" : "预计应付"}</span>
            <strong>{item.amount}</strong>
          </div>
          <Facts
            values={[
              ["询价数量", item.value],
              ["参考单价", item.price],
            ]}
          />
          <div className="notice">
            <h3>待核价</h3>
            <p>请先核对交易主体、方向与数量。参考单价仅用于预览，选择询价不会提交订单。</p>
          </div>
        </>
      )}
    </Desk>
  );
}

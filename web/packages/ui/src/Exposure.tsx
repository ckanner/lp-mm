import type { ReactNode } from "react";
import { AmountText, grouped } from "./Amount";
import { useBusinessTime } from "./BusinessTime";
import { Facts } from "./Desk";
import "./exposure.css";

export type Position = Readonly<{
  pair: string;
  net: string;
  band: string | null;
  pending: string;
  side: "BUY" | "SELL";
  sendable: string | null;
  averagePrice: string;
  realized: string;
  unrealized: string | null;
  limit: string | null;
  reason: "UNVERIFIED" | "WAITING" | "DUE" | "OVER_BAND" | "SETTLED";
  externalOrderId?: string;
  since: string | null;
  dueAt?: string;
}>;
export type Balance = Readonly<{
  asset: string;
  net: string | null;
  bank: string | null;
  venue: string | null;
  broker: string | null;
  margin: string | null;
  custody: string | null;
  client: string | null;
}>;
export type RiskSnapshot = Readonly<{
  revision: string;
  serverTime: string;
  asOf: string;
  // The limit covers the exposure of the institutions. Combined adds the
  // conversions of the wallet.
  aggregate: Readonly<{
    asset: string;
    exposure: string | null;
    limit: string | null;
    combined: string | null;
  }>;
  expiresAt: string;
  positions: readonly Position[];
  balances: readonly Balance[];
}>;
const balanceColumns = [
  ["net", "已记账净头寸"],
  ["bank", "银行"],
  ["venue", "交易所"],
  ["broker", "经纪商"],
  ["custody", "托管资产"],
  ["client", "客户往来"],
  ["margin", "保证金"],
] as const;
const reason = {
  UNVERIFIED: "状态待核实 · 只查原单，不重发",
  WAITING: "带内等待",
  DUE: "到期待处理",
  OVER_BAND: "超过持仓带",
  SETTLED: "已对冲",
};
const fact = (value: string | null) => (value === null ? "未知" : grouped(value));
type OrderLink = (id: string) => ReactNode;
export function Exposure({
  snapshot,
  stale,
  blocked,
  orderLink,
}: {
  snapshot: RiskSnapshot;
  stale: boolean;
  blocked: boolean;
  orderLink?: OrderLink;
}) {
  const { at } = useBusinessTime();
  return (
    <div className="exposure">
      <div className="snapshot-line">
        <span>最后可信时点　{at(snapshot.asOf)}</span>
        <span>修订 {snapshot.revision}</span>
        <span>
          机构风险占用 / 限额　{fact(snapshot.aggregate.exposure)} /{" "}
          {fact(snapshot.aggregate.limit)} {snapshot.aggregate.asset}
        </span>
        <span>
          含兑换合计敞口　{fact(snapshot.aggregate.combined)} {snapshot.aggregate.asset}
        </span>
      </div>
      {stale && (
        <p className="warning" role="alert">
          数据已过期。保留最后快照供核查，不能据此新增对冲。
        </p>
      )}
      {blocked && (
        <p className="warning" role="status">
          停发控制生效中，暂停新增。未确认的存量外单继续查证。
        </p>
      )}
      {snapshot.positions.length === 0 && <p>暂无持仓快照</p>}
      <div className="exposure-list">
        {snapshot.positions.map((item) => (
          <PositionCard
            key={item.pair}
            item={item}
            stale={stale}
            blocked={blocked}
            orderLink={orderLink}
          />
        ))}
      </div>
      <section className="balance-table">
        <h2>币种头寸</h2>
        <p>
          已记账净头寸按账面正负数汇总，包含客户应收应付和保证金。银行、交易所、经纪商、托管资产与客户往来之和减去保证金即为净头寸，不等于可用余额。未接入或无法核对的余额显示为未知。
        </p>
        {snapshot.balances.length === 0 && <p>暂无已接入的账本科目，净头寸未知。</p>}
        <table>
          <caption className="visually-hidden">各币种头寸与保证金</caption>
          <thead>
            <tr>
              <th scope="col">币种</th>
              {balanceColumns.map(([field, label]) => (
                <th key={field} scope="col">
                  {label}
                </th>
              ))}
            </tr>
          </thead>
          <tbody>
            {snapshot.balances.map((row) => (
              <tr key={row.asset}>
                <th scope="row">{row.asset}</th>
                {balanceColumns.map(([field, label]) => (
                  <td key={field} data-label={label}>
                    {fact(row[field])}
                  </td>
                ))}
              </tr>
            ))}
          </tbody>
        </table>
      </section>
    </div>
  );
}

function PositionCard({
  item,
  stale,
  blocked,
  orderLink,
}: {
  item: Position;
  stale: boolean;
  blocked: boolean;
  orderLink: OrderLink | undefined;
}) {
  const { at } = useBusinessTime();
  const [base, counter] = item.pair.split("/") as [string, string];
  const band = item.band === null ? "未知" : `±${item.band} ${base}`;
  const action = item.side === "BUY" ? "买入" : "卖出";
  return (
    <section className="position-card">
      <div className="snapshot-line">
        <h2>{item.pair}</h2>
        <span>{reason[item.reason]}</span>
      </div>
      <div className="position-stats">
        <div>
          <span>实际净持仓</span>
          <strong>
            <AmountText value={item.net} unit={base} />
          </strong>
        </div>
        <div>
          <span>在途{action}</span>
          <strong>
            <AmountText value={item.pending} unit={base} />
          </strong>
        </div>
        <div>
          <span>可新增{action}</span>
          <strong>
            {stale ? (
              "待刷新"
            ) : blocked ? (
              "已暂停"
            ) : item.sendable === null ? (
              "未知"
            ) : (
              <AmountText value={item.sendable} unit={base} />
            )}
          </strong>
        </div>
      </div>
      <div className="snapshot-line">
        {item.externalOrderId ? (
          (orderLink?.(item.externalOrderId) ?? <span>外单 {item.externalOrderId}</span>)
        ) : (
          <span>持仓带 {band}</span>
        )}
        <span>{item.dueAt ? `原到期 ${at(item.dueAt)}` : `状态始于 ${at(item.since)}`}</span>
      </div>
      <details>
        <summary>持仓、限额与损益</summary>
        <Facts
          values={[
            ["持仓均价", `${grouped(item.averagePrice)} ${counter}`],
            [
              "未实现损益",
              item.unrealized === null
                ? "不可用（缺少当前行情）"
                : `${grouped(item.unrealized)} ${counter}`,
            ],
            ["已实现损益", `${grouped(item.realized)} ${counter}`],
            ["持仓带", band],
            ["标的上限", `${fact(item.limit)} ${base}`],
            ["状态开始", at(item.since)],
          ]}
        />
      </details>
    </section>
  );
}

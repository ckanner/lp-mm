import type { TradingLogEntry } from "@lpmm/contracts/operations";
import { useBusinessTime } from "@lpmm/ui/BusinessTime";
import { Facts } from "@lpmm/ui/Desk";

// Only these event types unambiguously used the original quote request ID.
// In particular, REJECT_QUOTE_EXPIRED can refer to an order or an override.
const quoteRefusals = new Map([
  ["REJECT_QUOTE_BOOK_STALE", "行情已过期"],
  ["REJECT_QUOTE_NO_ROUTE", "所需交易腿无可用来源"],
  ["REJECT_QUOTE_MARKET_CLOSED", "市场休市"],
  ["REJECT_QUOTE_DIRECTION_LIMIT", "方向额度受限"],
  ["REJECT_QUOTE_RISK_VALUATION", "风险估值不可用"],
]);
const refusals = new Map([
  ...quoteRefusals,
  ["REJECT_NO_QUOTE", "无可用报价"],
  ["REJECT_INVENTORY_UNKNOWN", "场所库存未知"],
  ["REJECT_LIMIT_EXCEEDED", "超出限制"],
  ["REJECT_QUOTE_EXPIRED", "报价已过期"],
  ["REJECT_INVALID_REQUEST", "请求无效"],
  ["REJECT_FORBIDDEN", "无操作授权"],
  ["REJECT_NOT_FOUND", "未找到授权记录"],
  ["REJECT_PRICE_CHANGED", "报价有变化"],
  ["REJECT_INSUFFICIENT_REMAINING", "剩余量不足"],
]);

export function TradeHelp() {
  return (
    <>
      <datalist id="trade-audit-actions">
        <option value="QUOTE_ADJUSTED">手工改价</option>
        {[...refusals].map(([code, label]) => (
          <option key={code} value={code}>
            {label}
          </option>
        ))}
      </datalist>
      <p className="ops-muted">
        按交易员编号查改价，事件码选
        QUOTE_ADJUSTED。可查原报价号、派生报价号或拒绝记录的关联编号。编号最长 64 位。
      </p>
    </>
  );
}

export function TradeEntry({ row }: { row: TradingLogEntry }) {
  const clock = useBusinessTime();
  const { trade, kind } = row,
    change = trade.adjustment;
  const details: [string, string][] = [
    ["审计事件号", trade.eventId],
    ["操作者", row.actor],
    ["渠道", trade.channel === "TRADER" ? "交易员" : "客户"],
    ["目标机构", trade.party],
    ["交易主体", trade.subject],
    ["交易事件码", kind],
  ];
  if (change) {
    const reason = row.reason.replace(
      /\p{Cf}/gu,
      (c) => `[U+${Number(c.codePointAt(0)).toString(16).toUpperCase()}]`,
    );
    details.push(
      ["原报价号", change.parentId],
      ["派生报价号", row.resourceId],
      ["币对", change.pair],
      ["客户方向", change.side === "BUY" ? "买入" : "卖出"],
      ["单档数量", change.quantity],
      ["原档价", change.priorPrice],
      ["派生价", change.price],
      ["改价原因", reason],
    );
  } else {
    details.push(
      [quoteRefusals.has(kind) ? "询价请求号" : "关联编号（请求、报价或订单）", row.resourceId],
      ["拒绝原因", refusals.get(kind) ?? row.reason],
    );
  }
  return (
    <details className="live-record">
      <summary>
        <span>{change ? "手工改价" : "交易请求"}</span>
        <span>{row.actor}</span>
        <span data-result={row.result}>{change ? "已派生报价" : "已拒绝"}</span>
        <time dateTime={row.at}>{clock.at(row.at)}</time>
      </summary>
      {change && <p className="ops-muted">此记录仅证明已派生报价，是否成交请核对原单。</p>}
      <Facts values={details} />
    </details>
  );
}

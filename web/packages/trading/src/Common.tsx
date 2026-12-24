import type { QuoteRequest, Receipt } from "@lpmm/contracts";
import { AmountText, grouped } from "@lpmm/ui/Amount";
import { isLive, QuoteClock } from "@lpmm/ui/Clock";
import { Facts } from "@lpmm/ui/Desk";
import type { ReactNode } from "react";
import { direction, type Market, pair, quoteSide, type Side } from "./pricing";
import type { Trade } from "./trade";
import "./workbench.css";

export function Instrument({ market }: { market: Market }) {
  return (
    <span className="instrument">
      {market.base} <span>/ {market.counter}</span>
    </span>
  );
}

export function SideControl({ side, onSide }: { side: Side; onSide: (next: Side) => void }) {
  return (
    <fieldset className="side-control">
      <legend className="visually-hidden">方向</legend>
      {(["BUY", "SELL"] as const).map((value) => (
        <button
          type="button"
          key={value}
          data-side={value}
          aria-pressed={side === value}
          onClick={() => onSide(value)}
        >
          <span aria-hidden="true">{value === "BUY" ? "↗" : "↘"}</span> {direction(value)}
        </button>
      ))}
    </fieldset>
  );
}

export function Total({
  side,
  value,
  unit,
}: {
  side: Side;
  value: string | undefined;
  unit: string;
}) {
  return (
    <div className="ticket-total">
      <span>本次{side === "BUY" ? "应付" : "应收"}</span>
      <strong>
        <AmountText value={value ?? "—"} unit={unit} />
      </strong>
    </div>
  );
}

const publicReason: Record<string, string> = {
  MARKET_CLOSED: "当前休市，请在开市后重新询价。",
  LIMIT_EXCEEDED: "本次交易超出限额，请调整数量。",
  NO_QUOTE: "暂时无法报价，请稍后重试。",
  INVENTORY_UNKNOWN:
    "场所账户余额未知，已停止报价和下单，仅可查看行情。Venue balances are unknown. Quotes and orders are paused.",
  PRICE_CHANGED: "价格已更新，请刷新报价并重新确认。",
  INSUFFICIENT_REMAINING: "可用数量已变，请刷新报价并重新选择。",
  QUOTE_EXPIRED: "报价已过期，请重新询价。",
  INVALID_AMOUNT: "数量或金额无效，请核对后重试。",
};

export function QuoteStatus({ trade }: { trade: Trade }) {
  const { stage, seconds } = trade;
  switch (stage.kind) {
    case "offline":
      return (
        <p role="alert" className="warning">
          当前离线，已停止提交。恢复网络后请重新询价。
        </p>
      );
    case "failed":
      return (
        <p role="alert" className="warning">
          {publicReason[stage.code] ?? "暂时无法报价，请稍后重试。"}
          {stage.requestId && (
            <span>
              {" "}
              询价请求号 <bdi>{stage.requestId}</bdi>
            </span>
          )}
        </p>
      );
    case "ready":
      return (
        <div className="quote-line">
          <span>报价 {stage.snapshot.quote.quoteId}</span>
          <QuoteClock seconds={seconds} />
        </div>
      );
    default:
      return null;
  }
}

export function isOutcome(stage: Trade["stage"]) {
  return (
    stage.kind === "pending" ||
    stage.kind === "rejected" ||
    stage.kind === "filled" ||
    stage.kind === "unavailable"
  );
}

type OutcomeProps = {
  trade: Trade;
  market: Market;
  name: string;
  onReset: () => void;
  onRepeat?: (receipt: Receipt) => void;
  children?: ReactNode;
};

export function ResultPanel({ trade, market, name, onReset, onRepeat, children }: OutcomeProps) {
  const { stage } = trade;
  if (stage.kind === "unavailable")
    return (
      <div className="trade-panel result">
        <h2>交易暂不可用</h2>
        <p role="alert">浏览器无法安全记录待查订单。请先检查本地存储和浏览器权限。</p>
      </div>
    );
  if (stage.kind === "pending") {
    const phase = { posting: "提交中", checking: "正在查询原单", unknown: "成交结果待核实" }[
      stage.phase
    ];
    return (
      <section className="trade-panel result">
        <p>{name}</p>
        <h2 aria-live="polite">{phase}</h2>
        <p>请保留客户订单号。查询未返回结果时，仍需联系机构核查，切勿重复提交。</p>
        <Facts values={[["客户订单号", stage.id]]} />
        <button
          type="button"
          className="primary"
          disabled={stage.phase !== "unknown"}
          onClick={trade.lookup}
        >
          查询原单
        </button>
      </section>
    );
  }
  if (stage.kind === "rejected") {
    const original = stage.previous.quote;
    return (
      <section className="trade-panel result">
        <p>
          {name} · {original.quoteId}
        </p>
        <h2 aria-live="polite">本次未成交</h2>
        <p>{publicReason[stage.code] ?? "请求未通过，请核对交易信息。"}</p>
        {stage.refresh ? (
          <button
            className="primary"
            type="button"
            onClick={() =>
              trade.request({ pair: original.pair, side: quoteSide(original.side) }, stage.previous)
            }
          >
            刷新报价
          </button>
        ) : (
          <button className="primary" type="button" onClick={onReset}>
            重新询价
          </button>
        )}
      </section>
    );
  }
  if (stage.kind !== "filled") return null;
  const { receipt, review, previous } = stage;
  const [base, counter] = receipt.pair.split("/") as [string, string];
  const side = quoteSide(receipt.side);
  const input: QuoteRequest = { pair: pair(market), side };
  const repeat =
    onRepeat && !review && previous && isLive(trade.seconds) && receipt.remainingLevels.length > 0;
  return (
    <section className="trade-panel result">
      <p className="eyebrow">
        {name} · {receipt.pair}
      </p>
      <h2 aria-live="polite" className="confirmed">
        <span aria-hidden="true">✓</span> 已成交
      </h2>
      {review && (
        <p role="alert" className="warning">
          已找回原单。请核查以下原始成交信息，勿重复操作。
        </p>
      )}
      <Total side={side} value={receipt.amount} unit={counter} />
      <Facts
        values={[
          ["订单号", receipt.orderId],
          ["成交号", receipt.fillId],
          ["客户订单号", receipt.clientOrderId],
          ["报价号", receipt.quoteId],
          [`${direction(side)}数量`, `${grouped(receipt.quantity)} ${base}`],
          ["成交单价", `${grouped(receipt.price)} ${counter}`],
          ["成交时间", receipt.filledAt.replace("T", " ").replace("Z", " UTC")],
          ["累计已成交", `${grouped(receipt.usedQuantity)} ${base}`],
          ["成交后余量", `${grouped(receipt.remainingQuantity)} ${base}`],
        ]}
      />
      {children}
      <div className="actions">
        {repeat && (
          <button
            className="primary"
            type="button"
            onClick={() => {
              onRepeat(receipt);
              trade.request(input, previous);
            }}
          >
            再次成交
          </button>
        )}
        <button className="secondary" type="button" onClick={onReset}>
          重新询价
        </button>
      </div>
    </section>
  );
}

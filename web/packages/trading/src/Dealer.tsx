import { AmountInput, AmountText, decimal, grouped } from "@lpmm/ui/Amount";
import { type Clock, isLive, secondsLeft, useCountdown } from "@lpmm/ui/Clock";
import { useState } from "react";
import { Instrument, isOutcome, QuoteStatus, ResultPanel, SideControl, Total } from "./Common";
import {
  direction,
  exact,
  type Market,
  pair,
  preview,
  priceSource,
  type Side,
  type SourceLevel,
} from "./pricing";
import { type Account, useTrade } from "./trade";

export type Inquiry = Readonly<{
  id: string;
  account: Account;
  market: Market;
  owner: string;
  internal: boolean;
  quantity: string;
  side: Side;
  received: string;
  version: string;
  source: {
    name: string;
    serial: string;
    timestamp: string;
    clock: Clock;
    BUY: readonly SourceLevel[];
    SELL: readonly SourceLevel[];
  };
}>;

export function Dealer({ inquiries }: { inquiries: readonly Inquiry[] }) {
  const [id, select] = useState<string>();
  const selected = inquiries.find((item) => item.id === id) ?? inquiries[0];
  if (!selected)
    return (
      <main className="terminal">
        <h1>暂无可用询价</h1>
        <p>请检查当前账户的代客和内部交易权限。</p>
      </main>
    );
  return (
    <main className="terminal">
      <div className="trade-title">
        <div>
          <p className="eyebrow">交易员　/　{selected.internal ? "内部账户交易" : "代客户交易"}</p>
          <h1>报价工作台</h1>
        </div>
        <div className="identity">
          <strong>{selected.account.name}</strong>
          <span>{selected.owner}</span>
          <span>配置 {selected.version}</span>
        </div>
      </div>
      <div className="dealer-grid">
        <section className="trade-panel flow">
          <div className="trade-heading">
            <h2>询价流</h2>
            <span>{inquiries.length} 条</span>
          </div>
          <ul>
            {inquiries.map((item) => (
              <li key={item.id}>
                <button
                  type="button"
                  aria-pressed={item.id === selected.id}
                  onClick={() => select(item.id)}
                >
                  <span>
                    <b>{item.account.name}</b>
                    <small>{item.received}</small>
                  </span>
                  <span>
                    <Instrument market={item.market} />
                    <span className="tag" data-side={item.side}>
                      {direction(item.side)}
                    </span>
                  </span>
                  <span>
                    <AmountText value={item.quantity} unit={item.market.base} />
                    <small>{item.id}</small>
                  </span>
                </button>
              </li>
            ))}
          </ul>
          <p className="trade-note">
            时间均为 UTC。切换询价会清空原报价与草稿，未决订单保留在原账户。
          </p>
        </section>
        <QuoteDraft
          key={JSON.stringify([
            selected.id,
            selected.account.subject,
            selected.version,
            pair(selected.market),
          ])}
          item={selected}
        />
      </div>
    </main>
  );
}

function QuoteDraft({ item }: { item: Inquiry }) {
  const { account, market, source } = item;
  const [side, setSide] = useState(item.side);
  const [quantity, setQuantity] = useState(item.quantity);
  const freshness = useCountdown(source.clock);
  const trade = useTrade(account, market);
  const { stage, seconds } = trade;
  const p = market.precision;
  const draft = priceSource(source[side], quantity, side, p);
  const quote = stage.kind === "ready" ? stage.snapshot.quote : undefined;
  const signed = quote && preview(quote.levels, quantity, side, p);
  const fresh = isLive(freshness);

  function edit(next: Side, text: string) {
    trade.clear();
    setSide(next);
    setQuantity(text);
  }
  function request() {
    if (isLive(secondsLeft(source.clock))) trade.request({ pair: pair(market), side, quantity });
  }
  if (isOutcome(stage))
    return <ResultPanel trade={trade} market={market} name={account.name} onReset={trade.clear} />;
  const price = quote ? signed?.level.price : draft?.selected.indicative;
  const values = [
    ["选中档市场价", draft?.selected.price],
    ["加权成本", draft?.cost],
    ["预计每单位差价", draft?.spread],
    [quote ? "已核单价" : "预计对客单价", price],
  ] as const;
  return (
    <>
      <section className="trade-panel source">
        <div className="trade-heading">
          <h2>市场价格梯</h2>
          <Instrument market={market} />
        </div>
        <div className="source-line">
          <span>
            {source.name} · {source.serial}
          </span>
          <span>{source.timestamp} UTC</span>
        </div>
        {!fresh && (
          <p className="warning" role="alert">
            行情已过期，暂停核价。
          </p>
        )}
        <table className="ladder book">
          <caption className="visually-hidden">市场参考盘，点档只填草稿</caption>
          <thead>
            <tr>
              <th scope="col">盘口</th>
              <th scope="col">
                价格
                <br />
                {market.counter}
              </th>
              <th scope="col">
                档量
                <br />
                {market.base}
              </th>
              <th scope="col">
                累计量
                <br />
                {market.base}
              </th>
            </tr>
          </thead>
          {(["BUY", "SELL"] as const).map((value) => (
            <SourceLadder
              key={value}
              levels={source[value]}
              side={value}
              selected={draft?.selected}
              scale={p.quantity}
              onSelect={edit}
              disabled={!fresh}
            />
          ))}
        </table>
        <p className="trade-note">
          买入取卖盘，卖出取买盘。选择盘口只填写累计量，成交以已核报价为准。
        </p>
      </section>
      <section className="trade-panel ticket">
        <div className="trade-heading">
          <h2>报价单</h2>
          <span className="tag">{quote ? "已核价" : "草稿"}</span>
        </div>
        <p className="ticket-owner">
          {account.name}　·　{item.id}
        </p>
        <SideControl side={side} onSide={(next) => edit(next, quantity)} />
        <AmountInput
          label={`${direction(side)}数量`}
          unit={market.base}
          value={quantity}
          onValue={(text) => edit(side, text)}
          issue={!draft ? "请输入精度及市场深度内的正数。" : undefined}
        />
        <dl className="ticket-lines">
          {values.map(([label, value]) => (
            <div key={label}>
              <dt>{label}</dt>
              <dd>
                <AmountText value={value ?? "—"} unit={market.counter} />
              </dd>
            </div>
          ))}
        </dl>
        <Total side={side} value={quote ? signed?.total : draft?.total} unit={market.counter} />
        <QuoteStatus trade={trade} />
        {quote && !signed && (
          <p role="alert" className="warning">
            当前可用数量不足，请调整后重新核价。
          </p>
        )}
        {quote && isLive(seconds) ? (
          <button
            className="primary"
            type="button"
            disabled={!signed}
            onClick={() => trade.submit(quantity)}
          >
            确认{direction(side)} {market.base}
          </button>
        ) : (
          <button
            className="primary"
            type="button"
            disabled={!draft || !fresh || stage.kind === "loading"}
            onClick={request}
          >
            {stage.kind === "loading"
              ? "正在核价"
              : quote
                ? "重新核价"
                : item.internal
                  ? "生成内部报价"
                  : "生成客户报价"}
          </button>
        )}
        <p className="trade-note">合计只读。修改方向、数量或切换主体后需重新核价。</p>
      </section>
    </>
  );
}

function SourceLadder({
  levels,
  side,
  scale,
  selected,
  onSelect,
  disabled,
}: {
  levels: readonly SourceLevel[];
  side: Side;
  scale: number;
  selected: SourceLevel | undefined;
  onSelect: (side: Side, quantity: string) => void;
  disabled: boolean;
}) {
  const sell = side === "BUY";
  const last = levels.at(-1);
  if (!last)
    return (
      <tbody>
        <tr>
          <td colSpan={4}>{sell ? "卖盘" : "买盘"}暂无深度</td>
        </tr>
      </tbody>
    );
  const maximum = exact(last.quantity, scale);
  let prior = 0n;
  const rows = levels.map((level, index) => {
    const cap = exact(level.quantity, scale);
    const size = decimal(cap - prior, scale);
    prior = cap;
    const label = `${sell ? "卖" : "买"} ${index + 1}`;
    return (
      <tr key={level.quantity} aria-current={selected === level}>
        <td>
          <button
            type="button"
            disabled={disabled}
            aria-label={`${label}，填入${direction(side)} ${level.quantity}`}
            onClick={() => onSelect(side, level.quantity)}
          >
            {label}
          </button>
        </td>
        <td>
          <b>{grouped(level.price)}</b>
        </td>
        <td>{grouped(size)}</td>
        <td>
          <i aria-hidden="true" style={{ width: `${decimal((cap * 10000n) / maximum, 2)}%` }} />
          {grouped(level.quantity)}
        </td>
      </tr>
    );
  });
  return <tbody data-side={side}>{sell ? rows.reverse() : rows}</tbody>;
}
